package pql_test

import (
	"errors"
	"math/rand"
	"strings"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/pql"
)

// These are the tests of the Java PqlTest that only parse. The two tests that run statements
// against a database (runsTheDesignDocumentScriptEndToEnd and
// executesEveryStatementKindAndReportsExecutionErrors) belong to the executor.

// demoScript is the script of the demo (Demo.SCRIPT in Java).
const demoScript = "TRACE CONNECTIONS FROM 'zone_A' AS OF VERSION 1;\n" +
	"SELECT AGG_ZONE('zone_A', 'cooling_demand') AT VERSION 1;\n" +
	"FORK SCENARIO 'plan_A' FROM VERSION 1;\n" +
	"PATCH SCENARIO 'plan_A' SET virtual_demand = :approved_input;\n" +
	"SOLVE SCENARIO 'plan_A' USING validated_model;\n" +
	"SELECT AGG_ZONE('zone_A', 'cooling_demand') IN SCENARIO 'plan_A';\n" +
	"COMPARE SCENARIO 'plan_A' WITH BASE;\n" +
	"EXPLAIN LOCALITY AGG_ZONE('zone_A', 'cooling_demand');\n"

// parse parses a text that must be valid and checks every statement.
func parse(t *testing.T, text string) []*pql.Statement {
	t.Helper()
	l, err := pql.Parse(text)
	if err != nil {
		t.Fatalf("Parse(%q): %v", text, err)
	}
	for _, st := range l {
		checkStatement(t, text, st)
	}
	return l
}

// one parses a text that must hold exactly one statement.
func one(t *testing.T, text string) *pql.Statement {
	t.Helper()
	l := parse(t, text)
	if len(l) != 1 {
		t.Fatalf("Parse(%q) returned %d statements, want 1", text, len(l))
	}
	return l[0]
}

// refused parses a text that must be refused with status 400 and returns the error.
func refused(t *testing.T, text string) *engine.Error {
	t.Helper()
	l, err := pql.Parse(text)
	if err == nil {
		t.Fatalf("Parse(%q) returned %d statements, want an error", shorten(text), len(l))
	}
	var e *engine.Error
	if !errors.As(err, &e) {
		t.Fatalf("Parse(%q) returned an error of type %T, want *engine.Error", shorten(text), err)
	}
	if e.Status != 400 {
		t.Fatalf("Parse(%q) returned status %d, want 400", shorten(text), e.Status)
	}
	return e
}

// syntax parses a text that must be refused and returns the error code.
func syntax(t *testing.T, text string) string {
	t.Helper()
	return refused(t, text).Code
}

func shorten(s string) string {
	if len(s) > 200 {
		return s[:200] + "..."
	}
	return s
}

func version(t *testing.T, st *pql.Statement) int64 {
	t.Helper()
	if st.Version == nil {
		t.Fatalf("no version in %+v", *st)
	}
	return *st.Version
}

func eq[T comparable](t *testing.T, want, got T) {
	t.Helper()
	if want != got {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestParsesTheStatementsOfTheDesignDocument(t *testing.T) {
	tr := one(t, "TRACE CONNECTIONS FROM 'zone_A' AS OF VERSION 100;")
	eq(t, pql.KindTrace, tr.Kind)
	eq(t, "zone_A", tr.A)
	eq(t, 100, version(t, tr))
	a := one(t, "SELECT AGG_ZONE('zone_A', 'cooling_demand') AT VERSION 100;")
	eq(t, pql.KindAggZone, a.Kind)
	eq(t, "cooling_demand", a.B)
	eq(t, 100, version(t, a))
	f := one(t, "FORK SCENARIO 'plan_A' FROM VERSION 100;")
	eq(t, pql.KindFork, f.Kind)
	eq(t, "plan_A", f.Scenario)
	eq(t, 100, version(t, f))
	p := one(t, "PATCH SCENARIO 'plan_A' SET virtual_demand = :approved_input;")
	eq(t, pql.KindPatch, p.Kind)
	eq(t, "approved_input", p.Assigns[0].Param)
	eq(t, "virtual_demand", p.Assigns[0].Field)
	s := one(t, "SOLVE SCENARIO 'plan_A' USING validated_model;")
	eq(t, pql.KindSolveScenario, s.Kind)
	eq(t, "validated_model", s.Model)
	e := one(t, "EXPLAIN LOCALITY AGG_ZONE('zone_A', 'cooling_demand');")
	eq(t, pql.KindExplain, e.Kind)
	eq(t, pql.KindAggZone, e.Inner.Kind)
	eq(t, 8, len(parse(t, demoScript)))
}

func TestParsesEveryFormAndIsCaseInsensitive(t *testing.T) {
	tr := one(t, "trace connections from ZONE 'z' direction Upstream in scenario 's'")
	eq(t, "zone", tr.StartKind)
	eq(t, "Upstream", tr.Direction)
	eq(t, "s", tr.Scenario)
	eq(t, "asset", one(t, "TRACE CONNECTIONS FROM ASSET 'x'").StartKind)
	eq(t, nil, one(t, "TRACE CONNECTIONS FROM 'x'").Version)
	eq(t, true, one(t, "select agg_zone('z','demand') in all scenarios").AllScenarios)
	eq(t, "s", one(t, "SELECT AGG_ZONE('z','demand') IN SCENARIO 's'").Scenario)
	eq(t, pql.KindSubtreeSum, one(t, "SELECT SUBTREE_SUM('a')").Kind)
	eq(t, "cooling_demand", one(t, "SELECT SUBTREE_SUM('a', 'cooling_demand') AS OF VERSION 3").B)
	eq(t, pql.KindConnected, one(t, "SELECT CONNECTED('a','b') AT VERSION 0").Kind)
	eq(t, nil, one(t, "FORK SCENARIO 's' FROM LATEST").Version)
	p := one(t, "PATCH SCENARIO 's' SET demand('a') = 110, pressure('b') = -1.5e2, link('L1') = closed, LINK('L2') = OPEN, status('c') = :st, temperature = :temps")
	eq(t, 6, len(p.Assigns))
	eq(t, 110.0, *p.Assigns[0].Value)
	eq(t, -150.0, *p.Assigns[1].Value)
	eq(t, false, *p.Assigns[2].Open)
	eq(t, "L2", p.Assigns[3].Link)
	eq(t, "c", p.Assigns[4].Asset)
	eq(t, "st", p.Assigns[4].Param)
	eq(t, false, p.Assigns[5].HasAsset) // assertNull(asset) in Java
	eq(t, "", p.Assigns[5].Asset)
	eq(t, pql.KindSolveVersion, one(t, "SOLVE LATEST USING validated_model").Kind)
	eq(t, 7, version(t, one(t, "SOLVE VERSION 7 USING linear_network_v1")))
	eq(t, false, one(t, "COMPARE SCENARIO 's' WITH BASE").HasOther) // assertNull(other) in Java
	eq(t, "", one(t, "COMPARE SCENARIO 's' WITH BASE").Other)
	eq(t, "t", one(t, "COMPARE SCENARIO 's' WITH SCENARIO 't'").Other)
	eq(t, pql.KindDrop, one(t, "DROP SCENARIO 's'").Kind)
	for _, w := range []string{"SNAPSHOT", "versions", "Scenarios", "LAYOUT"} {
		eq(t, strings.ToUpper(w), one(t, "SHOW "+w).Show)
	}
	eq(t, pql.KindTrace, one(t, "EXPLAIN LOCALITY TRACE CONNECTIONS FROM 'x' DIRECTION DOWNSTREAM AS OF VERSION 2").Inner.Kind)
	eq(t, pql.KindSubtreeSum, one(t, "EXPLAIN LOCALITY SELECT SUBTREE_SUM('a') AT VERSION 2").Inner.Kind)
	// Quotes are doubled inside names; comments and empty statements are skipped.
	eq(t, "it's", parse(t, "SHOW LAYOUT; -- nothing\n;; SELECT SUBTREE_SUM('it''s')")[1].A)
	eq(t, 2, len(parse(t, "-- first\nSHOW LAYOUT;\n-- second\nSHOW SNAPSHOT -- trailing")))
	eq(t, "it's", one(t, "SELECT SUBTREE_SUM('it''s')").A)
	eq(t, true, one(t, "FORK SCENARIO 's' FROM LATEST").ChangesScenarios())
	eq(t, true, one(t, "DROP SCENARIO 's'").ChangesScenarios())
	eq(t, false, one(t, "SELECT AGG_ZONE('z','demand') IN SCENARIO 's'").ChangesScenarios())
	eq(t, false, one(t, "COMPARE SCENARIO 's' WITH BASE").ChangesScenarios())
}

// malformed holds the malformed statements of the Java test; each is a SYNTAX_ERROR.
var malformed = []string{
	"", ";", "   -- only a comment", "HELLO", "SELECT", "SELECT AGG_ZONE", "SELECT AGG_ZONE(", "SELECT AGG_ZONE('z')", "SELECT AGG_ZONE('z', 'm'", "SELECT AGG_ZONE(z, 'm')", "SELECT NOPE('z')", "SELECT AGG_ZONE('z','m') AT", "SELECT AGG_ZONE('z','m') AT VERSION", "SELECT AGG_ZONE('z','m') AT VERSION x", "SELECT AGG_ZONE('z','m') AT VERSION 1.5", "SELECT AGG_ZONE('z','m') AT VERSION -1", "SELECT AGG_ZONE('z','m') AS VERSION 1", "SELECT AGG_ZONE('z','m') garbage", "SELECT AGG_ZONE('z','m') SELECT AGG_ZONE('z','m')", "TRACE FROM 'x'", "TRACE CONNECTIONS 'x'", "TRACE CONNECTIONS FROM x", "TRACE CONNECTIONS FROM 'x' DIRECTION", "FORK SCENARIO 's'", "FORK SCENARIO 's' FROM", "FORK SCENARIO s FROM LATEST", "PATCH SCENARIO 's'", "PATCH SCENARIO 's' SET", "PATCH SCENARIO 's' SET demand('a')", "PATCH SCENARIO 's' SET demand('a') =", "PATCH SCENARIO 's' SET demand = 5", "PATCH SCENARIO 's' SET demand('a') = 'five'", "PATCH SCENARIO 's' SET link = OPEN", "PATCH SCENARIO 's' SET link('L') = AJAR", "PATCH SCENARIO 's' SET demand('a') = 1,", "SOLVE SCENARIO 's'", "SOLVE SCENARIO 's' USING", "SOLVE USING m", "COMPARE SCENARIO 's'", "COMPARE SCENARIO 's' WITH", "DROP 's'", "SHOW", "SHOW TABLES", "EXPLAIN AGG_ZONE('z','m')", "EXPLAIN LOCALITY SELECT CONNECTED('a','b')", "EXPLAIN LOCALITY TRACE CONNECTIONS FROM 'x' IN SCENARIO 's'", "EXPLAIN LOCALITY SHOW LAYOUT", "SELECT AGG_ZONE('z', 'm') IN SCENARIOS", "SELECT AGG_ZONE('unterminated, 'm')", "SELECT AGG_ZONE('z','m') # comment", "SELECT AGG_ZONE('z','m') : ", "PATCH SCENARIO 's' SET demand('a') = 1e", "DELETE FROM assets", "SET VALVE 'x' OPEN", "WRITE SETPOINT 5",
}

func TestRefusesMalformedStatementsWithAPosition(t *testing.T) {
	for _, bad := range malformed {
		if code := syntax(t, bad); code != "SYNTAX_ERROR" {
			t.Errorf("Parse(%q): code %s, want SYNTAX_ERROR", bad, code)
		}
	}
	eq(t, "QUERY_TOO_LONG", syntax(t, "SHOW LAYOUT;"+strings.Repeat(" ", pql.MaxText)))
	eq(t, "TOO_MANY_STATEMENTS", syntax(t, strings.Repeat("SHOW LAYOUT;", pql.MaxStatements+1)))
	// Pql.parse(null) in Java.
	_, err := pql.ParseOptional(nil)
	var e *engine.Error
	if !errors.As(err, &e) || e.Status != 400 || e.Code != "SYNTAX_ERROR" || e.Message != "query text is missing" {
		t.Errorf("ParseOptional(nil): %v", err)
	}
	if msg := refused(t, "SELECT AGG_ZONE('z' 'm')").Message; !strings.Contains(msg, "position 20") {
		t.Errorf("message %q does not hold the position 20", msg)
	}
}

func TestRandomTextNeverEscapesAsAnythingButASyntaxError(t *testing.T) {
	r := rand.New(rand.NewSource(91))
	words := []string{"SELECT", "TRACE", "CONNECTIONS", "FROM", "AGG_ZONE", "SUBTREE_SUM", "CONNECTED", "FORK", "PATCH", "SCENARIO", "SET", "SOLVE", "USING", "VERSION", "AS", "OF", "AT", "IN", "ALL", "SCENARIOS", "LATEST", "COMPARE", "WITH", "BASE", "DROP", "EXPLAIN", "LOCALITY", "SHOW", "LAYOUT", "DIRECTION", "ANY", "link", "demand", "OPEN", "CLOSED", "'z'", "'a'", "'it''s'", "(", ")", ",", "=", ";", ":p", "12", "-3.5", "1e9", "--x\n", "'", "@", "é", "9999999999999999999999"}
	valid := []string{"SELECT AGG_ZONE ( 'z' , 'demand' ) AT VERSION 12 ;", "TRACE CONNECTIONS FROM ZONE 'z' DIRECTION ANY AS OF VERSION 3", "PATCH SCENARIO 'a' SET demand ( 'a' ) = 12 , link ( 'a' ) = OPEN , demand = :p", "FORK SCENARIO 'a' FROM LATEST ; SOLVE SCENARIO 'a' USING m ; COMPARE SCENARIO 'a' WITH BASE", "EXPLAIN LOCALITY SELECT SUBTREE_SUM ( 'a' ) ; SHOW LAYOUT ; DROP SCENARIO 'a'"}
	parsed := 0
	for i := 0; i < 60_000; i++ {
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
				if what == 0 {
					continue
				}
				if what == 1 {
					tok = words[r.Intn(len(words))]
				}
				sb.WriteString(tok + " ")
				if what == 2 {
					sb.WriteString(words[r.Intn(len(words))] + " ")
				}
			}
		}
		text := sb.String()
		l, err := pql.Parse(text)
		if err == nil {
			parsed++
			for _, st := range l {
				checkStatement(t, text, st)
			}
			continue
		}
		var e *engine.Error
		if !errors.As(err, &e) || e.Status != 400 {
			t.Fatalf("Parse(%q): %T %v, want an *engine.Error of status 400", text, err, err)
		}
	}
	if parsed <= 1000 {
		t.Errorf("the generator produced only %d valid statements", parsed)
	}
}
