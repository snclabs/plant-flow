package engine_test

import (
	"math/rand"
	"testing"

	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/testkit"
)

// The tests of LayoutSwitchTest.java that compare the database with the oracle.

func TestEveryLayoutGivesTheSameAnswers(t *testing.T) {
	r := rand.New(rand.NewSource(61))
	for round := 0; round < 10*testkit.Scale(); round++ {
		c := testkit.Config()
		c.BlockNodes = 1 << r.Intn(6)
		db := open(t, c)
		o := testkit.NewOracle()
		applyBoth(t, db, o, testkit.Random(r, 40+r.Intn(120), 5, round%2 == 0))
		time := t0
		for _, p := range layout.Policies() {
			time += 10_000
			ingestBoth(t, db, o, oracleEvents(r, o, "r"+itoa(round)+p.String()+"_", time, 40), farFuture)
			before := db.Current().Token.Layout()
			rep, err := db.SwitchLayout(p)
			if err != nil {
				t.Fatal(err)
			}
			eq[any](t, true, rep["published"], "published")
			isTrue(t, before != db.Current().Token.Layout(), "the layout epoch did not change")
			eq(t, p, db.Current().Layout.Policy, "policy of the layout")
			eq(t, p, db.ActivePolicy(), "active policy")
			// Same data under a new epoch: versions unchanged, every query unchanged.
			testkit.Verify(testkit.Context(t, "round %d policy %v", round, p), db, o, r, 5)
		}
		eq(t, int64(len(layout.Policies())), db.Stats().LayoutSwitches.Load(), "layout switches")
		eq(t, int64(0), db.Stats().IncrementalMismatch.Load(), "incremental mismatches")
		closeDB(t, db)
	}
}

func TestALayoutBuiltWhileCommitsContinueCatchesUpBeforeItIsPublished(t *testing.T) {
	r := rand.New(rand.NewSource(62))
	db := open(t, testkit.Config())
	o := testkit.NewOracle()
	applyBoth(t, db, o, testkit.Random(r, 150, 5, false))
	ingestBoth(t, db, o, oracleEvents(r, o, "a", t0, 80), farFuture)
	base := db.BeginLayoutChange()
	func() {
		defer db.EndLayoutChange()
		cand, err := db.BuildCandidate(base, layout.RCM)
		if err != nil {
			t.Fatal(err)
		}
		// Sensor commits are not held up by the build ...
		for i := 0; i < 5; i++ {
			ingestBoth(t, db, o, oracleEvents(r, o, "b"+itoa(i)+"_", t0+100_000+int64(i)*1000, 30), farFuture)
		}
		eq(t, "V6", db.Current().Token.Snapshot(), "snapshot before the switch")
		// ... and the candidate, built from V1, is brought to V6 when it is published.
		published, err := db.PublishCandidate(cand)
		if err != nil {
			t.Fatal(err)
		}
		isTrue(t, published, "the candidate was not published")
	}()
	eq(t, layout.RCM, db.Current().Layout.Policy, "policy")
	eq(t, "V6", db.Current().Token.Snapshot(), "snapshot after the switch")
	testkit.Verify(t, db, o, r, 20)
	// Later commits go on in the new layout.
	ingestBoth(t, db, o, oracleEvents(r, o, "c", t0+200_000, 50), farFuture)
	testkit.Verify(t, db, o, r, 20)
}
