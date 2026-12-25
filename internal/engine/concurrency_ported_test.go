package engine_test

import (
	"math"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/gen"
	"github.com/snclabs/plant-flow/internal/testkit"
)

// The tests of ConcurrencyTest.java that concurrency_test.go and queries_test.go do not hold:
// they read through the query side and build their network with the generator.
// (everythingAtOnceStaysConsistent is TestEverythingAtOnceStaysConsistent in queries_test.go.)

// totalDemand returns the demand of all zones of a network together, in thousandths of L/min,
// as the queries answer it.
func totalDemand(t testing.TB, db *engine.DB, net *gen.Network) int64 {
	t.Helper()
	total := int64(0)
	for _, z := range net.Zones {
		total += int64(math.Round(res(t)(db.Queries().AggZone(z, "cooling_demand", nil)).Num("value") * 1000))
	}
	return total
}

// Many writers commit at once. Every reading has a unique asset, so the final state is known
// exactly, whatever order the commits took: nothing may be lost, doubled or mixed.
func TestConcurrentWritersLoseNothingAndVersionsCountEveryCommit(t *testing.T) {
	net, err := gen.Tree(4000, 4, 8, 1, gen.Aligned)
	if err != nil {
		t.Fatal(err)
	}
	c := testkit.Config()
	c.Dir = filepath.Join(t.TempDir(), "w")
	c.BlockNodes = 32
	const writers = 8
	perWriter := len(net.Equipment) / writers
	db := open(t, c)
	apply(t, db, net.Ops...)
	var bodies []func() error
	for w := 0; w < writers; w++ {
		bodies = append(bodies, func() error {
			for k := 0; k < perWriter; k += 5 {
				var batch []engine.SensorEvent
				for j := k; j < min(perWriter, k+5); j++ {
					e := w*perWriter + j
					batch = append(batch, engine.NewEvent("w"+strconv.Itoa(e), net.Equipment[e], "demand", t0+int64(e), float64(e%1000)+0.125, "L/min"))
				}
				if _, err := db.Ingest(batch); err != nil {
					return err
				}
			}
			return nil
		})
	}
	if err := together(bodies...); err != nil {
		t.Fatal(err)
	}
	expected := int64(0)
	for e := 0; e < writers*perWriter; e++ {
		expected += int64(e%1000)*1000 + 125
	}
	eq(t, expected, totalDemand(t, db, net), "the total")
	commits := db.Stats().DataCommits.Load()
	eq(t, int64(writers*((perWriter+4)/5)), commits, "data commits")
	eq(t, "V"+strconv.FormatInt(commits, 10), db.Current().Token.Snapshot(), "snapshot")
	eq(t, int64(0), db.Stats().IncrementalMismatch.Load(), "incremental mismatches")
	closeDB(t, db)
	// The log holds the same commits: a restart gives the same totals.
	db = open(t, c)
	eq(t, expected, totalDemand(t, db, net), "the total after the restart")
}

// The same event sent by several clients at once is applied exactly once.
func TestADuplicateSentConcurrentlyIsAppliedOnce(t *testing.T) {
	db := plant(t, testkit.Config())
	var applied atomic.Int64
	var bodies []func() error
	for w := 0; w < 12; w++ {
		bodies = append(bodies, func() error {
			for i := 0; i < 200; i++ {
				rep, err := db.Ingest([]engine.SensorEvent{engine.NewEvent("same-"+strconv.Itoa(i), "X", "demand", t0+int64(i), float64(i), "L/min")})
				if err != nil {
					return err
				}
				applied.Add(int64(rep.Applied))
			}
			return nil
		})
	}
	if err := together(bodies...); err != nil {
		t.Fatal(err)
	}
	eq(t, int64(200), applied.Load(), "applied")
	eq(t, int64(200), db.Stats().DataCommits.Load(), "data commits")
	eq(t, 199.0, res(t)(db.Queries().AggZone("zone_A", "cooling_demand", nil)).Num("value"), "zone_A")
}
