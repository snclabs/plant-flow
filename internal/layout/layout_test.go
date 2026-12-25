package layout_test

import (
	"math/rand"
	"slices"
	"strings"
	"testing"

	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
)

func TestEveryPolicyGivesAValidLayoutOfRandomNetworks(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for round := 0; round < 60*scale(); round++ {
		n := 1 + r.Intn(120)
		topo := topology(t, randomNet(r, n, 1+r.Intn(5), round%2 == 0))
		for _, p := range layout.Policies() {
			order := layout.Order(topo, p, int64(round), layout.NoWeights)
			if !layout.IsPermutation(order, n) {
				t.Fatalf("%v is not a permutation", p)
			}
			if !slices.Equal(order, layout.Order(topo, p, int64(round), layout.NoWeights)) {
				t.Fatalf("%v is not deterministic", p)
			}
			l := mustBuild(t, topo, order, p, 7, 16)
			if msg := l.Validate(topo); msg != "" {
				t.Fatalf("%v: %s", p, msg)
			}
			if l.Epoch != 7 {
				t.Fatalf("epoch %d", l.Epoch)
			}
			// The adjacency arrays hold exactly the links of the topology, by id.
			seen := map[string]bool{}
			for u := 0; u < l.N; u++ {
				prev := int32(-1)
				for e := l.Offset[u]; e < l.Offset[u+1]; e++ {
					if l.Neighbor[e] < prev {
						t.Fatalf("%v: neighbours are not ascending", p)
					}
					prev = l.Neighbor[e]
					link := l.EdgeLink[e]
					from := topo.AssetIDs[topo.LinkFrom[link]]
					to := topo.AssetIDs[topo.LinkTo[link]]
					here := topo.AssetIDs[l.Slot[u]]
					there := topo.AssetIDs[l.Slot[l.Neighbor[e]]]
					if !((from == here && to == there) || (to == here && from == there)) {
						t.Fatalf("%v: entry %d does not join the ends of its link", p, e)
					}
					want := layout.DirUp
					mark := "<"
					if from == here {
						want = layout.DirDown
						mark = ">"
					}
					if !topo.LinkDirected[link] {
						want = 3
					}
					if l.EdgeDir[e] != want {
						t.Fatalf("%v: direction %d, want %d", p, l.EdgeDir[e], want)
					}
					seen[topo.LinkIDs[link]+mark] = true
				}
			}
			if len(seen) != 2*topo.LinkCount() {
				t.Fatalf("%v: %d entries for %d links", p, len(seen), topo.LinkCount())
			}
			open := l.OpenMask(topo)
			if len(open) != len(l.EdgeLink) {
				t.Fatalf("%v: open mask of %d entries", p, len(open))
			}
			for e := range open {
				if open[e] != topo.LinkOpen[l.EdgeLink[e]] {
					t.Fatalf("%v: open flag of entry %d", p, e)
				}
			}
			// Zone members are exactly the assets of the zone, in ascending physical order.
			for z := range topo.Zones {
				count := 0
				for s := 0; s < n; s++ {
					if int(topo.AssetZone[s]) == z {
						count++
						if _, found := slices.BinarySearch(l.ZoneMembers[z], l.Phys[s]); !found {
							t.Fatalf("%v: slot %d is missing from zone %d", p, s, z)
						}
					}
				}
				if count != len(l.ZoneMembers[z]) {
					t.Fatalf("%v: zone %d has %d members, want %d", p, z, len(l.ZoneMembers[z]), count)
				}
				if !slices.IsSorted(l.ZoneMembers[z]) {
					t.Fatalf("%v: members of zone %d are not ascending", p, z)
				}
			}
			for u := 0; u < l.N; u++ {
				if l.ZoneOfPhys[u] != topo.AssetZone[l.Slot[u]] {
					t.Fatalf("%v: zone of physical index %d", p, u)
				}
			}
		}
	}
}

func TestRejectsBadInput(t *testing.T) {
	topo := small(t)
	for _, c := range []struct {
		order      []int32
		blockNodes int
		want       string
	}{
		{[]int32{0, 1, 2, 2}, 8, "order is not a permutation of the assets"},
		{[]int32{0, 1, 2}, 8, "order is not a permutation of the assets"},
		{[]int32{0, 1, 2, 3}, 12, "block size must be a power of two"},
		{[]int32{0, 1, 2, 3}, 0, "block size must be a power of two"},
		{[]int32{0, 1, 2, -1}, 8, "order is not a permutation of the assets"},
		{nil, 8, "order is not a permutation of the assets"},
	} {
		l, err := layout.Build(topo, c.order, layout.DFS, 1, c.blockNodes)
		if err == nil || l != nil || err.Error() != c.want {
			t.Fatalf("build %v, %d: %v, want %q", c.order, c.blockNodes, err, c.want)
		}
	}
	if _, err := layout.ParsePolicy("spiral"); err == nil || err.Error() != "unknown layout policy 'spiral'" {
		t.Fatalf("spiral: %v", err)
	}
	if _, err := layout.ParseOptionalPolicy(nil); err == nil || err.Error() != "layout policy is missing" {
		t.Fatalf("no policy: %v", err)
	}
	if p, err := layout.ParsePolicy(" Zone_Blocks "); err != nil || p != layout.ZoneBlocks {
		t.Fatalf("Zone_Blocks: %v, %v", p, err)
	}
	if layout.IsPermutation(nil, 0) {
		t.Fatal("no order at all passed for a permutation")
	}
}

func TestEmptyTopologyHasAnEmptyLayout(t *testing.T) {
	l := build(t, model.EmptyTopology(), layout.DFS)
	if l.N != 0 || l.BlockCount() != 0 {
		t.Fatalf("n %d, blocks %d", l.N, l.BlockCount())
	}
	if l.Tree == nil {
		t.Fatalf("no tree: %s", l.TreeReason)
	}
	if msg := l.Validate(model.EmptyTopology()); msg != "" {
		t.Fatal(msg)
	}
}

func TestTreeIndexMatchesTheOracleUnderEveryLayout(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	for round := 0; round < 40*scale(); round++ {
		ops := randomNet(r, 2+r.Intn(80), 3, true)
		topo := topology(t, ops)
		o := newRef(ops)
		if !o.isVerifiedTree() {
			t.Fatal("the reference does not see a verified tree")
		}
		want := make([]map[string]bool, topo.AssetCount())
		for s, id := range topo.AssetIDs {
			want[s] = o.subtree(id)
		}
		for _, p := range layout.Policies() {
			l := build(t, topo, p)
			if l.Tree == nil {
				t.Fatalf("%v: %s", p, l.TreeReason)
			}
			tree := l.Tree
			if p == layout.DFS && !tree.Contiguous {
				t.Fatal("depth-first order must make subtrees contiguous")
			}
			for s := 0; s < l.N; s++ {
				u := l.Phys[s]
				// The subtree is the preorder interval [tin, tin + size).
				ids := map[string]bool{}
				for k := int32(0); k < tree.Size[u]; k++ {
					ids[topo.AssetIDs[l.Slot[tree.Pre[tree.Tin[u]+k]]]] = true
				}
				if len(ids) != len(want[s]) {
					t.Fatalf("%v: subtree of %s has %d members, want %d", p, topo.AssetIDs[s], len(ids), len(want[s]))
				}
				for id := range want[s] {
					if !ids[id] {
						t.Fatalf("%v: subtree of %s lacks %s", p, topo.AssetIDs[s], id)
					}
				}
				if !ids[topo.AssetIDs[s]] {
					t.Fatalf("%v: subtree of %s lacks its own root", p, topo.AssetIDs[s])
				}
				if tree.Pre[tree.Tin[u]] != u {
					t.Fatalf("%v: preorder and its inverse disagree at %d", p, u)
				}
				if par := tree.Parent[u]; par >= 0 {
					if !(tree.Tin[par] < tree.Tin[u] && tree.Tin[u] < tree.Tin[par]+tree.Size[par]) {
						t.Fatalf("%v: %d lies outside the interval of its parent", p, u)
					}
				}
			}
		}
	}
}

func TestDepthFirstLayoutMakesEverySubtreeOneRange(t *testing.T) {
	topo := topology(t, genTree(500, 3, 4, 9))
	dfs := build(t, topo, layout.DFS)
	if dfs.Tree == nil || !dfs.Tree.Contiguous {
		t.Fatalf("depth-first layout is not contiguous: %s", dfs.TreeReason)
	}
	for u := 0; u < dfs.N; u++ {
		if int(dfs.Tree.Tin[u]) != u {
			t.Fatalf("tin[%d] = %d", u, dfs.Tree.Tin[u])
		}
	}
	if build(t, topo, layout.Random).Tree.Contiguous {
		t.Fatal("a random layout has contiguous subtrees")
	}
	if build(t, topo, layout.BFS).Tree.Contiguous {
		t.Fatal("a breadth-first layout has contiguous subtrees")
	}
}

func TestLoopsParallelLinksAndTwoSuppliesAreNotAVerifiedTree(t *testing.T) {
	base := []model.Op{
		model.AddAsset("S", model.Supply, "", 1),
		model.AddAsset("A", model.Junction, "", 0),
		model.AddAsset("B", model.Equipment, "", 0),
		model.AddLink("1", "S", "A", false, true, 1),
		model.AddLink("2", "A", "B", false, true, 1),
	}
	with := func(more ...model.Op) *layout.Layout {
		return build(t, topology(t, append(slices.Clone(base), more...)), layout.DFS)
	}
	if l := with(); l.Tree == nil || l.TreeReason != "" {
		t.Fatalf("a tree is not seen as one: %s", l.TreeReason)
	}
	l := with(model.AddLink("3", "B", "S", false, true, 1))
	if l.Tree != nil || !strings.Contains(l.TreeReason, "loop") {
		t.Fatalf("loop: %q", l.TreeReason)
	}
	if with(model.AddLink("3", "S", "A", false, true, 1)).Tree != nil {
		t.Fatal("parallel links passed for a tree")
	}
	t2 := with(model.AddAsset("S2", model.Supply, "", 1), model.AddLink("3", "B", "S2", false, true, 1))
	if t2.Tree != nil || !strings.Contains(t2.TreeReason, "supply") {
		t.Fatalf("two supplies: %q", t2.TreeReason)
	}
	// A closed link is still structure: closing the loop's link does not make it a tree.
	if with(model.AddLink("3", "B", "S", false, false, 1)).Tree != nil {
		t.Fatal("a closed link was left out of the structure")
	}
}

func TestRootsDependOnIdsNotOnInsertionOrder(t *testing.T) {
	topo := topology(t, []model.Op{
		model.AddAsset("m", model.Junction, "", 0),
		model.AddAsset("b", model.Junction, "", 0),
		model.AddAsset("s", model.Supply, "", 0),
		model.AddAsset("x", model.Junction, "", 0),
		model.AddAsset("c", model.Junction, "", 0),
		model.AddLink("1", "m", "b", false, true, 1),
		model.AddLink("2", "b", "s", false, true, 1),
		model.AddLink("3", "x", "c", false, true, 1),
	})
	roots := layout.Roots(topo)
	var ids []string
	for _, root := range roots {
		ids = append(ids, topo.AssetIDs[root])
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"c", "s"}) {
		t.Fatalf("roots %v", ids)
	}
	if !slices.IsSorted(roots) {
		t.Fatalf("roots are not in ascending slot order: %v", roots)
	}
}

func TestZoneBlocksKeepEveryZoneContiguous(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	for round := 0; round < 20; round++ {
		topo := topology(t, randomNet(r, 200, 6, false))
		l := build(t, topo, layout.ZoneBlocks)
		for z, members := range l.ZoneMembers {
			for i := 1; i < len(members); i++ {
				if members[i] != members[i-1]+1 {
					t.Fatalf("zone %d is not one range: %v", z, members)
				}
			}
		}
	}
}

func TestAccessWeightedPutsTheHottestZoneFirst(t *testing.T) {
	topo := topology(t, randomNet(rand.New(rand.NewSource(4)), 300, 5, false))
	w := make([]float64, len(topo.Zones))
	w[3] = 100
	w[1] = 50
	order := layout.Order(topo, layout.AccessWeighted, 0, layout.Weights{ZoneWeight: w})
	l := mustBuild(t, topo, order, layout.AccessWeighted, 1, 16)
	if l.ZoneMembers[3][0] != 0 {
		t.Fatalf("the hottest zone starts at %d", l.ZoneMembers[3][0])
	}
	if int(l.ZoneMembers[1][0]) != len(l.ZoneMembers[3]) {
		t.Fatalf("the second zone starts at %d, want %d", l.ZoneMembers[1][0], len(l.ZoneMembers[3]))
	}
	// Without usable weights it falls back to zone order.
	plain := layout.ZoneBlocksOrder(topo, nil)
	if !slices.Equal(plain, layout.Order(topo, layout.AccessWeighted, 0, layout.Weights{ZoneWeight: make([]float64, 1)})) {
		t.Fatal("weights of the wrong length were not ignored")
	}
	if !slices.Equal(plain, layout.Order(topo, layout.AccessWeighted, 0, layout.NoWeights)) {
		t.Fatal("no weights did not give zone order")
	}
	if !slices.Equal(plain, layout.Order(topo, layout.ZoneBlocks, 0, layout.Weights{ZoneWeight: w})) {
		t.Fatal("zone_blocks used the weights")
	}
}

func TestRcmNarrowsTheBandOfAGrid(t *testing.T) {
	topo := topology(t, genMesh(30, 30, 4, 5))
	random := bandwidth(build(t, topo, layout.Random))
	rcm := bandwidth(build(t, topo, layout.RCM))
	if !(rcm*5 < random) {
		t.Fatalf("rcm %d random %d", rcm, random)
	}
	if rcm > 64 {
		t.Fatalf("rcm bandwidth %d", rcm)
	}
}

func bandwidth(l *layout.Layout) int64 {
	worst := int64(0)
	for u := 0; u < l.N; u++ {
		for e := l.Offset[u]; e < l.Offset[u+1]; e++ {
			d := int64(l.Neighbor[e]) - int64(u)
			worst = max(worst, d, -d)
		}
	}
	return worst
}

func TestCostFormulaMatchesAHandCount(t *testing.T) {
	// Eight assets in blocks of four. A group {0,1,2,3} lies in one block: no split pair.
	topo := topology(t, randomNet(rand.New(rand.NewSource(5)), 8, 0, true))
	l := mustBuild(t, topo, layout.InsertionOrder(topo), layout.Insertion, 1, 4)
	eq := func(what string, got, want float64) {
		t.Helper()
		if got != want {
			t.Fatalf("%s = %v, want %v", what, got, want)
		}
	}
	eq("split pairs of {0,1,2,3}", layout.SplitPairs(l, []int32{0, 1, 2, 3}), 0)
	eq("blocks of {0,1,2,3}", float64(layout.BlocksTouched(l, []int32{0, 1, 2, 3})), 1)
	eq("runs of {3,1,2,0}", float64(layout.Runs(l, []int32{3, 1, 2, 0})), 1)
	// {0,1,4,5}: two per block, 6 pairs in all, 2 inside blocks, 4 split.
	eq("split pairs of {0,1,4,5}", layout.SplitPairs(l, []int32{0, 1, 4, 5}), 4)
	eq("blocks of {0,1,4,5}", float64(layout.BlocksTouched(l, []int32{0, 1, 4, 5})), 2)
	eq("runs of {0,1,4,5}", float64(layout.Runs(l, []int32{0, 1, 4, 5})), 2)
	// {0,4,5,6}: counts 1 and 3 -> (16 - 10) / 2 = 3.
	eq("split pairs of {0,4,5,6}", layout.SplitPairs(l, []int32{0, 4, 5, 6}), 3)
	eq("split pairs of {}", layout.SplitPairs(l, []int32{}), 0)
	// J = sum w * split + lambda * C + mu * M
	c := layout.Evaluate(l, []layout.Group{
		{Label: "a", Weight: 10, Slots: []int32{0, 1, 4, 5}},
		{Label: "b", Weight: 2, Slots: []int32{0, 4, 5, 6}},
	}, 3, 2, 0.5, 8)
	eq("split", c.SplitPairs, 46)
	eq("build penalty", c.BuildPenalty, 6)
	eq("memory penalty", c.MemoryPenalty, 4)
	eq("total", c.Total, 56)
}

func TestSplitPairsEqualsBruteForceCount(t *testing.T) {
	r := rand.New(rand.NewSource(6))
	for round := 0; round < 200; round++ {
		n := 2 + r.Intn(100)
		topo := topology(t, randomNet(r, n, 2, false))
		l := mustBuild(t, topo, layout.RandomOrder(topo, int64(round)), layout.Random, 1, 1<<r.Intn(5))
		// Some distinct slots, in the order they were drawn.
		var group []int32
		for k := 1 + r.Intn(n); k > 0; k-- {
			if s := int32(r.Intn(n)); !slices.Contains(group, s) {
				group = append(group, s)
			}
		}
		brute := int64(0)
		for i := range group {
			for j := i + 1; j < len(group); j++ {
				if l.Block(l.Phys[group[i]]) != l.Block(l.Phys[group[j]]) {
					brute++
				}
			}
		}
		if got := int64(layout.SplitPairs(l, group)); got != brute {
			t.Fatalf("round %d: split pairs %d, want %d", round, got, brute)
		}
		cut := int64(0)
		for k := 0; k < topo.LinkCount(); k++ {
			if l.Block(l.Phys[topo.LinkFrom[k]]) != l.Block(l.Phys[topo.LinkTo[k]]) {
				cut++
			}
		}
		if got := layout.EdgeCut(l); got != cut {
			t.Fatalf("round %d: edge cut %d, want %d", round, got, cut)
		}
	}
}

func TestZoneChangeKeepsTheMappingAndTheGraph(t *testing.T) {
	topo := small(t)
	l := build(t, topo, layout.DFS)
	applied, err := topo.Apply([]model.Op{model.SetAssetZone("J", "z1")})
	if err != nil {
		t.Fatal(err)
	}
	t2 := applied.Topology
	l2, err := l.WithZones(t2)
	if err != nil {
		t.Fatal(err)
	}
	if &l.Phys[0] != &l2.Phys[0] || &l.Neighbor[0] != &l2.Neighbor[0] {
		t.Fatal("the mapping or the graph was copied")
	}
	if l.Epoch != l2.Epoch {
		t.Fatalf("epoch %d became %d", l.Epoch, l2.Epoch)
	}
	if got := len(l2.ZoneMembers[t2.Zone("z1")]); got != 2 {
		t.Fatalf("z1 has %d members", got)
	}
	if msg := l2.Validate(t2); msg != "" {
		t.Fatal(msg)
	}
	if l.Validate(t2) == "" {
		t.Fatal("the layout with the old zones passed for the new topology")
	}
	if l.Bytes() <= 0 {
		t.Fatalf("bytes %d", l.Bytes())
	}
	// The layout the zones were taken from is not changed.
	if got := len(l.ZoneMembers[topo.Zone("z1")]); got != 1 {
		t.Fatalf("the old layout now has %d members in z1", got)
	}
	bigger, err := topo.Apply([]model.Op{model.AddAsset("C", model.Equipment, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.WithZones(bigger.Topology); err == nil || err.Error() != "asset set differs" {
		t.Fatalf("another asset set: %v", err)
	}
}

// From the Java CompilerRegressionTest.
func TestTheLinkCutAmongSomeAssetsEqualsABruteForceCount(t *testing.T) {
	r := rand.New(rand.NewSource(11))
	policies := layout.Policies()
	for round := 0; round < 200; round++ {
		topo := topology(t, randomNet(r, 5+r.Intn(120), 4, false))
		policy := policies[r.Intn(len(policies))]
		block := 1 << r.Intn(5)
		order := layout.Order(topo, policy, 3, layout.Weights{ZoneWeight: make([]float64, len(topo.Zones))})
		l := mustBuild(t, topo, order, policy, 1, block)
		in := make([]bool, l.N)
		var slots []int32
		for s := 0; s < l.N; s++ {
			if r.Intn(3) != 0 {
				in[s] = true
				slots = append(slots, int32(s))
			}
		}
		want := int64(0)
		for k := 0; k < topo.LinkCount(); k++ {
			a := topo.LinkFrom[k]
			b := topo.LinkTo[k]
			if in[a] && in[b] && int(l.Phys[a])/block != int(l.Phys[b])/block {
				want++
			}
		}
		if got := layout.EdgeCutWithin(l, slots); got != want {
			t.Fatalf("case %d: cut %d, want %d", round, got, want)
		}
		all := make([]int32, l.N)
		for s := range all {
			all[s] = int32(s)
		}
		if a, b := layout.EdgeCut(l), layout.EdgeCutWithin(l, all); a != b {
			t.Fatalf("case %d: cut %d, among all assets %d", round, a, b)
		}
	}
}
