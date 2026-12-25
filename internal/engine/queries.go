package engine

import (
	"slices"
	"strings"

	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/state"
)

// traceListLimit is the largest number of asset ids a trace lists (Queries.LIST_LIMIT in Java).
const traceListLimit = 100

// Queries is the read side: aggregates, connectivity, subtree sums, virtual scenarios and
// model runs. Every operation pins one snapshot, computes from it alone, and returns the
// result contract.
//
// Arguments that may be left out are passed like this: a data version is a *int64, nil for the
// latest; a text argument (a model, a start kind, a direction, an evaluation mode) is the
// empty string. Refusals are returned as *Error with the status and code of the Java version.
// The methods may be called from several goroutines.
type Queries struct {
	db *DB
}

// Patch is one change of a scenario: a field value of an asset, or the open state of a link.
// Make one with PatchValue or PatchLink.
//
// A patch with a Link or an Open flag is a link patch; any other is a value patch and needs
// Asset, Field and Value.
type Patch struct {
	// Asset is the id of the asset whose field is set.
	Asset string
	// Field is the field that is set; nil is refused.
	Field *state.Field
	// Value is the new value in the unit of the field; nil is refused.
	Value *float64
	// Link is the id of the link that is opened or closed.
	Link string
	// Open is the virtual open state of Link.
	Open *bool
}

// PatchValue returns the patch that sets a field of an asset (Patch.value in Java).
func PatchValue(asset string, field state.Field, value float64) Patch {
	return Patch{Asset: asset, Field: &field, Value: &value}
}

// PatchLink returns the patch that opens or closes a link inside a scenario (Patch.link in
// Java).
func PatchLink(link string, open bool) Patch {
	return Patch{Link: link, Open: &open}
}

// metric is what AGG_ZONE can compute.
type metric uint8

const (
	metricDemand metric = iota
	metricAvgPressure
	metricMinPressure
	metricMaxPressure
	metricAvgTemperature
	metricMinTemperature
	metricMaxTemperature
	metricAssetCount
)

func parseMetric(name string) (metric, error) {
	if name == "" {
		return 0, BadRequest("UNKNOWN_METRIC", "metric is missing")
	}
	switch strings.ToLower(name) {
	case "cooling_demand", "demand", "virtual_demand":
		return metricDemand, nil
	case "avg_pressure":
		return metricAvgPressure, nil
	case "min_pressure":
		return metricMinPressure, nil
	case "max_pressure":
		return metricMaxPressure, nil
	case "avg_temperature":
		return metricAvgTemperature, nil
	case "min_temperature":
		return metricMinTemperature, nil
	case "max_temperature":
		return metricMaxTemperature, nil
	case "asset_count":
		return metricAssetCount, nil
	}
	return 0, BadRequest("UNKNOWN_METRIC", "unknown metric '"+name+"'")
}

// result starts the result of an operation on snapshot s.
func (q *Queries) result(op string, s *Snapshot) *QueryResult {
	r := newResult(op, s.Token, q.db.Current().Token)
	r.put("computedAt", q.db.cfg.Clock())
	return r
}

// zoneIndex returns the index of a zone in the topology of s.
func zoneIndex(s *Snapshot, zone string) (int32, error) {
	z := s.Topology.Zone(zone)
	if z < 0 {
		return -1, NotFound("UNKNOWN_ZONE", "no zone '"+zone+"' in "+s.Token.Topology())
	}
	return z, nil
}

// slotOf returns the slot of an asset in the topology of s.
func slotOf(s *Snapshot, asset string) (int32, error) {
	slot := s.Topology.Slot(asset)
	if slot < 0 {
		return -1, NotFound("UNKNOWN_ASSET", "no asset '"+asset+"' in "+s.Token.Topology())
	}
	return slot, nil
}

// ------------------------------------------------------------- AGG_ZONE ---

func fillSum(r *QueryResult, agg kernel.SumAgg, source string) {
	quality := agg.Quality()
	// With no usable member there is no sum to report: the value is absent, not zero.
	if quality == "empty" {
		r.put("value", nil)
	} else {
		r.put("value", state.FromFixed(agg.Sum))
	}
	r.put("unit", state.Demand.Unit())
	r.put("quality", quality)
	r.put("status", "valid")
	d := NewOrderedMap()
	d.Put("members", agg.Members)
	d.Put("usable", agg.Usable)
	d.Put("missing", agg.Missing())
	d.Put("uncertain", agg.Unclean)
	d.Put("source", source)
	r.put("detail", d)
}

func fillFloat(r *QueryResult, m metric, agg kernel.FloatAgg, field state.Field) {
	var v float64
	switch m {
	case metricAvgPressure, metricAvgTemperature:
		v = agg.Mean()
	case metricMinPressure, metricMinTemperature:
		v = agg.Min
	default:
		v = agg.Max
	}
	if agg.Usable == 0 {
		r.put("value", nil)
	} else {
		r.put("value", v)
	}
	r.put("unit", field.Unit())
	r.put("quality", agg.Quality())
	r.put("status", "valid")
	d := NewOrderedMap()
	d.Put("members", agg.Members)
	d.Put("usable", agg.Usable)
	d.Put("missing", agg.Members-agg.Usable)
	d.Put("uncertain", agg.Unclean)
	d.Put("source", "scan")
	r.put("detail", d)
}

func fillCount(r *QueryResult, members int) {
	r.put("value", members).put("unit", "assets").put("quality", "complete").put("status", "valid")
}

func floatField(m metric) state.Field {
	switch m {
	case metricAvgPressure, metricMinPressure, metricMaxPressure:
		return state.Pressure
	default:
		return state.Temperature
	}
}

// AggZone aggregates one zone at the latest (version nil) or a retained data version. The
// metric is one of cooling_demand (also demand, virtual_demand), avg_pressure, min_pressure,
// max_pressure, avg_temperature, min_temperature, max_temperature and asset_count, in any
// letter case.
func (q *Queries) AggZone(zone, metricName string, version *int64) (*QueryResult, error) {
	m, err := parseMetric(metricName)
	if err != nil {
		return nil, err
	}
	pin, err := q.db.Pin(version)
	if err != nil {
		return nil, err
	}
	defer pin.Close()
	s := pin.Snapshot
	z, err := zoneIndex(s, zone)
	if err != nil {
		return nil, err
	}
	r := q.result("AGG_ZONE", s).put("zone", zone).put("metric", metricName).put("inputs", "observed")
	// The access log is what a layout is chosen from, so it records only work that reads the
	// members in their physical order. A sum taken from the snapshot costs the same anywhere.
	switch m {
	case metricDemand:
		q.db.accessLog.ServedWithoutScan()
		fillSum(r, s.ZoneDemand[z], "zone_sum_cache")
	case metricAssetCount:
		q.db.accessLog.ServedWithoutScan()
		fillCount(r, len(s.Layout.ZoneMembers[z]))
	default:
		q.db.accessLog.AggZone(zone)
		f := floatField(m)
		agg, err := kernel.AggFloat(s.State, s.Layout.ZoneMembers[z], f)
		if err != nil {
			return nil, err
		}
		fillFloat(r, m, agg, f)
	}
	return r, nil
}

// ---------------------------------------------------------- SUBTREE_SUM ---

func subtreeScan(s *Snapshot, p int32) kernel.SumAgg {
	tree := s.Layout.Tree
	from := tree.Tin[p]
	to := from + tree.Size[p]
	if tree.Contiguous {
		return kernel.SumDemandRange(s.State, from, to)
	}
	return kernel.SumDemandGather(s.State, tree.Pre, from, to)
}

// SubtreeSum returns the exact demand sum of the subtree below an asset. Only for a verified
// tree; any other network is refused with status 409 and the code NOT_A_TREE.
func (q *Queries) SubtreeSum(asset string, version *int64) (*QueryResult, error) {
	pin, err := q.db.Pin(version)
	if err != nil {
		return nil, err
	}
	defer pin.Close()
	s := pin.Snapshot
	slot, err := slotOf(s, asset)
	if err != nil {
		return nil, err
	}
	if s.Layout.Tree == nil {
		return nil, Conflict(
			"NOT_A_TREE",
			"SUBTREE_SUM needs a verified tree: "+s.Layout.TreeReason+
				"; use AGG_ZONE or TRACE CONNECTIONS on this network")
	}
	p := s.Layout.Phys[slot]
	agg, ok := q.db.subtreeFromIndex(s, p)
	source := "fenwick"
	if !ok {
		q.db.accessLog.Subtree(asset)
		agg = subtreeScan(s, p)
		source = "gather"
		if s.Layout.Tree.Contiguous {
			source = "block_summaries"
		}
	} else {
		q.db.accessLog.ServedWithoutScan()
	}
	r := q.result("SUBTREE_SUM", s).put("asset", asset).put("inputs", "observed")
	fillSum(r, agg, source)
	// The tree is the structure of the links, whatever their open state or direction: a
	// subtree below a closed valve is still summed. TRACE CONNECTIONS honours both.
	r.Detail().Put("scope", "structural_tree_ignores_link_state")
	return r, nil
}

// ------------------------------------------------------------ CONNECTED ---

// parseDirection returns the mask of a direction and the name it is reported under.
func parseDirection(direction string) (uint8, string, error) {
	if direction == "" {
		return kernel.Any, "any", nil
	}
	name := strings.ToLower(direction)
	switch name {
	case "any":
		return kernel.Any, name, nil
	case "downstream":
		return kernel.Downstream, name, nil
	case "upstream":
		return kernel.Upstream, name, nil
	}
	return 0, "", BadRequest("BAD_DIRECTION", "unknown direction '"+direction+"'")
}

// parseStartKind returns the kind of the start of a trace as starts takes it: "zone", "asset",
// or empty when none was given. The two words are accepted in any case of the letters A to Z;
// any other text is refused, so that a kind the engine does not know is never taken for an
// asset.
func parseStartKind(kind string) (string, error) {
	switch {
	case kind == "":
		return "", nil
	case equalFoldASCII(kind, "zone"):
		return "zone", nil
	case equalFoldASCII(kind, "asset"):
		return "asset", nil
	}
	return "", BadRequest("BAD_START_KIND", "unknown start kind '"+kind+"'; write ZONE or ASSET, or leave it out")
}

// equalFoldASCII reports whether s is the lower-case word, written in any case of the letters
// A to Z. No other character stands for a letter.
func equalFoldASCII(s, lower string) bool {
	if len(s) != len(lower) {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lower[i] {
			return false
		}
	}
	return true
}

// starts resolves the start of a trace: a zone (kind "zone"), an asset (kind "asset"), or
// whichever of the two exists (kind empty). kind is what parseStartKind returned. It returns
// physical indices that must not be modified.
func (q *Queries) starts(s *Snapshot, from, kind string, log bool) ([]int32, error) {
	isZone := s.Topology.Zone(from) >= 0
	isAsset := s.Topology.Slot(from) >= 0
	if kind == "" && isZone && isAsset {
		return nil, BadRequest("AMBIGUOUS_START", "'"+from+"' names both a zone and an asset; write ZONE or ASSET")
	}
	if kind == "zone" || (kind == "" && isZone) {
		z, err := zoneIndex(s, from)
		if err != nil {
			return nil, err
		}
		if log {
			q.db.accessLog.TraceZone(from)
		}
		return s.Layout.ZoneMembers[z], nil
	}
	slot, err := slotOf(s, from)
	if err != nil {
		return nil, err
	}
	if log {
		q.db.accessLog.TraceAsset(from)
	}
	return []int32{s.Layout.Phys[slot]}, nil
}

// fillTrace reports the visited assets. The ids are in the order of their bytes (the Java
// version sorted by UTF-16 code units, which differs for characters above U+FFFF only).
func fillTrace(r *QueryResult, s *Snapshot, visited []int32) {
	t := s.Topology
	supplies := []string{}
	zones := map[string]int{}
	ids := make([]string, len(visited))
	for i, p := range visited {
		slot := s.Layout.Slot[p]
		ids[i] = t.AssetIDs[slot]
		if t.Kinds[slot] == model.Supply {
			supplies = append(supplies, ids[i])
		}
		if zn, ok := t.ZoneName(slot); ok {
			zones[zn]++
		}
	}
	slices.Sort(ids)
	slices.Sort(supplies)
	r.put("value", len(visited)).put("unit", "assets").put("quality", "complete").put("status", "valid")
	// A path in the model is not a statement about flow, pressure or temperature.
	r.put("guarantee", "model_connectivity_only")
	d := NewOrderedMap()
	d.Put("reachedAssets", len(visited))
	d.Put("connectedToSupply", len(supplies) > 0)
	d.Put("supplies", supplies)
	d.Put("zones", zones)
	truncated := len(ids) > traceListLimit
	if truncated {
		ids = ids[:traceListLimit]
	}
	d.Put("assets", ids)
	d.Put("truncated", truncated)
	r.put("detail", d)
}

// Trace returns the assets reachable from a zone or an asset over open links, loops included.
// kind is "zone" or "asset", in any letter case, or empty for whichever of the two exists (a
// name that is both is then refused with AMBIGUOUS_START); any other kind is refused with
// status 400 and the code BAD_START_KIND. direction is "any" (also when empty), "downstream"
// or "upstream", in any letter case.
func (q *Queries) Trace(from, kind, direction string, version *int64) (*QueryResult, error) {
	dir, dirName, err := parseDirection(direction)
	if err != nil {
		return nil, err
	}
	if kind, err = parseStartKind(kind); err != nil {
		return nil, err
	}
	pin, err := q.db.Pin(version)
	if err != nil {
		return nil, err
	}
	defer pin.Close()
	s := pin.Snapshot
	starts, err := q.starts(s, from, kind, true)
	if err != nil {
		return nil, err
	}
	visited := kernel.Reach(s.Layout, s.Open, starts, dir)
	r := q.result("TRACE_CONNECTIONS", s).put("from", from).put("direction", dirName).put("inputs", "observed")
	fillTrace(r, s, visited)
	return r, nil
}

// Connected reports whether two assets are joined by open links, ignoring direction.
func (q *Queries) Connected(a, b string, version *int64) (*QueryResult, error) {
	pin, err := q.db.Pin(version)
	if err != nil {
		return nil, err
	}
	defer pin.Close()
	s := pin.Snapshot
	sa, err := slotOf(s, a)
	if err != nil {
		return nil, err
	}
	sb, err := slotOf(s, b)
	if err != nil {
		return nil, err
	}
	label := s.components()
	r := q.result("CONNECTED", s).put("a", a).put("b", b).put("inputs", "observed")
	r.put("value", label[s.Layout.Phys[sa]] == label[s.Layout.Phys[sb]]).put("unit", "boolean").put("quality", "complete").put("status", "valid")
	r.put("guarantee", "model_connectivity_only")
	return r, nil
}

// ---------------------------------------------------------------- SOLVE ---

// checkModel refuses a model name that is not registered. The empty name stands for the
// built-in model.
func checkModel(name string) error {
	if name == "" {
		return nil
	}
	switch strings.ToLower(name) {
	case "validated_model", "linear_network_v1", "linear-network-v1":
		return nil
	}
	return BadRequest("UNKNOWN_MODEL", "no model '"+name+"' is registered")
}

func fillSolve(r *QueryResult, o *SolveOutcome) {
	r.put("value", nil).put("unit", "kPa")
	// A run is only as good as what went into it: demand readings that are uncertain or late
	// make a valid run "uncertain", the way they do for a zone sum.
	uncertain, _ := o.Detail.Get("uncertainInputs").(int)
	quality := "partial"
	if o.Valid() {
		quality = "complete"
		if uncertain != 0 {
			quality = "uncertain"
		}
	}
	r.put("quality", quality)
	r.put("status", o.Status)
	r.put("modelVersion", o.ModelVersion)
	r.put("solvedAt", o.ComputedAtMillis)
	r.put("detail", o.Detail)
}

// solveBase returns the model result of a committed snapshot, running the model if it was not
// run yet.
func (q *Queries) solveBase(s *Snapshot) *SolveOutcome {
	if o := s.Solve.Load(); o != nil {
		return o
	}
	// One run per snapshot: requests that arrive while it computes wait for its result
	// instead of each starting the model again. Commits never take this lock.
	s.solveMu.Lock()
	defer s.solveMu.Unlock()
	if o := s.Solve.Load(); o != nil {
		return o
	}
	if q.db.cfg.BeforeSolve != nil {
		q.db.cfg.BeforeSolve()
	}
	o := runModel(s, s.State, s.Open, s.problem(), nil, q.db.cfg, 0)
	s.Solve.Store(o)
	return o
}

// SolveVersion runs the model on a committed snapshot: the latest (version nil) or a retained
// data version. model is empty for the built-in model, or one of its names. The run holds no
// database lock: sensor commits go on while it computes, and the result says which versions it
// used and whether they are still the latest.
func (q *Queries) SolveVersion(version *int64, model string) (*QueryResult, error) {
	if err := checkModel(model); err != nil {
		return nil, err
	}
	pin, err := q.db.Pin(version)
	if err != nil {
		return nil, err
	}
	defer pin.Close()
	s := pin.Snapshot
	o := q.solveBase(s)
	r := q.result("SOLVE", s).put("inputs", "model").put("basis", "observed")
	fillSolve(r, o)
	return r, nil
}
