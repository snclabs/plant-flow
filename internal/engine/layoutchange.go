package engine

import (
	"errors"
	"time"

	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/state"
)

// slotChange is a change in asset-slot space; what a layout change in progress must catch up
// with.
type slotChange struct {
	slot    int32
	field   state.Field
	value   float64
	fixed   int64
	quality uint8
}

// tracker collects the changes committed while a layout change is in progress.
type tracker struct {
	base    *Snapshot
	changes []slotChange
	invalid bool
}

// Candidate is a layout built for a snapshot but not published.
type Candidate struct {
	// Base is the snapshot the layout was built for.
	Base *Snapshot
	// Layout is the new layout.
	Layout *layout.Layout
	// Snapshot holds the base data in the candidate layout; equal to Base for every query.
	Snapshot *Snapshot
	// RemapNanos is the time it took to move the state into the layout.
	RemapNanos int64
}

// weights returns the access weights of the zones of t: how often each was aggregated or
// traced.
func (db *DB) weights(t *model.Topology) layout.Weights {
	hits := db.accessLog.zoneAggCounts()
	for zone, n := range db.accessLog.traceZoneCounts() {
		hits[zone] += n
	}
	w := make([]float64, len(t.Zones))
	for z, name := range t.Zones {
		w[z] = float64(hits[name])
	}
	return layout.Weights{ZoneWeight: w}
}

// buildLayout builds the layout of t under a policy, as the next epoch.
func (db *DB) buildLayout(t *model.Topology, policy layout.Policy) (*layout.Layout, error) {
	order := layout.Order(t, policy, db.cfg.Seed, db.weights(t))
	return layout.Build(t, order, policy, db.epochCounter.Add(1), db.cfg.BlockNodes)
}

// zoneDemand returns the demand sum of every zone, by a full scan.
func zoneDemand(l *layout.Layout, st *state.PlantState) []kernel.SumAgg {
	out := make([]kernel.SumAgg, len(l.ZoneMembers))
	for z := range out {
		out[z] = kernel.SumDemand(st, l.ZoneMembers[z])
	}
	return out
}

// BeginLayoutChange starts a layout change: from now until EndLayoutChange every committed
// state change is tracked, so a layout built from the returned snapshot can catch up before it
// is published. Only one layout change runs at a time; a second caller waits for the first to
// call EndLayoutChange, which must follow every BeginLayoutChange.
func (db *DB) BeginLayoutChange() *Snapshot {
	db.layoutChangeLock.Lock()
	db.writeLock.Lock()
	defer db.writeLock.Unlock()
	db.tracker = &tracker{base: db.current.Load()}
	return db.tracker.base
}

// EndLayoutChange ends the layout change started by BeginLayoutChange.
func (db *DB) EndLayoutChange() {
	db.writeLock.Lock()
	db.tracker = nil
	db.writeLock.Unlock()
	db.layoutChangeLock.Unlock()
}

// BuildCandidate builds the layout of policy for base and moves the state into it. Nothing is
// published; the candidate can be measured and compared first.
func (db *DB) BuildCandidate(base *Snapshot, policy layout.Policy) (*Candidate, error) {
	l, err := db.buildLayout(base.Topology, policy)
	if err != nil {
		return nil, err
	}
	if problem := l.Validate(base.Topology); problem != "" {
		return nil, errors.New("candidate layout is invalid: " + problem)
	}
	t0 := time.Now()
	n := l.N
	oldIndex := make([]int32, n)
	for p := range oldIndex {
		oldIndex[p] = base.Layout.Phys[l.Slot[p]]
	}
	st := base.State.Remap(n, oldIndex)
	for p := range oldIndex {
		if !st.SameAt(int32(p), base.State, oldIndex[p]) {
			return nil, errors.New("state differs after moving it to the candidate layout")
		}
	}
	remap := time.Since(t0).Nanoseconds()
	snap := newSnapshot(
		SnapshotToken{TopologyVersion: base.Token.TopologyVersion, DataVersion: base.Token.DataVersion, LayoutEpoch: l.Epoch},
		base.Topology,
		l,
		l.OpenMask(base.Topology),
		st,
		base.ZoneDemand,
		base.Watermark,
		base.CommittedAtMillis,
		&Derived{})
	return &Candidate{Base: base, Layout: l, Snapshot: snap, RemapNanos: remap}, nil
}

// PublishCandidate publishes a candidate atomically. Changes committed since the candidate's
// base snapshot are applied to it first and checked. It returns false, publishing nothing, if
// the topology changed meanwhile or the candidate does not belong to the layout change in
// progress. Readers that pinned the previous epoch keep using it until they finish.
//
// An error means that the candidate did not hold the committed state after catching up;
// nothing is published then either.
func (db *DB) PublishCandidate(c *Candidate) (bool, error) {
	db.writeLock.Lock()
	defer db.writeLock.Unlock()
	cur := db.current.Load()
	tr := db.tracker
	if tr == nil || tr.base != c.Base || tr.invalid || cur.Topology != c.Base.Topology {
		db.stats.LayoutSwitchAborts.Add(1)
		return false, nil
	}
	catchUp := make([]state.Change, 0, len(tr.changes))
	for _, sc := range tr.changes {
		catchUp = append(catchUp, state.Change{Index: c.Layout.Phys[sc.slot], Field: sc.field, Value: sc.value, Fixed: sc.fixed, Quality: sc.quality})
	}
	st := c.Snapshot.State.With(catchUp)
	for _, sc := range tr.changes {
		if !st.SameAt(c.Layout.Phys[sc.slot], cur.State, cur.Layout.Phys[sc.slot]) {
			db.stats.LayoutSwitchAborts.Add(1)
			return false, errors.New("candidate layout failed to catch up with committed state")
		}
	}
	next := newSnapshot(
		SnapshotToken{TopologyVersion: cur.Token.TopologyVersion, DataVersion: cur.Token.DataVersion, LayoutEpoch: c.Layout.Epoch},
		cur.Topology,
		c.Layout,
		c.Layout.OpenMask(cur.Topology),
		st,
		cur.ZoneDemand,
		cur.Watermark,
		cur.CommittedAtMillis,
		&Derived{})
	// The token's data version is unchanged, so the new snapshot replaces the entry of the
	// same version in the history rather than adding one.
	db.activePolicy.Store(uint32(c.Layout.Policy))
	db.subtreeIndex.rebuild(next)
	db.publish(next, cur)
	db.tracker = nil
	db.stats.LayoutSwitches.Add(1)
	return true, nil
}

// SwitchLayout builds and publishes the layout of policy in one step. The report has
// "published" (bool), "policy" (the label), "layout" (the epoch now in use, such as "E7"),
// "previous" (the epoch before), "buildNanos", "remapNanos" and "totalNanos" (int64) and, when
// nothing was published, "reason".
func (db *DB) SwitchLayout(policy layout.Policy) (map[string]any, error) {
	base := db.BeginLayoutChange()
	defer db.EndLayoutChange()
	t0 := time.Now()
	c, err := db.BuildCandidate(base, policy)
	if err != nil {
		return nil, err
	}
	ok, err := db.PublishCandidate(c)
	if err != nil {
		return nil, err
	}
	m := map[string]any{
		"published":  ok,
		"policy":     policy.Label(),
		"previous":   base.Token.Layout(),
		"buildNanos": c.Layout.BuildNanos,
		"remapNanos": c.RemapNanos,
	}
	if ok {
		m["layout"] = SnapshotToken{LayoutEpoch: c.Layout.Epoch}.Layout()
	} else {
		m["layout"] = db.current.Load().Token.Layout()
		m["reason"] = "topology_changed_during_build"
	}
	m["totalNanos"] = time.Since(t0).Nanoseconds()
	return m, nil
}
