package bench_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/snclabs/plant-flow/internal/bench"
	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/gen"
	"github.com/snclabs/plant-flow/internal/layout"
)

// The tests run the benchmark many times, and under the race detector the warm-up is most of
// a small run. So they leave out its rounds (the small network is still built, loaded and laid
// out under every layout), but for one test that runs a round of it, which does what each of
// the thirty of a real run does. The run at size (smoke_test.go) uses the full warm-up.
func TestMain(m *testing.M) {
	bench.SetWarmUpRounds(0)
	os.Exit(m.Run())
}

// run runs the benchmark and fails the test on an error.
func run(t *testing.T, o bench.Options) *bench.Report {
	t.Helper()
	rep, err := bench.Run(o)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return rep
}

// sub returns the section of a report under a key and fails the test when there is none.
func sub(t *testing.T, m *engine.OrderedMap, key string) *engine.OrderedMap {
	t.Helper()
	s, ok := m.Get(key).(*engine.OrderedMap)
	if !ok || s == nil {
		t.Fatalf("%q is %T, not a section", key, m.Get(key))
	}
	return s
}

// list returns the rows under a key and fails the test when it is not a list of sections.
func list(t *testing.T, m *engine.OrderedMap, key string) []*engine.OrderedMap {
	t.Helper()
	raw, ok := m.Get(key).([]any)
	if !ok {
		t.Fatalf("%q is %T, not a list", key, m.Get(key))
	}
	out := make([]*engine.OrderedMap, len(raw))
	for i, e := range raw {
		row, ok := e.(*engine.OrderedMap)
		if !ok || row == nil {
			t.Fatalf("%q[%d] is %T, not a section", key, i, e)
		}
		out[i] = row
	}
	return out
}

// number returns a number of a report as a float64 and fails the test for anything else.
func number(t *testing.T, m *engine.OrderedMap, key string) float64 {
	t.Helper()
	switch n := m.Get(key).(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	}
	t.Fatalf("%q is %T (%v), not a number", key, m.Get(key), m.Get(key))
	return 0
}

// useTempDir makes the temporary directory of the system an empty directory of the test and
// returns it.
func useTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, dir)
	}
	return dir
}

func TestASmallBenchmarkRunReportsWhatItMeasuredAndHow(t *testing.T) {
	tmp := useTempDir(t)
	defer bench.SetWarmUpRounds(bench.SetWarmUpRounds(1))
	o := bench.DefaultOptions()
	o.Shape = "tree"
	o.Nodes = 3000
	o.Zones = 16
	o.Zoning = gen.CrossCutting
	o.Queries = 60
	o.Rounds = 2
	o.Scenarios = []int{1, 4}
	rep := run(t, o)
	input := sub(t, rep, "input")
	if got := input.Get("zoning"); got != "cross" {
		t.Errorf("zoning = %v, want cross", got)
	}
	if got := input.Get("rounds"); got != 2 {
		t.Errorf("rounds = %v, want 2", got)
	}
	if got := rep.Get("resultsIdenticalAcrossLayouts"); got != true {
		t.Errorf("resultsIdenticalAcrossLayouts = %v, want true", got)
	}
	layouts := list(t, rep, "layouts")
	if len(layouts) != len(o.Layouts) {
		t.Fatalf("%d layout rows, want %d", len(layouts), len(o.Layouts))
	}
	for i, m := range layouts {
		if got := m.Get("layout"); got != o.Layouts[i].Label() {
			t.Errorf("row %d is layout %v, want %s", i, got, o.Layouts[i].Label())
		}
		zone := sub(t, m, "agg_zone_scan")
		if low, high := number(t, zone, "round_median_min_us"), number(t, zone, "round_median_max_us"); low > high {
			t.Errorf("%v: lowest round median %v above the highest %v", m.Get("layout"), low, high)
		}
		sub(t, m, "trace_bfs")
		sub(t, m, "subtree_sum_scan")
		// Nothing is allocated in a timed round, so no collection is expected there; the
		// count must at least be reported, as a whole number.
		if _, ok := m.Get("gcCountInTimedRounds").(int64); !ok {
			t.Errorf("%v: gcCountInTimedRounds is %T", m.Get("layout"), m.Get("gcCountInTimedRounds"))
		}
	}
	a4 := sub(t, rep, "a4")
	if got := sub(t, a4, "incrementalAggregate").Get("durable"); got != false {
		t.Errorf("incrementalAggregate.durable = %v, want false", got)
	}
	if got := sub(t, a4, "incrementalAggregateDurable").Get("durable"); got != true {
		t.Errorf("incrementalAggregateDurable.durable = %v, want true", got)
	}
	scen := list(t, a4, "scenarios")[0]
	if got := number(t, scen, "patchedPercentOfEquipment"); !(got > 0) {
		t.Errorf("patchedPercentOfEquipment = %v, want more than 0", got)
	}
	if got := number(t, scen, "patchedAssetsPerScenario"); !(got >= 1) {
		t.Errorf("patchedAssetsPerScenario = %v, want at least 1", got)
	}
	solver := sub(t, a4, "solver")
	if got := solver.Get("status"); got != "valid" {
		t.Errorf("solver status = %v, want valid", got)
	}
	md := bench.Markdown(rep)
	for _, want := range []string{"cross zones", "log forced to the device"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown lacks %q:\n%s", want, md)
		}
	}
	if got := solver.Get("reason"); got != nil {
		t.Errorf("solver reason = %v, want none", got)
	}
	// The solver section names all it was asked to report, also what a valid run leaves empty.
	if got, want := solver.Keys(), []string{"ms", "status", "reason", "stoppedBy", "iterations", "minHead"}; !slices.Equal(got, want) {
		t.Errorf("solver keys = %v, want %v", got, want)
	}
	if got := number(t, solver, "iterations"); !(got > 0) {
		t.Errorf("solver iterations = %v, want more than 0", got)
	}
	if _, ok := sub(t, solver, "minHead").Get("kPa").(float64); !ok {
		t.Errorf("solver minHead = %v, want an asset and its head", solver.Get("minHead"))
	}

	// What the report says about its surroundings.
	if got, _ := input.Get("runtime").(string); !strings.HasPrefix(got, "go") || !strings.Contains(got, "/") {
		t.Errorf("runtime = %q, want the Go version and the platform", got)
	}
	if got := number(t, input, "processors"); got < 1 {
		t.Errorf("processors = %v", got)
	}
	if input.Has("jvm") {
		t.Error("the report still has the key jvm")
	}
	peak, ok := rep.Get("peakRssKb").(int64)
	if !ok || (peak != -1 && peak <= 0) {
		t.Errorf("peakRssKb = %v, want a size or -1", rep.Get("peakRssKb"))
	}
	if _, err := os.Stat("/proc/self/status"); err == nil && peak <= 0 {
		t.Errorf("peakRssKb = %d although /proc/self/status exists", peak)
	}
	// Cache misses are either counted or said to be unavailable, with the reason.
	switch rep.Get("llcMisses") {
	case "unavailable":
		if reason, _ := rep.Get("llcMissesReason").(string); reason == "" {
			t.Error("llcMisses is unavailable without a reason")
		}
		for _, m := range layouts {
			if m.Has("llcMissesPerOp") {
				t.Errorf("%v has llcMissesPerOp although the counter is unavailable", m.Get("layout"))
			}
		}
		if !strings.Contains(md, "Last-level-cache misses: unavailable (") {
			t.Errorf("markdown does not say that cache misses are unavailable:\n%s", md)
		}
	case "measured":
		for _, m := range layouts {
			misses := sub(t, m, "llcMissesPerOp")
			for _, key := range []string{"agg_zone_scan", "trace_bfs", "subtree_sum_scan"} {
				if got := number(t, misses, key); got < 0 {
					t.Errorf("%v: %s misses per operation = %v", m.Get("layout"), key, got)
				}
			}
		}
	default:
		t.Errorf("llcMisses = %v, want measured or unavailable", rep.Get("llcMisses"))
	}
	// The data directory of the durable part is gone.
	left, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("the benchmark left %d entries in the temporary directory, first %s", len(left), left[0].Name())
	}
}

// The benchmark half of the Java test of the same name: the benchmark used to index a zone
// that did not exist.
func TestAGeneratedNetworkListsOnlyZonesThatHaveMembers(t *testing.T) {
	for _, shape := range []string{"tree", "ring", "mesh"} {
		o := bench.DefaultOptions()
		o.Shape = shape
		o.Nodes = 30
		if shape == "ring" {
			o.Nodes = 200
		}
		o.Zones = 64
		o.Hotspot = 1
		o.Queries = 30
		o.Rounds = 1
		o.Scenarios = []int{1, 2}
		rep, err := bench.Run(o)
		if err != nil {
			t.Fatalf("%s: %v", shape, err)
		}
		if rows := list(t, rep, "layouts"); len(rows) != len(o.Layouts) {
			t.Errorf("%s: %d layout rows, want %d", shape, len(rows), len(o.Layouts))
		}
	}
	bad := bench.DefaultOptions()
	bad.Hotspot = 0
	if _, err := bench.Run(bad); err == nil {
		t.Error("a hotspot of 0 was accepted")
	}
}

func TestInvalidOptionsAreRefused(t *testing.T) {
	const bounds = "bench needs nodes >= 8, zones >= 1, queries >= 1, rounds >= 1 and a hotspot in (0, 1]"
	nan := math.NaN()
	cases := []struct {
		name   string
		change func(o *bench.Options)
		want   string
	}{
		{"nodes", func(o *bench.Options) { o.Nodes = 7 }, bounds},
		{"zones", func(o *bench.Options) { o.Zones = 0 }, bounds},
		{"queries", func(o *bench.Options) { o.Queries = 0 }, bounds},
		{"rounds", func(o *bench.Options) { o.Rounds = 0 }, bounds},
		{"hotspot zero", func(o *bench.Options) { o.Hotspot = 0 }, bounds},
		{"hotspot negative", func(o *bench.Options) { o.Hotspot = -0.5 }, bounds},
		{"hotspot above one", func(o *bench.Options) { o.Hotspot = 1.01 }, bounds},
		{"hotspot not a number", func(o *bench.Options) { o.Hotspot = nan }, bounds},
		{"shape", func(o *bench.Options) { o.Shape = "star" }, "shape must be tree, ring or mesh"},
		{"shape empty", func(o *bench.Options) { o.Shape = "" }, "shape must be tree, ring or mesh"},
		{"no layout", func(o *bench.Options) { o.Layouts = nil }, "bench needs at least one layout"},
		{"unknown layout", func(o *bench.Options) { o.Layouts = []layout.Policy{layout.DFS, layout.Policy(99)} }, "unknown layout policy 'policy(99)'"},
		{"block size", func(o *bench.Options) { o.BlockNodes = 100 }, "blockNodes must be a power of two"},
	}
	for _, c := range cases {
		o := bench.DefaultOptions()
		o.Nodes = 100
		o.Queries = 10
		c.change(&o)
		rep, err := bench.Run(o)
		if err == nil || rep != nil {
			t.Errorf("%s: accepted", c.name)
			continue
		}
		if err.Error() != c.want {
			t.Errorf("%s: error %q, want %q", c.name, err, c.want)
		}
		var refusal *engine.Error
		if errors.As(err, &refusal) {
			t.Errorf("%s: refused as a database error %v, want a plain error", c.name, err)
		}
		// The command line tells a refusal from a run that failed by this mark, or by asking
		// Validate first, which says the same.
		if !errors.Is(err, bench.ErrOptions) {
			t.Errorf("%s: the refusal %q does not match ErrOptions", c.name, err)
		}
		if again := o.Validate(); again == nil || again.Error() != c.want || !errors.Is(again, bench.ErrOptions) {
			t.Errorf("%s: Validate gives %v, want %q", c.name, again, c.want)
		}
	}
	if err := bench.DefaultOptions().Validate(); err != nil {
		t.Errorf("the default options are refused: %v", err)
	}
	if bench.ErrOptions.Error() == "" || errors.Is(errors.New("shape must be tree, ring or mesh"), bench.ErrOptions) {
		t.Error("ErrOptions matches an error that is no refusal")
	}
	// The bounds themselves are accepted.
	o := bench.DefaultOptions()
	o.Nodes = 8
	o.Zones = 1
	o.Queries = 1
	o.Rounds = 1
	o.Hotspot = 1
	o.Scenarios = []int{1}
	run(t, o)
}

func TestDefaultOptions(t *testing.T) {
	o := bench.DefaultOptions()
	if o.Shape != "tree" || o.Nodes != 100_000 || o.Zones != 64 || o.Zoning != gen.Aligned || o.Hotspot != 0.05 ||
		o.Queries != 2000 || o.Rounds != 3 || o.BlockNodes != 512 || o.Seed != 7 || !o.Solver || o.SolverSeconds != 60 {
		t.Errorf("defaults = %+v", o)
	}
	if want := []layout.Policy{layout.Random, layout.DFS, layout.BFS, layout.RCM, layout.ZoneBlocks, layout.AccessWeighted}; !slices.Equal(o.Layouts, want) {
		t.Errorf("default layouts = %v, want %v", o.Layouts, want)
	}
	if want := []int{1, 16, 64, 256}; !slices.Equal(o.Scenarios, want) {
		t.Errorf("default scenarios = %v, want %v", o.Scenarios, want)
	}
	// Every call gives slices of its own.
	o.Layouts[0] = layout.Insertion
	o.Scenarios[0] = 99
	if again := bench.DefaultOptions(); again.Layouts[0] != layout.Random || again.Scenarios[0] != 1 {
		t.Error("changing the slices of one set of defaults changed the next")
	}
}

// The benchmark assertions of the Java test benchmarkAndGeneratorsInProcess (CliTest).
func TestBenchmarkAndGeneratorsInProcess(t *testing.T) {
	for _, shape := range []string{"tree", "ring", "mesh"} {
		o := bench.DefaultOptions()
		o.Shape = shape
		o.Nodes = 2000
		o.Zones = 9
		o.Queries = 60
		o.BlockNodes = 64
		o.Scenarios = []int{1, 9}
		rep := run(t, o)
		if got := rep.Get("resultsIdenticalAcrossLayouts"); got != true {
			t.Errorf("%s: resultsIdenticalAcrossLayouts = %v", shape, got)
		}
		a4 := sub(t, rep, "a4")
		if got := sub(t, a4, "incrementalAggregate").Get("equalToFullRecomputation"); got != true {
			t.Errorf("%s: equalToFullRecomputation = %v", shape, got)
		}
		if got := sub(t, a4, "solver").Get("status"); got != "valid" {
			t.Errorf("%s: solver status = %v, want valid", shape, got)
		}
		md := bench.Markdown(rep)
		if !strings.Contains(md, "### "+shape) {
			t.Errorf("%s: markdown lacks the heading:\n%s", shape, md)
		}
		if got, want := !strings.Contains(md, "not a tree"), shape == "tree"; got != want {
			t.Errorf("%s: markdown says \"not a tree\": %v", shape, !got)
		}
		// Without the reference model there is no solver section, in the report or in the text.
		if shape == "ring" {
			o.Solver = false
			rep := run(t, o)
			if sub(t, rep, "a4").Has("solver") {
				t.Error("a run without the reference model reports one")
			}
			if strings.Contains(bench.Markdown(rep), "Reference model run") {
				t.Error("the markdown of a run without the reference model names one")
			}
		}
	}
}

// keyPaths returns the path of every key of a JSON text, in the order they are written, such
// as ".input.shape" and ".layouts[0].layout".
func keyPaths(t *testing.T, raw []byte) []string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	var out []string
	next := func() json.Token {
		tok, err := dec.Token()
		if err != nil {
			t.Fatalf("reading JSON: %v", err)
		}
		return tok
	}
	var walk func(path string)
	walk = func(path string) {
		switch next() {
		case json.Delim('{'):
			for dec.More() {
				p := path + "." + next().(string)
				out = append(out, p)
				walk(p)
			}
			next()
		case json.Delim('['):
			for i := 0; dec.More(); i++ {
				walk(path + "[" + strconv.Itoa(i) + "]")
			}
			next()
		}
	}
	walk("")
	return out
}

// marshal writes a report as JSON.
func marshal(t *testing.T, rep *bench.Report) []byte {
	t.Helper()
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatalf("writing the report: %v", err)
	}
	return raw
}

// plain reads a JSON text into maps, lists and json.Number.
func plain(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("reading JSON: %v", err)
	}
	return out
}

// timings are the keys whose values are times, rates or sizes of the process: they differ from
// run to run. Everything else in a report follows from the options.
var timings = map[string]bool{
	"buildMs": true, "p50_us": true, "p95_us": true, "p99_us": true, "mean_us": true, "ops_per_s": true,
	"round_median_min_us": true, "round_median_max_us": true, "gcCountInTimedRounds": true,
	"sparse_ms": true, "dense_ms": true, "ms": true, "peakRssKb": true,
	"jvm": true, "runtime": true, "processors": true,
	"llcMisses": true, "llcMissesReason": true, "llcMissesEvent": true, "llcMissesPerOp": true,
}

// settled returns the values of a report that follow from the options alone, by path.
func settled(v any, path string, out map[string]string) {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if !timings[k] {
				settled(e, path+"."+k, out)
			}
		}
	case []any:
		for i, e := range x {
			settled(e, path+"["+strconv.Itoa(i)+"]", out)
		}
	case json.Number:
		// Java wrote a whole number that it held as a double with ".0".
		out[path] = strings.TrimSuffix(x.String(), ".0")
	default:
		raw, _ := json.Marshal(x)
		out[path] = string(raw)
	}
}

// sameSettled compares the settled values of two reports.
func sameSettled(t *testing.T, got, want map[string]any, gotName, wantName string) {
	t.Helper()
	g := map[string]string{}
	w := map[string]string{}
	settled(got, "", g)
	settled(want, "", w)
	for path, value := range w {
		if have, ok := g[path]; !ok {
			t.Errorf("%s lacks %s (%s in %s)", gotName, path, value, wantName)
		} else if have != value {
			t.Errorf("%s: %s has %s, %s has %s", path, gotName, have, wantName, value)
		}
	}
	for path := range g {
		if _, ok := w[path]; !ok {
			t.Errorf("%s has %s, %s does not", gotName, path, wantName)
		}
	}
	if len(w) < 40 {
		t.Errorf("only %d settled values were compared", len(w))
	}
}

func TestTwoRunsWithTheSameOptionsGiveTheSameChecksumAndStructure(t *testing.T) {
	for _, shape := range []string{"tree", "mesh"} {
		o := bench.DefaultOptions()
		o.Shape = shape
		o.Nodes = 4000
		o.Zones = 24
		o.Hotspot = 0.2
		o.Queries = 80
		o.Rounds = 2
		o.BlockNodes = 128
		o.Seed = 3
		o.Scenarios = []int{2, 6}
		first := run(t, o)
		second := run(t, o)
		sum, ok := first.Get("checksum").(int64)
		if !ok || sum == 0 {
			t.Fatalf("%s: checksum = %v (%T)", shape, first.Get("checksum"), first.Get("checksum"))
		}
		if again := second.Get("checksum"); again != sum {
			t.Errorf("%s: checksum %d, then %v", shape, sum, again)
		}
		a, b := marshal(t, first), marshal(t, second)
		if x, y := keyPaths(t, a), keyPaths(t, b); !slices.Equal(x, y) {
			t.Errorf("%s: the two reports differ in their keys or the order of them:\n%v\n%v", shape, x, y)
		}
		sameSettled(t, plain(t, b), plain(t, a), "second run", "first run")
		if want := []string{"input", "checksum", "layouts", "resultsIdenticalAcrossLayouts", "a4", "peakRssKb", "llcMisses"}; !slices.Equal(first.Keys()[:len(want)], want) {
			t.Errorf("%s: report keys = %v, want %v first", shape, first.Keys(), want)
		}
		if shape != "tree" {
			continue
		}
		// Another seed is another workload.
		o.Seed = 4
		if other := run(t, o).Get("checksum"); other == sum {
			t.Errorf("%s: seeds 3 and 4 give the same checksum %d", shape, sum)
		}
		// The checksum adds up every timed round, so it grows with their number.
		o.Seed = 3
		o.Rounds = 1
		if once, _ := run(t, o).Get("checksum").(int64); once*2 != sum {
			t.Errorf("%s: checksum of one round %d, of two %d", shape, once, sum)
		}
	}
}

// The timed region allocates nothing: not the three timed operations, and not the rest of a
// timed round either.
func TestTheTimedRegionAllocatesNothing(t *testing.T) {
	for _, shape := range []string{"tree", "ring"} {
		for _, zoning := range gen.Zonings() {
			o := bench.DefaultOptions()
			o.Shape = shape
			o.Zoning = zoning
			o.Nodes = 5000
			o.Zones = 16
			o.Queries = 50
			o.Rounds = 1
			ops, done, err := bench.OpenTimedOps(o)
			if err != nil {
				t.Fatal(err)
			}
			if len(ops) != len(o.Layouts) {
				t.Fatalf("%d layouts, want %d", len(ops), len(o.Layouts))
			}
			sink := int64(0)
			for _, op := range ops {
				name := shape + "/" + zoning.Label() + "/" + op.Layout
				i := 0
				if n := testing.AllocsPerRun(200, func() { sink += op.Zone(i % op.Queries); i++ }); n != 0 {
					t.Errorf("%s: the zone scan allocates %v times per run", name, n)
				}
				i = 0
				if n := testing.AllocsPerRun(50, func() { sink += op.Trace(i % op.Traces); i++ }); n != 0 {
					t.Errorf("%s: the search allocates %v times per run", name, n)
				}
				if (op.Subtree != nil) != (shape == "tree") {
					t.Fatalf("%s: subtree operation present: %v", name, op.Subtree != nil)
				}
				if op.Subtree != nil {
					i = 0
					if n := testing.AllocsPerRun(200, func() { sink += op.Subtree(i % op.Queries); i++ }); n != 0 {
						t.Errorf("%s: the subtree scan allocates %v times per run", name, n)
					}
				}
				if n := testing.AllocsPerRun(5, func() { sink += op.Round() }); n != 0 {
					t.Errorf("%s: a timed round allocates %v times", name, n)
				}
			}
			if sink == 0 {
				t.Errorf("%s: the operations returned nothing", shape)
			}
			done()
		}
	}
}
