package engine_test

import (
	"fmt"
	"maps"
	"math"
	"math/rand"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/state"
	"github.com/snclabs/plant-flow/internal/testkit"
)

// DifferentialTest.java: the whole engine against the oracle. Long random histories of
// readings, connection changes, layout switches, compilations, checkpoints, restarts,
// historical reads and scenarios. After every step a sample of every query kind must agree
// with the oracle.

// forkModel is what the test knows of one scenario: the oracle at the time of the fork and the
// patches applied since.
type forkModel struct {
	base   *testkit.Oracle
	demand map[string]float64
	links  map[string]bool
}

func history(t *testing.T, seed int64, steps int, forest bool) {
	r := rand.New(rand.NewSource(seed))
	c := testkit.Config()
	c.Dir = filepath.Join(t.TempDir(), "d"+strconv.FormatInt(seed, 10))
	c.BlockNodes = 1 << r.Intn(6)
	c.Retention = 6
	c.Clock = func() int64 { return hourAfter }
	ps := layout.Policies()
	c.Policy = ps[r.Intn(len(ps))]
	c.DenseMinLanes = 3
	o := testkit.NewOracle()
	db, err := engine.Open(c)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	forks := map[string]*forkModel{}
	// Oracle states by data version, for AS OF reads. A version maps to its latest topology.
	byVersion := map[int64]*testkit.Oracle{}
	counts := map[string]int{}
	applyBoth(t, db, o, testkit.Random(r, 40+r.Intn(60), 4, forest))
	for i := 0; i < steps; i++ {
		what := r.Intn(100)
		var kind string
		switch {
		case what < 62:
			kind = "commit"
		case what < 72:
			kind = "layout_switch"
		case what < 76:
			kind = "compile"
		case what < 80:
			kind = "checkpoint"
		case what < 85:
			kind = "restart"
		case what < 93:
			kind = "scenario"
		default:
			kind = "as_of"
		}
		in := testkit.Context(t, "seed %d step %d (%s)", seed, i, kind)
		switch kind {
		case "commit":
			if forest && r.Intn(3) != 0 {
				// Keep the forest a forest: readings only.
				ev := oracleEvents(r, o, "f"+itoa(i)+"_", t0+int64(i)*500, 1+r.Intn(15))
				ingestBoth(in, db, o, ev, hourAfter)
			} else {
				oracleStep(in, r, db, o, i)
			}
		case "layout_switch":
			if _, err := db.SwitchLayout(ps[r.Intn(len(ps))]); err != nil {
				in.Fatal(err)
			}
		case "compile":
			opt := engine.NewOptions()
			expected := int64(0)
			if r.Intn(2) == 0 {
				expected = math.MaxInt64 / 8
			}
			opt.ExpectedRepetitions = &expected
			opt.Repetitions = 1
			opt.Lambda = 0
			if _, err := db.Compiler().Compile(opt); err != nil {
				in.Fatal(err)
			}
		case "checkpoint":
			checkpoint(in, db)
		case "restart":
			closeDB(in, db)
			clear(forks)
			clear(byVersion)
			c.Policy = ps[r.Intn(len(ps))]
			c.BlockNodes = 1 << r.Intn(6)
			if db, err = engine.Open(c); err != nil {
				in.Fatal(err)
			}
		case "scenario":
			differentialScenario(in, r, db, o, forks, i)
		default:
			differentialAsOf(in, r, db, byVersion)
		}
		counts[kind]++
		byVersion[o.DataVersion] = o.Copy()
		for len(byVersion) > c.Retention {
			delete(byVersion, slices.Min(slices.Collect(maps.Keys(byVersion))))
		}
		testkit.Verify(in, db, o, r, 3)
		verifyForks(in, db, forks, r)
	}
	eq(t, int64(0), db.Stats().IncrementalMismatch.Load(), "incremental mismatches")
	for _, e := range db.Epochs() {
		// Only scenarios hold pins at rest.
		isTrue(t, e["pins"].(int64) <= int64(len(forks)), "leaked pin on ", e)
	}
	closeDB(t, db)
	for _, k := range []string{"commit", "layout_switch", "restart", "scenario"} {
		isTrue(t, counts[k] > 0, "the history of seed ", seed, " had no ", k)
	}
}

func sortedNames[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}

func differentialScenario(t testing.TB, r *rand.Rand, db *engine.DB, o *testkit.Oracle, forks map[string]*forkModel, i int) {
	t.Helper()
	q := db.Queries()
	if len(forks) >= 5 || (len(forks) > 0 && r.Intn(4) == 0) {
		names := sortedNames(forks)
		name := names[r.Intn(len(names))]
		res(t)(q.Drop(name))
		delete(forks, name)
		return
	}
	var name string
	var f *forkModel
	if len(forks) == 0 || r.Intn(2) == 0 {
		name = "s" + itoa(i)
		res(t)(q.Fork(name, nil))
		f = &forkModel{base: o.Copy(), demand: map[string]float64{}, links: map[string]bool{}}
		forks[name] = f
	} else {
		names := sortedNames(forks)
		name = names[r.Intn(len(names))]
		f = forks[name]
	}
	ids := f.base.Assets.IDs()
	links := f.base.Links.IDs()
	var patches []engine.Patch
	for k := 1 + r.Intn(5); k > 0; k-- {
		if len(links) > 0 && r.Intn(4) == 0 {
			l := links[r.Intn(len(links))]
			open := r.Intn(2) == 0
			patches = append(patches, engine.PatchLink(l, open))
			f.links[l] = open
		} else {
			id := ids[r.Intn(len(ids))]
			v := float64(r.Intn(80_000)) / 1000.0
			if f.base.Assets.Get(id).Kind == "supply" {
				// A supply has a head, not a demand: the patch is refused and nothing is applied.
				eq(t, "BAD_PATCH", refused(t)(q.Patch(name, []engine.Patch{engine.PatchValue(id, state.Demand, v)})), "a demand patch of a supply")
				continue
			}
			patches = append(patches, engine.PatchValue(id, state.Demand, v))
			f.demand[id] = v
		}
	}
	if len(patches) == 0 {
		return
	}
	res(t)(q.Patch(name, patches))
}

func verifyForks(t testing.TB, db *engine.DB, forks map[string]*forkModel, r *rand.Rand) {
	t.Helper()
	q := db.Queries()
	names := sortedNames(forks)
	for _, name := range names {
		f := forks[name]
		for _, a := range f.base.Assets.Values() {
			if a.Zone != "" && r.Intn(3) == 0 {
				testkit.Sum(t, res(t)(q.AggZoneScenario(name, a.Zone, "cooling_demand")), f.base.ZoneDemand(a.Zone, f.demand), "scenario "+name+" zone "+a.Zone)
			}
		}
		ids := f.base.Assets.IDs()
		start := ids[r.Intn(len(ids))]
		testkit.Trace(t, res(t)(q.TraceScenario(name, start, "asset", "any")), f.base, f.base.Reach([]string{start}, "any", f.links), "scenario "+name+" trace "+start)
	}
	if len(forks) >= 2 {
		// The batch over all scenarios, in both execution modes, agrees with each one alone.
		zone := ""
		for _, a := range forks[names[0]].base.Assets.Values() {
			if a.Zone != "" {
				zone = a.Zone
				break
			}
		}
		if zone != "" {
			sparse := res(t)(q.AggZoneAllScenarios(zone, "cooling_demand", "sparse")).ToMap()["value"]
			dense := res(t)(q.AggZoneAllScenarios(zone, "cooling_demand", "dense")).ToMap()["value"]
			if !reflect.DeepEqual(sparse, dense) {
				t.Fatalf("sparse and dense differ for %s:\n%v\n%v", zone, sparse, dense)
			}
		}
	}
}

func differentialAsOf(t testing.TB, r *rand.Rand, db *engine.DB, byVersion map[int64]*testkit.Oracle) {
	t.Helper()
	if len(byVersion) == 0 {
		return
	}
	versions := slices.Sorted(maps.Keys(byVersion))
	v := versions[r.Intn(len(versions))]
	then := byVersion[v]
	name := "V" + strconv.FormatInt(v, 10)
	retained := false
	for _, m := range db.Versions() {
		retained = retained || m["snapshot"] == name
	}
	q := db.Queries()
	for _, a := range then.Assets.Values() {
		if a.Zone == "" {
			continue
		}
		if !retained {
			eq(t, "VERSION_NOT_RETAINED", refused(t)(q.AggZone(a.Zone, "cooling_demand", &v)), "as of "+name)
			return
		}
		what := fmt.Sprintf("as of %s zone %s", name, a.Zone)
		result := res(t)(q.AggZone(a.Zone, "cooling_demand", &v))
		testkit.Sum(t, result, then.ZoneDemand(a.Zone, nil), what)
		eq(t, name, result.Str("snapshot"), what)
		eq(t, "T"+strconv.FormatInt(then.TopologyVersion, 10), result.Str("topology"), what)
	}
}

// histories runs four histories per unit of scale, each with a seed of its own, side by side.
func histories(t *testing.T, firstSeed int64, forest bool) {
	for seed := firstSeed; seed < firstSeed+4*int64(testkit.Scale()); seed++ {
		t.Run("seed"+strconv.FormatInt(seed, 10), func(t *testing.T) {
			t.Parallel()
			history(t, seed, 250, forest)
		})
	}
}

func TestLoopedNetworks(t *testing.T) {
	histories(t, 100, false)
}

func TestVerifiedTrees(t *testing.T) {
	histories(t, 200, true)
}
