// Package solver holds the built-in reference model: a steady-state linear network.
//
// Every open link carries q = g * (h_from - h_to) (L/min for a conductance g in (L/min)/kPa and
// heads in kPa), supplies are held at a fixed head, and every other asset draws its demand:
// sum_j g_ij (h_i - h_j) = -d_i. The system is solved by a preconditioned conjugate gradient
// method and then checked independently by recomputing the mass balance of every node from the
// returned heads.
//
// This is a reference model for exercising the engine. It is not a validated hydraulic or
// thermal model of a process cooling water system: real pipe losses are not linear, and a path
// in the model does not prove that flow, pressure or temperature targets are met on site.
//
// A note on the arithmetic: every product that feeds a sum is written as float64(a * b). The
// explicit conversion forbids the compiler to fuse the multiplication and the addition into one
// operation (it does so on some architectures), so the numbers are the same on every platform
// and the same as the ones the original Java implementation produced. Do not remove the
// conversions and do not reorder the sums.
package solver

import (
	"fmt"
	"math"
	"time"
)

// ModelVersion names the model in results.
const ModelVersion = "linear-network-v1"

// Reasons an iteration ended without converging (Result.StoppedBy).
const (
	// StoppedByIterationLimit: the iteration limit was reached.
	StoppedByIterationLimit = "iteration_limit"
	// StoppedByTimeLimit: the deadline passed.
	StoppedByTimeLimit = "time_limit"
	// StoppedByBreakdown: the search direction carried no energy; the method cannot go on.
	StoppedByBreakdown = "breakdown"
	// StoppedByPrecision: double arithmetic cannot balance the network any further.
	StoppedByPrecision = "precision"
)

// Paths a result was reached by (Result.Path).
const (
	// PathWarmStart: the solve started from a previous solution.
	PathWarmStart = "warm_start"
	// PathFull: the solve started from the mean supply head.
	PathFull = "full"
)

// maxRestarts is how often the iteration may recompute its residual and aim lower before it
// reports that the network cannot be balanced in double arithmetic.
const maxRestarts = 40

// Options controls one solve. Tolerance is the relative residual at which the iteration first
// stops to check the mass balance; VerifyTolerance is the mass-balance error accepted at a
// node, relative to the flow through that node; Deadline is the time after which the iteration
// gives up (the zero value for none).
type Options struct {
	Tolerance       float64
	MaxIterations   int
	VerifyTolerance float64
	Deadline        time.Time
}

// DefaultOptions are the options of a solve without special wishes. Treat it as a constant:
// derive from it with WithMaxIterations and WithDeadline, never assign to it.
var DefaultOptions = Options{Tolerance: 1e-11, MaxIterations: 50_000, VerifyTolerance: 1e-6}

// WithMaxIterations returns the options with another iteration limit.
func (o Options) WithMaxIterations(max int) Options {
	o.MaxIterations = max
	return o
}

// WithDeadline returns the options with another deadline (the zero time for none).
func (o Options) WithDeadline(deadline time.Time) Options {
	o.Deadline = deadline
	return o
}

// IterationsFor is the default iteration limit for a network of n nodes.
func IterationsFor(n int) int {
	// The method moves information one link per iteration, so a long chain needs about as
	// many iterations as it has links.
	return int(min(int64(math.MaxInt32), max(int64(50_000), 2*int64(n))))
}

// Problem is the network in physical index space. The slices are read only.
type Problem struct {
	// N is the number of nodes.
	N int
	// Offset and Neighbor are the adjacency in CSR form: the entries of node i are
	// Neighbor[Offset[i]:Offset[i+1]].
	Offset   []int32
	Neighbor []int32
	// G is the conductance per adjacency entry; zero for a closed link.
	G []float64
	// Fixed marks the nodes held at a fixed head (supplies); FixedHead is that head in kPa.
	Fixed     []bool
	FixedHead []float64
	// Active is true for a free node whose component (over conducting links) holds a fixed node.
	Active []bool
	diag   []float64
}

// NewProblem builds a problem over the given slices (they are kept, not copied) and works out
// which nodes a supply reaches and the diagonal of the system.
func NewProblem(n int, offset, neighbor []int32, g []float64, fixed []bool, fixedHead []float64) *Problem {
	p := &Problem{
		N:         n,
		Offset:    offset,
		Neighbor:  neighbor,
		G:         g,
		Fixed:     fixed,
		FixedHead: fixedHead,
		Active:    make([]bool, n),
		diag:      make([]float64, n),
	}
	seen := make([]bool, n)
	queue := make([]int32, n)
	tail := 0
	for i := 0; i < n; i++ {
		if fixed[i] {
			seen[i] = true
			queue[tail] = int32(i)
			tail++
		}
	}
	head := 0
	for head < tail {
		u := queue[head]
		head++
		for e := offset[u]; e < offset[u+1]; e++ {
			v := neighbor[e]
			if g[e] > 0 && !seen[v] {
				seen[v] = true
				queue[tail] = v
				tail++
			}
		}
	}
	for i := 0; i < n; i++ {
		p.Active[i] = seen[i] && !fixed[i]
		d := 0.0
		for e := offset[i]; e < offset[i+1]; e++ {
			d += g[e]
		}
		p.diag[i] = d
	}
	return p
}

// Result is what a solve returns.
type Result struct {
	// Head per node in kPa; NaN where the model leaves it undefined (not connected to a supply).
	Head []float64
	// Iterations is the number of iterations the solve took.
	Iterations int
	// Residual is the final relative residual of the linear system.
	Residual float64
	// MaxImbalance is the largest mass-balance error of a node, recomputed from the heads, in L/min.
	MaxImbalance float64
	// SumImbalance is the sum of the mass-balance errors of all nodes in L/min: no link flow
	// can be further off.
	SumImbalance float64
	// Converged is true if the iteration met its tolerance and the independent check passed.
	Converged bool
	// StoppedBy says why the iteration ended without converging: iteration_limit, time_limit,
	// breakdown, precision. It is empty for a converged result.
	StoppedBy string
	// Unsupplied lists the nodes with non-zero demand that no supply can reach.
	Unsupplied []int32
	// Path is "warm_start" or "full". Solve leaves it empty (its caller knows which it asked
	// for); SolveBatch sets "full".
	Path string
}

func rhs(p *Problem, demand []float64) []float64 {
	b := make([]float64, p.N)
	for i := 0; i < p.N; i++ {
		if !p.Active[i] {
			continue
		}
		s := -demand[i]
		for e := p.Offset[i]; e < p.Offset[i+1]; e++ {
			j := p.Neighbor[e]
			if p.G[e] > 0 && p.Fixed[j] {
				s += float64(p.G[e] * p.FixedHead[j])
			}
		}
		b[i] = s
	}
	return b
}

func matvec(p *Problem, x, y []float64) {
	for i := 0; i < p.N; i++ {
		if !p.Active[i] {
			y[i] = 0
			continue
		}
		s := float64(p.diag[i] * x[i])
		for e := p.Offset[i]; e < p.Offset[i+1]; e++ {
			j := p.Neighbor[e]
			if p.G[e] > 0 && !p.Fixed[j] {
				s -= float64(p.G[e] * x[j])
			}
		}
		y[i] = s
	}
}

func guess(p *Problem) float64 {
	sum := 0.0
	c := 0
	for i := 0; i < p.N; i++ {
		if p.Fixed[i] {
			sum += p.FixedHead[i]
			c++
		}
	}
	if c == 0 {
		return 0
	}
	return sum / float64(c)
}

func unsupplied(p *Problem, demand []float64) []int32 {
	c := 0
	for i := 0; i < p.N; i++ {
		if !p.Fixed[i] && !p.Active[i] && demand[i] != 0 {
			c++
		}
	}
	out := make([]int32, c)
	c = 0
	for i := 0; i < p.N; i++ {
		if !p.Fixed[i] && !p.Active[i] && demand[i] != 0 {
			out[c] = int32(i)
			c++
		}
	}
	return out
}

// residual recomputes the residual r = b - A x from the heads and starts the directions afresh
// (z = r / diag, d = z). ad is scratch. It returns r.z and r.r.
func residual(p *Problem, b, x, r, z, d, ad []float64) (rz, rnorm float64) {
	matvec(p, x, ad)
	for i := 0; i < p.N; i++ {
		if p.Active[i] {
			r[i] = b[i] - ad[i]
			z[i] = r[i] / p.diag[i]
			d[i] = z[i]
			rz += float64(r[i] * z[i])
			rnorm += float64(r[i] * r[i])
		}
	}
	return rz, rnorm
}

// Solve solves for the heads. warm may hold a previous solution to start from (entries that
// are NaN are ignored); nil starts from the mean supply head.
func Solve(p *Problem, demand, warm []float64, opt Options) *Result {
	n := p.N
	b := rhs(p, demand)
	x := make([]float64, n)
	g0 := guess(p)
	for i := 0; i < n; i++ {
		if p.Active[i] {
			if warm != nil && !math.IsNaN(warm[i]) {
				x[i] = warm[i]
			} else {
				x[i] = g0
			}
		}
	}
	bnorm := 0.0
	for i := 0; i < n; i++ {
		bnorm += float64(b[i] * b[i])
	}
	bnorm = math.Sqrt(bnorm)
	r := make([]float64, n)
	z := make([]float64, n)
	d := make([]float64, n)
	ad := make([]float64, n)
	iterations := 0
	rel := 0.0
	stoppedBy := ""
	if bnorm == 0 {
		clear(x)
	} else {
		rz, rnorm := residual(p, b, x, r, z, d, ad)
		rel = math.Sqrt(rnorm) / bnorm
		// A small residual of the linear system is not yet a balanced network: a stiff link next
		// to a supply makes the right-hand side huge, and the residual small against it, while a
		// node is still litres per minute out of balance. So the iteration goes on until the
		// mass balance, recomputed from the heads, passes at every node.
		target := opt.Tolerance
		restarts := 0
		for {
			if rel <= target {
				if Balanced(p, headOf(p, x), demand, opt.VerifyTolerance) {
					break
				}
				if restarts >= maxRestarts {
					stoppedBy = StoppedByPrecision
					break
				}
				restarts++
				// The residual carried along by the iteration drifts from the true one. Recompute
				// it from the heads and start the directions afresh, aiming lower.
				rz, rnorm = residual(p, b, x, r, z, d, ad)
				rel = math.Sqrt(rnorm) / bnorm
				target = math.Min(target, rel) / 10
				if !(rz > 0) {
					stoppedBy = StoppedByPrecision
					break
				}
				continue
			}
			if iterations >= opt.MaxIterations {
				stoppedBy = StoppedByIterationLimit
				break
			}
			if !opt.Deadline.IsZero() && iterations&63 == 0 && time.Now().After(opt.Deadline) {
				stoppedBy = StoppedByTimeLimit
				break
			}
			matvec(p, d, ad)
			dad := 0.0
			for i := 0; i < n; i++ {
				dad += float64(d[i] * ad[i])
			}
			if !(dad > 0) {
				stoppedBy = StoppedByBreakdown
				break
			}
			alpha := rz / dad
			rzNew := 0.0
			rnorm = 0
			for i := 0; i < n; i++ {
				if p.Active[i] {
					x[i] += float64(alpha * d[i])
					r[i] -= float64(alpha * ad[i])
					z[i] = r[i] / p.diag[i]
					rzNew += float64(r[i] * z[i])
					rnorm += float64(r[i] * r[i])
				}
			}
			beta := rzNew / rz
			rz = rzNew
			for i := 0; i < n; i++ {
				if p.Active[i] {
					d[i] = z[i] + float64(beta*d[i])
				}
			}
			iterations++
			rel = math.Sqrt(rnorm) / bnorm
		}
	}
	res := finish(p, demand, x, iterations, rel, opt)
	switch {
	case res.Converged:
		res.StoppedBy = ""
	case stoppedBy == "":
		res.StoppedBy = StoppedByPrecision
	default:
		res.StoppedBy = stoppedBy
	}
	return res
}

func headOf(p *Problem, x []float64) []float64 {
	head := make([]float64, p.N)
	for i := 0; i < p.N; i++ {
		switch {
		case p.Fixed[i]:
			head[i] = p.FixedHead[i]
		case p.Active[i]:
			head[i] = x[i]
		default:
			head[i] = math.NaN()
		}
	}
	return head
}

func finish(p *Problem, demand, x []float64, iterations int, rel float64, opt Options) *Result {
	res := &Result{}
	head := headOf(p, x)
	res.Head = head
	res.Iterations = iterations
	res.Residual = rel
	res.Unsupplied = unsupplied(p, demand)
	res.MaxImbalance = Imbalance(p, head, demand)
	sum := 0.0
	for i := 0; i < p.N; i++ {
		if p.Active[i] {
			sum += math.Abs(nodeImbalance(p, head, demand, i))
		}
	}
	if math.IsNaN(sum) {
		sum = math.Inf(1)
	}
	res.SumImbalance = sum
	res.Converged = Balanced(p, head, demand, opt.VerifyTolerance)
	return res
}

func nodeImbalance(p *Problem, head, demand []float64, i int) float64 {
	s := demand[i]
	for e := p.Offset[i]; e < p.Offset[i+1]; e++ {
		if p.G[e] > 0 {
			s += float64(p.G[e] * (head[i] - head[p.Neighbor[e]]))
		}
	}
	return s
}

// Balanced reports whether the mass balance holds at every node the model solves for: the
// error at a node is at most tolerance times the flow through that node (its demand plus the
// magnitude of the flow on each of its links), and at least tolerance L/min is allowed. It uses
// the heads alone, nothing the iteration produced, so it is an independent check.
func Balanced(p *Problem, head, demand []float64, tolerance float64) bool {
	for i := 0; i < p.N; i++ {
		if !p.Active[i] {
			continue
		}
		s := demand[i]
		through := math.Abs(demand[i])
		for e := p.Offset[i]; e < p.Offset[i+1]; e++ {
			if p.G[e] > 0 {
				q := float64(p.G[e] * (head[i] - head[p.Neighbor[e]]))
				s += q
				through += math.Abs(q)
			}
		}
		if !(math.Abs(s) <= tolerance*math.Max(1, through)) {
			return false
		}
	}
	return true
}

// Imbalance is the largest mass-balance error over the nodes the model solves for, from the
// heads alone.
func Imbalance(p *Problem, head, demand []float64) float64 {
	worst := 0.0
	for i := 0; i < p.N; i++ {
		if !p.Active[i] {
			continue
		}
		s := nodeImbalance(p, head, demand, i)
		if math.IsNaN(s) {
			return math.Inf(1)
		}
		worst = math.Max(worst, math.Abs(s))
	}
	return worst
}

// Outflow is the net outflow of a fixed node into the network, in L/min.
func Outflow(p *Problem, head []float64, node int) float64 {
	s := 0.0
	for e := p.Offset[node]; e < p.Offset[node+1]; e++ {
		hj := head[p.Neighbor[e]]
		if p.G[e] > 0 && !math.IsNaN(hj) {
			s += float64(p.G[e] * (head[node] - hj))
		}
	}
	return s
}

// SolveBatch solves the same network for several demand vectors at once. The vectors of all
// lanes are interleaved ([node*lanes + lane]), so the matrix is walked once per iteration and
// the inner loops run over adjacent lanes of one node. It refuses a batch whose interleaved
// vectors would not fit one array.
func SolveBatch(p *Problem, demands [][]float64, opt Options) ([]*Result, error) {
	k := len(demands)
	n := p.N
	out := make([]*Result, k)
	if k == 0 {
		return out, nil
	}
	if int64(n)*int64(k) > math.MaxInt32-8 {
		return nil, fmt.Errorf("a batch of %d lanes over %d nodes does not fit one array; split it", k, n)
	}
	b := make([][]float64, k)
	bnorm := make([]float64, k)
	for l := 0; l < k; l++ {
		b[l] = rhs(p, demands[l])
		s := 0.0
		for i := 0; i < n; i++ {
			s += float64(b[l][i] * b[l][i])
		}
		bnorm[l] = math.Sqrt(s)
	}
	g0 := guess(p)
	x := make([]float64, n*k)
	r := make([]float64, n*k)
	z := make([]float64, n*k)
	d := make([]float64, n*k)
	ad := make([]float64, n*k)
	rz := make([]float64, k)
	rel := make([]float64, k)
	iters := make([]int, k)
	done := make([]bool, k)
	for i := 0; i < n; i++ {
		if p.Active[i] {
			for l := 0; l < k; l++ {
				if bnorm[l] == 0 {
					x[i*k+l] = 0
				} else {
					x[i*k+l] = g0
				}
			}
		}
	}
	matvecLanes(p, x, ad, k)
	rn := make([]float64, k)
	for i := 0; i < n; i++ {
		if !p.Active[i] {
			continue
		}
		dg := p.diag[i]
		for l := 0; l < k; l++ {
			at := i*k + l
			r[at] = b[l][i] - ad[at]
			z[at] = r[at] / dg
			d[at] = z[at]
			rz[l] += float64(r[at] * z[at])
			rn[l] += float64(r[at] * r[at])
		}
	}
	remaining := 0
	for l := 0; l < k; l++ {
		if bnorm[l] == 0 {
			rel[l] = 0
		} else {
			rel[l] = math.Sqrt(rn[l]) / bnorm[l]
		}
		done[l] = rel[l] <= opt.Tolerance
		if !done[l] {
			remaining++
		}
	}
	dad := make([]float64, k)
	alpha := make([]float64, k)
	beta := make([]float64, k)
	rzNew := make([]float64, k)
	iteration := 0
	for remaining > 0 && iteration < opt.MaxIterations {
		matvecLanes(p, d, ad, k)
		clear(dad)
		for i := 0; i < n; i++ {
			base := i * k
			for l := 0; l < k; l++ {
				dad[l] += float64(d[base+l] * ad[base+l])
			}
		}
		for l := 0; l < k; l++ {
			if done[l] || !(dad[l] > 0) {
				alpha[l] = 0
			} else {
				alpha[l] = rz[l] / dad[l]
			}
		}
		clear(rzNew)
		clear(rn)
		for i := 0; i < n; i++ {
			if !p.Active[i] {
				continue
			}
			base := i * k
			dg := p.diag[i]
			for l := 0; l < k; l++ {
				at := base + l
				x[at] += float64(alpha[l] * d[at])
				r[at] -= float64(alpha[l] * ad[at])
				z[at] = r[at] / dg
				rzNew[l] += float64(r[at] * z[at])
				rn[l] += float64(r[at] * r[at])
			}
		}
		iteration++
		for l := 0; l < k; l++ {
			if done[l] {
				beta[l] = 0
				continue
			}
			if alpha[l] == 0 {
				done[l] = true
				iters[l] = iteration
				remaining--
				beta[l] = 0
				continue
			}
			beta[l] = rzNew[l] / rz[l]
			rz[l] = rzNew[l]
			rel[l] = math.Sqrt(rn[l]) / bnorm[l]
			iters[l] = iteration
			if rel[l] <= opt.Tolerance {
				done[l] = true
				remaining--
			}
		}
		for i := 0; i < n; i++ {
			if !p.Active[i] {
				continue
			}
			base := i * k
			for l := 0; l < k; l++ {
				if done[l] {
					d[base+l] = 0
				} else {
					d[base+l] = z[base+l] + float64(beta[l]*d[base+l])
				}
			}
		}
	}
	xl := make([]float64, n)
	for l := 0; l < k; l++ {
		for i := 0; i < n; i++ {
			xl[i] = x[i*k+l]
		}
		out[l] = finish(p, demands[l], xl, iters[l], rel[l], opt)
		if !out[l].Converged {
			// The batch stops on the residual alone. A lane that does not yet pass the
			// mass-balance check is finished on its own, from where the batch left it, by the
			// same rule a single solve follows; so a lane gets what it would get alone.
			used := out[l].Iterations
			warm := make([]float64, n)
			copy(warm, xl)
			out[l] = Solve(p, demands[l], warm, opt)
			out[l].Iterations += used
		}
		out[l].Path = PathFull
	}
	return out, nil
}

func matvecLanes(p *Problem, x, y []float64, k int) {
	for i := 0; i < p.N; i++ {
		base := i * k
		if !p.Active[i] {
			for l := 0; l < k; l++ {
				y[base+l] = 0
			}
			continue
		}
		dg := p.diag[i]
		for l := 0; l < k; l++ {
			y[base+l] = float64(dg * x[base+l])
		}
		for e := p.Offset[i]; e < p.Offset[i+1]; e++ {
			j := p.Neighbor[e]
			g := p.G[e]
			if g > 0 && !p.Fixed[j] {
				jb := int(j) * k
				for l := 0; l < k; l++ {
					y[base+l] -= float64(g * x[jb+l])
				}
			}
		}
	}
}
