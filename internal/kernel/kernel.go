// Package kernel holds the execution kernels. Each one reads a layout and a state in physical
// index space and returns a value that does not depend on the layout: the same topology and
// state give the same result under every ordering.
package kernel

import (
	"errors"
	"math"
	"math/bits"
	"slices"
	"sort"
	"strconv"

	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/state"
)

// Traversal directions for Reach and ReachInto: which entries of Layout.EdgeDir a search may
// follow.
const (
	// Any follows a link in either direction.
	Any uint8 = layout.DirDown | layout.DirUp
	// Downstream follows directed links in their flow direction only.
	Downstream uint8 = layout.DirDown
	// Upstream follows directed links against their flow direction only.
	Upstream uint8 = layout.DirUp
)

// SumAgg is an exact sum of the additive field over a set of assets. The zero value is the sum
// over no assets (SumAgg.ZERO in Java). Two values can be compared with ==.
type SumAgg struct {
	// Sum is the sum of the usable values, in stored units.
	Sum int64
	// Usable is the number of members whose value is usable.
	Usable int
	// Unclean is the number of members whose value is usable but not good.
	Unclean int
	// Members is the number of assets the sum was taken over.
	Members int
}

// Missing returns the number of members without a usable value.
func (a SumAgg) Missing() int {
	return a.Members - a.Usable
}

// Plus returns the aggregate over the members of both.
func (a SumAgg) Plus(o SumAgg) SumAgg {
	return SumAgg{Sum: a.Sum + o.Sum, Usable: a.Usable + o.Usable, Unclean: a.Unclean + o.Unclean, Members: a.Members + o.Members}
}

// Quality returns "complete", "uncertain", "partial" or "empty".
func (a SumAgg) Quality() string {
	return aggQuality(a.Usable, a.Unclean, a.Members)
}

// FloatAgg is the minimum, maximum and sum of a floating-point field over a set of assets.
// Min and Max are NaN when no member has a usable value, so compare two values with Equal
// rather than ==.
type FloatAgg struct {
	// Min is the smallest usable value, or NaN.
	Min float64
	// Max is the largest usable value, or NaN.
	Max float64
	// Sum is the sum of the usable values.
	Sum float64
	// Usable is the number of members whose value is usable.
	Usable int
	// Unclean is the number of members whose value is usable but not good.
	Unclean int
	// Members is the number of assets the aggregate was taken over.
	Members int
}

// Mean returns the mean of the usable values, or NaN when there is none.
func (a FloatAgg) Mean() float64 {
	if a.Usable == 0 {
		return math.NaN()
	}
	return a.Sum / float64(a.Usable)
}

// Missing returns the number of members without a usable value.
func (a FloatAgg) Missing() int {
	return a.Members - a.Usable
}

// Quality returns "complete", "uncertain", "partial" or "empty".
func (a FloatAgg) Quality() string {
	return aggQuality(a.Usable, a.Unclean, a.Members)
}

// Equal reports whether two aggregates are the same, as the equals of the Java record did:
// the numbers are compared by their bits, so NaN equals NaN and 0 differs from -0.
func (a FloatAgg) Equal(o FloatAgg) bool {
	return sameDouble(a.Min, o.Min) && sameDouble(a.Max, o.Max) && sameDouble(a.Sum, o.Sum) &&
		a.Usable == o.Usable && a.Unclean == o.Unclean && a.Members == o.Members
}

func sameDouble(a, b float64) bool {
	if a != a || b != b {
		return a != a && b != b
	}
	return math.Float64bits(a) == math.Float64bits(b)
}

// aggQuality is the standing of an aggregate: never "complete" unless every member counted
// and every value was good.
func aggQuality(usable, unclean, members int) string {
	if members == 0 || usable == 0 {
		return "empty"
	}
	if usable < members {
		return "partial"
	}
	if unclean > 0 {
		return "uncertain"
	}
	return "complete"
}

// ------------------------------------------------------------ CONNECTED ---

// Scratch is the working memory of a search, reusable between searches over layouts of up to
// n assets. It must not be used by two searches at the same time.
type Scratch struct {
	seen []uint64
	// Queue holds, after a search, the visited physical indices in visiting order: the first
	// ReachInto(...) entries are valid.
	Queue []int32
}

// NewScratch returns working memory for layouts of up to n assets.
func NewScratch(n int) *Scratch {
	return &Scratch{
		seen:  make([]uint64, (n+63)>>6),
		Queue: make([]int32, n),
	}
}

// Reach is a breadth-first reachability search over open links, including loops. A link is
// followed from u to v if it is open and its direction allows dirMask (Any, Downstream or
// Upstream). open holds one flag per adjacency entry of the layout (Layout.OpenMask) and
// starts holds physical indices. It returns the visited physical indices in visiting order
// (the starts first, each once).
//
// This is connectivity of the model. It says a path exists; it does not say that flow,
// pressure or temperature are sufficient.
func Reach(l *layout.Layout, open []bool, starts []int32, dirMask uint8) []int32 {
	scratch := NewScratch(l.N)
	visited := scratch.Queue[:ReachInto(l, open, starts, dirMask, scratch)]
	if len(visited) < len(scratch.Queue) {
		// A copy of the right length, so that a short result does not keep the whole queue.
		visited = slices.Clone(visited)
	}
	return visited
}

// ReachInto is the search of Reach with caller-provided working memory, so that repeated
// searches allocate nothing. It returns how many assets were visited; they are in
// scratch.Queue. The scratch must have been made for at least l.N assets.
func ReachInto(l *layout.Layout, open []bool, starts []int32, dirMask uint8, scratch *Scratch) int {
	n := l.N
	seen := scratch.seen[:(n+63)>>6]
	queue := scratch.Queue[:n]
	clear(seen)
	tail := 0
	for _, s := range starts {
		word := uint32(s) >> 6
		bit := uint64(1) << (uint32(s) & 63)
		if seen[word]&bit == 0 {
			seen[word] |= bit
			queue[tail] = s
			tail++
		}
	}
	offset := l.Offset
	neighbor := l.Neighbor
	dir := l.EdgeDir
	for head := 0; head < tail; head++ {
		u := queue[head]
		for e, end := int(offset[u]), int(offset[u+1]); e < end; e++ {
			if !open[e] || dir[e]&dirMask == 0 {
				continue
			}
			v := neighbor[e]
			word := uint32(v) >> 6
			bit := uint64(1) << (uint32(v) & 63)
			if seen[word]&bit == 0 {
				seen[word] |= bit
				queue[tail] = v
				tail++
			}
		}
	}
	return tail
}

// Components returns the component label per physical index over open links, ignoring
// direction. Labels are dense, starting at 0 in order of the smallest physical index of each
// component.
func Components(l *layout.Layout, open []bool) []int32 {
	n := l.N
	offset := l.Offset
	neighbor := l.Neighbor
	label := make([]int32, n)
	for i := range label {
		label[i] = -1
	}
	queue := make([]int32, n)
	next := int32(0)
	for s := 0; s < n; s++ {
		if label[s] >= 0 {
			continue
		}
		head := 0
		tail := 0
		queue[tail] = int32(s)
		tail++
		label[s] = next
		for head < tail {
			u := queue[head]
			head++
			for e, end := int(offset[u]), int(offset[u+1]); e < end; e++ {
				v := neighbor[e]
				if open[e] && label[v] < 0 {
					label[v] = next
					queue[tail] = v
					tail++
				}
			}
		}
		next++
	}
	return label
}

// ------------------------------------------------------------- AGG_ZONE ---

// SumDemand returns the exact demand sum over sorted physical indices, by a full scan.
func SumDemand(s *state.PlantState, members []int32) SumAgg {
	sum := int64(0)
	usable := 0
	unclean := 0
	shift := uint(bits.TrailingZeros(uint(s.BlockNodes)))
	mask := int32(s.BlockNodes - 1)
	i := 0
	for i < len(members) {
		block := uint32(members[i]) >> shift
		demand := s.BlockDemand(int(block))
		quality := s.BlockQuality(int(block), state.Demand)
		for ; i < len(members) && uint32(members[i])>>shift == block; i++ {
			off := members[i] & mask
			q := quality[off]
			if state.Usable(q) {
				sum += demand[off]
				usable++
				if q != state.Good {
					unclean++
				}
			}
		}
	}
	return SumAgg{Sum: sum, Usable: usable, Unclean: unclean, Members: len(members)}
}

// SumDemandRange returns the exact demand sum over the physical range [from, to), using the
// summaries of the blocks that lie wholly inside the range.
func SumDemandRange(s *state.PlantState, from, to int32) SumAgg {
	if from >= to {
		return SumAgg{}
	}
	sum := int64(0)
	usable := 0
	unclean := 0
	b := s.BlockNodes
	shift := uint(bits.TrailingZeros(uint(b)))
	end := int(to)
	i := int(from)
	for i < end {
		block := i >> shift
		blockStart := block << shift
		blockEnd := blockStart + b
		if i == blockStart && blockEnd <= end {
			sum += s.BlockDemandSum(block)
			usable += s.BlockDemandUsable(block)
			unclean += s.BlockDemandUnclean(block)
			i = blockEnd
			continue
		}
		stop := min(end, blockEnd)
		demand := s.BlockDemand(block)[i-blockStart : stop-blockStart]
		quality := s.BlockQuality(block, state.Demand)[i-blockStart : stop-blockStart]
		for k, q := range quality {
			if state.Usable(q) {
				sum += demand[k]
				usable++
				if q != state.Good {
					unclean++
				}
			}
		}
		i = stop
	}
	return SumAgg{Sum: sum, Usable: usable, Unclean: unclean, Members: int(to - from)}
}

// SumDemandGather returns the demand sum over pre[from:to]: a subtree in a layout that is not
// depth-first.
func SumDemandGather(s *state.PlantState, pre []int32, from, to int32) SumAgg {
	sum := int64(0)
	usable := 0
	unclean := 0
	if from < to {
		for _, i := range pre[from:to] {
			q := s.Quality(i, state.Demand)
			if state.Usable(q) {
				sum += s.DemandFixed(i)
				usable++
				if q != state.Good {
					unclean++
				}
			}
		}
	}
	return SumAgg{Sum: sum, Usable: usable, Unclean: unclean, Members: int(to - from)}
}

// AggFloat returns the minimum, maximum and sum of pressure or temperature over physical
// indices. It returns an error for any other field.
func AggFloat(s *state.PlantState, members []int32, field state.Field) (FloatAgg, error) {
	if field != state.Pressure && field != state.Temperature {
		return FloatAgg{}, errors.New("not a floating-point field: " + field.String())
	}
	usable := 0
	unclean := 0
	shift := uint(bits.TrailingZeros(uint(s.BlockNodes)))
	mask := int32(s.BlockNodes - 1)
	// A sum of floating-point numbers depends on the order of its terms, and member order
	// differs between layouts. The usable values are therefore sorted first, so the mean is
	// bit-identical under every layout; min and max are exact in any order.
	values := make([]float64, len(members))
	for _, member := range members {
		block := int(uint32(member) >> shift)
		off := member & mask
		q := s.BlockQuality(block, field)[off]
		if !state.Usable(q) {
			continue
		}
		values[usable] = s.BlockValues(block, field)[off]
		usable++
		if q != state.Good {
			unclean++
		}
	}
	values = values[:usable]
	sortDoubles(values)
	// A compensated sum in ascending order. There is no product in it, so no platform can
	// fuse two of its operations into one.
	sum := 0.0
	comp := 0.0
	for _, v := range values {
		y := v - comp
		t := sum + y
		comp = (t - sum) - y
		sum = t
	}
	lo := math.NaN()
	hi := math.NaN()
	if usable > 0 {
		lo = values[0]
		hi = values[usable-1]
	}
	return FloatAgg{Min: lo, Max: hi, Sum: sum, Usable: usable, Unclean: unclean, Members: len(members)}, nil
}

// sortDoubles sorts values into the order of Java's Arrays.sort(double[]): ascending, with -0
// before +0 and every NaN at the end. slices.Sort alone would not do: it puts NaN first and
// treats the two zeros as equal, so which zero comes first (and is reported as the minimum)
// would depend on the order of the members, that is on the layout.
func sortDoubles(values []float64) {
	slices.Sort(values)
	// slices.Sort puts every NaN at the front; move them to the end.
	nans := 0
	for nans < len(values) && values[nans] != values[nans] {
		nans++
	}
	if nans > 0 {
		slices.Reverse(values[:nans])
		slices.Reverse(values[nans:])
		slices.Reverse(values)
		values = values[:len(values)-nans]
	}
	// The zeros form one run; put its negative zeros first.
	start := sort.SearchFloat64s(values, 0)
	end := start
	negative := 0
	for end < len(values) && values[end] == 0 {
		if math.Signbit(values[end]) {
			negative++
		}
		end++
	}
	if negative > 0 && negative < end-start {
		for k := start; k < end; k++ {
			if k-start < negative {
				values[k] = math.Copysign(0, -1)
			} else {
				values[k] = 0
			}
		}
	}
}

// -------------------------------------------------------------- Fenwick ---

// Fenwick is a binary indexed tree over int64 values: point update and prefix sum. It is not
// safe for use by several goroutines while one of them calls Add.
type Fenwick struct {
	tree []int64
}

// NewFenwick returns a tree of n zeros.
func NewFenwick(n int) *Fenwick {
	return &Fenwick{tree: make([]int64, n+1)}
}

// NewFenwickFrom builds the tree of values in linear time. The values are copied.
func NewFenwickFrom(values []int64) *Fenwick {
	tree := make([]int64, len(values)+1)
	copy(tree[1:], values)
	for i := 1; i < len(tree); i++ {
		if parent := i + (i & -i); parent < len(tree) {
			tree[parent] += tree[i]
		}
	}
	return &Fenwick{tree: tree}
}

// Size returns the number of values.
func (f *Fenwick) Size() int {
	return len(f.tree) - 1
}

// Add adds delta to the value at index. It panics if index is negative; an index of Size() or
// more changes nothing, as in the Java version.
func (f *Fenwick) Add(index int32, delta int64) {
	tree := f.tree
	if index < 0 {
		// Without the check an index of -1 would keep the loop below from ever ending.
		panic("kernel: negative Fenwick index " + strconv.Itoa(int(index)))
	}
	for i := int(index) + 1; i < len(tree); i += i & -i {
		tree[i] += delta
	}
}

// Prefix returns the sum of [0, end). It panics if end is larger than Size(); an end that is
// not positive gives 0.
func (f *Fenwick) Prefix(end int32) int64 {
	tree := f.tree
	s := int64(0)
	for i := int(end); i > 0; i -= i & -i {
		s += tree[i]
	}
	return s
}

// Range returns the sum of [from, to).
func (f *Fenwick) Range(from, to int32) int64 {
	return f.Prefix(to) - f.Prefix(from)
}
