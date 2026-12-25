package engine_test

import (
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/wal"
)

// The tests of RecoveryTest.java, as far as they do not need the query side or the oracle.
//
// aRestartBringsBackExactlyWhatWasCommitted, aCrashAtAnyPointRecoversToTheLastCompleteCommit,
// aDamagedCheckpointIsPassedOverAndTheLogReplayedFromThePreviousOne and
// checkpointsAreWrittenAutomaticallyAndNothingOnDiskNamesAPhysicalIndex compare the recovered
// database with the oracle, query by query; they are ported with the query side and the test
// kit. Until then the first four tests here run the same histories and check the recovered
// data, by asset id, against what the database held when it was closed (dump).

func recoveryConfig(dir string) *engine.Config {
	c := fixedClock()
	c.Dir = dir
	return c
}

func recovery(t testing.TB, db *engine.DB) map[string]any {
	t.Helper()
	return db.Describe()["recovery"].(map[string]any)
}

func TestARestartBringsBackTheDataThatWasCommitted(t *testing.T) {
	r := rand.New(rand.NewSource(71))
	ps := policies()
	for round := 0; round < 6*scale(); round++ {
		dir := filepath.Join(t.TempDir(), "r")
		db := open(t, recoveryConfig(dir))
		apply(t, db, randomNet(r, 50, 4, round%2 == 0)...)
		for i := 0; i < 60; i++ {
			randomStep(t, r, i, db)
			if (i == 25 && round%2 == 0) || (i == 40 && round%3 == 0) {
				if _, err := db.Checkpoint(); err != nil {
					t.Fatal(err)
				}
			}
		}
		verify(t, db)
		want := dump(t, db.Current())
		corrections := fmt.Sprint(db.Corrections())
		closeDB(t, db)
		// Reopen under every policy and another block size: nothing stored depends on either.
		p := ps[round%len(ps)]
		c := recoveryConfig(dir)
		c.Policy = p
		c.BlockNodes = 64
		db = open(t, c)
		eq(t, p, db.Current().Layout.Policy, "policy")
		eq(t, want, dump(t, db.Current()), "round ", round, ", after the restart")
		eq(t, corrections, fmt.Sprint(db.Corrections()), "corrections")
		verify(t, db)
		eq[any](t, int64(0), recovery(t, db)["tornBytesDropped"], "torn bytes")
		// Dedupe memory survived: an id of the last step is known. (An id of step 59 exists
		// only if that step was a batch of readings; s59_0 is its first.)
		version := db.Current().Token
		again := ingest(t, db, engine.NewEvent("s59_0", db.Current().Topology.AssetIDs[0], "demand", t0+1, 3, "L/min"))
		if again.Outcomes[0] == "duplicate" {
			eq(t, version, db.Current().Token, "a duplicate made a version")
		}
		// And work continues after recovery.
		for i := 100; i < 120; i++ {
			randomStep(t, r, i, db)
		}
		verify(t, db)
		want = dump(t, db.Current())
		closeDB(t, db)
		db = open(t, recoveryConfig(dir))
		eq(t, want, dump(t, db.Current()), "round ", round, ", after the second restart")
		verify(t, db)
		closeDB(t, db)
	}
}

func TestACrashAtAnyPointRecoversToTheDataOfTheLastCompleteCommit(t *testing.T) {
	r := rand.New(rand.NewSource(72))
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "crash")
	var after []string
	var sizeAfter []int64
	db := open(t, recoveryConfig(dir))
	apply(t, db, randomNet(r, 30, 3, false)...)
	if _, err := db.Checkpoint(); err != nil {
		t.Fatal(err)
	}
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
	after = append(after, dump(t, db.Current()))
	sizeAfter = append(sizeAfter, 0)
	for i := 0; i < 25; i++ {
		before := size()
		randomStep(t, r, i, db)
		if now := size(); now != before {
			after = append(after, dump(t, db.Current()))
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
			db := open(t, recoveryConfig(d))
			eq(t, after[k], dump(t, db.Current()), "commit ", k, " cut at ", cut)
			verify(t, db)
			eq[any](t, cut-end, recovery(t, db)["tornBytesDropped"], "torn bytes")
			closeDB(t, db)
			checked++
		}
	}
	isTrue(t, checked > 60, "only ", checked, " crash points were checked")
}

func TestADamagedCheckpointIsPassedOverAndTheLogReplayedFromTheOneBefore(t *testing.T) {
	r := rand.New(rand.NewSource(73))
	dir := filepath.Join(t.TempDir(), "ckpt")
	db := open(t, recoveryConfig(dir))
	apply(t, db, randomNet(r, 40, 3, true)...)
	for i := 0; i < 10; i++ {
		randomStep(t, r, i, db)
	}
	if _, err := db.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	for i := 10; i < 20; i++ {
		randomStep(t, r, i, db)
	}
	lsn, err := db.Checkpoint()
	if err != nil {
		t.Fatal(err)
	}
	for i := 20; i < 30; i++ {
		randomStep(t, r, i, db)
	}
	want := dump(t, db.Current())
	closeDB(t, db)
	newest := filepath.Join(dir, fmt.Sprintf("checkpoint-%016d.ckpt", lsn))
	data := readFile(t, newest)
	data[len(data)/2] ^= 0x55
	writeFile(t, newest, data)

	db = open(t, recoveryConfig(dir))
	rec := recovery(t, db)
	eq[any](t, 1, rec["badCheckpointsSkipped"], "bad checkpoints")
	eq[any](t, true, rec["checkpointLoaded"], "checkpoint loaded")
	isTrue(t, rec["checkpointLsn"].(int64) < lsn, "the damaged checkpoint was used")
	eq(t, want, dump(t, db.Current()), "after the restart")
	verify(t, db)
}

// A start from a checkpoint alone, with no log record after it, must still know which events
// it has seen and how new each stored value is. Otherwise a resent event would be applied
// twice and an older reading would overwrite a newer one.
func TestACheckpointCarriesDedupeAndEventTimeMemory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "memory")
	c := recoveryConfig(dir)
	c.AllowedLatenessMillis = 60_000
	db := plant(t, c)
	ingest(t, db, engine.NewEvent("first", "X", "demand", t0, 10, "L/min"), engine.NewEvent("second", "Y", "demand", t0+600_000, 20, "L/min"))
	ingest(t, db, engine.NewEvent("late", "Z", "demand", t0+1000, 30, "L/min"))
	eq(t, 1, len(db.Corrections()), "corrections")
	if _, err := db.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	closeDB(t, db)

	db = open(t, c)
	eq[any](t, int64(0), recovery(t, db)["replayedRecords"], "this test must start from the checkpoint alone")
	eq[any](t, true, recovery(t, db)["checkpointLoaded"], "checkpoint loaded")
	eq(t, "V2", db.Current().Token.Snapshot(), "snapshot")
	// Seen ids: a resent event is a duplicate.
	outcomes(t, ingest(t, db, engine.NewEvent("first", "X", "demand", t0+700_000, 99, "L/min")), "duplicate")
	// Event times: an older reading does not replace the stored one, an equal one neither.
	outcomes(t, ingest(t, db, engine.NewEvent("older", "Y", "demand", t0+500_000, 1, "L/min"), engine.NewEvent("equal", "X", "demand", t0, 2, "L/min")), "superseded", "superseded")
	eq(t, "V2", db.Current().Token.Snapshot(), "snapshot")
	eq(t, 60.0, liters(zone(t, db, "zone_A")), "zone_A")
	// The watermark and the late mark came back too.
	eq(t, t0+540_000, db.Current().Watermark, "watermark")
	eq(t, "uncertain", zone(t, db, "zone_A").Quality(), "quality")
	eq[any](t, "late", db.Corrections()[0]["eventId"], "the correction")
	eq[any](t, "V2", db.Corrections()[0]["revisedVersion"], "the correction")
	eq[any](t, t0+1000, db.Corrections()[0]["eventTime"], "the correction")
	outcomes(t, ingest(t, db, engine.NewEvent("late2", "X", "demand", t0+2000, 11, "L/min")), "correction")
	verify(t, db)
}

func TestCheckpointsAreWrittenAutomaticallyAndNothingOnDiskNamesAPhysicalIndex(t *testing.T) {
	r := rand.New(rand.NewSource(74))
	dir := filepath.Join(t.TempDir(), "auto")
	c := recoveryConfig(dir)
	c.CheckpointEveryRecords = 7
	db := open(t, c)
	apply(t, db, randomNet(r, 40, 3, true)...)
	for i := 0; i < 40; i++ {
		randomStep(t, r, i, db)
	}
	isTrue(t, db.Stats().Checkpoints.Load() >= 4, "checkpoints: ", db.Stats().Checkpoints.Load())
	if _, err := db.SwitchLayout(layout.Random); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	want := dump(t, db.Current())
	closeDB(t, db)
	// The stored form speaks of asset ids only. The words a layout would need do not occur.
	for _, name := range names(t, dir) {
		text := string(readFile(t, filepath.Join(dir, name)))
		for _, word := range []string{"phys", "epoch", "layout", "slot", "offset", "random", "\"block"} {
			isTrue(t, !strings.Contains(text, word), name, " mentions ", word)
		}
	}
	db = open(t, recoveryConfig(dir))
	eq(t, want, dump(t, db.Current()), "after the restart")
	verify(t, db)
	// The layout chosen at run time was not stored: the configured policy applies again.
	eq(t, layout.DFS, db.Current().Layout.Policy, "policy")
}

func TestAnInMemoryDatabaseHasNoCheckpointAndAClosedOneRefusesWrites(t *testing.T) {
	db := plant(t, checkConfig())
	_, err := db.Checkpoint()
	eq(t, "NO_DATA_DIR", code(t, err), "a checkpoint in memory")
	eq[any](t, false, db.Describe()["persistent"], "persistent")
	closeDB(t, db)
	closeDB(t, db)
	_, err = db.Ingest([]engine.SensorEvent{engine.NewEvent("1", "X", "demand", t0, 1, "L/min")})
	eq(t, "CLOSED", code(t, err), "ingest after close")
	var refused *engine.Error
	errors.As(err, &refused)
	eq(t, 503, refused.Status, "status")
	_, err = db.ApplyTopology([]model.Op{model.SetLinkOpen("sx", false)})
	eq(t, "CLOSED", code(t, err), "a topology change after close")
	// What was committed stays readable.
	eq(t, "T1", db.Current().Token.Topology(), "topology")
}

func TestAnUnreadableLogStopsTheStartInsteadOfLosingData(t *testing.T) {
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "bad")
	db := open(t, recoveryConfig(dir))
	apply(t, db, randomNet(rand.New(rand.NewSource(1)), 10, 2, true)...)
	if _, err := db.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	apply(t, db, model.AddAsset("extra", model.Junction, "", 0))
	if _, err := db.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	apply(t, db, model.AddAsset("extra2", model.Junction, "", 0))
	closeDB(t, db)
	for _, name := range names(t, dir) {
		if strings.HasSuffix(name, ".ckpt") {
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := engine.Open(recoveryConfig(dir)); err == nil {
		t.Fatal("a log without its beginning was opened")
	}
	// A record that parses as a log record but not as an operation is refused as well.
	dir2 := filepath.Join(tmp, "bad2")
	log, err := wal.OpenCollect(dir2, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := log.Append(9, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = engine.Open(recoveryConfig(dir2))
	if err == nil || !strings.Contains(err.Error(), "recovery failed") {
		t.Fatalf("a record of an unknown type: %v", err)
	}
	// So is a record of a known type that does not hold what it must, and one that names an
	// asset the database does not have. The refused start gives the directory back each time.
	for i, record := range []struct {
		typ  byte
		body string
	}{
		{1, `{}`},
		{1, `{"now":1,"events":[{"id":"e","asset":"nobody","field":"demand","t":5,"q":1,"i":1}]}`},
		{1, `{"now":1,"events":[{"id":"e","asset":"a0","field":"flux","t":5,"q":1,"v":"1.5"}]}`},
		{1, `{"now":1,"events":[{"id":"e","asset":"a0","field":"demand","t":"5","q":1,"i":1}]}`},
		{1, `not json`},
		{2, `{"now":1}`},
		{2, `[{"op":"remove_asset","id":"nobody"}]`},
		{2, `{"now":1,"ops":[{"op":"add_asset","id":5}]}`},
		{1, `{"now":1,"events":[{"id":"e","asset":"a0","t":5,"q":1,"i":1}]}`},
		{1, `{"now":1,"events":[{"id":"e","asset":"a0","field":"demand","q":1,"i":1}]}`},
		{1, `{"now":1,"events":[{"id":"e","asset":"a0","field":"demand","t":5,"i":1}]}`},
		{1, `{"now":1,"events":[{"id":"e","asset":"a0","field":"pressure","t":5,"q":1,"v":"much"}]}`},
		{1, `{"now":1,"events":[{"id":"e","asset":"a0","field":"pressure","t":5,"q":1,"v":1.5}]}`},
		{1, `{"now":1,"events":[{"id":"e","asset":"a0","field":"demand","t":5,"q":1,"i":1.5}]}`},
		{1, `{"events":[{"id":"e","asset":"a0","field":"demand","t":5,"q":1,"i":1}]}`},
		{1, `{"now":1,"events":null}`},
		{2, `[5]`},
		{2, `[{"op":"add_asset"`},
		{2, `{"now":1,"ops":`},
		{2, `{"now":1,"ops":{"op":"add_asset","id":"a1","kind":"equipment"}}`},
		{2, `{"now":"then","ops":[{"op":"add_asset","id":"a1","kind":"equipment"}]}`},
		{2, `[{"op":"add_asset","id":"a1","kind":"pump"}]`},
		{3, `{}`},
	} {
		d := filepath.Join(tmp, fmt.Sprintf("bad-record-%d", i))
		log, err := wal.OpenCollect(d, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := log.Append(2, []byte(`[{"op":"add_asset","id":"a0","kind":"equipment"}]`)); err != nil {
			t.Fatal(err)
		}
		if _, err := log.Append(record.typ, []byte(record.body)); err != nil {
			t.Fatal(err)
		}
		if err := log.Close(); err != nil {
			t.Fatal(err)
		}
		for attempt := 0; attempt < 2; attempt++ {
			_, err = engine.Open(recoveryConfig(d))
			if err == nil || !strings.Contains(err.Error(), "recovery failed") {
				t.Fatalf("record %d (%s): %v", i, record.body, err)
			}
		}
	}
}
