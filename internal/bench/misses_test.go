package bench_test

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/snclabs/plant-flow/internal/bench"
)

// missOptions is a small run for the tests of the cache-miss pass.
func missOptions(shape string) bench.Options {
	o := bench.DefaultOptions()
	o.Shape = shape
	o.Nodes = 1500
	o.Zones = 8
	o.Queries = 300
	o.Rounds = 1
	o.Scenarios = []int{1}
	o.Solver = false
	return o
}

// Where the system refuses the counter, the report says so with the reason, and nothing else
// changes.
func TestCacheMissesThatCannotBeCountedAreReportedAsUnavailableWithTheReason(t *testing.T) {
	o := missOptions("tree")
	closed := 0
	restore := bench.SetMissCounter(func() (func() (uint64, error), string, error) {
		return nil, "", errors.New("no counters on this machine")
	}, &closed)
	refused := run(t, o)
	restore()

	if got := refused.Get("llcMisses"); got != "unavailable" {
		t.Errorf("llcMisses = %v, want unavailable", got)
	}
	if got := refused.Get("llcMissesReason"); got != "no counters on this machine" {
		t.Errorf("llcMissesReason = %v", got)
	}
	if refused.Has("llcMissesEvent") {
		t.Error("an unavailable counter names an event")
	}
	for _, m := range list(t, refused, "layouts") {
		if m.Has("llcMissesPerOp") {
			t.Errorf("%v has llcMissesPerOp", m.Get("layout"))
		}
	}
	md := bench.Markdown(refused)
	if !strings.HasSuffix(md, "\nLast-level-cache misses: unavailable (no counters on this machine).\n") {
		t.Errorf("markdown does not end with the reason:\n%s", md)
	}
	if closed != 0 {
		t.Errorf("a counter that was never opened was closed %d times", closed)
	}

	// A counter that stops answering half-way gives no numbers either.
	reads := 0
	restore = bench.SetMissCounter(func() (func() (uint64, error), string, error) {
		return func() (uint64, error) {
			reads++
			if reads > 7 {
				return 0, errors.New("the counter was taken away")
			}
			return uint64(reads), nil
		}, "some event", nil
	}, &closed)
	broken := run(t, o)
	restore()
	if broken.Get("llcMisses") != "unavailable" || broken.Get("llcMissesReason") != "the counter was taken away" {
		t.Errorf("llcMisses = %v (%v)", broken.Get("llcMisses"), broken.Get("llcMissesReason"))
	}
	for _, m := range list(t, broken, "layouts") {
		if m.Has("llcMissesPerOp") {
			t.Errorf("%v has llcMissesPerOp although the counter failed", m.Get("layout"))
		}
	}
	if closed != 1 {
		t.Errorf("the counter was closed %d times, want once", closed)
	}

	// Apart from the lines about the counter, both reports are those of a run that counted:
	// same keys in the same order, same results.
	closed = 0
	restore = bench.SetMissCounter(func() (func() (uint64, error), string, error) {
		return func() (uint64, error) { return 0, nil }, "some event", nil
	}, &closed)
	counted := run(t, o)
	restore()
	without := func(paths []string) []string {
		out := []string{}
		for _, p := range paths {
			if !strings.Contains(p, "llcMisses") {
				out = append(out, p)
			}
		}
		return out
	}
	x, y := without(keyPaths(t, marshal(t, refused))), without(keyPaths(t, marshal(t, counted)))
	if strings.Join(x, " ") != strings.Join(y, " ") {
		t.Errorf("the report without a counter differs from one with a counter beyond the counter:\n%v\n%v", x, y)
	}
	sameSettled(t, plain(t, marshal(t, refused)), plain(t, marshal(t, counted)), "run without a counter", "run with a counter")
}

// With a counter, the misses of each operation are what the counter counted while the queries
// of that operation ran, divided by their number. The counter of the system cannot be opened
// where these tests are run, so the readings come from a counter of the test: this checks the
// pass and the report, not the system call.
func TestCacheMissesPerOperationAreWhatTheCounterCountedDividedByTheQueries(t *testing.T) {
	for _, shape := range []string{"tree", "ring"} {
		o := missOptions(shape)
		closed := 0
		opened := 0
		total := uint64(1 << 40)
		step := uint64(0)
		restore := bench.SetMissCounter(func() (func() (uint64, error), string, error) {
			opened++
			return func() (uint64, error) {
				// Every reading is 450, 900, 1350, ... above the one before: the difference
				// between the two readings around an operation is always a multiple of 450
				// that names the reading.
				step++
				total += 450 * step
				return total, nil
			}, "test event", nil
		}, &closed)
		rep := run(t, o)
		restore()
		if opened != 1 || closed != 1 {
			t.Errorf("%s: the counter was opened %d times and closed %d times, want once each", shape, opened, closed)
		}
		if got := rep.Get("llcMisses"); got != "measured" {
			t.Fatalf("%s: llcMisses = %v (%v)", shape, got, rep.Get("llcMissesReason"))
		}
		if got := rep.Get("llcMissesEvent"); got != "test event" {
			t.Errorf("%s: llcMissesEvent = %v", shape, got)
		}
		if rep.Has("llcMissesReason") {
			t.Errorf("%s: a counter that works has a reason", shape)
		}
		// The readings come in pairs, one before and one after each operation: the n-th
		// reading is 450*n above the one before, so the second of the k-th pair counted
		// 450*2k, which is 3*k per query for the 300 zone and subtree queries and 4.5*k for
		// the 200 searches.
		pair := 0.0
		keys := []string{"agg_zone_scan", "trace_bfs", "subtree_sum_scan"}
		if shape == "ring" {
			keys = keys[:2]
		}
		md := bench.Markdown(rep)
		for _, m := range list(t, rep, "layouts") {
			misses := sub(t, m, "llcMissesPerOp")
			if len(misses.Keys()) != len(keys) {
				t.Errorf("%s/%v: misses for %v, want %v", shape, m.Get("layout"), misses.Keys(), keys)
			}
			line := "| " + m.Get("layout").(string)
			for _, key := range keys {
				pair++
				want := 3 * pair
				if key == "trace_bfs" {
					want = 4.5 * pair
				}
				if got := number(t, misses, key); got != want {
					t.Errorf("%s/%v: %s = %v misses per operation, want %v", shape, m.Get("layout"), key, got, want)
				}
				// A number is printed with a decimal point: 3.0, 4.5.
				text := strconv.FormatFloat(want, 'f', -1, 64)
				if !strings.Contains(text, ".") {
					text += ".0"
				}
				line += " | " + text
			}
			if shape == "ring" {
				line += " | not a tree"
			}
			line += " |\n"
			if !strings.Contains(md, line) {
				t.Errorf("%s: markdown lacks the row %q:\n%s", shape, line, md)
			}
		}
		if !strings.Contains(md, "Last-level-cache misses per operation, counted in a separate pass after the timed rounds (test event):\n\n| Layout | AGG_ZONE scan | TRACE BFS | SUBTREE scan |\n|---|---|---|---|\n") {
			t.Errorf("%s: markdown lacks the table of cache misses:\n%s", shape, md)
		}
		if strings.Contains(md, "unavailable") {
			t.Errorf("%s: markdown says unavailable although the counter worked", shape)
		}
	}
}
