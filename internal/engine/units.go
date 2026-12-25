package engine

import (
	"math"
	"strings"

	"github.com/snclabs/plant-flow/internal/state"
)

// convertUnit returns the value in the field's unit, or NaN if the unit is not known for the
// field. An empty unit means that none was given: only a status code needs none.
func convertUnit(field state.Field, value float64, unit string) float64 {
	if unit == "" {
		if field == state.Status {
			return value
		}
		return math.NaN()
	}
	// Characters up to the space character are cut from both ends, as String.trim did.
	u := strings.TrimFunc(unit, func(r rune) bool { return r <= ' ' })
	switch field {
	case state.Demand:
		switch u {
		case "L/min", "l/min", "LPM", "lpm":
			return value
		case "m3/h", "m³/h":
			return value * 1000.0 / 60.0
		case "L/s", "l/s":
			return value * 60.0
		}
	case state.Pressure:
		switch u {
		case "kPa":
			return value
		case "Pa":
			return value / 1000.0
		case "bar":
			return value * 100.0
		case "MPa":
			return value * 1000.0
		case "psi":
			return value * 6.894757293168361
		}
	case state.Temperature:
		switch u {
		case "degC", "C", "°C":
			return value
		case "K":
			return value - 273.15
		case "degF", "F", "°F":
			return (value - 32.0) * 5.0 / 9.0
		}
	case state.Status:
		if u == "" || u == "code" {
			return value
		}
	}
	return math.NaN()
}
