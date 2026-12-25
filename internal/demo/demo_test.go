package demo_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/snclabs/plant-flow/internal/demo"
	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/state"
)

// t0 is the event time the Java tests load the demo with (IngestTest.T0).
const t0 = int64(1_700_000_000_000)

// loaded returns an in-memory database with the demo model, with the settings of the Java
// tests: small blocks, every commit verified, the clock standing one hour after t0.
func loaded(t *testing.T) *engine.DB {
	t.Helper()
	c := engine.NewConfig()
	c.BlockNodes = 8
	c.SyncWal = false
	c.VerifyEvery = 1
	c.Clock = func() int64 { return t0 + 3600_000 }
	db, err := engine.Open(c)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := demo.Load(db, t0); err != nil {
		t.Fatalf("load: %v", err)
	}
	return db
}

func TestTheDemoLoadsAsOneTopologyVersionAndOneDataVersion(t *testing.T) {
	db := loaded(t)
	s := db.Current()
	if s.Token.Topology() != "T1" || s.Token.Snapshot() != "V1" {
		t.Errorf("versions %s, %s; want T1, V1", s.Token.Topology(), s.Token.Snapshot())
	}
	top := s.Topology
	if top.AssetCount() != 8 || top.LinkCount() != 8 {
		t.Errorf("%d assets and %d links, want 8 and 8", top.AssetCount(), top.LinkCount())
	}
	// The watermark trails the newest event time by the allowed lateness, five minutes.
	if want := t0 - 5*60_000; s.Watermark != want {
		t.Errorf("watermark %d, want %d", s.Watermark, want)
	}

	// Zone sums: zone_A holds 100 + 50 + 40 L/min, zone_B 70 + 30 L/min; every member has a
	// good value.
	zones := map[string]kernel.SumAgg{
		"zone_A": {Sum: state.ToFixed(190), Usable: 3, Members: 3},
		"zone_B": {Sum: state.ToFixed(100), Usable: 2, Members: 2},
	}
	if len(top.Zones) != len(zones) {
		t.Errorf("zones %v", top.Zones)
	}
	for name, want := range zones {
		z := top.Zone(name)
		if z < 0 {
			t.Errorf("no zone %s", name)
			continue
		}
		got := s.ZoneDemand[z]
		if got != want {
			t.Errorf("%s: demand %+v, want %+v", name, got, want)
		}
		if state.FromFixed(got.Sum) != map[string]float64{"zone_A": 190, "zone_B": 100}[name] {
			t.Errorf("%s: %v L/min", name, state.FromFixed(got.Sum))
		}
		// The carried sum is the one a scan of the members finds.
		if scan := kernel.SumDemand(s.State, s.Layout.ZoneMembers[z]); scan != got {
			t.Errorf("%s: carried %+v, scanned %+v", name, got, scan)
		}
	}
}

func TestTheDemoModelIsTheOneOfTheJavaVersion(t *testing.T) {
	db := loaded(t)
	s := db.Current()
	top := s.Topology

	type asset struct {
		kind model.AssetKind
		zone string
		head float64
	}
	assets := map[string]asset{
		"PCW-SUPPLY": {model.Supply, "", 400},
		"BRANCH-A":   {model.Junction, "", 0},
		"BRANCH-B":   {model.Junction, "", 0},
		"EQ-X":       {model.Equipment, "zone_A", 0},
		"EQ-Y":       {model.Equipment, "zone_A", 0},
		"EQ-Z":       {model.Equipment, "zone_A", 0},
		"EQ-P":       {model.Equipment, "zone_B", 0},
		"EQ-Q":       {model.Equipment, "zone_B", 0},
	}
	for id, want := range assets {
		slot := top.Slot(id)
		if slot < 0 {
			t.Errorf("no asset %s", id)
			continue
		}
		zone, _ := top.ZoneName(slot)
		if got := (asset{top.Kinds[slot], zone, top.Heads[slot]}); got != want {
			t.Errorf("%s: %+v, want %+v", id, got, want)
		}
	}

	type link struct {
		from, to string
		directed bool
		open     bool
		g        float64
	}
	links := map[string]link{
		"MAIN-A":  {"PCW-SUPPLY", "BRANCH-A", false, true, 40},
		"MAIN-B":  {"PCW-SUPPLY", "BRANCH-B", false, true, 40},
		"LOOP-AB": {"BRANCH-A", "BRANCH-B", false, true, 15},
		"A-X":     {"BRANCH-A", "EQ-X", true, true, 10},
		"A-Y":     {"BRANCH-A", "EQ-Y", true, true, 10},
		"A-Z":     {"BRANCH-A", "EQ-Z", true, true, 10},
		"B-P":     {"BRANCH-B", "EQ-P", true, true, 10},
		"B-Q":     {"BRANCH-B", "EQ-Q", true, true, 10},
	}
	for id, want := range links {
		k := top.Link(id)
		if k < 0 {
			t.Errorf("no link %s", id)
			continue
		}
		got := link{top.AssetIDs[top.LinkFrom[k]], top.AssetIDs[top.LinkTo[k]], top.LinkDirected[k], top.LinkOpen[k], top.LinkG[k]}
		if got != want {
			t.Errorf("%s: %+v, want %+v", id, got, want)
		}
	}

	// The readings: demand of all five pieces of equipment, temperature of the three of zone_A.
	type reading struct {
		id    string
		field state.Field
		value float64
	}
	for _, want := range []reading{
		{"EQ-X", state.Demand, 100}, {"EQ-Y", state.Demand, 50}, {"EQ-Z", state.Demand, 40},
		{"EQ-P", state.Demand, 70}, {"EQ-Q", state.Demand, 30},
		{"EQ-X", state.Temperature, 21.5}, {"EQ-Y", state.Temperature, 22.0}, {"EQ-Z", state.Temperature, 23.5},
	} {
		p := s.Layout.Phys[top.Slot(want.id)]
		if q := s.State.Quality(p, want.field); q != state.Good {
			t.Errorf("%s %s: quality %d, want good", want.id, want.field.Label(), q)
		}
		if got := s.State.Value(p, want.field); got != want.value {
			t.Errorf("%s %s: %v, want %v", want.id, want.field.Label(), got, want.value)
		}
	}
	for _, id := range []string{"EQ-P", "EQ-Q", "BRANCH-A", "PCW-SUPPLY"} {
		p := s.Layout.Phys[top.Slot(id)]
		if q := s.State.Quality(p, state.Temperature); state.Usable(q) {
			t.Errorf("%s has a temperature (quality %d); the demo gives none", id, q)
		}
	}
}

// Load hands on the error of the database: a second load is refused by the topology, which has
// the assets already, and nothing is committed.
func TestLoadReturnsTheErrorOfTheDatabase(t *testing.T) {
	db := loaded(t)
	before := db.Current().Token
	err := demo.Load(db, t0)
	var refused *model.Error
	if !errors.As(err, &refused) || refused.Code != "DUPLICATE_ASSET" {
		t.Fatalf("the second load: %v, want the code DUPLICATE_ASSET", err)
	}
	if after := db.Current().Token; after != before {
		t.Errorf("token %v after the refused load, was %v", after, before)
	}
}

// PqlTest asserts that the script parses into eight statements; the parser is another package,
// so here the text itself is checked, statement by statement, against the design document.
func TestTheScriptHoldsTheEightStatementsOfTheDesignDocument(t *testing.T) {
	want := []string{
		"TRACE CONNECTIONS FROM 'zone_A' AS OF VERSION 1",
		"SELECT AGG_ZONE('zone_A', 'cooling_demand') AT VERSION 1",
		"FORK SCENARIO 'plan_A' FROM VERSION 1",
		"PATCH SCENARIO 'plan_A' SET virtual_demand = :approved_input",
		"SOLVE SCENARIO 'plan_A' USING validated_model",
		"SELECT AGG_ZONE('zone_A', 'cooling_demand') IN SCENARIO 'plan_A'",
		"COMPARE SCENARIO 'plan_A' WITH BASE",
		"EXPLAIN LOCALITY AGG_ZONE('zone_A', 'cooling_demand')",
	}
	if !strings.HasSuffix(demo.Script, ";\n") {
		t.Fatalf("the script does not end with a statement: %q", demo.Script)
	}
	got := strings.Split(strings.TrimSuffix(demo.Script, ";\n"), ";\n")
	if len(got) != 8 {
		t.Fatalf("%d statements, want 8", len(got))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("statement %d: %q, want %q", i+1, got[i], want[i])
		}
	}
	if demo.Script != strings.Join(want, ";\n")+";\n" {
		t.Error("the script is not its statements, each ended by a semicolon and a line break")
	}
}
