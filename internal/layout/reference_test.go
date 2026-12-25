package layout_test

import (
	"bufio"
	"fmt"
	"math"
	"os"
	"strconv"
	"testing"

	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
)

// The values in testdata/java_reference.txt were written by the Java version of this package
// for networks that the test builds again here, number for number. Each line is a hash of
// everything one step produced, so the Go port is held to the exact orderings, layouts, tree
// intervals and scores of the Java version, under every policy and several block sizes.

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

func (h *refHash) b(v bool) *refHash {
	if v {
		return h.l(1)
	}
	return h.l(0)
}

func (h *refHash) ints(a []int32) *refHash {
	h.l(int64(len(a)))
	for _, v := range a {
		h.l(int64(v))
	}
	return h
}

func (h *refHash) bytes(a []uint8) *refHash {
	h.l(int64(len(a)))
	for _, v := range a {
		h.l(int64(int8(v)))
	}
	return h
}

// str adds ASCII text; absent stands for a Java null.
func (h *refHash) str(s string, absent bool) *refHash {
	if absent {
		return h.l(-1)
	}
	h.l(int64(len(s)))
	for i := 0; i < len(s); i++ {
		h.l(int64(s[i]))
	}
	return h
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

var refCases = []struct {
	n, zones int
	forest   bool
}{
	{1, 0, true}, {2, 1, false}, {7, 2, true}, {60, 3, true}, {61, 4, false},
	{300, 5, true}, {301, 6, false}, {1500, 9, false}, {1501, 7, true},
}

var refSeeds = []int64{0, 42, -7, 1<<40 + 3, math.MinInt64}

var refBlocks = []int{1, 8, 64}

func TestLayoutsEqualTheJavaReference(t *testing.T) {
	var got []string
	line := func(format string, args ...any) {
		got = append(got, fmt.Sprintf(format, args...))
	}
	for c, cs := range refCases {
		g := &lcg{s: uint64(1000 + c)}
		topo := topology(t, refNet(g, cs.n, cs.zones, cs.forest))
		n := topo.AssetCount()
		w := refWeights(g, len(topo.Zones))
		line("c%d roots %v", c, newHash().ints(layout.Roots(topo)))
		rnd := newHash()
		for _, seed := range refSeeds {
			rnd.ints(layout.RandomOrder(topo, seed))
		}
		line("c%d random %v", c, rnd)
		for _, policy := range layout.Policies() {
			order := layout.Order(topo, policy, int64(c), layout.Weights{ZoneWeight: w})
			line("c%d %s order %v", c, policy.Label(), newHash().ints(order))
			for _, block := range refBlocks {
				tag := fmt.Sprintf("c%d %s b%d ", c, policy.Label(), block)
				l := mustBuild(t, topo, order, policy, 5, block)
				h := newHash()
				h.l(l.Epoch).l(int64(l.N)).l(int64(l.M)).l(int64(l.BlockNodes)).l(int64(l.BlockShift)).l(int64(l.BlockCount())).l(l.Bytes())
				h.ints(l.Phys).ints(l.Slot).ints(l.Offset).ints(l.Neighbor).ints(l.EdgeLink).bytes(l.EdgeDir).ints(l.ZoneOfPhys)
				h.l(int64(len(l.ZoneMembers)))
				for _, z := range l.ZoneMembers {
					h.ints(z)
				}
				valid := l.Validate(topo)
				h.b(l.Tree != nil).str(l.TreeReason, l.Tree != nil).str(valid, valid == "")
				if tree := l.Tree; tree != nil {
					h.ints(tree.Parent).ints(tree.Tin).ints(tree.Size).ints(tree.Pre).b(tree.Contiguous)
				}
				line("%slayout %v", tag, h)

				q := &lcg{s: uint64(77 + c)}
				h = newHash()
				var groups []layout.Group
				for k := 0; k < 4; k++ {
					size := q.next(n + 1)
					in := make([]bool, n)
					slots := make([]int32, 0, size)
					for len(slots) < size {
						if s := q.next(n); !in[s] {
							in[s] = true
							slots = append(slots, int32(s))
						}
					}
					h.d(layout.SplitPairs(l, slots)).l(int64(layout.BlocksTouched(l, slots))).l(int64(layout.Runs(l, slots))).l(layout.EdgeCutWithin(l, slots))
					groups = append(groups, layout.Group{Label: "g" + strconv.Itoa(k), Weight: 0.1 + float64(q.next(1000))/7.0, Slots: slots, Adjacent: k%2 == 1})
				}
				h.l(layout.EdgeCut(l))
				cost := layout.Evaluate(l, groups, 1.3, 0.7, 0.01, 123.456)
				h.d(cost.SplitPairs).d(cost.BuildPenalty).d(cost.MemoryPenalty).d(cost.Total)
				line("%scost %v", tag, h)
			}
		}
	}
	// Ids that Java orders by UTF-16 code units: the one above U+FFFF comes first.
	u := topology(t, []model.Op{
		model.AddAsset("x", model.Junction, "", 0),
		model.AddAsset("\U00010000y", model.Junction, "", 0),
		model.AddAsset("�x", model.Equipment, "", 0),
		model.AddAsset("\U0001F600", model.Equipment, "", 0),
		model.AddAsset("퟿z", model.Equipment, "", 0),
		model.AddAsset("\U00010000", model.Equipment, "", 0),
		model.AddLink("1", "x", "\U00010000y", false, true, 1),
		model.AddLink("2", "�x", "\U0001F600", false, true, 1),
		model.AddLink("3", "퟿z", "\U00010000", false, true, 1),
	})
	line("utf16 roots %v", newHash().ints(layout.Roots(u)))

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
