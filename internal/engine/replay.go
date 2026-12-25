package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"

	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/state"
	"github.com/snclabs/plant-flow/internal/wal"
)

// eventsRecord is the log record of a committed batch of readings.
type eventsRecord struct {
	// Now is the time the batch arrived.
	Now *int64 `json:"now"`
	// Events holds the accepted events of the batch, in order.
	Events []eventRecord `json:"events"`
}

// eventRecord is one accepted event in the log. The keys and their order are those the Java
// version wrote.
type eventRecord struct {
	// O is what was decided and acknowledged: 0 applied, 1 correction, 2 superseded. Version
	// 0.1.0 did not write it.
	O     *int64  `json:"o,omitempty"`
	ID    string  `json:"id"`
	Asset string  `json:"asset"`
	Field *string `json:"field"`
	// T is the event time.
	T *int64 `json:"t"`
	// Q is the quality code, written as a signed byte as the Java version did.
	Q *int64 `json:"q"`
	// I is the demand in stored units; given for a usable demand reading.
	I *int64 `json:"i,omitempty"`
	// V is the value of any other field, as text; given for a usable reading.
	V *string `json:"v,omitempty"`
}

// formatFloat writes a value as the text form kept in the log and in checkpoints. Together
// with parseFloat it returns every finite number bit for bit, and each side reads what the
// other (and Double.toString of the Java version) wrote.
func formatFloat(v float64) string {
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// parseFloat reads a value written by formatFloat or by Java's Double.toString.
func parseFloat(s string) (float64, error) {
	return strconv.ParseFloat(s, 64)
}

// signedQuality returns a quality code as the number the Java version wrote for it: the code
// was a signed byte there, so one with the Late bit is negative.
func signedQuality(q uint8) int64 {
	return int64(int8(q))
}

// encodeEvents returns the log record of a batch: the accepted events with what was decided
// for each.
func encodeEvents(acc []accepted, pl *plan, now int64) ([]byte, error) {
	rec := eventsRecord{Now: &now, Events: make([]eventRecord, len(acc))}
	for k := range acc {
		a := &acc[k]
		// What was decided and acknowledged: 0 applied, 1 correction, 2 superseded.
		o := int64(decidedApplied)
		switch pl.outcomes[k] {
		case IngestCorrection:
			o = decidedCorrection
		case IngestSuperseded:
			o = decidedSuperseded
		}
		label := a.field.Label()
		q := signedQuality(a.quality)
		e := eventRecord{O: &o, ID: a.id, Asset: a.asset, Field: &label, T: &a.time, Q: &q}
		if state.Usable(a.quality) {
			if a.field == state.Demand {
				e.I = &a.fixed
			} else {
				v := formatFloat(a.value)
				e.V = &v
			}
		}
		rec.Events[k] = e
	}
	return marshalJSON(rec)
}

// replay applies one record of the log. It is called while the database is opened, before
// anybody else can see it.
func (db *DB) replay(r wal.Record) error {
	s := db.current.Load()
	switch r.Type {
	case recTopology:
		ops, at, err := decodeTopologyRecord(r.Body)
		if err != nil {
			return err
		}
		applied, err := s.Topology.Apply(ops)
		if err != nil {
			return err
		}
		now := db.cfg.Clock()
		if at != nil {
			now = *at
		}
		p, err := db.prepareTopology(s, applied, recreated(ops), now)
		if err != nil {
			return err
		}
		db.commitTopology(p)
		return nil
	case recEvents:
		var rec eventsRecord
		if err := json.Unmarshal(r.Body, &rec); err != nil {
			return err
		}
		if rec.Now == nil || rec.Events == nil {
			return errors.New("a logged batch of readings lacks its time or its events")
		}
		acc := make([]accepted, 0, len(rec.Events))
		decided := make([]byte, len(rec.Events))
		hasDecided := true
		for i := range rec.Events {
			e := &rec.Events[i]
			if e.O == nil {
				hasDecided = false
			} else {
				decided[i] = byte(*e.O)
			}
			if e.Field == nil || e.T == nil || e.Q == nil {
				return errors.New("a logged reading lacks its field, its time or its quality")
			}
			f, ok := state.ParseField(*e.Field)
			if !ok {
				return errors.New("logged event names unknown field '" + *e.Field + "'")
			}
			q := uint8(*e.Q)
			v := math.NaN()
			if e.V != nil {
				var err error
				if v, err = parseFloat(*e.V); err != nil {
					return errors.New("logged event has the value '" + *e.V + "', which is not a number")
				}
			}
			fixed := int64(0)
			if e.I != nil {
				fixed = *e.I
			}
			if f == state.Demand {
				v = math.NaN()
				if state.Usable(q) {
					v = 0
				}
			}
			acc = append(acc, accepted{index: i, id: e.ID, asset: e.Asset, field: f, time: *e.T, value: v, fixed: fixed, quality: q})
		}
		if !hasDecided {
			decided = nil
		}
		pl, err := db.plan(s, acc, *rec.Now, decided)
		if err != nil {
			return err
		}
		db.commitPlan(s, pl, acc, *rec.Now)
		return nil
	}
	return fmt.Errorf("unknown log record type %d", r.Type)
}

// decodeTopologyRecord reads the log record of a topology commit: the operations and, unless
// the record was written by version 0.1.0, the commit time.
func decodeTopologyRecord(body []byte) ([]model.Op, *int64, error) {
	if trimmed := bytes.TrimSpace(body); len(trimmed) > 0 && trimmed[0] == '[' {
		// Version 0.1.0 logged the list of operations alone.
		var ops []model.Op
		if err := json.Unmarshal(trimmed, &ops); err != nil {
			return nil, nil, err
		}
		return ops, nil, nil
	}
	var rec struct {
		Now *int64          `json:"now"`
		Ops json.RawMessage `json:"ops"`
	}
	if err := json.Unmarshal(body, &rec); err != nil {
		return nil, nil, err
	}
	if ops := bytes.TrimSpace(rec.Ops); len(ops) == 0 || ops[0] != '[' {
		return nil, nil, errors.New("a logged topology change lacks its operations")
	}
	var ops []model.Op
	if err := json.Unmarshal(rec.Ops, &ops); err != nil {
		return nil, nil, err
	}
	return ops, rec.Now, nil
}
