package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/state"
)

// checkpointFormat is the format number written to every checkpoint.
const checkpointFormat = 1

// A checkpoint is one JSON object, with the keys in this order:
//
//	"format":       1
//	"topology":     the topology by stable ids, as model.Topology writes it
//	"dataVersion":  the data version
//	"committedAt":  the commit time of the snapshot, in milliseconds
//	"maxEventTime": the newest event time, or null before the first event
//	"state":        one object per asset that has anything stored: "id", and per field that
//	                has a value or an event time, under the label of the field, the list
//	                [quality, event time or null] followed, for a usable value, by the demand
//	                in stored units (a whole number) or the value of another field (as text)
//	"seen":         the remembered event ids, each as [id, event time]
//	"corrections":  the late readings on record, oldest first
//
// The quality is written as a signed byte, as the Java version did: a code with the Late bit
// is negative.

// maybeCheckpoint writes a checkpoint when enough has been logged since the last one. The
// commit that triggers it is already durable and published, so a failure here is recorded, not
// returned: the caller must not be told that its commit failed.
func (db *DB) maybeCheckpoint() {
	byRecords := db.cfg.CheckpointEveryRecords > 0 && db.recordsSinceCheckpoint >= int64(db.cfg.CheckpointEveryRecords)
	byBytes := db.cfg.CheckpointEveryBytes > 0 && db.bytesSinceCheckpoint >= db.cfg.CheckpointEveryBytes
	if db.wal.Load() == nil || !(byRecords || byBytes) {
		return
	}
	err := func() (err error) {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("panic: %v", r)
			}
		}()
		_, err = db.checkpointLocked()
		return err
	}()
	if err != nil {
		db.stats.CheckpointFailures.Add(1)
		msg := err.Error()
		db.lastCheckpointError.Store(&msg)
		// Do not try again on every commit while the cause lasts.
		db.recordsSinceCheckpoint = 0
		db.bytesSinceCheckpoint = 0
	}
}

// Checkpoint writes a checkpoint of the committed state, keyed by stable asset ids, and returns
// the position in the log that it covers up to. Nothing in it or in the log refers to a
// physical index, so a restart may choose any layout.
//
// An in-memory database refuses with the code NO_DATA_DIR (status 400) and a database that is
// closed or stopped with status 503; any other error comes from writing the checkpoint.
func (db *DB) Checkpoint() (int64, error) {
	if db.wal.Load() == nil {
		return -1, BadRequest("NO_DATA_DIR", "this database is in memory only")
	}
	db.writeLock.Lock()
	defer db.writeLock.Unlock()
	return db.checkpointLocked()
}

// checkpointLocked is Checkpoint for a caller that holds writeLock.
func (db *DB) checkpointLocked() (int64, error) {
	log := db.wal.Load()
	if err := db.ensureOpen(); err != nil {
		return -1, err
	}
	s := db.current.Load()
	payload, err := db.encodeCheckpoint(s)
	if err != nil {
		return -1, err
	}
	lsn, err := log.Checkpoint(payload)
	if err != nil {
		return -1, err
	}
	db.recordsSinceCheckpoint = 0
	db.bytesSinceCheckpoint = 0
	db.lastCheckpointError.Store(nil)
	db.stats.Checkpoints.Add(1)
	return lsn, nil
}

// encodeCheckpoint returns the checkpoint of snapshot s and of the ingest memory that goes
// with it. The caller holds writeLock.
func (db *DB) encodeCheckpoint(s *Snapshot) ([]byte, error) {
	topology, err := marshalJSON(s.Topology)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	b.WriteString(`{"format":`)
	b.WriteString(strconv.Itoa(checkpointFormat))
	b.WriteString(`,"topology":`)
	b.Write(negativeZeroAsJava(topology))
	b.WriteString(`,"dataVersion":`)
	b.WriteString(strconv.FormatInt(s.Token.DataVersion, 10))
	b.WriteString(`,"committedAt":`)
	b.WriteString(strconv.FormatInt(s.CommittedAtMillis, 10))
	b.WriteString(`,"maxEventTime":`)
	writeTime(&b, db.maxEventTime)
	b.WriteString(`,"state":[`)
	fields := state.Fields()
	rows := 0
	for slot := 0; slot < s.Layout.N; slot++ {
		p := s.Layout.Phys[slot]
		open := false
		for _, f := range fields {
			q := s.State.Quality(p, f)
			t := db.lastEvent[f][slot]
			if q == state.Missing && t == NoWatermark {
				continue
			}
			if !open {
				open = true
				if rows > 0 {
					b.WriteByte(',')
				}
				rows++
				b.WriteString(`{"id":`)
				appendJSONString(&b, s.Topology.AssetIDs[slot])
			}
			b.WriteByte(',')
			appendJSONString(&b, f.Label())
			b.WriteString(":[")
			b.WriteString(strconv.FormatInt(signedQuality(q), 10))
			b.WriteByte(',')
			writeTime(&b, t)
			if state.Usable(q) {
				b.WriteByte(',')
				if f == state.Demand {
					b.WriteString(strconv.FormatInt(s.State.DemandFixed(p), 10))
				} else {
					appendJSONString(&b, formatFloat(s.State.Value(p, f)))
				}
			}
			b.WriteByte(']')
		}
		if open {
			b.WriteByte('}')
		}
	}
	b.WriteString(`],"seen":[`)
	first := true
	for id, t := range db.seen {
		if !first {
			b.WriteByte(',')
		}
		first = false
		b.WriteByte('[')
		appendJSONString(&b, id)
		b.WriteByte(',')
		b.WriteString(strconv.FormatInt(t, 10))
		b.WriteByte(']')
	}
	b.WriteString(`],"corrections":`)
	db.correctionsMu.Lock()
	late := db.corrections
	if late == nil {
		late = []correction{}
	}
	corrections, err := marshalJSON(late)
	db.correctionsMu.Unlock()
	if err != nil {
		return nil, err
	}
	b.Write(corrections)
	b.WriteByte('}')
	return b.Bytes(), nil
}

// writeTime writes an event time, or null for "none yet".
func writeTime(b *bytes.Buffer, t int64) {
	if t == NoWatermark {
		b.WriteString("null")
	} else {
		b.WriteString(strconv.FormatInt(t, 10))
	}
}

// checkpointRecord is a checkpoint as it is read. A part that must be there is a pointer or a
// raw value, so that its absence is noticed.
type checkpointRecord struct {
	Format       *int64                       `json:"format"`
	Topology     json.RawMessage              `json:"topology"`
	DataVersion  *int64                       `json:"dataVersion"`
	CommittedAt  *int64                       `json:"committedAt"`
	MaxEventTime *int64                       `json:"maxEventTime"`
	State        []map[string]json.RawMessage `json:"state"`
	Seen         []seenID                     `json:"seen"`
	Corrections  []correction                 `json:"corrections"`
}

// seenID is a remembered event id with its event time; in a checkpoint the list [id, time].
type seenID struct {
	id   string
	time int64
}

// UnmarshalJSON reads the list [id, time].
func (s *seenID) UnmarshalJSON(raw []byte) error {
	var pair []json.RawMessage
	if err := json.Unmarshal(raw, &pair); err != nil {
		return err
	}
	if len(pair) < 2 {
		return errors.New("a remembered event id must be the list [id, time]")
	}
	if err := json.Unmarshal(pair[0], &s.id); err != nil {
		return err
	}
	return json.Unmarshal(pair[1], &s.time)
}

// loadCheckpoint loads a checkpoint. Nothing of the database is changed unless all of it could
// be read. The caller holds writeLock.
func (db *DB) loadCheckpoint(payload []byte) error {
	var m checkpointRecord
	if err := json.Unmarshal(payload, &m); err != nil {
		return err
	}
	if m.Format == nil {
		return errors.New("unsupported checkpoint format null")
	}
	if *m.Format != checkpointFormat {
		return fmt.Errorf("unsupported checkpoint format %d", *m.Format)
	}
	if m.DataVersion == nil || m.State == nil || m.Seen == nil || m.Corrections == nil {
		return errors.New("the checkpoint is incomplete")
	}
	t, err := model.TopologyFromJSON(m.Topology)
	if err != nil {
		return err
	}
	l, err := db.buildLayout(t, db.ActivePolicy())
	if err != nil {
		return err
	}
	n := l.N
	var last [numFields][]int64
	for f := range last {
		row := make([]int64, n)
		for i := range row {
			row[i] = NoWatermark
		}
		last[f] = row
	}
	var changes []state.Change
	fields := state.Fields()
	for _, row := range m.State {
		var id string
		if raw, ok := row["id"]; ok {
			if err := json.Unmarshal(raw, &id); err != nil {
				return err
			}
		}
		slot := t.Slot(id)
		if slot < 0 {
			return errors.New("checkpoint state names an unknown asset")
		}
		p := l.Phys[slot]
		for _, f := range fields {
			raw := bytes.TrimSpace(row[f.Label()])
			if len(raw) == 0 || raw[0] != '[' {
				continue
			}
			var cell []json.RawMessage
			if err := json.Unmarshal(raw, &cell); err != nil {
				return err
			}
			if len(cell) < 2 {
				return errors.New("checkpoint state of '" + id + "' is incomplete")
			}
			var code int64
			if err := json.Unmarshal(cell[0], &code); err != nil {
				return err
			}
			q := uint8(code)
			var when *int64
			if err := json.Unmarshal(cell[1], &when); err != nil {
				return err
			}
			if when != nil {
				last[f][slot] = *when
			}
			switch {
			case !state.Usable(q):
				changes = append(changes, state.MissingChange(p, f, q))
			case len(cell) < 3:
				return errors.New("checkpoint state of '" + id + "' lacks a value")
			case f == state.Demand:
				var fixed int64
				if err := json.Unmarshal(cell[2], &fixed); err != nil {
					return err
				}
				changes = append(changes, state.DemandChange(p, fixed, q))
			default:
				var text string
				if err := json.Unmarshal(cell[2], &text); err != nil {
					return err
				}
				v, err := parseFloat(text)
				if err != nil {
					return errors.New("checkpoint state of '" + id + "' has the value '" + text + "', which is not a number")
				}
				changes = append(changes, state.Change{Index: p, Field: f, Value: v, Quality: q})
			}
		}
	}
	empty, err := state.EmptyPlantState(n, db.cfg.BlockNodes)
	if err != nil {
		return err
	}
	st := empty.With(changes)
	ids := make(map[string]int64, len(m.Seen))
	for _, s := range m.Seen {
		ids[s.id] = s.time
	}
	maxTime := NoWatermark
	if m.MaxEventTime != nil {
		maxTime = *m.MaxEventTime
	}
	watermark := NoWatermark
	if maxTime != NoWatermark {
		watermark = maxTime - db.cfg.AllowedLatenessMillis
	}
	at := db.cfg.Clock()
	if m.CommittedAt != nil {
		at = *m.CommittedAt
	}
	next := newSnapshot(
		SnapshotToken{TopologyVersion: t.Version, DataVersion: *m.DataVersion, LayoutEpoch: l.Epoch},
		t,
		l,
		l.OpenMask(t),
		st,
		zoneDemand(l, st),
		watermark,
		at,
		&Derived{})
	db.subtreeIndex.rebuild(next)
	// Read in full: now replace what the database holds.
	db.lastEvent = last
	db.seen = ids
	db.seenByTime.clear()
	for id, t := range ids {
		db.seenByTime.add(floorDiv(t, bucketMillis), id)
	}
	db.maxEventTime = maxTime
	db.correctionsMu.Lock()
	db.corrections = m.Corrections
	db.correctionsMu.Unlock()
	db.historyLock.Lock()
	db.history = nil
	db.historyLock.Unlock()
	db.publish(next, nil)
	return nil
}
