package engine

import (
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/state"
	"github.com/snclabs/plant-flow/internal/wal"
)

// The types of the log records.
const (
	// recEvents is a committed batch of readings.
	recEvents byte = 1
	// recTopology is a committed batch of connection changes.
	recTopology byte = 2
)

const (
	// numFields is the number of state fields per asset.
	numFields = state.NumFields
	// bucketMillis is the width of the buckets in which the remembered event ids are kept.
	bucketMillis int64 = 60_000
	// reclaimedKept is the number of reclaimed epochs kept for display; older ones are
	// forgotten.
	reclaimedKept = 16
)

// DB is the database: committed topology and sensor state, versioned snapshots, and the memory
// layout they are stored in.
//
// There is one writer at a time. A commit builds the next snapshot, appends it to the log and
// then publishes it with one pointer assignment; readers pin whichever snapshot was current
// when they started and never wait for a writer, a layout change or a solver.
//
// The database only reads from the plant: it ingests readings and connection changes and
// answers analyses. It has no path that writes a command to a control system.
//
// Lock order, outermost first: layoutChangeLock, writeLock, the mutex of a Scenario (of
// several at once: in the order of their names), scenariosMu, historyLock. A lock is never
// taken while one that stands after it in this list is held. What follows from it for the
// code around the scenarios:
//
//   - scenariosMu may be held while a snapshot is pinned (Pin takes historyLock), but
//     historyLock is never held while scenariosMu is taken;
//   - a Pin must not be closed while scenariosMu is held: closing it may reclaim epochs, which
//     looks at the scenarios;
//   - Close takes the mutex of each scenario while it holds writeLock, so nothing that holds
//     the mutex of a scenario may commit.
//
// correctionsMu and the lock of the subtree index are innermost and held for a few statements
// only.
//
// The locks that make the model runs of one snapshot or of one scenario wait for each other
// (Snapshot.solveMu, Scenario.solveLock) stand apart: they are taken while no other lock is
// held, a model run holds nothing else, and under the one of a scenario only the mutex of that
// scenario is taken, to copy what the run needs and to store its result.
type DB struct {
	cfg *Config

	writeLock        sync.Mutex
	layoutChangeLock sync.Mutex
	historyLock      sync.Mutex
	current          atomic.Pointer[Snapshot]
	// history holds the retained snapshots, oldest first. Guarded by historyLock.
	history []*Snapshot
	// wal is nil for an in-memory database, and while the log is being replayed.
	wal          atomic.Pointer[wal.Log]
	epochCounter atomic.Int64
	// epochs maps a layout epoch (int64) to its *epochInfo. It is the one concurrent map of the
	// database, so that pinning the latest snapshot takes no lock at all; entries are added and
	// removed under historyLock.
	epochs       sync.Map
	activePolicy atomic.Uint32

	// Ingest state, guarded by writeLock. lastEvent is indexed by field and by the asset slot
	// of the current topology.
	lastEvent    [numFields][]int64
	seen         map[string]int64
	seenByTime   idBuckets
	maxEventTime int64
	// correctionsMu guards corrections alone, so that reading them does not wait for a commit.
	correctionsMu sync.Mutex
	corrections   []correction
	// reclaimed holds the reclaimed epochs still on record, oldest first. Guarded by
	// historyLock.
	reclaimed              []int64
	recordsSinceCheckpoint int64
	bytesSinceCheckpoint   int64
	commits                int64
	tracker                *tracker

	subtreeIndex subtreeIndex
	accessLog    *AccessLog
	queries      *Queries
	compiler     *FootprintCompiler
	// scenariosMu guards the map scenarios (the Java code synchronised on the map). See the
	// lock order above.
	scenariosMu sync.Mutex
	scenarios   map[string]*Scenario
	// scenarioBytes counts the bytes of state held by all scenarios apart from their bases.
	scenarioBytes atomic.Int64
	stats         Stats
	recovery      map[string]any
	closed        atomic.Bool
	// broken says why the database stopped accepting commits, or is nil. Set when memory and
	// log may differ.
	broken              atomic.Pointer[string]
	lastCheckpointError atomic.Pointer[string]
	lastIntegrityEvent  atomic.Pointer[string]

	// afterAppend is a test seam: it is called after a commit was appended to the log and
	// before it is applied. Nil in normal use.
	afterAppend func()
	// afterListScenarios is a test seam: a batch over all scenarios calls it after it listed
	// the scenarios and before it locks any of them. Nil in normal use.
	afterListScenarios atomic.Pointer[func()]
	// beforePinCount is a test seam: Pin calls it after it found the snapshot and before it
	// counts the pin on the snapshot's epoch, the window in which the epoch may be reclaimed.
	// Nil in normal use.
	beforePinCount atomic.Pointer[func()]
}

// Stats holds the counters of a database.
type Stats struct {
	// DataCommits counts the committed data versions.
	DataCommits atomic.Int64
	// TopologyCommits counts the committed topology versions.
	TopologyCommits atomic.Int64
	// LayoutSwitches counts the published layout changes.
	LayoutSwitches atomic.Int64
	// LayoutSwitchAborts counts the layout changes that were not published.
	LayoutSwitchAborts atomic.Int64
	// EventsApplied counts the readings that were applied.
	EventsApplied atomic.Int64
	// EventsDuplicate counts the events whose id was seen before.
	EventsDuplicate atomic.Int64
	// EventsSuperseded counts the readings older than what was stored.
	EventsSuperseded atomic.Int64
	// EventsCorrection counts the late readings applied as corrections.
	EventsCorrection atomic.Int64
	// EventsRejected counts the events that were refused.
	EventsRejected atomic.Int64
	// IncrementalVerified counts the zone sums that were recomputed in full and compared.
	IncrementalVerified atomic.Int64
	// IncrementalMismatch counts the zone sums that differed from their recomputation.
	IncrementalMismatch atomic.Int64
	// Checkpoints counts the checkpoints written.
	Checkpoints atomic.Int64
	// CheckpointFailures counts the automatic checkpoints that failed.
	CheckpointFailures atomic.Int64
	// EpochsReclaimed counts the layout epochs given up after their last reader.
	EpochsReclaimed atomic.Int64
	// DedupeEvicted counts the event ids forgotten before the dedupe horizon because
	// Config.MaxDedupeIds was reached.
	DedupeEvicted atomic.Int64
}

// recoverySink hands what the log holds to the database while it is opened.
type recoverySink struct {
	db               *DB
	checkpointLoaded bool
	// replayErr is the error that stopped the replay, or nil.
	replayErr error
}

// Checkpoint loads a checkpoint. An error (or a panic, which is turned into one) leaves the
// database as it was and makes the log try an older checkpoint.
func (s *recoverySink) Checkpoint(lsn int64, payload []byte) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("checkpoint cannot be loaded: %v", r)
		}
	}()
	if err := s.db.loadCheckpoint(payload); err != nil {
		return err
	}
	s.checkpointLoaded = true
	return nil
}

// Record replays one record.
func (s *recoverySink) Record(r wal.Record) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("log record %d cannot be replayed: %v", r.LSN, p)
		}
		if err != nil {
			s.replayErr = err
		}
	}()
	return s.db.replay(r)
}

// Open opens a database, recovering the data directory if one is configured. The settings are
// copied; later changes to config have no effect.
//
// Settings that Config.Validate refuses give its error. A log that cannot be replayed gives an
// error that starts with "recovery failed"; damage of the log itself is reported as the log
// reports it (a *wal.CorruptError).
func Open(config *Config) (*DB, error) {
	cfg := config.Copy()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	db := &DB{
		cfg:          cfg,
		seen:         map[string]int64{},
		maxEventTime: NoWatermark,
		accessLog:    NewAccessLog(),
		scenarios:    map[string]*Scenario{},
	}
	db.queries = &Queries{db: db}
	db.compiler = &FootprintCompiler{db: db}
	db.activePolicy.Store(uint32(cfg.Policy))
	db.subtreeIndex.dataVersion = -1
	db.subtreeIndex.topologyVersion = -1
	for f := range db.lastEvent {
		db.lastEvent[f] = []int64{}
	}
	rec := &wal.Recovered{}
	sink := &recoverySink{db: db}
	db.writeLock.Lock()
	defer db.writeLock.Unlock()
	empty := model.EmptyTopology()
	l, err := db.buildLayout(empty, cfg.Policy)
	if err != nil {
		return nil, err
	}
	st, err := state.EmptyPlantState(0, cfg.BlockNodes)
	if err != nil {
		return nil, err
	}
	first := newSnapshot(
		SnapshotToken{TopologyVersion: 0, DataVersion: 0, LayoutEpoch: l.Epoch},
		empty,
		l,
		l.OpenMask(empty),
		st,
		[]kernel.SumAgg{},
		NoWatermark,
		cfg.Clock(),
		&Derived{})
	db.publish(first, nil)
	if cfg.Dir != "" {
		opt := wal.DefaultOptions()
		opt.Sync = cfg.SyncWal
		opt.SegmentBytes = cfg.WalSegmentBytes
		opt.Faults = cfg.WalFaults
		log, err := wal.Open(cfg.Dir, opt, rec, sink)
		if err != nil {
			if sink.replayErr != nil {
				return nil, fmt.Errorf("recovery failed: %w", sink.replayErr)
			}
			return nil, err
		}
		db.wal.Store(log)
	}
	db.recovery = map[string]any{
		"checkpointLsn":         rec.CheckpointLSN,
		"checkpointLoaded":      sink.checkpointLoaded,
		"replayedRecords":       rec.Replayed,
		"tornBytesDropped":      rec.TornBytes,
		"badCheckpointsSkipped": rec.BadCheckpoints,
		"damagedOldSegments":    rec.DamagedOldSegments,
	}
	return db, nil
}

// AccessLog returns the log of which operation was run against which zone or asset.
func (db *DB) AccessLog() *AccessLog {
	return db.accessLog
}

// Queries returns the read side of the database: aggregates, connectivity, subtree sums,
// scenarios and model runs.
func (db *DB) Queries() *Queries {
	return db.queries
}

// Compiler returns the operation-footprint compiler, which chooses a layout from the access
// log.
func (db *DB) Compiler() *FootprintCompiler {
	return db.compiler
}

// Stats returns the counters of the database.
func (db *DB) Stats() *Stats {
	return &db.stats
}

// Config returns the settings the database was opened with. They must not be changed.
func (db *DB) Config() *Config {
	return db.cfg
}

// ActivePolicy returns the policy of the layout in use: the configured one, or the one of the
// last published layout change.
func (db *DB) ActivePolicy() layout.Policy {
	return layout.Policy(db.activePolicy.Load())
}

// errClosed is the refusal of an operation on a database that was closed.
func errClosed() *Error {
	return NewError(503, "CLOSED", "the database is closed")
}

// ensureOpen returns the refusal of a commit on a database that is closed or stopped.
func (db *DB) ensureOpen() error {
	if db.closed.Load() {
		return errClosed()
	}
	if broken := db.broken.Load(); broken != nil {
		return NewError(503, "STOPPED", "the database stopped after an internal error ("+*broken+"); restart it to recover from the log")
	}
	return nil
}

// stop is called when something failed after a record was appended to the log: memory no
// longer matches the log, so the database refuses further commits. A restart replays the log.
func (db *DB) stop(cause string) *Error {
	db.broken.Store(&cause)
	return NewError(503, "STOPPED", "a commit was logged but could not be applied ("+cause+"); the database accepts no further commits, restart it to recover from the log")
}

// applyLogged runs the part of a commit that follows the append to the log. Nothing in it is
// expected to fail; if it does all the same, by an error or by a panic, the database stops
// instead of drifting from its log.
func (db *DB) applyLogged(apply func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = db.stop(fmt.Sprintf("panic: %v", r))
		}
	}()
	if db.afterAppend != nil {
		db.afterAppend()
	}
	if err := apply(); err != nil {
		return db.stop(err.Error())
	}
	return nil
}

// Close closes the database: every scenario is dropped and the log is closed. Later commits are
// refused; snapshots that were pinned stay readable. Calling it again does nothing.
func (db *DB) Close() error {
	db.writeLock.Lock()
	defer db.writeLock.Unlock()
	if db.closed.Load() {
		return nil
	}
	db.closed.Store(true)
	db.scenariosMu.Lock()
	all := make([]*Scenario, 0, len(db.scenarios))
	for _, sc := range db.scenarios {
		all = append(all, sc)
	}
	db.scenariosMu.Unlock()
	for _, sc := range all {
		db.dropScenario(sc)
	}
	if log := db.wal.Load(); log != nil {
		return log.Close()
	}
	return nil
}

// dropScenario removes a scenario, releases its pin and gives back what it counted against the
// bound. A scenario that is no longer the one registered under its name is left alone.
func (db *DB) dropScenario(sc *Scenario) {
	db.scenariosMu.Lock()
	removed := db.scenarios[sc.Name] == sc
	if removed {
		delete(db.scenarios, sc.Name)
	}
	db.scenariosMu.Unlock()
	if !removed {
		return
	}
	sc.mu.Lock()
	sc.dropped = true
	db.scenarioBytes.Add(-sc.copiedBytes)
	sc.copiedBytes = 0
	sc.mu.Unlock()
	sc.release()
	db.reclaimEpochs()
}
