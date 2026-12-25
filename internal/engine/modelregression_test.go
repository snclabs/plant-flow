package engine_test

import (
	"fmt"
	"math"
	"math/rand"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/solver"
	"github.com/snclabs/plant-flow/internal/state"
)

// The tests of ModelRegressionTest.java that work at the level of the engine: defects found by
// review of the model and the scenarios. Its test of the solver alone is in internal/solver,
// and where the Java test wrote a statement of the query language, the same request is made
// through the Queries API here; the statement itself is tested with the query language.

// quick is the default settings without forcing the log to the device.
func quick() *engine.Config {
	c := engine.NewConfig()
	c.SyncWal = false
	return c
}

// ---------------------------------------------- a valid run is a right run ---

func TestARunWhoseSupplyDeliversNothingIsNotValid(t *testing.T) {
	// Near-rigid header links make the right-hand side of the linear system huge; a residual
	// that is small against it used to pass with every head at the supply head.
	for _, g := range []float64{1e6, 1e9, 1e12, 1e15} {
		db := open(t, checkConfig())
		demoLoad(t, db, t0)
		apply(t, db, model.SetLinkConductance("MAIN-A", g), model.SetLinkConductance("MAIN-B", g))
		r := res(t)(db.Queries().SolveVersion(nil, ""))
		what := fmt.Sprint("conductance ", g, ": ", r.Detail().ToMap())
		if r.Str("status") == "valid" {
			demand := num(r.Detail().Get("suppliedDemand"))
			out := num(om(t, r.Detail().Get("supplyOutflow")).Get("PCW-SUPPLY"))
			near(t, demand, out, 1e-3, what)
			// Each piece of equipment hangs on its own link of conductance 10.
			near(t, 390.0, num(om(t, r.Detail().Get("minHead")).Get("kPa")), 0.01, what)
		} else {
			// Beyond what double arithmetic can balance the run says so.
			eq(t, any("not_converged"), r.Detail().Get("reason"), what)
			isTrue(t, r.Detail().Get("stoppedBy") != nil, what)
		}
		closeDB(t, db)
	}
}

// Random undirected trees; the exact heads follow from the demand below each link.
func TestAValidRunReportsTheHeadsOfTheNetwork(t *testing.T) {
	r := rand.New(rand.NewSource(6))
	valid := 0
	runs := 120 * scale()
	for round := 0; round < runs; round++ {
		n := 3 + r.Intn(400)
		parent := make([]int, n)
		g := make([]float64, n)
		dem := make([]float64, n)
		head0 := float64(100 + r.Intn(900))
		header := []float64{1e3, 1e6, 1e8, 1e9}[round%4]
		db := open(t, quick())
		ops := []model.Op{model.AddAsset("S", model.Supply, "", head0)}
		var ev []engine.SensorEvent
		name := func(i int) string {
			if i == 0 {
				return "S"
			}
			return "a" + strconv.Itoa(i)
		}
		for i := 1; i < n; i++ {
			equipment := r.Intn(3) != 0
			kind := model.Junction
			if equipment {
				kind = model.Equipment
			}
			ops = append(ops, model.AddAsset(name(i), kind, "", 0))
			parent[i] = r.Intn(i)
			if parent[i] == 0 {
				g[i] = header
			} else {
				g[i] = math.Exp(r.Float64() * math.Log(100))
			}
			ops = append(ops, model.AddLink("l"+strconv.Itoa(i), name(parent[i]), name(i), false, true, g[i]))
			if equipment {
				if r.Intn(3) != 0 {
					dem[i] = float64(r.Intn(100_000)) / 1000.0
				}
				ev = append(ev, engine.NewEvent("e"+strconv.Itoa(i), name(i), "demand", t0, dem[i], "L/min"))
			}
		}
		apply(t, db, ops...)
		if len(ev) > 0 {
			ingest(t, db, ev...)
		}
		below := slices.Clone(dem)
		for i := n - 1; i >= 1; i-- {
			below[parent[i]] += below[i]
		}
		h := make([]float64, n)
		h[0] = head0
		lowest := math.Inf(1)
		for i := 1; i < n; i++ {
			h[i] = h[parent[i]] - below[i]/g[i]
			lowest = math.Min(lowest, h[i])
		}
		result := res(t)(db.Queries().SolveVersion(nil, ""))
		what := fmt.Sprint("tree ", round, " (", n, " assets, header ", header, "): ", result.Detail().ToMap())
		switch {
		case lowest < 0:
			// The supply cannot carry this demand: the model would return a head below zero.
			eq(t, "invalid", result.Str("status"), what)
			reason := result.Detail().Get("reason")
			isTrue(t, reason == "negative_head" || reason == "not_converged", what)
		case result.Str("status") == "valid":
			valid++
			got := num(om(t, result.Detail().Get("minHead")).Get("kPa"))
			near(t, lowest, got, 1e-3+1e-6*math.Abs(lowest), what)
			near(t, below[0], num(om(t, result.Detail().Get("supplyOutflow")).Get("S")), 1e-6*math.Max(1, below[0])+1e-6, what)
		default:
			eq(t, any("not_converged"), result.Detail().Get("reason"), what)
		}
		closeDB(t, db)
	}
	isTrue(t, valid > runs/8, "only ", valid, " of ", runs, " runs were valid")
}

// directedTree is a random tree whose links all point away from the supply: no true flow is
// negative.
func directedTree(seed int64, n int) ([]model.Op, []engine.SensorEvent) {
	r := rand.New(rand.NewSource(seed))
	ops := []model.Op{model.AddAsset("S", model.Supply, "", 4000)}
	var events []engine.SensorEvent
	for i := 1; i < n; i++ {
		id := "a" + strconv.Itoa(i)
		equipment := r.Intn(3) != 0
		kind := model.Junction
		if equipment {
			kind = model.Equipment
		}
		ops = append(ops, model.AddAsset(id, kind, "", 0))
		parent := "S"
		if p := r.Intn(i); p != 0 {
			parent = "a" + strconv.Itoa(p)
		}
		g := 50 + r.Intn(1000)
		ops = append(ops, model.AddLink("l"+strconv.Itoa(i), parent, id, true, true, float64(g)))
		if equipment {
			v := 0.0
			if r.Intn(3) != 0 {
				v = float64(1 + r.Intn(100))
			}
			events = append(events, engine.NewEvent("e"+strconv.Itoa(i), id, "demand", t0, v, "L/min"))
		}
	}
	return ops, events
}

func TestATreeFedDownstreamOnlyHasNoReverseFlowWhateverTheSolverRoundsTo(t *testing.T) {
	invalid := 0
	runs := 150 * scale()
	for seed := 0; seed < runs; seed++ {
		ops, events := directedTree(int64(500+seed), 21+seed%180)
		db := open(t, quick())
		apply(t, db, ops...)
		ingest(t, db, events...)
		r := res(t)(db.Queries().SolveVersion(nil, ""))
		what := fmt.Sprint("seed ", seed, ": ", r.Detail().ToMap())
		isTrue(t, r.Detail().Get("reason") != "reverse_flow", what)
		if r.Str("status") != "valid" {
			invalid++
			eq(t, any("negative_head"), r.Detail().Get("reason"), what)
		}
		closeDB(t, db)
	}
	isTrue(t, invalid < runs/2, invalid, " of ", runs, " runs were invalid")
}

func TestAScenarioHasTheSameStatusWhetherOrNotItsBaseWasSolvedBefore(t *testing.T) {
	for seed := 0; seed < 40*scale(); seed++ {
		ops, events := directedTree(int64(seed), 200)
		var status, path [2]string
		var lowest [2]float64
		for mode := 0; mode < 2; mode++ {
			db := open(t, quick())
			apply(t, db, ops...)
			ingest(t, db, events...)
			q := db.Queries()
			if mode == 1 {
				res(t)(q.SolveVersion(nil, ""))
			}
			fork(t, db, "s")
			patch(t, db, "s", engine.PatchValue(events[0].AssetID, state.Demand, 55))
			r := res(t)(q.SolveScenario("s", ""))
			status[mode] = fmt.Sprint(r.Str("status"), "/", r.Detail().Get("reason"))
			path[mode] = fmt.Sprint(r.Detail().Get("path"))
			lowest[mode] = math.NaN()
			if m, ok := r.Detail().Get("minHead").(*engine.OrderedMap); ok {
				lowest[mode] = num(m.Get("kPa"))
			}
			closeDB(t, db)
		}
		eq(t, status[0], status[1], "seed ", seed, ": cold path=", path[0], ", after SOLVE LATEST path=", path[1])
		if !(math.IsNaN(lowest[0]) && math.IsNaN(lowest[1])) {
			near(t, lowest[0], lowest[1], 1e-3, "seed ", seed)
		}
	}
}

func TestARealFlowAgainstADirectedLinkIsStillFound(t *testing.T) {
	db := open(t, checkConfig())
	// S feeds J; E1 may only be fed through a link that points towards J.
	apply(t, db,
		model.AddAsset("S", model.Supply, "", 400),
		model.AddAsset("J", model.Junction, "", 0),
		model.AddAsset("E1", model.Equipment, "z", 0),
		model.AddLink("s-j", "S", "J", false, true, 100),
		model.AddLink("e1-j", "E1", "J", true, true, 100))
	ingest(t, db, engine.NewEvent("a", "E1", "demand", t0, 0.001, "L/min"))
	r := res(t)(db.Queries().SolveVersion(nil, ""))
	eq(t, "invalid", r.Str("status"), r.Detail().ToMap())
	eq(t, any("reverse_flow"), r.Detail().Get("reason"))
	isTrue(t, slices.Equal([]string{"e1-j"}, texts(t, r.Detail().Get("reverseFlowLinks"))), r.Detail().ToMap())
}

// --------------------------------------------- what a run rests on is said ---

func TestARunOnUncertainInputsIsNotLabelledComplete(t *testing.T) {
	db := open(t, checkConfig())
	demoLoad(t, db, t0)
	q := db.Queries()
	eq(t, "complete", res(t)(q.SolveVersion(nil, "")).Str("quality"))
	ingest(t, db, event("u1", "EQ-X", "demand", t0+1, 100.0, "L/min", "uncertain"))
	eq(t, "uncertain", res(t)(q.AggZone("zone_A", "cooling_demand", nil)).Str("quality"))
	r := res(t)(q.SolveVersion(nil, ""))
	eq(t, "valid", r.Str("status"))
	eq(t, "uncertain", r.Str("quality"))
	eq(t, any(1), r.Detail().Get("uncertainInputs"))
}

func TestAJunctionWhoseDemandReadingWentBadIsAMissingInputNotZero(t *testing.T) {
	db := open(t, checkConfig())
	demoLoad(t, db, t0)
	q := db.Queries()
	ingest(t, db, engine.NewEvent("j1", "BRANCH-A", "demand", t0+1, 500, "L/min"))
	eq(t, 790.0, num(res(t)(q.SolveVersion(nil, "")).Detail().Get("suppliedDemand")))
	ingest(t, db, event("j2", "BRANCH-A", "demand", t0+2, math.NaN(), "", "bad"))
	r := res(t)(q.SolveVersion(nil, ""))
	eq(t, "invalid", r.Str("status"), r.Detail().ToMap())
	eq(t, any("missing_input"), r.Detail().Get("reason"))
	isTrue(t, slices.Equal([]string{"BRANCH-A"}, texts(t, r.Detail().Get("missingInputAssets"))), r.Detail().ToMap())
	eq(t, any(1), r.Detail().Get("missingInputs"))
	// A junction that never reported a demand draws nothing; that is not an input at all.
	eq(t, "valid", res(t)(q.SolveVersion(ver(1), "")).Str("status"))
}

func TestANetworkWithoutAnySupplyIsNotAValidRun(t *testing.T) {
	db := open(t, checkConfig())
	q := db.Queries()
	eq(t, any("no_supply"), res(t)(q.SolveVersion(nil, "")).Detail().Get("reason"), "an empty database")
	apply(t, db,
		model.AddAsset("J", model.Junction, "", 0),
		model.AddAsset("E", model.Equipment, "z", 0),
		model.AddLink("je", "J", "E", false, true, 10))
	ingest(t, db, engine.NewEvent("1", "E", "demand", t0, 0, "L/min"))
	r := res(t)(q.SolveVersion(nil, ""))
	eq(t, "invalid", r.Str("status"))
	eq(t, any("no_supply"), r.Detail().Get("reason"))
	eq(t, "partial", r.Str("quality"))
	// With a supply elsewhere, equipment it cannot reach is counted even when it draws nothing.
	apply(t, db, model.AddAsset("S", model.Supply, "", 400), model.AddAsset("E2", model.Equipment, "z", 0), model.AddLink("se2", "S", "E2", false, true, 10))
	ingest(t, db, engine.NewEvent("2", "E2", "demand", t0, 10, "L/min"))
	ok := res(t)(q.SolveVersion(nil, ""))
	eq(t, "valid", ok.Str("status"), ok.Detail().ToMap())
	eq(t, any(2), ok.Detail().Get("assetsWithoutSupply"))
}

func TestADemandTheSupplyHeadCannotCarryIsNotValid(t *testing.T) {
	db := open(t, checkConfig())
	demoLoad(t, db, t0)
	q := db.Queries()
	fork(t, db, "s")
	patch(t, db, "s", engine.PatchValue("EQ-X", state.Demand, 50_000))
	r := res(t)(q.SolveScenario("s", ""))
	eq(t, "invalid", r.Str("status"), r.Detail().ToMap())
	eq(t, any("negative_head"), r.Detail().Get("reason"))
	isTrue(t, slices.Contains(texts(t, r.Detail().Get("negativeHeadAssets")), "EQ-X"), r.Detail().ToMap())
	cmp := res(t)(q.Compare("s", ""))
	eq(t, any("invalid"), om(t, cmp.Detail().Get("model")).Get("after"))
	eq(t, "invalid", cmp.Str("status"))
}

// ----------------------------------------------------------- limits of a run ---

// longChain is a chain of n assets below a supply; only the last one is equipment.
func longChain(n int) []model.Op {
	ops := []model.Op{model.AddAsset("S", model.Supply, "", 400)}
	for i := 1; i < n; i++ {
		kind := model.Junction
		if i == n-1 {
			kind = model.Equipment
		}
		from := "S"
		if i > 1 {
			from = "j" + strconv.Itoa(i-1)
		}
		ops = append(ops, model.AddAsset("j"+strconv.Itoa(i), kind, "", 0))
		ops = append(ops, model.AddLink("l"+strconv.Itoa(i), from, "j"+strconv.Itoa(i), false, true, 1000))
	}
	return ops
}

func TestTheIterationLimitGrowsWithTheNetworkAndARunHasATimeLimit(t *testing.T) {
	eq(t, 50_000, solver.IterationsFor(100))
	eq(t, 120_000, solver.IterationsFor(60_000))
	eq(t, math.MaxInt32, solver.IterationsFor(math.MaxInt32))
	n := 4000
	// A long chain needs about as many iterations as it has links; it converges...
	db := open(t, quick())
	apply(t, db, longChain(n)...)
	ingest(t, db, engine.NewEvent("e", "j"+strconv.Itoa(n-1), "demand", t0, 10, "L/min"))
	r := res(t)(db.Queries().SolveVersion(nil, ""))
	eq(t, "valid", r.Str("status"), r.Detail().ToMap())
	near(t, 400-10.0*float64(n-1)/1000, num(om(t, r.Detail().Get("minHead")).Get("kPa")), 1e-4)
	isTrue(t, num(r.Detail().Get("iterations")) >= float64(n-2), r.Detail().ToMap())
	closeDB(t, db)
	// ...unless it is not given the time, and then it says why it stopped.
	c := quick()
	c.SolveTimeLimitMillis = 1
	c.BeforeSolve = func() {}
	db = open(t, c)
	apply(t, db, longChain(60_000)...)
	ingest(t, db, engine.NewEvent("e", "j59999", "demand", t0, 10, "L/min"))
	start := time.Now()
	r = res(t)(db.Queries().SolveVersion(nil, ""))
	eq(t, "invalid", r.Str("status"))
	eq(t, any("not_converged"), r.Detail().Get("reason"))
	eq(t, any("time_limit"), r.Detail().Get("stoppedBy"))
	isTrue(t, time.Since(start) < 5*time.Second, "the limit of 1 ms was passed by far")
}

// A run that starts from the base solution is taken only if it converges within its budget;
// otherwise the full run decides.
func TestAWarmStartThatDoesNotConvergeIsNotTheResult(t *testing.T) {
	for _, budget := range []int{0, 3, 200_000} {
		c := quick()
		c.WarmStartIterations = budget
		db := open(t, c)
		n := 400
		apply(t, db, longChain(n)...)
		last := "j" + strconv.Itoa(n-1)
		ingest(t, db, engine.NewEvent("e", last, "demand", t0, 10, "L/min"))
		q := db.Queries()
		eq(t, "valid", res(t)(q.SolveVersion(nil, "")).Str("status"))
		fork(t, db, "s")
		patch(t, db, "s", engine.PatchValue(last, state.Demand, 500))
		r := res(t)(q.SolveScenario("s", ""))
		eq(t, "valid", r.Str("status"), "budget ", budget, ": ", r.Detail().ToMap())
		want := "full"
		if budget > n {
			want = "warm_start"
		}
		eq(t, any(want), r.Detail().Get("path"), "budget ", budget)
		near(t, 400-500.0*float64(n-1)/1000, num(om(t, r.Detail().Get("minHead")).Get("kPa")), 1e-4, "budget ", budget)
		closeDB(t, db)
	}
}

// ------------------------------------------------------------------ scenarios ---

// A patch over a reading that was uncertain, late or missing is counted for what it is in
// every way a scenario sum is worked out.
func TestAPatchOverAnUncertainOrMissingReadingIsCountedRight(t *testing.T) {
	c := checkConfig()
	c.DenseMinLanes = 2
	db := plant(t, c)
	q := db.Queries()
	ingest(t, db, event("1", "X", "demand", t0, 100, "L/min", "uncertain"), d("2", "Y", t0, 50))
	base := res(t)(q.AggZone("zone_A", "demand", nil))
	eq(t, "partial", base.Str("quality"))
	eq(t, any(1), base.Detail().Get("uncertain"))
	fork(t, db, "x")
	fork(t, db, "z")
	fork(t, db, "none")
	patch(t, db, "x", engine.PatchValue("X", state.Demand, 110))
	patch(t, db, "z", engine.PatchValue("Z", state.Demand, 40))
	type want struct {
		value                      float64
		quality                    string
		usable, missing, uncertain int
	}
	wants := map[string]want{
		"x":    {160, "partial", 2, 1, 0},
		"z":    {190, "uncertain", 3, 0, 1},
		"none": {150, "partial", 2, 1, 1},
	}
	for name, w := range wants {
		r := res(t)(q.AggZoneScenario(name, "zone_A", "demand"))
		eq(t, w.value, r.Num("value"), name)
		eq(t, w.quality, r.Str("quality"), name)
		eq(t, any(w.usable), r.Detail().Get("usable"), name)
		eq(t, any(w.missing), r.Detail().Get("missing"), name)
		eq(t, any(w.uncertain), r.Detail().Get("uncertain"), name)
		eq(t, any("base_sum_plus_patches"), r.Detail().Get("source"), name)
		for _, mode := range []string{"sparse", "dense", ""} {
			lane := om(t, plain(t, res(t)(q.AggZoneAllScenarios("zone_A", "demand", mode)).Get("value"))[name])
			eq(t, any(w.value), lane.Get("value"), name, " ", mode)
			eq(t, any(w.quality), lane.Get("quality"), name, " ", mode)
			eq(t, any(w.missing), lane.Get("missing"), name, " ", mode)
			eq(t, any(w.uncertain), lane.Get("uncertain"), name, " ", mode)
			isTrue(t, slices.Equal(lane.Keys(), []string{"value", "quality", "snapshot", "topology", "stale", "missing", "uncertain"}), lane.Keys())
		}
	}
	all := res(t)(q.AggZoneAllScenarios("zone_A", "demand", ""))
	eq(t, any(3), all.Detail().Get("scenarios"))
	eq(t, any(1), all.Detail().Get("baseSnapshots"))
	eq(t, any(0), all.Detail().Get("sparseGroups"))
	eq(t, any(1), all.Detail().Get("denseTiles"))
	eq(t, any(1), res(t)(q.AggZoneAllScenarios("zone_A", "demand", "sparse")).Detail().Get("sparseGroups"))
	// Compared with the base, a zone whose members differ in number has no delta.
	cmp := res(t)(q.Compare("z", ""))
	zone := om(t, plain(t, cmp.Detail().Get("zoneDemand"))["zone_A"])
	isTrue(t, zone.Get("delta") == nil, zone.ToMap())
	eq(t, any(1), zone.Get("missingBefore"))
	eq(t, any(0), zone.Get("missingAfter"))
	eq(t, "partial", cmp.Str("quality"))
}

func TestAnUnknownZoneInAllScenariosIsAnErrorAndEveryLaneSaysHowFreshItIs(t *testing.T) {
	db := open(t, checkConfig())
	demoLoad(t, db, t0)
	q := db.Queries()
	eq(t, "UNKNOWN_ZONE", refused(t)(q.AggZoneAllScenarios("no_such_zone", "demand", "")), "with no scenario at all")
	fork(t, db, "plan")
	_, err := q.AggZoneAllScenarios("no_such_zone", "demand", "")
	eq(t, "UNKNOWN_ZONE", code(t, err))
	eq(t, 404, err.(*engine.Error).Status)
	fresh := res(t)(q.AggZoneAllScenarios("zone_A", "demand", ""))
	lane := om(t, plain(t, fresh.Get("value"))["plan"])
	eq(t, any(false), lane.Get("stale"))
	eq(t, any("T1"), lane.Get("topology"))
	eq(t, any("V1/T1"), fresh.Get("latest"))
	ingest(t, db, engine.NewEvent("n1", "EQ-X", "demand", t0+1, 1, "L/min"))
	apply(t, db, model.SetAssetZone("EQ-Y", "zone_B"))
	all := res(t)(q.AggZoneAllScenarios("zone_A", "demand", ""))
	lane = om(t, plain(t, all.Get("value"))["plan"])
	eq(t, any(true), lane.Get("stale"))
	eq(t, any("V2/T2"), all.Get("latest"))
	eq(t, any(190.0), lane.Get("value"), "the scenario still answers for the version it was forked from")
	// A zone that only the base of a scenario knows is still a zone.
	apply(t, db, model.SetAssetZone("EQ-X", "zone_B"), model.SetAssetZone("EQ-Z", "zone_B"))
	eq(t, int32(-1), db.Current().Topology.Zone("zone_A"))
	eq(t, any(190.0), om(t, plain(t, res(t)(q.AggZoneAllScenarios("zone_A", "demand", "")).Get("value"))["plan"]).Get("value"))
}

func TestTheScenarioLimitHoldsUnderConcurrentForks(t *testing.T) {
	most := 0
	for round := 0; round < 60; round++ {
		c := checkConfig()
		c.MaxScenarios = 2
		db := open(t, c)
		demoLoad(t, db, t0)
		const goroutines = 8
		start := make(chan struct{})
		var refusedForks atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < goroutines; i++ {
			name := "s" + strconv.Itoa(i%6)
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if _, err := db.Queries().Fork(name, nil); err != nil {
					refusedForks.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()
		exist := len(list(t, db.Queries().ShowScenarios().Get("value")))
		most = max(most, exist)
		eq(t, goroutines-exist, int(refusedForks.Load()))
		isTrue(t, exist <= 2, exist, " scenarios exist, the limit is 2")
		closeDB(t, db)
	}
	eq(t, 2, most)
}

func TestAllScenariosTogetherHoldABoundedAmountOfState(t *testing.T) {
	c := checkConfig()
	c.BlockNodes = 8
	c.MaxScenarioBytes = 2000
	db := open(t, c)
	ops := []model.Op{model.AddAsset("S", model.Supply, "", 400)}
	for i := 0; i < 400; i++ {
		ops = append(ops, model.AddAsset("e"+strconv.Itoa(i), model.Equipment, "z", 0))
		ops = append(ops, model.AddLink("l"+strconv.Itoa(i), "S", "e"+strconv.Itoa(i), false, true, 10))
	}
	apply(t, db, ops...)
	q := db.Queries()
	held := func() int64 { return db.Describe()["scenarioBytes"].(int64) }
	fork(t, db, "a")
	fork(t, db, "b")
	// One block of demand is 8 assets x 8 bytes, plus its quality bytes.
	patch(t, db, "a", engine.PatchValue("e0", state.Demand, 1))
	one := held()
	isTrue(t, one > 0 && one < 200, "one patched block counts ", one, " bytes")
	var everything []engine.Patch
	for i := 0; i < 400; i++ {
		everything = append(everything, engine.PatchValue("e"+strconv.Itoa(i), state.Demand, 2))
	}
	_, err := q.Patch("b", everything)
	eq(t, "MEMORY_LIMIT", code(t, err))
	eq(t, 413, err.(*engine.Error).Status)
	// The refused patch changed nothing and counted nothing.
	eq(t, any(0), scenarioRow(t, db, 1).Get("patches"))
	eq(t, any(0), scenarioRow(t, db, 1).Get("revision"))
	isTrue(t, res(t)(q.AggZoneScenario("b", "z", "demand")).Get("value") == nil, "the refused patch left values behind")
	eq(t, one, held())
	// A patch that does not add to what a scenario already holds is always possible.
	patch(t, db, "a", engine.PatchValue("e1", state.Demand, 3))
	eq(t, one, held())
	// Dropping gives the room back.
	res(t)(q.Drop("a"))
	eq(t, int64(0), held())
	patch(t, db, "b", everything[:100]...)
	isTrue(t, held() > 0, "the patch of b counts nothing")
}

func TestListingAndAggregatingScenariosDoNotWaitForARunningModel(t *testing.T) {
	c := checkConfig()
	gate := newSolveGate()
	var runs atomic.Int32
	c.BeforeSolve = func() {
		runs.Add(1)
		gate.hold()
	}
	db := open(t, c)
	demoLoad(t, db, t0)
	q := db.Queries()
	fork(t, db, "plan")
	fork(t, db, "other")
	var wg sync.WaitGroup
	errs := make([]error, 2)
	solve := func(i int) {
		defer wg.Done()
		_, errs[i] = q.SolveScenario("plan", "")
	}
	wg.Add(1)
	go solve(0)
	wait(t, gate.inSolve, 5*time.Second, "the model run to start")
	wg.Add(1)
	go solve(1)
	start := time.Now()
	eq(t, 2, len(list(t, q.ShowScenarios().Get("value"))))
	eq(t, any(190.0), om(t, plain(t, res(t)(q.AggZoneAllScenarios("zone_A", "demand", "")).Get("value"))["plan"]).Get("value"))
	eq(t, 190.0, res(t)(q.AggZoneScenario("plan", "zone_A", "demand")).Num("value"))
	patch(t, db, "other", engine.PatchValue("EQ-X", state.Demand, 1))
	isTrue(t, time.Since(start) < 3*time.Second, "reads waited for the model run")
	close(gate.release)
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	// The second request waited for the first and used its result.
	eq(t, int32(1), runs.Load())
	eq(t, any("valid"), scenarioRow(t, db, 1).Get("solved"))
}

func TestConcurrentSolvesOfOneSnapshotRunTheModelOnce(t *testing.T) {
	c := checkConfig()
	var runs atomic.Int32
	gate := make(chan struct{})
	c.BeforeSolve = func() {
		runs.Add(1)
		select {
		case <-gate:
		case <-time.After(10 * time.Second):
		}
	}
	db := open(t, c)
	demoLoad(t, db, t0)
	var status [8]string
	var wg, started sync.WaitGroup
	for i := range status {
		wg.Add(1)
		started.Add(1)
		go func() {
			defer wg.Done()
			started.Done()
			if r, err := db.Queries().SolveVersion(nil, ""); err == nil {
				status[i] = r.Str("status")
			}
		}()
	}
	// Every request is on its way; give each the time to pin the version it will solve.
	started.Wait()
	time.Sleep(300 * time.Millisecond)
	// A commit does not wait for the run either.
	isTrue(t, ingest(t, db, engine.NewEvent("during", "EQ-X", "demand", t0+1, 5, "L/min")).Committed, "the commit was not made")
	close(gate)
	wg.Wait()
	eq(t, int32(1), runs.Load())
	for _, s := range status {
		eq(t, "valid", s)
	}
}

func TestAStatementThatRacedWithADropDoesNotAnswerForAScenarioThatIsGone(t *testing.T) {
	c := checkConfig()
	gate := newSolveGate()
	c.BeforeSolve = gate.hold
	db := open(t, c)
	demoLoad(t, db, t0)
	q := db.Queries()
	fork(t, db, "plan")
	var out string
	done := make(chan struct{})
	go func() {
		defer close(done)
		r, err := q.SolveScenario("plan", "")
		if err != nil {
			if e, ok := err.(*engine.Error); ok {
				out = e.Code
			} else {
				out = err.Error()
			}
			return
		}
		out = r.Str("status")
	}()
	wait(t, gate.inSolve, 5*time.Second, "the model run to start")
	res(t)(q.Drop("plan"))
	fork(t, db, "plan")
	close(gate.release)
	wait(t, done, 10*time.Second, "the model run to end")
	eq(t, "UNKNOWN_SCENARIO", out)
	eq(t, any("not_solved"), scenarioRow(t, db, 0).Get("solved"))
}

func TestAResultOfAnOlderRevisionIsNotKeptAsTheScenariosResult(t *testing.T) {
	c := checkConfig()
	gate := newSolveGate()
	c.BeforeSolve = gate.hold
	db := open(t, c)
	demoLoad(t, db, t0)
	q := db.Queries()
	fork(t, db, "plan")
	var out *engine.QueryResult
	var outErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		out, outErr = q.SolveScenario("plan", "")
	}()
	wait(t, gate.inSolve, 5*time.Second, "the model run to start")
	patch(t, db, "plan", engine.PatchValue("EQ-X", state.Demand, 150), engine.PatchLink("A-Y", false))
	close(gate.release)
	wait(t, done, 10*time.Second, "the model run to end")
	if outErr != nil {
		t.Fatal(outErr)
	}
	// The run answers for the revision it was started on, and says which.
	eq(t, any(0), out.Get("revision"))
	// EQ-X at its committed 100 L/min: 10 kPa below its branch, which lies below the supply.
	near(t, 385.7321428571429, num(om(t, out.Detail().Get("minHead")).Get("kPa")), 1e-6)
	eq(t, any("not_solved"), scenarioRow(t, db, 0).Get("solved"))
	now := res(t)(q.SolveScenario("plan", ""))
	eq(t, any(1), now.Get("revision"))
	eq(t, "invalid", now.Str("status"), "EQ-Y is cut off and still draws 50 L/min")
	eq(t, any("unsupplied_demand"), now.Detail().Get("reason"))
}

// A patch replaces the open mask of a scenario by a new one; it never writes into the one a
// running model may hold.
func TestAPatchDoesNotChangeTheLinkStatesARunningModelHolds(t *testing.T) {
	c := checkConfig()
	gate := newSolveGate()
	c.BeforeSolve = gate.hold
	db := open(t, c)
	demoLoad(t, db, t0)
	q := db.Queries()
	fork(t, db, "plan")
	// The scenario has link states of its own from here on, though none differs yet.
	patch(t, db, "plan", engine.PatchLink("A-Z", true))
	var out *engine.QueryResult
	var outErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		out, outErr = q.SolveScenario("plan", "")
	}()
	wait(t, gate.inSolve, 5*time.Second, "the model run to start")
	patch(t, db, "plan", engine.PatchLink("A-Y", false))
	close(gate.release)
	wait(t, done, 10*time.Second, "the model run to end")
	if outErr != nil {
		t.Fatal(outErr)
	}
	// The run was started on revision 1, where EQ-Y was still fed.
	eq(t, any(1), out.Get("revision"))
	eq(t, "valid", out.Str("status"), out.Detail().ToMap())
	near(t, 385.7321428571429, num(om(t, out.Detail().Get("minHead")).Get("kPa")), 1e-6)
	eq(t, any("unsupplied_demand"), res(t)(q.SolveScenario("plan", "")).Detail().Get("reason"))
	eq(t, any(1), res(t)(q.TraceScenario("plan", "EQ-Y", "", "")).Get("value"))
	eq(t, any(8), res(t)(q.Trace("EQ-Y", "", "", nil)).Get("value"), "the patch reached the committed link states")
}

// The lists of a model result are sorted and hold at most twenty ids; the count beside them
// says how many there are.
func TestTheListsOfAModelResultAreSortedAndCutToTwenty(t *testing.T) {
	db := open(t, checkConfig())
	q := db.Queries()
	ops := []model.Op{model.AddAsset("S", model.Supply, "", 400)}
	for i := 29; i >= 0; i-- {
		id := "e" + strconv.Itoa(i)
		ops = append(ops, model.AddAsset(id, model.Equipment, "z", 0), model.AddLink("l"+id, id, "S", true, true, 0.01))
	}
	apply(t, db, ops...)
	first20 := func(prefix string) []string {
		var ids []string
		for i := 0; i < 30; i++ {
			ids = append(ids, prefix+strconv.Itoa(i))
		}
		slices.Sort(ids)
		return ids[:20]
	}
	r := res(t)(q.SolveVersion(nil, ""))
	eq(t, any("missing_input"), r.Detail().Get("reason"))
	eq(t, any(30), r.Detail().Get("missingInputs"))
	isTrue(t, slices.Equal(first20("e"), texts(t, r.Detail().Get("missingInputAssets"))), r.Detail().ToMap())
	// Every link points at the supply, so feeding the equipment is flow against all of them.
	var events []engine.SensorEvent
	for i := 0; i < 30; i++ {
		events = append(events, d("d"+strconv.Itoa(i), "e"+strconv.Itoa(i), t0, 1))
	}
	ingest(t, db, events...)
	r = res(t)(q.SolveVersion(nil, ""))
	eq(t, any("reverse_flow"), r.Detail().Get("reason"), r.Detail().ToMap())
	isTrue(t, slices.Equal(first20("le"), texts(t, r.Detail().Get("reverseFlowLinks"))), r.Detail().ToMap())
	// A demand of 10 L/min over a conductance of 0.01 needs 1000 kPa: every head is below zero.
	fork(t, db, "s")
	var ps []engine.Patch
	for i := 0; i < 30; i++ {
		ps = append(ps, engine.PatchValue("e"+strconv.Itoa(i), state.Demand, 10))
	}
	patch(t, db, "s", ps...)
	r = res(t)(q.SolveScenario("s", ""))
	eq(t, any("negative_head"), r.Detail().Get("reason"), r.Detail().ToMap())
	eq(t, any(30), r.Detail().Get("negativeHeads"))
	isTrue(t, slices.Equal(first20("e"), texts(t, r.Detail().Get("negativeHeadAssets"))), r.Detail().ToMap())
	// Cut off from the supply, all of them are unsupplied.
	ps = ps[:0]
	for i := 0; i < 30; i++ {
		ps = append(ps, engine.PatchLink("le"+strconv.Itoa(i), false))
	}
	patch(t, db, "s", ps...)
	r = res(t)(q.SolveScenario("s", ""))
	eq(t, any("unsupplied_demand"), r.Detail().Get("reason"), r.Detail().ToMap())
	eq(t, any(30), r.Detail().Get("unsupplied"))
	isTrue(t, slices.Equal(first20("e"), texts(t, r.Detail().Get("unsuppliedAssets"))), r.Detail().ToMap())
}

func TestCompareShowsAVirtualValveAndDoesNotCallAPartialSumComplete(t *testing.T) {
	db := open(t, checkConfig())
	demoLoad(t, db, t0)
	ingest(t, db, event("b1", "EQ-X", "demand", t0+1, math.NaN(), "", "bad"))
	q := db.Queries()
	fork(t, db, "s")
	patch(t, db, "s", engine.PatchLink("A-Y", false))
	r := res(t)(q.Compare("s", ""))
	links := plain(t, r.Detail().Get("changedLinks"))
	eq(t, 1, len(links))
	eq(t, any("open"), om(t, links["A-Y"]).Get("before"))
	eq(t, any("closed"), om(t, links["A-Y"]).Get("after"))
	eq(t, "complete", r.Str("quality"))
	patch(t, db, "s", engine.PatchValue("EQ-X", state.Demand, 100), engine.PatchLink("A-Y", true))
	r2 := res(t)(q.Compare("s", ""))
	eq(t, 0, len(plain(t, r2.Detail().Get("changedLinks"))), "opened again: no difference")
	zone := om(t, plain(t, r2.Detail().Get("zoneDemand"))["zone_A"])
	eq(t, any(90.0), zone.Get("before"))
	eq(t, any(190.0), zone.Get("after"))
	// The base sum leaves EQ-X out; 100 is not what the scenario adds.
	isTrue(t, zone.Has("delta") && zone.Get("delta") == nil, "a delta over different members: ", zone.ToMap())
	eq(t, any(1), zone.Get("missingBefore"))
	eq(t, "partial", r2.Str("quality"))
}

func TestAPatchTheModelWouldIgnoreIsRefused(t *testing.T) {
	db := open(t, checkConfig())
	demoLoad(t, db, t0)
	q := db.Queries()
	fork(t, db, "s")
	_, err := q.Patch("s", []engine.Patch{engine.PatchValue("PCW-SUPPLY", state.Demand, 55)})
	eq(t, "BAD_PATCH", code(t, err))
	eq(t, "'PCW-SUPPLY' is a supply and has no demand", err.Error())
	// Other fields of a supply may be set.
	patch(t, db, "s", engine.PatchValue("PCW-SUPPLY", state.Pressure, 400))
}

// ------------------------------------------------------------------- language ---

func TestTheDocumentedModelNamesCanBeWrittenAndResultsSayWhatTheyAre(t *testing.T) {
	db := open(t, checkConfig())
	demoLoad(t, db, t0)
	q := db.Queries()
	eq(t, "linear-network-v1", res(t)(q.SolveVersion(nil, "validated_model")).Str("modelVersion"))
	eq(t, "valid", res(t)(q.SolveVersion(nil, "linear-network-v1")).Str("status"))
	eq(t, "valid", res(t)(q.SolveVersion(nil, "linear_network_v1")).Str("status"))
	eq(t, "valid", res(t)(q.SolveVersion(nil, "Linear-Network-V1")).Str("status"))
	eq(t, "UNKNOWN_MODEL", refused(t)(q.SolveVersion(nil, "epanet")))
	eq(t, "UNKNOWN_MODEL", refused(t)(q.SolveScenario("p", "epanet")))
	fork(t, db, "p")
	solved := res(t)(q.SolveScenario("p", "linear-network-v1"))
	traced := res(t)(q.TraceScenario("p", "EQ-X", "", "UPSTREAM"))
	eq(t, "model", solved.Str("inputs"))
	eq(t, "virtual", solved.Str("basis"))
	eq(t, "upstream", traced.Str("direction"))
	eq(t, "any", res(t)(q.TraceScenario("p", "EQ-X", "", "")).Str("direction"))
}

func TestASubtreeSumSaysThatItIgnoresTheStateOfLinks(t *testing.T) {
	db := open(t, checkConfig())
	apply(t, db,
		model.AddAsset("S", model.Supply, "", 400),
		model.AddAsset("J", model.Junction, "", 0),
		model.AddAsset("E1", model.Equipment, "z", 0),
		model.AddAsset("E2", model.Equipment, "z", 0),
		model.AddLink("s-j", "S", "J", true, true, 1),
		model.AddLink("j-e1", "J", "E1", true, true, 1),
		model.AddLink("j-e2", "J", "E2", true, false, 1))
	ingest(t, db, engine.NewEvent("a", "E1", "demand", t0, 10, "L/min"), engine.NewEvent("b", "E2", "demand", t0, 5, "L/min"))
	q := db.Queries()
	eq(t, any(2), res(t)(q.Trace("J", "asset", "downstream", nil)).Get("value"), "J and E1 only are reachable")
	for _, version := range []*int64{nil, ver(1)} {
		sub := res(t)(q.SubtreeSum("J", version))
		eq(t, 15.0, sub.Num("value"))
		eq(t, any("structural_tree_ignores_link_state"), sub.Detail().Get("scope"))
	}
	isTrue(t, !res(t)(q.Trace("J", "asset", "downstream", nil)).Has("scope"), "a trace has a scope")
}
