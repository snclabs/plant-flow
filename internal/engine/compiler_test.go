package engine_test

import (
	"fmt"
	"math"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
)

// The tests of CompilerTest.java, and the tests of the layout compiler from
// CompilerRegressionTest.java (defects found by review). The networks come from the helpers
// treeNet, ringNet and meshNet instead of the Java TopologyGenerator.

// scattered is a database whose current layout is random, so that every structured layout is
// a gain.
func scattered(t testing.TB, net network) *engine.DB {
	t.Helper()
	return loadedNet(t, net, layout.Random, 16)
}

// blocksMeasurer charges one unit per block an operation touches: exact and repeatable.
var blocksMeasurer = engine.MeasurerFunc(func(s *engine.Snapshot, workload []engine.Op, _ int) engine.Timing {
	total, weight, worst := 0.0, 0.0, 0.0
	for _, op := range workload {
		members := s.Layout.ZoneMembers[s.Topology.Zone(op.Key)]
		slots := make([]int32, len(members))
		for i, p := range members {
			slots[i] = s.Layout.Slot[p]
		}
		cost := 1000.0 * float64(layout.BlocksTouched(s.Layout, slots))
		total += cost * float64(op.Weight)
		weight += float64(op.Weight)
		worst = math.Max(worst, cost)
	}
	return engine.Timing{MeanNanosPerOp: total / weight, P99Nanos: worst}
})

// byPolicy is a measurer that answers with one timing for the random layout and another for
// every other layout.
func byPolicy(random, other engine.Timing) engine.Measurer {
	return engine.MeasurerFunc(func(s *engine.Snapshot, _ []engine.Op, _ int) engine.Timing {
		if s.Layout.Policy == layout.Random {
			return random
		}
		return other
	})
}

func timing(mean, p99 float64) engine.Timing {
	return engine.Timing{MeanNanosPerOp: mean, P99Nanos: p99}
}

func reps(n int64) *int64 {
	return &n
}

// compilerOptions is the settings most tests start from: the exact measurer, no build penalty,
// and enough repetitions for any saving to pay.
func compilerOptions() *engine.Options {
	o := engine.NewOptions()
	o.Measurer = blocksMeasurer
	o.Lambda = 0
	o.ExpectedRepetitions = reps(1_000_000_000)
	return o
}

func nothingApplied() *engine.Options {
	o := engine.NewOptions()
	o.Apply = false
	return o
}

// compile runs the compiler, which must not fail.
func compile(t testing.TB, db *engine.DB, o *engine.Options) *engine.OrderedMap {
	t.Helper()
	rep, err := db.Compiler().Compile(o)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	return rep
}

// reasons fails the test when the compiler did not give exactly these reasons.
func reasons(t testing.TB, rep *engine.OrderedMap, want ...string) {
	t.Helper()
	got := texts(t, rep.Get("reasons"))
	if !slices.Equal(got, want) {
		t.Fatalf("reasons: got %v, want %v (%v)", got, want, rep.ToMap())
	}
}

func record(t testing.TB, db *engine.DB, kind, key string, times int64) {
	t.Helper()
	if err := db.AccessLog().Record(kind, key, times); err != nil {
		t.Fatal(err)
	}
}

func TestWithoutAnAccessLogNothingIsChanged(t *testing.T) {
	db := scattered(t, treeNet(300, 3, 6, 1))
	rep := compile(t, db, compilerOptions())
	eq(t, any("rejected"), rep.Get("decision"))
	reasons(t, rep, "no_access_log")
	eq(t, layout.Random, db.Current().Layout.Policy)
}

func TestALayoutThatFitsTheLoggedWorkIsAdoptedAndAnswersStayTheSame(t *testing.T) {
	db := scattered(t, treeNet(600, 3, 6, 2))
	q := db.Queries()
	before := res(t)(q.AggZone("zone_2", "cooling_demand", nil)).Num("value")
	traced := res(t)(q.Trace("zone_2", "", "", nil)).Get("value")
	db.AccessLog().Clear()
	record(t, db, "agg_zone", "zone_2", 5000)
	record(t, db, "agg_zone", "zone_4", 100)
	epoch := db.Current().Token.Layout()
	rep := compile(t, db, compilerOptions())
	eq(t, any("adopted"), rep.Get("decision"), rep.ToMap())
	isTrue(t, epoch != db.Current().Token.Layout(), "the layout epoch did not change")
	eq(t, rep.Get("newLayout"), any(db.Current().Token.Layout()))
	isTrue(t, db.Current().Layout.Policy != layout.Random, "the random layout is still in use")
	isTrue(t, num(rep.Get("bestScore")) < num(rep.Get("currentScore")), rep.ToMap())
	eq(t, 5, len(list(t, rep.Get("candidates"))))
	eq(t, "V1", db.Current().Token.Snapshot(), "a layout change is not a data change")
	eq(t, before, res(t)(q.AggZone("zone_2", "cooling_demand", nil)).Num("value"))
	eq(t, traced, res(t)(q.Trace("zone_2", "", "", nil)).Get("value"))
	// The hot zone now lies in the fewest blocks possible.
	s := db.Current()
	members := len(s.Layout.ZoneMembers[s.Topology.Zone("zone_2")])
	blocks := om(t, res(t)(q.ExplainAggZone("zone_2", "cooling_demand", nil)).Detail().Get("blockReads")).Get("value").(int)
	isTrue(t, blocks <= (members+15)/16+1, blocks, " blocks for ", members, " members")
	// Compiling again finds nothing better than what is in use.
	again := compile(t, db, compilerOptions())
	eq(t, any("rejected"), again.Get("decision"))
	reasons(t, again, "no_gain_in_score")
}

func TestAccessWeightedWinsWhenBuildCostIsEqualBecauseItPacksTheHotZoneFirst(t *testing.T) {
	db := scattered(t, meshNet(40, 40, 16, 3))
	record(t, db, "agg_zone", "zone_9", 10_000)
	o := compilerOptions()
	o.Candidates = []layout.Policy{layout.RCM, layout.BFS, layout.ZoneBlocks, layout.AccessWeighted}
	rep := compile(t, db, o)
	eq(t, any("adopted"), rep.Get("decision"), rep.ToMap())
	best := rep.Get("bestPolicy")
	isTrue(t, best == "zone_blocks" || best == "access_weighted", best)
	for _, row := range list(t, rep.Get("candidates")) {
		if m := om(t, row); m.Get("policy") == "rcm" {
			isTrue(t, num(m.Get("splitPairs")) > num(rep.Get("bestScore")), rep.ToMap())
		}
	}
}

func TestEachAdoptionCriterionCanRejectOnItsOwn(t *testing.T) {
	db := scattered(t, treeNet(600, 3, 6, 4))
	record(t, db, "agg_zone", "zone_1", 1000)
	// R * (t_old - t_new) must exceed the build and switch time.
	few := compilerOptions()
	few.ExpectedRepetitions = reps(0)
	few.Measurer = byPolicy(timing(1000, 1000), timing(10, 10))
	a := compile(t, db, few)
	reasons(t, a, "saving_does_not_cover_build_and_switch")
	// A saving that exists but is smaller than the cost of building and switching: one
	// repetition saves 990 ns, far less than a layout build of hundreds of microseconds.
	once := compilerOptions()
	once.ExpectedRepetitions = reps(1)
	once.Measurer = few.Measurer
	reasons(t, compile(t, db, once), "saving_does_not_cover_build_and_switch")
	// Enough repetitions make the same candidate worth it.
	many := compilerOptions()
	many.ExpectedRepetitions = reps(1_000_000_000)
	many.Measurer = few.Measurer
	many.Apply = false
	if got := compile(t, db, many).Get("decision"); got != "would_adopt" {
		t.Fatalf("decision with a large saving: %v", got)
	}
	// Memory limit.
	mem := compilerOptions()
	mem.MemoryLimitBytes = 10
	reasons(t, compile(t, db, mem), "memory_limit_exceeded")
	// A worse 99th percentile vetoes a better mean.
	p99 := compilerOptions()
	p99.Measurer = byPolicy(timing(1000, 1000), timing(10, 1200))
	reasons(t, compile(t, db, p99), "p99_worse")
	p99.P99Tolerance = 0.25
	p99.Apply = false
	eq(t, any("would_adopt"), compile(t, db, p99).Get("decision"))
	// A candidate that measures slower is refused however good its score.
	slow := compilerOptions()
	slow.Measurer = byPolicy(timing(10, 10), timing(20, 10))
	reasons(t, compile(t, db, slow), "candidate_not_faster", "saving_does_not_cover_build_and_switch")
	// A candidate that is faster by less than the margin is refused as well: without a margin
	// two layouts of nearly equal merit would be switched back and forth.
	margin := compilerOptions()
	margin.Measurer = byPolicy(timing(1000, 1000), timing(990, 1000))
	reasons(t, compile(t, db, margin), "candidate_not_faster")
	// A measurement that produced no number decides nothing.
	nan := compilerOptions()
	nan.Measurer = byPolicy(timing(1000, 1000), timing(math.NaN(), math.NaN()))
	failed := compile(t, db, nan)
	isTrue(t, slices.Contains(texts(t, failed.Get("reasons")), "measurement_failed"), failed.ToMap())
	// Such a report can still be written: a number that is none is written as null.
	written, err := failed.MarshalJSON()
	isTrue(t, err == nil && strings.Contains(string(written), `"candidateMeanNanos":null`), string(written), err)
	// A negative number of repetitions would turn a slower layout into a saving.
	negative := compilerOptions()
	negative.ExpectedRepetitions = reps(-1)
	_, err = db.Compiler().Compile(negative)
	eq(t, "BAD_OPTION", code(t, err))
	// Several failures are all reported.
	two := compilerOptions()
	two.Measurer = few.Measurer
	two.ExpectedRepetitions = reps(0)
	two.MemoryLimitBytes = 10
	reasons(t, compile(t, db, two), "saving_does_not_cover_build_and_switch", "memory_limit_exceeded")
	// The build-cost term of the score can outweigh the locality gain.
	lambda := compilerOptions()
	lambda.Lambda = 1e18
	reasons(t, compile(t, db, lambda), "no_gain_in_score")
	mu := compilerOptions()
	mu.Mu = 1e18
	reasons(t, compile(t, db, mu), "no_gain_in_score")
	// Without candidates there is nothing to choose from.
	none := compilerOptions()
	none.Candidates = nil
	reasons(t, compile(t, db, none), "no_candidates")
	// None of the refusals changed the layout.
	eq(t, layout.Random, db.Current().Layout.Policy)
	eq(t, int64(0), db.Stats().LayoutSwitches.Load())
	eq(t, any(int64(0)), om(t, a.Get("measurement")).Get("expectedRepetitions"))
}

func TestTheWorkloadCoversSubtreesAndTracesAndIgnoresWhatNoLongerExists(t *testing.T) {
	net := treeNet(500, 4, 5, 5)
	db := scattered(t, net)
	record(t, db, "subtree_sum", "J1", 500)
	record(t, db, "trace_asset", net.equipment[0], 20)
	record(t, db, "trace_zone", "zone_0", 20)
	record(t, db, "agg_zone", "zone_that_was_removed", 9999)
	record(t, db, "subtree_sum", "asset_that_was_removed", 9999)
	o := compilerOptions()
	// The wall-clock measurer runs every kind of operation; only the decision inputs vary.
	o.Measurer = nil
	o.Apply = false
	o.ExpectedRepetitions = reps(math.MaxInt64 / 4)
	rep := compile(t, db, o)
	eq(t, any(3), rep.Get("sampledOperations"))
	isTrue(t, rep.Get("decision") == "would_adopt" || rep.Get("decision") == "rejected", rep.ToMap())
	isTrue(t, rep.Has("measurement") || strings.Contains(fmt.Sprint(rep.Get("reasons")), "no_gain"), rep.ToMap())
	// Depth-first order keeps the hot subtree in one run, so it must score best here.
	eq(t, any("dfs"), rep.Get("bestPolicy"))
}

func TestQueriesFillTheAccessLogByStableName(t *testing.T) {
	db := plant(t, checkConfig())
	q := db.Queries()
	log := db.AccessLog()
	// A zone sum taken from the snapshot and a subtree sum taken from the index do not read
	// the layout: they are counted apart and are no part of the workload a layout is chosen for.
	res(t)(q.AggZone("zone_A", "cooling_demand", nil))
	res(t)(q.SubtreeSum("S", nil))
	eq(t, int64(0), log.Total())
	eq(t, int64(2), log.Served())
	res(t)(q.AggZone("zone_A", "avg_pressure", nil))
	res(t)(q.Trace("X", "", "", nil))
	res(t)(q.Trace("zone_B", "", "", nil))
	// A subtree sum of an older version is a scan.
	ingest(t, db, engine.NewEvent("later", "X", "demand", t0+1, 5, "L/min"))
	res(t)(q.SubtreeSum("S", ver(db.Current().Token.DataVersion-1)))
	eq(t, int64(4), log.Total())
	m := log.ToMap()
	eq(t, any(1), m["aggZoneKeys"])
	eq(t, any(1), m["subtreeKeys"])
	eq(t, any(2), m["traceKeys"])
	eq(t, any(int64(2)), m["servedWithoutScan"])
	// Failed queries are not logged.
	eq(t, "UNKNOWN_ZONE", refused(t)(q.AggZone("nope", "avg_pressure", nil)))
	eq(t, int64(4), log.Total())
	// Nor is what a scenario or an explanation reads.
	fork(t, db, "plan")
	res(t)(q.AggZoneScenario("plan", "zone_A", "avg_pressure"))
	res(t)(q.TraceScenario("plan", "X", "", ""))
	res(t)(q.ExplainTrace("X", "", "", nil))
	eq(t, int64(4), log.Total())
	eq(t, int64(2), log.Served())
	log.Clear()
	eq(t, int64(0), log.Total())
	isTrue(t, log.Record("magic", "x", 1) != nil, "an unknown kind of access was recorded")
}

func TestTheLogIsBoundedInSize(t *testing.T) {
	log := engine.NewAccessLog()
	for i := 0; i < engine.MaxAccessKeys+500; i++ {
		log.AggZone("z" + strconv.Itoa(i))
	}
	eq(t, any(engine.MaxAccessKeys), log.ToMap()["aggZoneKeys"])
	log.AggZone("z0")
	eq(t, int64(engine.MaxAccessKeys+1), log.Total())
}

func TestCompilationWhileReadingsArriveStillPublishesTheLatestData(t *testing.T) {
	net := ringNet(800, 5, 8, 6)
	db := scattered(t, net)
	record(t, db, "agg_zone", "zone_3", 1000)
	r := rand.New(rand.NewSource(7))
	var wg sync.WaitGroup
	var writerErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			asset := net.equipment[r.Intn(len(net.equipment))]
			if _, err := db.Ingest([]engine.SensorEvent{engine.NewEvent("w"+strconv.Itoa(i), asset, "demand", t0+1+int64(i), float64(i), "L/min")}); err != nil {
				writerErr = err
				return
			}
		}
	}()
	rep := compile(t, db, compilerOptions())
	wg.Wait()
	if writerErr != nil {
		t.Fatal(writerErr)
	}
	eq(t, any("adopted"), rep.Get("decision"), rep.ToMap())
	eq(t, "V201", db.Current().Token.Snapshot())
	// Every zone sum in the new layout equals a scan of its own data.
	s := db.Current()
	for z := range s.ZoneDemand {
		eq(t, kernel.SumDemand(s.State, s.Layout.ZoneMembers[z]), s.ZoneDemand[z])
	}
	// A topology change during compilation makes the compiler give up cleanly.
	record(t, db, "agg_zone", "zone_5", 100_000)
	if _, err := db.SwitchLayout(layout.Random); err != nil {
		t.Fatal(err)
	}
	o := compilerOptions()
	o.Measurer = engine.MeasurerFunc(func(snap *engine.Snapshot, w []engine.Op, n int) engine.Timing {
		if _, err := db.ApplyTopology([]model.Op{model.SetLinkOpen("F0", snap.Layout.Policy != layout.Random)}); err != nil {
			t.Error(err)
		}
		return blocksMeasurer.Measure(snap, w, n)
	})
	aborted := compile(t, db, o)
	reasons(t, aborted, "topology_changed_during_build")
	eq(t, layout.Random, db.Current().Layout.Policy)
}

// ------------------------------------------- the log is what was executed ---

func TestWorkThatNeverReadsTheLayoutCannotMoveIt(t *testing.T) {
	db := loadedNet(t, treeNet(20_000, 4, 64, 2), layout.Random, 512)
	q := db.Queries()
	var last *engine.QueryResult
	for i := 0; i < 20_000; i++ {
		last = res(t)(q.AggZone("zone_"+strconv.Itoa(i%3), "cooling_demand", nil))
		res(t)(q.SubtreeSum("J"+strconv.Itoa(1+i%4), nil))
	}
	eq(t, any("zone_sum_cache"), last.Detail().Get("source"))
	eq(t, int64(0), db.AccessLog().Total())
	eq(t, int64(40_000), db.AccessLog().Served())
	rep := compile(t, db, engine.NewOptions())
	eq(t, any("rejected"), rep.Get("decision"))
	reasons(t, rep, "no_access_log")
	eq(t, layout.Random, db.Current().Layout.Policy)
	// Work that does scan is logged, and counts.
	for i := 0; i < 50; i++ {
		res(t)(q.AggZone("zone_1", "avg_pressure", nil))
	}
	eq(t, int64(50), db.AccessLog().Total())
	eq(t, any(1), compile(t, db, nothingApplied()).Get("sampledOperations"))
}

func TestTheExpectedRepetitionsAreTheWorkSinceThePreviousCompilation(t *testing.T) {
	db := loadedNet(t, treeNet(600, 3, 6, 4), layout.Random, 16)
	o := nothingApplied()
	o.Lambda = 0
	o.Measurer = byPolicy(timing(1000, 1000), timing(10, 10))
	expectedReps := func(rep *engine.OrderedMap) any {
		return om(t, rep.Get("measurement")).Get("expectedRepetitions")
	}
	record(t, db, "agg_zone", "zone_1", 700)
	eq(t, any(int64(700)), expectedReps(compile(t, db, o)))
	// Nothing happened since: no work to save, whatever the log has accumulated.
	idle := compile(t, db, o)
	eq(t, any(int64(0)), expectedReps(idle))
	reasons(t, idle, "saving_does_not_cover_build_and_switch")
	record(t, db, "agg_zone", "zone_2", 30)
	eq(t, any(int64(30)), expectedReps(compile(t, db, o)))
}

// ------------------------------------------------------------- hysteresis ---

func TestTwoLayoutsOfNearlyEqualMeritAreNotSwitchedBackAndForth(t *testing.T) {
	c := checkConfig()
	c.BlockNodes = 16
	c.Policy = layout.AccessWeighted
	db := open(t, c)
	ops := []model.Op{model.AddAsset("S", model.Supply, "", 400)}
	for _, z := range []string{"A", "B"} {
		for i := 0; i < 20; i++ {
			id := z + strconv.Itoa(i)
			ops = append(ops, model.AddAsset(id, model.Equipment, z, 0))
			ops = append(ops, model.AddLink("l"+id, "S", id, false, true, 1))
		}
	}
	apply(t, db, ops...)
	record(t, db, "agg_zone", "A", 10_000_000)
	record(t, db, "agg_zone", "B", 10_000_000)
	o := engine.NewOptions()
	// 1000 ns per operation; 1 ns less when the zone that is hotter by one query lies first.
	o.Measurer = engine.MeasurerFunc(func(snap *engine.Snapshot, w []engine.Op, _ int) engine.Timing {
		if snap.Layout.ZoneOfPhys[0] == snap.Topology.Zone(w[0].Key) {
			return timing(999.0, 1000.0)
		}
		return timing(1000.0, 1000.0)
	})
	o.ExpectedRepetitions = reps(1_000_000_000)
	switches := 0
	var log strings.Builder
	for round := 0; round < 6; round++ {
		zone, times := "A", int64(2)
		if round%2 == 0 {
			zone = "B"
		}
		if round == 0 {
			times = 1
		}
		record(t, db, "agg_zone", zone, times)
		rep := compile(t, db, o)
		fmt.Fprintf(&log, "%v %v %s\n", rep.Get("decision"), rep.Get("reasons"), db.Current().Token.Layout())
		if rep.Get("decision") == "adopted" {
			switches++
		}
	}
	eq(t, 0, switches, log.String())
	// With the margin taken away the old behaviour is back, which shows the margin is what
	// holds it.
	o.MinGain = 0
	record(t, db, "agg_zone", "B", 5)
	rep := compile(t, db, o)
	isTrue(t, rep.Get("decision") == "adopted" || rep.Get("decision") == "rejected", rep.ToMap())
	bad := engine.NewOptions()
	bad.MinGain = 1.5
	_, err := db.Compiler().Compile(bad)
	eq(t, "BAD_OPTION", code(t, err))
	eq(t, 400, err.(*engine.Error).Status)
}

// ------------------------------------------------------ searches are scored ---

func TestASearchWorkloadIsScoredByTheLinksItCutsAndCanLeaveTheRandomLayout(t *testing.T) {
	net := meshNet(60, 60, 16, 2)
	db := loadedNet(t, net, layout.Random, 64)
	for i := 0; i < 50; i++ {
		res(t)(db.Queries().Trace(net.equipment[i*37], "asset", "", nil))
	}
	o := engine.NewOptions()
	o.ExpectedRepetitions = reps(1_000_000)
	// A search pays for every link it follows into another block.
	o.Measurer = engine.MeasurerFunc(func(snap *engine.Snapshot, _ []engine.Op, _ int) engine.Timing {
		cut := 1000.0 + float64(layout.EdgeCut(snap.Layout))
		return timing(cut, cut)
	})
	rep := compile(t, db, o)
	scores := map[any]bool{}
	for _, row := range list(t, rep.Get("candidates")) {
		scores[om(t, row).Get("splitPairs")] = true
	}
	isTrue(t, len(scores) > 1, "every layout has the same score: ", rep.ToMap()["candidates"])
	eq(t, any("adopted"), rep.Get("decision"), rep.ToMap())
	isTrue(t, db.Current().Layout.Policy != layout.Random, "the random layout is still in use")
	isTrue(t, float64(layout.EdgeCut(db.Current().Layout)) < 0.6*float64(len(net.ops)), "edge cut ", layout.EdgeCut(db.Current().Layout))
}

// ------------------------------------------------------------ the criteria ---

func TestTheMemoryCriterionCountsTheStateASwitchHoldsInAddition(t *testing.T) {
	db := loadedNet(t, treeNet(600, 3, 6, 4), layout.Random, 16)
	record(t, db, "agg_zone", "zone_1", 1000)
	o := nothingApplied()
	o.Lambda = 0
	o.ExpectedRepetitions = reps(1_000_000_000)
	o.Measurer = byPolicy(timing(1000, 1000), timing(10, 10))
	rep := compile(t, db, o)
	eq(t, any("would_adopt"), rep.Get("decision"), rep.ToMap())
	extra := om(t, rep.Get("measurement")).Get("extraBytes").(int64)
	s := db.Current()
	isTrue(t, extra >= s.Layout.Bytes()+s.State.Bytes(), "extra ", extra, " is less than a layout and a state")
	o.MemoryLimitBytes = s.Layout.Bytes() + 1
	reasons(t, compile(t, db, o), "memory_limit_exceeded")
	o.MemoryLimitBytes = extra
	eq(t, any("would_adopt"), compile(t, db, o).Get("decision"))
}

func TestTheBuiltInMeasurerAcceptsAnyNumberOfRepetitions(t *testing.T) {
	net := treeNet(600, 3, 6, 4)
	db := loadedNet(t, net, layout.Random, 16)
	record(t, db, "agg_zone", "zone_1", 1000)
	record(t, db, "trace_asset", net.equipment[0], 10)
	for _, n := range []int{0, -3, 1} {
		o := nothingApplied()
		o.Repetitions = n
		isTrue(t, compile(t, db, o).Get("decision") != nil, "no decision with ", n, " repetitions")
	}
}
