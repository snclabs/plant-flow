package wal_test

import (
	"bytes"
	"path/filepath"
	"slices"
	"testing"

	"github.com/snclabs/plant-flow/internal/wal"
)

// The on-disk format, spelled out byte by byte, so that it cannot drift from what the Java
// version writes: a data directory of either version must open with the other.

// crc32c computes CRC-32C (Castagnoli) bit by bit, on purpose without hash/crc32.
func crc32c(data []byte) uint32 {
	crc := ^uint32(0)
	for _, c := range data {
		crc ^= uint32(c)
		for i := 0; i < 8; i++ {
			if crc&1 != 0 {
				crc = crc>>1 ^ 0x82F63B78 // the Castagnoli polynomial, bits reversed
			} else {
				crc >>= 1
			}
		}
	}
	return ^crc
}

func be32(v uint32) []byte {
	return []byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}
}

// frame builds a record by hand: length(4, big endian) crc32c(4) type(1) body, where the length
// counts the type byte and the body and the checksum covers the same bytes.
func frame(crc uint32, typ byte, body []byte) []byte {
	return slices.Concat(be32(uint32(len(body)+1)), be32(crc), []byte{typ}, body)
}

func TestTheOnDiskFormatIsFixed(t *testing.T) {
	// Check values of CRC-32C that do not come from this code base: the check value of the
	// polynomial's catalogue entry ("123456789") and two of the test patterns of RFC 3720 B.4.
	eq(t, 0xE3069283, crc32c([]byte("123456789")), "CRC-32C check value")
	eq(t, 0x8A9136AA, crc32c(make([]byte, 32)), "CRC-32C of 32 zero bytes")
	eq(t, 0x62A8AB43, crc32c(bytes.Repeat([]byte{0xFF}, 32)), "CRC-32C of 32 0xFF bytes")

	// Four records. The type byte and the body of the first three are those patterns.
	recA := []byte{
		0x00, 0x00, 0x00, 0x09, // length: type + 8 bytes of body
		0xE3, 0x06, 0x92, 0x83, // CRC-32C of "123456789"
		'1',                                    // type
		'2', '3', '4', '5', '6', '7', '8', '9', // body
	}
	recB := frame(0x8A9136AA, 0x00, make([]byte, 31))
	recC := frame(0x62A8AB43, 0xFF, bytes.Repeat([]byte{0xFF}, 31))
	recD := frame(crc32c([]byte{2}), 2, nil) // a record without a body
	eq(t, 9, len(recD), "size of a record without a body")
	if !bytes.Equal(recD[:4], []byte{0, 0, 0, 1}) {
		t.Fatalf("length field of a record without a body: %v", recD[:4])
	}
	type want struct {
		typ  byte
		body []byte
	}
	wants := []want{
		{'1', []byte("23456789")},
		{0x00, make([]byte, 31)},
		{0xFF, bytes.Repeat([]byte{0xFF}, 31)},
		{2, nil},
	}
	ckpt := []byte{
		'P', 'F', 'C', 'K', '1', '\n', // magic
		0, 0, 0, 0, 0, 0, 0, 9, // payload length, 8 bytes big endian
		0xE3, 0x06, 0x92, 0x83, // CRC-32C of the payload
		'1', '2', '3', '4', '5', '6', '7', '8', '9', // payload
	}
	const (
		seg0     = "wal-0000000000000000.log"
		seg2     = "wal-0000000000000002.log"
		ckpt2    = "checkpoint-0000000000000002.ckpt"
		lockFile = "LOCK"
	)
	check := func(what string, rec *wal.Recovered, firstLSN int64, badCheckpoints int) {
		t.Helper()
		eq(t, len(wants)-int(firstLSN), len(rec.Records), what+": records")
		eq(t, int64(len(rec.Records)), rec.Replayed, what+": replayed")
		for i, r := range rec.Records {
			w := wants[int(firstLSN)+i]
			eq(t, firstLSN+int64(i), r.LSN, what+": LSN")
			eq(t, w.typ, r.Type, what+": type")
			if !bytes.Equal(w.body, r.Body) {
				t.Fatalf("%s: body of LSN %d: % x", what, r.LSN, r.Body)
			}
		}
		eq(t, 0, rec.TornBytes, what+": torn bytes")
		eq(t, badCheckpoints, rec.BadCheckpoints, what+": bad checkpoints")
		eq(t, 0, rec.DamagedOldSegments, what+": damaged old segments")
	}
	tmp := t.TempDir()

	// Reading: one hand-built segment.
	one := filepath.Join(tmp, "one")
	writeDir(t, one, map[string][]byte{seg0: slices.Concat(recA, recB, recC, recD)})
	log, rec := open(t, one, true)
	check("one segment", rec, 0, 0)
	eq(t, 0, rec.CheckpointLSN, "one segment: checkpoint LSN")
	eq(t, 4, log.NextLSN(), "one segment: next LSN")
	closeLog(t, log)

	// Reading: a hand-built checkpoint between two hand-built segments.
	two := filepath.Join(tmp, "two")
	files := map[string][]byte{seg0: slices.Concat(recA, recB), ckpt2: ckpt, seg2: slices.Concat(recC, recD)}
	writeDir(t, two, files)
	log, rec = open(t, two, true)
	check("with a checkpoint", rec, 2, 0)
	eq(t, 2, rec.CheckpointLSN, "with a checkpoint: checkpoint LSN")
	eq(t, "123456789", string(rec.Checkpoint), "with a checkpoint: payload")
	eq(t, 4, log.NextLSN(), "with a checkpoint: next LSN")
	closeLog(t, log)

	// Writing: the same content through the API gives the same files, byte for byte.
	three := filepath.Join(tmp, "three")
	log, _ = open(t, three, true)
	eq(t, 0, appendRec(t, log, wants[0].typ, wants[0].body), "LSN")
	eq(t, 1, appendRec(t, log, wants[1].typ, wants[1].body), "LSN")
	eq(t, 2, checkpoint(t, log, []byte("123456789")), "checkpoint LSN")
	eq(t, 2, appendRec(t, log, wants[2].typ, wants[2].body), "LSN")
	eq(t, 3, appendRec(t, log, wants[3].typ, wants[3].body), "LSN")
	closeLog(t, log)
	if got, want := names(t, three), []string{lockFile, ckpt2, seg0, seg2}; !slices.Equal(want, got) {
		t.Fatalf("files written: want %v, got %v", want, got)
	}
	for name, want := range files {
		if got := readFile(t, filepath.Join(three, name)); !bytes.Equal(want, got) {
			t.Fatalf("%s:\nwant % x\ngot  % x", name, want, got)
		}
	}
	eq(t, 0, len(readFile(t, filepath.Join(three, lockFile))), "size of the lock file")

	// A checkpoint that is set aside keeps its name and gets ".bad" appended; the temporary
	// file of a checkpoint is checkpoint.tmp.
	damaged := bytes.Clone(ckpt)
	damaged[len(damaged)-1] ^= 1
	writeFile(t, filepath.Join(two, ckpt2), damaged)
	rec = reopen(t, two, true)
	check("with a damaged checkpoint", rec, 0, 1)
	if rec.Checkpoint != nil {
		t.Fatalf("with a damaged checkpoint: payload %q", rec.Checkpoint)
	}
	if got, want := names(t, two), []string{lockFile, ckpt2 + ".bad", seg0, seg2}; !slices.Equal(want, got) {
		t.Fatalf("files after a damaged checkpoint: want %v, got %v", want, got)
	}
	writeFile(t, filepath.Join(two, "checkpoint.tmp"), []byte("left over"))
	log, _ = open(t, two, true)
	eq(t, 4, checkpoint(t, log, []byte("123456789")), "checkpoint LSN")
	closeLog(t, log)
	// The temporary file became the checkpoint, and the file set aside is removed with it.
	if got, want := names(t, two), []string{lockFile, "checkpoint-0000000000000004.ckpt", seg0, seg2, "wal-0000000000000004.log"}; !slices.Equal(want, got) {
		t.Fatalf("files after the next checkpoint: want %v, got %v", want, got)
	}
	if got := readFile(t, filepath.Join(two, "checkpoint-0000000000000004.ckpt")); !bytes.Equal(ckpt, got) {
		t.Fatalf("checkpoint written over a left-over temporary file: % x", got)
	}
}

func writeDir(t *testing.T, dir string, files map[string][]byte) {
	t.Helper()
	// Opening an empty log creates the directory; the files are put in place after it is closed.
	closeLog(t, reopenLog(t, dir))
	remove(t, filepath.Join(dir, firstSegment))
	for name, data := range files {
		writeFile(t, filepath.Join(dir, name), data)
	}
}
