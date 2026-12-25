package kernel_test

import (
	"math"
	"math/rand"
	"slices"
	"strconv"
	"testing"

	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/state"
)

// slotValues holds the state of a network by slot, so that the same state can be stored under
// any layout.
type slotValues struct {
	demand       []int64
	demandQ      []uint8
	pressure     []float64
	pressureQ    []uint8
	temperature  []float64
	temperatureQ []uint8
}

func randomValues(r *rand.Rand, n int) *slotValues {
	v := &slotValues{
		demand: make([]int64, n), demandQ: make([]uint8, n),
		pressure: make([]float64, n), pressureQ: make([]uint8, n),
		temperature: make([]float64, n), temperatureQ: make([]uint8, n),
	}
	for s := 0; s < n; s++ {
		v.demandQ[s] = uint8(r.Intn(4))
		if r.Intn(6) == 0 {
			v.demandQ[s] |= state.Late
		}
		v.demand[s] = int64(r.Intn(100_000))
		v.pressureQ[s] = uint8(r.Intn(4))
		switch r.Intn(12) {
		case 0:
			v.pressure[s] = 0
		case 1:
			v.pressure[s] = math.Copysign(0, -1)
		default:
			v.pressure[s] = (r.Float64() - 0.5) * math.Pow(10, float64(r.Intn(12)))
		}
		v.temperatureQ[s] = uint8(r.Intn(4))
		v.temperature[s] = float64(r.Intn(100_001)) / 1000
	}
	return v
}

// stateUnder stores the values under a layout, in blocks of blockNodes assets.
func (v *slotValues) stateUnder(t testing.TB, l *layout.Layout, blockNodes int) *state.PlantState {
	changes := make([]state.Change, 0, 3*l.N)
	for s := 0; s < l.N; s++ {
		p := l.Phys[s]
		if state.Usable(v.demandQ[s]) {
			changes = append(changes, state.DemandChange(p, v.demand[s], v.demandQ[s]))
		} else {
			changes = append(changes, state.MissingChange(p, state.Demand, v.demandQ[s]))
		}
		if state.Usable(v.pressureQ[s]) {
			changes = append(changes, state.NewChange(p, state.Pressure, v.pressure[s], v.pressureQ[s]))
		} else {
			changes = append(changes, state.MissingChange(p, state.Pressure, v.pressureQ[s]))
		}
		if state.Usable(v.temperatureQ[s]) {
			changes = append(changes, state.NewChange(p, state.Temperature, v.temperature[s], v.temperatureQ[s]))
		} else {
			changes = append(changes, state.MissingChange(p, state.Temperature, v.temperatureQ[s]))
		}
	}
	return emptyState(t, l.N, blockNodes).With(changes)
}

// demandOf is the demand sum over some slots, counted one by one.
func (v *slotValues) demandOf(slots []int32) kernel.SumAgg {
	want := kernel.SumAgg{Members: len(slots)}
	for _, s := range slots {
		if q := v.demandQ[s]; state.Usable(q) {
			want.Sum += v.demand[s]
			want.Usable++
			if q != state.Good {
				want.Unclean++
			}
		}
	}
	return want
}

// slotsOf returns the sorted slots of the assets with the given ids.
func slotsOf(topo *model.Topology, assetIDs []string) []int32 {
	out := make([]int32, len(assetIDs))
	for i, id := range assetIDs {
		out[i] = topo.Slot(id)
	}
	slices.Sort(out)
	return out
}

// The heart of the package: whatever the policy and the block size, every kernel gives the
// answer that a count by ids gives, and floating-point aggregates agree to the last bit.
func TestEveryKernelGivesTheSameAnswerUnderEveryLayoutAndBlockSize(t *testing.T) {
	r := rand.New(rand.NewSource(35))
	directions := []struct {
		name string
		mask uint8
	}{{"any", kernel.Any}, {"downstream", kernel.Downstream}, {"upstream", kernel.Upstream}}
	for round := 0; round < 24*scale(); round++ {
		forest := round%2 == 0
		n := 1 + r.Intn(140)
		ops := randomNet(r, n, 1+r.Intn(5), forest)
		topo := topology(t, ops)
		o := newRef(ops)
		values := randomValues(r, n)
		weights := make([]float64, len(topo.Zones))
		for z := range weights {
			weights[z] = float64(r.Intn(4))
		}

		// What a count by ids gives.
		zoneSlots := make([][]int32, len(topo.Zones))
		for s, z := range topo.AssetZone {
			if z >= 0 {
				zoneSlots[z] = append(zoneSlots[z], int32(s))
			}
		}
		var starts [][]string
		for k := 0; k < 5; k++ {
			var set []string
			for i := 1 + k/2; i > 0; i-- {
				set = append(set, topo.AssetIDs[r.Intn(n)])
			}
			starts = append(starts, set)
		}
		wantReach := make([][][]int32, len(starts))
		for k, set := range starts {
			for _, d := range directions {
				wantReach[k] = append(wantReach[k], slotsOf(topo, o.reach(set, d.name)))
			}
		}
		// The component of a slot, named by the smallest slot in it.
		undirected := o.undirected()
		wantComponent := make([]int32, n)
		for s := range wantComponent {
			wantComponent[s] = -1
		}
		for s := 0; s < n; s++ {
			if wantComponent[s] < 0 {
				for _, member := range slotsOf(topo, undirected.reach([]string{topo.AssetIDs[s]}, "any")) {
					wantComponent[member] = int32(s)
				}
			}
		}
		// A network that was drawn with loops may still have come out as a tree.
		isTree := o.isVerifiedTree()
		if forest && !isTree {
			t.Fatalf("round %d: the reference does not see a verified tree", round)
		}
		var wantSubtree [][]int32
		if isTree {
			for _, id := range topo.AssetIDs {
				wantSubtree = append(wantSubtree, slotsOf(topo, o.subtree(id)))
			}
		}

		var firstFloat []kernel.FloatAgg
		for _, p := range layout.Policies() {
			order := layout.Order(topo, p, int64(round), layout.Weights{ZoneWeight: weights})
			for _, blockNodes := range []int{1, 2, 8, 64, 1024} {
				l := mustBuild(t, topo, order, p, 1, blockNodes)
				if msg := l.Validate(topo); msg != "" {
					t.Fatalf("round %d, %v: %s", round, p, msg)
				}
				st := values.stateUnder(t, l, blockNodes)
				fail := func(format string, args ...any) {
					t.Helper()
					t.Fatalf("round %d, %v, blocks of %d: "+format, append([]any{round, p, blockNodes}, args...)...)
				}

				// Zone aggregates.
				var floats []kernel.FloatAgg
				for z, members := range l.ZoneMembers {
					if got, want := kernel.SumDemand(st, members), values.demandOf(zoneSlots[z]); got != want {
						fail("demand of zone %d is %+v, want %+v", z, got, want)
					}
					for _, field := range []state.Field{state.Pressure, state.Temperature} {
						agg, err := kernel.AggFloat(st, members, field)
						if err != nil {
							fail("%v", err)
						}
						vals, quals := values.pressure, values.pressureQ
						if field == state.Temperature {
							vals, quals = values.temperature, values.temperatureQ
						}
						lo, hi := math.Inf(1), math.Inf(-1)
						usable, unclean := 0, 0
						for _, s := range zoneSlots[z] {
							if state.Usable(quals[s]) {
								lo, hi = min(lo, vals[s]), max(hi, vals[s])
								usable++
								if quals[s] != state.Good {
									unclean++
								}
							}
						}
						if agg.Usable != usable || agg.Unclean != unclean || agg.Members != len(zoneSlots[z]) {
							fail("%v of zone %d counts %+v, want %d usable, %d unclean", field, z, agg, usable, unclean)
						}
						if usable > 0 && (agg.Min != lo || agg.Max != hi) {
							fail("%v of zone %d spans %v..%v, want %v..%v", field, z, agg.Min, agg.Max, lo, hi)
						}
						floats = append(floats, agg)
					}
				}
				if firstFloat == nil {
					firstFloat = floats
				}
				for i := range floats {
					if !floats[i].Equal(firstFloat[i]) {
						fail("aggregate %d is %+v, under the first layout it was %+v", i, floats[i], firstFloat[i])
					}
				}

				// Searches.
				open := l.OpenMask(topo)
				scratch := kernel.NewScratch(l.N)
				for k, set := range starts {
					physical := make([]int32, len(set))
					for i, id := range set {
						physical[i] = l.Phys[topo.Slot(id)]
					}
					for d, dir := range directions {
						visited := kernel.Reach(l, open, physical, dir.mask)
						got := make([]int32, len(visited))
						for i, v := range visited {
							got[i] = l.Slot[v]
						}
						slices.Sort(got)
						if !slices.Equal(got, wantReach[k][d]) {
							fail("%s from %v reaches slots %v, want %v", dir.name, set, got, wantReach[k][d])
						}
						if count := kernel.ReachInto(l, open, physical, dir.mask, scratch); !slices.Equal(scratch.Queue[:count], visited) {
							fail("%s from %v: the search with its own memory differs", dir.name, set)
						}
					}
				}
				label := kernel.Components(l, open)
				// Labels are dense, in order of the smallest physical index of each component.
				next := int32(0)
				smallest := map[int32]int32{}
				for u, c := range label {
					if c == next {
						next++
					} else if c < 0 || c > next {
						fail("component labels are not dense at physical index %d: %d after %d labels", u, c, next)
					}
					if rep, ok := smallest[c]; !ok || l.Slot[u] < rep {
						smallest[c] = l.Slot[u]
					}
				}
				for s := 0; s < n; s++ {
					if got := smallest[label[l.Phys[s]]]; got != wantComponent[s] {
						fail("slot %d is in the component of slot %d, want that of slot %d", s, got, wantComponent[s])
					}
				}

				// Subtrees.
				if !isTree {
					if l.Tree != nil || l.TreeReason == "" {
						fail("a network that is not a verified tree has a tree index")
					}
					continue
				}
				tree := l.Tree
				if tree == nil {
					fail("no tree index: %s", l.TreeReason)
				}
				sums := make([]int64, n)
				for u := 0; u < n; u++ {
					if state.Usable(st.Quality(int32(u), state.Demand)) {
						sums[tree.Tin[u]] = st.DemandFixed(int32(u))
					}
				}
				index := kernel.NewFenwickFrom(sums)
				for s := 0; s < n; s++ {
					u := l.Phys[s]
					from := tree.Tin[u]
					to := from + tree.Size[u]
					want := values.demandOf(wantSubtree[s])
					if got := kernel.SumDemandGather(st, tree.Pre, from, to); got != want {
						fail("gathered subtree of slot %d is %+v, want %+v", s, got, want)
					}
					if tree.Contiguous {
						if got := kernel.SumDemandRange(st, from, to); got != want {
							fail("subtree range of slot %d is %+v, want %+v", s, got, want)
						}
					}
					if got := index.Range(from, to); got != want.Sum {
						fail("indexed subtree of slot %d is %d, want %d", s, got, want.Sum)
					}
				}
				if p == layout.DFS && !tree.Contiguous {
					fail("a depth-first layout whose subtrees are not ranges")
				}
			}
		}
	}
}

func TestAChainOfAMillionAssetsIsSearchedUnderEveryPolicy(t *testing.T) {
	if testing.Short() {
		t.Skip("a network of a million assets")
	}
	const n = 1_000_000
	const cut = 600_000
	ops := chain(n)
	topo := topology(t, ops)
	// The same chain with the link between a(cut-1) and a(cut) closed.
	applied, err := topo.Apply([]model.Op{model.SetLinkOpen("l"+strconv.Itoa(cut), false)})
	if err != nil {
		t.Fatal(err)
	}
	closed := applied.Topology
	demand := make([]state.Change, 0, n)
	scratch := kernel.NewScratch(n)
	for _, p := range layout.Policies() {
		l := mustBuild(t, topo, layout.Order(topo, p, 7, layout.NoWeights), p, 1, 1024)
		if msg := l.Validate(topo); msg != "" {
			t.Fatalf("%v: %s", p, msg)
		}
		tree := l.Tree
		if tree == nil {
			t.Fatalf("%v: %s", p, l.TreeReason)
		}
		// From one end the search walks the whole chain, one asset after the other.
		open := l.OpenMask(topo)
		visited := kernel.Reach(l, open, []int32{l.Phys[0]}, kernel.Any)
		if len(visited) != n {
			t.Fatalf("%v: %d assets reached", p, len(visited))
		}
		for i, u := range visited {
			if int(l.Slot[u]) != i {
				t.Fatalf("%v: asset %d was visited at step %d", p, l.Slot[u], i)
			}
		}
		for u, c := range kernel.Components(l, open) {
			if c != 0 {
				t.Fatalf("%v: physical index %d is in component %d", p, u, c)
			}
		}
		// With one link closed the search stops there, and there are two components.
		open = l.OpenMask(closed)
		if got := kernel.ReachInto(l, open, []int32{l.Phys[0]}, kernel.Any, scratch); got != cut {
			t.Fatalf("%v: %d assets reached before the closed link, want %d", p, got, cut)
		}
		if got := kernel.ReachInto(l, open, []int32{l.Phys[n-1]}, kernel.Any, scratch); got != n-cut {
			t.Fatalf("%v: %d assets reached behind the closed link, want %d", p, got, n-cut)
		}
		label := kernel.Components(l, open)
		for s := 0; s < n; s++ {
			if same := label[l.Phys[s]] == label[l.Phys[0]]; same != (s < cut) {
				t.Fatalf("%v: asset %d and asset 0 in one component: %v", p, s, same)
			}
		}
		// Asset i demands i units, so the subtree below asset k sums to (k + n-1)(n-k)/2.
		demand = demand[:0]
		for s := 0; s < n; s++ {
			demand = append(demand, state.DemandChange(l.Phys[s], int64(s), state.Good))
		}
		st := emptyState(t, n, 1024).With(demand)
		for _, k := range []int{0, 1, 1023, 1024, cut, n - 1} {
			u := l.Phys[k]
			from := tree.Tin[u]
			to := from + tree.Size[u]
			want := kernel.SumAgg{Sum: int64(k+n-1) * int64(n-k) / 2, Usable: n - k, Members: n - k}
			if got := kernel.SumDemandGather(st, tree.Pre, from, to); got != want {
				t.Fatalf("%v: gathered subtree of asset %d is %+v, want %+v", p, k, got, want)
			}
			if tree.Contiguous {
				if got := kernel.SumDemandRange(st, from, to); got != want {
					t.Fatalf("%v: subtree range of asset %d is %+v, want %+v", p, k, got, want)
				}
			}
		}
	}
}
