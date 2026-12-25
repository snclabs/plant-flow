package bench_test

import (
	"encoding/json"
	"math"
	"runtime"
	"slices"
	"testing"

	"github.com/snclabs/plant-flow/internal/bench"
)

// All samples of a layout are pooled for the percentiles, the mean and the rate; the spread
// that is reported next to them is that of the medians of the single rounds.
func TestTheSamplesOfAllRoundsArePooledAndTheRoundMediansKeptApart(t *testing.T) {
	// Nanoseconds. Pooled and sorted: 100 200 300 400 1000 2000 3000 4000 5000 6000.
	d := bench.Distribution([][]int64{{400, 100, 300, 200}, {6000, 1000, 5000, 2000, 4000, 3000}})
	want := []struct {
		key   string
		value any
	}{
		{"p50_us", 2.0},              // the sixth of ten
		{"p95_us", 6.0},              // the tenth: ceil(10 * 0.95)
		{"p99_us", 6.0},              // the tenth: ceil(10 * 0.99)
		{"mean_us", 2.2},             // 22000 ns / 10
		{"ops_per_s", int64(454545)}, // 1e9 / 2200 ns, rounded
		{"round_median_min_us", 0.3}, // the third of the four of the first round
		{"round_median_max_us", 4.0}, // the fourth of the six of the second round
	}
	keys := []string{}
	for _, w := range want {
		keys = append(keys, w.key)
		if got := d.Get(w.key); got != w.value {
			t.Errorf("%s = %v (%T), want %v", w.key, got, got, w.value)
		}
	}
	if !slices.Equal(d.Keys(), keys) {
		t.Errorf("keys = %v, want %v", d.Keys(), keys)
	}

	// One round of a hundred samples 1..100 microseconds: the percentiles are the samples at
	// those places, and times are given to a hundredth of a microsecond.
	samples := make([]int64, 100)
	for i := range samples {
		samples[i] = int64(100-i)*1000 + 4 // 1.004 ... 100.004 us, in falling order
	}
	d = bench.Distribution([][]int64{samples})
	for key, want := range map[string]float64{"p50_us": 51, "p95_us": 95, "p99_us": 99, "mean_us": 50.5, "round_median_min_us": 51, "round_median_max_us": 51} {
		if got := d.Get(key); got != want {
			t.Errorf("%s = %v, want %v", key, got, want)
		}
	}
	// A half is rounded upwards, as Java's Math.round did: two and a half hundredths are three.
	if got := bench.Distribution([][]int64{{25}}).Get("p50_us"); got != 0.03 {
		t.Errorf("0.025 us is reported as %v, want 0.03", got)
	}

	// A clock too coarse for the operation gives samples of zero. The rate is then the
	// largest number there is rather than something that cannot be written.
	d = bench.Distribution([][]int64{{0, 0, 0}})
	if got := d.Get("ops_per_s"); got != int64(math.MaxInt64) {
		t.Errorf("ops_per_s of samples of zero = %v", got)
	}
	if got := d.Get("mean_us"); got != 0.0 {
		t.Errorf("mean_us of samples of zero = %v", got)
	}
	if _, err := json.Marshal(d); err != nil {
		t.Errorf("writing it: %v", err)
	}
}

// A different layout is timed first in every round, and every layout once per round.
func TestADifferentLayoutGoesFirstInEveryRound(t *testing.T) {
	const n = 6
	first := map[int]bool{}
	for round := 0; round < n; round++ {
		order := make([]int, n)
		for k := range order {
			order[k] = bench.Turn(k, round, n)
		}
		if first[order[0]] {
			t.Errorf("layout %d goes first in two of the first %d rounds", order[0], n)
		}
		first[order[0]] = true
		sorted := slices.Clone(order)
		slices.Sort(sorted)
		if !slices.Equal(sorted, []int{0, 1, 2, 3, 4, 5}) {
			t.Errorf("round %d times the layouts %v, want each once", round, order)
		}
	}
	if got := []int{bench.Turn(0, 0, n), bench.Turn(0, 1, n), bench.Turn(5, 1, n), bench.Turn(0, 7, n)}; !slices.Equal(got, []int{0, 1, 0, 1}) {
		t.Errorf("turns = %v", got)
	}
}

// The hot zones are chosen at random with the seed: a seed always gives the same zones,
// another seed other zones, and they are zones of the network, each once.
func TestTheHotZonesAreChosenAtRandomWithTheSeed(t *testing.T) {
	o := bench.DefaultOptions()
	o.Nodes = 20_000
	o.Zones = 64
	o.Hotspot = 0.25
	o.Queries = 2000
	chosen := map[int64][]string{}
	for _, seed := range []int64{7, 7, 8, 9} {
		o.Seed = seed
		hot, zones, err := bench.Hot(o)
		if err != nil {
			t.Fatal(err)
		}
		// A quarter of 64 zones; with 2000 queries each of them receives one.
		if len(hot) != 16 {
			t.Errorf("seed %d: %d hot zones, want 16", seed, len(hot))
		}
		seen := map[string]bool{}
		for _, z := range hot {
			if !slices.Contains(zones, z) || seen[z] {
				t.Errorf("seed %d: hot zone %s is not a zone of the network, or is there twice", seed, z)
			}
			seen[z] = true
		}
		if before, ok := chosen[seed]; ok && !slices.Equal(before, hot) {
			t.Errorf("seed %d gave %v and then %v", seed, before, hot)
		}
		chosen[seed] = hot
		// Not simply the first zones of the network.
		sorted := slices.Clone(hot)
		slices.Sort(sorted)
		head := slices.Clone(zones[:16])
		slices.Sort(head)
		if slices.Equal(sorted, head) {
			t.Errorf("seed %d: the hot zones are the first zones of the network", seed)
		}
	}
	same := func(a, b []string) bool {
		x, y := slices.Clone(a), slices.Clone(b)
		slices.Sort(x)
		slices.Sort(y)
		return slices.Equal(x, y)
	}
	if same(chosen[7], chosen[8]) && same(chosen[8], chosen[9]) {
		t.Errorf("seeds 7, 8 and 9 all chose %v", chosen[7])
	}
}

// The garbage collections that end while a layout is being timed are counted for that layout.
func TestCollectionsDuringATimedRoundAreCounted(t *testing.T) {
	o := bench.DefaultOptions()
	o.Nodes = 5000
	o.Zones = 16
	o.Queries = 50
	o.Rounds = 1
	o.Layouts = o.Layouts[:2]
	ops, done, err := bench.OpenTimedOps(o)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	// Collections are forced from the side while the first layout is timed, and only then.
	stop := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
				runtime.GC()
			}
		}
	}()
	for i := 0; i < 1000 && ops[0].Collections() == 0; i++ {
		ops[0].Round()
	}
	close(stop)
	<-stopped
	if ops[0].Collections() == 0 {
		t.Error("no collection was counted although collections ran all the time")
	}
	if got := ops[1].Collections(); got != 0 {
		t.Errorf("%d collections were counted for a layout that was never timed", got)
	}
}
