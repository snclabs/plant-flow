package engine_test

import (
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/state"
)

// The on-disk formats are shared with version 0.1.x, which was written in Java: a data
// directory written by that version must open here with the same content.
//
// testdata/java holds three data directories that the Java engine this package was ported from
// wrote from one fixed history, and expected.txt, which is what the Java engine then held, by
// stable ids. At the time of the port the directories this package writes were also opened by
// the Java engine and gave the same content. To keep the directories this test writes, set
// PLANTFLOW_KEEP_DIR to an empty directory.

// javaConfig is the configuration the Java driver wrote the directories with.
func javaConfig(dir string, now *int64) *engine.Config {
	c := engine.NewConfig()
	c.Dir = dir
	c.BlockNodes = 8
	c.SyncWal = false
	c.VerifyEvery = 1
	c.AllowedLatenessMillis = 60_000
	c.Clock = func() int64 { return *now }
	return c
}

func hexID(s string) string {
	if s == "" {
		return "-"
	}
	return hex.EncodeToString([]byte(s))
}

// javaDump is Gen.dump: what the database holds, by stable ids.
func javaDump(db *engine.DB) string {
	s := db.Current()
	topo := s.Topology
	var lines []string
	for slot, id := range topo.AssetIDs {
		p := s.Layout.Phys[slot]
		zoneName, _ := topo.ZoneName(int32(slot))
		line := fmt.Sprintf("asset %s kind=%s zone=%s head=%x", hexID(id), topo.Kinds[slot].Label(), hexID(zoneName), math.Float64bits(topo.Heads[slot]))
		for _, f := range state.Fields() {
			q := s.State.Quality(p, f)
			line += " " + f.Label() + "=" + state.Label(q)
			if state.Usable(q) {
				if f == state.Demand {
					line += fmt.Sprintf(":%d", s.State.DemandFixed(p))
				} else {
					line += fmt.Sprintf(":%x", math.Float64bits(s.State.Value(p, f)))
				}
			}
		}
		lines = append(lines, line)
	}
	for k, id := range topo.LinkIDs {
		lines = append(lines, fmt.Sprintf("link %s %s %s directed=%v open=%v g=%x", hexID(id), hexID(topo.AssetIDs[topo.LinkFrom[k]]), hexID(topo.AssetIDs[topo.LinkTo[k]]), topo.LinkDirected[k], topo.LinkOpen[k], math.Float64bits(topo.LinkG[k])))
	}
	for z, name := range topo.Zones {
		a := s.ZoneDemand[z]
		lines = append(lines, fmt.Sprintf("zone %s sum=%d usable=%d unclean=%d members=%d", hexID(name), a.Sum, a.Usable, a.Unclean, a.Members))
	}
	sort.Strings(lines)
	var b strings.Builder
	fmt.Fprintf(&b, "token %s %s\nwatermark %d\ncommittedAt %d\n", s.Token.Topology(), s.Token.Snapshot(), s.Watermark, s.CommittedAtMillis)
	for _, l := range lines {
		b.WriteString(l + "\n")
	}
	for _, c := range db.Corrections() {
		fmt.Fprintf(&b, "correction %s %s %v %v %v\n", hexID(c["eventId"].(string)), hexID(c["assetId"].(string)), c["field"], c["eventTime"], c["revisedVersion"])
	}
	return b.String()
}

// javaHistory is Gen.write: the history the reference directories were written from.
// With checkpoints 0 no checkpoint is written, with 1 one in the middle, with 2 also one at
// the end.
func javaHistory(t testing.TB, db *engine.DB, now *int64, checkpoints int) {
	t.Helper()
	rocket := "pump-🚀"
	oddZone := `zone <B>&"q"`
	oddID := "ev<1>&\"x\"\\\t\u0001é🚀 "
	nan := math.NaN()
	apply(t, db,
		model.AddAsset("S", model.Supply, "", 400.5),
		model.AddAsset("S2", model.Supply, "", math.Copysign(0, -1)),
		model.AddAsset("J", model.Junction, "", 0),
		model.AddAsset("X", model.Equipment, "zone_A", 0),
		model.AddAsset("Y", model.Equipment, "zone_A", 0),
		model.AddAsset("Z", model.Equipment, "zone_A", 0),
		model.AddAsset("P", model.Equipment, oddZone, 0),
		model.AddAsset(rocket, model.Equipment, "zone_A", 0),
		model.AddLink("sj", "S", "J", false, true, 10),
		model.AddLink("jx", "J", "X", true, true, 1.0e-5),
		model.AddLink("jy", "J", "Y", false, false, 2.5),
		model.AddLink("jz", "J", "Z", false, true, 1e21),
		model.AddLink("sp", "S2", "P", false, true, pointThree),
		model.AddLink("jr", "J", rocket, false, true, 7))
	at := t0 + 600_000
	outcomes(t, ingest(t, db,
		event("e1", "X", "demand", at, 100.0, "L/min", "good"),
		event("e2", "Y", "demand", at, 50.125, "L/min", ""),
		event("e3", "Z", "demand", at, 6.0, "m3/h", "good"),
		event("e4", "X", "pressure", at, 3.0, "bar", "good"),
		event("e5", "Y", "pressure", at, 1.0e-5, "kPa", "good"),
		event("e6", "X", "temperature", at, 295.15, "K", "good"),
		event("e7", "Y", "temperature", at, 68.0, "degF", "good"),
		event("e8", "X", "status", at, 3.0, "", ""),
		event("e9", "P", "demand", at, 0.0005, "L/min", "good"),
		event("e10", rocket, "demand", at, state.DemandMax, "L/min", "good"),
		event(oddID, "Z", "temperature", at, math.Copysign(0, -1), "degC", "good"),
		event("e11", "Z", "pressure", at, 1e9, "kPa", "good"),
		event("e12", "P", "temperature", at, pointThree, "degC", "good"),
		event("bad1", "nobody", "demand", at, 1.0, "L/min", "good")),
		"applied", "applied", "applied", "applied", "applied", "applied", "applied", "applied", "applied", "applied", "applied", "applied", "applied", "rejected:unknown_asset")
	*now += 1000
	outcomes(t, ingest(t, db,
		engine.MissingEvent("m1", "Z", "demand", at+10),
		event("b1", "Y", "demand", at+10, 55.0, "L/min", "bad"),
		event("u1", "X", "pressure", at+10, 250_000.0, "Pa", "uncertain"),
		event("late1", "P", "pressure", t0+1000, 14.5, "psi", "good"),
		event("old1", "X", "demand", t0+1, 5.0, "L/min", "good"),
		event("e1", "X", "demand", at+20, 7.0, "L/min", "good"),
		event("b2", "Z", "status", at+10, nan, "", "bad")),
		"applied", "applied", "applied", "correction", "superseded", "duplicate", "applied")
	*now += 1000
	apply(t, db,
		model.SetLinkOpen("jy", true),
		model.SetAssetZone("Z", "zone_C"),
		model.SetSupplyHead("S", 123.456),
		model.SetLinkConductance("sj", 1234567.0))
	if checkpoints >= 1 {
		mustCheckpoint(t, db)
	}
	*now += 5000
	apply(t, db,
		model.RemoveLink("jx"),
		model.RemoveAsset("X"),
		model.AddAsset("X", model.Junction, "zone_A", 0),
		model.AddLink("jx", "X", "J", false, true, 3),
		model.AddAsset("N", model.Equipment, "zone_C", 0),
		model.AddLink("xn", "X", "N", true, false, 0.5))
	*now += 1000
	outcomes(t, ingest(t, db,
		event("x1", "X", "demand", t0+5, 5.0, "L/min", "good"),
		event("n1", "N", "temperature", at+30, -40.0, "degF", "good"),
		event("y1", "Y", "demand", at+100_000, 7.25, "L/min", "uncertain"),
		event("late2", "Z", "pressure", at+5, 123456789.125, "kPa", "uncertain"),
		event("late3", "N", "demand", t0+2000, 1.5, "L/min", "good"),
		engine.MissingEvent("m2", "N", "pressure", t0+2000)),
		"correction", "applied", "applied", "correction", "correction", "correction")
	*now += 1000
	apply(t, db, model.SetSupplyHead("S", 1.0e-7), model.SetAssetZone("P", ""))
	if checkpoints >= 2 {
		mustCheckpoint(t, db)
	}
}

func javaExpected(t testing.TB) string {
	t.Helper()
	return string(readFile(t, filepath.Join("testdata", "java", "expected.txt")))
}

// again is the check of Gen "dump" for the memory of event ids and event times: a known id is
// a duplicate, a reading older than the stored one is superseded, a newer one applied.
func again(t testing.TB, db *engine.DB) {
	t.Helper()
	outcomes(t, ingest(t, db,
		event("y1", "Y", "demand", t0+800_000, 1.0, "L/min", "good"),
		event("fresh-old", "Y", "demand", t0+600_010, 1.0, "L/min", "good"),
		event("fresh-new", "Y", "demand", t0+700_001, 2.0, "L/min", "good")),
		"duplicate", "superseded", "applied")
}

func TestADataDirectoryWrittenByTheJavaVersionIsRead(t *testing.T) {
	want := javaExpected(t)
	for _, c := range []struct {
		name                    string
		checkpointLsn, replayed int64
		checkpointLoaded        bool
	}{
		{name: "log", replayed: 7},
		{name: "ckpt", checkpointLsn: 4, replayed: 3, checkpointLoaded: true},
		{name: "ckptonly", checkpointLsn: 7, checkpointLoaded: true},
	} {
		dir := filepath.Join(t.TempDir(), c.name)
		copyDir(t, filepath.Join("testdata", "java", c.name), dir)
		now := t0 + 9_999_999
		db := open(t, javaConfig(dir, &now))
		eq(t, want, javaDump(db), c.name)
		verify(t, db)
		rec := recovery(t, db)
		eq[any](t, c.checkpointLsn, rec["checkpointLsn"], c.name, ": checkpoint LSN")
		eq[any](t, c.checkpointLoaded, rec["checkpointLoaded"], c.name, ": checkpoint loaded")
		eq[any](t, c.replayed, rec["replayedRecords"], c.name, ": replayed records")
		eq[any](t, 0, rec["badCheckpointsSkipped"], c.name, ": bad checkpoints")
		eq[any](t, int64(0), rec["tornBytesDropped"], c.name, ": torn bytes")
		// The commit times of the versions that were replayed are those of the log.
		versions := db.Versions()
		eq[any](t, t0+3_609_000, versions[len(versions)-1]["committedAt"], c.name, ": committed at")
		// Under another layout and block size the content is the same.
		closeDB(t, db)
		other := javaConfig(dir, &now)
		other.BlockNodes = 2
		other.Policy = policies()[len(c.name)%len(policies())]
		db = open(t, other)
		eq(t, want, javaDump(db), c.name, " under another layout")
		// This version goes on from there: it writes a checkpoint and more records, and reads
		// them again.
		mustCheckpoint(t, db)
		again(t, db)
		after := javaDump(db)
		closeDB(t, db)
		db = open(t, javaConfig(dir, &now))
		eq(t, after, javaDump(db), c.name, " after this version wrote to it")
		eq[any](t, int64(1), recovery(t, db)["replayedRecords"], c.name, ": replayed records")
		verify(t, db)
		closeDB(t, db)
	}
}

// The same history run through this package gives what the Java engine gave, while it runs and
// after a restart from the log, from a checkpoint and the log, and from a checkpoint alone.
func TestTheSameHistoryGivesWhatTheJavaVersionGave(t *testing.T) {
	want := javaExpected(t)
	keep := os.Getenv("PLANTFLOW_KEEP_DIR")
	for checkpoints, name := range []string{"log", "ckpt", "ckptonly"} {
		dir := filepath.Join(t.TempDir(), name)
		if keep != "" {
			dir = filepath.Join(keep, name)
		}
		now := hourAfter
		db := open(t, javaConfig(dir, &now))
		javaHistory(t, db, &now, checkpoints)
		eq(t, want, javaDump(db), name, " before the restart")
		verify(t, db)
		closeDB(t, db)
		now = t0 + 9_999_999
		db = open(t, javaConfig(dir, &now))
		eq(t, want, javaDump(db), name, " after the restart")
		eq[any](t, checkpoints > 0, recovery(t, db)["checkpointLoaded"], name, ": checkpoint loaded")
		verify(t, db)
		if keep == "" {
			again(t, db)
		}
		closeDB(t, db)
	}
	// In memory, too.
	now := hourAfter
	db := open(t, javaConfig("", &now))
	javaHistory(t, db, &now, 0)
	eq(t, want, javaDump(db), "in memory")
}
