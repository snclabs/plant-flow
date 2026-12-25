package model_test

import (
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/snclabs/plant-flow/internal/model"
)

// sum3 is 0.1 + 0.2 as floating point adds them, which is not the constant 0.3.
var sum3 = func(a, b float64) float64 { return a + b }(0.1, 0.2)

// apply applies ops and fails the test if they are refused.
func apply(t *testing.T, top *model.Topology, ops ...model.Op) model.Applied {
	t.Helper()
	a, err := top.Apply(ops)
	if err != nil {
		t.Fatalf("apply %v: %v", ops, err)
	}
	return a
}

// codeOf returns the code of a model error, and fails the test if err is anything else.
func codeOf(t *testing.T, err error) string {
	t.Helper()
	var me *model.Error
	if !errors.As(err, &me) {
		t.Fatalf("want a *model.Error, got %T: %v", err, err)
	}
	return me.Code
}

// code applies ops, which must be refused, and returns the code of the refusal.
func code(t *testing.T, top *model.Topology, ops ...model.Op) string {
	t.Helper()
	a, err := top.Apply(ops)
	if err == nil {
		t.Fatalf("apply %v: want a refusal", ops)
	}
	if a.Topology != nil || !a.Noop() {
		t.Fatalf("apply %v: a refusal must not carry a result", ops)
	}
	return codeOf(t, err)
}

// sameArray reports whether two slices share their memory.
func sameArray[T any](a, b []T) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

func eq[T comparable](t *testing.T, want, got T) {
	t.Helper()
	if want != got {
		t.Fatalf("want %v, got %v", want, got)
	}
}

func eqSlice[T comparable](t *testing.T, want, got []T) {
	t.Helper()
	if !slices.Equal(want, got) {
		t.Fatalf("want %v, got %v", want, got)
	}
}

func isTrue(t *testing.T, b bool) {
	t.Helper()
	if !b {
		t.Fatal("want true")
	}
}

func isFalse(t *testing.T, b bool) {
	t.Helper()
	if b {
		t.Fatal("want false")
	}
}

func small(t *testing.T) *model.Topology {
	t.Helper()
	return apply(t, model.EmptyTopology(),
		model.AddAsset("S", model.Supply, "", 400),
		model.AddAsset("J", model.Junction, "", 0),
		model.AddAsset("A", model.Equipment, "z1", 0),
		model.AddAsset("B", model.Equipment, "z2", 0),
		model.AddLink("L1", "S", "J", false, true, 10),
		model.AddLink("L2", "J", "A", true, true, 5),
		model.AddLink("L3", "J", "B", true, false, 5)).Topology
}

func TestBuildsAndIndexes(t *testing.T) {
	top := small(t)
	eq(t, 1, top.Version)
	eq(t, 4, top.AssetCount())
	eq(t, 3, top.LinkCount())
	eq(t, 0, top.Slot("S"))
	eq(t, -1, top.Slot("nope"))
	eq(t, 1, top.Link("L2"))
	eq(t, -1, top.Link("nope"))
	eqSlice(t, []string{"z1", "z2"}, top.Zones)
	eq(t, 1, top.Zone("z2"))
	eq(t, -1, top.Zone("nope"))
	name, ok := top.ZoneName(top.Slot("A"))
	isTrue(t, ok)
	eq(t, "z1", name)
	_, ok = top.ZoneName(top.Slot("S"))
	isFalse(t, ok)
	eq(t, 400, top.Heads[0])
	isFalse(t, top.LinkOpen[top.Link("L3")])
	isTrue(t, top.LinkDirected[top.Link("L2")])
	adj := top.Adjacency()
	eq(t, 6, len(adj.Neighbor))
	// J has S, A and B as neighbours, in ascending slot order.
	j := top.Slot("J")
	eqSlice(t, []int32{0, 2, 3}, adj.Neighbor[adj.Offset[j]:adj.Offset[j+1]])
	eqSlice(t, []int32{0, 1, 2}, adj.Link[adj.Offset[j]:adj.Offset[j+1]])
	isTrue(t, adj == top.Adjacency())
}

func TestVersionsAreImmutable(t *testing.T) {
	t1 := small(t)
	adjacency := t1.Adjacency()
	a := apply(t, t1, model.SetLinkOpen("L3", true))
	eq(t, 2, a.Topology.Version)
	isTrue(t, a.OpenChanged)
	isFalse(t, a.Structural())
	isFalse(t, t1.LinkOpen[t1.Link("L3")])
	isTrue(t, a.Topology.LinkOpen[2])
	// Arrays that did not change are shared, not copied.
	isTrue(t, sameArray(t1.AssetIDs, a.Topology.AssetIDs))
	isTrue(t, sameArray(t1.LinkFrom, a.Topology.LinkFrom))
	isFalse(t, sameArray(t1.LinkOpen, a.Topology.LinkOpen))
	isTrue(t, adjacency == a.Topology.Adjacency())
}

func TestReportsWhatChanged(t *testing.T) {
	top := small(t)
	isTrue(t, apply(t, top, model.SetLinkOpen("L1", true)).Noop())
	isTrue(t, apply(t, top, model.SetSupplyHead("S", 400)).Noop())
	isTrue(t, apply(t, top, model.SetAssetZone("A", "z1")).Noop())
	isTrue(t, apply(t, top, model.SetSupplyHead("S", 410)).AttrsChanged)
	isTrue(t, apply(t, top, model.SetLinkConductance("L1", 11)).AttrsChanged)
	z := apply(t, top, model.SetAssetZone("A", "z2"))
	isTrue(t, z.ZonesChanged)
	eqSlice(t, []string{"z2"}, z.Topology.Zones)
	isTrue(t, apply(t, top, model.SetAssetZone("J", "z9")).ZonesChanged)
	isTrue(t, apply(t, top, model.AddAsset("C", model.Junction, "", 0)).AssetsChanged)
	isTrue(t, apply(t, top, model.RemoveLink("L3")).LinksChanged)
}

func TestRemovalCompactsSlotsAndKeepsIds(t *testing.T) {
	top := apply(t, small(t), model.RemoveLink("L2"), model.RemoveAsset("A")).Topology
	eq(t, 3, top.AssetCount())
	eq(t, -1, top.Slot("A"))
	eq(t, 2, top.Slot("B"))
	eq(t, 2, top.LinkCount())
	eq(t, top.Slot("B"), top.LinkTo[top.Link("L3")])
	eqSlice(t, []string{"z2"}, top.Zones)
	// An id may be used again once it is gone.
	again := apply(t, top, model.AddAsset("A", model.Junction, "", 0)).Topology
	eq(t, model.Junction, again.Kinds[again.Slot("A")])
}

func TestRefusesInvalidOperationsAndAppliesNothing(t *testing.T) {
	top := small(t)
	eq(t, "BAD_OP", code(t, top))
	eq(t, "BAD_OP", code(t, top, model.Op{Op: "explode", ID: "x"}))
	eq(t, "BAD_OP", code(t, top, model.Op{ID: "x"}))
	eq(t, "DUPLICATE_ASSET", code(t, top, model.AddAsset("S", model.Junction, "", 0)))
	eq(t, "BAD_ID", code(t, top, model.AddAsset("", model.Junction, "", 0)))
	eq(t, "BAD_ID", code(t, top, model.AddAsset("a\u0001", model.Junction, "", 0)))
	eq(t, "BAD_ID", code(t, top, model.AddAsset("a\u007f", model.Junction, "", 0)))
	eq(t, "BAD_ID", code(t, top, model.AddAsset(strings.Repeat("x", 129), model.Junction, "", 0)))
	eq(t, "BAD_KIND", code(t, top, model.Op{Op: "add_asset", ID: "x", Kind: "pump"}))
	eq(t, "BAD_KIND", code(t, top, model.Op{Op: "add_asset", ID: "x"}))
	eq(t, "BAD_HEAD", code(t, top, model.AddAsset("x", model.Supply, "", math.NaN())))
	eq(t, "BAD_HEAD", code(t, top, model.AddAsset("x", model.Junction, "", math.Inf(-1))))
	eq(t, "UNKNOWN_ASSET", code(t, top, model.RemoveAsset("x")))
	eq(t, "ASSET_IN_USE", code(t, top, model.RemoveAsset("J")))
	eq(t, "DUPLICATE_LINK", code(t, top, model.AddLink("L1", "S", "A", false, true, 1)))
	eq(t, "UNKNOWN_ASSET", code(t, top, model.AddLink("L9", "S", "x", false, true, 1)))
	eq(t, "UNKNOWN_ASSET", code(t, top, model.Op{Op: "add_link", ID: "L9", From: "S"}))
	eq(t, "SELF_LOOP", code(t, top, model.AddLink("L9", "S", "S", false, true, 1)))
	eq(t, "BAD_CONDUCTANCE", code(t, top, model.AddLink("L9", "S", "A", false, true, 0)))
	eq(t, "BAD_CONDUCTANCE", code(t, top, model.SetLinkConductance("L1", -1)))
	eq(t, "BAD_CONDUCTANCE", code(t, top, model.Op{Op: "set_link_conductance", ID: "L1"}))
	eq(t, "UNKNOWN_LINK", code(t, top, model.RemoveLink("L9")))
	eq(t, "UNKNOWN_LINK", code(t, top, model.SetLinkOpen("L9", true)))
	eq(t, "NOT_A_SUPPLY", code(t, top, model.SetSupplyHead("J", 1)))
	eq(t, "BAD_HEAD", code(t, top, model.SetSupplyHead("S", math.Inf(1))))
	eq(t, "BAD_HEAD", code(t, top, model.Op{Op: "set_supply_head", ID: "S"}))
	eq(t, "BAD_OP", code(t, top, model.Op{Op: "set_link_open", ID: "L1"}))
	eq(t, "BAD_ID", code(t, top, model.SetAssetZone("A", "z\n")))
	// A batch with one bad operation changes nothing, even if earlier ones were fine.
	eq(t, "UNKNOWN_ASSET", code(t, top, model.AddAsset("C", model.Junction, "", 0), model.RemoveAsset("zzz")))
	eq(t, 4, top.AssetCount())
	eq(t, 1, top.Version)
	eq(t, -1, top.Slot("C"))
}

func TestRefusalsSayWhatWasWrong(t *testing.T) {
	top := small(t)
	for _, c := range []struct {
		op   model.Op
		want string
	}{
		{model.Op{Op: "explode", ID: "x"}, "unknown operation 'explode'"},
		{model.Op{ID: "x"}, "operation without a name"},
		{model.AddAsset("S", model.Junction, "", 0), "asset 'S' already exists"},
		{model.AddAsset("", model.Junction, "", 0), "asset id is missing"},
		{model.AddAsset(strings.Repeat("x", 129), model.Junction, "", 0), "asset id is longer than 128"},
		{model.AddAsset("a\t", model.Junction, "", 0), "asset id contains a control character"},
		{model.AddAsset("a\xff", model.Junction, "", 0), "asset id is not valid Unicode text"},
		{model.AddAsset("x", model.Junction, "z\xff", 0), "zone id is not valid Unicode text"},
		{model.Op{Op: "add_asset", ID: "x", Kind: "pump"}, "unknown asset kind 'pump'"},
		{model.Op{Op: "add_asset", ID: "x"}, "asset kind is missing"},
		{model.AddAsset("x", model.Supply, "", math.NaN()), "head of 'x' is not finite"},
		{model.RemoveAsset("x"), "no asset 'x'"},
		{model.RemoveAsset("J"), "asset 'J' still has links; remove them first"},
		{model.AddLink("L1", "S", "A", false, true, 1), "link 'L1' already exists"},
		{model.AddLink("", "S", "A", false, true, 1), "link id is missing"},
		{model.AddLink("L9", "S", "S", false, true, 1), "link 'L9' joins an asset to itself"},
		{model.AddLink("L9", "S", "A", false, true, 0), "conductance of 'L9' must be a positive number"},
		{model.SetLinkConductance("L1", -1), "conductance of 'L1' must be a positive number"},
		{model.RemoveLink("L9"), "no link 'L9'"},
		{model.SetSupplyHead("J", 1), "asset 'J' is not a supply"},
		{model.SetSupplyHead("S", math.Inf(1)), "head of 'S' is not finite"},
		{model.Op{Op: "set_link_open", ID: "L1"}, "set_link_open needs 'open'"},
	} {
		_, err := top.Apply([]model.Op{c.op})
		if err == nil || err.Error() != c.want {
			t.Errorf("%+v: want %q, got %v", c.op, c.want, err)
		}
	}
	_, err := top.Apply(nil)
	eq(t, "no operations given", err.Error())
}

func TestOperationsInOneBatchSeeEachOther(t *testing.T) {
	top := apply(t, small(t),
		model.AddAsset("C", model.Equipment, "z3", 0),
		model.AddLink("L4", "J", "C", false, true, 2),
		model.RemoveLink("L4"),
		model.RemoveAsset("C"),
		model.AddAsset("D", model.Equipment, "z1", 0)).Topology
	eq(t, -1, top.Slot("C"))
	eq(t, 4, top.Slot("D"))
	eq(t, -1, top.Link("L4"))
	eqSlice(t, []string{"z1", "z2"}, top.Zones)
	// Parallel links between the same assets are allowed.
	p := apply(t, top, model.AddLink("L1b", "S", "J", false, true, 3)).Topology
	eq(t, 4, p.LinkCount())
}

func TestCheckpointFormRoundTrips(t *testing.T) {
	top := apply(t, small(t), model.RemoveLink("L2"), model.RemoveAsset("A"), model.SetSupplyHead("S", 399.5)).Topology
	raw, err := json.Marshal(top)
	if err != nil {
		t.Fatal(err)
	}
	back, err := model.TopologyFromJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, top.Version, back.Version)
	eqSlice(t, top.AssetIDs, back.AssetIDs)
	eqSlice(t, top.Kinds, back.Kinds)
	eqSlice(t, top.LinkIDs, back.LinkIDs)
	eqSlice(t, top.LinkFrom, back.LinkFrom)
	eqSlice(t, top.LinkTo, back.LinkTo)
	eqSlice(t, top.LinkOpen, back.LinkOpen)
	eqSlice(t, top.LinkDirected, back.LinkDirected)
	eqSlice(t, top.Heads, back.Heads)
	eqSlice(t, top.LinkG, back.LinkG)
	eqSlice(t, top.Zones, back.Zones)
	eqSlice(t, top.AssetZone, back.AssetZone)
	eq(t, back.Slot("B"), 2)
	eq(t, back.Link("L3"), 1)
	eq(t, back.Zone("z2"), 0)

	raw, err = json.Marshal(model.EmptyTopology())
	if err != nil {
		t.Fatal(err)
	}
	eq(t, `{"version":0,"assets":[],"links":[]}`, string(raw))
	empty, err := model.TopologyFromJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, 0, empty.AssetCount())
	eq(t, 0, empty.Version)

	_, err = model.TopologyFromJSON([]byte(`{"version":1}`))
	eq(t, "BAD_CHECKPOINT", codeOf(t, err))
}

func TestOpsRoundTripThroughTheirMapForm(t *testing.T) {
	ops := []model.Op{
		model.AddAsset("X", model.Supply, "z", 12.5),
		model.AddLink("L", "X", "Y", true, false, 2.5),
		model.SetLinkOpen("L", true),
		model.RemoveAsset("X"),
		model.RemoveLink("L"),
		model.SetAssetZone("X", ""),
		model.SetAssetZone("X", "z"),
		model.SetSupplyHead("X", math.Copysign(0, -1)),
		model.SetLinkConductance("L", sum3),
	}
	for _, op := range ops {
		raw, err := json.Marshal(op)
		if err != nil {
			t.Fatal(err)
		}
		back, err := model.OpFromJSON(raw)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(op, back) {
			t.Fatalf("%s came back as %+v", raw, back)
		}
		if op.Head != nil && math.Float64bits(*op.Head) != math.Float64bits(*back.Head) {
			t.Fatalf("%s lost the bits of its head", raw)
		}
	}
	_, err := model.OpFromJSON(json.RawMessage("null"))
	eq(t, "BAD_OP", codeOf(t, err))
}

// The topology-level part of the engine test of the same name: a batch that sets something and
// sets it back has changed nothing.
func TestABatchThatChangesNothingInTheEndIsNotAVersion(t *testing.T) {
	top := apply(t, model.EmptyTopology(),
		model.AddAsset("S", model.Supply, "", 400),
		model.AddAsset("X", model.Equipment, "zone_A", 0),
		model.AddAsset("Y", model.Equipment, "zone_A", 0),
		model.AddAsset("Z", model.Equipment, "zone_A", 0),
		model.AddAsset("P", model.Equipment, "zone_B", 0),
		model.AddLink("sx", "S", "X", false, true, 10),
		model.AddLink("sy", "S", "Y", false, true, 10),
		model.AddLink("sz", "S", "Z", false, true, 10),
		model.AddLink("sp", "S", "P", false, true, 10)).Topology
	isTrue(t, apply(t, top, model.SetLinkOpen("sx", false), model.SetLinkOpen("sx", true)).Noop())
	isTrue(t, apply(t, top, model.SetAssetZone("X", "zone_B"), model.SetAssetZone("X", "zone_A")).Noop())
	isTrue(t, apply(t, top, model.SetSupplyHead("S", 300), model.SetSupplyHead("S", 400)).Noop())
	isTrue(t, apply(t, top, model.SetLinkConductance("sx", 99), model.SetLinkConductance("sx", 10)).Noop())
	// Several kinds at once, each of them undone.
	isTrue(t, apply(t, top,
		model.SetLinkOpen("sy", false), model.SetSupplyHead("S", 1), model.SetAssetZone("P", ""),
		model.SetAssetZone("P", "zone_B"), model.SetSupplyHead("S", 400), model.SetLinkOpen("sy", true)).Noop())
	eq(t, 1, top.Version)
	// A change that stays is one.
	a := apply(t, top, model.SetLinkOpen("sx", false), model.SetLinkOpen("sy", false), model.SetLinkOpen("sx", true))
	isFalse(t, a.Noop())
	isTrue(t, a.OpenChanged)
	isFalse(t, a.Structural() || a.ZonesChanged || a.AttrsChanged)
	eq(t, 2, a.Topology.Version)
	isTrue(t, a.Topology.LinkOpen[a.Topology.Link("sx")])
	isFalse(t, a.Topology.LinkOpen[a.Topology.Link("sy")])
	isTrue(t, top.LinkOpen[top.Link("sy")])
	// Only the flag of what stayed is raised.
	b := apply(t, top, model.SetSupplyHead("S", 300), model.SetSupplyHead("S", 400), model.SetAssetZone("X", "zone_B"))
	isTrue(t, b.ZonesChanged)
	isFalse(t, b.AttrsChanged || b.OpenChanged || b.Structural())
	isTrue(t, sameArray(top.Heads, b.Topology.Heads))
	// Next to a change of structure the step-by-step flags stand, as the layouts are rebuilt anyway.
	c := apply(t, top, model.SetLinkOpen("sx", false), model.SetLinkOpen("sx", true), model.RemoveLink("sp"))
	isTrue(t, c.LinksChanged && c.OpenChanged)
	// An asset that leaves takes its place in a zone with it, even if the zone stays.
	d := apply(t, top, model.RemoveLink("sy"), model.RemoveAsset("Y"))
	isTrue(t, d.ZonesChanged)
	eqSlice(t, top.Zones, d.Topology.Zones)
	isFalse(t, apply(t, top, model.RemoveLink("sx"), model.RemoveLink("sy"), model.RemoveLink("sz"), model.RemoveLink("sp"), model.RemoveAsset("S")).ZonesChanged)
}

// The model-level part of the durability test of the same name. In Go text that is not valid
// is a string that is not UTF-8; half a surrogate pair written as a JSON escape becomes one.
func TestAnIdThatIsNotValidTextIsRefusedBeforeItCanBreakTheLog(t *testing.T) {
	top := model.EmptyTopology()
	// The ids as the HTTP API would deliver them: a JSON escape of half a character.
	for _, id := range []string{`P\ud800`, `\udc00pump`, `a\ud800b`, `a\udc00\ud800b`, "raw\xffbyte", "half\xed\xa0\x80"} {
		asset, err := model.OpFromJSON(json.RawMessage(`{"op":"add_asset","id":"` + id + `","kind":"equipment","zone":"z"}`))
		if err != nil {
			t.Fatalf("%q: %v", id, err)
		}
		eq(t, "BAD_ID", code(t, top, asset))
		zone, err := model.OpFromJSON(json.RawMessage(`{"op":"add_asset","id":"ok","kind":"equipment","zone":"` + id + `"}`))
		if err != nil {
			t.Fatalf("%q: %v", id, err)
		}
		eq(t, "BAD_ID", code(t, top, zone))
		eq(t, "BAD_ID", code(t, top, model.AddAsset("ok", model.Equipment, "", 0), model.Op{Op: "set_asset_zone", ID: "ok", Zone: zone.Zone}))
	}
	// And as Go code would build them.
	for _, id := range []string{"P\xed\xa0\x80", "\xffpump", "a\xc3", "\xf0\x9f\x9a"} {
		eq(t, "BAD_ID", code(t, top, model.AddAsset(id, model.Equipment, "z", 0)))
		eq(t, "BAD_ID", code(t, top, model.AddAsset("ok", model.Equipment, id, 0)))
		eq(t, "BAD_ID", code(t, top, model.AddAsset("a", model.Equipment, "", 0), model.AddAsset("b", model.Equipment, "", 0), model.AddLink(id, "a", "b", false, true, 1)))
	}
	// Characters outside the basic plane are fine, written out or as a proper pair of escapes.
	rocket := "pump-🚀"
	for _, id := range []string{rocket, `pump-🚀`, `pump-🚀`} {
		op, err := model.OpFromJSON(json.RawMessage(`{"op":"add_asset","id":"` + id + `","kind":"equipment","zone":"` + id + `"}`))
		if err != nil {
			t.Fatal(err)
		}
		eq(t, rocket, op.ID)
		next := apply(t, top, op).Topology
		eq(t, 0, next.Slot(rocket))
		eq(t, 0, next.Zone(rocket))
		// The id is the same after a trip through the log form and the checkpoint form.
		raw, err := json.Marshal(op)
		if err != nil {
			t.Fatal(err)
		}
		back, err := model.OpFromJSON(raw)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, rocket, back.ID)
		raw, err = json.Marshal(next)
		if err != nil {
			t.Fatal(err)
		}
		restored, err := model.TopologyFromJSON(raw)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, 0, restored.Slot(rocket))
		eq(t, 0, restored.Zone(rocket))
	}
	// The length of an id is counted in characters, not bytes.
	apply(t, top, model.AddAsset(strings.Repeat("🚀", model.MaxIDLength), model.Equipment, strings.Repeat("é", model.MaxIDLength), 0))
	eq(t, "BAD_ID", code(t, top, model.AddAsset(strings.Repeat("é", model.MaxIDLength+1), model.Equipment, "", 0)))
}

func TestAssetKinds(t *testing.T) {
	for _, k := range []model.AssetKind{model.Supply, model.Junction, model.Equipment} {
		for _, s := range []string{k.Label(), k.String(), strings.ToUpper(k.Label()[:1]) + k.Label()[1:]} {
			got, err := model.ParseAssetKind(s)
			if err != nil || got != k {
				t.Fatalf("%q: got %v, %v", s, got, err)
			}
		}
	}
	eq(t, "supply", model.Supply.Label())
	eq(t, "junction", model.Junction.Label())
	eq(t, "equipment", model.Equipment.Label())
	eq(t, "SUPPLY", model.Supply.String())
	_, err := model.ParseAssetKind("")
	eq(t, "BAD_KIND", codeOf(t, err))
	_, err = model.ParseAssetKind("pump")
	eq(t, "BAD_KIND", codeOf(t, err))
}

// The model-level part of the durability test aSupplyHeadOfNegativeZeroSurvivesARestart: a head
// of negative zero keeps its sign in a topology and through the checkpoint form.
func TestASupplyHeadOfNegativeZeroKeepsItsSign(t *testing.T) {
	negZero := math.Copysign(0, -1)
	top := apply(t, model.EmptyTopology(), model.AddAsset("S", model.Supply, "", negZero), model.AddAsset("S2", model.Supply, "", sum3)).Topology
	eq(t, math.Float64bits(negZero), math.Float64bits(top.Heads[top.Slot("S")]))
	raw, err := json.Marshal(top)
	if err != nil {
		t.Fatal(err)
	}
	back, err := model.TopologyFromJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, math.Float64bits(negZero), math.Float64bits(back.Heads[back.Slot("S")]))
	eq(t, math.Float64bits(sum3), math.Float64bits(back.Heads[back.Slot("S2")]))
	// Zero and negative zero are the same head: setting one over the other is not a change.
	isTrue(t, apply(t, top, model.SetSupplyHead("S", 0)).Noop())
	// A head that is not for a supply is checked and then dropped.
	j := apply(t, top, model.AddAsset("J", model.Junction, "", 55)).Topology
	eq(t, 0, j.Heads[j.Slot("J")])
}
