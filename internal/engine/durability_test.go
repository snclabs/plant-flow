package engine_test

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/state"
	"github.com/snclabs/plant-flow/internal/wal"
)

// The database-level tests of DurabilityTest.java: what must hold for the data directory
// whatever goes wrong. An acknowledged commit is there after a restart, a refused one is not,
// damage is reported and not skipped, and a directory that was written can be opened again.
//
// The tests of that class that work on the log alone (aTailOfZerosOrOfHalfARecordIsDropped,
// theLogIsCutIntoSegmentsOfBoundedSizeAndReadBackRecordByRecord,
// twoUsableCheckpointsAreKeptAlsoAfterOneWasDamaged) are in internal/wal.

func durableConfig(dir string) *engine.Config {
	c := engine.NewConfig()
	c.BlockNodes = 8
	c.SyncWal = true
	c.VerifyEvery = 1
	c.Dir = dir
	c.Clock = func() int64 { return hourAfter }
	return c
}

// pointThree is 0.1 + 0.2 as floating-point arithmetic gives it (0.30000000000000004); the
// constant expression 0.1 + 0.2 would be folded to 0.3.
var pointThree = func() float64 {
	a, b := 0.1, 0.2
	return a + b
}()

func equipment(id string) model.Op {
	return model.AddAsset(id, model.Equipment, "z", 0)
}

func health(db *engine.DB) map[string]any {
	return db.Describe()["health"].(map[string]any)
}

func mustCheckpoint(t testing.TB, db *engine.DB) int64 {
	t.Helper()
	lsn, err := db.Checkpoint()
	if err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	return lsn
}

// faults is a device that can be made to fail.
type faults struct {
	failSync     bool
	halfWrite    bool
	failTruncate bool
}

var errInjected = errors.New("Input/output error (injected)")

func (f *faults) Write(length int) (int, error) {
	if f.halfWrite {
		return length / 2, nil
	}
	return length, nil
}

func (f *faults) Sync() error {
	if f.failSync {
		return errInjected
	}
	return nil
}

func (f *faults) Truncate() error {
	if f.failTruncate {
		return errInjected
	}
	return nil
}

func (f *faults) heal() {
	*f = faults{}
}

// ------------------------------------------------- damage is not a torn tail ---

func TestDamageInTheMiddleOfTheLastSegmentStopsTheStartAndChangesNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "mid")
	db := open(t, durableConfig(dir))
	apply(t, db, equipment("EQ"))
	for i := 1; i <= 10; i++ {
		ingest(t, db, d("e"+strconv.Itoa(i), "EQ", t0+int64(i)*1000, float64(i)))
	}
	eq(t, "V10", db.Current().Token.Snapshot(), "snapshot")
	closeDB(t, db)
	seg := filepath.Join(dir, "wal-0000000000000000.log")
	good := readFile(t, seg)
	// One flipped bit in each record but the last, one record at a time: intact, acknowledged
	// records follow it every time.
	var starts []int
	for pos := 0; pos < len(good); pos += 8 + int(binary.BigEndian.Uint32(good[pos:])) {
		starts = append(starts, pos)
	}
	eq(t, 11, len(starts), "records")
	for r := 0; r < len(starts)-1; r++ {
		for _, offset := range []int{0, 5, 9, 13} {
			bad := slices.Clone(good)
			bad[starts[r]+offset] ^= 0x01
			writeFile(t, seg, bad)
			_, err := engine.Open(durableConfig(dir))
			var corrupt *wal.CorruptError
			if !errors.As(err, &corrupt) {
				t.Fatalf("record %d byte %d: %v", r, offset, err)
			}
			isTrue(t, slices.Equal(bad, readFile(t, seg)), "a refused start must not change the log")
		}
	}
	// The same flip in the last record is what a crash in the middle of a write leaves behind:
	// that commit was never acknowledged, and it alone is dropped.
	last := starts[len(starts)-1]
	torn := slices.Clone(good)
	torn[last+13] ^= 0x01
	writeFile(t, seg, torn)
	db = open(t, durableConfig(dir))
	eq(t, "V9", db.Current().Token.Snapshot(), "snapshot")
	eq[any](t, int64(len(good)-last), recovery(t, db)["tornBytesDropped"], "torn bytes")
	closeDB(t, db)
	writeFile(t, seg, good)
	db = open(t, durableConfig(dir))
	eq(t, "V10", db.Current().Token.Snapshot(), "snapshot")
}

// ---------------------------------------------------- one owner at a time ---

func TestADataDirectoryHasOneOwnerAtATime(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "two")
	a := open(t, durableConfig(dir))
	apply(t, a, equipment("A1"))
	_, err := engine.Open(durableConfig(dir))
	if err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("a second owner: %v", err)
	}
	// The refused open changed nothing and the owner goes on.
	isTrue(t, ingest(t, a, d("e1", "A1", t0+1000, 7)).Committed, "the owner could not commit")
	closeDB(t, a)
	// Closing gives the directory back.
	again := open(t, durableConfig(dir))
	eq(t, 7.0, demand(t, again, "A1"), "A1")
	closeDB(t, again)
	// So does an open that failed halfway.
	stray := filepath.Join(dir, "wal-0000000000000007.log")
	writeFile(t, stray, nil)
	if _, err := engine.Open(durableConfig(dir)); err == nil {
		t.Fatal("a log with a gap was opened")
	}
	if err := os.Remove(stray); err != nil {
		t.Fatal(err)
	}
	closeDB(t, open(t, durableConfig(dir)))
	isTrue(t, slices.Contains(names(t, dir), "LOCK"), "no LOCK file")
}

// -------------------------------------------------------- segment size ---

func TestADatabaseRestartsFromALogOfManySegments(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "many")
	c := durableConfig(dir)
	c.SyncWal = false
	c.WalSegmentBytes = 600
	db := open(t, c)
	apply(t, db, equipment("EQ1"), equipment("EQ2"))
	for i := 1; i <= 60; i++ {
		asset := "EQ2"
		if i%2 == 0 {
			asset = "EQ1"
		}
		ingest(t, db, d("e"+strconv.Itoa(i), asset, t0+int64(i)*1000, float64(i)))
		if i == 30 {
			mustCheckpoint(t, db)
		}
	}
	closeDB(t, db)
	isTrue(t, len(segments(t, dir)) > 5, names(t, dir))
	db = open(t, c)
	eq(t, "V60", db.Current().Token.Snapshot(), "snapshot")
	eq(t, 60.0, demand(t, db, "EQ1"), "EQ1")
	eq(t, 59.0, demand(t, db, "EQ2"), "EQ2")
}

func TestACheckpointIsWrittenWhenEnoughBytesWereLogged(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "bytes")
	c := durableConfig(dir)
	c.CheckpointEveryBytes = 2000
	db := open(t, c)
	apply(t, db, equipment("EQ1"))
	for i := 1; i <= 100; i++ {
		ingest(t, db, d("event-"+strconv.Itoa(i), "EQ1", t0+int64(i)*1000, float64(i)))
	}
	isTrue(t, db.Stats().Checkpoints.Load() >= 3, "checkpoints: ", db.Stats().Checkpoints.Load())
	eq[any](t, db.Stats().Checkpoints.Load(), db.Describe()["stats"].(map[string]any)["checkpoints"], "checkpoints in the description")
}

// ------------------------------------------------------- a failing device ---

func TestACommitThatFailedIsNotThereAfterARestart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "refused")
	f := &faults{}
	c := durableConfig(dir)
	c.WalFaults = f
	db := open(t, c)
	apply(t, db, equipment("EQ1"), equipment("EQ2"))
	ingest(t, db, d("e1", "EQ1", t0+1000, 1))
	// The device runs out of room in the middle of a record; the rest can be taken back.
	f.halfWrite = true
	before := db.Current()
	if _, err := db.Ingest([]engine.SensorEvent{d("e2", "EQ1", t0+2000, 999)}); err == nil {
		t.Fatal("a commit on a full device was acknowledged")
	}
	isTrue(t, db.Current() == before, "a refused commit was published")
	eq(t, 1.0, demand(t, db, "EQ1"), "EQ1")
	if _, err := db.ApplyTopology([]model.Op{equipment("EQ3")}); err == nil {
		t.Fatal("a topology change on a full device was acknowledged")
	}
	isTrue(t, db.Current() == before, "a refused topology change was published")
	f.heal()
	// Nothing of it is left, so the log goes on.
	eq[any](t, true, health(db)["acceptingCommits"], "accepting commits")
	isTrue(t, ingest(t, db, d("e3", "EQ2", t0+3000, 3)).Committed, "the next commit")
	// The refused event was not remembered: it may be sent again.
	outcomes(t, ingest(t, db, d("e2", "EQ1", t0+2000, 2)), "applied")
	closeDB(t, db)

	db = open(t, durableConfig(dir))
	eq(t, 2.0, demand(t, db, "EQ1"), "EQ1")
	eq(t, 3.0, demand(t, db, "EQ2"), "EQ2")
	eq(t, "V3", db.Current().Token.Snapshot(), "snapshot")
	eq(t, int32(-1), db.Current().Topology.Slot("EQ3"), "the refused asset")
	eq[any](t, int64(0), recovery(t, db)["tornBytesDropped"], "torn bytes")
}

func TestWhenTheLogCannotBeTrustedItStopsInsteadOfDriftingFromMemory(t *testing.T) {
	for _, how := range []string{"sync", "sync+truncate", "half+truncate"} {
		dir := filepath.Join(t.TempDir(), "stop")
		f := &faults{}
		c := durableConfig(dir)
		c.WalFaults = f
		db := open(t, c)
		apply(t, db, equipment("EQ1"))
		ingest(t, db, d("e1", "EQ1", t0+1000, 1))
		f.failSync = strings.HasPrefix(how, "sync")
		f.halfWrite = strings.HasPrefix(how, "half")
		f.failTruncate = strings.HasSuffix(how, "truncate")
		if _, err := db.Ingest([]engine.SensorEvent{d("e2", "EQ1", t0+2000, 999)}); err == nil {
			t.Fatalf("%s: a commit on a failing device was acknowledged", how)
		}
		f.heal()
		// The device said it could not make the record durable, or the record could not be
		// taken back: what is on disk is no longer known. Every later commit is refused, so
		// nothing is acknowledged on top of it.
		_, err := db.Ingest([]engine.SensorEvent{d("e3", "EQ1", t0+3000, 3)})
		if err == nil || !strings.Contains(err.Error(), "reopen") {
			t.Fatalf("%s: %v", how, err)
		}
		if _, err := db.ApplyTopology([]model.Op{equipment("EQ9")}); err == nil {
			t.Fatalf("%s: a topology change was acknowledged", how)
		}
		if _, err := db.Checkpoint(); err == nil {
			t.Fatalf("%s: a checkpoint was written", how)
		}
		h := health(db)
		eq[any](t, false, h["acceptingCommits"], how)
		isTrue(t, h["logFailure"] != nil, how, ": no log failure is shown")
		// Reads go on.
		eq(t, 1.0, liters(zone(t, db, "z")), how)
		_ = db.Close()
		// A restart opens, and holds only commits that were acknowledged, plus at most the one
		// whose outcome the caller was told is unknown.
		db = open(t, durableConfig(dir))
		v := demand(t, db, "EQ1")
		isTrue(t, v == 1.0 || (v == 999.0 && how == "sync+truncate"), how, ": ", v)
		isTrue(t, ingest(t, db, d("e4", "EQ1", t0+4000, 4)).Committed, how)
		closeDB(t, db)
		db = open(t, durableConfig(dir))
		eq(t, 4.0, demand(t, db, "EQ1"), how)
		closeDB(t, db)
	}
}

func TestACommitIsNotReportedAsFailedBecauseTheCheckpointAfterItFailed(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ckpt-fail")
	c := durableConfig(dir)
	c.CheckpointEveryRecords = 2
	db := open(t, c)
	apply(t, db, equipment("EQ1"))
	// Any failure of the checkpoint write will do; a full disk is the usual one.
	blocker := filepath.Join(dir, "checkpoint.tmp")
	if err := os.Mkdir(blocker, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 6; i++ {
		isTrue(t, ingest(t, db, d("e"+strconv.Itoa(i), "EQ1", t0+int64(i)*1000, float64(i))).Committed, "commit ", i)
	}
	eq(t, "V6", db.Current().Token.Snapshot(), "snapshot")
	isTrue(t, db.Stats().CheckpointFailures.Load() >= 1, "no checkpoint failure was counted")
	isTrue(t, health(db)["lastCheckpointError"] != nil, "no checkpoint error is shown")
	eq[any](t, true, health(db)["acceptingCommits"], "accepting commits")
	// A checkpoint asked for by hand does report the failure.
	if _, err := db.Checkpoint(); err == nil {
		t.Fatal("a checkpoint that could not be written was reported as written")
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	mustCheckpoint(t, db)
	isTrue(t, health(db)["lastCheckpointError"] == nil, "the checkpoint error was not cleared")
	closeDB(t, db)
	db = open(t, c)
	eq(t, 6.0, demand(t, db, "EQ1"), "EQ1")
}

// The Java test interrupts the writing thread, which must not close the log's file for
// everyone else. A goroutine cannot be interrupted; what is left is that a commit from another
// goroutine is a commit like any other.
func TestAWriterOnAnotherGoroutineDoesNotDisableTheLogForEveryoneElse(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "intr")
	db := open(t, durableConfig(dir))
	apply(t, db, equipment("EQ1"))
	done := make(chan bool)
	go func() {
		rep, err := db.Ingest([]engine.SensorEvent{d("e1", "EQ1", t0+1000, 1)})
		done <- err == nil && rep.Committed
	}()
	isTrue(t, <-done, "the commit of another goroutine failed")
	isTrue(t, ingest(t, db, d("e2", "EQ1", t0+2000, 2)).Committed, "the next commit")
	closeDB(t, db)
	db = open(t, durableConfig(dir))
	eq(t, 2.0, demand(t, db, "EQ1"), "EQ1")
}

// ------------------------------------------------------------- checkpoints ---

func TestACheckpointThatPassesItsChecksumButCannotBeLoadedIsPassedOverToo(t *testing.T) {
	// The start of a checkpoint of one asset, to which each case adds what it gets wrong.
	const ckpt = `{"format":1,"topology":{"version":1,"assets":[{"id":"EQ1","kind":"equipment"}],"links":[]},`
	for i, payload := range []string{
		`{"format":99}`,
		`{"format":1}`,
		`not json at all`,
		`{"format":1,"topology":{"version":1,"assets":[{"id":"EQ1","kind":"equipment"}],"links":[]},"dataVersion":7,"state":[{"id":"nobody","demand":[1,5,1000]}],"seen":[],"corrections":[]}`,
		`{"format":1,"topology":{"version":1,"assets":[{"id":"EQ1","kind":"equipment"}],"links":[]},"dataVersion":7,"state":[{"id":"EQ1","demand":[1,5]}],"seen":[],"corrections":[]}`,
		`{"format":1,"topology":{"version":1,"assets":[{"id":"EQ1","kind":"equipment"}],"links":[]},"dataVersion":7,"state":[{"id":"EQ1","pressure":[1,5,"much"]}],"seen":[],"corrections":[]}`,
		`{"format":1,"topology":{"version":1,"assets":[{"id":"EQ1","kind":"equipment"}],"links":[]},"dataVersion":7,"state":[],"seen":[["e9"]],"corrections":[]}`,
		`{"format":1,"topology":{"version":1,"assets":[{"id":"EQ1","kind":"equipment"}],"links":[]},"dataVersion":7.5,"state":[],"seen":[],"corrections":[]}`,
		ckpt + `"state":[],"seen":[],"corrections":[]`,
		ckpt + `"dataVersion":7,"seen":[],"corrections":[]}`,
		ckpt + `"dataVersion":7,"state":[],"corrections":[]}`,
		ckpt + `"dataVersion":7,"state":[],"seen":[]}`,
		ckpt + `"dataVersion":7,"state":[],"seen":[5],"corrections":[]}`,
		ckpt + `"dataVersion":7,"state":[],"seen":[[5,1]],"corrections":[]}`,
		ckpt + `"dataVersion":7,"state":[],"seen":[["e9","soon"]],"corrections":[]}`,
		ckpt + `"dataVersion":7,"state":[5],"seen":[],"corrections":[]}`,
		ckpt + `"dataVersion":7,"state":[{"id":5}],"seen":[],"corrections":[]}`,
		ckpt + `"dataVersion":7,"state":[{"demand":[1,5,1000]}],"seen":[],"corrections":[]}`,
		ckpt + `"dataVersion":7,"state":[{"id":"EQ1","demand":[1]}],"seen":[],"corrections":[]}`,
		ckpt + `"dataVersion":7,"state":[{"id":"EQ1","demand":["good",5,1000]}],"seen":[],"corrections":[]}`,
		ckpt + `"dataVersion":7,"state":[{"id":"EQ1","demand":[1,"then",1000]}],"seen":[],"corrections":[]}`,
		ckpt + `"dataVersion":7,"state":[{"id":"EQ1","demand":[1,5,"1000"]}],"seen":[],"corrections":[]}`,
		ckpt + `"dataVersion":7,"state":[{"id":"EQ1","demand":[1,5,1000.5]}],"seen":[],"corrections":[]}`,
		ckpt + `"dataVersion":7,"state":[{"id":"EQ1","pressure":[1,5,7]}],"seen":[],"corrections":[]}`,
		ckpt + `"dataVersion":7,"state":[],"seen":[],"corrections":[{"eventTime":"then"}]}`,
		`{"format":1,"topology":{"version":1,"assets":[{"id":"EQ1","kind":"pump"}],"links":[]},"dataVersion":7,"state":[],"seen":[],"corrections":[]}`,
		`{"format":1,"topology":{},"dataVersion":7,"state":[],"seen":[],"corrections":[]}`,
		`{"format":1,"dataVersion":7,"state":[],"seen":[],"corrections":[]}`,
	} {
		dir := filepath.Join(t.TempDir(), "unloadable")
		c := durableConfig(dir)
		db := open(t, c)
		apply(t, db, equipment("EQ1"))
		ingest(t, db, d("e1", "EQ1", t0+1000, 1))
		mustCheckpoint(t, db)
		ingest(t, db, d("e2", "EQ1", t0+2000, 2))
		closeDB(t, db)
		// A later checkpoint, correctly framed, whose content this version cannot read.
		log, err := wal.OpenCollect(dir, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := log.Checkpoint([]byte(payload)); err != nil {
			t.Fatal(err)
		}
		if err := log.Close(); err != nil {
			t.Fatal(err)
		}
		db = open(t, c)
		// Nothing of the checkpoint that could not be loaded was kept.
		eq(t, 2.0, demand(t, db, "EQ1"), "payload ", i)
		eq[any](t, 1, recovery(t, db)["badCheckpointsSkipped"], "payload ", i)
		eq(t, "V2", db.Current().Token.Snapshot(), "payload ", i)
		outcomes(t, ingest(t, db, d("e2", "EQ1", t0+2000, 5), d("e9", "EQ1", t0+3000, 3)), "duplicate", "applied")
		verify(t, db)
		closeDB(t, db)
	}
}

func TestWithSyncOffACrashAtACheckpointLeavesADirectoryThatOpens(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nosync")
	c := durableConfig(dir)
	c.SyncWal = false
	db := open(t, c)
	apply(t, db, equipment("EQ1"))
	for i := 1; i <= 3; i++ {
		ingest(t, db, d("e"+strconv.Itoa(i), "EQ1", t0+int64(i)*1000, float64(i)))
	}
	mustCheckpoint(t, db)
	closeDB(t, db)
	// The checkpoint is written only after the records it stands for were forced to the device,
	// so the old segment cannot be behind it. What may be lost after it is the new, empty one.
	if err := os.Remove(filepath.Join(dir, "wal-0000000000000004.log")); err != nil {
		t.Fatal(err)
	}
	db = open(t, c)
	eq(t, "V3", db.Current().Token.Snapshot(), "snapshot")
	eq(t, 3.0, demand(t, db, "EQ1"), "EQ1")
}

// ------------------------------------------- what a restart must not change ---

func TestWhatWasAcknowledgedDoesNotDependOnTheConfigurationOfTheRestart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "late")
	db := open(t, durableConfig(dir))
	apply(t, db, equipment("EQ1"), equipment("EQ2"))
	ingest(t, db, d("e1", "EQ1", t0+600_000, 1))
	outcomes(t, ingest(t, db, d("e2", "EQ2", t0+60_000, 2)), "correction")
	s := db.Current()
	before := s.State.Quality(phys(t, s, "EQ2"), state.Demand)
	corrections := len(db.Corrections())
	isTrue(t, state.IsLate(before), "the reading is not marked late")
	closeDB(t, db)

	c := durableConfig(dir)
	c.AllowedLatenessMillis = 20 * 60_000
	db = open(t, c)
	s = db.Current()
	after := s.State.Quality(phys(t, s, "EQ2"), state.Demand)
	eq(t, state.Label(before), state.Label(after), "quality of the late reading")
	eq(t, corrections, len(db.Corrections()), "corrections")
	// The commit times come from the log, not from the moment of the restart.
	for _, v := range db.Versions() {
		eq[any](t, hourAfter, v["committedAt"], "committed at")
	}
}

func TestCommitTimesSurviveARestartFromACheckpoint(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "times")
	now := hourAfter
	c := durableConfig(dir)
	c.Clock = func() int64 { return now }
	db := open(t, c)
	apply(t, db, equipment("EQ1"))
	ingest(t, db, d("e1", "EQ1", t0+1000, 1))
	now += 5000
	apply(t, db, equipment("EQ2"))
	mustCheckpoint(t, db)
	versions := db.Versions()
	eq[any](t, hourAfter+5000, versions[len(versions)-1]["committedAt"], "committed at")
	closeDB(t, db)
	now += 100_000
	db = open(t, c)
	eq(t, 1, len(db.Versions()), "a checkpoint holds the latest version only")
	eq[any](t, hourAfter+5000, db.Versions()[0]["committedAt"], "committed at")
}

// The Java test writes a directory under one locale and opens it under another. Go has no
// default locale; what is left of the test is that file names are plain ASCII and that field
// names are read without regard to case. The query and PQL part is ported with those.
func TestFileNamesArePlainAndFieldNamesDoNotDependOnCase(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "locale")
	db := open(t, durableConfig(dir))
	apply(t, db, equipment("EQ1"))
	mustCheckpoint(t, db)
	outcomes(t, ingest(t, db, event("e1", "EQ1", "COOLING_DEMAND", t0+1000, 5, "L/min", "GOOD")), "applied")
	closeDB(t, db)
	for _, n := range names(t, dir) {
		for _, ch := range n {
			isTrue(t, ch < 0x80, "file name with other than plain characters: ", n)
		}
	}
	db = open(t, durableConfig(dir))
	eq(t, "V1", db.Current().Token.Snapshot(), "snapshot")
	eq(t, 5.0, liters(zone(t, db, "z")), "z")
}

// -------------------------------------------------------------------- text ---

// The scenario name of the Java test (BAD_SCENARIO_NAME) is ported with the query side.
func TestAnIDThatIsNotValidTextIsRefusedBeforeItCanBreakTheLog(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "surrogate")
	db := open(t, durableConfig(dir))
	apply(t, db, equipment("EQ1"))
	// The ids as the HTTP API would deliver them: a JSON escape of half a character.
	for _, id := range []string{`P\ud800`, `\udc00pump`, `a\ud800b`} {
		asset, err := model.OpFromJSON([]byte(`{"op":"add_asset","id":"` + id + `","kind":"equipment","zone":"z"}`))
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.ApplyTopology([]model.Op{asset})
		var refused *model.Error
		if !errors.As(err, &refused) || refused.Code != "BAD_ID" {
			t.Fatalf("asset %s: %v", id, err)
		}
		zone, err := model.OpFromJSON([]byte(`{"op":"add_asset","id":"ok","kind":"equipment","zone":"` + id + `"}`))
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.ApplyTopology([]model.Op{zone})
		if !errors.As(err, &refused) || refused.Code != "BAD_ID" {
			t.Fatalf("zone %s: %v", id, err)
		}
		// The same for the id of an event, which is refused alone.
		e, err := engine.EventFromJSON([]byte(`{"eventId":"` + id + `","assetId":"EQ1","field":"demand","eventTime":` + strconv.FormatInt(t0+1000, 10) + `,"value":1,"unit":"L/min"}`))
		if err != nil {
			t.Fatal(err)
		}
		outcomes(t, ingest(t, db, e), "rejected:invalid_event_id")
	}
	// Bytes that are not UTF-8 at all are no better.
	outcomes(t, ingest(t, db, d("e\xed\xa0\x80", "EQ1", t0+1000, 1), d("e\xff", "EQ1", t0+1000, 1), d("\xc3", "EQ1", t0+1000, 1)),
		"rejected:invalid_event_id", "rejected:invalid_event_id", "rejected:invalid_event_id")
	eq(t, "V0", db.Current().Token.Snapshot(), "snapshot")
	// Characters outside the basic plane, as proper pairs, are fine.
	rocket := "pump-🚀"
	apply(t, db, equipment(rocket))
	paired, err := engine.EventFromJSON([]byte(`{"eventId":"e-🚀","assetId":"pump-🚀","field":"demand","eventTime":` + strconv.FormatInt(t0+2000, 10) + `,"value":9,"unit":"L/min"}`))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "e-🚀", paired.EventID, "an id written as a surrogate pair")
	outcomes(t, ingest(t, db, paired), "applied")
	// So are the characters that JSON and HTML treat specially.
	odd := "a<b>&c\"d\\e\tf g\x7f"
	outcomes(t, ingest(t, db, d(odd, rocket, t0+3000, 10)), "applied")
	closeDB(t, db)

	for _, checkpoint := range []bool{false, true} {
		db = open(t, durableConfig(dir))
		eq(t, 10.0, demand(t, db, rocket), "the demand of the asset with the long character")
		outcomes(t, ingest(t, db, d("e-🚀", rocket, t0+2000, 9), d(odd, rocket, t0+3000, 10)), "duplicate", "duplicate")
		if !checkpoint {
			mustCheckpoint(t, db)
		}
		closeDB(t, db)
	}
}

// From textAndNumbersSurviveTheJsonOfTheLogExactly: the part of it that is about this package.
// Values are written to the log and to checkpoints as text and must come back bit for bit,
// also when the text was written by the Java version.
func TestNumbersSurviveTheLogAndTheCheckpointExactly(t *testing.T) {
	values := []float64{pointThree, 123456789.125, math.Copysign(0, -1), 1e-300, 5e-324, -4.9e-324, 1e9, -999999999.9999999, 1.0 / 3.0, 100, 1e-5, 0.001, 1234567.0}
	for _, v := range values {
		back, err := engine.ParseFloat(engine.FormatFloat(v))
		if err != nil || math.Float64bits(back) != math.Float64bits(v) {
			t.Fatalf("%v came back as %v (%v)", v, back, err)
		}
	}
	// The forms of Java's Double.toString.
	for text, want := range map[string]float64{"1.0E-5": 1e-5, "100.0": 100, "-0.0": math.Copysign(0, -1), "0.30000000000000004": pointThree, "1.23456789125E8": 123456789.125, "4.9E-324": 5e-324, "1.0E9": 1e9, "22.5": 22.5} {
		got, err := engine.ParseFloat(text)
		if err != nil || math.Float64bits(got) != math.Float64bits(want) {
			t.Fatalf("%q was read as %v (%v)", text, got, err)
		}
	}
	dir := filepath.Join(t.TempDir(), "numbers")
	db := open(t, durableConfig(dir))
	var ops []model.Op
	var events []engine.SensorEvent
	for i, v := range values {
		id := "EQ" + strconv.Itoa(i)
		ops = append(ops, equipment(id))
		events = append(events,
			engine.NewEvent("p"+id, id, "pressure", t0+1000, v, "kPa"),
			engine.NewEvent("t"+id, id, "temperature", t0+1000, v, "degC"))
	}
	// The largest demand, and one that is not a whole number of stored units.
	ops = append(ops, equipment("big"), equipment("odd"))
	events = append(events, d("big", "big", t0+1000, state.DemandMax), d("odd", "odd", t0+1000, 0.0005), engine.NewEvent("s", "odd", "status", t0+1000, 255, "code"))
	apply(t, db, ops...)
	ingest(t, db, events...)
	check := func(what string) {
		t.Helper()
		s := db.Current()
		for i, v := range values {
			p := phys(t, s, "EQ"+strconv.Itoa(i))
			for _, f := range []state.Field{state.Pressure, state.Temperature} {
				if got := s.State.Value(p, f); math.Float64bits(got) != math.Float64bits(v) {
					t.Fatalf("%s: %s %v came back as %v", what, f.Label(), v, got)
				}
			}
		}
		eq(t, int64(1_000_000_000), s.State.DemandFixed(phys(t, s, "big")), what)
		eq(t, int64(1), s.State.DemandFixed(phys(t, s, "odd")), what)
		eq(t, 255.0, s.State.Value(phys(t, s, "odd"), state.Status), what)
	}
	check("before the restart")
	want := dump(t, db.Current())
	closeDB(t, db)
	db = open(t, durableConfig(dir))
	check("from the log")
	eq(t, want, dump(t, db.Current()), "from the log")
	mustCheckpoint(t, db)
	closeDB(t, db)
	db = open(t, durableConfig(dir))
	eq[any](t, int64(0), recovery(t, db)["replayedRecords"], "replayed records")
	check("from the checkpoint")
	eq(t, want, dump(t, db.Current()), "from the checkpoint")
}

func TestASupplyHeadOfNegativeZeroSurvivesARestart(t *testing.T) {
	for _, checkpoint := range []bool{false, true} {
		dir := filepath.Join(t.TempDir(), fmt.Sprint(checkpoint))
		db := open(t, durableConfig(dir))
		apply(t, db, model.AddAsset("S", model.Supply, "", math.Copysign(0, -1)), model.AddAsset("S2", model.Supply, "", pointThree))
		if checkpoint {
			mustCheckpoint(t, db)
		}
		closeDB(t, db)
		db = open(t, durableConfig(dir))
		s := db.Current()
		eq(t, math.Float64bits(math.Copysign(0, -1)), math.Float64bits(s.Topology.Heads[s.Topology.Slot("S")]), "head of S")
		eq(t, math.Float64bits(pointThree), math.Float64bits(s.Topology.Heads[s.Topology.Slot("S2")]), "head of S2")
		closeDB(t, db)
	}
}

// Negative zero is written the way the Java version wrote it (-0.0): written as -0 it would be
// read there as a whole number, and the sign of the head would be lost on the way back.
func TestNegativeZeroIsWrittenTheWayTheJavaVersionReadsIt(t *testing.T) {
	for in, want := range map[string]string{
		`{"head":-0}`:                      `{"head":-0.0}`,
		`{"head":-0,"x":1}`:                `{"head":-0.0,"x":1}`,
		`[-0,-0 ,-0]`:                      `[-0.0,-0.0 ,-0.0]`,
		`-0`:                               `-0.0`,
		`{"a":-0.0,"b":-0.5,"c":-0e0}`:     `{"a":-0.0,"b":-0.5,"c":-0e0}`,
		`{"a":1e-07,"b":1E-05,"c":-1e-07}`: `{"a":1e-07,"b":1E-05,"c":-1e-07}`,
		`{"id":"x-0","zone":"-0","n":-10}`: `{"id":"x-0","zone":"-0","n":-10}`,
		`{"id":"q\"-0,","k":"\\","h":-0}`:  `{"id":"q\"-0,","k":"\\","h":-0.0}`,
		`{"id":"plain","head":0,"g":10}`:   `{"id":"plain","head":0,"g":10}`,
	} {
		eq(t, want, engine.NegativeZeroAsJava(in), in)
	}
	dir := filepath.Join(t.TempDir(), "zero")
	db := open(t, durableConfig(dir))
	apply(t, db, model.AddAsset("S", model.Supply, "", math.Copysign(0, -1)), model.AddAsset("x-0", model.Supply, "-0", 1e-7))
	closeDB(t, db)
	var rec wal.Recovered
	log, err := wal.OpenCollect(dir, true, &rec)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, `{"now":`+strconv.FormatInt(hourAfter, 10)+`,"ops":[{"op":"add_asset","id":"S","kind":"supply","head":-0.0},{"op":"add_asset","id":"x-0","kind":"supply","zone":"-0","head":1e-7}]}`, string(rec.Records[0].Body), "the topology record")
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	db = open(t, durableConfig(dir))
	mustCheckpoint(t, db)
	closeDB(t, db)
	rec = wal.Recovered{}
	if log, err = wal.OpenCollect(dir, true, &rec); err != nil {
		t.Fatal(err)
	}
	isTrue(t, strings.Contains(string(rec.Checkpoint), `{"id":"S","kind":"supply","head":-0.0},{"id":"x-0","kind":"supply","zone":"-0","head":1e-7}`), "the checkpoint: ", string(rec.Checkpoint))
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	db = open(t, durableConfig(dir))
	s := db.Current()
	eq(t, math.Float64bits(math.Copysign(0, -1)), math.Float64bits(s.Topology.Heads[s.Topology.Slot("S")]), "head of S")
	eq(t, 1e-7, s.Topology.Heads[s.Topology.Slot("x-0")], "head of x-0")
}

func TestALogWrittenByVersion010IsStillRead(t *testing.T) {
	// Version 0.1.0 logged a topology change as the bare list of operations, and readings
	// without the decided outcome.
	dir := filepath.Join(t.TempDir(), "old")
	log, err := wal.OpenCollect(dir, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := strconv.FormatInt(hourAfter, 10)
	for _, record := range []struct {
		typ  byte
		body string
	}{
		{2, `[{"op":"add_asset","id":"EQ1","kind":"equipment","zone":"z"}]`},
		{1, `{"now":` + now + `,"events":[{"id":"e1","asset":"EQ1","field":"demand","t":` + strconv.FormatInt(t0+600_000, 10) + `,"q":1,"i":5000}]}`},
		{1, `{"now":` + now + `,"events":[{"id":"e2","asset":"EQ1","field":"demand","t":` + strconv.FormatInt(t0+700_000, 10) + `,"q":1,"i":7000}]}`},
	} {
		if _, err := log.Append(record.typ, []byte(record.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	db := open(t, durableConfig(dir))
	eq(t, "V2", db.Current().Token.Snapshot(), "snapshot")
	eq(t, "T1", db.Current().Token.Topology(), "topology")
	eq(t, 7.0, demand(t, db, "EQ1"), "EQ1")
	// Without the decided outcome the readings are decided again, and remembered.
	outcomes(t, ingest(t, db, d("e1", "EQ1", t0+800_000, 1), d("e3", "EQ1", t0+650_000, 1)), "duplicate", "superseded")
	// The commit times of the readings come from the log.
	versions := db.Versions()
	eq[any](t, hourAfter, versions[len(versions)-1]["committedAt"], "committed at")
}

// A record of readings carries what was decided for each event, and replay uses it: the
// outcome of a restart does not depend on rules that are evaluated again.
func TestTheLogRecordsTheDecidedOutcomeAndReplayUsesIt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "decided")
	log, err := wal.OpenCollect(dir, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := strconv.FormatInt(hourAfter, 10)
	at := func(offset int64) string { return strconv.FormatInt(t0+offset, 10) }
	for _, record := range []struct {
		typ  byte
		body string
	}{
		{2, `{"now":` + now + `,"ops":[{"op":"add_asset","id":"EQ1","kind":"equipment","zone":"z"},{"op":"add_asset","id":"EQ2","kind":"equipment","zone":"z"}]}`},
		{1, `{"now":` + now + `,"events":[{"o":0,"id":"e1","asset":"EQ1","field":"demand","t":` + at(600_000) + `,"q":1,"i":5000}]}`},
		// By the rules this reading would be late (ten minutes behind) and this one applied;
		// the log says otherwise, and the log is what was acknowledged.
		{1, `{"now":` + now + `,"events":[{"o":0,"id":"e2","asset":"EQ2","field":"demand","t":` + at(1000) + `,"q":1,"i":7000},{"o":2,"id":"e3","asset":"EQ1","field":"demand","t":` + at(700_000) + `,"q":1,"i":9000}]}`},
		{1, `{"now":` + now + `,"events":[{"o":1,"id":"e4","asset":"EQ1","field":"pressure","t":` + at(700_000) + `,"q":2,"v":"1.0E-5"}]}`},
	} {
		if _, err := log.Append(record.typ, []byte(record.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	db := open(t, durableConfig(dir))
	s := db.Current()
	eq(t, "V3", s.Token.Snapshot(), "snapshot")
	eq(t, 5.0, demand(t, db, "EQ1"), "EQ1: the superseded reading was not applied")
	eq(t, state.Good, s.State.Quality(phys(t, s, "EQ2"), state.Demand), "EQ2: the reading was not late when it was acknowledged")
	eq(t, state.Uncertain|state.Late, s.State.Quality(phys(t, s, "EQ1"), state.Pressure), "EQ1: the correction")
	eq(t, 1e-5, s.State.Value(phys(t, s, "EQ1"), state.Pressure), "EQ1: the value in the text form of Java")
	eq(t, 1, len(db.Corrections()), "corrections")
	eq[any](t, "e4", db.Corrections()[0]["eventId"], "the correction")
	closeDB(t, db)

	// And this version writes the outcome with every event.
	dir = filepath.Join(t.TempDir(), "written")
	c := durableConfig(dir)
	c.AllowedLatenessMillis = 60_000
	db = open(t, c)
	apply(t, db, equipment("EQ1"), equipment("EQ2"))
	ingest(t, db, d("e1", "EQ1", t0+600_000, 5))
	outcomes(t, ingest(t, db, d("e2", "EQ2", t0+1000, 7), d("e3", "EQ1", t0+500_000, 9), d("e4", "EQ2", t0+600_000, 8), engine.MissingEvent("e5", "EQ1", "pressure", t0+600_000)),
		"correction", "superseded", "applied", "applied")
	closeDB(t, db)
	var rec wal.Recovered
	log, err = wal.OpenCollect(dir, true, &rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	eq(t, 3, len(rec.Records), "records")
	eq(t, `{"now":`+now+`,"ops":[{"op":"add_asset","id":"EQ1","kind":"equipment","zone":"z","head":0},{"op":"add_asset","id":"EQ2","kind":"equipment","zone":"z","head":0}]}`, string(rec.Records[0].Body), "the topology record")
	eq(t, `{"now":`+now+`,"events":[{"o":0,"id":"e1","asset":"EQ1","field":"demand","t":`+at(600_000)+`,"q":1,"i":5000}]}`, string(rec.Records[1].Body), "the first batch")
	eq(t, `{"now":`+now+`,"events":[`+
		`{"o":1,"id":"e2","asset":"EQ2","field":"demand","t":`+at(1000)+`,"q":1,"i":7000},`+
		`{"o":2,"id":"e3","asset":"EQ1","field":"demand","t":`+at(500_000)+`,"q":1,"i":9000},`+
		`{"o":0,"id":"e4","asset":"EQ2","field":"demand","t":`+at(600_000)+`,"q":1,"i":8000},`+
		`{"o":0,"id":"e5","asset":"EQ1","field":"pressure","t":`+at(600_000)+`,"q":0}]}`, string(rec.Records[2].Body), "the second batch")
}
