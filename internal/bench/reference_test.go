package bench_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/snclabs/plant-flow/internal/bench"
	"github.com/snclabs/plant-flow/internal/gen"
)

// The files testdata/java_*.json are reports written by the Java version of the benchmark
// (plantflow bench ... --json FILE) for the options below. A report holds times, which differ
// from run to run and between the two implementations, and values that follow from the options
// alone: the size of the network, the checksum of every timed result, the edge cut and the
// hot-zone figures of every layout, the patched assets and the bytes of the scenario section,
// and the iterations and the lowest head of the reference model. The tests below require the
// second kind to be the same here as in Java, and the keys to come in the same order.
//
// That the checksum is the same means that the same seed gives the same network, the same
// demand, the same hot zones and the same queries as in Java, and that every kernel gives the
// same result under every layout.
func TestTheSettledValuesOfAReportAreThoseOfTheJavaVersion(t *testing.T) {
	cases := []struct {
		file    string
		options func(o *bench.Options)
	}{
		// bench --shape tree --nodes 3000 --zones 16 --zoning cross --queries 60 --rounds 2 --scenarios 1,4
		{"java_tree-cross.json", func(o *bench.Options) {
			o.Nodes, o.Zones, o.Zoning, o.Queries, o.Rounds, o.Scenarios = 3000, 16, gen.CrossCutting, 60, 2, []int{1, 4}
		}},
		// bench --shape S --nodes 2000 --zones 9 --queries 60 --block-nodes 64 --scenarios 1,9
		{"java_tree-2000.json", func(o *bench.Options) {
			o.Nodes, o.Zones, o.Queries, o.BlockNodes, o.Scenarios = 2000, 9, 60, 64, []int{1, 9}
		}},
		{"java_ring-2000.json", func(o *bench.Options) {
			o.Shape, o.Nodes, o.Zones, o.Queries, o.BlockNodes, o.Scenarios = "ring", 2000, 9, 60, 64, []int{1, 9}
		}},
		{"java_mesh-2000.json", func(o *bench.Options) {
			o.Shape, o.Nodes, o.Zones, o.Queries, o.BlockNodes, o.Scenarios = "mesh", 2000, 9, 60, 64, []int{1, 9}
		}},
		// bench --shape mesh --nodes 5000 --zones 40 --zoning cross --hotspot 0.2 --queries 150 --rounds 1 --seed 11 --scenarios 2,5,12
		{"java_mesh-cross-seed11.json", func(o *bench.Options) {
			o.Shape, o.Nodes, o.Zones, o.Zoning, o.Hotspot, o.Queries, o.Rounds, o.Seed, o.Scenarios = "mesh", 5000, 40, gen.CrossCutting, 0.2, 150, 1, 11, []int{2, 5, 12}
		}},
	}
	for _, c := range cases {
		java, err := os.ReadFile(filepath.Join("testdata", c.file))
		if err != nil {
			t.Fatal(err)
		}
		o := bench.DefaultOptions()
		c.options(&o)
		rep := marshal(t, run(t, o))

		sameSettled(t, plain(t, rep), plain(t, java), c.file+": this version", "Java")

		// The keys, in order. Java named its virtual machine where this version names the Go
		// runtime, and had no cache-miss counter.
		want := keyPaths(t, java)
		for i, p := range want {
			if p == ".input.jvm" {
				want[i] = ".input.runtime"
			}
		}
		got := slices.DeleteFunc(keyPaths(t, rep), func(p string) bool { return strings.Contains(p, "llcMisses") })
		if !slices.Equal(got, want) {
			t.Errorf("%s: keys\n got %v\nwant %v", c.file, got, want)
		}
	}
}
