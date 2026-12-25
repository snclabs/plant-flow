package pql

import (
	"strconv"
	"strings"

	"github.com/snclabs/plant-flow/internal/engine"
)

// parser reads statements from the tokens of one query text. The token list always ends with
// the end token, and nothing moves past it.
type parser struct {
	toks []token
	at   int
}

func (p *parser) peek() token {
	return p.toks[p.at]
}

// equalFoldASCII reports whether word is the keyword kw, ignoring the case of the letters A
// to Z. kw is upper case or lower case ASCII.
func equalFoldASCII(word, kw string) bool {
	if len(word) != len(kw) {
		return false
	}
	for i := 0; i < len(kw); i++ {
		a, b := word[i], kw[i]
		if a >= 'a' && a <= 'z' {
			a -= 'a' - 'A'
		}
		if b >= 'a' && b <= 'z' {
			b -= 'a' - 'A'
		}
		if a != b {
			return false
		}
	}
	return true
}

// upperASCII returns s with the letters a to z in upper case and everything else unchanged.
func upperASCII(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'a' && c <= 'z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if b[j] >= 'a' && b[j] <= 'z' {
					b[j] -= 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

func (p *parser) isWord(w string) bool {
	t := p.peek()
	return t.typ == tWord && equalFoldASCII(t.text, w)
}

func (p *parser) accept(w string) bool {
	if p.isWord(w) {
		p.at++
		return true
	}
	return false
}

func (p *parser) expect(w string) error {
	if !p.accept(w) {
		return syntax("expected "+w+" but found "+describe(p.peek()), p.peek().pos)
	}
	return nil
}

func (p *parser) acceptSym(sym string) bool {
	t := p.peek()
	if t.typ == tSym && t.text == sym {
		p.at++
		return true
	}
	return false
}

func (p *parser) sym(sym string) error {
	if !p.acceptSym(sym) {
		return syntax("expected '"+sym+"' but found "+describe(p.peek()), p.peek().pos)
	}
	return nil
}

func (p *parser) str() (string, error) {
	t := p.peek()
	if t.typ != tString {
		return "", syntax("expected a quoted name but found "+describe(t), t.pos)
	}
	p.at++
	return t.text, nil
}

func (p *parser) word() (string, error) {
	t := p.peek()
	if t.typ != tWord {
		return "", syntax("expected a word but found "+describe(t), t.pos)
	}
	p.at++
	return t.text, nil
}

func (p *parser) version() (*int64, error) {
	t := p.peek()
	if t.typ != tNumber {
		return nil, syntax("expected a version number but found "+describe(t), t.pos)
	}
	p.at++
	// The text is a decimal number in ASCII; ParseInt accepts of those exactly what Java's
	// Long.parseLong accepts: an optional sign and digits, within the range of an int64.
	v, err := strconv.ParseInt(t.text, 10, 64)
	if err != nil || v < 0 {
		return nil, syntax("a version must be a non-negative whole number", t.pos)
	}
	return &v, nil
}

func describe(t token) string {
	if t.typ == tEnd {
		return "the end of the statement"
	}
	return "'" + t.text + "'"
}

// versionClause reads AS OF VERSION n or AT VERSION n, and reports whether one was there.
func (p *parser) versionClause(st *Statement) (bool, error) {
	if p.accept("AS") {
		if err := p.expect("OF"); err != nil {
			return false, err
		}
	} else if !p.accept("AT") {
		return false, nil
	}
	if err := p.expect("VERSION"); err != nil {
		return false, err
	}
	v, err := p.version()
	if err != nil {
		return false, err
	}
	st.Version = v
	return true, nil
}

// scenario reads the keyword SCENARIO and the quoted name of a scenario.
func (p *parser) scenario(st *Statement) error {
	if err := p.expect("SCENARIO"); err != nil {
		return err
	}
	return p.scenarioName(st)
}

// scenarioName reads the quoted name of a scenario.
func (p *parser) scenarioName(st *Statement) error {
	name, err := p.str()
	if err != nil {
		return err
	}
	st.Scenario, st.HasScenario = name, true
	return nil
}

func (p *parser) statement() (*Statement, error) {
	st := &Statement{}
	var err error
	switch {
	case p.accept("TRACE"):
		err = p.trace(st)

	case p.accept("SELECT"):
		if err = p.function(st); err != nil {
			return nil, err
		}
		var versioned bool
		if versioned, err = p.versionClause(st); err != nil {
			return nil, err
		}
		if !versioned && p.accept("IN") {
			if p.accept("ALL") {
				if err = p.expect("SCENARIOS"); err != nil {
					return nil, err
				}
				st.AllScenarios = true
			} else {
				err = p.scenario(st)
			}
		}

	case p.accept("FORK"):
		st.Kind = KindFork
		if err = p.scenario(st); err != nil {
			return nil, err
		}
		if err = p.expect("FROM"); err != nil {
			return nil, err
		}
		if !p.accept("LATEST") {
			if err = p.expect("VERSION"); err != nil {
				return nil, err
			}
			st.Version, err = p.version()
		}

	case p.accept("PATCH"):
		st.Kind = KindPatch
		if err = p.scenario(st); err != nil {
			return nil, err
		}
		if err = p.expect("SET"); err != nil {
			return nil, err
		}
		for {
			var a Assign
			if a, err = p.assign(); err != nil {
				return nil, err
			}
			st.Assigns = append(st.Assigns, a)
			if !p.acceptSym(",") {
				break
			}
		}

	case p.accept("SOLVE"):
		if p.accept("SCENARIO") {
			st.Kind = KindSolveScenario
			if err = p.scenarioName(st); err != nil {
				return nil, err
			}
		} else {
			st.Kind = KindSolveVersion
			if !p.accept("LATEST") {
				if err = p.expect("VERSION"); err != nil {
					return nil, err
				}
				if st.Version, err = p.version(); err != nil {
					return nil, err
				}
			}
		}
		if err = p.expect("USING"); err != nil {
			return nil, err
		}
		// The model is a word or, for names that are not words, a quoted name.
		if p.peek().typ == tString {
			st.Model, err = p.str()
		} else {
			st.Model, err = p.word()
		}

	case p.accept("COMPARE"):
		st.Kind = KindCompare
		if err = p.scenario(st); err != nil {
			return nil, err
		}
		if err = p.expect("WITH"); err != nil {
			return nil, err
		}
		if !p.accept("BASE") {
			if err = p.expect("SCENARIO"); err != nil {
				return nil, err
			}
			if st.Other, err = p.str(); err != nil {
				return nil, err
			}
			st.HasOther = true
		}

	case p.accept("DROP"):
		st.Kind = KindDrop
		err = p.scenario(st)

	case p.accept("EXPLAIN"):
		st.Kind = KindExplain
		if err = p.expect("LOCALITY"); err != nil {
			return nil, err
		}
		inner := &Statement{}
		if p.accept("TRACE") {
			err = p.trace(inner)
		} else {
			p.accept("SELECT")
			if err = p.function(inner); err == nil {
				_, err = p.versionClause(inner)
			}
		}
		if err != nil {
			return nil, err
		}
		if inner.Kind == KindConnected || inner.HasScenario {
			return nil, syntax("EXPLAIN LOCALITY takes AGG_ZONE, SUBTREE_SUM or TRACE CONNECTIONS on a version", p.peek().pos)
		}
		st.Inner = inner

	case p.accept("SHOW"):
		st.Kind = KindShow
		var what string
		if what, err = p.word(); err != nil {
			return nil, err
		}
		switch what = upperASCII(what); what {
		case "SNAPSHOT", "VERSIONS", "SCENARIOS", "LAYOUT":
			st.Show = what
		default:
			return nil, syntax("SHOW takes SNAPSHOT, VERSIONS, SCENARIOS or LAYOUT", p.peek().pos)
		}

	default:
		return nil, syntax("unknown statement starting with "+describe(p.peek()), p.peek().pos)
	}
	if err != nil {
		return nil, err
	}
	return st, nil
}

func (p *parser) trace(st *Statement) error {
	st.Kind = KindTrace
	if err := p.expect("CONNECTIONS"); err != nil {
		return err
	}
	if err := p.expect("FROM"); err != nil {
		return err
	}
	if p.accept("ZONE") {
		st.StartKind = "zone"
	} else if p.accept("ASSET") {
		st.StartKind = "asset"
	}
	var err error
	if st.A, err = p.str(); err != nil {
		return err
	}
	if p.accept("DIRECTION") {
		if st.Direction, err = p.word(); err != nil {
			return err
		}
	}
	versioned, err := p.versionClause(st)
	if err != nil {
		return err
	}
	if !versioned && p.accept("IN") {
		return p.scenario(st)
	}
	return nil
}

func (p *parser) function(st *Statement) error {
	name, err := p.word()
	if err != nil {
		return err
	}
	if err = p.sym("("); err != nil {
		return err
	}
	switch upperASCII(name) {
	case "AGG_ZONE":
		st.Kind = KindAggZone
		if err = p.twoNames(st); err != nil {
			return err
		}
	case "CONNECTED":
		st.Kind = KindConnected
		if err = p.twoNames(st); err != nil {
			return err
		}
	case "SUBTREE_SUM":
		st.Kind = KindSubtreeSum
		if st.A, err = p.str(); err != nil {
			return err
		}
		if p.acceptSym(",") {
			if st.B, err = p.str(); err != nil {
				return err
			}
			st.HasB = true
		}
	default:
		// Java wrote the name in upper case by the rules of Unicode; ToUpper does the same
		// for all but a few letters whose upper case is more than one letter. A name that
		// only becomes a function name that way (written with a long s or a dotless i) is
		// shown as it was written, so that the message does not call a known name unknown.
		shown := strings.ToUpper(name)
		switch shown {
		case "AGG_ZONE", "SUBTREE_SUM", "CONNECTED":
			shown = upperASCII(name)
		}
		return syntax("unknown function "+shown, p.peek().pos)
	}
	return p.sym(")")
}

// twoNames reads 'a', 'b' into A and B.
func (p *parser) twoNames(st *Statement) error {
	var err error
	if st.A, err = p.str(); err != nil {
		return err
	}
	if err = p.sym(","); err != nil {
		return err
	}
	if st.B, err = p.str(); err != nil {
		return err
	}
	st.HasB = true
	return nil
}

func (p *parser) assign() (Assign, error) {
	field, err := p.word()
	if err != nil {
		return Assign{}, err
	}
	var target string
	hasTarget := false
	if p.acceptSym("(") {
		if target, err = p.str(); err != nil {
			return Assign{}, err
		}
		if err = p.sym(")"); err != nil {
			return Assign{}, err
		}
		hasTarget = true
	}
	if err = p.sym("="); err != nil {
		return Assign{}, err
	}
	t := p.peek()
	if equalFoldASCII(field, "link") {
		if !hasTarget {
			return Assign{}, syntax("link needs a quoted link id", t.pos)
		}
		open := true
		if !p.accept("OPEN") {
			if err = p.expect("CLOSED"); err != nil {
				return Assign{}, err
			}
			open = false
		}
		return Assign{Link: target, Open: &open}, nil
	}
	if t.typ == tParam {
		p.at++
		return Assign{Field: field, Asset: target, HasAsset: hasTarget, Param: t.text}, nil
	}
	if t.typ != tNumber || !hasTarget {
		return Assign{}, syntax("expected field('asset') = number, or field = :parameter", t.pos)
	}
	v, ok := parseNumber(t.text)
	if !ok {
		// Cannot happen: the lexer has checked the number.
		return Assign{}, syntax("invalid number '"+t.text+"'", t.pos)
	}
	p.at++
	return Assign{Field: field, Asset: target, HasAsset: true, Value: &v}, nil
}

// Parse parses a script of one or more statements separated by semicolons.
//
// It returns an *engine.Error of status 400 for a text it refuses: SYNTAX_ERROR with the
// position of the offending token in the message, QUERY_TOO_LONG for a text of more than
// MaxText characters, and TOO_MANY_STATEMENTS for more than MaxStatements statements.
// Positions and the length are counted in runes from 0; a byte that is not valid UTF-8 counts
// as one rune. (Java counted UTF-16 code units; the two agree unless the text holds
// characters above U+FFFF.)
func Parse(text string) ([]*Statement, error) {
	toks, err := lex(text)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks}
	var out []*Statement
	for {
		for p.acceptSym(";") {
			// empty statement
		}
		if p.peek().typ == tEnd {
			break
		}
		if len(out) >= MaxStatements {
			return nil, engine.BadRequest("TOO_MANY_STATEMENTS", "at most "+strconv.Itoa(MaxStatements)+" statements per request")
		}
		st, err := p.statement()
		if err != nil {
			return nil, err
		}
		out = append(out, st)
		if p.peek().typ != tEnd && !p.acceptSym(";") {
			return nil, syntax("expected ';' but found "+describe(p.peek()), p.peek().pos)
		}
	}
	if len(out) == 0 {
		return nil, engine.BadRequest("SYNTAX_ERROR", "no statement given")
	}
	return out, nil
}

// ParseOptional is Parse for a text that may be absent: nil is refused with SYNTAX_ERROR
// "query text is missing", as the Java parser refused null.
func ParseOptional(text *string) ([]*Statement, error) {
	if text == nil {
		return nil, engine.BadRequest("SYNTAX_ERROR", "query text is missing")
	}
	return Parse(*text)
}
