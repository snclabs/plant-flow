package engine_test

import (
	"errors"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/state"
)

// Tests of four defects of the query side that the Java version has too: they were found when
// it was ported, and are fixed in the Go version only.

// noPinsNoScenarios fails the test when the database still holds a scenario or a pin.
func noPinsNoScenarios(t testing.TB, db *engine.DB) {
	t.Helper()
	eq[any](t, 0, db.Describe()["scenarios"], "scenarios")
	eq(t, 0, len(list(t, db.Queries().ShowScenarios().Get("value"))), "scenarios listed")
	eq[any](t, int64(0), db.Describe()["scenarioBytes"], "bytes held by scenarios")
	for _, e := range db.Epochs() {
		eq[any](t, int64(0), e["pins"], "a pin was left on ", e)
	}
}

// A scenario pins its base, and Close is what releases the pins of all scenarios. A fork after
// Close would hold its pin for good, so it is refused the way a commit is.
func TestAForkOnAClosedDatabaseIsRefusedAndLeavesNoPin(t *testing.T) {
	db := loaded(t, checkConfig())
	q := db.Queries()
	fork(t, db, "before")
	closeDB(t, db)
	_, err := q.Fork("late", nil)
	eq(t, "CLOSED", code(t, err), "a fork after close")
	var refusal *engine.Error
	errors.As(err, &refusal)
	eq(t, 503, refusal.Status, "status")
	// It is the refusal every other operation gives after Close.
	_, ingestErr := db.Ingest([]engine.SensorEvent{d("x", "X", t0+1, 1)})
	var ingestRefusal *engine.Error
	if !errors.As(ingestErr, &ingestRefusal) || *ingestRefusal != *refusal {
		t.Fatalf("a fork is refused with %+v, an ingest with %v", *refusal, ingestErr)
	}
	// Of a retained version too, and whatever else is wrong with the request.
	eq(t, "CLOSED", refused(t)(q.Fork("late", ver(1))), "a fork of a version after close")
	eq(t, "CLOSED", refused(t)(q.Fork("before", nil)), "a fork under a name that was in use")
	eq(t, "BAD_SCENARIO_NAME", refused(t)(q.Fork("", nil)), "a fork without a name")
	eq(t, "UNKNOWN_SCENARIO", refused(t)(q.Patch("late", []engine.Patch{engine.PatchValue("X", state.Demand, 1)})), "the refused scenario")
	noPinsNoScenarios(t, db)
}

// Forks that race with Close are either dropped by it or refused: none is left behind.
func TestForksThatRaceWithCloseLeaveNoScenarioAndNoPin(t *testing.T) {
	for round := 0; round < 20; round++ {
		c := checkConfig()
		// The forks go on until the database is closed; the limit must not stop them first.
		c.MaxScenarios = 1 << 30
		db := loaded(t, c)
		q := db.Queries()
		var forked, closedRefusals atomic.Int64
		var bodies []func() error
		for g := 0; g < 6; g++ {
			bodies = append(bodies, func() error {
				for n := 0; ; n++ {
					_, err := q.Fork("g"+itoa(g)+"_"+itoa(n), nil)
					if err == nil {
						forked.Add(1)
						continue
					}
					var refusal *engine.Error
					if !errors.As(err, &refusal) || refusal.Code != "CLOSED" {
						return err
					}
					closedRefusals.Add(1)
					return nil
				}
			})
		}
		bodies = append(bodies, func() error {
			// Let some forks through first.
			for forked.Load() < 20 {
				runtime.Gosched()
			}
			return db.Close()
		})
		if err := together(bodies...); err != nil {
			t.Fatal(err)
		}
		eq(t, int64(6), closedRefusals.Load(), "forks refused because the database was closed")
		noPinsNoScenarios(t, db)
	}
}

// The compiler takes the work since the previous compilation from the growth of the access
// log. After Clear the log starts again from nothing: what was logged since is the whole log,
// not the log minus a mark taken before it was cleared.
func TestAfterTheAccessLogWasClearedTheExpectedRepetitionsAreWhatWasLoggedSince(t *testing.T) {
	db := loadedNet(t, treeNet(600, 3, 6, 4), layout.Random, 16)
	o := nothingApplied()
	o.Lambda = 0
	o.Measurer = byPolicy(timing(1000, 1000), timing(10, 10))
	expectedReps := func(rep *engine.OrderedMap) any {
		t.Helper()
		return om(t, rep.Get("measurement")).Get("expectedRepetitions")
	}
	record(t, db, "agg_zone", "zone_1", 700)
	eq(t, any(int64(700)), expectedReps(compile(t, db, o)), "the first compilation")
	// Cleared, and less logged since than the mark of the previous compilation.
	db.AccessLog().Clear()
	record(t, db, "agg_zone", "zone_1", 30)
	eq(t, any(int64(30)), expectedReps(compile(t, db, o)), "after a clear, below the old mark")
	// Cleared, and more logged since than the mark: still all of it, not the difference.
	db.AccessLog().Clear()
	record(t, db, "agg_zone", "zone_2", 50)
	eq(t, any(int64(50)), expectedReps(compile(t, db, o)), "after a clear, above the old mark")
	// Without a clear it is the growth, as before.
	record(t, db, "agg_zone", "zone_2", 5)
	eq(t, any(int64(5)), expectedReps(compile(t, db, o)), "without a clear")
	eq(t, any(int64(0)), expectedReps(compile(t, db, o)), "with nothing logged since")
	// A compilation that finds the log empty leaves the mark alone; the next one counts from
	// the clear all the same.
	db.AccessLog().Clear()
	reasons(t, compile(t, db, o), "no_access_log")
	record(t, db, "agg_zone", "zone_1", 55)
	eq(t, any(int64(55)), expectedReps(compile(t, db, o)), "after a clear and an empty compilation")
	// A number given by the caller is taken as it is.
	o.ExpectedRepetitions = reps(9)
	eq(t, any(int64(9)), expectedReps(compile(t, db, o)), "given by the caller")
}

// A batch over all scenarios lists the scenarios first and locks them afterwards. One that is
// dropped in between is gone: it must not be answered for.
func TestAScenarioDroppedAfterABatchListedItIsNotInTheResult(t *testing.T) {
	for _, mode := range []string{"sparse", "dense", ""} {
		c := checkConfig()
		c.DenseMinLanes = 2
		db := loaded(t, c)
		q := db.Queries()
		for _, name := range []string{"a", "b", "c"} {
			fork(t, db, name)
		}
		patch(t, db, "a", engine.PatchValue("X", state.Demand, 1))
		patch(t, db, "b", engine.PatchValue("X", state.Demand, 2))
		patch(t, db, "c", engine.PatchValue("X", state.Demand, 3))
		batch := func() (map[string]any, *engine.QueryResult) {
			t.Helper()
			r := res(t)(q.AggZoneAllScenarios("zone_A", "cooling_demand", mode))
			return plain(t, r.ToMap()["value"]), r
		}
		lanes := func(value map[string]any) []string {
			names := make([]string, 0, len(value))
			for name := range value {
				names = append(names, name)
			}
			slices.Sort(names)
			return names
		}
		value, _ := batch()
		isTrue(t, slices.Equal(lanes(value), []string{"a", "b", "c"}), "mode ", mode, ": lanes ", lanes(value))
		// b is dropped between the listing and the locks.
		engine.SetAfterListScenarios(db, func() {
			engine.SetAfterListScenarios(db, nil)
			res(t)(q.Drop("b"))
		})
		value, r := batch()
		isTrue(t, slices.Equal(lanes(value), []string{"a", "c"}), "mode ", mode, ": lanes after the drop ", lanes(value))
		eq(t, any(2), r.Detail().Get("scenarios"), "mode ", mode, ": scenarios")
		eq(t, any(91.0), plain(t, value["a"])["value"], "mode ", mode, ": lane a")
		eq(t, any(93.0), plain(t, value["c"])["value"], "mode ", mode, ": lane c")
		// All of them are dropped in between: the batch has no lane, and no tile is built.
		engine.SetAfterListScenarios(db, func() {
			engine.SetAfterListScenarios(db, nil)
			res(t)(q.Drop("a"))
			res(t)(q.Drop("c"))
		})
		value, r = batch()
		eq(t, 0, len(value), "mode ", mode, ": lanes after all were dropped")
		eq(t, any(0), r.Detail().Get("scenarios"), "mode ", mode, ": scenarios")
		eq(t, any(0), r.Detail().Get("denseTiles"), "mode ", mode, ": tiles")
		eq(t, "valid", r.Str("status"), "mode ", mode, ": status")
		noPinsNoScenarios(t, db)
	}
}

// ZONE and ASSET say which of the two a name stands for. The words are keywords: they are read
// in any case, and a word that is neither is a mistake, not an asset.
func TestTheStartKindOfATraceIsReadInAnyCaseAndAnUnknownOneIsRefused(t *testing.T) {
	db := plant(t, checkConfig())
	q := db.Queries()
	// zone_A is a zone of three and, from now on, also an asset joined to nothing.
	apply(t, db, model.AddAsset("zone_A", model.Junction, "", 0))
	fork(t, db, "s")
	for _, kind := range []string{"zone", "ZONE", "Zone", "zOnE"} {
		eq(t, any(5), res(t)(q.Trace("zone_A", kind, "", nil)).Get("value"), "trace with kind ", kind)
		eq(t, any(5), res(t)(q.TraceScenario("s", "zone_A", kind, "")).Get("value"), "scenario trace with kind ", kind)
		eq(t, any(5), res(t)(q.ExplainTrace("zone_A", kind, "", nil)).Detail().Get("assets"), "explained trace with kind ", kind)
		eq(t, "UNKNOWN_ZONE", refused(t)(q.Trace("X", kind, "", nil)), "an asset traced as a zone with kind ", kind)
	}
	for _, kind := range []string{"asset", "ASSET", "Asset", "aSSeT"} {
		eq(t, any(1), res(t)(q.Trace("zone_A", kind, "", nil)).Get("value"), "trace with kind ", kind)
		eq(t, any(1), res(t)(q.TraceScenario("s", "zone_A", kind, "")).Get("value"), "scenario trace with kind ", kind)
		eq(t, any(1), res(t)(q.ExplainTrace("zone_A", kind, "", nil)).Detail().Get("assets"), "explained trace with kind ", kind)
		eq(t, "UNKNOWN_ASSET", refused(t)(q.Trace("zone_B", kind, "", nil)), "a zone traced as an asset with kind ", kind)
	}
	// Without a kind it is whichever exists, as before.
	eq(t, any(5), res(t)(q.Trace("zone_B", "", "", nil)).Get("value"), "a zone without a kind")
	eq(t, any(5), res(t)(q.Trace("X", "", "", nil)).Get("value"), "an asset without a kind")
	eq(t, "AMBIGUOUS_START", refused(t)(q.Trace("zone_A", "", "", nil)), "a name that is both")
	// Any other word is refused, whatever the name is; only the letters A to Z have two cases.
	for _, kind := range []string{"zones", "assets", "node", " zone", "zone ", "ZONE\n", "aſſet", "Kind", "z", "0"} {
		for _, from := range []string{"zone_A", "zone_B", "X", "nothing"} {
			_, err := q.Trace(from, kind, "", nil)
			eq(t, "BAD_START_KIND", code(t, err), "trace of ", from, " with kind ", kind)
			var refusal *engine.Error
			errors.As(err, &refusal)
			eq(t, 400, refusal.Status, "status")
			eq(t, "BAD_START_KIND", refused(t)(q.TraceScenario("s", from, kind, "")), "scenario trace of ", from, " with kind ", kind)
			eq(t, "BAD_START_KIND", refused(t)(q.ExplainTrace(from, kind, "", nil)), "explained trace of ", from, " with kind ", kind)
		}
	}
	// The kind is checked before anything is looked up, the direction before the kind.
	eq(t, "BAD_START_KIND", refused(t)(q.Trace("X", "node", "", ver(99))), "a bad kind and a version that is not retained")
	eq(t, "BAD_START_KIND", refused(t)(q.TraceScenario("nobody", "X", "node", "")), "a bad kind and a scenario that does not exist")
	eq(t, "BAD_DIRECTION", refused(t)(q.Trace("X", "node", "sideways", nil)), "a bad kind and a bad direction")
	// A refused trace is not logged as work on the layout.
	before := db.AccessLog().Total()
	refused(t)(q.Trace("X", "node", "", nil))
	eq(t, before, db.AccessLog().Total(), "the access log after a refused trace")
}
