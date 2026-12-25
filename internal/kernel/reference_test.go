package kernel_test

import (
	"bufio"
	"fmt"
	"math"
	"os"
	"strconv"
	"testing"

	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/state"
)

// The values in testdata/java_reference.txt were written by the Java version of this package
// for networks and states that the test builds again here, number for number. Each line is a
// hash of everything one step produced, so the Go port is held to the exact visiting orders,
// component labels, sums and floating-point bits of the Java version, under every policy and
// several block sizes.

// lcg is a small generator that is easy to write the same way in Java and in Go.
type lcg struct {
	s uint64
}

func (g *lcg) next(bound int) int {
	g.s = g.s*6364136223846793005 + 1442695040888963407
	return int((g.s >> 33) % uint64(bound))
}

// refHash is the FNV-1a hash of a sequence of 64-bit numbers, low byte first.
type refHash struct {
	h uint64
}

func newHash() *refHash {
	return &refHash{h: 0xcbf29ce484222325}
}

func (h *refHash) l(v int64) *refHash {
	for i := 0; i < 8; i++ {
		h.h ^= uint64(v) >> (8 * i) & 0xff
		h.h *= 0x100000001b3
	}
	return h
}

// d adds a float64 by its bits, with one pattern for every NaN (Double.doubleToLongBits).
func (h *refHash) d(v float64) *refHash {
	if math.IsNaN(v) {
		return h.l(0x7ff8000000000000)
	}
	return h.l(int64(math.Float64bits(v)))
}

func (h *refHash) ints(a []int32) *refHash {
	h.l(int64(len(a)))
	for _, v := range a {
		h.l(int64(v))
	}
	return h
}

func (h *refHash) str(s string) *refHash {
	h.l(int64(len(s)))
	for i := 0; i < len(s); i++ {
		h.l(int64(s[i]))
	}
	return h
}

func (h *refHash) sum(a kernel.SumAgg) *refHash {
	return h.l(a.Sum).l(int64(a.Usable)).l(int64(a.Unclean)).l(int64(a.Members)).l(int64(a.Missing())).str(a.Quality())
}

func (h *refHash) float(a kernel.FloatAgg) *refHash {
	return h.d(a.Min).d(a.Max).d(a.Sum).d(a.Mean()).l(int64(a.Usable)).l(int64(a.Unclean)).l(int64(a.Members)).str(a.Quality())
}

func (h *refHash) String() string {
	return fmt.Sprintf("%016x", h.h)
}

// refNet is randomNet driven by an lcg.
func refNet(r *lcg, n, zones int, forest bool) []model.Op {
	var ops []model.Op
	comp := make([]int, n)
	compHasSupply := make([]bool, n)
	for i := 0; i < n; i++ {
		newComponent := i == 0 || r.next(12) == 0
		parent := -1
		if !newComponent {
			parent = r.next(i)
		}
		comp[i] = i
		if !newComponent {
			comp[i] = comp[parent]
		}
		var kind model.AssetKind
		if r.next(8) == 0 && (!forest || !compHasSupply[comp[i]]) {
			kind = model.Supply
			compHasSupply[comp[i]] = true
		} else if r.next(3) == 0 {
			kind = model.Junction
		} else {
			kind = model.Equipment
		}
		zone := ""
		if zones > 0 && r.next(5) != 0 {
			zone = "z" + strconv.Itoa(r.next(zones))
		}
		head := 0.0
		if kind == model.Supply {
			head = float64(300 + r.next(200))
		}
		ops = append(ops, model.AddAsset("a"+strconv.Itoa(i), kind, zone, head))
		if parent >= 0 {
			from, to := parent, i
			if r.next(2) == 0 {
				from, to = i, parent
			}
			directed := !forest && r.next(5) == 0
			open := forest || r.next(10) != 0
			ops = append(ops, model.AddLink("t"+strconv.Itoa(i), "a"+strconv.Itoa(from), "a"+strconv.Itoa(to), directed, open, float64(1+r.next(50))))
		}
	}
	if !forest {
		for k := 0; k < n/3; k++ {
			a := r.next(n)
			b := r.next(n)
			if a != b {
				directed := r.next(5) == 0
				open := r.next(10) != 0
				ops = append(ops, model.AddLink("x"+strconv.Itoa(k), "a"+strconv.Itoa(a), "a"+strconv.Itoa(b), directed, open, float64(1+r.next(50))))
			}
		}
	}
	return ops
}

// refWeights draws a weight per zone, among them NaN and both zeros.
func refWeights(g *lcg, nz int) []float64 {
	w := make([]float64, nz)
	for z := range w {
		switch g.next(8) {
		case 0:
			w[z] = math.NaN()
		case 1:
			w[z] = math.Copysign(0, -1)
		case 2:
			w[z] = 0
		default:
			w[z] = float64(g.next(4))
		}
	}
	return w
}

// refValues draws the state of n assets, by slot.
func refValues(g *lcg, n int) *slotValues {
	scale := []float64{1, 10, 100, 1e3, 1e4, 1e5}
	v := &slotValues{
		demand: make([]int64, n), demandQ: make([]uint8, n),
		pressure: make([]float64, n), pressureQ: make([]uint8, n),
		temperature: make([]float64, n), temperatureQ: make([]uint8, n),
	}
	for s := 0; s < n; s++ {
		v.demandQ[s] = uint8(g.next(4))
		if g.next(6) == 0 {
			v.demandQ[s] |= state.Late
		}
		v.demand[s] = int64(g.next(100000))
		v.pressureQ[s] = uint8(g.next(4))
		k := g.next(20)
		raw := g.next(2000001) - 1000000
		p := g.next(6)
		switch k {
		case 0:
			v.pressure[s] = 0
		case 1:
			v.pressure[s] = math.Copysign(0, -1)
		default:
			v.pressure[s] = float64(raw) / 8.0 * scale[p]
		}
		v.temperatureQ[s] = uint8(g.next(4))
		v.temperature[s] = float64(g.next(100001)) / 1000.0
	}
	return v
}

var refCases = []struct {
	n, zones int
	forest   bool
}{
	{1, 0, true}, {2, 1, false}, {7, 2, true}, {60, 3, true}, {61, 4, false},
	{300, 5, true}, {301, 6, false}, {1500, 9, false}, {1501, 7, true},
}

var refBlocks = []int{1, 8, 64}

func TestKernelsEqualTheJavaReference(t *testing.T) {
	var got []string
	line := func(format string, args ...any) {
		got = append(got, fmt.Sprintf(format, args...))
	}
	for c, cs := range refCases {
		g := &lcg{s: uint64(1000 + c)}
		topo := topology(t, refNet(g, cs.n, cs.zones, cs.forest))
		n := topo.AssetCount()
		w := refWeights(g, len(topo.Zones))
		values := refValues(g, n)
		for _, policy := range layout.Policies() {
			order := layout.Order(topo, policy, int64(c), layout.Weights{ZoneWeight: w})
			for _, block := range refBlocks {
				tag := fmt.Sprintf("c%d %s b%d ", c, policy.Label(), block)
				l := mustBuild(t, topo, order, policy, 5, block)

				open := l.OpenMask(topo)
				q := &lcg{s: uint64(99 + c)}
				h := newHash()
				scratch := kernel.NewScratch(n + 5)
				for k := 0; k < 6; k++ {
					starts := []int32{l.Phys[q.next(n)]}
					if k >= 4 {
						starts = append(starts, l.Phys[q.next(n)], l.Phys[q.next(n)])
					}
					for _, dir := range []uint8{kernel.Any, kernel.Downstream, kernel.Upstream} {
						h.ints(kernel.Reach(l, open, starts, dir))
						h.l(int64(kernel.ReachInto(l, open, starts, dir, scratch)))
					}
				}
				line("%sreach %v", tag, h)
				line("%scomponents %v", tag, newHash().ints(kernel.Components(l, open)))

				st := values.stateUnder(t, l, block)
				h = newHash()
				for _, z := range l.ZoneMembers {
					h.sum(kernel.SumDemand(st, z))
				}
				pre := l.Slot
				if l.Tree != nil {
					pre = l.Tree.Pre
				}
				for k := 0; k < 8; k++ {
					from := q.next(n)
					to := from + q.next(n-from+1)
					h.sum(kernel.SumDemandRange(st, int32(from), int32(to)))
					h.sum(kernel.SumDemandGather(st, pre, int32(from), int32(to)))
				}
				h.sum(kernel.SumDemandRange(st, 0, int32(n)))
				fixed := make([]int64, n)
				for i := range fixed {
					if state.Usable(st.Quality(int32(i), state.Demand)) {
						fixed[i] = st.DemandFixed(int32(i))
					}
				}
				f := kernel.NewFenwickFrom(fixed)
				f.Add(int32(q.next(n)), 17)
				f.Add(int32(q.next(n)), -5)
				for i := 0; i <= n; i += 1 + n/16 {
					h.l(f.Prefix(int32(i)))
				}
				h.l(f.Range(int32(n/3), int32(n))).l(int64(f.Size()))
				line("%ssums %v", tag, h)

				h = newHash()
				all := make([]int32, n)
				for i := range all {
					all[i] = int32(i)
				}
				for _, field := range []state.Field{state.Pressure, state.Temperature} {
					for _, z := range l.ZoneMembers {
						h.float(aggFloat(t, st, z, field))
					}
					h.float(aggFloat(t, st, all, field))
				}
				line("%sfloats %v", tag, h)
			}
		}
	}
	// Values that only a total order sorts the same way whatever order they are stored in.
	nan := math.NaN()
	negZero := math.Copysign(0, -1)
	for k, set := range [][]float64{
		{0, negZero}, {negZero, 0}, {0, negZero, 0, -1.5, 2.5, negZero}, {nan, 1, negZero}, {1, nan, 0, negZero, nan},
		{1e308, 1e308, -1e308}, {math.Inf(1), 1}, {0.1, 0.2, 0.3, 1e16, -1e16, 0.7},
	} {
		changes := make([]state.Change, len(set))
		all := make([]int32, len(set))
		for i, v := range set {
			all[i] = int32(i)
			changes[i] = state.NewChange(int32(i), state.Pressure, v, state.Good)
		}
		st := emptyState(t, len(set), 4).With(changes)
		line("set%d floats %v", k, newHash().float(aggFloat(t, st, all, state.Pressure)))
	}

	want := readLines(t, "testdata/java_reference.txt")
	if len(got) != len(want) {
		t.Fatalf("%d lines, the reference has %d", len(got), len(want))
	}
	bad := 0
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("line %d: %s, the reference has %s", i+1, got[i], want[i])
			if bad++; bad == 10 {
				t.FailNow()
			}
		}
	}
}

func aggFloat(t *testing.T, st *state.PlantState, members []int32, field state.Field) kernel.FloatAgg {
	t.Helper()
	a, err := kernel.AggFloat(st, members, field)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return lines
}
