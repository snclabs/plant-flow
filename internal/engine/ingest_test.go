package engine_test

import (
	"math"
	"strings"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/state"
)

// The tests of IngestTest.java. Where the Java test reads a zone sum through
// db.queries().aggZone(...), the same fact is read from the snapshot here (zone); the
// query-level form (result contract, units, staleness) is ported with the query side.

func TestABatchIsOneNewVersionWithTheResultContract(t *testing.T) {
	db := plant(t, fixedClock())
	rep := ingest(t, db, d("e1", "X", t0, 100), d("e2", "Y", t0, 50), d("e3", "Z", t0, 40))
	isTrue(t, rep.Committed, "committed")
	eq(t, 3, rep.Applied, "applied")
	eq(t, "V1", rep.Token.Snapshot(), "snapshot")
	outcomes(t, rep, "applied", "applied", "applied")
	sum := zone(t, db, "zone_A")
	eq(t, 190.0, liters(sum), "zone_A")
	eq(t, "complete", sum.Quality(), "quality")
	s := db.Current()
	eq(t, "V1", s.Token.Snapshot(), "snapshot")
	eq(t, "T1", s.Token.Topology(), "topology")
	isTrue(t, strings.HasPrefix(s.Token.Layout(), "E"), "layout ", s.Token.Layout())
	eq(t, hourAfter, s.CommittedAtMillis, "committed at")
	eq(t, t0-5*60_000, rep.WatermarkMillis, "watermark")
	m := rep.ToMap()
	eq[any](t, true, m["committed"], "committed in the map")
	eq[any](t, "V1", m["snapshot"], "snapshot in the map")
	eq[any](t, 3, m["applied"], "applied in the map")
	eq[any](t, t0-5*60_000, m["watermark"], "watermark in the map")
}

func TestEventsAreDeduplicatedByID(t *testing.T) {
	db := plant(t, fixedClock())
	a := ingest(t, db, d("e1", "X", t0, 100), d("e1", "X", t0+1, 999))
	outcomes(t, a, "applied", "duplicate")
	b := ingest(t, db, d("e1", "X", t0+5, 7))
	outcomes(t, b, "duplicate")
	isTrue(t, !b.Committed, "a batch of duplicates must not make a version")
	eq(t, "V1", b.Token.Snapshot(), "snapshot")
	eq(t, 1, zone(t, db, "zone_A").Usable, "usable")
	eq(t, 100.0, liters(zone(t, db, "zone_A")), "zone_A")
	eq(t, int64(2), db.Stats().EventsDuplicate.Load(), "duplicates")
}

func TestAMissingReadingIsNeverTurnedIntoZero(t *testing.T) {
	db := plant(t, fixedClock())
	// Nothing reported yet: the sum has no value at all.
	empty := zone(t, db, "zone_A")
	eq(t, 0, empty.Usable, "usable")
	eq(t, "empty", empty.Quality(), "quality")
	ingest(t, db, d("e1", "X", t0, 100), d("e2", "Y", t0, 50))
	partial := zone(t, db, "zone_A")
	eq(t, 150.0, liters(partial), "sum")
	eq(t, "partial", partial.Quality(), "quality")
	eq(t, 1, partial.Missing(), "missing")
	ingest(t, db, d("e3", "Z", t0, 40))
	eq(t, "complete", zone(t, db, "zone_A").Quality(), "quality")
	// An explicit "no value" report takes the reading out again.
	r := ingest(t, db, engine.MissingEvent("e4", "X", "demand", t0+10))
	outcomes(t, r, "applied")
	after := zone(t, db, "zone_A")
	eq(t, 90.0, liters(after), "sum")
	eq(t, "partial", after.Quality(), "quality")
	isTrue(t, math.IsNaN(demand(t, db, "X")), "a missing value must not read as a number")
	// A bad reading is unusable too, with or without a number.
	ingest(t, db, event("e5", "Y", "demand", t0+10, 55.0, "L/min", "bad"), event("e6", "Z", "demand", t0+10, math.NaN(), "", "bad"))
	none := zone(t, db, "zone_A")
	eq(t, "empty", none.Quality(), "quality")
	eq(t, 3, none.Missing(), "missing")
	// An uncertain reading counts, and says so.
	ingest(t, db, event("e7", "X", "demand", t0+20, 10.0, "L/min", "uncertain"), d("e8", "Y", t0+20, 1), d("e9", "Z", t0+20, 1))
	unc := zone(t, db, "zone_A")
	eq(t, 12.0, liters(unc), "sum")
	eq(t, "uncertain", unc.Quality(), "quality")
}

func TestUnitsAreConvertedOrRefused(t *testing.T) {
	db := plant(t, fixedClock())
	r := ingest(t, db,
		engine.NewEvent("u1", "X", "demand", t0, 6, "m3/h"),
		engine.NewEvent("u2", "Y", "demand", t0, 2, "L/s"),
		engine.NewEvent("u3", "Z", "demand", t0, 30, "lpm"),
		engine.NewEvent("u4", "X", "pressure", t0, 3, "bar"),
		engine.NewEvent("u5", "Y", "pressure", t0, 250_000, "Pa"),
		engine.NewEvent("u6", "Z", "pressure", t0, 0.3, "MPa"),
		engine.NewEvent("u7", "X", "temperature", t0, 295.15, "K"),
		engine.NewEvent("u8", "Y", "temperature", t0, 68, "degF"),
		engine.NewEvent("u9", "Z", "temperature", t0, 21, "°C"),
		event("u10", "X", "status", t0, 3.0, "", ""),
		engine.NewEvent("u11", "P", "demand", t0, 5, "gallons"),
		event("u12", "P", "demand", t0, 5.0, "", "good"),
		engine.NewEvent("u13", "P", "pressure", t0, 14.5, "psi"))
	outcomes(t, r, "applied", "applied", "applied", "applied", "applied", "applied", "applied", "applied", "applied", "applied", "rejected:unknown_unit", "rejected:missing_unit", "applied")
	eq(t, 250.0, liters(zone(t, db, "zone_A")), "demand of zone_A")
	pressure := zoneFloat(t, db, "zone_A", state.Pressure)
	near(t, 300.0, pressure.Max, 1e-9, "max pressure")
	near(t, 250.0, pressure.Min, 1e-9, "min pressure")
	near(t, (300+250+300)/3.0, pressure.Mean(), 1e-9, "mean pressure")
	temperature := zoneFloat(t, db, "zone_A", state.Temperature)
	near(t, 22.0, temperature.Max, 1e-9, "max temperature")
	near(t, 20.0, temperature.Min, 1e-9, "min temperature")
	near(t, 21.0, temperature.Mean(), 1e-9, "mean temperature")
	near(t, 14.5*6.894757293168361, zoneFloat(t, db, "zone_B", state.Pressure).Mean(), 1e-9, "pressure of zone_B")
	s := db.Current()
	eq(t, 3.0, s.State.Value(phys(t, s, "X"), state.Status), "status of X")
	// A unit is trimmed; one that belongs to another field is refused.
	outcomes(t, ingest(t, db,
		engine.NewEvent("u14", "P", "demand", t0+1, 1, " L/min "),
		engine.NewEvent("u15", "P", "demand", t0+2, 1, "kPa"),
		engine.NewEvent("u16", "P", "status", t0+2, 1, "code"),
		engine.NewEvent("u17", "P", "status", t0+3, 1, "L/min")),
		"applied", "rejected:unknown_unit", "applied", "rejected:unknown_unit")
}

func TestInvalidEventsAreRefusedOneByOneWithAReason(t *testing.T) {
	db := plant(t, fixedClock())
	nan := math.NaN()
	// The Java test starts with a null element (not_an_event); a Go slice of events cannot
	// hold one.
	bad := []engine.SensorEvent{
		event("", "X", "demand", t0, 1.0, "L/min", ""),
		event(strings.Repeat("i", 201), "X", "demand", t0, 1.0, "L/min", ""),
		d("b1", "nobody", t0, 1),
		event("b2", "X", "flow", t0, 1.0, "L/min", ""),
		event("b3", "X", "demand", 0, 1.0, "L/min", ""),
		d("b4", "X", t0+3600_000+25*3600_000, 1),
		event("b5", "X", "demand", t0, 1.0, "L/min", "splendid"),
		event("b6", "X", "demand", t0, nan, "", "good"),
		event("b7", "X", "demand", t0, 1.0, "L/min", "missing"),
		d("b8", "X", t0, nan),
		d("b9", "X", t0, math.Inf(1)),
		d("b10", "X", t0, -0.5),
		d("b11", "X", t0, 2e12),
		event("b12", "X", "status", t0, 1.5, "code", ""),
		event("b13", "X", "status", t0, 256.0, "code", ""),
		engine.NewEvent("b14", "X", "pressure", t0, 1e10, "kPa"),
		d("ok", "X", t0, 12.5),
	}
	r := ingest(t, db, bad...)
	outcomes(t, r, "rejected:missing_event_id", "rejected:invalid_event_id", "rejected:unknown_asset", "rejected:unknown_field", "rejected:missing_event_time", "rejected:event_time_in_future", "rejected:unknown_quality", "rejected:missing_value", "rejected:value_with_missing_quality", "rejected:invalid_value", "rejected:invalid_value", "rejected:negative_demand", "rejected:out_of_range", "rejected:invalid_status", "rejected:invalid_status", "rejected:out_of_range", "applied")
	eq(t, 16, r.Rejected, "rejected")
	eq(t, int64(16), db.Stats().EventsRejected.Load(), "rejected in the stats")
	// The valid event of the batch is still committed.
	eq(t, 12.5, liters(zone(t, db, "zone_A")), "zone_A")
	_, err := db.Ingest([]engine.SensorEvent{})
	eq(t, "BAD_EVENT", code(t, err), "an empty batch")
	_, err = db.Ingest(nil)
	eq(t, "BAD_EVENT", code(t, err), "no batch")
	// A refused event id is not remembered: the corrected event may use it.
	outcomes(t, ingest(t, db, d("b10", "Y", t0, 3)), "applied")
	// An id of exactly the longest length is taken, counted in characters, not bytes.
	outcomes(t, ingest(t, db, d(strings.Repeat("é", 200), "Z", t0, 1), d(strings.Repeat("é", 201), "Z", t0+1, 1)), "applied", "rejected:invalid_event_id")
	// Demand of exactly the largest value is taken, one unit above it is not.
	outcomes(t, ingest(t, db, d("max", "P", t0, state.DemandMax), d("over", "P", t0+1, state.DemandMax+0.001)), "applied", "rejected:out_of_range")
}

func TestBatchSizeIsBounded(t *testing.T) {
	c := fixedClock()
	c.MaxEventsPerBatch = 3
	db := plant(t, c)
	_, err := db.Ingest([]engine.SensorEvent{d("1", "X", t0, 1), d("2", "X", t0, 1), d("3", "X", t0, 1), d("4", "X", t0, 1)})
	eq(t, "BATCH_TOO_LARGE", code(t, err), "four events")
	eq(t, "V0", db.Current().Token.Snapshot(), "snapshot")
}

func TestAnOlderReadingDoesNotOverwriteANewerOne(t *testing.T) {
	db := plant(t, fixedClock())
	ingest(t, db, d("n1", "X", t0+1000, 80))
	r := ingest(t, db, d("o1", "X", t0, 5), d("o2", "X", t0+1000, 6))
	outcomes(t, r, "superseded", "superseded")
	isTrue(t, !r.Committed, "nothing was applied")
	eq(t, "V1", db.Current().Token.Snapshot(), "snapshot")
	eq(t, 80.0, liters(zone(t, db, "zone_A")), "zone_A")
	// Different fields of one asset are independent.
	outcomes(t, ingest(t, db, engine.NewEvent("p1", "X", "pressure", t0, 300, "kPa")), "applied")
	// Within one batch a later, newer reading of the same value wins; a later, older one does not.
	same := ingest(t, db, d("s1", "Y", t0+10, 1), d("s2", "Y", t0+20, 2), d("s3", "Y", t0+15, 3))
	outcomes(t, same, "applied", "applied", "superseded")
	eq(t, 82.0, liters(zone(t, db, "zone_A")), "zone_A")
	// A superseded id is remembered all the same.
	outcomes(t, ingest(t, db, d("o1", "Z", t0+99, 1)), "duplicate")
}

func TestALateReadingBecomesACorrectionAndIsMarked(t *testing.T) {
	c := fixedClock()
	c.AllowedLatenessMillis = 60_000
	db := plant(t, c)
	ingest(t, db, d("a", "X", t0, 10), d("b", "Y", t0, 20))
	// The stream moves on by ten minutes; the watermark is now T0 + 9 min.
	ingest(t, db, d("c", "Z", t0+600_000, 30))
	eq(t, t0+540_000, db.Current().Watermark, "watermark")
	// A reading for Y from T0 + 2 min arrives now: newer than Y's value, older than the watermark.
	late := ingest(t, db, d("late", "Y", t0+120_000, 25))
	outcomes(t, late, "correction")
	isTrue(t, late.Committed, "committed")
	eq(t, 1, late.Corrections, "corrections")
	sum := zone(t, db, "zone_A")
	eq(t, 65.0, liters(sum), "zone_A")
	eq(t, "uncertain", sum.Quality(), "a sum that holds a late value must say so")
	eq(t, 1, sum.Unclean, "uncertain members")
	s := db.Current()
	isTrue(t, state.IsLate(s.State.Quality(phys(t, s, "Y"), state.Demand)), "the late bit")
	cs := db.Corrections()
	eq(t, 1, len(cs), "corrections")
	eq[any](t, "late", cs[0]["eventId"], "event id")
	eq[any](t, "Y", cs[0]["assetId"], "asset id")
	eq[any](t, "demand", cs[0]["field"], "field")
	eq[any](t, t0+120_000, cs[0]["eventTime"], "event time")
	eq[any](t, "V3", cs[0]["revisedVersion"], "revised version")
	eq(t, int64(1), db.Stats().EventsCorrection.Load(), "corrections in the stats")
	// A reading inside the allowed lateness is a normal one.
	outcomes(t, ingest(t, db, d("ontime", "X", t0+570_000, 11)), "applied")
	// The next on-time value for Y clears the mark.
	ingest(t, db, d("fresh", "Y", t0+600_000, 26))
	eq(t, "complete", zone(t, db, "zone_A").Quality(), "quality")
}

func TestReadingsOlderThanTheHorizonAreRefusedAndIdsAreForgottenAfterIt(t *testing.T) {
	c := fixedClock()
	c.AllowedLatenessMillis = 60_000
	c.DedupeHorizonMillis = 600_000
	c.Clock = func() int64 { return t0 + 48*3600_000 }
	db := plant(t, c)
	ingest(t, db, d("old", "X", t0, 10))
	ingest(t, db, d("new", "Y", t0+3600_000, 20))
	// Ten minutes is the horizon; an event from before it cannot be checked for duplicates.
	outcomes(t, ingest(t, db, d("ancient", "Z", t0+100, 1)), "rejected:too_old")
	// "old" has left the dedupe memory; reusing its id now is not a duplicate.
	outcomes(t, ingest(t, db, d("old", "Z", t0+3600_000, 5)), "applied")
	// "new" is still inside the horizon.
	outcomes(t, ingest(t, db, d("new", "Z", t0+3600_001, 5)), "duplicate")
	// The horizon evictions are not counted as evictions by the cap.
	eq(t, int64(0), db.Stats().DedupeEvicted.Load(), "evicted by the cap")

	bad := checkConfig()
	bad.DedupeHorizonMillis = 10
	if _, err := engine.Open(bad); err == nil {
		t.Fatal("a horizon below the allowed lateness was accepted")
	}
}

// The limits of the rules, each at the last value that is still taken and the first that is
// not. There is no Java test of this name; the outcomes are those the Java engine gives for
// the same events (as are those of the test after this one).
func TestTheLimitsOfTheIngestRulesAreExact(t *testing.T) {
	c := fixedClock()
	c.AllowedLatenessMillis = 60_000
	c.DedupeHorizonMillis = 600_000
	c.MaxFutureMillis = 5000
	db := plant(t, c)
	// Ahead of the clock: by exactly the tolerance is taken, one millisecond more is not.
	outcomes(t, ingest(t, db, d("f1", "P", hourAfter+5000, 1), d("f2", "P", hourAfter+5001, 1)), "applied", "rejected:event_time_in_future")
	// The newest event time is the clock, not the reading stamped ahead of it.
	eq(t, hourAfter-60_000, db.Current().Watermark, "watermark")
	// Late is what is older than the watermark; a reading of exactly the watermark is on time.
	outcomes(t, ingest(t, db, d("w1", "X", hourAfter-60_000, 1), d("w2", "Y", hourAfter-60_001, 1)), "applied", "correction")
	// Too old is what is older than the horizon; a reading of exactly the horizon is taken.
	outcomes(t, ingest(t, db, d("h1", "Z", hourAfter-600_000, 1), d("h2", "Z", hourAfter-600_001, 1)), "correction", "rejected:too_old")
	// The values: status 0..255, the other fields up to 1e9 either way.
	outcomes(t, ingest(t, db,
		engine.NewEvent("s1", "X", "status", hourAfter, 0, "code"),
		engine.NewEvent("s2", "Y", "status", hourAfter, 255, "code"),
		engine.NewEvent("s3", "Z", "status", hourAfter, 256, "code"),
		engine.NewEvent("s4", "Z", "status", hourAfter, -1, "code"),
		engine.NewEvent("p1", "X", "pressure", hourAfter, 1e9, "kPa"),
		engine.NewEvent("p2", "Y", "pressure", hourAfter, -1e9, "kPa"),
		engine.NewEvent("p3", "Z", "pressure", hourAfter, 1.0000001e9, "kPa"),
		engine.NewEvent("p4", "Z", "temperature", hourAfter, -1.0000001e9, "degC"),
		engine.NewEvent("p5", "Z", "pressure", hourAfter, 1e7+1, "bar"),
		d("d1", "Y", hourAfter+1, 0),
		d("d2", "X", hourAfter+1, math.Copysign(0, -1))),
		"applied", "applied", "rejected:invalid_status", "rejected:invalid_status", "applied", "applied", "rejected:out_of_range", "rejected:out_of_range", "rejected:out_of_range", "applied", "applied")
	eq(t, 0.0, demand(t, db, "Y"), "a demand of zero is a value")
	eq(t, int64(0), db.Current().State.DemandFixed(phys(t, db.Current(), "X")), "a demand of negative zero is zero")
}

// The cap on remembered ids forgets whole minutes of event time, oldest first, and never the
// newest one: the ids of the readings that are arriving now stay known.
func TestTheCapOnRememberedIdsNeverForgetsTheNewestMinute(t *testing.T) {
	c := fixedClock()
	c.MaxDedupeIds = 5
	db := plant(t, c)
	minute := (t0/60_000 + 1) * 60_000
	var batch []engine.SensorEvent
	for i := 0; i < 20; i++ {
		batch = append(batch, engine.NewEvent("one-"+string(rune('a'+i)), "X", "pressure", minute+int64(i), float64(i), "kPa"))
	}
	eq(t, 20, ingest(t, db, batch...).Applied, "applied")
	eq(t, int64(0), db.Stats().DedupeEvicted.Load(), "evicted")
	outcomes(t, ingest(t, db, engine.NewEvent("one-a", "Y", "pressure", minute, 1, "kPa"), engine.NewEvent("one-t", "Y", "pressure", minute, 1, "kPa")), "duplicate", "duplicate")
	// With a reading of the next minute the older minute goes, all of it.
	outcomes(t, ingest(t, db, engine.NewEvent("two-a", "Y", "pressure", minute+60_000, 1, "kPa")), "applied")
	eq(t, int64(20), db.Stats().DedupeEvicted.Load(), "evicted")
	outcomes(t, ingest(t, db, engine.NewEvent("two-a", "Z", "pressure", minute+60_001, 1, "kPa"), engine.NewEvent("one-a", "Z", "pressure", minute+60_002, 2, "kPa")), "duplicate", "applied")
}
