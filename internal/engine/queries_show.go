package engine

import (
	"slices"

	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/layout"
)

// ShowScenarios lists the scenarios, sorted by name. The field "value" is a []any of
// *OrderedMap, one per scenario, with "name", "base", "topology", "patches", "revision",
// "copiedBlocks", "totalBlocks", "copiedBytes", "linkOverrides" and "solved" (the status of
// the model result of the present revision, or "not_solved").
func (q *Queries) ShowScenarios() *QueryResult {
	list := []any{}
	for _, sc := range q.allScenarios() {
		list = append(list, sc.describe())
	}
	return newPlainResult("SHOW_SCENARIOS").put("status", "valid").put("value", list)
}

// describeOrder is the order in which the keys of DB.Describe are shown.
var describeOrder = []string{
	"snapshot", "topology", "layout", "policy", "assets", "links", "zones", "blockNodes",
	"verifiedTree", "treeReason", "watermark", "persistent", "scenarios", "scenarioBytes",
	"retainedVersions", "stats", "health", "recovery", "accessLog",
}

// ShowSnapshot describes the current state; the field "detail" holds what DB.Describe returns.
func (q *Queries) ShowSnapshot() *QueryResult {
	s := q.db.Current()
	described := q.db.Describe()
	d := NewOrderedMap()
	for _, k := range describeOrder {
		if v, ok := described[k]; ok {
			d.Put(k, v)
		}
	}
	rest := make([]string, 0)
	for k := range described {
		if !d.Has(k) {
			rest = append(rest, k)
		}
	}
	slices.Sort(rest)
	for _, k := range rest {
		d.Put(k, described[k])
	}
	return q.result("SHOW_SNAPSHOT", s).put("status", "valid").put("detail", d)
}

// ShowVersions lists the retained data versions; the field "value" holds what DB.Versions
// returns.
func (q *Queries) ShowVersions() *QueryResult {
	return newPlainResult("SHOW_VERSIONS").put("status", "valid").put("value", q.db.Versions())
}

// ShowLayout describes the layout in use and the layout epochs on record.
func (q *Queries) ShowLayout() *QueryResult {
	s := q.db.Current()
	l := s.Layout
	d := NewOrderedMap()
	d.Put("policy", l.Policy.Label())
	d.Put("blockNodes", l.BlockNodes)
	d.Put("blocks", l.BlockCount())
	d.Put("bytes", l.Bytes())
	d.Put("edgeCut", layout.EdgeCut(l))
	d.Put("links", l.M)
	d.Put("buildNanos", l.BuildNanos)
	d.Put("verifiedTree", l.Tree != nil)
	d.Put("subtreesContiguous", l.Tree != nil && l.Tree.Contiguous)
	d.Put("epochs", q.db.Epochs())
	return q.result("SHOW_LAYOUT", s).put("status", "valid").put("detail", d)
}

// ------------------------------------------------------------- EXPLAIN ---

func tagged(value any, kind string) *OrderedMap {
	return NewOrderedMap().Put("value", value).Put("kind", kind)
}

func (q *Queries) explain(s *Snapshot, target string, slots []int32, cacheScope string) *QueryResult {
	l := s.Layout
	d := NewOrderedMap()
	d.Put("layout", l.Policy.Label())
	d.Put("blockNodes", l.BlockNodes)
	d.Put("assets", len(slots))
	// Estimated from the layout; counted, not measured on hardware.
	blocks := layout.BlocksTouched(l, slots)
	d.Put("blockReads", tagged(blocks, "estimated"))
	d.Put("contiguousRuns", tagged(layout.Runs(l, slots), "estimated"))
	d.Put("bytesScanned", tagged(int64(blocks)*int64(l.BlockNodes)*9, "estimated"))
	d.Put("splitPairs", tagged(layout.SplitPairs(l, slots), "estimated"))
	d.Put("rebuildCost", tagged(l.BuildNanos, "measured_nanos"))
	d.Put("cacheScope", cacheScope)
	// Hardware cache-miss counters are not read by this build, so no llcMisses field is given.
	r := q.result("EXPLAIN_LOCALITY", s).put("target", target).put("status", "valid")
	r.put("detail", d)
	return r
}

func slotsOf(l *layout.Layout, physical []int32) []int32 {
	slots := make([]int32, len(physical))
	for i, p := range physical {
		slots[i] = l.Slot[p]
	}
	return slots
}

// ExplainAggZone estimates what an aggregate over a zone reads in the layout of a version.
func (q *Queries) ExplainAggZone(zone, metricName string, version *int64) (*QueryResult, error) {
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
	cacheScope := "query_class"
	if m == metricDemand {
		cacheScope = "zone_sum_cache"
	}
	return q.explain(s, "AGG_ZONE('"+zone+"','"+metricName+"')", slotsOf(s.Layout, s.Layout.ZoneMembers[z]), cacheScope), nil
}

// ExplainTrace estimates what a trace reads in the layout of a version. kind and direction are
// as for Trace.
func (q *Queries) ExplainTrace(from, kind, direction string, version *int64) (*QueryResult, error) {
	dir, _, err := parseDirection(direction)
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
	starts, err := q.starts(s, from, kind, false)
	if err != nil {
		return nil, err
	}
	visited := kernel.Reach(s.Layout, s.Open, starts, dir)
	r := q.explain(s, "TRACE CONNECTIONS FROM '"+from+"'", slotsOf(s.Layout, visited), "query_class")
	r.Detail().Put("edgeCut", tagged(layout.EdgeCut(s.Layout), "estimated"))
	return r, nil
}

// ExplainSubtree estimates what a subtree sum reads in the layout of a version. Only for a
// verified tree.
func (q *Queries) ExplainSubtree(asset string, version *int64) (*QueryResult, error) {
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
	tree := s.Layout.Tree
	if tree == nil {
		return nil, Conflict("NOT_A_TREE", "SUBTREE_SUM needs a verified tree: "+s.Layout.TreeReason)
	}
	p := s.Layout.Phys[slot]
	physical := tree.Pre[tree.Tin[p] : tree.Tin[p]+tree.Size[p]]
	r := q.explain(s, "SUBTREE_SUM('"+asset+"')", slotsOf(s.Layout, physical), "subtree_index")
	r.Detail().Put("subtreeContiguous", tree.Contiguous)
	return r, nil
}
