package engine_test

import (
	"math"
	"math/rand"
	"slices"
	"strconv"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/testkit"
)

// Helpers of the tests that compare the database with the oracle of the test kit. They are the
// helpers the Java test classes shared: LayoutSwitchTest.events and RecoveryTest.step.

// farFuture is an arrival time later than every event time (Long.MAX_VALUE / 2 in Java), for
// the tests whose database runs on the wall clock.
const farFuture = int64(math.MaxInt64 / 2)

func itoa(n int) string {
	return strconv.Itoa(n)
}

// oracleEvents returns count readings of demand and pressure for random assets of the oracle,
// some of them without a value (LayoutSwitchTest.events).
func oracleEvents(r *rand.Rand, o *testkit.Oracle, prefix string, time int64, count int) []engine.SensorEvent {
	ids := o.Assets.IDs()
	out := make([]engine.SensorEvent, 0, count)
	for k := 0; k < count; k++ {
		field, unit := "demand", "L/min"
		if r.Intn(4) == 0 {
			field, unit = "pressure", "kPa"
		}
		asset := ids[r.Intn(len(ids))]
		if r.Intn(12) == 0 {
			out = append(out, engine.MissingEvent(prefix+itoa(k), asset, field, time+int64(k)))
		} else {
			out = append(out, engine.NewEvent(prefix+itoa(k), asset, field, time+int64(k), float64(r.Intn(50_000))/100.0, unit))
		}
	}
	return out
}

// ingestBoth commits a batch to the database and to the oracle, which must give the same
// outcome for every event. now is the time at which the batch arrives, as the clock of the
// database tells it.
func ingestBoth(t testing.TB, db *engine.DB, o *testkit.Oracle, events []engine.SensorEvent, now int64) *engine.IngestReport {
	t.Helper()
	rep := ingest(t, db, events...)
	if want := o.Ingest(events, now); !slices.Equal(rep.Outcomes, want) {
		for i := range want {
			if rep.Outcomes[i] != want[i] {
				t.Fatalf("event %d (%+v): the database says %s, the oracle %s", i, events[i], rep.Outcomes[i], want[i])
			}
		}
		t.Fatalf("outcomes: got %v, the oracle says %v", rep.Outcomes, want)
	}
	eq(t, "V"+strconv.FormatInt(o.DataVersion, 10), rep.Token.Snapshot(), "data version after the batch")
	return rep
}

// applyBoth commits a change of connections to the database and to the oracle.
func applyBoth(t testing.TB, db *engine.DB, o *testkit.Oracle, ops []model.Op) {
	t.Helper()
	apply(t, db, ops...)
	o.Apply(ops)
}

// oracleStep is a random step: readings, or a change of connections, applied to the database
// and to the oracle (RecoveryTest.step). The clock of the database must stand at hourAfter.
func oracleStep(t testing.TB, r *rand.Rand, db *engine.DB, o *testkit.Oracle, i int) {
	t.Helper()
	kind := r.Intn(10)
	ids := o.Assets.IDs()
	if kind < 6 || len(ids) < 3 {
		ev := oracleEvents(r, o, "s"+itoa(i)+"_", t0+int64(i)*500, 1+r.Intn(15))
		if r.Intn(4) == 0 && i > 0 {
			// An id that was used one step earlier.
			ev = append(ev, engine.NewEvent("s"+itoa(i-1)+"_0", ids[0], "demand", t0+int64(i)*500, 1, "L/min"))
		}
		ingestBoth(t, db, o, ev, hourAfter)
		return
	}
	var ops []model.Op
	links := o.Links.IDs()
	switch kind {
	case 6:
		if len(links) > 0 {
			l := links[r.Intn(len(links))]
			ops = append(ops, model.SetLinkOpen(l, !o.Links.Get(l).Open))
		}
	case 7:
		id := "n" + itoa(i)
		zone := ""
		if r.Intn(2) == 0 {
			zone = "z" + itoa(r.Intn(4))
		}
		ops = append(ops, model.AddAsset(id, model.Equipment, zone, 0))
		from := ids[r.Intn(len(ids))]
		directed := r.Intn(4) == 0
		ops = append(ops, model.AddLink("nl"+itoa(i), from, id, directed, true, float64(1+r.Intn(9))))
	case 8:
		// Remove an asset together with its links.
		victim := ids[r.Intn(len(ids))]
		for _, l := range o.Links.Values() {
			if l.From == victim || l.To == victim {
				ops = append(ops, model.RemoveLink(l.ID))
			}
		}
		ops = append(ops, model.RemoveAsset(victim))
	default:
		id := ids[r.Intn(len(ids))]
		zone := ""
		if r.Intn(3) != 0 {
			zone = "z" + itoa(r.Intn(5))
		}
		ops = append(ops, model.SetAssetZone(id, zone))
	}
	if len(ops) > 0 {
		applyBoth(t, db, o, ops)
	}
}
