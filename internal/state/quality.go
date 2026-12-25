package state

// Quality of one stored value. A missing or bad value is never replaced by zero: it is left
// out of aggregates and reported as missing.
//
// A quality code is a uint8: one of the base codes Missing, Good, Uncertain and Bad, possibly
// with the Late bit set. The numeric values are stored on disk and must not change.
const (
	// Missing marks a value that is not there.
	Missing uint8 = 0
	// Good marks a value that can be used as it is.
	Good uint8 = 1
	// Uncertain marks a value that can be used but lowers the standing of what is computed
	// from it.
	Uncertain uint8 = 2
	// Bad marks a value that was reported but must not be used.
	Bad uint8 = 3

	// Late is set on a value that arrived after the watermark had passed its event time.
	Late uint8 = 0x80
)

// Base returns the quality code without the Late bit.
func Base(q uint8) uint8 {
	return q & 0x7f
}

// Usable reports whether the value may be used in a computation.
func Usable(q uint8) bool {
	b := q & 0x7f
	return b == Good || b == Uncertain
}

// Clean reports whether the value is usable and nothing lowers its standing.
func Clean(q uint8) bool {
	return q == Good
}

// IsLate reports whether the Late bit is set.
func IsLate(q uint8) bool {
	return q&0x80 != 0
}

// Label returns the name of a quality code: "good", "uncertain", "bad" or "missing", followed
// by "+late" when the Late bit is set.
func Label(q uint8) string {
	var s string
	switch q & 0x7f {
	case Good:
		s = "good"
	case Uncertain:
		s = "uncertain"
	case Bad:
		s = "bad"
	default:
		s = "missing"
	}
	if IsLate(q) {
		return s + "+late"
	}
	return s
}

// ParseQuality parses the name of a base quality ("good", "uncertain", "bad" or "missing",
// without regard to the case of ASCII letters). It returns the code and true, or -1 and false
// for an unknown word, including the empty string. The code is an int so that the caller can
// test it for being negative as the Java code did; convert it to uint8 before storing it.
//
// The Java function also took null, meaning "no quality given", and returned good for it. A Go
// string cannot be null: use ParseOptionalQuality where the quality may be absent.
func ParseQuality(s string) (int, bool) {
	switch lowerASCII(s) {
	case "good":
		return int(Good), true
	case "uncertain":
		return int(Uncertain), true
	case "bad":
		return int(Bad), true
	case "missing":
		return int(Missing), true
	}
	return -1, false
}

// ParseOptionalQuality is ParseQuality for a quality that may be absent: nil means good, as
// null did in Java. Any other input is parsed by ParseQuality.
func ParseOptionalQuality(s *string) (int, bool) {
	if s == nil {
		return int(Good), true
	}
	return ParseQuality(*s)
}
