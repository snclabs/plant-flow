package engine_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/state"
)

// The tests of EngineRegressionTest.java: defects found by review of the engine, each kept from
// coming back. Where the Java test reads through db.queries(), the same fact is read from the
// snapshot; the query-level form is ported with the query side.

// -------------------------------------------- reads during a layout switch ---

func TestTheCurrentVersionStaysReadableByItsNumberWhileALayoutIsPublished(t *testing.T) {
	for _, retention := range []int{64, 1} {
		c := fixedClock()
		c.BlockNodes = 512
		c.Retention = retention
		db := open(t, c)
		apply(t, db, chain(40_000*scale())...)
		ingest(t, db, d("e1", "a0", t0, 1))
		// The same data version is also held under an older topology version.
		apply(t, db, model.SetLinkOpen("l5", false))
		eq(t, int64(1), db.Current().Token.DataVersion, "data version")
		eq(t, int64(2), db.Current().Token.TopologyVersion, "topology version")
		var stop atomic.Bool
		var failure atomic.Pointer[string]
		var reads atomic.Int64
		fail := func(msg string) { failure.CompareAndSwap(nil, &msg) }
		done := make(chan struct{})
		go func() {
			defer close(done)
			one := int64(1)
			for !stop.Load() && failure.Load() == nil {
				p, err := db.Pin(&one)
				if err != nil {
					fail(err.Error())
				} else {
					if tok := p.Snapshot.Token; tok.TopologyVersion != 2 || tok.DataVersion != 1 {
						fail("AS OF VERSION 1 answered with " + tok.String())
					}
					if len(db.Versions()) == 0 {
						fail("no version was listed")
					}
					p.Close()
				}
				reads.Add(1)
			}
		}()
		ps := []layout.Policy{layout.BFS, layout.DFS, layout.RCM, layout.ZoneBlocks}
		for i := 0; (i < 16 || reads.Load() <= 100) && failure.Load() == nil; i++ {
			rep, err := db.SwitchLayout(ps[i%len(ps)])
			if err != nil {
				t.Fatal(err)
			}
			eq[any](t, true, rep["published"], "published")
		}
		stop.Store(true)
		<-done
		if msg := failure.Load(); msg != nil {
			t.Fatalf("retention %d, after %d reads: %s", retention, reads.Load(), *msg)
		}
		isTrue(t, reads.Load() > 100, "the reader made no progress")
		closeDB(t, db)
	}
}

func TestPastLayoutEpochsAreForgotten(t *testing.T) {
	db := plant(t, fixedClock())
	ps := []layout.Policy{layout.BFS, layout.DFS, layout.RCM}
	for i := 0; i < 2000; i++ {
		if _, err := db.SwitchLayout(ps[i%len(ps)]); err != nil {
			t.Fatal(err)
		}
		if i%500 == 0 {
			ingest(t, db, d("e"+strconv.Itoa(i), "X", t0+int64(i), 1))
		}
	}
	isTrue(t, len(db.Epochs()) <= 64, len(db.Epochs()), " epoch records are held")
	isTrue(t, db.Stats().EpochsReclaimed.Load() >= 1900, "reclaimed: ", db.Stats().EpochsReclaimed.Load())
	// A pin taken on an old version keeps its epoch alive and usable.
	one := int64(1)
	old, err := db.Pin(&one)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	for i := 0; i < 100; i++ {
		if _, err := db.SwitchLayout(ps[i%len(ps)]); err != nil {
			t.Fatal(err)
		}
		ingest(t, db, d("x"+strconv.Itoa(i), "Y", t0+10_000+int64(i), float64(i)))
	}
	eq(t, int64(1), old.Snapshot.Token.DataVersion, "the pinned version")
	pinned := epochState(db, old.Snapshot.Token.Layout())
	isTrue(t, pinned != "" && !strings.HasPrefix(pinned, "reclaimed"), "the pinned epoch was given up: ", pinned)
	if err := consistent(old.Snapshot); err != nil {
		t.Fatal(err)
	}
}

func TestPinsAndReclamationRaceWithoutAPinOnAReclaimedEpoch(t *testing.T) {
	db := plant(t, fixedClock())
	ingest(t, db, d("e1", "X", t0, 1))
	var stop atomic.Bool
	var failure atomic.Pointer[string]
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() && failure.Load() == nil {
				p, err := db.Pin(nil)
				if err != nil {
					msg := err.Error()
					failure.CompareAndSwap(nil, &msg)
					return
				}
				epoch := p.Snapshot.Token.Layout()
				for _, e := range db.Epochs() {
					if e["epoch"] == epoch && e["state"] == "reclaimed" {
						msg := "a pinned epoch " + epoch + " is marked reclaimed"
						failure.CompareAndSwap(nil, &msg)
					}
				}
				p.Close()
			}
		}()
	}
	ps := []layout.Policy{layout.BFS, layout.DFS, layout.RCM}
	for i := 0; i < 3000*scale() && failure.Load() == nil; i++ {
		if _, err := db.SwitchLayout(ps[i%len(ps)]); err != nil {
			t.Fatal(err)
		}
	}
	stop.Store(true)
	wg.Wait()
	if msg := failure.Load(); msg != nil {
		t.Fatal(*msg)
	}
	for _, e := range db.Epochs() {
		isTrue(t, e["pins"].(int64) == 0, "a pin is left on ", e)
	}
}

// --------------------------------------------------------------- event time ---

func TestAReadingStampedAheadOfTheClockIsRefusedAndHarmsNobody(t *testing.T) {
	c := fixedClock()
	db := plant(t, c)
	now := hourAfter
	// A sensor whose clock is nine hours ahead (local time sent as UTC).
	outcomes(t, ingest(t, db, d("skew", "P", now+9*3600_000, 5)), "rejected:event_time_in_future")
	// One that is ahead by less than the tolerance is taken, for its own asset...
	outcomes(t, ingest(t, db, d("ahead", "P", now+4*60_000, 5)), "applied")
	// ...and does not make the correctly stamped readings of the others late.
	b := ingest(t, db, d("e1", "X", now, 100), d("e2", "Y", now, 50), d("e3", "Z", now-60_000, 40))
	outcomes(t, b, "applied", "applied", "applied")
	eq(t, "complete", zone(t, db, "zone_A").Quality(), "quality")
	eq(t, now-c.AllowedLatenessMillis, db.Current().Watermark, "the watermark never runs ahead of the clock")
	eq(t, 0, len(db.Corrections()), "corrections")
}

func TestTheToleranceForClocksThatRunAheadIsConfigurable(t *testing.T) {
	c := fixedClock()
	c.MaxFutureMillis = 24 * 3600_000
	c.DedupeHorizonMillis = 3600_000
	db := plant(t, c)
	now := hourAfter
	outcomes(t, ingest(t, db, d("skew", "P", now+9*3600_000, 5)), "applied")
	// Even then the others are neither late nor too old.
	outcomes(t, ingest(t, db, d("e1", "X", now, 100)), "applied")
	got := ingest(t, db, d("e2", "Y", now-30*60_000, 100)).Outcomes[0]
	isTrue(t, got == "applied" || got == "correction", "a reading of half an hour ago: ", got)

	bad := fixedClock()
	bad.MaxFutureMillis = -1
	if _, err := engine.Open(bad); err == nil {
		t.Fatal("a negative tolerance was accepted")
	}
}

func TestAReadingReplacesTheStoredOneOnlyIfItsEventTimeIsNewer(t *testing.T) {
	db := plant(t, fixedClock())
	ingest(t, db, d("e1", "X", t0, 100))
	// The documented rule: the same sample time under another id does not replace the value.
	outcomes(t, ingest(t, db, d("e1-rev2", "X", t0, 90)), "superseded")
	outcomes(t, ingest(t, db, d("e1-rev3", "X", t0+1, 90)), "applied")
	// Of two readings with the same time in one batch the first is the one that counts.
	outcomes(t, ingest(t, db, d("a", "Y", t0, 1), d("b", "Y", t0, 2)), "applied", "superseded")
	eq(t, 1.0, demand(t, db, "Y"), "Y")
}

// ------------------------------------------------------------ dedupe memory ---

func TestTheMemoryOfEventIdsIsBounded(t *testing.T) {
	c := fixedClock()
	c.MaxDedupeIds = 1000
	db := plant(t, c)
	assets := []string{"X", "Y", "Z", "P"}
	n := 0
	// Twenty minutes of event time, far inside the 24 hour horizon.
	for b := 0; b < 20; b++ {
		batch := make([]engine.SensorEvent, 0, 500)
		for i := 0; i < 500; i, n = i+1, n+1 {
			batch = append(batch, engine.NewEvent("id-"+strconv.Itoa(n), assets[n%4], "pressure", t0+int64(n)*120, 1.0+float64(n), "kPa"))
		}
		eq(t, 500, ingest(t, db, batch...).Applied, "applied")
	}
	evicted := db.Stats().DedupeEvicted.Load()
	isTrue(t, evicted >= 8000, "evicted ", evicted)
	eq[any](t, evicted, db.Describe()["stats"].(map[string]any)["dedupeEvicted"], "evicted in the description")
	// A recent id is still known.
	outcomes(t, ingest(t, db, engine.NewEvent("id-"+strconv.Itoa(n-1), "P", "pressure", t0+int64(n-1)*120, 0.0, "kPa")), "duplicate")
	// A forgotten one is no longer called a duplicate, but its reading cannot be applied
	// twice: it is not newer than what is stored.
	before := zoneFloat(t, db, "zone_A", state.Pressure).Max
	outcomes(t, ingest(t, db, engine.NewEvent("id-0", "X", "pressure", t0, 123456.0, "kPa")), "superseded")
	eq(t, before, zoneFloat(t, db, "zone_A", state.Pressure).Max, "max pressure")

	bad := fixedClock()
	bad.MaxDedupeIds = 0
	if _, err := engine.Open(bad); err == nil {
		t.Fatal("a dedupe memory of no ids was accepted")
	}
}

func TestACheckpointHoldsNoMoreIdsThanTheBound(t *testing.T) {
	dir := t.TempDir()
	c := fixedClock()
	c.Dir = dir
	c.MaxDedupeIds = 200
	db := plant(t, c)
	for n := 0; n < 5000; n++ {
		ingest(t, db, engine.NewEvent("id-"+strconv.Itoa(n), "X", "pressure", t0+int64(n)*500, 1.0, "kPa"))
	}
	mustCheckpoint(t, db)
	closeDB(t, db)
	size := int64(0)
	for _, name := range names(t, dir) {
		if strings.HasSuffix(name, ".ckpt") {
			info, err := os.Stat(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			size = max(size, info.Size())
		}
	}
	isTrue(t, size > 0 && size < 40_000, "the checkpoint of five assets is ", size, " bytes")
	db = open(t, c)
	outcomes(t, ingest(t, db, engine.NewEvent("id-4999", "X", "pressure", t0+4999*500, 1.0, "kPa")), "duplicate")
}

// ---------------------------------------------------------------- overflow ---

func TestNoSumOfAcceptedReadingsCanOverflow(t *testing.T) {
	c := fixedClock()
	c.BlockNodes = 512
	n := 9300
	db := open(t, c)
	apply(t, db, chain(n)...)
	events := make([]engine.SensorEvent, 0, n)
	for i := 0; i < n; i++ {
		events = append(events, d("e"+strconv.Itoa(i), "a"+strconv.Itoa(i), t0, state.DemandMax))
	}
	// What used to wrap the sum is no longer accepted at all...
	outcomes(t, ingest(t, db, d("huge", "a0", t0, 1e12)), "rejected:out_of_range")
	// ...and the largest value that is, in every asset, adds up exactly.
	eq(t, n, ingest(t, db, events...).Applied, "applied")
	s := db.Current()
	eq(t, float64(n)*state.DemandMax, liters(zone(t, db, "z")), "the zone")
	sub, ok := engine.SubtreeFromIndex(db, s, phys(t, s, "S"))
	isTrue(t, ok, "the subtree index does not answer")
	eq(t, float64(n)*state.DemandMax, liters(sub), "the subtree of S")
	eq(t, subtreeScan(t, s, "S"), sub, "index and scan")
	eq(t, int64(0), db.Stats().IncrementalMismatch.Load(), "incremental mismatches")
	// The bound holds for the largest network the engine can index.
	isTrue(t, state.ToFixed(state.DemandMax) <= (1<<63-1)/(1<<31), "the largest demand is too large")
}

// -------------------------------------------------------- malformed input ---

func TestAFieldOfTheWrongTypeIsRefusedNotStoredAsMissing(t *testing.T) {
	db := plant(t, fixedClock())
	ingest(t, db, d("e1", "X", t0, 100), d("e2", "Y", t0, 50), d("e3", "Z", t0, 40))
	body := func(extra string) []byte {
		return []byte(`{"eventId":"e4","assetId":"X","field":"demand","unit":"L/min"` + extra + `}`)
	}
	now := strconv.FormatInt(t0+1, 10)
	for _, wrong := range []string{`"120.5"`, `true`, `[1]`, `{"v":1}`} {
		_, err := engine.EventFromJSON(body(`,"eventTime":` + now + `,"value":` + wrong))
		eq(t, "BAD_JSON", code(t, err), "value ", wrong)
		eq(t, "'value' must be a number", err.Error(), "value ", wrong)
	}
	_, err := engine.EventFromJSON(body(`,"eventTime":` + now + `,"value":120.5,"quality":3`))
	eq(t, "BAD_JSON", code(t, err), "quality 3")
	eq(t, "'quality' must be a string", err.Error(), "quality 3")
	_, err = engine.EventFromJSON(body(`,"eventTime":"now","value":120.5`))
	eq(t, "BAD_JSON", code(t, err), "eventTime now")
	eq(t, "'eventTime' must be a whole number", err.Error(), "eventTime now")
	sum := zone(t, db, "zone_A")
	eq(t, 190.0, liters(sum), "zone_A")
	eq(t, "complete", sum.Quality(), "quality")

	_, err = model.OpFromJSON([]byte(`{"op":"add_asset","id":"n1","kind":"equipment","zone":5}`))
	var refused *model.Error
	if !errors.As(err, &refused) || refused.Code != "BAD_JSON" {
		t.Fatalf("a zone that is a number: %v", err)
	}
}

func TestSettingsThatWouldBreakACommitAreRefusedWhenTheDatabaseIsOpened(t *testing.T) {
	for i, wrong := range []func(c *engine.Config){
		func(c *engine.Config) { c.MaxCorrections = -1 },
		func(c *engine.Config) { c.MaxEventsPerBatch = 0 },
		func(c *engine.Config) { c.VerifyEvery = -1 },
		func(c *engine.Config) { c.CheckpointEveryRecords = -1 },
		func(c *engine.Config) { c.CheckpointEveryBytes = -1 },
		func(c *engine.Config) { c.WalSegmentBytes = 0 },
		func(c *engine.Config) { c.MaxTileBytes = 0 },
		func(c *engine.Config) { c.DenseMinLanes = 0 },
		func(c *engine.Config) { c.Clock = nil },
		func(c *engine.Config) { c.Retention = 0 },
		func(c *engine.Config) { c.BlockNodes = 12 },
	} {
		c := fixedClock()
		wrong(c)
		if db, err := engine.Open(c); err == nil {
			_ = db.Close()
			t.Fatalf("setting %d was accepted", i)
		}
	}
}

func TestALateReadingWithNoRoomForCorrectionsIsStillCommittedInStep(t *testing.T) {
	c := fixedClock()
	c.Dir = t.TempDir()
	c.MaxCorrections = 0
	db := plant(t, c)
	ingest(t, db, d("e1", "P", hourAfter, 1))
	outcomes(t, ingest(t, db, d("late", "X", t0, 100)), "correction")
	eq(t, 1, zone(t, db, "zone_A").Usable, "usable")
	outcomes(t, ingest(t, db, d("late", "X", t0, 100)), "duplicate")
	eq(t, 0, len(db.Corrections()), "corrections")
	closeDB(t, db)
	db = open(t, c)
	eq(t, 1, zone(t, db, "zone_A").Usable, "usable after the restart")
}

// ----------------------------------------------------------- topology ---

func TestAnAssetRemovedAndAddedAgainStartsWithoutReadingsHoweverTheChangeIsBatched(t *testing.T) {
	c := fixedClock()
	c.Dir = t.TempDir()
	db := plant(t, c)
	ingest(t, db, d("e1", "X", t0+5000, 100), d("e2", "Y", t0, 7))
	apply(t, db, model.RemoveLink("sx"), model.RemoveAsset("X"), model.AddAsset("X", model.Junction, "zone_A", 0), model.AddLink("sx", "S", "X", false, true, 10))
	sum := zone(t, db, "zone_A")
	eq(t, 7.0, liters(sum), "the new X has no reading yet")
	eq(t, 2, sum.Missing(), "missing")
	// Its first reading is not held back by the event time of the asset it replaced.
	outcomes(t, ingest(t, db, d("e3", "X", t0+1000, 5)), "applied")
	closeDB(t, db)
	// The same after a restart: the log says the same thing.
	db = open(t, c)
	eq(t, 12.0, liters(zone(t, db, "zone_A")), "zone_A after the restart")
	// And after a restart from a checkpoint, which holds the event times by asset.
	mustCheckpoint(t, db)
	closeDB(t, db)
	db = open(t, c)
	eq(t, 12.0, liters(zone(t, db, "zone_A")), "zone_A from the checkpoint")
	outcomes(t, ingest(t, db, d("e4", "X", t0+900, 1), d("e5", "X", t0+1001, 2)), "superseded", "applied")
}

func TestABatchThatChangesNothingInTheEndIsNotAVersion(t *testing.T) {
	c := fixedClock()
	c.Dir = t.TempDir()
	db := plant(t, c)
	before := db.Current().Token
	for _, ops := range [][]model.Op{
		{model.SetLinkOpen("sx", false), model.SetLinkOpen("sx", true)},
		{model.SetAssetZone("X", "zone_B"), model.SetAssetZone("X", "zone_A")},
		{model.SetSupplyHead("S", 300), model.SetSupplyHead("S", 400)},
		{model.SetLinkConductance("sx", 99), model.SetLinkConductance("sx", 10)},
	} {
		eq[any](t, false, apply(t, db, ops...)["changed"], "changed")
	}
	eq(t, before, db.Current().Token, "the versions")
	// A change that stays is one.
	eq[any](t, true, apply(t, db, model.SetLinkOpen("sx", false), model.SetLinkOpen("sy", false), model.SetLinkOpen("sx", true))["changed"], "changed")
	s := db.Current()
	eq(t, "T2", s.Token.Topology(), "topology")
	eq(t, 1, len(reach(t, s, "Y", kernel.Any)), "Y")
	eq(t, 4, len(reach(t, s, "X", kernel.Any)), "X")
	closeDB(t, db)
	// Nothing was logged for the changes that changed nothing.
	db = open(t, c)
	eq(t, "T2", db.Current().Token.Topology(), "topology after the restart")
	eq[any](t, int64(2), recovery(t, db)["replayedRecords"], "replayed records")
}

// ------------------------------------------------------------- integrity ---

func TestAnExceptionAfterTheLogWasWrittenStopsTheDatabaseInsteadOfLettingItDrift(t *testing.T) {
	c := fixedClock()
	c.Dir = t.TempDir()
	db := plant(t, c)
	ingest(t, db, d("e1", "X", t0, 100))
	h := health(db)
	eq[any](t, true, h["acceptingCommits"], "accepting commits")
	isTrue(t, h["stopped"] == nil && h["lastIntegrityEvent"] == nil && h["logFailure"] == nil && h["lastCheckpointError"] == nil, "health: ", h)
	eq[any](t, int64(0), db.Describe()["stats"].(map[string]any)["checkpointFailures"], "checkpoint failures")

	// Something fails after the record of a commit was appended to the log.
	engine.SetAfterAppend(db, func() { panic("injected failure") })
	before := db.Current()
	_, err := db.Ingest([]engine.SensorEvent{d("e2", "Y", t0, 50)})
	eq(t, "STOPPED", code(t, err), "the commit that failed")
	var stopped *engine.Error
	errors.As(err, &stopped)
	eq(t, 503, stopped.Status, "status")
	isTrue(t, strings.Contains(err.Error(), "injected failure") && strings.Contains(err.Error(), "restart"), err)
	engine.SetAfterAppend(db, nil)
	// Memory may differ from the log now: no further commit is accepted, of any kind.
	isTrue(t, db.Current() == before, "the failed commit was published")
	_, err = db.Ingest([]engine.SensorEvent{d("e3", "Z", t0, 40)})
	eq(t, "STOPPED", code(t, err), "a later batch")
	_, err = db.ApplyTopology([]model.Op{model.SetLinkOpen("sx", false)})
	eq(t, "STOPPED", code(t, err), "a later topology change")
	_, err = db.Checkpoint()
	eq(t, "STOPPED", code(t, err), "a later checkpoint")
	h = health(db)
	eq[any](t, false, h["acceptingCommits"], "accepting commits")
	isTrue(t, h["stopped"] != nil && strings.Contains(h["stopped"].(string), "injected failure"), "stopped: ", h["stopped"])
	// Reads go on.
	eq(t, 100.0, liters(zone(t, db, "zone_A")), "zone_A")
	closeDB(t, db)
	// A restart recovers from the log, which holds the commit that could not be applied.
	db = open(t, c)
	eq(t, 150.0, liters(zone(t, db, "zone_A")), "zone_A after the restart")
	eq[any](t, true, health(db)["acceptingCommits"], "accepting commits after the restart")
	outcomes(t, ingest(t, db, d("e2", "Y", t0+1, 1), d("e3", "Z", t0, 40)), "duplicate", "applied")
	closeDB(t, db)

	// The same for a topology change.
	db = open(t, c)
	engine.SetAfterAppend(db, func() { panic(errors.New("injected failure")) })
	_, err = db.ApplyTopology([]model.Op{model.SetLinkOpen("sx", false)})
	eq(t, "STOPPED", code(t, err), "the topology change that failed")
	eq(t, "T1", db.Current().Token.Topology(), "topology")
	closeDB(t, db)
	db = open(t, c)
	eq(t, "T2", db.Current().Token.Topology(), "topology after the restart")
	closeDB(t, db)

	// After close nothing is accepted, and the refusal says so.
	closed := plant(t, fixedClock())
	closeDB(t, closed)
	closeDB(t, closed)
	_, err = closed.Ingest([]engine.SensorEvent{d("e", "X", t0, 1)})
	eq(t, "CLOSED", code(t, err), "ingest after close")
	eq[any](t, false, health(closed)["acceptingCommits"], "accepting commits after close")
}

// A mismatch of an incrementally kept zone sum is repaired in full and shown under health.
func TestAMismatchOfAnIncrementalSumRebuildsEverythingDerivedByIncrements(t *testing.T) {
	db := open(t, fixedClock())
	apply(t, db, chain(20)...)
	apply(t, db, model.AddAsset("other", model.Equipment, "y", 0))
	ingest(t, db, d("e1", "a3", t0, 10), d("e2", "a7", t0, 20), d("e3", "other", t0, 5))
	verify(t, db)
	// Both zone sums are wrong; the next commit touches one of the two zones only.
	s := db.Current()
	engine.CorruptZoneSum(db, s.Topology.Zone("z"), 123)
	engine.CorruptZoneSum(db, s.Topology.Zone("y"), -4)
	eq(t, int64(30_123), db.Current().ZoneDemand[s.Topology.Zone("z")].Sum, "the damaged sum")
	rep := ingest(t, db, d("e4", "a5", t0, 1))
	isTrue(t, rep.Committed, "committed")
	eq(t, int64(1), db.Stats().IncrementalMismatch.Load(), "mismatches")
	// Every zone was recomputed, not only the one that was caught.
	eq(t, 31.0, liters(zone(t, db, "z")), "z")
	eq(t, 5.0, liters(zone(t, db, "y")), "y")
	s = db.Current()
	sub, ok := engine.SubtreeFromIndex(db, s, phys(t, s, "a4"))
	isTrue(t, ok, "the subtree index does not answer")
	eq(t, subtreeScan(t, s, "a4"), sub, "the subtree index after the rebuild")
	event, _ := health(db)["lastIntegrityEvent"].(string)
	isTrue(t, strings.Contains(event, "data version 2") && strings.Contains(event, "rebuilt"), "integrity event: ", event)
	eq[any](t, int64(1), db.Describe()["stats"].(map[string]any)["incrementalMismatch"], "mismatches in the description")
	// The database goes on; later commits are right again.
	ingest(t, db, d("e5", "a3", t0+1, 0))
	eq(t, 21.0, liters(zone(t, db, "z")), "z")
	eq(t, int64(1), db.Stats().IncrementalMismatch.Load(), "mismatches")
}

// In Java the reader runs subtree_sum through the query side; here it asks the subtree index.
func TestReadersOfTheSubtreeIndexAndOfCorrectionsDoNotWaitForACommit(t *testing.T) {
	c := fixedClock()
	c.BlockNodes = 512
	db := open(t, c)
	apply(t, db, chain(30_000)...)
	ingest(t, db, d("e1", "a0", hourAfter, 1))
	ingest(t, db, d("late", "a1", t0, 1))
	eq(t, 1, len(db.Corrections()), "corrections")
	var stop atomic.Bool
	var worst atomic.Int64
	var failure atomic.Pointer[string]
	var answered atomic.Int64
	done := make(chan struct{})
	go func() {
		defer close(done)
		for !stop.Load() {
			start := time.Now()
			if len(db.Corrections()) != 1 {
				msg := "the corrections changed"
				failure.CompareAndSwap(nil, &msg)
			}
			s := db.Current()
			p := s.Layout.Phys[s.Topology.Slot("a100")]
			if agg, ok := engine.SubtreeFromIndex(db, s, p); ok {
				answered.Add(1)
				if agg.Members != 30_000-100 || agg.Sum != 0 {
					msg := fmt.Sprintf("the subtree of a100 is %+v", agg)
					failure.CompareAndSwap(nil, &msg)
				}
			}
			if took := time.Since(start).Nanoseconds(); took > worst.Load() {
				worst.Store(took)
			}
		}
	}()
	for i := 0; i < 40; i++ {
		apply(t, db, model.SetLinkOpen("l"+strconv.Itoa(i+10), i%2 == 1))
		policy := layout.DFS
		if i%2 == 0 {
			policy = layout.BFS
		}
		if _, err := db.SwitchLayout(policy); err != nil {
			t.Fatal(err)
		}
	}
	stop.Store(true)
	<-done
	if msg := failure.Load(); msg != nil {
		t.Fatal(*msg)
	}
	s := db.Current()
	_, ok := engine.SubtreeFromIndex(db, s, phys(t, s, "a100"))
	isTrue(t, ok, "the subtree index does not answer for the latest version")
	isTrue(t, worst.Load() <= 5_000_000_000, "a read waited ", worst.Load()/1_000_000, " ms")
}
