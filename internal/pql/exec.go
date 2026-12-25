package pql

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/state"
)

// This file is the executing half of the query language: it turns a parsed statement into
// calls of the read side of the engine (engine.Queries).
//
// The parser tells "no name" apart from "the empty name" with the Has... fields of a
// statement, where the engine takes the empty string for "not given". Wherever the user wrote
// an explicitly empty name or word that the engine would read as "not given", the refusal the
// Java version gave is made here, so that an empty name never quietly stands for a default.

// field returns the state field with the given name.
func field(name string) (state.Field, error) {
	f, ok := state.ParseField(name)
	if !ok {
		return 0, engine.BadRequest("UNKNOWN_FIELD", "unknown field '"+name+"'")
	}
	return f, nil
}

// number returns a parameter value as a float64. It reports false for anything that is not a
// number.
//
// A parameter read from JSON with json.Decoder.UseNumber is a json.Number; the other numeric
// types are accepted for callers that build the parameters in Go. A json.Number too large for
// a float64 is given as an infinity, which the engine refuses as a value that is not finite.
func number(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		f, err := strconv.ParseFloat(string(n), 64)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			return 0, false
		}
		return f, true
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	case int16:
		return float64(n), true
	case int8:
		return float64(n), true
	case uint:
		return float64(n), true
	case uint64:
		return float64(n), true
	case uint32:
		return float64(n), true
	case uint16:
		return float64(n), true
	case uint8:
		return float64(n), true
	}
	return 0, false
}

// patches turns the assignments of PATCH into patches of the engine, with the parameters
// filled in.
//
// A parameter object (field = :name) gives one patch per asset id. The Java version applied
// them in the order of the request text; a Go map has no order, so here they are applied in
// the order of the asset ids. A patch is atomic and an id is in the object once, so the order
// shows only in which of several faulty entries is the one reported.
func patches(st *Statement, params map[string]any) ([]engine.Patch, error) {
	out := make([]engine.Patch, 0, len(st.Assigns))
	for _, a := range st.Assigns {
		if a.IsLink() {
			out = append(out, engine.PatchLink(a.Link, *a.Open))
			continue
		}
		f, err := field(a.Field)
		if err != nil {
			return nil, err
		}
		if a.Param == "" {
			// A statement from the parser always has a value here. One built by hand without
			// one is refused by the engine: a patch needs a value.
			out = append(out, engine.Patch{Asset: a.Asset, Field: &f, Value: a.Value})
			continue
		}
		v := params[a.Param]
		if v == nil {
			return nil, engine.BadRequest("MISSING_PARAMETER", "no value given for parameter :"+a.Param)
		}
		if a.HasAsset {
			n, ok := number(v)
			if !ok {
				return nil, engine.BadRequest("BAD_PARAMETER", "parameter :"+a.Param+" must be a number")
			}
			out = append(out, engine.PatchValue(a.Asset, f, n))
			continue
		}
		m, ok := v.(map[string]any)
		if !ok || len(m) == 0 {
			return nil, engine.BadRequest("BAD_PARAMETER", "parameter :"+a.Param+" must be an object of asset id to number")
		}
		ids := make([]string, 0, len(m))
		for id := range m {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		for _, id := range ids {
			n, ok := number(m[id])
			if !ok {
				return nil, engine.BadRequest("BAD_PARAMETER", "parameter :"+a.Param+" must map asset ids to numbers")
			}
			out = append(out, engine.PatchValue(id, f, n))
		}
	}
	return out, nil
}

// inScenario reports whether the statement names a scenario (Java: scenario != null).
func inScenario(st *Statement) bool {
	return st.HasScenario || st.Scenario != ""
}

// unknownMetric is the refusal of a metric name the engine does not know. The engine gives it
// itself for every name but the empty one, which it takes for "no metric given".
func unknownMetric(st *Statement) error {
	if st.HasB && st.B == "" {
		return engine.BadRequest("UNKNOWN_METRIC", "unknown metric ''")
	}
	return nil
}

// unknownModel is the refusal of USING with an empty quoted name: the engine takes the empty
// name for "the built-in model", and the Java version knew no model of that name.
func unknownModel(st *Statement) error {
	if st.Model == "" {
		return engine.BadRequest("UNKNOWN_MODEL", "no model '' is registered")
	}
	return nil
}

// unknownScenario is the refusal the engine gives for a scenario that does not exist.
func unknownScenario(name string) error {
	return engine.NotFound("UNKNOWN_SCENARIO", "no scenario '"+name+"'")
}

// scenarioExists reports whether a scenario of that name is registered.
func scenarioExists(q *engine.Queries, name string) bool {
	list, _ := q.ShowScenarios().Get("value").([]any)
	for _, entry := range list {
		if m, ok := entry.(*engine.OrderedMap); ok && m.Get("name") == any(name) {
			return true
		}
	}
	return false
}

// unsupported is the refusal of a statement that cannot be executed as it is.
func unsupported(message string) error {
	return engine.BadRequest("UNSUPPORTED", message)
}

// Execute executes one parsed statement and returns its result.
//
// params holds the values of the parameters of PATCH, by name without the colon; it may be
// nil. A parameter of field('asset') = :name must be a number, and one of field = :name an
// object of asset id to number (a map[string]any). Numbers are json.Number, as
// json.Decoder.UseNumber reads them, or any Go number type.
//
// A statement that is refused gives an *engine.Error with the status and code of the Java
// version: MISSING_PARAMETER, BAD_PARAMETER, UNKNOWN_FIELD and UNSUPPORTED (all 400) from
// here, and whatever the engine refuses (UNKNOWN_ZONE, VERSION_NOT_RETAINED, NOT_A_TREE,
// ...). Every error is an *engine.Error. Execute does not check who is asking; see
// Statement.NeedsAnalyst.
func Execute(db *engine.DB, st *Statement, params map[string]any) (*engine.QueryResult, error) {
	r, err := execute(db, st, params)
	if err != nil {
		// The engine refuses with *engine.Error. Should anything else ever come back, the
		// caller still gets the one error type it is promised.
		var refusal *engine.Error
		if !errors.As(err, &refusal) {
			return nil, engine.NewError(500, "INTERNAL", err.Error())
		}
		return nil, refusal
	}
	return r, nil
}

// execute is Execute without the promise about the type of the error.
func execute(db *engine.DB, st *Statement, params map[string]any) (*engine.QueryResult, error) {
	if db == nil {
		return nil, engine.NewError(500, "INTERNAL", "no database to run the statement on")
	}
	if st == nil {
		return nil, unsupported("no statement to run")
	}
	q := db.Queries()
	switch st.Kind {
	case KindTrace:
		if inScenario(st) {
			return q.TraceScenario(st.Scenario, st.A, st.StartKind, st.Direction)
		}
		return q.Trace(st.A, st.StartKind, st.Direction, st.Version)

	case KindAggZone:
		if err := unknownMetric(st); err != nil {
			return nil, err
		}
		if st.AllScenarios {
			return q.AggZoneAllScenarios(st.A, st.B, "")
		}
		if inScenario(st) {
			return q.AggZoneScenario(st.Scenario, st.A, st.B)
		}
		return q.AggZone(st.A, st.B, st.Version)

	case KindSubtreeSum:
		if inScenario(st) || st.AllScenarios {
			return nil, unsupported("SUBTREE_SUM runs on a committed version")
		}
		if st.HasB {
			f, err := field(st.B)
			if err != nil {
				return nil, err
			}
			if f != state.Demand {
				return nil, unsupported("SUBTREE_SUM sums the additive field cooling_demand only")
			}
		}
		return q.SubtreeSum(st.A, st.Version)

	case KindConnected:
		if inScenario(st) || st.AllScenarios {
			return nil, unsupported("CONNECTED runs on a committed version; use TRACE in a scenario")
		}
		return q.Connected(st.A, st.B, st.Version)

	case KindFork:
		return q.Fork(st.Scenario, st.Version)

	case KindPatch:
		ps, err := patches(st, params)
		if err != nil {
			return nil, err
		}
		return q.Patch(st.Scenario, ps)

	case KindSolveScenario:
		if err := unknownModel(st); err != nil {
			return nil, err
		}
		return q.SolveScenario(st.Scenario, st.Model)

	case KindSolveVersion:
		if err := unknownModel(st); err != nil {
			return nil, err
		}
		return q.SolveVersion(st.Version, st.Model)

	case KindCompare:
		if st.HasOther && st.Other == "" {
			// WITH SCENARIO '' names a scenario, the one with the empty name, which never
			// exists; the engine would take the empty name for WITH BASE. The first scenario
			// is looked up first, as the engine does.
			if !scenarioExists(q, st.Scenario) {
				return nil, unknownScenario(st.Scenario)
			}
			return nil, unknownScenario("")
		}
		return q.Compare(st.Scenario, st.Other)

	case KindDrop:
		return q.Drop(st.Scenario)

	case KindShow:
		switch st.Show {
		case "SNAPSHOT":
			return q.ShowSnapshot(), nil
		case "VERSIONS":
			return q.ShowVersions(), nil
		case "SCENARIOS":
			return q.ShowScenarios(), nil
		default:
			return q.ShowLayout(), nil
		}

	case KindExplain:
		inner := st.Inner
		if inner == nil {
			return nil, unsupported("EXPLAIN LOCALITY needs a statement to explain")
		}
		switch inner.Kind {
		case KindAggZone:
			if err := unknownMetric(inner); err != nil {
				return nil, err
			}
			return q.ExplainAggZone(inner.A, inner.B, inner.Version)
		case KindSubtreeSum:
			return q.ExplainSubtree(inner.A, inner.Version)
		default:
			return q.ExplainTrace(inner.A, inner.StartKind, inner.Direction, inner.Version)
		}
	}
	return nil, unsupported("a statement of no known kind cannot be run")
}

// Run parses and executes a script. The statements run in order and the first error stops the
// script: statements before it have taken effect, and their results are returned together
// with the error. params is as for Execute.
//
// Every error is an *engine.Error, of the parser or of the statement that failed.
func Run(db *engine.DB, text string, params map[string]any) ([]*engine.QueryResult, error) {
	statements, err := Parse(text)
	if err != nil {
		return nil, err
	}
	out := make([]*engine.QueryResult, 0, len(statements))
	for _, st := range statements {
		r, err := Execute(db, st, params)
		if err != nil {
			return out, err
		}
		out = append(out, r)
	}
	return out, nil
}
