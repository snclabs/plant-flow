package engine

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
)

// The states of a layout epoch.
const (
	epochRetired int32 = iota
	epochActive
	epochReclaimed
)

var epochStateNames = [...]string{"retired", "active", "reclaimed"}

// epochInfo is one layout epoch and who still uses it.
type epochInfo struct {
	epoch           int64
	policy          string
	createdAtMillis int64
	// pins counts the readers that hold a snapshot of this epoch. A reclaimed epoch holds a
	// large negative count.
	pins atomic.Int64
	// state is epochActive, epochRetired or epochReclaimed.
	state             atomic.Int32
	reclaimedAtMillis atomic.Int64
}

// Pin is a reader's hold on one snapshot. Close it when the read is done.
type Pin struct {
	// Snapshot is the pinned snapshot. It and its layout stay valid until the pin is closed.
	Snapshot *Snapshot

	db       *DB
	info     *epochInfo
	mu       sync.Mutex
	released bool
}

// Close gives up the hold. Calling it again does nothing.
func (p *Pin) Close() {
	p.mu.Lock()
	if p.released {
		p.mu.Unlock()
		return
	}
	p.released = true
	p.mu.Unlock()
	p.info.pins.Add(-1)
	if p.info.state.Load() != epochActive {
		p.db.reclaimEpochs()
	}
}

// Current returns the latest committed snapshot. Use Pin for anything longer than one read.
func (db *DB) Current() *Snapshot {
	return db.current.Load()
}

// resolve returns the latest snapshot, or the retained snapshot of a data version.
func (db *DB) resolve(dataVersion *int64) (*Snapshot, error) {
	if dataVersion == nil {
		return db.current.Load(), nil
	}
	db.historyLock.Lock()
	defer db.historyLock.Unlock()
	var found *Snapshot
	for _, s := range db.history {
		if s.Token.DataVersion == *dataVersion {
			found = s
		}
	}
	if found == nil {
		cur := db.current.Load()
		oldest := cur
		if len(db.history) > 0 {
			oldest = db.history[0]
		}
		return nil, NotFound(
			"VERSION_NOT_RETAINED",
			"version "+strconv.FormatInt(*dataVersion, 10)+" is not retained; the oldest retained version is "+
				strconv.FormatInt(oldest.Token.DataVersion, 10)+
				" and the latest is "+strconv.FormatInt(cur.Token.DataVersion, 10))
	}
	return found, nil
}

// Pin pins the latest snapshot (dataVersion nil), or the retained snapshot of a data version;
// of several snapshots of one data version it is the newest. The snapshot and its layout stay
// valid until the pin is closed.
//
// A data version that is not retained is refused with status 404 and the code
// VERSION_NOT_RETAINED.
func (db *DB) Pin(dataVersion *int64) (*Pin, error) {
	for {
		s, err := db.resolve(dataVersion)
		if err != nil {
			return nil, err
		}
		if hook := db.beforePinCount.Load(); hook != nil {
			(*hook)()
		}
		// A reclaimed epoch holds a large negative count, so a pin on it can never look valid.
		if info := db.epoch(s.Layout.Epoch); info != nil {
			if info.pins.Add(1) > 0 {
				return &Pin{Snapshot: s, db: db, info: info}, nil
			}
			info.pins.Add(-1)
		}
	}
}

// publish makes next the current snapshot. replaced, if given, is the history entry of the
// same data version that next stands in for (a layout switch); both changes happen in one
// step, so a reader never finds the version missing.
func (db *DB) publish(next, replaced *Snapshot) {
	db.historyLock.Lock()
	prev := db.current.Load()
	epoch := next.Layout.Epoch
	info := db.epoch(epoch)
	if info == nil {
		info = &epochInfo{epoch: epoch, policy: next.Layout.Policy.Label(), createdAtMillis: db.cfg.Clock()}
		db.epochs.Store(epoch, info)
	}
	info.state.Store(epochActive)
	if prev != nil && prev.Layout.Epoch != epoch {
		if old := db.epoch(prev.Layout.Epoch); old != nil {
			old.state.Store(epochRetired)
		}
	}
	if replaced != nil {
		if i := lastIndex(db.history, replaced); i >= 0 {
			db.history = slices.Delete(db.history, i, i+1)
		}
	}
	db.history = append(db.history, next)
	if extra := len(db.history) - db.cfg.Retention; extra > 0 {
		db.history = slices.Delete(db.history, 0, extra)
	}
	db.current.Store(next)
	db.historyLock.Unlock()
	db.reclaimEpochs()
}

// lastIndex returns the index of the last entry of history that is s itself, or -1.
func lastIndex(history []*Snapshot, s *Snapshot) int {
	for i := len(history) - 1; i >= 0; i-- {
		if history[i] == s {
			return i
		}
	}
	return -1
}

// reclaimEpochs marks retired epochs that nothing references any more as reclaimed.
func (db *DB) reclaimEpochs() {
	referenced := map[int64]bool{}
	// A scenario keeps its base pinned from before it is registered until after it is taken
	// out again, so the pin count alone keeps its epoch from being reclaimed. Its epoch is
	// noted here all the same, and before historyLock is taken: a fork pins its base while it
	// holds scenariosMu.
	db.scenariosMu.Lock()
	for _, sc := range db.scenarios {
		referenced[sc.Base.Layout.Epoch] = true
	}
	db.scenariosMu.Unlock()
	db.historyLock.Lock()
	defer db.historyLock.Unlock()
	for _, s := range db.history {
		referenced[s.Layout.Epoch] = true
	}
	// Oldest first, so that the oldest are also the first to be forgotten.
	for _, info := range db.epochInfos() {
		// Taking the count from zero to a large negative number is the reclamation: a reader
		// that pins at the same moment either got in before it, or sees a count that is not
		// positive and looks the snapshot up again.
		if info.state.Load() == epochRetired && !referenced[info.epoch] && info.pins.CompareAndSwap(0, math.MinInt64/2) {
			info.state.Store(epochReclaimed)
			info.reclaimedAtMillis.Store(db.cfg.Clock())
			db.stats.EpochsReclaimed.Add(1)
			db.reclaimed = append(db.reclaimed, info.epoch)
		}
	}
	if extra := len(db.reclaimed) - reclaimedKept; extra > 0 {
		for _, e := range db.reclaimed[:extra] {
			db.epochs.Delete(e)
		}
		db.reclaimed = slices.Delete(db.reclaimed, 0, extra)
	}
}

// epoch returns the record of a layout epoch, or nil when there is none (any more).
func (db *DB) epoch(epoch int64) *epochInfo {
	if info, ok := db.epochs.Load(epoch); ok {
		return info.(*epochInfo)
	}
	return nil
}

// epochInfos returns the records of the layout epochs, in ascending order.
func (db *DB) epochInfos() []*epochInfo {
	var infos []*epochInfo
	db.epochs.Range(func(_, info any) bool {
		infos = append(infos, info.(*epochInfo))
		return true
	})
	slices.SortFunc(infos, func(a, b *epochInfo) int { return cmp.Compare(a.epoch, b.epoch) })
	return infos
}

// Versions returns the retained data versions, oldest first. Each entry has "snapshot",
// "topology" and "layout" (strings such as "V3", "T1", "E7") and "committedAt" (int64,
// milliseconds).
func (db *DB) Versions() []map[string]any {
	db.historyLock.Lock()
	defer db.historyLock.Unlock()
	out := make([]map[string]any, 0, len(db.history))
	for _, s := range db.history {
		out = append(out, map[string]any{
			"snapshot":    s.Token.Snapshot(),
			"topology":    s.Token.Topology(),
			"layout":      s.Token.Layout(),
			"committedAt": s.CommittedAtMillis,
		})
	}
	return out
}

// Epochs returns the layout epochs on record, in ascending order. Each entry has "epoch" (such
// as "E7"), "policy" (the label), "state" ("active", "retired" or "reclaimed") and "pins"
// (int64, the number of readers that hold the epoch).
func (db *DB) Epochs() []map[string]any {
	infos := db.epochInfos()
	out := make([]map[string]any, 0, len(infos))
	for _, i := range infos {
		out = append(out, map[string]any{
			"epoch":  "E" + strconv.FormatInt(i.epoch, 10),
			"policy": i.policy,
			"state":  epochStateNames[i.state.Load()],
			"pins":   max(0, i.pins.Load()),
		})
	}
	return out
}
