package kernel_test

import (
	"math/rand"
	"os"
	"slices"
	"strconv"
	"testing"

	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/state"
)

// Helpers for the tests of this package: random and generated networks and a naive reference
// model. They stand in for the Java test helpers Nets, Oracle and TopologyGenerator.

// scale is how much larger the randomised tests run than by default (PLANTFLOW_SCALE).
func scale() int {
	n, err := strconv.Atoi(os.Getenv("PLANTFLOW_SCALE"))
	if err != nil || n < 1 {
		return 1
	}
	return n
}

// randomNet returns a random network of n assets. With forest it has no loops and at most one
// supply per component; otherwise it has loops, parallel links, several supplies, directed and
// closed links.
func randomNet(r *rand.Rand, n, zones int, forest bool) []model.Op {
	var ops []model.Op
	comp := make([]int, n)
	compHasSupply := make([]bool, n)
	for i := 0; i < n; i++ {
		newComponent := i == 0 || r.Intn(12) == 0
		parent := -1
		if !newComponent {
			parent = r.Intn(i)
		}
		comp[i] = i
		if !newComponent {
			comp[i] = comp[parent]
		}
		var kind model.AssetKind
		if r.Intn(8) == 0 && (!forest || !compHasSupply[comp[i]]) {
			kind = model.Supply
			compHasSupply[comp[i]] = true
		} else if r.Intn(3) == 0 {
			kind = model.Junction
		} else {
			kind = model.Equipment
		}
		zone := ""
		if zones > 0 && r.Intn(5) != 0 {
			zone = "z" + strconv.Itoa(r.Intn(zones))
		}
		head := 0.0
		if kind == model.Supply {
			head = float64(300 + r.Intn(200))
		}
		ops = append(ops, model.AddAsset("a"+strconv.Itoa(i), kind, zone, head))
		if parent >= 0 {
			from, to := parent, i
			if r.Intn(2) == 0 {
				from, to = i, parent
			}
			ops = append(ops, model.AddLink("t"+strconv.Itoa(i), "a"+strconv.Itoa(from), "a"+strconv.Itoa(to),
				!forest && r.Intn(5) == 0, forest || r.Intn(10) != 0, float64(1+r.Intn(50))))
		}
	}
	if !forest {
		for k := 0; k < n/3; k++ {
			a := r.Intn(n)
			b := r.Intn(n)
			if a != b {
				ops = append(ops, model.AddLink("x"+strconv.Itoa(k), "a"+strconv.Itoa(a), "a"+strconv.Itoa(b),
					r.Intn(5) == 0, r.Intn(10) != 0, float64(1+r.Intn(50))))
			}
		}
	}
	return ops
}

// topology applies the operations to an empty topology.
func topology(t testing.TB, ops []model.Op) *model.Topology {
	t.Helper()
	applied, err := model.EmptyTopology().Apply(ops)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	return applied.Topology
}

func mustBuild(t testing.TB, topo *model.Topology, order []int32, p layout.Policy, epoch int64, blockNodes int) *layout.Layout {
	t.Helper()
	l, err := layout.Build(topo, order, p, epoch, blockNodes)
	if err != nil {
		t.Fatalf("build %v: %v", p, err)
	}
	return l
}

// emptyState is a state of n assets in which every value is missing.
func emptyState(t testing.TB, n, blockNodes int) *state.PlantState {
	t.Helper()
	s, err := state.EmptyPlantState(n, blockNodes)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// genRing is the ring of the Java TopologyGenerator with aligned zones: a ring main of
// junctions fed by one supply, with spur pieces of equipment on every junction; zones are
// consecutive arcs of the ring. The assets are added in a seeded random order.
func genRing(n, spur, zones int, seed int64) []model.Op {
	ring := max(3, (n-1)/(spur+1))
	var assets, links []model.Op
	assets = append(assets, model.AddAsset("S0", model.Supply, "", 400))
	for r := 0; r < ring; r++ {
		zone := "zone_" + strconv.Itoa(r*zones/ring)
		j := "J" + strconv.Itoa(r)
		assets = append(assets, model.AddAsset(j, model.Junction, zone, 0))
		links = append(links, model.AddLink("R"+strconv.Itoa(r), j, "J"+strconv.Itoa((r+1)%ring), false, true, 200))
		for k := 0; k < spur; k++ {
			id := "EQ" + strconv.Itoa(r) + "_" + strconv.Itoa(k)
			assets = append(assets, model.AddAsset(id, model.Equipment, zone, 0))
			links = append(links, model.AddLink("P"+strconv.Itoa(r)+"_"+strconv.Itoa(k), j, id, false, true, 20))
		}
	}
	links = append(links, model.AddLink("F0", "S0", "J0", false, true, 500))
	rnd := rand.New(rand.NewSource(seed))
	rnd.Shuffle(len(assets), func(i, j int) { assets[i], assets[j] = assets[j], assets[i] })
	return append(assets, links...)
}

// chain returns a network of n assets in one line, a0 - a1 - ... - a(n-1), fed by a0. Every
// second asset is in a zone. A traversal that called itself per asset would need a stack as
// deep as the chain is long.
func chain(n int) []model.Op {
	ops := make([]model.Op, 0, 2*n)
	for i := 0; i < n; i++ {
		kind := model.Equipment
		zone := ""
		if i == 0 {
			kind = model.Supply
		} else if i%2 == 0 {
			zone = "z" + strconv.Itoa(i%3)
		}
		ops = append(ops, model.AddAsset("a"+strconv.Itoa(i), kind, zone, 0))
	}
	for i := 1; i < n; i++ {
		ops = append(ops, model.AddLink("l"+strconv.Itoa(i), "a"+strconv.Itoa(i-1), "a"+strconv.Itoa(i), false, true, 1))
	}
	return ops
}

// refLink is a link of the reference model.
type refLink struct {
	from, to       string
	directed, open bool
}

// ref is a naive reference model of a network, by ids: what the Java tests asked the Oracle.
type ref struct {
	assets []string
	supply map[string]bool
	links  []refLink
}

func newRef(ops []model.Op) *ref {
	o := &ref{supply: map[string]bool{}}
	for _, op := range ops {
		switch op.Op {
		case model.OpAddAsset:
			o.assets = append(o.assets, op.ID)
			o.supply[op.ID] = op.Kind == model.Supply.Label()
		case model.OpAddLink:
			o.links = append(o.links, refLink{from: op.From, to: op.To, directed: *op.Directed, open: *op.Open})
		}
	}
	return o
}

// reach returns the sorted ids reachable from the starts over open links; dir is any,
// downstream or upstream.
func (o *ref) reach(starts []string, dir string) []string {
	seen := map[string]bool{}
	var queue []string
	for _, s := range starts {
		if !seen[s] {
			seen[s] = true
			queue = append(queue, s)
		}
	}
	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]
		for _, l := range o.links {
			if !l.open {
				continue
			}
			v := ""
			if l.from == u && (!l.directed || dir != "upstream") {
				v = l.to
			} else if l.to == u && (!l.directed || dir != "downstream") {
				v = l.from
			}
			if v != "" && !seen[v] {
				seen[v] = true
				queue = append(queue, v)
			}
		}
	}
	return sortedKeys(seen)
}

// undirected returns the same network with no link directed.
func (o *ref) undirected() *ref {
	u := &ref{assets: o.assets, supply: o.supply, links: slices.Clone(o.links)}
	for i := range u.links {
		u.links[i].directed = false
	}
	return u
}

// structure returns the same network with every link open and none directed: the structural
// graph, which the tree index is built on.
func (o *ref) structure() *ref {
	u := o.undirected()
	for i := range u.links {
		u.links[i].open = true
	}
	return u
}

// isVerifiedTree reports whether the structural graph is a forest whose components have at
// most one supply.
func (o *ref) isVerifiedTree() bool {
	s := o.structure()
	done := map[string]bool{}
	components := 0
	for _, id := range o.assets {
		if done[id] {
			continue
		}
		components++
		supplies := 0
		for _, c := range s.reach([]string{id}, "any") {
			done[c] = true
			if o.supply[c] {
				supplies++
			}
		}
		if supplies > 1 {
			return false
		}
	}
	return len(o.links) == len(o.assets)-components
}

// subtree returns the sorted ids of the subtree below an asset, the asset included, in a
// verified tree. The root of a component is its supply with the smallest id, or else its asset
// with the smallest id.
func (o *ref) subtree(asset string) []string {
	s := o.structure()
	comp := s.reach([]string{asset}, "any")
	root := comp[0]
	for _, c := range comp {
		if o.supply[c] != o.supply[root] {
			if o.supply[c] {
				root = c
			}
		} else if c < root {
			root = c
		}
	}
	parent := map[string]string{root: ""}
	queue := []string{root}
	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]
		for _, l := range s.links {
			v := ""
			if l.from == u {
				v = l.to
			} else if l.to == u {
				v = l.from
			}
			if v == "" {
				continue
			}
			if _, ok := parent[v]; !ok {
				parent[v] = u
				queue = append(queue, v)
			}
		}
	}
	out := map[string]bool{}
	for _, c := range comp {
		x := c
		for x != "" && x != asset {
			x = parent[x]
		}
		if x != "" {
			out[c] = true
		}
	}
	return sortedKeys(out)
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// ids returns the sorted ids of the assets at the given physical indices, each once.
func ids(topo *model.Topology, l *layout.Layout, visited []int32) []string {
	set := map[string]bool{}
	for _, p := range visited {
		set[topo.AssetIDs[l.Slot[p]]] = true
	}
	return sortedKeys(set)
}
