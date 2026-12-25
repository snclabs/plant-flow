package pql_test

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/snclabs/plant-flow/internal/pql"
)

// message parses a text that must be refused as a SYNTAX_ERROR and returns the message.
func message(t *testing.T, text string) string {
	t.Helper()
	e := refused(t, text)
	if e.Code != "SYNTAX_ERROR" {
		t.Fatalf("Parse(%q): code %s, want SYNTAX_ERROR", shorten(text), e.Code)
	}
	return e.Message
}

func TestKindNamesAreTheJavaEnumNames(t *testing.T) {
	want := []string{"TRACE", "AGG_ZONE", "SUBTREE_SUM", "CONNECTED", "FORK", "PATCH", "SOLVE_SCENARIO", "SOLVE_VERSION", "COMPARE", "DROP", "SHOW", "EXPLAIN"}
	kinds := pql.Kinds()
	if len(kinds) != len(want) {
		t.Fatalf("%d kinds, want %d", len(kinds), len(want))
	}
	for i, k := range kinds {
		eq(t, want[i], k.String())
		eq(t, want[i], fmt.Sprint(k))
		eq(t, true, k.Valid())
		back, ok := pql.ParseKind(want[i])
		eq(t, true, ok)
		eq(t, k, back)
	}
	eq(t, []pql.Kind{pql.KindTrace, pql.KindAggZone, pql.KindSubtreeSum, pql.KindConnected, pql.KindFork, pql.KindPatch, pql.KindSolveScenario, pql.KindSolveVersion, pql.KindCompare, pql.KindDrop, pql.KindShow, pql.KindExplain}[11], kinds[11])
	for _, k := range []pql.Kind{0, -1, pql.KindExplain + 1, math.MaxInt32} {
		eq(t, false, k.Valid())
		eq(t, "", k.String())
	}
	for _, s := range []string{"", "trace", "Trace", "TRACE ", "SELECT", "AGG ZONE"} {
		if _, ok := pql.ParseKind(s); ok {
			t.Errorf("ParseKind(%q) succeeded", s)
		}
	}
}

func TestWhatNeedsAnAnalystAndWhatChangesScenarios(t *testing.T) {
	for _, c := range []struct {
		text             string
		changes, analyst bool
	}{
		{"TRACE CONNECTIONS FROM 'x'", false, false},
		{"TRACE CONNECTIONS FROM 'x' AS OF VERSION 3", false, false},
		{"TRACE CONNECTIONS FROM 'x' IN SCENARIO 's'", false, true},
		{"TRACE CONNECTIONS FROM 'x' IN SCENARIO ''", false, true},
		{"SELECT AGG_ZONE('z','m')", false, false},
		{"SELECT AGG_ZONE('z','m') IN SCENARIO 's'", false, true},
		{"SELECT AGG_ZONE('z','m') IN SCENARIO ''", false, true},
		{"SELECT AGG_ZONE('z','m') IN ALL SCENARIOS", false, true},
		{"SELECT SUBTREE_SUM('a')", false, false},
		{"SELECT SUBTREE_SUM('a') IN SCENARIO 's'", false, true},
		{"SELECT CONNECTED('a','b')", false, false},
		{"SELECT CONNECTED('a','b') IN ALL SCENARIOS", false, true},
		{"FORK SCENARIO 's' FROM LATEST", true, true},
		{"PATCH SCENARIO 's' SET demand('a') = 1", true, true},
		{"SOLVE SCENARIO 's' USING m", true, true},
		{"SOLVE LATEST USING m", false, true},
		{"SOLVE VERSION 3 USING m", false, true},
		{"COMPARE SCENARIO 's' WITH BASE", false, true},
		{"COMPARE SCENARIO 's' WITH SCENARIO 't'", false, true},
		{"DROP SCENARIO 's'", true, true},
		{"SHOW SNAPSHOT", false, false},
		{"SHOW VERSIONS", false, false},
		{"SHOW scenarios", false, true},
		{"SHOW LAYOUT", false, false},
		{"EXPLAIN LOCALITY AGG_ZONE('z','m')", false, false},
		{"EXPLAIN LOCALITY SUBTREE_SUM('a') AT VERSION 1", false, false},
		{"EXPLAIN LOCALITY TRACE CONNECTIONS FROM 'x'", false, false},
	} {
		st := one(t, c.text)
		if st.ChangesScenarios() != c.changes || st.NeedsAnalyst() != c.analyst {
			t.Errorf("%q: changes %t, analyst %t; want %t, %t", c.text, st.ChangesScenarios(), st.NeedsAnalyst(), c.changes, c.analyst)
		}
	}
	// Statements built by hand: the explained statement decides, as in Java; and a scenario
	// name alone is enough to need an analyst.
	eq(t, true, (&pql.Statement{Kind: pql.KindExplain, Inner: &pql.Statement{Kind: pql.KindTrace, HasScenario: true}}).NeedsAnalyst())
	eq(t, true, (&pql.Statement{Kind: pql.KindExplain, Inner: &pql.Statement{Kind: pql.KindAggZone, AllScenarios: true}}).NeedsAnalyst())
	eq(t, false, (&pql.Statement{Kind: pql.KindExplain}).NeedsAnalyst())
	eq(t, true, (&pql.Statement{Kind: pql.KindTrace, Scenario: "s"}).NeedsAnalyst())
	eq(t, true, (&pql.Statement{Kind: pql.KindShow, Show: "Scenarios"}).NeedsAnalyst())
	eq(t, false, (&pql.Statement{}).NeedsAnalyst())
	eq(t, false, (&pql.Statement{}).ChangesScenarios())
	var none *pql.Statement
	eq(t, false, none.NeedsAnalyst())
	eq(t, false, none.ChangesScenarios())
}

func TestErrorMessagesNameWhatWasFoundAndWhere(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{"", "no statement given"},
		{" ;; -- nothing\n;", "no statement given"},
		{"HELLO", "unknown statement starting with 'HELLO' at position 0"},
		{"  'x'", "unknown statement starting with 'x' at position 2"},
		{"SELECT", "expected a word but found the end of the statement at position 6"},
		{"SELECT AGG_ZONE", "expected '(' but found the end of the statement at position 15"},
		{"SELECT AGG_ZONE('z' 'm')", "expected ',' but found 'm' at position 20"},
		{"SELECT AGG_ZONE(z, 'm')", "expected a quoted name but found 'z' at position 16"},
		{"SELECT nope('z')", "unknown function NOPE at position 12"},
		{"SELECT été('z')", "unknown function ÉTÉ at position 11"},
		{"SELECT AGG_ZONE('z','m') AT VERSION", "expected a version number but found the end of the statement at position 35"},
		{"SELECT AGG_ZONE('z','m') AT VERSION 1.5", "a version must be a non-negative whole number at position 36"},
		{"SELECT AGG_ZONE('z','m') AT VERSION -1", "a version must be a non-negative whole number at position 36"},
		{"SELECT AGG_ZONE('z','m') AT VERSION 9223372036854775808", "a version must be a non-negative whole number at position 36"},
		{"SELECT AGG_ZONE('z','m') AT VERSION 99999999999999999999999999999999999999", "a version must be a non-negative whole number at position 36"},
		{"SELECT AGG_ZONE('z','m') AT VERSION 1e3", "a version must be a non-negative whole number at position 36"},
		{"SELECT AGG_ZONE('z','m') AS VERSION 1", "expected OF but found 'VERSION' at position 28"},
		{"SELECT AGG_ZONE('z','m') garbage", "expected ';' but found 'garbage' at position 25"},
		{"SELECT AGG_ZONE('z','m') IN SCENARIOS", "expected SCENARIO but found 'SCENARIOS' at position 28"},
		{"SELECT AGG_ZONE('z','m') IN ALL SCENARIO", "expected SCENARIOS but found 'SCENARIO' at position 32"},
		{"TRACE FROM 'x'", "expected CONNECTIONS but found 'FROM' at position 6"},
		{"TRACE CONNECTIONS FROM 'x' DIRECTION", "expected a word but found the end of the statement at position 36"},
		{"FORK SCENARIO 's' FROM 3", "expected VERSION but found '3' at position 23"},
		{"PATCH SCENARIO 's' SET demand = 5", "expected field('asset') = number, or field = :parameter at position 32"},
		{"PATCH SCENARIO 's' SET demand('a') = 'five'", "expected field('asset') = number, or field = :parameter at position 37"},
		{"PATCH SCENARIO 's' SET link = OPEN", "link needs a quoted link id at position 30"},
		{"PATCH SCENARIO 's' SET link('L') = AJAR", "expected CLOSED but found 'AJAR' at position 35"},
		{"PATCH SCENARIO 's' SET link('L') = :p", "expected CLOSED but found 'p' at position 35"},
		{"PATCH SCENARIO 's' SET demand('a') = 1e", "invalid number '1e' at position 37"},
		{"PATCH SCENARIO 's' SET demand('a') = 1.2.3", "invalid number '1.2.3' at position 37"},
		{"PATCH SCENARIO 's' SET demand('a') = ٣", "invalid number '٣' at position 37"},
		{"PATCH SCENARIO 's' SET demand('a') = :", "parameter name expected after ':' at position 37"},
		{"SOLVE USING m", "expected VERSION but found 'USING' at position 6"},
		{"SOLVE LATEST USING 5", "expected a word but found '5' at position 19"},
		{"SHOW TABLES", "SHOW takes SNAPSHOT, VERSIONS, SCENARIOS or LAYOUT at position 11"},
		{"SHOW TABLES;", "SHOW takes SNAPSHOT, VERSIONS, SCENARIOS or LAYOUT at position 11"},
		{"EXPLAIN AGG_ZONE('z','m')", "expected LOCALITY but found 'AGG_ZONE' at position 8"},
		{"EXPLAIN LOCALITY SELECT CONNECTED('a','b')", "EXPLAIN LOCALITY takes AGG_ZONE, SUBTREE_SUM or TRACE CONNECTIONS on a version at position 42"},
		{"EXPLAIN LOCALITY TRACE CONNECTIONS FROM 'x' IN SCENARIO ''", "EXPLAIN LOCALITY takes AGG_ZONE, SUBTREE_SUM or TRACE CONNECTIONS on a version at position 58"},
		{"EXPLAIN LOCALITY AGG_ZONE('z','m') IN SCENARIO 's'", "expected ';' but found 'IN' at position 35"},
		{"SELECT AGG_ZONE('unterminated, 'm')", "unterminated string at position 33"},
		{"SELECT AGG_ZONE('z','m') # comment", "unexpected character '#' at position 25"},
		{"SHOW LAYOUT - 1", "unexpected character '-' at position 12"},
		// The text is split into tokens first, so a bad character anywhere is found before
		// anything else, as in Java.
		{"HELLO @", "unexpected character '@' at position 6"},
		{strings.Repeat("SHOW LAYOUT;", pql.MaxStatements+1) + "@", "unexpected character '@' at position 1212"},
	} {
		if got := message(t, c.text); got != c.want {
			t.Errorf("Parse(%q)\n got  %s\n want %s", shorten(c.text), got, c.want)
		}
	}
}

// Positions are counted in runes. The Java parser counted UTF-16 code units, which is the
// same number unless a character above U+FFFF comes before the position.
func TestPositionsCountRunes(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{"SELECT SUBTREE_SUM('é中') x", "expected ';' but found 'x' at position 25"},
		{"SELECT SUBTREE_SUM('😀') x", "expected ';' but found 'x' at position 24"}, // 25 in Java
		{"-- 😀😀\nSHOW LAYOUT x", "expected ';' but found 'x' at position 18"},      // 20 in Java
		{"SHOW LAYOUT 😀", "unexpected character '😀' at position 12"},
		// Letters and digits above U+FFFF were surrogate pairs in Java and so no part of a
		// word or a number; they are not here either.
		{"SELECT 𐐀('a')", "unexpected character '𐐀' at position 7"},
		{"SELECT x𐐀('a')", "unexpected character '𐐀' at position 8"},
		{"SHOW 𝟎", "unexpected character '𝟎' at position 5"},
		{":𐐀", "parameter name expected after ':' at position 0"},
		{"😀", "unexpected character '😀' at position 0"},
	} {
		if got := message(t, c.text); got != c.want {
			t.Errorf("Parse(%q)\n got  %s\n want %s", c.text, got, c.want)
		}
	}
	// The end of the text is the number of runes in it.
	text := "SELECT SUBTREE_SUM('가압 😀') AT VERSION"
	want := fmt.Sprintf("expected a version number but found the end of the statement at position %d", utf8.RuneCountInString(text))
	eq(t, want, message(t, text))
}

// Java matched keywords with String.equalsIgnoreCase and function names after
// String.toUpperCase, which also take four letters outside ASCII for an ASCII letter: the long
// s (U+017F) for S, the dotless i (U+0131) and the dotted capital I (U+0130) for I, and the
// Kelvin sign (U+212A) for K. Here only the ASCII letters fold; these spellings are refused.
func TestKeywordsFoldASCIIOnly(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{"ſHOW LAYOUT", "unknown statement starting with 'ſHOW' at position 0"},
		{"SHOW ſNAPSHOT", "SHOW takes SNAPSHOT, VERSIONS, SCENARIOS or LAYOUT at position 13"},
		{"SHOW VERSıONS", "SHOW takes SNAPSHOT, VERSIONS, SCENARIOS or LAYOUT at position 13"},
		{"SHOW VERSİONS", "SHOW takes SNAPSHOT, VERSIONS, SCENARIOS or LAYOUT at position 13"},
		{"TRACE CONNECTıONS FROM 'x'", "expected CONNECTIONS but found 'CONNECTıONS' at position 6"},
		{"TRACE CONNECTİONS FROM 'x'", "expected CONNECTIONS but found 'CONNECTİONS' at position 6"},
		{"SELECT ſUBTREE_ſUM('a')", "unknown function ſUBTREE_ſUM at position 19"},
		// The Kelvin sign (written \u212a here) makes this a field, not a link.
		{"PATCH SCENARIO 's' SET lin\u212a('a') = OPEN", "expected field('asset') = number, or field = :parameter at position 35"},
	} {
		if got := message(t, c.text); got != c.want {
			t.Errorf("Parse(%q)\n got  %s\n want %s", c.text, got, c.want)
		}
	}
	// The same spellings in ASCII are accepted, in either case.
	eq(t, "LAYOUT", one(t, "sHoW layout").Show)
	eq(t, "VERSIONS", one(t, "show versions").Show)
	eq(t, pql.KindSubtreeSum, one(t, "select subtree_sum('a')").Kind)
	eq(t, pql.KindTrace, one(t, "trace connections from 'x'").Kind)
	eq(t, true, one(t, "patch scenario 's' set LINK('a') = open").Assigns[0].IsLink())
	// The name of an unknown function is shown in upper case. Java made STRASSE of straße,
	// by the rule that the upper case of one letter can be two; here the ß stays.
	eq(t, "unknown function STRAßE at position 14", message(t, "SELECT straße('a')"))
	// A field is kept as written, whatever letters it has.
	a := one(t, "PATCH SCENARIO 's' SET lin\u212a('a') = 1").Assigns[0]
	eq(t, "lin\u212a", a.Field)
	eq(t, false, a.IsLink())
}

func TestWhiteSpaceIsWhatJavaCallsWhiteSpace(t *testing.T) {
	// Tab, line feed, vertical tab, form feed, carriage return, the four separators U+001C to
	// U+001F, the space, and the Unicode space, line and paragraph separators.
	for _, sp := range []string{"\t", "\n", "\v", "\f", "\r", "\x1c", "\x1d", "\x1e", "\x1f", " ", "\u1680", "\u2000", "\u2006", "\u2008", "\u200a", "\u2028", "\u2029", "\u205f", "\u3000"} {
		eq(t, "LAYOUT", one(t, "SHOW"+sp+"LAYOUT"+sp).Show)
	}
	// Not white space: other control characters, the next-line character, the non-breaking
	// spaces, the zero-width space and the byte order mark.
	for _, sp := range []string{"\x00", "\x08", "\x1b", "\x7f", "\u0085", "\u00a0", "\u2007", "\u202f", "\u200b", "\ufeff"} {
		want := fmt.Sprintf("unexpected character '%s' at position 4", sp)
		if got := message(t, "SHOW"+sp+"LAYOUT"); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	// A comment ends at a line feed and at nothing else.
	eq(t, 1, len(parse(t, "SHOW LAYOUT -- a\r b\u2028 c\x1e SHOW x")))
	eq(t, 2, len(parse(t, "SHOW LAYOUT; -- a\nSHOW VERSIONS")))
	eq(t, "expected ';' but found 'SHOW' at position 17", message(t, "SHOW LAYOUT -- a\nSHOW VERSIONS"))
	// "--" needs no space around it; a single "-" is no comment.
	eq(t, 1, len(parse(t, "SHOW LAYOUT--x")))
	eq(t, "unexpected character '-' at position 0", message(t, "- - SHOW LAYOUT"))
}

func TestWordsAndParameters(t *testing.T) {
	// A word starts with a letter or an underscore and goes on with letters, digits and
	// underscores, of any script.
	a := one(t, "PATCH SCENARIO 's' SET _온도٣x('a') = :매개_변수٣, f = :9lives").Assigns
	eq(t, "_온도٣x", a[0].Field)
	eq(t, "매개_변수٣", a[0].Param)
	eq(t, "9lives", a[1].Param)
	eq(t, "É", one(t, "TRACE CONNECTIONS FROM 'x' DIRECTION É").Direction)
	// A word ends where a symbol, a quote or a colon starts, without a space.
	p := one(t, "PATCH SCENARIO's'SET f('a')=:p,g=:q")
	eq(t, 2, len(p.Assigns))
	eq(t, "expected ';' but found 'q' at position 34", message(t, "PATCH SCENARIO 's' SET f('a') = :p:q"))
	eq(t, "unknown statement starting with '9' at position 0", message(t, "9x"))
}

func TestNumbers(t *testing.T) {
	value := func(text string) float64 {
		t.Helper()
		return *one(t, "PATCH SCENARIO 's' SET f('a') = "+text).Assigns[0].Value
	}
	for text, want := range map[string]float64{
		"0": 0, "007": 7, "110": 110, "+110": 110, "-1.5e2": -150, "1.": 1, ".5": 0.5, "-.5": -0.5, "+.5e1": 5,
		"1E3": 1000, "1e+3": 1000, "1e-3": 0.001, "1.e1": 10, "0.1": 0.1,
		"9007199254740993":               9007199254740992,
		"1.7976931348623157e308":         math.MaxFloat64,
		"4.9e-324":                       math.SmallestNonzeroFloat64,
		"123456789012345678901234567890": 1.2345678901234568e29,
		// Java's Double.parseDouble gives an infinity for a number that is too large and
		// zero for one that is too small, without an error; the engine refuses infinities.
		"1e999": math.Inf(1), "-1e999": math.Inf(-1), "1e99999999999999999999": math.Inf(1),
		"1.7976931348623159e308": math.Inf(1), strings.Repeat("9", 400): math.Inf(1),
		"1e-999": 0, "1e-99999999999999999999": 0, "0e99999999999999999999": 0,
		"2.4703282292062327e-324": 0,
	} {
		if got := value(text); got != want {
			t.Errorf("%s: got %v, want %v", shorten(text), got, want)
		}
	}
	eq(t, true, math.Signbit(value("-0")))
	eq(t, true, math.Signbit(value("-0.0e5")))
	eq(t, true, math.Signbit(value("-1e-999")))
	eq(t, false, math.Signbit(value("0")))
	for _, bad := range []string{"1e", "1e+", "1e-", "..", "-.", "+.", "..e1", "-.e1", "1..2", "1.2.3", "1e5e5", "1e5.5", "1e1.", "..1", "1ee1", "٣", "1٣", "１"} {
		want := fmt.Sprintf("invalid number '%s' at position 32", bad)
		if got := message(t, "PATCH SCENARIO 's' SET f('a') = "+bad); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	// A sign belongs to a number only right before a digit or a point, and inside a number
	// only right after the e.
	eq(t, "unexpected character '+' at position 32", message(t, "PATCH SCENARIO 's' SET f('a') = +-5"))
	eq(t, "unexpected character '.' at position 32", message(t, "PATCH SCENARIO 's' SET f('a') = ."))
	eq(t, "unexpected character '.' at position 32", message(t, "PATCH SCENARIO 's' SET f('a') = .e1"))
	eq(t, "unexpected character '-' at position 33", message(t, "PATCH SCENARIO 's' SET f('a') = 1-x"))
	eq(t, "expected ';' but found '-1' at position 33", message(t, "PATCH SCENARIO 's' SET f('a') = 1-1"))
	eq(t, "expected ';' but found 'x10' at position 33", message(t, "PATCH SCENARIO 's' SET f('a') = 0x10"))
	eq(t, "expected ';' but found 'd' at position 33", message(t, "PATCH SCENARIO 's' SET f('a') = 1d"))
	eq(t, "expected ';' but found '_0' at position 33", message(t, "PATCH SCENARIO 's' SET f('a') = 1_0"))
	// Versions: whole numbers from 0 to the largest int64, with an optional sign.
	ver := func(text string) int64 {
		t.Helper()
		return version(t, one(t, "SOLVE VERSION "+text+" USING m"))
	}
	eq(t, 0, ver("0"))
	eq(t, 0, ver("-0"))
	eq(t, 7, ver("+007"))
	eq(t, math.MaxInt64, ver("9223372036854775807"))
	for _, bad := range []string{"-1", "1.0", "1.", "1e0", ".5", "9223372036854775808", "-9223372036854775808", "-9223372036854775809", strings.Repeat("9", 5000)} {
		eq(t, "a version must be a non-negative whole number at position 14", message(t, "SOLVE VERSION "+bad+" USING m"))
	}
}

func TestStrings(t *testing.T) {
	name := func(text string) string {
		t.Helper()
		return one(t, "SELECT SUBTREE_SUM("+text+")").A
	}
	eq(t, "", name("''"))
	eq(t, "'", name("''''"))
	eq(t, "''", name("''''''"))
	eq(t, "a'b", name("'a''b'"))
	eq(t, "'a'", name("'''a'''"))
	eq(t, " a\n\tb -- c; ", name("' a\n\tb -- c; '"))
	eq(t, "\x00\u0085\ufeff", name("'\x00\u0085\ufeff'"))
	eq(t, "unterminated string at position 19", message(t, "SELECT SUBTREE_SUM('a"))
	eq(t, "unterminated string at position 19", message(t, "SELECT SUBTREE_SUM('a''"))
	eq(t, "unterminated string at position 19", message(t, "SELECT SUBTREE_SUM('''"))
	eq(t, "unterminated string at position 24", message(t, "SELECT SUBTREE_SUM('''' '"))
	eq(t, "expected ')' but found 'b' at position 23", message(t, "SELECT SUBTREE_SUM('a' 'b')"))
}

// A Go string can hold bytes that are not UTF-8, which a Java string could not. Such a byte
// counts as one character. Inside a quoted name or a comment it is kept or skipped like any
// other (the engine refuses ids that are not valid UTF-8); anywhere else it is an unexpected
// character, shown as U+FFFD.
func TestBytesThatAreNotUTF8(t *testing.T) {
	eq(t, "a\xffb", one(t, "SELECT SUBTREE_SUM('a\xffb')").A)
	eq(t, "\xed\xa0\x80", one(t, "SELECT SUBTREE_SUM('\xed\xa0\x80')").A)
	eq(t, 1, len(parse(t, "SHOW LAYOUT -- \xff\xfe")))
	eq(t, "unexpected character '\ufffd' at position 5", message(t, "SHOW \xff"))
	eq(t, "unexpected character '\ufffd' at position 4", message(t, "SHOW\xc3"))
	eq(t, "unexpected character '\ufffd' at position 1", message(t, "x\x80y"))
	eq(t, "expected ';' but found 'x' at position 26", message(t, "SELECT SUBTREE_SUM('\xff\xff\xff') x"))
	eq(t, "unknown statement starting with 'x' at position 9", message(t, "-- \xe4\xb8\n   x"))
	eq(t, "parameter name expected after ':' at position 0", message(t, ":\xff"))
}

func TestLimits(t *testing.T) {
	eq(t, 64*1024, pql.MaxText)
	eq(t, 100, pql.MaxStatements)
	tooLong := "query text is longer than 65536 characters"
	exactly := "SHOW LAYOUT;" + strings.Repeat(" ", pql.MaxText-12)
	eq(t, 1, len(parse(t, exactly)))
	e := refused(t, exactly+" ")
	eq(t, "QUERY_TOO_LONG", e.Code)
	eq(t, tooLong, e.Message)
	// The length is counted in characters, not bytes.
	eq(t, 1, len(parse(t, "SELECT SUBTREE_SUM('"+strings.Repeat("中", pql.MaxText-22)+"')")))
	eq(t, "QUERY_TOO_LONG", syntax(t, "SELECT SUBTREE_SUM('"+strings.Repeat("中", pql.MaxText-21)+"')"))
	eq(t, 1, len(parse(t, "SELECT SUBTREE_SUM('"+strings.Repeat("😀", pql.MaxText-22)+"')")))
	eq(t, "QUERY_TOO_LONG", syntax(t, "SELECT SUBTREE_SUM('"+strings.Repeat("😀", pql.MaxText-21)+"')"))
	eq(t, "QUERY_TOO_LONG", syntax(t, strings.Repeat("\xff", pql.MaxText+1)))
	eq(t, "QUERY_TOO_LONG", syntax(t, strings.Repeat("x", 64<<20)))
	// The length is checked before anything else.
	eq(t, "QUERY_TOO_LONG", syntax(t, strings.Repeat("@", pql.MaxText+1)))
	eq(t, "SYNTAX_ERROR", syntax(t, strings.Repeat("@", pql.MaxText)))

	hundred := strings.Repeat("SHOW LAYOUT;", pql.MaxStatements)
	eq(t, pql.MaxStatements, len(parse(t, hundred)))
	// Empty statements and comments do not count.
	eq(t, pql.MaxStatements, len(parse(t, ";;"+strings.Repeat("SHOW LAYOUT;;; -- c\n", pql.MaxStatements)+";;")))
	e = refused(t, hundred+"SHOW LAYOUT")
	eq(t, "TOO_MANY_STATEMENTS", e.Code)
	eq(t, "at most 100 statements per request", e.Message)
	// The statement over the limit is not looked at; an error before it is reported first.
	eq(t, "TOO_MANY_STATEMENTS", syntax(t, hundred+"nonsense"))
	eq(t, "SYNTAX_ERROR", syntax(t, strings.Repeat("SHOW LAYOUT;", pql.MaxStatements-1)+"nonsense;SHOW LAYOUT;SHOW LAYOUT"))

	// The largest texts of every shape are parsed or refused in good time and without a
	// panic: many tokens, one long token of every type, many quotes.
	for _, text := range []string{
		strings.Repeat(";", pql.MaxText),
		strings.Repeat("(", pql.MaxText),
		strings.Repeat("'", pql.MaxText),
		strings.Repeat("'", pql.MaxText-1),
		strings.Repeat("-", pql.MaxText),
		strings.Repeat("9", pql.MaxText),
		strings.Repeat("a", pql.MaxText),
		strings.Repeat(".", pql.MaxText),
		":" + strings.Repeat("a", pql.MaxText-1),
		"1e" + strings.Repeat("9", pql.MaxText-2),
		strings.Repeat("a ", pql.MaxText/2),
		strings.Repeat("SELECT ", pql.MaxText/7),
		strings.Repeat("EXPLAIN LOCALITY ", pql.MaxText/17),
		"PATCH SCENARIO 's' SET " + strings.Repeat("f('a')=1,", (pql.MaxText-32)/9) + "f('a')=1",
		"SELECT SUBTREE_SUM('" + strings.Repeat("''", (pql.MaxText-22)/2) + "')",
	} {
		l, err := pql.Parse(text)
		if err == nil {
			for _, st := range l {
				checkStatement(t, shorten(text), st)
			}
			continue
		}
		refused(t, text)
	}
	// A PATCH may hold as many assignments as the text has room for.
	big := one(t, "PATCH SCENARIO 's' SET "+strings.Repeat("f('a')=1,", (pql.MaxText-32)/9)+"f('a')=1")
	eq(t, (pql.MaxText-32)/9+1, len(big.Assigns))
}

func TestParseOptional(t *testing.T) {
	text := "SHOW LAYOUT"
	l, err := pql.ParseOptional(&text)
	if err != nil || len(l) != 1 || l[0].Kind != pql.KindShow {
		t.Errorf("ParseOptional: %v, %v", l, err)
	}
	empty := ""
	if _, err = pql.ParseOptional(&empty); err == nil || err.Error() != "no statement given" {
		t.Errorf("ParseOptional of an empty text: %v", err)
	}
	if _, err = pql.ParseOptional(nil); err == nil || err.Error() != "query text is missing" {
		t.Errorf("ParseOptional(nil): %v", err)
	}
}

// Statements do not share memory: changing one returned statement changes no other, and
// parsing the same text again gives the same statements.
func TestStatementsAreIndependent(t *testing.T) {
	text := "PATCH SCENARIO 's' SET f('a') = 1, link('L') = OPEN; PATCH SCENARIO 's' SET f('a') = 1, link('L') = OPEN; FORK SCENARIO 's' FROM VERSION 5; SOLVE VERSION 5 USING m"
	a, b := parse(t, text), parse(t, text)
	want := outcome(b, nil)
	*a[0].Assigns[0].Value = 99
	*a[0].Assigns[1].Open = false
	a[0].Assigns = append(a[0].Assigns, pql.Assign{})
	*a[2].Version = 77
	eq(t, want, outcome(b, nil))
	eq(t, 1.0, *a[1].Assigns[0].Value)
	eq(t, true, *a[1].Assigns[1].Open)
	eq(t, 5, *a[3].Version)
}
