package bench

import (
	"math"
	"slices"
	"time"

	"github.com/snclabs/plant-flow/internal/engine"
)

// dist is the distribution of the samples of one operation, in nanoseconds.
type dist struct {
	p50, p95, p99, mean, opsPerSec, medianLow, medianHigh float64
}

func percentile(sorted []int64, q float64) float64 {
	i := int(math.Ceil(float64(len(sorted))*q)) - 1
	return float64(sorted[min(len(sorted)-1, max(0, i))])
}

// newDist pools the samples of all rounds; the spread is that of the per-round medians.
func newDist(rounds [][]int64) dist {
	total := 0
	low := math.Inf(1)
	high := 0.0
	for _, r := range rounds {
		total += len(r)
		s := slices.Clone(r)
		slices.Sort(s)
		median := float64(s[len(s)/2])
		low = math.Min(low, median)
		high = math.Max(high, median)
	}
	all := make([]int64, 0, total)
	sum := 0.0
	for _, r := range rounds {
		all = append(all, r...)
		for _, v := range r {
			sum += float64(v)
		}
	}
	slices.Sort(all)
	mean := sum / float64(len(all))
	return dist{
		p50:        float64(all[len(all)/2]),
		p95:        percentile(all, 0.95),
		p99:        percentile(all, 0.99),
		mean:       mean,
		opsPerSec:  1e9 / mean,
		medianLow:  low,
		medianHigh: high,
	}
}

// row is a distribution as it is reported: microseconds with two decimals.
func row(d dist) *engine.OrderedMap {
	m := engine.NewOrderedMap()
	m.Put("p50_us", round2(d.p50/1000))
	m.Put("p95_us", round2(d.p95/1000))
	m.Put("p99_us", round2(d.p99/1000))
	m.Put("mean_us", round2(d.mean/1000))
	m.Put("ops_per_s", roundHalfUp(d.opsPerSec))
	m.Put("round_median_min_us", round2(d.medianLow/1000))
	m.Put("round_median_max_us", round2(d.medianHigh/1000))
	return m
}

// roundHalfUp rounds to the nearest whole number, a half upwards, as Math.round of Java does:
// something that is not a number gives zero, and a value outside the range the nearest bound
// (the rate of an operation whose every sample was zero on a coarse clock is such a value).
func roundHalfUp(v float64) int64 {
	switch {
	case v != v:
		return 0
	case v >= math.MaxInt64:
		return math.MaxInt64
	case v <= math.MinInt64:
		return math.MinInt64
	}
	r := math.Floor(v)
	if v-r >= 0.5 {
		r++
	}
	return int64(r)
}

// round2 rounds to two decimals.
func round2(v float64) float64 {
	return float64(roundHalfUp(v*100)) / 100.0
}

// nanos is a duration in nanoseconds as a float64.
func nanos(d time.Duration) float64 {
	return float64(d.Nanoseconds())
}
