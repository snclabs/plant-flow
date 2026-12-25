package model

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"
)

// record is one JSON object, read key by key.
//
// The typed accessors report an absent key and a JSON null as "not there", and refuse a value
// of another type with the code BAD_JSON: a field that is present but wrong must not be read as
// if it were absent. Keys are matched exactly, and of a key given twice the last one counts.
type record map[string]json.RawMessage

// readRecord reads raw as a JSON object. The second result is false when raw is some other
// JSON value (or nothing at all), which callers report in their own words.
func readRecord(raw []byte) (record, bool, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return nil, false, nil
	}
	var rec record
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, false, newError("BAD_JSON", err.Error())
	}
	return rec, true, nil
}

func wrongType(key, wanted string) *Error {
	return newError("BAD_JSON", "'"+key+"' must be "+wanted)
}

// value returns the raw value of key, or nil when the key is absent or null.
func (r record) value(key string) []byte {
	v := bytes.TrimSpace(r[key])
	if len(v) == 0 || v[0] == 'n' {
		return nil
	}
	return v
}

// str returns a text field, "" when it is absent.
func (r record) str(key string) (string, error) {
	v := r.value(key)
	if v == nil {
		return "", nil
	}
	s, ok := unquote(v)
	if !ok {
		return "", wrongType(key, "a string")
	}
	return s, nil
}

// num returns a number field, nil when it is absent.
func (r record) num(key string) (*float64, error) {
	v := r.value(key)
	if v == nil {
		return nil, nil
	}
	if v[0] != '-' && (v[0] < '0' || v[0] > '9') {
		return nil, wrongType(key, "a number")
	}
	d, err := strconv.ParseFloat(string(v), 64)
	if err != nil {
		if math.IsInf(d, 0) {
			return nil, newError("BAD_JSON", "'"+key+"' is a number out of range")
		}
		return nil, wrongType(key, "a number")
	}
	return &d, nil
}

// whole returns a whole-number field; the second result is false when it is absent. A number
// written with a fraction or an exponent is accepted when its value is whole.
func (r record) whole(key string) (int64, bool, error) {
	v := r.value(key)
	if v == nil {
		return 0, false, nil
	}
	if v[0] != '-' && (v[0] < '0' || v[0] > '9') {
		return 0, false, wrongType(key, "a whole number")
	}
	if l, err := strconv.ParseInt(string(v), 10, 64); err == nil {
		return l, true, nil
	}
	d, err := strconv.ParseFloat(string(v), 64)
	if err != nil || d != math.Trunc(d) || math.Abs(d) >= 9e15 {
		return 0, false, wrongType(key, "a whole number")
	}
	return int64(d), true, nil
}

// boolean returns a true/false field, nil when it is absent.
func (r record) boolean(key string) (*bool, error) {
	v := r.value(key)
	if v == nil {
		return nil, nil
	}
	var b bool
	switch string(v) {
	case "true":
		b = true
	case "false":
	default:
		return nil, wrongType(key, "true or false")
	}
	return &b, nil
}

// list returns an array field as its raw elements. The second result is false when the key is
// absent, null or not an array.
func (r record) list(key string) ([]json.RawMessage, bool, error) {
	v := r.value(key)
	if v == nil || v[0] != '[' {
		return nil, false, nil
	}
	items := []json.RawMessage{}
	if err := json.Unmarshal(v, &items); err != nil {
		return nil, false, newError("BAD_JSON", err.Error())
	}
	return items, true, nil
}

// unquote decodes a JSON string token; it reports false when tok is not one.
//
// It differs from encoding/json in one point. Text that is not valid Unicode, which is half of
// a surrogate pair written as an escape (\ud800) or raw bytes that are not UTF-8, is replaced by
// U+FFFD there, silently turning one id into another. Here it is kept as bytes that are not
// valid UTF-8, so that the id checks can refuse it.
func unquote(tok []byte) (string, bool) {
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
