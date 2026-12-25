package engine

import (
	"github.com/snclabs/plant-flow/internal/kernel"
)

// Hooks for the black-box tests of this package: what a test of the core needs of a scenario
// or of the subtree index without going through the query side.

// SubtreeFromIndex is DB.subtreeFromIndex.
func SubtreeFromIndex(db *DB, s *Snapshot, physical int32) (kernel.SumAgg, bool) {
	return db.subtreeFromIndex(s, physical)
}

// Components is Snapshot.components.
func Components(s *Snapshot) []int32 {
	return s.components()
}

// SetAfterAppend sets the test seam that runs after a commit was appended to the log and
// before it is applied.
func SetAfterAppend(db *DB, f func()) {
	db.writeLock.Lock()
	defer db.writeLock.Unlock()
	db.afterAppend = f
}

// SetAfterListScenarios sets the test seam that a batch over all scenarios calls after it
// listed the scenarios and before it locks any of them; nil takes it out again.
func SetAfterListScenarios(db *DB, f func()) {
	if f == nil {
		db.afterListScenarios.Store(nil)
		return
	}
	db.afterListScenarios.Store(&f)
}

// ForkForTest registers a scenario over the latest snapshot (version nil) or a retained data
// version, the way the query side forks one.
func ForkForTest(db *DB, name string, version *int64) (*Scenario, error) {
	db.scenariosMu.Lock()
	defer db.scenariosMu.Unlock()
	pin, err := db.Pin(version)
	if err != nil {
		return nil, err
	}
	sc := newScenario(name, pin, db.cfg.Clock())
	db.scenarios[name] = sc
	return sc, nil
}

// DropForTest is DB.dropScenario.
func DropForTest(db *DB, sc *Scenario) {
	db.dropScenario(sc)
}

// Dropped reports whether the scenario was dropped.
func Dropped(sc *Scenario) bool {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.dropped
}

// CorruptZoneSum replaces the current snapshot by one whose demand sum of a zone is wrong by
// delta, as a defect in the incremental maintenance would leave it.
func CorruptZoneSum(db *DB, zone int32, delta int64) {
	db.writeLock.Lock()
	defer db.writeLock.Unlock()
	cur := db.current.Load()
	zones := append([]kernel.SumAgg(nil), cur.ZoneDemand...)
	zones[zone].Sum += delta
	next := newSnapshot(cur.Token, cur.Topology, cur.Layout, cur.Open, cur.State, zones, cur.Watermark, cur.CommittedAtMillis, cur.derived)
	db.publish(next, cur)
}

// ConvertUnit is convertUnit.
var ConvertUnit = convertUnit

// FormatFloat and ParseFloat are the text form of a value in the log and in checkpoints.
var (
	FormatFloat = formatFloat
	ParseFloat  = parseFloat
)

// NegativeZeroAsJava is negativeZeroAsJava.
func NegativeZeroAsJava(raw string) string {
	return string(negativeZeroAsJava([]byte(raw)))
}

// FloorDiv is floorDiv.
var FloorDiv = floorDiv

// ForgetSubtreeIndex makes the subtree index describe no snapshot at all, as if it had never
// been built.
func ForgetSubtreeIndex(db *DB) {
	db.writeLock.Lock()
	defer db.writeLock.Unlock()
	x := &db.subtreeIndex
	x.mu.Lock()
	defer x.mu.Unlock()
	x.layout, x.dataVersion, x.topologyVersion = nil, -1, -1
	x.sum, x.usable, x.unclean = nil, nil, nil
}

// SetMaxRecord lowers the largest log record a commit may produce, and returns a function that
// restores it.
func SetMaxRecord(n int64) (restore func()) {
	old := maxRecord
	maxRecord = n
	return func() { maxRecord = old }
}

// SetBeforePinCount sets the test seam that Pin calls between finding a snapshot and counting
// the pin on its epoch; nil takes it out again.
func SetBeforePinCount(db *DB, f func()) {
	if f == nil {
		db.beforePinCount.Store(nil)
		return
	}
	db.beforePinCount.Store(&f)
}
