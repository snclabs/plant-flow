package engine

import (
	"sync"

	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/state"
)

// subtreeIndex holds Fenwick trees over the preorder of a verified tree, for the latest data
// version only. A reader whose snapshot is not the one the index describes falls back to a
// scan, so the index can never answer for the wrong version.
//
// rebuild and update are called by the one writer (under DB.writeLock); query by any reader.
type subtreeIndex struct {
	mu              sync.RWMutex
	layout          *layout.Layout
	dataVersion     int64
	topologyVersion int64
	sum             *kernel.Fenwick
	usable          *kernel.Fenwick
	unclean         *kernel.Fenwick
}

// fenwicks are the three trees of the index: demand sum, usable count and unclean count.
type fenwicks struct {
	sum, usable, unclean *kernel.Fenwick
}

// rebuild makes the index describe s. The trees are built aside and swapped in, so a reader
// waits for an assignment, not for the build.
func (x *subtreeIndex) rebuild(s *Snapshot) {
	built := buildFenwicks(s)
	x.mu.Lock()
	x.install(s, built)
	x.mu.Unlock()
}

// buildFenwicks returns the trees of s, or nil when its graph is not a verified tree.
func buildFenwicks(s *Snapshot) *fenwicks {
	tree := s.Layout.Tree
	if tree == nil {
		return nil
	}
	n := s.Layout.N
	sums := make([]int64, n)
	usables := make([]int64, n)
	uncleans := make([]int64, n)
	for p := int32(0); int(p) < n; p++ {
		q := s.State.Quality(p, state.Demand)
		if state.Usable(q) {
			sums[tree.Tin[p]] = s.State.DemandFixed(p)
			usables[tree.Tin[p]] = 1
			if q != state.Good {
				uncleans[tree.Tin[p]] = 1
			}
		}
	}
	return &fenwicks{sum: kernel.NewFenwickFrom(sums), usable: kernel.NewFenwickFrom(usables), unclean: kernel.NewFenwickFrom(uncleans)}
}

// install is called with mu held for writing.
func (x *subtreeIndex) install(s *Snapshot, built *fenwicks) {
	x.layout = s.Layout
	x.dataVersion = s.Token.DataVersion
	x.topologyVersion = s.Token.TopologyVersion
	if built == nil {
		x.sum, x.usable, x.unclean = nil, nil, nil
	} else {
		x.sum, x.usable, x.unclean = built.sum, built.usable, built.unclean
	}
}

// update takes the index from prev to next, the data version that follows it, by applying the
// demand changes between them. If the index does not describe prev it is rebuilt for next.
func (x *subtreeIndex) update(prev, next *Snapshot, changes []state.Change) {
	// Only the writer changes these fields, and this is the writer: they can be read here
	// without the lock.
	if x.layout != prev.Layout || x.dataVersion != prev.Token.DataVersion {
		x.rebuild(next)
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.dataVersion = next.Token.DataVersion
	if x.sum == nil {
		return
	}
	tree := x.layout.Tree
	for i := range changes {
		c := &changes[i]
		if c.Field != state.Demand {
			continue
		}
		p := c.Index
		oq := prev.State.Quality(p, state.Demand)
		if state.Usable(oq) {
			x.sum.Add(tree.Tin[p], -prev.State.DemandFixed(p))
			x.usable.Add(tree.Tin[p], -1)
			if oq != state.Good {
				x.unclean.Add(tree.Tin[p], -1)
			}
		}
		if state.Usable(c.Quality) {
			x.sum.Add(tree.Tin[p], c.Fixed)
			x.usable.Add(tree.Tin[p], 1)
			if c.Quality != state.Good {
				x.unclean.Add(tree.Tin[p], 1)
			}
		}
	}
}

// query returns the subtree sum of physical node p for exactly snapshot s; the second result is
// false when the index does not describe s or s has no verified tree.
func (x *subtreeIndex) query(s *Snapshot, p int32) (kernel.SumAgg, bool) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	if x.sum == nil || x.layout != s.Layout || x.dataVersion != s.Token.DataVersion ||
		x.topologyVersion != s.Token.TopologyVersion {
		return kernel.SumAgg{}, false
	}
	tree := x.layout.Tree
	from := tree.Tin[p]
	to := from + tree.Size[p]
	return kernel.SumAgg{
		Sum:     x.sum.Range(from, to),
		Usable:  int(x.usable.Range(from, to)),
		Unclean: int(x.unclean.Range(from, to)),
		Members: int(to - from),
	}, true
}

// subtreeFromIndex returns the demand sum of the subtree below a physical index of snapshot s,
// taken from the subtree index. The second result is false when the index cannot answer for
// s: s is not the latest data version, or its graph is not a verified tree. The caller then
// scans.
func (db *DB) subtreeFromIndex(s *Snapshot, physical int32) (kernel.SumAgg, bool) {
	return db.subtreeIndex.query(s, physical)
}
