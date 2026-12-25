package engine

import (
	"math"
	"sync"
	"sync/atomic"

	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/solver"
	"github.com/snclabs/plant-flow/internal/state"
)

// NoWatermark is the watermark before the first event (Long.MIN_VALUE in Java).
const NoWatermark int64 = math.MinInt64

// Snapshot is one consistent, immutable view: a topology version, a data version and the
// layout both are stored in. Readers pin a snapshot and are never affected by later commits or
// layout changes.
//
// Nothing reachable from the exported fields is written after the snapshot was built, and
// callers must keep it that way. A Snapshot is always handled through a pointer.
type Snapshot struct {
	// Token names the versions this snapshot holds.
	Token SnapshotToken
	// Topology is the connection model.
	Topology *model.Topology
	// Layout is the memory layout the state is stored in.
	Layout *layout.Layout
	// Open holds the open flag per adjacency entry of Layout.
	Open []bool
	// State is the sensor state, in the physical order of Layout.
	State *state.PlantState
	// ZoneDemand holds the exact demand sum per zone (by zone index of Topology), maintained
	// incrementally and equal to a full scan.
	ZoneDemand []kernel.SumAgg
	// Watermark is the event-time watermark at commit, or NoWatermark before the first event.
	Watermark int64
	// CommittedAtMillis is the time of the commit that made this snapshot.
	CommittedAtMillis int64

	// derived is shared by snapshots that differ in state only.
	derived *Derived
	// Solve is the model result computed for this snapshot, or nil.
	Solve atomic.Pointer[SolveOutcome]
	// solveMu is held for the length of a model run on this snapshot (the Java code
	// synchronised on the snapshot), so that a second request waits for the first and uses its
	// result. Commits never take it; see the lock order at DB.
	solveMu sync.Mutex
}

// Derived holds values derived from topology and layout only; it is shared by snapshots that
// differ in state. Both values are computed on first use; computing one twice is harmless.
type Derived struct {
	// components is filled by Snapshot.components.
	components atomic.Pointer[[]int32]
	// problem is the network as the solver takes it; filled by Snapshot.problem.
	problem atomic.Pointer[solver.Problem]
}

func newSnapshot(
	token SnapshotToken,
	topology *model.Topology,
	l *layout.Layout,
	open []bool,
	st *state.PlantState,
	zoneDemand []kernel.SumAgg,
	watermark int64,
	committedAtMillis int64,
	derived *Derived,
) *Snapshot {
	return &Snapshot{
		Token:             token,
		Topology:          topology,
		Layout:            l,
		Open:              open,
		State:             st,
		ZoneDemand:        zoneDemand,
		Watermark:         watermark,
		CommittedAtMillis: committedAtMillis,
		derived:           derived,
	}
}

// components returns the component label per physical index over open links. The result is
// shared and must not be modified.
func (s *Snapshot) components() []int32 {
	if c := s.derived.components.Load(); c != nil {
		return *c
	}
	c := kernel.Components(s.Layout, s.Open)
	s.derived.components.Store(&c)
	return c
}
