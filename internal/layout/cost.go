package layout

import "slices"

// The relocation score of a candidate layout:
//
//	J(P) = sum over co-accessed pairs (i, j) of w_ij * [block(P_i) != block(P_j)] + lambda*C + mu*M
//
// Pairs come from access groups: every pair of assets inside one group (a zone that is
// aggregated, a subtree that is summed, the assets one trace visits) is accessed together with
// the weight of the group. For a group of size g whose members fall into blocks with counts
// c_b, the number of pairs split across blocks is (g^2 - sum c_b^2) / 2, so the sum is computed
// without enumerating pairs. C is the build and switch cost, M the extra memory.

// Group is a set of assets accessed together, with how often.
type Group struct {
	// Label names the group, for reports.
	Label string
	// Weight is how often the group is accessed.
	Weight float64
	// Slots holds the slots of the members.
	Slots []int32
	// Adjacent says how the members are accessed: false for a scan, where every member is read
	// with every other one; true for a search, which reads an asset together with its
	// neighbours, so the pairs that count are the links among the members.
	Adjacent bool
}

// Cost is the score of a layout and the terms it is the sum of.
type Cost struct {
	// SplitPairs is the weighted number of co-accessed pairs that lie in different blocks.
	SplitPairs float64
	// BuildPenalty is lambda times the build and switch cost.
	BuildPenalty float64
	// MemoryPenalty is mu times the extra memory.
	MemoryPenalty float64
	// Total is the sum of the three.
	Total float64
}

// sortedBlocks returns the block of every member, ascending.
func sortedBlocks(l *Layout, slots []int32) []int32 {
	phys := l.Phys
	shift := l.BlockShift
	blocks := make([]int32, len(slots))
	for i, s := range slots {
		blocks[i] = int32(uint32(phys[s]) >> shift)
	}
	slices.Sort(blocks)
	return blocks
}

// SplitPairs returns the number of member pairs that lie in different blocks.
func SplitPairs(l *Layout, slots []int32) float64 {
	blocks := sortedBlocks(l, slots)
	g := float64(len(blocks))
	same := 0.0
	i := 0
	for i < len(blocks) {
		j := i
		for j < len(blocks) && blocks[j] == blocks[i] {
			j++
		}
		c := float64(j - i)
		// The conversions keep each product a value of its own, so that it is rounded before
		// it is added, on every platform as in Java.
		same += float64(c * c)
		i = j
	}
	return (float64(g*g) - same) / 2.0
}

// BlocksTouched returns the number of distinct blocks the members lie in: the estimated block
// reads of a cold scan.
func BlocksTouched(l *Layout, slots []int32) int {
	blocks := sortedBlocks(l, slots)
	count := 0
	for i, b := range blocks {
		if i == 0 || b != blocks[i-1] {
			count++
		}
	}
	return count
}

// Runs returns the number of maximal runs of consecutive physical indices among the members.
func Runs(l *Layout, slots []int32) int {
	phys := l.Phys
	p := make([]int32, len(slots))
	for i, s := range slots {
		p[i] = phys[s]
	}
	slices.Sort(p)
	runs := 0
	for i, v := range p {
		if i == 0 || v != p[i-1]+1 {
			runs++
		}
	}
	return runs
}

// EdgeCut returns the number of links whose two ends lie in different blocks.
func EdgeCut(l *Layout) int64 {
	offset := l.Offset
	neighbor := l.Neighbor
	shift := l.BlockShift
	cut := int64(0)
	for u := 0; u < l.N; u++ {
		bu := uint32(u) >> shift
		for e, end := offset[u], offset[u+1]; e < end; e++ {
			v := neighbor[e]
			if int(v) > u && uint32(v)>>shift != bu {
				cut++
			}
		}
	}
	return cut
}

// EdgeCutWithin returns the number of links between two of the given assets whose ends lie in
// different blocks.
func EdgeCutWithin(l *Layout, slots []int32) int64 {
	phys := l.Phys
	offset := l.Offset
	neighbor := l.Neighbor
	shift := l.BlockShift
	in := make([]bool, l.N)
	for _, s := range slots {
		in[phys[s]] = true
	}
	cut := int64(0)
	for _, s := range slots {
		u := phys[s]
		bu := uint32(u) >> shift
		for e, end := offset[u], offset[u+1]; e < end; e++ {
			v := neighbor[e]
			if v > u && in[v] && uint32(v)>>shift != bu {
				cut++
			}
		}
	}
	return cut
}

// Evaluate returns the score of a layout for the access groups, the build and switch cost in
// seconds (weighted by lambda) and the extra memory in megabytes (weighted by mu). A group that
// is searched (Adjacent) counts the links it cuts, any other group the pairs it splits.
func Evaluate(l *Layout, groups []Group, lambda, costSeconds, mu, memoryMb float64) Cost {
	split := 0.0
	for i := range groups {
		g := &groups[i]
		var pairs float64
		if g.Adjacent {
			pairs = float64(EdgeCutWithin(l, g.Slots))
		} else {
			pairs = SplitPairs(l, g.Slots)
		}
		// Each product is rounded before it is added (see SplitPairs).
		split += float64(g.Weight * pairs)
	}
	c := float64(lambda * costSeconds)
	mem := float64(mu * memoryMb)
	return Cost{SplitPairs: split, BuildPenalty: c, MemoryPenalty: mem, Total: split + c + mem}
}
