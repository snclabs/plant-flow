package engine_test

import (
	"fmt"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/model"
)

// A change that does not fit one log record is refused before anything is changed, with a code
// that says to split it, and the database goes on. (The real limit is 256 MiB, which a network
// of millions of links reaches in one batch; the test lowers it.)
func TestACommitTooLargeForOneLogRecordIsRefusedAndChangesNothing(t *testing.T) {
	restore := engine.SetMaxRecord(4096)
	defer restore()
	c := fixedClock()
	c.Dir = t.TempDir()
	db := plant(t, c)
	before := db.Current()

	var ops []model.Op
	for i := 0; i < 200; i++ {
		ops = append(ops, model.AddAsset(fmt.Sprintf("big-%03d", i), model.Equipment, "zone_A", 0))
	}
	_, err := db.ApplyTopology(ops)
	eq(t, "TOO_LARGE", code(t, err), "a connection change of 200 assets")
	var events []engine.SensorEvent
	for i := 0; i < 200; i++ {
		events = append(events, engine.NewEvent(fmt.Sprintf("event-%03d", i), "X", "pressure", t0+int64(i), 1, "kPa"))
	}
	_, err = db.Ingest(events)
	eq(t, "TOO_LARGE", code(t, err), "a batch of 200 readings")
	if db.Current() != before {
		t.Fatal("a refused commit published a new snapshot")
	}

	// The same change in batches that fit is taken, and survives a restart.
	for from := 0; from < len(ops); from += 20 {
		apply(t, db, ops[from:from+20]...)
	}
	for from := 0; from < len(events); from += 20 {
		if _, err := db.Ingest(events[from : from+20]); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := engine.Open(c)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	eq(t, 205, again.Current().Topology.AssetCount(), "assets after the restart")
	eq(t, int64(10), again.Current().Token.DataVersion, "data versions after the restart")
}
