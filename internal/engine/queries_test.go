package engine_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/state"
)

// The query-level part of the tests whose core part is in ingest_test.go,
// topologycommit_test.go, regression_test.go, durability_test.go, layoutswitch_test.go and
// concurrency_test.go: where those read a fact from the snapshot, these ask the query side, as
// the Java tests did. A test that has a core part of the same Java name carries "Queries" in
// front of it.

// --------------------------------------------------------------- IngestTest ---

func TestQueriesABatchIsOneNewVersionWithTheResultContract(t *testing.T) {
	db := plant(t, fixedClock())
	ingest(t, db, d("e1", "X", t0, 100), d("e2", "Y", t0, 50), d("e3", "Z", t0, 40))
	r := res(t)(db.Queries().AggZone("zone_A", "cooling_demand", nil))
	eq(t, 190.0, r.Num("value"))
	eq(t, "L/min", r.Str("unit"))
	eq(t, "complete", r.Str("quality"))
	eq(t, "valid", r.Str("status"))
	eq(t, "V1", r.Str("snapshot"))
	eq(t, "T1", r.Str("topology"))
	isTrue(t, strings.HasPrefix(r.Str("layout"), "E"), r.Str("layout"))
	eq(t, "observed", r.Str("inputs"))
	isTrue(t, !r.Stale(), "the latest version is called stale")
	eq(t, any(t0+3600_000), r.Get("computedAt"))
	eq(t, any(3), r.Detail().Get("usable"))
	eq(t, any("zone_sum_cache"), r.Detail().Get("source"))
}

func TestQueriesAMissingReadingIsNeverTurnedIntoZero(t *testing.T) {
	db := plant(t, fixedClock())
	q := db.Queries()
	agg := func() *engine.QueryResult {
		t.Helper()
		return res(t)(q.AggZone("zone_A", "cooling_demand", nil))
	}
	// Nothing reported yet: the sum has no value at all.
	empty := agg()
	isTrue(t, empty.Has("value") && empty.Get("value") == nil, "an empty sum has a value")
	isTrue(t, math.IsNaN(empty.Num("value")), "an empty sum has a number")
	eq(t, "empty", empty.Str("quality"))
	ingest(t, db, d("e1", "X", t0, 100), d("e2", "Y", t0, 50))
	partial := agg()
	eq(t, 150.0, partial.Num("value"))
	eq(t, "partial", partial.Str("quality"))
	eq(t, any(1), partial.Detail().Get("missing"))
	ingest(t, db, d("e3", "Z", t0, 40))
	eq(t, "complete", agg().Str("quality"))
	// An explicit "no value" report takes the reading out again.
	ingest(t, db, engine.MissingEvent("e4", "X", "demand", t0+10))
	after := agg()
	eq(t, 90.0, after.Num("value"))
	eq(t, "partial", after.Str("quality"))
	// A bad reading is unusable too, with or without a number.
	ingest(t, db, event("e5", "Y", "demand", t0+10, 55.0, "L/min", "bad"), event("e6", "Z", "demand", t0+10, math.NaN(), "", "bad"))
	none := agg()
	isTrue(t, none.Get("value") == nil, "a sum of bad readings has a value")
	eq(t, any(3), none.Detail().Get("missing"))
	// An uncertain reading counts, and says so.
	ingest(t, db, event("e7", "X", "demand", t0+20, 10.0, "L/min", "uncertain"), d("e8", "Y", t0+20, 1), d("e9", "Z", t0+20, 1))
	unc := agg()
	eq(t, 12.0, unc.Num("value"))
	eq(t, "uncertain", unc.Str("quality"))
	eq(t, any(1), unc.Detail().Get("uncertain"))
	// The same in a float aggregate: no usable member, no value.
	pressure := res(t)(q.AggZone("zone_A", "avg_pressure", nil))
	isTrue(t, pressure.Has("value") && pressure.Get("value") == nil, "a mean of nothing has a value")
	eq(t, "empty", pressure.Str("quality"))
	eq(t, any("scan"), pressure.Detail().Get("source"))
}

func TestQueriesUnitsAreConvertedOrRefused(t *testing.T) {
	db := plant(t, fixedClock())
	q := db.Queries()
	e := engine.NewEvent
	ingest(t, db,
		e("u1", "X", "demand", t0, 6, "m3/h"), e("u2", "Y", "demand", t0, 2, "L/s"), e("u3", "Z", "demand", t0, 30, "lpm"),
		e("u4", "X", "pressure", t0, 3, "bar"), e("u5", "Y", "pressure", t0, 250_000, "Pa"), e("u6", "Z", "pressure", t0, 0.3, "MPa"),
		e("u7", "X", "temperature", t0, 295.15, "K"), e("u8", "Y", "temperature", t0, 68, "degF"), e("u9", "Z", "temperature", t0, 21, "°C"),
		e("u13", "P", "pressure", t0, 14.5, "psi"))
	value := func(zone, metric string) float64 {
		t.Helper()
		return res(t)(q.AggZone(zone, metric, nil)).Num("value")
	}
	eq(t, 250.0, value("zone_A", "cooling_demand"))
	near(t, 300.0, value("zone_A", "max_pressure"), 1e-9)
	near(t, 250.0, value("zone_A", "min_pressure"), 1e-9)
	near(t, (300+250+300)/3.0, value("zone_A", "avg_pressure"), 1e-9)
	near(t, 22.0, value("zone_A", "max_temperature"), 1e-9)
	near(t, 20.0, value("zone_A", "min_temperature"), 1e-9)
	near(t, 21.0, value("zone_A", "avg_temperature"), 1e-9)
	eq(t, "degC", res(t)(q.AggZone("zone_A", "avg_temperature", nil)).Str("unit"))
	eq(t, "kPa", res(t)(q.AggZone("zone_A", "avg_pressure", nil)).Str("unit"))
	near(t, 14.5*6.894757293168361, value("zone_B", "avg_pressure"), 1e-9)
	eq(t, "UNKNOWN_METRIC", refused(t)(q.AggZone("zone_A", "flux", nil)))
	eq(t, "UNKNOWN_METRIC", refused(t)(q.AggZone("zone_A", "", nil)))
	// The name of a metric does not depend on the case of its letters.
	eq(t, 250.0, value("zone_A", "COOLING_DEMAND"))
	eq(t, any(3), res(t)(q.AggZone("zone_A", "Asset_Count", nil)).Get("value"))
	eq(t, "assets", res(t)(q.AggZone("zone_A", "asset_count", nil)).Str("unit"))
}

func TestQueriesALateReadingBecomesACorrectionAndIsMarked(t *testing.T) {
	c := fixedClock()
	c.AllowedLatenessMillis = 60_000
	db := plant(t, c)
	q := db.Queries()
	ingest(t, db, d("a", "X", t0, 10), d("b", "Y", t0, 20))
	// The stream moves on by ten minutes; the watermark is now T0 + 9 min.
	ingest(t, db, d("c", "Z", t0+600_000, 30))
	// A reading for Y from T0 + 2 min arrives now: newer than Y's value, older than the watermark.
	outcomes(t, ingest(t, db, d("late", "Y", t0+120_000, 25)), "correction")
	r := res(t)(q.AggZone("zone_A", "cooling_demand", nil))
	eq(t, 65.0, r.Num("value"))
	eq(t, "uncertain", r.Str("quality"), "a sum that holds a late value must say so")
	eq(t, any(1), r.Detail().Get("uncertain"))
	// The next on-time value for Y clears the mark.
	ingest(t, db, d("fresh", "Y", t0+600_000, 26))
	eq(t, "complete", res(t)(q.AggZone("zone_A", "cooling_demand", nil)).Str("quality"))
}

// ------------------------------------------------------- TopologyCommitTest ---

func TestQueriesAConnectionChangeIsANewTopologyVersionAndKeepsTheData(t *testing.T) {
	db := plant(t, checkConfig())
	q := db.Queries()
	ingest(t, db, d("1", "X", t0, 100), d("2", "Y", t0, 50), d("3", "Z", t0, 40))
	apply(t, db, model.SetLinkOpen("sx", false))
	r := res(t)(q.AggZone("zone_A", "cooling_demand", nil))
	eq(t, 190.0, r.Num("value"))
	eq(t, "V1", r.Str("snapshot"))
	eq(t, "T2", r.Str("topology"))
	// X is cut off from the supply now.
	tr := res(t)(q.Trace("X", "", "", nil))
	eq(t, any(1), tr.Get("value"))
	eq(t, any(false), tr.Detail().Get("connectedToSupply"))
	eq(t, "model_connectivity_only", tr.Str("guarantee"))
	eq(t, any(false), res(t)(q.Connected("X", "S", nil)).Get("value"))
	connected := res(t)(q.Connected("Y", "Z", nil))
	eq(t, any(true), connected.Get("value"))
	eq(t, "boolean", connected.Str("unit"))
	eq(t, "model_connectivity_only", connected.Str("guarantee"))
	// A trace says what it reached.
	y := res(t)(q.Trace("Y", "asset", "any", nil))
	eq(t, any(4), y.Get("value"))
	eq(t, "assets", y.Str("unit"))
	det := y.Detail()
	eq(t, any(true), det.Get("connectedToSupply"))
	isTrue(t, slices.Equal([]string{"S"}, texts(t, det.Get("supplies"))), det.ToMap())
	isTrue(t, slices.Equal([]string{"P", "S", "Y", "Z"}, texts(t, det.Get("assets"))), det.ToMap())
	zones := det.Get("zones").(map[string]int)
	eq(t, 2, zones["zone_A"])
	eq(t, 1, zones["zone_B"])
	eq(t, any(false), det.Get("truncated"))
}

func TestQueriesStateFollowsAssetsByIDThroughStructuralChanges(t *testing.T) {
	for _, policy := range policies() {
		c := checkConfig()
		c.Policy = policy
		db := plant(t, c)
		q := db.Queries()
		ingest(t, db, d("1", "X", t0, 100), d("2", "Y", t0, 50), d("3", "Z", t0, 40), d("4", "P", t0, 7), engine.NewEvent("5", "Y", "temperature", t0, 22.5, "degC"))
		// New assets in front, one removed in the middle: every slot and physical index moves.
		apply(t, db, model.RemoveLink("sx"), model.RemoveAsset("X"), model.AddAsset("A0", model.Junction, "", 0), model.AddAsset("N", model.Equipment, "zone_A", 0), model.AddLink("sn", "A0", "N", false, true, 3), model.AddLink("sa", "S", "A0", false, true, 3))
		a := res(t)(q.AggZone("zone_A", "cooling_demand", nil))
		eq(t, 90.0, a.Num("value"), policy)
		eq(t, "partial", a.Str("quality"), "the new asset has no reading yet")
		eq(t, any(1), a.Detail().Get("missing"))
		eq(t, 22.5, res(t)(q.AggZone("zone_A", "max_temperature", nil)).Num("value"))
		eq(t, 7.0, res(t)(q.AggZone("zone_B", "cooling_demand", nil)).Num("value"))
		// An asset that comes back under the same id starts without history.
		apply(t, db, model.AddAsset("X", model.Equipment, "zone_A", 0))
		eq(t, any(2), res(t)(q.AggZone("zone_A", "cooling_demand", nil)).Detail().Get("missing"))
		outcomes(t, ingest(t, db, d("7", "X", t0-1000, 5)), "applied")
		eq(t, 95.0, res(t)(q.AggZone("zone_A", "cooling_demand", nil)).Num("value"))
		closeDB(t, db)
	}
}

func TestQueriesZoneMembershipChangesRecomputeTheAggregates(t *testing.T) {
	db := plant(t, checkConfig())
	q := db.Queries()
	ingest(t, db, d("1", "X", t0, 100), d("2", "Y", t0, 50), d("3", "Z", t0, 40), d("4", "P", t0, 7))
	apply(t, db, model.SetAssetZone("X", "zone_B"))
	eq(t, 90.0, res(t)(q.AggZone("zone_A", "cooling_demand", nil)).Num("value"))
	eq(t, 107.0, res(t)(q.AggZone("zone_B", "cooling_demand", nil)).Num("value"))
	apply(t, db, model.SetAssetZone("P", ""), model.SetAssetZone("X", ""))
	_, err := q.AggZone("zone_B", "cooling_demand", nil)
	eq(t, "UNKNOWN_ZONE", code(t, err))
	eq(t, 404, err.(*engine.Error).Status)
	eq(t, "no zone 'zone_B' in T3", err.Error())
	// Later readings keep the incremental sum right for the new membership.
	ingest(t, db, d("5", "X", t0+1, 1), d("6", "Y", t0+1, 2))
	eq(t, 42.0, res(t)(q.AggZone("zone_A", "cooling_demand", nil)).Num("value"))
}

func TestQueriesOlderVersionsStayReadableUntilRetentionDropsThem(t *testing.T) {
	c := checkConfig()
	c.Retention = 4
	db := plant(t, c)
	q := db.Queries()
	for i := 1; i <= 3; i++ {
		ingest(t, db, d("e"+strconv.Itoa(i), "X", t0+int64(i), float64(i*10)))
	}
	// AS OF: each version answers with its own data, and says it is not the latest.
	v1 := res(t)(q.AggZone("zone_A", "cooling_demand", ver(1)))
	eq(t, 10.0, v1.Num("value"))
	eq(t, "V1", v1.Str("snapshot"))
	isTrue(t, v1.Stale(), "version 1 is not called stale")
	eq(t, "V3/T1", v1.Str("latest"))
	v3 := res(t)(q.AggZone("zone_A", "cooling_demand", ver(3)))
	eq(t, 30.0, v3.Num("value"))
	isTrue(t, !v3.Stale(), "the latest version is called stale")
	// A connection change keeps the data version: version 3 now has two topologies and the
	// latest one answers.
	apply(t, db, model.SetLinkOpen("sx", false))
	v3b := res(t)(q.Trace("X", "", "", ver(3)))
	eq(t, "T2", v3b.Str("topology"))
	eq(t, any(1), v3b.Get("value"))
	// Version 2 was committed under T1, where X was still connected.
	v2 := res(t)(q.Trace("X", "", "", ver(2)))
	eq(t, any(5), v2.Get("value"))
	eq(t, "T1", v2.Str("topology"))
	isTrue(t, v2.Stale(), "version 2 is not called stale")
	eq(t, "V3/T2", v2.Str("latest"))
	ingest(t, db, d("e4", "X", t0+4, 40))
	ingest(t, db, d("e5", "X", t0+5, 50))
	// Retention is four snapshots: V2/T1 and older are gone, and that is said, not guessed.
	_, err := q.AggZone("zone_A", "cooling_demand", ver(1))
	eq(t, "VERSION_NOT_RETAINED", code(t, err))
	eq(t, 404, err.(*engine.Error).Status)
	eq(t, "VERSION_NOT_RETAINED", refused(t)(q.AggZone("zone_A", "cooling_demand", ver(99))))
	eq(t, "VERSION_NOT_RETAINED", refused(t)(q.SolveVersion(ver(99), "")))
	eq(t, "VERSION_NOT_RETAINED", refused(t)(q.ExplainAggZone("zone_A", "cooling_demand", ver(99))))
	eq(t, 50.0, res(t)(q.AggZone("zone_A", "cooling_demand", ver(5))).Num("value"))
	versions := q.ShowVersions().Get("value").([]map[string]any)
	eq(t, 4, len(versions))
	eq(t, any("V5"), versions[3]["snapshot"])
}

func smallTree() []model.Op {
	return []model.Op{
		model.AddAsset("S", model.Supply, "", 400), model.AddAsset("J1", model.Junction, "", 0), model.AddAsset("J2", model.Junction, "", 0),
		model.AddAsset("A", model.Equipment, "z", 0), model.AddAsset("B", model.Equipment, "z", 0), model.AddAsset("C", model.Equipment, "z", 0),
		model.AddLink("1", "S", "J1", false, true, 1), model.AddLink("2", "S", "J2", false, true, 1),
		model.AddLink("3", "J1", "A", false, true, 1), model.AddLink("4", "J1", "B", false, true, 1), model.AddLink("5", "J2", "C", false, true, 1),
	}
}

func TestQueriesASubtreeSumIsExactAndOnlyOfferedOnAVerifiedTree(t *testing.T) {
	db := open(t, checkConfig())
	q := db.Queries()
	apply(t, db, smallTree()...)
	ingest(t, db, d("a", "A", t0, 1.5), d("b", "B", t0, 2.25), d("c", "C", t0, 4))
	j1 := res(t)(q.SubtreeSum("J1", nil))
	eq(t, 3.75, j1.Num("value"))
	eq(t, any(3), j1.Detail().Get("members"))
	eq(t, "partial", j1.Str("quality"), "the junction itself has no demand reading")
	eq(t, any("fenwick"), j1.Detail().Get("source"))
	eq(t, "observed", j1.Str("inputs"))
	eq(t, "L/min", j1.Str("unit"))
	eq(t, 7.75, res(t)(q.SubtreeSum("S", nil)).Num("value"))
	eq(t, 4.0, res(t)(q.SubtreeSum("C", nil)).Num("value"))
	eq(t, "complete", res(t)(q.SubtreeSum("C", nil)).Str("quality"))
	// An older version is answered by a scan of the range, with the same exact value.
	ingest(t, db, d("a2", "A", t0+1, 10))
	old := res(t)(q.SubtreeSum("J1", ver(1)))
	eq(t, 3.75, old.Num("value"))
	eq(t, any("block_summaries"), old.Detail().Get("source"))
	isTrue(t, old.Stale(), "version 1 is not called stale")
	eq(t, 12.25, res(t)(q.SubtreeSum("J1", nil)).Num("value"))
	_, err := q.SubtreeSum("nobody", nil)
	eq(t, "UNKNOWN_ASSET", code(t, err))
	eq(t, 404, err.(*engine.Error).Status)
	// Closing a loop ends the tree: the operation is refused rather than double counted.
	apply(t, db, model.AddLink("6", "A", "C", false, true, 1))
	_, err = q.SubtreeSum("J1", nil)
	eq(t, "NOT_A_TREE", code(t, err))
	eq(t, 409, err.(*engine.Error).Status)
	eq(t, "NOT_A_TREE", refused(t)(q.ExplainSubtree("J1", nil)))
	eq(t, any(false), q.ShowLayout().Detail().Get("verifiedTree"))
	// Version 2 now belongs to the looped topology as well; version 1, committed under the
	// tree, still answers.
	eq(t, "NOT_A_TREE", refused(t)(q.SubtreeSum("J1", ver(2))))
	eq(t, 3.75, res(t)(q.SubtreeSum("J1", ver(1))).Num("value"))
}

// In a layout whose subtrees are not contiguous, the scan of an older version gathers the
// members, and gives the same sum.
func TestASubtreeSumOfAnOlderVersionGathersWhenSubtreesAreNotContiguous(t *testing.T) {
	for _, policy := range policies() {
		c := checkConfig()
		c.Policy = policy
		db := open(t, c)
		q := db.Queries()
		apply(t, db, smallTree()...)
		ingest(t, db, d("a", "A", t0, 1.5), d("b", "B", t0, 2.25), d("c", "C", t0, 4))
		ingest(t, db, d("a2", "A", t0+1, 10))
		eq(t, any("fenwick"), res(t)(q.SubtreeSum("J1", nil)).Detail().Get("source"), policy)
		old := res(t)(q.SubtreeSum("J1", ver(1)))
		eq(t, 3.75, old.Num("value"), policy)
		want := "gather"
		if db.Current().Layout.Tree.Contiguous {
			want = "block_summaries"
		}
		eq(t, any(want), old.Detail().Get("source"), policy)
		isTrue(t, policy != layout.DFS || want == "block_summaries", "the depth-first layout is not contiguous")
		isTrue(t, policy != layout.BFS || want == "gather", "the breadth-first layout of this tree is contiguous")
		closeDB(t, db)
	}
}

func TestTraceResolvesZonesAndAssetsAndRefusesAmbiguity(t *testing.T) {
	db := plant(t, checkConfig())
	q := db.Queries()
	apply(t, db, model.AddAsset("zone_A", model.Junction, "", 0))
	_, err := q.Trace("zone_A", "", "", nil)
	eq(t, "AMBIGUOUS_START", code(t, err))
	eq(t, 400, err.(*engine.Error).Status)
	eq(t, any(5), res(t)(q.Trace("zone_A", "zone", "", nil)).Get("value"))
	eq(t, any(1), res(t)(q.Trace("zone_A", "asset", "", nil)).Get("value"))
	eq(t, "UNKNOWN_ASSET", refused(t)(q.Trace("nothing", "", "", nil)))
	eq(t, "UNKNOWN_ZONE", refused(t)(q.Trace("nothing", "zone", "", nil)))
	eq(t, "BAD_DIRECTION", refused(t)(q.Trace("X", "", "sideways", nil)))
	eq(t, "UNKNOWN_ASSET", refused(t)(q.Connected("X", "nothing", nil)))
	eq(t, "UNKNOWN_ASSET", refused(t)(q.Connected("nothing", "X", nil)))
	anyDirection := res(t)(q.Trace("zone_B", "", "ANY", nil))
	eq(t, any(5), anyDirection.Get("value"))
	eq(t, "any", anyDirection.Str("direction"))
	eq(t, "any", res(t)(q.Trace("zone_B", "", "", nil)).Str("direction"))
	// The same rules hold for the explanation of a trace and inside a scenario.
	eq(t, "AMBIGUOUS_START", refused(t)(q.ExplainTrace("zone_A", "", "", nil)))
	fork(t, db, "s")
	eq(t, "AMBIGUOUS_START", refused(t)(q.TraceScenario("s", "zone_A", "", "")))
	eq(t, "BAD_DIRECTION", refused(t)(q.TraceScenario("s", "X", "", "sideways")))
}

// A trace lists at most a hundred assets and says when it left some out.
func TestATraceListsAHundredAssetsAndSaysWhenThereAreMore(t *testing.T) {
	db := open(t, checkConfig())
	apply(t, db, chain(150)...)
	tr := res(t)(db.Queries().Trace("S", "", "", nil))
	eq(t, any(151), tr.Get("value"))
	eq(t, any(151), tr.Detail().Get("reachedAssets"))
	eq(t, 100, len(texts(t, tr.Detail().Get("assets"))))
	eq(t, any(true), tr.Detail().Get("truncated"))
	isTrue(t, slices.IsSorted(texts(t, tr.Detail().Get("assets"))), "the assets are not sorted")
	eq(t, 150, tr.Detail().Get("zones").(map[string]int)["z"])
}

// ---------------------------------------------------- EngineRegressionTest ---

func TestQueriesNoSumOfAcceptedReadingsCanOverflow(t *testing.T) {
	c := fixedClock()
	c.BlockNodes = 512
	n := 9300
	db := open(t, c)
	apply(t, db, chain(n)...)
	events := make([]engine.SensorEvent, 0, n)
	for i := 0; i < n; i++ {
		events = append(events, d("e"+strconv.Itoa(i), "a"+strconv.Itoa(i), t0, state.DemandMax))
	}
	eq(t, n, ingest(t, db, events...).Applied)
	eq(t, float64(n)*state.DemandMax, res(t)(db.Queries().AggZone("z", "cooling_demand", nil)).Num("value"))
	eq(t, float64(n)*state.DemandMax, res(t)(db.Queries().SubtreeSum("S", nil)).Num("value"))
}

func TestQueriesAnAssetRemovedAndAddedAgainStartsWithoutReadings(t *testing.T) {
	c := fixedClock()
	c.Dir = t.TempDir()
	db := plant(t, c)
	ingest(t, db, d("e1", "X", t0+5000, 100), d("e2", "Y", t0, 7))
	apply(t, db, model.RemoveLink("sx"), model.RemoveAsset("X"), model.AddAsset("X", model.Junction, "zone_A", 0), model.AddLink("sx", "S", "X", false, true, 10))
	r := res(t)(db.Queries().AggZone("zone_A", "cooling_demand", nil))
	eq(t, 7.0, r.Num("value"), "the new X has no reading yet: ", r.ToMap())
	eq(t, any(2), r.Detail().Get("missing"))
	outcomes(t, ingest(t, db, d("e3", "X", t0+1000, 5)), "applied")
	closeDB(t, db)
	// The same after a restart: the log says the same thing.
	db = open(t, c)
	eq(t, 12.0, res(t)(db.Queries().AggZone("zone_A", "cooling_demand", nil)).Num("value"))
}

func TestQueriesABatchThatChangesNothingInTheEndIsNotAVersion(t *testing.T) {
	db := plant(t, fixedClock())
	q := db.Queries()
	eq(t, any(false), apply(t, db, model.SetLinkOpen("sx", false), model.SetLinkOpen("sx", true))["changed"])
	// A change that stays is one.
	eq(t, any(true), apply(t, db, model.SetLinkOpen("sx", false), model.SetLinkOpen("sy", false), model.SetLinkOpen("sx", true))["changed"])
	eq(t, any(1), res(t)(q.Trace("Y", "asset", "", nil)).Get("value"))
	eq(t, any(4), res(t)(q.Trace("X", "asset", "", nil)).Get("value"))
}

func TestQueriesReadersOfSubtreeSumsDoNotWaitForACommit(t *testing.T) {
	c := fixedClock()
	c.BlockNodes = 512
	db := open(t, c)
	q := db.Queries()
	apply(t, db, chain(30_000)...)
	ingest(t, db, d("e1", "a0", hourAfter, 1))
	var stop atomic.Bool
	var worst atomic.Int64
	var failure atomic.Pointer[string]
	done := make(chan struct{})
	go func() {
		defer close(done)
		for !stop.Load() {
			start := time.Now()
			r, err := q.SubtreeSum("a100", nil)
			if err != nil {
				msg := err.Error()
				failure.CompareAndSwap(nil, &msg)
			} else if r.Detail().Get("members") != 30_000-100 || r.Num("value") != 0 && !math.IsNaN(r.Num("value")) {
				msg := fmt.Sprint("the subtree of a100 is ", r.ToMap())
				failure.CompareAndSwap(nil, &msg)
			}
			if took := time.Since(start).Nanoseconds(); took > worst.Load() {
				worst.Store(took)
			}
		}
	}()
	for i := 0; i < 40; i++ {
		apply(t, db, model.SetLinkOpen("l"+strconv.Itoa(i+10), i%2 == 1))
		policy := layout.DFS
		if i%2 == 0 {
			policy = layout.BFS
		}
		if _, err := db.SwitchLayout(policy); err != nil {
			t.Fatal(err)
		}
	}
	stop.Store(true)
	<-done
	if msg := failure.Load(); msg != nil {
		t.Fatal(*msg)
	}
	isTrue(t, res(t)(q.SubtreeSum("a100", nil)).Detail().Get("source") != nil, "a subtree sum without a source")
	isTrue(t, worst.Load() <= 5_000_000_000, "a read waited ", worst.Load()/1_000_000, " ms")
}

// ------------------------------------------------------------ DurabilityTest ---

func TestAScenarioNameThatIsNotValidTextIsRefused(t *testing.T) {
	db := plant(t, checkConfig())
	q := db.Queries()
	// Half of a surrogate pair, as a JSON escape would deliver it, and bytes that are no text.
	for _, name := range []string{"s\xed\xb0\x80", "s\xff", "\xc3"} {
		_, err := q.Fork(name, nil)
		eq(t, "BAD_SCENARIO_NAME", code(t, err), fmt.Sprintf("%q", name))
		eq(t, 400, err.(*engine.Error).Status)
	}
	eq(t, "BAD_SCENARIO_NAME", refused(t)(q.Fork("a\x7fb", nil)))
	eq(t, "BAD_SCENARIO_NAME", refused(t)(q.Fork(strings.Repeat("n", 129), nil)))
	// The length is counted in characters, and characters outside the basic plane are fine.
	fork(t, db, strings.Repeat("n", 128))
	fork(t, db, strings.Repeat("é", 128))
	fork(t, db, "plan-🚀")
	eq(t, 3, len(list(t, q.ShowScenarios().Get("value"))))
	eq(t, "plan-🚀", res(t)(q.AggZoneScenario("plan-🚀", "zone_A", "demand")).Str("scenario"))
}

// ---------------------------------------------------------- LayoutSwitchTest ---

func TestQueriesRetainedVersionsAndScenariosKeepTheirEpochAlive(t *testing.T) {
	c := checkConfig()
	c.Retention = 3
	db := plant(t, c)
	q := db.Queries()
	ingest(t, db, d("1", "X", t0, 100))
	e0 := db.Current().Token.Layout()
	fork(t, db, "plan")
	if _, err := db.SwitchLayout(layout.BFS); err != nil {
		t.Fatal(err)
	}
	ingest(t, db, d("2", "X", t0+1, 1))
	ingest(t, db, d("3", "X", t0+2, 2))
	ingest(t, db, d("4", "X", t0+3, 3))
	// History no longer holds the old epoch, but the scenario still does.
	isTrue(t, strings.HasPrefix(epochState(db, e0), "retired"), epochState(db, e0))
	r := res(t)(q.AggZoneScenario("plan", "zone_A", "cooling_demand"))
	eq(t, 100.0, r.Num("value"))
	eq(t, e0, r.Str("layout"))
	res(t)(q.Drop("plan"))
	eq(t, "reclaimed/0", epochState(db, e0))
	// The current layout is shown with its epochs.
	shown := q.ShowLayout()
	eq(t, any("bfs"), shown.Detail().Get("policy"))
	eq(t, db.Current().Token.Layout(), shown.Str("layout"))
	isTrue(t, len(shown.Detail().Get("epochs").([]map[string]any)) >= 2, shown.ToMap())
}

// ------------------------------------------------------------ the results ---

func TestAResultIsWrittenWithItsFieldsInOrder(t *testing.T) {
	db := loaded(t, fixedClock())
	q := db.Queries()
	r := res(t)(q.AggZone("zone_A", "cooling_demand", nil))
	written, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"op":"AGG_ZONE","snapshot":"V1","topology":"T1","layout":"` + r.Str("layout") + `","stale":false,"latest":"V1/T1",` +
		`"computedAt":` + strconv.FormatInt(hourAfter, 10) + `,"zone":"zone_A","metric":"cooling_demand","inputs":"observed",` +
		`"value":190,"unit":"L/min","quality":"complete","status":"valid",` +
		`"detail":{"members":3,"usable":3,"missing":0,"uncertain":0,"source":"zone_sum_cache"}}`
	eq(t, want, string(written))
	isTrue(t, slices.Equal(r.Keys()[:3], []string{"op", "snapshot", "topology"}), r.Keys())
	// In a list too.
	fork(t, db, "p<1>")
	patch(t, db, "p<1>", engine.PatchValue("P", state.Demand, 2.5))
	// json.Marshal escapes <, > and & in what a result writes; an encoder told not to leaves
	// them as the Java version wrote them.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode([]*engine.QueryResult{q.ShowScenarios()}); err != nil {
		t.Fatal(err)
	}
	written = bytes.TrimSpace(buf.Bytes())
	eq(t, `[{"op":"SHOW_SCENARIOS","status":"valid","value":[{"name":"p<1>","base":"V1","topology":"T1","patches":1,"revision":1,`+
		`"copiedBlocks":1,"totalBlocks":1,"copiedBytes":`+fmt.Sprint(scenarioRow(t, db, 0).Get("copiedBytes"))+`,"linkOverrides":0,"solved":"not_solved"}]}]`, string(written))
	// A model result keeps the order of what it reports, and the supplies their slot order.
	solved := res(t)(q.SolveVersion(ver(1), ""))
	isTrue(t, slices.Equal(solved.Detail().Keys(), []string{
		"modelVersion", "modelValidation", "uncertainInputs", "path", "iterations", "residual", "maxImbalance", "converged",
		"suppliedDemand", "unit", "supplyOutflow", "massBalanceError", "assetsWithoutSupply", "minHead"}), solved.Detail().Keys())
	isTrue(t, slices.Equal(solved.Keys(), []string{
		"op", "snapshot", "topology", "layout", "stale", "latest", "computedAt", "inputs", "basis", "value", "unit", "quality",
		"status", "modelVersion", "solvedAt", "detail"}), solved.Keys())
	eq(t, any(hourAfter), solved.Get("solvedAt"))
	// A scenario's model result says "model" where the other results of a scenario say
	// "virtual", in the same place.
	sc := res(t)(q.SolveScenario("p<1>", ""))
	isTrue(t, slices.Equal(sc.Keys()[:11], []string{"op", "snapshot", "topology", "layout", "stale", "latest", "computedAt", "scenario", "inputs", "basis", "revision"}), sc.Keys())
	// A value that is absent is written as null.
	apply(t, db, model.AddAsset("N", model.Equipment, "zone_N", 0))
	empty := res(t)(q.AggZone("zone_N", "demand", nil))
	written, _ = json.Marshal(empty)
	isTrue(t, strings.Contains(string(written), `"value":null,"unit":"L/min","quality":"empty"`), string(written))
	// ToMap gives plain maps of the same content.
	plainResult := r.ToMap()
	eq(t, any(190.0), plainResult["value"])
	eq(t, any(3), plainResult["detail"].(map[string]any)["members"])
	var back map[string]any
	if err := json.Unmarshal(written, &back); err != nil {
		t.Fatal(err)
	}
	// The description of the database is shown in the order it is documented in.
	snap := q.ShowSnapshot()
	isTrue(t, slices.Equal(snap.Detail().Keys()[:4], []string{"snapshot", "topology", "layout", "policy"}), snap.Detail().Keys())
	eq(t, len(db.Describe()), snap.Detail().Len())
	if _, err := json.Marshal(snap); err != nil {
		t.Fatal(err)
	}
}

func TestExplainSaysWhatAnOperationReadsInTheLayout(t *testing.T) {
	c := checkConfig()
	c.BlockNodes = 4
	db := open(t, c)
	q := db.Queries()
	apply(t, db, chain(16)...)
	ingest(t, db, d("e", "a3", t0, 1))
	z := res(t)(q.ExplainAggZone("z", "cooling_demand", nil))
	eq(t, "EXPLAIN_LOCALITY", z.Str("op"))
	eq(t, "AGG_ZONE('z','cooling_demand')", z.Str("target"))
	det := z.Detail()
	eq(t, any("dfs"), det.Get("layout"))
	eq(t, any(4), det.Get("blockNodes"))
	eq(t, any(16), det.Get("assets"))
	// Sixteen assets after the supply, in depth-first order: physical indices 1 to 16.
	eq(t, any(5), om(t, det.Get("blockReads")).Get("value"))
	eq(t, any("estimated"), om(t, det.Get("blockReads")).Get("kind"))
	eq(t, any(1), om(t, det.Get("contiguousRuns")).Get("value"))
	eq(t, any(int64(5*4*9)), om(t, det.Get("bytesScanned")).Get("value"))
	eq(t, any("measured_nanos"), om(t, det.Get("rebuildCost")).Get("kind"))
	eq(t, any("zone_sum_cache"), det.Get("cacheScope"))
	eq(t, any("query_class"), res(t)(q.ExplainAggZone("z", "avg_pressure", nil)).Detail().Get("cacheScope"))
	tr := res(t)(q.ExplainTrace("a12", "", "downstream", nil))
	eq(t, "TRACE CONNECTIONS FROM 'a12'", tr.Str("target"))
	eq(t, any(17), tr.Detail().Get("assets"))
	eq(t, any(int64(layout.EdgeCut(db.Current().Layout))), om(t, tr.Detail().Get("edgeCut")).Get("value"))
	sub := res(t)(q.ExplainSubtree("a12", nil))
	eq(t, "SUBTREE_SUM('a12')", sub.Str("target"))
	eq(t, any(4), sub.Detail().Get("assets"))
	eq(t, any(true), sub.Detail().Get("subtreeContiguous"))
	eq(t, any("subtree_index"), sub.Detail().Get("cacheScope"))
	eq(t, "UNKNOWN_ZONE", refused(t)(q.ExplainAggZone("nope", "demand", nil)))
	eq(t, "UNKNOWN_METRIC", refused(t)(q.ExplainAggZone("z", "flux", nil)))
	eq(t, "UNKNOWN_ASSET", refused(t)(q.ExplainSubtree("nope", nil)))
	eq(t, "BAD_DIRECTION", refused(t)(q.ExplainTrace("a12", "", "sideways", nil)))
	// Explaining is not work on the layout.
	eq(t, int64(0), db.AccessLog().Total())
}

// ------------------------------------------------------------ ConcurrencyTest ---

// Readers, writers, topology changes, layout switches, scenarios and model runs all at once.
// Every reader checks that what it got is consistent with the single snapshot it names.
func TestEverythingAtOnceStaysConsistent(t *testing.T) {
	net := ringNet(1500, 4, 6, 2)
	c := checkConfig()
	c.BlockNodes = 16
	c.Retention = 16
	c.DenseMinLanes = 2
	db := open(t, c)
	apply(t, db, net.ops...)
	ingest(t, db, netDemand(net, t0, 5, "init")...)
	q := db.Queries()
	var stop atomic.Bool
	var reads atomic.Int64
	var zoneAtVersion sync.Map
	var bodies []func() error
	for g := 0; g < 4; g++ {
		bodies = append(bodies, func() error {
			r := rand.New(rand.NewSource(int64(g)))
			for !stop.Load() {
				zone := net.zones[r.Intn(len(net.zones))]
				result, err := q.AggZone(zone, "cooling_demand", nil)
				if err != nil {
					return err
				}
				// The same zone at the same data and topology version always has the same
				// sum, whichever layout epoch answered and whoever asked.
				key := zone + "@" + result.Str("snapshot") + "/" + result.Str("topology")
				if prev, seen := zoneAtVersion.LoadOrStore(key, result.Num("value")); seen && prev != result.Num("value") {
					return fmt.Errorf("%s answered %v and %v", key, prev, result.Num("value"))
				}
				tr, err := q.Trace(net.equipment[r.Intn(len(net.equipment))], "asset", "", nil)
				if err != nil {
					return err
				}
				if tr.Get("value").(int) < 1 {
					return errors.New("empty trace")
				}
				old := max(1, db.Current().Token.DataVersion-int64(r.Intn(20)))
				if _, err := q.AggZone(zone, "cooling_demand", &old); err != nil {
					var refusal *engine.Error
					if !errors.As(err, &refusal) || refusal.Code != "VERSION_NOT_RETAINED" {
						return err
					}
				}
				reads.Add(1)
			}
			return nil
		})
	}
	bodies = append(bodies, func() error {
		defer stop.Store(true)
		r := rand.New(rand.NewSource(100))
		// At least 300 commits, and on until the readers have seen plenty of them.
		for i := 0; (i < 300*scale() || reads.Load() < 2000) && i < 100_000; i++ {
			batch := make([]engine.SensorEvent, 0, 10)
			for k := 0; k < 10; k++ {
				asset := net.equipment[r.Intn(len(net.equipment))]
				batch = append(batch, engine.NewEvent("u"+strconv.Itoa(i)+"_"+strconv.Itoa(k), asset, "demand", t0+1+int64(i), float64(r.Intn(5000))/10.0, "L/min"))
			}
			if _, err := db.Ingest(batch); err != nil {
				return err
			}
		}
		return nil
	})
	bodies = append(bodies, func() error {
		r := rand.New(rand.NewSource(101))
		ps := policies()
		for !stop.Load() {
			if _, err := db.SwitchLayout(ps[r.Intn(len(ps))]); err != nil {
				return err
			}
			if _, err := db.ApplyTopology([]model.Op{model.SetLinkOpen("R"+strconv.Itoa(r.Intn(20)), r.Intn(2) == 0)}); err != nil {
				return err
			}
		}
		return nil
	})
	bodies = append(bodies, func() error {
		r := rand.New(rand.NewSource(102))
		for n := 1; !stop.Load(); n++ {
			name := "sc" + strconv.Itoa(n-1)
			if _, err := q.Fork(name, nil); err != nil {
				return err
			}
			if _, err := q.Patch(name, []engine.Patch{
				engine.PatchValue(net.equipment[r.Intn(len(net.equipment))], state.Demand, 77.5),
				engine.PatchLink("R"+strconv.Itoa(r.Intn(20)), r.Intn(2) == 0),
			}); err != nil {
				return err
			}
			alone, err := q.AggZoneScenario(name, "zone_0", "cooling_demand")
			if err != nil {
				return err
			}
			mode := "sparse"
			if n%2 == 0 {
				mode = "dense"
			}
			all, err := q.AggZoneAllScenarios("zone_0", "cooling_demand", mode)
			if err != nil {
				return err
			}
			mine := all.Get("value").(map[string]any)[name].(*engine.OrderedMap).Get("value")
			if mine != any(alone.Num("value")) {
				return fmt.Errorf("scenario %s alone %v in batch %v", name, alone.Num("value"), mine)
			}
			solved, err := q.SolveScenario(name, "")
			if err != nil {
				return err
			}
			if s := solved.Str("status"); s != "valid" && s != "invalid" {
				return errors.New("status " + s)
			}
			if _, err := q.Compare(name, ""); err != nil {
				return err
			}
			if _, err := q.Drop(name); err != nil {
				return err
			}
		}
		return nil
	})
	// A second worker with scenarios of its own solves the base as well, so that a scenario
	// run meets a base run, a listing and a batch of the other worker.
	bodies = append(bodies, func() error {
		for n := 0; !stop.Load(); n++ {
			name := "other" + strconv.Itoa(n)
			if _, err := q.Fork(name, nil); err != nil {
				return err
			}
			if _, err := q.SolveVersion(nil, ""); err != nil {
				return err
			}
			if _, err := q.SolveScenario(name, ""); err != nil {
				return err
			}
			q.ShowScenarios()
			if _, err := q.AggZoneAllScenarios("zone_1", "demand", "dense"); err != nil {
				return err
			}
			if _, err := q.Drop(name); err != nil {
				return err
			}
		}
		return nil
	})
	if err := together(bodies...); err != nil {
		t.Fatal(err)
	}
	isTrue(t, reads.Load() >= 2000, "readers made no progress: ", reads.Load())
	isTrue(t, db.Stats().LayoutSwitches.Load() > 0 && db.Stats().TopologyCommits.Load() > 1, "no layout switch or no topology commit")
	eq(t, int64(0), db.Stats().IncrementalMismatch.Load())
	eq(t, 0, len(list(t, q.ShowScenarios().Get("value"))))
	eq(t, any(int64(0)), db.Describe()["scenarioBytes"])
	for _, e := range db.Epochs() {
		eq(t, any(int64(0)), e["pins"], "a pin leaked on ", e)
	}
	// After the dust settles the incremental sums still equal a full scan.
	s := db.Current()
	for z := range s.ZoneDemand {
		eq(t, kernel.SumDemand(s.State, s.Layout.ZoneMembers[z]), s.ZoneDemand[z])
	}
}
