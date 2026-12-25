package pql

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/snclabs/plant-flow/internal/engine"
)

// tokenType is the type of a token.
type tokenType uint8

const (
	tWord tokenType = iota
	tString
	tNumber
	tParam
	tSym
	tEnd
)

// token is one token of the query text. text is the word, the content of the string with
// doubled quotes undone, the number as written, the parameter name without its colon, or the
// symbol. pos is the position of the token's first character, counted in runes from 0 (a
// byte that is not valid UTF-8 counts as one rune).
type token struct {
	typ  tokenType
	text string
	pos  int
}

// syntax returns the error for a syntax error at the given position.
func syntax(msg string, pos int) *engine.Error {
	return engine.BadRequest("SYNTAX_ERROR", msg+" at position "+strconv.Itoa(pos))
}

// The character classes are those of the Java lexer, which read the text one UTF-16 code
// unit at a time: a character outside the Basic Multilingual Plane was a pair of surrogates
// there, and a surrogate is neither a letter, a digit nor white space. So here a rune above
// U+FFFF belongs to no class, and outside of a string or a comment it is an unexpected
// character, as it was in Java.

// isSpace is Java's Character.isWhitespace: the Unicode space, line and paragraph separators
// except the non-breaking spaces, and the control characters tab, line feed, vertical tab,
// form feed, carriage return and U+001C to U+001F.
func isSpace(r rune) bool {
	switch {
	case r >= '\t' && r <= '\r', r >= 0x1C && r <= 0x1F:
		return true
	case r == 0xA0, r == 0x2007, r == 0x202F:
		return false
	}
	return r <= 0xFFFF && unicode.In(r, unicode.Zs, unicode.Zl, unicode.Zp)
}

// isLetter is Java's Character.isLetter for one code unit.
func isLetter(r rune) bool {
	return r <= 0xFFFF && unicode.IsLetter(r)
}

// isDigit is Java's Character.isDigit for one code unit: any Unicode decimal digit, not only
// 0 to 9. A number written with other digits than 0 to 9 is refused later as an invalid number.
func isDigit(r rune) bool {
	return r <= 0xFFFF && unicode.IsDigit(r)
}

// isWordPart reports whether r may continue a word or a parameter name.
func isWordPart(r rune) bool {
	return r == '_' || isLetter(r) || isDigit(r)
}

// lexer walks over the query text. at is a byte offset into s and pos is the number of runes
// before it.
type lexer struct {
	s   string
	at  int
	pos int
}

// peek returns the rune at byte offset i and its width in bytes, or (-1, 0) at the end of
// the text. A byte that is not valid UTF-8 is returned as utf8.RuneError with width 1.
func (l *lexer) peek(i int) (rune, int) {
	if i >= len(l.s) {
		return -1, 0
	}
	if c := l.s[i]; c < utf8.RuneSelf {
		return rune(c), 1
	}
	return utf8.DecodeRuneInString(l.s[i:])
}

// skipTo moves to byte offset i, which must be on a rune boundary at or after the current
// offset, and keeps the rune position in step.
func (l *lexer) skipTo(i int) {
	l.pos += utf8.RuneCountInString(l.s[l.at:i])
	l.at = i
}

// lex splits the query text into tokens; the last token is always the end token.
func lex(s string) ([]token, error) {
	// A rune takes at most four bytes, so a text longer than 4 x MaxText bytes is too long
	// whatever it holds; shorter texts are counted.
	if len(s) > utf8.UTFMax*MaxText || utf8.RuneCountInString(s) > MaxText {
		return nil, engine.BadRequest("QUERY_TOO_LONG", "query text is longer than "+strconv.Itoa(MaxText)+" characters")
	}
	l := &lexer{s: s}
	var out []token
	n := len(s)
	for l.at < n {
		r, w := l.peek(l.at)
		start, startPos := l.at, l.pos
		switch {
		case isSpace(r):
			l.skipTo(l.at + w)

		case r == '-' && l.at+1 < n && s[l.at+1] == '-':
			// A comment runs to the end of the line.
			end := strings.IndexByte(s[l.at:], '\n')
			if end < 0 {
				l.skipTo(n)
			} else {
				l.skipTo(l.at + end)
			}

		case r == '\'':
			// A string; a quote inside it is written twice. Its bytes are kept as they are.
			var sb strings.Builder
			i := l.at + 1
			seg := i
			for {
				q := strings.IndexByte(s[i:], '\'')
				if q < 0 {
					return nil, syntax("unterminated string", startPos)
				}
				i += q + 1
				if i < n && s[i] == '\'' {
					sb.WriteString(s[seg:i])
					i++
					seg = i
					continue
				}
				break
			}
			text := s[seg : i-1]
			if sb.Len() > 0 {
				sb.WriteString(text)
				text = sb.String()
			}
			l.skipTo(i)
			out = append(out, token{tString, text, startPos})

		case r == ':':
			i := l.at + 1
			for {
				c, cw := l.peek(i)
				if cw == 0 || !isWordPart(c) {
					break
				}
				i += cw
			}
			if i == start+1 {
				return nil, syntax("parameter name expected after ':'", startPos)
			}
			l.skipTo(i)
			out = append(out, token{tParam, s[start+1 : i], startPos})

		case isLetter(r) || r == '_':
			i := l.at + w
			for {
				c, cw := l.peek(i)
				if cw == 0 || !isWordPart(c) {
					break
				}
				i += cw
			}
			l.skipTo(i)
			out = append(out, token{tWord, s[start:i], startPos})

		case isDigit(r) || ((r == '-' || r == '+' || r == '.') && l.startsNumber(l.at+w)):
			i := l.at + w
			prev := r
			for {
				c, cw := l.peek(i)
				if cw == 0 {
					break
				}
				if isDigit(c) || c == '.' || c == 'e' || c == 'E' || ((c == '+' || c == '-') && (prev == 'e' || prev == 'E')) {
					i += cw
					prev = c
				} else {
					break
				}
			}
			text := s[start:i]
			if !isJavaDecimal(text) {
				return nil, syntax("invalid number '"+text+"'", startPos)
			}
			l.skipTo(i)
			out = append(out, token{tNumber, text, startPos})

		case r == '(' || r == ')' || r == ',' || r == '=' || r == ';':
			l.skipTo(l.at + w)
			out = append(out, token{tSym, s[start : start+w], startPos})

		default:
			return nil, syntax("unexpected character '"+string(r)+"'", startPos)
		}
	}
	out = append(out, token{tEnd, "", l.pos})
	return out, nil
}

// startsNumber reports whether the character at byte offset i lets a sign or a point before
// it start a number: a digit or a point.
func (l *lexer) startsNumber(i int) bool {
	c, cw := l.peek(i)
	return cw != 0 && (isDigit(c) || c == '.')
}

// isJavaDecimal reports whether a number token is a decimal number as Java's
// Double.parseDouble accepts it: an optional sign, digits 0 to 9 with at most one point and at
// least one digit, and an optional exponent of e or E, an optional sign and at least one
// digit. (The token holds no other characters than digits, points, signs, e and E, so the
// other forms Java accepts, such as hexadecimal numbers, NaN and a type suffix, cannot occur.)
func isJavaDecimal(text string) bool {
	i, n := 0, len(text)
	if i < n && (text[i] == '+' || text[i] == '-') {
		i++
	}
	digits := 0
	for i < n && text[i] >= '0' && text[i] <= '9' {
		i++
		digits++
	}
	if i < n && text[i] == '.' {
		i++
		for i < n && text[i] >= '0' && text[i] <= '9' {
			i++
			digits++
		}
	}
	if digits == 0 {
		return false
	}
	if i < n && (text[i] == 'e' || text[i] == 'E') {
		i++
		if i < n && (text[i] == '+' || text[i] == '-') {
			i++
		}
		exp := 0
		for i < n && text[i] >= '0' && text[i] <= '9' {
			i++
			exp++
		}
		if exp == 0 {
			return false
		}
	}
	return i == n
}

// parseNumber returns the value of a number token as Java's Double.parseDouble does: a number
// too large for a float64 is an infinity and one too small is zero, without an error.
func parseNumber(text string) (float64, bool) {
	v, err := strconv.ParseFloat(text, 64)
	if err != nil {
		if ne, ok := err.(*strconv.NumError); !ok || ne.Err != strconv.ErrRange {
			return 0, false
		}
	}
	return v, true
}
