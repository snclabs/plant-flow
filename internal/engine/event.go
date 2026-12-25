package engine

import "encoding/json"

// SensorEvent is one reading from the plant. Value is nil for an explicit "no value" report;
// such a reading marks the field missing and is never turned into zero.
type SensorEvent struct {
	// EventID identifies the event; events are deduplicated by it.
	EventID string
	// AssetID is the id of the asset the reading belongs to.
	AssetID string
	// Field is the name of the field, such as "demand" or "pressure".
	Field string
	// EventTimeMillis is when the reading was taken, in milliseconds since the epoch.
	EventTimeMillis int64
	// Value is the reading in Unit, or nil when there is none.
	Value *float64
	// Unit is the unit of Value; empty when none was given.
	Unit string
	// Quality is the reported quality ("good", "uncertain", "bad" or "missing"), or nil when
	// none was given, which stands for good when there is a value and for missing when there
	// is none.
	Quality *string
}

// NewEvent returns a reading of good quality (SensorEvent.of in Java).
func NewEvent(eventID, assetID, field string, eventTimeMillis int64, value float64, unit string) SensorEvent {
	quality := "good"
	return SensorEvent{EventID: eventID, AssetID: assetID, Field: field, EventTimeMillis: eventTimeMillis, Value: &value, Unit: unit, Quality: &quality}
}

// MissingEvent returns an explicit "no value" report (SensorEvent.missing in Java).
func MissingEvent(eventID, assetID, field string, eventTimeMillis int64) SensorEvent {
	quality := "missing"
	return SensorEvent{EventID: eventID, AssetID: assetID, Field: field, EventTimeMillis: eventTimeMillis, Quality: &quality}
}

// EventFromJSON reads one event from the form the HTTP API takes: an object with the keys
// "eventId", "assetId", "field", "unit" and "quality" (strings), "eventTime" (a whole number of
// milliseconds) and "value" (a number).
//
// A value that is not an object is refused with the code BAD_EVENT. A known key whose value has
// the wrong JSON type (for example "value": "1.5") is refused with the code BAD_JSON, never
// read as if it were absent; a null is the same as an absent key, and unknown keys are ignored.
// Both errors are *Error with status 400. Text that is not valid Unicode is not refused here:
// it is kept as it is, and Ingest refuses the event where it matters.
func EventFromJSON(raw json.RawMessage) (SensorEvent, error) {
	obj, ok, err := readJSONObject(raw)
	if err != nil {
		return SensorEvent{}, err
	}
	if !ok {
		return SensorEvent{}, BadRequest("BAD_EVENT", "an event must be an object")
	}
	var e SensorEvent
	if e.EventTimeMillis, _, err = obj.whole("eventTime"); err != nil {
		return SensorEvent{}, err
	}
	if e.EventID, _, err = obj.str("eventId"); err != nil {
		return SensorEvent{}, err
	}
	if e.AssetID, _, err = obj.str("assetId"); err != nil {
		return SensorEvent{}, err
	}
	if e.Field, _, err = obj.str("field"); err != nil {
		return SensorEvent{}, err
	}
	if e.Value, err = obj.num("value"); err != nil {
		return SensorEvent{}, err
	}
	if e.Unit, _, err = obj.str("unit"); err != nil {
		return SensorEvent{}, err
	}
	quality, given, err := obj.str("quality")
	if err != nil {
		return SensorEvent{}, err
	}
	if given {
		e.Quality = &quality
	}
	return e, nil
}
