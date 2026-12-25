// Package testkit holds the helpers shared by the tests of several packages: a reference model
// of the database (Oracle), random networks (Random, Topology, Scale) and the comparison of a
// database with the reference model, query by query (Verify, Sum, Trace). It is a normal
// package, but only tests import it.
package testkit

import (
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/model"
)

// This file is the reference model. It imports the engine for the value type SensorEvent and
// the model for the value type Op, and nothing else of the database: no layout, no state, no
// kernel. The test of this package checks that it stays so.

// NoTime is the event time of a value that was never set, and the newest event time before the
// first event (Long.MIN_VALUE in Java).
const NoTime int64 = math.MinInt64

// The quality codes of the oracle.
const (
	// QMissing: no value.
	QMissing = 0
	// QGood: a good value.
	QGood = 1
	// QUncertain: a value of uncertain quality.
	QUncertain = 2
	// QBad: a bad value, which is not used.
	QBad = 3
)

// V is the stored reading of one field of one asset.
type V struct {
	// Value is the reading in the unit of the field; NaN when there is none.
	Value float64
	// Fixed is a usable demand in thousandths of L/min, otherwise 0.
	Fixed int64
	// Q is the quality: QMissing, QGood, QUncertain or QBad.
	Q int
	// Late says that the reading arrived after the watermark had passed its event time.
	Late bool
	// Time is the event time of the reading, or NoTime.
	Time int64
}

// Usable reports whether the value counts in a sum.
func (v *V) Usable() bool {
	return v.Q == QGood || v.Q == QUncertain
}

// A is an asset of the oracle.
type A struct {
	// ID is the id of the asset.
	ID string
	// Kind is the label of the kind: "supply", "junction" or "equipment".
	Kind string
	// Zone is the name of the zone, or empty for no zone (null in Java).
	Zone string
	// Head is the fixed head of a supply, otherwise 0.
	Head float64
	// Vals holds the stored reading per field ("demand", "pressure", "temperature", "status").
	Vals map[string]*V
}

// L is a link of the oracle.
type L struct {
	// ID is the id of the link.
	ID string
	// From and To are the ids of the assets the link joins.
	From, To string
	// Directed says that the link leads from From to To only.
	Directed bool
	// Open says that the link is open.
	Open bool
	// G is the conductance.
	G float64
}

// Table is a map from an id to a value that remembers the order in which the ids were first
// put (a LinkedHashMap in Java): putting an id again keeps its place, removing it and putting
// it again moves it to the end.
type Table[T any] struct {
	byID map[string]T
	ids  []string
}

func newTable[T any]() *Table[T] {
	return &Table[T]{byID: map[string]T{}}
}

// Get returns the value of an id, or the zero value when there is none.
func (t *Table[T]) Get(id string) T {
	return t.byID[id]
}

// Has reports whether the id is in the table.
func (t *Table[T]) Has(id string) bool {
	_, ok := t.byID[id]
	return ok
}

// Len returns the number of ids.
func (t *Table[T]) Len() int {
	return len(t.ids)
}

// IDs returns the ids in the order in which they were put. The caller owns the slice.
func (t *Table[T]) IDs() []string {
	return slices.Clone(t.ids)
}

// Values returns the values in the order in which their ids were put. The caller owns the
// slice.
func (t *Table[T]) Values() []T {
	out := make([]T, 0, len(t.ids))
	for _, id := range t.ids {
		out = append(out, t.byID[id])
	}
	return out
}

func (t *Table[T]) put(id string, v T) {
	if _, ok := t.byID[id]; !ok {
		t.ids = append(t.ids, id)
	}
	t.byID[id] = v
}

func (t *Table[T]) remove(id string) {
	if _, ok := t.byID[id]; !ok {
		return
	}
	delete(t.byID, id)
	t.ids = slices.Delete(t.ids, slices.Index(t.ids, id), slices.Index(t.ids, id)+1)
}

// Agg is the demand sum of a set of assets ({sum, usable, unclean, members} in Java).
type Agg struct {
	// Sum is the sum of the usable demands, in thousandths of L/min.
	Sum int64
	// Usable counts the members with a usable demand.
	Usable int64
	// Unclean counts the usable members whose demand is uncertain or late.
	Unclean int64
	// Members counts the assets of the set.
	Members int64
}

// Oracle is a deliberately naive reference model of the database, written against the
// specification with maps and strings only. It shares no code with the engine: no layouts, no
// blocks, no indices. Tests run the same operations on both and compare every answer.
//
// It is the Java test oracle, statement for statement. Ids are compared and ordered as Go
// orders strings (by bytes), which for the ASCII ids of the tests is the order of
// String.compareTo; the length of an event id is counted in bytes, which for ASCII ids is the
// number of characters.
type Oracle struct {
	// Assets holds the assets by id.
	Assets *Table[*A]
	// Links holds the links by id.
	Links *Table[*L]
	// TopologyVersion counts the applied changes of connections that changed something.
	TopologyVersion int64
	// DataVersion counts the ingested batches that changed something.
	DataVersion int64
	// MaxT is the newest event time, or NoTime.
	MaxT int64
	// Seen holds the event time per remembered event id.
	Seen map[string]int64
	// Lateness: a reading older than the newest event time minus this is late.
	Lateness int64
	// Horizon: a reading older than the newest event time minus this is refused.
	Horizon int64
	// MaxFuture is how far ahead of the clock an event may be stamped.
	MaxFuture int64
}

// NewOracle returns the oracle of an empty database with the default settings: five minutes of
// allowed lateness, a horizon of a day, five minutes of tolerance for clocks that run ahead.
func NewOracle() *Oracle {
	return &Oracle{
		Assets:    newTable[*A](),
		Links:     newTable[*L](),
		MaxT:      NoTime,
		Seen:      map[string]int64{},
		Lateness:  5 * 60_000,
		Horizon:   24 * 3600_000,
		MaxFuture: 5 * 60_000,
	}
}

func number(v float64) string {
	return strconv.FormatFloat(v, 'g', -1, 64)
}

func (o *Oracle) canonical() string {
	var sb strings.Builder
	for _, a := range o.Assets.Values() {
		sb.WriteString(a.ID + "|" + a.Kind + "|" + strconv.Quote(a.Zone) + "|" + number(a.Head) + "\n")
	}
	for _, l := range o.Links.Values() {
		sb.WriteString(l.ID + "|" + l.From + "|" + l.To + "|" + strconv.FormatBool(l.Directed) + "|" + strconv.FormatBool(l.Open) + "|" + number(l.G) + "\n")
	}
	return sb.String()
}

// Apply applies valid operations; it returns true (and counts a version) if anything changed.
// It does not check the operations: give it only what the database accepted. An operation it
// does not know, or one without the value it needs, makes it panic.
func (o *Oracle) Apply(ops []model.Op) bool {
	before := o.canonical()
	for _, op := range ops {
		switch op.Op {
		case "add_asset":
			a := &A{ID: op.ID, Kind: op.Kind, Zone: op.Zone, Vals: map[string]*V{}}
			if a.Kind == "supply" && op.Head != nil {
				a.Head = *op.Head
			}
			o.Assets.put(a.ID, a)
		case "remove_asset":
			o.Assets.remove(op.ID)
		case "add_link":
			l := &L{ID: op.ID, From: op.From, To: op.To}
			l.Directed = op.Directed != nil && *op.Directed
			l.Open = op.Open == nil || *op.Open
			l.G = 1
			if op.Conductance != nil {
				l.G = *op.Conductance
			}
			o.Links.put(l.ID, l)
		case "remove_link":
			o.Links.remove(op.ID)
		case "set_link_open":
			o.Links.Get(op.ID).Open = *op.Open
		case "set_asset_zone":
			o.Assets.Get(op.ID).Zone = op.Zone
		case "set_supply_head":
			o.Assets.Get(op.ID).Head = *op.Head
		case "set_link_conductance":
			o.Links.Get(op.ID).G = *op.Conductance
		default:
			panic("testkit: unknown topology operation " + op.Op)
		}
	}
	changed := before != o.canonical()
	if changed {
		o.TopologyVersion++
	}
	return changed
}

// lower returns s with the letters A to Z in lower case. Java lowered with the full Unicode
// mapping, under which no other character becomes a letter of the names compared here; Go's
// strings.ToLower would turn the dotted capital I into a plain i.
func lower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

// fieldOf returns the field a name stands for, or the empty string.
func fieldOf(f string) string {
	switch lower(f) {
	case "pressure":
		return "pressure"
	case "temperature":
		return "temperature"
	case "demand", "cooling_demand", "virtual_demand":
		return "demand"
	case "status":
		return "status"
	}
	return ""
}

// convert returns the value in the unit of the field, or NaN for a unit the field does not
// have. An empty unit is no unit (null in Java).
func convert(field string, v float64, unit string) float64 {
	if unit == "" {
		if field == "status" {
			return v
		}
		return math.NaN()
	}
	switch field + "/" + unit {
	case "demand/L/min", "pressure/kPa", "temperature/degC", "status/code":
		return v
	case "demand/m3/h":
		return v * 1000.0 / 60.0
	case "demand/L/s":
		return v * 60.0
	case "pressure/bar":
		return v * 100.0
	case "pressure/Pa":
		return v / 1000.0
	case "temperature/K":
		return v - 273.15
	}
	return math.NaN()
}

// thousandths returns a demand in thousandths of L/min, rounded half up (Math.round in Java;
// the demands of the oracle are never negative).
func thousandths(v float64) int64 {
	return int64(math.Round(float64(v * 1000)))
}

// Ingest mirrors the ingest contract; it returns one outcome per event. now is the time at
// which the batch arrives.
func (o *Oracle) Ingest(events []engine.SensorEvent, now int64) []string {
	out := make([]string, 0, len(events))
	changed := false
	max0 := o.MaxT
	batch := map[string]bool{}
	for i := range events {
		e := &events[i]
		field := fieldOf(e.Field)
		reason := ""
		q := QGood
		if e.Quality != nil {
			switch lower(*e.Quality) {
			case "good":
				q = QGood
			case "uncertain":
				q = QUncertain
			case "bad":
				q = QBad
			case "missing":
				q = QMissing
			default:
				q = -1
			}
		}
		v := math.NaN()
		switch {
		case e.EventID == "":
			reason = "missing_event_id"
		case len(e.EventID) > 200:
			reason = "invalid_event_id"
		case !o.Assets.Has(e.AssetID):
			reason = "unknown_asset"
		case field == "":
			reason = "unknown_field"
		case e.EventTimeMillis <= 0:
			reason = "missing_event_time"
		case e.EventTimeMillis > now+o.MaxFuture:
			reason = "event_time_in_future"
		case max0 != NoTime && e.EventTimeMillis < max0-o.Horizon:
			reason = "too_old"
		case q < 0:
			reason = "unknown_quality"
		case e.Value == nil:
			if e.Quality != nil && q != QMissing && q != QBad {
				reason = "missing_value"
			} else if q != QBad {
				q = QMissing
			}
		case q == QMissing:
			reason = "value_with_missing_quality"
		case math.IsNaN(*e.Value) || math.IsInf(*e.Value, 0):
			reason = "invalid_value"
		default:
			v = convert(field, *e.Value, e.Unit)
			switch {
			case math.IsNaN(v):
				if e.Unit == "" {
					reason = "missing_unit"
				} else {
					reason = "unknown_unit"
				}
			case field == "demand" && v < 0:
				reason = "negative_demand"
			case field == "demand" && v > 1e6:
				reason = "out_of_range"
			case field == "status" && (v != math.RoundToEven(v) || v < 0 || v > 255):
				reason = "invalid_status"
			case field != "demand" && field != "status" && math.Abs(v) > 1e9:
				reason = "out_of_range"
			}
		}
		if reason != "" {
			out = append(out, "rejected:"+reason)
			continue
		}
		if _, known := o.Seen[e.EventID]; known || batch[e.EventID] {
			out = append(out, "duplicate")
			continue
		}
		batch[e.EventID] = true
		vals := o.Assets.Get(e.AssetID).Vals
		cur := vals[field]
		if cur == nil {
			cur = &V{Time: NoTime}
			vals[field] = cur
		}
		watermark := NoTime
		if o.MaxT != NoTime {
			watermark = o.MaxT - o.Lateness
		}
		if e.EventTimeMillis > cur.Time {
			late := e.EventTimeMillis < watermark
			cur.Time = e.EventTimeMillis
			cur.Q = q
			cur.Late = late
			cur.Value = v
			cur.Fixed = 0
			if field == "demand" && (q == QGood || q == QUncertain) {
				cur.Fixed = thousandths(v)
			}
			if late {
				out = append(out, "correction")
			} else {
				out = append(out, "applied")
			}
			changed = true
		} else {
			out = append(out, "superseded")
		}
		// The newest event time never runs ahead of the time the batch arrived.
		o.MaxT = max(o.MaxT, min(e.EventTimeMillis, now))
	}
	for i := range events {
		if !strings.HasPrefix(out[i], "rejected") && out[i] != "duplicate" {
			o.Seen[events[i].EventID] = events[i].EventTimeMillis
		}
	}
	// Ids are forgotten once the whole minute they fall in is older than the horizon.
	limit := o.MaxT - o.Horizon
	for id, t := range o.Seen {
		if (t/60_000+1)*60_000 <= limit {
			delete(o.Seen, id)
		}
	}
	if changed {
		o.DataVersion++
	}
	return out
}

// ZoneDemand returns the demand sum of a zone. patches, which may be nil, holds a virtual
// demand in L/min per asset id; it stands in for the stored reading of that asset.
func (o *Oracle) ZoneDemand(zone string, patches map[string]float64) Agg {
	var agg Agg
	for _, a := range o.Assets.Values() {
		if a.Zone == "" || a.Zone != zone {
			continue
		}
		agg.Members++
		if p, ok := patches[a.ID]; ok {
			agg.Sum += thousandths(p)
			agg.Usable++
			continue
		}
		if v := a.Vals["demand"]; v != nil && v.Usable() {
			agg.Sum += v.Fixed
			agg.Usable++
			if v.Q != QGood || v.Late {
				agg.Unclean++
			}
		}
	}
	return agg
}

// Reach returns the ids reachable from the starts over open links, sorted; dir is "any",
// "downstream" or "upstream". override, which may be nil, holds a virtual open state per link
// id.
func (o *Oracle) Reach(starts []string, dir string, override map[string]bool) []string {
	seen := map[string]bool{}
	var queue []string
	for _, s := range starts {
		seen[s] = true
		queue = append(queue, s)
	}
	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]
		for _, l := range o.Links.Values() {
			open := l.Open
			if ov, ok := override[l.ID]; ok {
				open = ov
			}
			if !open {
				continue
			}
			v, found := "", false
			if l.From == u && (!l.Directed || dir != "upstream") {
				v, found = l.To, true
			} else if l.To == u && (!l.Directed || dir != "downstream") {
				v, found = l.From, true
			}
			if found && !seen[v] {
				seen[v] = true
				queue = append(queue, v)
			}
		}
	}
	return sortedKeys(seen)
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// component returns the structural component of an asset, ignoring open state and direction,
// sorted.
func (o *Oracle) component(start string) []string {
	comp := map[string]bool{start: true}
	queue := []string{start}
	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]
		for _, l := range o.Links.Values() {
			v, found := "", false
			if l.From == u {
				v, found = l.To, true
			} else if l.To == u {
				v, found = l.From, true
			}
			if found && !comp[v] {
				comp[v] = true
				queue = append(queue, v)
			}
		}
	}
	return sortedKeys(comp)
}

// IsVerifiedTree reports whether the structural graph is a forest whose components have at
// most one supply.
func (o *Oracle) IsVerifiedTree() bool {
	done := map[string]bool{}
	components := 0
	for _, id := range o.Assets.IDs() {
		if done[id] {
			continue
		}
		comp := o.component(id)
		supplies := 0
		for _, c := range comp {
			done[c] = true
			if o.Assets.Get(c).Kind == "supply" {
				supplies++
			}
		}
		components++
		if supplies > 1 {
			return false
		}
	}
	return o.Links.Len() == o.Assets.Len()-components
}

// root returns the root of a component: its supply, or without one its smallest id.
func (o *Oracle) root(comp []string) string {
	best, have := "", false
	for _, c := range comp {
		supply := o.Assets.Get(c).Kind == "supply"
		if !have {
			best, have = c, true
			continue
		}
		bestSupply := o.Assets.Get(best).Kind == "supply"
		if supply != bestSupply {
			if supply {
				best = c
			}
		} else if c < best {
			best = c
		}
	}
	return best
}

// Subtree returns the demand sum of the subtree below an asset (the asset included), in a
// verified tree.
func (o *Oracle) Subtree(asset string) Agg {
	comp := o.component(asset)
	root := o.root(comp)
	// parent holds the parent per asset of the component; the root has none.
	parent := map[string]string{}
	reached := map[string]bool{root: true}
	queue := []string{root}
	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]
		for _, l := range o.Links.Values() {
			v, found := "", false
			if l.From == u {
				v, found = l.To, true
			} else if l.To == u {
				v, found = l.From, true
			}
			if found && !reached[v] {
				reached[v] = true
				parent[v] = u
				queue = append(queue, v)
			}
		}
	}
	var agg Agg
	for _, c := range comp {
		// Walk up from c; it is in the subtree if the walk meets the asset.
		x, below := c, true
		for x != asset {
			up, ok := parent[x]
			if !ok {
				below = false
				break
			}
			x = up
		}
		if !below {
			continue
		}
		agg.Members++
		if v := o.Assets.Get(c).Vals["demand"]; v != nil && v.Usable() {
			agg.Sum += v.Fixed
			agg.Usable++
			if v.Q != QGood || v.Late {
				agg.Unclean++
			}
		}
	}
	return agg
}

// Copy returns a copy that shares nothing with the oracle.
func (o *Oracle) Copy() *Oracle {
	c := NewOracle()
	for _, a := range o.Assets.Values() {
		b := &A{ID: a.ID, Kind: a.Kind, Zone: a.Zone, Head: a.Head, Vals: map[string]*V{}}
		for k, v := range a.Vals {
			w := *v
			b.Vals[k] = &w
		}
		c.Assets.put(b.ID, b)
	}
	for _, l := range o.Links.Values() {
		m := *l
		c.Links.put(m.ID, &m)
	}
	c.TopologyVersion = o.TopologyVersion
	c.DataVersion = o.DataVersion
	c.MaxT = o.MaxT
	for id, t := range o.Seen {
		c.Seen[id] = t
	}
	c.Lateness = o.Lateness
	c.Horizon = o.Horizon
	c.MaxFuture = o.MaxFuture
	return c
}
