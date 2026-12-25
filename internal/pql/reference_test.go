package pql_test

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/pql"
)

// The reference file holds query texts and what the Java parser (Pql.parse, the
// specification of this package) made of each: one JSON array of two strings per line, the
// text and the outcome. The outcome is "ERR status code message", or "OK n | statement |
// ..." with every field of every statement written out by the Java side in the format that
// dump reproduces here (a Java null is written as "-").
//
// The texts are the statements of docs/query-language.md and of the Java tests, the
// malformed statements of the Java tests, every form the parser knows with odd spellings, a
// systematic set of number spellings, and random token sequences and mutated statements. They
// hold no characters above U+FFFF, none of the four letters outside ASCII that Java took for
// an ASCII letter in a keyword (see TestKeywordsFoldASCIIOnly), and no letters such as the
// sharp s whose upper case is more than one letter, so positions, messages and statements
// must agree exactly.
//
// The file was made by running the Java parser (JDK 21) over some 290,000 such texts, of which
// the Go parser agreed on all; the file keeps the hand-written ones and a sample of the
// others that covers every kind of outcome.
const referenceFile = "testdata/java_reference.jsonl"

// quote writes a string as the Java side wrote it.
func quote(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}

// opt writes a string that was null in Java when absent.
func opt(s string, present bool) string {
	if !present {
		return "-"
	}
	return quote(s)
}

// dump writes every field of a statement in the format of the reference file. A string field
// without a Has... field is written as present by the rule of its doc comment; dumpChecks
// verifies those rules.
func dump(st *pql.Statement) string {
	var sb strings.Builder
	usesA := st.Kind == pql.KindTrace || st.Kind == pql.KindAggZone || st.Kind == pql.KindSubtreeSum || st.Kind == pql.KindConnected
	solves := st.Kind == pql.KindSolveScenario || st.Kind == pql.KindSolveVersion
	fmt.Fprintf(&sb, "kind=%s a=%s b=%s startKind=%s direction=%s scenario=%s other=%s model=%s show=%s",
		st.Kind, opt(st.A, usesA), opt(st.B, st.HasB), opt(st.StartKind, st.StartKind != ""),
		opt(st.Direction, st.Direction != ""), opt(st.Scenario, st.HasScenario), opt(st.Other, st.HasOther),
		opt(st.Model, solves), opt(st.Show, st.Kind == pql.KindShow))
	version := "-"
	if st.Version != nil {
		version = strconv.FormatInt(*st.Version, 10)
	}
	fmt.Fprintf(&sb, " version=%s all=%t changes=%t analyst=%t assigns=[", version, st.AllScenarios, st.ChangesScenarios(), st.NeedsAnalyst())
	for _, a := range st.Assigns {
		value, open := "-", "-"
		if a.Value != nil {
			value = strconv.FormatUint(math.Float64bits(*a.Value), 16)
		}
		if a.Open != nil {
			open = strconv.FormatBool(*a.Open)
		}
		fmt.Fprintf(&sb, "{field=%s asset=%s value=%s param=%s link=%s open=%s}",
			opt(a.Field, !a.IsLink()), opt(a.Asset, a.HasAsset), value, opt(a.Param, a.Param != ""), opt(a.Link, a.IsLink()), open)
	}
	sb.WriteString("] inner=")
	if st.Inner == nil {
		sb.WriteString("-")
	} else {
		sb.WriteString("(" + dump(st.Inner) + ")")
	}
	return sb.String()
}

// outcome writes the result of Parse in the format of the reference file.
func outcome(sts []*pql.Statement, err error) string {
	if err != nil {
		var e *engine.Error
		if !errors.As(err, &e) {
			return "THROW " + err.Error()
		}
		return fmt.Sprintf("ERR %d %s %s", e.Status, e.Code, e.Message)
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "OK %d", len(sts))
	for _, st := range sts {
		sb.WriteString(" | " + dump(st))
	}
	return sb.String()
}

func TestAgreesWithTheJavaParserOnTheReferenceTexts(t *testing.T) {
	name := referenceFile
	if other := os.Getenv("PQL_JAVA_REFERENCE"); other != "" {
		// A larger file of the same format, for a one-off comparison.
		name = other
	}
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	in := bufio.NewReaderSize(f, 1<<20)
	cases, failures := 0, 0
	for {
		line, err := in.ReadString('\n')
		if line == "" && err != nil {
			break
		}
		var pair []string
		if jerr := json.Unmarshal([]byte(line), &pair); jerr != nil || len(pair) != 2 {
			t.Fatalf("line %d of %s is not a pair of strings: %v", cases+1, name, jerr)
		}
		cases++
		sts, perr := pql.Parse(pair[0])
		if got := outcome(sts, perr); got != pair[1] {
			if failures++; failures <= 20 {
				t.Errorf("Parse(%q)\n got  %s\n want %s", pair[0], got, pair[1])
			}
		}
		if perr == nil {
			for _, st := range sts {
				checkStatement(t, pair[0], st)
			}
		}
	}
	if failures > 20 {
		t.Errorf("%d texts differ in all", failures)
	}
	if cases < 1000 {
		t.Errorf("the reference file holds only %d texts", cases)
	}
}
