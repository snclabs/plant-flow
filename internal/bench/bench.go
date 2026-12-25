// Package bench is the comparison of the design document: the same kernels and the same input
// under different layouts (A0 random, A1 depth-first, A2 reverse Cuthill-McKee, A3 zone blocks
// and access weighted), then the incremental aggregate and the scenario tile on their own (A4).
//
// How it measures:
//
//   - The kernels are first run on a small network under every layout, so that the process has
//     grown its heap, touched its pages and brought the processor up to speed before anything
//     is measured (in the Java version this was also what made the just-in-time compiler see
//     every code path); nothing of that is reported.
//   - Every layout is a view of the same committed data. The result of every query is computed
//     under every layout and compared before anything is timed.
//   - The layouts are then timed in several rounds, with a different layout first in each
//     round, and all samples of a layout are pooled. The spread of the per-round medians is
//     reported next to the percentiles: a difference smaller than that spread is not a
//     difference.
//   - The timed region allocates nothing, and neither does the rest of a timed round: the
//     memory for the samples is set aside before the first round. A garbage collection is run
//     to its end before the first round; the collections that happen during the rounds all the
//     same are counted per layout.
//
// Times are wall-clock on the machine the benchmark runs on, read from the monotonic clock.
// Reading the clock twice is part of every sample, which matters for the operations that take
// well under a microsecond.
//
// Hardware cache-miss counters are read if the system allows it (Linux, perf_event_open): in a
// separate pass after the timed rounds, never inside them. Where it does not, the report says
// so with the reason and holds no such numbers.
package bench

import (
	"errors"
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/gen"
	"github.com/snclabs/plant-flow/internal/layout"
)

// Options says what one run of the benchmark measures. Start from DefaultOptions.
type Options struct {
	// Shape is the kind of network: "tree", "ring" or "mesh".
	Shape string
	// Nodes is the number of assets aimed at; at least 8.
	Nodes int
	// Zones is the number of zones asked for; at least 1. A small network may have fewer.
	Zones int
	// Zoning says whether the zones follow the piping or cut across it.
	Zoning gen.Zoning
	// Hotspot is the fraction of the zones that receives every zone query; in (0, 1].
	Hotspot float64
	// Queries is the number of zone queries and of subtree queries per round; at least 1.
	// The number of searches per round is the same, but at most 200.
	Queries int
	// Rounds is the number of timed rounds; at least 1.
	Rounds int
	// BlockNodes is the number of assets per state block; a power of two.
	BlockNodes int
	// Seed chooses the network, the demand, the hot zones and the queries.
	Seed int64
	// Layouts lists the layout policies that are compared; at least one.
	Layouts []layout.Policy
	// Scenarios lists the numbers of scenarios at which the scenario section measures, in
	// rising order.
	Scenarios []int
	// Solver says whether the reference model is run.
	Solver bool
	// SolverSeconds is the number of seconds the reference model may run before it gives up.
	SolverSeconds int
}

// DefaultOptions returns the options of a run when nothing else is asked for: a tree of
// 100,000 assets with 64 aligned zones, 5% of them hot, 2,000 queries in each of 3 rounds,
// every layout but the insertion order, and the reference model with a limit of 60 seconds.
// The caller owns the returned slices.
func DefaultOptions() Options {
	return Options{
		Shape:         "tree",
		Nodes:         100_000,
		Zones:         64,
		Zoning:        gen.Aligned,
		Hotspot:       0.05,
		Queries:       2000,
		Rounds:        3,
		BlockNodes:    512,
		Seed:          7,
		Layouts:       []layout.Policy{layout.Random, layout.DFS, layout.BFS, layout.RCM, layout.ZoneBlocks, layout.AccessWeighted},
		Scenarios:     []int{1, 16, 64, 256},
		Solver:        true,
		SolverSeconds: 60,
	}
}

// Report is what Run returns: a map that keeps the order of its keys, so that json.Marshal
// writes the report with its keys in a fixed order. The values are *engine.OrderedMap for a
// section, []any of *engine.OrderedMap for a list of rows, and string, bool, int, int64 and
// float64 (or nil) for single values.
//
// The keys, in order:
//
//   - "input": what was run and where: "shape", "zoning", "assets", "zones", "hotZones",
//     "queries", "traceQueries", "rounds", "blockNodes", "runtime" (the Go version and the
//     platform), "processors" and "links".
//   - "checksum": the sum of every timed result, as an int64 that wraps around. The same
//     options give the same checksum, here and in the Java version.
//   - "layouts": one row per layout, in the order of Options.Layouts, with "layout",
//     "buildMs", "layoutBytes", "edgeCut", "agg_zone_scan", "hotZoneBlockReads_estimated",
//     "hotZoneRuns", "trace_bfs", for a tree "subtree_sum_scan" and "subtreesContiguous",
//     "gcCountInTimedRounds" and, where cache misses were counted, "llcMissesPerOp" (the
//     misses per operation under "agg_zone_scan", "trace_bfs" and "subtree_sum_scan"). A timed
//     operation is a section with "p50_us", "p95_us", "p99_us", "mean_us", "ops_per_s",
//     "round_median_min_us" and "round_median_max_us".
//   - "resultsIdenticalAcrossLayouts": true; a run whose layouts disagree ends with an error.
//   - "a4": "incrementalAggregate" and "incrementalAggregateDurable" (each with "durable",
//     "commit_100_readings", "recompute_all_zones", "query_cached_sum" and
//     "equalToFullRecomputation"), "scenarios" (one row per number of scenarios, with
//     "scenarios", "patchedAssetsPerScenario", "patchedPercentOfEquipment", "sparse_ms",
//     "dense_ms", "denseTileBytes", "copiedStateBytes", "fullCopyBytes" and
//     "sparseEqualsDense") and, when the reference model was run, "solver" ("ms", "status",
//     "reason", "stoppedBy", "iterations", "minHead").
//   - "peakRssKb": the peak resident memory of the process in kB, or -1 where it cannot be
//     read.
//   - "llcMisses": "measured", followed by "llcMissesEvent" (the hardware event counted), or
//     "unavailable", followed by "llcMissesReason".
type Report = engine.OrderedMap

// warmUpRounds is the number of rounds of the warm-up, per zoning. It is a variable so that
// tests, which run the benchmark many times, can do with fewer.
var warmUpRounds = 30

// ErrOptions marks the refusal of options: errors.Is(err, ErrOptions) holds for every error
// with which Validate and Run refuse options, and for no other error of Run. (In the Java
// version a refusal was an IllegalArgumentException, for which the command line ends with
// status 2; any other failure of a run ends it with status 1.) The text of a refusal is its
// own, not the text of ErrOptions.
var ErrOptions = errors.New("invalid benchmark options")

// optionsError is the refusal of options, with the message it had in the Java version.
type optionsError struct {
	message string
}

func (e *optionsError) Error() string {
	return e.message
}

// Is makes errors.Is(err, ErrOptions) hold.
func (e *optionsError) Is(target error) bool {
	return target == ErrOptions
}

var errShape error = &optionsError{"shape must be tree, ring or mesh"}

// Validate returns the refusal of options no benchmark can be run with, or nil: fewer than 8
// nodes, less than one zone, query or round, or a hotspot outside (0, 1] ("bench needs nodes
// >= 8, zones >= 1, queries >= 1, rounds >= 1 and a hotspot in (0, 1]"); a shape other than
// tree, ring and mesh ("shape must be tree, ring or mesh"); no layout or an unknown one; a
// block size that is not a power of two ("blockNodes must be a power of two"). The error
// matches ErrOptions. Run refuses the same options with the same error before it runs
// anything.
func (o Options) Validate() error {
	if o.Nodes < 8 || o.Zones < 1 || o.Queries < 1 || o.Rounds < 1 || !(o.Hotspot > 0 && o.Hotspot <= 1) {
		return &optionsError{"bench needs nodes >= 8, zones >= 1, queries >= 1, rounds >= 1 and a hotspot in (0, 1]"}
	}
	switch o.Shape {
	case "tree", "ring", "mesh":
	default:
		return errShape
	}
	if len(o.Layouts) == 0 {
		return &optionsError{"bench needs at least one layout"}
	}
	for _, p := range o.Layouts {
		if int(p) >= len(layout.Policies()) {
			return &optionsError{"unknown layout policy '" + p.Label() + "'"}
		}
	}
	// The block size is a setting of the database; it is refused here in the words of the
	// database, before the warm-up would open one.
	cfg := engine.NewConfig()
	cfg.BlockNodes = o.BlockNodes
	if err := cfg.Validate(); err != nil {
		return &optionsError{err.Error()}
	}
	return nil
}

func network(shape string, nodes, zones int, seed int64, zoning gen.Zoning) (*gen.Network, error) {
	switch shape {
	case "tree":
		return gen.Tree(nodes, 4, zones, seed, zoning)
	case "ring":
		return gen.Ring(nodes, 7, zones, seed, zoning)
	case "mesh":
		w := max(2, int(roundHalfUp(math.Sqrt(float64(nodes)))))
		return gen.Mesh(w, max(2, nodes/w), zones, seed, zoning)
	}
	return nil, errShape
}

// peakRssKb returns the peak resident memory of the process in kB, or -1 where it cannot be
// read: it is the line VmHWM of /proc/self/status, which only Linux has.
func peakRssKb() int64 {
	if runtime.GOOS != "linux" {
		return -1
	}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return -1
	}
	for _, line := range strings.Split(string(status), "\n") {
		if strings.HasPrefix(line, "VmHWM:") {
			digits := strings.Map(func(r rune) rune {
				if r >= '0' && r <= '9' {
					return r
				}
				return -1
			}, line)
			if kb, err := strconv.ParseInt(digits, 10, 64); err == nil {
				return kb
			}
			return -1
		}
	}
	return -1
}

// load builds the network in db and gives every piece of equipment a demand reading.
func load(db *engine.DB, net *gen.Network, seed int64) error {
	// In batches, as a client would send them: one connection change of a whole network of
	// millions of links is more than one log record may hold. The ops list every asset before
	// any link, so every batch is valid on its own.
	const batch = 200_000
	for from := 0; from < len(net.Ops); from += batch {
		if _, err := db.ApplyTopology(net.Ops[from:min(len(net.Ops), from+batch)]); err != nil {
			return err
		}
	}
	events := gen.Demand(net, 1_000_000, seed, "e")
	for from := 0; from < len(events); from += 50_000 {
		if _, err := db.Ingest(events[from:min(len(events), from+50_000)]); err != nil {
			return err
		}
	}
	return nil
}

// warmUp runs every kernel under every layout on a small network, once for each zoning.
func warmUp(o Options) error {
	for _, zoning := range gen.Zonings() {
		if err := warmUpZoning(o, zoning); err != nil {
			return err
		}
	}
	return nil
}

func warmUpZoning(o Options, zoning gen.Zoning) error {
	const nodes, zones, queries = 20_000, 64, 400
	net, err := network("tree", nodes, zones, o.Seed, zoning)
	if err != nil {
		return err
	}
	cfg := engine.NewConfig()
	cfg.BlockNodes = o.BlockNodes
	cfg.VerifyEvery = 0
	db, err := engine.Open(cfg)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := load(db, net, o.Seed); err != nil {
		return err
	}
	w := newWorkload(net, o.Seed, queries, max(1, len(net.Zones)/10))
	all, err := views(db, w, o.Layouts, w.zones[:1], 1)
	if err != nil {
		return err
	}
	ms := new(runtime.MemStats)
	for round := 0; round < warmUpRounds; round++ {
		for _, v := range all {
			v.timedRound(0, ms)
		}
	}
	return nil
}

// Run runs the benchmark and returns the report; see Report for what it holds.
//
// Options that Validate refuses are refused with its error (it matches ErrOptions) before
// anything is run. Any other error means that the run could not be completed or that a check
// failed: results that differ between two layouts, incremental sums that differ from their
// recomputation, or scenario results that differ between the two ways of computing them.
func Run(o Options) (*Report, error) {
	if err := o.Validate(); err != nil {
		return nil, err
	}
	if err := warmUp(o); err != nil {
		return nil, err
	}
	report := engine.NewOrderedMap()
	net, w, hot, hotZones, err := prepare(o)
	if err != nil {
		return nil, err
	}
	input := engine.NewOrderedMap()
	input.Put("shape", o.Shape)
	input.Put("zoning", o.Zoning.Label())
	input.Put("assets", 0)
	input.Put("zones", len(net.Zones))
	input.Put("hotZones", hotZones)
	input.Put("queries", o.Queries)
	input.Put("traceQueries", len(w.traceFrom))
	input.Put("rounds", o.Rounds)
	input.Put("blockNodes", o.BlockNodes)
	input.Put("runtime", runtime.Version()+" "+runtime.GOOS+"/"+runtime.GOARCH)
	input.Put("processors", runtime.NumCPU())
	report.Put("input", input)

	cmp, err := compareLayouts(o, net, w, hot)
	if err != nil {
		return nil, err
	}
	input.Put("assets", cmp.assets)
	input.Put("links", cmp.links)
	report.Put("checksum", cmp.checksum)
	report.Put("layouts", cmp.rows)
	report.Put("resultsIdenticalAcrossLayouts", true)
	a4, err := runA4(o, net)
	if err != nil {
		return nil, err
	}
	report.Put("a4", a4)
	report.Put("peakRssKb", peakRssKb())
	if cmp.missErr != nil {
		report.Put("llcMisses", "unavailable")
		report.Put("llcMissesReason", cmp.missErr.Error())
	} else {
		report.Put("llcMisses", "measured")
		report.Put("llcMissesEvent", cmp.missEvent)
	}
	return report, nil
}

// prepare makes the network and the queries of a run: the network, the workload, the hot zones
// that receive a query (in the order of their first query) and the number of hot zones.
func prepare(o Options) (net *gen.Network, w *workload, hot []string, hotZones int, err error) {
	net, err = network(o.Shape, o.Nodes, o.Zones, o.Seed, o.Zoning)
	if err != nil {
		return nil, nil, nil, 0, err
	}
	hotZones = int(max(1, roundHalfUp(float64(len(net.Zones))*o.Hotspot)))
	w = newWorkload(net, o.Seed, o.Queries, hotZones)
	return net, w, distinct(w.zones), hotZones, nil
}

// comparison is what the comparison of the layouts gives.
type comparison struct {
	assets, links int
	// checksum is the sum of every timed result.
	checksum int64
	// rows holds one *engine.OrderedMap per layout.
	rows []any
	// missEvent names the hardware event that was counted; missErr says why none was.
	missEvent string
	missErr   error
}

// openViews commits the network and its demand to a database in memory and builds every
// layout of o for it. The caller closes the database.
func openViews(o Options, net *gen.Network, w *workload, hot []string) (*engine.DB, []*view, error) {
	cfg := engine.NewConfig()
	cfg.Policy = layout.Insertion
	cfg.BlockNodes = o.BlockNodes
	cfg.Seed = o.Seed
	cfg.VerifyEvery = 0
	db, err := engine.Open(cfg)
	if err != nil {
		return nil, nil, err
	}
	if err := load(db, net, o.Seed); err != nil {
		db.Close()
		return nil, nil, err
	}
	all, err := views(db, w, o.Layouts, hot, o.Rounds)
	if err != nil {
		db.Close()
		return nil, nil, err
	}
	return db, all, nil
}

// turn returns which of n layouts is timed k-th in a round: a different layout goes first in
// every round, and the others follow in their order.
func turn(k, round, n int) int {
	return (k + round) % n
}

// compareLayouts is the first part of a run: the same queries on the same data under every
// layout.
func compareLayouts(o Options, net *gen.Network, w *workload, hot []string) (*comparison, error) {
	db, all, err := openViews(o, net, w, hot)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	out := &comparison{assets: all[0].s.Layout.N, links: all[0].s.Layout.M}
	// Every result under every layout, before anything is timed.
	reference := all[0].results()
	for _, v := range all {
		if v.results() != reference {
			return nil, errors.New("results differ between layouts " + all[0].policy.Label() + " and " + v.policy.Label())
		}
	}
	// What loading and building left behind is collected now, so that no collection is still
	// at work when the first round starts.
	runtime.GC()
	ms := new(runtime.MemStats)
	for round := 0; round < o.Rounds; round++ {
		for k := range all {
			out.checksum += all[turn(k, round, len(all))].timedRound(round, ms)
		}
	}
	// Cache misses, where they can be counted: a pass of its own, after everything was timed.
	misses, event, missErr := cacheMisses(all)
	out.missEvent, out.missErr = event, missErr
	for i, v := range all {
		l := v.s.Layout
		m := engine.NewOrderedMap()
		m.Put("layout", v.policy.Label())
		m.Put("buildMs", round2(float64(l.BuildNanos)/1e6))
		m.Put("layoutBytes", l.Bytes())
		m.Put("edgeCut", layout.EdgeCut(l))
		m.Put("agg_zone_scan", row(newDist(v.zoneTimes)))
		blocks := 0
		runs := 0
		for _, z := range hot {
			members := l.ZoneMembers[v.s.Topology.Zone(z)]
			slots := make([]int32, len(members))
			for k, p := range members {
				slots[k] = l.Slot[p]
			}
			blocks += layout.BlocksTouched(l, slots)
			runs += layout.Runs(l, slots)
		}
		m.Put("hotZoneBlockReads_estimated", blocks)
		m.Put("hotZoneRuns", runs)
		m.Put("trace_bfs", row(newDist(v.traceTimes)))
		if v.subFrom != nil {
			m.Put("subtree_sum_scan", row(newDist(v.subTimes)))
			m.Put("subtreesContiguous", l.Tree.Contiguous)
		}
		m.Put("gcCountInTimedRounds", v.gc)
		if missErr == nil {
			m.Put("llcMissesPerOp", misses[i])
		}
		out.rows = append(out.rows, m)
	}
	return out, nil
}
