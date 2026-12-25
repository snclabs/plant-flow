package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/snclabs/plant-flow/internal/bench"
	"github.com/snclabs/plant-flow/internal/gen"
)

// bench runs the benchmark, prints its report as Markdown and writes it to the files asked
// for.
func (p *program) bench(f flags) (int, error) {
	if err := f.known("shape", "nodes", "zones", "zoning", "hotspot", "queries", "rounds", "block-nodes", "seed", "scenarios", "no-solver", "solver-seconds", "markdown", "json"); err != nil {
		return 0, err
	}
	o := bench.DefaultOptions()
	if f.has("shape") {
		o.Shape = f.get("shape")
	}
	var err error
	if o.Nodes, err = f.integer("nodes", o.Nodes); err != nil {
		return 0, err
	}
	if o.Zones, err = f.integer("zones", o.Zones); err != nil {
		return 0, err
	}
	if o.Queries, err = f.integer("queries", o.Queries); err != nil {
		return 0, err
	}
	if o.Rounds, err = f.integer("rounds", o.Rounds); err != nil {
		return 0, err
	}
	if o.BlockNodes, err = f.integer("block-nodes", o.BlockNodes); err != nil {
		return 0, err
	}
	seed, err := f.integer("seed", int(int32(o.Seed)))
	if err != nil {
		return 0, err
	}
	o.Seed = int64(seed)
	if o.SolverSeconds, err = f.integer("solver-seconds", o.SolverSeconds); err != nil {
		return 0, err
	}
	if f.has("zoning") {
		if o.Zoning, err = gen.ParseZoning(f.get("zoning")); err != nil {
			return 0, usagef("%s", err.Error())
		}
	}
	if f.has("hotspot") {
		if o.Hotspot, err = strconv.ParseFloat(trim(f.get("hotspot")), 64); err != nil {
			return 0, errBenchNumbers
		}
	}
	if f.has("scenarios") {
		if o.Scenarios, err = scenarioCounts(f.get("scenarios")); err != nil {
			return 0, errBenchNumbers
		}
	}
	o.Solver = !f.has("no-solver")
	report, err := bench.Run(o)
	if errors.Is(err, bench.ErrOptions) {
		// Options the benchmark refuses are a mistake on the command line.
		return 0, usagef("%s", err.Error())
	}
	if err != nil {
		return 0, err
	}
	md := bench.Markdown(report)
	fmt.Fprint(p.stdout, md)
	if f.has("markdown") {
		if err := os.WriteFile(f.get("markdown"), []byte(md), 0o644); err != nil {
			return 0, err
		}
	}
	if f.has("json") {
		// The report writes itself, with its keys in a fixed order.
		text, err := report.MarshalJSON()
		if err != nil {
			return 0, err
		}
		if err := os.WriteFile(f.get("json"), text, 0o644); err != nil {
			return 0, err
		}
	}
	return exitOK, nil
}

var errBenchNumbers = &usageError{message: "--hotspot needs a number and --scenarios a list such as 1,16,64"}

// trim cuts the characters up to the space character from both ends, as String.trim did in
// the Java version.
func trim(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return r <= ' ' })
}

// scenarioCounts reads a list such as "1,16,64". Empty parts at the end are left out, as
// String.split left them out in the Java version; any other empty part is an error.
func scenarioCounts(list string) ([]int, error) {
	parts := strings.Split(list, ",")
	for len(parts) > 1 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	counts := make([]int, len(parts))
	for i, part := range parts {
		n, err := strconv.ParseInt(trim(part), 10, 32)
		if err != nil {
			return nil, err
		}
		counts[i] = int(n)
	}
	return counts, nil
}
