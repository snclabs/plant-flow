package engine

import (
	"sync"

	"github.com/snclabs/plant-flow/internal/state"
)

// demandPatch is the latest patched demand of one asset of a scenario.
type demandPatch struct {
	fixed   int64
	quality uint8
}

// Scenario is a virtual branch of one snapshot. It shares the snapshot's topology and every
// state block it did not change; its writes never reach the committed state, the log or
// another scenario.
//
// All access to the unexported fields is under mu, except solveLock, which is a lock itself.
type Scenario struct {
	// Name is the name the scenario was forked under.
	Name string
	// Base is the snapshot this was forked from, kept pinned for the scenario's lifetime.
	Base *Snapshot
	// CreatedAtMillis is when the scenario was forked.
	CreatedAtMillis int64

	// mu stands for the Java monitor of the scenario: every access to its state holds it.
	mu    sync.Mutex
	state *state.PlantState
	// demandPatches holds the latest patched demand per physical index.
	demandPatches map[int32]demandPatch
	// linkOverrides maps a link index to its virtual open state.
	linkOverrides map[int32]bool
	// open is the open mask with the overrides applied, or nil while there are none. A patch
	// replaces the slice and never writes into it: a running model may hold the old one.
	open     []bool
	patches  int
	revision int
	solve    *SolveOutcome
	// copiedBytes is the state this scenario holds apart from its base; counted against the
	// total bound (DB.scenarioBytes).
	copiedBytes int64
	// dropped is set when the scenario was dropped; a statement that still holds the object
	// must stop.
	dropped bool
	// solveLock is held for the length of a model run, so a second run of the same scenario
	// waits for the first. It is taken before mu and never while mu or any other lock is held.
	solveLock sync.Mutex
	pin       *Pin
}

// newScenario returns a scenario over the snapshot of pin. The pin is released by release.
func newScenario(name string, pin *Pin, now int64) *Scenario {
	return &Scenario{
		Name:            name,
		Base:            pin.Snapshot,
		CreatedAtMillis: now,
		state:           pin.Snapshot.State,
		demandPatches:   map[int32]demandPatch{},
		linkOverrides:   map[int32]bool{},
		pin:             pin,
	}
}

// openMask returns the open flag per adjacency entry as the scenario sees it. Call with mu
// held. The result must not be modified.
func (sc *Scenario) openMask() []bool {
	if sc.open == nil {
		return sc.Base.Open
	}
	return sc.open
}

// release gives up the pin on the base snapshot.
func (sc *Scenario) release() {
	sc.pin.Close()
}

// currentSolve returns the model result of the scenario's present revision, or nil. Call with
// mu held.
func (sc *Scenario) currentSolve() *SolveOutcome {
	if sc.solve != nil && sc.solve.Revision == sc.revision {
		return sc.solve
	}
	return nil
}

// describe returns the description of the scenario for listings.
func (sc *Scenario) describe() *OrderedMap {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.describeLocked()
}

// describeLocked is describe for a caller that holds mu.
func (sc *Scenario) describeLocked() *OrderedMap {
	m := NewOrderedMap()
	m.Put("name", sc.Name)
	m.Put("base", sc.Base.Token.Snapshot())
	m.Put("topology", sc.Base.Token.Topology())
	m.Put("patches", sc.patches)
	m.Put("revision", sc.revision)
	m.Put("copiedBlocks", sc.state.DifferingBlocks(sc.Base.State))
	m.Put("totalBlocks", sc.state.BlockCount())
	m.Put("copiedBytes", sc.state.CopiedBytes(sc.Base.State))
	m.Put("linkOverrides", len(sc.linkOverrides))
	solved := "not_solved"
	if o := sc.currentSolve(); o != nil {
		solved = o.Status
	}
	m.Put("solved", solved)
	return m
}
