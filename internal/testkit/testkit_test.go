package testkit_test

import (
	"go/parser"
	"go/token"
	"math/rand"
	"slices"
	"strconv"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/testkit"
)

const t0 = int64(1_700_000_000_000)

// The oracle is a second implementation: it may know the two value types it is fed with and
// nothing else of the database.
func TestTheOracleSharesNoCodeWithTheDatabase(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "oracle.go", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	allowed := []string{
		"math", "slices", "strconv", "strings",
		"github.com/snclabs/plant-flow/internal/engine",
		"github.com/snclabs/plant-flow/internal/model",
	}
	for _, imp := range file.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		if !slices.Contains(allowed, path) {
			t.Errorf("oracle.go imports %s", path)
		}
	}
}

func plant() *testkit.Oracle {
	o := testkit.NewOracle()
	o.Apply([]model.Op{
		model.AddAsset("S", model.Supply, "", 400),
		model.AddAsset("X", model.Equipment, "zone_A", 0),
		model.AddAsset("Y", model.Equipment, "zone_A", 0),
		model.AddAsset("P", model.Equipment, "zone_B", 0),
		model.AddLink("sx", "S", "X", true, true, 10),
		model.AddLink("xy", "X", "Y", false, true, 10),
		model.AddLink("sp", "S", "P", false, false, 10),
	})
	return o
}

func TestTheOracleCountsAVersionOnlyForAChange(t *testing.T) {
	o := plant()
	if o.TopologyVersion != 1 {
		t.Fatalf("topology version %d", o.TopologyVersion)
	}
	if o.Apply([]model.Op{model.SetLinkOpen("sx", true)}) || o.TopologyVersion != 1 {
		t.Fatal("opening an open link counted as a change")
	}
	if !o.Apply([]model.Op{model.SetLinkOpen("sx", false)}) || o.TopologyVersion != 2 {
		t.Fatal("closing a link did not count as a change")
	}
	// An asset that is removed and added again goes to the end and has no readings.
	o.Ingest([]engine.SensorEvent{engine.NewEvent("e", "P", "demand", t0, 5, "L/min")}, t0)
	o.Apply([]model.Op{model.RemoveLink("sp"), model.RemoveAsset("P"), model.AddAsset("P", model.Equipment, "zone_B", 0)})
	if got := o.Assets.IDs(); !slices.Equal(got, []string{"S", "X", "Y", "P"}) || len(o.Assets.Get("P").Vals) != 0 {
		t.Fatalf("assets %v, readings of P %v", got, o.Assets.Get("P").Vals)
	}
}

func TestTheOracleFollowsTheIngestContract(t *testing.T) {
	o := plant()
	o.Lateness = 60_000
	o.Horizon = 600_000
	o.MaxFuture = 1000
	missing := "missing"
	got := o.Ingest([]engine.SensorEvent{
		engine.NewEvent("a", "X", "demand", t0, 1.2345, "L/min"),
		engine.NewEvent("a", "Y", "demand", t0, 2, "L/min"),
		engine.NewEvent("b", "Y", "demand", t0, 6, "m3/h"),
		engine.NewEvent("c", "ghost", "demand", t0, 1, "L/min"),
		engine.NewEvent("d", "X", "demand", t0+1001, 1, "L/min"),
		engine.NewEvent("ahead", "P", "demand", t0+1000, 3, "L/min"),
		{EventID: "f", AssetID: "X", Field: "demand", EventTimeMillis: t0, Quality: &missing},
		engine.NewEvent("g", "X", "demand", t0, 1, "furlongs"),
		{EventID: "h", AssetID: "X", Field: "demand", EventTimeMillis: t0, Value: new(float64)},
	}, t0)
	want := []string{"applied", "duplicate", "applied", "rejected:unknown_asset", "rejected:event_time_in_future", "applied", "superseded", "rejected:unknown_unit", "rejected:missing_unit"}
	if !slices.Equal(got, want) {
		t.Fatalf("outcomes %v, want %v", got, want)
	}
	// The newest event time is clamped to the arrival time.
	if o.MaxT != t0 || o.DataVersion != 1 {
		t.Fatalf("newest event time %d, data version %d", o.MaxT, o.DataVersion)
	}
	// 1.2345 rounds half up to 1235 thousandths; 6 m3/h are 100 L/min.
	if agg := o.ZoneDemand("zone_A", nil); agg != (testkit.Agg{Sum: 101_235, Usable: 2, Unclean: 0, Members: 2}) {
		t.Fatalf("zone_A %+v", agg)
	}
	if agg := o.ZoneDemand("zone_A", map[string]float64{"X": 10}); agg.Sum != 110_000 {
		t.Fatalf("zone_A with a patch %+v", agg)
	}
	// Eleven minutes later: a reading from before the watermark is a correction, and an id whose
	// whole minute is past the horizon is forgotten.
	got = o.Ingest([]engine.SensorEvent{
		engine.NewEvent("n", "X", "demand", t0+660_000, 1, "L/min"),
		engine.NewEvent("late", "Y", "demand", t0+120_000, 7, "L/min"),
		engine.NewEvent("early", "Y", "demand", t0+1, 7, "L/min"),
	}, t0+700_000)
	if !slices.Equal(got, []string{"applied", "correction", "superseded"}) {
		t.Fatalf("outcomes %v", got)
	}
	// The horizon is measured from the newest event time before the batch.
	got = o.Ingest([]engine.SensorEvent{engine.NewEvent("old", "P", "demand", t0+59_999, 7, "L/min")}, t0+700_000)
	if !slices.Equal(got, []string{"rejected:too_old"}) {
		t.Fatalf("outcomes %v", got)
	}
	if agg := o.ZoneDemand("zone_A", nil); agg.Unclean != 1 {
		t.Fatalf("zone_A after a late reading %+v", agg)
	}
	if _, kept := o.Seen["a"]; kept {
		t.Fatal("an id older than the horizon is still remembered")
	}
	if _, kept := o.Seen["late"]; !kept {
		t.Fatal("an id inside the horizon was forgotten")
	}
}

func TestTheOracleFollowsDirectionAndOpenState(t *testing.T) {
	o := plant()
	reach := func(start, dir string, override map[string]bool) string {
		return strconv.Quote(slicesJoin(o.Reach([]string{start}, dir, override)))
	}
	for _, c := range []struct{ start, dir, want string }{
		{"S", "any", "S X Y"}, {"S", "downstream", "S X Y"}, {"S", "upstream", "S"},
		{"Y", "upstream", "S X Y"}, {"Y", "downstream", "X Y"}, {"P", "any", "P"},
	} {
		if got := reach(c.start, c.dir, nil); got != strconv.Quote(c.want) {
			t.Errorf("reach %s %s: %s, want %q", c.start, c.dir, got, c.want)
		}
	}
	if got := reach("S", "any", map[string]bool{"sp": true, "xy": false}); got != `"P S X"` {
		t.Errorf("reach with virtual states: %s", got)
	}
	// The structural graph S-X-Y, S-P is a tree with one supply.
	if !o.IsVerifiedTree() {
		t.Fatal("a tree is not seen as one")
	}
	o.Ingest([]engine.SensorEvent{
		engine.NewEvent("1", "X", "demand", t0, 1, "L/min"),
		engine.NewEvent("2", "Y", "demand", t0, 2, "L/min"),
		engine.NewEvent("3", "P", "demand", t0, 4, "L/min"),
	}, t0)
	for asset, want := range map[string]testkit.Agg{
		"S": {Sum: 7000, Usable: 3, Members: 4},
		"X": {Sum: 3000, Usable: 2, Members: 2},
		"Y": {Sum: 2000, Usable: 1, Members: 1},
	} {
		if got := o.Subtree(asset); got != want {
			t.Errorf("subtree %s: %+v, want %+v", asset, got, want)
		}
	}
	o.Apply([]model.Op{model.AddLink("loop", "Y", "S", false, true, 1)})
	if o.IsVerifiedTree() {
		t.Fatal("a loop is seen as a tree")
	}
	c := o.Copy()
	c.Links.Get("loop").Open = false
	c.Assets.Get("X").Vals["demand"].Fixed = 0
	if !o.Links.Get("loop").Open || o.Assets.Get("X").Vals["demand"].Fixed != 1000 {
		t.Fatal("a copy shares state with its original")
	}
}

func slicesJoin(ids []string) string {
	out := ""
	for i, id := range ids {
		if i > 0 {
			out += " "
		}
		out += id
	}
	return out
}

func TestRandomNetworksAreWhatTheyAreAskedToBe(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	for round := 0; round < 40; round++ {
		forest := round%2 == 0
		ops := testkit.Random(r, 20+r.Intn(80), 4, forest)
		topo := testkit.Topology(t, ops)
		o := testkit.NewOracle()
		o.Apply(ops)
		if topo.AssetCount() != o.Assets.Len() || topo.LinkCount() != o.Links.Len() {
			t.Fatalf("round %d: %d assets and %d links, the oracle has %d and %d", round, topo.AssetCount(), topo.LinkCount(), o.Assets.Len(), o.Links.Len())
		}
		if forest && !o.IsVerifiedTree() {
			t.Fatalf("round %d: a forest is not a verified tree", round)
		}
	}
}

// A database and the oracle that were given the same operations agree; a failure names its
// context.
func TestVerifyComparesADatabaseWithTheOracle(t *testing.T) {
	r := rand.New(rand.NewSource(8))
	for _, forest := range []bool{true, false} {
		db := testkit.Open(t, testkit.Config())
		o := testkit.NewOracle()
		ops := testkit.Random(r, 60, 3, forest)
		if _, err := db.ApplyTopology(ops); err != nil {
			t.Fatal(err)
		}
		o.Apply(ops)
		var events []engine.SensorEvent
		for i, id := range o.Assets.IDs() {
			events = append(events, engine.NewEvent("e"+strconv.Itoa(i), id, "demand", t0+int64(i), float64(i)+0.5, "L/min"))
		}
		rep, err := db.Ingest(events)
		if err != nil {
			t.Fatal(err)
		}
		if got := o.Ingest(events, t0+int64(len(events))); !slices.Equal(got, rep.Outcomes) {
			t.Fatalf("outcomes %v, the oracle says %v", rep.Outcomes, got)
		}
		testkit.Verify(testkit.Context(t, "forest %v", forest), db, o, r, 10)
		_, err = db.Queries().AggZone("nowhere", "demand", nil)
		if code := testkit.Code(t, err); code != "UNKNOWN_ZONE" {
			t.Fatalf("code %s", code)
		}
	}
	if testkit.Scale() < 1 {
		t.Fatal("the scale must be at least 1")
	}
}
