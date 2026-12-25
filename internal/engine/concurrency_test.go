package engine_test

import (
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/model"
)

// Tests of the engine core under concurrent use. They are not ports: the Java ConcurrencyTest
// needs the query side and the topology generator and is ported with them. These check the
// same properties at the level of the snapshot: one writer at a time, nothing lost or doubled,
// and readers that see whole snapshots only.

// together runs the bodies at the same time and waits for all of them.
func together(bodies ...func() error) error {
	start := make(chan struct{})
	errs := make(chan error, len(bodies))
	var wg sync.WaitGroup
	for _, body := range bodies {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := body(); err != nil {
				errs <- err
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	return <-errs
}

// Many writers commit at once. Every reading has an asset of its own, so the final state is
// known exactly, whatever order the commits took: nothing may be lost, doubled or mixed.
func TestWritersOnManyGoroutinesLoseNothingAndVersionsCountEveryCommit(t *testing.T) {
	const writers, perWriter = 8, 250
	c := checkConfig()
	c.Dir = filepath.Join(t.TempDir(), "w")
	c.BlockNodes = 32
	db := open(t, c)
	apply(t, db, chain(writers*perWriter)...)
	var bodies []func() error
	for w := 0; w < writers; w++ {
		bodies = append(bodies, func() error {
			for k := 0; k < perWriter; k += 5 {
				var batch []engine.SensorEvent
				for j := k; j < min(perWriter, k+5); j++ {
					e := w*perWriter + j
					batch = append(batch, engine.NewEvent("w"+strconv.Itoa(e), "a"+strconv.Itoa(e), "demand", t0+int64(e), float64(e%1000)+0.125, "L/min"))
				}
				rep, err := db.Ingest(batch)
				if err != nil {
					return err
				}
				if !rep.Committed || rep.Applied+rep.Corrections != len(batch) {
					return fmt.Errorf("writer %d: %v", w, rep.Outcomes)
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
	eq(t, expected, zone(t, db, "z").Sum, "the total")
	eq(t, writers*perWriter, zone(t, db, "z").Usable, "usable readings")
	commits := db.Stats().DataCommits.Load()
	eq(t, int64(writers*((perWriter+4)/5)), commits, "data commits")
	eq(t, "V"+strconv.FormatInt(commits, 10), db.Current().Token.Snapshot(), "snapshot")
	verify(t, db)
	want := dump(t, db.Current())
	closeDB(t, db)
	// The log holds the same commits: a restart gives the same data.
	db = open(t, c)
	eq(t, want, dump(t, db.Current()), "after the restart")
	eq(t, expected, zone(t, db, "z").Sum, "the total after the restart")
}

func TestADuplicateSentFromManyGoroutinesIsAppliedOnce(t *testing.T) {
	db := plant(t, fixedClock())
	var applied, duplicate atomic.Int64
	var bodies []func() error
	for g := 0; g < 12; g++ {
		bodies = append(bodies, func() error {
			rep, err := db.Ingest([]engine.SensorEvent{d("same", "X", t0, 42)})
			if err != nil {
				return err
			}
			applied.Add(int64(rep.Applied))
			duplicate.Add(int64(rep.Duplicates))
			return nil
		})
	}
	if err := together(bodies...); err != nil {
		t.Fatal(err)
	}
	eq(t, int64(1), applied.Load(), "applied")
	eq(t, int64(11), duplicate.Load(), "duplicates")
	eq(t, "V1", db.Current().Token.Snapshot(), "snapshot")
	eq(t, 42.0, liters(zone(t, db, "zone_A")), "zone_A")
}

// Readings, connection changes, layout changes, checkpoints and readers at the same time.
func TestEverythingAtOnceLeavesWholeSnapshotsAndALogThatSaysTheSame(t *testing.T) {
	c := checkConfig()
	c.Dir = filepath.Join(t.TempDir(), "all")
	c.Retention = 6
	c.CheckpointEveryRecords = 40
	c.AllowedLatenessMillis = 2000
	db := open(t, c)
	apply(t, db, randomNet(rand.New(rand.NewSource(81)), 300, 6, true)...)
	rounds := 60 * scale()
	var done atomic.Bool
	var reads atomic.Int64
	writer := func(seed int64) func() error {
		return func() error {
			r := rand.New(rand.NewSource(seed))
			for i := 0; i < rounds; i++ {
				events := randomEvents(r, db, fmt.Sprintf("w%d_%d_", seed, i), t0+int64(r.Intn(20_000)), 1+r.Intn(20))
				if _, err := db.Ingest(events); err != nil {
					return err
				}
			}
			return nil
		}
	}
	reader := func() error {
		for !done.Load() {
			pin, err := db.Pin(nil)
			if err != nil {
				return err
			}
			err = consistent(pin.Snapshot)
			pin.Close()
			if err != nil {
				return err
			}
			// A retained version may be gone by the time it is asked for; that is said, and
			// nothing else may go wrong.
			versions := db.Versions()
			if len(versions) == 0 || len(versions) > c.Retention {
				return fmt.Errorf("%d versions are listed", len(versions))
			}
			version, _ := strconv.ParseInt(versions[0]["snapshot"].(string)[1:], 10, 64)
			if old, err := db.Pin(&version); err == nil {
				err = consistent(old.Snapshot)
				if old.Snapshot.Token.DataVersion != version {
					err = fmt.Errorf("asked for version %d, got %v", version, old.Snapshot.Token)
				}
				old.Close()
				if err != nil {
					return err
				}
			} else if refused := (*engine.Error)(nil); !errors.As(err, &refused) || refused.Code != "VERSION_NOT_RETAINED" {
				return err
			}
			db.Describe()
			db.Epochs()
			db.Corrections()
			reads.Add(1)
		}
		return nil
	}
	err := together(
		writer(1), writer(2), writer(3),
		func() error {
			r := rand.New(rand.NewSource(4))
			for i := 0; i < rounds; i++ {
				links := db.Current().Topology.LinkIDs
				if _, err := db.ApplyTopology([]model.Op{model.SetLinkOpen(links[r.Intn(len(links))], r.Intn(2) == 0)}); err != nil {
					return err
				}
				if i%10 == 0 {
					id := "extra" + strconv.Itoa(i)
					if _, err := db.ApplyTopology([]model.Op{model.AddAsset(id, model.Equipment, "z1", 0), model.AddLink("l-"+id, "a0", id, false, true, 1)}); err != nil {
						return err
					}
				}
			}
			return nil
		},
		func() error {
			ps := policies()
			for i := 0; i < rounds; i++ {
				// A switch is not published when the topology changed while it was built.
				if _, err := db.SwitchLayout(ps[i%len(ps)]); err != nil {
					return err
				}
			}
			return nil
		},
		func() error {
			for i := 0; i < rounds/6; i++ {
				if _, err := db.Checkpoint(); err != nil {
					return err
				}
			}
			return nil
		},
		func() error {
			defer done.Store(true)
			return together(writer(5), writer(6))
		},
		reader, reader, reader)
	done.Store(true)
	if err != nil {
		t.Fatal(err)
	}
	isTrue(t, reads.Load() > 0, "the readers made no progress")
	verify(t, db)
	stats := db.Stats()
	eq(t, "V"+strconv.FormatInt(stats.DataCommits.Load(), 10), db.Current().Token.Snapshot(), "every data commit is a version")
	eq(t, "T"+strconv.FormatInt(stats.TopologyCommits.Load(), 10), db.Current().Token.Topology(), "every topology commit is a version")
	isTrue(t, stats.LayoutSwitches.Load()+stats.LayoutSwitchAborts.Load() == int64(rounds) && stats.LayoutSwitches.Load() > 0, "layout switches: ", stats.LayoutSwitches.Load(), " aborts: ", stats.LayoutSwitchAborts.Load())
	isTrue(t, stats.Checkpoints.Load() >= int64(rounds/6), "checkpoints: ", stats.Checkpoints.Load())
	eq(t, int64(0), stats.CheckpointFailures.Load(), "checkpoint failures")
	for _, e := range db.Epochs() {
		eq[any](t, int64(0), e["pins"], "a pin leaked on ", e)
	}
	want := dump(t, db.Current())
	corrections := fmt.Sprint(db.Corrections())
	closeDB(t, db)
	db = open(t, c)
	eq(t, want, dump(t, db.Current()), "after the restart")
	eq(t, corrections, fmt.Sprint(db.Corrections()), "corrections after the restart")
	verify(t, db)
}
