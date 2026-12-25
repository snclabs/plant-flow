package engine_test

import (
	"math"
	"math/rand"
	"strconv"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
)

// Helpers for the tests of the query side.

// ver is a data version as the queries take it.
func ver(n int64) *int64 {
	return &n
}

// res returns the result of a query, which must not have been refused. Use it as
// res(t)(q.AggZone(...)).
func res(t testing.TB) func(*engine.QueryResult, error) *engine.QueryResult {
	return func(r *engine.QueryResult, err error) *engine.QueryResult {
		t.Helper()
		if err != nil {
			t.Fatalf("query refused: %v", err)
		}
		return r
	}
}

// refused returns the code of the refusal of a query, which must have been refused. Use it as
// refused(t)(q.AggZone(...)).
func refused(t testing.TB) func(*engine.QueryResult, error) string {
	return func(r *engine.QueryResult, err error) string {
		t.Helper()
		if err == nil {
			t.Fatalf("the query was answered, not refused: %v", r.ToMap())
		}
		return code(t, err)
	}
}

// om is a value of a result that must be an ordered map.
func om(t testing.TB, v any) *engine.OrderedMap {
	t.Helper()
	m, ok := v.(*engine.OrderedMap)
	if !ok || m == nil {
		t.Fatalf("want an ordered map, got %T (%v)", v, v)
	}
	return m
}

// plain is a value of a result that must be a map without order.
func plain(t testing.TB, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("want a map, got %T (%v)", v, v)
	}
	return m
}

// list is a value of a result that must be a list.
func list(t testing.TB, v any) []any {
	t.Helper()
	l, ok := v.([]any)
	if !ok {
		t.Fatalf("want a list, got %T (%v)", v, v)
	}
	return l
}

// texts is a value of a result that must be a list of texts.
func texts(t testing.TB, v any) []string {
	t.Helper()
	l, ok := v.([]string)
	if !ok {
		t.Fatalf("want a list of texts, got %T (%v)", v, v)
	}
	return l
}

// num is a value of a result as a number; NaN when it is none.
func num(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case int32:
		return float64(n)
	}
	return math.NaN()
}

// scenarioRow returns row i of SHOW SCENARIOS.
func scenarioRow(t testing.TB, db *engine.DB, i int) *engine.OrderedMap {
	t.Helper()
	rows := list(t, db.Queries().ShowScenarios().Get("value"))
	if i >= len(rows) {
		t.Fatalf("no scenario %d: there are %d", i, len(rows))
	}
	return om(t, rows[i])
}

// fork forks a scenario from the latest version; patch patches it. Both must be accepted.
func fork(t testing.TB, db *engine.DB, name string) *engine.QueryResult {
	t.Helper()
	return res(t)(db.Queries().Fork(name, nil))
}

func patch(t testing.TB, db *engine.DB, name string, patches ...engine.Patch) *engine.QueryResult {
	t.Helper()
	return res(t)(db.Queries().Patch(name, patches))
}

// demoLoad loads the model of the demonstration (Demo.load in Java): one supply header, two
// branch junctions joined by a loop, and two zones of equipment.
func demoLoad(t testing.TB, db *engine.DB, now int64) {
	t.Helper()
	apply(t, db,
		model.AddAsset("PCW-SUPPLY", model.Supply, "", 400),
		model.AddAsset("BRANCH-A", model.Junction, "", 0),
		model.AddAsset("BRANCH-B", model.Junction, "", 0),
		model.AddAsset("EQ-X", model.Equipment, "zone_A", 0),
		model.AddAsset("EQ-Y", model.Equipment, "zone_A", 0),
		model.AddAsset("EQ-Z", model.Equipment, "zone_A", 0),
		model.AddAsset("EQ-P", model.Equipment, "zone_B", 0),
		model.AddAsset("EQ-Q", model.Equipment, "zone_B", 0),
		model.AddLink("MAIN-A", "PCW-SUPPLY", "BRANCH-A", false, true, 40),
		model.AddLink("MAIN-B", "PCW-SUPPLY", "BRANCH-B", false, true, 40),
		model.AddLink("LOOP-AB", "BRANCH-A", "BRANCH-B", false, true, 15),
		model.AddLink("A-X", "BRANCH-A", "EQ-X", true, true, 10),
		model.AddLink("A-Y", "BRANCH-A", "EQ-Y", true, true, 10),
		model.AddLink("A-Z", "BRANCH-A", "EQ-Z", true, true, 10),
		model.AddLink("B-P", "BRANCH-B", "EQ-P", true, true, 10),
		model.AddLink("B-Q", "BRANCH-B", "EQ-Q", true, true, 10))
	ingest(t, db,
		engine.NewEvent("demo-1", "EQ-X", "demand", now, 100, "L/min"),
		engine.NewEvent("demo-2", "EQ-Y", "demand", now, 50, "L/min"),
		engine.NewEvent("demo-3", "EQ-Z", "demand", now, 40, "L/min"),
		engine.NewEvent("demo-4", "EQ-P", "demand", now, 70, "L/min"),
		engine.NewEvent("demo-5", "EQ-Q", "demand", now, 30, "L/min"),
		engine.NewEvent("demo-6", "EQ-X", "temperature", now, 21.5, "degC"),
		engine.NewEvent("demo-7", "EQ-Y", "temperature", now, 22.0, "degC"),
		engine.NewEvent("demo-8", "EQ-Z", "temperature", now, 23.5, "degC"))
}

// loaded is a plant with a demand reading for every piece of equipment (ScenarioTest.loaded).
func loaded(t testing.TB, c *engine.Config) *engine.DB {
	t.Helper()
	db := plant(t, c)
	ingest(t, db, d("1", "X", t0, 100), d("2", "Y", t0, 50), d("3", "Z", t0, 40), d("4", "P", t0, 7))
	return db
}

// ------------------------------------------------------- synthetic networks ---

// network is a generated network: the operations that build it, and the ids of its equipment
// and zones. The functions below build the networks of the Java TopologyGenerator with zones
// that follow the piping; they stand in for it until the generator is ported, and shuffle the
// assets with math/rand instead of java.util.Random.
type network struct {
	ops       []model.Op
	equipment []string
	zones     []string
}

func finishNetwork(assets, links []model.Op, equipment []string, seed int64) network {
	used := map[string]bool{}
	var zones []string
	for i := range assets {
		if z := assets[i].Zone; z != "" && !used[z] {
			used[z] = true
			zones = append(zones, z)
		}
	}
	// Only the zones that have a member, in the order of their numbers.
	number := func(z string) int {
		n, _ := strconv.Atoi(z[len("zone_"):])
		return n
	}
	for i := 1; i < len(zones); i++ {
		for j := i; j > 0 && number(zones[j]) < number(zones[j-1]); j-- {
			zones[j], zones[j-1] = zones[j-1], zones[j]
		}
	}
	rand.New(rand.NewSource(seed)).Shuffle(len(assets), func(i, j int) { assets[i], assets[j] = assets[j], assets[i] })
	return network{ops: append(assets, links...), equipment: equipment, zones: zones}
}

// treeNet is a tree with the given fan-out below the supply S0. Leaves are equipment (EQ<i>),
// inner nodes junctions (J<i>). Zones are whole subtrees at the first level that has at least
// zones nodes.
func treeNet(n, fanout, zones int, seed int64) network {
	var assets, links []model.Op
	var equipment []string
	levelStart, levelSize := 0, 1
	for levelSize < zones && levelStart+levelSize < n {
		levelStart += levelSize
		levelSize *= fanout
	}
	// Equipment below each node, for sizing the link that feeds it.
	below := make([]int, n)
	for i := n - 1; i >= 1; i-- {
		if i*fanout+1 >= n {
			below[i] = 1
		}
		below[(i-1)/fanout] += below[i]
	}
	ids := make([]string, n)
	for i := 0; i < n; i++ {
		leaf := i*fanout+1 >= n
		kind := model.Junction
		switch {
		case i == 0:
			ids[i] = "S0"
			kind = model.Supply
		case leaf:
			ids[i] = "EQ" + strconv.Itoa(i)
			kind = model.Equipment
		default:
			ids[i] = "J" + strconv.Itoa(i)
		}
		zone := ""
		if i >= levelStart {
			a := i
			for (a-1)/fanout >= levelStart {
				a = (a - 1) / fanout
			}
			zone = "zone_" + strconv.Itoa((a-levelStart)%zones)
		}
		head := 0.0
		if i == 0 {
			head = 400
		}
		assets = append(assets, model.AddAsset(ids[i], kind, zone, head))
		if leaf && i != 0 {
			equipment = append(equipment, ids[i])
		}
		if i > 0 {
			links = append(links, model.AddLink("L"+strconv.Itoa(i), ids[(i-1)/fanout], ids[i], false, true, 10.0*float64(max(1, below[i]))))
		}
	}
	return finishNetwork(assets, links, equipment, seed)
}

// ringNet is a ring main of junctions (J<r>, joined by the links R<r>) fed by the supply S0
// over the link F0, with spur pieces of equipment on every junction. Zones are consecutive
// arcs of the ring.
func ringNet(n, spur, zones int, seed int64) network {
	ring := max(3, (n-1)/(spur+1))
	var assets, links []model.Op
	var equipment []string
	assets = append(assets, model.AddAsset("S0", model.Supply, "", 400))
	// The main carries half of everything each way; sized so the far side keeps its head.
	main := math.Max(200.0, 0.5*float64(ring)*float64(ring)*float64(max(1, spur))/7.0)
	for r := 0; r < ring; r++ {
		zone := "zone_" + strconv.Itoa(r*zones/ring)
		j := "J" + strconv.Itoa(r)
		assets = append(assets, model.AddAsset(j, model.Junction, zone, 0))
		links = append(links, model.AddLink("R"+strconv.Itoa(r), j, "J"+strconv.Itoa((r+1)%ring), false, true, main))
		for k := 0; k < spur; k++ {
			id := "EQ" + strconv.Itoa(r) + "_" + strconv.Itoa(k)
			assets = append(assets, model.AddAsset(id, model.Equipment, zone, 0))
			links = append(links, model.AddLink("P"+strconv.Itoa(r)+"_"+strconv.Itoa(k), j, id, false, true, 20))
			equipment = append(equipment, id)
		}
	}
	links = append(links, model.AddLink("F0", "S0", "J0", false, true, math.Max(500.0, 10.0*float64(ring)*float64(max(1, spur)))))
	return finishNetwork(assets, links, equipment, seed)
}

// meshNet is a w x h grid of equipment (EQ<x>_<y>) joined to its right and lower neighbour,
// fed by the supply S0 at a corner over the link F0. Zones are rectangular tiles of the grid.
func meshNet(w, h, zones int, seed int64) network {
	var assets, links []model.Op
	var equipment []string
	tiles := max(1, int(math.Round(math.Sqrt(float64(zones)))))
	cells := float64(w) * float64(h)
	assets = append(assets, model.AddAsset("S0", model.Supply, "", 400))
	name := func(x, y int) string { return "EQ" + strconv.Itoa(x) + "_" + strconv.Itoa(y) }
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			id := name(x, y)
			tile := (y*tiles/h)*tiles + x*tiles/w
			assets = append(assets, model.AddAsset(id, model.Equipment, "zone_"+strconv.Itoa(tile%zones), 0))
			equipment = append(equipment, id)
			if x+1 < w {
				links = append(links, model.AddLink("H"+strconv.Itoa(x)+"_"+strconv.Itoa(y), id, name(x+1, y), false, true, math.Max(80.0, 2.0*cells)))
			}
			if y+1 < h {
				links = append(links, model.AddLink("V"+strconv.Itoa(x)+"_"+strconv.Itoa(y), id, name(x, y+1), false, true, math.Max(80.0, 2.0*cells)))
			}
		}
	}
	links = append(links, model.AddLink("F0", "S0", "EQ0_0", false, true, math.Max(1000.0, 10.0*cells)))
	return finishNetwork(assets, links, equipment, seed)
}

// netDemand is one demand reading per piece of equipment, 1.000 to 100.999 L/min.
func netDemand(net network, eventTime, seed int64, idPrefix string) []engine.SensorEvent {
	r := rand.New(rand.NewSource(seed))
	out := make([]engine.SensorEvent, 0, len(net.equipment))
	for i, id := range net.equipment {
		v := 1 + float64(r.Intn(100_000))/1000.0
		out = append(out, engine.NewEvent(idPrefix+strconv.Itoa(i), id, "demand", eventTime, v, "L/min"))
	}
	return out
}

// loadedNet opens a database with a generated network under a layout policy and a block size,
// and a demand reading for every piece of equipment.
func loadedNet(t testing.TB, net network, policy layout.Policy, blockNodes int) *engine.DB {
	t.Helper()
	c := checkConfig()
	c.Policy = policy
	c.BlockNodes = blockNodes
	db := open(t, c)
	apply(t, db, net.ops...)
	ingest(t, db, netDemand(net, t0, 3, "e")...)
	return db
}
