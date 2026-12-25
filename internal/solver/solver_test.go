package solver_test

import (
	"math"
	"math/rand"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/snclabs/plant-flow/internal/solver"
)

// scale reads PLANTFLOW_SCALE (default 1): the randomised tests run that many times longer.
func scale() int {
	if v, err := strconv.Atoi(os.Getenv("PLANTFLOW_SCALE")); err == nil && v > 1 {
		return v
	}
	return 1
}

// edge is an undirected link {a, b, g}.
type edge struct {
	a, b int
	g    float64
}

// problem builds a problem from undirected edges.
func problem(n int, edges []edge, fixed []int, heads []float64) *solver.Problem {
	offset := make([]int32, n+1)
	for _, e := range edges {
		offset[e.a+1]++
		offset[e.b+1]++
	}
	for i := 0; i < n; i++ {
		offset[i+1] += offset[i]
	}
	nb := make([]int32, 2*len(edges))
	g := make([]float64, 2*len(edges))
	fill := append([]int32(nil), offset...)
	for _, e := range edges {
		nb[fill[e.a]] = int32(e.b)
		g[fill[e.a]] = e.g
		fill[e.a]++
		nb[fill[e.b]] = int32(e.a)
		g[fill[e.b]] = e.g
		fill[e.b]++
	}
	fx := make([]bool, n)
	h := make([]float64, n)
	for k := range fixed {
		fx[fixed[k]] = true
		h[fixed[k]] = heads[k]
	}
	return solver.NewProblem(n, offset, nb, g, fx, h)
}

// chain is a supply at the given head followed by n-1 nodes in a row, every link of conductance g.
func chain(n int, head, g float64) *solver.Problem {
	edges := make([]edge, 0, n-1)
	for i := 0; i+1 < n; i++ {
		edges = append(edges, edge{i, i + 1, g})
	}
	return problem(n, edges, []int{0}, []float64{head})
}

func near(t *testing.T, want, got, delta float64, what string) {
	t.Helper()
	if !(math.Abs(want-got) <= delta) {
		t.Fatalf("%s: want %v, got %v (allowed difference %v)", what, want, got, delta)
	}
}

func TestAChainHasTheHeadsOhmsLawGives(t *testing.T) {
	// S(400) -g=10- A -g=5- B ; A draws 20, B draws 30. Flow S->A = 50, A->B = 30.
	p := problem(3, []edge{{0, 1, 10}, {1, 2, 5}}, []int{0}, []float64{400})
	r := solver.Solve(p, []float64{0, 20, 30}, nil, solver.DefaultOptions)
	if !r.Converged {
		t.Fatalf("not converged: %+v", r)
	}
	if r.StoppedBy != "" {
		t.Fatalf("a converged result says it was stopped by %q", r.StoppedBy)
	}
	if r.Head[0] != 400 {
		t.Fatalf("supply head: %v", r.Head[0])
	}
	near(t, 395, r.Head[1], 1e-9, "head of A")
	near(t, 389, r.Head[2], 1e-9, "head of B")
	near(t, 50, solver.Outflow(p, r.Head, 0), 1e-9, "outflow of S")
	if !(r.MaxImbalance < 1e-8) {
		t.Fatalf("max imbalance %v", r.MaxImbalance)
	}
	if len(r.Unsupplied) != 0 {
		t.Fatalf("unsupplied: %v", r.Unsupplied)
	}
}

func TestALoopSplitsFlowByConductance(t *testing.T) {
	// S feeds D over two parallel paths of conductance 1 and 3; D draws 40.
	// Equivalent conductance: path1 (1 then 1) = 0.5, path2 (3 then 3) = 1.5; total 2 -> drop 20.
	p := problem(4, []edge{{0, 1, 1}, {1, 3, 1}, {0, 2, 3}, {2, 3, 3}}, []int{0}, []float64{100})
	r := solver.Solve(p, []float64{0, 0, 0, 40}, nil, solver.DefaultOptions)
	if !r.Converged {
		t.Fatalf("not converged: %+v", r)
	}
	near(t, 80, r.Head[3], 1e-8, "head of D")
	near(t, 90, r.Head[1], 1e-8, "head on path 1")
	near(t, 90, r.Head[2], 1e-8, "head on path 2")
}

func TestTwoSuppliesShareTheLoad(t *testing.T) {
	p := problem(3, []edge{{0, 1, 2}, {1, 2, 2}}, []int{0, 2}, []float64{100, 80})
	r := solver.Solve(p, []float64{0, 12, 0}, nil, solver.DefaultOptions)
	if !r.Converged {
		t.Fatalf("not converged: %+v", r)
	}
	// 2(h-100) + 2(h-80) = -12 -> h = 87
	near(t, 87, r.Head[1], 1e-9, "head between the supplies")
	near(t, 26, solver.Outflow(p, r.Head, 0), 1e-9, "outflow of the first supply")
	near(t, -14, solver.Outflow(p, r.Head, 2), 1e-9, "outflow of the second supply")
}

func TestDemandThatNoSupplyReachesIsReportedNotSolved(t *testing.T) {
	// Node 2 hangs on a closed link (g = 0); node 3 is isolated without demand.
	p := problem(4, []edge{{0, 1, 5}, {1, 2, 0}}, []int{0}, []float64{50})
	r := solver.Solve(p, []float64{0, 5, 7, 0}, nil, solver.DefaultOptions)
	if !r.Converged {
		t.Fatalf("the reachable part still solves: %+v", r)
	}
	if len(r.Unsupplied) != 1 || r.Unsupplied[0] != 2 {
		t.Fatalf("unsupplied: want [2], got %v", r.Unsupplied)
	}
	if !math.IsNaN(r.Head[2]) || !math.IsNaN(r.Head[3]) {
		t.Fatalf("heads no supply reaches must be NaN: %v", r.Head)
	}
	near(t, 49, r.Head[1], 1e-9, "head of the reachable node")
	if p.Active[2] {
		t.Fatal("node 2 must not be active")
	}
	// No supply at all: everything with demand is unsupplied.
	q := problem(2, []edge{{0, 1, 5}}, nil, nil)
	if got := len(solver.Solve(q, []float64{1, 1}, nil, solver.DefaultOptions).Unsupplied); got != 2 {
		t.Fatalf("unsupplied without a supply: want 2, got %d", got)
	}
}

func TestZeroDemandGivesSupplyHeadEverywhere(t *testing.T) {
	p := problem(3, []edge{{0, 1, 4}, {1, 2, 4}}, []int{0}, []float64{250})
	r := solver.Solve(p, make([]float64, 3), nil, solver.DefaultOptions)
	if !r.Converged {
		t.Fatalf("not converged: %+v", r)
	}
	near(t, 250, r.Head[2], 1e-7, "head at the end")
	zero := problem(3, []edge{{0, 1, 4}, {1, 2, 4}}, []int{0}, []float64{0})
	z := solver.Solve(zero, make([]float64, 3), []float64{5, 5, 5}, solver.DefaultOptions)
	if !z.Converged {
		t.Fatalf("not converged: %+v", z)
	}
	if z.Head[2] != 0 {
		t.Fatalf("head at the end: want 0, got %v", z.Head[2])
	}
}

func TestAnIterationBudgetThatIsTooSmallIsNotCalledConverged(t *testing.T) {
	n := 400
	p := chain(n, 1000, 1)
	d := make([]float64, n)
	for i := range d {
		d[i] = 0.01
	}
	few := solver.Solve(p, d, nil, solver.DefaultOptions.WithMaxIterations(3))
	if few.Converged {
		t.Fatal("three iterations cannot solve a chain of 400")
	}
	if few.Iterations != 3 {
		t.Fatalf("iterations: want 3, got %d", few.Iterations)
	}
	if few.StoppedBy != "iteration_limit" {
		t.Fatalf("stoppedBy: want iteration_limit, got %q", few.StoppedBy)
	}
	full := solver.Solve(p, d, nil, solver.DefaultOptions)
	if !full.Converged {
		t.Fatalf("not converged: %+v", full)
	}
	// Warm-started from the solution it needs no work.
	warm := solver.Solve(p, d, full.Head, solver.DefaultOptions.WithMaxIterations(3))
	if !warm.Converged {
		t.Fatalf("warm start not converged: stoppedBy %q", warm.StoppedBy)
	}
	if warm.Iterations > 1 {
		t.Fatalf("warm start took %d iterations", warm.Iterations)
	}
}

// random builds a connected network of n nodes with extra links (some closed) and one to three
// supplies.
func random(r *rand.Rand, n int) *solver.Problem {
	var edges []edge
	for i := 1; i < n; i++ {
		edges = append(edges, edge{r.Intn(i), i, 0.5 + float64(r.Intn(40))})
	}
	for k := 0; k < n/2; k++ {
		a := r.Intn(n)
		b := r.Intn(n)
		if a != b {
			g := 0.0
			if r.Intn(6) != 0 {
				g = 0.5 + float64(r.Intn(40))
			}
			edges = append(edges, edge{a, b, g})
		}
	}
	supplies := min(n, 1+r.Intn(3))
	var fixed []int
	taken := make(map[int]bool)
	for len(fixed) < supplies {
		v := r.Intn(n)
		if !taken[v] {
			taken[v] = true
			fixed = append(fixed, v)
		}
	}
	heads := make([]float64, len(fixed))
	for k := range heads {
		heads[k] = float64(300 + r.Intn(200))
	}
	return problem(n, edges, fixed, heads)
}

func TestRandomNetworksBalanceAtEveryNode(t *testing.T) {
	r := rand.New(rand.NewSource(41))
	for round := 0; round < 150*scale(); round++ {
		n := 2 + r.Intn(200)
		p := random(r, n)
		d := make([]float64, n)
		for i := 0; i < n; i++ {
			if !p.Fixed[i] && r.Intn(4) != 0 {
				d[i] = float64(r.Intn(500)) / 10.0
			}
		}
		res := solver.Solve(p, d, nil, solver.DefaultOptions)
		if !res.Converged {
			t.Fatalf("round %d residual %v stoppedBy %q", round, res.Residual, res.StoppedBy)
		}
		supplied := 0.0
		out := 0.0
		for i := 0; i < n; i++ {
			if p.Active[i] {
				supplied += d[i]
			}
			if p.Fixed[i] {
				out += solver.Outflow(p, res.Head, i)
			}
		}
		// What leaves the supplies is what the reachable assets draw.
		near(t, supplied, out, 1e-6*math.Max(1, supplied), "outflow of the supplies")
		if !(solver.Imbalance(p, res.Head, d) < 1e-6*math.Max(1, supplied)) {
			t.Fatalf("round %d: imbalance %v", round, solver.Imbalance(p, res.Head, d))
		}
	}
}

func TestABatchGivesEachLaneWhatItWouldGetAlone(t *testing.T) {
	r := rand.New(rand.NewSource(42))
	for round := 0; round < 25*scale(); round++ {
		n := 2 + r.Intn(150)
		p := random(r, n)
		lanes := 1 + r.Intn(9)
		demands := make([][]float64, lanes)
		for l := range demands {
			demands[l] = make([]float64, n)
			for i := 0; i < n; i++ {
				// One lane is all zero: lanes must converge independently.
				if !p.Fixed[i] && l != 1 {
					demands[l][i] = float64(r.Intn(300)) / 10.0
				}
			}
		}
		batch, err := solver.SolveBatch(p, demands, solver.DefaultOptions)
		if err != nil {
			t.Fatal(err)
		}
		for l := 0; l < lanes; l++ {
			single := solver.Solve(p, demands[l], nil, solver.DefaultOptions)
			if !batch[l].Converged {
				t.Fatalf("lane %d of round %d", l, round)
			}
			if batch[l].Path != "full" {
				t.Fatalf("lane %d of round %d: path %q", l, round, batch[l].Path)
			}
			if len(single.Unsupplied) != len(batch[l].Unsupplied) {
				t.Fatalf("lane %d of round %d: unsupplied %v alone, %v in the batch", l, round, single.Unsupplied, batch[l].Unsupplied)
			}
			for i := 0; i < n; i++ {
				if math.IsNaN(single.Head[i]) {
					if !math.IsNaN(batch[l].Head[i]) {
						t.Fatalf("lane %d of round %d node %d: want NaN, got %v", l, round, i, batch[l].Head[i])
					}
				} else {
					near(t, single.Head[i], batch[l].Head[i], 1e-6*math.Max(1, math.Abs(single.Head[i])), "head in the batch")
				}
			}
		}
	}
	empty, err := solver.SolveBatch(problem(1, nil, []int{0}, []float64{1}), nil, solver.DefaultOptions)
	if err != nil || len(empty) != 0 {
		t.Fatalf("an empty batch: %v, %v", empty, err)
	}
}

// ------------------------------------------------- from ModelRegressionTest ---

func TestTheIterationLimitGrowsWithTheNetworkAndARunHasATimeLimit(t *testing.T) {
	if got := solver.IterationsFor(100); got != 50_000 {
		t.Fatalf("IterationsFor(100) = %d", got)
	}
	if got := solver.IterationsFor(60_000); got != 120_000 {
		t.Fatalf("IterationsFor(60000) = %d", got)
	}
	if got := solver.IterationsFor(math.MaxInt32); got != math.MaxInt32 {
		t.Fatalf("IterationsFor(MaxInt32) = %d", got)
	}
	// A long chain needs about as many iterations as it has links; it converges...
	n := 4000
	p := chain(n, 400, 1000)
	d := make([]float64, n)
	d[n-1] = 10
	r := solver.Solve(p, d, nil, solver.DefaultOptions.WithMaxIterations(solver.IterationsFor(n)))
	if !r.Converged {
		t.Fatalf("the chain of %d did not converge: stoppedBy %q after %d iterations", n, r.StoppedBy, r.Iterations)
	}
	near(t, 400-10.0*float64(n-1)/1000, r.Head[n-1], 1e-4, "head at the end of the chain")
	if r.Iterations < n-2 {
		t.Fatalf("iterations: %d for a chain of %d", r.Iterations, n)
	}
	// ...unless it is not given the time, and then it says why it stopped.
	n = 60_000
	p = chain(n, 400, 1000)
	d = make([]float64, n)
	d[n-1] = 10
	opt := solver.DefaultOptions.WithMaxIterations(solver.IterationsFor(n))
	t0 := time.Now()
	r = solver.Solve(p, d, nil, opt.WithDeadline(t0.Add(time.Millisecond)))
	elapsed := time.Since(t0)
	if r.Converged {
		t.Fatal("a chain of 60000 cannot converge in a millisecond")
	}
	if r.StoppedBy != "time_limit" {
		t.Fatalf("stoppedBy: want time_limit, got %q", r.StoppedBy)
	}
	if elapsed >= 5*time.Second {
		t.Fatalf("the limit of 1 ms was passed by far: %v", elapsed)
	}
	// The clock is read every 64 iterations.
	if r.Iterations%64 != 0 {
		t.Fatalf("stopped by the time limit after %d iterations, not a multiple of 64", r.Iterations)
	}
	// A deadline that has passed already stops the solve before its first iteration.
	r = solver.Solve(p, d, nil, opt.WithDeadline(time.Now().Add(-time.Second)))
	if r.Converged || r.StoppedBy != "time_limit" || r.Iterations != 0 {
		t.Fatalf("past deadline: converged %v, stoppedBy %q, iterations %d", r.Converged, r.StoppedBy, r.Iterations)
	}
	// The heads it had by then are returned, and they are not called balanced.
	if !(r.MaxImbalance > 1) {
		t.Fatalf("max imbalance of an unsolved chain: %v", r.MaxImbalance)
	}
}

// stiff is S - a - b, c with the given conductance on the link S - a and 10 on the others.
func stiff(g float64) *solver.Problem {
	offset := []int32{0, 1, 4, 5, 6}
	neighbor := []int32{1, 0, 2, 3, 1, 1}
	gs := []float64{g, g, 10, 10, 10, 10}
	fixed := []bool{true, false, false, false}
	head := []float64{400, 0, 0, 0}
	return solver.NewProblem(4, offset, neighbor, gs, fixed, head)
}

func TestABatchGivesEveryLaneWhatASingleRunWouldAlsoWithStiffLinks(t *testing.T) {
	// S - a (rigid) - b, c: the batch stops on the residual alone and must finish each lane.
	n := 4
	p := stiff(1e6)
	demands := [][]float64{{0, 0, 100, 50}, {0, 0, 0, 0}, {0, 5, 1, 1}}
	batch, err := solver.SolveBatch(p, demands, solver.DefaultOptions)
	if err != nil {
		t.Fatal(err)
	}
	for lane := range demands {
		single := solver.Solve(p, demands[lane], nil, solver.DefaultOptions)
		if single.Converged != batch[lane].Converged {
			t.Fatalf("lane %d: converged %v alone, %v in the batch", lane, single.Converged, batch[lane].Converged)
		}
		if !batch[lane].Converged {
			t.Fatalf("lane %d did not converge", lane)
		}
		for i := 0; i < n; i++ {
			near(t, single.Head[i], batch[lane].Head[i], 1e-6, "head in the batch")
		}
	}
	near(t, 400-150/1e6-10, batch[0].Head[2], 1e-6, "head of b")
	near(t, 400-150/1e6-5, batch[0].Head[3], 1e-6, "head of c")
	// A network too stiff for double arithmetic to balance is reported, in a batch as alone.
	rigid := stiff(1e13)
	alone := solver.Solve(rigid, demands[2], nil, solver.DefaultOptions)
	all, err := solver.SolveBatch(rigid, demands, solver.DefaultOptions)
	if err != nil {
		t.Fatal(err)
	}
	inBatch := all[2]
	if alone.Converged != inBatch.Converged {
		t.Fatalf("converged %v alone, %v in the batch", alone.Converged, inBatch.Converged)
	}
	if !alone.Converged && alone.StoppedBy != "precision" {
		t.Fatalf("stoppedBy: want precision, got %q", alone.StoppedBy)
	}
}

// ------------------------------------------------------- the acceptance rule ---

// outOfBalance recomputes the mass balance of every free node from the heads, on its own, and
// returns the first node whose error is more than tolerance times the flow through it (at
// least tolerance L/min is allowed), or -1.
func outOfBalance(p *solver.Problem, head, demand []float64, tolerance float64) (int, float64) {
	for i := 0; i < p.N; i++ {
		if p.Fixed[i] || math.IsNaN(head[i]) {
			continue
		}
		s := demand[i]
		through := math.Abs(demand[i])
		for e := p.Offset[i]; e < p.Offset[i+1]; e++ {
			if p.G[e] > 0 {
				q := p.G[e] * (head[i] - head[p.Neighbor[e]])
				s += q
				through += math.Abs(q)
			}
		}
		if !(math.Abs(s) <= tolerance*math.Max(1, through)) {
			return i, s
		}
	}
	return -1, 0
}

func TestAStiffLinkNextToTheSupplyIsNeverCalledConvergedWhileANodeIsOutOfBalance(t *testing.T) {
	demandSets := [][]float64{
		{0, 0, 100, 50},
		{0, 5, 1, 1},
		{0, 0, 37.3, 0.7},
		{0, 12.5, 0, 80},
		{0, 0.1, 0.1, 0.1},
	}
	// 1e12 is the case of the rule; 2^40 is as stiff, but the head next to the supply is a
	// binary fraction there, so the right heads exist in double arithmetic.
	for _, g := range []float64{1e6, 1e9, 1e12, 1 << 40, 1e13, 1e15} {
		p := stiff(g)
		batch, err := solver.SolveBatch(p, demandSets, solver.DefaultOptions)
		if err != nil {
			t.Fatal(err)
		}
		for k, d := range demandSets {
			total := d[1] + d[2] + d[3]
			// By hand: all the flow crosses S - a, and b and c hang on a by a link of 10.
			want := []float64{400, 400 - total/g, 400 - total/g - d[2]/10, 400 - total/g - d[3]/10}
			check := func(how string, r *solver.Result) {
				t.Helper()
				if !r.Converged {
					if r.StoppedBy != "precision" {
						t.Fatalf("g=%g demand %d (%s): not converged, stoppedBy %q, want precision", g, k, how, r.StoppedBy)
					}
					return
				}
				if r.StoppedBy != "" {
					t.Fatalf("g=%g demand %d (%s): converged and stoppedBy %q", g, k, how, r.StoppedBy)
				}
				if node, off := outOfBalance(p, r.Head, d, solver.DefaultOptions.VerifyTolerance); node >= 0 {
					t.Fatalf("g=%g demand %d (%s): called converged with node %d out of balance by %v L/min; heads %v", g, k, how, node, off, r.Head)
				}
				if !solver.Balanced(p, r.Head, d, solver.DefaultOptions.VerifyTolerance) {
					t.Fatalf("g=%g demand %d (%s): converged but Balanced says no", g, k, how)
				}
				for i := range want {
					// A balanced node is at most 1e-6 of its flow off, over a link of 10.
					near(t, want[i], r.Head[i], 1e-6*math.Max(1, 2*total)/10+total/g*1e-6, "hand-computed head")
				}
			}
			single := solver.Solve(p, d, nil, solver.DefaultOptions)
			check("alone", single)
			check("in a batch", batch[k])
			if single.Converged != batch[k].Converged {
				t.Fatalf("g=%g demand %d: converged %v alone, %v in the batch", g, k, single.Converged, batch[k].Converged)
			}
			t.Logf("g=%g demand %d: converged %v stoppedBy %q iterations %d maxImbalance %g", g, k, single.Converged, single.StoppedBy, single.Iterations, single.MaxImbalance)
			if g == 1e6 && !single.Converged {
				t.Fatalf("g=%g demand %d: a link this stiff is still within reach of double arithmetic", g, k)
			}
		}
	}
}

func TestABatchThatDoesNotFitOneArrayIsRefused(t *testing.T) {
	// The guard looks at nodes times lanes only, so a problem without any array will do.
	p := &solver.Problem{N: math.MaxInt32 / 2}
	if _, err := solver.SolveBatch(p, make([][]float64, 3), solver.DefaultOptions); err == nil {
		t.Fatal("a batch of 3 lanes over 2^30 nodes was accepted")
	}
}
