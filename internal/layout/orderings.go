package layout

import (
	"math"
	"slices"

	"github.com/snclabs/plant-flow/internal/model"
)

// The orderings of the assets of a topology. Every function returns order, where
// order[physical] = slot; each is a permutation of 0..n-1 and depends only on the topology (and
// the seed or weights given), never on a previous layout. The returned slice is never nil and
// belongs to the caller.
//
// All traversals keep their own stack or queue in a slice, so the depth of the network is
// bounded by memory only: a chain of a million assets is ordered like any other network.

// Weights holds the access weights for AccessWeighted. ZoneWeight has one weight per zone of
// the topology, by zone index; it may be nil, and a slice of any other length is ignored.
type Weights struct {
	// ZoneWeight is the weight of each zone, by zone index.
	ZoneWeight []float64
}

// NoWeights is the absence of weights (Weights.NONE in Java). It is the zero value of Weights.
var NoWeights = Weights{}

// Order returns the ordering of t under a policy. The seed is used by Random only and the
// weights by AccessWeighted only. An unknown policy gives the insertion order.
func Order(t *model.Topology, policy Policy, seed int64, weights Weights) []int32 {
	switch policy {
	case Random:
		return RandomOrder(t, seed)
	case DFS:
		return DFSOrder(t)
	case BFS:
		return BFSOrder(t)
	case RCM:
		return RCMOrder(t)
	case ZoneBlocks:
		return ZoneBlocksOrder(t, nil)
	case AccessWeighted:
		return ZoneBlocksOrder(t, weights.ZoneWeight)
	default:
		return InsertionOrder(t)
	}
}

// InsertionOrder returns the order the assets were added in: order[i] = i.
func InsertionOrder(t *model.Topology) []int32 {
	order := make([]int32, t.AssetCount())
	for i := range order {
		order[i] = int32(i)
	}
	return order
}

// RandomOrder returns a shuffle of the assets that depends on the seed only. It is the
// Fisher-Yates shuffle of the Java version, driven by the generator of java.util.Random, so a
// seed gives the same order as it did there.
func RandomOrder(t *model.Topology, seed int64) []int32 {
	order := InsertionOrder(t)
	rnd := newJavaRandom(seed)
	for i := len(order) - 1; i > 0; i-- {
		j := rnd.nextInt(int32(i + 1))
		order[i], order[j] = order[j], order[i]
	}
	return order
}

// javaRandom is the linear congruential generator of java.util.Random, as far as the shuffle
// needs it.
type javaRandom struct {
	seed uint64
}

const (
	javaRandomMultiplier = 0x5DEECE66D
	javaRandomMask       = 1<<48 - 1
)

func newJavaRandom(seed int64) javaRandom {
	return javaRandom{seed: (uint64(seed) ^ javaRandomMultiplier) & javaRandomMask}
}

// next31 returns the next 31 random bits (java.util.Random.next(31)).
func (r *javaRandom) next31() int32 {
	r.seed = (r.seed*javaRandomMultiplier + 0xB) & javaRandomMask
	return int32(r.seed >> 17)
}

// nextInt returns a number that is evenly spread over [0, bound); bound must be positive
// (java.util.Random.nextInt(int)).
func (r *javaRandom) nextInt(bound int32) int32 {
	v := r.next31()
	m := bound - 1
	if bound&m == 0 {
		// A power of two: the high bits of the 31.
		return int32((int64(bound) * int64(v)) >> 31)
	}
	// Draw again while the value falls into the last, incomplete run of bound numbers. The
	// test relies on the sum wrapping around as a Java int does.
	for u := v; ; u = r.next31() {
		v = u % bound
		if u-v+m >= 0 {
			return v
		}
	}
}

// Roots returns the root of every connected component, in ascending slot order of the roots:
// the supply with the smallest id if the component has one, otherwise the asset with the
// smallest id. The choice depends on ids only, so it is the same under every layout.
func Roots(t *model.Topology) []int32 {
	n := t.AssetCount()
	adj := t.Adjacency()
	offset := adj.Offset
	neighbor := adj.Neighbor
	seen := make([]bool, n)
	queue := make([]int32, n)
	roots := []int32{}
	for s := 0; s < n; s++ {
		if seen[s] {
			continue
		}
		head := 0
		tail := 0
		queue[tail] = int32(s)
		tail++
		seen[s] = true
		best := int32(s)
		for head < tail {
			u := queue[head]
			head++
			if better(t, u, best) {
				best = u
			}
			for e, end := offset[u], offset[u+1]; e < end; e++ {
				v := neighbor[e]
				if !seen[v] {
					seen[v] = true
					queue[tail] = v
					tail++
				}
			}
		}
		roots = append(roots, best)
	}
	slices.Sort(roots)
	return roots
}

// better reports whether slot a is a better root than slot b: a supply before any other kind,
// then the smaller id.
func better(t *model.Topology, a, b int32) bool {
	sa := t.Kinds[a] == model.Supply
	sb := t.Kinds[b] == model.Supply
	if sa != sb {
		return sa
	}
	return lessUTF16(t.AssetIDs[a], t.AssetIDs[b])
}

// lessUTF16 reports whether a sorts before b in the order of Java's String.compareTo, which
// compares UTF-16 code units. For valid UTF-8 text this is the byte order of Go except where
// a character above U+FFFF meets one from U+E000 to U+FFFF: in UTF-16 the first is written
// with surrogates (0xD800 to 0xDFFF) and so sorts before the second. Keeping Java's order
// keeps the root of a component, and with it every subtree, the same as in the Java version.
func lessUTF16(a, b string) bool {
	n := min(len(a), len(b))
	for i := 0; i < n; i++ {
		x, y := a[i], b[i]
		if x == y {
			continue
		}
		// The bytes before i are equal, so a lead byte on one side meets a lead byte on the
		// other. 0xF0 and above start a character above U+FFFF; 0xEE and 0xEF start one
		// from U+E000 to U+FFFF.
		if x >= 0xf0 && (y == 0xee || y == 0xef) {
			return true
		}
		if y >= 0xf0 && (x == 0xee || x == 0xef) {
			return false
		}
		return x < y
	}
	return len(a) < len(b)
}

// DFSOrder returns the depth-first preorder from the root of every component; children are
// visited in ascending slot order.
func DFSOrder(t *model.Topology) []int32 {
	n := t.AssetCount()
	adj := t.Adjacency()
	offset := adj.Offset
	neighbor := adj.Neighbor
	order := make([]int32, n)
	seen := make([]bool, n)
	stack := make([]int32, n)
	cursor := make([]int32, n)
	pos := 0
	for _, root := range Roots(t) {
		sp := 0
		stack[sp] = root
		sp++
		seen[root] = true
		order[pos] = root
		pos++
		cursor[root] = offset[root]
		for sp > 0 {
			u := stack[sp-1]
			if c := cursor[u]; c < offset[u+1] {
				cursor[u] = c + 1
				v := neighbor[c]
				if !seen[v] {
					seen[v] = true
					order[pos] = v
					pos++
					cursor[v] = offset[v]
					stack[sp] = v
					sp++
				}
			} else {
				sp--
			}
		}
	}
	return order
}

// BFSOrder returns the breadth-first order from the root of every component; neighbours are
// visited in ascending slot order.
func BFSOrder(t *model.Topology) []int32 {
	n := t.AssetCount()
	adj := t.Adjacency()
	offset := adj.Offset
	neighbor := adj.Neighbor
	order := make([]int32, n)
	seen := make([]bool, n)
	tail := 0
	for _, root := range Roots(t) {
		head := tail
		order[tail] = root
		tail++
		seen[root] = true
		for head < tail {
			u := order[head]
			head++
			for e, end := offset[u], offset[u+1]; e < end; e++ {
				v := neighbor[e]
				if !seen[v] {
					seen[v] = true
					order[tail] = v
					tail++
				}
			}
		}
	}
	return order
}

// RCMOrder returns the reverse Cuthill-McKee order: breadth-first from a low-degree asset of
// each component, neighbours in ascending degree, the whole order reversed.
func RCMOrder(t *model.Topology) []int32 {
	n := t.AssetCount()
	adj := t.Adjacency()
	offset := adj.Offset
	neighbor := adj.Neighbor
	order := make([]int32, n)
	seen := make([]bool, n)
	// Slots by (degree, slot): the first unseen one starts the next component.
	byDegree := make([]int64, n)
	for i := 0; i < n; i++ {
		byDegree[i] = int64(offset[i+1]-offset[i])<<32 | int64(i)
	}
	slices.Sort(byDegree)
	scratch := make([]int64, 0, 16)
	tail := 0
	for _, packed := range byDegree {
		start := int32(packed)
		if seen[start] {
			continue
		}
		head := tail
		order[tail] = start
		tail++
		seen[start] = true
		for head < tail {
			u := order[head]
			head++
			scratch = scratch[:0]
			for e, end := offset[u], offset[u+1]; e < end; e++ {
				v := neighbor[e]
				if !seen[v] {
					seen[v] = true
					scratch = append(scratch, int64(offset[v+1]-offset[v])<<32|int64(v))
				}
			}
			slices.Sort(scratch)
			for _, p := range scratch {
				order[tail] = int32(p)
				tail++
			}
		}
	}
	slices.Reverse(order)
	return order
}

// ZoneBlocksOrder returns the assets zone by zone, in depth-first rank inside a zone; assets
// without a zone come last. With weights (one per zone of t) the zones are ordered by
// descending weight (ties by zone index), otherwise by zone index. Weights of any other length
// are ignored.
func ZoneBlocksOrder(t *model.Topology, zoneWeight []float64) []int32 {
	n := t.AssetCount()
	nz := len(t.Zones)
	zoneRank := make([]int32, nz)
	if zoneWeight != nil && len(zoneWeight) == nz {
		zs := make([]int32, nz)
		for z := range zs {
			zs[z] = int32(z)
		}
		slices.SortFunc(zs, func(a, b int32) int {
			if c := compareDouble(zoneWeight[b], zoneWeight[a]); c != 0 {
				return c
			}
			return int(a) - int(b)
		})
		for r, z := range zs {
			zoneRank[z] = int32(r)
		}
	} else {
		for z := range zoneRank {
			zoneRank[z] = int32(z)
		}
	}
	dfs := DFSOrder(t)
	assetZone := t.AssetZone
	keys := make([]int64, n)
	for rank, slot := range dfs {
		zr := int64(nz)
		if z := assetZone[slot]; z >= 0 {
			zr = int64(zoneRank[z])
		}
		keys[rank] = zr<<32 | int64(rank)
	}
	slices.Sort(keys)
	order := make([]int32, n)
	for i, key := range keys {
		order[i] = dfs[int32(key)]
	}
	return order
}

// compareDouble orders two numbers as Java's Double.compare does: by value, with -0 before +0
// and every NaN equal to every other NaN and after everything else.
func compareDouble(a, b float64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	x := doubleBits(a)
	y := doubleBits(b)
	if x < y {
		return -1
	}
	if x > y {
		return 1
	}
	return 0
}

// doubleBits is Java's Double.doubleToLongBits: the bits of d, with one pattern for every NaN.
func doubleBits(d float64) int64 {
	if d != d {
		return 0x7ff8000000000000
	}
	return int64(math.Float64bits(d))
}

// IsPermutation reports whether order is a permutation of 0..n-1. A nil slice is no ordering
// at all and is refused even for n = 0, as null was in Java; an empty slice that is not nil is
// the permutation of nothing.
func IsPermutation(order []int32, n int) bool {
	if order == nil || len(order) != n {
		return false
	}
	seen := make([]bool, n)
	for _, v := range order {
		if v < 0 || int(v) >= n || seen[v] {
			return false
		}
		seen[v] = true
	}
	return true
}
