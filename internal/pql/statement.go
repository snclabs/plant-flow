// Package pql is the query language.
//
//	TRACE CONNECTIONS FROM [ZONE|ASSET] 'x' [DIRECTION ANY|UPSTREAM|DOWNSTREAM]
//	      [AS OF VERSION n | IN SCENARIO 's'];
//	SELECT AGG_ZONE('zone', 'metric')   [AT VERSION n | IN SCENARIO 's' | IN ALL SCENARIOS];
//	SELECT SUBTREE_SUM('asset')         [AT VERSION n];
//	SELECT CONNECTED('a', 'b')          [AT VERSION n];
//	FORK SCENARIO 's' FROM VERSION n | FROM LATEST;
//	PATCH SCENARIO 's' SET demand('asset') = 110, link('L1') = CLOSED, virtual_demand = :param;
//	SOLVE SCENARIO 's' USING validated_model;
//	SOLVE VERSION n | LATEST USING validated_model;
//	COMPARE SCENARIO 's' WITH BASE | WITH SCENARIO 't';
//	DROP SCENARIO 's';
//	EXPLAIN LOCALITY AGG_ZONE(...) | SUBTREE_SUM(...) | TRACE CONNECTIONS ...;
//	SHOW SNAPSHOT | VERSIONS | SCENARIOS | LAYOUT;
//
// Keywords are case-insensitive; AS OF VERSION and AT VERSION mean the same; "--" starts a
// comment. There is no statement that writes to the plant.
//
// Parse turns a script into statements. It refuses bad input with an *engine.Error of status
// 400 and never panics.
package pql

import "strings"

// MaxText is the largest accepted length of a query text, in characters (runes).
const MaxText = 64 * 1024

// MaxStatements is the largest accepted number of statements in one query text.
const MaxStatements = 100

// Kind says which statement a Statement is. The zero value is not a kind: every statement
// returned by Parse has one of the constants below.
type Kind int

// The kinds, in the order of the Java enum. String gives the Java constant names, which the
// HTTP audit trail records.
const (
	// KindTrace is TRACE CONNECTIONS FROM ...
	KindTrace Kind = iota + 1
	// KindAggZone is SELECT AGG_ZONE('zone', 'metric').
	KindAggZone
	// KindSubtreeSum is SELECT SUBTREE_SUM('asset').
	KindSubtreeSum
	// KindConnected is SELECT CONNECTED('a', 'b').
	KindConnected
	// KindFork is FORK SCENARIO 's' FROM ...
	KindFork
	// KindPatch is PATCH SCENARIO 's' SET ...
	KindPatch
	// KindSolveScenario is SOLVE SCENARIO 's' USING model.
	KindSolveScenario
	// KindSolveVersion is SOLVE VERSION n USING model and SOLVE LATEST USING model.
	KindSolveVersion
	// KindCompare is COMPARE SCENARIO 's' WITH ...
	KindCompare
	// KindDrop is DROP SCENARIO 's'.
	KindDrop
	// KindShow is SHOW SNAPSHOT, VERSIONS, SCENARIOS or LAYOUT.
	KindShow
	// KindExplain is EXPLAIN LOCALITY ...
	KindExplain
)

// kindNames holds the Java enum constant names, indexed by Kind.
var kindNames = [...]string{
	KindTrace:         "TRACE",
	KindAggZone:       "AGG_ZONE",
	KindSubtreeSum:    "SUBTREE_SUM",
	KindConnected:     "CONNECTED",
	KindFork:          "FORK",
	KindPatch:         "PATCH",
	KindSolveScenario: "SOLVE_SCENARIO",
	KindSolveVersion:  "SOLVE_VERSION",
	KindCompare:       "COMPARE",
	KindDrop:          "DROP",
	KindShow:          "SHOW",
	KindExplain:       "EXPLAIN",
}

// Kinds returns all kinds in the order of the Java enum. The caller owns the returned slice.
func Kinds() []Kind {
	return []Kind{
		KindTrace, KindAggZone, KindSubtreeSum, KindConnected, KindFork, KindPatch,
		KindSolveScenario, KindSolveVersion, KindCompare, KindDrop, KindShow, KindExplain,
	}
}

// Valid reports whether k is one of the kind constants.
func (k Kind) Valid() bool {
	return k >= KindTrace && k <= KindExplain
}

// String returns the name of the kind as the Java enum constant was written ("TRACE",
// "AGG_ZONE", "SOLVE_SCENARIO", ...), and "" for a value that is not a kind.
func (k Kind) String() string {
	if !k.Valid() {
		return ""
	}
	return kindNames[k]
}

// ParseKind returns the kind with the given name, as String writes it. The name must match
// exactly.
func ParseKind(s string) (Kind, bool) {
	for _, k := range Kinds() {
		if kindNames[k] == s {
			return k, true
		}
	}
	return 0, false
}

// Assign is one assignment of PATCH. It has one of three forms:
//
//   - link('L') = OPEN|CLOSED: Link is the link id and Open is set; Field, Asset, Value and
//     Param are empty.
//   - field('asset') = number: Field, Asset (with HasAsset) and Value are set.
//   - field('asset') = :param or field = :param: Field and Param are set; Asset and HasAsset
//     are set in the first form only.
//
// Open is non-nil for a link assignment and for nothing else. Param is never empty when the
// value is a parameter.
type Assign struct {
	// Field is the field name as written (not checked here), or "" for a link assignment.
	Field string
	// Asset is the quoted target of field('asset'). It may be the empty string when the
	// statement says field(''); HasAsset tells that apart from no target at all.
	Asset string
	// HasAsset is true when a target in parentheses was given (Java: asset != null).
	HasAsset bool
	// Value is the number assigned, or nil when the value is a parameter or this is a link
	// assignment. It can be an infinity when the text holds a number too large for a float64.
	Value *float64
	// Param is the parameter name without the colon, or "" when the value is not a parameter.
	Param string
	// Link is the quoted link id of a link assignment (it may be the empty string when the
	// statement says link('')); Open tells whether this is a link assignment.
	Link string
	// Open is true for OPEN, false for CLOSED, and nil when this is not a link assignment.
	Open *bool
}

// IsLink reports whether the assignment opens or closes a link (Java: link != null).
func (a Assign) IsLink() bool {
	return a.Open != nil
}

// Statement is a parsed statement.
//
// A name is kept as the text between the quotes, which may be empty: IN SCENARIO followed by
// two quotes names a scenario, the one with the empty name. Where Java told "no name" (null)
// apart from "the empty name", the Has... fields do: HasB, HasScenario and HasOther. A, Model
// and Show are always given for the kinds that use them, and StartKind and Direction are
// never empty when given.
type Statement struct {
	// Kind says which statement this is.
	Kind Kind
	// Inner is the explained statement of EXPLAIN LOCALITY, and nil for every other kind.
	Inner *Statement
	// A is the first name: the start of TRACE, the zone of AGG_ZONE, the asset of
	// SUBTREE_SUM, the first asset of CONNECTED.
	A string
	// B is the second name: the metric of AGG_ZONE, the second asset of CONNECTED, the
	// optional field of SUBTREE_SUM.
	B string
	// HasB is true when B was given (Java: b != null). It can be false for SUBTREE_SUM only.
	HasB bool
	// StartKind is "zone" or "asset" when TRACE says ZONE or ASSET, and "" otherwise.
	StartKind string
	// Direction is the word after DIRECTION as written (not checked here), or "".
	Direction string
	// Scenario is the scenario name of IN SCENARIO, FORK, PATCH, SOLVE SCENARIO, COMPARE and
	// DROP.
	Scenario string
	// HasScenario is true when a scenario was named (Java: scenario != null).
	HasScenario bool
	// Other is the second scenario of COMPARE ... WITH SCENARIO 't'.
	Other string
	// HasOther is true when COMPARE names a second scenario, false for WITH BASE (Java:
	// other != null).
	HasOther bool
	// Model is the model name after USING, as a word or a quoted name.
	Model string
	// Show is what SHOW shows, in upper case: SNAPSHOT, VERSIONS, SCENARIOS or LAYOUT.
	Show string
	// Version is the version of AS OF VERSION, AT VERSION, FROM VERSION and SOLVE VERSION,
	// never negative; nil means the latest.
	Version *int64
	// AllScenarios is true for IN ALL SCENARIOS.
	AllScenarios bool
	// Assigns holds the assignments of PATCH, in order; it is empty for every other kind.
	Assigns []Assign
}

// ChangesScenarios reports whether the statement creates, changes or removes a scenario.
func (s *Statement) ChangesScenarios() bool {
	if s == nil {
		return false
	}
	return s.Kind == KindFork || s.Kind == KindPatch || s.Kind == KindSolveScenario || s.Kind == KindDrop
}

// NeedsAnalyst reports whether the statement is planning work rather than a read of committed
// data: changing a scenario, reading one (scenarios hold somebody's unapproved plan), and
// running the model.
func (s *Statement) NeedsAnalyst() bool {
	if s == nil {
		return false
	}
	st := s
	if s.Kind == KindExplain && s.Inner != nil {
		st = s.Inner
	}
	return st.ChangesScenarios() ||
		st.HasScenario || st.Scenario != "" ||
		st.AllScenarios ||
		st.Kind == KindCompare ||
		st.Kind == KindSolveVersion ||
		(st.Kind == KindShow && strings.EqualFold(st.Show, "SCENARIOS"))
}
