package engine

// The outcomes of one event, as they appear in IngestReport.Outcomes. A refused event has
// IngestRejected followed by a colon and the reason, such as "rejected:unknown_asset".
const (
	// IngestApplied: the reading was stored.
	IngestApplied = "applied"
	// IngestCorrection: applied although it arrived after the watermark; the new version is a
	// revision.
	IngestCorrection = "correction"
	// IngestSuperseded: older than the value already stored for the same asset and field;
	// state is unchanged.
	IngestSuperseded = "superseded"
	// IngestDuplicate: an event with this id was seen before.
	IngestDuplicate = "duplicate"
	// IngestRejected: the event was refused.
	IngestRejected = "rejected"
)

// IngestReport says what happened to a batch of events. There is one outcome per event, in the
// order given.
type IngestReport struct {
	// Outcomes holds the outcome of each event.
	Outcomes []string
	// Applied counts the events that were applied.
	Applied int
	// Corrections counts the late events that were applied as corrections.
	Corrections int
	// Superseded counts the events older than what was stored.
	Superseded int
	// Duplicates counts the events whose id was seen before.
	Duplicates int
	// Rejected counts the events that were refused.
	Rejected int
	// Committed is true if a new data version was committed.
	Committed bool
	// Token names the latest snapshot after the batch.
	Token SnapshotToken
	// WatermarkMillis is the watermark after the batch, or NoWatermark.
	WatermarkMillis int64
}

func (r *IngestReport) add(outcome string) {
	r.Outcomes = append(r.Outcomes, outcome)
	switch outcome {
	case IngestApplied:
		r.Applied++
	case IngestCorrection:
		r.Corrections++
	case IngestSuperseded:
		r.Superseded++
	case IngestDuplicate:
		r.Duplicates++
	default:
		r.Rejected++
	}
}

// ToMap returns the report as the API shows it: "committed" (bool), "snapshot", "topology" and
// "layout" (strings), "applied", "corrections", "superseded", "duplicates" and "rejected"
// (int), "watermark" (int64, or nil before the first event) and "outcomes" ([]string).
func (r *IngestReport) ToMap() map[string]any {
	m := map[string]any{
		"committed":   r.Committed,
		"snapshot":    r.Token.Snapshot(),
		"topology":    r.Token.Topology(),
		"layout":      r.Token.Layout(),
		"applied":     r.Applied,
		"corrections": r.Corrections,
		"superseded":  r.Superseded,
		"duplicates":  r.Duplicates,
		"rejected":    r.Rejected,
		"watermark":   nil,
		"outcomes":    r.Outcomes,
	}
	if r.WatermarkMillis != NoWatermark {
		m["watermark"] = r.WatermarkMillis
	}
	return m
}
