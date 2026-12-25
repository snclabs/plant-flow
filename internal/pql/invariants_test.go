package pql_test

import (
	"testing"

	"github.com/snclabs/plant-flow/internal/pql"
)

// checkStatement verifies what the doc comments of Statement and Assign promise about a
// statement that Parse returned, whatever the text was. The executor relies on these.
func checkStatement(t testing.TB, text string, st *pql.Statement) {
	t.Helper()
	bad := func(what string) {
		t.Helper()
		t.Errorf("Parse(%q): %s in %+v", text, what, *st)
	}
	if st == nil {
		t.Errorf("Parse(%q) returned a nil statement", text)
		return
	}
	if !st.Kind.Valid() || st.Kind.String() == "" {
		bad("invalid kind")
	}
	if k, ok := pql.ParseKind(st.Kind.String()); !ok || k != st.Kind {
		bad("the kind name does not parse back")
	}
	if (st.Kind == pql.KindExplain) != (st.Inner != nil) {
		bad("Inner must be set for EXPLAIN and for nothing else")
	}
	if in := st.Inner; in != nil {
		if in.Kind != pql.KindTrace && in.Kind != pql.KindAggZone && in.Kind != pql.KindSubtreeSum {
			bad("EXPLAIN of a kind it does not take")
		}
		if in.HasScenario || in.AllScenarios || in.Inner != nil {
			bad("EXPLAIN of a statement on a scenario")
		}
		checkStatement(t, text, in)
	}
	usesA := st.Kind == pql.KindTrace || st.Kind == pql.KindAggZone || st.Kind == pql.KindSubtreeSum || st.Kind == pql.KindConnected
	if !usesA && (st.A != "" || st.B != "" || st.HasB) {
		bad("A or B on a kind without names")
	}
	if (st.Kind == pql.KindAggZone || st.Kind == pql.KindConnected) && !st.HasB {
		bad("B missing")
	}
	if st.Kind == pql.KindTrace && st.HasB {
		bad("B on TRACE")
	}
	if !st.HasB && st.B != "" || !st.HasScenario && st.Scenario != "" || !st.HasOther && st.Other != "" {
		bad("a name without its Has field")
	}
	switch st.StartKind {
	case "":
	case "zone", "asset":
		if st.Kind != pql.KindTrace {
			bad("StartKind outside TRACE")
		}
	default:
		bad("unknown StartKind")
	}
	if st.Direction != "" && st.Kind != pql.KindTrace {
		bad("Direction outside TRACE")
	}
	switch st.Kind {
	case pql.KindFork, pql.KindPatch, pql.KindSolveScenario, pql.KindCompare, pql.KindDrop:
		if !st.HasScenario {
			bad("scenario missing")
		}
	case pql.KindSolveVersion, pql.KindShow, pql.KindExplain:
		if st.HasScenario {
			bad("scenario on a kind without one")
		}
	}
	if st.HasOther && st.Kind != pql.KindCompare {
		bad("Other outside COMPARE")
	}
	if st.AllScenarios && (st.HasScenario || st.Version != nil) {
		bad("ALL SCENARIOS together with a scenario or a version")
	}
	if st.AllScenarios && st.Kind != pql.KindAggZone && st.Kind != pql.KindSubtreeSum && st.Kind != pql.KindConnected {
		bad("ALL SCENARIOS outside SELECT")
	}
	if st.Version != nil {
		if *st.Version < 0 {
			bad("negative version")
		}
		if st.HasScenario && st.Kind != pql.KindFork {
			bad("a version together with a scenario")
		}
		switch st.Kind {
		case pql.KindPatch, pql.KindSolveScenario, pql.KindCompare, pql.KindDrop, pql.KindShow, pql.KindExplain:
			bad("a version on a kind without one")
		}
	}
	solves := st.Kind == pql.KindSolveScenario || st.Kind == pql.KindSolveVersion
	if !solves && st.Model != "" {
		bad("Model outside SOLVE")
	}
	if st.Kind == pql.KindShow {
		switch st.Show {
		case "SNAPSHOT", "VERSIONS", "SCENARIOS", "LAYOUT":
		default:
			bad("unknown Show")
		}
	} else if st.Show != "" {
		bad("Show outside SHOW")
	}
	if (st.Kind == pql.KindPatch) != (len(st.Assigns) > 0) {
		bad("Assigns must be given for PATCH and for nothing else")
	}
	for _, a := range st.Assigns {
		switch {
		case a.IsLink():
			if a.Field != "" || a.Asset != "" || a.HasAsset || a.Value != nil || a.Param != "" {
				bad("a link assignment with other fields")
			}
		case a.Link != "" || a.Field == "":
			bad("a value assignment without a field or with a link")
		case (a.Value != nil) == (a.Param != ""):
			bad("an assignment needs a number or a parameter, not both")
		case a.Value != nil && !a.HasAsset:
			bad("a number without an asset")
		case !a.HasAsset && a.Asset != "":
			bad("an asset without HasAsset")
		}
		if a.Value != nil && *a.Value != *a.Value {
			bad("a value that is not a number")
		}
	}
	// What needs an analyst, said once more in other words than the method uses.
	target := st
	if st.Inner != nil {
		target = st.Inner
	}
	changes := st.Kind == pql.KindFork || st.Kind == pql.KindPatch || st.Kind == pql.KindSolveScenario || st.Kind == pql.KindDrop
	if st.ChangesScenarios() != changes {
		bad("ChangesScenarios")
	}
	analyst := changes || target.HasScenario || target.AllScenarios || st.Kind == pql.KindCompare ||
		st.Kind == pql.KindSolveVersion || (st.Kind == pql.KindShow && st.Show == "SCENARIOS")
	if st.NeedsAnalyst() != analyst {
		bad("NeedsAnalyst")
	}
}
