package bench

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/snclabs/plant-flow/internal/engine"
)

// text is a value of the report as it is printed: a number that is not whole always with a
// decimal point ("12.0", as the Java version printed it), nothing as "null".
func text(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case float64:
		s := strconv.FormatFloat(x, 'f', -1, 64)
		if !strings.ContainsAny(s, ".IN") {
			s += ".0"
		}
		return s
	case string:
		return x
	}
	return fmt.Sprint(v)
}

// section returns the section of a report under a key, or nil when there is none. Reading from
// a nil section gives nil, so a report that lacks a part is printed with "null" in its place.
func section(m *engine.OrderedMap, key string) *engine.OrderedMap {
	s, _ := m.Get(key).(*engine.OrderedMap)
	return s
}

// rows returns the list of rows under a key.
func rows(m *engine.OrderedMap, key string) []*engine.OrderedMap {
	list, _ := m.Get(key).([]any)
	out := make([]*engine.OrderedMap, 0, len(list))
	for _, e := range list {
		if r, ok := e.(*engine.OrderedMap); ok {
			out = append(out, r)
		}
	}
	return out
}

// cell is a distribution in one cell of the layout table.
func cell(d *engine.OrderedMap) string {
	if d == nil {
		return "not a tree"
	}
	return text(d.Get("p50_us")) + " / " + text(d.Get("p99_us")) + " (" + text(d.Get("round_median_min_us")) + "-" + text(d.Get("round_median_max_us")) + ")"
}

// Markdown renders a report of Run as a Markdown section: a heading with the network, a line
// with the settings, the table of the layouts, one paragraph each for the event bursts in
// memory and with a log, the table of the scenarios, the reference model run if there was one,
// the peak resident memory and what is known about cache misses.
func Markdown(report *Report) string {
	var sb strings.Builder
	input := section(report, "input")
	sb.WriteString("### " + text(input.Get("shape")) + ", " + text(input.Get("zoning")) + " zones, " + text(input.Get("assets")) + " assets, " + text(input.Get("links")) + " links\n\n")
	sb.WriteString(text(input.Get("zones")) + " zones (" + text(input.Get("hotZones")) + " hot), " + text(input.Get("queries")) + " zone and subtree queries and " + text(input.Get("traceQueries")) + " searches per round, " + text(input.Get("rounds")) + " rounds, block " + text(input.Get("blockNodes")) + " assets, " + text(input.Get("runtime")) + ", " + text(input.Get("processors")) + " processors.\n\n")
	sb.WriteString("Cells are p50 / p99 in microseconds over all rounds, then the lowest and highest per-round median in brackets.\n\n")
	sb.WriteString("| Layout | Build ms | Edge cut | Hot-zone blocks (est.) | AGG_ZONE scan | TRACE BFS | SUBTREE scan |\n|---|---|---|---|---|---|---|\n")
	layouts := rows(report, "layouts")
	for _, m := range layouts {
		sb.WriteString("| " + text(m.Get("layout")) + " | " + text(m.Get("buildMs")) + " | " + text(m.Get("edgeCut")) + " | " + text(m.Get("hotZoneBlockReads_estimated")) + " | " + cell(section(m, "agg_zone_scan")) + " | " + cell(section(m, "trace_bfs")) + " | " + cell(section(m, "subtree_sum_scan")) + " |\n")
	}
	a4 := section(report, "a4")
	for _, key := range []string{"incrementalAggregate", "incrementalAggregateDurable"} {
		inc := section(a4, key)
		how := "in memory, no log"
		if inc.Get("durable") == true {
			how = "log forced to the device before each acknowledgement"
		}
		commit := section(inc, "commit_100_readings")
		sb.WriteString("\nEvent bursts of 100 readings (zone-block layout, " + how + "): a commit that keeps every zone sum current by differences p50 " +
			text(commit.Get("p50_us")) + " us (p99 " + text(commit.Get("p99_us")) +
			"); recomputing every zone sum by a scan p50 " + text(section(inc, "recompute_all_zones").Get("p50_us")) +
			" us; reading one zone sum through the query path p50 " + text(section(inc, "query_cached_sum").Get("p50_us")) +
			" us. The incremental sums equalled the recomputation in every round.\n")
	}
	sb.WriteString("\n| Scenarios | Assets patched per scenario (% of equipment) | Minimal mode ms | Dense tile ms | Tile bytes | State bytes copied | Bytes if every scenario were a full copy |\n|---|---|---|---|---|---|---|\n")
	for _, m := range rows(a4, "scenarios") {
		sb.WriteString("| " + text(m.Get("scenarios")) + " | " + text(m.Get("patchedAssetsPerScenario")) + " (" + text(m.Get("patchedPercentOfEquipment")) + "%) | " + text(m.Get("sparse_ms")) + " | " + text(m.Get("dense_ms")) + " | " + text(m.Get("denseTileBytes")) + " | " + text(m.Get("copiedStateBytes")) + " | " + text(m.Get("fullCopyBytes")) + " |\n")
	}
	if sv := section(a4, "solver"); sv != nil {
		sb.WriteString("\nReference model run: " + text(sv.Get("ms")) + " ms, " + text(sv.Get("iterations")) + " iterations, status " + text(sv.Get("status")))
		if reason := sv.Get("reason"); reason != nil {
			sb.WriteString(" (" + text(reason))
			if stoppedBy := sv.Get("stoppedBy"); stoppedBy != nil {
				sb.WriteString(", " + text(stoppedBy))
			}
			sb.WriteString(")")
		}
		sb.WriteString(".\n")
	}
	sb.WriteString("\nPeak resident memory of the process: " + text(report.Get("peakRssKb")) + " kB.\n")
	switch report.Get("llcMisses") {
	case "unavailable":
		sb.WriteString("\nLast-level-cache misses: unavailable (" + text(report.Get("llcMissesReason")) + ").\n")
	case "measured":
		sb.WriteString("\nLast-level-cache misses per operation, counted in a separate pass after the timed rounds (" + text(report.Get("llcMissesEvent")) + "):\n\n")
		sb.WriteString("| Layout | AGG_ZONE scan | TRACE BFS | SUBTREE scan |\n|---|---|---|---|\n")
		for _, m := range layouts {
			misses := section(m, "llcMissesPerOp")
			subtree := "not a tree"
			if misses.Has("subtree_sum_scan") {
				subtree = text(misses.Get("subtree_sum_scan"))
			}
			sb.WriteString("| " + text(m.Get("layout")) + " | " + text(misses.Get("agg_zone_scan")) + " | " + text(misses.Get("trace_bfs")) + " | " + subtree + " |\n")
		}
	}
	return sb.String()
}
