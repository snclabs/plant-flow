package engine_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/state"
)

// Tests of the small types of the engine core and of the shape of what the HTTP API serves.
// They have no counterpart of their own among the Java tests, which reach these parts through
// the query side and the HTTP API.

func TestAnEventIsReadFromJSONStrictly(t *testing.T) {
	e, err := engine.EventFromJSON([]byte(` {"eventId":"e1","assetId":"X","field":"demand","eventTime":1700000000000,"value":1.5,"unit":"L/min","quality":"uncertain","more":[1,2]} `))
	if err != nil {
		t.Fatal(err)
	}
	isTrue(t, e.EventID == "e1" && e.AssetID == "X" && e.Field == "demand" && e.EventTimeMillis == 1_700_000_000_000 && e.Unit == "L/min", fmt.Sprintf("%+v", e))
	isTrue(t, e.Value != nil && *e.Value == 1.5, "value")
	isTrue(t, e.Quality != nil && *e.Quality == "uncertain", "quality")

	// What is not given, or given as null, is absent: no value, no quality, no time.
	e, err = engine.EventFromJSON([]byte(`{"eventId":"e2","value":null,"quality":null,"unit":null,"eventTime":null}`))
	if err != nil {
		t.Fatal(err)
	}
	isTrue(t, e.Value == nil && e.Quality == nil && e.Unit == "" && e.EventTimeMillis == 0 && e.AssetID == "", fmt.Sprintf("%+v", e))
	// A quality that is given stays apart from one that is not, also when it is empty.
	e, err = engine.EventFromJSON([]byte(`{"quality":""}`))
	isTrue(t, err == nil && e.Quality != nil && *e.Quality == "", "an empty quality")

	// A time written with an exponent or a fraction is taken when it is whole, and stays exact.
	for text, want := range map[string]int64{`1.7e12`: 1_700_000_000_000, `5.0`: 5, `9007199254740993`: 9007199254740993, `-3`: -3} {
		e, err := engine.EventFromJSON([]byte(`{"eventTime":` + text + `}`))
		isTrue(t, err == nil && e.EventTimeMillis == want, "eventTime ", text, ": ", e.EventTimeMillis, " ", err)
	}

	for body, message := range map[string]string{
		`{"eventTime":1.5}`:   "'eventTime' must be a whole number",
		`{"eventTime":"5"}`:   "'eventTime' must be a whole number",
		`{"eventTime":1e300}`: "'eventTime' must be a whole number",
		`{"eventId":5}`:       "'eventId' must be a string",
		`{"assetId":["X"]}`:   "'assetId' must be a string",
		`{"field":true}`:      "'field' must be a string",
		`{"unit":{}}`:         "'unit' must be a string",
		`{"quality":1}`:       "'quality' must be a string",
		`{"value":"1.5"}`:     "'value' must be a number",
		`{"value":false}`:     "'value' must be a number",
		`{"value":1e999}`:     "'value' is a number out of range",
	} {
		_, err := engine.EventFromJSON([]byte(body))
		var refused *engine.Error
		if !errors.As(err, &refused) || refused.Code != "BAD_JSON" || refused.Status != 400 {
			t.Fatalf("%s: %v", body, err)
		}
		eq(t, message, err.Error(), body)
	}
	_, err = engine.EventFromJSON([]byte(`{"value":`))
	eq(t, "BAD_JSON", code(t, err), "half an object")
	for _, body := range []string{`null`, `5`, `"event"`, `[{"eventId":"e"}]`, ``, `true`} {
		_, err := engine.EventFromJSON([]byte(body))
		var refused *engine.Error
		if !errors.As(err, &refused) || refused.Code != "BAD_EVENT" || refused.Status != 400 {
			t.Fatalf("%q: %v", body, err)
		}
		eq(t, "an event must be an object", err.Error(), body)
	}
	// Text is read with every escape of JSON.
	e, err = engine.EventFromJSON([]byte(`{"eventId":"a\"b\\c\/d\be\ff\ng\rh\ti\u00e9\u20AC\ud83d\ude80","assetId":"é€🚀"}`))
	isTrue(t, err == nil && e.EventID == "a\"b\\c/d\be\ff\ng\rh\tié€🚀" && e.AssetID == "é€🚀", fmt.Sprintf("%q %v", e.EventID, err))
	// Half a character is kept as what it is, text that is not valid, for Ingest to refuse.
	for _, half := range []string{`\ud83d`, `\ude80`, `\ud83dx`, `\ud83d\u0041`, `\ud83d\ud83d`} {
		e, err := engine.EventFromJSON([]byte(`{"eventId":"` + half + `"}`))
		isTrue(t, err == nil && !utf8.ValidString(e.EventID), half, ": ", fmt.Sprintf("%q %v", e.EventID, err))
	}
	// It can be used on the elements of a decoded list.
	var list []json.RawMessage
	if err := json.Unmarshal([]byte(`[{"eventId":"a","value":1},{"eventId":"b"}]`), &list); err != nil {
		t.Fatal(err)
	}
	second, err := engine.EventFromJSON(list[1])
	isTrue(t, err == nil && second.EventID == "b", "the second element")
}

func TestEventTimesAreBucketedTowardsNegativeInfinity(t *testing.T) {
	for _, c := range [][3]int64{{0, 60_000, 0}, {59_999, 60_000, 0}, {60_000, 60_000, 1}, {-1, 60_000, -1}, {-60_000, 60_000, -1}, {-60_001, 60_000, -2}, {7, -2, -4}, {-7, -2, 3}} {
		eq(t, c[2], engine.FloorDiv(c[0], c[1]), c[0], " / ", c[1])
	}
}

// The subtree index answers only for the snapshot it describes. If it describes another one
// when a commit comes (which the commits themselves never leave behind), it is built anew.
func TestTheSubtreeIndexIsBuiltAnewWhenItDoesNotDescribeTheSnapshotBeforeACommit(t *testing.T) {
	db := open(t, fixedClock())
	apply(t, db, chain(12)...)
	ingest(t, db, d("e1", "a3", t0, 10))
	engine.ForgetSubtreeIndex(db)
	s := db.Current()
	_, ok := engine.SubtreeFromIndex(db, s, phys(t, s, "a2"))
	isTrue(t, !ok, "an index that describes nothing answered")
	ingest(t, db, d("e2", "a7", t0, 20))
	s = db.Current()
	sub, ok := engine.SubtreeFromIndex(db, s, phys(t, s, "a2"))
	isTrue(t, ok, "the index was not built anew")
	eq(t, 30.0, liters(sub), "the subtree of a2")
	verify(t, db)
}

func TestTheConstructorsOfAnEvent(t *testing.T) {
	e := engine.NewEvent("e", "X", "demand", 5, 1.5, "L/min")
	isTrue(t, *e.Value == 1.5 && *e.Quality == "good" && e.Unit == "L/min" && e.EventTimeMillis == 5, fmt.Sprintf("%+v", e))
	m := engine.MissingEvent("m", "X", "pressure", 6)
	isTrue(t, m.Value == nil && *m.Quality == "missing" && m.Unit == "" && m.Field == "pressure", fmt.Sprintf("%+v", m))
}

func TestAReadingWithoutAValueIsMissingOrBadNeverANumber(t *testing.T) {
	db := plant(t, fixedClock())
	nan := math.NaN()
	rep := ingest(t, db,
		event("m1", "X", "demand", t0, nan, "", ""),          // no quality given: missing
		event("m2", "Y", "demand", t0, nan, "", "bad"),       // bad stays bad
		event("m3", "Z", "pressure", t0, nan, "", "missing"), // any field
		event("m4", "P", "demand", t0, nan, "", "uncertain")) // a quality that needs a value
	outcomes(t, rep, "applied", "applied", "applied", "rejected:missing_value")
	s := db.Current()
	eq(t, state.Missing, s.State.Quality(phys(t, s, "X"), state.Demand), "X")
	eq(t, state.Bad, s.State.Quality(phys(t, s, "Y"), state.Demand), "Y")
	isTrue(t, math.IsNaN(s.State.Value(phys(t, s, "Y"), state.Demand)), "a bad value reads as a number")
	eq(t, "empty", zone(t, db, "zone_A").Quality(), "zone_A")
	// The event time of a reading without a value counts like any other.
	outcomes(t, ingest(t, db, d("older", "X", t0-1, 5), d("newer", "X", t0+1, 5)), "superseded", "applied")
}

func TestUnitsOfEveryField(t *testing.T) {
	for _, c := range []struct {
		field state.Field
		value float64
		unit  string
		want  float64
	}{
		{state.Demand, 7, "L/min", 7}, {state.Demand, 7, "l/min", 7}, {state.Demand, 7, "LPM", 7}, {state.Demand, 7, "lpm", 7},
		{state.Demand, 6, "m3/h", 100}, {state.Demand, 6, "m³/h", 100}, {state.Demand, 2, "L/s", 120}, {state.Demand, 2, "l/s", 120},
		{state.Pressure, 3, "kPa", 3}, {state.Pressure, 250_000, "Pa", 250}, {state.Pressure, 3, "bar", 300}, {state.Pressure, 0.5, "MPa", 500}, {state.Pressure, 1, "psi", 6.894757293168361},
		{state.Temperature, 21, "degC", 21}, {state.Temperature, 21, "C", 21}, {state.Temperature, 21, "°C", 21}, {state.Temperature, 273.15, "K", 0}, {state.Temperature, 212, "degF", 100}, {state.Temperature, 32, "F", 0}, {state.Temperature, 212, "°F", 100},
		{state.Status, 3, "code", 3}, {state.Status, 3, "", 3}, {state.Status, 3, "  ", 3}, {state.Demand, 7, "\tL/min\n", 7},
	} {
		if got := engine.ConvertUnit(c.field, c.value, c.unit); got != c.want {
			t.Errorf("%v %q as %s: %v, want %v", c.value, c.unit, c.field.Label(), got, c.want)
		}
	}
	for _, c := range []struct {
		field state.Field
		unit  string
	}{
		{state.Demand, ""}, {state.Pressure, ""}, {state.Temperature, ""}, {state.Demand, "kPa"}, {state.Pressure, "L/min"}, {state.Temperature, "kPa"},
		{state.Status, "kPa"}, {state.Demand, "LPm"}, {state.Pressure, "KPA"}, {state.Temperature, "k"}, {state.Demand, "L / min"},
	} {
		if got := engine.ConvertUnit(c.field, 1, c.unit); !math.IsNaN(got) {
			t.Errorf("%q as %s: %v, want no value", c.unit, c.field.Label(), got)
		}
	}
}

func TestTheSnapshotTokenNamesItsVersions(t *testing.T) {
	tok := engine.SnapshotToken{TopologyVersion: 3, DataVersion: 12, LayoutEpoch: 7}
	eq(t, "V12", tok.Snapshot(), "snapshot")
	eq(t, "T3", tok.Topology(), "topology")
	eq(t, "E7", tok.Layout(), "layout")
	eq(t, "SnapshotToken[topologyVersion=3, dataVersion=12, layoutEpoch=7]", tok.String(), "text")
	isTrue(t, tok.SameData(engine.SnapshotToken{TopologyVersion: 3, DataVersion: 12, LayoutEpoch: 99}), "another epoch is the same data")
	isTrue(t, !tok.SameData(engine.SnapshotToken{TopologyVersion: 4, DataVersion: 12, LayoutEpoch: 7}), "another topology is other data")
	isTrue(t, !tok.SameData(engine.SnapshotToken{TopologyVersion: 3, DataVersion: 13, LayoutEpoch: 7}), "another data version is other data")
	isTrue(t, reflect.DeepEqual(tok.ToMap(), map[string]any{"topologyVersion": int64(3), "dataVersion": int64(12), "layoutEpoch": int64(7)}), tok.ToMap())
}

func TestTheSettingsAreCheckedAndCopied(t *testing.T) {
	if err := engine.NewConfig().Validate(); err != nil {
		t.Fatalf("the defaults are refused: %v", err)
	}
	c := engine.NewConfig()
	eq(t, 512, c.BlockNodes, "blockNodes")
	eq(t, layout.DFS, c.Policy, "policy")
	eq(t, int64(1), c.Seed, "seed")
	eq(t, 64, c.Retention, "retention")
	eq(t, int64(5*60_000), c.AllowedLatenessMillis, "allowedLatenessMillis")
	eq(t, int64(24*3600_000), c.DedupeHorizonMillis, "dedupeHorizonMillis")
	eq(t, int64(5*60_000), c.MaxFutureMillis, "maxFutureMillis")
	eq(t, 1_000_000, c.MaxDedupeIds, "maxDedupeIds")
	eq(t, true, c.SyncWal, "syncWal")
	eq(t, 64, c.VerifyEvery, "verifyEvery")
	eq(t, 0, c.CheckpointEveryRecords, "checkpointEveryRecords")
	eq(t, int64(0), c.CheckpointEveryBytes, "checkpointEveryBytes")
	eq(t, int64(64*1024*1024), c.WalSegmentBytes, "walSegmentBytes")
	eq(t, 1024, c.MaxScenarios, "maxScenarios")
	eq(t, int64(256*1024*1024), c.MaxTileBytes, "maxTileBytes")
	eq(t, 8, c.DenseMinLanes, "denseMinLanes")
	eq(t, 200, c.WarmStartIterations, "warmStartIterations")
	eq(t, int64(60_000), c.SolveTimeLimitMillis, "solveTimeLimitMillis")
	eq(t, int64(1024*1024*1024), c.MaxScenarioBytes, "maxScenarioBytes")
	eq(t, 100_000, c.MaxEventsPerBatch, "maxEventsPerBatch")
	eq(t, 10_000, c.MaxCorrections, "maxCorrections")
	isTrue(t, c.Dir == "" && c.WalFaults == nil && c.BeforeSolve == nil && c.Clock != nil, "the rest of the defaults")
	isTrue(t, c.Clock() > 1_600_000_000_000, "the default clock is not in milliseconds")

	for name, wrong := range map[string]func(c *engine.Config){
		"blockNodes 0":              func(c *engine.Config) { c.BlockNodes = 0 },
		"blockNodes -8":             func(c *engine.Config) { c.BlockNodes = -8 },
		"blockNodes 12":             func(c *engine.Config) { c.BlockNodes = 12 },
		"blockNodes 2^31":           func(c *engine.Config) { c.BlockNodes = 1 << 31 },
		"retention 0":               func(c *engine.Config) { c.Retention = 0 },
		"allowedLateness -1":        func(c *engine.Config) { c.AllowedLatenessMillis = -1 },
		"horizon below lateness":    func(c *engine.Config) { c.DedupeHorizonMillis = c.AllowedLatenessMillis - 1 },
		"policy 99":                 func(c *engine.Config) { c.Policy = layout.Policy(99) },
		"maxFuture -1":              func(c *engine.Config) { c.MaxFutureMillis = -1 },
		"maxDedupeIds 0":            func(c *engine.Config) { c.MaxDedupeIds = 0 },
		"maxEventsPerBatch 0":       func(c *engine.Config) { c.MaxEventsPerBatch = 0 },
		"maxCorrections -1":         func(c *engine.Config) { c.MaxCorrections = -1 },
		"maxScenarios -1":           func(c *engine.Config) { c.MaxScenarios = -1 },
		"verifyEvery -1":            func(c *engine.Config) { c.VerifyEvery = -1 },
		"checkpointEveryRecords -1": func(c *engine.Config) { c.CheckpointEveryRecords = -1 },
		"checkpointEveryBytes -1":   func(c *engine.Config) { c.CheckpointEveryBytes = -1 },
		"walSegmentBytes 0":         func(c *engine.Config) { c.WalSegmentBytes = 0 },
		"maxTileBytes 0":            func(c *engine.Config) { c.MaxTileBytes = 0 },
		"denseMinLanes 0":           func(c *engine.Config) { c.DenseMinLanes = 0 },
		"warmStartIterations -1":    func(c *engine.Config) { c.WarmStartIterations = -1 },
		"no clock":                  func(c *engine.Config) { c.Clock = nil },
	} {
		c := engine.NewConfig()
		wrong(c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s was accepted", name)
		}
		if db, err := engine.Open(c); err == nil {
			_ = db.Close()
			t.Errorf("a database was opened with %s", name)
		}
	}
	// What Java accepted is accepted: the smallest values of each setting.
	low := engine.NewConfig()
	low.BlockNodes, low.Retention, low.AllowedLatenessMillis, low.DedupeHorizonMillis, low.MaxFutureMillis = 1, 1, 0, 0, 0
	low.MaxDedupeIds, low.MaxEventsPerBatch, low.MaxCorrections, low.MaxScenarios, low.VerifyEvery = 1, 1, 0, 0, 0
	low.WalSegmentBytes, low.MaxTileBytes, low.DenseMinLanes, low.WarmStartIterations = 1, 1, 1, 0
	low.SolveTimeLimitMillis, low.MaxScenarioBytes = 0, 0
	if err := low.Validate(); err != nil {
		t.Fatalf("the smallest settings are refused: %v", err)
	}

	// The database works on a copy: a later change of the settings does not reach it.
	c = fixedClock()
	c.MaxEventsPerBatch = 2
	db := plant(t, c)
	c.MaxEventsPerBatch = 1
	c.Clock = nil
	outcomes(t, ingest(t, db, d("a", "X", t0, 1), d("b", "Y", t0, 1)), "applied", "applied")
	eq(t, 2, db.Config().MaxEventsPerBatch, "the setting of the database")
	copied := db.Config().Copy()
	copied.Retention = 1
	isTrue(t, db.Config().Retention != 1, "Copy returned the settings themselves")
}

func TestTheAccessLogCountsByStableIDs(t *testing.T) {
	a := engine.NewAccessLog()
	a.AggZone("z1")
	a.AggZone("z1")
	a.Subtree("J1")
	a.TraceAsset("X")
	a.TraceZone("z2")
	if err := a.Record("agg_zone", "z3", 10); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"subtree_sum", "trace_asset", "trace_zone"} {
		if err := a.Record(kind, "k", 2); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Record("scan", "k", 1); err == nil || err.Error() != "unknown access kind scan" {
		t.Fatalf("an unknown kind: %v", err)
	}
	eq(t, int64(21), a.Total(), "total")
	a.ServedWithoutScan()
	a.ServedWithoutScan()
	eq(t, int64(2), a.Served(), "served")
	eq(t, int64(21), a.Total(), "an operation that was served is not part of the workload")
	isTrue(t, reflect.DeepEqual(a.ToMap(), map[string]any{"total": int64(21), "servedWithoutScan": int64(2), "aggZoneKeys": 2, "subtreeKeys": 2, "traceKeys": 4}), a.ToMap())
	// The number of keys is bounded; what is counted for known keys still counts.
	for i := 0; i < engine.MaxAccessKeys+50; i++ {
		a.AggZone(fmt.Sprint("zone-", i))
	}
	eq[any](t, engine.MaxAccessKeys, a.ToMap()["aggZoneKeys"], "keys")
	eq(t, int64(21+engine.MaxAccessKeys-2), a.Total(), "total")
	a.AggZone("z1")
	eq(t, int64(21+engine.MaxAccessKeys-1), a.Total(), "total")
	a.Clear()
	isTrue(t, reflect.DeepEqual(a.ToMap(), map[string]any{"total": int64(0), "servedWithoutScan": int64(0), "aggZoneKeys": 0, "subtreeKeys": 0, "traceKeys": 0}), a.ToMap())
}

// The access log weighs the zones for the access-weighted layout: the zone that was asked for
// most often comes first in memory.
func TestTheAccessWeightedLayoutFollowsTheAccessLog(t *testing.T) {
	db := plant(t, checkConfig())
	isTrue(t, db.AccessLog() != nil && db.AccessLog().Total() == 0, "the access log of a new database")
	first := func() string {
		t.Helper()
		if _, err := db.SwitchLayout(layout.AccessWeighted); err != nil {
			t.Fatal(err)
		}
		s := db.Current()
		eq(t, layout.AccessWeighted, s.Layout.Policy, "policy")
		name, _ := s.Topology.ZoneName(s.Layout.Slot[0])
		return name
	}
	if err := db.AccessLog().Record("agg_zone", "zone_B", 50); err != nil {
		t.Fatal(err)
	}
	db.AccessLog().AggZone("zone_A")
	eq(t, "zone_B", first(), "the hottest zone")
	// Traces count as well as aggregates.
	if err := db.AccessLog().Record("trace_zone", "zone_A", 100); err != nil {
		t.Fatal(err)
	}
	eq(t, "zone_A", first(), "the hottest zone")
	// A structural change keeps the policy that was switched to.
	apply(t, db, model.AddAsset("Q", model.Equipment, "zone_B", 0))
	eq(t, layout.AccessWeighted, db.Current().Layout.Policy, "policy after a structural change")
	eq(t, layout.AccessWeighted, db.ActivePolicy(), "active policy")
}

func TestTheDescriptionHasTheShapeTheAPIServes(t *testing.T) {
	dir := t.TempDir()
	c := fixedClock()
	c.Dir = dir
	db := plant(t, c)
	m := db.Describe()
	keys := func(m map[string]any) []string {
		out := make([]string, 0, len(m))
		for k := range m {
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}
	want := []string{"accessLog", "assets", "blockNodes", "health", "layout", "links", "persistent", "policy", "recovery", "retainedVersions", "scenarioBytes", "scenarios", "snapshot", "stats", "topology", "verifiedTree", "watermark", "zones"}
	if got := keys(m); !slices.Equal(got, want) {
		t.Fatalf("keys: %v", got)
	}
	isTrue(t, reflect.DeepEqual(map[string]any{
		"snapshot": m["snapshot"], "topology": m["topology"], "policy": m["policy"], "assets": m["assets"], "links": m["links"], "zones": m["zones"],
		"blockNodes": m["blockNodes"], "verifiedTree": m["verifiedTree"], "watermark": m["watermark"], "persistent": m["persistent"],
		"scenarios": m["scenarios"], "scenarioBytes": m["scenarioBytes"], "retainedVersions": m["retainedVersions"],
	}, map[string]any{
		"snapshot": "V0", "topology": "T1", "policy": "dfs", "assets": 5, "links": 4, "zones": 2,
		"blockNodes": 8, "verifiedTree": true, "watermark": nil, "persistent": true,
		"scenarios": 0, "scenarioBytes": int64(0), "retainedVersions": 2,
	}), m)
	eq[any](t, db.Current().Token.Layout(), m["layout"], "layout")
	stats := m["stats"].(map[string]any)
	if got := keys(stats); !slices.Equal(got, []string{"checkpointFailures", "checkpoints", "dataCommits", "dedupeEvicted", "epochsReclaimed", "eventsApplied", "eventsCorrection", "eventsDuplicate", "eventsRejected", "eventsSuperseded", "incrementalMismatch", "incrementalVerified", "layoutSwitchAborts", "layoutSwitches", "topologyCommits"}) {
		t.Fatalf("stats: %v", got)
	}
	for k, v := range stats {
		if _, ok := v.(int64); !ok {
			t.Fatalf("stats.%s is a %T", k, v)
		}
	}
	isTrue(t, reflect.DeepEqual(m["health"], map[string]any{"acceptingCommits": true, "stopped": nil, "logFailure": nil, "lastCheckpointError": nil, "lastIntegrityEvent": nil}), m["health"])
	isTrue(t, reflect.DeepEqual(m["recovery"], map[string]any{"checkpointLsn": int64(0), "checkpointLoaded": false, "replayedRecords": int64(0), "tornBytesDropped": int64(0), "badCheckpointsSkipped": 0, "damagedOldSegments": 0}), m["recovery"])
	isTrue(t, reflect.DeepEqual(m["accessLog"], map[string]any{"total": int64(0), "servedWithoutScan": int64(0), "aggZoneKeys": 0, "subtreeKeys": 0, "traceKeys": 0}), m["accessLog"])
	// It is a description, not the database: changing it changes nothing.
	m["recovery"].(map[string]any)["replayedRecords"] = int64(99)
	eq[any](t, int64(0), recovery(t, db)["replayedRecords"], "replayed records")

	// It goes through encoding/json as it is.
	ingest(t, db, d("e1", "X", t0, 100), d("e2", "X", t0-1, 1), d("e1", "Y", t0, 1), d("e3", "nobody", t0, 1))
	apply(t, db, model.AddLink("loop", "X", "Y", false, true, 1))
	text, err := json.Marshal(db.Describe())
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{`"snapshot":"V1"`, `"topology":"T2"`, `"verifiedTree":false`, `"treeReason":"`, `"watermark":1699999700000`, `"dataCommits":1`, `"topologyCommits":2`, `"eventsApplied":1`, `"eventsSuperseded":1`, `"eventsDuplicate":1`, `"eventsRejected":1`, `"stopped":null`, `"retainedVersions":4`} {
		isTrue(t, strings.Contains(string(text), part), "the description lacks ", part, ": ", string(text))
	}
	closeDB(t, db)
	db = open(t, c)
	rec := recovery(t, db)
	eq[any](t, int64(3), rec["replayedRecords"], "replayed records")
	eq[any](t, false, rec["checkpointLoaded"], "checkpoint loaded")
	mustCheckpoint(t, db)
	closeDB(t, db)
	db = open(t, c)
	rec = recovery(t, db)
	eq[any](t, int64(3), rec["checkpointLsn"], "checkpoint LSN")
	eq[any](t, true, rec["checkpointLoaded"], "checkpoint loaded")
	eq[any](t, int64(0), rec["replayedRecords"], "replayed records")
}

func TestTheReportsHaveTheShapeTheAPIServes(t *testing.T) {
	db := plant(t, fixedClock())
	rep := ingest(t, db, d("e1", "X", t0, 100), d("e1", "Y", t0, 1), d("e3", "nobody", t0, 1))
	isTrue(t, reflect.DeepEqual(rep.ToMap(), map[string]any{
		"committed": true, "snapshot": "V1", "topology": "T1", "layout": db.Current().Token.Layout(),
		"applied": 1, "corrections": 0, "superseded": 0, "duplicates": 1, "rejected": 1,
		"watermark": t0 - 5*60_000, "outcomes": []string{"applied", "duplicate", "rejected:unknown_asset"},
	}), rep.ToMap())
	// Before the first reading there is no watermark, and that is null, not a number.
	fresh := plant(t, fixedClock())
	none := ingest(t, fresh, d("x", "nobody", t0, 1))
	isTrue(t, !none.Committed && none.WatermarkMillis == engine.NoWatermark && none.ToMap()["watermark"] == nil, none.ToMap())
	eq(t, engine.NoWatermark, fresh.Current().Watermark, "watermark of a database without readings")

	isTrue(t, reflect.DeepEqual(db.Versions(), []map[string]any{
		{"snapshot": "V0", "topology": "T0", "layout": "E1", "committedAt": hourAfter},
		{"snapshot": "V0", "topology": "T1", "layout": "E2", "committedAt": hourAfter},
		{"snapshot": "V1", "topology": "T1", "layout": "E2", "committedAt": hourAfter},
	}), db.Versions())
	isTrue(t, reflect.DeepEqual(db.Epochs(), []map[string]any{
		{"epoch": "E1", "policy": "dfs", "state": "retired", "pins": int64(0)},
		{"epoch": "E2", "policy": "dfs", "state": "active", "pins": int64(0)},
	}), db.Epochs())
	rep2, err := db.SwitchLayout(layout.BFS)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"buildNanos", "remapNanos", "totalNanos"} {
		if _, ok := rep2[key].(int64); !ok {
			t.Fatalf("%s is a %T", key, rep2[key])
		}
		delete(rep2, key)
	}
	isTrue(t, reflect.DeepEqual(rep2, map[string]any{"published": true, "policy": "bfs", "layout": "E3", "previous": "E2"}), rep2)
	eq(t, 0, len(db.Corrections()), "corrections")
	isTrue(t, db.Corrections() != nil, "no corrections is an empty list, not null")
}

// Snapshots that differ in state only share what is derived from topology and layout.
func TestComponentsAreDerivedOncePerTopologyAndLayout(t *testing.T) {
	db := plant(t, checkConfig())
	apply(t, db, model.SetLinkOpen("sx", false))
	s1 := db.Current()
	c1 := engine.Components(s1)
	isTrue(t, c1[phys(t, s1, "X")] != c1[phys(t, s1, "S")] && c1[phys(t, s1, "Y")] == c1[phys(t, s1, "Z")], "components: ", c1)
	ingest(t, db, d("e1", "X", t0, 1))
	s2 := db.Current()
	isTrue(t, s1 != s2 && &engine.Components(s2)[0] == &c1[0], "a data commit computed the components again")
	apply(t, db, model.SetLinkOpen("sx", true))
	s3 := db.Current()
	c3 := engine.Components(s3)
	isTrue(t, c3[phys(t, s3, "X")] == c3[phys(t, s3, "S")], "components after the link was opened: ", c3)
	isTrue(t, c1[phys(t, s1, "X")] != c1[phys(t, s1, "S")], "the components of the older snapshot changed")
}
