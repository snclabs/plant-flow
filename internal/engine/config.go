package engine

import (
	"errors"
	"math/bits"
	"time"

	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/wal"
)

// maxBlockNodes is the largest block size: the largest power of two that a Java int holds, so
// that physical indices and block offsets fit an int32.
const maxBlockNodes = 1 << 30

// Config holds the settings of one database. The fields are read once, when the database is
// opened: Open works on a copy. Start from NewConfig, which sets the defaults; the zero value
// is not a usable configuration.
type Config struct {
	// Dir is the data directory for the log and checkpoints; empty keeps everything in memory.
	Dir string

	// BlockNodes is the number of assets per state block; a power of two.
	BlockNodes int

	// Policy is the layout policy used when the topology changes and after a restart.
	Policy layout.Policy

	// Seed is the seed of layout.Random.
	Seed int64

	// Retention says how many committed snapshots stay available for AS OF queries.
	Retention int

	// AllowedLatenessMillis: events older than the newest event time minus this are late.
	AllowedLatenessMillis int64

	// DedupeHorizonMillis: events older than the newest event time minus this are refused.
	DedupeHorizonMillis int64

	// MaxFutureMillis: an event stamped further ahead of the clock than this is refused. A
	// sender whose clock runs ahead would otherwise have its later, correctly stamped readings
	// dropped as superseded.
	MaxFutureMillis int64

	// MaxDedupeIds: at most this many event ids are remembered for deduplication. Past it the
	// oldest are forgotten before the horizon; see Stats.DedupeEvicted.
	MaxDedupeIds int

	// SyncWal forces every commit to the device before acknowledging it.
	SyncWal bool

	// VerifyEvery makes every n-th commit recompute the incrementally maintained aggregates in
	// full and compare; 1 checks every commit, 0 never. Checking costs a scan of each changed
	// zone.
	VerifyEvery int

	// CheckpointEveryRecords writes a checkpoint after this many log records; 0 leaves it to
	// the caller.
	CheckpointEveryRecords int

	// CheckpointEveryBytes writes a checkpoint after this many bytes of logged readings; 0
	// leaves it to the caller.
	CheckpointEveryBytes int64

	// WalSegmentBytes: a log segment is closed and a new one started before it would grow past
	// this size.
	WalSegmentBytes int64

	// WalFaults is a test seam: it makes the log's device fail. Nil in normal use.
	WalFaults wal.FaultHook

	// MaxScenarios is the largest number of scenarios that may exist at one time.
	MaxScenarios int

	// MaxTileBytes is the upper bound of one dense scenario tile; larger batches are split.
	MaxTileBytes int64

	// DenseMinLanes: from this many scenarios on, a batch is executed as a dense tile.
	DenseMinLanes int

	// WarmStartIterations is the iteration budget of a warm-started solve before the full
	// solve is run.
	WarmStartIterations int

	// SolveTimeLimitMillis: a model run that takes longer gives up and is reported invalid; 0
	// sets no limit.
	SolveTimeLimitMillis int64

	// MaxScenarioBytes is the upper bound of the state all scenarios together may hold in
	// copied blocks. A patch that would pass it is refused.
	MaxScenarioBytes int64

	// MaxEventsPerBatch is the largest number of events one call of Ingest may carry.
	MaxEventsPerBatch int

	// MaxCorrections is the number of late readings kept for Corrections; older ones are
	// forgotten.
	MaxCorrections int

	// Clock returns the current time in milliseconds since the epoch.
	Clock func() int64

	// BeforeSolve is called before every model run; it lets tests hold a run while commits
	// continue. Nil in normal use.
	BeforeSolve func()
}

// NewConfig returns the default settings: an in-memory database with the depth-first layout.
func NewConfig() *Config {
	return &Config{
		BlockNodes:            512,
		Policy:                layout.DFS,
		Seed:                  1,
		Retention:             64,
		AllowedLatenessMillis: 5 * 60_000,
		DedupeHorizonMillis:   24 * 3600_000,
		MaxFutureMillis:       5 * 60_000,
		MaxDedupeIds:          1_000_000,
		SyncWal:               true,
		VerifyEvery:           64,
		WalSegmentBytes:       64 * 1024 * 1024,
		MaxScenarios:          1024,
		MaxTileBytes:          256 * 1024 * 1024,
		DenseMinLanes:         8,
		WarmStartIterations:   200,
		SolveTimeLimitMillis:  60_000,
		MaxScenarioBytes:      1024 * 1024 * 1024,
		MaxEventsPerBatch:     100_000,
		MaxCorrections:        10_000,
		Clock:                 func() int64 { return time.Now().UnixMilli() },
	}
}

// Copy returns a copy of the settings.
func (c *Config) Copy() *Config {
	d := *c
	return &d
}

// Validate returns an error for settings no database can be opened with.
func (c *Config) Validate() error {
	if c.BlockNodes < 1 || c.BlockNodes > maxBlockNodes || bits.OnesCount(uint(c.BlockNodes)) != 1 {
		return errors.New("blockNodes must be a power of two")
	}
	if c.Retention < 1 {
		return errors.New("retention must be at least 1")
	}
	if c.AllowedLatenessMillis < 0 || c.DedupeHorizonMillis < c.AllowedLatenessMillis {
		return errors.New("dedupeHorizonMillis must not be smaller than allowedLatenessMillis")
	}
	if int(c.Policy) >= len(layout.Policies()) {
		return errors.New("policy is missing")
	}
	if c.MaxFutureMillis < 0 {
		return errors.New("maxFutureMillis must not be negative")
	}
	if c.MaxDedupeIds < 1 || c.MaxEventsPerBatch < 1 || c.MaxCorrections < 0 || c.MaxScenarios < 0 {
		return errors.New("maxDedupeIds and maxEventsPerBatch must be positive, maxCorrections and maxScenarios not negative")
	}
	if c.VerifyEvery < 0 || c.CheckpointEveryRecords < 0 || c.CheckpointEveryBytes < 0 || c.WalSegmentBytes < 1 {
		return errors.New("verifyEvery, checkpointEveryRecords and checkpointEveryBytes must not be negative, walSegmentBytes must be positive")
	}
	if c.MaxTileBytes < 1 || c.DenseMinLanes < 1 || c.WarmStartIterations < 0 || c.Clock == nil {
		return errors.New("maxTileBytes and denseMinLanes must be positive, warmStartIterations not negative, and a clock is required")
	}
	return nil
}
