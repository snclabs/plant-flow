package engine

import (
	"errors"
	"math"
	"slices"
	"strconv"
	"unicode/utf8"

	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/state"
)

// MaxEventIDLength is the longest event id, counted in characters (Unicode code points).
const MaxEventIDLength = 200

// accepted is an event that passed validation: what is logged and applied.
type accepted struct {
	// index is the position of the event in its batch.
	index int
	id    string
	asset string
	field state.Field
	time  int64
	// value is the pressure, temperature or status code in the unit of the field; NaN for a
	// reading without a value, 0 for demand.
	value float64
	// fixed is the demand in stored units.
	fixed   int64
	quality uint8
}

// correction is a late reading that was applied, as Corrections lists it and as a checkpoint
// stores it.
type correction struct {
	EventID        string `json:"eventId"`
	AssetID        string `json:"assetId"`
	Field          string `json:"field"`
	EventTime      int64  `json:"eventTime"`
	RevisedVersion string `json:"revisedVersion"`
}

// Ingest commits a batch of readings atomically as the next data version.
//
// Events are deduplicated by event id. A reading older than the one already stored for its
// asset and field leaves the state unchanged. A reading that arrives after the watermark has
// passed its event time is applied as a correction and marked late. A reading without a value
// marks the field missing; it is never replaced by zero.
//
// An empty batch is refused with the code BAD_EVENT and one that is too large with
// BATCH_TOO_LARGE (status 400), a database that is closed or stopped with status 503; all are
// *Error. Any other error comes from the log, and the batch was not committed (unless the log
// reports that it stopped, see wal.Log.Append). An event that is invalid by itself is no error:
// it is refused in the report, with its reason, and the others are committed.
func (db *DB) Ingest(events []SensorEvent) (*IngestReport, error) {
	if len(events) == 0 {
		return nil, BadRequest("BAD_EVENT", "no events given")
	}
	if len(events) > db.cfg.MaxEventsPerBatch {
		return nil, BadRequest("BATCH_TOO_LARGE", "a batch may hold at most "+strconv.Itoa(db.cfg.MaxEventsPerBatch)+" events")
	}
	db.writeLock.Lock()
	defer db.writeLock.Unlock()
	if err := db.ensureOpen(); err != nil {
		return nil, err
	}
	s := db.current.Load()
	now := db.cfg.Clock()
	outcome := make([]string, len(events))
	acc := make([]accepted, 0, len(events))
	inBatch := make(map[string]struct{}, len(events))
	for i := range events {
		a, reason := db.validate(i, &events[i], s, now)
		if reason != "" {
			outcome[i] = IngestRejected + ":" + reason
			continue
		}
		if _, dup := db.seen[a.id]; dup {
			outcome[i] = IngestDuplicate
			continue
		}
		if _, dup := inBatch[a.id]; dup {
			outcome[i] = IngestDuplicate
			continue
		}
		inBatch[a.id] = struct{}{}
		acc = append(acc, a)
	}
	report := &IngestReport{Outcomes: make([]string, 0, len(events))}
	if len(acc) > 0 {
		pl, err := db.plan(s, acc, now, nil)
		if err != nil {
			return nil, err
		}
		if log := db.wal.Load(); log != nil {
			body, err := encodeEvents(acc, pl, now)
			if err != nil {
				return nil, err
			}
			if err := fitsOneRecord(body, "batch of readings", "readings"); err != nil {
				return nil, err
			}
			if _, err := log.Append(recEvents, body); err != nil {
				return nil, err
			}
			db.recordsSinceCheckpoint++
			db.bytesSinceCheckpoint += int64(len(body))
		}
		if err := db.applyLogged(func() error {
			report.Committed = db.commitPlan(s, pl, acc, now)
			return nil
		}); err != nil {
			return nil, err
		}
		for k := range acc {
			outcome[acc[k].index] = pl.outcomes[k]
		}
	}
	for _, o := range outcome {
		report.add(o)
	}
	db.stats.EventsApplied.Add(int64(report.Applied))
	db.stats.EventsCorrection.Add(int64(report.Corrections))
	db.stats.EventsSuperseded.Add(int64(report.Superseded))
	db.stats.EventsDuplicate.Add(int64(report.Duplicates))
	db.stats.EventsRejected.Add(int64(report.Rejected))
	cur := db.current.Load()
	report.Token = cur.Token
	report.WatermarkMillis = cur.Watermark
	db.maybeCheckpoint()
	return report, nil
}

// validate returns the accepted form of an event, or the reason it is refused.
func (db *DB) validate(index int, e *SensorEvent, s *Snapshot, now int64) (accepted, string) {
	if e.EventID == "" {
		return accepted{}, "missing_event_id"
	}
	// An id that is not valid text would not come back from the log as it was written.
	if !utf8.ValidString(e.EventID) || utf8.RuneCountInString(e.EventID) > MaxEventIDLength {
		return accepted{}, "invalid_event_id"
	}
	if s.Topology.Slot(e.AssetID) < 0 {
		return accepted{}, "unknown_asset"
	}
	field, ok := state.ParseField(e.Field)
	if !ok {
		return accepted{}, "unknown_field"
	}
	if e.EventTimeMillis <= 0 {
		return accepted{}, "missing_event_time"
	}
	if e.EventTimeMillis > now+db.cfg.MaxFutureMillis {
		return accepted{}, "event_time_in_future"
	}
	if db.maxEventTime != NoWatermark && e.EventTimeMillis < db.maxEventTime-db.cfg.DedupeHorizonMillis {
		return accepted{}, "too_old"
	}
	q, ok := state.ParseOptionalQuality(e.Quality)
	if !ok {
		return accepted{}, "unknown_quality"
	}
	if e.Value == nil {
		if e.Quality != nil && q != int(state.Missing) && q != int(state.Bad) {
			return accepted{}, "missing_value"
		}
		quality := state.Missing
		if q == int(state.Bad) {
			quality = state.Bad
		}
		return accepted{index: index, id: e.EventID, asset: e.AssetID, field: field, time: e.EventTimeMillis, value: math.NaN(), quality: quality}, ""
	}
	if q == int(state.Missing) {
		return accepted{}, "value_with_missing_quality"
	}
	raw := *e.Value
	if math.IsNaN(raw) || math.IsInf(raw, 0) {
		return accepted{}, "invalid_value"
	}
	v := convertUnit(field, raw, e.Unit)
	if math.IsNaN(v) {
		if e.Unit == "" {
			return accepted{}, "missing_unit"
		}
		return accepted{}, "unknown_unit"
	}
	fixed := int64(0)
	switch field {
	case state.Demand:
		if v < 0 {
			return accepted{}, "negative_demand"
		}
		if v > state.DemandMax {
			return accepted{}, "out_of_range"
		}
		fixed = state.ToFixed(v)
		v = 0
	case state.Status:
		if v != math.RoundToEven(v) || v < 0 || v > 255 {
			return accepted{}, "invalid_status"
		}
	default:
		if math.Abs(v) > 1e9 {
			return accepted{}, "out_of_range"
		}
	}
	return accepted{index: index, id: e.EventID, asset: e.AssetID, field: field, time: e.EventTimeMillis, value: v, fixed: fixed, quality: uint8(q)}, ""
}

// plan is what a batch of accepted events does, decided before anything is changed.
type plan struct {
	// outcomes holds the outcome per accepted event.
	outcomes []string
	// changes holds the last change per asset slot and field, in the order in which each was
	// first changed; changeAt finds them by slot*numFields+field.
	changes  []slotChange
	changeAt map[int64]int
	// eventTimes holds the event time of the reading that each change comes from, by the same
	// key.
	eventTimes map[int64]int64
	late       []accepted
	// maxEventTime is the newest event time after the batch.
	maxEventTime int64
}

// The outcome of an event as the log records it.
const (
	decidedApplied    = 0
	decidedCorrection = 1
	decidedSuperseded = 2
)

// plan decides what each accepted event does. It is pure: nothing is changed until the commit.
//
// decided, when given, holds the outcome the log recorded for each event (0 applied, 1
// correction, 2 superseded); replay uses it so that a restart under another configuration
// cannot change what was acknowledged.
func (db *DB) plan(s *Snapshot, acc []accepted, now int64, decided []byte) (*plan, error) {
	pl := &plan{
		outcomes:   make([]string, len(acc)),
		changeAt:   map[int64]int{},
		eventTimes: map[int64]int64{},
	}
	maxT := db.maxEventTime
	for k := range acc {
		a := &acc[k]
		slot := s.Topology.Slot(a.asset)
		if slot < 0 {
			return nil, errors.New("logged event names unknown asset '" + a.asset + "'")
		}
		key := int64(slot)*numFields + int64(a.field)
		last, pending := pl.eventTimes[key]
		if !pending {
			last = db.lastEvent[a.field][slot]
		}
		watermark := NoWatermark
		if maxT != NoWatermark {
			watermark = maxT - db.cfg.AllowedLatenessMillis
		}
		// A reading replaces the stored one only if its event time is newer.
		applies := a.time > last
		if decided != nil {
			applies = decided[k] != decidedSuperseded
		}
		if applies {
			late := a.time < watermark
			if decided != nil {
				late = decided[k] == decidedCorrection
			}
			q := a.quality
			if late {
				q |= state.Late
			}
			change := slotChange{slot: slot, field: a.field, value: a.value, fixed: a.fixed, quality: q}
			if at, ok := pl.changeAt[key]; ok {
				pl.changes[at] = change
			} else {
				pl.changeAt[key] = len(pl.changes)
				pl.changes = append(pl.changes, change)
			}
			pl.eventTimes[key] = a.time
			if late {
				pl.outcomes[k] = IngestCorrection
				pl.late = append(pl.late, *a)
			} else {
				pl.outcomes[k] = IngestApplied
			}
		} else {
			pl.outcomes[k] = IngestSuperseded
		}
		// A reading stamped ahead of the clock must not make everybody else's readings late:
		// the newest event time never runs ahead of the time the batch arrived.
		maxT = max(maxT, min(a.time, now))
	}
	pl.maxEventTime = maxT
	return pl, nil
}

// remember notes the ids of a committed batch and forgets those past the horizon or the cap.
func (db *DB) remember(pl *plan, acc []accepted) {
	for key, t := range pl.eventTimes {
		db.lastEvent[key%numFields][key/numFields] = t
	}
	for k := range acc {
		a := &acc[k]
		if _, known := db.seen[a.id]; !known {
			db.seen[a.id] = a.time
			db.seenByTime.add(floorDiv(a.time, bucketMillis), a.id)
		}
	}
	db.maxEventTime = pl.maxEventTime
	horizon := db.maxEventTime - db.cfg.DedupeHorizonMillis
	for db.seenByTime.len() > 0 && (db.seenByTime.first()+1)*bucketMillis <= horizon {
		for _, id := range db.seenByTime.pollFirst() {
			delete(db.seen, id)
		}
	}
	// The cap bounds memory when readings arrive faster than the horizon lets them go. An id
	// forgotten early is no longer answered "duplicate", but its reading cannot be applied
	// twice: its event time is not newer than what is stored for that asset and field.
	for len(db.seen) > db.cfg.MaxDedupeIds && db.seenByTime.len() > 1 {
		for _, id := range db.seenByTime.pollFirst() {
			if _, known := db.seen[id]; known {
				delete(db.seen, id)
				db.stats.DedupeEvicted.Add(1)
			}
		}
	}
}

// commitPlan applies a plan: it builds the next snapshot, then does the bookkeeping and
// publishes it. It reports whether a new data version was committed.
func (db *DB) commitPlan(s *Snapshot, pl *plan, acc []accepted, now int64) bool {
	if len(pl.changes) == 0 {
		db.remember(pl, acc)
		return false
	}
	l := s.Layout
	changes := make([]state.Change, 0, len(pl.changes))
	zones := s.ZoneDemand
	zonesCopied := false
	var dirtyZones []int32
	dirty := map[int32]bool{}
	for i := range pl.changes {
		c := &pl.changes[i]
		p := l.Phys[c.slot]
		changes = append(changes, state.Change{Index: p, Field: c.field, Value: c.value, Fixed: c.fixed, Quality: c.quality})
		if c.field != state.Demand {
			continue
		}
		z := l.ZoneOfPhys[p]
		if z < 0 {
			continue
		}
		if !zonesCopied {
			zones = slices.Clone(zones)
			zonesCopied = true
		}
		// The exact incremental step: only the difference between the old and the new value of
		// one member is applied to the sum of its zone.
		agg := zones[z]
		oq := s.State.Quality(p, state.Demand)
		if state.Usable(oq) {
			agg.Sum -= s.State.DemandFixed(p)
			agg.Usable--
			if oq != state.Good {
				agg.Unclean--
			}
		}
		if state.Usable(c.quality) {
			agg.Sum += c.fixed
			agg.Usable++
			if c.quality != state.Good {
				agg.Unclean++
			}
		}
		zones[z] = agg
		if !dirty[z] {
			dirty[z] = true
			dirtyZones = append(dirtyZones, z)
		}
	}
	st := s.State.With(changes)
	dataVersion := s.Token.DataVersion + 1
	mismatch := false
	if db.cfg.VerifyEvery > 0 && (db.commits+1)%int64(db.cfg.VerifyEvery) == 0 {
		for _, z := range dirtyZones {
			full := kernel.SumDemand(st, l.ZoneMembers[z])
			db.stats.IncrementalVerified.Add(1)
			if full != zones[z] {
				db.stats.IncrementalMismatch.Add(1)
				mismatch = true
			}
		}
		if mismatch {
			// The validity condition of the increment is broken. Trust nothing that was derived
			// by increments: recompute every zone, and below rebuild the subtree index.
			zones = zoneDemand(l, st)
			event := "incremental zone sums differed from the recomputation at data version " + strconv.FormatInt(dataVersion, 10) + "; all zone sums and the subtree index were rebuilt"
			db.lastIntegrityEvent.Store(&event)
		}
	}
	watermark := pl.maxEventTime - db.cfg.AllowedLatenessMillis
	next := newSnapshot(
		SnapshotToken{TopologyVersion: s.Token.TopologyVersion, DataVersion: dataVersion, LayoutEpoch: l.Epoch},
		s.Topology,
		l,
		s.Open,
		st,
		zones,
		watermark,
		now,
		s.derived)
	if mismatch {
		db.subtreeIndex.rebuild(next)
	} else {
		db.subtreeIndex.update(s, next, changes)
	}
	// Everything that can fail is done. From here on only bookkeeping and the publication.
	db.commits++
	db.remember(pl, acc)
	db.correctionsMu.Lock()
	for i := range pl.late {
		a := &pl.late[i]
		db.corrections = append(db.corrections, correction{
			EventID:        a.id,
			AssetID:        a.asset,
			Field:          a.field.Label(),
			EventTime:      a.time,
			RevisedVersion: next.Token.Snapshot(),
		})
	}
	if extra := len(db.corrections) - db.cfg.MaxCorrections; extra > 0 {
		db.corrections = slices.Delete(db.corrections, 0, extra)
	}
	db.correctionsMu.Unlock()
	if db.tracker != nil {
		db.tracker.changes = append(db.tracker.changes, pl.changes...)
	}
	db.publish(next, nil)
	db.stats.DataCommits.Add(1)
	return true
}

// Corrections returns the late readings that were applied as corrections, newest last. Each
// entry has "eventId", "assetId", "field" and "revisedVersion" (strings) and "eventTime"
// (int64, milliseconds).
func (db *DB) Corrections() []map[string]any {
	db.correctionsMu.Lock()
	defer db.correctionsMu.Unlock()
	out := make([]map[string]any, 0, len(db.corrections))
	for i := range db.corrections {
		c := &db.corrections[i]
		out = append(out, map[string]any{
			"eventId":        c.EventID,
			"assetId":        c.AssetID,
			"field":          c.Field,
			"eventTime":      c.EventTime,
			"revisedVersion": c.RevisedVersion,
		})
	}
	return out
}
