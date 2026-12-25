package wal_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/snclabs/plant-flow/internal/wal"
)

// The tests of this file are the parts of the Java DurabilityTest that work at the level of the
// log alone, followed by a few more about the same guarantees.

// faults is a device that can be made to fail.
type faults struct {
	failSync     bool
	halfWrite    bool
	failTruncate bool
	writeErr     error
}

func (f *faults) Write(length int) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	if f.halfWrite {
		return length / 2, nil
	}
	return length, nil
}

func (f *faults) Sync() error {
	if f.failSync {
		return errors.New("Input/output error (injected)")
	}
	return nil
}

func (f *faults) Truncate() error {
	if f.failTruncate {
		return errors.New("Input/output error (injected)")
	}
	return nil
}

func (f *faults) heal() {
	*f = faults{}
}

// funcSink is a sink made of two functions; a nil function accepts and ignores.
type funcSink struct {
	checkpoint func(lsn int64, payload []byte) error
	record     func(r wal.Record) error
}

func (s funcSink) Checkpoint(lsn int64, payload []byte) error {
	if s.checkpoint == nil {
		return nil
	}
	return s.checkpoint(lsn, payload)
}

func (s funcSink) Record(r wal.Record) error {
	if s.record == nil {
		return nil
	}
	return s.record(r)
}

func walSegments(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	for _, n := range names(t, dir) {
		if strings.HasPrefix(n, "wal-") {
			out = append(out, n)
		}
	}
	return out
}

func bodies(rec *wal.Recovered) []string {
	out := make([]string, 0, len(rec.Records))
	for _, r := range rec.Records {
		out = append(out, string(r.Body))
	}
	return out
}

// ------------------------------------------------- damage is not a torn tail ---

func TestDamageInTheMiddleOfTheLastSegmentStopsTheStartAndChangesNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "mid")
	log, _ := open(t, dir, true)
	appendRec(t, log, 2, b(`{"now":1700003600000,"ops":[{"op":"add_asset","id":"EQ","kind":"equipment","zone":"z"}]}`))
	for i := 1; i <= 10; i++ {
		body := fmt.Sprintf(`{"now":1700003600000,"events":[{"id":"e%d","asset":"EQ","field":"demand","t":%d,"q":1,"i":%d}]}`, i, 1_700_000_000_000+int64(i)*1000, i*1000)
		appendRec(t, log, 1, b(body))
	}
	closeLog(t, log)
	seg := filepath.Join(dir, firstSegment)
	good := readFile(t, seg)
	firstLen := int(binary.BigEndian.Uint32(good))
	// One flipped bit in each record but the last, one record at a time: intact, acknowledged
	// records follow it every time.
	var starts []int
	for pos := 0; pos < len(good); {
		starts = append(starts, pos)
		pos += 8 + int(binary.BigEndian.Uint32(good[pos:]))
	}
	eq(t, 11, len(starts), "records")
	eq(t, 8+firstLen, starts[1], "start of the second record")
	for r := 0; r < len(starts)-1; r++ {
		for _, offset := range []int{0, 5, 9, 13} {
			bad := bytes.Clone(good)
			bad[starts[r]+offset] ^= 0x01
			writeFile(t, seg, bad)
			requireCorrupt(t, dir, true, fmt.Sprintf("record %d byte %d", r, offset))
			if !bytes.Equal(bad, readFile(t, seg)) {
				t.Fatalf("record %d byte %d: a refused start must not change the log", r, offset)
			}
		}
	}
	// The same flip in the last record is what a crash in the middle of a write leaves behind:
	// that commit was never acknowledged, and it alone is dropped.
	lastStart := starts[len(starts)-1]
	for _, offset := range []int{0, 5, 9, 13} {
		torn := bytes.Clone(good)
		torn[lastStart+offset] ^= 0x01
		writeFile(t, seg, torn)
		rec := reopen(t, dir, true)
		eq(t, 10, len(rec.Records), fmt.Sprintf("records, last record byte %d", offset))
		eq(t, int64(len(good)-lastStart), rec.TornBytes, fmt.Sprintf("torn bytes, last record byte %d", offset))
		if !bytes.Equal(good[:lastStart], readFile(t, seg)) {
			t.Fatalf("last record byte %d: only the torn record may be dropped", offset)
		}
	}
	writeFile(t, seg, good)
	rec := reopen(t, dir, true)
	eq(t, 11, len(rec.Records), "records of the undamaged log")
	eq(t, 0, rec.TornBytes, "torn bytes of the undamaged log")
}

func TestATailOfZerosOrOfHalfARecordIsDropped(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tail")
	log, _ := open(t, dir, true)
	appendRec(t, log, 1, b("one"))
	appendRec(t, log, 1, b("two"))
	closeLog(t, log)
	seg := filepath.Join(dir, firstSegment)
	good := readFile(t, seg)
	for _, tail := range [][]byte{make([]byte, 4096), {0, 0, 0, 9, 1, 2}, {0, 0, 0, 9, 1, 2, 3, 4, 1, 'x'}} {
		writeFile(t, seg, slices.Concat(good, tail))
		rec := reopen(t, dir, true)
		eq(t, 2, len(rec.Records), "records")
		eq(t, int64(len(tail)), rec.TornBytes, "torn bytes")
		eq(t, len(good), len(readFile(t, seg)), "segment size")
	}
}

// ---------------------------------------------------- one owner at a time ---

func TestADataDirectoryHasOneOwnerAtATime(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "two")
	a, _ := open(t, dir, true)
	appendRec(t, a, 2, b("A1"))
	second, err := wal.OpenCollect(dir, true, &wal.Recovered{})
	if err == nil {
		_ = second.Close()
		t.Fatal("a second open of the same directory succeeded")
	}
	if !strings.Contains(err.Error(), "in use") {
		t.Fatalf("second open: %v", err)
	}
	// The refused open changed nothing and the owner goes on.
	eq(t, 1, appendRec(t, a, 1, b("e1")), "LSN after the refused open")
	closeLog(t, a)
	// Closing gives the directory back.
	again, rec := open(t, dir, true)
	if got := bodies(rec); !slices.Equal([]string{"A1", "e1"}, got) {
		t.Fatalf("records: %v", got)
	}
	closeLog(t, again)
	// So does an open that failed halfway.
	writeFile(t, filepath.Join(dir, "wal-0000000000000007.log"), nil)
	if log, err := wal.OpenCollect(dir, true, &wal.Recovered{}); err == nil {
		_ = log.Close()
		t.Fatal("an open with a gap in the log succeeded")
	}
	remove(t, filepath.Join(dir, "wal-0000000000000007.log"))
	closeLog(t, reopenLog(t, dir))
	if !slices.Contains(names(t, dir), "LOCK") {
		t.Fatalf("no LOCK file: %v", names(t, dir))
	}
}

func reopenLog(t *testing.T, dir string) *wal.Log {
	t.Helper()
	log, _ := open(t, dir, true)
	return log
}

// -------------------------------------------------------- segment size ---

func TestTheLogIsCutIntoSegmentsOfBoundedSizeAndReadBackRecordByRecord(t *testing.T) {
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "segments")
	opt := wal.DefaultOptions()
	opt.Sync = false
	opt.SegmentBytes = 4096
	var want [][]byte
	ignore := funcSink{}
	log, err := wal.Open(dir, opt, &wal.Recovered{}, ignore)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		body := bytes.Repeat([]byte{byte(i)}, 100+(i*37)%900)
		want = append(want, body)
		eq(t, int64(i), appendRec(t, log, 1, body), "LSN")
	}
	// A record larger than a segment gets a segment of its own.
	big := make([]byte, 20_000)
	want = append(want, big)
	appendRec(t, log, 2, big)
	closeLog(t, log)
	if segments := len(walSegments(t, dir)); segments <= 20 {
		t.Fatalf("segments: %d", segments)
	}
	for _, n := range walSegments(t, dir) {
		info, err := os.Stat(filepath.Join(dir, n))
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() > 4096 && info.Size() != 20_009 {
			t.Fatalf("%s has %d bytes", n, info.Size())
		}
	}
	var seen []wal.Record
	rec := &wal.Recovered{}
	log, err = wal.Open(dir, opt, rec, funcSink{record: func(r wal.Record) error {
		seen = append(seen, r)
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	eq(t, len(want), len(seen), "records seen")
	eq(t, int64(len(want)), rec.Replayed, "records replayed")
	if len(rec.Records) != 0 {
		t.Fatal("a caller that takes records one by one is not also handed a list")
	}
	for i := range want {
		eq(t, int64(i), seen[i].LSN, "LSN")
		if !bytes.Equal(want[i], seen[i].Body) {
			t.Fatalf("body %d changed", i)
		}
	}
	// A checkpoint lets all of them go.
	checkpoint(t, log, b("state"))
	checkpoint(t, log, b("state"))
	closeLog(t, log)
	if segs := walSegments(t, dir); len(segs) != 1 {
		t.Fatalf("segments after two checkpoints: %v", names(t, dir))
	}
	// A segment in the middle that went missing is noticed.
	dir2 := filepath.Join(tmp, "gap")
	l2, err := wal.Open(dir2, opt, &wal.Recovered{}, ignore)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		appendRec(t, l2, 1, make([]byte, 900))
	}
	closeLog(t, l2)
	segs := walSegments(t, dir2)
	remove(t, filepath.Join(dir2, segs[len(segs)/2]))
	l3, err := wal.Open(dir2, opt, &wal.Recovered{}, ignore)
	if err == nil {
		_ = l3.Close()
		t.Fatal("a log with a missing segment was opened")
	}
	var ce *wal.CorruptError
	if !errors.As(err, &ce) {
		t.Fatalf("got %T %v, want *wal.CorruptError", err, err)
	}
}

// ------------------------------------------------------- a failing device ---

func TestACommitThatFailedIsNotThereAfterARestart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "refused")
	f := &faults{}
	opt := wal.DefaultOptions()
	opt.Faults = f
	log, err := wal.Open(dir, opt, &wal.Recovered{}, funcSink{})
	if err != nil {
		t.Fatal(err)
	}
	appendRec(t, log, 2, b("topology"))
	appendRec(t, log, 1, b("e1"))
	// The device runs out of room in the middle of a record; the rest can be taken back.
	f.halfWrite = true
	if lsn, err := log.Append(1, b("e2 with 999")); err == nil {
		t.Fatalf("a half-written record was acknowledged as LSN %d", lsn)
	} else if lsn != -1 {
		t.Fatalf("a failed append returned LSN %d", lsn)
	}
	f.heal()
	// Nothing of it is left, so the log goes on.
	eq(t, "", log.Failure(), "failure")
	eq(t, 2, log.NextLSN(), "next LSN after the refused record")
	eq(t, 2, appendRec(t, log, 1, b("e3")), "LSN of the next record")
	// The refused record may be sent again.
	eq(t, 3, appendRec(t, log, 1, b("e2")), "LSN of the repeated record")
	// A write that the device refuses outright is taken back the same way.
	f.writeErr = errors.New("No space left on device (injected)")
	if _, err := log.Append(1, b("e5")); !errors.Is(err, f.writeErr) {
		t.Fatalf("refused write: %v", err)
	}
	f.heal()
	eq(t, "", log.Failure(), "failure after a refused write")
	eq(t, 4, appendRec(t, log, 1, b("e4")), "LSN after a refused write")
	closeLog(t, log)

	rec := reopen(t, dir, true)
	if got := bodies(rec); !slices.Equal([]string{"topology", "e1", "e3", "e2", "e4"}, got) {
		t.Fatalf("records after the restart: %v", got)
	}
	eq(t, 0, rec.TornBytes, "torn bytes")
}

func TestWhenTheLogCannotBeTrustedItStopsInsteadOfDriftingFromMemory(t *testing.T) {
	tmp := t.TempDir()
	for _, how := range []string{"sync", "sync+truncate", "half+truncate"} {
		dir := filepath.Join(tmp, "stop-"+strings.ReplaceAll(how, "+", "-"))
		f := &faults{}
		opt := wal.DefaultOptions()
		opt.Faults = f
		log, err := wal.Open(dir, opt, &wal.Recovered{}, funcSink{})
		if err != nil {
			t.Fatal(err)
		}
		appendRec(t, log, 2, b("topology"))
		appendRec(t, log, 1, b("e1"))
		f.failSync = strings.HasPrefix(how, "sync")
		f.halfWrite = strings.HasPrefix(how, "half")
		f.failTruncate = strings.HasSuffix(how, "truncate")
		if _, err := log.Append(1, b("e2 with 999")); err == nil {
			t.Fatalf("%s: the append succeeded", how)
		}
		f.heal()
		// The device said it could not make the record durable, or the record could not be
		// taken back: what is on disk is no longer known. Every later commit is refused, so
		// nothing is acknowledged on top of it.
		for i := 0; i < 2; i++ {
			_, err = log.Append(1, b("e3"))
			if err == nil || !strings.Contains(err.Error(), "reopen") {
				t.Fatalf("%s: append after the failure: %v", how, err)
			}
		}
		_, err = log.Checkpoint(b("state"))
		if err == nil || !strings.Contains(err.Error(), "reopen") {
			t.Fatalf("%s: checkpoint after the failure: %v", how, err)
		}
		if log.Failure() == "" {
			t.Fatalf("%s: no failure is reported", how)
		}
		eq(t, 2, log.NextLSN(), how+": next LSN")
		closeLog(t, log)
		for _, n := range names(t, dir) {
			if strings.HasPrefix(n, "checkpoint") {
				t.Fatalf("%s: a refused checkpoint left %s", how, n)
			}
		}
		// A restart opens, and holds only commits that were acknowledged, plus at most the one
		// whose outcome the caller was told is unknown.
		log, rec := open(t, dir, true)
		want := []string{"topology", "e1"}
		if how == "sync+truncate" {
			// The record was written whole and could not be taken back.
			want = append(want, "e2 with 999")
		}
		if got := bodies(rec); !slices.Equal(want, got) {
			t.Fatalf("%s: records after the restart: want %v, got %v", how, want, got)
		}
		if torn := rec.TornBytes > 0; torn != (how == "half+truncate") {
			t.Fatalf("%s: torn bytes: %d", how, rec.TornBytes)
		}
		eq(t, "", log.Failure(), how+": failure after the restart")
		eq(t, int64(len(want)), appendRec(t, log, 1, b("e4")), how+": LSN after the restart")
		closeLog(t, log)
		rec = reopen(t, dir, true)
		eq(t, "e4", string(rec.Records[len(rec.Records)-1].Body), how+": last record")
		eq(t, len(want)+1, len(rec.Records), how+": records")
	}
}

func TestAFailedSyncAtACheckpointOrAtANewSegmentStopsTheLog(t *testing.T) {
	tmp := t.TempDir()
	// Before a checkpoint is written, the records it stands for are forced to the device.
	f := &faults{}
	opt := wal.DefaultOptions()
	opt.Sync = false
	opt.Faults = f
	dir := filepath.Join(tmp, "checkpoint")
	log, err := wal.Open(dir, opt, &wal.Recovered{}, funcSink{})
	if err != nil {
		t.Fatal(err)
	}
	appendRec(t, log, 1, b("a"))
	f.failSync = true
	if _, err := log.Checkpoint(b("state")); err == nil {
		t.Fatal("the checkpoint succeeded")
	}
	f.heal()
	if log.Failure() == "" {
		t.Fatal("no failure is reported")
	}
	if _, err := log.Append(1, b("b")); err == nil || !strings.Contains(err.Error(), "reopen") {
		t.Fatalf("append after the failure: %v", err)
	}
	closeLog(t, log)
	if got := names(t, dir); !slices.Equal([]string{"LOCK", firstSegment}, got) {
		t.Fatalf("files: %v", got)
	}
	// So is a segment before the next one is started.
	opt.SegmentBytes = 64
	dir = filepath.Join(tmp, "segment")
	log, err = wal.Open(dir, opt, &wal.Recovered{}, funcSink{})
	if err != nil {
		t.Fatal(err)
	}
	appendRec(t, log, 1, make([]byte, 40))
	f.failSync = true
	if _, err := log.Append(1, make([]byte, 40)); err == nil {
		t.Fatal("the append succeeded")
	}
	f.heal()
	if !strings.Contains(log.Failure(), "new segment") {
		t.Fatalf("failure: %q", log.Failure())
	}
	closeLog(t, log)
	rec := reopen(t, dir, true)
	eq(t, 1, len(rec.Records), "records")
}

func TestACheckpointThatCannotBeWrittenDoesNotStopTheLog(t *testing.T) {
	// The log-level core of aCommitIsNotReportedAsFailedBecauseTheCheckpointAfterItFailed.
	dir := filepath.Join(t.TempDir(), "ckpt-fail")
	log, _ := open(t, dir, true)
	appendRec(t, log, 1, b("a"))
	// Any failure of the checkpoint write will do; a full disk is the usual one.
	if err := os.Mkdir(filepath.Join(dir, "checkpoint.tmp"), 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := log.Checkpoint(b("state")); err == nil {
		t.Fatal("the checkpoint succeeded")
	}
	eq(t, "", log.Failure(), "failure")
	eq(t, 1, appendRec(t, log, 1, b("b")), "LSN after the failed checkpoint")
	remove(t, filepath.Join(dir, "checkpoint.tmp"))
	eq(t, 2, checkpoint(t, log, b("state")), "checkpoint")
	closeLog(t, log)
	rec := reopen(t, dir, true)
	eq(t, 2, rec.CheckpointLSN, "checkpoint LSN")
	eq(t, 0, len(rec.Records), "records")
}

// ------------------------------------------------------------- checkpoints ---

func TestTwoUsableCheckpointsAreKeptAlsoAfterOneWasDamaged(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "bad-ckpt")
	log, _ := open(t, dir, true)
	appendRec(t, log, 1, b("a"))
	checkpoint(t, log, b("ckpt-1"))
	appendRec(t, log, 1, b("b"))
	checkpoint(t, log, b("ckpt-2"))
	appendRec(t, log, 1, b("c"))
	closeLog(t, log)
	second := filepath.Join(dir, "checkpoint-0000000000000002.ckpt")
	d := readFile(t, second)
	d[len(d)-1] ^= 0x7f
	writeFile(t, second, d)
	log, rec := open(t, dir, true)
	eq(t, 1, rec.CheckpointLSN, "fell back to the previous checkpoint")
	eq(t, 1, rec.BadCheckpoints, "bad checkpoints")
	eq(t, 2, len(rec.Records), "records")
	// The damaged file is set aside, not counted as one of the two that are kept.
	if !slices.Contains(names(t, dir), "checkpoint-0000000000000002.ckpt.bad") {
		t.Fatalf("the damaged checkpoint was not set aside: %v", names(t, dir))
	}
	appendRec(t, log, 1, b("d"))
	checkpoint(t, log, b("ckpt-4"))
	closeLog(t, log)
	if !slices.Contains(names(t, dir), "checkpoint-0000000000000001.ckpt") {
		t.Fatalf("the last good checkpoint must stay: %v", names(t, dir))
	}
	// If the newest is damaged as well, there is still one to fall back to, with its log.
	newest := filepath.Join(dir, "checkpoint-0000000000000004.ckpt")
	d = readFile(t, newest)
	d[len(d)-1] ^= 0x7f
	writeFile(t, newest, d)
	rec = reopen(t, dir, true)
	eq(t, 1, rec.CheckpointLSN, "checkpoint LSN")
	eq(t, "ckpt-1", string(rec.Checkpoint), "checkpoint")
	eq(t, 3, len(rec.Records), "records")
}

func TestACheckpointThatPassesItsChecksumButCannotBeLoadedIsPassedOverToo(t *testing.T) {
	// The log-level core of the Java test of this name: the sink refuses the newest checkpoint.
	dir := filepath.Join(t.TempDir(), "unloadable")
	log, _ := open(t, dir, true)
	appendRec(t, log, 1, b("e1"))
	checkpoint(t, log, b(`{"format":1}`))
	appendRec(t, log, 1, b("e2"))
	// A later checkpoint, correctly framed, whose content the caller cannot read.
	checkpoint(t, log, b(`{"format":99}`))
	closeLog(t, log)
	var offered []int64
	var loaded string
	var records []string
	rec := &wal.Recovered{}
	log, err := wal.Open(dir, wal.DefaultOptions(), rec, funcSink{
		checkpoint: func(lsn int64, payload []byte) error {
			offered = append(offered, lsn)
			if strings.Contains(string(payload), "99") {
				return errors.New("unknown checkpoint format 99")
			}
			loaded = string(payload)
			return nil
		},
		record: func(r wal.Record) error {
			records = append(records, string(r.Body))
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	closeLog(t, log)
	if !slices.Equal([]int64{2, 1}, offered) {
		t.Fatalf("checkpoints offered: %v", offered)
	}
	eq(t, `{"format":1}`, loaded, "checkpoint loaded")
	eq(t, 1, rec.BadCheckpoints, "bad checkpoints")
	eq(t, 1, rec.CheckpointLSN, "checkpoint LSN")
	eq(t, 1, rec.Replayed, "records replayed")
	if !slices.Equal([]string{"e2"}, records) {
		t.Fatalf("records: %v", records)
	}
	if rec.Checkpoint != nil || rec.Records != nil {
		t.Fatal("only the collecting open keeps the checkpoint and the records")
	}
	if !slices.Contains(names(t, dir), "checkpoint-0000000000000002.ckpt.bad") {
		t.Fatalf("the refused checkpoint was not set aside: %v", names(t, dir))
	}
}

func TestWithSyncOffACrashAtACheckpointLeavesADirectoryThatOpens(t *testing.T) {
	// The log-level core of the Java test of this name.
	dir := filepath.Join(t.TempDir(), "nosync")
	log, _ := open(t, dir, false)
	for i := 0; i < 4; i++ {
		appendRec(t, log, 1, b("r"))
	}
	checkpoint(t, log, b("state"))
	closeLog(t, log)
	// The checkpoint is written only after the records it stands for were forced to the device,
	// so the old segment cannot be behind it. What may be lost after it is the new, empty one.
	remove(t, filepath.Join(dir, "wal-0000000000000004.log"))
	log, rec := open(t, dir, false)
	eq(t, 4, rec.CheckpointLSN, "checkpoint LSN")
	eq(t, 0, len(rec.Records), "records")
	eq(t, 4, appendRec(t, log, 1, b("next")), "LSN after the restart")
	closeLog(t, log)
	rec = reopen(t, dir, false)
	eq(t, 1, len(rec.Records), "records after the second restart")
	eq(t, 4, rec.Records[0].LSN, "LSN after the second restart")
}

func TestFilesThatCannotBeRemovedDoNotFailACheckpoint(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tidy")
	log, _ := open(t, dir, true)
	defer log.Close()
	// Something the tidying up after a checkpoint wants to remove and cannot.
	stuck := filepath.Join(dir, "checkpoint-0000000000000000.ckpt.bad")
	if err := os.Mkdir(stuck, 0o777); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(stuck, "keep"), b("x"))
	for i := 0; i < 3; i++ {
		appendRec(t, log, 1, b("r"))
		eq(t, int64(i+1), checkpoint(t, log, b("state")), "checkpoint")
	}
	eq(t, "", log.Failure(), "failure")
	// From here on the checkpoint is complete; failing to tidy up must not fail it. Files that
	// could not be removed are removed by a later checkpoint.
	remove(t, filepath.Join(stuck, "keep"))
	appendRec(t, log, 1, b("r"))
	eq(t, 4, checkpoint(t, log, b("state")), "checkpoint")
	want := []string{"LOCK", "checkpoint-0000000000000003.ckpt", "checkpoint-0000000000000004.ckpt", "wal-0000000000000003.log", "wal-0000000000000004.log"}
	if got := names(t, dir); !slices.Equal(want, got) {
		t.Fatalf("files: want %v, got %v", want, got)
	}
}

// ------------------------------------------------------------ more of the same ---

func TestASinkErrorStopsRecoveryAndGivesTheDirectoryBack(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sink")
	log, _ := open(t, dir, true)
	appendRec(t, log, 1, b("a"))
	appendRec(t, log, 1, b("b"))
	appendRec(t, log, 1, b("c"))
	closeLog(t, log)
	before := readFile(t, filepath.Join(dir, firstSegment))
	refused := errors.New("cannot replay b")
	var seen []int64
	rec := &wal.Recovered{}
	log, err := wal.Open(dir, wal.DefaultOptions(), rec, funcSink{record: func(r wal.Record) error {
		seen = append(seen, r.LSN)
		if string(r.Body) == "b" {
			return refused
		}
		return nil
	}})
	if err == nil {
		_ = log.Close()
		t.Fatal("the open succeeded")
	}
	if !errors.Is(err, refused) {
		t.Fatalf("open: %v", err)
	}
	if !slices.Equal([]int64{0, 1}, seen) {
		t.Fatalf("records seen: %v", seen)
	}
	eq(t, 1, rec.Replayed, "records replayed before the error")
	if !bytes.Equal(before, readFile(t, filepath.Join(dir, firstSegment))) {
		t.Fatal("a refused start must not change the log")
	}
	// A sink that panics does not keep the directory either.
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the panic of the sink was swallowed")
			}
		}()
		_, _ = wal.Open(dir, wal.DefaultOptions(), nil, funcSink{record: func(wal.Record) error { panic("sink") }})
	}()
	eq(t, 3, len(reopen(t, dir, true).Records), "records")
}

func TestDamageThatCannotBeToldApartFromATornWriteIsCorruption(t *testing.T) {
	// The scan for an intact record behind the damage has a work budget; a tail that would
	// take more than that to rule out is not dropped.
	dir := filepath.Join(t.TempDir(), "budget")
	log, _ := open(t, dir, true)
	appendRec(t, log, 1, b("a"))
	closeLog(t, log)
	seg := filepath.Join(dir, firstSegment)
	good := readFile(t, seg)
	// Every fourth byte starts something that reads as the header of a 4096 byte record.
	bad := slices.Concat(good, bytes.Repeat([]byte{0, 0, 0x10, 0}, 16*1024))
	writeFile(t, seg, bad)
	log, err := wal.OpenCollect(dir, true, &wal.Recovered{})
	if err == nil {
		_ = log.Close()
		t.Fatal("the open succeeded")
	}
	var ce *wal.CorruptError
	if !errors.As(err, &ce) || !strings.Contains(ce.Message, "cannot be told apart") {
		t.Fatalf("open: %v", err)
	}
	if !bytes.Equal(bad, readFile(t, seg)) {
		t.Fatal("a refused start must not change the log")
	}
}

func TestCloseIsIdempotentAndAClosedLogRefusesWrites(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "closed")
	log, _ := open(t, dir, true)
	appendRec(t, log, 1, b("a"))
	closeLog(t, log)
	closeLog(t, log)
	if _, err := log.Append(1, b("b")); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("append to a closed log: %v", err)
	}
	if _, err := log.Checkpoint(b("state")); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("checkpoint of a closed log: %v", err)
	}
	eq(t, 1, log.NextLSN(), "next LSN")
	eq(t, "", log.Failure(), "failure")
	eq(t, 1, len(reopen(t, dir, true).Records), "records")
}

func TestOptionsAreChecked(t *testing.T) {
	def := wal.DefaultOptions()
	if !def.Sync || def.SegmentBytes != 64*1024*1024 || def.Faults != nil {
		t.Fatalf("default options: %+v", def)
	}
	eq(t, 256*1024*1024, wal.MaxRecord, "largest record")
	dir := filepath.Join(t.TempDir(), "options")
	if log, err := wal.Open(dir, wal.Options{Sync: true}, &wal.Recovered{}, funcSink{}); err == nil {
		_ = log.Close()
		t.Fatal("a segment size of 0 was accepted")
	}
	if exists(dir) {
		t.Fatal("a refused configuration created the directory")
	}
}

func TestAppendsFromManyGoroutinesGetTheirOwnLSNs(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "many")
	opt := wal.DefaultOptions()
	opt.Sync = false
	opt.SegmentBytes = 512
	log, err := wal.Open(dir, opt, nil, funcSink{})
	if err != nil {
		t.Fatal(err)
	}
	const writers, each = 8, 50
	var wg sync.WaitGroup
	lsns := make([][]int64, writers)
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < each; i++ {
				lsn, err := log.Append(byte(w+1), fmt.Appendf(nil, "%d/%d", w, i))
				if err != nil {
					t.Error(err)
					return
				}
				lsns[w] = append(lsns[w], lsn)
				if i%20 == 7 {
					if _, err := log.Checkpoint(b("state")); err != nil {
						t.Error(err)
						return
					}
				}
				_ = log.NextLSN()
				_ = log.Failure()
			}
		}()
	}
	wg.Wait()
	closeLog(t, log)
	// Every record is at the LSN its writer was told. The checkpoints removed the older ones.
	told := map[int64]string{}
	for w := range lsns {
		for i, lsn := range lsns[w] {
			if _, twice := told[lsn]; twice {
				t.Fatalf("LSN %d was given out twice", lsn)
			}
			told[lsn] = fmt.Sprintf("%d/%d", w, i)
		}
	}
	eq(t, writers*each, len(told), "LSNs given out")
	rec := reopen(t, dir, false)
	for _, r := range rec.Records {
		eq(t, told[r.LSN], string(r.Body), fmt.Sprintf("record at LSN %d", r.LSN))
	}
	eq(t, int64(writers*each), rec.CheckpointLSN+int64(len(rec.Records)), "end of the log")
}
