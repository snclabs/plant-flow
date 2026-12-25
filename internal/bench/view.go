package bench

import (
	"runtime"
	"slices"
	"time"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/gen"
	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/layout"
)

// workload holds the queries of one run, the same under every layout.
type workload struct {
	// zones holds the zone of each zone query.
	zones []string
	// traceFrom holds the asset each search starts at.
	traceFrom []string
	// subtreeBelow holds the asset each subtree query is taken from.
	subtreeBelow []string
}

func newWorkload(net *gen.Network, seed int64, queries, hotZones int) *workload {
	pick := newJavaRandom(seed)
	// Hot-spot workload: a fraction of the zones, chosen at random, receives every query.
	shuffled := slices.Clone(net.Zones)
	pick.shuffle(shuffled)
	hot := shuffled[:hotZones]
	w := &workload{
		zones:        make([]string, queries),
		traceFrom:    make([]string, max(1, min(queries, 200))),
		subtreeBelow: make([]string, queries),
	}
	for i := range w.zones {
		w.zones[i] = hot[pick.nextInt(len(hot))]
	}
	for i := range w.traceFrom {
		w.traceFrom[i] = net.Equipment[pick.nextInt(len(net.Equipment))]
	}
	for i := range w.subtreeBelow {
		w.subtreeBelow[i] = net.Equipment[pick.nextInt(len(net.Equipment))]
	}
	return w
}

// distinct returns the different texts of s, in the order of their first appearance.
func distinct(s []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, v := range s {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// view is one layout of the committed data, with the queries resolved to its physical indices.
type view struct {
	policy layout.Policy
	s      *engine.Snapshot
	// zoneMembers holds the members of the zone of each zone query.
	zoneMembers [][]int32
	// traceStart holds the physical index each search starts at.
	traceStart []int32
	// subFrom and subTo hold the preorder range of each subtree query; nil when the network is
	// not a tree.
	subFrom []int32
	subTo   []int32
	scratch *kernel.Scratch
	// zoneTimes, traceTimes and subTimes hold the samples of each round, in nanoseconds. They
	// are set aside when the view is made, so that a timed round allocates nothing.
	zoneTimes  [][]int64
	traceTimes [][]int64
	subTimes   [][]int64
	// gc counts the garbage collections that ended during the timed rounds of this view.
	gc int64
}

// newView resolves the workload for the layout of s and sets aside the memory for the samples
// of rounds timed rounds.
func newView(policy layout.Policy, s *engine.Snapshot, w *workload, rounds int) *view {
	v := &view{policy: policy, s: s}
	l := s.Layout
	v.zoneMembers = make([][]int32, len(w.zones))
	for i, zone := range w.zones {
		v.zoneMembers[i] = l.ZoneMembers[s.Topology.Zone(zone)]
	}
	v.traceStart = make([]int32, len(w.traceFrom))
	for i, asset := range w.traceFrom {
		v.traceStart[i] = l.Phys[s.Topology.Slot(asset)]
	}
	if tree := l.Tree; tree != nil {
		v.subFrom = make([]int32, len(w.subtreeBelow))
		v.subTo = make([]int32, len(w.subtreeBelow))
		for i, asset := range w.subtreeBelow {
			at := l.Phys[s.Topology.Slot(asset)]
			p := tree.Parent[at]
			if p < 0 {
				// Only a root has no parent, and generated equipment never is one.
				p = at
			}
			// A subtree of at least 1/256 of the network, so that its size grows with it.
			for int(tree.Size[p]) < max(64, l.N/256) && tree.Parent[p] >= 0 {
				p = tree.Parent[p]
			}
			v.subFrom[i] = tree.Tin[p]
			v.subTo[i] = v.subFrom[i] + tree.Size[p]
		}
	}
	v.scratch = kernel.NewScratch(l.N)
	samples := func(n int) [][]int64 {
		out := make([][]int64, rounds)
		for r := range out {
			out[r] = make([]int64, n)
		}
		return out
	}
	v.zoneTimes = samples(len(v.zoneMembers))
	v.traceTimes = samples(len(v.traceStart))
	if v.subFrom != nil {
		v.subTimes = samples(len(v.subFrom))
	}
	return v
}

// zone is the first timed operation: the demand sum of a zone by a scan of its members.
func (v *view) zone(i int) int64 {
	return kernel.SumDemand(v.s.State, v.zoneMembers[i]).Sum
}

// trace is the second timed operation: a breadth-first search from one asset; the result is
// the number of assets it reached.
func (v *view) trace(i int) int64 {
	return int64(kernel.ReachInto(v.s.Layout, v.s.Open, v.traceStart[i:i+1], kernel.Any, v.scratch))
}

// subtree is the third timed operation: the demand sum of a subtree, as one range where the
// layout keeps subtrees together and by gathering its members where it does not.
func (v *view) subtree(i int) int64 {
	tree := v.s.Layout.Tree
	if tree.Contiguous {
		return kernel.SumDemandRange(v.s.State, v.subFrom[i], v.subTo[i]).Sum
	}
	return kernel.SumDemandGather(v.s.State, tree.Pre, v.subFrom[i], v.subTo[i]).Sum
}

// results returns every result of the workload, untimed; it must be the same under every
// layout.
func (v *view) results() [3]int64 {
	var out [3]int64
	for i := range v.zoneMembers {
		out[0] = out[0]*31 + v.zone(i)
	}
	for i := range v.traceStart {
		out[1] = out[1]*31 + v.trace(i)
	}
	if v.subFrom != nil {
		for i := range v.subFrom {
			out[2] = out[2]*31 + v.subtree(i)
		}
	}
	return out
}

// timedRound is one timed round; its samples go to the place of the given round. The results
// are added up and returned, so that the work is used. ms is working memory for reading the
// number of garbage collections, which is done before and after the round, outside the timed
// regions.
func (v *view) timedRound(round int, ms *runtime.MemStats) int64 {
	acc := int64(0)
	runtime.ReadMemStats(ms)
	gc0 := ms.NumGC
	t := v.zoneTimes[round]
	for i := range t {
		t0 := time.Now()
		r := v.zone(i)
		t[i] = time.Since(t0).Nanoseconds()
		acc += r
	}
	t = v.traceTimes[round]
	for i := range t {
		t0 := time.Now()
		r := v.trace(i)
		t[i] = time.Since(t0).Nanoseconds()
		acc += r
	}
	if v.subFrom != nil {
		t = v.subTimes[round]
		for i := range t {
			t0 := time.Now()
			r := v.subtree(i)
			t[i] = time.Since(t0).Nanoseconds()
			acc += r
		}
	}
	runtime.ReadMemStats(ms)
	v.gc += int64(ms.NumGC - gc0)
	return acc
}

// views builds every layout for the committed data of db, as candidates that are never
// published, after noting the hot zones in the access log (the access-weighted order reads
// it).
func views(db *engine.DB, w *workload, policies []layout.Policy, hot []string, rounds int) ([]*view, error) {
	for _, z := range hot {
		if err := db.AccessLog().Record("agg_zone", z, 1000); err != nil {
			return nil, err
		}
	}
	base := db.Current()
	out := make([]*view, 0, len(policies))
	for _, p := range policies {
		c, err := db.BuildCandidate(base, p)
		if err != nil {
			return nil, err
		}
		out = append(out, newView(p, c.Snapshot, w, rounds))
	}
	return out, nil
}
