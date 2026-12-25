package engine_test

import (
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/layout"
)

// A reader that found a snapshot just before its epoch was retired and reclaimed must not be
// handed a pin on the reclaimed epoch: it has to look again and pin what is current then. The
// window between finding a snapshot and counting the pin is opened on purpose with a test seam;
// in normal use it is a few instructions wide.
func TestAPinRacingTheReclamationOfItsEpochLooksAgain(t *testing.T) {
	db := plant(t, fixedClock())
	first := db.Current()
	switched := false
	engine.SetBeforePinCount(db, func() {
		if switched {
			return
		}
		switched = true
		// While this reader holds the old snapshot but has not counted its pin yet, the
		// layout is switched twice: the reader's epoch is retired, nothing references it any
		// more, and it is reclaimed.
		for _, p := range []layout.Policy{layout.BFS, layout.RCM} {
			if _, err := db.SwitchLayout(p); err != nil {
				t.Error(err)
			}
		}
	})
	pin, err := db.Pin(nil)
	engine.SetBeforePinCount(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer pin.Close()
	if !switched {
		t.Fatal("the seam was not reached")
	}
	if pin.Snapshot == first {
		t.Fatal("the pin was granted on a snapshot whose epoch had been reclaimed")
	}
	if pin.Snapshot != db.Current() {
		t.Fatal("the reader did not pin the current snapshot after looking again")
	}
	for _, e := range db.Epochs() {
		if e["epoch"] == first.Token.Layout() && e["state"] != "reclaimed" {
			t.Fatalf("the old epoch is %v, want reclaimed", e["state"])
		}
		if e["epoch"] == pin.Snapshot.Token.Layout() && e["state"] == "reclaimed" {
			t.Fatal("the pinned epoch is marked reclaimed")
		}
	}
}
