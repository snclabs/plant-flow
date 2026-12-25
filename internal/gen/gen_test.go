package gen_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/snclabs/plant-flow/internal/gen"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/solver"
	"github.com/snclabs/plant-flow/internal/state"
)

// t0 is the event time the Java tests start at (IngestTest.T0).
const t0 = int64(1_700_000_000_000)

// network makes a network of a shape: for a mesh a and b are its width and height, otherwise
// the number of assets and the fan-out or the number of spurs.
func network(t testing.TB, shape string, a, b, zones int, seed int64, zoning gen.Zoning) *gen.Network {
	t.Helper()
	var net *gen.Network
	var err error
	switch shape {
	case "tree":
		net, err = gen.Tree(a, b, zones, seed, zoning)
	case "ring":
		net, err = gen.Ring(a, b, zones, seed, zoning)
	case "mesh":
		net, err = gen.Mesh(a, b, zones, seed, zoning)
	default:
		t.Fatalf("unknown shape %q", shape)
	}
	if err != nil {
		t.Fatalf("%s(%d, %d, %d, %d, %s): %v", shape, a, b, zones, seed, zoning.Label(), err)
	}
	return net
}

// topology applies operations to the empty topology (Nets.topology in Java).
func topology(t testing.TB, ops []model.Op) *model.Topology {
	t.Helper()
	a, err := model.EmptyTopology().Apply(ops)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	return a.Topology
}

// build builds the layout of a topology under an ordering.
func build(t testing.TB, top *model.Topology, order []int32, policy layout.Policy, blockNodes int) *layout.Layout {
	t.Helper()
	l, err := layout.Build(top, order, policy, 1, blockNodes)
	if err != nil {
		t.Fatalf("build layout: %v", err)
	}
	return l
}

// set returns the distinct strings of a list.
func set(list []string) map[string]bool {
	out := map[string]bool{}
	for _, s := range list {
		out[s] = true
	}
	return out
}

// The generator part of CompilerRegressionTest.aGeneratedNetworkListsOnlyZonesThatHaveMembers;
// the benchmark part of that test belongs to the benchmark.
func TestAGeneratedNetworkListsOnlyZonesThatHaveMembers(t *testing.T) {
	nets := []*gen.Network{
		network(t, "tree", 30, 4, 64, 1, gen.Aligned),
		network(t, "ring", 200, 7, 64, 1, gen.Aligned),
		network(t, "mesh", 4, 4, 64, 1, gen.Aligned),
		network(t, "tree", 30, 4, 64, 1, gen.CrossCutting),
	}
	for i, net := range nets {
		top := topology(t, net.Ops)
		if !reflect.DeepEqual(set(top.Zones), set(net.Zones)) {
			t.Errorf("network %d: zones of the topology %v, listed %v", i, top.Zones, net.Zones)
		}
		if len(net.Zones) != len(set(net.Zones)) {
			t.Errorf("network %d: a zone is listed twice: %v", i, net.Zones)
		}
		if len(net.Zones) == 0 || len(net.Zones) >= 64 {
			t.Errorf("network %d: %d zones listed; the case must leave some of the 64 names without members", i, len(net.Zones))
		}
	}
	if _, err := gen.ParseZoning("diagonal"); err == nil {
		t.Error("the zoning 'diagonal' was accepted")
	}
	if z, err := gen.ParseZoning("CROSS"); err != nil || z != gen.CrossCutting {
		t.Errorf("ParseZoning(CROSS) = %v, %v", z, err)
	}
}

// Network.Zones is in the order of the zone numbers, not of the names: zone_2 before zone_10.
func TestTheZonesOfANetworkAreListedInNumericOrder(t *testing.T) {
	net := network(t, "tree", 400, 3, 12, 4, gen.CrossCutting)
	want := []string{"zone_0", "zone_1", "zone_2", "zone_3", "zone_4", "zone_5", "zone_6", "zone_7", "zone_8", "zone_9", "zone_10", "zone_11"}
	if !slices.Equal(net.Zones, want) {
		t.Errorf("zones %v, want %v", net.Zones, want)
	}
	// A ring of three junctions has members in three of five arcs only: 0, 1 and 3.
	net = network(t, "ring", 1, 2, 5, 4, gen.Aligned)
	if want := []string{"zone_0", "zone_1", "zone_3"}; !slices.Equal(net.Zones, want) {
		t.Errorf("zones %v, want %v", net.Zones, want)
	}
}

func TestCrossCuttingZonesAreKeptTogetherOnlyByAnOrderThatKnowsTheZones(t *testing.T) {
	for _, shape := range []string{"tree", "ring", "mesh"} {
		a, b := 20_000, 4
		switch shape {
		case "ring":
			b = 7
		case "mesh":
			a, b = 140, 140
		}
		alignedBlocks := blocksPerZone(t, network(t, shape, a, b, 64, 5, gen.Aligned))
		crossBlocks := blocksPerZone(t, network(t, shape, a, b, 64, 5, gen.CrossCutting))
		// Aligned: a structural order already keeps a zone in few blocks.
		// (A depth-first walk of a mesh winds through its tiles, so there the bound is looser.)
		factor := int64(3)
		if shape == "mesh" {
			factor = 5
		}
		if !(alignedBlocks[0] < factor*alignedBlocks[1]) {
			t.Errorf("%s aligned: dfs %d blocks, zone_blocks %d", shape, alignedBlocks[0], alignedBlocks[1])
		}
		// Cross-cutting: it does not, and the zone order needs several times fewer.
		if !(crossBlocks[0] > 4*crossBlocks[1]) {
			t.Errorf("%s cross-cutting: dfs %d blocks, zone_blocks %d", shape, crossBlocks[0], crossBlocks[1])
		}
		if !(crossBlocks[2] > 4*crossBlocks[1]) {
			t.Errorf("%s cross-cutting: rcm %d blocks, zone_blocks %d", shape, crossBlocks[2], crossBlocks[1])
		}
	}
}

// blocksPerZone returns the blocks touched by all zones together under DFS, ZONE_BLOCKS and RCM.
func blocksPerZone(t testing.TB, net *gen.Network) [3]int64 {
	t.Helper()
	top := topology(t, net.Ops)
	var out [3]int64
	for k, policy := range []layout.Policy{layout.DFS, layout.ZoneBlocks, layout.RCM} {
		weights := layout.Weights{ZoneWeight: make([]float64, len(top.Zones))}
		l := build(t, top, layout.Order(top, policy, 3, weights), policy, 512)
		for _, members := range l.ZoneMembers {
			slots := make([]int32, len(members))
			for i, p := range members {
				slots[i] = l.Slot[p]
			}
			out[k] += int64(layout.BlocksTouched(l, slots))
		}
	}
	return out
}

// The generator assertions of CliTest.benchmarkAndGeneratorsInProcess.
func TestGeneratorsInProcess(t *testing.T) {
	// Generated networks are valid, connected, and zoned as asked.
	nets := []*gen.Network{
		network(t, "tree", 1000, 4, 16, 1, gen.Aligned),
		network(t, "ring", 1000, 5, 7, 1, gen.Aligned),
		network(t, "mesh", 20, 30, 9, 1, gen.Aligned),
	}
	for i, net := range nets {
		top := topology(t, net.Ops)
		l := build(t, top, layout.DFSOrder(top), layout.DFS, 64)
		if roots := layout.Roots(top); len(roots) != 1 {
			t.Errorf("network %d: the network must be one component, has %d", i, len(roots))
		}
		if len(net.Zones) != len(top.Zones) {
			t.Errorf("network %d: %d zones listed, the topology has %d", i, len(net.Zones), len(top.Zones))
		}
		if len(net.Equipment) != len(set(net.Equipment)) {
			t.Errorf("network %d: a piece of equipment is listed twice", i)
		}
		if l.N < 600 {
			t.Errorf("network %d: only %d assets", i, l.N)
		}
		if top.Slot(net.Supply) < 0 {
			t.Errorf("network %d: the supply %q is not an asset", i, net.Supply)
		}
	}
	first := network(t, "tree", 50, 2, 4, 3, gen.Aligned)
	second := network(t, "tree", 50, 2, 4, 3, gen.Aligned)
	if !reflect.DeepEqual(first.Ops, second.Ops) {
		t.Error("generation must be repeatable")
	}
	if n := len(gen.Demand(network(t, "mesh", 5, 8, 4, 1, gen.Aligned), 1, 1, "e")); n != 40 {
		t.Errorf("%d demand events for a mesh of 5 x 8, want 40", n)
	}
}

// CompilerRegressionTest.generatedPipesAreSizedSoTheReferenceModelFindsUsableHeads ran the
// model through the query side of the engine. This test hands the same network to the solver
// directly: the supply fixed at its head, the conductance of every open link, and the demand of
// Demand at every piece of equipment, as the engine stores it (in thousandths of a litre per
// minute). The Java test looked at the smallest head; here every head is checked.
func TestGeneratedPipesAreSizedSoTheReferenceModelFindsUsableHeads(t *testing.T) {
	for _, zoning := range gen.Zonings() {
		nets := map[string]*gen.Network{
			"tree": network(t, "tree", 3000, 4, 16, 7, zoning),
			"ring": network(t, "ring", 3000, 7, 16, 7, zoning),
			"mesh": network(t, "mesh", 50, 50, 16, 7, zoning),
		}
		for _, shape := range []string{"tree", "ring", "mesh"} {
			net := nets[shape]
			name := shape + " " + zoning.Label()
			top := topology(t, net.Ops)
			l := build(t, top, layout.DFSOrder(top), layout.DFS, 64)
			// The network as the model runner of the engine hands it to the solver.
			open := l.OpenMask(top)
			g := make([]float64, len(l.EdgeLink))
			for e, link := range l.EdgeLink {
				if open[e] {
					g[e] = top.LinkG[link]
				}
			}
			fixed := make([]bool, l.N)
			fixedHead := make([]float64, l.N)
			supplies := 0
			for p := 0; p < l.N; p++ {
				if s := l.Slot[p]; top.Kinds[s] == model.Supply {
					fixed[p] = true
					fixedHead[p] = top.Heads[s]
					supplies++
				}
			}
			if supplies != 1 || fixedHead[l.Phys[top.Slot(net.Supply)]] != 400 {
				t.Fatalf("%s: %d supplies, head of %s is %v", name, supplies, net.Supply, fixedHead[l.Phys[top.Slot(net.Supply)]])
			}
			demand := make([]float64, l.N)
			events := gen.Demand(net, t0, 3, "e")
			if len(events) != len(net.Equipment) || len(events) == 0 {
				t.Fatalf("%s: %d demand events for %d pieces of equipment", name, len(events), len(net.Equipment))
			}
			for _, e := range events {
				s := top.Slot(e.AssetID)
				if s < 0 || top.Kinds[s] != model.Equipment {
					t.Fatalf("%s: demand for %q, which is not a piece of equipment", name, e.AssetID)
				}
				if e.Value == nil || *e.Value < 1 || *e.Value >= 101 {
					t.Fatalf("%s: demand of %q is %v, want 1.000 to 100.999", name, e.AssetID, e.Value)
				}
				demand[l.Phys[s]] = state.FromFixed(state.ToFixed(*e.Value))
			}
			problem := solver.NewProblem(l.N, l.Offset, l.Neighbor, g, fixed, fixedHead)
			res := solver.Solve(problem, demand, nil, solver.DefaultOptions.WithMaxIterations(solver.IterationsFor(l.N)))
			if !res.Converged {
				t.Errorf("%s: the solve did not converge: stopped by %q after %d iterations, residual %g", name, res.StoppedBy, res.Iterations, res.Residual)
				continue
			}
			if len(res.Unsupplied) != 0 {
				t.Errorf("%s: %d assets with demand are not reached by the supply", name, len(res.Unsupplied))
			}
			minHead := 400.0
			for p := 0; p < l.N; p++ {
				h := res.Head[p]
				if fixed[p] {
					if h != 400 {
						t.Errorf("%s: head of the supply is %v", name, h)
					}
					continue
				}
				// Not (h > 0 && h < 400) also catches NaN.
				if !(h > 0 && h < 400) {
					t.Errorf("%s: head of %s is %v, want strictly between 0 and 400", name, top.AssetIDs[l.Slot[p]], h)
					break
				}
				minHead = min(minHead, h)
			}
			if !(minHead > 0 && minHead < 400) {
				t.Errorf("%s: minimum head %v", name, minHead)
			}
		}
	}
}

func TestZoningNamesAndParsing(t *testing.T) {
	if got := gen.Zonings(); !slices.Equal(got, []gen.Zoning{gen.Aligned, gen.CrossCutting}) {
		t.Errorf("Zonings() = %v", got)
	}
	if gen.Aligned.Label() != "aligned" || gen.CrossCutting.Label() != "cross" {
		t.Errorf("labels %q, %q", gen.Aligned.Label(), gen.CrossCutting.Label())
	}
	if gen.Aligned.String() != "ALIGNED" || gen.CrossCutting.String() != "CROSS_CUTTING" {
		t.Errorf("names %q, %q", gen.Aligned.String(), gen.CrossCutting.String())
	}
	accepted := map[string]gen.Zoning{
		"aligned": gen.Aligned, "Aligned": gen.Aligned, "ALIGNED": gen.Aligned,
		"cross": gen.CrossCutting, "cross_cutting": gen.CrossCutting, "cross-cutting": gen.CrossCutting,
		"Cross_Cutting": gen.CrossCutting, "CROSS-CUTTING": gen.CrossCutting,
	}
	for s, want := range accepted {
		if z, err := gen.ParseZoning(s); err != nil || z != want {
			t.Errorf("ParseZoning(%q) = %v, %v; want %v", s, z, err, want)
		}
	}
	// The empty string stands for Java's null as well. "alİgned" has a capital I with a
	// dot, which no lower-casing of Java turns into the letter i alone.
	for _, s := range []string{"", " aligned", "cross cutting", "crosscutting", "diagonal", "alİgned"} {
		if _, err := gen.ParseZoning(s); err == nil || err.Error() != "zoning must be aligned or cross" {
			t.Errorf("ParseZoning(%q): error %v", s, err)
		}
	}
	for _, z := range gen.Zonings() {
		if back, err := gen.ParseZoning(z.Label()); err != nil || back != z {
			t.Errorf("ParseZoning(%q) = %v, %v", z.Label(), back, err)
		}
	}
}

func TestArgumentsOutOfRangeAreRefused(t *testing.T) {
	cases := []struct {
		shape       string
		a, b, zones int
		want        string
	}{
		{"tree", 1, 2, 1, "tree needs n >= 2, fanout >= 2, zones >= 1"},
		{"tree", 10, 1, 1, "tree needs n >= 2, fanout >= 2, zones >= 1"},
		{"tree", 10, 2, 0, "tree needs n >= 2, fanout >= 2, zones >= 1"},
		{"ring", 10, -1, 1, "ring needs spur >= 0 and zones >= 1"},
		{"ring", 10, 1, 0, "ring needs spur >= 0 and zones >= 1"},
		{"mesh", 0, 1, 1, "mesh needs w >= 1, h >= 1, zones >= 1"},
		{"mesh", 1, 0, 1, "mesh needs w >= 1, h >= 1, zones >= 1"},
		{"mesh", 1, 1, 0, "mesh needs w >= 1, h >= 1, zones >= 1"},
	}
	for _, c := range cases {
		for _, zoning := range gen.Zonings() {
			var net *gen.Network
			var err error
			switch c.shape {
			case "tree":
				net, err = gen.Tree(c.a, c.b, c.zones, 1, zoning)
			case "ring":
				net, err = gen.Ring(c.a, c.b, c.zones, 1, zoning)
			default:
				net, err = gen.Mesh(c.a, c.b, c.zones, 1, zoning)
			}
			if err == nil || err.Error() != c.want || net != nil {
				t.Errorf("%s(%d, %d, %d): network %v, error %v; want the error %q", c.shape, c.a, c.b, c.zones, net != nil, err, c.want)
			}
		}
	}
}

// The Java version never returned from a tree with one aligned zone: the walk to the level the
// zones are taken from did not stop at the root. Here the whole tree, the supply included, is
// that one zone.
func TestATreeWithOneAlignedZoneIsOneZone(t *testing.T) {
	net := network(t, "tree", 40, 3, 1, 2, gen.Aligned)
	if !slices.Equal(net.Zones, []string{"zone_0"}) {
		t.Fatalf("zones %v", net.Zones)
	}
	top := topology(t, net.Ops)
	if top.AssetCount() != 40 || top.LinkCount() != 39 {
		t.Fatalf("%d assets and %d links", top.AssetCount(), top.LinkCount())
	}
	for s := range top.AssetIDs {
		if name, ok := top.ZoneName(int32(s)); !ok || name != "zone_0" {
			t.Errorf("%s is in zone %q (%v)", top.AssetIDs[s], name, ok)
		}
	}
}

// The smallest networks of each shape, spelled out.
func TestTheSmallestNetworks(t *testing.T) {
	head := func(v float64) *float64 { return &v }
	flag := func(v bool) *bool { return &v }
	link := func(id, from, to string, g float64) model.Op {
		return model.Op{Op: model.OpAddLink, ID: id, From: from, To: to, Directed: flag(false), Open: flag(true), Conductance: head(g)}
	}
	asset := func(id, kind, zone string, h float64) model.Op {
		return model.Op{Op: model.OpAddAsset, ID: id, Kind: kind, Zone: zone, Head: head(h)}
	}
	byID := func(a, b model.Op) int {
		switch {
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		}
		return 0
	}
	check := func(name string, net *gen.Network, assets, links []model.Op, equipment, zones []string) {
		t.Helper()
		if len(net.Ops) != len(assets)+len(links) {
			t.Fatalf("%s: %d operations, want %d", name, len(net.Ops), len(assets)+len(links))
		}
		// The assets come first, in an order that depends on the seed; the links follow in
		// the order they were made.
		got := slices.Clone(net.Ops[:len(assets)])
		slices.SortFunc(got, byID)
		slices.SortFunc(assets, byID)
		if !reflect.DeepEqual(got, assets) {
			t.Errorf("%s: assets differ", name)
		}
		if !reflect.DeepEqual(net.Ops[len(assets):], links) {
			t.Errorf("%s: links differ", name)
		}
		if !slices.Equal(net.Equipment, equipment) {
			t.Errorf("%s: equipment %v, want %v", name, net.Equipment, equipment)
		}
		if !slices.Equal(net.Zones, zones) {
			t.Errorf("%s: zones %v, want %v", name, net.Zones, zones)
		}
		if net.Supply != "S0" {
			t.Errorf("%s: supply %q", name, net.Supply)
		}
	}

	// Seven nodes, fan-out two, two zones: the two subtrees below the supply.
	check("tree", network(t, "tree", 7, 2, 2, 1, gen.Aligned),
		[]model.Op{
			asset("S0", "supply", "", 400),
			asset("J1", "junction", "zone_0", 0), asset("J2", "junction", "zone_1", 0),
			asset("EQ3", "equipment", "zone_0", 0), asset("EQ4", "equipment", "zone_0", 0),
			asset("EQ5", "equipment", "zone_1", 0), asset("EQ6", "equipment", "zone_1", 0),
		},
		[]model.Op{
			link("L1", "S0", "J1", 20), link("L2", "S0", "J2", 20),
			link("L3", "J1", "EQ3", 10), link("L4", "J1", "EQ4", 10), link("L5", "J2", "EQ5", 10), link("L6", "J2", "EQ6", 10),
		},
		[]string{"EQ3", "EQ4", "EQ5", "EQ6"}, []string{"zone_0", "zone_1"})

	// The same tree with cross-cutting zones: odd and even nodes.
	check("tree cross", network(t, "tree", 7, 2, 2, 1, gen.CrossCutting),
		[]model.Op{
			asset("S0", "supply", "", 400),
			asset("J1", "junction", "zone_1", 0), asset("J2", "junction", "zone_0", 0),
			asset("EQ3", "equipment", "zone_1", 0), asset("EQ4", "equipment", "zone_0", 0),
			asset("EQ5", "equipment", "zone_1", 0), asset("EQ6", "equipment", "zone_0", 0),
		},
		[]model.Op{
			link("L1", "S0", "J1", 20), link("L2", "S0", "J2", 20),
			link("L3", "J1", "EQ3", 10), link("L4", "J1", "EQ4", 10), link("L5", "J2", "EQ5", 10), link("L6", "J2", "EQ6", 10),
		},
		[]string{"EQ3", "EQ4", "EQ5", "EQ6"}, []string{"zone_0", "zone_1"})

	// A ring of three junctions (the smallest there is) with one spur each.
	check("ring", network(t, "ring", 7, 1, 3, 1, gen.Aligned),
		[]model.Op{
			asset("S0", "supply", "", 400),
			asset("J0", "junction", "zone_0", 0), asset("EQ0_0", "equipment", "zone_0", 0),
			asset("J1", "junction", "zone_1", 0), asset("EQ1_0", "equipment", "zone_1", 0),
			asset("J2", "junction", "zone_2", 0), asset("EQ2_0", "equipment", "zone_2", 0),
		},
		[]model.Op{
			link("R0", "J0", "J1", 200), link("P0_0", "J0", "EQ0_0", 20),
			link("R1", "J1", "J2", 200), link("P1_0", "J1", "EQ1_0", 20),
			link("R2", "J2", "J0", 200), link("P2_0", "J2", "EQ2_0", 20),
			link("F0", "S0", "J0", 500),
		},
		[]string{"EQ0_0", "EQ1_0", "EQ2_0"}, []string{"zone_0", "zone_1", "zone_2"})

	// A mesh of two by two cells with four zones: one tile per cell.
	check("mesh", network(t, "mesh", 2, 2, 4, 1, gen.Aligned),
		[]model.Op{
			asset("S0", "supply", "", 400),
			asset("EQ0_0", "equipment", "zone_0", 0), asset("EQ1_0", "equipment", "zone_1", 0),
			asset("EQ0_1", "equipment", "zone_2", 0), asset("EQ1_1", "equipment", "zone_3", 0),
		},
		[]model.Op{
			link("H0_0", "EQ0_0", "EQ1_0", 80), link("V0_0", "EQ0_0", "EQ0_1", 80),
			link("V1_0", "EQ1_0", "EQ1_1", 80),
			link("H0_1", "EQ0_1", "EQ1_1", 80),
			link("F0", "S0", "EQ0_0", 1000),
		},
		[]string{"EQ0_0", "EQ1_0", "EQ0_1", "EQ1_1"}, []string{"zone_0", "zone_1", "zone_2", "zone_3"})
}
