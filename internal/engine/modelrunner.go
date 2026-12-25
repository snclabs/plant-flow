package engine

import (
	"math"
	"slices"
	"time"

	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/solver"
	"github.com/snclabs/plant-flow/internal/state"
)

// The model runner feeds a snapshot or a scenario to the model and applies the conservative
// acceptance rules (ModelRunner in the Java version).

const (
	// modelListLimit is the largest number of ids one list of a model result carries.
	modelListLimit = 20
	// reverseFlowTolerance: flow against a directed link below this (L/min) is numerical
	// noise, not a violation.
	reverseFlowTolerance = 1e-6
	// massBalanceTolerance: supply outflow and demand may differ by this fraction of the
	// demand (at least this many L/min).
	massBalanceTolerance = 1e-6
)

// modelProblem returns the network of a topology in a layout, with the given open mask, as the
// solver takes it.
func modelProblem(t *model.Topology, l *layout.Layout, open []bool) *solver.Problem {
	g := make([]float64, len(l.EdgeLink))
	for e := range g {
		if open[e] {
			g[e] = t.LinkG[l.EdgeLink[e]]
		}
	}
	fixed := make([]bool, l.N)
	head := make([]float64, l.N)
	for p := 0; p < l.N; p++ {
		s := l.Slot[p]
		if t.Kinds[s] == model.Supply {
			fixed[p] = true
			head[p] = t.Heads[s]
		}
	}
	return solver.NewProblem(l.N, l.Offset, l.Neighbor, g, fixed, head)
}

// problem returns the network of the snapshot as the solver takes it. It is built on first use
// and shared by the snapshots that differ in state only; building it twice is harmless.
func (s *Snapshot) problem() *solver.Problem {
	if p := s.derived.problem.Load(); p != nil {
		return p
	}
	p := modelProblem(s.Topology, s.Layout, s.Open)
	s.derived.problem.Store(p)
	return p
}

// modelDemand returns the demand per physical index in L/min. Equipment without a usable
// demand value is an incomplete input and is listed in missing; it is not assumed to draw
// nothing. A junction has no demand in the model unless one was given; but a junction whose
// reading was reported bad had one, and is an incomplete input as well. uncertain counts the
// inputs that are usable but not good (uncertain or late).
func modelDemand(t *model.Topology, l *layout.Layout, st *state.PlantState) (demand []float64, missing []string, uncertain int) {
	demand = make([]float64, l.N)
	for p := int32(0); int(p) < l.N; p++ {
		s := l.Slot[p]
		q := st.Quality(p, state.Demand)
		if t.Kinds[s] == model.Supply {
			continue
		}
		if state.Usable(q) {
			demand[p] = state.FromFixed(st.DemandFixed(p))
			if q != state.Good {
				uncertain++
			}
		} else if t.Kinds[s] == model.Equipment || state.Base(q) == state.Bad {
			missing = append(missing, t.AssetIDs[s])
		}
	}
	return demand, missing, uncertain
}

// invalidOutcome returns an outcome that must not be used, with the reason noted in detail.
func invalidOutcome(token SnapshotToken, now int64, reason string, headBySlot []float64, detail *OrderedMap, revision int) *SolveOutcome {
	detail.Put("reason", reason)
	return &SolveOutcome{
		Token:            token,
		ComputedAtMillis: now,
		ModelVersion:     solver.ModelVersion,
		Status:           SolveInvalid,
		Reason:           reason,
		HeadBySlot:       headBySlot,
		Detail:           detail,
		Revision:         revision,
	}
}

// headOfList returns the ids sorted and cut to modelListLimit.
//
// The Java version sorted with String.compareTo, the order of UTF-16 code units; this is the
// order of bytes. The two differ only where a character above U+FFFF meets one from U+E000 to
// U+FFFF.
func headOfList(ids []string) []string {
	slices.Sort(ids)
	if len(ids) > modelListLimit {
		return slices.Clone(ids[:modelListLimit])
	}
	return ids
}

// runModel runs the model on the state and the open mask of a snapshot or of a scenario over
// it. problem must be the network of base with that open mask. warmBySlot, if not nil, holds
// the heads of an earlier valid run per asset slot, to start from.
func runModel(base *Snapshot, st *state.PlantState, open []bool, problem *solver.Problem, warmBySlot []float64, cfg *Config, revision int) *SolveOutcome {
	t := base.Topology
	l := base.Layout
	now := cfg.Clock()
	detail := NewOrderedMap()
	detail.Put("modelVersion", solver.ModelVersion)
	detail.Put("modelValidation", "reference_model_not_site_validated")
	demand, missing, uncertain := modelDemand(t, l, st)
	detail.Put("uncertainInputs", uncertain)
	if len(missing) > 0 {
		detail.Put("missingInputs", len(missing))
		detail.Put("missingInputAssets", headOfList(missing))
		return invalidOutcome(base.Token, now, "missing_input", nil, detail, revision)
	}
	if !slices.Contains(problem.Fixed, true) {
		// Without a supply there is nothing to solve; "all heads undefined" is not a result.
		return invalidOutcome(base.Token, now, "no_supply", nil, detail, revision)
	}
	opt := solver.DefaultOptions.WithMaxIterations(solver.IterationsFor(l.N))
	if cfg.SolveTimeLimitMillis > 0 {
		opt = opt.WithDeadline(time.Now().Add(time.Duration(cfg.SolveTimeLimitMillis) * time.Millisecond))
	}
	var res *solver.Result
	if warmBySlot != nil {
		warm := make([]float64, l.N)
		for p := range warm {
			warm[p] = warmBySlot[l.Slot[p]]
		}
		// The local path is taken only if it meets the same residual and mass-balance criteria.
		w := solver.Solve(problem, demand, warm, opt.WithMaxIterations(min(cfg.WarmStartIterations, opt.MaxIterations)))
		if w.Converged {
			w.Path = solver.PathWarmStart
			res = w
		}
	}
	if res == nil {
		res = solver.Solve(problem, demand, nil, opt)
		res.Path = solver.PathFull
	}
	return modelOutcome(base, open, problem, demand, res, detail, now, revision)
}

// modelOutcome checks what the solver returned and turns it into an outcome.
func modelOutcome(base *Snapshot, open []bool, problem *solver.Problem, demand []float64, res *solver.Result, detail *OrderedMap, now int64, revision int) *SolveOutcome {
	t := base.Topology
	l := base.Layout
	detail.Put("path", res.Path)
	detail.Put("iterations", res.Iterations)
	detail.Put("residual", res.Residual)
	detail.Put("maxImbalance", res.MaxImbalance)
	detail.Put("converged", res.Converged)
	if res.StoppedBy != "" {
		detail.Put("stoppedBy", res.StoppedBy)
	}
	total := 0.0
	for p := 0; p < l.N; p++ {
		if problem.Active[p] {
			total += demand[p]
		}
	}
	detail.Put("suppliedDemand", total)
	detail.Put("unit", "L/min")
	if !res.Converged {
		return invalidOutcome(base.Token, now, "not_converged", nil, detail, revision)
	}
	headBySlot := make([]float64, l.N)
	for p := 0; p < l.N; p++ {
		headBySlot[l.Slot[p]] = res.Head[p]
	}
	outflow := NewOrderedMap()
	sourceTotal := 0.0
	for s := 0; s < l.N; s++ {
		if t.Kinds[s] == model.Supply {
			q := solver.Outflow(problem, res.Head, int(l.Phys[s]))
			outflow.Put(t.AssetIDs[s], q)
			sourceTotal += q
		}
	}
	detail.Put("supplyOutflow", outflow)
	massError := math.Abs(sourceTotal - total)
	detail.Put("massBalanceError", massError)
	unreached := 0
	for p := 0; p < l.N; p++ {
		if !problem.Fixed[p] && !problem.Active[p] {
			unreached++
		}
	}
	// Assets no supply can reach have no head in the model, whether or not they draw anything.
	detail.Put("assetsWithoutSupply", unreached)
	minSlot := -1
	for s := 0; s < l.N; s++ {
		if !math.IsNaN(headBySlot[s]) && t.Kinds[s] != model.Supply &&
			(minSlot < 0 || headBySlot[s] < headBySlot[minSlot] ||
				(headBySlot[s] == headBySlot[minSlot] && t.AssetIDs[s] < t.AssetIDs[minSlot])) {
			minSlot = s
		}
	}
	if minSlot >= 0 {
		detail.Put("minHead", NewOrderedMap().Put("asset", t.AssetIDs[minSlot]).Put("kPa", headBySlot[minSlot]))
	}
	if len(res.Unsupplied) > 0 {
		ids := make([]string, 0, len(res.Unsupplied))
		for _, p := range res.Unsupplied {
			ids = append(ids, t.AssetIDs[l.Slot[p]])
		}
		detail.Put("unsupplied", len(ids))
		detail.Put("unsuppliedAssets", headOfList(ids))
		return invalidOutcome(base.Token, now, "unsupplied_demand", headBySlot, detail, revision)
	}
	// What the supplies deliver must be what is drawn. The node-by-node check allows each node
	// a small error; this one does not let those errors add up to a visible amount.
	if !(massError <= massBalanceTolerance*math.Max(1, total)) {
		return invalidOutcome(base.Token, now, "mass_balance", headBySlot, detail, revision)
	}
	// The model is linear, so it will carry any demand at the price of a head below zero. Such
	// a result says that the supply cannot carry the demand; it is not a usable set of heads.
	var negative []string
	for s := 0; s < l.N; s++ {
		if headBySlot[s] < 0 {
			negative = append(negative, t.AssetIDs[s])
		}
	}
	if len(negative) > 0 {
		detail.Put("negativeHeads", len(negative))
		detail.Put("negativeHeadAssets", headOfList(negative))
		return invalidOutcome(base.Token, now, "negative_head", headBySlot, detail, revision)
	}
	var reverse []string
	// No link flow can be further off than the node imbalances add up to; a flow against a
	// directed link that is smaller than that is the solver's noise, not a violation.
	noise := math.Max(reverseFlowTolerance, res.SumImbalance)
	for u := 0; u < l.N; u++ {
		for e := l.Offset[u]; e < l.Offset[u+1]; e++ {
			link := l.EdgeLink[e]
			if !open[e] || !t.LinkDirected[link] || l.EdgeDir[e] != layout.DirDown {
				continue
			}
			hu := res.Head[u]
			hv := res.Head[l.Neighbor[e]]
			if !math.IsNaN(hu) && !math.IsNaN(hv) && t.LinkG[link]*(hu-hv) < -noise {
				reverse = append(reverse, t.LinkIDs[link])
			}
		}
	}
	if len(reverse) > 0 {
		detail.Put("reverseFlowLinks", headOfList(reverse))
		return invalidOutcome(base.Token, now, "reverse_flow", headBySlot, detail, revision)
	}
	return &SolveOutcome{
		Token:            base.Token,
		ComputedAtMillis: now,
		ModelVersion:     solver.ModelVersion,
		Status:           SolveValid,
		HeadBySlot:       headBySlot,
		Detail:           detail,
		Revision:         revision,
	}
}
