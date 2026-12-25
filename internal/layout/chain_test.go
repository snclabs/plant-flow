package layout_test

import (
	"strconv"
	"testing"

	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
)

// chain returns a network of n assets in one line, a0 - a1 - ... - a(n-1), fed by a0. Every
// second asset is in a zone. A traversal that called itself per asset would need a stack as
// deep as the chain is long.
func chain(n int) []model.Op {
	ops := make([]model.Op, 0, 2*n)
	for i := 0; i < n; i++ {
		kind := model.Equipment
		zone := ""
		if i == 0 {
			kind = model.Supply
		} else if i%2 == 0 {
			zone = "z" + strconv.Itoa(i%3)
		}
		ops = append(ops, model.AddAsset("a"+strconv.Itoa(i), kind, zone, 0))
	}
	for i := 1; i < n; i++ {
		ops = append(ops, model.AddLink("l"+strconv.Itoa(i), "a"+strconv.Itoa(i-1), "a"+strconv.Itoa(i), false, true, 1))
	}
	return ops
}

func TestAChainOfAMillionAssetsIsLaidOutUnderEveryPolicy(t *testing.T) {
	if testing.Short() {
		t.Skip("a network of a million assets")
	}
	const n = 1_000_000
	topo := topology(t, chain(n))
	if roots := layout.Roots(topo); len(roots) != 1 || roots[0] != 0 {
		t.Fatalf("roots %v", roots)
	}
	for _, p := range layout.Policies() {
		order := layout.Order(topo, p, 7, layout.NoWeights)
		if !layout.IsPermutation(order, n) {
			t.Fatalf("%v is not a permutation", p)
		}
		l := mustBuild(t, topo, order, p, 1, 1024)
		if msg := l.Validate(topo); msg != "" {
			t.Fatalf("%v: %s", p, msg)
		}
		if l.BlockCount() != (n+1023)/1024 {
			t.Fatalf("%v: %d blocks", p, l.BlockCount())
		}
		tree := l.Tree
		if tree == nil {
			t.Fatalf("%v: %s", p, l.TreeReason)
		}
		// Asset i is at depth i: its subtree is the n - i assets after it, and its parent is
		// asset i - 1.
		for s := 0; s < n; s++ {
			u := l.Phys[s]
			if int(tree.Tin[u]) != s || int(tree.Size[u]) != n-s || tree.Pre[s] != u {
				t.Fatalf("%v: asset %d has preorder number %d and a subtree of %d", p, s, tree.Tin[u], tree.Size[u])
			}
			want := int32(-1)
			if s > 0 {
				want = l.Phys[s-1]
			}
			if tree.Parent[u] != want {
				t.Fatalf("%v: parent of asset %d is %d, want %d", p, s, tree.Parent[u], want)
			}
		}
		// The orders that follow the line keep it in one piece; a shuffle does not.
		switch p {
		case layout.Insertion, layout.DFS, layout.BFS:
			if !tree.Contiguous || layout.EdgeCut(l) != int64(l.BlockCount()-1) {
				t.Fatalf("%v: contiguous %v, edge cut %d", p, tree.Contiguous, layout.EdgeCut(l))
			}
		case layout.RCM:
			// The line the other way round.
			if l.Phys[0] != n-1 || layout.EdgeCut(l) != int64(l.BlockCount()-1) {
				t.Fatalf("%v: a0 at %d, edge cut %d", p, l.Phys[0], layout.EdgeCut(l))
			}
		case layout.Random:
			if tree.Contiguous || layout.EdgeCut(l) < n/2 {
				t.Fatalf("%v: contiguous %v, edge cut %d", p, tree.Contiguous, layout.EdgeCut(l))
			}
		}
	}
}
