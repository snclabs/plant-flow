package engine_test

import (
	"fmt"
	"maps"
	"math"
	"math/rand"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/state"
)

// The tests of ScenarioTest.java.

func TestAScenarioIsIsolatedFromProductionAndFromOtherScenarios(t *testing.T) {
	db := loaded(t, checkConfig())
	q := db.Queries()
	// The table of the design document: X 100 -> 110 in A, Y 50 -> 60 in B, Z 40 -> 45 in C.
	fork(t, db, "A")
	fork(t, db, "B")
	res(t)(q.Fork("C", ver(1)))
	patch(t, db, "A", engine.PatchValue("X", state.Demand, 110))
	patch(t, db, "B", engine.PatchValue("Y", state.Demand, 60))
	patch(t, db, "C", engine.PatchValue("Z", state.Demand, 45))
	eq(t, 200.0, res(t)(q.AggZoneScenario("A", "zone_A", "cooling_demand")).Num("value"))
	eq(t, 200.0, res(t)(q.AggZoneScenario("B", "zone_A", "cooling_demand")).Num("value"))
	eq(t, 195.0, res(t)(q.AggZoneScenario("C", "zone_A", "cooling_demand")).Num("value"))
	a := res(t)(q.AggZoneScenario("A", "zone_A", "cooling_demand"))
	eq(t, "virtual", a.Str("inputs"))
	eq(t, "A", a.Str("scenario"))
	eq(t, "V1", a.Str("snapshot"))
	// Production is untouched, in memory and in what a later commit builds on.
	eq(t, 190.0, res(t)(q.AggZone("zone_A", "cooling_demand", nil)).Num("value"))
	eq(t, "V1", db.Current().Token.Snapshot())
	ingest(t, db, d("5", "X", t0+1, 1))
	eq(t, 91.0, res(t)(q.AggZone("zone_A", "cooling_demand", nil)).Num("value"))
	// The scenario keeps its own base and says that the base is no longer the latest.
	later := res(t)(q.AggZoneScenario("A", "zone_A", "cooling_demand"))
	eq(t, 200.0, later.Num("value"))
	isTrue(t, later.Stale(), "the scenario does not say that its base is stale")
	eq(t, "V2/T1", later.Str("latest"))
	eq(t, 7.0, res(t)(q.AggZoneScenario("A", "zone_B", "cooling_demand")).Num("value"))
}

func TestOnlyChangedBlocksAreCopied(t *testing.T) {
	c := checkConfig()
	c.BlockNodes = 4
	db := open(t, c)
	var ops []model.Op
	for i := 0; i < 64; i++ {
		ops = append(ops, model.AddAsset("e"+strconv.Itoa(i), model.Equipment, "z", 0))
	}
	apply(t, db, ops...)
	var ev []engine.SensorEvent
	for i := 0; i < 64; i++ {
		ev = append(ev, d("i"+strconv.Itoa(i), "e"+strconv.Itoa(i), t0, float64(i)))
	}
	ingest(t, db, ev...)
	f := fork(t, db, "plan")
	eq(t, any(0), f.Detail().Get("copiedBlocks"))
	eq(t, any(16), f.Detail().Get("totalBlocks"))
	p := patch(t, db, "plan", engine.PatchValue("e0", state.Demand, 500), engine.PatchValue("e1", state.Demand, 500))
	eq(t, any(1), p.Detail().Get("copiedBlocks"), "two assets of one block copy one block")
	patch(t, db, "plan", engine.PatchValue("e63", state.Pressure, 300))
	eq(t, any(2), scenarioRow(t, db, 0).Get("copiedBlocks"))
	eq(t, any(3), scenarioRow(t, db, 0).Get("patches"))
	eq(t, any(2), scenarioRow(t, db, 0).Get("revision"))
}

func TestPatchesAreCheckedAndAppliedAllOrNothing(t *testing.T) {
	db := loaded(t, checkConfig())
	q := db.Queries()
	fork(t, db, "plan")
	one := func(p engine.Patch) []engine.Patch { return []engine.Patch{p} }
	eq(t, "UNKNOWN_ASSET", refused(t)(q.Patch("plan", []engine.Patch{engine.PatchValue("X", state.Demand, 1), engine.PatchValue("nobody", state.Demand, 1)})))
	eq(t, 190.0, res(t)(q.AggZoneScenario("plan", "zone_A", "cooling_demand")).Num("value"), "a refused batch must leave the scenario as it was")
	eq(t, "BAD_PATCH", refused(t)(q.Patch("plan", one(engine.PatchValue("X", state.Demand, -1)))))
	eq(t, "BAD_PATCH", refused(t)(q.Patch("plan", one(engine.PatchValue("X", state.Demand, math.NaN())))))
	eq(t, "BAD_PATCH", refused(t)(q.Patch("plan", one(engine.PatchValue("X", state.Status, 1.5)))))
	eq(t, "BAD_PATCH", refused(t)(q.Patch("plan", one(engine.PatchValue("X", state.Pressure, 1e12)))))
	value := 1.0
	eq(t, "BAD_PATCH", refused(t)(q.Patch("plan", one(engine.Patch{Asset: "X", Value: &value}))))
	eq(t, "BAD_PATCH", refused(t)(q.Patch("plan", nil)))
	eq(t, "UNKNOWN_LINK", refused(t)(q.Patch("plan", one(engine.PatchLink("nolink", false)))))
	eq(t, "UNKNOWN_SCENARIO", refused(t)(q.Patch("ghost", one(engine.PatchValue("X", state.Demand, 1)))))
	eq(t, "SCENARIO_EXISTS", refused(t)(q.Fork("plan", nil)))
	eq(t, "BAD_SCENARIO_NAME", refused(t)(q.Fork("", nil)))
	eq(t, "BAD_SCENARIO_NAME", refused(t)(q.Fork("a\nb", nil)))
	eq(t, "VERSION_NOT_RETAINED", refused(t)(q.Fork("other", ver(77))))
	patch(t, db, "plan", engine.PatchValue("X", state.Temperature, 30), engine.PatchValue("X", state.Status, 2))
	eq(t, 30.0, res(t)(q.AggZoneScenario("plan", "zone_A", "max_temperature")).Num("value"))
	eq(t, any(3), res(t)(q.AggZoneScenario("plan", "zone_A", "asset_count")).Get("value"))
	// None of the refusals left a scenario behind or counted a patch.
	eq(t, 1, len(list(t, q.ShowScenarios().Get("value"))))
	eq(t, any(2), scenarioRow(t, db, 0).Get("patches"))
}

func TestTheNumberOfScenariosIsBounded(t *testing.T) {
	c := checkConfig()
	c.MaxScenarios = 2
	db := loaded(t, c)
	q := db.Queries()
	fork(t, db, "a")
	fork(t, db, "b")
	_, err := q.Fork("c", nil)
	eq(t, "TOO_MANY_SCENARIOS", code(t, err))
	eq(t, 429, err.(*engine.Error).Status)
	res(t)(q.Drop("a"))
	fork(t, db, "c")
	eq(t, "UNKNOWN_SCENARIO", refused(t)(q.Drop("a")))
}

func TestAVirtualValveChangesConnectivityOnlyInsideTheScenario(t *testing.T) {
	db := loaded(t, checkConfig())
	q := db.Queries()
	fork(t, db, "isolate")
	patch(t, db, "isolate", engine.PatchLink("sx", false))
	tr := res(t)(q.TraceScenario("isolate", "X", "", ""))
	eq(t, any(1), tr.Get("value"))
	eq(t, any(false), tr.Detail().Get("connectedToSupply"))
	eq(t, any(5), res(t)(q.Trace("X", "", "", nil)).Get("value"), "production connectivity changed")
	// Reopened inside the scenario.
	patch(t, db, "isolate", engine.PatchLink("sx", true))
	eq(t, any(5), res(t)(q.TraceScenario("isolate", "X", "", "")).Get("value"))
	eq(t, any(5), res(t)(q.TraceScenario("isolate", "zone_A", "zone", "any")).Detail().Get("reachedAssets"))
}

// roundHead is a "minHead" entry with the head rounded to millionths of a kPa.
func roundHead(t testing.TB, v any) string {
	t.Helper()
	m := om(t, v)
	return fmt.Sprintf("%v %v", m.Get("asset"), math.Round(num(m.Get("kPa"))*1e6)/1e6)
}

func TestAModelRunSaysWhatItUsedAndWhetherItMayBeUsed(t *testing.T) {
	db := loaded(t, checkConfig())
	q := db.Queries()
	base := res(t)(q.SolveVersion(nil, "validated_model"))
	eq(t, "valid", base.Str("status"))
	eq(t, "model", base.Str("inputs"))
	eq(t, "linear-network-v1", base.Str("modelVersion"))
	eq(t, any("reference_model_not_site_validated"), base.Detail().Get("modelValidation"))
	near(t, 197.0, num(base.Detail().Get("suppliedDemand")), 1e-9)
	near(t, 197.0, num(om(t, base.Detail().Get("supplyOutflow")).Get("S")), 1e-6)
	// Each piece of equipment hangs on its own link of conductance 10: X at 100 L/min drops 10 kPa.
	eq(t, "X 390", roundHead(t, base.Detail().Get("minHead")))
	eq(t, "UNKNOWN_MODEL", refused(t)(q.SolveVersion(nil, "astrology")))

	fork(t, db, "plan")
	patch(t, db, "plan", engine.PatchValue("X", state.Demand, 150))
	s := res(t)(q.SolveScenario("plan", "validated_model"))
	eq(t, "valid", s.Str("status"))
	// Model output, like a run on a committed version; "basis" says what it was computed from.
	eq(t, "model", s.Str("inputs"))
	eq(t, "virtual", s.Str("basis"))
	eq(t, "observed", base.Str("basis"))
	eq(t, "plan", s.Str("scenario"))
	eq(t, any(1), s.Get("revision"))
	eq(t, "X 385", roundHead(t, s.Detail().Get("minHead")))
	eq(t, any("warm_start"), s.Detail().Get("path"), "a scenario starts from the base solution when that passes the criteria")
	cmp := res(t)(q.Compare("plan", ""))
	eq(t, "valid", cmp.Str("status"))
	zone := om(t, plain(t, cmp.Detail().Get("zoneDemand"))["zone_A"])
	eq(t, 190.0, num(zone.Get("before")))
	eq(t, 240.0, num(zone.Get("after")))
	eq(t, 50.0, num(zone.Get("delta")))
	eq(t, any(1), cmp.Detail().Get("changedAssets"))
	mdl := om(t, cmp.Detail().Get("model"))
	eq(t, any("X"), mdl.Get("largestHeadDropAsset"))
	near(t, 5.0, num(mdl.Get("largestHeadDropKPa")), 1e-6)
	// Patched again: the earlier run no longer describes the scenario.
	patch(t, db, "plan", engine.PatchValue("Y", state.Demand, 1))
	eq(t, any("not_solved"), scenarioRow(t, db, 0).Get("solved"))
	eq(t, any("not_solved"), res(t)(q.Compare("plan", "")).Detail().Get("model"))
}

func TestARunOnIncompleteOrUnsuppliedInputIsInvalidNotApproximated(t *testing.T) {
	db := plant(t, checkConfig())
	q := db.Queries()
	ingest(t, db, d("1", "X", t0, 100), d("2", "Y", t0, 50))
	// Z and P have no demand reading: the model is not run with zero in their place.
	r := res(t)(q.SolveVersion(nil, ""))
	eq(t, "invalid", r.Str("status"))
	eq(t, any("missing_input"), r.Detail().Get("reason"))
	isTrue(t, slices.Equal([]string{"P", "Z"}, texts(t, r.Detail().Get("missingInputAssets"))), r.Detail().Get("missingInputAssets"))
	eq(t, "partial", r.Str("quality"))
	// A scenario may supply the missing inputs.
	fork(t, db, "fill")
	patch(t, db, "fill", engine.PatchValue("Z", state.Demand, 40), engine.PatchValue("P", state.Demand, 7))
	eq(t, "valid", res(t)(q.SolveScenario("fill", "")).Str("status"))
	// Closing X's only link leaves its demand without a supply.
	patch(t, db, "fill", engine.PatchLink("sx", false))
	cut := res(t)(q.SolveScenario("fill", ""))
	eq(t, "invalid", cut.Str("status"))
	eq(t, any("unsupplied_demand"), cut.Detail().Get("reason"))
	isTrue(t, slices.Equal([]string{"X"}, texts(t, cut.Detail().Get("unsuppliedAssets"))), cut.Detail().Get("unsuppliedAssets"))
	// A comparison that rests on an invalid run is itself marked invalid.
	ingest(t, db, d("3", "Z", t0, 40), d("4", "P", t0, 7))
	fork(t, db, "cut2")
	patch(t, db, "cut2", engine.PatchLink("sx", false))
	res(t)(q.SolveScenario("cut2", ""))
	eq(t, "invalid", res(t)(q.Compare("cut2", "")).Str("status"))
}

func TestFlowAgainstADirectedLinkInvalidatesTheRun(t *testing.T) {
	db := open(t, checkConfig())
	q := db.Queries()
	// The check valve points from A to S, so supplying A through it would be reverse flow.
	apply(t, db, model.AddAsset("S", model.Supply, "", 400), model.AddAsset("A", model.Equipment, "z", 0), model.AddLink("cv", "A", "S", true, true, 10))
	ingest(t, db, d("1", "A", t0, 30))
	r := res(t)(q.SolveVersion(nil, ""))
	eq(t, "invalid", r.Str("status"))
	eq(t, any("reverse_flow"), r.Detail().Get("reason"))
	isTrue(t, slices.Equal([]string{"cv"}, texts(t, r.Detail().Get("reverseFlowLinks"))), r.Detail().Get("reverseFlowLinks"))
	apply(t, db, model.RemoveLink("cv"), model.AddLink("cv", "S", "A", true, true, 10))
	eq(t, "valid", res(t)(q.SolveVersion(nil, "")).Str("status"))
}

// wait fails the test when the channel is not closed within the given time.
func wait(t testing.TB, ch <-chan struct{}, limit time.Duration, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(limit):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// solveGate is a Config.BeforeSolve that holds every model run until release is closed, and
// closes inSolve when the first one arrives.
type solveGate struct {
	inSolve chan struct{}
	release chan struct{}
	once    chan struct{}
}

func newSolveGate() *solveGate {
	g := &solveGate{inSolve: make(chan struct{}), release: make(chan struct{}), once: make(chan struct{}, 1)}
	g.once <- struct{}{}
	return g
}

func (g *solveGate) hold() {
	select {
	case <-g.once:
		close(g.inSolve)
	default:
	}
	select {
	case <-g.release:
	case <-time.After(30 * time.Second):
	}
}

func TestSensorCommitsDoNotWaitForARunningModelAndItsResultIsMarkedStale(t *testing.T) {
	c := checkConfig()
	gate := newSolveGate()
	c.BeforeSolve = gate.hold
	db := loaded(t, c)
	q := db.Queries()
	var out *engine.QueryResult
	var outErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		out, outErr = q.SolveVersion(nil, "")
	}()
	wait(t, gate.inSolve, 10*time.Second, "the model run to start")
	// The model is busy with V1. Commits and reads go on regardless.
	start := time.Now()
	ingest(t, db, d("5", "X", t0+1, 10))
	ingest(t, db, d("6", "Y", t0+1, 10))
	eq(t, 60.0, res(t)(q.AggZone("zone_A", "cooling_demand", nil)).Num("value"))
	isTrue(t, time.Since(start) < 5*time.Second, "commits waited for the model")
	eq(t, "V3", db.Current().Token.Snapshot())
	close(gate.release)
	wait(t, done, 10*time.Second, "the model run to end")
	if outErr != nil {
		t.Fatal(outErr)
	}
	// The run finished on what it started with and does not pass for the latest state.
	eq(t, "V1", out.Str("snapshot"))
	isTrue(t, out.Stale(), "the result is not marked stale")
	eq(t, "V3/T1", out.Str("latest"))
	near(t, 197.0, num(out.Detail().Get("suppliedDemand")), 1e-9)
}

// expected is the state of the demand of every asset as a test keeps it: the stored units and
// the quality code per asset id. It stands in for the Java oracle where only zone sums are
// compared.
type expected map[string][2]int64

// zoneSum returns the sum a zone must have for the given state with patches applied on top:
// the sum, the usable and the unclean count, and the number of members.
func zoneSum(topo *model.Topology, zone string, base expected, patches map[string]float64) [4]int64 {
	var out [4]int64
	z := topo.Zone(zone)
	for slot, id := range topo.AssetIDs {
		if z < 0 || topo.AssetZone[slot] != z {
			continue
		}
		out[3]++
		fixed, quality := base[id][0], uint8(base[id][1])
		if v, ok := patches[id]; ok {
			fixed, quality = state.ToFixed(v), state.Good
		}
		if state.Usable(quality) {
			out[0] += fixed
			out[1]++
			if quality != state.Good {
				out[2]++
			}
		}
	}
	return out
}

// demandOf reads the demand of every asset of a snapshot, by id.
func demandOf(s *engine.Snapshot) expected {
	out := expected{}
	for slot, id := range s.Topology.AssetIDs {
		p := s.Layout.Phys[slot]
		q := s.State.Quality(p, state.Demand)
		fixed := int64(0)
		if state.Usable(q) {
			fixed = s.State.DemandFixed(p)
		}
		out[id] = [2]int64{fixed, int64(q)}
	}
	return out
}

// ingestExpected commits readings whose event times ascend, so that each one is applied, and
// notes in want what the demand of every asset must be afterwards.
func ingestExpected(t testing.TB, db *engine.DB, want expected, events []engine.SensorEvent) {
	t.Helper()
	rep := ingest(t, db, events...)
	eq(t, len(events), rep.Applied, "applied readings")
	for _, e := range events {
		if e.Field != "demand" {
			continue
		}
		if e.Value == nil {
			want[e.AssetID] = [2]int64{0, int64(state.Missing)}
		} else {
			want[e.AssetID] = [2]int64{state.ToFixed(*e.Value), int64(state.Good)}
		}
	}
}

// wantQuality is the quality of a sum given as zoneSum returns it.
func wantQuality(agg [4]int64) string {
	switch {
	case agg[3] == 0 || agg[1] == 0:
		return "empty"
	case agg[1] < agg[3]:
		return "partial"
	case agg[2] > 0:
		return "uncertain"
	}
	return "complete"
}

// checkSum compares a sum result with what it must be (Check.sum).
func checkSum(t testing.TB, r *engine.QueryResult, want [4]int64, what string) {
	t.Helper()
	q := wantQuality(want)
	eq(t, q, r.Str("quality"), what)
	if q == "empty" {
		isTrue(t, r.Has("value") && r.Get("value") == nil, what, ": an empty sum must have no value")
	} else {
		eq(t, float64(want[0])/1000.0, r.Num("value"), what)
	}
	det := r.Detail()
	eq(t, any(int(want[3])), det.Get("members"), what)
	eq(t, any(int(want[1])), det.Get("usable"), what)
	eq(t, any(int(want[3]-want[1])), det.Get("missing"), what)
	eq(t, any(int(want[2])), det.Get("uncertain"), what)
	eq(t, "valid", r.Str("status"))
	eq(t, "L/min", r.Str("unit"))
}

func TestSparseDenseAndScanAgreeForManyScenarios(t *testing.T) {
	r := rand.New(rand.NewSource(81))
	for round := 0; round < 6*scale(); round++ {
		func() {
			c := checkConfig()
			c.BlockNodes = 1 << (1 + r.Intn(5))
			c.DenseMinLanes = 4
			db := open(t, c)
			defer closeDB(t, db)
			apply(t, db, randomNet(r, 150, 4, false)...)
			// The demand of every asset, kept by the test: it stands in for the Java oracle.
			now := expected{}
			ingestExpected(t, db, now, randomEvents(r, db, "e", t0, 200))
			q := db.Queries()
			topo := db.Current().Topology
			ids := topo.AssetIDs
			patches := map[string]map[string]float64{}
			bases := map[string]expected{}
			lanes := 1 + r.Intn(40)
			for k := 0; k < lanes; k++ {
				name := "s" + strconv.Itoa(k)
				// Some scenarios fork from a later version, so the batch spans base snapshots.
				if k == lanes/2 {
					ingestExpected(t, db, now, randomEvents(r, db, "m", t0+50_000, 60))
				}
				fork(t, db, name)
				bases[name] = maps.Clone(now)
				mine := map[string]float64{}
				var ps []engine.Patch
				for j := r.Intn(12); j > 0; j-- {
					id := ids[r.Intn(len(ids))]
					v := float64(r.Intn(100_000)) / 1000.0
					if topo.Kinds[topo.Slot(id)] == model.Supply {
						continue // a supply has a head, not a demand
					}
					mine[id] = v
					ps = append(ps, engine.PatchValue(id, state.Demand, v))
				}
				if len(ps) > 0 {
					patch(t, db, name, ps...)
				}
				patches[name] = mine
			}
			for _, zone := range []string{"z0", "z1", "z2", "z3"} {
				sparse := plain(t, res(t)(q.AggZoneAllScenarios(zone, "cooling_demand", "sparse")).ToMap()["value"])
				denseResult := res(t)(q.AggZoneAllScenarios(zone, "cooling_demand", "dense"))
				dense := plain(t, denseResult.ToMap()["value"])
				auto := plain(t, res(t)(q.AggZoneAllScenarios(zone, "cooling_demand", "")).ToMap()["value"])
				isTrue(t, reflect.DeepEqual(sparse, dense), "sparse and dense differ for ", zone, ":\n", sparse, "\n", dense)
				isTrue(t, reflect.DeepEqual(sparse, auto), "sparse and auto differ for ", zone)
				eq(t, lanes, len(sparse))
				for k := 0; k < lanes; k++ {
					name := "s" + strconv.Itoa(k)
					want := zoneSum(topo, zone, bases[name], patches[name])
					got := plain(t, sparse[name])
					if want[1] == 0 {
						isTrue(t, got["value"] == nil, name, " ", zone, ": a sum without usable members has a value")
					} else {
						eq(t, float64(want[0])/1000.0, num(got["value"]), name, " ", zone)
					}
					checkSum(t, res(t)(q.AggZoneScenario(name, zone, "cooling_demand")), want, name+" "+zone)
				}
				isTrue(t, num(denseResult.Detail().Get("denseTiles")) >= 1, "no dense tile")
			}
			eq(t, "UNSUPPORTED", refused(t)(q.AggZoneAllScenarios("z0", "avg_pressure", "")))
		}()
	}
}

func TestATileLargerThanTheMemoryBoundIsSplitAndOneLaneTooLargeIsRefused(t *testing.T) {
	c := checkConfig()
	c.BlockNodes = 8
	c.DenseMinLanes = 2
	tenLanes := func(db *engine.DB) {
		for k := 0; k < 10; k++ {
			name := "s" + strconv.Itoa(k)
			fork(t, db, name)
			patch(t, db, name, engine.PatchValue("X", state.Demand, float64(k)))
		}
	}
	db := loaded(t, c)
	tenLanes(db)
	whole := res(t)(db.Queries().AggZoneAllScenarios("zone_A", "cooling_demand", "dense"))
	eq(t, any(1), whole.Detail().Get("denseTiles"))
	closeDB(t, db)
	// One lane of this zone needs 1 block * 8 assets * 9 bytes = 72 bytes.
	c.MaxTileBytes = 72 * 3
	db = loaded(t, c)
	tenLanes(db)
	r := res(t)(db.Queries().AggZoneAllScenarios("zone_A", "cooling_demand", "dense"))
	eq(t, any(4), r.Detail().Get("denseTiles"), "ten lanes at three per tile")
	eq(t, any(int64(10*72)), r.Detail().Get("materializedBytes"))
	for k := 0; k < 10; k++ {
		eq(t, 90.0+float64(k), num(om(t, plain(t, r.Get("value"))["s"+strconv.Itoa(k)]).Get("value")))
	}
	// The split tiles give what the single tile gave.
	isTrue(t, reflect.DeepEqual(whole.ToMap()["value"], r.ToMap()["value"]), "a split tile gives other sums")
	closeDB(t, db)
	c.MaxTileBytes = 71
	db = loaded(t, c)
	fork(t, db, "s")
	_, err := db.Queries().AggZoneAllScenarios("zone_A", "cooling_demand", "dense")
	eq(t, "MEMORY_LIMIT", code(t, err))
	eq(t, 413, err.(*engine.Error).Status)
}

func TestScenariosOfOneBaseCanBeCompared(t *testing.T) {
	db := loaded(t, checkConfig())
	q := db.Queries()
	fork(t, db, "a")
	fork(t, db, "b")
	patch(t, db, "a", engine.PatchValue("X", state.Demand, 110))
	patch(t, db, "b", engine.PatchValue("X", state.Demand, 130), engine.PatchValue("P", state.Demand, 9))
	r := res(t)(q.Compare("b", "a"))
	eq(t, "a", r.Str("with"))
	zones := plain(t, r.Detail().Get("zoneDemand"))
	eq(t, 20.0, num(om(t, zones["zone_A"]).Get("delta")))
	eq(t, 2.0, num(om(t, zones["zone_B"]).Get("delta")))
	eq(t, any(2), r.Detail().Get("changedAssets"))
	eq(t, 0, len(plain(t, res(t)(q.Compare("a", "a")).Detail().Get("zoneDemand"))))
	eq(t, "base", res(t)(q.Compare("a", "")).Str("with"))
	ingest(t, db, d("9", "X", t0+5, 1))
	fork(t, db, "c")
	eq(t, "DIFFERENT_BASE", refused(t)(q.Compare("a", "c")))
	eq(t, "UNKNOWN_SCENARIO", refused(t)(q.Compare("a", "ghost")))
	eq(t, 3, len(list(t, q.ShowScenarios().Get("value"))))
}

func TestScenariosDoNotSurviveARestartAndProductionDoes(t *testing.T) {
	c := checkConfig()
	c.Dir = t.TempDir()
	db := loaded(t, c)
	fork(t, db, "plan")
	patch(t, db, "plan", engine.PatchValue("X", state.Demand, 999))
	closeDB(t, db)
	db = open(t, c)
	q := db.Queries()
	// Nothing a scenario did reached the log.
	eq(t, 190.0, res(t)(q.AggZone("zone_A", "cooling_demand", nil)).Num("value"))
	eq(t, "UNKNOWN_SCENARIO", refused(t)(q.AggZoneScenario("plan", "zone_A", "cooling_demand")))
	eq(t, "V1", db.Current().Token.Snapshot())
}

// The map the scenario test keeps in place of the Java oracle is checked here against the
// database itself: after the same readings it holds what the snapshot holds, and the sums
// worked out from it are the sums of a scan.
func TestTheExpectedSumsOfTheScenarioTestsEqualAScan(t *testing.T) {
	r := rand.New(rand.NewSource(5))
	db := open(t, checkConfig())
	apply(t, db, randomNet(r, 120, 4, false)...)
	want := expected{}
	ingestExpected(t, db, want, randomEvents(r, db, "e", t0, 300))
	ingestExpected(t, db, want, randomEvents(r, db, "m", t0+50_000, 100))
	s := db.Current()
	for id, got := range demandOf(s) {
		eq(t, want[id], got, "demand of ", id)
	}
	for z, name := range s.Topology.Zones {
		scan := kernel.SumDemand(s.State, s.Layout.ZoneMembers[z])
		eq(t, [4]int64{scan.Sum, int64(scan.Usable), int64(scan.Unclean), int64(scan.Members)}, zoneSum(s.Topology, name, want, nil), name)
	}
}
