package pql_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/snclabs/plant-flow/internal/demo"
	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/pql"
)

// These are the tests of the Java PqlTest and ModelRegressionTest that run statements against
// a database, and the tests of what the Go executor adds: the outcome of names that are
// written but empty, and parameters as a JSON decoder delivers them.

// demoT0 is the event time the Java tests load the demo with (IngestTest.T0).
const demoT0 = int64(1_700_000_000_000)

// demoDB returns an in-memory database with the demo model, with the settings of the Java
// tests (Check.config()): small blocks, no sync, every commit verified.
func demoDB(t testing.TB) *engine.DB {
	t.Helper()
	c := engine.NewConfig()
	c.BlockNodes = 8
	c.SyncWal = false
	c.VerifyEvery = 1
	db, err := engine.Open(c)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := demo.Load(db, demoT0); err != nil {
		t.Fatalf("load: %v", err)
	}
	return db
}

// run runs a script that must succeed.
func run(t *testing.T, db *engine.DB, text string, params map[string]any) []*engine.QueryResult {
	t.Helper()
	rs, err := pql.Run(db, text, params)
	if err != nil {
		t.Fatalf("Run(%q): %v", shorten(text), err)
	}
	return rs
}

// first runs a script and returns the result of its first statement.
func first(t *testing.T, db *engine.DB, text string) *engine.QueryResult {
	t.Helper()
	return run(t, db, text, nil)[0]
}

// failure runs a script that must be refused and returns the refusal.
func failure(t *testing.T, db *engine.DB, text string, params map[string]any) *engine.Error {
	t.Helper()
	_, err := pql.Run(db, text, params)
	if err == nil {
		t.Fatalf("Run(%q) succeeded, want an error", shorten(text))
	}
	var e *engine.Error
	if !errors.As(err, &e) {
		t.Fatalf("Run(%q) returned an error of type %T (%v), want *engine.Error", shorten(text), err, err)
	}
	return e
}

// code runs a script that must be refused and returns the error code (Check.code in Java).
func code(t *testing.T, db *engine.DB, text string, params map[string]any) string {
	t.Helper()
	return failure(t, db, text, params).Code
}

// dig walks into the maps of a result: an *engine.OrderedMap, a map[string]any or a
// map[string]int at every step.
func dig(t *testing.T, v any, keys ...string) any {
	t.Helper()
	for _, k := range keys {
		switch m := v.(type) {
		case *engine.OrderedMap:
			if !m.Has(k) {
				t.Fatalf("no key %q in %v", k, m.Keys())
			}
			v = m.Get(k)
		case map[string]any:
			if _, ok := m[k]; !ok {
				t.Fatalf("no key %q in %v", k, m)
			}
			v = m[k]
		case map[string]int:
			if _, ok := m[k]; !ok {
				t.Fatalf("no key %q in %v", k, m)
			}
			v = m[k]
		default:
			t.Fatalf("cannot look up %q in a %T", k, v)
		}
	}
	return v
}

// num reads a number of a result, whatever numeric type it has.
func asFloat(t *testing.T, v any) float64 {
	t.Helper()
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case int32:
		return float64(n)
	}
	t.Fatalf("%v (%T) is not a number", v, v)
	return 0
}

func same(t *testing.T, want, got any, what ...any) {
	t.Helper()
	if !reflect.DeepEqual(want, got) {
		t.Errorf("%sgot %v (%T), want %v (%T)", fmt.Sprintln(what...), got, got, want, want)
	}
}

func TestRunsTheDesignDocumentScriptEndToEnd(t *testing.T) {
	db := demoDB(t)
	if demo.Script != demoScript {
		t.Fatal("the script of the parser tests is not the script of the demo")
	}
	r := run(t, db, demo.Script, map[string]any{"approved_input": map[string]any{"EQ-X": 110.0}})
	eq(t, 8, len(r))
	same(t, 8, r[0].Get("value"))
	eq(t, "model_connectivity_only", r[0].Str("guarantee"))
	eq(t, 190.0, r[1].Num("value"))
	eq(t, "V1", r[1].Str("snapshot"))
	eq(t, "L/min", r[1].Str("unit"))
	eq(t, "complete", r[1].Str("quality"))
	eq(t, "valid", r[1].Str("status"))
	eq(t, "valid", r[4].Str("status"))
	eq(t, 200.0, r[5].Num("value"))
	eq(t, "virtual", r[5].Str("inputs"))
	eq(t, 10.0, asFloat(t, dig(t, r[6].Detail(), "zoneDemand", "zone_A", "delta")))
	ex := r[7].Detail()
	same(t, "estimated", dig(t, ex, "blockReads", "kind"))
	same(t, "measured_nanos", dig(t, ex, "rebuildCost", "kind"))
	same(t, "zone_sum_cache", ex.Get("cacheScope"))
	if ex.Has("llcMisses") {
		t.Error("a value that was not measured must be left out, not invented")
	}
	if r[7].Stale() {
		t.Error("the last result is stale")
	}
	// Production state was never changed by the script.
	eq(t, 190.0, first(t, db, "SELECT AGG_ZONE('zone_A','cooling_demand')").Num("value"))
}

func TestExecutesEveryStatementKindAndReportsExecutionErrors(t *testing.T) {
	db := demoDB(t)
	same(t, true, first(t, db, "SELECT CONNECTED('EQ-X','EQ-P')").Get("value"))
	eq(t, "NOT_A_TREE", code(t, db, "SELECT SUBTREE_SUM('BRANCH-A')", nil))
	eq(t, "NOT_A_TREE", code(t, db, "EXPLAIN LOCALITY SUBTREE_SUM('BRANCH-A')", nil))
	// Upstream of EQ-X: its feed link against the flow, then the undirected mains and loop.
	up := first(t, db, "TRACE CONNECTIONS FROM ASSET 'EQ-X' DIRECTION upstream")
	same(t, []string{"BRANCH-A", "BRANCH-B", "EQ-X", "PCW-SUPPLY"}, up.Detail().Get("assets"))
	// Downstream of EQ-X there is nothing: its only link points at it.
	same(t, 1, first(t, db, "TRACE CONNECTIONS FROM ASSET 'EQ-X' DIRECTION downstream").Get("value"))
	r := run(t, db, "FORK SCENARIO 'a' FROM LATEST; FORK SCENARIO 'b' FROM VERSION 1; PATCH SCENARIO 'a' SET demand('EQ-X') = 1, link('A-Y') = CLOSED, temperature('EQ-Z') = :t; SELECT AGG_ZONE('zone_A','demand') IN ALL SCENARIOS; TRACE CONNECTIONS FROM 'EQ-Y' IN SCENARIO 'a'; SOLVE LATEST USING validated_model; COMPARE SCENARIO 'a' WITH SCENARIO 'b'; SHOW SCENARIOS; SHOW VERSIONS; SHOW SNAPSHOT; SHOW LAYOUT; EXPLAIN LOCALITY TRACE CONNECTIONS FROM 'zone_A'; DROP SCENARIO 'b'",
		map[string]any{"t": 31.5})
	eq(t, 13, len(r))
	all := r[3].Get("value")
	eq(t, 91.0, asFloat(t, dig(t, all, "a", "value")))
	eq(t, 190.0, asFloat(t, dig(t, all, "b", "value")))
	same(t, 1, r[4].Get("value"))
	eq(t, "valid", r[5].Str("status"))
	eq(t, 2, len(r[7].Get("value").([]any)))
	same(t, "dfs", r[10].Detail().Get("policy"))
	if !r[11].Detail().Has("edgeCut") {
		t.Error("the explained trace has no edgeCut")
	}
	eq(t, "UNKNOWN_SCENARIO", code(t, db, "DROP SCENARIO 'b'", nil))
	eq(t, "MISSING_PARAMETER", code(t, db, "PATCH SCENARIO 'a' SET demand = :nope", map[string]any{}))
	eq(t, "MISSING_PARAMETER", code(t, db, "PATCH SCENARIO 'a' SET demand = :nope", nil))
	eq(t, "BAD_PARAMETER", code(t, db, "PATCH SCENARIO 'a' SET demand = :p", map[string]any{"p": 5}))
	eq(t, "BAD_PARAMETER", code(t, db, "PATCH SCENARIO 'a' SET demand = :p", map[string]any{"p": map[string]any{"EQ-X": "much"}}))
	eq(t, "BAD_PARAMETER", code(t, db, "PATCH SCENARIO 'a' SET demand('EQ-X') = :p", map[string]any{"p": "much"}))
	eq(t, "UNKNOWN_FIELD", code(t, db, "PATCH SCENARIO 'a' SET flux('EQ-X') = 1", nil))
	eq(t, "UNKNOWN_MODEL", code(t, db, "SOLVE SCENARIO 'a' USING crystal_ball", nil))
	eq(t, "UNSUPPORTED", code(t, db, "SELECT SUBTREE_SUM('EQ-X') IN SCENARIO 'a'", nil))
	eq(t, "UNSUPPORTED", code(t, db, "SELECT SUBTREE_SUM('EQ-X', 'pressure')", nil))
	eq(t, "UNSUPPORTED", code(t, db, "SELECT CONNECTED('EQ-X','EQ-Y') IN SCENARIO 'a'", nil))
	eq(t, "VERSION_NOT_RETAINED", code(t, db, "SELECT AGG_ZONE('zone_A','demand') AT VERSION 55", nil))
	// A script stops at its first failing statement; earlier statements have taken effect.
	eq(t, "UNKNOWN_ZONE", code(t, db, "FORK SCENARIO 'kept' FROM LATEST; SELECT AGG_ZONE('nowhere','demand'); FORK SCENARIO 'never' FROM LATEST", nil))
	same(t, []string{"a", "kept"}, scenarioNames(t, db))
}

// scenarioNames lists the scenarios as SHOW SCENARIOS does.
func scenarioNames(t *testing.T, db *engine.DB) []string {
	t.Helper()
	names := []string{}
	for _, entry := range first(t, db, "SHOW SCENARIOS").Get("value").([]any) {
		names = append(names, dig(t, entry, "name").(string))
	}
	return names
}

// The messages and statuses of the refusals the executor makes itself are those of the Java
// version.
func TestTheRefusalsOfTheExecutorSayWhatJavaSaid(t *testing.T) {
	db := demoDB(t)
	run(t, db, "FORK SCENARIO 'a' FROM LATEST", nil)
	for _, c := range []struct {
		text    string
		params  map[string]any
		status  int
		code    string
		message string
	}{
		{"PATCH SCENARIO 'a' SET demand = :nope", nil, 400, "MISSING_PARAMETER", "no value given for parameter :nope"},
		{"PATCH SCENARIO 'a' SET demand = :p", map[string]any{"p": nil}, 400, "MISSING_PARAMETER", "no value given for parameter :p"},
		{"PATCH SCENARIO 'a' SET demand('EQ-X') = :p", map[string]any{"p": "much"}, 400, "BAD_PARAMETER", "parameter :p must be a number"},
		{"PATCH SCENARIO 'a' SET demand('EQ-X') = :p", map[string]any{"p": map[string]any{"EQ-X": 1}}, 400, "BAD_PARAMETER", "parameter :p must be a number"},
		{"PATCH SCENARIO 'a' SET demand('EQ-X') = :p", map[string]any{"p": true}, 400, "BAD_PARAMETER", "parameter :p must be a number"},
		{"PATCH SCENARIO 'a' SET demand = :p", map[string]any{"p": 5}, 400, "BAD_PARAMETER", "parameter :p must be an object of asset id to number"},
		{"PATCH SCENARIO 'a' SET demand = :p", map[string]any{"p": map[string]any{}}, 400, "BAD_PARAMETER", "parameter :p must be an object of asset id to number"},
		{"PATCH SCENARIO 'a' SET demand = :p", map[string]any{"p": []any{1}}, 400, "BAD_PARAMETER", "parameter :p must be an object of asset id to number"},
		{"PATCH SCENARIO 'a' SET demand = :p", map[string]any{"p": map[string]any{"EQ-X": "much"}}, 400, "BAD_PARAMETER", "parameter :p must map asset ids to numbers"},
		{"PATCH SCENARIO 'a' SET demand = :p", map[string]any{"p": map[string]any{"EQ-X": nil}}, 400, "BAD_PARAMETER", "parameter :p must map asset ids to numbers"},
		{"PATCH SCENARIO 'a' SET flux('EQ-X') = 1", nil, 400, "UNKNOWN_FIELD", "unknown field 'flux'"},
		// The field is checked before the parameter, and both before the scenario.
		{"PATCH SCENARIO 'nobody' SET flux = :nope", nil, 400, "UNKNOWN_FIELD", "unknown field 'flux'"},
		{"PATCH SCENARIO 'nobody' SET demand = :nope", nil, 400, "MISSING_PARAMETER", "no value given for parameter :nope"},
		{"PATCH SCENARIO 'nobody' SET demand('EQ-X') = 1", nil, 404, "UNKNOWN_SCENARIO", "no scenario 'nobody'"},
		{"SELECT SUBTREE_SUM('EQ-X') IN SCENARIO 'a'", nil, 400, "UNSUPPORTED", "SUBTREE_SUM runs on a committed version"},
		{"SELECT SUBTREE_SUM('EQ-X') IN ALL SCENARIOS", nil, 400, "UNSUPPORTED", "SUBTREE_SUM runs on a committed version"},
		{"SELECT SUBTREE_SUM('EQ-X', 'pressure')", nil, 400, "UNSUPPORTED", "SUBTREE_SUM sums the additive field cooling_demand only"},
		{"SELECT SUBTREE_SUM('EQ-X', 'flux')", nil, 400, "UNKNOWN_FIELD", "unknown field 'flux'"},
		{"SELECT SUBTREE_SUM('EQ-X', '')", nil, 400, "UNKNOWN_FIELD", "unknown field ''"},
		{"SELECT CONNECTED('EQ-X','EQ-Y') IN SCENARIO 'a'", nil, 400, "UNSUPPORTED", "CONNECTED runs on a committed version; use TRACE in a scenario"},
		{"SELECT CONNECTED('EQ-X','EQ-Y') IN ALL SCENARIOS", nil, 400, "UNSUPPORTED", "CONNECTED runs on a committed version; use TRACE in a scenario"},
		{"SELECT AGG_ZONE('zone_A','avg_pressure') IN ALL SCENARIOS", nil, 400, "UNSUPPORTED", "IN ALL SCENARIOS supports the demand metric only"},
		{"TRACE CONNECTIONS FROM 'EQ-X' DIRECTION Sideways", nil, 400, "BAD_DIRECTION", "unknown direction 'Sideways'"},
		{"TRACE CONNECTIONS FROM 'EQ-X' DIRECTION Sideways IN SCENARIO 'a'", nil, 400, "BAD_DIRECTION", "unknown direction 'Sideways'"},
		{"EXPLAIN LOCALITY TRACE CONNECTIONS FROM 'EQ-X' DIRECTION Sideways", nil, 400, "BAD_DIRECTION", "unknown direction 'Sideways'"},
	} {
		e := failure(t, db, c.text, c.params)
		if e.Status != c.status || e.Code != c.code || e.Message != c.message {
			t.Errorf("%s:\n got %d %s %q\nwant %d %s %q", c.text, e.Status, e.Code, e.Message, c.status, c.code, c.message)
		}
	}
	// The subtree sum takes the name of the demand field in each of its spellings.
	for _, name := range []string{"demand", "cooling_demand", "VIRTUAL_DEMAND"} {
		eq(t, "NOT_A_TREE", code(t, db, "SELECT SUBTREE_SUM('BRANCH-A', '"+name+"')", nil))
	}
	// A direction is taken in any letter case and reported in lower case.
	eq(t, "upstream", first(t, db, "TRACE CONNECTIONS FROM ZONE 'zone_A' DIRECTION UpStream").Str("direction"))
	eq(t, "any", first(t, db, "TRACE CONNECTIONS FROM zone 'zone_A'").Str("direction"))
	eq(t, "downstream", first(t, db, "TRACE CONNECTIONS FROM ASSET 'EQ-X' DIRECTION DOWNSTREAM IN SCENARIO 'a'").Str("direction"))
	// ZONE and ASSET say which of the two a name stands for.
	eq(t, "UNKNOWN_ZONE", code(t, db, "TRACE CONNECTIONS FROM ZONE 'EQ-X'", nil))
	eq(t, "UNKNOWN_ASSET", code(t, db, "TRACE CONNECTIONS FROM ASSET 'zone_A'", nil))
	eq(t, "UNKNOWN_ASSET", code(t, db, "EXPLAIN LOCALITY TRACE CONNECTIONS FROM ASSET 'zone_A'", nil))
	same(t, 3, first(t, db, "TRACE CONNECTIONS FROM ZONE 'zone_A' DIRECTION DOWNSTREAM").Get("value"))
}

// A name that was written, but empty, is a name: it is looked up and not found. It never
// stands for "not given", which the engine would answer with a default (the base of a
// comparison, the built-in model, the latest version).
func TestAnEmptyNameIsANameAndNotADefault(t *testing.T) {
	db := demoDB(t)
	run(t, db, "FORK SCENARIO 'a' FROM LATEST", nil)
	for _, c := range []struct {
		text    string
		status  int
		code    string
		message string
	}{
		{"COMPARE SCENARIO 'a' WITH SCENARIO ''", 404, "UNKNOWN_SCENARIO", "no scenario ''"},
		// The first scenario is looked up first.
		{"COMPARE SCENARIO 'nobody' WITH SCENARIO ''", 404, "UNKNOWN_SCENARIO", "no scenario 'nobody'"},
		{"COMPARE SCENARIO '' WITH SCENARIO ''", 404, "UNKNOWN_SCENARIO", "no scenario ''"},
		{"COMPARE SCENARIO '' WITH BASE", 404, "UNKNOWN_SCENARIO", "no scenario ''"},
		{"COMPARE SCENARIO 'a' WITH SCENARIO 'nobody'", 404, "UNKNOWN_SCENARIO", "no scenario 'nobody'"},
		{"SOLVE LATEST USING ''", 400, "UNKNOWN_MODEL", "no model '' is registered"},
		{"SOLVE VERSION 1 USING ''", 400, "UNKNOWN_MODEL", "no model '' is registered"},
		{"SOLVE SCENARIO 'a' USING ''", 400, "UNKNOWN_MODEL", "no model '' is registered"},
		// The model is checked before the scenario.
		{"SOLVE SCENARIO 'nobody' USING ''", 400, "UNKNOWN_MODEL", "no model '' is registered"},
		{"SOLVE SCENARIO 'nobody' USING epanet", 400, "UNKNOWN_MODEL", "no model 'epanet' is registered"},
		{"SOLVE SCENARIO '' USING validated_model", 404, "UNKNOWN_SCENARIO", "no scenario ''"},
		{"SELECT AGG_ZONE('zone_A', '')", 400, "UNKNOWN_METRIC", "unknown metric ''"},
		{"SELECT AGG_ZONE('zone_A', '') IN SCENARIO 'a'", 400, "UNKNOWN_METRIC", "unknown metric ''"},
		{"SELECT AGG_ZONE('zone_A', '') IN ALL SCENARIOS", 400, "UNKNOWN_METRIC", "unknown metric ''"},
		{"EXPLAIN LOCALITY AGG_ZONE('zone_A', '')", 400, "UNKNOWN_METRIC", "unknown metric ''"},
		// The metric is checked before the zone and the scenario.
		{"SELECT AGG_ZONE('nowhere', '') IN SCENARIO 'nobody'", 400, "UNKNOWN_METRIC", "unknown metric ''"},
		{"SELECT AGG_ZONE('zone_A', 'demand') IN SCENARIO ''", 404, "UNKNOWN_SCENARIO", "no scenario ''"},
		{"TRACE CONNECTIONS FROM 'zone_A' IN SCENARIO ''", 404, "UNKNOWN_SCENARIO", "no scenario ''"},
		{"SELECT SUBTREE_SUM('EQ-X') IN SCENARIO ''", 400, "UNSUPPORTED", "SUBTREE_SUM runs on a committed version"},
		{"SELECT CONNECTED('EQ-X','EQ-Y') IN SCENARIO ''", 400, "UNSUPPORTED", "CONNECTED runs on a committed version; use TRACE in a scenario"},
		{"FORK SCENARIO '' FROM LATEST", 400, "BAD_SCENARIO_NAME", "scenario name must have 1 to 128 characters"},
		{"PATCH SCENARIO '' SET demand('EQ-X') = 1", 404, "UNKNOWN_SCENARIO", "no scenario ''"},
		{"DROP SCENARIO ''", 404, "UNKNOWN_SCENARIO", "no scenario ''"},
		{"SELECT AGG_ZONE('', 'demand')", 404, "UNKNOWN_ZONE", "no zone '' in T1"},
		{"TRACE CONNECTIONS FROM ''", 404, "UNKNOWN_ASSET", "no asset '' in T1"},
		{"SELECT CONNECTED('', 'EQ-X')", 404, "UNKNOWN_ASSET", "no asset '' in T1"},
		{"PATCH SCENARIO 'a' SET demand('') = 1", 404, "UNKNOWN_ASSET", "no asset '' in T1"},
		{"PATCH SCENARIO 'a' SET link('') = OPEN", 404, "UNKNOWN_LINK", "no link '' in T1"},
	} {
		st := one(t, c.text)
		_, err := pql.Execute(db, st, nil)
		var e *engine.Error
		if !errors.As(err, &e) {
			t.Errorf("%s: got %v, want %d %s", c.text, err, c.status, c.code)
			continue
		}
		if e.Status != c.status || e.Code != c.code || e.Message != c.message {
			t.Errorf("%s:\n got %d %s %q\nwant %d %s %q", c.text, e.Status, e.Code, e.Message, c.status, c.code, c.message)
		}
	}
	// A parameter object with the empty asset id names an asset, too.
	e := failure(t, db, "PATCH SCENARIO 'a' SET demand = :p", map[string]any{"p": map[string]any{"": 1}})
	eq(t, "UNKNOWN_ASSET", e.Code)
	// Nothing above changed the scenario or made another.
	same(t, []string{"a"}, scenarioNames(t, db))
	same(t, 0, dig(t, first(t, db, "SHOW SCENARIOS").Get("value").([]any)[0], "patches"))
	// What was not written at all still stands for the default.
	eq(t, "base", first(t, db, "COMPARE SCENARIO 'a' WITH BASE").Str("with"))
}

// Parameters arrive from a JSON request, read with json.Decoder.UseNumber: numbers are
// json.Number there. Numbers of the Go types are taken as well.
func TestParametersAreTakenAsAJSONDecoderDeliversThem(t *testing.T) {
	db := demoDB(t)
	dec := json.NewDecoder(strings.NewReader(`{"approved_input": {"EQ-X": 110, "EQ-Z": 45.5}, "t": 31.5, "big": 1e999, "code": 7}`))
	dec.UseNumber()
	var params map[string]any
	if err := dec.Decode(&params); err != nil {
		t.Fatal(err)
	}
	r := run(t, db, "FORK SCENARIO 'p' FROM LATEST; PATCH SCENARIO 'p' SET virtual_demand = :approved_input, temperature('EQ-Z') = :t, status('EQ-Y') = :code; SELECT AGG_ZONE('zone_A','cooling_demand') IN SCENARIO 'p'; SELECT AGG_ZONE('zone_A','max_temperature') IN SCENARIO 'p'", params)
	eq(t, 205.5, r[2].Num("value"))
	eq(t, 31.5, r[3].Num("value"))
	// A number no float64 can hold is a number, and not a value the engine takes.
	e := failure(t, db, "PATCH SCENARIO 'p' SET demand('EQ-X') = :big", params)
	eq(t, "BAD_PATCH", e.Code)
	eq(t, "BAD_PARAMETER", code(t, db, "PATCH SCENARIO 'p' SET demand('EQ-X') = :n", map[string]any{"n": json.Number("many")}))
	// The Go number types.
	for i, n := range []any{7, int8(7), int16(7), int32(7), int64(7), uint(7), uint8(7), uint16(7), uint32(7), uint64(7), float32(7), 7.0, json.Number("7"), json.Number("7.0"), json.Number("0.7e1")} {
		name := "n" + strconv.Itoa(i)
		r := run(t, db, "FORK SCENARIO '"+name+"' FROM LATEST; PATCH SCENARIO '"+name+"' SET demand('EQ-X') = :n, demand = :m; SELECT AGG_ZONE('zone_A','demand') IN SCENARIO '"+name+"'",
			map[string]any{"n": n, "m": map[string]any{"EQ-Y": n}})
		if got := r[2].Num("value"); got != 7+7+40 {
			t.Errorf("a parameter of type %T gave the sum %v", n, got)
		}
	}
	// A patch is atomic: one bad entry of a parameter object, and nothing of it is applied.
	before := first(t, db, "SELECT AGG_ZONE('zone_A','demand') IN SCENARIO 'p'").Num("value")
	eq(t, "UNKNOWN_ASSET", code(t, db, "PATCH SCENARIO 'p' SET demand = :m", map[string]any{"m": map[string]any{"EQ-X": 1, "nobody": 2}}))
	eq(t, "BAD_PARAMETER", code(t, db, "PATCH SCENARIO 'p' SET demand('EQ-X') = 1, demand = :m", map[string]any{"m": map[string]any{"EQ-Y": "x"}}))
	eq(t, before, first(t, db, "SELECT AGG_ZONE('zone_A','demand') IN SCENARIO 'p'").Num("value"))
	// The same parameter may be used twice; the parameters are not changed.
	run(t, db, "PATCH SCENARIO 'p' SET demand('EQ-X') = :t, demand('EQ-Y') = :t", params)
	eq(t, 31.5+31.5+45.5, first(t, db, "SELECT AGG_ZONE('zone_A','demand') IN SCENARIO 'p'").Num("value"))
	same(t, json.Number("31.5"), params["t"])
}

// A statement that was not made by the parser is refused, not run into a panic.
func TestStatementsBuiltByHandAreRefusedNotRunIntoAPanic(t *testing.T) {
	db := demoDB(t)
	run(t, db, "FORK SCENARIO 'a' FROM LATEST", nil)
	open := true
	for i, st := range []*pql.Statement{
		nil,
		{},
		{Kind: pql.Kind(99)},
		{Kind: pql.KindExplain},
		{Kind: pql.KindExplain, Inner: &pql.Statement{}},
		{Kind: pql.KindPatch, Scenario: "a", HasScenario: true},
		{Kind: pql.KindPatch, Scenario: "a", HasScenario: true, Assigns: []pql.Assign{{Field: "demand", Asset: "EQ-X", HasAsset: true}}},
		{Kind: pql.KindPatch, Scenario: "a", HasScenario: true, Assigns: []pql.Assign{{Field: "demand"}}},
		{Kind: pql.KindPatch, Scenario: "a", HasScenario: true, Assigns: []pql.Assign{{Open: &open}}},
		{Kind: pql.KindAggZone},
		{Kind: pql.KindAggZone, A: "zone_A"},
		{Kind: pql.KindTrace, A: "zone_A", StartKind: "planet"},
		{Kind: pql.KindExplain, Inner: &pql.Statement{Kind: pql.KindTrace, A: "zone_A", StartKind: "planet"}},
		{Kind: pql.KindTrace},
		{Kind: pql.KindSubtreeSum},
		{Kind: pql.KindConnected},
		{Kind: pql.KindFork},
		{Kind: pql.KindSolveScenario},
		{Kind: pql.KindSolveVersion},
		{Kind: pql.KindCompare},
		{Kind: pql.KindDrop},
	} {
		_, err := pql.Execute(db, st, nil)
		var e *engine.Error
		if !errors.As(err, &e) {
			t.Errorf("statement %d: got %v, want a refusal", i, err)
		}
	}
	// A metric that is not given at all is missing, as it was in Java.
	_, err := pql.Execute(db, &pql.Statement{Kind: pql.KindAggZone, A: "zone_A"}, nil)
	eq(t, "metric is missing", err.Error())
	// SHOW with a word the parser would not let through shows the layout, as in Java.
	r, err := pql.Execute(db, &pql.Statement{Kind: pql.KindShow, Show: "TABLES"}, nil)
	if err != nil || r.Str("op") != "SHOW_LAYOUT" {
		t.Errorf("SHOW of an unknown word: %v, %v", r, err)
	}
	// The parser gives the start kind in lower case; the engine takes the word in any case.
	r, err = pql.Execute(db, &pql.Statement{Kind: pql.KindTrace, A: "zone_A", StartKind: "ZONE"}, nil)
	if err != nil || r.Get("value") != any(8) {
		t.Errorf("a trace from a ZONE: %v, %v", r, err)
	}
	// A scenario named without the flag is still a scenario.
	r, err = pql.Execute(db, &pql.Statement{Kind: pql.KindAggZone, A: "zone_A", B: "demand", HasB: true, Scenario: "a"}, nil)
	if err != nil || r.Str("inputs") != "virtual" {
		t.Errorf("a scenario without HasScenario: %v, %v", r, err)
	}
	if _, err := pql.Execute(nil, one(t, "SHOW LAYOUT"), nil); err == nil {
		t.Error("a statement ran without a database")
	}
	if _, err := pql.Run(nil, "SHOW LAYOUT", nil); err == nil {
		t.Error("a script ran without a database")
	}
}

// Run returns what the statements before the failing one returned.
func TestRunReturnsTheResultsOfTheStatementsThatCompleted(t *testing.T) {
	db := demoDB(t)
	rs, err := pql.Run(db, "SHOW LAYOUT; FORK SCENARIO 'kept' FROM LATEST; SELECT AGG_ZONE('nowhere','demand'); FORK SCENARIO 'never' FROM LATEST", nil)
	if err == nil || len(rs) != 2 {
		t.Fatalf("got %d results and %v", len(rs), err)
	}
	eq(t, "SHOW_LAYOUT", rs[0].Str("op"))
	eq(t, "FORK_SCENARIO", rs[1].Str("op"))
	// A text that does not parse runs nothing at all.
	rs, err = pql.Run(db, "FORK SCENARIO 'early' FROM LATEST; SELEKT", nil)
	if err == nil || rs != nil {
		t.Fatalf("got %d results and %v", len(rs), err)
	}
	same(t, []string{"kept"}, scenarioNames(t, db))
}

// ---------------------------------------------------- ModelRegressionTest ---

func TestTheDocumentedModelNamesCanBeWrittenAndResultsSayWhatTheyAre(t *testing.T) {
	db := demoDB(t)
	eq(t, "linear-network-v1", first(t, db, "SOLVE LATEST USING validated_model").Str("modelVersion"))
	eq(t, "valid", first(t, db, "SOLVE LATEST USING 'linear-network-v1'").Str("status"))
	eq(t, "valid", first(t, db, "SOLVE LATEST USING linear_network_v1").Str("status"))
	eq(t, "UNKNOWN_MODEL", code(t, db, "SOLVE LATEST USING 'epanet'", nil))
	rs := run(t, db, "FORK SCENARIO 'p' FROM LATEST; SOLVE SCENARIO 'p' USING 'linear-network-v1'; TRACE CONNECTIONS FROM 'EQ-X' DIRECTION UPSTREAM IN SCENARIO 'p'", nil)[1:3]
	eq(t, "model", rs[0].Str("inputs"))
	eq(t, "virtual", rs[0].Str("basis"))
	eq(t, "upstream", rs[1].Str("direction"))
}

func TestAnUnknownZoneInAllScenariosIsAnError(t *testing.T) {
	db := demoDB(t)
	eq(t, "UNKNOWN_ZONE", code(t, db, "SELECT AGG_ZONE('no_such_zone','demand') IN ALL SCENARIOS", nil))
	run(t, db, "FORK SCENARIO 'plan' FROM LATEST", nil)
	e := failure(t, db, "SELECT AGG_ZONE('no_such_zone','demand') IN ALL SCENARIOS", nil)
	eq(t, "UNKNOWN_ZONE", e.Code)
	eq(t, 404, e.Status)
	fresh := first(t, db, "SELECT AGG_ZONE('zone_A','demand') IN ALL SCENARIOS")
	same(t, false, dig(t, fresh.Get("value"), "plan", "stale"))
	same(t, "T1", dig(t, fresh.Get("value"), "plan", "topology"))
	same(t, "V1/T1", fresh.Get("latest"))
}

func TestAPatchTheModelWouldIgnoreIsRefused(t *testing.T) {
	db := demoDB(t)
	run(t, db, "FORK SCENARIO 's' FROM LATEST", nil)
	e := failure(t, db, "PATCH SCENARIO 's' SET demand('PCW-SUPPLY') = 55", nil)
	eq(t, "BAD_PATCH", e.Code)
	eq(t, "'PCW-SUPPLY' is a supply and has no demand", e.Message)
	// Other fields of a supply may be set.
	run(t, db, "PATCH SCENARIO 's' SET pressure('PCW-SUPPLY') = 400", nil)
}

// ------------------------------------------------------------ random text ---

// scale is how much larger the randomised tests run than by default (PLANTFLOW_SCALE).
func scale() int {
	n, err := strconv.Atoi(os.Getenv("PLANTFLOW_SCALE"))
	if err != nil || n < 1 {
		return 1
	}
	return n
}

// runParams are the parameters the random and the fuzzed statements run with.
func runParams() map[string]any {
	return map[string]any{
		"p":              map[string]any{"EQ-X": json.Number("12"), "EQ-Y": 3.5},
		"approved_input": map[string]any{"EQ-X": json.Number("110")},
		"t":              json.Number("31.5"),
		"st":             json.Number("3"),
		"temps":          map[string]any{"EQ-Z": json.Number("20.5")},
		"bad":            "text",
		"none":           nil,
	}
}

// mustRefuseOrRun runs a text and requires that every error is an *engine.Error with a status
// and a code. It reports whether the text ran without an error.
func mustRefuseOrRun(t testing.TB, db *engine.DB, text string, params map[string]any) bool {
	t.Helper()
	rs, err := pql.Run(db, text, params)
	if err == nil {
		if len(rs) == 0 {
			t.Fatalf("Run(%q) returned neither a result nor an error", text)
		}
		for i, r := range rs {
			if r == nil || r.Str("op") == "" {
				t.Fatalf("Run(%q): result %d has no op", text, i)
			}
			if _, err := json.Marshal(r); err != nil {
				t.Fatalf("Run(%q): result %d cannot be written: %v", text, i, err)
			}
		}
		return true
	}
	var e *engine.Error
	if !errors.As(err, &e) {
		t.Fatalf("Run(%q) returned an error of type %T: %v", text, err, err)
	}
	if e.Status < 400 || e.Status == 500 || e.Code == "" || e.Message == "" {
		t.Fatalf("Run(%q) returned status %d, code %q, message %q", text, e.Status, e.Code, e.Message)
	}
	return false
}

// The executing form of randomTextNeverEscapesAsAnythingButASyntaxError: the generated texts
// are run against the demo database. Whatever they hold, nothing panics and every error is a
// refusal with a status and a code.
func TestRandomTextRunsOrIsRefusedAndNeverEscapesAsAnythingElse(t *testing.T) {
	db := demoDB(t)
	r := rand.New(rand.NewSource(91))
	words := []string{"SELECT", "TRACE", "CONNECTIONS", "FROM", "AGG_ZONE", "SUBTREE_SUM", "CONNECTED", "FORK", "PATCH", "SCENARIO", "SET", "SOLVE", "USING", "VERSION", "AS", "OF", "AT", "IN", "ALL", "SCENARIOS", "LATEST", "COMPARE", "WITH", "BASE", "DROP", "EXPLAIN", "LOCALITY", "SHOW", "LAYOUT", "DIRECTION", "ANY", "link", "demand", "OPEN", "CLOSED", "'z'", "'a'", "'it''s'", "(", ")", ",", "=", ";", ":p", "12", "-3.5", "1e9", "--x\n", "'", "@", "é", "9999999999999999999999",
		// Names of the demo model, so that statements find something to run on.
		"'zone_A'", "'zone_B'", "'EQ-X'", "'EQ-Y'", "'A-Y'", "'PCW-SUPPLY'", "'demand'", "'avg_temperature'", "''", "1", "0", "validated_model", "ZONE", "ASSET", "UPSTREAM", "DOWNSTREAM", "SNAPSHOT", "VERSIONS", "temperature", "status", ":t", ":temps", ":bad", ":none", ":missing", "1e999"}
	valid := []string{
		"SELECT AGG_ZONE ( 'z' , 'demand' ) AT VERSION 12 ;",
		"TRACE CONNECTIONS FROM ZONE 'z' DIRECTION ANY AS OF VERSION 3",
		"PATCH SCENARIO 'a' SET demand ( 'a' ) = 12 , link ( 'a' ) = OPEN , demand = :p",
		"FORK SCENARIO 'a' FROM LATEST ; SOLVE SCENARIO 'a' USING m ; COMPARE SCENARIO 'a' WITH BASE",
		"EXPLAIN LOCALITY SELECT SUBTREE_SUM ( 'a' ) ; SHOW LAYOUT ; DROP SCENARIO 'a'",
		// Single statements on the names of the demo model: each text has a chance to reach
		// the engine, and scenarios come and go between the texts.
		"SELECT AGG_ZONE ( 'zone_A' , 'demand' ) AT VERSION 1 ;",
		"SELECT AGG_ZONE ( 'zone_A' , 'avg_temperature' ) IN SCENARIO 'a'",
		"SELECT AGG_ZONE ( 'zone_B' , 'demand' ) IN ALL SCENARIOS",
		"TRACE CONNECTIONS FROM ZONE 'zone_A' DIRECTION ANY AS OF VERSION 1",
		"TRACE CONNECTIONS FROM ASSET 'EQ-X' DIRECTION UPSTREAM IN SCENARIO 'a'",
		"PATCH SCENARIO 'a' SET demand ( 'EQ-X' ) = 12 , link ( 'A-Y' ) = CLOSED , demand = :p , temperature ( 'EQ-Y' ) = :t",
		"PATCH SCENARIO 'z' SET temperature = :temps , status ( 'EQ-X' ) = :st",
		"PATCH SCENARIO 'a' SET demand = :missing",
		"PATCH SCENARIO 'a' SET demand ( 'EQ-X' ) = :bad , demand = :t",
		"FORK SCENARIO 'a' FROM LATEST",
		"FORK SCENARIO 'z' FROM VERSION 1",
		"SOLVE SCENARIO 'a' USING validated_model",
		"SOLVE SCENARIO 'z' USING 'linear-network-v1'",
		"COMPARE SCENARIO 'a' WITH BASE",
		"COMPARE SCENARIO 'a' WITH SCENARIO 'z'",
		"DROP SCENARIO 'a'",
		"DROP SCENARIO 'z'",
		"EXPLAIN LOCALITY AGG_ZONE ( 'zone_A' , 'demand' )",
		"EXPLAIN LOCALITY TRACE CONNECTIONS FROM 'EQ-X' DIRECTION DOWNSTREAM",
		"SELECT CONNECTED ( 'EQ-X' , 'EQ-Y' ) AT VERSION 1",
		"SELECT SUBTREE_SUM ( 'EQ-X' )",
		"SOLVE LATEST USING validated_model",
		"SOLVE VERSION 1 USING linear_network_v1",
		"SHOW SCENARIOS ; SHOW SNAPSHOT ; SHOW VERSIONS ; SHOW LAYOUT",
	}
	params := runParams()
	n := 60_000 * scale()
	ran := 0
	refusals := map[string]int{}
	for i := 0; i < n; i++ {
		var sb strings.Builder
		if i%2 == 0 {
			for k := 1 + r.Intn(9); k > 0; k-- {
				sb.WriteString(words[r.Intn(len(words))])
				if r.Intn(6) != 0 {
					sb.WriteString(" ")
				}
			}
		} else {
			// A valid statement with a few tokens dropped, replaced or inserted.
			for _, tok := range strings.Split(valid[r.Intn(len(valid))], " ") {
				what := r.Intn(14)
				if i%4 == 1 {
					// Every second of these texts is left nearly whole, so that statements run.
					what = 3 + r.Intn(100)
				}
				if what == 0 {
					continue
				}
				if what == 1 {
					sb.WriteString(words[r.Intn(len(words))])
				} else {
					sb.WriteString(tok)
				}
				sb.WriteString(" ")
				if what == 2 {
					sb.WriteString(words[r.Intn(len(words))] + " ")
				}
			}
		}
		text := sb.String()
		func() {
			defer func() {
				if p := recover(); p != nil {
					t.Fatalf("Run(%q) panicked: %v", text, p)
				}
			}()
			if mustRefuseOrRun(t, db, text, params) {
				ran++
			} else {
				_, err := pql.Run(db, text, params)
				var e *engine.Error
				if errors.As(err, &e) {
					refusals[e.Code]++
				}
			}
		}()
	}
	if ran < 1000*scale() {
		t.Errorf("the generator produced only %d texts that ran", ran)
	}
	// The texts reached the engine, not only the parser.
	for _, c := range []string{"SYNTAX_ERROR", "UNKNOWN_ZONE", "UNKNOWN_ASSET", "UNKNOWN_SCENARIO", "UNKNOWN_MODEL", "VERSION_NOT_RETAINED", "SCENARIO_EXISTS", "NOT_A_TREE", "MISSING_PARAMETER", "BAD_PARAMETER"} {
		if refusals[c] == 0 {
			t.Errorf("no generated text was refused with %s; the refusals were %v", c, refusals)
		}
	}
	// The database still answers, and for the data it was loaded with.
	eq(t, 190.0, first(t, db, "SELECT AGG_ZONE('zone_A','cooling_demand')").Num("value"))
}

// ------------------------------------------------------------------- fuzz ---

// fuzzDB is the database the fuzzed statements run against. It is replaced every so often,
// so that the scenarios the statements leave behind do not pile up.
var fuzzDB struct {
	sync.Mutex
	db   *engine.DB
	runs int
}

// withFuzzDB calls f with a small database, one caller at a time.
func withFuzzDB(t *testing.T, f func(db *engine.DB)) {
	fuzzDB.Lock()
	defer fuzzDB.Unlock()
	if fuzzDB.db == nil || fuzzDB.runs >= 2000 {
		if fuzzDB.db != nil {
			_ = fuzzDB.db.Close()
		}
		c := engine.NewConfig()
		c.BlockNodes = 8
		c.SyncWal = false
		c.VerifyEvery = 1
		c.MaxScenarios = 16
		// A model run of a fuzzed statement must not hold the fuzzer up.
		c.SolveTimeLimitMillis = 2000
		db, err := engine.Open(c)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		if err := demo.Load(db, demoT0); err != nil {
			t.Fatalf("load: %v", err)
		}
		fuzzDB.db, fuzzDB.runs = db, 0
	}
	fuzzDB.runs++
	f(fuzzDB.db)
}

// runSeeds are texts that execute, on top of the texts the parser is fuzzed from.
var runSeeds = []string{
	"SELECT AGG_ZONE('zone_A','cooling_demand') AT VERSION 1",
	"SELECT AGG_ZONE('zone_A','avg_temperature'); SELECT AGG_ZONE('zone_B','asset_count')",
	"FORK SCENARIO 'a' FROM LATEST; PATCH SCENARIO 'a' SET demand('EQ-X') = 1, link('A-Y') = CLOSED, temperature('EQ-Z') = :t; SELECT AGG_ZONE('zone_A','demand') IN ALL SCENARIOS; TRACE CONNECTIONS FROM 'EQ-Y' IN SCENARIO 'a'; SOLVE SCENARIO 'a' USING validated_model; COMPARE SCENARIO 'a' WITH BASE; DROP SCENARIO 'a'",
	"FORK SCENARIO 'a' FROM VERSION 1; FORK SCENARIO 'b' FROM LATEST; PATCH SCENARIO 'a' SET demand = :p, temperature = :temps, status('EQ-X') = :st; COMPARE SCENARIO 'a' WITH SCENARIO 'b'; SHOW SCENARIOS; DROP SCENARIO 'b'; DROP SCENARIO 'a'",
	"SOLVE LATEST USING validated_model; SOLVE VERSION 1 USING 'linear-network-v1'",
	"TRACE CONNECTIONS FROM ASSET 'EQ-X' DIRECTION upstream; TRACE CONNECTIONS FROM ZONE 'zone_A' DIRECTION downstream AS OF VERSION 1",
	"SELECT CONNECTED('EQ-X','EQ-P'); SELECT SUBTREE_SUM('BRANCH-A'); SELECT SUBTREE_SUM('EQ-X', 'pressure')",
	"EXPLAIN LOCALITY AGG_ZONE('zone_A','cooling_demand'); EXPLAIN LOCALITY TRACE CONNECTIONS FROM 'zone_A'; EXPLAIN LOCALITY SUBTREE_SUM('EQ-X')",
	"SHOW SNAPSHOT; SHOW VERSIONS; SHOW SCENARIOS; SHOW LAYOUT",
	"COMPARE SCENARIO 'a' WITH SCENARIO ''; SOLVE LATEST USING ''; SELECT AGG_ZONE('zone_A','')",
	"PATCH SCENARIO 'a' SET demand = :bad; PATCH SCENARIO 'a' SET demand = :none; PATCH SCENARIO 'a' SET demand('EQ-X') = :p",
	"PATCH SCENARIO 'a' SET demand('EQ-X') = 1e999, status('EQ-X') = 2.5, pressure('PCW-SUPPLY') = -1e300",
}

// FuzzRun runs any text against a small database. It checks that nothing panics, that every
// error is an *engine.Error with a status and a code, and that every result can be written.
func FuzzRun(f *testing.F) {
	for _, seed := range fuzzSeeds(f) {
		f.Add(seed)
	}
	for _, seed := range runSeeds {
		f.Add(seed)
	}
	params := runParams()
	f.Fuzz(func(t *testing.T, text string) {
		withFuzzDB(t, func(db *engine.DB) {
			mustRefuseOrRun(t, db, text, params)
		})
	})
}

// The seeds of FuzzRun, run as a test, with a count of what they reach.
func TestTheSeedsOfFuzzRunRunOrAreRefused(t *testing.T) {
	db := demoDB(t)
	params := runParams()
	ran := 0
	for _, seed := range append(fuzzSeeds(t), runSeeds...) {
		if mustRefuseOrRun(t, db, seed, params) {
			ran++
		}
	}
	if ran < 8 {
		t.Errorf("only %d seeds ran", ran)
	}
}
