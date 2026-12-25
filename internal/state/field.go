// Package state holds the per-asset state of the plant: the fields kept for every asset
// (Field), the quality code stored next to every value (the quality constants and functions)
// and the immutable, copy-on-write versions of the whole state (PlantState).
package state

import (
	"math"
	"strconv"
)

// Field is one of the state fields kept per asset. The numeric values are the ordinals of the
// Java enum (PRESSURE, TEMPERATURE, DEMAND, STATUS) and may be used to index per-field arrays
// of length NumFields.
type Field uint8

const (
	// Pressure is in kPa.
	Pressure Field = iota
	// Temperature is in degrees Celsius.
	Temperature
	// Demand is the cooling water demand in L/min. It is the additive field: values are kept
	// as whole thousandths (DemandScale) in an int64, so sums are exact and an incremental sum
	// equals a full recomputation bit for bit.
	Demand
	// Status is an equipment status code, 0..255.
	Status
)

// NumFields is the number of fields (the length of Fields()).
const NumFields = 4

// DemandScale is the number of stored demand units per L/min. It is an untyped constant, so it
// can be used in int64 and in float64 arithmetic alike.
const DemandScale = 1000

// DemandMax is the largest demand accepted for one asset, in L/min. Stored it is 1e9 units,
// and a network holds fewer than 2^31 assets, so no sum of accepted values can leave the range
// of an int64 (1e9 x 2^31 is about 2.1e18, below 9.2e18).
const DemandMax = 1e6

// Fields returns all fields in ordinal order: Pressure, Temperature, Demand, Status. The
// caller owns the returned slice.
func Fields() []Field {
	return []Field{Pressure, Temperature, Demand, Status}
}

// Unit returns the unit in which values of the field are reported: "kPa", "degC", "L/min" or
// "code".
func (f Field) Unit() string {
	switch f {
	case Pressure:
		return "kPa"
	case Temperature:
		return "degC"
	case Demand:
		return "L/min"
	case Status:
		return "code"
	}
	return ""
}

// Additive reports whether values of the field may be summed. Only Demand is additive.
func (f Field) Additive() bool {
	return f == Demand
}

// String returns the upper-case name of the field, as the Java enum constant was written
// ("PRESSURE", "TEMPERATURE", "DEMAND", "STATUS").
func (f Field) String() string {
	switch f {
	case Pressure:
		return "PRESSURE"
	case Temperature:
		return "TEMPERATURE"
	case Demand:
		return "DEMAND"
	case Status:
		return "STATUS"
	}
	return "Field(" + strconv.Itoa(int(f)) + ")"
}

// Label returns the lower-case name of the field ("pressure", "temperature", "demand",
// "status"). It is the name used in checkpoints and in the API.
func (f Field) Label() string {
	switch f {
	case Pressure:
		return "pressure"
	case Temperature:
		return "temperature"
	case Demand:
		return "demand"
	case Status:
		return "status"
	}
	return "field(" + strconv.Itoa(int(f)) + ")"
}

// ParseField parses a field name without regard to the case of ASCII letters. It accepts
// "pressure", "temperature", "demand", "cooling_demand", "virtual_demand" (all three mean
// Demand) and "status". The second result is false for any other text, including the empty
// string (where the Java version returned null).
func ParseField(s string) (Field, bool) {
	switch lowerASCII(s) {
	case "pressure":
		return Pressure, true
	case "temperature":
		return Temperature, true
	case "demand", "cooling_demand", "virtual_demand":
		return Demand, true
	case "status":
		return Status, true
	}
	return 0, false
}

// ToFixed converts a demand in L/min to stored units, rounding to the nearest unit with ties
// going up (the rounding of Java's Math.round, which for values that are not negative is also
// that of math.Round). NaN gives 0 and values outside the int64 range give the nearest int64.
func ToFixed(litersPerMinute float64) int64 {
	// The explicit conversion rounds the product to a float64 before it is used. Without it
	// the compiler may fuse the multiplication with the subtraction in roundHalfUp on some
	// architectures, and the result would differ from Java's by one unit for some inputs.
	return roundHalfUp(float64(litersPerMinute * DemandScale))
}

// FromFixed converts a demand in stored units to L/min.
func FromFixed(fixed int64) float64 {
	return float64(fixed) / DemandScale
}

// roundHalfUp is Java's Math.round(double): floor(x + 1/2) computed without rounding error,
// NaN mapped to 0 and the result clamped to the int64 range.
func roundHalfUp(x float64) int64 {
	if math.IsNaN(x) {
		return 0
	}
	f := math.Floor(x)
	// x - f is exact: it is the fractional part of x, or 0 once x has no fractional bits.
	if x-f >= 0.5 {
		f++
	}
	if f >= 1<<63 {
		return math.MaxInt64
	}
	if f <= -(1 << 63) {
		return math.MinInt64
	}
	return int64(f)
}

// lowerASCII lowers the ASCII letters of s and leaves every other byte alone. For the names
// parsed in this package this accepts exactly the strings that Java's
// toLowerCase(Locale.ROOT) maps to a name: the only other characters that lower to an ASCII
// letter are the Kelvin sign (to "k", which no name contains) and the dotted capital I (which
// Java lowers to two characters, so it never matched).
func lowerASCII(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if c := b[j]; c >= 'A' && c <= 'Z' {
					b[j] = c + ('a' - 'A')
				}
			}
			return string(b)
		}
	}
	return s
}
