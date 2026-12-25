package model_test

import (
	"encoding/json"
	"math"
	"math/rand"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/snclabs/plant-flow/internal/model"
)

func TestOpsAreWrittenWithTheKeysOfTheLog(t *testing.T) {
	for _, c := range []struct {
		op   model.Op
		want string
	}{
		{model.AddAsset("X", model.Supply, "z", 12.5), `{"op":"add_asset","id":"X","kind":"supply","zone":"z","head":12.5}`},
		{model.AddAsset("X", model.Junction, "", 0), `{"op":"add_asset","id":"X","kind":"junction","head":0}`},
		{model.RemoveAsset("X"), `{"op":"remove_asset","id":"X"}`},
		{model.AddLink("L", "X", "Y", true, false, 2.5), `{"op":"add_link","id":"L","from":"X","to":"Y","directed":true,"open":false,"conductance":2.5}`},
		{model.RemoveLink("L"), `{"op":"remove_link","id":"L"}`},
		{model.SetLinkOpen("L", false), `{"op":"set_link_open","id":"L","open":false}`},
		{model.SetAssetZone("X", "z"), `{"op":"set_asset_zone","id":"X","zone":"z"}`},
		{model.SetAssetZone("X", ""), `{"op":"set_asset_zone","id":"X"}`},
		{model.SetSupplyHead("X", 400), `{"op":"set_supply_head","id":"X","head":400}`},
		{model.SetSupplyHead("X", math.Copysign(0, -1)), `{"op":"set_supply_head","id":"X","head":-0}`},
		{model.SetLinkConductance("L", sum3), `{"op":"set_link_conductance","id":"L","conductance":0.30000000000000004}`},
		// A number that JSON cannot carry is left out instead of failing the whole record.
		{model.SetSupplyHead("X", math.NaN()), `{"op":"set_supply_head","id":"X"}`},
		{model.SetLinkConductance("L", math.Inf(1)), `{"op":"set_link_conductance","id":"L"}`},
	} {
		raw, err := json.Marshal(c.op)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, c.want, string(raw))
	}
	// A list of operations, as the log holds it.
	raw, err := json.Marshal(map[string]any{"ops": []model.Op{model.RemoveAsset("a"), model.SetLinkOpen("l", true)}})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, `{"ops":[{"op":"remove_asset","id":"a"},{"op":"set_link_open","id":"l","open":true}]}`, string(raw))
}

func TestOpsWrittenByTheJavaVersionAreRead(t *testing.T) {
	// Java wrote whole numbers without a fraction, negative zero as -0.0 and a missing id as null.
	op, err := model.OpFromJSON(json.RawMessage(` {"op":"add_asset","id":"S","kind":"supply","head":-0.0} `))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, math.Float64bits(math.Copysign(0, -1)), math.Float64bits(*op.Head))
	op, err = model.OpFromJSON(json.RawMessage(`{"op":"add_link","id":"L","from":"a","to":"b","directed":false,"open":true,"conductance":1.0E-5}`))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, 1e-5, *op.Conductance)
	isFalse(t, *op.Directed)
	isTrue(t, *op.Open)
	op, err = model.OpFromJSON(json.RawMessage(`{"op":"remove_asset","id":null,"zone":""}`))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, model.Op{Op: "remove_asset"}, op)
}

func TestAnOpFieldOfTheWrongTypeIsRefusedNotIgnored(t *testing.T) {
	for _, c := range []struct{ raw, want string }{
		{`{"op":5,"id":"x"}`, "'op' must be a string"},
		{`{"op":"add_asset","id":7}`, "'id' must be a string"},
		{`{"op":"add_asset","id":"x","kind":true}`, "'kind' must be a string"},
		{`{"op":"add_asset","id":"x","zone":5}`, "'zone' must be a string"},
		{`{"op":"add_asset","id":"x","zone":["z"]}`, "'zone' must be a string"},
		{`{"op":"add_asset","id":"x","head":"400"}`, "'head' must be a number"},
		{`{"op":"add_asset","id":"x","head":true}`, "'head' must be a number"},
		{`{"op":"add_link","id":"x","from":{}}`, "'from' must be a string"},
		{`{"op":"add_link","id":"x","to":1.5}`, "'to' must be a string"},
		{`{"op":"add_link","id":"x","directed":"true"}`, "'directed' must be true or false"},
		{`{"op":"add_link","id":"x","open":1}`, "'open' must be true or false"},
		{`{"op":"add_link","id":"x","conductance":"1"}`, "'conductance' must be a number"},
		{`{"op":"add_link","id":"x","conductance":[1]}`, "'conductance' must be a number"},
		{`{"op":"add_link","id":"x","conductance":1e999}`, "'conductance' is a number out of range"},
	} {
		_, err := model.OpFromJSON(json.RawMessage(c.raw))
		if err == nil {
			t.Fatalf("%s: want a refusal", c.raw)
		}
		eq(t, "BAD_JSON", codeOf(t, err))
		eq(t, c.want, err.Error())
		// The same through encoding/json.
		var op model.Op
		eq(t, "BAD_JSON", codeOf(t, json.Unmarshal([]byte(c.raw), &op)))
		eq(t, model.Op{}, op)
	}
	_, err := model.OpFromJSON(json.RawMessage(`{"op":"add_asset",`))
	eq(t, "BAD_JSON", codeOf(t, err))

	// Null is the same as absent, unknown keys are ignored, keys are matched exactly, and of a
	// key given twice the last one counts.
	op, err := model.OpFromJSON(json.RawMessage(`{"op":"set_asset_zone","id":"x","zone":null,"head":null,"open":null,"extra":{"a":[1,2]},"ZONE":"big","Id":"y"}`))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, model.Op{Op: "set_asset_zone", ID: "x"}, op)
	op, err = model.OpFromJSON(json.RawMessage(`{"op":"set_asset_zone","id":"x","zone":"a","zone":"b","id":"y","head":1,"head":null}`))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, model.Op{Op: "set_asset_zone", ID: "y", Zone: "b"}, op)
}

func TestAnOpThatIsNotAnObjectIsRefused(t *testing.T) {
	for _, raw := range []string{`null`, `[]`, `[{"op":"remove_asset","id":"x"}]`, `5`, `"add_asset"`, `true`, ``, `  `} {
		_, err := model.OpFromJSON(json.RawMessage(raw))
		if err == nil {
			t.Fatalf("%q: want a refusal", raw)
		}
		eq(t, "BAD_OP", codeOf(t, err))
		eq(t, "a topology operation must be an object", err.Error())
	}
	// The same for the elements of a list read by encoding/json, a null among them.
	for _, raw := range []string{`[null]`, `[{"op":"remove_asset","id":"x"},5]`, `[[]]`, `["x"]`} {
		var ops []model.Op
		eq(t, "BAD_OP", codeOf(t, json.Unmarshal([]byte(raw), &ops)))
	}
	var body struct {
		Ops []model.Op `json:"ops"`
	}
	if err := json.Unmarshal([]byte(`{"ops":[{"op":"remove_asset","id":"x"},{"op":"set_link_open","id":"l","open":false}]}`), &body); err != nil {
		t.Fatal(err)
	}
	eq(t, 2, len(body.Ops))
	eq(t, model.RemoveAsset("x"), body.Ops[0])
	isFalse(t, *body.Ops[1].Open)
}

// Text read from an operation is what encoding/json would read, except that text which is not
// valid Unicode is kept as it is instead of being replaced.
func TestTextOfAnOpIsReadLikeEncodingJSON(t *testing.T) {
	for _, c := range []struct{ raw, want string }{
		{`plain`, "plain"},
		{`tab\tquote\"back\\slash\/`, "tab\tquote\"back\\slash/"},
		{`\b\f\n\r`, "\b\f\n\r"},
		{`ééé`, "ééé"},
		{`\u0000\u007f`, "\x00\x7f"},
		{`🚀🚀`, "🚀🚀"},
		{`🚀\ud83d`, "🚀\xed\xa0\xbd"},
		{`\ud800`, "\xed\xa0\x80"},
		{`\udfff!`, "\xed\xbf\xbf!"},
		{`\ud800A`, "\xed\xa0\x80A"},
		{`\ud800𐀀`, "\xed\xa0\x80\U00010000"},
		{`�`, "�"},
	} {
		op, err := model.OpFromJSON(json.RawMessage(`{"op":"x","id":"` + c.raw + `"}`))
		if err != nil {
			t.Fatalf("%s: %v", c.raw, err)
		}
		eq(t, c.want, op.ID)
		if utf8.ValidString(c.want) {
			var std string
			if err := json.Unmarshal([]byte(`"`+c.raw+`"`), &std); err != nil {
				t.Fatal(err)
			}
			eq(t, std, op.ID)
		}
	}
	// Whatever encoding/json writes for valid text comes back as it was.
	r := rand.New(rand.NewSource(7))
	alphabet := []rune("aZ09 \"\\/\b\f\n\r\t\x00\x1f\x7f<>&é  �퟿🚀\U0010ffff")
	for i := 0; i < 2000; i++ {
		var sb strings.Builder
		for n := r.Intn(12); n > 0; n-- {
			sb.WriteRune(alphabet[r.Intn(len(alphabet))])
		}
		want := sb.String()
		raw, err := json.Marshal(model.Op{Op: want, ID: want, Kind: want, Zone: want, From: want, To: want})
		if err != nil {
			t.Fatal(err)
		}
		op, err := model.OpFromJSON(raw)
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		eq(t, model.Op{Op: want, ID: want, Kind: want, Zone: want, From: want, To: want}, op)
	}
}

func TestACheckpointWrittenByTheJavaVersionIsRead(t *testing.T) {
	// As Java wrote it: whole numbers without a fraction, negative zero as -0.0, exponents with
	// a capital E, a head for supplies only and a zone only where there is one.
	java := `{"version":7,"assets":[` +
		`{"id":"S","kind":"supply","head":-0.0},` +
		`{"id":"S2","kind":"supply","zone":"north","head":0.30000000000000004},` +
		`{"id":"J","kind":"junction"},` +
		`{"id":"pump-🚀","kind":"equipment","zone":"south"},` +
		`{"id":"B","kind":"equipment","zone":"north"}],` +
		`"links":[` +
		`{"id":"L1","from":"S","to":"J","directed":false,"open":true,"conductance":10},` +
		`{"id":"L2","from":"pump-🚀","to":"J","directed":true,"open":false,"conductance":1.0E-5},` +
		`{"id":"L3","from":"J","to":"B","directed":false,"open":true,"conductance":1.2345678901234567E19}]}`
	top, err := model.TopologyFromJSON([]byte(java))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, 7, top.Version)
	eqSlice(t, []string{"S", "S2", "J", "pump-🚀", "B"}, top.AssetIDs)
	eqSlice(t, []model.AssetKind{model.Supply, model.Supply, model.Junction, model.Equipment, model.Equipment}, top.Kinds)
	eqSlice(t, []string{"north", "south"}, top.Zones)
	eqSlice(t, []int32{-1, 0, -1, 1, 0}, top.AssetZone)
	eq(t, math.Float64bits(math.Copysign(0, -1)), math.Float64bits(top.Heads[0]))
	eqSlice(t, []float64{sum3, 0, 0, 0}, top.Heads[1:])
	eqSlice(t, []string{"L1", "L2", "L3"}, top.LinkIDs)
	eqSlice(t, []int32{0, 3, 2}, top.LinkFrom)
	eqSlice(t, []int32{2, 2, 4}, top.LinkTo)
	eqSlice(t, []bool{false, true, false}, top.LinkDirected)
	eqSlice(t, []bool{true, false, true}, top.LinkOpen)
	eqSlice(t, []float64{10, 1e-5, 1.2345678901234567e19}, top.LinkG)
	eq(t, 3, top.Slot("pump-🚀"))
	eq(t, 1, top.Link("L2"))
	eq(t, 1, top.Zone("south"))

	// Written again it has the same keys in the same places; only the spelling of some
	// numbers differs, and every number keeps its bits.
	raw, err := json.Marshal(top)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.NewReplacer("-0.0", "-0", "1.0E-5", "0.00001", "1.2345678901234567E19", "12345678901234567000").Replace(java)
	eq(t, want, string(raw))
	again, err := model.TopologyFromJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	for i := range top.Heads {
		eq(t, math.Float64bits(top.Heads[i]), math.Float64bits(again.Heads[i]))
	}
	for k := range top.LinkG {
		eq(t, math.Float64bits(top.LinkG[k]), math.Float64bits(again.LinkG[k]))
	}

	// Inside a larger record, as the engine keeps it.
	type checkpoint struct {
		Format   int64           `json:"format"`
		Topology *model.Topology `json:"topology"`
	}
	raw, err = json.Marshal(checkpoint{Format: 1, Topology: top})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, `{"format":1,"topology":`+want+`}`, string(raw))
	var cp checkpoint
	if err := json.Unmarshal(raw, &cp); err != nil {
		t.Fatal(err)
	}
	eq(t, 7, cp.Topology.Version)
	eq(t, 3, cp.Topology.Slot("pump-🚀"))
	eqSlice(t, top.AssetZone, cp.Topology.AssetZone)
	eq(t, 3, len(cp.Topology.Adjacency().Neighbor[cp.Topology.Adjacency().Offset[2]:cp.Topology.Adjacency().Offset[3]]))
	// The topology that was read can be changed like any other.
	next := apply(t, cp.Topology, model.AddAsset("C", model.Junction, "", 0), model.AddLink("L4", "C", "S", false, true, 1)).Topology
	eq(t, 8, next.Version)
	eq(t, 5, next.Slot("C"))
}

func TestADamagedCheckpointIsRefused(t *testing.T) {
	for _, c := range []struct{ raw, code string }{
		{`null`, "BAD_CHECKPOINT"},
		{`[]`, "BAD_CHECKPOINT"},
		{``, "BAD_CHECKPOINT"},
		{`{}`, "BAD_CHECKPOINT"},
		{`{"version":1}`, "BAD_CHECKPOINT"},
		{`{"version":1,"assets":[]}`, "BAD_CHECKPOINT"},
		{`{"assets":[],"links":[]}`, "BAD_CHECKPOINT"},
		{`{"version":null,"assets":[],"links":[]}`, "BAD_CHECKPOINT"},
		{`{"version":1,"assets":{},"links":[]}`, "BAD_CHECKPOINT"},
		{`{"version":1,"assets":[],"links":"none"}`, "BAD_CHECKPOINT"},
		{`{"version":1,"assets":[5],"links":[]}`, "BAD_CHECKPOINT"},
		{`{"version":1,"assets":[null],"links":[]}`, "BAD_CHECKPOINT"},
		{`{"version":1,"assets":[],"links":[[]]}`, "BAD_CHECKPOINT"},
		{`{"version":"1","assets":[],"links":[]}`, "BAD_JSON"},
		{`{"version":1.5,"assets":[],"links":[]}`, "BAD_JSON"},
		{`{"version":1e30,"assets":[],"links":[]}`, "BAD_JSON"},
		{`{"version":true,"assets":[],"links":[]}`, "BAD_JSON"},
		{`{"version":1,"assets":[{"id":5,"kind":"supply"}],"links":[]}`, "BAD_JSON"},
		{`{"version":1,"assets":[{"id":"a","kind":"supply","zone":5}],"links":[]}`, "BAD_JSON"},
		{`{"version":1,"assets":[{"id":"a","kind":"supply","head":"1"}],"links":[]}`, "BAD_JSON"},
		{`{"version":1,"assets":[{"id":"a","kind":"junction"},{"id":"b","kind":"junction"}],"links":[{"id":"l","from":"a","to":"b","open":"yes"}]}`, "BAD_JSON"},
		{`{"version":1,"assets":[{"id":"a","kind":"junction"},{"id":"b","kind":"junction"}],"links":[{"id":"l","from":"a","to":"b","conductance":"1"}]}`, "BAD_JSON"},
		{`{"version":1,"assets":[`, "BAD_JSON"},
		{`{"version":1,"assets":[{"id":"a","kind":"junction"},{"id":"a","kind":"junction"}],"links":[]}`, "DUPLICATE_ASSET"},
		{`{"version":1,"assets":[{"id":"a"}],"links":[]}`, "BAD_KIND"},
		{`{"version":1,"assets":[{"kind":"junction"}],"links":[]}`, "BAD_ID"},
		{`{"version":1,"assets":[{"id":"a\ud800","kind":"junction"}],"links":[]}`, "BAD_ID"},
		{`{"version":1,"assets":[{"id":"a","kind":"junction"}],"links":[{"id":"l","from":"a","to":"b"}]}`, "UNKNOWN_ASSET"},
		{`{"version":1,"assets":[{"id":"a","kind":"junction"}],"links":[{"id":"l","from":"a","to":"a"}]}`, "SELF_LOOP"},
		{`{"version":1,"assets":[{"id":"a","kind":"junction"},{"id":"b","kind":"junction"}],"links":[{"id":"l","from":"a","to":"b","conductance":0}]}`, "BAD_CONDUCTANCE"},
	} {
		top, err := model.TopologyFromJSON([]byte(c.raw))
		if err == nil || top != nil {
			t.Fatalf("%s: want a refusal", c.raw)
		}
		if got := codeOf(t, err); got != c.code {
			t.Fatalf("%s: want %s, got %s (%v)", c.raw, c.code, got, err)
		}
	}
	// A version written as a number with a fraction or an exponent is read when it is whole;
	// what a link leaves out takes the value a new link would get.
	top, err := model.TopologyFromJSON([]byte(`{"version":3.0,"extra":1,"assets":[{"id":"a","kind":"JUNCTION","head":5,"zone":""},{"id":"b","kind":"junction"}],"links":[{"id":"l","from":"a","to":"b"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, 3, top.Version)
	eq(t, 0, top.Heads[0])
	eq(t, 0, len(top.Zones))
	isTrue(t, top.LinkOpen[0])
	isFalse(t, top.LinkDirected[0])
	eq(t, 1, top.LinkG[0])
	top, err = model.TopologyFromJSON([]byte(`{"version":2e3,"assets":[],"links":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, 2000, top.Version)
	top, err = model.TopologyFromJSON([]byte(`{"version":9223372036854775807,"assets":[],"links":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, math.MaxInt64, top.Version)
}
