package engine

import (
	"bytes"
	"math"
	"slices"
	"strconv"
)

// OrderedMap is a map from text keys to values that remembers the order in which its keys were
// first put (a LinkedHashMap in the Java version). It is written as a JSON object with its
// keys in that order, so results read the same wherever they are printed.
//
// The values are what results are made of: nil, string, bool, int, int64, float64, []string,
// map[string]int, *OrderedMap, []any and map[string]any (the last two holding such values
// again). A float64 that is not a finite number is written as null.
//
// An OrderedMap that was handed out as part of a result is shared (a model result is kept and
// answers later requests) and must not be changed. The read methods accept a nil receiver,
// which behaves like an empty map.
type OrderedMap struct {
	keys   []string
	values map[string]any
}

// NewOrderedMap returns an empty map.
func NewOrderedMap() *OrderedMap {
	return &OrderedMap{values: map[string]any{}}
}

// Put sets the value of a key and returns the map. A key that is already present keeps its
// place in the order.
func (m *OrderedMap) Put(key string, value any) *OrderedMap {
	if m.values == nil {
		m.values = map[string]any{}
	}
	if _, ok := m.values[key]; !ok {
		m.keys = append(m.keys, key)
	}
	m.values[key] = value
	return m
}

// Get returns the value of a key, or nil when the key is absent (or its value is nil; see Has).
func (m *OrderedMap) Get(key string) any {
	if m == nil {
		return nil
	}
	return m.values[key]
}

// Has reports whether the key is present, whatever its value.
func (m *OrderedMap) Has(key string) bool {
	if m == nil {
		return false
	}
	_, ok := m.values[key]
	return ok
}

// Len returns the number of keys.
func (m *OrderedMap) Len() int {
	if m == nil {
		return 0
	}
	return len(m.keys)
}

// Keys returns the keys in the order they were first put. The caller owns the returned slice.
func (m *OrderedMap) Keys() []string {
	if m == nil {
		return nil
	}
	return slices.Clone(m.keys)
}

// ToMap returns the content as plain Go values, without the order: every OrderedMap, at any
// depth, becomes a map[string]any, and lists become []any of such values. The result is a
// copy.
func (m *OrderedMap) ToMap() map[string]any {
	out := make(map[string]any, m.Len())
	if m == nil {
		return out
	}
	for k, v := range m.values {
		out[k] = plainValue(v)
	}
	return out
}

// MarshalJSON writes the map as a JSON object with its keys in insertion order.
func (m *OrderedMap) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	if err := m.appendJSON(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (m *OrderedMap) appendJSON(buf *bytes.Buffer) error {
	if m == nil {
		buf.WriteString("null")
		return nil
	}
	buf.WriteByte('{')
	for i, k := range m.keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		appendJSONString(buf, k)
		buf.WriteByte(':')
		if err := appendJSONValue(buf, m.values[k]); err != nil {
			return err
		}
	}
	buf.WriteByte('}')
	return nil
}

// plainValue is the value without ordered maps; see OrderedMap.ToMap.
func plainValue(v any) any {
	switch x := v.(type) {
	case *OrderedMap:
		if x == nil {
			return nil
		}
		return x.ToMap()
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = plainValue(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = plainValue(e)
		}
		return out
	default:
		return v
	}
}

// appendJSONValue writes one value of a result. Maps that are not ordered are written with
// their keys sorted, and a number that is not finite as null, as the Java version wrote them.
func appendJSONValue(buf *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case nil:
		buf.WriteString("null")
	case string:
		appendJSONString(buf, x)
	case bool:
		buf.WriteString(strconv.FormatBool(x))
	case int:
		buf.WriteString(strconv.Itoa(x))
	case int32:
		buf.WriteString(strconv.FormatInt(int64(x), 10))
	case int64:
		buf.WriteString(strconv.FormatInt(x, 10))
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			buf.WriteString("null")
			return nil
		}
		b, err := marshalJSON(x)
		if err != nil {
			return err
		}
		buf.Write(b)
	case *OrderedMap:
		return x.appendJSON(buf)
	case map[string]any:
		if x == nil {
			buf.WriteString("null")
			return nil
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			appendJSONString(buf, k)
			buf.WriteByte(':')
			if err := appendJSONValue(buf, x[k]); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
	case []any:
		buf.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := appendJSONValue(buf, e); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
	case []map[string]any:
		buf.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := appendJSONValue(buf, e); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
	case []string:
		buf.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				buf.WriteByte(',')
			}
			appendJSONString(buf, e)
		}
		buf.WriteByte(']')
	default:
		b, err := marshalJSON(v)
		if err != nil {
			return err
		}
		buf.Write(b)
	}
	return nil
}
