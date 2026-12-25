package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/snclabs/plant-flow/internal/engine"
)

// Reading of request bodies. A body is one JSON object, read key by key.
//
// The typed accessors report an absent key and a JSON null as "not there", and refuse a value
// of another type with status 400 and the code BAD_JSON: a field that is present but wrong
// must not be read as if it were absent. Keys are matched exactly, and of a key given twice
// the last one counts.

// maxJSONDepth is how deep the values of a body may be nested (the limit of the Java reader):
// the body itself is at depth 0, and a value at a depth above this limit is refused.
const maxJSONDepth = 64

// jsonBody is the JSON object of a request.
type jsonBody map[string]json.RawMessage

func badJSON(message string) *engine.Error {
	return engine.BadRequest("BAD_JSON", message)
}

func wrongType(key, wanted string) *engine.Error {
	return badJSON("'" + key + "' must be " + wanted)
}

// parseBody reads the bytes of a body as a JSON object. Text that is not JSON, a JSON value
// that is not an object, values nested deeper than maxJSONDepth and numbers too large for a
// float64 are refused with BAD_JSON, wherever in the body they are.
func parseBody(data []byte) (jsonBody, error) {
	var probe json.RawMessage
	if err := json.Unmarshal(data, &probe); err != nil {
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			return nil, badJSON(err.Error() + " at offset " + strconv.FormatInt(syntax.Offset, 10))
		}
		return nil, badJSON(err.Error())
	}
	if err := checkJSONLimits(data); err != nil {
		return nil, err
	}
	if jsonKind(data) != '{' {
		return nil, badJSON("expected a JSON object")
	}
	var b jsonBody
	if err := json.Unmarshal(data, &b); err != nil {
		return nil, badJSON(err.Error())
	}
	return b, nil
}

// isNumberByte reports whether c can be part of a JSON number.
func isNumberByte(c byte) bool {
	return c >= '0' && c <= '9' || c == '-' || c == '+' || c == '.' || c == 'e' || c == 'E'
}

// skipString returns the offset after the JSON string that starts at data[i]. data must be
// valid JSON.
func skipString(data []byte, i int) int {
	i++
	for i < len(data) && data[i] != '"' {
		if data[i] == '\\' {
			i++
		}
		i++
	}
	return i + 1
}

// checkJSONLimits walks over valid JSON and refuses what the Java reader refused although it
// is JSON: values nested too deep, and numbers no float64 can hold.
func checkJSONLimits(data []byte) error {
	depth := 0 // the number of objects and arrays that are open
	for i := 0; i < len(data); {
		c := data[i]
		switch {
		case c == '}' || c == ']':
			depth--
			i++
			continue
		case c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == ',' || c == ':':
			i++
			continue
		}
		// A value (or a key, which has a value at the same depth) starts here.
		if depth > maxJSONDepth {
			return badJSON("nesting too deep at offset " + strconv.Itoa(i))
		}
		switch {
		case c == '{' || c == '[':
			depth++
			i++
		case c == '"':
			i = skipString(data, i)
		case c == '-' || (c >= '0' && c <= '9'):
			start := i
			exponent := false
			for i < len(data) && isNumberByte(data[i]) {
				exponent = exponent || data[i] == 'e' || data[i] == 'E'
				i++
			}
			// Only a number with an exponent or with hundreds of digits can be too large.
			if exponent || i-start > 300 {
				if d, err := strconv.ParseFloat(string(data[start:i]), 64); err != nil || math.IsInf(d, 0) {
					return badJSON("number out of range at offset " + strconv.Itoa(start))
				}
			}
		default:
			// true, false or null.
			for i < len(data) && data[i] >= 'a' && data[i] <= 'z' {
				i++
			}
		}
	}
	return nil
}

// value returns the raw value of key, or nil when the key is absent or null.
func (b jsonBody) value(key string) []byte {
	v := bytes.TrimSpace(b[key])
	if len(v) == 0 || v[0] == 'n' {
		return nil
	}
	return v
}

// str returns a text field, nil when it is absent.
func (b jsonBody) str(key string) (*string, error) {
	v := b.value(key)
	if v == nil {
		return nil, nil
	}
	s, ok := unquoteJSON(v)
	if !ok {
		return nil, wrongType(key, "a string")
	}
	return &s, nil
}

// boolean returns a flag, nil when it is absent.
func (b jsonBody) boolean(key string) (*bool, error) {
	v := b.value(key)
	if v == nil {
		return nil, nil
	}
	switch string(v) {
	case "true":
		t := true
		return &t, nil
	case "false":
		f := false
		return &f, nil
	}
	return nil, wrongType(key, "true or false")
}

// num returns a number field, nil when it is absent.
func (b jsonBody) num(key string) (*float64, error) {
	v := b.value(key)
	if v == nil {
		return nil, nil
	}
	if v[0] != '-' && (v[0] < '0' || v[0] > '9') {
		return nil, wrongType(key, "a number")
	}
	d, err := strconv.ParseFloat(string(v), 64)
	if err != nil {
		return nil, wrongType(key, "a number")
	}
	return &d, nil
}

// whole returns a whole-number field, nil when it is absent. A number written with a fraction
// or an exponent is accepted when its value is whole.
func (b jsonBody) whole(key string) (*int64, error) {
	v := b.value(key)
	if v == nil {
		return nil, nil
	}
	if v[0] != '-' && (v[0] < '0' || v[0] > '9') {
		return nil, wrongType(key, "a whole number")
	}
	if l, err := strconv.ParseInt(string(v), 10, 64); err == nil {
		return &l, nil
	}
	d, err := strconv.ParseFloat(string(v), 64)
	if err != nil || d != math.Trunc(d) || math.Abs(d) >= 9e15 {
		return nil, wrongType(key, "a whole number")
	}
	l := int64(d)
	return &l, nil
}

// object returns the value of key as an object, nil when it is absent. Its values are
// map[string]any, []any, string, json.Number, bool and nil, as a json.Decoder with UseNumber
// reads them, with one difference: see decodeJSON.
func (b jsonBody) object(key string) (map[string]any, error) {
	v := b.value(key)
	if v == nil {
		return nil, nil
	}
	if v[0] != '{' {
		return nil, wrongType(key, "an object")
	}
	m, _ := decodeJSON(v).(map[string]any)
	return m, nil
}

// array returns the raw value of key if it is an array, nil when it is absent. Read its
// elements with eachElement.
func (b jsonBody) array(key string) (json.RawMessage, error) {
	v := b.value(key)
	if v == nil {
		return nil, nil
	}
	if v[0] != '[' {
		return nil, wrongType(key, "an array")
	}
	return v, nil
}

// eachElement calls f with every element of a JSON array, in order, until f returns false or
// an error. The elements are read one at a time, so that an array of very many small elements
// does not have to be held as a whole in a second form.
func eachElement(array json.RawMessage, f func(element json.RawMessage) (bool, error)) error {
	dec := json.NewDecoder(bytes.NewReader(array))
	if _, err := dec.Token(); err != nil { // the opening bracket
		return badJSON(err.Error())
	}
	for dec.More() {
		var element json.RawMessage
		if err := dec.Decode(&element); err != nil {
			return badJSON(err.Error())
		}
		more, err := f(element)
		if err != nil || !more {
			return err
		}
	}
	return nil
}

// decodeJSON reads valid JSON into Go values: an object as map[string]any, an array as
// []any, a number as json.Number, and strings, true, false and null as string, bool and nil.
// That is what a json.Decoder with UseNumber gives, with one difference: text that is not
// valid Unicode (see unquoteJSON) is kept as it is, in keys and in values, where the decoder
// of the standard library would silently replace it and so turn one id into another.
//
// raw must be valid JSON, nested no deeper than checkJSONLimits allows.
func decodeJSON(raw []byte) any {
	r := valueReader{data: raw}
	return r.value()
}

// valueReader walks over valid JSON.
type valueReader struct {
	data []byte
	at   int
}

func (r *valueReader) space() {
	for r.at < len(r.data) {
		switch r.data[r.at] {
		case ' ', '\t', '\r', '\n':
			r.at++
		default:
			return
		}
	}
}

func (r *valueReader) text() string {
	start := r.at
	r.at = skipString(r.data, r.at)
	s, _ := unquoteJSON(r.data[start:r.at])
	return s
}

func (r *valueReader) value() any {
	r.space()
	switch c := r.data[r.at]; c {
	case '{':
		r.at++
		m := map[string]any{}
		r.space()
		if r.data[r.at] == '}' {
			r.at++
			return m
		}
		for {
			r.space()
			key := r.text()
			r.space()
			r.at++ // the colon
			m[key] = r.value()
			r.space()
			r.at++ // a comma, or the closing brace
			if r.data[r.at-1] == '}' {
				return m
			}
		}
	case '[':
		r.at++
		l := []any{}
		r.space()
		if r.data[r.at] == ']' {
			r.at++
			return l
		}
		for {
			l = append(l, r.value())
			r.space()
			r.at++ // a comma, or the closing bracket
			if r.data[r.at-1] == ']' {
				return l
			}
		}
	case '"':
		return r.text()
	case 't':
		r.at += len("true")
		return true
	case 'f':
		r.at += len("false")
		return false
	case 'n':
		r.at += len("null")
		return nil
	default:
		start := r.at
		for r.at < len(r.data) && isNumberByte(r.data[r.at]) {
			r.at++
		}
		return json.Number(r.data[start:r.at])
	}
}

// unquoteJSON decodes a JSON string token; it reports false when tok is not one.
//
// It differs from encoding/json in one point. Text that is not valid Unicode, which is half of
// a surrogate pair written as an escape or raw bytes that are not UTF-8, is replaced by U+FFFD
// there, silently turning one name into another. Here it is kept as bytes that are not valid
// UTF-8, so that the checks of ids and names can refuse it. (The engine and the model read
// their own input the same way.)
func unquoteJSON(tok []byte) (string, bool) {
	if len(tok) < 2 || tok[0] != '"' || tok[len(tok)-1] != '"' {
		return "", false
	}
	text := tok[1 : len(tok)-1]
	if bytes.IndexByte(text, '\\') < 0 {
		return string(text), true
	}
	buf := make([]byte, 0, len(text))
	for i := 0; i < len(text); {
		c := text[i]
		i++
		if c != '\\' {
			buf = append(buf, c)
			continue
		}
		if i >= len(text) {
			return "", false
		}
		e := text[i]
		i++
		switch e {
		case '"', '\\', '/':
			buf = append(buf, e)
		case 'b':
			buf = append(buf, '\b')
		case 'f':
			buf = append(buf, '\f')
		case 'n':
			buf = append(buf, '\n')
		case 'r':
			buf = append(buf, '\r')
		case 't':
			buf = append(buf, '\t')
		case 'u':
			u, ok := hex4(text[i:])
			if !ok {
				return "", false
			}
			i += 4
			if !utf16.IsSurrogate(u) {
				buf = utf8.AppendRune(buf, u)
				continue
			}
			if u < 0xdc00 && i+6 <= len(text) && text[i] == '\\' && text[i+1] == 'u' {
				if low, ok := hex4(text[i+2:]); ok && low >= 0xdc00 && low <= 0xdfff {
					buf = utf8.AppendRune(buf, utf16.DecodeRune(u, low))
					i += 6
					continue
				}
			}
			// Half a character. Its three-byte form is not valid UTF-8.
			buf = append(buf, 0xe0|byte(u>>12), 0x80|byte(u>>6)&0x3f, 0x80|byte(u)&0x3f)
		default:
			return "", false
		}
	}
	return string(buf), true
}

// hex4 reads four hexadecimal digits.
func hex4(b []byte) (rune, bool) {
	if len(b) < 4 {
		return 0, false
	}
	var r rune
	for _, c := range b[:4] {
		switch {
		case c >= '0' && c <= '9':
			c -= '0'
		case c >= 'a' && c <= 'f':
			c -= 'a' - 10
		case c >= 'A' && c <= 'F':
			c -= 'A' - 10
		default:
			return 0, false
		}
		r = r<<4 | rune(c)
	}
	return r, true
}
