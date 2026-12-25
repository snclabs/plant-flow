package state

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"slices"
)

// PlantState is one immutable version of the state of every asset, as field arrays (structure
// of arrays) cut into blocks of BlockNodes assets in physical order.
//
// A new version shares every array it did not change with the version it was derived from:
// With copies only the field arrays of the blocks it touches. The same mechanism gives
// committed sensor versions, historical versions and virtual scenarios, so a scenario that
// changes one percent of the blocks costs one percent of the state.
//
// A PlantState is read by many goroutines while new versions are derived from it. Nothing
// reachable from a state is written after the function that built it has returned, and callers
// must keep it that way: the exported fields and every slice handed out by a method are read
// only.
type PlantState struct {
	// N is the number of assets. Read only.
	N int
	// BlockNodes is the number of assets per block, a power of two. Read only.
	BlockNodes int

	shift  uint
	mask   int32
	blocks []*block
}

// block is one block. Its slices are shared between versions and must never be written after
// the state that holds the block has been built.
type block struct {
	pressure      []float64
	temperature   []float64
	demand        []int64
	status        []uint8
	quality       [NumFields][]uint8
	demandSum     int64
	demandUsable  int
	demandUnclean int
	// owned has a bit per field whose arrays this block owns while it is being built.
	owned uint8
}

// newBlock returns a block of the given size that owns all its arrays, with every value zero.
func newBlock(size int) *block {
	b := &block{
		pressure:    make([]float64, size),
		temperature: make([]float64, size),
		demand:      make([]int64, size),
		status:      make([]uint8, size),
		owned:       1<<NumFields - 1,
	}
	for f := range b.quality {
		b.quality[f] = make([]uint8, size)
	}
	return b
}

// emptyBlock returns a finished block in which every value is missing.
func emptyBlock(size int) *block {
	b := newBlock(size)
	fillNaN(b.pressure)
	fillNaN(b.temperature)
	b.owned = 0
	return b
}

func fillNaN(a []float64) {
	nan := math.NaN()
	for i := range a {
		a[i] = nan
	}
}

// shallow returns a copy of the block that shares all arrays with it and owns none.
func (b *block) shallow() *block {
	c := *b
	c.owned = 0
	return &c
}

// own makes the block the owner of the arrays of one field, copying them if they are still
// shared.
func (b *block) own(field Field) {
	if field >= NumFields {
		panic(fmt.Sprintf("state: unknown field %d", uint8(field)))
	}
	bit := uint8(1) << field
	if b.owned&bit != 0 {
		return
	}
	b.owned |= bit
	b.quality[field] = slices.Clone(b.quality[field])
	switch field {
	case Pressure:
		b.pressure = slices.Clone(b.pressure)
	case Temperature:
		b.temperature = slices.Clone(b.temperature)
	case Demand:
		b.demand = slices.Clone(b.demand)
	case Status:
		b.status = slices.Clone(b.status)
	}
}

// Change is a new value for one field of one asset. Value carries pressure, temperature or the
// status code; Fixed carries demand in stored units. Index is the physical index of the asset.
type Change struct {
	// Index is the physical index of the asset.
	Index int32
	// Field is the field that changes.
	Field Field
	// Value is the new pressure, temperature or status code; unused for demand.
	Value float64
	// Fixed is the new demand in stored units; unused for the other fields.
	Fixed int64
	// Quality is the new quality code. If it is not usable the value is stored as missing.
	Quality uint8
}

// DemandChange returns a change of the demand of one asset, given in stored units.
func DemandChange(index int32, fixed int64, quality uint8) Change {
	return Change{Index: index, Field: Demand, Fixed: fixed, Quality: quality}
}

// NewChange returns a change of one field of one asset to a value in the unit of the field. A
// demand value is given in L/min and converted to stored units with ToFixed.
func NewChange(index int32, field Field, value float64, quality uint8) Change {
	if field == Demand {
		return Change{Index: index, Field: field, Fixed: ToFixed(value), Quality: quality}
	}
	return Change{Index: index, Field: field, Value: value, Quality: quality}
}

// MissingChange returns a change that carries no value; quality is expected to be one that is
// not usable (Missing or Bad, with or without Late).
func MissingChange(index int32, field Field, quality uint8) Change {
	return Change{Index: index, Field: field, Value: math.NaN(), Quality: quality}
}

// maxBlockNodes is the largest block size: the largest power of two that a Java int holds, so
// that physical indices and block offsets fit an int32.
const maxBlockNodes = 1 << 30

func newPlantState(n, blockNodes int, blocks []*block) *PlantState {
	return &PlantState{
		N:          n,
		BlockNodes: blockNodes,
		shift:      uint(bits.TrailingZeros(uint(blockNodes))),
		mask:       int32(blockNodes - 1),
		blocks:     blocks,
	}
}

// EmptyPlantState returns a state of n assets in which every value is missing. All blocks
// share one set of arrays. It returns an error if blockNodes is not a power of two (at most
// 2^30) or if n is negative or does not fit an int32 physical index.
func EmptyPlantState(n, blockNodes int) (*PlantState, error) {
	if blockNodes < 1 || blockNodes > maxBlockNodes || bits.OnesCount(uint(blockNodes)) != 1 {
		return nil, errors.New("block size must be a power of two")
	}
	if n < 0 || n > math.MaxInt32 {
		return nil, fmt.Errorf("asset count %d is out of range", n)
	}
	empty := emptyBlock(blockNodes)
	blocks := make([]*block, blockCount(n, blockNodes))
	for i := range blocks {
		blocks[i] = empty
	}
	return newPlantState(n, blockNodes, blocks), nil
}

// blockCount is the number of blocks that hold n assets.
func blockCount(n, blockNodes int) int {
	return int((int64(n) + int64(blockNodes) - 1) / int64(blockNodes))
}

// BlockCount returns the number of blocks.
func (s *PlantState) BlockCount() int {
	return len(s.blocks)
}

// With returns the state with the changes applied in order (a later change to the same value
// wins). The receiver is not changed; the result shares with it every array that no change
// touched. With no changes the receiver itself is returned.
//
// With panics if a change names an index outside [0, N) or an unknown field: indices come from
// the layout, never from input, so that is a programming error.
func (s *PlantState) With(changes []Change) *PlantState {
	if len(changes) == 0 {
		return s
	}
	next := slices.Clone(s.blocks)
	for k := range changes {
		c := &changes[k]
		i := c.Index
		if i < 0 || int(i) >= s.N {
			panic(fmt.Sprintf("state index %d", i))
		}
		bi := i >> s.shift
		b := next[bi]
		if b == s.blocks[bi] {
			b = b.shallow()
			next[bi] = b
		}
		b.own(c.Field)
		off := i & s.mask
		q := c.Quality
		switch c.Field {
		case Pressure:
			if Usable(q) {
				b.pressure[off] = c.Value
			} else {
				b.pressure[off] = math.NaN()
			}
		case Temperature:
			if Usable(q) {
				b.temperature[off] = c.Value
			} else {
				b.temperature[off] = math.NaN()
			}
		case Status:
			if Usable(q) {
				b.status[off] = statusByte(c.Value)
			} else {
				b.status[off] = 0
			}
		case Demand:
			oq := b.quality[Demand][off]
			if Usable(oq) {
				b.demandSum -= b.demand[off]
				b.demandUsable--
				if !Clean(oq) {
					b.demandUnclean--
				}
			}
			if Usable(q) {
				b.demand[off] = c.Fixed
				b.demandSum += c.Fixed
				b.demandUsable++
				if !Clean(q) {
					b.demandUnclean++
				}
			} else {
				b.demand[off] = 0
			}
		}
		b.quality[c.Field][off] = q
	}
	// The new blocks are finished: from here on nothing writes to them.
	for bi, b := range next {
		if b != s.blocks[bi] {
			b.owned = 0
		}
	}
	return newPlantState(s.N, s.BlockNodes, next)
}

// statusByte converts a status value to the stored byte the way the Java cast
// (byte) (int) value did: NaN gives 0, the value is cut towards zero and clamped to the int
// range, and the low eight bits are kept.
func statusByte(v float64) uint8 {
	switch {
	case math.IsNaN(v):
		return 0
	case v >= math.MaxInt32:
		return 0xff
	case v <= math.MinInt32:
		return 0
	}
	return uint8(int32(v))
}

// Quality returns the quality code of one field of the asset at physical index p.
func (s *PlantState) Quality(p int32, field Field) uint8 {
	return s.blocks[uint32(p)>>s.shift].quality[field][p&s.mask]
}

// Value returns the value of one field of the asset at physical index p in the unit of the
// field (demand in L/min); NaN when it is not usable.
func (s *PlantState) Value(p int32, field Field) float64 {
	b := s.blocks[uint32(p)>>s.shift]
	off := p & s.mask
	if !Usable(b.quality[field][off]) {
		return math.NaN()
	}
	switch field {
	case Pressure:
		return b.pressure[off]
	case Temperature:
		return b.temperature[off]
	case Demand:
		return FromFixed(b.demand[off])
	default:
		return float64(b.status[off])
	}
}

// DemandFixed returns the demand of the asset at physical index p in stored units; meaningful
// only if the quality is usable.
func (s *PlantState) DemandFixed(p int32) int64 {
	return s.blocks[uint32(p)>>s.shift].demand[p&s.mask]
}

// BlockDemandSum returns the sum of the usable demand values of a block, in stored units.
func (s *PlantState) BlockDemandSum(block int) int64 {
	return s.blocks[block].demandSum
}

// BlockDemandUsable returns the number of usable demand values of a block.
func (s *PlantState) BlockDemandUsable(block int) int {
	return s.blocks[block].demandUsable
}

// BlockDemandUnclean returns the number of demand values of a block that are usable but not
// good (uncertain or late).
func (s *PlantState) BlockDemandUnclean(block int) int {
	return s.blocks[block].demandUnclean
}

// BlockDemand returns the raw demand array of a block, for kernels. Read only.
func (s *PlantState) BlockDemand(block int) []int64 {
	return s.blocks[block].demand
}

// BlockQuality returns the raw quality array of a field of a block, for kernels. Read only.
func (s *PlantState) BlockQuality(block int, field Field) []uint8 {
	return s.blocks[block].quality[field]
}

// BlockValues returns the raw value array of a floating-point field of a block, for kernels.
// Read only. The field must be Pressure or Temperature; as in the Java version, any field
// other than Pressure gives the temperature array.
func (s *PlantState) BlockValues(block int, field Field) []float64 {
	if field == Pressure {
		return s.blocks[block].pressure
	}
	return s.blocks[block].temperature
}

// Remap returns the same values under another index mapping: entry i of the result is entry
// oldIndexOfNew[i] of this state, or missing when that is negative. The result has newN
// assets; oldIndexOfNew must hold at least newN entries and is only read.
func (s *PlantState) Remap(newN int, oldIndexOfNew []int32) *PlantState {
	nb := blockCount(newN, s.BlockNodes)
	next := make([]*block, nb)
	var empty *block
	for bi := 0; bi < nb; bi++ {
		from := bi << s.shift
		to := min(newN, from+s.BlockNodes)
		found := false
		for i := from; i < to && !found; i++ {
			found = oldIndexOfNew[i] >= 0
		}
		if !found {
			if empty == nil {
				empty = emptyBlock(s.BlockNodes)
			}
			next[bi] = empty
			continue
		}
		b := newBlock(s.BlockNodes)
		fillNaN(b.pressure)
		fillNaN(b.temperature)
		for i := from; i < to; i++ {
			o := oldIndexOfNew[i]
			if o < 0 {
				continue
			}
			ob := s.blocks[o>>s.shift]
			oo := o & s.mask
			off := i - from
			b.pressure[off] = ob.pressure[oo]
			b.temperature[off] = ob.temperature[oo]
			b.demand[off] = ob.demand[oo]
			b.status[off] = ob.status[oo]
			for f := range b.quality {
				b.quality[f][off] = ob.quality[f][oo]
			}
			q := b.quality[Demand][off]
			if Usable(q) {
				b.demandSum += b.demand[off]
				b.demandUsable++
				if !Clean(q) {
					b.demandUnclean++
				}
			}
		}
		b.owned = 0
		next[bi] = b
	}
	return newPlantState(newN, s.BlockNodes, next)
}

// sameArray reports whether two block arrays are the same array (not merely equal). Block
// arrays are never empty.
func sameArray[T any](a, b []T) bool {
	return &a[0] == &b[0]
}

// CopiedBytes returns the bytes of field arrays held by this state that it does not share with
// base.
func (s *PlantState) CopiedBytes(base *PlantState) int64 {
	if len(base.blocks) != len(s.blocks) {
		return s.Bytes()
	}
	size := int64(s.BlockNodes)
	var n int64
	for i, x := range s.blocks {
		y := base.blocks[i]
		if x == y {
			continue
		}
		if !sameArray(x.pressure, y.pressure) {
			n += 8 * size
		}
		if !sameArray(x.temperature, y.temperature) {
			n += 8 * size
		}
		if !sameArray(x.demand, y.demand) {
			n += 8 * size
		}
		if !sameArray(x.status, y.status) {
			n += size
		}
		for f := range x.quality {
			if !sameArray(x.quality[f], y.quality[f]) {
				n += size
			}
		}
	}
	return n
}

// DifferingBlocks returns the number of blocks whose arrays differ from those of base (copied
// blocks).
func (s *PlantState) DifferingBlocks(base *PlantState) int {
	if len(base.blocks) != len(s.blocks) {
		return len(s.blocks)
	}
	d := 0
	for i, b := range s.blocks {
		if b != base.blocks[i] {
			d++
		}
	}
	return d
}

// BlockBytes returns the bytes of one full block of state.
func (s *PlantState) BlockBytes() int64 {
	return int64(s.BlockNodes) * (8 + 8 + 8 + 1 + NumFields)
}

// Bytes returns the bytes this state would hold if it shared nothing.
func (s *PlantState) Bytes() int64 {
	return int64(len(s.blocks)) * s.BlockBytes()
}

// SameAt reports whether both states hold the same values and qualities at physical index p of
// this state and physical index q of other.
func (s *PlantState) SameAt(p int32, other *PlantState, q int32) bool {
	for f := Field(0); f < NumFields; f++ {
		qual := s.Quality(p, f)
		if qual != other.Quality(q, f) {
			return false
		}
		if !Usable(qual) {
			continue
		}
		if f == Demand {
			if s.DemandFixed(p) != other.DemandFixed(q) {
				return false
			}
		} else if !sameFloat(s.Value(p, f), other.Value(q, f)) {
			return false
		}
	}
	return true
}

// sameFloat is Java's Double.compare(a, b) == 0: equal bit for bit (so 0.0 and -0.0 differ),
// with every NaN equal to every NaN.
func sameFloat(a, b float64) bool {
	if math.IsNaN(a) || math.IsNaN(b) {
		return math.IsNaN(a) && math.IsNaN(b)
	}
	return math.Float64bits(a) == math.Float64bits(b)
}
