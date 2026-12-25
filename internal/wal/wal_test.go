package wal_test

import (
	"bytes"
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/snclabs/plant-flow/internal/wal"
)

// The tests of this file are the Java WalTest.

const firstSegment = "wal-0000000000000000.log"

func b(s string) []byte {
	return []byte(s)
}

// names lists the files of dir in ascending order.
func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	slices.Sort(out)
	return out
}

// open opens the log of dir the collecting way and fails the test if that does not work.
func open(t *testing.T, dir string, sync bool) (*wal.Log, *wal.Recovered) {
	t.Helper()
	rec := &wal.Recovered{}
	log, err := wal.OpenCollect(dir, sync, rec)
	if err != nil {
		t.Fatalf("open %s: %v", dir, err)
	}
	return log, rec
}

// reopen opens and closes the log of dir and returns what recovery found.
func reopen(t *testing.T, dir string, sync bool) *wal.Recovered {
	t.Helper()
	log, rec := open(t, dir, sync)
	closeLog(t, log)
	return rec
}

func closeLog(t *testing.T, log *wal.Log) {
	t.Helper()
	if err := log.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func appendRec(t *testing.T, log *wal.Log, typ byte, body []byte) int64 {
	t.Helper()
	lsn, err := log.Append(typ, body)
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	return lsn
}

func checkpoint(t *testing.T, log *wal.Log, payload []byte) int64 {
	t.Helper()
	lsn, err := log.Checkpoint(payload)
	if err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	return lsn
}

// requireCorrupt checks that opening dir is refused with the corruption error.
func requireCorrupt(t *testing.T, dir string, sync bool, what string) {
	t.Helper()
	log, err := wal.OpenCollect(dir, sync, &wal.Recovered{})
	if err == nil {
		_ = log.Close()
		t.Fatalf("%s: open succeeded, want a corruption error", what)
	}
	var ce *wal.CorruptError
	if !errors.As(err, &ce) {
		t.Fatalf("%s: got %T %v, want *wal.CorruptError", what, err, err)
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o666); err != nil {
		t.Fatal(err)
	}
}

func remove(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func eq[T comparable](t *testing.T, want, got T, what string) {
	t.Helper()
	if want != got {
		t.Fatalf("%s: want %v, got %v", what, want, got)
	}
}

func TestRecordsComeBackInOrder(t *testing.T) {
	dir := t.TempDir()
	log, _ := open(t, dir, true)
	eq(t, 0, appendRec(t, log, 1, b("alpha")), "first LSN")
	eq(t, 1, appendRec(t, log, 2, b("")), "second LSN")
	eq(t, 2, appendRec(t, log, 1, make([]byte, 70_000)), "third LSN")
	eq(t, 3, log.NextLSN(), "next LSN")
	closeLog(t, log)

	log, rec := open(t, dir, true)
	defer log.Close()
	eq(t, 3, len(rec.Records), "records")
	eq(t, "alpha", string(rec.Records[0].Body), "body 0")
	eq(t, 2, rec.Records[1].Type, "type 1")
	eq(t, 0, len(rec.Records[1].Body), "body 1 length")
	eq(t, 70_000, len(rec.Records[2].Body), "body 2 length")
	eq(t, 2, rec.Records[2].LSN, "LSN 2")
	if rec.Checkpoint != nil {
		t.Fatalf("checkpoint: want nil, got %q", rec.Checkpoint)
	}
	eq(t, 0, rec.TornBytes, "torn bytes")
	eq(t, 3, appendRec(t, log, 1, b("more")), "LSN after reopen")
}

func TestATailCutAtAnyByteLosesOnlyTheUnfinishedRecord(t *testing.T) {
	dir := t.TempDir()
	var bodies [][]byte
	r := rand.New(rand.NewSource(5))
	log, _ := open(t, dir, false)
	for i := 0; i < 6; i++ {
		body := make([]byte, r.Intn(40))
		r.Read(body)
		bodies = append(bodies, body)
		appendRec(t, log, byte(1+i%2), body)
	}
	closeLog(t, log)
	full := readFile(t, filepath.Join(dir, firstSegment))
	for cut := 0; cut <= len(full); cut++ {
		d := filepath.Join(dir, "cut"+strconv.Itoa(cut))
		if err := os.MkdirAll(d, 0o777); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(d, firstSegment), full[:cut])
		log, rec := open(t, d, false)
		// Whole records before the cut survive, in order and unchanged.
		whole := 0
		pos := 0
		for whole < len(bodies) && pos+9+len(bodies[whole]) <= cut {
			pos += 9 + len(bodies[whole])
			whole++
		}
		eq(t, whole, len(rec.Records), "records, cut at "+strconv.Itoa(cut))
		for i := 0; i < whole; i++ {
			if !bytes.Equal(bodies[i], rec.Records[i].Body) {
				t.Fatalf("cut at %d: body %d changed", cut, i)
			}
		}
		eq(t, int64(cut-pos), rec.TornBytes, "torn bytes, cut at "+strconv.Itoa(cut))
		// The torn bytes are gone, so the next append continues a clean log.
		eq(t, int64(whole), appendRec(t, log, 1, b("next")), "LSN after cut at "+strconv.Itoa(cut))
		closeLog(t, log)

		again := reopen(t, d, false)
		eq(t, 0, again.TornBytes, "torn bytes of the second open, cut at "+strconv.Itoa(cut))
		eq(t, "next", string(again.Records[len(again.Records)-1].Body), "last record, cut at "+strconv.Itoa(cut))
	}
}

func TestAFlippedBitInTheLastRecordDropsItButEarlierDamageIsCorruption(t *testing.T) {
	dir := t.TempDir()
	log, _ := open(t, dir, false)
	appendRec(t, log, 1, b("first-record"))
	appendRec(t, log, 1, b("second-record"))
	closeLog(t, log)
	seg := filepath.Join(dir, firstSegment)
	data := readFile(t, seg)
	lastBad := bytes.Clone(data)
	lastBad[len(data)-3] ^= 0x10
	writeFile(t, seg, lastBad)
	rec := reopen(t, dir, false)
	eq(t, 1, len(rec.Records), "records")
	if rec.TornBytes <= 0 {
		t.Fatalf("torn bytes: want > 0, got %d", rec.TornBytes)
	}

	// Damage in a segment that is not the last one cannot be a torn write.
	d2 := filepath.Join(dir, "two")
	log, _ = open(t, d2, false)
	appendRec(t, log, 1, b("first-record"))
	checkpoint(t, log, b("state"))
	appendRec(t, log, 1, b("after"))
	closeLog(t, log)
	first := filepath.Join(d2, firstSegment)
	f := readFile(t, first)
	f[12] ^= 0x01
	writeFile(t, first, f)
	// The newest checkpoint does not need that segment, so recovery still works ...
	ok := reopen(t, d2, false)
	eq(t, 1, len(ok.Records), "records after the checkpoint")
	eq(t, 1, ok.DamagedOldSegments, "damaged old segments")
	// ... but without the checkpoint the damaged record would have to be replayed: refuse.
	remove(t, filepath.Join(d2, "checkpoint-0000000000000001.ckpt"))
	requireCorrupt(t, d2, false, "damage in an older segment that is needed")
}

func TestACheckpointShortensReplayAndRotatesSegments(t *testing.T) {
	dir := t.TempDir()
	log, _ := open(t, dir, true)
	appendRec(t, log, 1, b("a"))
	appendRec(t, log, 1, b("b"))
	eq(t, 2, checkpoint(t, log, b("ckpt-2")), "first checkpoint")
	appendRec(t, log, 1, b("c"))
	eq(t, 3, checkpoint(t, log, b("ckpt-3")), "second checkpoint")
	appendRec(t, log, 1, b("d"))
	eq(t, 4, checkpoint(t, log, b("ckpt-4")), "third checkpoint")
	appendRec(t, log, 1, b("e"))
	closeLog(t, log)
	// Two checkpoints are kept, and only the segments they need.
	want := []string{"LOCK", "checkpoint-0000000000000003.ckpt", "checkpoint-0000000000000004.ckpt", "wal-0000000000000003.log", "wal-0000000000000004.log"}
	if got := names(t, dir); !slices.Equal(want, got) {
		t.Fatalf("files: want %v, got %v", want, got)
	}
	rec := reopen(t, dir, true)
	eq(t, 4, rec.CheckpointLSN, "checkpoint LSN")
	eq(t, "ckpt-4", string(rec.Checkpoint), "checkpoint")
	eq(t, 1, len(rec.Records), "records")
	eq(t, 4, rec.Records[0].LSN, "LSN")
	eq(t, "e", string(rec.Records[0].Body), "body")
}

func TestADamagedCheckpointFallsBackToThePreviousOne(t *testing.T) {
	dir := t.TempDir()
	log, _ := open(t, dir, true)
	appendRec(t, log, 1, b("a"))
	checkpoint(t, log, b("ckpt-1"))
	appendRec(t, log, 1, b("b"))
	checkpoint(t, log, b("ckpt-2"))
	appendRec(t, log, 1, b("c"))
	closeLog(t, log)
	newest := filepath.Join(dir, "checkpoint-0000000000000002.ckpt")
	data := readFile(t, newest)
	data[len(data)-1] ^= 0x7f
	writeFile(t, newest, data)
	rec := reopen(t, dir, true)
	eq(t, 1, rec.BadCheckpoints, "bad checkpoints")
	eq(t, 1, rec.CheckpointLSN, "checkpoint LSN")
	eq(t, "ckpt-1", string(rec.Checkpoint), "checkpoint")
	eq(t, 2, len(rec.Records), "records")
	eq(t, "b", string(rec.Records[0].Body), "first record")
	// A truncated checkpoint and one with a wrong magic are passed over the same way.
	writeFile(t, newest, data[:10])
	rec = reopen(t, dir, true)
	eq(t, 1, rec.CheckpointLSN, "checkpoint LSN with a truncated newer one")
	writeFile(t, newest, b("garbage-garbage-garbage-garbage"))
	rec = reopen(t, dir, true)
	eq(t, 1, rec.CheckpointLSN, "checkpoint LSN with a newer one of garbage")
}

func TestMissingRecordsAreCorruptionNotAnEmptyDatabase(t *testing.T) {
	dir := t.TempDir()
	log, _ := open(t, dir, true)
	appendRec(t, log, 1, b("a"))
	checkpoint(t, log, b("ckpt-1"))
	appendRec(t, log, 1, b("b"))
	checkpoint(t, log, b("ckpt-2"))
	appendRec(t, log, 1, b("c"))
	closeLog(t, log)
	// Both checkpoints lost: the remaining segments start at LSN 1, record 0 is gone.
	remove(t, filepath.Join(dir, "checkpoint-0000000000000001.ckpt"))
	remove(t, filepath.Join(dir, "checkpoint-0000000000000002.ckpt"))
	if !exists(filepath.Join(dir, "wal-0000000000000001.log")) {
		t.Fatalf("wal-0000000000000001.log is missing: %v", names(t, dir))
	}
	if exists(filepath.Join(dir, firstSegment)) {
		t.Fatalf("%s is still there: %v", firstSegment, names(t, dir))
	}
	requireCorrupt(t, dir, true, "records before the first segment are missing")
}

func TestAGapBetweenSegmentsIsCorruption(t *testing.T) {
	dir := t.TempDir()
	log, _ := open(t, dir, true)
	appendRec(t, log, 1, b("a"))
	closeLog(t, log)
	writeFile(t, filepath.Join(dir, "wal-0000000000000005.log"), nil)
	requireCorrupt(t, dir, true, "a gap between segments")
}

func TestForeignFilesAreIgnored(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "wal-notanumber.log"), b("x"))
	writeFile(t, filepath.Join(dir, "audit.log"), b("x"))
	writeFile(t, filepath.Join(dir, "checkpoint.tmp"), b("half written"))
	log, _ := open(t, dir, true)
	defer log.Close()
	eq(t, 0, appendRec(t, log, 1, b("a")), "first LSN")
}
