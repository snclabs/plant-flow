package kernel_test

import (
	"strconv"
	"testing"

	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/state"
)

// benchTree is a tree of n assets with fan-out 4 below one supply, in 64 zones that cut across
// the branches.
func benchTree(n int) []model.Op {
	ops := make([]model.Op, 0, 2*n)
	for i := 0; i < n; i++ {
		kind := model.Equipment
		zone := "z" + strconv.Itoa(i%64)
		if i == 0 {
			kind = model.Supply
			zone = ""
		}
		ops = append(ops, model.AddAsset("a"+strconv.Itoa(i), kind, zone, 0))
	}
	for i := 1; i < n; i++ {
		ops = append(ops, model.AddLink("l"+strconv.Itoa(i), "a"+strconv.Itoa((i-1)/4), "a"+strconv.Itoa(i), false, true, 1))
	}
	return ops
}

// benchKernels runs every kernel over a network of 200,000 assets under two layouts: one that
// follows the piping and one without any locality.
func BenchmarkKernels(b *testing.B) {
	const n = 200_000
	topo := topology(b, benchTree(n))
	for _, p := range []layout.Policy{layout.DFS, layout.Random} {
		l := mustBuild(b, topo, layout.Order(topo, p, 1, layout.NoWeights), p, 1, 1024)
		open := l.OpenMask(topo)
		changes := make([]state.Change, 0, 2*n)
		for i := 0; i < n; i++ {
			changes = append(changes, state.DemandChange(int32(i), int64(i%1000), state.Good))
			changes = append(changes, state.NewChange(int32(i), state.Pressure, float64(i%977)/8, state.Good))
		}
		st := emptyState(b, n, 1024).With(changes)
		scratch := kernel.NewScratch(n)
		starts := []int32{l.Phys[0]}
		zone := l.ZoneMembers[3]
		b.Run(p.Label()+"/reach", func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if kernel.ReachInto(l, open, starts, kernel.Any, scratch) != n {
					b.Fatal("not every asset was reached")
				}
			}
		})
		b.Run(p.Label()+"/components", func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				kernel.Components(l, open)
			}
		})
		b.Run(p.Label()+"/zone_sum", func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if kernel.SumDemand(st, zone).Usable != len(zone) {
					b.Fatal("a member was left out")
				}
			}
		})
		b.Run(p.Label()+"/zone_mean", func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				if _, err := kernel.AggFloat(st, zone, state.Pressure); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(p.Label()+"/subtree_range", func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if kernel.SumDemandRange(st, 3, n-5).Usable != n-8 {
					b.Fatal("an asset was left out")
				}
			}
		})
		b.Run(p.Label()+"/subtree_gather", func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if kernel.SumDemandGather(st, l.Tree.Pre, 3, n-5).Usable != n-8 {
					b.Fatal("an asset was left out")
				}
			}
		})
	}
}
