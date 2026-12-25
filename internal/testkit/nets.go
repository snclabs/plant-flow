package testkit

import (
	"math/rand"
	"os"
	"strconv"
	"testing"

	"github.com/snclabs/plant-flow/internal/model"
)

// Scale returns how much larger the randomised tests run than by default: the value of the
// environment variable PLANTFLOW_SCALE, or 1 when it is not set or not a positive number.
func Scale() int {
	n, err := strconv.Atoi(os.Getenv("PLANTFLOW_SCALE"))
	if err != nil || n < 1 {
		return 1
	}
	return n
}

// Random returns the operations that build a random network of n assets, named a0, a1 and so
// on, in up to zones zones named z0, z1 and so on. With forest it has no loops and at most one
// supply per component; otherwise it has loops, parallel links, several supplies, directed and
// closed links.
func Random(r *rand.Rand, n, zones int, forest bool) []model.Op {
	var ops []model.Op
	comp := make([]int, n)
	compHasSupply := make([]bool, n)
	name := func(prefix string, i int) string { return prefix + strconv.Itoa(i) }
	for i := 0; i < n; i++ {
		newComponent := i == 0 || r.Intn(12) == 0
		parent := -1
		comp[i] = i
		if !newComponent {
			parent = r.Intn(i)
			comp[i] = comp[parent]
		}
		var kind model.AssetKind
		if r.Intn(8) == 0 && (!forest || !compHasSupply[comp[i]]) {
			kind = model.Supply
			compHasSupply[comp[i]] = true
		} else if r.Intn(3) == 0 {
			kind = model.Junction
		} else {
			kind = model.Equipment
		}
		zone := ""
		if zones > 0 && r.Intn(5) != 0 {
			zone = name("z", r.Intn(zones))
		}
		head := 0.0
		if kind == model.Supply {
			head = float64(300 + r.Intn(200))
		}
		ops = append(ops, model.AddAsset(name("a", i), kind, zone, head))
		if parent >= 0 {
			from, to := parent, i
			if r.Intn(2) == 0 {
				from, to = i, parent
			}
			directed := !forest && r.Intn(5) == 0
			open := forest || r.Intn(10) != 0
			ops = append(ops, model.AddLink(name("t", i), name("a", from), name("a", to), directed, open, float64(1+r.Intn(50))))
		}
	}
	if !forest {
		for k := 0; k < n/3; k++ {
			a := r.Intn(n)
			b := r.Intn(n)
			if a != b {
				directed := r.Intn(5) == 0
				open := r.Intn(10) != 0
				ops = append(ops, model.AddLink(name("x", k), name("a", a), name("a", b), directed, open, float64(1+r.Intn(50))))
			}
		}
	}
	return ops
}

// Topology returns the topology that the operations build from nothing. The operations must be
// valid: the test fails otherwise.
func Topology(t testing.TB, ops []model.Op) *model.Topology {
	t.Helper()
	applied, err := model.EmptyTopology().Apply(ops)
	if err != nil {
		t.Fatalf("the operations do not build a topology: %v", err)
	}
	return applied.Topology
}
