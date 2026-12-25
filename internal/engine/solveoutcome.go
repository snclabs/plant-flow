package engine

// The values of SolveOutcome.Status.
const (
	// SolveValid marks a model result that may be used.
	SolveValid = "valid"
	// SolveInvalid marks a model result that must not be used; SolveOutcome.Reason says why.
	SolveInvalid = "invalid"
)

// SolveOutcome is a derived result of the model: what it was computed from, when, by which
// model, and whether it may be used. An outcome that did not converge or failed its checks is
// kept as invalid so that nobody mistakes it for an analysis result.
//
// An outcome is immutable once it was built; nothing reachable from it may be changed.
type SolveOutcome struct {
	// Token names the versions the model ran on.
	Token SnapshotToken
	// ComputedAtMillis is when the run started.
	ComputedAtMillis int64
	// ModelVersion names the model.
	ModelVersion string
	// Status is SolveValid or SolveInvalid.
	Status string
	// Reason is empty when valid; otherwise why the outcome must not be used.
	Reason string
	// HeadBySlot holds the head per asset slot of the snapshot's topology in kPa; nil when
	// nothing was solved.
	HeadBySlot []float64
	// Detail holds what is reported about the run.
	Detail *OrderedMap
	// Revision is the revision of the scenario this was solved for; 0 for a base snapshot.
	Revision int
}

// Valid reports whether the outcome may be used.
func (o *SolveOutcome) Valid() bool {
	return o.Status == SolveValid
}
