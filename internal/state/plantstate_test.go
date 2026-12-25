package state_test

import (
	"math"
	"math/rand"
	"os"
	"slices"
	"strconv"
	"testing"

	"github.com/snclabs/plant-flow/internal/state"
)

// scale is the test scale factor, read from PLANTFLOW_SCALE (default 1).
func scale() int {
	if v, err := strconv.Atoi(os.Getenv("PLANTFLOW_SCALE")); err == nil && v >= 1 {
		return v
	}
	return 1
}

// empty returns an empty state and fails the test if it cannot be made.
func empty(t *testing.T, n, blockNodes int) *state.PlantState {
	t.Helper()
	s, err := state.EmptyPlantState(n, blockNodes)
	if err != nil {
		t.Fatalf("EmptyPlantState(%d, %d): %v", n, blockNodes, err)
	}
	return s
}

// panics reports whether f panics.
func panics(f func()) (panicked bool) {
	defer func() {
		if recover() != nil {
			panicked = true
		}
	}()
	f()
	return false
}

// sameArray reports whether two slices are the same array, not merely equal.
func sameArray[T any](a, b []T) bool {
	return len(a) == len(b) && len(a) > 0 && &a[0] == &b[0]
}

func TestAnEmptyStateIsAllMissing(t *testing.T) {
	s := empty(t, 1000, 64)
	if got := s.BlockCount(); got != 16 {
		t.Fatalf("BlockCount = %d, want 16", got)
	}
	for i := int32(0); i < 1000; i += 37 {
		for _, f := range state.Fields() {
			if q := s.Quality(i, f); q != state.Missing {
				t.Fatalf("Quality(%d, %v) = %d, want missing", i, f, q)
			}
			if v := s.Value(i, f); !math.IsNaN(v) {
				t.Fatalf("Value(%d, %v) = %v, want NaN", i, f, v)
			}
		}
	}
	if got := s.BlockDemandSum(3); got != 0 {
		t.Fatalf("BlockDemandSum(3) = %d, want 0", got)
	}
	if got := s.BlockDemandUsable(3); got != 0 {
		t.Fatalf("BlockDemandUsable(3) = %d, want 0", got)
	}
	if s.With(nil) != s || s.With([]state.Change{}) != s {
		t.Fatal("With of no changes must return the same state")
	}
	if _, err := state.EmptyPlantState(10, 6); err == nil {
		t.Fatal("a block size that is not a power of two must be refused")
	}
	if !panics(func() { s.With([]state.Change{state.DemandChange(1000, 1, state.Good)}) }) {
		t.Fatal("a change outside the state must panic")
	}
	if got := empty(t, 0, 8).BlockCount(); got != 0 {
		t.Fatalf("BlockCount of an empty network = %d, want 0", got)
	}
}

func TestANewVersionSharesWhatItDidNotChange(t *testing.T) {
	e := empty(t, 256, 64)
	v0 := e.With([]state.Change{
		state.DemandChange(5, 1500, state.Good),
		state.NewChange(5, state.Pressure, 301.5, state.Good),
	})
	v1 := v0.With([]state.Change{state.DemandChange(70, 2500, state.Good)})
	if got := v0.Value(5, state.Demand); got != 1.5 {
		t.Fatalf("v0 demand at 5 = %v, want 1.5", got)
	}
	if got := v0.Value(70, state.Demand); !math.IsNaN(got) {
		t.Fatalf("the older version changed: demand at 70 = %v", got)
	}
	if got := v1.Value(70, state.Demand); got != 2.5 {
		t.Fatalf("v1 demand at 70 = %v, want 2.5", got)
	}
	if got := v1.DifferingBlocks(v0); got != 1 {
		t.Fatalf("DifferingBlocks = %d, want 1", got)
	}
	// Inside the touched block only the demand arrays are copied.
	if !sameArray(v0.BlockValues(1, state.Pressure), v1.BlockValues(1, state.Pressure)) {
		t.Fatal("the pressure array of block 1 was copied")
	}
	if !sameArray(v0.BlockDemand(0), v1.BlockDemand(0)) {
		t.Fatal("the demand array of block 0 was copied")
	}
	if sameArray(v0.BlockDemand(1), v1.BlockDemand(1)) {
		t.Fatal("the demand array of block 1 is shared with the older version")
	}
	if !sameArray(v0.BlockQuality(1, state.Status), v1.BlockQuality(1, state.Status)) {
		t.Fatal("the status quality array of block 1 was copied")
	}
	if got := v1.Bytes(); got != 256*29 {
		t.Fatalf("Bytes = %d, want %d", got, 256*29)
	}
	// One block of 64 assets: the demand values (8 bytes each) and their quality (1 byte each).
	if got := v1.CopiedBytes(v0); got != 64*9 {
		t.Fatalf("CopiedBytes(v0) = %d, want %d", got, 64*9)
	}
	if got := v0.CopiedBytes(v0); got != 0 {
		t.Fatalf("CopiedBytes of itself = %d, want 0", got)
	}
	// Against the empty state: demand and pressure of block 0, demand of block 1.
	if got := v1.CopiedBytes(e); got != 64*9*3 {
		t.Fatalf("CopiedBytes(empty) = %d, want %d", got, 64*9*3)
	}
	// A state of another size shares nothing.
	if got := v1.CopiedBytes(empty(t, 64, 64)); got != v1.Bytes() {
		t.Fatalf("CopiedBytes of a state of another size = %d, want %d", got, v1.Bytes())
	}
}

func TestSummariesFollowQuality(t *testing.T) {
	s := empty(t, 64, 64).With([]state.Change{
		state.DemandChange(1, 1000, state.Good),
		state.DemandChange(2, 2000, state.Uncertain),
		state.DemandChange(3, 4000, state.Good|state.Late),
		state.DemandChange(4, 8000, state.Bad),
	})
	if got := s.BlockDemandSum(0); got != 7000 {
		t.Fatalf("BlockDemandSum = %d, want 7000", got)
	}
	if got := s.BlockDemandUsable(0); got != 3 {
		t.Fatalf("BlockDemandUsable = %d, want 3", got)
	}
	if got := s.BlockDemandUnclean(0); got != 2 {
		t.Fatalf("BlockDemandUnclean = %d, want 2", got)
	}
	if got := s.Value(4, state.Demand); !math.IsNaN(got) {
		t.Fatalf("a bad value must not be readable, got %v", got)
	}
	// Going missing removes the contribution; it does not become zero.
	u := s.With([]state.Change{
		state.MissingChange(1, state.Demand, state.Missing),
		state.DemandChange(2, 2000, state.Good),
	})
	if got := u.BlockDemandSum(0); got != 6000 {
		t.Fatalf("BlockDemandSum = %d, want 6000", got)
	}
	if got := u.BlockDemandUsable(0); got != 2 {
		t.Fatalf("BlockDemandUsable = %d, want 2", got)
	}
	if got := u.BlockDemandUnclean(0); got != 1 {
		t.Fatalf("BlockDemandUnclean = %d, want 1", got)
	}
	if got := u.Quality(1, state.Demand); got != state.Missing {
		t.Fatalf("Quality(1, demand) = %d, want missing", got)
	}
	if got := state.Label(u.Quality(3, state.Demand)); got != "good+late" {
		t.Fatalf("Label = %q, want good+late", got)
	}
	st := empty(t, 8, 8).With([]state.Change{state.NewChange(0, state.Status, 200, state.Good)})
	if got := st.Value(0, state.Status); got != 200 {
		t.Fatalf("status = %v, want 200", got)
	}
}

func TestLaterChangesInOneBatchWin(t *testing.T) {
	s := empty(t, 16, 8).With([]state.Change{
		state.DemandChange(3, 100, state.Good),
		state.DemandChange(3, 700, state.Good),
		state.NewChange(3, state.Temperature, 20, state.Good),
		state.NewChange(3, state.Temperature, 21, state.Uncertain),
	})
	if got := s.DemandFixed(3); got != 700 {
		t.Fatalf("DemandFixed = %d, want 700", got)
	}
	if got := s.BlockDemandSum(0); got != 700 {
		t.Fatalf("BlockDemandSum = %d, want 700", got)
	}
	if got := s.BlockDemandUsable(0); got != 1 {
		t.Fatalf("BlockDemandUsable = %d, want 1", got)
	}
	if got := s.Value(3, state.Temperature); got != 21 {
		t.Fatalf("temperature = %v, want 21", got)
	}
	if got := s.Quality(3, state.Temperature); got != state.Uncertain {
		t.Fatalf("Quality = %d, want uncertain", got)
	}
}

func TestRandomHistoriesMatchPlainArrays(t *testing.T) {
	r := rand.New(rand.NewSource(21))
	for round := 0; round < 30*scale(); round++ {
		n := 1 + r.Intn(700)
		b := 1 << r.Intn(8)
		s := empty(t, n, b)
		demand := make([]int64, n)
		pressure := make([]float64, n)
		dq := make([]uint8, n)
		pq := make([]uint8, n)
		var versions []*state.PlantState
		var demandAt [][]int64
		for step := 0; step < 40; step++ {
			var changes []state.Change
			for k := r.Intn(30); k > 0; k-- {
				i := int32(r.Intn(n))
				q := uint8(r.Intn(4))
				if r.Intn(2) == 0 {
					v := int64(r.Intn(1_000_000))
					if state.Usable(q) {
						changes = append(changes, state.DemandChange(i, v, q))
						demand[i] = v
					} else {
						changes = append(changes, state.MissingChange(i, state.Demand, q))
						demand[i] = 0
					}
					dq[i] = q
				} else {
					v := r.Float64() * 500
					if state.Usable(q) {
						changes = append(changes, state.NewChange(i, state.Pressure, v, q))
					} else {
						changes = append(changes, state.MissingChange(i, state.Pressure, q))
					}
					pressure[i] = v
					pq[i] = q
				}
			}
			s = s.With(changes)
			versions = append(versions, s)
			demandAt = append(demandAt, slices.Clone(demand))
			for i := 0; i < n; i++ {
				p := int32(i)
				if got := s.Quality(p, state.Demand); got != dq[i] {
					t.Fatalf("round %d step %d: demand quality at %d = %d, want %d", round, step, i, got, dq[i])
				}
				if got := s.Quality(p, state.Pressure); got != pq[i] {
					t.Fatalf("round %d step %d: pressure quality at %d = %d, want %d", round, step, i, got, pq[i])
				}
				if state.Usable(dq[i]) {
					if got := s.DemandFixed(p); got != demand[i] {
						t.Fatalf("round %d step %d: demand at %d = %d, want %d", round, step, i, got, demand[i])
					}
				}
				if state.Usable(pq[i]) {
					if got := s.Value(p, state.Pressure); got != pressure[i] {
						t.Fatalf("round %d step %d: pressure at %d = %v, want %v", round, step, i, got, pressure[i])
					}
				}
			}
			for blk := 0; blk < s.BlockCount(); blk++ {
				var sum int64
				usable, unclean := 0, 0
				for i := blk * b; i < min(n, (blk+1)*b); i++ {
					if state.Usable(dq[i]) {
						sum += demand[i]
						usable++
						if dq[i] != state.Good {
							unclean++
						}
					}
				}
				if got := s.BlockDemandSum(blk); got != sum {
					t.Fatalf("round %d step %d: sum of block %d = %d, want %d", round, step, blk, got, sum)
				}
				if got := s.BlockDemandUsable(blk); got != usable {
					t.Fatalf("round %d step %d: usable of block %d = %d, want %d", round, step, blk, got, usable)
				}
				if got := s.BlockDemandUnclean(blk); got != unclean {
					t.Fatalf("round %d step %d: unclean of block %d = %d, want %d", round, step, blk, got, unclean)
				}
			}
		}
		// Every earlier version still reads what it read when it was made.
		check := r.Intn(len(versions))
		old := versions[check]
		for i := 0; i < n; i++ {
			if state.Usable(old.Quality(int32(i), state.Demand)) {
				if got := old.DemandFixed(int32(i)); got != demandAt[check][i] {
					t.Fatalf("round %d: version %d reads %d at %d, want %d", round, check, got, i, demandAt[check][i])
				}
			}
		}
	}
}

func TestRemapMovesValuesAndRecomputesSummaries(t *testing.T) {
	r := rand.New(rand.NewSource(22))
	for round := 0; round < 50; round++ {
		n := 1 + r.Intn(300)
		b := 1 << r.Intn(6)
		var changes []state.Change
		for i := int32(0); i < int32(n); i++ {
			if r.Intn(3) != 0 {
				changes = append(changes, state.DemandChange(i, int64(r.Intn(5000)), uint8(1+r.Intn(2))))
				changes = append(changes, state.NewChange(i, state.Temperature, r.Float64()*40, state.Good))
			}
		}
		s := empty(t, n, b).With(changes)
		m := 1 + r.Intn(400)
		old := make([]int32, m)
		for i := range old {
			if r.Intn(4) == 0 {
				old[i] = -1
			} else {
				old[i] = int32(r.Intn(n))
			}
		}
		u := s.Remap(m, old)
		if u.N != m {
			t.Fatalf("round %d: N = %d, want %d", round, u.N, m)
		}
		var total int64
		for i := int32(0); i < int32(m); i++ {
			if old[i] < 0 {
				if got := u.Quality(i, state.Demand); got != state.Missing {
					t.Fatalf("round %d: quality at %d = %d, want missing", round, i, got)
				}
			} else {
				if !u.SameAt(i, s, old[i]) {
					t.Fatalf("round %d: entry %d differs from entry %d of the source", round, i, old[i])
				}
				if state.Usable(s.Quality(old[i], state.Demand)) {
					total += s.DemandFixed(old[i])
				}
			}
		}
		var sums int64
		for blk := 0; blk < u.BlockCount(); blk++ {
			sums += u.BlockDemandSum(blk)
		}
		if sums != total {
			t.Fatalf("round %d: block sums = %d, want %d", round, sums, total)
		}
	}
}

func TestFixedPointIsExact(t *testing.T) {
	if got := state.ToFixed(100.5); got != 100_500 {
		t.Fatalf("ToFixed(100.5) = %d", got)
	}
	if got := state.FromFixed(100_500); got != 100.5 {
		t.Fatalf("FromFixed(100500) = %v", got)
	}
	if got := state.ToFixed(0.0005); got != 1 {
		t.Fatalf("ToFixed(0.0005) = %d, want 1", got)
	}
	if got := state.ToFixed(0.0004); got != 0 {
		t.Fatalf("ToFixed(0.0004) = %d, want 0", got)
	}
	if f, ok := state.ParseField("Cooling_Demand"); !ok || f != state.Demand {
		t.Fatalf("ParseField(Cooling_Demand) = %v, %v", f, ok)
	}
	if f, ok := state.ParseField("virtual_demand"); !ok || f != state.Demand {
		t.Fatalf("ParseField(virtual_demand) = %v, %v", f, ok)
	}
	if _, ok := state.ParseField("flow"); ok {
		t.Fatal("ParseField(flow) must fail")
	}
	// Java: Field.parse(null) == null. A Go string is never null; the empty string is refused.
	if _, ok := state.ParseField(""); ok {
		t.Fatal("ParseField of the empty string must fail")
	}
	if q, ok := state.ParseQuality("fine"); ok || q != -1 {
		t.Fatalf("ParseQuality(fine) = %d, %v, want -1, false", q, ok)
	}
	// Java: Quality.parse(null) == GOOD.
	if q, ok := state.ParseOptionalQuality(nil); !ok || q != int(state.Good) {
		t.Fatalf("ParseOptionalQuality(nil) = %d, %v, want good", q, ok)
	}
	if !state.Usable(state.Uncertain | state.Late) {
		t.Fatal("uncertain+late must be usable")
	}
	if state.Usable(state.Bad) {
		t.Fatal("bad must not be usable")
	}
	if state.Clean(state.Good | state.Late) {
		t.Fatal("good+late must not be clean")
	}
	if got := state.Base(state.Good | state.Late); got != state.Good {
		t.Fatalf("Base(good+late) = %d, want good", got)
	}
}
