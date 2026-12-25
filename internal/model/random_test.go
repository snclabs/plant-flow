package model_test

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"os"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/snclabs/plant-flow/internal/model"
)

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

// ref is a plain model of a topology, kept by ids, that the real one is compared with.
type ref struct {
	assets []refAsset
	links  []refLink
}

type refAsset struct {
	id, zone string
	kind     model.AssetKind
	head     float64
}

type refLink struct {
	id, from, to   string
	directed, open bool
	g              float64
}

func (r ref) asset(id string) int {
	return slices.IndexFunc(r.assets, func(a refAsset) bool { return a.id == id })
}

func (r ref) link(id string) int {
	return slices.IndexFunc(r.links, func(l refLink) bool { return l.id == id })
}

// steps says which kinds of operation changed a value at the moment they were applied, even
// if a later one changed it back.
type steps struct {
	zones, open, attrs bool
}

// apply returns the model after ops, or false if one of them is not allowed. The operations
// given to it have well-formed ids, kinds and numbers.
func (r ref) apply(ops []model.Op) (ref, steps, bool) {
	n := ref{slices.Clone(r.assets), slices.Clone(r.links)}
	var st steps
	for _, op := range ops {
		switch op.Op {
		case model.OpAddAsset:
			if n.asset(op.ID) >= 0 {
				return r, steps{}, false
			}
			kind, _ := model.ParseAssetKind(op.Kind)
			a := refAsset{id: op.ID, zone: op.Zone, kind: kind}
			if kind == model.Supply {
				a.head = *op.Head
			}
			st.zones = st.zones || a.zone != ""
			n.assets = append(n.assets, a)
		case model.OpRemoveAsset:
			i := n.asset(op.ID)
			if i < 0 || slices.ContainsFunc(n.links, func(l refLink) bool { return l.from == op.ID || l.to == op.ID }) {
				return r, steps{}, false
			}
			st.zones = st.zones || n.assets[i].zone != ""
			n.assets = slices.Delete(n.assets, i, i+1)
		case model.OpAddLink:
			if n.link(op.ID) >= 0 || n.asset(op.From) < 0 || n.asset(op.To) < 0 || op.From == op.To || *op.Conductance <= 0 {
				return r, steps{}, false
			}
			n.links = append(n.links, refLink{op.ID, op.From, op.To, *op.Directed, *op.Open, *op.Conductance})
		case model.OpRemoveLink:
			k := n.link(op.ID)
			if k < 0 {
				return r, steps{}, false
			}
			n.links = slices.Delete(n.links, k, k+1)
		case model.OpSetLinkOpen:
			k := n.link(op.ID)
			if k < 0 {
				return r, steps{}, false
			}
			st.open = st.open || n.links[k].open != *op.Open
			n.links[k].open = *op.Open
		case model.OpSetAssetZone:
			i := n.asset(op.ID)
			if i < 0 {
				return r, steps{}, false
			}
			st.zones = st.zones || n.assets[i].zone != op.Zone
			n.assets[i].zone = op.Zone
		case model.OpSetSupplyHead:
			i := n.asset(op.ID)
			if i < 0 || n.assets[i].kind != model.Supply {
				return r, steps{}, false
			}
			st.attrs = st.attrs || n.assets[i].head != *op.Head
			n.assets[i].head = *op.Head
		case model.OpSetLinkConductance:
			k := n.link(op.ID)
			if k < 0 || *op.Conductance <= 0 {
				return r, steps{}, false
			}
			st.attrs = st.attrs || n.links[k].g != *op.Conductance
			n.links[k].g = *op.Conductance
		default:
			return r, steps{}, false
		}
	}
	return n, st, true
}

// check compares every array and lookup of top with the plain model.
func (r ref) check(t *testing.T, top *model.Topology) {
	t.Helper()
	eq(t, len(r.assets), top.AssetCount())
	eq(t, len(r.links), top.LinkCount())
	var zones []string
	for i, a := range r.assets {
		eq(t, a.id, top.AssetIDs[i])
		eq(t, int32(i), top.Slot(a.id))
		eq(t, a.kind, top.Kinds[i])
		eq(t, math.Float64bits(a.head), math.Float64bits(top.Heads[i]))
		name, ok := top.ZoneName(int32(i))
		eq(t, a.zone, name)
		eq(t, a.zone != "", ok)
		if a.zone != "" && !slices.Contains(zones, a.zone) {
			zones = append(zones, a.zone)
		}
		eq(t, int32(slices.Index(zones, a.zone)), top.AssetZone[i])
	}
	eqSlice(t, zones, top.Zones)
	for z, name := range zones {
		eq(t, int32(z), top.Zone(name))
	}
	eq(t, -1, top.Zone(""))
	eq(t, -1, top.Slot("nobody"))
	degree := make([]int, len(r.assets))
	for k, l := range r.links {
		eq(t, l.id, top.LinkIDs[k])
		eq(t, int32(k), top.Link(l.id))
		eq(t, int32(r.asset(l.from)), top.LinkFrom[k])
		eq(t, int32(r.asset(l.to)), top.LinkTo[k])
		eq(t, l.directed, top.LinkDirected[k])
		eq(t, l.open, top.LinkOpen[k])
		eq(t, math.Float64bits(l.g), math.Float64bits(top.LinkG[k]))
		degree[top.LinkFrom[k]]++
		degree[top.LinkTo[k]]++
	}
	// Adjacency: every link is seen once from each end, neighbours in ascending slot order.
	adj := top.Adjacency()
	eq(t, len(r.assets)+1, len(adj.Offset))
	eq(t, 2*len(r.links), len(adj.Neighbor))
	eq(t, 2*len(r.links), len(adj.Link))
	seen := make([]int, len(r.links))
	for s := range r.assets {
		lo, hi := adj.Offset[s], adj.Offset[s+1]
		eq(t, degree[s], int(hi-lo))
		for e := lo; e < hi; e++ {
			k := adj.Link[e]
			seen[k]++
			other := top.LinkFrom[k]
			if other == int32(s) {
				other = top.LinkTo[k]
			} else {
				eq(t, int32(s), top.LinkTo[k])
			}
			eq(t, other, adj.Neighbor[e])
			if e > lo && (adj.Neighbor[e-1] > adj.Neighbor[e] || adj.Neighbor[e-1] == adj.Neighbor[e] && adj.Link[e-1] >= k) {
				t.Fatalf("neighbours of slot %d are not in order", s)
			}
		}
	}
	for k, n := range seen {
		if n != 2 {
			t.Fatalf("link %d is seen %d times", k, n)
		}
	}
}

// frozen is a deep copy of everything a topology shows, to prove that it never changes.
type frozen struct {
	version                     int64
	assetIDs, linkIDs, zones    []string
	kinds                       []model.AssetKind
	assetZone, linkFrom, linkTo []int32
	heads, linkG                []float64
	linkDirected, linkOpen      []bool
	adjacency                   model.Adjacency
}

func freeze(top *model.Topology) frozen {
	adj := top.Adjacency()
	return frozen{
		top.Version, slices.Clone(top.AssetIDs), slices.Clone(top.LinkIDs), slices.Clone(top.Zones),
		slices.Clone(top.Kinds), slices.Clone(top.AssetZone), slices.Clone(top.LinkFrom), slices.Clone(top.LinkTo),
		slices.Clone(top.Heads), slices.Clone(top.LinkG), slices.Clone(top.LinkDirected), slices.Clone(top.LinkOpen),
		model.Adjacency{Offset: slices.Clone(adj.Offset), Neighbor: slices.Clone(adj.Neighbor), Link: slices.Clone(adj.Link)},
	}
}

func (f frozen) check(t *testing.T, top *model.Topology) {
	t.Helper()
	eq(t, f.version, top.Version)
	eqSlice(t, f.assetIDs, top.AssetIDs)
	eqSlice(t, f.linkIDs, top.LinkIDs)
	eqSlice(t, f.zones, top.Zones)
	eqSlice(t, f.kinds, top.Kinds)
	eqSlice(t, f.assetZone, top.AssetZone)
	eqSlice(t, f.linkFrom, top.LinkFrom)
	eqSlice(t, f.linkTo, top.LinkTo)
	eqSlice(t, f.heads, top.Heads)
	eqSlice(t, f.linkG, top.LinkG)
	eqSlice(t, f.linkDirected, top.LinkDirected)
	eqSlice(t, f.linkOpen, top.LinkOpen)
	adj := top.Adjacency()
	eqSlice(t, f.adjacency.Offset, adj.Offset)
	eqSlice(t, f.adjacency.Neighbor, adj.Neighbor)
	eqSlice(t, f.adjacency.Link, adj.Link)
}

// randomBatch returns a few operations against the current model. Most are valid; some name
// things that are gone, are in use or are of the wrong kind.
func randomBatch(r *rand.Rand, cur ref, fresh *int) []model.Op {
	asset := func() string {
		if len(cur.assets) == 0 || r.Intn(25) == 0 {
			return "ghost"
		}
		return cur.assets[r.Intn(len(cur.assets))].id
	}
	link := func() string {
		if len(cur.links) == 0 || r.Intn(25) == 0 {
			return "ghost"
		}
		return cur.links[r.Intn(len(cur.links))].id
	}
	zone := func() string {
		if r.Intn(4) == 0 {
			return ""
		}
		return "z" + strconv.Itoa(r.Intn(5))
	}
	var ops []model.Op
	var added []string
	for n := 1 + r.Intn(6); n > 0; n-- {
		switch r.Intn(12) {
		case 0, 1:
			*fresh++
			id := "n" + strconv.Itoa(*fresh)
			added = append(added, id)
			kind := model.AssetKind(r.Intn(3))
			ops = append(ops, model.AddAsset(id, kind, zone(), float64(r.Intn(500))))
		case 2:
			// Remove an asset; first its links, most of the time.
			id := asset()
			if r.Intn(5) != 0 {
				for _, l := range cur.links {
					if l.from == id || l.to == id {
						ops = append(ops, model.RemoveLink(l.id))
					}
				}
			}
			ops = append(ops, model.RemoveAsset(id))
		case 3, 4:
			*fresh++
			from, to := asset(), asset()
			if len(added) > 0 && r.Intn(2) == 0 {
				from = added[r.Intn(len(added))]
			}
			ops = append(ops, model.AddLink("k"+strconv.Itoa(*fresh), from, to, r.Intn(3) == 0, r.Intn(4) != 0, float64(1+r.Intn(20))))
		case 5:
			ops = append(ops, model.RemoveLink(link()))
		case 6, 7:
			id := link()
			open := r.Intn(2) == 0
			ops = append(ops, model.SetLinkOpen(id, open))
			if r.Intn(3) == 0 {
				ops = append(ops, model.SetLinkOpen(id, !open))
			}
		case 8, 9:
			id := asset()
			ops = append(ops, model.SetAssetZone(id, zone()))
			if i := cur.asset(id); i >= 0 && r.Intn(3) == 0 {
				ops = append(ops, model.SetAssetZone(id, cur.assets[i].zone))
			}
		case 10:
			id := asset()
			if supplies := slices.DeleteFunc(slices.Clone(cur.assets), func(a refAsset) bool { return a.kind != model.Supply }); len(supplies) > 0 && r.Intn(4) != 0 {
				id = supplies[r.Intn(len(supplies))].id
			}
			ops = append(ops, model.SetSupplyHead(id, float64(r.Intn(4))*100))
			if i := cur.asset(id); i >= 0 && r.Intn(3) == 0 {
				ops = append(ops, model.SetSupplyHead(id, cur.assets[i].head))
			}
		case 11:
			id := link()
			ops = append(ops, model.SetLinkConductance(id, float64(1+r.Intn(3))))
			if k := cur.link(id); k >= 0 && r.Intn(3) == 0 {
				ops = append(ops, model.SetLinkConductance(id, cur.links[k].g))
			}
		}
	}
	return ops
}

// Random changes to random networks, each compared with a plain model kept by ids: what is
// accepted, what the next version holds, what the flags say, and that nothing ever changes a
// version that already exists.
func TestRandomChangesAgreeWithAPlainModel(t *testing.T) {
	for seed := int64(1); seed <= int64(30*scale()); seed++ {
		r := rand.New(rand.NewSource(seed))
		build := randomNet(r, 5+r.Intn(60), r.Intn(6), seed%3 == 0)
		cur, _, ok := ref{}.apply(build)
		isTrue(t, ok)
		top := apply(t, model.EmptyTopology(), build...).Topology
		cur.check(t, top)
		fresh := 0
		refused := 0
		for step := 0; step < 120; step++ {
			ops := randomBatch(r, cur, &fresh)
			before := freeze(top)
			next, st, ok := cur.apply(ops)
			a, err := top.Apply(ops)
			if ok != (err == nil) {
				t.Fatalf("seed %d step %d: the plain model says %v, apply says %v for %s", seed, step, ok, err, show(ops))
			}
			// Whatever happened, the version that was there is as it was.
			before.check(t, top)
			if err != nil {
				codeOf(t, err)
				refused++
				continue
			}
			nt := a.Topology
			eq(t, top.Version+1, nt.Version)
			next.check(t, nt)

			// The flags. Those for the structure are raised by the operations themselves. The
			// others say what differs in the end; only next to a change of the structure they
			// concern do they stand as they were raised step by step.
			touches := func(names ...string) bool {
				return slices.ContainsFunc(ops, func(o model.Op) bool { return slices.Contains(names, o.Op) })
			}
			eq(t, touches(model.OpAddAsset, model.OpRemoveAsset), a.AssetsChanged)
			eq(t, touches(model.OpAddLink, model.OpRemoveLink), a.LinksChanged)
			eq(t, a.AssetsChanged || a.LinksChanged, a.Structural())
			if a.LinksChanged {
				eq(t, st.open, a.OpenChanged)
			} else {
				eq(t, !slices.Equal(top.LinkOpen, nt.LinkOpen), a.OpenChanged)
			}
			if a.Structural() {
				eq(t, st.attrs, a.AttrsChanged)
			} else {
				eq(t, !slices.Equal(top.Heads, nt.Heads) || !slices.Equal(top.LinkG, nt.LinkG), a.AttrsChanged)
				isTrue(t, top.Adjacency() == nt.Adjacency())
				isTrue(t, sameArray(top.AssetIDs, nt.AssetIDs) && sameArray(top.LinkIDs, nt.LinkIDs) && sameArray(top.LinkFrom, nt.LinkFrom))
			}
			if a.AssetsChanged {
				eq(t, st.zones || !slices.Equal(top.Zones, nt.Zones), a.ZonesChanged)
			} else {
				eq(t, !slices.Equal(top.AssetZone, nt.AssetZone) || !slices.Equal(top.Zones, nt.Zones), a.ZonesChanged)
			}
			if a.Noop() {
				before.version++
				before.check(t, nt)
			}

			// The checkpoint form brings back the same topology.
			raw, err := json.Marshal(nt)
			if err != nil {
				t.Fatal(err)
			}
			back, err := model.TopologyFromJSON(raw)
			if err != nil {
				t.Fatalf("seed %d step %d: %v", seed, step, err)
			}
			eq(t, nt.Version, back.Version)
			next.check(t, back)
			eqSlice(t, nt.AssetZone, back.AssetZone)

			if !a.Noop() {
				top, cur = nt, next
			}
		}
		if refused == 0 || refused == 120 {
			t.Fatalf("seed %d: %d of 120 batches were refused; the test does not cover both sides", seed, refused)
		}
	}
}

func show(ops []model.Op) string {
	raw, err := json.Marshal(ops)
	if err != nil {
		return fmt.Sprint(ops)
	}
	return string(raw)
}

// Many readers ask a new version for its adjacency at once, while others build on it.
func TestAdjacencyIsBuiltOnceForAllReaders(t *testing.T) {
	r := rand.New(rand.NewSource(11))
	for round := 0; round < 20; round++ {
		top := apply(t, model.EmptyTopology(), randomNet(r, 200, 4, false)...).Topology
		link := top.LinkIDs[r.Intn(top.LinkCount())]
		open := !top.LinkOpen[top.Link(link)]
		got := make([]*model.Adjacency, 16)
		var wg sync.WaitGroup
		for g := range got {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if g%2 == 0 {
					got[g] = top.Adjacency()
					return
				}
				// A version that differs in attributes only shares the adjacency, whichever
				// of the two is asked first.
				a, err := top.Apply([]model.Op{model.SetLinkOpen(link, open)})
				if err != nil {
					t.Error(err)
					return
				}
				got[g] = a.Topology.Adjacency()
				if a.Topology.LinkOpen[a.Topology.Link(link)] != open {
					t.Error("the link did not change")
				}
			}()
		}
		wg.Wait()
		want := top.Adjacency()
		for g := 0; g < len(got); g += 2 {
			if got[g] != want {
				t.Fatalf("round %d: reader %d got an adjacency of its own", round, g)
			}
		}
		for g := 1; g < len(got); g += 2 {
			if !slices.Equal(got[g].Neighbor, want.Neighbor) || !slices.Equal(got[g].Offset, want.Offset) || !slices.Equal(got[g].Link, want.Link) {
				t.Fatalf("round %d: reader %d got another adjacency", round, g)
			}
		}
		eq(t, open, !top.LinkOpen[top.Link(link)])
	}
}
