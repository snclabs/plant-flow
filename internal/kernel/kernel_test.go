package kernel_test

import (
	"math"
	"math/rand"
	"slices"
	"strconv"
	"testing"

	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/state"
)

func TestReachMatchesTheOracleWithLoopsDirectionsAndClosedLinks(t *testing.T) {
	r := rand.New(rand.NewSource(31))
	for round := 0; round < 80*scale(); round++ {
		n := 1 + r.Intn(90)
		ops := randomNet(r, n, 3, false)
		topo := topology(t, ops)
		o := newRef(ops)
		undirected := o.undirected()
		for _, p := range []layout.Policy{layout.Random, layout.DFS, layout.RCM, layout.ZoneBlocks} {
			l := mustBuild(t, topo, layout.Order(topo, p, int64(round), layout.NoWeights), p, 1, 8)
			open := l.OpenMask(topo)
			for k := 0; k < 6; k++ {
				start := "a" + strconv.Itoa(r.Intn(n))
				s := []int32{l.Phys[topo.Slot(start)]}
				for _, d := range []struct {
					name string
					mask uint8
				}{{"any", kernel.Any}, {"downstream", kernel.Downstream}, {"upstream", kernel.Upstream}} {
					want := o.reach([]string{start}, d.name)
					visited := kernel.Reach(l, open, s, d.mask)
					if got := ids(topo, l, visited); !slices.Equal(got, want) || len(visited) != len(want) {
						t.Fatalf("round %d, %v, %s from %s: %v, want %v", round, p, d.name, start, got, want)
					}
				}
			}
			// Components are exactly the classes of undirected reachability over open links.
			label := kernel.Components(l, open)
			for k := 0; k < 10; k++ {
				a := "a" + strconv.Itoa(r.Intn(n))
				b := "a" + strconv.Itoa(r.Intn(n))
				joined := slices.Contains(undirected.reach([]string{a}, "any"), b)
				if same := label[l.Phys[topo.Slot(a)]] == label[l.Phys[topo.Slot(b)]]; same != joined {
					t.Fatalf("round %d, %v: %s and %s in one component: %v, want %v", round, p, a, b, same, joined)
				}
			}
		}
	}
}

func TestReachHandlesDuplicateStartsAndGrowsItsQueue(t *testing.T) {
	topo := topology(t, genRing(400, 3, 4, 1))
	l := mustBuild(t, topo, layout.DFSOrder(topo), layout.DFS, 1, 16)
	open := l.OpenMask(topo)
	visited := kernel.Reach(l, open, []int32{5, 5, 5}, kernel.Any)
	if len(visited) != l.N {
		t.Fatalf("%d of %d assets visited", len(visited), l.N)
	}
	if visited[0] != 5 {
		t.Fatalf("the search starts at %d", visited[0])
	}
	distinct := slices.Clone(visited)
	slices.Sort(distinct)
	if len(slices.Compact(distinct)) != l.N {
		t.Fatal("an asset was visited twice")
	}
	if got := kernel.Reach(l, open, []int32{}, kernel.Any); len(got) != 0 {
		t.Fatalf("%d assets reached from nowhere", len(got))
	}
	// With every link closed nothing but the start is reached.
	if got := kernel.Reach(l, make([]bool, len(open)), []int32{7}, kernel.Any); len(got) != 1 {
		t.Fatalf("%d assets reached over closed links", len(got))
	}
}

func TestDemandSumsAgreeWhicheverWayTheyAreComputed(t *testing.T) {
	r := rand.New(rand.NewSource(32))
	for round := 0; round < 100*scale(); round++ {
		n := 1 + r.Intn(900)
		b := 1 << r.Intn(7)
		changes := make([]state.Change, 0, n)
		demand := make([]int64, n)
		q := make([]uint8, n)
		for i := 0; i < n; i++ {
			q[i] = uint8(r.Intn(4))
			if r.Intn(6) == 0 {
				q[i] |= state.Late
			}
			demand[i] = int64(r.Intn(100_000))
			if state.Usable(q[i]) {
				changes = append(changes, state.DemandChange(int32(i), demand[i], q[i]))
			} else {
				changes = append(changes, state.MissingChange(int32(i), state.Demand, q[i]))
			}
		}
		s := emptyState(t, n, b).With(changes)
		from := r.Intn(n)
		to := from + r.Intn(n-from+1)
		want := kernel.SumAgg{Members: to - from}
		for i := from; i < to; i++ {
			if state.Usable(q[i]) {
				want.Sum += demand[i]
				want.Usable++
				if q[i] != state.Good {
					want.Unclean++
				}
			}
		}
		if got := kernel.SumDemandRange(s, int32(from), int32(to)); got != want {
			t.Fatalf("round %d: range sum %+v, want %+v", round, got, want)
		}
		members := make([]int32, to-from)
		pre := make([]int32, n)
		for i := range pre {
			pre[i] = int32(i)
		}
		for i := from; i < to; i++ {
			members[i-from] = int32(i)
		}
		if got := kernel.SumDemand(s, members); got != want {
			t.Fatalf("round %d: scan sum %+v, want %+v", round, got, want)
		}
		if got := kernel.SumDemandGather(s, pre, int32(from), int32(to)); got != want {
			t.Fatalf("round %d: gathered sum %+v, want %+v", round, got, want)
		}
		if want.Missing() != (to-from)-want.Usable {
			t.Fatalf("round %d: %d missing", round, want.Missing())
		}
	}
	if got := kernel.SumDemandRange(emptyState(t, 8, 8), 5, 5); got != (kernel.SumAgg{}) {
		t.Fatalf("the sum over nothing is %+v", got)
	}
}

func TestQualityOfAnAggregateIsNeverSilentlyComplete(t *testing.T) {
	for _, c := range []struct {
		agg  kernel.SumAgg
		want string
	}{
		{kernel.SumAgg{}, "empty"},
		{kernel.SumAgg{Members: 5}, "empty"},
		{kernel.SumAgg{Sum: 10, Usable: 4, Members: 5}, "partial"},
		{kernel.SumAgg{Sum: 10, Usable: 5, Unclean: 1, Members: 5}, "uncertain"},
		{kernel.SumAgg{Sum: 10, Usable: 5, Members: 5}, "complete"},
	} {
		if got := c.agg.Quality(); got != c.want {
			t.Errorf("%+v is %s, want %s", c.agg, got, c.want)
		}
		// The standing of a floating-point aggregate follows the same rule.
		f := kernel.FloatAgg{Usable: c.agg.Usable, Unclean: c.agg.Unclean, Members: c.agg.Members}
		if got := f.Quality(); got != c.want {
			t.Errorf("%+v is %s, want %s", f, got, c.want)
		}
		if f.Missing() != c.agg.Missing() {
			t.Errorf("%+v has %d missing, want %d", f, f.Missing(), c.agg.Missing())
		}
	}
	sum := kernel.SumAgg{Sum: 1, Usable: 1, Members: 2}.Plus(kernel.SumAgg{Sum: 2, Usable: 1, Unclean: 1, Members: 2})
	if sum != (kernel.SumAgg{Sum: 3, Usable: 2, Unclean: 1, Members: 4}) {
		t.Errorf("the sum of two aggregates is %+v", sum)
	}
}

func TestFloatAggregatesAreExactAndIndependentOfOrder(t *testing.T) {
	r := rand.New(rand.NewSource(33))
	pressure := func(i int32, v float64, q uint8) state.Change {
		if state.Usable(q) {
			return state.NewChange(i, state.Pressure, v, q)
		}
		return state.MissingChange(i, state.Pressure, q)
	}
	for round := 0; round < 60; round++ {
		n := 2 + r.Intn(400)
		v := make([]float64, n)
		q := make([]uint8, n)
		a := make([]state.Change, n)
		for i := 0; i < n; i++ {
			v[i] = (r.Float64() - 0.5) * math.Pow(10, float64(r.Intn(12)))
			q[i] = uint8(r.Intn(4))
			a[i] = pressure(int32(i), v[i], q[i])
		}
		s := emptyState(t, n, 16).With(a)
		// The same values stored in another order.
		perm := r.Perm(n)
		b := make([]state.Change, n)
		for i := 0; i < n; i++ {
			b[i] = pressure(int32(i), v[perm[i]], q[perm[i]])
		}
		other := emptyState(t, n, 64).With(b)
		all := make([]int32, n)
		for i := range all {
			all[i] = int32(i)
		}
		x, err := kernel.AggFloat(s, all, state.Pressure)
		if err != nil {
			t.Fatal(err)
		}
		y, err := kernel.AggFloat(other, all, state.Pressure)
		if err != nil {
			t.Fatal(err)
		}
		if !x.Equal(y) {
			t.Fatalf("round %d: the result depends on storage order: %+v and %+v", round, x, y)
		}
		lo := math.Inf(1)
		hi := math.Inf(-1)
		usable := 0
		for i := 0; i < n; i++ {
			if state.Usable(q[i]) {
				lo = min(lo, v[i])
				hi = max(hi, v[i])
				usable++
			}
		}
		if x.Usable != usable || x.Members != n {
			t.Fatalf("round %d: %d usable of %d, want %d of %d", round, x.Usable, x.Members, usable, n)
		}
		if usable > 0 {
			if x.Min != lo || x.Max != hi {
				t.Fatalf("round %d: range %v..%v, want %v..%v", round, x.Min, x.Max, lo, hi)
			}
			if x.Mean() != x.Sum/float64(usable) {
				t.Fatalf("round %d: mean %v", round, x.Mean())
			}
		} else {
			if !math.IsNaN(x.Min) || !math.IsNaN(x.Mean()) {
				t.Fatalf("round %d: an aggregate of nothing has a value: %+v", round, x)
			}
			if x.Quality() != "empty" {
				t.Fatalf("round %d: an aggregate of nothing is %s", round, x.Quality())
			}
		}
	}
	_, err := kernel.AggFloat(emptyState(t, 1, 1), []int32{0}, state.Demand)
	if err == nil || err.Error() != "not a floating-point field: DEMAND" {
		t.Fatalf("an aggregate of demand as a floating-point field: %v", err)
	}
}

// Which of two zeros is the minimum, and where a NaN goes, must not depend on the order the
// values are stored in.
func TestFloatAggregatesOrderZerosAndNaNAsJavaDoes(t *testing.T) {
	negZero := math.Copysign(0, -1)
	agg := func(values ...float64) kernel.FloatAgg {
		changes := make([]state.Change, len(values))
		all := make([]int32, len(values))
		for i, v := range values {
			all[i] = int32(i)
			changes[i] = state.NewChange(int32(i), state.Temperature, v, state.Good)
		}
		a, err := kernel.AggFloat(emptyState(t, len(values), 2).With(changes), all, state.Temperature)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	for _, values := range [][]float64{{0, negZero}, {negZero, 0}, {0, 0, negZero, negZero, 0}, {negZero, 0, negZero}} {
		a := agg(values...)
		if !math.Signbit(a.Min) || a.Min != 0 || math.Signbit(a.Max) || a.Max != 0 {
			t.Errorf("%v: range %v..%v, want -0..0", values, a.Min, a.Max)
		}
	}
	if a := agg(negZero, negZero); !math.Signbit(a.Min) || !math.Signbit(a.Max) {
		t.Errorf("only negative zeros: range %v..%v", a.Min, a.Max)
	}
	for _, values := range [][]float64{{math.NaN(), 1, negZero, -3}, {-3, negZero, math.NaN(), 1}, {1, -3, negZero, math.NaN()}} {
		a := agg(values...)
		if a.Min != -3 || !math.IsNaN(a.Max) || !math.IsNaN(a.Sum) || a.Usable != 4 {
			t.Errorf("%v: %+v, want a minimum of -3 and NaN as maximum and sum", values, a)
		}
	}
	if !agg(1, 2).Equal(agg(2, 1)) || agg(1, 2).Equal(agg(1, 3)) || agg(0).Equal(agg(negZero)) || !agg().Equal(agg()) {
		t.Error("Equal does not compare the numbers by their bits")
	}
}

func TestFenwickMatchesPrefixSums(t *testing.T) {
	r := rand.New(rand.NewSource(34))
	for round := 0; round < 50; round++ {
		n := 1 + r.Intn(300)
		f := kernel.NewFenwick(n)
		plain := make([]int64, n)
		for step := 0; step < 400; step++ {
			i := r.Intn(n)
			d := int64(r.Intn(2001) - 1000)
			f.Add(int32(i), d)
			plain[i] += d
			from := r.Intn(n + 1)
			to := from + r.Intn(n-from+1)
			want := int64(0)
			for k := from; k < to; k++ {
				want += plain[k]
			}
			if got := f.Range(int32(from), int32(to)); got != want {
				t.Fatalf("round %d: sum of [%d, %d) is %d, want %d", round, from, to, got, want)
			}
		}
		if f.Size() != n {
			t.Fatalf("size %d, want %d", f.Size(), n)
		}
		if f.Prefix(0) != 0 {
			t.Fatalf("the sum of nothing is %d", f.Prefix(0))
		}
	}
}

// From the Java CompilerRegressionTest.
func TestASearchWithItsOwnWorkingMemoryVisitsTheSameAssetsInTheSameOrder(t *testing.T) {
	r := rand.New(rand.NewSource(5))
	policies := layout.Policies()
	scratch := kernel.NewScratch(400)
	for round := 0; round < 300; round++ {
		topo := topology(t, randomNet(r, 2+r.Intn(300), 4, r.Intn(2) == 0))
		policy := policies[r.Intn(len(policies))]
		order := layout.Order(topo, policy, 3, layout.Weights{ZoneWeight: make([]float64, len(topo.Zones))})
		l := mustBuild(t, topo, order, policy, 1, 8)
		open := l.OpenMask(topo)
		starts := []int32{int32(r.Intn(l.N)), int32(r.Intn(l.N))}
		for _, dir := range []uint8{kernel.Any, kernel.Downstream, kernel.Upstream} {
			want := kernel.Reach(l, open, starts, dir)
			count := kernel.ReachInto(l, open, starts, dir, scratch)
			if !slices.Equal(want, scratch.Queue[:count]) {
				t.Fatalf("case %d: %v, want %v", round, scratch.Queue[:count], want)
			}
		}
	}
}

func TestASearchWithItsOwnWorkingMemoryAllocatesNothing(t *testing.T) {
	topo := topology(t, randomNet(rand.New(rand.NewSource(6)), 5000, 6, false))
	l := mustBuild(t, topo, layout.Order(topo, layout.BFS, 0, layout.NoWeights), layout.BFS, 1, 64)
	open := l.OpenMask(topo)
	starts := []int32{0, 17, int32(l.N - 1)}
	scratch := kernel.NewScratch(l.N)
	visited := 0
	for _, dir := range []uint8{kernel.Any, kernel.Downstream, kernel.Upstream} {
		allocs := testing.AllocsPerRun(20, func() {
			visited += kernel.ReachInto(l, open, starts, dir, scratch)
		})
		if allocs != 0 {
			t.Errorf("a search in direction %d allocated %v times", dir, allocs)
		}
	}
	if visited < 3 {
		t.Fatalf("the searches visited %d assets", visited)
	}
}

// From the Java CompilerRegressionTest.
func TestAFenwickTreeBuiltAtOnceEqualsOneBuiltByAdding(t *testing.T) {
	r := rand.New(rand.NewSource(9))
	for _, n := range []int{0, 1, 2, 3, 7, 8, 9, 100, 1023, 1024, 1025} {
		values := make([]int64, n)
		added := kernel.NewFenwick(n)
		for i := 0; i < n; i++ {
			values[i] = int64(r.Intn(2_000_000) - 1_000_000)
			added.Add(int32(i), values[i])
		}
		built := kernel.NewFenwickFrom(values)
		if built.Size() != n {
			t.Fatalf("n %d: size %d", n, built.Size())
		}
		for i := 0; i <= n; i++ {
			if a, b := added.Prefix(int32(i)), built.Prefix(int32(i)); a != b {
				t.Fatalf("n %d prefix %d: %d built, %d added", n, i, b, a)
			}
		}
		if n > 0 {
			built.Add(int32(n/2), 17)
			added.Add(int32(n/2), 17)
			if a, b := added.Range(0, int32(n)), built.Range(0, int32(n)); a != b {
				t.Fatalf("n %d: total %d built, %d added", n, b, a)
			}
			// The tree keeps its own copy of the values.
			values[0]++
			if a, b := added.Prefix(1), built.Prefix(1); a != b {
				t.Fatalf("n %d: the tree shares the values it was built from", n)
			}
		}
	}
}

func TestAFenwickTreeRefusesANegativeIndex(t *testing.T) {
	f := kernel.NewFenwick(4)
	// An index behind the last value changes nothing, as in the Java version.
	f.Add(4, 1)
	f.Add(1000, 1)
	for _, index := range []int32{-1, -2, math.MinInt32} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("index %d was accepted", index)
				}
			}()
			f.Add(index, 1)
		}()
	}
	if f.Range(0, 4) != 0 || f.Prefix(-3) != 0 {
		t.Errorf("an index outside the values changed the tree: %d", f.Range(0, 4))
	}
}
