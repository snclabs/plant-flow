package engine_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/state"
	"github.com/snclabs/plant-flow/internal/testkit"
)

// Fuzz tests of the engine. Run one with, for example,
//
//	go test -run '^$' -fuzz '^FuzzEventFromJSON$' -fuzztime 60s ./internal/engine/
//
// Without -fuzz they run their seeds and the inputs kept in testdata/fuzz as ordinary tests.

// zonesFromState recomputes the demand sum of every zone from the state alone, asset by asset
// in the order of the topology: without the kernels and without the member lists of the
// layout.
func zonesFromState(s *engine.Snapshot) []kernel.SumAgg {
	out := make([]kernel.SumAgg, len(s.Topology.Zones))
	for slot := range s.Topology.AssetIDs {
		z := s.Topology.AssetZone[slot]
		if z < 0 {
			continue
		}
		p := s.Layout.Phys[slot]
		out[z].Members++
		if q := s.State.Quality(p, state.Demand); state.Usable(q) {
			out[z].Sum += s.State.DemandFixed(p)
			out[z].Usable++
			if q != state.Good {
				out[z].Unclean++
			}
		}
	}
	return out
}

// sumsMatchState fails the test when the zone sums a snapshot holds are not the sums of its
// own state.
func sumsMatchState(t testing.TB, s *engine.Snapshot) {
	t.Helper()
	if want := zonesFromState(s); !slices.Equal(want, s.ZoneDemand) {
		t.Fatalf("%v: the zone sums are %+v, the state gives %+v", s.Token, s.ZoneDemand, want)
	}
	if err := consistent(s); err != nil {
		t.Fatal(err)
	}
}

// rejectReasons holds every reason an event can be refused with.
var rejectReasons = []string{
	"missing_event_id", "invalid_event_id", "unknown_asset", "unknown_field", "missing_event_time",
	"event_time_in_future", "too_old", "unknown_quality", "missing_value", "value_with_missing_quality",
	"invalid_value", "missing_unit", "unknown_unit", "negative_demand", "out_of_range", "invalid_status",
}

// oracleUnits holds the units the oracle of the test kit knows, and one that nobody knows.
// The engine knows more spellings, and cuts blanks from a unit; the oracle is asked only about
// batches that keep to these.
var oracleUnits = []string{"", "L/min", "m3/h", "L/s", "kPa", "bar", "Pa", "degC", "K", "code", "furlongs"}

// oracleKnows reports whether the oracle of the test kit has the rules for these events: it
// counts the length of an id in bytes and knows nothing of text that is not valid Unicode.
func oracleKnows(events []engine.SensorEvent) bool {
	for i := range events {
		for _, c := range []byte(events[i].EventID) {
			if c >= 0x80 {
				return false
			}
		}
		if !slices.Contains(oracleUnits, events[i].Unit) {
			return false
		}
	}
	return true
}

// eventLines writes events that the bytes describe, six bytes each, as JSON, one per line:
// which id, asset, field, event time, value, unit and quality, each chosen from a short list
// of what the rules of ingest tell apart. Random bytes are almost never an event; through this
// form the mutations of the fuzzer reach the rules behind the parser.
func eventLines(data []byte) []byte {
	ids := []string{"pre-x", "pre-y", "e0", "e1", "e2", "e3", "e4", "e5", ""}
	assets := []string{"X", "Y", "Z", "P", "X", "Y", "S", "ghost"}
	fields := []string{"demand", "demand", "demand", "pressure", "temperature", "status", "Cooling_Demand", "flow"}
	// Around the readings the plant holds (t0 and t0 + 10 min), its watermark (t0 + 9 min),
	// its horizon (t0 - 10 min), the clock (t0 + 60 min) and the tolerance ahead of it.
	times := []int64{0, t0 - 600_001, t0 - 600_000, t0 - 1, t0, t0 + 1, t0 + 539_999, t0 + 540_000, t0 + 599_999, t0 + 600_000, t0 + 600_001, t0 + 660_000, hourAfter, hourAfter + 300_000, hourAfter + 300_001, t0 + 1_800_000}
	values := []any{nil, 0, 0.0005, 1.2345, 2.0004999, 50, 255, 256, 1.5, 1e6, 1000000.001, -1, 1e10, -1e10, 295.15, 6}
	units := []any{"L/min", "L/min", "m3/h", "L/s", "kPa", "bar", "Pa", "degC", "K", "code", nil, "furlongs", "lpm", " L/min "}
	qualities := []any{nil, nil, "good", "uncertain", "bad", "missing", "GOOD", "splendid"}
	var lines [][]byte
	for len(data) >= 6 && len(lines) < 64 {
		b := data[:6]
		data = data[6:]
		event := map[string]any{
			"eventId":   ids[int(b[0])%len(ids)],
			"assetId":   assets[int(b[1])%len(assets)],
			"field":     fields[int(b[2])%len(fields)],
			"eventTime": times[int(b[3])%len(times)] + int64(b[3]/16),
			"value":     values[int(b[4])%len(values)],
			"unit":      units[int(b[5])%len(units)],
			"quality":   qualities[int(b[5]/16)%len(qualities)],
		}
		if b[0] >= 128 {
			// An id of its own, so that most events of a batch are no duplicates.
			event["eventId"] = "n" + itoa(len(lines))
		}
		line, err := json.Marshal(event)
		if err != nil {
			panic(err)
		}
		lines = append(lines, line)
	}
	return bytes.Join(lines, []byte{'\n'})
}

// Arbitrary bytes are read as events, one per line; the lines that are events are ingested as
// one batch into a small plant that already holds readings and a watermark. Bytes that hold no
// event at all are read as a description of events instead (eventLines), which is turned into
// JSON and read the same way.
func FuzzEventFromJSON(f *testing.F) {
	for _, described := range [][]byte{
		{128, 0, 0, 11, 5, 0, 129, 1, 3, 10, 5, 4, 130, 2, 4, 9, 14, 8},
		{0, 0, 0, 11, 5, 0, 2, 1, 0, 6, 5, 0, 2, 2, 0, 11, 5, 0},
		{128, 3, 0, 15, 3, 2, 128, 0, 0, 5, 4, 0, 128, 1, 0, 1, 5, 0},
		{128, 0, 5, 9, 6, 9, 128, 1, 5, 9, 7, 9, 128, 2, 5, 9, 8, 10},
		{128, 0, 0, 12, 0, 80, 128, 1, 0, 13, 5, 64, 128, 2, 0, 14, 5, 0},
	} {
		f.Add(described)
	}
	for _, seed := range []string{
		`{"eventId":"e1","assetId":"X","field":"demand","eventTime":1700000900000,"value":12.5,"unit":"L/min"}`,
		`{"eventId":"e2","assetId":"Y","field":"pressure","eventTime":1700000000001,"value":3,"unit":"bar","quality":"uncertain"}`,
		`{"eventId":"e3","assetId":"Z","field":"demand","eventTime":1700000100000,"quality":"missing"}`,
		`{"eventId":"e4","assetId":"P","field":"status","eventTime":1700000000500,"value":7}`,
		`{"eventId":"e5","assetId":"Z","field":"temperature","eventTime":1700000590000,"value":295.15,"unit":"K","quality":"bad"}`,
		// Late (before the watermark), superseded, a duplicate of what is stored, too old.
		`{"eventId":"late","assetId":"Y","field":"cooling_demand","eventTime":1700000120000,"value":6,"unit":"m3/h"}`,
		`{"eventId":"older","assetId":"X","field":"demand","eventTime":1699999999999,"value":1,"unit":"L/s"}`,
		`{"eventId":"pre-x","assetId":"Z","field":"demand","eventTime":1700000600000,"value":1,"unit":"L/min"}`,
		`{"eventId":"ancient","assetId":"Z","field":"demand","eventTime":1699999000000,"value":1,"unit":"L/min"}`,
		// Ahead of the clock: within the tolerance, and one millisecond beyond it.
		`{"eventId":"ahead","assetId":"X","field":"demand","eventTime":1700003900000,"value":2,"unit":"L/min"}`,
		`{"eventId":"future","assetId":"X","field":"demand","eventTime":1700003900001,"value":2,"unit":"L/min"}`,
		// Several events: a repeated id, one asset twice, and an event that moves the horizon
		// past the others of its batch.
		`{"eventId":"a","assetId":"X","field":"demand","eventTime":1700000700000,"value":1,"unit":"L/min"}` + "\n" +
			`{"eventId":"a","assetId":"Y","field":"demand","eventTime":1700000700001,"value":2,"unit":"L/min"}` + "\n" +
			`{"eventId":"b","assetId":"X","field":"demand","eventTime":1700000700002,"value":3.0004999,"unit":"L/min"}` + "\n" +
			`{"eventId":"c","assetId":"X","field":"demand","eventTime":1700000650000,"value":4,"unit":"L/min"}`,
		`{"eventId":"first","assetId":"P","field":"demand","eventTime":1699999500000,"value":1,"unit":"L/min"}` + "\n" +
			`{"eventId":"jump","assetId":"X","field":"demand","eventTime":1700003600000,"value":2,"unit":"L/min"}` + "\n" +
			`{"eventId":"after","assetId":"Y","field":"demand","eventTime":1700000900000,"value":3,"unit":"L/min"}`,
		// Refused one by one.
		`{"eventId":"","assetId":"X","field":"demand","eventTime":1700000000000,"value":1,"unit":"L/min"}`,
		`{"eventId":"r1","assetId":"nobody","field":"demand","eventTime":1700000000000,"value":1,"unit":"L/min"}`,
		`{"eventId":"r2","assetId":"X","field":"flow","eventTime":1700000000000,"value":1,"unit":"L/min"}`,
		`{"eventId":"r3","assetId":"X","field":"demand","value":1,"unit":"L/min"}`,
		`{"eventId":"r4","assetId":"X","field":"demand","eventTime":1700000000000,"value":-0.5,"unit":"L/min"}`,
		`{"eventId":"r5","assetId":"X","field":"demand","eventTime":1700000000000,"value":1,"unit":"furlongs"}`,
		`{"eventId":"r6","assetId":"X","field":"demand","eventTime":1700000000000,"value":1}`,
		`{"eventId":"r7","assetId":"X","field":"status","eventTime":1700000000000,"value":1.5,"unit":"code"}`,
		`{"eventId":"r8","assetId":"X","field":"demand","eventTime":1700000000000,"value":1,"unit":"L/min","quality":"splendid"}`,
		`{"eventId":"r9","assetId":"X","field":"demand","eventTime":1700000000000,"value":1e7,"unit":"L/min"}`,
		`{"eventId":"r10","assetId":"X","field":"demand","eventTime":1.7000000000005e12,"value":1,"unit":" lpm "}`,
		`{"eventId":"\ud800","assetId":"X","field":"demand","eventTime":1700000000000,"value":1,"unit":"L/min"}`,
		// Not events.
		`{"eventId":"t","assetId":"X","field":"demand","eventTime":"1700000000000","value":1}`,
		`{"eventId":"t","assetId":"X","field":"demand","eventTime":1700000000000,"value":"1.5"}`,
		`{"value":1e999}`, `[]`, `null`, `"x"`, `{`, ``, `{}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var events []engine.SensorEvent
		for _, line := range bytes.Split(data, []byte{'\n'}) {
			e, err := engine.EventFromJSON(line)
			if err != nil {
				var refusal *engine.Error
				if !errors.As(err, &refusal) || refusal.Status != 400 || (refusal.Code != "BAD_EVENT" && refusal.Code != "BAD_JSON") {
					t.Fatalf("%q is refused with %v", line, err)
				}
				continue
			}
			events = append(events, e)
		}
		if len(events) == 0 {
			described := eventLines(data)
			if len(described) == 0 {
				return
			}
			for _, line := range bytes.Split(described, []byte{'\n'}) {
				e, err := engine.EventFromJSON(line)
				if err != nil {
					t.Fatalf("the event %s is refused: %v", line, err)
				}
				events = append(events, e)
			}
		}
		if len(events) > 64 {
			events = events[:64]
		}
		c := fixedClock()
		c.AllowedLatenessMillis = 60_000
		c.DedupeHorizonMillis = 20 * 60_000
		db := plant(t, c)
		o := testkit.NewOracle()
		o.Lateness = c.AllowedLatenessMillis
		o.Horizon = c.DedupeHorizonMillis
		o.Apply(plantOps())
		// The newest event time is t0 + 10 min, the watermark one minute before it.
		ingestBoth(t, db, o, []engine.SensorEvent{
			d("pre-x", "X", t0, 100),
			d("pre-y", "Y", t0+600_000, 50),
			engine.NewEvent("pre-z", "Z", "pressure", t0+590_000, 300, "kPa"),
		}, hourAfter)

		before := db.Current().Token
		rep, err := db.Ingest(events)
		if err != nil {
			t.Fatalf("the batch was refused as a whole: %v", err)
		}
		if len(rep.Outcomes) != len(events) {
			t.Fatalf("%d outcomes for %d events", len(rep.Outcomes), len(events))
		}
		for i, outcome := range rep.Outcomes {
			switch outcome {
			case engine.IngestApplied, engine.IngestCorrection, engine.IngestSuperseded, engine.IngestDuplicate:
			default:
				reason, isRejection := strings.CutPrefix(outcome, engine.IngestRejected+":")
				if !isRejection || !slices.Contains(rejectReasons, reason) {
					t.Fatalf("event %d (%+v) has the outcome %q", i, events[i], outcome)
				}
			}
		}
		if rep.Applied+rep.Corrections+rep.Superseded+rep.Duplicates+rep.Rejected != len(events) {
			t.Fatalf("the counts of %+v do not add up to %d events", rep, len(events))
		}
		after := db.Current()
		eq(t, after.Token, rep.Token, "the token of the report")
		eq(t, after.Watermark, rep.WatermarkMillis, "the watermark of the report")
		want := before
		if rep.Committed {
			want.DataVersion++
		}
		eq(t, want, after.Token, "the versions after the batch")
		isTrue(t, rep.Committed || rep.Applied+rep.Corrections == 0, "readings were applied without a commit: ", rep.Outcomes)
		isTrue(t, !rep.Committed || rep.Applied+rep.Corrections > 0, "a commit without an applied reading: ", rep.Outcomes)
		sumsMatchState(t, after)
		verify(t, db)
		if oracleKnows(events) {
			if oracleSays := o.Ingest(events, hourAfter); !slices.Equal(oracleSays, rep.Outcomes) {
				t.Fatalf("outcomes %v, the oracle says %v", rep.Outcomes, oracleSays)
			}
			testkit.Verify(t, db, o, rand.New(rand.NewSource(1)), 2)
		}
		// The same batch again. What was accepted is remembered, or by now lies before the
		// horizon; what was refused is refused again. Only an event that was a duplicate may do
		// something now: the batch may have moved the horizon past the event whose id it
		// repeated, and then that id is free again.
		held := dump(t, after)
		again, err := db.Ingest(events)
		if err != nil {
			t.Fatalf("the batch was refused as a whole the second time: %v", err)
		}
		for i, first := range rep.Outcomes {
			second := again.Outcomes[i]
			switch {
			case first == engine.IngestDuplicate:
			case strings.HasPrefix(first, engine.IngestRejected):
				isTrue(t, strings.HasPrefix(second, engine.IngestRejected), "event ", i, " was ", first, " and is ", second, " the second time")
			default:
				isTrue(t, second == engine.IngestDuplicate || second == engine.IngestRejected+":too_old", "event ", i, " was ", first, " and is ", second, " the second time")
			}
		}
		if rep.Duplicates == 0 {
			isTrue(t, !again.Committed, "the same batch again made a version: ", again.Outcomes, " (the first time: ", rep.Outcomes, ")")
			eq(t, held, dump(t, db.Current()), "the data after the same batch again")
		}
		sumsMatchState(t, db.Current())
		if oracleKnows(events) {
			if oracleSays := o.Ingest(events, hourAfter); !slices.Equal(oracleSays, again.Outcomes) {
				t.Fatalf("the second time: outcomes %v, the oracle says %v", again.Outcomes, oracleSays)
			}
			testkit.Verify(t, db, o, rand.New(rand.NewSource(2)), 2)
		}
		if !rep.Committed && !again.Committed {
			return
		}
		// What was committed comes back from the log, and from a checkpoint, as it was: the
		// data, the late readings on record, and the memory of ids and event times, which
		// answers the batch a third time as the database that never stopped answers it.
		held = dump(t, db.Current())
		corrections := fmt.Sprint(db.Corrections())
		third := ingest(t, db, events...)
		c.Dir = t.TempDir()
		disk := plant(t, c)
		ingest(t, disk, d("pre-x", "X", t0, 100), d("pre-y", "Y", t0+600_000, 50), engine.NewEvent("pre-z", "Z", "pressure", t0+590_000, 300, "kPa"))
		ingest(t, disk, events...)
		ingest(t, disk, events...)
		closeDB(t, disk)
		disk = open(t, c)
		eq(t, held, dump(t, disk.Current()), "the data after a restart from the log")
		eq(t, corrections, fmt.Sprint(disk.Corrections()), "the corrections after a restart from the log")
		verify(t, disk)
		checkpoint(t, disk)
		closeDB(t, disk)
		disk = open(t, c)
		eq[any](t, int64(0), recovery(t, disk)["replayedRecords"], "records replayed after a checkpoint")
		eq(t, held, dump(t, disk.Current()), "the data after a restart from a checkpoint")
		eq(t, corrections, fmt.Sprint(disk.Corrections()), "the corrections after a restart from a checkpoint")
		if recovered := ingest(t, disk, events...); !slices.Equal(recovered.Outcomes, third.Outcomes) {
			t.Fatalf("the batch a third time: %v after a restart, %v without one", recovered.Outcomes, third.Outcomes)
		}
		eq(t, dump(t, db.Current()), dump(t, disk.Current()), "the data after the batch a third time")
		verify(t, disk)
	})
}

// loadedPlantEvents is a reading for every field that the tests of connection changes look at.
func loadedPlantEvents() []engine.SensorEvent {
	return []engine.SensorEvent{
		d("1", "X", t0, 100), d("2", "Y", t0, 50), d("3", "Z", t0, 40), d("4", "P", t0, 7),
		engine.NewEvent("5", "X", "pressure", t0, 310.5, "kPa"),
		engine.NewEvent("6", "S", "temperature", t0, 18.25, "degC"),
		engine.MissingEvent("7", "Y", "pressure", t0),
	}
}

// opsJSON writes the connection changes that the bytes describe, five bytes each, as a JSON
// array: which operation, on which of a few assets, links and zones, with which values.
// Random bytes are almost never a JSON array of operations; through this form the mutations of
// the fuzzer reach batches that are accepted.
func opsJSON(data []byte) []byte {
	assets := []string{"S", "X", "Y", "Z", "P", "N1", "N2", "N3"}
	links := []string{"sx", "sy", "sz", "sp", "l1", "l2", "l3", "l4"}
	zones := []any{nil, "zone_A", "zone_B", "zone_C"}
	kinds := []string{"equipment", "junction", "supply", "Equipment"}
	heads := []any{0, 400, 0.5, 1e300, nil, -5}
	conductances := []any{1, 10, 0.25, 4.5e-9, nil, 0, -1}
	ops := []map[string]any{}
	for len(data) >= 5 && len(ops) < 24 {
		b := data[:5]
		data = data[5:]
		asset := assets[int(b[1])%len(assets)]
		link := links[int(b[1])%len(links)]
		var op map[string]any
		switch b[0] % 8 {
		case 0:
			op = map[string]any{"op": "add_asset", "id": asset, "kind": kinds[int(b[2])%len(kinds)], "zone": zones[int(b[3])%len(zones)], "head": heads[int(b[4])%len(heads)]}
		case 1:
			op = map[string]any{"op": "remove_asset", "id": asset}
		case 2:
			op = map[string]any{"op": "add_link", "id": link, "from": assets[int(b[2])%len(assets)], "to": assets[int(b[3])%len(assets)], "directed": b[4]&1 != 0, "open": b[4]&2 == 0, "conductance": conductances[int(b[4]/4)%len(conductances)]}
		case 3:
			op = map[string]any{"op": "remove_link", "id": link}
		case 4:
			op = map[string]any{"op": "set_link_open", "id": link, "open": b[2]&1 != 0}
		case 5:
			op = map[string]any{"op": "set_asset_zone", "id": asset, "zone": zones[int(b[2])%len(zones)]}
		case 6:
			op = map[string]any{"op": "set_supply_head", "id": asset, "head": heads[int(b[2])%len(heads)]}
		default:
			op = map[string]any{"op": "set_link_conductance", "id": link, "conductance": conductances[int(b[2])%len(conductances)]}
		}
		ops = append(ops, op)
	}
	out, err := json.Marshal(ops)
	if err != nil {
		panic(err)
	}
	return out
}

// Arbitrary JSON arrays are read as connection changes and applied to a small plant with
// readings. Bytes that are no JSON are read as a description of connection changes instead
// (opsJSON), which is turned into a JSON array and read the same way.
func FuzzTopologyOps(f *testing.F) {
	for _, described := range [][]byte{
		{0, 5, 0, 2, 0, 2, 4, 0, 5, 0},
		{3, 2, 0, 0, 0, 1, 3, 0, 0, 0, 0, 3, 1, 1, 0},
		{2, 4, 1, 2, 5, 2, 5, 2, 3, 1, 4, 0, 0, 0, 0},
		{5, 4, 1, 0, 0, 5, 1, 0, 0, 0, 6, 0, 2, 0, 0, 7, 3, 2, 0, 0},
		{0, 6, 2, 1, 1, 2, 6, 6, 1, 0, 3, 3, 0, 0, 0, 1, 4, 0, 0, 0},
	} {
		f.Add(described)
	}
	for _, seed := range []string{
		`[{"op":"add_asset","id":"N","kind":"equipment","zone":"zone_B","head":0},{"op":"add_link","id":"n","from":"S","to":"N","directed":true,"open":true,"conductance":4.5}]`,
		`[{"op":"remove_link","id":"sz"},{"op":"remove_asset","id":"Z"}]`,
		`[{"op":"remove_link","id":"sx"},{"op":"remove_asset","id":"X"},{"op":"add_asset","id":"X","kind":"junction"}]`,
		`[{"op":"set_asset_zone","id":"P","zone":"zone_A"},{"op":"set_asset_zone","id":"X"}]`,
		`[{"op":"set_link_open","id":"sy","open":false},{"op":"set_link_conductance","id":"sp","conductance":0.25}]`,
		`[{"op":"set_supply_head","id":"S","head":-0.0}]`,
		`[{"op":"add_asset","id":"S2","kind":"SUPPLY","head":1e300},{"op":"add_link","id":"loop","from":"S2","to":"X"},{"op":"add_link","id":"loop2","from":"X","to":"Y","open":false}]`,
		`[{"op":"add_asset","id":"zone_A","kind":"junction","zone":"X"},{"op":"add_asset","id":"é中","kind":"equipment","zone":"😀"}]`,
		`[{"op":"set_link_open","id":"sx","open":true}]`,
		`[{"op":"add_asset","id":"X","kind":"equipment"}]`,
		`[{"op":"remove_asset","id":"S"}]`,
		`[{"op":"add_link","id":"self","from":"X","to":"X"}]`,
		`[{"op":"add_asset","id":"bad\u0001id","kind":"equipment"}]`,
		`[{"op":"add_asset","id":"\ud800","kind":"equipment"}]`,
		`[{"op":"set_supply_head","id":"X","head":1}]`,
		`[{"op":"set_link_conductance","id":"sx","conductance":-1}]`,
		`[{"op":"teleport","id":"X"}]`,
		`[{"op":"add_asset","id":7}]`, `[7]`, `[]`, `null`, `{}`, `[`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var ops []model.Op
		if !json.Valid(data) {
			data = opsJSON(data)
		}
		if err := json.Unmarshal(data, &ops); err != nil {
			// Not an array of operations. It must be said so, as a refusal or by the decoder.
			var refusal *model.Error
			var syntax *json.SyntaxError
			var wrongType *json.UnmarshalTypeError
			if !errors.As(err, &refusal) && !errors.As(err, &syntax) && !errors.As(err, &wrongType) {
				t.Fatalf("%q is refused with %T: %v", data, err, err)
			}
			return
		}
		if len(ops) > 64 {
			return
		}
		db := plant(t, fixedClock())
		ingest(t, db, loadedPlantEvents()...)
		before := db.Current()
		held := dump(t, before)
		rep, err := db.ApplyTopology(ops)
		if err != nil {
			var refusal *model.Error
			if !errors.As(err, &refusal) || refusal.Code == "" {
				t.Fatalf("the batch is refused with %v, which is no refusal of the model", err)
			}
			// A refused batch changes nothing.
			isTrue(t, db.Current() == before, "a refused batch published a snapshot")
			eq(t, held, dump(t, db.Current()), "the data after a refused batch")
			return
		}
		after := db.Current()
		if rep["changed"] != true {
			isTrue(t, after == before, "a batch that changes nothing published a snapshot")
			return
		}
		want := before.Token
		want.TopologyVersion++
		want.LayoutEpoch = after.Token.LayoutEpoch
		eq(t, want, after.Token, "the versions after the batch")
		eq(t, "", after.Layout.Validate(after.Topology), "the layout of the new topology")
		sumsMatchState(t, after)
		verify(t, db)
		held = dump(t, after)
		// Every layout of the new topology is valid and holds the same data.
		for _, p := range layout.Policies() {
			switched, err := db.SwitchLayout(p)
			if err != nil || switched["published"] != true {
				t.Fatalf("switch to %v: %v %v", p, switched, err)
			}
			s := db.Current()
			eq(t, "", s.Layout.Validate(s.Topology), "the layout under ", p)
			sumsMatchState(t, s)
			eq(t, held, dump(t, s), "the data under ", p)
		}
		verify(t, db)
		// What was accepted comes back from the log, and from a checkpoint, as it was.
		c := fixedClock()
		c.Dir = t.TempDir()
		disk := plant(t, c)
		ingest(t, disk, loadedPlantEvents()...)
		apply(t, disk, ops...)
		eq(t, held, dump(t, disk.Current()), "the data of a database with a log")
		closeDB(t, disk)
		disk = open(t, c)
		eq(t, held, dump(t, disk.Current()), "the data after a restart from the log")
		verify(t, disk)
		checkpoint(t, disk)
		closeDB(t, disk)
		disk = open(t, c)
		eq[any](t, int64(0), recovery(t, disk)["replayedRecords"], "records replayed after a checkpoint")
		eq(t, held, dump(t, disk.Current()), "the data after a restart from a checkpoint")
		verify(t, disk)
	})
}

// recoveryHistory is a data directory written by a short fixed history, and what the database
// held after each of its acknowledged commits.
type recoveryHistory struct {
	dir string
	// files holds the names of the files of dir, sorted.
	files []string
	// states holds the data after each commit, the empty database first.
	states []string
}

// recoveryFuzzConfig is the configuration of the fixed history: small segments, so that the
// log after the last checkpoint spans several files.
func recoveryFuzzConfig(dir string) *engine.Config {
	c := fixedClock()
	c.Dir = dir
	c.AllowedLatenessMillis = 60_000
	c.WalSegmentBytes = 700
	return c
}

func writeRecoveryHistory(t testing.TB, dir string) *recoveryHistory {
	t.Helper()
	h := &recoveryHistory{dir: dir}
	db := open(t, recoveryFuzzConfig(dir))
	note := func() {
		h.states = append(h.states, dump(t, db.Current()))
	}
	note()
	commit := func(events ...engine.SensorEvent) {
		t.Helper()
		if rep := ingest(t, db, events...); !rep.Committed {
			t.Fatalf("a batch of the history was not committed: %v", rep.Outcomes)
		}
		note()
	}
	change := func(ops ...model.Op) {
		t.Helper()
		apply(t, db, ops...)
		note()
	}
	change(plantOps()...)
	commit(d("a1", "X", t0, 100), d("a2", "Y", t0, 50), d("a3", "Z", t0, 40))
	commit(d("b1", "P", t0+1000, 7), engine.NewEvent("b2", "X", "pressure", t0+1000, 310.5, "kPa"))
	checkpoint(t, db)
	change(model.SetLinkOpen("sx", false))
	// The stream moves on by ten minutes; the reading for Z after it is a correction.
	commit(d("c1", "Y", t0+600_000, 55))
	commit(d("c2", "Z", t0+120_000, 41), engine.MissingEvent("c3", "X", "pressure", t0+600_000))
	change(model.AddAsset("Q", model.Equipment, "zone_B", 0), model.AddLink("sq", "S", "Q", true, true, 2.5))
	checkpoint(t, db)
	commit(d("d1", "Q", t0+601_000, 9.125), engine.NewEvent("d2", "S", "temperature", t0+601_000, 18.25, "degC"))
	change(model.SetAssetZone("P", "zone_A"))
	commit(d("e1", "X", t0+602_000, 101), d("e2", "P", t0+602_000, 8))
	commit(engine.NewEvent("f1", "Y", "status", t0+603_000, 3, "code"), d("f2", "Q", t0+603_000, 10))
	change(model.RemoveLink("sz"), model.RemoveAsset("Z"))
	commit(d("g1", "X", t0+604_000, 102), d("g2", "Y", t0+604_000, 56))
	change(model.SetSupplyHead("S", 420), model.SetLinkConductance("sy", 12))
	commit(d("h1", "P", t0+605_000, 8.5))
	closeDB(t, db)
	h.files = names(t, dir)
	logs := 0
	for _, name := range h.files {
		if strings.HasPrefix(name, "wal-") {
			logs++
		}
	}
	if logs < 3 || !slices.ContainsFunc(h.files, func(n string) bool { return strings.HasSuffix(n, ".ckpt") }) {
		t.Fatalf("the history must leave several log segments and a checkpoint, it left %v", h.files)
	}
	return h
}

// A data directory written by a short fixed history is damaged in one place: a file is cut at
// an offset, one bit of a file is flipped, or a file is deleted. The database then either does
// not open, or it holds what it held after one of the commits of the history.
func FuzzRecovery(f *testing.F) {
	h := writeRecoveryHistory(f, filepath.Join(f.TempDir(), "history"))
	for file := range h.files {
		info, err := os.Stat(filepath.Join(h.dir, h.files[file]))
		if err != nil {
			f.Fatal(err)
		}
		size := uint32(info.Size())
		f.Add(uint8(file), uint8(2), uint32(0), uint8(0))
		f.Add(uint8(file), uint8(0), uint32(0), uint8(0))
		f.Add(uint8(file), uint8(0), size/2, uint8(0))
		f.Add(uint8(file), uint8(0), size-min(size, 1), uint8(0))
		f.Add(uint8(file), uint8(1), uint32(0), uint8(7))
		f.Add(uint8(file), uint8(1), uint32(5), uint8(0))
		f.Add(uint8(file), uint8(1), size/2, uint8(3))
		f.Add(uint8(file), uint8(1), size-min(size, 1), uint8(1))
	}
	f.Fuzz(func(t *testing.T, file, kind uint8, offset uint32, bit uint8) {
		dir := filepath.Join(t.TempDir(), "d")
		copyDir(t, h.dir, dir)
		name := h.files[int(file)%len(h.files)]
		path := filepath.Join(dir, name)
		data := readFile(t, path)
		var damage string
		switch kind % 3 {
		case 0:
			at := int(offset % uint32(len(data)+1))
			writeFile(t, path, data[:at])
			damage = "cut " + name + " at " + itoa(at) + " of " + itoa(len(data))
		case 1:
			if len(data) == 0 {
				return
			}
			at := int(offset % uint32(len(data)))
			data[at] ^= 1 << (bit % 8)
			writeFile(t, path, data)
			damage = "flipped bit " + itoa(int(bit%8)) + " of byte " + itoa(at) + " of " + name
		default:
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			damage = "deleted " + name
		}
		c := recoveryFuzzConfig(dir)
		db, err := engine.Open(c)
		if err != nil {
			// Refusing to start is an answer. Nothing more is asked of it here.
			return
		}
		closed := false
		defer func() {
			if !closed {
				_ = db.Close()
			}
		}()
		got := dump(t, db.Current())
		at := slices.Index(h.states, got)
		if at < 0 {
			t.Fatalf("%s: the database opened with data it never held:\n%s\nrecovery: %v", damage, got, recovery(t, db))
		}
		sumsMatchState(t, db.Current())
		verify(t, db)
		// The directory it left opens again, to the same data, and takes a commit that is still
		// there after another restart.
		closed = true
		closeDB(t, db)
		db = open(t, c)
		eq(t, got, dump(t, db.Current()), damage, ": the data after a second start")
		if at == 0 {
			// Nothing came back but the empty database.
			apply(t, db, plantOps()...)
		} else {
			// Y is there after every commit of the history.
			outcomes(t, ingest(t, db, d("after-the-damage", "Y", hourAfter, 1.5)), "applied")
		}
		got = dump(t, db.Current())
		verify(t, db)
		closeDB(t, db)
		db = open(t, c)
		eq(t, got, dump(t, db.Current()), damage, ": the data after a commit and a third start")
		verify(t, db)
	})
}
