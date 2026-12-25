package layout_test

import (
	"math"
	"math/rand"
	"os"
	"strconv"
	"testing"

	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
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

// small is the network of the Java TopologyTest: a supply S, a junction J and two pieces of
// equipment A (zone z1) and B (zone z2).
func small(t testing.TB) *model.Topology {
	t.Helper()
	return topology(t, []model.Op{
		model.AddAsset("S", model.Supply, "", 400),
		model.AddAsset("J", model.Junction, "", 0),
		model.AddAsset("A", model.Equipment, "z1", 0),
		model.AddAsset("B", model.Equipment, "z2", 0),
		model.AddLink("L1", "S", "J", false, true, 10),
		model.AddLink("L2", "J", "A", true, true, 5),
		model.AddLink("L3", "J", "B", true, false, 5),
	})
}

// build is the layout of t under a policy with seed 42, epoch 1 and blocks of 8.
func build(t testing.TB, topo *model.Topology, p layout.Policy) *layout.Layout {
	t.Helper()
	return mustBuild(t, topo, layout.Order(topo, p, 42, layout.NoWeights), p, 1, 8)
}

func mustBuild(t testing.TB, topo *model.Topology, order []int32, p layout.Policy, epoch int64, blockNodes int) *layout.Layout {
	t.Helper()
	l, err := layout.Build(topo, order, p, epoch, blockNodes)
	if err != nil {
		t.Fatalf("build %v: %v", p, err)
	}
	return l
}

// shuffled returns the assets in a seeded random order followed by the links, as the Java
// generator did: the order in which assets are added carries no locality.
func shuffled(assets, links []model.Op, seed int64) []model.Op {
	r := rand.New(rand.NewSource(seed))
	r.Shuffle(len(assets), func(i, j int) { assets[i], assets[j] = assets[j], assets[i] })
	return append(assets, links...)
}

// genTree is the tree of the Java TopologyGenerator with aligned zones: fan-out fanout below
// one supply, leaves are equipment and inner nodes junctions; zones are whole subtrees at the
// first level that has at least zones nodes.
func genTree(n, fanout, zones int, seed int64) []model.Op {
	var assets, links []model.Op
	levelStart := 0
	levelSize := 1
	for levelSize < zones && levelStart+levelSize < n {
		levelStart += levelSize
		levelSize *= fanout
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
		if i > 0 {
			links = append(links, model.AddLink("L"+strconv.Itoa(i), ids[(i-1)/fanout], ids[i], false, true, 10))
		}
	}
	return shuffled(assets, links, seed)
}

// genMesh is the mesh of the Java TopologyGenerator with aligned zones: a w x h grid of
// equipment joined to its right and lower neighbour, fed by one supply at a corner; zones are
// rectangular tiles of the grid.
func genMesh(w, h, zones int, seed int64) []model.Op {
	var assets, links []model.Op
	tiles := max(1, int(math.Round(math.Sqrt(float64(zones)))))
	cell := func(x, y int) string { return "EQ" + strconv.Itoa(x) + "_" + strconv.Itoa(y) }
	assets = append(assets, model.AddAsset("S0", model.Supply, "", 400))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			tile := (y*tiles/h)*tiles + x*tiles/w
			assets = append(assets, model.AddAsset(cell(x, y), model.Equipment, "zone_"+strconv.Itoa(tile%zones), 0))
			if x+1 < w {
				links = append(links, model.AddLink("H"+strconv.Itoa(x)+"_"+strconv.Itoa(y), cell(x, y), cell(x+1, y), false, true, 80))
			}
			if y+1 < h {
				links = append(links, model.AddLink("V"+strconv.Itoa(x)+"_"+strconv.Itoa(y), cell(x, y), cell(x, y+1), false, true, 80))
			}
		}
	}
	links = append(links, model.AddLink("F0", "S0", cell(0, 0), false, true, 1000))
	return shuffled(assets, links, seed)
}

// ref is a naive reference model of a network, by ids: what the Java tests asked the Oracle.
type ref struct {
	assets []string
	supply map[string]bool
	links  [][2]string
}

func newRef(ops []model.Op) *ref {
	o := &ref{supply: map[string]bool{}}
	for _, op := range ops {
		switch op.Op {
		case model.OpAddAsset:
			o.assets = append(o.assets, op.ID)
			o.supply[op.ID] = op.Kind == model.Supply.Label()
		case model.OpAddLink:
			o.links = append(o.links, [2]string{op.From, op.To})
		}
	}
	return o
}

// component returns the structural component of an asset, ignoring open state and direction.
func (o *ref) component(start string) map[string]bool {
	comp := map[string]bool{start: true}
	queue := []string{start}
	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]
		for _, l := range o.links {
			v := ""
			if l[0] == u {
				v = l[1]
			} else if l[1] == u {
				v = l[0]
			}
			if v != "" && !comp[v] {
				comp[v] = true
				queue = append(queue, v)
			}
		}
	}
	return comp
}

// isVerifiedTree reports whether the structural graph is a forest whose components have at
// most one supply.
func (o *ref) isVerifiedTree() bool {
	done := map[string]bool{}
	components := 0
	for _, id := range o.assets {
		if done[id] {
			continue
		}
		comp := o.component(id)
		components++
		supplies := 0
		for c := range comp {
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

// root returns the root of a component: its supply with the smallest id, or else its asset
// with the smallest id.
func (o *ref) root(comp map[string]bool) string {
	best := ""
	for c := range comp {
		if best == "" {
			best = c
			continue
		}
		if o.supply[c] != o.supply[best] {
			if o.supply[c] {
				best = c
			}
		} else if c < best {
			best = c
		}
	}
	return best
}

// subtree returns the ids of the subtree below an asset, the asset included, in a verified
// tree.
func (o *ref) subtree(asset string) map[string]bool {
	comp := o.component(asset)
	root := o.root(comp)
	parent := map[string]string{root: ""}
	queue := []string{root}
	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]
		for _, l := range o.links {
			v := ""
			if l[0] == u {
				v = l[1]
			} else if l[1] == u {
				v = l[0]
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
	for c := range comp {
		x := c
		for x != "" && x != asset {
			x = parent[x]
		}
		if x != "" {
			out[c] = true
		}
	}
	return out
}
