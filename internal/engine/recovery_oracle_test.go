package engine_test

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/testkit"
)

// The tests of RecoveryTest.java that compare the recovered database with the oracle, query by
// query. (recovery_test.go runs the same histories and compares the data by asset id.)

// oracleRecoveryConfig is RecoveryTest.cfg: the settings of the test kit, a data directory and
// the clock standing one hour after t0.
func oracleRecoveryConfig(dir string) *engine.Config {
	c := testkit.Config()
	c.Dir = dir
	c.Clock = func() int64 { return hourAfter }
	return c
}

func checkpoint(t testing.TB, db *engine.DB) int64 {
	t.Helper()
	lsn, err := db.Checkpoint()
	if err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	return lsn
}

func TestARestartBringsBackExactlyWhatWasCommitted(t *testing.T) {
	r := rand.New(rand.NewSource(71))
	tmp := t.TempDir()
	ps := layout.Policies()
	for round := 0; round < 6*testkit.Scale(); round++ {
		in := testkit.Context(t, "round %d", round)
		dir := filepath.Join(tmp, "r"+itoa(round))
		o := testkit.NewOracle()
		db := open(t, oracleRecoveryConfig(dir))
		applyBoth(t, db, o, testkit.Random(r, 50, 4, round%2 == 0))
		for i := 0; i < 60; i++ {
			oracleStep(in, r, db, o, i)
			if i == 25 && round%2 == 0 {
				checkpoint(t, db)
			}
			if i == 40 && round%3 == 0 {
				checkpoint(t, db)
			}
		}
		testkit.Verify(in, db, o, r, 8)
		closeDB(t, db)
		// Reopen under every policy and another block size: nothing stored depends on either.
		p := ps[round%len(ps)]
		c := oracleRecoveryConfig(dir)
		c.Policy = p
		c.BlockNodes = 64
		db = open(t, c)
		eq(t, p, db.Current().Layout.Policy, "policy after the restart")
		testkit.Verify(in, db, o, r, 8)
		eq[any](t, int64(0), recovery(t, db)["tornBytesDropped"], "torn bytes")
		// Dedupe memory and event-time memory survived: the same batch again changes nothing.
		v := db.Current().Token.Snapshot()
		again := []engine.SensorEvent{engine.NewEvent("s59_0", o.Assets.IDs()[0], "demand", t0+1, 3, "L/min")}
		before := o.DataVersion
		ingestBoth(in, db, o, again, hourAfter)
		eq(t, before == o.DataVersion, v == db.Current().Token.Snapshot(), "a version was made on one side only")
		// And work continues after recovery.
		for i := 100; i < 120; i++ {
			oracleStep(in, r, db, o, i)
		}
		testkit.Verify(in, db, o, r, 8)
		closeDB(t, db)
		db = open(t, oracleRecoveryConfig(dir))
		testkit.Verify(in, db, o, r, 8)
		eq(t, int64(0), db.Stats().IncrementalMismatch.Load(), "incremental mismatches")
		closeDB(t, db)
	}
}

func TestACrashAtAnyPointRecoversToTheLastCompleteCommit(t *testing.T) {
	r := rand.New(rand.NewSource(72))
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "crash")
	var after []*testkit.Oracle
	var sizeAfter []int64
	o := testkit.NewOracle()
	db := open(t, oracleRecoveryConfig(dir))
	applyBoth(t, db, o, testkit.Random(r, 30, 3, false))
	checkpoint(t, db)
	segment := func() string {
		segs := segments(t, dir)
		return filepath.Join(dir, segs[len(segs)-1])
	}
	size := func() int64 {
		info, err := os.Stat(segment())
		if err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}
	after = append(after, o.Copy())
	sizeAfter = append(sizeAfter, 0)
	for i := 0; i < 25; i++ {
		before := size()
		oracleStep(t, r, db, o, i)
		if now := size(); now != before {
			after = append(after, o.Copy())
			sizeAfter = append(sizeAfter, now)
		}
	}
	closeDB(t, db)
	seg := segment()
	full := readFile(t, seg)
	checked := 0
	for k := range after {
		end := sizeAfter[k]
		next := end
		if k+1 < len(after) {
			next = sizeAfter[k+1]
		}
		// The crash leaves the log cut exactly after commit k, or somewhere inside commit k+1.
		cuts := []int64{end}
		if next > end {
			cuts = append(cuts, end+1, end+(next-end)/2, next-1)
		}
		for _, cut := range cuts {
			d := filepath.Join(tmp, fmt.Sprintf("crash-%d-%d", k, cut))
			copyDir(t, dir, d)
			writeFile(t, filepath.Join(d, filepath.Base(seg)), full[:cut])
			db := open(t, oracleRecoveryConfig(d))
			testkit.Verify(testkit.Context(t, "commit %d cut at %d", k, cut), db, after[k], rand.New(rand.NewSource(int64(k))), 4)
			closeDB(t, db)
			checked++
		}
	}
	isTrue(t, checked > 60, "only ", checked, " crash points were checked")
}

func TestADamagedCheckpointIsPassedOverAndTheLogReplayedFromThePreviousOne(t *testing.T) {
	r := rand.New(rand.NewSource(73))
	dir := filepath.Join(t.TempDir(), "ckpt")
	o := testkit.NewOracle()
	db := open(t, oracleRecoveryConfig(dir))
	applyBoth(t, db, o, testkit.Random(r, 40, 3, true))
	for i := 0; i < 10; i++ {
		oracleStep(t, r, db, o, i)
	}
	checkpoint(t, db)
	for i := 10; i < 20; i++ {
		oracleStep(t, r, db, o, i)
	}
	lsn := checkpoint(t, db)
	for i := 20; i < 30; i++ {
		oracleStep(t, r, db, o, i)
	}
	closeDB(t, db)
	newest := filepath.Join(dir, fmt.Sprintf("checkpoint-%016d.ckpt", lsn))
	data := readFile(t, newest)
	data[len(data)/2] ^= 0x55
	writeFile(t, newest, data)

	db = open(t, oracleRecoveryConfig(dir))
	rec := recovery(t, db)
	eq[any](t, 1, rec["badCheckpointsSkipped"], "bad checkpoints")
	eq[any](t, true, rec["checkpointLoaded"], "checkpoint loaded")
	testkit.Verify(t, db, o, r, 10)
}

func TestCheckpointsAreWrittenAutomaticallyAndNothingOnDiskNamesAPhysicalIndexAgainstTheOracle(t *testing.T) {
	r := rand.New(rand.NewSource(74))
	dir := filepath.Join(t.TempDir(), "auto")
	c := oracleRecoveryConfig(dir)
	c.CheckpointEveryRecords = 7
	o := testkit.NewOracle()
	db := open(t, c)
	applyBoth(t, db, o, testkit.Random(r, 40, 3, true))
	for i := 0; i < 40; i++ {
		oracleStep(t, r, db, o, i)
	}
	isTrue(t, db.Stats().Checkpoints.Load() >= 4, "checkpoints: ", db.Stats().Checkpoints.Load())
	if _, err := db.SwitchLayout(layout.Random); err != nil {
		t.Fatal(err)
	}
	checkpoint(t, db)
	closeDB(t, db)
	// The stored form speaks of asset ids only. The words a layout would need do not occur.
	for _, name := range names(t, dir) {
		text := string(readFile(t, filepath.Join(dir, name)))
		for _, word := range []string{"phys", "epoch", "layout", "slot", "offset", "random", "\"block"} {
			isTrue(t, !strings.Contains(text, word), name, " mentions ", word)
		}
	}
	db = open(t, oracleRecoveryConfig(dir))
	testkit.Verify(t, db, o, r, 10)
	// The layout chosen at run time was not stored: the configured policy applies again.
	eq(t, layout.DFS, db.Current().Layout.Policy, "policy")
}
