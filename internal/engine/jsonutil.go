package engine

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// jsonObject is one JSON object of the API, read key by key.
//
// The typed accessors report an absent key and a JSON null as "not there", and refuse a value
// of another type with status 400 and the code BAD_JSON: a field that is present but wrong must
// not be read as if it were absent. Keys are matched exactly, and of a key given twice the last
// one counts.
type jsonObject map[string]json.RawMessage

// readJSONObject reads raw as a JSON object. The second result is false when raw is some other
// JSON value (or nothing at all), which callers report in their own words.
func readJSONObject(raw []byte) (jsonObject, bool, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return nil, false, nil
	}
	var obj jsonObject
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, false, BadRequest("BAD_JSON", err.Error())
	}
	return obj, true, nil
}

func wrongJSONType(key, wanted string) *Error {
	return BadRequest("BAD_JSON", "'"+key+"' must be "+wanted)
}

// value returns the raw value of key, or nil when the key is absent or null.
func (o jsonObject) value(key string) []byte {
	v := bytes.TrimSpace(o[key])
	if len(v) == 0 || v[0] == 'n' {
		return nil
	}
	return v
}

// str returns a text field; the second result is false when it is absent.
func (o jsonObject) str(key string) (string, bool, error) {
	v := o.value(key)
	if v == nil {
		return "", false, nil
	}
	s, ok := unquoteJSON(v)
	if !ok {
		return "", false, wrongJSONType(key, "a string")
	}
	return s, true, nil
}

// num returns a number field, nil when it is absent.
func (o jsonObject) num(key string) (*float64, error) {
	v := o.value(key)
	if v == nil {
		return nil, nil
	}
	if v[0] != '-' && (v[0] < '0' || v[0] > '9') {
		return nil, wrongJSONType(key, "a number")
	}
	d, err := strconv.ParseFloat(string(v), 64)
	if err != nil {
		if math.IsInf(d, 0) {
			return nil, BadRequest("BAD_JSON", "'"+key+"' is a number out of range")
		}
		return nil, wrongJSONType(key, "a number")
	}
	return &d, nil
}

// whole returns a whole-number field; the second result is false when it is absent. A number
// written with a fraction or an exponent is accepted when its value is whole.
func (o jsonObject) whole(key string) (int64, bool, error) {
	v := o.value(key)
	if v == nil {
		return 0, false, nil
	}
	if v[0] != '-' && (v[0] < '0' || v[0] > '9') {
		return 0, false, wrongJSONType(key, "a whole number")
	}
	if l, err := strconv.ParseInt(string(v), 10, 64); err == nil {
		return l, true, nil
	}
	d, err := strconv.ParseFloat(string(v), 64)
	if err != nil || d != math.Trunc(d) || math.Abs(d) >= 9e15 {
		return 0, false, wrongJSONType(key, "a whole number")
	}
	return int64(d), true, nil
}

// unquoteJSON decodes a JSON string token; it reports false when tok is not one.
//
// It differs from encoding/json in one point. Text that is not valid Unicode, which is half of
// a surrogate pair written as an escape (\ud800) or raw bytes that are not UTF-8, is replaced by
// U+FFFD there, silently turning one id into another. Here it is kept as bytes that are not
// valid UTF-8, so that the id checks can refuse it.
func unquoteJSON(tok []byte) (string, bool) {
	if len(tok) < 2 || tok[0] != '"' || tok[len(tok)-1] != '"' {
		return "", false
	}
	body := tok[1 : len(tok)-1]
	if bytes.IndexByte(body, '\\') < 0 {
		return string(body), true
	}
	buf := make([]byte, 0, len(body))
	for i := 0; i < len(body); {
		c := body[i]
		i++
		if c != '\\' {
			buf = append(buf, c)
			continue
		}
		if i >= len(body) {
			return "", false
		}
		e := body[i]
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
			r, ok := hex4(body[i:])
			if !ok {
				return "", false
			}
			i += 4
			if !utf16.IsSurrogate(r) {
				buf = utf8.AppendRune(buf, r)
				continue
			}
			if r < 0xdc00 && i+6 <= len(body) && body[i] == '\\' && body[i+1] == 'u' {
				if low, ok := hex4(body[i+2:]); ok && low >= 0xdc00 && low <= 0xdfff {
					buf = utf8.AppendRune(buf, utf16.DecodeRune(r, low))
					i += 6
					continue
				}
			}
			// Half a character. Its three-byte form is not valid UTF-8.
			buf = append(buf, 0xe0|byte(r>>12), 0x80|byte(r>>6)&0x3f, 0x80|byte(r)&0x3f)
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

// appendJSONString appends s as a JSON string. The characters <, > and & are written as they
// are, as the Java version wrote them.
func appendJSONString(buf *bytes.Buffer, s string) {
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	// A string always encodes; the encoder ends its output with a newline, which is cut again.
	_ = enc.Encode(s)
	buf.Truncate(buf.Len() - 1)
}

// marshalJSON is json.Marshal without the escaping of <, > and &.
func marshalJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}), nil
}

// negativeZeroAsJava rewrites every JSON number -0 in raw as -0.0 and returns the result (raw
// itself when there is none).
//
// encoding/json writes the float64 negative zero as -0. This package reads that back as
// negative zero, but the Java version reads a number without fraction or exponent as a whole
// number, which has no negative zero: the sign of a supply head of -0.0 would be lost if a
// data directory written here were opened by the Java version again. -0.0 is what the Java
// version wrote itself, and both read it as negative zero.
func negativeZeroAsJava(raw []byte) []byte {
	if !bytes.Contains(raw, []byte("-0")) {
		return raw
	}
	out := make([]byte, 0, len(raw)+8)
	inString := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		out = append(out, c)
		switch {
		case inString:
			if c == '\\' && i+1 < len(raw) {
				i++
				out = append(out, raw[i])
			} else if c == '"' {
				inString = false
			}
		case c == '"':
			inString = true
		case c == '-' && i+1 < len(raw) && raw[i+1] == '0':
			// The sign of an exponent (1e-07) is not the sign of a number, and a zero is the
			// whole number only if neither a fraction nor an exponent follows.
			exponent := i > 0 && (raw[i-1] == 'e' || raw[i-1] == 'E')
			whole := i+2 >= len(raw) || !strings.ContainsRune(".eE0123456789", rune(raw[i+2]))
			if !exponent && whole {
				i++
				out = append(out, '0', '.', '0')
			}
		}
	}
	return out
}
