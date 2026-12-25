package bench_test

import (
	"os"
	"testing"
	"time"

	"github.com/snclabs/plant-flow/internal/bench"
	"github.com/snclabs/plant-flow/internal/gen"
)

// A run at size, to see that the benchmark works on a large network; it is not part of the
// usual tests. Run it with
//
//	PLANTFLOW_BENCH_SMOKE=1 go test -count=1 -v -timeout 30m -run TestARunAtSize ./internal/bench/
//
// It prints the Markdown of each run. PLANTFLOW_BENCH_SMOKE_OUT names a file the Markdown is
// also written to.
func TestARunAtSize(t *testing.T) {
	if os.Getenv("PLANTFLOW_BENCH_SMOKE") != "1" {
		t.Skip("set PLANTFLOW_BENCH_SMOKE=1 to run the benchmark at size")
	}
	// The warm-up as a real run has it.
	defer bench.SetWarmUpRounds(bench.SetWarmUpRounds(30))
	all := ""
	start := time.Now()
	for _, zoning := range gen.Zonings() {
		o := bench.DefaultOptions()
		o.Shape = "tree"
		o.Nodes = 200_000
		o.Zones = 256
		o.Zoning = zoning
		o.Queries = 500
		o.Rounds = 2
		t0 := time.Now()
		rep, err := bench.Run(o)
		if err != nil {
			t.Fatalf("%s: %v", zoning.Label(), err)
		}
		md := bench.Markdown(rep)
		t.Logf("%s zones: %v, checksum %v\n%s", zoning.Label(), time.Since(t0).Round(time.Millisecond), rep.Get("checksum"), md)
		all += md + "\n"
		if got := rep.Get("resultsIdenticalAcrossLayouts"); got != true {
			t.Errorf("%s: resultsIdenticalAcrossLayouts = %v", zoning.Label(), got)
		}
		if got := sub(t, sub(t, rep, "a4"), "solver").Get("status"); got != "valid" {
			t.Errorf("%s: solver status = %v", zoning.Label(), got)
		}
	}
	t.Logf("both runs: %v", time.Since(start).Round(time.Millisecond))
	if out := os.Getenv("PLANTFLOW_BENCH_SMOKE_OUT"); out != "" {
		if err := os.WriteFile(out, []byte(all), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
