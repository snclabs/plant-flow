package pql_test

import (
	"math"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/pql"
)

// quoted writes a name between quotes, with the quotes inside it doubled.
func quoted(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// format writes a statement back as text that parses into the same statement.
func format(st *pql.Statement) string {
	var sb strings.Builder
	version := func(as string) {
		if st.Version != nil {
			sb.WriteString(" " + as + " VERSION " + strconv.FormatInt(*st.Version, 10))
		}
	}
	names := func(function string) {
		sb.WriteString("SELECT " + function + "(" + quoted(st.A))
		if st.HasB {
			sb.WriteString(", " + quoted(st.B))
		}
		sb.WriteString(")")
		version("AT")
		if st.HasScenario {
			sb.WriteString(" IN SCENARIO " + quoted(st.Scenario))
		}
		if st.AllScenarios {
			sb.WriteString(" IN ALL SCENARIOS")
		}
	}
	switch st.Kind {
	case pql.KindTrace:
		sb.WriteString("TRACE CONNECTIONS FROM ")
		if st.StartKind != "" {
			sb.WriteString(strings.ToUpper(st.StartKind) + " ")
		}
		sb.WriteString(quoted(st.A))
		if st.Direction != "" {
			sb.WriteString(" DIRECTION " + st.Direction)
		}
		version("AS OF")
		if st.HasScenario {
			sb.WriteString(" IN SCENARIO " + quoted(st.Scenario))
		}
	case pql.KindAggZone:
		names("AGG_ZONE")
	case pql.KindSubtreeSum:
		names("SUBTREE_SUM")
	case pql.KindConnected:
		names("CONNECTED")
	case pql.KindFork:
		sb.WriteString("FORK SCENARIO " + quoted(st.Scenario) + " FROM")
		if st.Version == nil {
			sb.WriteString(" LATEST")
		}
		version("")
	case pql.KindPatch:
		sb.WriteString("PATCH SCENARIO " + quoted(st.Scenario) + " SET ")
		for i, a := range st.Assigns {
			if i > 0 {
				sb.WriteString(", ")
			}
			switch {
			case a.IsLink() && *a.Open:
				sb.WriteString("link(" + quoted(a.Link) + ") = OPEN")
			case a.IsLink():
				sb.WriteString("link(" + quoted(a.Link) + ") = CLOSED")
			default:
				sb.WriteString(a.Field)
				if a.HasAsset {
					sb.WriteString("(" + quoted(a.Asset) + ")")
				}
				switch {
				case a.Param != "":
					sb.WriteString(" = :" + a.Param)
				case math.IsInf(*a.Value, 1):
					sb.WriteString(" = 1e999")
				case math.IsInf(*a.Value, -1):
					sb.WriteString(" = -1e999")
				default:
					sb.WriteString(" = " + strconv.FormatFloat(*a.Value, 'g', -1, 64))
				}
			}
		}
	case pql.KindSolveScenario:
		sb.WriteString("SOLVE SCENARIO " + quoted(st.Scenario) + " USING " + quoted(st.Model))
	case pql.KindSolveVersion:
		sb.WriteString("SOLVE")
		if st.Version == nil {
			sb.WriteString(" LATEST")
		}
		version("")
		sb.WriteString(" USING " + quoted(st.Model))
	case pql.KindCompare:
		sb.WriteString("COMPARE SCENARIO " + quoted(st.Scenario) + " WITH ")
		if st.HasOther {
			sb.WriteString("SCENARIO " + quoted(st.Other))
		} else {
			sb.WriteString("BASE")
		}
	case pql.KindDrop:
		sb.WriteString("DROP SCENARIO " + quoted(st.Scenario))
	case pql.KindShow:
		sb.WriteString("SHOW " + st.Show)
	case pql.KindExplain:
		sb.WriteString("EXPLAIN LOCALITY " + format(st.Inner))
	}
	return sb.String()
}

var positionAtEnd = regexp.MustCompile(` at position (\d+)$`)

// checkParse parses a text and verifies everything that must hold for any text at all. It
// returns the statements, or nil when the text was refused.
func checkParse(t testing.TB, text string) []*pql.Statement {
	t.Helper()
	sts, err := pql.Parse(text)
	// Parse is deterministic.
	again, err2 := pql.Parse(text)
	if outcome(sts, err) != outcome(again, err2) || !reflect.DeepEqual(sts, again) || !reflect.DeepEqual(err, err2) {
		t.Fatalf("Parse(%q) gave two results:\n %s\n %s", text, outcome(sts, err), outcome(again, err2))
	}
	runes := utf8.RuneCountInString(text)
	if err != nil {
		// A refusal is an *engine.Error of status 400 with one of three codes, and comes
		// without statements.
		e, ok := err.(*engine.Error)
		if !ok || e == nil {
			t.Fatalf("Parse(%q): error of type %T, want *engine.Error", text, err)
		}
		if e.Status != 400 || sts != nil {
			t.Fatalf("Parse(%q): status %d and %d statements, want 400 and none", text, e.Status, len(sts))
		}
		switch e.Code {
		case "QUERY_TOO_LONG":
			if runes <= pql.MaxText {
				t.Fatalf("Parse(%q): QUERY_TOO_LONG for %d characters", text, runes)
			}
		case "TOO_MANY_STATEMENTS":
			if strings.Count(text, ";") < pql.MaxStatements {
				t.Fatalf("Parse(%q): TOO_MANY_STATEMENTS", text)
			}
		case "SYNTAX_ERROR":
			// The position is inside the text or at its end.
			if m := positionAtEnd.FindStringSubmatch(e.Message); m != nil {
				if pos, perr := strconv.Atoi(m[1]); perr != nil || pos > runes {
					t.Fatalf("Parse(%q): %s, but the text has %d characters", text, e.Message, runes)
				}
			} else if e.Message != "no statement given" {
				t.Fatalf("Parse(%q): a syntax error without a position: %s", text, e.Message)
			}
		default:
			t.Fatalf("Parse(%q): unexpected code %s", text, e.Code)
		}
		if runes > pql.MaxText && e.Code != "QUERY_TOO_LONG" {
			t.Fatalf("Parse(%q): %s for a text of %d characters", shorten(text), e.Code, runes)
		}
		return nil
	}
	if len(sts) < 1 || len(sts) > pql.MaxStatements || runes > pql.MaxText {
		t.Fatalf("Parse(%q): %d statements from %d characters", text, len(sts), runes)
	}
	for _, st := range sts {
		// Every statement has a valid kind, and its fields fit its kind.
		checkStatement(t, text, st)
	}
	// Written back as text, the statements parse into themselves.
	parts := make([]string, len(sts))
	for i, st := range sts {
		parts[i] = format(st)
	}
	back := strings.Join(parts, ";\n")
	if utf8.RuneCountInString(back) <= pql.MaxText {
		sts2, err := pql.Parse(back)
		if outcome(sts2, err) != outcome(sts, nil) {
			t.Fatalf("Parse(%q)\n gave      %s\n but, written back as %q,\n it gives %s", text, outcome(sts, nil), back, outcome(sts2, err))
		}
	}
	// Empty statements and a comment after the text change nothing.
	if runes+8 <= pql.MaxText {
		sts2, err := pql.Parse(text + "\n;; -- x")
		if outcome(sts2, err) != outcome(sts, nil) {
			t.Fatalf("Parse(%q) changes when an empty statement and a comment follow: %s", text, outcome(sts2, err))
		}
	}
	return sts
}

// fuzzSeeds returns the texts the fuzzer starts from: every statement of
// docs/query-language.md (the whole block, its lines and its statements), every form of the
// tables, the malformed statements, and the texts of the other tests that hold something odd.
func fuzzSeeds(t testing.TB) []string {
	seeds := []string{demoScript}
	if doc, err := os.ReadFile("../../docs/query-language.md"); err != nil {
		t.Fatal(err)
	} else if _, after, found := strings.Cut(string(doc), "```sql\n"); !found {
		t.Fatal("docs/query-language.md has no block of statements")
	} else {
		block, _, _ := strings.Cut(after, "```")
		seeds = append(seeds, block)
		seeds = append(seeds, strings.Split(block, "\n")...)
	}
	for _, f := range docForms {
		seeds = append(seeds, f.text)
	}
	for _, f := range moreForms {
		seeds = append(seeds, f.text)
	}
	seeds = append(seeds, malformed...)
	seeds = append(seeds,
		"SHOW LAYOUT; -- nothing\n;; SELECT SUBTREE_SUM('it''s')",
		"-- first\nSHOW LAYOUT;\n-- second\nSHOW SNAPSHOT -- trailing",
		"PATCH SCENARIO 's' SET demand('a') = 110, pressure('b') = -1.5e2, link('L1') = closed, LINK('L2') = OPEN, status('c') = :st, temperature = :temps",
		"SELECT AGG_ZONE('z','m') AT VERSION 9223372036854775807",
		"SELECT AGG_ZONE('z','m') AT VERSION 9223372036854775808",
		"SELECT AGG_ZONE('z','m') AT VERSION 99999999999999999999999999999999",
		"SELECT AGG_ZONE('z','m') AT VERSION +007",
		"PATCH SCENARIO 's' SET f('a') = 1e999, f('b') = -1e999, f('c') = 1e-999, f('d') = -0, f('e') = .5, f('f') = 1., f('g') = 0e99999999999999999999",
		"PATCH SCENARIO 's' SET f('a') = 1..2",
		"PATCH SCENARIO 's' SET f('a') = +-5",
		"PATCH SCENARIO 's' SET f('a') = ٣",
		"PATCH SCENARIO 's' SET lin\u212a('a') = OPEN",
		"ſHOW LAYOUT",
		"SELECT straße('a')",
		"SELECT \U00010400('a')",
		"SELECT SUBTREE_SUM('\U0001F600') x",
		"SELECT SUBTREE_SUM('a\xffb') x",
		"SHOW \xff",
		"SHOW\u00a0LAYOUT",
		"SHOW\u2028LAYOUT\x1c",
		"SHOW\x00LAYOUT",
		"EXPLAIN LOCALITY EXPLAIN LOCALITY AGG_ZONE('z','m')",
		"EXPLAIN LOCALITY TRACE CONNECTIONS FROM 'x' IN SCENARIO ''",
		"SELECT SUBTREE_SUM('''",
		"SELECT SUBTREE_SUM(''''''), 'a' 'b'",
		":", ":9", "::", "'", "''", "-", "--", "---", ".", "..", "1e", "@",
		strings.Repeat("SHOW LAYOUT;", pql.MaxStatements),
		strings.Repeat("SHOW LAYOUT;", pql.MaxStatements+1),
		strings.Repeat(";", 300)+"SHOW LAYOUT",
	)
	return seeds
}

// FuzzParse checks, for any text: Parse does not panic; it is deterministic; a refusal is an
// *engine.Error of status 400 with a known code and a position inside the text; and on success
// there are 1 to MaxStatements statements, each with a valid kind and fields that fit it, that
// parse into themselves when written back as text.
func FuzzParse(f *testing.F) {
	for _, seed := range fuzzSeeds(f) {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, text string) {
		checkParse(t, text)
	})
}

// TestTheSeedsHoldForEveryCheck runs the checks of FuzzParse over the
// seeds (go test does that too, but only says so with -v) and counts what they cover.
func TestTheSeedsHoldForEveryCheck(t *testing.T) {
	kinds := map[pql.Kind]bool{}
	refusals := 0
	for _, seed := range fuzzSeeds(t) {
		sts := checkParse(t, seed)
		if sts == nil {
			refusals++
		}
		for _, st := range sts {
			kinds[st.Kind] = true
		}
	}
	if len(kinds) != len(pql.Kinds()) || refusals < len(malformed) {
		t.Errorf("the seeds cover %d kinds and %d refusals", len(kinds), refusals)
	}
}
