package engine

import "maps"

// Describe returns a description of the current state for operators.
//
// The keys: "snapshot", "topology", "layout" (strings such as "V3", "T1", "E7"), "policy" (the
// label of the layout policy), "assets", "links", "zones", "blockNodes" (int), "verifiedTree"
// (bool) and, without a verified tree, "treeReason" (string), "watermark" (int64, or nil
// before the first event), "persistent" (bool), "scenarios" (int), "scenarioBytes" (int64),
// "retainedVersions" (int), and four maps:
//
//   - "stats": the counters of Stats under their Java names, such as "dataCommits", each an
//     int64;
//   - "health": "acceptingCommits" (bool) and "stopped", "logFailure", "lastCheckpointError",
//     "lastIntegrityEvent" (each a string, or nil when there is nothing to report);
//   - "recovery": what the last start found: "checkpointLsn", "replayedRecords",
//     "tornBytesDropped" (int64), "checkpointLoaded" (bool), "badCheckpointsSkipped",
//     "damagedOldSegments" (int);
//   - "accessLog": see AccessLog.ToMap.
func (db *DB) Describe() map[string]any {
	s := db.current.Load()
	m := map[string]any{
		"snapshot":     s.Token.Snapshot(),
		"topology":     s.Token.Topology(),
		"layout":       s.Token.Layout(),
		"policy":       s.Layout.Policy.Label(),
		"assets":       s.Layout.N,
		"links":        s.Layout.M,
		"zones":        len(s.Topology.Zones),
		"blockNodes":   s.Layout.BlockNodes,
		"verifiedTree": s.Layout.Tree != nil,
	}
	if s.Layout.Tree == nil {
		m["treeReason"] = s.Layout.TreeReason
	}
	m["watermark"] = nil
	if s.Watermark != NoWatermark {
		m["watermark"] = s.Watermark
	}
	log := db.wal.Load()
	m["persistent"] = log != nil
	db.scenariosMu.Lock()
	m["scenarios"] = len(db.scenarios)
	db.scenariosMu.Unlock()
	m["scenarioBytes"] = db.scenarioBytes.Load()
	m["retainedVersions"] = len(db.Versions())
	m["stats"] = map[string]any{
		"dataCommits":         db.stats.DataCommits.Load(),
		"topologyCommits":     db.stats.TopologyCommits.Load(),
		"layoutSwitches":      db.stats.LayoutSwitches.Load(),
		"layoutSwitchAborts":  db.stats.LayoutSwitchAborts.Load(),
		"eventsApplied":       db.stats.EventsApplied.Load(),
		"eventsCorrection":    db.stats.EventsCorrection.Load(),
		"eventsSuperseded":    db.stats.EventsSuperseded.Load(),
		"eventsDuplicate":     db.stats.EventsDuplicate.Load(),
		"eventsRejected":      db.stats.EventsRejected.Load(),
		"incrementalVerified": db.stats.IncrementalVerified.Load(),
		"incrementalMismatch": db.stats.IncrementalMismatch.Load(),
		"checkpoints":         db.stats.Checkpoints.Load(),
		"checkpointFailures":  db.stats.CheckpointFailures.Load(),
		"epochsReclaimed":     db.stats.EpochsReclaimed.Load(),
		"dedupeEvicted":       db.stats.DedupeEvicted.Load(),
	}
	logFailure := ""
	if log != nil {
		logFailure = log.Failure()
	}
	broken := db.broken.Load()
	m["health"] = map[string]any{
		"acceptingCommits":    !db.closed.Load() && broken == nil && logFailure == "",
		"stopped":             textOrNil(broken),
		"logFailure":          textOrNil(nonEmpty(logFailure)),
		"lastCheckpointError": textOrNil(db.lastCheckpointError.Load()),
		"lastIntegrityEvent":  textOrNil(db.lastIntegrityEvent.Load()),
	}
	m["recovery"] = maps.Clone(db.recovery)
	m["accessLog"] = db.accessLog.ToMap()
	return m
}

// textOrNil returns the text s points to, or nil (not a nil pointer) for none.
func textOrNil(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

// nonEmpty returns a pointer to s, or nil when s is empty.
func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
