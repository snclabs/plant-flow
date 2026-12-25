package engine_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/state"
)

// The tests of TopologyCommitTest.java, as far as they do not need the query side. Zone sums
// are read from the snapshot (zone), traces by the kernel over the snapshot's layout (reach),
// AS OF reads by pinning the data version. The query-level forms (result fields, error codes
// such as UNKNOWN_ZONE and NOT_A_TREE, the "source" of a subtree sum) are ported with the
// query side, as is traceResolvesZonesAndAssetsAndRefusesAmbiguity.

func TestAConnectionChangeIsANewTopologyVersionAndKeepsTheData(t *testing.T) {
	db := plant(t, checkConfig())
	ingest(t, db, d("1", "X", t0, 100), d("2", "Y", t0, 50), d("3", "Z", t0, 40))
	eq(t, "T1", db.Current().Token.Topology(), "topology")
	rep := apply(t, db, model.SetLinkOpen("sx", false))
	eq[any](t, true, rep["changed"], "changed")
	eq[any](t, "T2", rep["topology"], "topology")
	eq[any](t, "V1", rep["snapshot"], "a connection change must not invent a data version")
	eq[any](t, false, rep["structural"], "structural")
	eq[any](t, 5, rep["assets"], "assets")
	eq[any](t, 4, rep["links"], "links")
	eq[any](t, db.Current().Token.Layout(), rep["layout"], "layout")
	eq(t, 190.0, liters(zone(t, db, "zone_A")), "zone_A")
	// X is cut off from the supply now.
	s := db.Current()
	if got := reach(t, s, "X", kernel.Any); !slices.Equal(got, []string{"X"}) {
		t.Fatalf("X reaches %v", got)
	}
	isTrue(t, !connected(t, s, "X", "S"), "X is still connected to S")
	isTrue(t, connected(t, s, "Y", "Z"), "Y and Z are not connected")
}

func TestAChangeThatChangesNothingMakesNoVersion(t *testing.T) {
	db := plant(t, checkConfig())
	rep := apply(t, db, model.SetLinkOpen("sx", true), model.SetSupplyHead("S", 400))
	eq[any](t, false, rep["changed"], "changed")
	eq[any](t, "T1", rep["topology"], "topology in the report")
	eq(t, "T1", db.Current().Token.Topology(), "topology")
	eq(t, int64(1), db.Stats().TopologyCommits.Load(), "topology commits")
}

func TestARefusedChangeHasNoEffect(t *testing.T) {
	db := plant(t, checkConfig())
	ingest(t, db, d("1", "X", t0, 100))
	before := db.Current()
	_, err := db.ApplyTopology([]model.Op{model.AddAsset("N", model.Equipment, "zone_A", 0), model.RemoveAsset("S")})
	var refused *model.Error
	if !errors.As(err, &refused) {
		t.Fatalf("want a model.Error, got %v", err)
	}
	isTrue(t, before == db.Current(), "the snapshot changed")
	eq(t, int32(-1), db.Current().Topology.Slot("N"), "slot of N")
	_, err = db.ApplyTopology(nil)
	if !errors.As(err, &refused) || refused.Code != "BAD_OP" {
		t.Fatalf("no operations: %v", err)
	}
}

func TestStateFollowsAssetsByIDThroughStructuralChanges(t *testing.T) {
	for _, policy := range policies() {
		c := checkConfig()
		c.Policy = policy
		db := plant(t, c)
		ingest(t, db, d("1", "X", t0, 100), d("2", "Y", t0, 50), d("3", "Z", t0, 40), d("4", "P", t0, 7), engine.NewEvent("5", "Y", "temperature", t0, 22.5, "degC"))
		epoch := db.Current().Token.Layout()
		// New assets in front, one removed in the middle: every slot and physical index moves.
		rep := apply(t, db,
			model.RemoveLink("sx"),
			model.RemoveAsset("X"),
			model.AddAsset("A0", model.Junction, "", 0),
			model.AddAsset("N", model.Equipment, "zone_A", 0),
			model.AddLink("sn", "A0", "N", false, true, 3),
			model.AddLink("sa", "S", "A0", false, true, 3))
		eq[any](t, true, rep["structural"], "structural")
		isTrue(t, epoch != db.Current().Token.Layout(), "a structural change needs a new layout epoch")
		eq(t, policy, db.Current().Layout.Policy, "policy of the new layout")
		eq(t, "V1", db.Current().Token.Snapshot(), "snapshot")
		a := zone(t, db, "zone_A")
		eq(t, 90.0, liters(a), policy)
		eq(t, "partial", a.Quality(), "the new asset has no reading yet")
		eq(t, 1, a.Missing(), "missing")
		eq(t, 22.5, zoneFloat(t, db, "zone_A", state.Temperature).Max, "max temperature")
		eq(t, 7.0, liters(zone(t, db, "zone_B")), "zone_B")
		// Event-time memory moved with the assets: an older reading for Y is still superseded.
		outcomes(t, ingest(t, db, d("6", "Y", t0-1, 1)), "superseded")
		// An asset that comes back under the same id starts without history.
		apply(t, db, model.AddAsset("X", model.Equipment, "zone_A", 0))
		eq(t, 2, zone(t, db, "zone_A").Missing(), "missing")
		outcomes(t, ingest(t, db, d("7", "X", t0-1000, 5)), "applied")
		eq(t, 95.0, liters(zone(t, db, "zone_A")), "zone_A")
		verify(t, db)
		closeDB(t, db)
	}
}

func TestZoneMembershipChangesRecomputeTheAggregates(t *testing.T) {
	db := plant(t, checkConfig())
	ingest(t, db, d("1", "X", t0, 100), d("2", "Y", t0, 50), d("3", "Z", t0, 40), d("4", "P", t0, 7))
	epoch := db.Current().Token.Layout()
	apply(t, db, model.SetAssetZone("X", "zone_B"))
	eq(t, epoch, db.Current().Token.Layout(), "zones do not change the index mapping")
	eq(t, 90.0, liters(zone(t, db, "zone_A")), "zone_A")
	eq(t, 107.0, liters(zone(t, db, "zone_B")), "zone_B")
	apply(t, db, model.SetAssetZone("P", ""), model.SetAssetZone("X", ""))
	eq(t, int32(-1), db.Current().Topology.Zone("zone_B"), "zone_B is gone")
	// Later readings keep the incremental sum right for the new membership.
	ingest(t, db, d("5", "X", t0+1, 1), d("6", "Y", t0+1, 2))
	eq(t, 42.0, liters(zone(t, db, "zone_A")), "zone_A")
	verify(t, db)
}

func TestOlderVersionsStayReadableUntilRetentionDropsThem(t *testing.T) {
	c := checkConfig()
	c.Retention = 4
	db := plant(t, c)
	for i := int64(1); i <= 3; i++ {
		ingest(t, db, d("e"+string(rune('0'+i)), "X", t0+i, float64(i*10)))
	}
	pin := func(version int64) *engine.Pin {
		t.Helper()
		p, err := db.Pin(&version)
		if err != nil {
			t.Fatalf("pin %d: %v", version, err)
		}
		t.Cleanup(p.Close)
		return p
	}
	// AS OF: each version answers with its own data, and is not the latest.
	v1 := pin(1).Snapshot
	eq(t, 10.0, liters(zoneOf(t, v1, "zone_A")), "version 1")
	eq(t, "V1", v1.Token.Snapshot(), "snapshot")
	isTrue(t, !v1.Token.SameData(db.Current().Token), "version 1 must not be the latest")
	eq(t, "V3/T1", db.Current().Token.Snapshot()+"/"+db.Current().Token.Topology(), "latest")
	v3 := pin(3).Snapshot
	eq(t, 30.0, liters(zoneOf(t, v3, "zone_A")), "version 3")
	isTrue(t, v3.Token.SameData(db.Current().Token), "version 3 must be the latest")
	// A connection change keeps the data version: version 3 now has two topologies and the
	// latest one answers.
	apply(t, db, model.SetLinkOpen("sx", false))
	v3b := pin(3).Snapshot
	eq(t, "T2", v3b.Token.Topology(), "topology of version 3")
	eq(t, 1, len(reach(t, v3b, "X", kernel.Any)), "X under T2")
	// Version 2 was committed under T1, where X was still connected.
	v2 := pin(2).Snapshot
	eq(t, 5, len(reach(t, v2, "X", kernel.Any)), "X under T1")
	eq(t, "T1", v2.Token.Topology(), "topology of version 2")
	ingest(t, db, d("e4", "X", t0+4, 40))
	ingest(t, db, d("e5", "X", t0+5, 50))
	// Retention is four snapshots: V2/T1 and older are gone, and that is said, not guessed.
	for _, version := range []int64{1, 99} {
		_, err := db.Pin(&version)
		eq(t, "VERSION_NOT_RETAINED", code(t, err), "version ", version)
		var e *engine.Error
		errors.As(err, &e)
		eq(t, 404, e.Status, "status")
	}
	gone := int64(1)
	_, err := db.Pin(&gone)
	eq(t, "version 1 is not retained; the oldest retained version is 3 and the latest is 5", err.Error(), "message")
	eq(t, 4, len(db.Versions()), "retained versions")
	eq[any](t, "V5", db.Versions()[3]["snapshot"], "newest retained")
	eq[any](t, "V3", db.Versions()[0]["snapshot"], "oldest retained")
	eq[any](t, "T1", db.Versions()[0]["topology"], "oldest retained")
	eq(t, 50.0, liters(zoneOf(t, pin(5).Snapshot, "zone_A")), "version 5")
	// What was pinned before it left the history is still whole.
	eq(t, 10.0, liters(zoneOf(t, v1, "zone_A")), "version 1, pinned")
	eq[any](t, 4, db.Describe()["retainedVersions"], "retained versions in the description")

	bad := checkConfig()
	bad.Retention = 0
	if _, err := engine.Open(bad); err == nil {
		t.Fatal("a retention of 0 was accepted")
	}
}

func TestASubtreeSumIsExactAndOnlyOfferedOnAVerifiedTree(t *testing.T) {
	db := open(t, checkConfig())
	apply(t, db,
		model.AddAsset("S", model.Supply, "", 400),
		model.AddAsset("J1", model.Junction, "", 0),
		model.AddAsset("J2", model.Junction, "", 0),
		model.AddAsset("A", model.Equipment, "z", 0),
		model.AddAsset("B", model.Equipment, "z", 0),
		model.AddAsset("C", model.Equipment, "z", 0),
		model.AddLink("1", "S", "J1", false, true, 1),
		model.AddLink("2", "S", "J2", false, true, 1),
		model.AddLink("3", "J1", "A", false, true, 1),
		model.AddLink("4", "J1", "B", false, true, 1),
		model.AddLink("5", "J2", "C", false, true, 1))
	ingest(t, db, d("a", "A", t0, 1.5), d("b", "B", t0, 2.25), d("c", "C", t0, 4))
	// The latest version is answered from the index ("fenwick" in the query result).
	indexed := func(asset string) kernel.SumAgg {
		t.Helper()
		s := db.Current()
		agg, ok := engine.SubtreeFromIndex(db, s, phys(t, s, asset))
		isTrue(t, ok, "the index does not answer for the latest version")
		eq(t, subtreeScan(t, s, asset), agg, "index and scan of ", asset)
		return agg
	}
	j1 := indexed("J1")
	eq(t, 3.75, liters(j1), "J1")
	eq(t, 3, j1.Members, "members")
	eq(t, "partial", j1.Quality(), "the junction itself has no demand reading")
	eq(t, 7.75, liters(indexed("S")), "S")
	eq(t, 4.0, liters(indexed("C")), "C")
	eq(t, "complete", indexed("C").Quality(), "C")
	// An older version is not answered by the index but by a scan of the range, with the same
	// exact value.
	v1 := db.Current()
	ingest(t, db, d("a2", "A", t0+1, 10))
	_, ok := engine.SubtreeFromIndex(db, v1, phys(t, v1, "J1"))
	isTrue(t, !ok, "the index answered for a version it does not describe")
	eq(t, 3.75, liters(subtreeScan(t, v1, "J1")), "J1 as of version 1")
	eq(t, 12.25, liters(indexed("J1")), "J1")
	// Closing a loop ends the tree: the index offers nothing rather than counting twice.
	apply(t, db, model.AddLink("6", "A", "C", false, true, 1))
	s := db.Current()
	isTrue(t, s.Layout.Tree == nil, "a loop is not a tree")
	_, ok = engine.SubtreeFromIndex(db, s, phys(t, s, "J1"))
	isTrue(t, !ok, "the index answered without a verified tree")
	eq[any](t, false, db.Describe()["verifiedTree"], "verifiedTree")
	isTrue(t, db.Describe()["treeReason"] != "", "the reason is given")
	// Version 2 now belongs to the looped topology as well; version 1, committed under the
	// tree, still answers.
	two := int64(2)
	p2, err := db.Pin(&two)
	if err != nil {
		t.Fatal(err)
	}
	isTrue(t, p2.Snapshot.Layout.Tree == nil, "version 2 is read under the looped topology")
	p2.Close()
	eq(t, 3.75, liters(subtreeScan(t, v1, "J1")), "J1 as of version 1")
}
