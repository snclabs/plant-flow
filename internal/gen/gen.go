// Package gen makes synthetic networks for tests and benchmarks: a tree, a ring main with
// spurs, and a mesh. Asset ids are topological, but the order in which assets are added is
// shuffled, so the insertion order carries no locality.
//
// Pipes are sized for what they carry: a link's conductance grows with the demand behind it,
// as a header is wider than a branch. With the demand of Demand the reference model then finds
// heads between zero and the supply head at every size.
//
// The shuffle and the demand values are drawn with the generator of java.util.Random, so a
// seed gives the same network and the same demand as it did in the Java version.
package gen

import (
	"cmp"
	"errors"
	"math"
	"slices"
	"strconv"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/model"
)

// Zoning says how zones relate to the piping.
type Zoning uint8

const (
	// Aligned: a zone is a piece of the piping: a subtree, an arc of the ring, a tile of the
	// mesh. Any order that follows the piping keeps such a zone together.
	Aligned Zoning = iota
	// CrossCutting: a zone cuts across the piping: its members come from every branch, as the
	// tools of one type or the equipment of one floor do. Only an order that knows the zones
	// keeps one together.
	CrossCutting
)

// Zonings returns both zonings, Aligned first. The caller owns the returned slice.
func Zonings() []Zoning {
	return []Zoning{Aligned, CrossCutting}
}

// ParseZoning reads a zoning from its name: "aligned", or "cross", "cross_cutting" or
// "cross-cutting", in any letter case. Anything else, the empty string included, is refused
// with the error "zoning must be aligned or cross".
func ParseZoning(s string) (Zoning, error) {
	// Only the letters A to Z are folded. Java lower-cased with the full Unicode mapping, but
	// no other character becomes a letter of these names under it.
	switch lowerASCII(s) {
	case "aligned":
		return Aligned, nil
	case "cross", "cross_cutting", "cross-cutting":
		return CrossCutting, nil
	}
	return 0, errors.New("zoning must be aligned or cross")
}

// lowerASCII returns s with the letters A to Z in lower case and everything else as it is.
func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

// Label returns the name used in options and reports: "aligned" or "cross".
func (z Zoning) Label() string {
	if z == Aligned {
		return "aligned"
	}
	return "cross"
}

// String returns the upper-case name of the zoning, as the Java enum constant was written:
// "ALIGNED" or "CROSS_CUTTING".
func (z Zoning) String() string {
	if z == Aligned {
		return "ALIGNED"
	}
	return "CROSS_CUTTING"
}

// supplyID is the id of the one supply of every generated network.
const supplyID = "S0"

// supplyHead is the fixed head of the supply, in kPa.
const supplyHead = 400

// Network is a generated network: the operations that build it and the ids of its equipment.
type Network struct {
	// Ops builds the network: every asset, in shuffled order, and then every link.
	Ops []model.Op
	// Equipment holds the ids of the equipment, in topological order.
	Equipment []string
	// Zones holds the names of the zones that have a member, in the order of their numbers.
	Zones []string
	// Supply is the id of the supply.
	Supply string
}

// zoneName returns the name of the zone with a number.
func zoneName(number int64) string {
	return "zone_" + strconv.FormatInt(number, 10)
}

// zoneNumber returns the number in a zone name made by zoneName.
func zoneNumber(name string) int64 {
	n, _ := strconv.ParseInt(name[len("zone_"):], 10, 64)
	return n
}

// finish shuffles the assets and puts the network together. It reorders the slice it is given.
func finish(assets, links []model.Op, equipment []string, seed int64) *Network {
	// Only the zones that have a member: a name without one is not a zone of the network.
	used := map[string]bool{}
	zoneNames := []string{}
	for i := range assets {
		if zone := assets[i].Zone; zone != "" && !used[zone] {
			used[zone] = true
			zoneNames = append(zoneNames, zone)
		}
	}
	slices.SortFunc(zoneNames, func(a, b string) int {
		return cmp.Compare(zoneNumber(a), zoneNumber(b))
	})
	shuffle(assets, seed)
	ops := make([]model.Op, 0, len(assets)+len(links))
	ops = append(ops, assets...)
	ops = append(ops, links...)
	return &Network{Ops: ops, Equipment: equipment, Zones: zoneNames, Supply: supplyID}
}

// Tree returns a tree of n assets with the given fan-out below one supply. Leaves are
// equipment, inner nodes junctions. Aligned zones are whole subtrees at the first level that
// has at least zones nodes; cross-cutting zones take every zones-th node, from all branches.
//
// It needs n >= 2, fanout >= 2 and zones >= 1.
func Tree(n, fanout, zones int, seed int64, zoning Zoning) (*Network, error) {
	if n < 2 || fanout < 2 || zones < 1 {
		return nil, errors.New("tree needs n >= 2, fanout >= 2, zones >= 1")
	}
	assets := make([]model.Op, 0, n)
	links := make([]model.Op, 0, n-1)
	equipment := []string{}
	fan := int64(fanout)
	// Node i has parent (i-1)/fanout. Level boundaries: level L starts at (fanout^L - 1)/(fanout-1).
	levelStart := int64(0)
	levelSize := int64(1)
	for levelSize < int64(zones) && levelStart+levelSize < int64(n) {
		levelStart += levelSize
		levelSize *= fan
	}
	// leaf reports whether node i has no child.
	leaf := func(i int) bool {
		return int64(i)*fan+1 >= int64(n)
	}
	// Equipment below each node, for sizing the link that feeds it.
	below := make([]int, n)
	for i := n - 1; i >= 1; i-- {
		if leaf(i) {
			below[i] = 1
		}
		below[(i-1)/fanout] += below[i]
	}
	ids := make([]string, n)
	for i := 0; i < n; i++ {
		isLeaf := leaf(i)
		kind := model.Junction
		switch {
		case i == 0:
			ids[i] = supplyID
			kind = model.Supply
		case isLeaf:
			ids[i] = "EQ" + strconv.Itoa(i)
			kind = model.Equipment
		default:
			ids[i] = "J" + strconv.Itoa(i)
		}
		zone := ""
		if zoning == CrossCutting {
			if i != 0 {
				zone = zoneName(int64(i % zones))
			}
		} else if int64(i) >= levelStart {
			// Walk up to the ancestor in the level the zones are taken from. The walk also
			// ends at the root: with a single zone that level is the root itself (the Java
			// version did not stop there and never returned).
			a := int64(i)
			for a > 0 && (a-1)/fan >= levelStart {
				a = (a - 1) / fan
			}
			zone = zoneName((a - levelStart) % int64(zones))
		}
		head := 0.0
		if i == 0 {
			head = supplyHead
		}
		assets = append(assets, model.AddAsset(ids[i], kind, zone, head))
		if isLeaf && i != 0 {
			equipment = append(equipment, ids[i])
		}
		if i > 0 {
			links = append(links, model.AddLink("L"+strconv.Itoa(i), ids[(i-1)/fanout], ids[i], false, true, 10.0*float64(max(1, below[i]))))
		}
	}
	return finish(assets, links, equipment, seed), nil
}

// Ring returns a ring main of junctions fed by one supply, with spur pieces of equipment on
// every junction; n is the number of assets aimed at, and the ring has at least three
// junctions. Aligned zones are consecutive arcs of the ring; cross-cutting zones take every
// zones-th junction with its spurs.
//
// It needs spur >= 0 and zones >= 1.
func Ring(n, spur, zones int, seed int64, zoning Zoning) (*Network, error) {
	if spur < 0 || zones < 1 {
		return nil, errors.New("ring needs spur >= 0 and zones >= 1")
	}
	ring := max(3, (n-1)/(spur+1))
	assets := []model.Op{}
	links := []model.Op{}
	equipment := []string{}
	assets = append(assets, model.AddAsset(supplyID, model.Supply, "", supplyHead))
	// The main carries half of everything each way; sized so the far side keeps its head.
	main := math.Max(200.0, 0.5*float64(ring)*float64(ring)*float64(max(1, spur))/7.0)
	for r := 0; r < ring; r++ {
		number := int64(r) * int64(zones) / int64(ring)
		if zoning == CrossCutting {
			number = int64(r % zones)
		}
		zone := zoneName(number)
		junction := "J" + strconv.Itoa(r)
		assets = append(assets, model.AddAsset(junction, model.Junction, zone, 0))
		links = append(links, model.AddLink("R"+strconv.Itoa(r), junction, "J"+strconv.Itoa((r+1)%ring), false, true, main))
		for k := 0; k < spur; k++ {
			suffix := strconv.Itoa(r) + "_" + strconv.Itoa(k)
			id := "EQ" + suffix
			assets = append(assets, model.AddAsset(id, model.Equipment, zone, 0))
			links = append(links, model.AddLink("P"+suffix, junction, id, false, true, 20))
			equipment = append(equipment, id)
		}
	}
	links = append(links, model.AddLink("F0", supplyID, "J0", false, true, math.Max(500.0, 10.0*float64(ring)*float64(max(1, spur)))))
	return finish(assets, links, equipment, seed), nil
}

// Mesh returns a w x h grid of equipment joined to its right and lower neighbour, fed by one
// supply at a corner. Aligned zones are rectangular tiles of the grid; cross-cutting zones take
// every zones-th cell in row order.
//
// It needs w >= 1, h >= 1 and zones >= 1.
func Mesh(w, h, zones int, seed int64, zoning Zoning) (*Network, error) {
	if w < 1 || h < 1 || zones < 1 {
		return nil, errors.New("mesh needs w >= 1, h >= 1, zones >= 1")
	}
	assets := []model.Op{}
	links := []model.Op{}
	equipment := []string{}
	// The square root of a whole number never lies halfway between two whole numbers, so
	// rounding it is the same under every rounding rule.
	tiles := max(1, int64(math.Round(math.Sqrt(float64(zones)))))
	cells := float64(w) * float64(h)
	inner := math.Max(80.0, 2.0*cells)
	assets = append(assets, model.AddAsset(supplyID, model.Supply, "", supplyHead))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			cell := strconv.Itoa(x) + "_" + strconv.Itoa(y)
			id := "EQ" + cell
			tile := (int64(y)*tiles/int64(h))*tiles + int64(x)*tiles/int64(w)
			number := tile % int64(zones)
			if zoning == CrossCutting {
				number = (int64(y)*int64(w) + int64(x)) % int64(zones)
			}
			assets = append(assets, model.AddAsset(id, model.Equipment, zoneName(number), 0))
			equipment = append(equipment, id)
			if x+1 < w {
				links = append(links, model.AddLink("H"+cell, id, "EQ"+strconv.Itoa(x+1)+"_"+strconv.Itoa(y), false, true, inner))
			}
			if y+1 < h {
				links = append(links, model.AddLink("V"+cell, id, "EQ"+strconv.Itoa(x)+"_"+strconv.Itoa(y+1), false, true, inner))
			}
		}
	}
	links = append(links, model.AddLink("F0", supplyID, "EQ0_0", false, true, math.Max(1000.0, 10.0*cells)))
	return finish(assets, links, equipment, seed), nil
}

// Demand returns one demand reading per piece of equipment, 1.000 to 100.999 L/min, in the
// order of net.Equipment. The event ids are idPrefix followed by 0, 1, 2 and so on.
func Demand(net *Network, eventTime, seed int64, idPrefix string) []engine.SensorEvent {
	rnd := newJavaRandom(seed)
	out := make([]engine.SensorEvent, 0, len(net.Equipment))
	for i, id := range net.Equipment {
		v := 1 + float64(rnd.nextInt(100_000))/1000.0
		out = append(out, engine.NewEvent(idPrefix+strconv.Itoa(i), id, "demand", eventTime, v, "L/min"))
	}
	return out
}
