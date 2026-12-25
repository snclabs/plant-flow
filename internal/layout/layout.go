package layout

import (
	"errors"
	"math/bits"
	"slices"
	"time"

	"github.com/snclabs/plant-flow/internal/model"
)

// Direction bits of an adjacency entry, as stored in Layout.EdgeDir.
const (
	// DirDown is set when traversal from this entry's owner to its neighbour follows the flow
	// direction.
	DirDown uint8 = 1
	// DirUp is set when traversal from this entry's owner to its neighbour goes against the
	// flow direction.
	DirUp uint8 = 2
)

// maxBlockNodes is the largest block size: the largest power of two that a Java int holds, so
// that physical indices and block numbers fit an int32.
const maxBlockNodes = 1 << 30

// Layout is one memory layout of a topology: the mapping between asset slots and physical
// indices, and the connection graph as compressed adjacency arrays in physical order.
//
// A layout is immutable: nothing reachable from it is written after Build or WithZones has
// returned, and callers must keep it that way. Physical indices are valid only together with
// the layout epoch they belong to; they are never written to a log or returned by an API.
type Layout struct {
	// Epoch numbers the layout; physical indices belong to one epoch.
	Epoch int64
	// Policy is the policy the ordering was made with.
	Policy Policy
	// N is the number of assets.
	N int
	// M is the number of links.
	M int
	// BlockNodes is the number of assets per block, a power of two.
	BlockNodes int
	// BlockShift is the base-two logarithm of BlockNodes: physical>>BlockShift is the block of
	// a physical index.
	BlockShift uint

	// Phys holds the physical index of each slot.
	Phys []int32
	// Slot holds the slot at each physical index.
	Slot []int32

	// Offset is the CSR index: the entries of physical node u are Offset[u] .. Offset[u+1]-1.
	Offset []int32
	// Neighbor holds the neighbour's physical index per entry, ascending inside one node.
	Neighbor []int32
	// EdgeLink holds the link index (of the topology) per entry.
	EdgeLink []int32
	// EdgeDir holds DirDown and/or DirUp per entry.
	EdgeDir []uint8

	// ZoneMembers holds the sorted physical indices of the members of each zone.
	ZoneMembers [][]int32
	// ZoneOfPhys holds the zone index per physical index, or -1.
	ZoneOfPhys []int32

	// Tree is present when the structural graph is a verified tree; see TreeIndex.
	Tree *TreeIndex
	// TreeReason says why Tree is nil; empty when there is a tree.
	TreeReason string

	// BuildNanos is the time Build took, in nanoseconds.
	BuildNanos int64
}

// TreeIndex holds the tree intervals of a verified tree, in physical index space.
type TreeIndex struct {
	// Parent holds the parent's physical index, -1 for a root.
	Parent []int32
	// Tin holds the preorder number of a physical index.
	Tin []int32
	// Size holds the size of the subtree rooted at a physical index, itself included.
	Size []int32
	// Pre holds the physical index at a preorder number.
	Pre []int32
	// Contiguous is true when preorder equals physical order, so every subtree is one
	// contiguous range.
	Contiguous bool
}

// Build builds the layout of t for order (order[physical] = slot). The order is copied, so the
// caller may keep and change its slice.
//
// It returns an error if order is not a permutation of the assets (see IsPermutation; a nil
// order is refused even for an empty topology) or if the block size is not a power of two (at
// most 2^30).
func Build(t *model.Topology, order []int32, policy Policy, epoch int64, blockNodes int) (*Layout, error) {
	t0 := time.Now()
	n := t.AssetCount()
	m := t.LinkCount()
	if blockNodes < 1 || blockNodes > maxBlockNodes || bits.OnesCount(uint(blockNodes)) != 1 {
		return nil, errors.New("block size must be a power of two")
	}
	if !IsPermutation(order, n) {
		return nil, errors.New("order is not a permutation of the assets")
	}
	slot := slices.Clone(order)
	phys := make([]int32, n)
	for p, s := range slot {
		phys[s] = int32(p)
	}
	adj := t.Adjacency()
	sOff := adj.Offset
	sNb := adj.Neighbor
	sLink := adj.Link
	offset := make([]int32, n+1)
	for p, s := range slot {
		offset[p+1] = offset[p] + (sOff[s+1] - sOff[s])
	}
	neighbor := make([]int32, 2*m)
	edgeLink := make([]int32, 2*m)
	edgeDir := make([]uint8, 2*m)
	linkDirected := t.LinkDirected
	linkFrom := t.LinkFrom
	// Neighbour's physical index in the high half and link index in the low half, so that
	// sorting orders the entries of a node by neighbour, then by link.
	scratch := make([]int64, 0, 16)
	for p, s := range slot {
		scratch = scratch[:0]
		for e, end := sOff[s], sOff[s+1]; e < end; e++ {
			scratch = append(scratch, int64(phys[sNb[e]])<<32|int64(sLink[e]))
		}
		slices.Sort(scratch)
		base := int(offset[p])
		for k, packed := range scratch {
			e := base + k
			link := int32(packed)
			neighbor[e] = int32(packed >> 32)
			edgeLink[e] = link
			switch {
			case !linkDirected[link]:
				edgeDir[e] = DirDown | DirUp
			case linkFrom[link] == s:
				edgeDir[e] = DirDown
			default:
				edgeDir[e] = DirUp
			}
		}
	}
	zoneMembers, zoneOfPhys := zones(t, slot)
	tree, treeReason := buildTree(t, n, m, phys, slot, offset, neighbor)
	return &Layout{
		Epoch:       epoch,
		Policy:      policy,
		N:           n,
		M:           m,
		BlockNodes:  blockNodes,
		BlockShift:  uint(bits.TrailingZeros(uint(blockNodes))),
		Phys:        phys,
		Slot:        slot,
		Offset:      offset,
		Neighbor:    neighbor,
		EdgeLink:    edgeLink,
		EdgeDir:     edgeDir,
		ZoneMembers: zoneMembers,
		ZoneOfPhys:  zoneOfPhys,
		Tree:        tree,
		TreeReason:  treeReason,
		BuildNanos:  time.Since(t0).Nanoseconds(),
	}, nil
}

// zones returns the members of each zone of t in ascending physical order, and the zone of
// each physical index (-1 for none).
func zones(t *model.Topology, slot []int32) (zoneMembers [][]int32, zoneOfPhys []int32) {
	assetZone := t.AssetZone
	zoneOfPhys = make([]int32, len(slot))
	count := make([]int, len(t.Zones))
	for p, s := range slot {
		z := assetZone[s]
		zoneOfPhys[p] = z
		if z >= 0 {
			count[z]++
		}
	}
	zoneMembers = make([][]int32, len(count))
	for z, c := range count {
		zoneMembers[z] = make([]int32, 0, c)
	}
	for p, z := range zoneOfPhys {
		if z >= 0 {
			zoneMembers[z] = append(zoneMembers[z], int32(p))
		}
	}
	return zoneMembers, zoneOfPhys
}

// WithZones returns the same mapping and graph with the zone membership of t. The result
// shares every array but the zone arrays with the receiver. It returns an error if t does not
// have the number of assets the layout was built for.
func (l *Layout) WithZones(t *model.Topology) (*Layout, error) {
	if t.AssetCount() != l.N {
		return nil, errors.New("asset set differs")
	}
	c := *l
	c.ZoneMembers, c.ZoneOfPhys = zones(t, l.Slot)
	return &c, nil
}

// buildTree returns the tree index of the structural graph, or nil and the reason why the
// graph is not a verified tree.
func buildTree(t *model.Topology, n, m int, phys, slot, offset, neighbor []int32) (*TreeIndex, string) {
	rootSlots := Roots(t)
	if m != n-len(rootSlots) {
		return nil, "the connection graph has a loop or parallel links"
	}
	roots := make([]int32, len(rootSlots))
	for i, s := range rootSlots {
		roots[i] = phys[s]
	}
	slices.Sort(roots)
	kinds := t.Kinds
	parent := make([]int32, n)
	tin := make([]int32, n)
	size := make([]int32, n)
	pre := make([]int32, n)
	cursor := make([]int32, n)
	stack := make([]int32, n)
	for i := range tin {
		tin[i] = -1
	}
	clock := int32(0)
	for _, root := range roots {
		supplies := 0
		sp := 0
		stack[sp] = root
		sp++
		parent[root] = -1
		tin[root] = clock
		pre[clock] = root
		clock++
		cursor[root] = offset[root]
		for sp > 0 {
			u := stack[sp-1]
			c := cursor[u]
			// The cursor still stands at the start the first time a node is on top of the
			// stack: count its supply then.
			if c == offset[u] && kinds[slot[u]] == model.Supply {
				supplies++
			}
			if c < offset[u+1] {
				cursor[u] = c + 1
				v := neighbor[c]
				if tin[v] < 0 {
					parent[v] = u
					tin[v] = clock
					pre[clock] = v
					clock++
					cursor[v] = offset[v]
					stack[sp] = v
					sp++
				}
			} else {
				size[u] = clock - tin[u]
				sp--
			}
		}
		if supplies > 1 {
			return nil, "a component has more than one supply, so its root is ambiguous"
		}
	}
	contiguous := true
	for i, p := range pre {
		if int(p) != i {
			contiguous = false
			break
		}
	}
	return &TreeIndex{Parent: parent, Tin: tin, Size: size, Pre: pre, Contiguous: contiguous}, ""
}

// OpenMask returns the open flag per CSR entry, for the link states of t. The caller owns the
// returned slice.
func (l *Layout) OpenMask(t *model.Topology) []bool {
	linkOpen := t.LinkOpen
	open := make([]bool, len(l.EdgeLink))
	for e, link := range l.EdgeLink {
		open[e] = linkOpen[link]
	}
	return open
}

// Block returns the block that holds a physical index.
func (l *Layout) Block(physical int32) int32 {
	return int32(uint32(physical) >> l.BlockShift)
}

// BlockCount returns the number of blocks that hold the assets.
func (l *Layout) BlockCount() int {
	return (l.N + l.BlockNodes - 1) >> l.BlockShift
}

// Bytes returns the bytes held by the arrays of this layout.
func (l *Layout) Bytes() int64 {
	b := 4 * int64(len(l.Phys)+len(l.Slot)+len(l.Offset)+len(l.Neighbor)+len(l.EdgeLink))
	b += int64(len(l.EdgeDir)) + 4*int64(len(l.ZoneOfPhys))
	for _, z := range l.ZoneMembers {
		b += 4 * int64(len(z))
	}
	if l.Tree != nil {
		b += 16 * int64(l.N)
	}
	return b
}

// Validate checks the invariants of the mapping and the adjacency arrays against t. It is used
// before a layout is published. It returns the empty string when the layout is valid (where
// the Java version returned null), otherwise what is wrong.
func (l *Layout) Validate(t *model.Topology) string {
	n := l.N
	m := l.M
	if n != t.AssetCount() || m != t.LinkCount() {
		return "layout size differs from the topology"
	}
	phys := l.Phys
	for s := 0; s < n; s++ {
		p := phys[s]
		if p < 0 || int(p) >= n || int(l.Slot[p]) != s {
			return "slot and physical mappings are not inverse"
		}
	}
	if int(l.Offset[n]) != 2*m {
		return "adjacency does not hold two entries per link"
	}
	seen := make([]int32, m)
	for u := 0; u < n; u++ {
		for e, end := l.Offset[u], l.Offset[u+1]; e < end; e++ {
			link := l.EdgeLink[e]
			a := int(phys[t.LinkFrom[link]])
			b := int(phys[t.LinkTo[link]])
			v := int(l.Neighbor[e])
			if !((a == u && b == v) || (b == u && a == v)) {
				return "an adjacency entry does not match its link"
			}
			seen[link]++
		}
	}
	for _, c := range seen {
		if c != 2 {
			return "a link does not appear exactly twice"
		}
	}
	zoned := 0
	for _, z := range l.ZoneMembers {
		zoned += len(z)
	}
	expect := 0
	for _, z := range t.AssetZone {
		if z >= 0 {
			expect++
		}
	}
	if zoned != expect {
		return "zone membership differs from the topology"
	}
	return ""
}
