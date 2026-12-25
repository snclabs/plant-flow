package engine

import (
	"fmt"
	"math"
)

// QueryResult is the result contract: a value never travels without the versions it was
// computed from, its unit, its quality, its status, the kind of input behind it, and whether
// newer data exists.
//
// A result is a list of named fields in a fixed order. It is written as a JSON object with the
// fields in that order (json.Marshal of a *QueryResult does it); a field whose value is a
// float64 that is not a finite number is written as null. A result must not be changed once it
// was returned.
type QueryResult struct {
	fields OrderedMap
}

// newResult starts a result computed from the versions of token; latest names what is
// committed now.
func newResult(op string, token, latest SnapshotToken) *QueryResult {
	r := newPlainResult(op)
	r.put("snapshot", token.Snapshot())
	r.put("topology", token.Topology())
	r.put("layout", token.Layout())
	// A result is stale when newer topology or data has been committed since. A newer layout
	// epoch alone does not make it stale: the data is the same.
	r.put("stale", !token.SameData(latest))
	r.put("latest", latest.Snapshot()+"/"+latest.Topology())
	return r
}

// newPlainResult starts a result that belongs to no snapshot.
func newPlainResult(op string) *QueryResult {
	r := &QueryResult{}
	r.put("op", op)
	return r
}

func (r *QueryResult) put(key string, value any) *QueryResult {
	r.fields.Put(key, value)
	return r
}

// Get returns the value of a field, or nil when there is no such field (or it is null; see
// Has). Whole numbers are int or int64, other numbers float64.
func (r *QueryResult) Get(key string) any {
	return r.fields.Get(key)
}

// Has reports whether the result has the field, whatever its value.
func (r *QueryResult) Has(key string) bool {
	return r.fields.Has(key)
}

// Keys returns the names of the fields in their order. The caller owns the returned slice.
func (r *QueryResult) Keys() []string {
	return r.fields.Keys()
}

// Str returns a field as text: a string as it is, any other value as fmt.Sprint prints it,
// and the empty string for a field that is absent or null (where the Java version returned
// null).
func (r *QueryResult) Str(key string) string {
	switch v := r.fields.Get(key).(type) {
	case nil:
		return ""
	case string:
		return v
	default:
		return fmt.Sprint(v)
	}
}

// Num returns a field as a number, or NaN when it is absent, null or not a number.
func (r *QueryResult) Num(key string) float64 {
	return numberOf(r.fields.Get(key))
}

// numberOf returns v as a float64, or NaN when it is not a number.
func numberOf(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case int32:
		return float64(n)
	case int16:
		return float64(n)
	case int8:
		return float64(n)
	case uint8:
		return float64(n)
	case uint16:
		return float64(n)
	case uint32:
		return float64(n)
	case uint64:
		return float64(n)
	case uint:
		return float64(n)
	default:
		return math.NaN()
	}
}

// Stale reports whether newer topology or data than this result was computed from had been
// committed when it was made.
func (r *QueryResult) Stale() bool {
	stale, _ := r.fields.Get("stale").(bool)
	return stale
}

// Detail returns the field "detail", or nil when the result has none. It is shared with the
// result and must not be changed.
func (r *QueryResult) Detail() *OrderedMap {
	d, _ := r.fields.Get("detail").(*OrderedMap)
	return d
}

// ToMap returns the fields as plain Go values, without their order; see OrderedMap.ToMap. Use
// json.Marshal of the result itself to write it with the fields in order.
func (r *QueryResult) ToMap() map[string]any {
	return r.fields.ToMap()
}

// MarshalJSON writes the result as a JSON object with the fields in their order.
func (r *QueryResult) MarshalJSON() ([]byte, error) {
	return r.fields.MarshalJSON()
}
