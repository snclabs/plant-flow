package engine

import (
	"errors"
	"maps"
	"sync"
)

// MaxAccessKeys is the largest number of keys the access log keeps per kind of operation
// (AccessLog.MAX_KEYS in Java). Operations on further keys are not counted.
const MaxAccessKeys = 8192

// AccessLog counts which operation was run against which zone or asset. The footprint compiler
// reads it to weigh candidate layouts. Keys are stable ids, so the log survives topology and
// layout changes. Its methods may be called from several goroutines.
type AccessLog struct {
	mu         sync.Mutex
	zoneAgg    map[string]int64
	subtree    map[string]int64
	traceAsset map[string]int64
	traceZone  map[string]int64
	total      int64
	// served counts the operations answered from a cache or an index, without reading the
	// layout.
	served int64
	// clears counts the calls of Clear, so that a reader of total can tell a log that was
	// emptied and filled again from one that only grew.
	clears int64
}

// NewAccessLog returns an empty access log.
func NewAccessLog() *AccessLog {
	return &AccessLog{
		zoneAgg:    map[string]int64{},
		subtree:    map[string]int64{},
		traceAsset: map[string]int64{},
		traceZone:  map[string]int64{},
	}
}

func (a *AccessLog) bump(m map[string]int64, key string, by int64) {
	v, ok := m[key]
	if !ok && len(m) >= MaxAccessKeys {
		return
	}
	m[key] = v + by
	a.total += by
}

// AggZone counts one aggregate over a zone.
func (a *AccessLog) AggZone(zone string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.bump(a.zoneAgg, zone, 1)
}

// Subtree counts one subtree sum below an asset.
func (a *AccessLog) Subtree(asset string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.bump(a.subtree, asset, 1)
}

// TraceAsset counts one trace that started at an asset.
func (a *AccessLog) TraceAsset(asset string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.bump(a.traceAsset, asset, 1)
}

// TraceZone counts one trace that started at a zone.
func (a *AccessLog) TraceZone(zone string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.bump(a.traceZone, zone, 1)
}

// Record adds a whole number of repetitions at once; used by tests and benchmarks. The kind is
// "agg_zone", "subtree_sum", "trace_asset" or "trace_zone"; any other is an error.
func (a *AccessLog) Record(kind, key string, times int64) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch kind {
	case "agg_zone":
		a.bump(a.zoneAgg, key, times)
	case "subtree_sum":
		a.bump(a.subtree, key, times)
	case "trace_asset":
		a.bump(a.traceAsset, key, times)
	case "trace_zone":
		a.bump(a.traceZone, key, times)
	default:
		return errors.New("unknown access kind " + kind)
	}
	return nil
}

// ServedWithoutScan counts an operation that was answered without scanning its members: a zone
// sum taken from the snapshot, a subtree sum from the index. Its cost does not depend on the
// layout, so it is not part of the workload a layout is chosen for.
func (a *AccessLog) ServedWithoutScan() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.served++
}

// Total returns the operations logged so far that read the layout. It only grows, except
// through Clear.
func (a *AccessLog) Total() int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.total
}

// totalAndClears returns Total together with the number of times the log was cleared, both
// read at the same moment.
func (a *AccessLog) totalAndClears() (total, clears int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.total, a.clears
}

// Served returns the operations counted by ServedWithoutScan.
func (a *AccessLog) Served() int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.served
}

// Clear forgets everything that was counted.
func (a *AccessLog) Clear() {
	a.mu.Lock()
	defer a.mu.Unlock()
	clear(a.zoneAgg)
	clear(a.subtree)
	clear(a.traceAsset)
	clear(a.traceZone)
	a.total = 0
	a.served = 0
	a.clears++
}

// zoneAggCounts returns a copy of the aggregate counts per zone.
func (a *AccessLog) zoneAggCounts() map[string]int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return maps.Clone(a.zoneAgg)
}

// subtreeCounts returns a copy of the subtree sum counts per asset.
func (a *AccessLog) subtreeCounts() map[string]int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return maps.Clone(a.subtree)
}

// traceAssetCounts returns a copy of the trace counts per start asset.
func (a *AccessLog) traceAssetCounts() map[string]int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return maps.Clone(a.traceAsset)
}

// traceZoneCounts returns a copy of the trace counts per start zone.
func (a *AccessLog) traceZoneCounts() map[string]int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return maps.Clone(a.traceZone)
}

// ToMap returns the counters for operators: "total" and "servedWithoutScan" (int64),
// "aggZoneKeys", "subtreeKeys" and "traceKeys" (int).
func (a *AccessLog) ToMap() map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	return map[string]any{
		"total":             a.total,
		"servedWithoutScan": a.served,
		"aggZoneKeys":       len(a.zoneAgg),
		"subtreeKeys":       len(a.subtree),
		"traceKeys":         len(a.traceAsset) + len(a.traceZone),
	}
}
