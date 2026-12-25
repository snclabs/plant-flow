package engine

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/layout"
)

// FootprintCompiler is the operation-footprint compiler: from the log of which operation read
// which assets together it scores candidate layouts, checks that a candidate gives identical
// results, measures it against the layout in use, and switches only when the expected saving
// exceeds the cost.
//
// Adoption needs all of: a score J(P) lower by at least MinGain; identical results for every
// sampled operation; a measured time lower by at least MinGain; R * (t_current - t_candidate)
// > build + switch time; memory within the limit; and a 99th percentile that is not worse than
// the current one beyond the tolerance.
//
// The log holds only operations that read the layout (a zone sum answered from the snapshot is
// not in it), and R is the number of such operations since the previous compilation unless the
// caller gives one. When the log was cleared since the previous compilation, R is everything
// logged since it was cleared.
type FootprintCompiler struct {
	db *DB
	// loggedAtLastCompile is the access log's count at the previous compilation, and
	// clearsAtLastCompile how often the log had been cleared by then; guarded by the
	// layout-change lock.
	loggedAtLastCompile int64
	clearsAtLastCompile int64
}

// Op is one logged operation class with how often it ran. Kind is "agg_zone", "subtree_sum",
// "trace_asset" or "trace_zone"; Key is the stable id of the zone or asset.
type Op struct {
	// Kind is the kind of operation.
	Kind string
	// Key is the id of the zone or asset the operation was run against.
	Key string
	// Weight is how often it ran.
	Weight int64
}

// Timing is the time of the sampled workload on one snapshot.
type Timing struct {
	// MeanNanosPerOp is the weighted mean time of one operation, in nanoseconds.
	MeanNanosPerOp float64
	// P99Nanos is the 99th percentile of the time of one operation, in nanoseconds.
	P99Nanos float64
}

// Measurer measures a workload on a snapshot. Replaceable so that decisions can be tested
// exactly.
type Measurer interface {
	// Measure returns the time of the workload on the snapshot; repetitions is how often each
	// operation should be timed.
	Measure(snapshot *Snapshot, workload []Op, repetitions int) Timing
}

// MeasurerFunc makes a function a Measurer.
type MeasurerFunc func(snapshot *Snapshot, workload []Op, repetitions int) Timing

// Measure calls f.
func (f MeasurerFunc) Measure(snapshot *Snapshot, workload []Op, repetitions int) Timing {
	return f(snapshot, workload, repetitions)
}

// Options are the settings of one compilation. Start from NewOptions, which sets the defaults;
// the zero value has no candidates and no margins.
type Options struct {
	// Candidates are the policies whose layouts are built and scored.
	Candidates []layout.Policy
	// Lambda is the weight of the build and switch time, in score units per second.
	Lambda float64
	// Mu is the weight of the extra memory, in score units per megabyte.
	Mu float64
	// ExpectedRepetitions is the expected repetitions R of the workload until the next
	// compilation; nil takes the number of operations logged since the previous one.
	ExpectedRepetitions *int64
	// MemoryLimitBytes is the limit of the memory a switch needs on top of what is held now:
	// the new layout and state.
	MemoryLimitBytes int64
	// P99Tolerance is the fraction by which the candidate's 99th percentile may be worse.
	P99Tolerance float64
	// MinGain: a candidate must be better by this fraction, in score and in measured time.
	// Without a margin two layouts of nearly equal merit would be switched back and forth.
	MinGain float64
	// SampleOps is the largest number of logged operation classes that are scored and measured.
	SampleOps int
	// Repetitions is how often the built-in measurer times each operation.
	Repetitions int
	// Apply says whether a candidate that qualifies is switched to; without it the decision is
	// only reported ("would_adopt").
	Apply bool
	// Measurer measures the workload; nil takes the built-in one, which reads the clock.
	Measurer Measurer
}

// NewOptions returns the default settings of a compilation.
func NewOptions() *Options {
	return &Options{
		Candidates:       []layout.Policy{layout.DFS, layout.BFS, layout.RCM, layout.ZoneBlocks, layout.AccessWeighted},
		Lambda:           1.0,
		MemoryLimitBytes: math.MaxInt64,
		P99Tolerance:     0.10,
		MinGain:          0.05,
		SampleOps:        64,
		Repetitions:      7,
		Apply:            true,
	}
}

// runOp runs one operation directly on a snapshot, without caches, and returns a comparable
// result: a kernel.SumAgg, the sorted slots a trace reached ([]int32), or nil when the
// operation cannot be run on this snapshot.
func runOp(s *Snapshot, op Op) any {
	l := s.Layout
	switch op.Kind {
	case "agg_zone":
		z := s.Topology.Zone(op.Key)
		if z < 0 {
			return nil
		}
		return kernel.SumDemand(s.State, l.ZoneMembers[z])
	case "subtree_sum":
		slot := s.Topology.Slot(op.Key)
		if slot < 0 || l.Tree == nil {
			return nil
		}
		p := l.Phys[slot]
		from := l.Tree.Tin[p]
		to := from + l.Tree.Size[p]
		if l.Tree.Contiguous {
			return kernel.SumDemandRange(s.State, from, to)
		}
		return kernel.SumDemandGather(s.State, l.Tree.Pre, from, to)
	case "trace_asset", "trace_zone":
		var starts []int32
		if op.Kind == "trace_zone" {
			z := s.Topology.Zone(op.Key)
			if z < 0 {
				return nil
			}
			starts = l.ZoneMembers[z]
		} else {
			slot := s.Topology.Slot(op.Key)
			if slot < 0 {
				return nil
			}
			starts = []int32{l.Phys[slot]}
		}
		visited := kernel.Reach(l, s.Open, starts, kernel.Any)
		slots := make([]int32, len(visited))
		for i, p := range visited {
			slots[i] = l.Slot[p]
		}
		slices.Sort(slots)
		return slots
	}
	return nil
}

// sameResult reports whether two results of runOp are equal.
func sameResult(a, b any) bool {
	x, xs := a.([]int32)
	y, ys := b.([]int32)
	if xs || ys {
		return xs && ys && slices.Equal(x, y)
	}
	return a == b
}

// footprint returns the slots an operation reads together, in the base snapshot, or nil when
// the operation cannot be run on it.
func footprint(s *Snapshot, op Op) []int32 {
	l := s.Layout
	switch op.Kind {
	case "agg_zone":
		z := s.Topology.Zone(op.Key)
		if z < 0 {
			return nil
		}
		return slotsOf(l, l.ZoneMembers[z])
	case "subtree_sum":
		slot := s.Topology.Slot(op.Key)
		if slot < 0 || l.Tree == nil {
			return nil
		}
		p := l.Phys[slot]
		return slotsOf(l, l.Tree.Pre[l.Tree.Tin[p]:l.Tree.Tin[p]+l.Tree.Size[p]])
	}
	slots, _ := runOp(s, op).([]int32)
	return slots
}

// wallClock is the built-in measurer: it runs every operation and reads the clock.
var wallClock Measurer = MeasurerFunc(func(snapshot *Snapshot, workload []Op, repetitions int) Timing {
	weighted := 0.0
	totalWeight := 0.0
	var samples []int64
	reps := max(1, repetitions)
	times := make([]int64, reps)
	for _, op := range workload {
		runOp(snapshot, op)
		runOp(snapshot, op)
		for r := 0; r < reps; r++ {
			t0 := time.Now()
			runOp(snapshot, op)
			times[r] = time.Since(t0).Nanoseconds()
			samples = append(samples, times[r])
		}
		slices.Sort(times)
		weighted += float64(float64(times[reps/2]) * float64(op.Weight))
		totalWeight += float64(op.Weight)
	}
	slices.Sort(samples)
	p99 := 0.0
	if n := len(samples); n > 0 {
		p99 = float64(samples[min(n-1, int(math.Ceil(float64(n)*0.99))-1)])
	}
	mean := 0.0
	if totalWeight != 0 {
		mean = weighted / totalWeight
	}
	return Timing{MeanNanosPerOp: mean, P99Nanos: p99}
})

// workload returns the logged operation classes that can be run on s, heaviest first, at most
// limit of them.
func workload(db *DB, s *Snapshot, limit int) []Op {
	var ops []Op
	add := func(kind string, counts map[string]int64) {
		for key, weight := range counts {
			if op := (Op{Kind: kind, Key: key, Weight: weight}); footprint(s, op) != nil {
				ops = append(ops, op)
			}
		}
	}
	add("agg_zone", db.accessLog.zoneAggCounts())
	add("subtree_sum", db.accessLog.subtreeCounts())
	add("trace_asset", db.accessLog.traceAssetCounts())
	add("trace_zone", db.accessLog.traceZoneCounts())
	slices.SortFunc(ops, func(a, b Op) int {
		if c := cmp.Compare(b.Weight, a.Weight); c != 0 {
			return c
		}
		if c := strings.Compare(a.Kind, b.Kind); c != 0 {
			return c
		}
		return strings.Compare(a.Key, b.Key)
	})
	if len(ops) > limit {
		ops = ops[:max(0, limit)]
	}
	return ops
}

func decide(report *OrderedMap, decision string, reasons ...string) *OrderedMap {
	if reasons == nil {
		reasons = []string{}
	}
	report.Put("decision", decision)
	report.Put("reasons", reasons)
	return report
}

func isFinite(f float64) bool {
	return !math.IsNaN(f) && !math.IsInf(f, 0)
}

// Compile evaluates the candidates and, if one qualifies and Apply is set, switches to it. A
// nil o stands for NewOptions().
//
// The report has "snapshot", "topology", "currentLayout", "currentPolicy",
// "sampledOperations" (int), then as far as the compilation got: "currentScore" (float64),
// "candidates" (a []any of *OrderedMap with "policy", "splitPairs", "buildPenalty",
// "memoryPenalty", "score", "buildNanos" and "bytes"), "bestPolicy", "bestScore",
// "failedOperation", "measurement" (an *OrderedMap with "currentMeanNanos",
// "candidateMeanNanos", "currentP99Nanos", "candidateP99Nanos", "expectedRepetitions" (int64),
// "expectedSavingNanos", "buildAndSwitchNanos" and "extraBytes" (int64)), "newLayout"; and
// always "decision" ("adopted", "would_adopt" or "rejected") and "reasons" ([]string: why a
// candidate was rejected).
//
// A negative ExpectedRepetitions, a MinGain outside [0, 1) and a negative P99Tolerance are
// refused with status 400 and the code BAD_OPTION before anything else is done. Any other
// error means that a candidate layout could not be built or did not hold the committed state;
// nothing was switched then.
func (c *FootprintCompiler) Compile(o *Options) (*OrderedMap, error) {
	if o == nil {
		o = NewOptions()
	}
	db := c.db
	report := NewOrderedMap()
	if o.ExpectedRepetitions != nil && *o.ExpectedRepetitions < 0 {
		return nil, BadRequest("BAD_OPTION", "expectedRepetitions must not be negative")
	}
	if !(o.MinGain >= 0 && o.MinGain < 1) || !(o.P99Tolerance >= 0) {
		return nil, BadRequest("BAD_OPTION", "minGain must be in [0, 1) and p99Tolerance not negative")
	}
	base := db.BeginLayoutChange()
	defer db.EndLayoutChange()
	ops := workload(db, base, o.SampleOps)
	report.Put("snapshot", base.Token.Snapshot())
	report.Put("topology", base.Token.Topology())
	report.Put("currentLayout", base.Token.Layout())
	report.Put("currentPolicy", base.Layout.Policy.Label())
	report.Put("sampledOperations", len(ops))
	if len(ops) == 0 {
		return decide(report, "rejected", "no_access_log"), nil
	}
	groups := make([]layout.Group, 0, len(ops))
	for _, op := range ops {
		// A scan reads all members together; a search reads an asset with its neighbours.
		groups = append(groups, layout.Group{
			Label:    op.Kind + ":" + op.Key,
			Weight:   float64(op.Weight),
			Slots:    footprint(base, op),
			Adjacent: strings.HasPrefix(op.Kind, "trace_"),
		})
	}
	currentCost := layout.Evaluate(base.Layout, groups, 0, 0, 0, 0)
	report.Put("currentScore", currentCost.Total)
	rows := []any{}
	var best *Candidate
	var bestCost layout.Cost
	for _, policy := range o.Candidates {
		built, err := db.BuildCandidate(base, policy)
		if err != nil {
			return nil, err
		}
		buildNanos := built.Layout.BuildNanos + built.RemapNanos
		seconds := float64(buildNanos) / 1e9
		// What a switch holds in addition while old readers finish: the layout and the state.
		extraBytes := built.Layout.Bytes() + built.Snapshot.State.Bytes()
		cost := layout.Evaluate(built.Layout, groups, o.Lambda, seconds, o.Mu, float64(extraBytes)/1e6)
		row := NewOrderedMap()
		row.Put("policy", policy.Label())
		row.Put("splitPairs", cost.SplitPairs)
		row.Put("buildPenalty", cost.BuildPenalty)
		row.Put("memoryPenalty", cost.MemoryPenalty)
		row.Put("score", cost.Total)
		row.Put("buildNanos", buildNanos)
		row.Put("bytes", extraBytes)
		rows = append(rows, row)
		if best == nil || cost.Total < bestCost.Total {
			best = built
			bestCost = cost
		}
	}
	report.Put("candidates", rows)
	if best == nil {
		return decide(report, "rejected", "no_candidates"), nil
	}
	report.Put("bestPolicy", best.Layout.Policy.Label())
	report.Put("bestScore", bestCost.Total)
	if !(bestCost.Total < currentCost.Total*(1-o.MinGain)) {
		return decide(report, "rejected", "no_gain_in_score"), nil
	}
	// Results must not depend on the layout: every sampled operation is run on both.
	for _, op := range ops {
		if !sameResult(runOp(base, op), runOp(best.Snapshot, op)) {
			report.Put("failedOperation", op.Kind+":"+op.Key)
			return decide(report, "rejected", "correctness_check_failed"), nil
		}
	}
	measurer := o.Measurer
	if measurer == nil {
		measurer = wallClock
	}
	// Measured in both orders: whichever runs second finds the code warmer and the caches
	// fuller. Each side keeps its better mean and its better tail.
	cur := measurer.Measure(base, ops, o.Repetitions)
	cand := measurer.Measure(best.Snapshot, ops, o.Repetitions)
	cur2 := measurer.Measure(base, ops, o.Repetitions)
	cur = Timing{MeanNanosPerOp: math.Min(cur.MeanNanosPerOp, cur2.MeanNanosPerOp), P99Nanos: math.Min(cur.P99Nanos, cur2.P99Nanos)}
	logged, clears := db.accessLog.totalAndClears()
	mark := c.loggedAtLastCompile
	if clears != c.clearsAtLastCompile || logged < mark {
		// The log was cleared since the mark was taken: the mark counts operations that are no
		// longer in it. Everything logged now was logged since.
		mark = 0
	}
	repetitions := logged - mark
	if o.ExpectedRepetitions != nil {
		repetitions = *o.ExpectedRepetitions
	}
	c.loggedAtLastCompile = logged
	c.clearsAtLastCompile = clears
	saving := float64(repetitions) * (cur.MeanNanosPerOp - cand.MeanNanosPerOp)
	cost := float64(best.Layout.BuildNanos + best.RemapNanos)
	m := NewOrderedMap()
	m.Put("currentMeanNanos", cur.MeanNanosPerOp)
	m.Put("candidateMeanNanos", cand.MeanNanosPerOp)
	m.Put("currentP99Nanos", cur.P99Nanos)
	m.Put("candidateP99Nanos", cand.P99Nanos)
	m.Put("expectedRepetitions", repetitions)
	m.Put("expectedSavingNanos", saving)
	m.Put("buildAndSwitchNanos", cost)
	report.Put("measurement", m)
	var reasons []string
	if !(isFinite(cur.MeanNanosPerOp) && isFinite(cand.MeanNanosPerOp) && isFinite(cur.P99Nanos) && isFinite(cand.P99Nanos)) {
		reasons = append(reasons, "measurement_failed")
	}
	if !(cand.MeanNanosPerOp < cur.MeanNanosPerOp*(1-o.MinGain)) {
		reasons = append(reasons, "candidate_not_faster")
	}
	if !(saving > cost) {
		reasons = append(reasons, "saving_does_not_cover_build_and_switch")
	}
	extra := best.Layout.Bytes() + best.Snapshot.State.Bytes()
	m.Put("extraBytes", extra)
	if extra > o.MemoryLimitBytes {
		reasons = append(reasons, "memory_limit_exceeded")
	}
	if !(cand.P99Nanos <= cur.P99Nanos*(1+o.P99Tolerance)) {
		reasons = append(reasons, "p99_worse")
	}
	if len(reasons) > 0 {
		return decide(report, "rejected", reasons...), nil
	}
	if !o.Apply {
		return decide(report, "would_adopt"), nil
	}
	published, err := db.PublishCandidate(best)
	if err != nil {
		return nil, err
	}
	if !published {
		return decide(report, "rejected", "topology_changed_during_build"), nil
	}
	report.Put("newLayout", "E"+strconv.FormatInt(best.Layout.Epoch, 10))
	return decide(report, "adopted"), nil
}
