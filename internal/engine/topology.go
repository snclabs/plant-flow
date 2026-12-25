package engine

import (
	"errors"

	"github.com/snclabs/plant-flow/internal/model"
)

// topologyRecord is the log record of a topology commit. Version 0.1.0 logged the list of
// operations alone; later versions add the commit time.
type topologyRecord struct {
	Now int64      `json:"now"`
	Ops []model.Op `json:"ops"`
}

// pending is a topology version that was built and checked but not committed.
type pending struct {
	next      *Snapshot
	lastEvent [numFields][]int64
}

// ApplyTopology commits connection changes as the next topology version. The new version is
// built and checked in full before anything is logged or published; a refused change has no
// effect.
//
// The report has "changed" (bool) and "topology" (such as "T3"); when something changed also
// "snapshot" and "layout" (strings), "structural" (bool: assets or links were added or
// removed) and "assets" and "links" (int).
//
// An invalid operation is refused with a *model.Error; a database that is closed or stopped
// with an *Error of status 503. Any other error comes from the log, and the change was not
// committed (unless the log reports that it stopped, see wal.Log.Append).
func (db *DB) ApplyTopology(ops []model.Op) (map[string]any, error) {
	db.writeLock.Lock()
	defer db.writeLock.Unlock()
	if err := db.ensureOpen(); err != nil {
		return nil, err
	}
	s := db.current.Load()
	applied, err := s.Topology.Apply(ops)
	if err != nil {
		return nil, err
	}
	if applied.Noop() {
		return map[string]any{"changed": false, "topology": s.Token.Topology()}, nil
	}
	now := db.cfg.Clock()
	p, err := db.prepareTopology(s, applied, recreated(ops), now)
	if err != nil {
		return nil, err
	}
	if log := db.wal.Load(); log != nil {
		body, err := marshalJSON(topologyRecord{Now: now, Ops: ops})
		if err != nil {
			return nil, err
		}
		body = negativeZeroAsJava(body)
		if err := fitsOneRecord(body, "connection change", "operations"); err != nil {
			return nil, err
		}
		if _, err := log.Append(recTopology, body); err != nil {
			return nil, err
		}
		db.recordsSinceCheckpoint++
	}
	if err := db.applyLogged(func() error {
		db.commitTopology(p)
		return nil
	}); err != nil {
		return nil, err
	}
	report := map[string]any{
		"changed":    true,
		"topology":   p.next.Token.Topology(),
		"snapshot":   p.next.Token.Snapshot(),
		"layout":     p.next.Token.Layout(),
		"structural": applied.Structural(),
		"assets":     p.next.Topology.AssetCount(),
		"links":      p.next.Topology.LinkCount(),
	}
	db.maybeCheckpoint()
	return report, nil
}

// recreated returns the ids that one batch removes and adds again. Such an asset is a new one
// under an old name: it must not inherit the readings of the asset that was removed.
func recreated(ops []model.Op) map[string]bool {
	removed := map[string]bool{}
	out := map[string]bool{}
	for i := range ops {
		switch ops[i].Op {
		case model.OpRemoveAsset:
			removed[ops[i].ID] = true
		case model.OpAddAsset:
			if removed[ops[i].ID] {
				out[ops[i].ID] = true
			}
		}
	}
	return out
}

// prepareTopology builds the snapshot of the next topology version. It changes nothing of the
// database (but for taking the next epoch number when a layout is built).
func (db *DB) prepareTopology(s *Snapshot, a model.Applied, recreated map[string]bool, now int64) (*pending, error) {
	t := a.Topology
	l := s.Layout
	st := s.State
	nextLast := db.lastEvent
	if a.Structural() {
		var err error
		if l, err = db.buildLayout(t, db.ActivePolicy()); err != nil {
			return nil, err
		}
		n := l.N
		oldIndex := make([]int32, n)
		if a.AssetsChanged {
			for f := range nextLast {
				row := make([]int64, n)
				for i := range row {
					row[i] = NoWatermark
				}
				nextLast[f] = row
			}
			for slot := 0; slot < n; slot++ {
				id := t.AssetIDs[slot]
				old := int32(-1)
				if !recreated[id] {
					old = s.Topology.Slot(id)
				}
				if old < 0 {
					oldIndex[l.Phys[slot]] = -1
					continue
				}
				oldIndex[l.Phys[slot]] = s.Layout.Phys[old]
				for f := range nextLast {
					nextLast[f][slot] = db.lastEvent[f][old]
				}
			}
		} else {
			for p := range oldIndex {
				oldIndex[p] = s.Layout.Phys[l.Slot[p]]
			}
		}
		st = s.State.Remap(n, oldIndex)
	} else if a.ZonesChanged {
		var err error
		if l, err = s.Layout.WithZones(t); err != nil {
			return nil, err
		}
	}
	if db.cfg.VerifyEvery > 0 && (a.Structural() || a.ZonesChanged) {
		if problem := l.Validate(t); problem != "" {
			return nil, errors.New("new topology version failed validation: " + problem)
		}
	}
	open := s.Open
	if a.Structural() || a.OpenChanged {
		open = l.OpenMask(t)
	}
	zones := s.ZoneDemand
	if a.Structural() || a.ZonesChanged {
		zones = zoneDemand(l, st)
	}
	next := newSnapshot(
		SnapshotToken{TopologyVersion: t.Version, DataVersion: s.Token.DataVersion, LayoutEpoch: l.Epoch},
		t,
		l,
		open,
		st,
		zones,
		s.Watermark,
		now,
		&Derived{})
	return &pending{next: next, lastEvent: nextLast}, nil
}

// commitTopology makes a prepared topology version the current one.
func (db *DB) commitTopology(p *pending) {
	db.subtreeIndex.rebuild(p.next)
	db.lastEvent = p.lastEvent
	if db.tracker != nil {
		db.tracker.invalid = true
	}
	db.publish(p.next, nil)
	db.stats.TopologyCommits.Add(1)
}
