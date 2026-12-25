package engine_test

import (
	"math/rand"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/testkit"
)

// IngestTest.randomStreamsMatchTheOracleEventByEvent: random streams of readings, valid and
// invalid, on time, late, too old, ahead of the clock and repeated, with the outcome of every
// event compared with the oracle.
func TestRandomStreamsMatchTheOracleEventByEvent(t *testing.T) {
	r := rand.New(rand.NewSource(51))
	fields := []string{"demand", "demand", "demand", "pressure", "temperature", "status", "cooling_demand", "bogus"}
	quals := []string{"", "good", "good", "uncertain", "bad", "missing"}
	for round := 0; round < 12*testkit.Scale(); round++ {
		c := testkit.Config()
		// The engine's clock moves with the stream, so some readings are stamped ahead of it.
		now := t0
		c.Clock = func() int64 { return now }
		c.MaxFutureMillis = 60_000
		c.BlockNodes = 1 << r.Intn(5)
		c.AllowedLatenessMillis = 30_000
		c.DedupeHorizonMillis = 300_000
		db := open(t, c)
		o := testkit.NewOracle()
		o.Lateness = 30_000
		o.Horizon = 300_000
		o.MaxFuture = 60_000
		applyBoth(t, db, o, testkit.Random(r, 30+r.Intn(60), 4, round%2 == 0))
		clock := t0
		n := o.Assets.Len()
		for step := 0; step < 120; step++ {
			var batch []engine.SensorEvent
			for k := 1 + r.Intn(12); k > 0; k-- {
				clock += int64(r.Intn(4000))
				field := fields[r.Intn(len(fields))]
				qual := quals[r.Intn(len(quals))]
				// Mostly near "now", sometimes far in the past, sometimes ahead of the clock
				// (within the tolerance or beyond it), sometimes a repeated id.
				var at int64
				if r.Intn(12) == 0 {
					at = clock + int64(r.Intn(150_000))
				} else if r.Intn(8) == 0 {
					at = clock - int64(r.Intn(400_000))
				} else {
					at = clock - int64(r.Intn(20_000))
				}
				var id string
				if r.Intn(10) == 0 {
					id = "ev" + itoa(r.Intn(step*12+1))
				} else {
					id = "ev" + itoa(step) + "_" + itoa(k) + "_" + itoa(round)
				}
				asset := "ghost"
				if r.Intn(40) != 0 {
					asset = "a" + itoa(r.Intn(n))
				}
				e := engine.SensorEvent{EventID: id, AssetID: asset, Field: field, EventTimeMillis: at}
				if qual != "" {
					e.Quality = &qual
				}
				if qual != "missing" && r.Intn(25) != 0 {
					var v float64
					if field == "status" {
						v = float64(r.Intn(300))
					} else {
						v = float64(r.Intn(100_000)) / 100.0
						if r.Intn(50) == 0 {
							v -= 2000
						}
					}
					e.Value = &v
				}
				switch field {
				case "pressure":
					e.Unit = "kPa"
					if r.Intn(6) == 0 {
						e.Unit = "bar"
					}
				case "temperature":
					e.Unit = "degC"
					if r.Intn(6) == 0 {
						e.Unit = "K"
					}
				case "status":
					if r.Intn(2) == 0 {
						e.Unit = "code"
					}
				default:
					if r.Intn(8) == 0 {
						e.Unit = "m3/h"
					} else if r.Intn(30) == 0 {
						e.Unit = "furlongs"
					} else {
						e.Unit = "L/min"
					}
				}
				batch = append(batch, e)
			}
			// The batch arrives a little after its newest ordinary reading was taken.
			now = clock + int64(r.Intn(3000))
			ingestBoth(testkit.Context(t, "round %d step %d", round, step), db, o, batch, now)
		}
		testkit.Verify(testkit.Context(t, "round %d", round), db, o, r, 6)
		eq(t, int64(0), db.Stats().IncrementalMismatch.Load(), "incremental mismatches")
		isTrue(t, db.Stats().IncrementalVerified.Load() > 0, "no incremental sum was verified")
		closeDB(t, db)
	}
}
