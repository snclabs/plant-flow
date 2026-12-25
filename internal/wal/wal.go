// Package wal is the write-ahead log and checkpoints of one data directory.
//
// Records are appended to segment files wal-<first LSN>.log; each record is
// length(4) crc32c(4) type(1) body. A checkpoint checkpoint-<LSN>.ckpt holds the whole state as
// of the records before that LSN. A new segment starts at every checkpoint and whenever the
// current one would grow past Options.SegmentBytes.
//
// A directory has one owner at a time: LOCK is held with a file lock while the log is open, and
// a second open is refused.
//
// Recovery loads the newest checkpoint that passes its checksum and that the caller can load,
// and replays the records after it, one at a time. A record that is cut short or fails its
// checksum at the very end of the last segment, with no intact record after it, is a write that
// never completed: it is dropped and the file is truncated there. Damage anywhere else is
// reported as corruption and nothing is changed on disk.
//
// A write or a truncation that fails in a way that leaves the file in an unknown state stops
// the log: every later append fails until the directory is opened again.
package wal

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// MaxRecord is the largest length a record may have, counted as its type byte plus its body.
const MaxRecord = 256 * 1024 * 1024

// DefaultSegmentBytes is the segment size of DefaultOptions.
const DefaultSegmentBytes int64 = 64 * 1024 * 1024

// File names and framing of the data directory. They are the on-disk format: do not change.
const (
	segmentPrefix    = "wal-"
	segmentSuffix    = ".log"
	checkpointPrefix = "checkpoint-"
	checkpointSuffix = ".ckpt"
	checkpointTemp   = "checkpoint.tmp"
	badSuffix        = ".bad"
	lockName         = "LOCK"
	ckptMagic        = "PFCK1\n"
	recordHeader     = 8                   // length(4) crc32c(4)
	ckptHeader       = len(ckptMagic) + 12 // magic, payload length(8), crc32c(4)
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// errLockHeld is what acquireLock returns when another owner holds the lock.
var errLockHeld = errors.New("lock held")

// Record is one logged record.
type Record struct {
	// LSN is the position of the record in the log, counted from 0.
	LSN int64
	// Type is the record type byte, chosen by the caller.
	Type byte
	// Body is the record content.
	Body []byte
}

// Options says how a log is opened. Start from DefaultOptions: the zero value is not usable
// (SegmentBytes must be positive).
type Options struct {
	// Sync forces every record to the device before Append returns.
	Sync bool
	// SegmentBytes: a segment is closed and a new one started before it would grow past this size.
	SegmentBytes int64
	// Faults is a test seam: it lets a test make the device fail. Nil in normal use.
	Faults FaultHook
}

// DefaultOptions returns the options of a normal open: sync on, segments of 64 MiB, no faults.
func DefaultOptions() Options {
	return Options{Sync: true, SegmentBytes: DefaultSegmentBytes}
}

// FaultHook is the test seam for device errors. Every method may return an error to make that
// step fail.
type FaultHook interface {
	// Write is asked before a record of length bytes is written and returns how many of them
	// are written before the write fails: the first n bytes go to the file, then the write
	// fails with err if it is not nil, or as a short write if n is below length. (length, nil)
	// lets the write through.
	Write(length int) (n int, err error)
	// Sync is called before the current segment is forced to the device; an error is reported
	// as a failed sync.
	Sync() error
	// Truncate is called before a partial record is removed again; an error is reported as a
	// failed truncation.
	Truncate() error
}

// Sink receives what recovery reads, in order: at most one checkpoint, then the records after it.
type Sink interface {
	// Checkpoint loads a checkpoint. If it returns an error the checkpoint is treated as
	// damaged and an older one is tried, so an implementation must leave no partial state
	// behind.
	Checkpoint(lsn int64, payload []byte) error
	// Record replays one record. An error stops recovery and is returned from Open. The record
	// body is not used again by the log, so the sink may keep it.
	Record(r Record) error
}

// Recovered is what recovery found.
type Recovered struct {
	// CheckpointLSN is the LSN the checkpoint covers up to (0 when there is none).
	CheckpointLSN int64
	// Checkpoint is the checkpoint payload, or nil. Only kept by OpenCollect.
	Checkpoint []byte
	// Records holds the records at or after CheckpointLSN. Only kept by OpenCollect.
	Records []Record
	// Replayed is the number of records replayed.
	Replayed int64
	// TornBytes is the number of bytes dropped from the end of the last segment.
	TornBytes int64
	// BadCheckpoints counts the checkpoint files that failed their checksum or could not be
	// loaded, and were set aside.
	BadCheckpoints int
	// DamagedOldSegments counts older segments with damage in records the checkpoint already
	// covers.
	DamagedOldSegments int
}

// CorruptError is returned when the log is damaged in a way that cannot be a torn final write.
// Callers find it with errors.As.
type CorruptError struct {
	// Message says what is damaged and where.
	Message string
}

// Error returns the message.
func (e *CorruptError) Error() string {
	return e.Message
}

func corrupt(format string, args ...any) error {
	return &CorruptError{Message: fmt.Sprintf(format, args...)}
}

// Log is the open write-ahead log of one data directory. Its methods may be called from several
// goroutines; they run one at a time.
type Log struct {
	mu           sync.Mutex
	dir          string
	opt          Options
	lock         *dirLock
	file         *os.File // the current segment; nil after a failed rotation and after Close
	segmentStart int64
	nextLSN      int64
	// goodCheckpoint is the newest checkpoint known to be usable, or -1.
	goodCheckpoint int64
	// failed says why the log stopped, or is empty.
	failed string
	closed bool
}

func segmentFile(dir string, lsn int64) string {
	return filepath.Join(dir, fmt.Sprintf("%s%016d%s", segmentPrefix, lsn, segmentSuffix))
}

func checkpointFile(dir string, lsn int64) string {
	return filepath.Join(dir, fmt.Sprintf("%s%016d%s", checkpointPrefix, lsn, checkpointSuffix))
}

// numbered lists, in ascending order, the numbers of the files named prefix + 16 digits + suffix.
func numbered(dir, prefix, suffix string) ([]int64, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []int64
	for _, e := range entries {
		name := e.Name()
		if len(name) != len(prefix)+16+len(suffix) || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
			continue
		}
		num := name[len(prefix) : len(name)-len(suffix)]
		if strings.IndexFunc(num, func(c rune) bool { return c < '0' || c > '9' }) >= 0 {
			continue
		}
		n, err := strconv.ParseInt(num, 10, 64)
		if err != nil {
			continue // cannot happen: 16 digits always fit
		}
		out = append(out, n)
	}
	slices.Sort(out)
	return out, nil
}

// syncDir forces the directory entry changes (new, renamed and removed files) to the device.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err == nil {
		err = d.Sync()
		if cerr := d.Close(); err == nil {
			err = cerr
		}
	}
	// A directory cannot be opened for this on Windows; NTFS journals the entry itself.
	if err != nil && runtime.GOOS == "windows" {
		return nil
	}
	return err
}

// collector is the sink of OpenCollect: it keeps everything in a Recovered.
type collector struct {
	out *Recovered
}

func (c collector) Checkpoint(lsn int64, payload []byte) error {
	c.out.Checkpoint = payload
	return nil
}

func (c collector) Record(r Record) error {
	c.out.Records = append(c.out.Records, r)
	return nil
}

// OpenCollect opens the log of dir with default options and the given sync setting, and keeps
// the checkpoint and the records in out.
func OpenCollect(dir string, sync bool, out *Recovered) (*Log, error) {
	if out == nil {
		out = &Recovered{}
	}
	opt := DefaultOptions()
	opt.Sync = sync
	return Open(dir, opt, out, collector{out})
}

// Open opens the log of dir, creating the directory if needed, and hands what it holds to sink.
// What recovery found is written to out (which may be nil).
//
// When Open fails the directory is free for another Open, and the sink may already have
// received a checkpoint and records, which the caller must then discard. Damage that is not a
// torn final write is reported as a *CorruptError, and then no file of the log was changed.
func Open(dir string, opt Options, out *Recovered, sink Sink) (*Log, error) {
	if opt.SegmentBytes < 1 {
		return nil, errors.New("segmentBytes must be positive")
	}
	if sink == nil {
		return nil, errors.New("sink must not be nil")
	}
	if out == nil {
		out = &Recovered{}
	}
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return nil, err
	}
	lock, err := acquireLock(filepath.Join(dir, lockName))
	if err != nil {
		if errors.Is(err, errLockHeld) {
			return nil, fmt.Errorf("the data directory %s is in use by another PlantFlowDB", dir)
		}
		return nil, err
	}
	l := &Log{dir: dir, opt: opt, lock: lock, goodCheckpoint: -1}
	// Give the directory back when recovery fails, also when the sink panics.
	opened := false
	defer func() {
		if !opened {
			if l.file != nil {
				_ = l.file.Close()
				l.file = nil
			}
			l.lock.release()
			l.lock = nil
		}
	}()
	if err := l.recover(out, sink); err != nil {
		return nil, err
	}
	opened = true
	return l, nil
}

func (l *Log) recover(out *Recovered, sink Sink) error {
	ckpts, err := numbered(l.dir, checkpointPrefix, checkpointSuffix)
	if err != nil {
		return err
	}
	var bad []int64
	for i := len(ckpts) - 1; i >= 0; i-- {
		lsn := ckpts[i]
		if payload, ok := readCheckpoint(checkpointFile(l.dir, lsn)); ok {
			if sink.Checkpoint(lsn, payload) == nil {
				out.CheckpointLSN = lsn
				l.goodCheckpoint = lsn
				break
			}
			// Passed its checksum but cannot be loaded: as unusable as a damaged one.
		}
		bad = append(bad, lsn)
		out.BadCheckpoints++
	}
	segs, err := numbered(l.dir, segmentPrefix, segmentSuffix)
	if err != nil {
		return err
	}
	expect := int64(-1)
	tornAt := int64(-1)
	for i, start := range segs {
		if expect >= 0 && start != expect {
			return corrupt("log segments are not contiguous: expected LSN %d, found %d", expect, start)
		}
		expect, tornAt, err = l.replaySegment(segs, i, out, sink)
		if err != nil {
			return err
		}
	}
	if len(segs) == 0 {
		expect = out.CheckpointLSN
	} else if segs[0] > out.CheckpointLSN {
		return corrupt("records between LSN %d and %d are missing", out.CheckpointLSN, segs[0])
	}
	if expect < out.CheckpointLSN {
		return corrupt("the log ends at LSN %d before the checkpoint at %d", expect, out.CheckpointLSN)
	}
	// Everything was read and is consistent. Only now is anything changed on disk.
	for _, lsn := range bad {
		from := checkpointFile(l.dir, lsn)
		if err := os.Rename(from, from+badSuffix); err != nil {
			return err
		}
	}
	l.nextLSN = expect
	l.segmentStart = expect
	if len(segs) > 0 {
		l.segmentStart = segs[len(segs)-1]
	}
	f, err := os.OpenFile(segmentFile(l.dir, l.segmentStart), os.O_RDWR|os.O_CREATE, 0o666)
	if err != nil {
		return err
	}
	l.file = f
	if tornAt >= 0 {
		if err := f.Truncate(tornAt); err != nil {
			return err
		}
		if err := f.Sync(); err != nil {
			return err
		}
	}
	return syncDir(l.dir)
}

// replaySegment reads segment i record by record and hands the records the checkpoint does not
// cover to sink. It returns the LSN after the last record of the segment and, for the last
// segment, the offset at which a torn final write starts (or -1).
func (l *Log) replaySegment(segs []int64, i int, out *Recovered, sink Sink) (lsn, tornAt int64, err error) {
	last := i == len(segs)-1
	lsn = segs[i]
	path := segmentFile(l.dir, lsn)
	name := filepath.Base(path)
	f, err := os.Open(path)
	if err != nil {
		return 0, -1, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, -1, err
	}
	size := info.Size()
	reader := segmentReader{f: f, size: size}
	for pos := int64(0); pos < size; {
		wanted := lsn >= out.CheckpointLSN
		rec, err := reader.recordAt(pos, wanted)
		if err != nil {
			return 0, -1, err
		}
		if rec == nil {
			if !last {
				// Records the checkpoint already covers are not needed: note the damage and go on.
				if segs[i+1] <= out.CheckpointLSN {
					out.DamagedOldSegments++
					return segs[i+1], -1, nil
				}
				return 0, -1, corrupt("damaged record at offset %d of %s", pos, name)
			}
			if err := requireTornTail(f, pos, size, name); err != nil {
				return 0, -1, err
			}
			out.TornBytes = size - pos
			return lsn, pos, nil
		}
		if wanted {
			if err := sink.Record(Record{LSN: lsn, Type: rec[0], Body: rec[1:]}); err != nil {
				return 0, -1, err
			}
			out.Replayed++
		}
		lsn++
		pos += recordHeader + int64(len(rec))
	}
	return lsn, -1, nil
}

func readFull(f *os.File, buf []byte, pos int64) error {
	if _, err := f.ReadAt(buf, pos); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("the file shrank while it was read")
		}
		return err
	}
	return nil
}

// segmentReader reads the records of one segment file, one at a time.
type segmentReader struct {
	f    *os.File
	size int64
	head [recordHeader]byte
	// scratch holds a record that is only checked, not handed on.
	scratch []byte
}

// recordAt returns the type byte and body of the valid record at pos, or nil. With keep the
// result is a buffer of its own; without, it is only valid until the next call.
func (r *segmentReader) recordAt(pos int64, keep bool) ([]byte, error) {
	if r.size-pos < recordHeader+1 {
		return nil, nil
	}
	if err := readFull(r.f, r.head[:], pos); err != nil {
		return nil, err
	}
	n := int64(int32(binary.BigEndian.Uint32(r.head[0:4])))
	crc := binary.BigEndian.Uint32(r.head[4:8])
	if n < 1 || n > MaxRecord || r.size-pos-recordHeader < n {
		return nil, nil
	}
	var rec []byte
	if keep {
		rec = make([]byte, n)
	} else {
		if int64(cap(r.scratch)) < n {
			r.scratch = make([]byte, n)
		}
		rec = r.scratch[:n]
	}
	if err := readFull(r.f, rec, pos+recordHeader); err != nil {
		return nil, err
	}
	if crc32.Checksum(rec, castagnoli) != crc {
		return nil, nil
	}
	return rec, nil
}

// requireTornTail checks the bytes from pos to the end of the last segment, which did not form
// a record. That is a torn final write only if no intact record follows; otherwise acknowledged
// commits lie behind the damage and dropping them would lose data.
func requireTornTail(f *os.File, pos, size int64, name string) error {
	rest := size - pos
	if rest > MaxRecord+recordHeader {
		return corrupt("damaged record at offset %d of %s is followed by more data than one record can hold", pos, name)
	}
	tail := make([]byte, rest)
	if err := readFull(f, tail, pos); err != nil {
		return err
	}
	budget := 8*int64(len(tail)) + 1024
	for q := 1; q+recordHeader+1 <= len(tail); q++ {
		n := int(int32(binary.BigEndian.Uint32(tail[q:])))
		if n < 1 || n > len(tail)-q-recordHeader {
			continue
		}
		budget -= int64(n)
		if budget < 0 {
			return corrupt("damaged record at offset %d of %s cannot be told apart from a torn final write", pos, name)
		}
		if crc32.Checksum(tail[q+recordHeader:q+recordHeader+n], castagnoli) == binary.BigEndian.Uint32(tail[q+4:]) {
			return corrupt("damaged record at offset %d of %s is followed by an intact record at offset %d; this is not a torn final write", pos, name, pos+int64(q))
		}
	}
	return nil
}

// NextLSN returns the LSN the next appended record will get.
func (l *Log) NextLSN() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.nextLSN
}

// Failure says why the log stopped accepting writes, or returns "" while it works.
func (l *Log) Failure() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.failed
}

func (l *Log) requireUsable() error {
	if l.closed {
		return errors.New("the log is closed")
	}
	if l.failed != "" {
		return fmt.Errorf("the log stopped after an earlier device error (%s); reopen the data directory", l.failed)
	}
	return nil
}

func (l *Log) syncFile() error {
	if l.opt.Faults != nil {
		if err := l.opt.Faults.Sync(); err != nil {
			return err
		}
	}
	return l.file.Sync()
}

// Append appends a record and returns its LSN. The record is durable on return when sync is on.
// On an error the result is -1 and the record is not in the log, unless Failure reports that
// the log stopped: then the outcome of this record is not known until the directory is reopened.
func (l *Log) Append(typ byte, body []byte) (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.requireUsable(); err != nil {
		return -1, err
	}
	if int64(len(body))+1 > MaxRecord {
		return -1, fmt.Errorf("record too large: %d bytes", len(body))
	}
	rec := make([]byte, recordHeader+1+len(body))
	rec[recordHeader] = typ
	copy(rec[recordHeader+1:], body)
	binary.BigEndian.PutUint32(rec[0:4], uint32(len(body)+1))
	binary.BigEndian.PutUint32(rec[4:8], crc32.Checksum(rec[recordHeader:], castagnoli))
	info, err := l.file.Stat()
	if err != nil {
		return -1, err
	}
	start := info.Size()
	if start > 0 && start+int64(len(rec)) > l.opt.SegmentBytes {
		if err := l.rotate(l.nextLSN); err != nil {
			return -1, err
		}
		start = 0
	}
	synced := false
	err = func() error {
		n := len(rec)
		var injected error
		if l.opt.Faults != nil {
			n, injected = l.opt.Faults.Write(len(rec))
			n = max(0, min(len(rec), n))
		}
		if _, err := l.file.WriteAt(rec[:n], start); err != nil {
			return err
		}
		if injected != nil {
			return injected
		}
		if n < len(rec) {
			return fmt.Errorf("short write: %d of %d bytes", n, len(rec))
		}
		if l.opt.Sync {
			synced = true
			return l.syncFile()
		}
		return nil
	}()
	if err != nil {
		// Leave no trace of the record. If that cannot be done, or the device refused to make
		// earlier bytes durable, the file no longer matches what was acknowledged: stop.
		if terr := l.removePartial(start); terr != nil {
			l.failed = fmt.Sprintf("write failed (%s) and the partial record could not be removed (%s)", err, terr)
		} else if synced {
			l.failed = "sync failed: " + err.Error()
		}
		return -1, err
	}
	lsn := l.nextLSN
	l.nextLSN++
	return lsn, nil
}

// removePartial cuts the current segment back to start, the size it had before a failed write.
func (l *Log) removePartial(start int64) error {
	if l.opt.Faults != nil {
		if err := l.opt.Faults.Truncate(); err != nil {
			return err
		}
	}
	return l.file.Truncate(start)
}

// rotate closes the current segment, durable, and starts the one that begins at lsn.
func (l *Log) rotate(lsn int64) error {
	if l.segmentStart == lsn {
		return nil
	}
	if err := l.startSegment(lsn); err != nil {
		l.failed = "could not start a new segment: " + err.Error()
		return err
	}
	return nil
}

func (l *Log) startSegment(lsn int64) error {
	if err := l.syncFile(); err != nil {
		return err
	}
	old := l.file
	l.file = nil
	if err := old.Close(); err != nil {
		return err
	}
	f, err := os.OpenFile(segmentFile(l.dir, lsn), os.O_RDWR|os.O_CREATE, 0o666)
	if err != nil {
		return err
	}
	l.file = f
	if err := f.Truncate(0); err != nil {
		return err
	}
	l.segmentStart = lsn
	return syncDir(l.dir)
}

// Checkpoint writes a checkpoint that covers every record appended so far, starts a new
// segment, and removes the segments and checkpoints that the two newest usable checkpoints no
// longer need. It returns the LSN the checkpoint covers up to, or -1 with an error.
func (l *Log) Checkpoint(payload []byte) (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.requireUsable(); err != nil {
		return -1, err
	}
	lsn := l.nextLSN
	head := make([]byte, ckptHeader)
	copy(head, ckptMagic)
	binary.BigEndian.PutUint64(head[len(ckptMagic):], uint64(len(payload)))
	binary.BigEndian.PutUint32(head[len(ckptMagic)+8:], crc32.Checksum(payload, castagnoli))
	// The records the checkpoint stands for must be on the device before it replaces them.
	if err := l.syncFile(); err != nil {
		l.failed = "sync failed: " + err.Error()
		return -1, err
	}
	tmp := filepath.Join(l.dir, checkpointTemp)
	if err := writeDurable(tmp, head, payload); err != nil {
		return -1, err
	}
	if err := os.Rename(tmp, checkpointFile(l.dir, lsn)); err != nil {
		return -1, err
	}
	if err := syncDir(l.dir); err != nil {
		return -1, err
	}
	if err := l.rotate(lsn); err != nil {
		return -1, err
	}
	keepFrom := max(0, l.goodCheckpoint)
	l.goodCheckpoint = lsn
	// From here on the checkpoint is complete; failing to tidy up must not fail it.
	// Files that could not be removed are removed by a later checkpoint.
	_ = l.tidy(keepFrom)
	return lsn, nil
}

// writeDurable replaces the file at path with the given parts and forces it to the device.
func writeDurable(path string, parts ...[]byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o666)
	if err != nil {
		return err
	}
	for _, part := range parts {
		if _, err := f.Write(part); err != nil {
			_ = f.Close()
			return err
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// tidy removes the checkpoints before keepFrom, the checkpoints that were set aside, and the
// segments that the checkpoint at keepFrom does not need.
func (l *Log) tidy(keepFrom int64) error {
	ckpts, err := numbered(l.dir, checkpointPrefix, checkpointSuffix)
	if err != nil {
		return err
	}
	for _, old := range ckpts {
		if old < keepFrom {
			if err := removeIfExists(checkpointFile(l.dir, old)); err != nil {
				return err
			}
		}
	}
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), checkpointSuffix+badSuffix) {
			if err := removeIfExists(filepath.Join(l.dir, e.Name())); err != nil {
				return err
			}
		}
	}
	segs, err := numbered(l.dir, segmentPrefix, segmentSuffix)
	if err != nil {
		return err
	}
	// A segment may go when the next one starts at or before the oldest kept checkpoint.
	for i := 0; i+1 < len(segs); i++ {
		if segs[i+1] <= keepFrom {
			if err := removeIfExists(segmentFile(l.dir, segs[i])); err != nil {
				return err
			}
		}
	}
	return syncDir(l.dir)
}

// readCheckpoint returns the payload of the checkpoint file at path, or false when the file
// cannot be read or fails its framing or its checksum.
func readCheckpoint(path string) ([]byte, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	if len(data) < ckptHeader || string(data[:len(ckptMagic)]) != ckptMagic {
		return nil, false
	}
	size := binary.BigEndian.Uint64(data[len(ckptMagic):])
	crc := binary.BigEndian.Uint32(data[len(ckptMagic)+8:])
	if size != uint64(len(data)-ckptHeader) {
		return nil, false
	}
	payload := data[ckptHeader:len(data):len(data)]
	if crc32.Checksum(payload, castagnoli) != crc {
		return nil, false
	}
	return payload, true
}

// Close forces the current segment to the device (unless the log stopped after a device error),
// closes it and gives the directory back. Calling it again does nothing.
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	var err error
	if l.file != nil {
		if l.failed == "" {
			err = l.file.Sync()
		}
		if cerr := l.file.Close(); err == nil {
			err = cerr
		}
		l.file = nil
	}
	if l.lock != nil {
		l.lock.release()
		l.lock = nil
	}
	return err
}
