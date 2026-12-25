package engine_test

import (
	"math/rand"
	"reflect"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/state"
	"github.com/snclabs/plant-flow/internal/testkit"
)

// ScenarioTest.sparseDenseAndScanAgreeForManyScenarios in its original form: the expected sums
// come from the oracle of the test kit. (TestSparseDenseAndScanAgreeForManyScenarios in
// scenario_test.go keeps the demand of every asset in a map of its own.)
func TestSparseDenseAndScanAgreeForManyScenariosAgainstTheOracle(t *testing.T) {
	r := rand.New(rand.NewSource(81))
	for round := 0; round < 6*testkit.Scale(); round++ {
		c := testkit.Config()
		c.BlockNodes = 1 << (1 + r.Intn(5))
		c.DenseMinLanes = 4
		db := open(t, c)
		o := testkit.NewOracle()
		applyBoth(t, db, o, testkit.Random(r, 150, 4, false))
		ingestBoth(t, db, o, oracleEvents(r, o, "e", t0, 200), farFuture)
		q := db.Queries()
		ids := o.Assets.IDs()
		patches := map[string]map[string]float64{}
		bases := map[string]*testkit.Oracle{}
		lanes := 1 + r.Intn(40)
		for k := 0; k < lanes; k++ {
			name := "s" + itoa(k)
			// Some scenarios fork from a later version, so the batch spans base snapshots.
			if k == lanes/2 {
				ingestBoth(t, db, o, oracleEvents(r, o, "m", t0+50_000, 60), farFuture)
			}
			fork(t, db, name)
			bases[name] = o.Copy()
			mine := map[string]float64{}
			var list []engine.Patch
			for j := r.Intn(12); j > 0; j-- {
				id := ids[r.Intn(len(ids))]
				v := float64(r.Intn(100_000)) / 1000.0
				if o.Assets.Get(id).Kind == "supply" {
					continue // a supply has a head, not a demand
				}
				mine[id] = v
				list = append(list, engine.PatchValue(id, state.Demand, v))
			}
			if len(list) > 0 {
				patch(t, db, name, list...)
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
			eq(t, lanes, len(sparse), "lanes")
			for k := 0; k < lanes; k++ {
				name := "s" + itoa(k)
				want := bases[name].ZoneDemand(zone, patches[name])
				got := plain(t, sparse[name])
				if want.Usable == 0 {
					isTrue(t, got["value"] == nil, name, " ", zone, ": a sum without usable members has a value")
				} else {
					eq(t, any(float64(want.Sum)/1000.0), got["value"], name, " ", zone)
				}
				testkit.Sum(t, res(t)(q.AggZoneScenario(name, zone, "cooling_demand")), want, name+" "+zone)
			}
			isTrue(t, num(denseResult.Detail().Get("denseTiles")) >= 1, "no dense tile")
		}
		eq(t, "UNSUPPORTED", refused(t)(q.AggZoneAllScenarios("z0", "avg_pressure", "")), "a metric that is not demand")
		closeDB(t, db)
	}
}
