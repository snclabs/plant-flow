package engine_test

import (
	"math/rand"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
)

// The tests of LayoutSwitchTest.java, as far as they do not need the query side or the oracle.
//
// everyLayoutGivesTheSameAnswers and aLayoutBuiltWhileCommitsContinueCatchesUpBeforeItIsPublished
// compare every query with the oracle; they are ported with the query side and the test kit.
// Until then the two tests that follow them here check the same switches at the level of the
// data: a second database that gets the same commits and never changes its layout must hold
// the same values by asset id.

func TestEveryLayoutHoldsTheSameData(t *testing.T) {
	r := rand.New(rand.NewSource(61))
	for round := 0; round < 10*scale(); round++ {
		c := checkConfig()
		c.BlockNodes = 1 << r.Intn(6)
		db := open(t, c)
		twin := open(t, checkConfig())
		ops := randomNet(r, 40+r.Intn(120), 5, round%2 == 0)
		apply(t, db, ops...)
		apply(t, twin, ops...)
		time := t0
		for _, p := range policies() {
			time += 10_000
			events := randomEvents(r, db, "r"+strconv.Itoa(round)+p.String()+"_", time, 40)
			ingest(t, db, events...)
			ingest(t, twin, events...)
			before := db.Current().Token
			rep, err := db.SwitchLayout(p)
			if err != nil {
				t.Fatal(err)
			}
			eq[any](t, true, rep["published"], "published")
			eq[any](t, p.Label(), rep["policy"], "policy")
			eq[any](t, before.Layout(), rep["previous"], "previous")
			eq[any](t, db.Current().Token.Layout(), rep["layout"], "layout")
			isTrue(t, before.Layout() != db.Current().Token.Layout(), "the epoch did not change")
			eq(t, p, db.Current().Layout.Policy, "policy of the layout")
			eq(t, p, db.ActivePolicy(), "active policy")
			// Same data under a new epoch: versions unchanged, every value unchanged.
			isTrue(t, before.SameData(db.Current().Token), "a layout switch changed a version")
			sameData(t, twin, db, "round ", round, " policy ", p)
			verify(t, db)
		}
		eq(t, int64(len(policies())), db.Stats().LayoutSwitches.Load(), "layout switches")
		closeDB(t, db)
		closeDB(t, twin)
	}
}

func TestALayoutBuiltWhileCommitsContinueIsBroughtUpToDateBeforeItIsPublished(t *testing.T) {
	r := rand.New(rand.NewSource(62))
	db := open(t, checkConfig())
	twin := open(t, checkConfig())
	both := func(events []engine.SensorEvent) {
		t.Helper()
		ingest(t, db, events...)
		ingest(t, twin, events...)
	}
	ops := randomNet(r, 150, 5, false)
	apply(t, db, ops...)
	apply(t, twin, ops...)
	both(randomEvents(r, db, "a", t0, 80))
	base := db.BeginLayoutChange()
	func() {
		defer db.EndLayoutChange()
		cand, err := db.BuildCandidate(base, layout.RCM)
		if err != nil {
			t.Fatal(err)
		}
		// The candidate holds the base data, in another layout, and is not published.
		eq(t, dump(t, base), dump(t, cand.Snapshot), "the candidate")
		isTrue(t, cand.Snapshot.Layout != base.Layout && cand.Base == base && cand.Layout.Policy == layout.RCM, "the candidate")
		isTrue(t, db.Current() == base, "building a candidate published something")
		// Sensor commits are not held up by the build ...
		for i := 0; i < 5; i++ {
			both(randomEvents(r, db, "b"+strconv.Itoa(i)+"_", t0+100_000+int64(i)*1000, 30))
		}
		eq(t, "V6", db.Current().Token.Snapshot(), "snapshot")
		// ... and the candidate, built from V1, is brought to V6 when it is published.
		ok, err := db.PublishCandidate(cand)
		if err != nil || !ok {
			t.Fatalf("publish: %v %v", ok, err)
		}
	}()
	eq(t, layout.RCM, db.Current().Layout.Policy, "policy")
	eq(t, "V6", db.Current().Token.Snapshot(), "snapshot")
	sameData(t, twin, db, "after the switch")
	verify(t, db)
	// Later commits go on in the new layout.
	both(randomEvents(r, db, "c", t0+200_000, 50))
	sameData(t, twin, db, "after a later commit")
	verify(t, db)
}

func TestATopologyChangeDuringTheBuildCancelsTheSwitch(t *testing.T) {
	db := plant(t, checkConfig())
	base := db.BeginLayoutChange()
	func() {
		defer db.EndLayoutChange()
		cand, err := db.BuildCandidate(base, layout.RCM)
		if err != nil {
			t.Fatal(err)
		}
		apply(t, db, model.SetLinkOpen("sx", false))
		ok, err := db.PublishCandidate(cand)
		isTrue(t, !ok && err == nil, "a candidate for an older topology was published")
	}()
	eq(t, layout.DFS, db.Current().Layout.Policy, "policy")
	eq(t, int64(1), db.Stats().LayoutSwitchAborts.Load(), "aborts")
	// A candidate of an earlier change, with a commit in between that nobody tracked for it,
	// is not accepted by a later change either.
	b1 := db.BeginLayoutChange()
	stale, err := db.BuildCandidate(b1, layout.BFS)
	db.EndLayoutChange()
	if err != nil {
		t.Fatal(err)
	}
	ingest(t, db, engine.NewEvent("between", "X", "demand", t0, 1, "L/min"))
	db.BeginLayoutChange()
	ok, err := db.PublishCandidate(stale)
	db.EndLayoutChange()
	isTrue(t, !ok && err == nil, "a stale candidate was published")
	// Nor is one published outside a layout change.
	ok, err = db.PublishCandidate(stale)
	isTrue(t, !ok && err == nil, "a candidate was published outside a layout change")
	eq(t, layout.DFS, db.Current().Layout.Policy, "policy")
	eq(t, layout.DFS, db.ActivePolicy(), "active policy")
}

func TestAnOldEpochServesItsReadersAndIsReclaimedAfterTheLastOne(t *testing.T) {
	c := checkConfig()
	c.Retention = 1
	db := plant(t, c)
	ingest(t, db, engine.NewEvent("1", "X", "demand", t0, 100, "L/min"))
	e17 := db.Current().Token.Layout()
	reader, err := db.Pin(nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "active/1", epochState(db, e17), "the pinned epoch")
	if _, err := db.SwitchLayout(layout.Random); err != nil {
		t.Fatal(err)
	}
	e18 := db.Current().Token.Layout()
	// New readers get the new epoch; the old reader keeps a complete, unchanged view.
	eq(t, "active/0", epochState(db, e18), "the new epoch")
	eq(t, "retired/1", epochState(db, e17), "the old epoch")
	ingest(t, db, engine.NewEvent("2", "X", "demand", t0+1, 7, "L/min"))
	old := reader.Snapshot
	eq(t, e17, old.Token.Layout(), "layout of the pinned snapshot")
	eq(t, int64(100_000), kernel.SumDemand(old.State, old.Layout.ZoneMembers[old.Topology.Zone("zone_A")]).Sum, "the pinned data")
	eq(t, 7.0, liters(zone(t, db, "zone_A")), "the latest data")
	reader.Close()
	reader.Close()
	eq(t, "reclaimed/0", epochState(db, e17), "the old epoch after its last reader")
	// Epochs of the empty start-up snapshot and of earlier topology versions are reclaimed too.
	reclaimed := 0
	for _, e := range db.Epochs() {
		if e["state"] == "reclaimed" {
			reclaimed++
		}
	}
	eq(t, int64(reclaimed), db.Stats().EpochsReclaimed.Load(), "reclaimed epochs")
	isTrue(t, reclaimed >= 2, "only ", reclaimed, " epochs were reclaimed")
}

// In Java the scenario is made with db.queries().fork and read with aggZoneScenario; here a
// scenario is registered the way fork does it and its base snapshot is read.
func TestRetainedVersionsAndScenariosKeepTheirEpochAlive(t *testing.T) {
	c := checkConfig()
	c.Retention = 3
	db := plant(t, c)
	ingest(t, db, engine.NewEvent("1", "X", "demand", t0, 100, "L/min"))
	e0 := db.Current().Token.Layout()
	plan, err := engine.ForkForTest(db, "plan", nil)
	if err != nil {
		t.Fatal(err)
	}
	eq[any](t, 1, db.Describe()["scenarios"], "scenarios")
	if _, err := db.SwitchLayout(layout.BFS); err != nil {
		t.Fatal(err)
	}
	ingest(t, db, engine.NewEvent("2", "X", "demand", t0+1, 1, "L/min"))
	ingest(t, db, engine.NewEvent("3", "X", "demand", t0+2, 2, "L/min"))
	ingest(t, db, engine.NewEvent("4", "X", "demand", t0+3, 3, "L/min"))
	// History no longer holds the old epoch, but the scenario still does.
	isTrue(t, strings.HasPrefix(epochState(db, e0), "retired"), "the epoch of the scenario is ", epochState(db, e0))
	eq(t, 100.0, liters(zoneOf(t, plan.Base, "zone_A")), "the base of the scenario")
	engine.DropForTest(db, plan)
	eq(t, "reclaimed/0", epochState(db, e0), "the epoch after the scenario was dropped")
	isTrue(t, engine.Dropped(plan), "the scenario is not marked dropped")
	eq[any](t, 0, db.Describe()["scenarios"], "scenarios")
	// Dropping it again changes nothing.
	engine.DropForTest(db, plan)
	eq(t, "reclaimed/0", epochState(db, e0), "the epoch after a second drop")
}

func TestCloseDropsAllScenarios(t *testing.T) {
	db := plant(t, checkConfig())
	a, err := engine.ForkForTest(db, "a", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := engine.ForkForTest(db, "b", nil)
	if err != nil {
		t.Fatal(err)
	}
	eq[any](t, 2, db.Describe()["scenarios"], "scenarios")
	closeDB(t, db)
	isTrue(t, engine.Dropped(a) && engine.Dropped(b), "a scenario outlived the database")
	eq[any](t, 0, db.Describe()["scenarios"], "scenarios")
	for _, e := range db.Epochs() {
		eq[any](t, int64(0), e["pins"], "a pin leaked on ", e)
	}
}

// In Java the readers also run agg_zone through the query side; that part is ported with it.
func TestReadersNeverSeeAHalfSwitchedState(t *testing.T) {
	r := rand.New(rand.NewSource(63))
	c := checkConfig()
	c.Retention = 8
	db := open(t, c)
	apply(t, db, randomNet(r, 400, 6, false)...)
	ingest(t, db, randomEvents(r, db, "init", t0, 300)...)
	var stop atomic.Bool
	var failure atomic.Pointer[string]
	var reads atomic.Int64
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				pin, err := db.Pin(nil)
				if err == nil {
					// Everything a reader sees belongs to one consistent snapshot.
					err = consistent(pin.Snapshot)
					pin.Close()
				}
				if err == nil {
					err = consistent(db.Current())
				}
				if err != nil {
					msg := err.Error()
					failure.CompareAndSwap(nil, &msg)
					return
				}
				reads.Add(1)
			}
		}()
	}
	ps := policies()
	for i := 0; i < 40*scale() && failure.Load() == nil; i++ {
		ingest(t, db, randomEvents(r, db, "w"+strconv.Itoa(i)+"_", t0+1000*int64(i+1), 40)...)
		if _, err := db.SwitchLayout(ps[i%len(ps)]); err != nil {
			t.Fatal(err)
		}
		if i%7 == 0 {
			links := db.Current().Topology.LinkIDs
			apply(t, db, model.SetLinkOpen(links[r.Intn(len(links))], r.Intn(2) == 0))
		}
	}
	// On a slow machine the writer may be done before the readers got far.
	for reads.Load() <= 100 && failure.Load() == nil {
		ingest(t, db, randomEvents(r, db, "more"+strconv.FormatInt(reads.Load(), 10)+"_", t0+1_000_000, 5)...)
	}
	stop.Store(true)
	wg.Wait()
	if msg := failure.Load(); msg != nil {
		t.Fatal(*msg)
	}
	isTrue(t, reads.Load() > 100, "readers made no progress: ", reads.Load())
	eq(t, int64(0), db.Stats().IncrementalMismatch.Load(), "incremental mismatches")
	for _, e := range db.Epochs() {
		eq[any](t, int64(0), e["pins"], "a pin leaked on ", e)
	}
}
