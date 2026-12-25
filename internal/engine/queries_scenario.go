package engine

import (
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/solver"
	"github.com/snclabs/plant-flow/internal/state"
)

// scenario returns the scenario registered under a name.
func (q *Queries) scenario(name string) (*Scenario, error) {
	q.db.scenariosMu.Lock()
	sc := q.db.scenarios[name]
	q.db.scenariosMu.Unlock()
	if sc == nil {
		return nil, NotFound("UNKNOWN_SCENARIO", "no scenario '"+name+"'")
	}
	return sc, nil
}

// allScenarios returns the registered scenarios, sorted by name (in the order of bytes; the
// Java version sorted by UTF-16 code units).
func (q *Queries) allScenarios() []*Scenario {
	q.db.scenariosMu.Lock()
	all := make([]*Scenario, 0, len(q.db.scenarios))
	for _, sc := range q.db.scenarios {
		all = append(all, sc)
	}
	q.db.scenariosMu.Unlock()
	slices.SortFunc(all, func(a, b *Scenario) int { return strings.Compare(a.Name, b.Name) })
	return all
}

// live refuses a dropped scenario. Call with the scenario's mutex held: a statement must not
// act on a dropped scenario.
func live(sc *Scenario) error {
	if sc.dropped {
		return NotFound("UNKNOWN_SCENARIO", "scenario '"+sc.Name+"' was dropped")
	}
	return nil
}

func (q *Queries) scenarioResult(op string, sc *Scenario) *QueryResult {
	return q.result(op, sc.Base).put("scenario", sc.Name).put("inputs", "virtual")
}

// checkScenarioName applies the rules of an id to the name of a scenario.
func checkScenarioName(name string) error {
	if name == "" || (len(name) > model.MaxIDLength && utf8.RuneCountInString(name) > model.MaxIDLength) {
		return BadRequest("BAD_SCENARIO_NAME", "scenario name must have 1 to 128 characters")
	}
	for i := 0; i < len(name); i++ {
		if c := name[i]; c < 0x20 || c == 0x7f {
			return BadRequest("BAD_SCENARIO_NAME", "scenario name contains a control character")
		}
	}
	if !utf8.ValidString(name) {
		return BadRequest("BAD_SCENARIO_NAME", "scenario name is not valid Unicode text")
	}
	return nil
}

// Fork forks a scenario from the latest (version nil) or a retained data version. Production
// state is not touched. A database that was closed refuses with status 503 and the code CLOSED,
// as it refuses a commit.
func (q *Queries) Fork(name string, version *int64) (*QueryResult, error) {
	if err := checkScenarioName(name); err != nil {
		return nil, err
	}
	sc, err := q.register(name, version)
	if err != nil {
		return nil, err
	}
	return q.scenarioResult("FORK_SCENARIO", sc).put("status", "valid").put("detail", sc.describe()), nil
}

// register adds a new scenario. The count is checked and the scenario added in one step, or
// concurrent forks would all pass the check.
func (q *Queries) register(name string, version *int64) (*Scenario, error) {
	db := q.db
	db.scenariosMu.Lock()
	defer db.scenariosMu.Unlock()
	// Close drops every scenario, and with it the pin on its base. One forked afterwards would
	// keep its pin for good. Close sets the flag before it lists the scenarios under this
	// lock, so a fork either is in that list or sees the flag here.
	if db.closed.Load() {
		return nil, errClosed()
	}
	if _, exists := db.scenarios[name]; exists {
		return nil, Conflict("SCENARIO_EXISTS", "scenario '"+name+"' already exists")
	}
	if len(db.scenarios) >= db.cfg.MaxScenarios {
		return nil, NewError(429, "TOO_MANY_SCENARIOS", "at most "+strconv.Itoa(db.cfg.MaxScenarios)+" scenarios may exist")
	}
	pin, err := db.Pin(version)
	if err != nil {
		return nil, err
	}
	sc := newScenario(name, pin, db.cfg.Clock())
	db.scenarios[name] = sc
	return sc, nil
}

// linkPatch is the virtual open state of one link.
type linkPatch struct {
	link int32
	open bool
}

// Patch applies patches to a scenario atomically: all are checked before any is applied.
func (q *Queries) Patch(name string, patches []Patch) (*QueryResult, error) {
	sc, err := q.scenario(name)
	if err != nil {
		return nil, err
	}
	if len(patches) == 0 {
		return nil, BadRequest("BAD_PATCH", "no patches given")
	}
	db := q.db
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if err := live(sc); err != nil {
		return nil, err
	}
	s := sc.Base
	var changes []state.Change
	var links []linkPatch
	for i := range patches {
		p := &patches[i]
		if p.Link != "" || p.Open != nil {
			link := s.Topology.Link(p.Link)
			if link < 0 || p.Open == nil {
				return nil, NotFound("UNKNOWN_LINK", "no link '"+p.Link+"' in "+s.Token.Topology())
			}
			links = append(links, linkPatch{link: link, open: *p.Open})
			continue
		}
		slot, err := slotOf(s, p.Asset)
		if err != nil {
			return nil, err
		}
		phys := s.Layout.Phys[slot]
		if p.Field == nil || int(*p.Field) >= state.NumFields || p.Value == nil || math.IsNaN(*p.Value) || math.IsInf(*p.Value, 0) {
			return nil, BadRequest("BAD_PATCH", "a patch needs a field and a finite value")
		}
		v := *p.Value
		switch *p.Field {
		case state.Demand:
			if v < 0 || v > state.DemandMax {
				return nil, BadRequest("BAD_PATCH", "virtual demand must be between 0 and "+strconv.FormatFloat(state.DemandMax, 'f', 1, 64))
			}
			if s.Topology.Kinds[slot] == model.Supply {
				// The model gives a supply a head, not a demand; a patch it would ignore is refused.
				return nil, BadRequest("BAD_PATCH", "'"+p.Asset+"' is a supply and has no demand")
			}
		case state.Status:
			if v != math.RoundToEven(v) || v < 0 || v > 255 {
				return nil, BadRequest("BAD_PATCH", "status must be a whole number from 0 to 255")
			}
		default:
			if math.Abs(v) > 1e9 {
				return nil, BadRequest("BAD_PATCH", "value out of range")
			}
		}
		changes = append(changes, state.NewChange(phys, *p.Field, v, state.Good))
	}
	next := sc.state.With(changes)
	bytes := next.CopiedBytes(s.State)
	// All scenarios together stay within one bound: each may otherwise grow into a full copy.
	total := db.scenarioBytes.Add(bytes - sc.copiedBytes)
	if total > db.cfg.MaxScenarioBytes && bytes > sc.copiedBytes {
		db.scenarioBytes.Add(sc.copiedBytes - bytes)
		return nil, NewError(
			413, "MEMORY_LIMIT",
			"this patch would bring the state held by all scenarios to "+strconv.FormatInt(total, 10)+
				" bytes, more than the limit of "+strconv.FormatInt(db.cfg.MaxScenarioBytes, 10)+
				"; drop scenarios or patch fewer assets")
	}
	sc.copiedBytes = bytes
	sc.state = next
	for i := range changes {
		if c := &changes[i]; c.Field == state.Demand {
			sc.demandPatches[c.Index] = demandPatch{fixed: c.Fixed, quality: c.Quality}
		}
	}
	if len(links) > 0 {
		// A new slice, so a model run that copied the reference keeps a consistent mask.
		open := slices.Clone(sc.openMask())
		for _, lp := range links {
			sc.linkOverrides[lp.link] = lp.open
			for _, end := range [2]int32{s.Topology.LinkFrom[lp.link], s.Topology.LinkTo[lp.link]} {
				u := s.Layout.Phys[end]
				for k := s.Layout.Offset[u]; k < s.Layout.Offset[u+1]; k++ {
					if s.Layout.EdgeLink[k] == lp.link {
						open[k] = lp.open
					}
				}
			}
		}
		sc.open = open
	}
	sc.patches += len(patches)
	sc.revision++
	return q.scenarioResult("PATCH_SCENARIO", sc).put("status", "valid").put("detail", sc.describeLocked()), nil
}

// SolveScenario runs the model on a scenario. An earlier result of an older revision is
// replaced. The run holds the scenario's mutex only to copy what it needs and to store the
// result, so listing and aggregating scenarios do not wait for it.
func (q *Queries) SolveScenario(name, model string) (*QueryResult, error) {
	if err := checkModel(model); err != nil {
		return nil, err
	}
	sc, err := q.scenario(name)
	if err != nil {
		return nil, err
	}
	outcome, err := q.solveScenario(sc)
	if err != nil {
		return nil, err
	}
	// Model output, computed from virtual inputs.
	r := q.scenarioResult("SOLVE_SCENARIO", sc).put("inputs", "model").put("basis", "virtual")
	r.put("revision", outcome.Revision)
	fillSolve(r, outcome)
	return r, nil
}

// solveScenario returns the model result of the scenario's present revision, running the model
// if there is none. A second request for the same scenario waits for the first.
func (q *Queries) solveScenario(sc *Scenario) (*SolveOutcome, error) {
	s := sc.Base
	sc.solveLock.Lock()
	defer sc.solveLock.Unlock()
	sc.mu.Lock()
	if err := live(sc); err != nil {
		sc.mu.Unlock()
		return nil, err
	}
	outcome := sc.currentSolve()
	st := sc.state
	open := sc.openMask()
	ownMask := sc.open != nil
	revision := sc.revision
	sc.mu.Unlock()
	if outcome != nil {
		return outcome, nil
	}
	if q.db.cfg.BeforeSolve != nil {
		q.db.cfg.BeforeSolve()
	}
	var problem *solver.Problem
	if ownMask {
		problem = modelProblem(s.Topology, s.Layout, open)
	} else {
		problem = s.problem()
	}
	var warm []float64
	if baseSolve := s.Solve.Load(); baseSolve != nil && baseSolve.Valid() {
		warm = baseSolve.HeadBySlot
	}
	outcome = runModel(s, st, open, problem, warm, q.db.cfg, revision)
	sc.mu.Lock()
	defer sc.mu.Unlock()
	// Dropped, or dropped and forked again under the same name, while the model ran: the
	// result belongs to a scenario that no longer exists.
	if err := live(sc); err != nil {
		return nil, err
	}
	if sc.revision == revision {
		sc.solve = outcome
	}
	return outcome, nil
}

// sparseZoneDemand returns the demand sum of a zone in a scenario, in minimal mode: the base
// sum plus the difference of every patched member of the zone. Call with the scenario's mutex
// held.
func sparseZoneDemand(sc *Scenario, z int32) kernel.SumAgg {
	s := sc.Base
	base := s.ZoneDemand[z]
	sum := base.Sum
	usable := base.Usable
	unclean := base.Unclean
	for p, patch := range sc.demandPatches {
		if s.Layout.ZoneOfPhys[p] != z {
			continue
		}
		oq := s.State.Quality(p, state.Demand)
		if state.Usable(oq) {
			sum -= s.State.DemandFixed(p)
			usable--
			if oq != state.Good {
				unclean--
			}
		}
		if state.Usable(patch.quality) {
			sum += patch.fixed
			usable++
			if patch.quality != state.Good {
				unclean++
			}
		}
	}
	return kernel.SumAgg{Sum: sum, Usable: usable, Unclean: unclean, Members: base.Members}
}

// AggZoneScenario aggregates one zone inside a scenario.
func (q *Queries) AggZoneScenario(name, zone, metricName string) (*QueryResult, error) {
	m, err := parseMetric(metricName)
	if err != nil {
		return nil, err
	}
	sc, err := q.scenario(name)
	if err != nil {
		return nil, err
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if err := live(sc); err != nil {
		return nil, err
	}
	s := sc.Base
	z, err := zoneIndex(s, zone)
	if err != nil {
		return nil, err
	}
	r := q.scenarioResult("AGG_ZONE", sc).put("zone", zone).put("metric", metricName)
	switch m {
	case metricDemand:
		fillSum(r, sparseZoneDemand(sc, z), "base_sum_plus_patches")
	case metricAssetCount:
		fillCount(r, len(s.Layout.ZoneMembers[z]))
	default:
		f := floatField(m)
		agg, err := kernel.AggFloat(sc.state, s.Layout.ZoneMembers[z], f)
		if err != nil {
			return nil, err
		}
		fillFloat(r, m, agg, f)
	}
	return r, nil
}

// TraceScenario returns the assets reachable inside a scenario, honouring its virtual link
// states. kind and direction are as for Trace.
func (q *Queries) TraceScenario(name, from, kind, direction string) (*QueryResult, error) {
	dir, dirName, err := parseDirection(direction)
	if err != nil {
		return nil, err
	}
	if kind, err = parseStartKind(kind); err != nil {
		return nil, err
	}
	sc, err := q.scenario(name)
	if err != nil {
		return nil, err
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if err := live(sc); err != nil {
		return nil, err
	}
	s := sc.Base
	starts, err := q.starts(s, from, kind, false)
	if err != nil {
		return nil, err
	}
	visited := kernel.Reach(s.Layout, sc.openMask(), starts, dir)
	r := q.scenarioResult("TRACE_CONNECTIONS", sc).put("from", from).put("direction", dirName)
	fillTrace(r, s, visited)
	return r, nil
}

// laneValue is the demand sum of one zone for one lane of a batch.
type laneValue struct {
	scenario string
	agg      kernel.SumAgg
}

// batchInfo says how a batch over scenarios was executed.
type batchInfo struct {
	tiles             int
	materializedBytes int64
	materializeNanos  int64
}

// denseZoneDemand returns the demand of one zone for many scenarios of one base snapshot, as a
// dense tile: the values of a node for all lanes lie next to each other, so one pass over the
// zone updates every lane. The lanes are split into several tiles when one would exceed the
// memory bound. Call with the mutex of every lane held.
func denseZoneDemand(s *Snapshot, z int32, lanes []*Scenario, maxBytes int64, info *batchInfo) ([]laneValue, error) {
	members := s.Layout.ZoneMembers[z]
	shift := s.Layout.BlockShift
	b := s.Layout.BlockNodes
	blocks := make([]int, 0, len(members))
	for _, member := range members {
		block := int(member >> shift)
		if len(blocks) == 0 || blocks[len(blocks)-1] != block {
			blocks = append(blocks, block)
		}
	}
	nb := len(blocks)
	perLane := int64(nb) * int64(b) * 9
	lanesPerTile := len(lanes)
	if perLane != 0 {
		lanesPerTile = int(min(int64(len(lanes)), maxBytes/perLane))
	}
	if lanesPerTile < 1 {
		return nil, NewError(
			413, "MEMORY_LIMIT",
			"one scenario lane of this zone needs "+strconv.FormatInt(perLane, 10)+" bytes, more than the limit of "+strconv.FormatInt(maxBytes, 10))
	}
	out := make([]laneValue, 0, len(lanes))
	for start := 0; start < len(lanes); start += lanesPerTile {
		k := min(lanesPerTile, len(lanes)-start)
		t0 := time.Now()
		tile := make([]int64, nb*b*k)
		usableTile := make([]uint8, nb*b*k)
		for lane := 0; lane < k; lane++ {
			st := lanes[start+lane].state
			for bi := 0; bi < nb; bi++ {
				demand := st.BlockDemand(blocks[bi])
				quality := st.BlockQuality(blocks[bi], state.Demand)
				base := bi*b*k + lane
				for off := 0; off < b; off++ {
					q := quality[off]
					tile[base+off*k] = demand[off]
					switch {
					case !state.Usable(q):
						usableTile[base+off*k] = 0
					case q == state.Good:
						usableTile[base+off*k] = 1
					default:
						usableTile[base+off*k] = 2
					}
				}
			}
		}
		info.materializeNanos += time.Since(t0).Nanoseconds()
		info.materializedBytes += int64(len(tile)) * 9
		info.tiles++
		sum := make([]int64, k)
		usable := make([]int, k)
		unclean := make([]int, k)
		bi := 0
		for _, member := range members {
			block := int(member >> shift)
			for blocks[bi] != block {
				bi++
			}
			row := (bi*b + (int(member) & (b - 1))) * k
			for lane := 0; lane < k; lane++ {
				u := usableTile[row+lane]
				if u != 0 {
					sum[lane] += tile[row+lane]
					usable[lane]++
					if u == 2 {
						unclean[lane]++
					}
				}
			}
		}
		for lane := 0; lane < k; lane++ {
			out = append(out, laneValue{
				scenario: lanes[start+lane].Name,
				agg:      kernel.SumAgg{Sum: sum[lane], Usable: usable[lane], Unclean: unclean[lane], Members: len(members)},
			})
		}
	}
	return out, nil
}

// scenarioGroup holds the scenarios of one base snapshot, sorted by name.
type scenarioGroup struct {
	base  *Snapshot
	lanes []*Scenario
}

// AggZoneAllScenarios returns the demand of one zone in every scenario. Scenarios are grouped
// by base snapshot; a group with few scenarios is evaluated from the base sum and each
// scenario's patches (minimal mode), a larger one as a dense tile. Both give the same exact
// sums. forceMode is empty to choose by the size of the group, "dense" to use the tile for
// every group, and any other text ("sparse") for minimal mode.
func (q *Queries) AggZoneAllScenarios(zone, metricName, forceMode string) (*QueryResult, error) {
	m, err := parseMetric(metricName)
	if err != nil {
		return nil, err
	}
	if m != metricDemand {
		return nil, BadRequest("UNSUPPORTED", "IN ALL SCENARIOS supports the demand metric only")
	}
	db := q.db
	var groups []*scenarioGroup
	byBase := map[*Snapshot]*scenarioGroup{}
	for _, sc := range q.allScenarios() {
		g := byBase[sc.Base]
		if g == nil {
			g = &scenarioGroup{base: sc.Base}
			byBase[sc.Base] = g
			groups = append(groups, g)
		}
		g.lanes = append(g.lanes, sc)
	}
	if hook := db.afterListScenarios.Load(); hook != nil {
		(*hook)()
	}
	latest := db.Current().Token
	known := db.Current().Topology.Zone(zone) >= 0
	for _, g := range groups {
		known = known || g.base.Topology.Zone(zone) >= 0
	}
	if !known {
		// A zone nobody knows is a mistake in the question, not "no scenario has demand there".
		return nil, NotFound("UNKNOWN_ZONE", "no zone '"+zone+"' in "+latest.Topology()+" or in the base of any scenario")
	}
	values := map[string]any{}
	sparseGroups := 0
	info := &batchInfo{}
	for _, g := range groups {
		s := g.base
		z := s.Topology.Zone(zone)
		if z < 0 {
			continue
		}
		dense := forceMode == "dense" || (forceMode == "" && len(g.lanes) >= db.cfg.DenseMinLanes)
		// A scenario that was dropped after the scenarios were listed is left out: the batch
		// must not answer for a scenario that is gone. Whether it was is known only under its
		// mutex.
		var lv []laneValue
		if dense {
			// Lock order by name keeps two concurrent batches from waiting on each other.
			live := make([]*Scenario, 0, len(g.lanes))
			for _, sc := range g.lanes {
				sc.mu.Lock()
				if !sc.dropped {
					live = append(live, sc)
				}
			}
			if len(live) > 0 {
				lv, err = denseZoneDemand(s, z, live, db.cfg.MaxTileBytes, info)
			}
			for _, sc := range g.lanes {
				sc.mu.Unlock()
			}
			if err != nil {
				return nil, err
			}
		} else {
			sparseGroups++
			lv = make([]laneValue, 0, len(g.lanes))
			for _, sc := range g.lanes {
				sc.mu.Lock()
				if !sc.dropped {
					lv = append(lv, laneValue{scenario: sc.Name, agg: sparseZoneDemand(sc, z)})
				}
				sc.mu.Unlock()
			}
		}
		for _, v := range lv {
			lane := NewOrderedMap()
			quality := v.agg.Quality()
			if quality == "empty" {
				lane.Put("value", nil)
			} else {
				lane.Put("value", state.FromFixed(v.agg.Sum))
			}
			lane.Put("quality", quality)
			lane.Put("snapshot", s.Token.Snapshot())
			lane.Put("topology", s.Token.Topology())
			lane.Put("stale", !s.Token.SameData(latest))
			lane.Put("missing", v.agg.Missing())
			lane.Put("uncertain", v.agg.Unclean)
			values[v.scenario] = lane
		}
	}
	r := newPlainResult("AGG_ZONE_SCENARIOS")
	r.put("latest", latest.Snapshot()+"/"+latest.Topology())
	r.put("zone", zone).put("metric", metricName).put("unit", state.Demand.Unit()).put("inputs", "virtual").put("status", "valid")
	r.put("value", values)
	d := NewOrderedMap()
	d.Put("scenarios", len(values))
	d.Put("baseSnapshots", len(groups))
	d.Put("sparseGroups", sparseGroups)
	d.Put("denseTiles", info.tiles)
	d.Put("materializedBytes", info.materializedBytes)
	d.Put("materializeNanos", info.materializeNanos)
	r.put("detail", d)
	return r, nil
}

func openOrClosed(open bool) string {
	if open {
		return "open"
	}
	return "closed"
}

// sumOrNil is the value of a demand sum in L/min, or nil when no member has a usable value.
func sumOrNil(agg kernel.SumAgg) any {
	if agg.Usable == 0 {
		return nil
	}
	return state.FromFixed(agg.Sum)
}

// Compare compares a scenario with its base snapshot (other empty), or with another scenario
// of the same base.
func (q *Queries) Compare(name, other string) (*QueryResult, error) {
	a, err := q.scenario(name)
	if err != nil {
		return nil, err
	}
	var b *Scenario
	if other != "" {
		if b, err = q.scenario(other); err != nil {
			return nil, err
		}
	}
	s := a.Base
	if b != nil && b.Base != s {
		return nil, Conflict("DIFFERENT_BASE", "the two scenarios were forked from different snapshots")
	}
	with := other
	if b == nil {
		with = "base"
	}
	r := q.scenarioResult("COMPARE_SCENARIO", a).put("with", with)
	zones := map[string]any{}
	partial := false
	var left, right *state.PlantState
	var leftSolve, rightSolve *SolveOutcome
	nz := len(s.Topology.Zones)
	la := make([]kernel.SumAgg, nz)
	ra := make([]kernel.SumAgg, nz)
	var leftLinks, rightLinks map[int32]bool

	a.mu.Lock()
	if err := live(a); err != nil {
		a.mu.Unlock()
		return nil, err
	}
	right = a.state
	rightLinks = maps.Clone(a.linkOverrides)
	rightSolve = a.currentSolve()
	for z := range ra {
		ra[z] = sparseZoneDemand(a, int32(z))
	}
	a.mu.Unlock()

	if b == nil {
		left = s.State
		if rightSolve != nil {
			leftSolve = q.solveBase(s)
		}
		la = s.ZoneDemand
	} else {
		b.mu.Lock()
		if err := live(b); err != nil {
			b.mu.Unlock()
			return nil, err
		}
		left = b.state
		leftLinks = maps.Clone(b.linkOverrides)
		leftSolve = b.currentSolve()
		for z := range la {
			la[z] = sparseZoneDemand(b, int32(z))
		}
		b.mu.Unlock()
	}
	for z := range la {
		if la[z] == ra[z] {
			continue
		}
		m := NewOrderedMap()
		m.Put("before", sumOrNil(la[z]))
		m.Put("after", sumOrNil(ra[z]))
		// A difference of two sums means something only if both cover the same members; a
		// member missing on one side would otherwise count as zero.
		sameMembers := la[z].Missing() == 0 && ra[z].Missing() == 0
		if sameMembers {
			m.Put("delta", state.FromFixed(ra[z].Sum-la[z].Sum))
		} else {
			m.Put("delta", nil)
		}
		m.Put("missingBefore", la[z].Missing())
		m.Put("missingAfter", ra[z].Missing())
		partial = partial || !sameMembers
		zones[s.Topology.Zones[z]] = m
	}
	// Virtual valves: links whose open state differs between the two sides.
	changedLinks := map[string]any{}
	linkIDs := map[int32]bool{}
	for link := range leftLinks {
		linkIDs[link] = true
	}
	for link := range rightLinks {
		linkIDs[link] = true
	}
	for link := range linkIDs {
		before, ok := leftLinks[link]
		if !ok {
			before = s.Topology.LinkOpen[link]
		}
		after, ok := rightLinks[link]
		if !ok {
			after = s.Topology.LinkOpen[link]
		}
		if before != after {
			changedLinks[s.Topology.LinkIDs[link]] = NewOrderedMap().Put("before", openOrClosed(before)).Put("after", openOrClosed(after))
		}
	}
	changed := 0
	for p := int32(0); int(p) < s.Layout.N; p++ {
		if !left.SameAt(p, right, p) {
			changed++
		}
	}
	d := NewOrderedMap()
	d.Put("changedAssets", changed)
	d.Put("changedLinks", changedLinks)
	d.Put("zoneDemand", zones)
	d.Put("unit", state.Demand.Unit())
	status := "valid"
	if leftSolve != nil && rightSolve != nil {
		sv := NewOrderedMap()
		sv.Put("before", leftSolve.Status)
		sv.Put("after", rightSolve.Status)
		if leftSolve.Valid() && rightSolve.Valid() {
			worst := -1
			drop := 0.0
			for slot := 0; slot < s.Layout.N; slot++ {
				x := leftSolve.HeadBySlot[slot]
				y := rightSolve.HeadBySlot[slot]
				if math.IsNaN(x) || math.IsNaN(y) {
					continue
				}
				if worst < 0 || x-y > drop {
					worst = slot
					drop = x - y
				}
			}
			if worst >= 0 {
				sv.Put("largestHeadDropKPa", drop)
				sv.Put("largestHeadDropAsset", s.Topology.AssetIDs[worst])
			}
			sv.Put("minHeadBefore", minHeadOf(leftSolve))
			sv.Put("minHeadAfter", minHeadOf(rightSolve))
		} else {
			// A comparison that rests on a failed run must not look like an analysis result.
			status = "invalid"
			sv.Put("reason", "a model run is invalid")
		}
		d.Put("model", sv)
	} else {
		d.Put("model", "not_solved")
	}
	quality := "complete"
	if partial {
		quality = "partial"
	}
	r.put("status", status).put("quality", quality).put("detail", d)
	return r, nil
}

// minHeadOf returns the "minHead" entry of a model result, or nil (not a nil pointer) when
// there is none.
func minHeadOf(o *SolveOutcome) any {
	if m, ok := o.Detail.Get("minHead").(*OrderedMap); ok && m != nil {
		return m
	}
	return nil
}

// Drop drops a scenario: its pin on the base snapshot is released and the state it held is
// given back.
func (q *Queries) Drop(name string) (*QueryResult, error) {
	sc, err := q.scenario(name)
	if err != nil {
		return nil, err
	}
	q.db.dropScenario(sc)
	return newPlainResult("DROP_SCENARIO").put("scenario", name).put("status", "valid"), nil
}
