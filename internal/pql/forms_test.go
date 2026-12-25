package pql_test

import (
	"math"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/snclabs/plant-flow/internal/pql"
)

func v(n int64) *int64       { return &n }
func num(x float64) *float64 { return &x }
func flag(b bool) *bool      { return &b }

// form is a statement and the fields it must parse into.
type form struct {
	text string
	want pql.Statement
}

// docForms holds every statement of the block of statements in docs/query-language.md, in the
// order of the document. TestTheStatementsOfTheDocumentAreTheTable keeps the two in step.
var docForms = []form{
	{"TRACE CONNECTIONS FROM 'zone_A' AS OF VERSION 100;",
		pql.Statement{Kind: pql.KindTrace, A: "zone_A", Version: v(100)}},
	{"TRACE CONNECTIONS FROM ASSET 'EQ-X' DIRECTION UPSTREAM;",
		pql.Statement{Kind: pql.KindTrace, A: "EQ-X", StartKind: "asset", Direction: "UPSTREAM"}},
	{"TRACE CONNECTIONS FROM ZONE 'zone_A' IN SCENARIO 'plan_A';",
		pql.Statement{Kind: pql.KindTrace, A: "zone_A", StartKind: "zone", Scenario: "plan_A", HasScenario: true}},
	{"SELECT CONNECTED('EQ-X', 'PCW-SUPPLY') AT VERSION 100;",
		pql.Statement{Kind: pql.KindConnected, A: "EQ-X", B: "PCW-SUPPLY", HasB: true, Version: v(100)}},
	{"SELECT AGG_ZONE('zone_A', 'cooling_demand') AT VERSION 100;",
		pql.Statement{Kind: pql.KindAggZone, A: "zone_A", B: "cooling_demand", HasB: true, Version: v(100)}},
	{"SELECT AGG_ZONE('zone_A', 'cooling_demand') IN SCENARIO 'plan_A';",
		pql.Statement{Kind: pql.KindAggZone, A: "zone_A", B: "cooling_demand", HasB: true, Scenario: "plan_A", HasScenario: true}},
	{"SELECT AGG_ZONE('zone_A', 'cooling_demand') IN ALL SCENARIOS;",
		pql.Statement{Kind: pql.KindAggZone, A: "zone_A", B: "cooling_demand", HasB: true, AllScenarios: true}},
	{"SELECT SUBTREE_SUM('BRANCH-A');",
		pql.Statement{Kind: pql.KindSubtreeSum, A: "BRANCH-A"}},
	{"FORK SCENARIO 'plan_A' FROM VERSION 100;",
		pql.Statement{Kind: pql.KindFork, Scenario: "plan_A", HasScenario: true, Version: v(100)}},
	{"PATCH SCENARIO 'plan_A' SET virtual_demand = :approved_input;",
		pql.Statement{Kind: pql.KindPatch, Scenario: "plan_A", HasScenario: true, Assigns: []pql.Assign{
			{Field: "virtual_demand", Param: "approved_input"}}}},
	{"PATCH SCENARIO 'plan_A' SET demand('EQ-X') = 110, link('A-Y') = CLOSED;",
		pql.Statement{Kind: pql.KindPatch, Scenario: "plan_A", HasScenario: true, Assigns: []pql.Assign{
			{Field: "demand", Asset: "EQ-X", HasAsset: true, Value: num(110)},
			{Link: "A-Y", Open: flag(false)}}}},
	{"SOLVE SCENARIO 'plan_A' USING validated_model;",
		pql.Statement{Kind: pql.KindSolveScenario, Scenario: "plan_A", HasScenario: true, Model: "validated_model"}},
	{"COMPARE SCENARIO 'plan_A' WITH BASE;",
		pql.Statement{Kind: pql.KindCompare, Scenario: "plan_A", HasScenario: true}},
	{"DROP SCENARIO 'plan_A';",
		pql.Statement{Kind: pql.KindDrop, Scenario: "plan_A", HasScenario: true}},
	{"SOLVE LATEST USING validated_model;",
		pql.Statement{Kind: pql.KindSolveVersion, Model: "validated_model"}},
	{"SOLVE VERSION 100 USING 'linear-network-v1';",
		pql.Statement{Kind: pql.KindSolveVersion, Model: "linear-network-v1", Version: v(100)}},
	{"EXPLAIN LOCALITY AGG_ZONE('zone_A', 'cooling_demand');",
		pql.Statement{Kind: pql.KindExplain, Inner: &pql.Statement{Kind: pql.KindAggZone, A: "zone_A", B: "cooling_demand", HasB: true}}},
	{"EXPLAIN LOCALITY SUBTREE_SUM('BRANCH-A');",
		pql.Statement{Kind: pql.KindExplain, Inner: &pql.Statement{Kind: pql.KindSubtreeSum, A: "BRANCH-A"}}},
	{"EXPLAIN LOCALITY TRACE CONNECTIONS FROM 'zone_A';",
		pql.Statement{Kind: pql.KindExplain, Inner: &pql.Statement{Kind: pql.KindTrace, A: "zone_A"}}},
	{"SHOW SNAPSHOT;", pql.Statement{Kind: pql.KindShow, Show: "SNAPSHOT"}},
	{"SHOW VERSIONS;", pql.Statement{Kind: pql.KindShow, Show: "VERSIONS"}},
	{"SHOW SCENARIOS;", pql.Statement{Kind: pql.KindShow, Show: "SCENARIOS"}},
	{"SHOW LAYOUT;", pql.Statement{Kind: pql.KindShow, Show: "LAYOUT"}},
}

// moreForms holds the forms that the document names in its comments and text, and the rest of
// what the grammar allows.
var moreForms = []form{
	// "or FROM LATEST", "or WITH SCENARIO 'plan_B'", "ANY (default), UPSTREAM, DOWNSTREAM".
	{"FORK SCENARIO 'plan_A' FROM LATEST;",
		pql.Statement{Kind: pql.KindFork, Scenario: "plan_A", HasScenario: true}},
	{"COMPARE SCENARIO 'plan_A' WITH SCENARIO 'plan_B';",
		pql.Statement{Kind: pql.KindCompare, Scenario: "plan_A", HasScenario: true, Other: "plan_B", HasOther: true}},
	{"TRACE CONNECTIONS FROM ASSET 'EQ-X' DIRECTION ANY;",
		pql.Statement{Kind: pql.KindTrace, A: "EQ-X", StartKind: "asset", Direction: "ANY"}},
	{"TRACE CONNECTIONS FROM ASSET 'EQ-X' DIRECTION DOWNSTREAM;",
		pql.Statement{Kind: pql.KindTrace, A: "EQ-X", StartKind: "asset", Direction: "DOWNSTREAM"}},
	// The direction is kept as written; the engine checks it.
	{"trace connections from 'x' direction Sideways at version 0",
		pql.Statement{Kind: pql.KindTrace, A: "x", Direction: "Sideways", Version: v(0)}},
	{"TRACE CONNECTIONS FROM 'x' DIRECTION upstream IN SCENARIO 's'",
		pql.Statement{Kind: pql.KindTrace, A: "x", Direction: "upstream", Scenario: "s", HasScenario: true}},
	// "field('asset') = :name expects a number".
	{"PATCH SCENARIO 'plan_A' SET demand('EQ-X') = :d, LINK('A-Y') = open, pressure('EQ-Y') = -1.5e2",
		pql.Statement{Kind: pql.KindPatch, Scenario: "plan_A", HasScenario: true, Assigns: []pql.Assign{
			{Field: "demand", Asset: "EQ-X", HasAsset: true, Param: "d"},
			{Link: "A-Y", Open: flag(true)},
			{Field: "pressure", Asset: "EQ-Y", HasAsset: true, Value: num(-150)}}}},
	// A model name that is not a word is quoted.
	{"SOLVE SCENARIO 'plan_A' USING 'linear-network-v1';",
		pql.Statement{Kind: pql.KindSolveScenario, Scenario: "plan_A", HasScenario: true, Model: "linear-network-v1"}},
	{"SOLVE LATEST USING 'linear-network-v1'",
		pql.Statement{Kind: pql.KindSolveVersion, Model: "linear-network-v1"}},
	{"SOLVE VERSION 7 USING 'linear-network-v1'",
		pql.Statement{Kind: pql.KindSolveVersion, Model: "linear-network-v1", Version: v(7)}},
	{"solve version 7 using Linear_Network_v1",
		pql.Statement{Kind: pql.KindSolveVersion, Model: "Linear_Network_v1", Version: v(7)}},
	// AS OF VERSION and AT VERSION mean the same, everywhere.
	{"SELECT AGG_ZONE('z', 'm') AS OF VERSION 3",
		pql.Statement{Kind: pql.KindAggZone, A: "z", B: "m", HasB: true, Version: v(3)}},
	{"TRACE CONNECTIONS FROM 'z' AT VERSION 3",
		pql.Statement{Kind: pql.KindTrace, A: "z", Version: v(3)}},
	{"SELECT SUBTREE_SUM('a', 'cooling_demand') AT VERSION 9223372036854775807",
		pql.Statement{Kind: pql.KindSubtreeSum, A: "a", B: "cooling_demand", HasB: true, Version: v(math.MaxInt64)}},
	{"SELECT CONNECTED('a', 'b')",
		pql.Statement{Kind: pql.KindConnected, A: "a", B: "b", HasB: true}},
	// The grammar lets these through; the executor refuses them as UNSUPPORTED.
	{"SELECT SUBTREE_SUM('a') IN SCENARIO 's'",
		pql.Statement{Kind: pql.KindSubtreeSum, A: "a", Scenario: "s", HasScenario: true}},
	{"SELECT CONNECTED('a', 'b') IN ALL SCENARIOS",
		pql.Statement{Kind: pql.KindConnected, A: "a", B: "b", HasB: true, AllScenarios: true}},
	// EXPLAIN LOCALITY with and without SELECT, with a version.
	{"EXPLAIN LOCALITY SELECT AGG_ZONE('z', 'm') AS OF VERSION 4",
		pql.Statement{Kind: pql.KindExplain, Inner: &pql.Statement{Kind: pql.KindAggZone, A: "z", B: "m", HasB: true, Version: v(4)}}},
	{"explain locality trace connections from zone 'z' direction downstream at version 2",
		pql.Statement{Kind: pql.KindExplain, Inner: &pql.Statement{Kind: pql.KindTrace, A: "z", StartKind: "zone", Direction: "downstream", Version: v(2)}}},
	{"show Scenarios", pql.Statement{Kind: pql.KindShow, Show: "SCENARIOS"}},
	// Empty names are names: the Has... fields tell them from names that are not there.
	{"SELECT AGG_ZONE('', '') IN SCENARIO ''",
		pql.Statement{Kind: pql.KindAggZone, HasB: true, HasScenario: true}},
	{"SELECT SUBTREE_SUM('a', '')",
		pql.Statement{Kind: pql.KindSubtreeSum, A: "a", HasB: true}},
	{"COMPARE SCENARIO '' WITH SCENARIO ''",
		pql.Statement{Kind: pql.KindCompare, HasScenario: true, HasOther: true}},
	{"PATCH SCENARIO 's' SET demand('') = :p, demand = :p, link('') = CLOSED, demand('') = 0",
		pql.Statement{Kind: pql.KindPatch, Scenario: "s", HasScenario: true, Assigns: []pql.Assign{
			{Field: "demand", HasAsset: true, Param: "p"},
			{Field: "demand", Param: "p"},
			{Open: flag(false)},
			{Field: "demand", HasAsset: true, Value: num(0)}}}},
	// Quotes, comments and odd spacing.
	{"SELECT SUBTREE_SUM('it''s ''quoted''')",
		pql.Statement{Kind: pql.KindSubtreeSum, A: "it's 'quoted'"}},
	{"SELECT SUBTREE_SUM('-- not a comment; really')",
		pql.Statement{Kind: pql.KindSubtreeSum, A: "-- not a comment; really"}},
	{"SELECT\n\tSUBTREE_SUM -- the function\n(\r\n'a'\f) -- done",
		pql.Statement{Kind: pql.KindSubtreeSum, A: "a"}},
	{"SELECT SUBTREE_SUM('가압 펌프 é 😀')",
		pql.Statement{Kind: pql.KindSubtreeSum, A: "가압 펌프 é 😀"}},
	{"PATCH SCENARIO 's' SET _f9('a')=+.5,f('b')=1.,f('c')=1E+2,f('d')=-0,p=:_9",
		pql.Statement{Kind: pql.KindPatch, Scenario: "s", HasScenario: true, Assigns: []pql.Assign{
			{Field: "_f9", Asset: "a", HasAsset: true, Value: num(0.5)},
			{Field: "f", Asset: "b", HasAsset: true, Value: num(1)},
			{Field: "f", Asset: "c", HasAsset: true, Value: num(100)},
			{Field: "f", Asset: "d", HasAsset: true, Value: num(math.Copysign(0, -1))},
			{Field: "p", Param: "_9"}}}},
}

// sameStatement compares all fields; a negative zero is not a positive zero.
func sameStatement(a, b *pql.Statement) bool {
	return dump(a) == dump(b) && reflect.DeepEqual(a, b)
}

func TestEveryStatementFormParsesIntoItsFields(t *testing.T) {
	for _, f := range append(append([]form{}, docForms...), moreForms...) {
		got := one(t, f.text)
		if !sameStatement(got, &f.want) {
			t.Errorf("Parse(%q)\n got  %s\n want %s", f.text, dump(got), dump(&f.want))
		}
		// The same in lower case and in upper case outside of the quotes: keywords are
		// case-insensitive, names and words that are kept (direction, model, field,
		// parameter) are not changed.
		for _, recase := range []func(string) string{strings.ToLower, strings.ToUpper} {
			other := one(t, recaseOutsideQuotes(f.text, recase))
			if dump(other) != recaseKept(dump(got), other, got) {
				t.Errorf("Parse(%q)\n got  %s\n want %s but for the case of kept words", recaseOutsideQuotes(f.text, recase), dump(other), dump(got))
			}
		}
	}
}

// recaseOutsideQuotes changes the case of everything outside of quoted names.
func recaseOutsideQuotes(text string, recase func(string) string) string {
	parts := strings.Split(text, "'")
	for i := 0; i < len(parts); i += 2 {
		parts[i] = recase(parts[i])
	}
	return strings.Join(parts, "'")
}

// recaseKept returns the dump of want with the words that the parser keeps as written taken
// from got, after checking that they differ in case only.
func recaseKept(wantDump string, got, want *pql.Statement) string {
	c := *want
	if c.Inner != nil && got.Inner != nil {
		in := *c.Inner
		if strings.EqualFold(in.Direction, got.Inner.Direction) {
			in.Direction = got.Inner.Direction
		}
		c.Inner = &in
	}
	if strings.EqualFold(c.Direction, got.Direction) {
		c.Direction = got.Direction
	}
	if strings.EqualFold(c.Model, got.Model) {
		c.Model = got.Model
	}
	if len(c.Assigns) == len(got.Assigns) {
		c.Assigns = append([]pql.Assign(nil), c.Assigns...)
		for i := range c.Assigns {
			if strings.EqualFold(c.Assigns[i].Field, got.Assigns[i].Field) {
				c.Assigns[i].Field = got.Assigns[i].Field
			}
			if strings.EqualFold(c.Assigns[i].Param, got.Assigns[i].Param) {
				c.Assigns[i].Param = got.Assigns[i].Param
			}
		}
	}
	return dump(&c)
}

func TestTheStatementsOfTheDocumentAreTheTable(t *testing.T) {
	doc, err := os.ReadFile("../../docs/query-language.md")
	if err != nil {
		t.Fatal(err)
	}
	_, after, found := strings.Cut(string(doc), "```sql\n")
	block, _, closed := strings.Cut(after, "```")
	if !found || !closed {
		t.Fatal("docs/query-language.md has no block of statements")
	}
	// The whole block is one script: comments, several statements on a line and all.
	got := parse(t, block)
	if len(got) != len(docForms) {
		t.Fatalf("the document holds %d statements and the table %d", len(got), len(docForms))
	}
	for i, st := range got {
		if !sameStatement(st, &docForms[i].want) {
			t.Errorf("statement %d of the document\n got  %s\n want %s", i+1, dump(st), dump(&docForms[i].want))
		}
		if !strings.Contains(block, docForms[i].text) {
			t.Errorf("the document does not hold %q", docForms[i].text)
		}
	}
}
