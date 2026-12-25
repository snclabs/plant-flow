package layout_test

import (
	"math"
	"testing"

	"github.com/snclabs/plant-flow/internal/layout"
)

// The numbers java.util.Random gives for these seeds and bounds, taken from a run of it. The
// bounds cover a power of two, small numbers and the large ones for which a draw is repeated.
func TestTheShuffleDrawsTheNumbersOfJavaUtilRandom(t *testing.T) {
	bounds := []int32{1, 2, 3, 10, 16, 1000, 1 << 30, 1<<30 + 1, 1<<31 - 1, 7}
	for _, c := range []struct {
		seed int64
		want []int32
	}{
		{0, []int32{0, 1, 1, 7, 10, 53, 591027245, 251269761, 1283218719, 2}},
		{42, []int32{0, 0, 0, 4, 4, 525, 297510752, 196118093, 1939977182, 4}},
		{-7, []int32{0, 1, 1, 7, 8, 87, 914697295, 677675436, 184135245, 6}},
		{1<<40 + 3, []int32{0, 1, 2, 7, 4, 946, 845773794, 597249363, 832119609, 1}},
	} {
		for i, got := range layout.JavaRandomInts(c.seed, bounds) {
			if got != c.want[i] {
				t.Fatalf("seed %d, draw %d below %d: %d, want %d", c.seed, i, bounds[i], got, c.want[i])
			}
		}
	}
}

func TestIdsAreOrderedByUTF16CodeUnits(t *testing.T) {
	// Ascending in Java's String.compareTo: a character above U+FFFF is written with
	// surrogates, which lie below U+E000.
	ordered := []string{"", "a", "a0", "ab", "b", "é", "퟿", "\U00010000", "\U00010000a", "\U0010ffff", "", "￿"}
	for i, a := range ordered {
		for j, b := range ordered {
			if got := layout.LessUTF16(a, b); got != (i < j) {
				t.Errorf("lessUTF16(%q, %q) = %v", a, b, got)
			}
		}
	}
}

func TestWeightsAreComparedAsJavaComparesDoubles(t *testing.T) {
	nan := math.NaN()
	otherNaN := math.Float64frombits(0xfff8000000000001)
	// Ascending in Double.compare.
	ordered := []float64{math.Inf(-1), -1, math.Copysign(0, -1), 0, 1, math.Inf(1)}
	for i, a := range ordered {
		for j, b := range ordered {
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if got := layout.CompareDouble(a, b); got != want {
				t.Errorf("compareDouble(%v, %v) = %d", a, b, got)
			}
		}
		if layout.CompareDouble(a, nan) != -1 || layout.CompareDouble(otherNaN, a) != 1 {
			t.Errorf("NaN is not after %v", a)
		}
	}
	if layout.CompareDouble(nan, otherNaN) != 0 {
		t.Error("two NaN differ")
	}
}
