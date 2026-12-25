package engine

import "strconv"

// SnapshotToken holds the three versions that identify what a result was computed from:
//
//   - TopologyVersion: assets, links and their attributes;
//   - DataVersion: committed sensor state;
//   - LayoutEpoch: the memory ordering and index mapping in use.
//
// A layout epoch changes how values are stored, never what they are: two tokens that differ
// only in the epoch describe the same data. Tokens can be compared with ==.
type SnapshotToken struct {
	// TopologyVersion counts the committed connection changes.
	TopologyVersion int64
	// DataVersion counts the committed batches of readings.
	DataVersion int64
	// LayoutEpoch numbers the memory layout.
	LayoutEpoch int64
}

// Snapshot returns the data version as it is shown: "V" and the number.
func (t SnapshotToken) Snapshot() string {
	return "V" + strconv.FormatInt(t.DataVersion, 10)
}

// Topology returns the topology version as it is shown: "T" and the number.
func (t SnapshotToken) Topology() string {
	return "T" + strconv.FormatInt(t.TopologyVersion, 10)
}

// Layout returns the layout epoch as it is shown: "E" and the number.
func (t SnapshotToken) Layout() string {
	return "E" + strconv.FormatInt(t.LayoutEpoch, 10)
}

// SameData reports whether both tokens describe the same topology and data.
func (t SnapshotToken) SameData(o SnapshotToken) bool {
	return t.TopologyVersion == o.TopologyVersion && t.DataVersion == o.DataVersion
}

// ToMap returns the three versions under the keys "topologyVersion", "dataVersion" and
// "layoutEpoch", each an int64.
func (t SnapshotToken) ToMap() map[string]any {
	return map[string]any{
		"topologyVersion": t.TopologyVersion,
		"dataVersion":     t.DataVersion,
		"layoutEpoch":     t.LayoutEpoch,
	}
}

// String returns the token as the Java record printed it.
func (t SnapshotToken) String() string {
	return "SnapshotToken[topologyVersion=" + strconv.FormatInt(t.TopologyVersion, 10) +
		", dataVersion=" + strconv.FormatInt(t.DataVersion, 10) +
		", layoutEpoch=" + strconv.FormatInt(t.LayoutEpoch, 10) + "]"
}
