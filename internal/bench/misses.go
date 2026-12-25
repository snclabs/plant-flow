package bench

import (
	"runtime"

	"github.com/snclabs/plant-flow/internal/engine"
)

// missCounter counts cache misses of the thread that opened it.
type missCounter interface {
	// read returns the number of misses counted since the counter was opened.
	read() (uint64, error)
	// close gives the counter back to the system.
	close()
}

// openMissCounter opens a counter of last-level-cache misses for the calling thread and says
// which hardware event it counts. It is a variable so that tests can put another in its place.
var openMissCounter = openLLCCounter

// cacheMisses runs the workload once more under every layout, untimed, and returns the
// last-level-cache misses per operation of each view: a map with "agg_zone_scan", "trace_bfs"
// and, for a tree, "subtree_sum_scan". An error says why the misses cannot be counted here.
func cacheMisses(all []*view) (perView []*engine.OrderedMap, event string, err error) {
	// The counter belongs to the thread that opens it, so this goroutine stays on that thread
	// for as long as it counts.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	c, event, err := openMissCounter()
	if err != nil {
		return nil, "", err
	}
	defer c.close()
	for _, v := range all {
		m := engine.NewOrderedMap()
		ops := []struct {
			key string
			n   int
			op  func(int) int64
		}{
			{"agg_zone_scan", len(v.zoneMembers), v.zone},
			{"trace_bfs", len(v.traceStart), v.trace},
			{"subtree_sum_scan", len(v.subFrom), v.subtree},
		}
		for _, o := range ops {
			if o.n == 0 {
				continue
			}
			before, err := c.read()
			if err != nil {
				return nil, "", err
			}
			for i := 0; i < o.n; i++ {
				o.op(i)
			}
			after, err := c.read()
			if err != nil {
				return nil, "", err
			}
			m.Put(o.key, round2(float64(after-before)/float64(o.n)))
		}
		perView = append(perView, m)
	}
	return perView, event, nil
}
