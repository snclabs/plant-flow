package engine_test

import (
	"errors"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/state"
)

// Helpers for the tests of the engine core. They stand in for the Java test helpers Check and
// Nets until the shared test kit is ported. The query side of the engine does not exist yet,
// so facts that the Java tests read through db.queries() are read from the snapshot here.

// t0 is the event time most tests start at (IngestTest.T0).
const t0 = int64(1_700_000_000_000)

// hourAfter is the fixed clock of most tests.
const hourAfter = t0 + 3600_000

// scale is how much larger the randomised tests run than by default (PLANTFLOW_SCALE).
func scale() int {
	n, err := strconv.Atoi(os.Getenv("PLANTFLOW_SCALE"))
	if err != nil || n < 1 {
		return 1
	}
	return n
}

// checkConfig is Check.config(): small blocks, no sync, every commit verified.
func checkConfig() *engine.Config {
	c := engine.NewConfig()
	c.BlockNodes = 8
	c.SyncWal = false
	c.VerifyEvery = 1
	return c
}

// fixedClock is checkConfig with the clock standing one hour after t0.
func fixedClock() *engine.Config {
	c := checkConfig()
	c.Clock = func() int64 { return hourAfter }
	return c
}

// open opens a database and closes it when the test ends, unless the test did so itself.
func open(t testing.TB, c *engine.Config) *engine.DB {
	t.Helper()
	db, err := engine.Open(c)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// closeDB closes a database in the middle of a test.
func closeDB(t testing.TB, db *engine.DB) {
	t.Helper()
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

// plantOps is the plant of IngestTest.plant: a supply S and the equipment X, Y, Z (zone_A) and
// P (zone_B), each linked to S.
func plantOps() []model.Op {
	return []model.Op{
		model.AddAsset("S", model.Supply, "", 400),
		model.AddAsset("X", model.Equipment, "zone_A", 0),
		model.AddAsset("Y", model.Equipment, "zone_A", 0),
		model.AddAsset("Z", model.Equipment, "zone_A", 0),
		model.AddAsset("P", model.Equipment, "zone_B", 0),
		model.AddLink("sx", "S", "X", false, true, 10),
		model.AddLink("sy", "S", "Y", false, true, 10),
		model.AddLink("sz", "S", "Z", false, true, 10),
		model.AddLink("sp", "S", "P", false, true, 10),
	}
}

// plant opens a database with the plant of plantOps.
func plant(t testing.TB, c *engine.Config) *engine.DB {
	t.Helper()
	db := open(t, c)
	apply(t, db, plantOps()...)
	return db
}

// apply commits topology operations, which must be accepted.
func apply(t testing.TB, db *engine.DB, ops ...model.Op) map[string]any {
	t.Helper()
	rep, err := db.ApplyTopology(ops)
	if err != nil {
		t.Fatalf("apply topology: %v", err)
	}
	return rep
}

// ingest commits a batch, which must not fail as a whole.
func ingest(t testing.TB, db *engine.DB, events ...engine.SensorEvent) *engine.IngestReport {
	t.Helper()
	rep, err := db.Ingest(events)
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}
	return rep
}

// d is a good demand reading in L/min.
func d(id, asset string, time int64, v float64) engine.SensorEvent {
	return engine.NewEvent(id, asset, "demand", time, v, "L/min")
}

// event is a reading with every part given; a NaN value stands for "no value" and an empty
// quality for "no quality given".
func event(id, asset, field string, time int64, value float64, unit, quality string) engine.SensorEvent {
	e := engine.SensorEvent{EventID: id, AssetID: asset, Field: field, EventTimeMillis: time, Unit: unit}
	if !math.IsNaN(value) {
		e.Value = &value
	}
	if quality != "" {
		e.Quality = &quality
	}
	return e
}

// code returns the code of a refusal of the engine; the error must be one.
func code(t testing.TB, err error) string {
	t.Helper()
	var e *engine.Error
	if !errors.As(err, &e) {
		t.Fatalf("want an engine.Error, got %v", err)
	}
	return e.Code
}

// eq fails the test when got is not want.
func eq[T comparable](t testing.TB, want, got T, what ...any) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %v, want %v", fmt.Sprint(what...), got, want)
	}
}

// outcomes fails the test when the outcomes of a batch are not the wanted ones.
func outcomes(t testing.TB, rep *engine.IngestReport, want ...string) {
	t.Helper()
	if !slices.Equal(rep.Outcomes, want) {
		t.Fatalf("outcomes: got %v, want %v", rep.Outcomes, want)
	}
}

// isTrue fails the test when cond does not hold.
func isTrue(t testing.TB, cond bool, what ...any) {
	t.Helper()
	if !cond {
		t.Fatal(fmt.Sprint(what...))
	}
}

// near fails the test when got is further from want than tolerance.
func near(t testing.TB, want, got, tolerance float64, what ...any) {
	t.Helper()
	if !(math.Abs(got-want) <= tolerance) {
		t.Fatalf("%s: got %v, want %v", fmt.Sprint(what...), got, want)
	}
}

// phys returns the physical index of an asset in a snapshot; the asset must exist.
func phys(t testing.TB, s *engine.Snapshot, asset string) int32 {
	t.Helper()
	slot := s.Topology.Slot(asset)
	if slot < 0 {
		t.Fatalf("no asset %q in %s", asset, s.Token.Topology())
	}
	return s.Layout.Phys[slot]
}

// zoneOf returns the demand sum of a zone as snapshot s holds it (what agg_zone answers with),
// after checking that it equals a scan of the members.
func zoneOf(t testing.TB, s *engine.Snapshot, zone string) kernel.SumAgg {
	t.Helper()
	z := s.Topology.Zone(zone)
	if z < 0 {
		t.Fatalf("no zone %q in %s", zone, s.Token.Topology())
	}
	agg := s.ZoneDemand[z]
	if scan := kernel.SumDemand(s.State, s.Layout.ZoneMembers[z]); scan != agg {
		t.Fatalf("zone %q of %v: kept %+v, a scan gives %+v", zone, s.Token, agg, scan)
	}
	return agg
}

// zone is zoneOf for the latest snapshot.
func zone(t testing.TB, db *engine.DB, name string) kernel.SumAgg {
	t.Helper()
	return zoneOf(t, db.Current(), name)
}

// liters is the value of a demand sum in L/min.
func liters(agg kernel.SumAgg) float64 {
	return state.FromFixed(agg.Sum)
}

// zoneFloat returns the aggregate of pressure or temperature over a zone of the latest snapshot.
func zoneFloat(t testing.TB, db *engine.DB, zone string, field state.Field) kernel.FloatAgg {
	t.Helper()
	s := db.Current()
	z := s.Topology.Zone(zone)
	if z < 0 {
		t.Fatalf("no zone %q", zone)
	}
	agg, err := kernel.AggFloat(s.State, s.Layout.ZoneMembers[z], field)
	if err != nil {
		t.Fatal(err)
	}
	return agg
}

// demand returns the stored demand of an asset in L/min (NaN when it is not usable).
func demand(t testing.TB, db *engine.DB, asset string) float64 {
	t.Helper()
	s := db.Current()
	return s.State.Value(phys(t, s, asset), state.Demand)
}

// reach returns the ids of the assets reached from one asset of snapshot s, sorted.
func reach(t testing.TB, s *engine.Snapshot, asset string, dir uint8) []string {
	t.Helper()
	visited := kernel.Reach(s.Layout, s.Open, []int32{phys(t, s, asset)}, dir)
	out := make([]string, 0, len(visited))
	for _, p := range visited {
		out = append(out, s.Topology.AssetIDs[s.Layout.Slot[p]])
	}
	sort.Strings(out)
	return out
}

// connected reports whether two assets of snapshot s are joined by open links, ignoring
// direction.
func connected(t testing.TB, s *engine.Snapshot, a, b string) bool {
	t.Helper()
	c := engine.Components(s)
	return c[phys(t, s, a)] == c[phys(t, s, b)]
}

// subtreeScan returns the demand sum of the subtree below an asset by a scan; the snapshot
// must have a verified tree.
func subtreeScan(t testing.TB, s *engine.Snapshot, asset string) kernel.SumAgg {
	t.Helper()
	tree := s.Layout.Tree
	if tree == nil {
		t.Fatalf("%s is not a verified tree: %s", s.Token.Topology(), s.Layout.TreeReason)
	}
	p := phys(t, s, asset)
	return kernel.SumDemandGather(s.State, tree.Pre, tree.Tin[p], tree.Tin[p]+tree.Size[p])
}

// epochState returns "state/pins" of a layout epoch such as "E7", or "" when it is not on
// record.
func epochState(db *engine.DB, epoch string) string {
	for _, e := range db.Epochs() {
		if e["epoch"] == epoch {
			return fmt.Sprintf("%v/%v", e["state"], e["pins"])
		}
	}
	return ""
}

// names lists the files of a directory, sorted.
func names(t testing.TB, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

// segments lists the log segments of a data directory, sorted.
func segments(t testing.TB, dir string) []string {
	t.Helper()
	var out []string
	for _, n := range names(t, dir) {
		if strings.HasPrefix(n, "wal-") {
			out = append(out, n)
		}
	}
	return out
}

func readFile(t testing.TB, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeFile(t testing.TB, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// copyDir copies the files of one directory into a new one.
func copyDir(t testing.TB, from, to string) {
	t.Helper()
	if err := os.MkdirAll(to, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range names(t, from) {
		writeFile(t, filepath.Join(to, n), readFile(t, filepath.Join(from, n)))
	}
}

// ---------------------------------------------------------------- data by id ---

// dump returns everything a snapshot holds, by stable ids only: the versions, the watermark,
// the assets with every field, the links, and the zone sums. Two snapshots hold the same
// topology and data exactly when their dumps are equal, whatever their layouts are.
func dump(t testing.TB, s *engine.Snapshot) string {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s watermark=%d\n", s.Token.Topology(), s.Token.Snapshot(), s.Watermark)
	topo := s.Topology
	lines := make([]string, 0, topo.AssetCount()+topo.LinkCount()+len(topo.Zones))
	for slot, id := range topo.AssetIDs {
		p := s.Layout.Phys[slot]
		zoneName, _ := topo.ZoneName(int32(slot))
		line := fmt.Sprintf("asset %q %s zone=%q head=%x", id, topo.Kinds[slot], zoneName, math.Float64bits(topo.Heads[slot]))
		for _, f := range state.Fields() {
			q := s.State.Quality(p, f)
			line += fmt.Sprintf(" %s=%s", f.Label(), state.Label(q))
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
		lines = append(lines, fmt.Sprintf("link %q %q->%q directed=%v open=%v g=%x", id, topo.AssetIDs[topo.LinkFrom[k]], topo.AssetIDs[topo.LinkTo[k]], topo.LinkDirected[k], topo.LinkOpen[k], math.Float64bits(topo.LinkG[k])))
	}
	for z, name := range topo.Zones {
		lines = append(lines, fmt.Sprintf("zone %q %+v", name, s.ZoneDemand[z]))
	}
	sort.Strings(lines)
	b.WriteString(strings.Join(lines, "\n"))
	return b.String()
}

// consistent checks what must hold for every snapshot by itself: the layout is valid for the
// topology, the state and the open mask have its size, and every zone sum equals a scan.
func consistent(s *engine.Snapshot) error {
	if problem := s.Layout.Validate(s.Topology); problem != "" {
		return fmt.Errorf("%v: invalid layout: %s", s.Token, problem)
	}
	if s.State.N != s.Layout.N || len(s.Open) != len(s.Layout.Neighbor) {
		return fmt.Errorf("%v: state or open mask do not fit the layout", s.Token)
	}
	if len(s.ZoneDemand) != len(s.Layout.ZoneMembers) {
		return fmt.Errorf("%v: %d zone sums for %d zones", s.Token, len(s.ZoneDemand), len(s.Layout.ZoneMembers))
	}
	for z := range s.ZoneDemand {
		if scan := kernel.SumDemand(s.State, s.Layout.ZoneMembers[z]); scan != s.ZoneDemand[z] {
			return fmt.Errorf("zone sum of %v differs from its own data", s.Token)
		}
	}
	return nil
}

// verify checks the latest snapshot of a database: it is consistent, and the subtree index
// answers for it exactly when its graph is a verified tree, with the sums a scan gives.
func verify(t testing.TB, db *engine.DB) {
	t.Helper()
	s := db.Current()
	if err := consistent(s); err != nil {
		t.Fatal(err)
	}
	tree := s.Layout.Tree
	for p := int32(0); int(p) < s.Layout.N; p++ {
		agg, ok := engine.SubtreeFromIndex(db, s, p)
		if ok != (tree != nil) {
			t.Fatalf("%v: the subtree index answers %v, verified tree %v", s.Token, ok, tree != nil)
		}
		if !ok {
			break
		}
		if scan := kernel.SumDemandGather(s.State, tree.Pre, tree.Tin[p], tree.Tin[p]+tree.Size[p]); scan != agg {
			t.Fatalf("%v: subtree of %q: index %+v, scan %+v", s.Token, s.Topology.AssetIDs[s.Layout.Slot[p]], agg, scan)
		}
	}
	eq(t, int64(0), db.Stats().IncrementalMismatch.Load(), "incremental mismatches")
}

// sameData fails the test when two databases do not hold the same topology and data.
func sameData(t testing.TB, want, got *engine.DB, what ...any) {
	t.Helper()
	if a, b := dump(t, want.Current()), dump(t, got.Current()); a != b {
		t.Fatalf("%s: the data differs\n--- want\n%s\n--- got\n%s", fmt.Sprint(what...), a, b)
	}
}

// ------------------------------------------------------------ random input ---

// randomNet returns a random network of n assets (Nets.random). With forest it has no loops
// and at most one supply per component; otherwise it has loops, parallel links, several
// supplies, directed and closed links.
func randomNet(r *rand.Rand, n, zones int, forest bool) []model.Op {
	var ops []model.Op
	comp := make([]int, n)
	compHasSupply := make([]bool, n)
	name := func(prefix string, i int) string { return prefix + strconv.Itoa(i) }
	for i := 0; i < n; i++ {
		newComponent := i == 0 || r.Intn(12) == 0
		parent := -1
		comp[i] = i
		if !newComponent {
			parent = r.Intn(i)
			comp[i] = comp[parent]
		}
		var kind model.AssetKind
		if r.Intn(8) == 0 && (!forest || !compHasSupply[comp[i]]) {
			kind = model.Supply
			compHasSupply[comp[i]] = true
		} else if r.Intn(3) == 0 {
			kind = model.Junction
		} else {
			kind = model.Equipment
		}
		zone := ""
		if zones > 0 && r.Intn(5) != 0 {
			zone = name("z", r.Intn(zones))
		}
		head := 0.0
		if kind == model.Supply {
			head = float64(300 + r.Intn(200))
		}
		ops = append(ops, model.AddAsset(name("a", i), kind, zone, head))
		if parent >= 0 {
			from, to := parent, i
			if r.Intn(2) == 0 {
				from, to = i, parent
			}
			ops = append(ops, model.AddLink(name("t", i), name("a", from), name("a", to), !forest && r.Intn(5) == 0, forest || r.Intn(10) != 0, float64(1+r.Intn(50))))
		}
	}
	if !forest {
		for k := 0; k < n/3; k++ {
			a := r.Intn(n)
			b := r.Intn(n)
			if a != b {
				ops = append(ops, model.AddLink(name("x", k), name("a", a), name("a", b), r.Intn(5) == 0, r.Intn(10) != 0, float64(1+r.Intn(50))))
			}
		}
	}
	return ops
}

// randomEvents returns count readings of demand and pressure for random assets of the latest
// topology of db, some of them without a value (LayoutSwitchTest.events).
func randomEvents(r *rand.Rand, db *engine.DB, prefix string, time int64, count int) []engine.SensorEvent {
	ids := db.Current().Topology.AssetIDs
	out := make([]engine.SensorEvent, 0, count)
	for k := 0; k < count; k++ {
		field, unit := "demand", "L/min"
		if r.Intn(4) == 0 {
			field, unit = "pressure", "kPa"
		}
		asset := ids[r.Intn(len(ids))]
		id := prefix + strconv.Itoa(k)
		if r.Intn(12) == 0 {
			out = append(out, engine.MissingEvent(id, asset, field, time+int64(k)))
		} else {
			out = append(out, engine.NewEvent(id, asset, field, time+int64(k), float64(r.Intn(50_000))/100.0, unit))
		}
	}
	return out
}

// randomStep commits one random step to every database given: readings, or a change of
// connections (RecoveryTest.step). The databases must hold the same topology.
func randomStep(t testing.TB, r *rand.Rand, i int, dbs ...*engine.DB) {
	t.Helper()
	topo := dbs[0].Current().Topology
	ids := topo.AssetIDs
	kind := r.Intn(10)
	if kind < 6 || len(ids) < 3 {
		events := randomEvents(r, dbs[0], "s"+strconv.Itoa(i)+"_", t0+int64(i)*500, 1+r.Intn(15))
		if r.Intn(4) == 0 && i > 0 {
			// An id that was used one step earlier.
			events = append(events, engine.NewEvent("s"+strconv.Itoa(i-1)+"_0", ids[0], "demand", t0+int64(i)*500, 1, "L/min"))
		}
		for _, db := range dbs {
			ingest(t, db, events...)
		}
		return
	}
	var ops []model.Op
	switch kind {
	case 6:
		if n := topo.LinkCount(); n > 0 {
			k := r.Intn(n)
			ops = append(ops, model.SetLinkOpen(topo.LinkIDs[k], !topo.LinkOpen[k]))
		}
	case 7:
		id := "n" + strconv.Itoa(i)
		zone := ""
		if r.Intn(2) == 0 {
			zone = "z" + strconv.Itoa(r.Intn(4))
		}
		ops = append(ops, model.AddAsset(id, model.Equipment, zone, 0))
		ops = append(ops, model.AddLink("nl"+strconv.Itoa(i), ids[r.Intn(len(ids))], id, r.Intn(4) == 0, true, float64(1+r.Intn(9))))
	case 8:
		// Remove an asset together with its links.
		victim := int32(r.Intn(len(ids)))
		for k := range topo.LinkIDs {
			if topo.LinkFrom[k] == victim || topo.LinkTo[k] == victim {
				ops = append(ops, model.RemoveLink(topo.LinkIDs[k]))
			}
		}
		ops = append(ops, model.RemoveAsset(ids[victim]))
	default:
		zone := ""
		if r.Intn(3) != 0 {
			zone = "z" + strconv.Itoa(r.Intn(5))
		}
		ops = append(ops, model.SetAssetZone(ids[r.Intn(len(ids))], zone))
	}
	if len(ops) > 0 {
		for _, db := range dbs {
			apply(t, db, ops...)
		}
	}
}

// chain returns the chain S - a0 - a1 - ... of n equipment assets in one zone "z".
func chain(n int) []model.Op {
	ops := make([]model.Op, 0, 2*n+1)
	ops = append(ops, model.AddAsset("S", model.Supply, "", 400))
	for i := 0; i < n; i++ {
		from := "S"
		if i > 0 {
			from = "a" + strconv.Itoa(i-1)
		}
		ops = append(ops, model.AddAsset("a"+strconv.Itoa(i), model.Equipment, "z", 0))
		ops = append(ops, model.AddLink("l"+strconv.Itoa(i), from, "a"+strconv.Itoa(i), false, true, 10))
	}
	return ops
}

// policies is every layout policy.
func policies() []layout.Policy {
	return layout.Policies()
}
