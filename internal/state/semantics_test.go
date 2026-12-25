package state_test

// Tests that have no counterpart in the Java suite: they pin down the points where Go could
// silently differ from Java (rounding, case folding, numeric casts) and the rule that a
// published state is never written.

import (
	"math"
	"math/big"
	"math/rand"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/snclabs/plant-flow/internal/state"
)

func TestFieldsCarryTheJavaNamesAndUnits(t *testing.T) {
	want := []struct {
		f        state.Field
		ordinal  int
		name     string
		label    string
		unit     string
		additive bool
	}{
		{state.Pressure, 0, "PRESSURE", "pressure", "kPa", false},
		{state.Temperature, 1, "TEMPERATURE", "temperature", "degC", false},
		{state.Demand, 2, "DEMAND", "demand", "L/min", true},
		{state.Status, 3, "STATUS", "status", "code", false},
	}
	fields := state.Fields()
	if len(fields) != state.NumFields || len(want) != state.NumFields {
		t.Fatalf("Fields() has %d entries, want %d", len(fields), state.NumFields)
	}
	for i, w := range want {
		f := fields[i]
		if f != w.f || int(f) != w.ordinal {
			t.Fatalf("Fields()[%d] = %d, want %d", i, f, w.ordinal)
		}
		if f.String() != w.name || f.Label() != w.label || f.Unit() != w.unit || f.Additive() != w.additive {
			t.Fatalf("field %d: %q %q %q %v", i, f.String(), f.Label(), f.Unit(), f.Additive())
		}
		for _, s := range []string{w.label, w.name} {
			if got, ok := state.ParseField(s); !ok || got != f {
				t.Fatalf("ParseField(%q) = %v, %v", s, got, ok)
			}
		}
	}
	// Fields returns a fresh slice: writing to it does not change the next result.
	fields[0] = state.Status
	if state.Fields()[0] != state.Pressure {
		t.Fatal("Fields() returned a shared slice")
	}
	if state.DemandScale != 1000 || state.DemandMax != 1e6 {
		t.Fatal("demand constants changed")
	}
	if got := state.ToFixed(state.DemandMax); got != 1_000_000_000 {
		t.Fatalf("ToFixed(DemandMax) = %d", got)
	}
}

func TestParsingFoldsCaseAsJavaDid(t *testing.T) {
	for _, s := range []string{"DEMAND", "Demand", "COOLING_DEMAND", "Virtual_Demand"} {
		if f, ok := state.ParseField(s); !ok || f != state.Demand {
			t.Fatalf("ParseField(%q) = %v, %v", s, f, ok)
		}
	}
	// Not names in Java either: surrounding space, the long s (which lowers to itself) and
	// the dotted capital I (which Java lowers to two characters).
	for _, s := range []string{" demand", "demand ", "preſſure", "İ", "coolİng_demand", "statuſ", "virtual-demand", "demand\x00"} {
		if f, ok := state.ParseField(s); ok {
			t.Fatalf("ParseField(%q) = %v, want no field", s, f)
		}
	}
	words := map[string]uint8{"good": state.Good, "UNCERTAIN": state.Uncertain, "Bad": state.Bad, "mIsSiNg": state.Missing}
	for s, want := range words {
		if q, ok := state.ParseQuality(s); !ok || q != int(want) {
			t.Fatalf("ParseQuality(%q) = %d, %v, want %d", s, q, ok, want)
		}
		if q, ok := state.ParseOptionalQuality(&s); !ok || q != int(want) {
			t.Fatalf("ParseOptionalQuality(%q) = %d, %v, want %d", s, q, ok, want)
		}
	}
	for _, s := range []string{"", "late", "good+late", "mİssing", "miſsing", " good"} {
		if q, ok := state.ParseQuality(s); ok || q != -1 {
			t.Fatalf("ParseQuality(%q) = %d, %v, want -1, false", s, q, ok)
		}
		if q, ok := state.ParseOptionalQuality(&s); ok || q != -1 {
			t.Fatalf("ParseOptionalQuality(%q) = %d, %v, want -1, false", s, q, ok)
		}
	}
}

func TestQualityCodesAreTheStoredOnes(t *testing.T) {
	if state.Missing != 0 || state.Good != 1 || state.Uncertain != 2 || state.Bad != 3 || state.Late != 0x80 {
		t.Fatal("quality codes changed; they are stored on disk")
	}
	labels := map[uint8]string{
		state.Missing:                "missing",
		state.Good:                   "good",
		state.Uncertain:              "uncertain",
		state.Bad:                    "bad",
		state.Missing | state.Late:   "missing+late",
		state.Uncertain | state.Late: "uncertain+late",
		state.Bad | state.Late:       "bad+late",
		4:                            "missing",
		0x7f:                         "missing",
		0xff:                         "missing+late",
	}
	for q, want := range labels {
		if got := state.Label(q); got != want {
			t.Fatalf("Label(%#x) = %q, want %q", q, got, want)
		}
	}
	for q := 0; q < 256; q++ {
		c := uint8(q)
		base := c & 0x7f
		if state.Base(c) != base || state.IsLate(c) != (c >= 0x80) ||
			state.Usable(c) != (base == 1 || base == 2) || state.Clean(c) != (c == 1) {
			t.Fatalf("quality functions disagree at %#x", q)
		}
	}
}

// javaRound is Math.round(double) by exact arithmetic: floor(x + 1/2), clamped.
func javaRound(x float64) int64 {
	if math.IsNaN(x) {
		return 0
	}
	if math.IsInf(x, 1) || x >= 1<<63 {
		return math.MaxInt64
	}
	if math.IsInf(x, -1) || x <= -(1<<63) {
		return math.MinInt64
	}
	sum := new(big.Float).SetPrec(2000).Add(big.NewFloat(x), big.NewFloat(0.5))
	i, acc := sum.Int(nil)
	if acc == big.Above { // Int cuts towards zero: a negative fraction was cut upwards
		i.Sub(i, big.NewInt(1))
	}
	return i.Int64()
}

// javaToFixed is Field.toFixed: the product rounded to a double, then Math.round.
func javaToFixed(x float64) int64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return javaRound(x)
	}
	p := new(big.Float).SetPrec(2000).Mul(big.NewFloat(x), big.NewFloat(1000))
	f, _ := p.Float64()
	return javaRound(f)
}

func TestToFixedRoundsAsJavaMathRound(t *testing.T) {
	cases := []struct {
		in   float64
		want int64
	}{
		{0, 0},
		{math.Copysign(0, -1), 0},
		{0.0005, 1},
		{0.0004, 0},
		{0.0015, 2},
		{0.0025, 3},
		{100.5, 100_500},
		{1e6, 1_000_000_000},
		{0.00049999999999999994, 0},
		{-0.0005, 0}, // ties go up, not away from zero
		{-0.0015, -1},
		{-0.0025, -2},
		{-0.0026, -3},
		{-1, -1000},
		{math.NaN(), 0},
		{math.Inf(1), math.MaxInt64},
		{math.Inf(-1), math.MinInt64},
		{1e300, math.MaxInt64},
		{-1e300, math.MinInt64},
		{9.3e15, math.MaxInt64},
		{4.5e12, 4_500_000_000_000_000},
	}
	for _, c := range cases {
		if got := state.ToFixed(c.in); got != c.want {
			t.Fatalf("ToFixed(%v) = %d, want %d", c.in, got, c.want)
		}
		if ref := javaToFixed(c.in); ref != c.want {
			t.Fatalf("reference for %v = %d, want %d", c.in, ref, c.want)
		}
	}
	r := rand.New(rand.NewSource(23))
	for k := 0; k < 200_000; k++ {
		var x float64
		switch k % 4 {
		case 0: // a number of thousandths and a half, where rounding is decided by the last bit
			x = (float64(r.Int63n(2_000_000_000)) + 0.5) / 1000
		case 1:
			x = r.Float64() * 1e6
		case 2:
			x = float64(r.Int63n(1_000_000_000)) / 1000
		default:
			x = (r.Float64() - 0.5) * 20
		}
		want := javaToFixed(x)
		if got := state.ToFixed(x); got != want {
			t.Fatalf("ToFixed(%v) = %d, want %d", x, got, want)
		}
		if x >= 0 {
			// For accepted (non-negative) demand, Math.round is math.Round.
			if alt := int64(math.Round(float64(x * 1000))); alt != want {
				t.Fatalf("math.Round disagrees at %v: %d, want %d", x, alt, want)
			}
			if back := state.ToFixed(state.FromFixed(want)); back != want {
				t.Fatalf("ToFixed(FromFixed(%d)) = %d", want, back)
			}
		}
	}
}

func TestStatusIsStoredAsTheJavaCastDid(t *testing.T) {
	cases := []struct {
		in   float64
		want float64
	}{
		{0, 0}, {1, 1}, {200, 200}, {255, 255}, {7.9, 7}, {256, 0}, {257, 1}, {-1, 255}, {-0.5, 0},
		{math.NaN(), 0}, {math.Inf(1), 255}, {math.Inf(-1), 0}, {1e300, 255}, {-1e300, 0},
		{2147483647, 255}, {2147483648, 255}, {-2147483648, 0}, {-2147483649, 0},
	}
	for _, c := range cases {
		s := empty(t, 4, 4).With([]state.Change{state.NewChange(2, state.Status, c.in, state.Good)})
		if got := s.Value(2, state.Status); got != c.want {
			t.Fatalf("status %v reads %v, want %v", c.in, got, c.want)
		}
	}
	// A status that is not usable reads as missing and is stored as 0.
	s := empty(t, 4, 4).With([]state.Change{
		state.NewChange(2, state.Status, 9, state.Good),
		state.NewChange(2, state.Status, 9, state.Bad),
	})
	if got := s.Value(2, state.Status); !math.IsNaN(got) {
		t.Fatalf("bad status reads %v, want NaN", got)
	}
}

func TestChangeConstructors(t *testing.T) {
	if got, want := state.DemandChange(7, 1234, state.Uncertain), (state.Change{Index: 7, Field: state.Demand, Fixed: 1234, Quality: state.Uncertain}); got != want {
		t.Fatalf("DemandChange = %+v, want %+v", got, want)
	}
	if got, want := state.NewChange(7, state.Demand, 1.2345, state.Good), (state.Change{Index: 7, Field: state.Demand, Fixed: 1235, Quality: state.Good}); got != want {
		t.Fatalf("NewChange(demand) = %+v, want %+v", got, want)
	}
	if got, want := state.NewChange(7, state.Pressure, 301.5, state.Good), (state.Change{Index: 7, Field: state.Pressure, Value: 301.5, Quality: state.Good}); got != want {
		t.Fatalf("NewChange(pressure) = %+v, want %+v", got, want)
	}
	m := state.MissingChange(7, state.Demand, state.Bad)
	if m.Index != 7 || m.Field != state.Demand || !math.IsNaN(m.Value) || m.Fixed != 0 || m.Quality != state.Bad {
		t.Fatalf("MissingChange = %+v", m)
	}
}

func TestEmptyRefusesBadSizes(t *testing.T) {
	for _, b := range []int{0, -1, -8, 3, 6, 12, 1<<30 + 1} {
		if _, err := state.EmptyPlantState(10, b); err == nil {
			t.Fatalf("block size %d must be refused", b)
		}
	}
	if _, err := state.EmptyPlantState(-1, 8); err == nil {
		t.Fatal("a negative asset count must be refused")
	}
	for _, b := range []int{1, 2, 8, 512, 1 << 20} {
		s := empty(t, 10, b)
		if s.N != 10 || s.BlockNodes != b || s.BlockCount() != (10+b-1)/b {
			t.Fatalf("EmptyPlantState(10, %d): N=%d BlockNodes=%d blocks=%d", b, s.N, s.BlockNodes, s.BlockCount())
		}
		if s.BlockBytes() != int64(b)*29 || s.Bytes() != int64(s.BlockCount())*int64(b)*29 {
			t.Fatalf("EmptyPlantState(10, %d): BlockBytes=%d Bytes=%d", b, s.BlockBytes(), s.Bytes())
		}
	}
	// All blocks of an empty state share one set of arrays.
	s := empty(t, 100, 8)
	if !sameArray(s.BlockDemand(0), s.BlockDemand(12)) || !sameArray(s.BlockQuality(1, state.Pressure), s.BlockQuality(7, state.Pressure)) {
		t.Fatal("the blocks of an empty state do not share their arrays")
	}
	if s.DifferingBlocks(s) != 0 || s.DifferingBlocks(empty(t, 100, 8)) != 13 || s.DifferingBlocks(empty(t, 8, 8)) != 13 {
		t.Fatal("DifferingBlocks is wrong for empty states")
	}
}

func TestWithPanicsOnAProgrammingError(t *testing.T) {
	s := empty(t, 10, 8) // two blocks; indices 10..15 are padding, not assets
	for _, i := range []int32{-1, 10, 15, 16, math.MaxInt32, math.MinInt32} {
		if !panics(func() { s.With([]state.Change{state.NewChange(i, state.Pressure, 1, state.Good)}) }) {
			t.Fatalf("index %d must panic", i)
		}
	}
	if !panics(func() { s.With([]state.Change{{Index: 1, Field: state.Field(4), Quality: state.Good}}) }) {
		t.Fatal("an unknown field must panic")
	}
	// A failed With leaves the state as it was.
	if s.Quality(1, state.Pressure) != state.Missing || s.DifferingBlocks(empty(t, 10, 8)) != 2 {
		t.Fatal("a failed With changed the state")
	}
}

func TestSameAtComparesAsDoubleCompare(t *testing.T) {
	mk := func(f state.Field, v float64, q uint8) *state.PlantState {
		return empty(t, 4, 4).With([]state.Change{{Index: 1, Field: f, Value: v, Quality: q}})
	}
	zero, negZero := mk(state.Pressure, 0, state.Good), mk(state.Pressure, math.Copysign(0, -1), state.Good)
	if zero.SameAt(1, negZero, 1) {
		t.Fatal("0.0 and -0.0 must differ, as with Double.compare")
	}
	if !zero.SameAt(1, zero, 1) || !negZero.SameAt(1, mk(state.Pressure, math.Copysign(0, -1), state.Good), 1) {
		t.Fatal("equal values must be the same")
	}
	nan := mk(state.Temperature, math.NaN(), state.Good)
	if !nan.SameAt(1, mk(state.Temperature, math.Float64frombits(0x7ff8000000000001), state.Good), 1) {
		t.Fatal("NaN must equal NaN, as with Double.compare")
	}
	if zero.SameAt(1, mk(state.Pressure, 0, state.Uncertain), 1) {
		t.Fatal("a different quality must differ")
	}
	// Values that are not usable are not compared.
	if !mk(state.Pressure, 1, state.Bad).SameAt(1, mk(state.Pressure, 2, state.Bad), 1) {
		t.Fatal("values that are not usable must not be compared")
	}
	a := empty(t, 4, 4).With([]state.Change{state.DemandChange(1, 5, state.Good)})
	b := empty(t, 8, 4).With([]state.Change{state.DemandChange(6, 5, state.Good), state.DemandChange(7, 6, state.Good)})
	if !a.SameAt(1, b, 6) || a.SameAt(1, b, 7) || a.SameAt(1, b, 0) || !a.SameAt(0, b, 0) {
		t.Fatal("SameAt is wrong for demand")
	}
}

func TestRemapSharesOneEmptyBlockAndKeepsTheSource(t *testing.T) {
	s := empty(t, 16, 4).With([]state.Change{
		state.DemandChange(0, 10, state.Good),
		state.DemandChange(9, 20, state.Uncertain|state.Late),
		state.NewChange(9, state.Status, 3, state.Good),
		state.MissingChange(10, state.Demand, state.Bad),
	})
	before := snapshot(s)
	old := []int32{-1, -1, -1, -1, 9, 0, 10, -1, -1, -1, -1, -1, -1, 9}
	u := s.Remap(len(old), old)
	if u.N != 14 || u.BlockNodes != 4 || u.BlockCount() != 4 {
		t.Fatalf("Remap: N=%d BlockNodes=%d blocks=%d", u.N, u.BlockNodes, u.BlockCount())
	}
	if !sameArray(u.BlockDemand(0), u.BlockDemand(2)) {
		t.Fatal("blocks without values do not share one empty block")
	}
	if u.BlockDemandSum(1) != 30 || u.BlockDemandUsable(1) != 2 || u.BlockDemandUnclean(1) != 1 {
		t.Fatalf("summary of block 1: %d %d %d", u.BlockDemandSum(1), u.BlockDemandUsable(1), u.BlockDemandUnclean(1))
	}
	if u.BlockDemandSum(3) != 20 || u.BlockDemandUsable(3) != 1 || u.BlockDemandUnclean(3) != 1 {
		t.Fatalf("summary of block 3: %d %d %d", u.BlockDemandSum(3), u.BlockDemandUsable(3), u.BlockDemandUnclean(3))
	}
	if u.Quality(6, state.Demand) != state.Bad || u.Value(4, state.Status) != 3 || u.Quality(4, state.Demand) != state.Uncertain|state.Late {
		t.Fatal("Remap lost a quality or a value")
	}
	// The result shares nothing with the source, and the source is untouched.
	if u.DifferingBlocks(u) != 0 || u.CopiedBytes(s) != u.Bytes() {
		t.Fatalf("CopiedBytes against the source = %d, want %d", u.CopiedBytes(s), u.Bytes())
	}
	if !before.equal(snapshot(s)) {
		t.Fatal("Remap changed its source")
	}
	if e := s.Remap(0, nil); e.N != 0 || e.BlockCount() != 0 {
		t.Fatal("Remap to no assets must give an empty state")
	}
}

// contents is a deep copy of everything a state exposes.
type contents struct {
	demand  [][]int64
	values  [2][][]float64
	quality [state.NumFields][][]uint8
	sums    [][3]int64
}

func snapshot(s *state.PlantState) contents {
	var c contents
	for b := 0; b < s.BlockCount(); b++ {
		c.demand = append(c.demand, slices.Clone(s.BlockDemand(b)))
		c.values[0] = append(c.values[0], slices.Clone(s.BlockValues(b, state.Pressure)))
		c.values[1] = append(c.values[1], slices.Clone(s.BlockValues(b, state.Temperature)))
		for _, f := range state.Fields() {
			c.quality[f] = append(c.quality[f], slices.Clone(s.BlockQuality(b, f)))
		}
		c.sums = append(c.sums, [3]int64{s.BlockDemandSum(b), int64(s.BlockDemandUsable(b)), int64(s.BlockDemandUnclean(b))})
	}
	return c
}

func (c contents) equal(d contents) bool {
	bitsEqual := func(a, b []float64) bool {
		return slices.EqualFunc(a, b, func(x, y float64) bool { return math.Float64bits(x) == math.Float64bits(y) })
	}
	if !slices.EqualFunc(c.demand, d.demand, slices.Equal[[]int64]) || !slices.Equal(c.sums, d.sums) {
		return false
	}
	for i := range c.values {
		if !slices.EqualFunc(c.values[i], d.values[i], bitsEqual) {
			return false
		}
	}
	for f := range c.quality {
		if !slices.EqualFunc(c.quality[f], d.quality[f], slices.Equal[[]uint8]) {
			return false
		}
	}
	return true
}

// randomChanges returns k changes of random fields, values and qualities.
func randomChanges(r *rand.Rand, n, k int) []state.Change {
	qualities := []uint8{state.Missing, state.Good, state.Uncertain, state.Bad, state.Good | state.Late, state.Uncertain | state.Late}
	changes := make([]state.Change, 0, k)
	for ; k > 0; k-- {
		i := int32(r.Intn(n))
		q := qualities[r.Intn(len(qualities))]
		f := state.Field(r.Intn(state.NumFields))
		switch {
		case !state.Usable(q):
			changes = append(changes, state.MissingChange(i, f, q))
		case f == state.Demand:
			changes = append(changes, state.DemandChange(i, int64(r.Intn(1_000_000)), q))
		case f == state.Status:
			changes = append(changes, state.NewChange(i, f, float64(r.Intn(256)), q))
		default:
			changes = append(changes, state.NewChange(i, f, r.Float64()*500, q))
		}
	}
	return changes
}

func TestDerivingVersionsNeverWritesAPublishedState(t *testing.T) {
	r := rand.New(rand.NewSource(24))
	for round := 0; round < 20*scale(); round++ {
		n := 1 + r.Intn(500)
		b := 1 << r.Intn(7)
		base := empty(t, n, b).With(randomChanges(r, n, 1+r.Intn(200)))
		before := snapshot(base)
		changes := randomChanges(r, n, 1+r.Intn(60))
		given := slices.Clone(changes)
		next := base.With(changes)
		if !slices.EqualFunc(changes, given, func(x, y state.Change) bool {
			return x.Index == y.Index && x.Field == y.Field && x.Fixed == y.Fixed && x.Quality == y.Quality &&
				math.Float64bits(x.Value) == math.Float64bits(y.Value)
		}) {
			t.Fatal("With wrote to its argument")
		}
		// Every field array of the new version is either the old one or a copy made for a
		// change to that field of that block; nothing else is copied.
		touched := make(map[[2]int]bool)
		for _, c := range changes {
			touched[[2]int{int(c.Index) / b, int(c.Field)}] = true
		}
		var copied int64
		for blk := 0; blk < base.BlockCount(); blk++ {
			for _, f := range state.Fields() {
				shared := sameArray(base.BlockQuality(blk, f), next.BlockQuality(blk, f))
				if shared == touched[[2]int{blk, int(f)}] {
					t.Fatalf("round %d: block %d field %v: shared=%v touched=%v", round, blk, f, shared, !shared)
				}
				if !shared {
					copied += int64(b)
					if f == state.Status {
						copied += int64(b)
					} else {
						copied += 8 * int64(b)
					}
				}
			}
			if sameArray(base.BlockDemand(blk), next.BlockDemand(blk)) == touched[[2]int{blk, int(state.Demand)}] {
				t.Fatalf("round %d: demand array of block %d", round, blk)
			}
			for _, f := range []state.Field{state.Pressure, state.Temperature} {
				if sameArray(base.BlockValues(blk, f), next.BlockValues(blk, f)) == touched[[2]int{blk, int(f)}] {
					t.Fatalf("round %d: %v array of block %d", round, f, blk)
				}
			}
		}
		if got := next.CopiedBytes(base); got != copied {
			t.Fatalf("round %d: CopiedBytes = %d, want %d", round, got, copied)
		}
		for k := 0; k < 5; k++ {
			next = next.With(randomChanges(r, n, 1+r.Intn(60)))
			base.With(randomChanges(r, n, 1+r.Intn(60)))
		}
		if !before.equal(snapshot(base)) {
			t.Fatalf("round %d: deriving versions changed the base", round)
		}
	}
}

// checkConsistent recomputes the block summaries of a state from its arrays.
func checkConsistent(s *state.PlantState) bool {
	for blk := 0; blk < s.BlockCount(); blk++ {
		demand := s.BlockDemand(blk)
		quality := s.BlockQuality(blk, state.Demand)
		var sum int64
		usable, unclean := 0, 0
		for off, q := range quality {
			if state.Usable(q) {
				sum += demand[off]
				usable++
				if q != state.Good {
					unclean++
				}
			}
		}
		if sum != s.BlockDemandSum(blk) || usable != s.BlockDemandUsable(blk) || unclean != s.BlockDemandUnclean(blk) {
			return false
		}
	}
	for p := int32(0); int(p) < s.N; p++ {
		for _, f := range state.Fields() {
			if state.Usable(s.Quality(p, f)) == math.IsNaN(s.Value(p, f)) {
				return false
			}
		}
		if !s.SameAt(p, s, p) {
			return false
		}
	}
	return true
}

// Readers use published versions while writers derive new ones from them: a scenario per
// writer on top of a stream of committed versions. Run under -race this fails if anything
// reachable from a published state is written.
func TestPublishedStatesAreReadWhileNewOnesAreBuilt(t *testing.T) {
	const n, b = 3000, 64
	var current atomic.Pointer[state.PlantState]
	current.Store(empty(t, n, b))
	var stop atomic.Bool
	var bad atomic.Int64
	var readers, writers sync.WaitGroup

	for g := 0; g < 4; g++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for !stop.Load() {
				s := current.Load()
				if !checkConsistent(s) {
					bad.Add(1)
				}
				remapped := s.Remap(n/2, identity[:n/2])
				if remapped.DifferingBlocks(s) == 0 || s.CopiedBytes(current.Load()) < 0 {
					bad.Add(1)
				}
			}
		}()
	}
	// Scenario writers: each derives its own chain of versions from whatever is committed.
	for g := 0; g < 3; g++ {
		writers.Add(1)
		go func(seed int64) {
			defer writers.Done()
			r := rand.New(rand.NewSource(seed))
			for k := 0; k < 300; k++ {
				s := current.Load()
				for step := 0; step < 3; step++ {
					s = s.With(randomChanges(r, n, 1+r.Intn(40)))
				}
				if !checkConsistent(s) {
					bad.Add(1)
				}
			}
		}(int64(100 + g))
	}
	// The committer: the only goroutine that publishes.
	r := rand.New(rand.NewSource(25))
	for k := 0; k < 300; k++ {
		current.Store(current.Load().With(randomChanges(r, n, 1+r.Intn(40))))
	}
	writers.Wait()
	stop.Store(true)
	readers.Wait()
	if bad.Load() != 0 {
		t.Fatalf("%d inconsistent reads", bad.Load())
	}
}

// identity maps every index to itself.
var identity = func() []int32 {
	a := make([]int32, 4096)
	for i := range a {
		a[i] = int32(i)
	}
	return a
}()
