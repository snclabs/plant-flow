package model

import (
	"encoding/json"
	"maps"
	"math"
	"slices"
	"strconv"
	"sync/atomic"
	"unicode/utf8"
)

// MaxIDLength is the longest id of an asset, a link or a zone, counted in characters (Unicode
// code points).
const MaxIDLength = 128

// Topology is one immutable version of the plant's connection model: assets, links and zones.
//
// Assets and links are known by stable string ids. A slot is the position of an asset inside
// one topology version; it is an implementation detail that changes when assets are removed,
// and it is not the physical index used by a memory layout. The exported slices must not be
// modified by callers, and a Topology is always handled through a pointer.
type Topology struct {
	// Version counts the changes that led to this topology.
	Version int64

	// AssetIDs holds the id of the asset in each slot.
	AssetIDs []string
	// Kinds holds the kind of the asset in each slot.
	Kinds []AssetKind
	// AssetZone holds the zone index per slot, or -1.
	AssetZone []int32
	// Heads holds the fixed head of a supply asset, in kPa. Zero for other kinds.
	Heads []float64

	// LinkIDs holds the id of each link.
	LinkIDs []string
	// LinkFrom holds the slot each link starts at.
	LinkFrom []int32
	// LinkTo holds the slot each link ends at.
	LinkTo []int32
	// LinkDirected says for each link whether it carries flow from its start to its end only.
	LinkDirected []bool
	// LinkOpen says for each link whether it is open.
	LinkOpen []bool
	// LinkG holds the conductance of each link, in (L/min)/kPa.
	LinkG []float64

	// Zones holds the zone names, in the order of the first slot that is in each.
	Zones []string

	slotOf    map[string]int32
	linkOf    map[string]int32
	zoneOf    map[string]int32
	adjacency atomic.Pointer[Adjacency]
}

// Adjacency is the structural adjacency of a topology in slot space, over every link whether
// open or not. The neighbours of slot s are Neighbor[Offset[s]:Offset[s+1]], in ascending slot
// order, and Link holds the index of the link behind each of these entries. It must not be
// modified.
type Adjacency struct {
	// Offset has one entry per slot and one more: where the entries of each slot start.
	Offset []int32
	// Neighbor holds the slot at the other end, two entries per link.
	Neighbor []int32
	// Link holds the link index of each entry.
	Link []int32
}

// Applied is the result of applying operations.
type Applied struct {
	// Topology is the next version.
	Topology *Topology
	// AssetsChanged is true when an asset was added or removed.
	AssetsChanged bool
	// LinksChanged is true when a link was added or removed.
	LinksChanged bool
	// OpenChanged is true when a link ended up open that was closed, or the reverse.
	OpenChanged bool
	// ZonesChanged is true when the zone of an asset or the set of zones changed.
	ZonesChanged bool
	// AttrsChanged is true when a supply head or a conductance changed.
	AttrsChanged bool
}

// Noop reports whether the operations changed nothing at all.
func (a Applied) Noop() bool {
	return !(a.AssetsChanged || a.LinksChanged || a.OpenChanged || a.ZonesChanged || a.AttrsChanged)
}

// Structural reports whether the set of assets or links changed, so memory layouts must be
// rebuilt.
func (a Applied) Structural() bool {
	return a.AssetsChanged || a.LinksChanged
}

// EmptyTopology returns version 0, without assets, links or zones.
func EmptyTopology() *Topology {
	return &Topology{
		AssetIDs:     []string{},
		Kinds:        []AssetKind{},
		AssetZone:    []int32{},
		Heads:        []float64{},
		LinkIDs:      []string{},
		LinkFrom:     []int32{},
		LinkTo:       []int32{},
		LinkDirected: []bool{},
		LinkOpen:     []bool{},
		LinkG:        []float64{},
		Zones:        []string{},
		slotOf:       map[string]int32{},
		linkOf:       map[string]int32{},
		zoneOf:       map[string]int32{},
	}
}

// AssetCount returns the number of assets.
func (t *Topology) AssetCount() int {
	return len(t.AssetIDs)
}

// LinkCount returns the number of links.
func (t *Topology) LinkCount() int {
	return len(t.LinkIDs)
}

// Slot returns the slot of an asset, or -1.
func (t *Topology) Slot(id string) int32 {
	if i, ok := t.slotOf[id]; ok {
		return i
	}
	return -1
}

// Link returns the index of a link, or -1.
func (t *Topology) Link(id string) int32 {
	if i, ok := t.linkOf[id]; ok {
		return i
	}
	return -1
}

// Zone returns the index of a zone, or -1.
func (t *Topology) Zone(name string) int32 {
	if i, ok := t.zoneOf[name]; ok {
		return i
	}
	return -1
}

// ZoneName returns the name of the zone of the asset in a slot; the second result is false
// when the asset is in no zone.
func (t *Topology) ZoneName(slot int32) (string, bool) {
	z := t.AssetZone[slot]
	if z < 0 {
		return "", false
	}
	return t.Zones[z], true
}

// zoneOfSlot is ZoneName with "" for no zone, which no zone is called.
func (t *Topology) zoneOfSlot(slot int) string {
	z := t.AssetZone[slot]
	if z < 0 {
		return ""
	}
	return t.Zones[z]
}

// ------------------------------------------------------------- changes ---

func checkID(id, what string) error {
	if id == "" {
		return newError("BAD_ID", what+" id is missing")
	}
	if len(id) > MaxIDLength && utf8.RuneCountInString(id) > MaxIDLength {
		return newError("BAD_ID", what+" id is longer than "+strconv.Itoa(MaxIDLength))
	}
	for i := 0; i < len(id); i++ {
		if c := id[i]; c < 0x20 || c == 0x7f {
			return newError("BAD_ID", what+" id contains a control character")
		}
	}
	if !utf8.ValidString(id) {
		return newError("BAD_ID", what+" id is not valid Unicode text")
	}
	return nil
}

// normZone checks a zone name. The empty name means no zone.
func normZone(zone string) (string, error) {
	if zone == "" {
		return "", nil
	}
	if err := checkID(zone, "zone"); err != nil {
		return "", err
	}
	return zone, nil
}

func liveAsset(idx map[string]int32, id string) (int32, error) {
	i, ok := idx[id]
	if !ok {
		return 0, newError("UNKNOWN_ASSET", "no asset '"+id+"'")
	}
	return i, nil
}

func liveLink(idx map[string]int32, id string) (int32, error) {
	k, ok := idx[id]
	if !ok {
		return 0, newError("UNKNOWN_LINK", "no link '"+id+"'")
	}
	return k, nil
}

// grown returns a copy of s with room for extra more elements.
func grown[T any](s []T, extra int) []T {
	c := make([]T, len(s)+extra)
	copy(c, s)
	return c
}

// sameBits compares two numbers by their bits, so that 0 and -0 differ.
func sameBits(a, b float64) bool {
	return math.Float64bits(a) == math.Float64bits(b)
}

// Apply applies operations atomically and returns the next version. It returns an *Error
// without any effect when one operation is invalid.
func (t *Topology) Apply(ops []Op) (Applied, error) {
	if len(ops) == 0 {
		return Applied{}, newError("BAD_OP", "no operations given")
	}
	addA := 0
	addL := 0
	touchAssets := false
	touchLinks := false
	for i := range ops {
		switch ops[i].Op {
		case "":
			return Applied{}, newError("BAD_OP", "operation without a name")
		case OpAddAsset:
			addA++
			touchAssets = true
		case OpRemoveAsset:
			touchAssets = true
		case OpAddLink:
			addL++
			touchLinks = true
		case OpRemoveLink:
			touchLinks = true
		case OpSetLinkOpen, OpSetAssetZone, OpSetSupplyHead, OpSetLinkConductance:
		default:
			return Applied{}, newError("BAD_OP", "unknown operation '"+ops[i].Op+"'")
		}
	}
	na := len(t.AssetIDs)
	nl := len(t.LinkIDs)
	// Working copies. Indices into them stay fixed until the final compaction.
	aID := grown(t.AssetIDs, addA)
	aKind := grown(t.Kinds, addA)
	aHead := grown(t.Heads, addA)
	// Zone name per asset; "" for no zone.
	aZone := make([]string, na+addA)
	for i := 0; i < na; i++ {
		aZone[i] = t.zoneOfSlot(i)
	}
	aDead := make([]bool, na+addA)
	aIdx := t.slotOf
	if touchAssets {
		aIdx = make(map[string]int32, na+addA)
		maps.Copy(aIdx, t.slotOf)
	}

	lID := grown(t.LinkIDs, addL)
	lFrom := grown(t.LinkFrom, addL)
	lTo := grown(t.LinkTo, addL)
	lDir := grown(t.LinkDirected, addL)
	lOpen := grown(t.LinkOpen, addL)
	lG := grown(t.LinkG, addL)
	lDead := make([]bool, nl+addL)
	lIdx := t.linkOf
	if touchLinks {
		lIdx = make(map[string]int32, nl+addL)
		maps.Copy(lIdx, t.linkOf)
	}
	var degree []int32

	assetsChanged := false
	linksChanged := false
	openChanged := false
	zonesChanged := false
	attrsChanged := false

	for n := range ops {
		op := &ops[n]
		switch op.Op {
		case OpAddAsset:
			if err := checkID(op.ID, "asset"); err != nil {
				return Applied{}, err
			}
			if _, ok := aIdx[op.ID]; ok {
				return Applied{}, newError("DUPLICATE_ASSET", "asset '"+op.ID+"' already exists")
			}
			kind, err := ParseAssetKind(op.Kind)
			if err != nil {
				return Applied{}, err
			}
			head := 0.0
			if op.Head != nil {
				if !finite(op.Head) {
					return Applied{}, newError("BAD_HEAD", "head of '"+op.ID+"' is not finite")
				}
				if kind == Supply {
					head = *op.Head
				}
			}
			zone, err := normZone(op.Zone)
			if err != nil {
				return Applied{}, err
			}
			aID[na] = op.ID
			aKind[na] = kind
			aHead[na] = head
			aZone[na] = zone
			aIdx[op.ID] = int32(na)
			na++
			assetsChanged = true
			zonesChanged = zonesChanged || zone != ""
		case OpRemoveAsset:
			i, err := liveAsset(aIdx, op.ID)
			if err != nil {
				return Applied{}, err
			}
			if degree == nil {
				degree = make([]int32, len(aID))
				for k := 0; k < nl; k++ {
					if !lDead[k] {
						degree[lFrom[k]]++
						degree[lTo[k]]++
					}
				}
			}
			if degree[i] > 0 {
				return Applied{}, newError("ASSET_IN_USE", "asset '"+op.ID+"' still has links; remove them first")
			}
			aDead[i] = true
			delete(aIdx, op.ID)
			assetsChanged = true
			zonesChanged = zonesChanged || aZone[i] != ""
		case OpAddLink:
			if err := checkID(op.ID, "link"); err != nil {
				return Applied{}, err
			}
			if _, ok := lIdx[op.ID]; ok {
				return Applied{}, newError("DUPLICATE_LINK", "link '"+op.ID+"' already exists")
			}
			f, err := liveAsset(aIdx, op.From)
			if err != nil {
				return Applied{}, err
			}
			to, err := liveAsset(aIdx, op.To)
			if err != nil {
				return Applied{}, err
			}
			if f == to {
				return Applied{}, newError("SELF_LOOP", "link '"+op.ID+"' joins an asset to itself")
			}
			g := 1.0
			if op.Conductance != nil {
				if !finite(op.Conductance) || *op.Conductance <= 0 {
					return Applied{}, newError("BAD_CONDUCTANCE", "conductance of '"+op.ID+"' must be a positive number")
				}
				g = *op.Conductance
			}
			lID[nl] = op.ID
			lFrom[nl] = f
			lTo[nl] = to
			lDir[nl] = op.Directed != nil && *op.Directed
			lOpen[nl] = op.Open == nil || *op.Open
			lG[nl] = g
			lIdx[op.ID] = int32(nl)
			if degree != nil {
				degree[f]++
				degree[to]++
			}
			nl++
			linksChanged = true
		case OpRemoveLink:
			k, err := liveLink(lIdx, op.ID)
			if err != nil {
				return Applied{}, err
			}
			lDead[k] = true
			delete(lIdx, op.ID)
			if degree != nil {
				degree[lFrom[k]]--
				degree[lTo[k]]--
			}
			linksChanged = true
		case OpSetLinkOpen:
			k, err := liveLink(lIdx, op.ID)
			if err != nil {
				return Applied{}, err
			}
			if op.Open == nil {
				return Applied{}, newError("BAD_OP", "set_link_open needs 'open'")
			}
			if lOpen[k] != *op.Open {
				lOpen[k] = *op.Open
				openChanged = true
			}
		case OpSetAssetZone:
			i, err := liveAsset(aIdx, op.ID)
			if err != nil {
				return Applied{}, err
			}
			zone, err := normZone(op.Zone)
			if err != nil {
				return Applied{}, err
			}
			if aZone[i] != zone {
				aZone[i] = zone
				zonesChanged = true
			}
		case OpSetSupplyHead:
			i, err := liveAsset(aIdx, op.ID)
			if err != nil {
				return Applied{}, err
			}
			if aKind[i] != Supply {
				return Applied{}, newError("NOT_A_SUPPLY", "asset '"+op.ID+"' is not a supply")
			}
			if !finite(op.Head) {
				return Applied{}, newError("BAD_HEAD", "head of '"+op.ID+"' is not finite")
			}
			if aHead[i] != *op.Head {
				aHead[i] = *op.Head
				attrsChanged = true
			}
		case OpSetLinkConductance:
			k, err := liveLink(lIdx, op.ID)
			if err != nil {
				return Applied{}, err
			}
			if !finite(op.Conductance) || *op.Conductance <= 0 {
				return Applied{}, newError("BAD_CONDUCTANCE", "conductance of '"+op.ID+"' must be a positive number")
			}
			if lG[k] != *op.Conductance {
				lG[k] = *op.Conductance
				attrsChanged = true
			}
		default:
			// The first pass refused every other name.
			panic("model: unchecked operation " + op.Op)
		}
	}

	// Flags were raised step by step. A batch that sets something and sets it back has changed
	// nothing, and must not cost a version, a log record and rebuilt caches.
	if openChanged && !linksChanged {
		openChanged = !slices.Equal(lOpen, t.LinkOpen)
	}
	if attrsChanged && !assetsChanged && !linksChanged {
		attrsChanged = !slices.EqualFunc(aHead, t.Heads, sameBits) || !slices.EqualFunc(lG, t.LinkG, sameBits)
	}
	if zonesChanged && !assetsChanged {
		same := true
		for i := 0; i < na && same; i++ {
			same = aZone[i] == t.zoneOfSlot(i)
		}
		zonesChanged = !same
	}

	// Compaction of assets.
	var (
		nAssetIDs  []string
		nKinds     []AssetKind
		nHeads     []float64
		nZoneNames []string
		nSlotOf    map[string]int32
		newSlot    []int32
	)
	if assetsChanged {
		live := 0
		newSlot = make([]int32, na)
		for i := 0; i < na; i++ {
			if aDead[i] {
				newSlot[i] = -1
			} else {
				newSlot[i] = int32(live)
				live++
			}
		}
		nAssetIDs = make([]string, live)
		nKinds = make([]AssetKind, live)
		nHeads = make([]float64, live)
		nZoneNames = make([]string, live)
		nSlotOf = make(map[string]int32, live)
		for i := 0; i < na; i++ {
			if s := newSlot[i]; s >= 0 {
				nAssetIDs[s] = aID[i]
				nKinds[s] = aKind[i]
				nHeads[s] = aHead[i]
				nZoneNames[s] = aZone[i]
				nSlotOf[aID[i]] = s
			}
		}
	} else {
		nAssetIDs = t.AssetIDs
		nKinds = t.Kinds
		nHeads = t.Heads
		if attrsChanged {
			nHeads = aHead[:na:na]
		}
		nZoneNames = aZone
		nSlotOf = t.slotOf
	}

	var (
		nZones     []string
		nAssetZone []int32
		nZoneOf    map[string]int32
	)
	if zonesChanged || assetsChanged {
		// Zones are numbered in the order of the first slot that is in each.
		nZoneOf = make(map[string]int32)
		nZones = []string{}
		nAssetZone = make([]int32, len(nAssetIDs))
		for s := range nAssetIDs {
			z := nZoneNames[s]
			if z == "" {
				nAssetZone[s] = -1
				continue
			}
			zi, ok := nZoneOf[z]
			if !ok {
				zi = int32(len(nZones))
				nZoneOf[z] = zi
				nZones = append(nZones, z)
			}
			nAssetZone[s] = zi
		}
		zonesChanged = zonesChanged || !slices.Equal(nZones, t.Zones)
	} else {
		nZones = t.Zones
		nAssetZone = t.AssetZone
		nZoneOf = t.zoneOf
	}

	var (
		nLinkIDs []string
		nFrom    []int32
		nTo      []int32
		nDir     []bool
		nOpen    []bool
		nG       []float64
		nLinkOf  map[string]int32
	)
	if linksChanged || assetsChanged {
		live := 0
		for k := 0; k < nl; k++ {
			if !lDead[k] {
				live++
			}
		}
		nLinkIDs = make([]string, live)
		nFrom = make([]int32, live)
		nTo = make([]int32, live)
		nDir = make([]bool, live)
		nOpen = make([]bool, live)
		nG = make([]float64, live)
		nLinkOf = make(map[string]int32, live)
		j := 0
		for k := 0; k < nl; k++ {
			if lDead[k] {
				continue
			}
			nLinkIDs[j] = lID[k]
			if newSlot == nil {
				nFrom[j] = lFrom[k]
				nTo[j] = lTo[k]
			} else {
				nFrom[j] = newSlot[lFrom[k]]
				nTo[j] = newSlot[lTo[k]]
			}
			nDir[j] = lDir[k]
			nOpen[j] = lOpen[k]
			nG[j] = lG[k]
			nLinkOf[lID[k]] = int32(j)
			j++
		}
	} else {
		nLinkIDs = t.LinkIDs
		nFrom = t.LinkFrom
		nTo = t.LinkTo
		nDir = t.LinkDirected
		nOpen = t.LinkOpen
		if openChanged {
			nOpen = lOpen[:nl:nl]
		}
		nG = t.LinkG
		if attrsChanged {
			nG = lG[:nl:nl]
		}
		nLinkOf = t.linkOf
	}

	next := &Topology{
		Version:      t.Version + 1,
		AssetIDs:     nAssetIDs,
		Kinds:        nKinds,
		AssetZone:    nAssetZone,
		Heads:        nHeads,
		LinkIDs:      nLinkIDs,
		LinkFrom:     nFrom,
		LinkTo:       nTo,
		LinkDirected: nDir,
		LinkOpen:     nOpen,
		LinkG:        nG,
		Zones:        nZones,
		slotOf:       nSlotOf,
		linkOf:       nLinkOf,
		zoneOf:       nZoneOf,
	}
	if !assetsChanged && !linksChanged {
		next.adjacency.Store(t.adjacency.Load())
	}
	return Applied{
		Topology:      next,
		AssetsChanged: assetsChanged,
		LinksChanged:  linksChanged,
		OpenChanged:   openChanged,
		ZonesChanged:  zonesChanged,
		AttrsChanged:  attrsChanged,
	}, nil
}

// ----------------------------------------------------------- adjacency ---

// Adjacency returns the structural adjacency in slot space, over every link whether open or
// not. It is built on first use and then kept, so every call returns the same value; versions
// that differ only in attributes share it.
func (t *Topology) Adjacency() *Adjacency {
	if a := t.adjacency.Load(); a != nil {
		return a
	}
	n := len(t.AssetIDs)
	m := len(t.LinkIDs)
	offset := make([]int32, n+1)
	for k := 0; k < m; k++ {
		offset[t.LinkFrom[k]+1]++
		offset[t.LinkTo[k]+1]++
	}
	for i := 0; i < n; i++ {
		offset[i+1] += offset[i]
	}
	// Neighbour slot in the high half and link index in the low half, so that sorting orders
	// by neighbour first.
	packed := make([]int64, 2*m)
	fill := slices.Clone(offset[:n])
	for k := 0; k < m; k++ {
		f := t.LinkFrom[k]
		to := t.LinkTo[k]
		packed[fill[f]] = int64(to)<<32 | int64(k)
		fill[f]++
		packed[fill[to]] = int64(f)<<32 | int64(k)
		fill[to]++
	}
	for i := 0; i < n; i++ {
		slices.Sort(packed[offset[i]:offset[i+1]])
	}
	neighbor := make([]int32, 2*m)
	link := make([]int32, 2*m)
	for e, p := range packed {
		neighbor[e] = int32(p >> 32)
		link[e] = int32(p)
	}
	a := &Adjacency{Offset: offset, Neighbor: neighbor, Link: link}
	if t.adjacency.CompareAndSwap(nil, a) {
		return a
	}
	return t.adjacency.Load()
}

// -------------------------------------------------------- persistence ---

type assetRecord struct {
	ID   string   `json:"id"`
	Kind string   `json:"kind"`
	Zone string   `json:"zone,omitempty"`
	Head *float64 `json:"head,omitempty"`
}

type linkRecord struct {
	ID          string  `json:"id"`
	From        string  `json:"from"`
	To          string  `json:"to"`
	Directed    bool    `json:"directed"`
	Open        bool    `json:"open"`
	Conductance float64 `json:"conductance"`
}

type topologyRecord struct {
	Version int64         `json:"version"`
	Assets  []assetRecord `json:"assets"`
	Links   []linkRecord  `json:"links"`
}

// MarshalJSON writes the topology by stable ids, for checkpoints: the version, the assets in
// slot order (id, kind, the zone if there is one, the head of a supply) and the links in index
// order (id, from, to, directed, open, conductance).
func (t *Topology) MarshalJSON() ([]byte, error) {
	rec := topologyRecord{
		Version: t.Version,
		Assets:  make([]assetRecord, len(t.AssetIDs)),
		Links:   make([]linkRecord, len(t.LinkIDs)),
	}
	for i, id := range t.AssetIDs {
		a := assetRecord{ID: id, Kind: t.Kinds[i].Label(), Zone: t.zoneOfSlot(i)}
		if t.Kinds[i] == Supply {
			a.Head = &t.Heads[i]
		}
		rec.Assets[i] = a
	}
	for k, id := range t.LinkIDs {
		rec.Links[k] = linkRecord{
			ID:          id,
			From:        t.AssetIDs[t.LinkFrom[k]],
			To:          t.AssetIDs[t.LinkTo[k]],
			Directed:    t.LinkDirected[k],
			Open:        t.LinkOpen[k],
			Conductance: t.LinkG[k],
		}
	}
	return json.Marshal(rec)
}

// UnmarshalJSON reads the checkpoint form with TopologyFromJSON into a Topology that is not in
// use yet, such as the one encoding/json makes for a field of type *Topology.
func (t *Topology) UnmarshalJSON(raw []byte) error {
	b, err := TopologyFromJSON(raw)
	if err != nil {
		return err
	}
	t.Version = b.Version
	t.AssetIDs = b.AssetIDs
	t.Kinds = b.Kinds
	t.AssetZone = b.AssetZone
	t.Heads = b.Heads
	t.LinkIDs = b.LinkIDs
	t.LinkFrom = b.LinkFrom
	t.LinkTo = b.LinkTo
	t.LinkDirected = b.LinkDirected
	t.LinkOpen = b.LinkOpen
	t.LinkG = b.LinkG
	t.Zones = b.Zones
	t.slotOf = b.slotOf
	t.linkOf = b.linkOf
	t.zoneOf = b.zoneOf
	t.adjacency.Store(b.adjacency.Load())
	return nil
}

// TopologyFromJSON reads the checkpoint form written by MarshalJSON. The assets and links are
// checked as if they were added one by one, so a damaged checkpoint is refused with the code of
// the rule it breaks; a record that lacks its parts is refused with BAD_CHECKPOINT and a field
// of the wrong JSON type with BAD_JSON.
func TopologyFromJSON(raw []byte) (*Topology, error) {
	rec, ok, err := readRecord(raw)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, newError("BAD_CHECKPOINT", "topology record is incomplete")
	}
	version, hasVersion, err := rec.whole("version")
	if err != nil {
		return nil, err
	}
	assets, hasAssets, err := rec.list("assets")
	if err != nil {
		return nil, err
	}
	links, hasLinks, err := rec.list("links")
	if err != nil {
		return nil, err
	}
	if !hasVersion || !hasAssets || !hasLinks {
		return nil, newError("BAD_CHECKPOINT", "topology record is incomplete")
	}
	ops := make([]Op, 0, len(assets)+len(links))
	for _, item := range assets {
		a, ok, err := readRecord(item)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, newError("BAD_CHECKPOINT", "asset record is not an object")
		}
		op := Op{Op: OpAddAsset}
		if op.ID, err = a.str("id"); err != nil {
			return nil, err
		}
		if op.Kind, err = a.str("kind"); err != nil {
			return nil, err
		}
		if op.Zone, err = a.str("zone"); err != nil {
			return nil, err
		}
		if op.Head, err = a.num("head"); err != nil {
			return nil, err
		}
		ops = append(ops, op)
	}
	for _, item := range links {
		l, ok, err := readRecord(item)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, newError("BAD_CHECKPOINT", "link record is not an object")
		}
		op := Op{Op: OpAddLink}
		if op.ID, err = l.str("id"); err != nil {
			return nil, err
		}
		if op.From, err = l.str("from"); err != nil {
			return nil, err
		}
		if op.To, err = l.str("to"); err != nil {
			return nil, err
		}
		if op.Directed, err = l.boolean("directed"); err != nil {
			return nil, err
		}
		if op.Open, err = l.boolean("open"); err != nil {
			return nil, err
		}
		if op.Conductance, err = l.num("conductance"); err != nil {
			return nil, err
		}
		ops = append(ops, op)
	}
	t := EmptyTopology()
	if len(ops) > 0 {
		applied, err := t.Apply(ops)
		if err != nil {
			return nil, err
		}
		t = applied.Topology
	}
	// Nobody else has seen t yet, so the version can be set in place.
	t.Version = version
	return t, nil
}
