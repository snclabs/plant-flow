package bench

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/gen"
	"github.com/snclabs/plant-flow/internal/kernel"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/state"
)

// bursts measures bursts of 100 changed readings per commit, against recomputing every zone
// sum by a scan. dir is the data directory, or empty for a database in memory.
func bursts(o Options, net *gen.Network, dir string) (*engine.OrderedMap, error) {
	cfg := engine.NewConfig()
	cfg.Policy = layout.ZoneBlocks
	cfg.BlockNodes = o.BlockNodes
	cfg.VerifyEvery = 0
	cfg.Dir = dir
	db, err := engine.Open(cfg)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	if err := load(db, net, o.Seed); err != nil {
		return nil, err
	}
	q := db.Queries()
	zone := net.Zones[0]
	rnd := newJavaRandom(o.Seed + 1)
	const count = 200
	commit := make([]int64, count)
	recompute := make([]int64, count)
	read := make([]int64, count)
	scans := make([]kernel.SumAgg, len(db.Current().ZoneDemand))
	for b := 0; b < count; b++ {
		batch := make([]engine.SensorEvent, 0, 100)
		for k := 0; k < 100; k++ {
			id := net.Equipment[rnd.nextInt(len(net.Equipment))]
			eventID := "b" + strconv.Itoa(b) + "_" + strconv.Itoa(k)
			batch = append(batch, engine.NewEvent(eventID, id, "demand", 2_000_000+int64(b)*1000+int64(k), 1+float64(rnd.nextInt(1000))/10.0, "L/min"))
		}
		t0 := time.Now()
		_, err := db.Ingest(batch)
		commit[b] = time.Since(t0).Nanoseconds()
		if err != nil {
			return nil, err
		}
		t0 = time.Now()
		_, err = q.AggZone(zone, "cooling_demand", nil)
		read[b] = time.Since(t0).Nanoseconds()
		if err != nil {
			return nil, err
		}
		s := db.Current()
		t0 = time.Now()
		for z := range scans {
			scans[z] = kernel.SumDemand(s.State, s.Layout.ZoneMembers[z])
		}
		recompute[b] = time.Since(t0).Nanoseconds()
		if !slices.Equal(scans, s.ZoneDemand) {
			return nil, errors.New("incremental sums differ from the full recomputation")
		}
	}
	agg := engine.NewOrderedMap()
	agg.Put("durable", dir != "")
	agg.Put("commit_100_readings", row(newDist([][]int64{commit})))
	agg.Put("recompute_all_zones", row(newDist([][]int64{recompute})))
	agg.Put("query_cached_sum", row(newDist([][]int64{read})))
	agg.Put("equalToFullRecomputation", true)
	return agg, nil
}

// burstsDurable is bursts with a data directory, made in the temporary directory of the system
// and removed afterwards.
func burstsDurable(o Options, net *gen.Network) (*engine.OrderedMap, error) {
	dir, err := os.MkdirTemp("", "plantflow-bench")
	if err != nil {
		return nil, err
	}
	// A leftover temporary file is not worth failing the benchmark for.
	defer os.RemoveAll(dir)
	return bursts(o, net, dir)
}

// runA4 is the second part of a run: the incremental aggregate and the scenario tile, each
// compared with the plain way.
func runA4(o Options, net *gen.Network) (*engine.OrderedMap, error) {
	out := engine.NewOrderedMap()
	// Once in memory (the engine's own work) and once with the log forced to the device before
	// each commit is acknowledged, which is how a server runs.
	inMemory, err := bursts(o, net, "")
	if err != nil {
		return nil, err
	}
	out.Put("incrementalAggregate", inMemory)
	durable, err := burstsDurable(o, net)
	if err != nil {
		return nil, err
	}
	out.Put("incrementalAggregateDurable", durable)

	cfg := engine.NewConfig()
	cfg.Policy = layout.ZoneBlocks
	cfg.BlockNodes = o.BlockNodes
	cfg.VerifyEvery = 0
	cfg.MaxScenarios = 4096
	cfg.MaxScenarioBytes = math.MaxInt64
	cfg.SolveTimeLimitMillis = int64(o.SolverSeconds) * 1000
	db, err := engine.Open(cfg)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	if err := load(db, net, o.Seed); err != nil {
		return nil, err
	}
	q := db.Queries()
	zone := net.Zones[0]
	rnd := newJavaRandom(o.Seed + 2)
	// Scenarios: each changes equipment inside one zone, as a maintenance plan for one area
	// would: up to one percent of all equipment, and no more than the zone holds.
	zoneIndex := map[string]int{}
	zoneLists := [][]string{}
	for i := range net.Ops {
		op := &net.Ops[i]
		if op.Kind != model.Equipment.Label() || op.Zone == "" {
			continue
		}
		at, ok := zoneIndex[op.Zone]
		if !ok {
			at = len(zoneLists)
			zoneIndex[op.Zone] = at
			zoneLists = append(zoneLists, nil)
		}
		zoneLists[at] = append(zoneLists[at], op.ID)
	}
	if len(zoneLists) == 0 {
		return nil, errors.New("the network has no equipment in a zone")
	}
	scen := []any{}
	created := 0
	patched := int64(0)
	equipment := float64(len(net.Equipment))
	for _, k := range o.Scenarios {
		for ; created < k; created++ {
			name := "s" + strconv.Itoa(created)
			if _, err := q.Fork(name, nil); err != nil {
				return nil, err
			}
			area := slices.Clone(zoneLists[rnd.nextInt(len(zoneLists))])
			rnd.shuffle(area)
			changes := max(1, min(len(area), len(net.Equipment)/100))
			patches := make([]engine.Patch, 0, changes)
			for c := 0; c < changes; c++ {
				patches = append(patches, engine.PatchValue(area[c], state.Demand, float64(rnd.nextInt(2000))/10.0))
			}
			patched += int64(changes)
			if _, err := q.Patch(name, patches); err != nil {
				return nil, err
			}
		}
		t0 := time.Now()
		sparse, err := q.AggZoneAllScenarios(zone, "cooling_demand", "sparse")
		sparseNs := nanos(time.Since(t0))
		if err != nil {
			return nil, err
		}
		t0 = time.Now()
		dense, err := q.AggZoneAllScenarios(zone, "cooling_demand", "dense")
		denseNs := nanos(time.Since(t0))
		if err != nil {
			return nil, err
		}
		same, err := sameValue(sparse.Get("value"), dense.Get("value"))
		if err != nil {
			return nil, err
		}
		if !same {
			return nil, errors.New("sparse and dense scenario results differ")
		}
		copied := int64(0)
		list, _ := q.ShowScenarios().Get("value").([]any)
		for _, d := range list {
			if sc, ok := d.(*engine.OrderedMap); ok {
				copied += whole(sc.Get("copiedBytes"))
			}
		}
		m := engine.NewOrderedMap()
		m.Put("scenarios", k)
		m.Put("patchedAssetsPerScenario", round2(float64(patched)/float64(k)))
		m.Put("patchedPercentOfEquipment", round2(100.0*float64(patched)/float64(k)/equipment))
		m.Put("sparse_ms", round2(sparseNs/1e6))
		m.Put("dense_ms", round2(denseNs/1e6))
		m.Put("denseTileBytes", dense.Detail().Get("materializedBytes"))
		m.Put("copiedStateBytes", copied)
		m.Put("fullCopyBytes", int64(k)*db.Current().State.Bytes())
		m.Put("sparseEqualsDense", true)
		scen = append(scen, m)
	}
	out.Put("scenarios", scen)
	if o.Solver {
		t0 := time.Now()
		r, err := q.SolveVersion(nil, "validated_model")
		if err != nil {
			return nil, err
		}
		m := engine.NewOrderedMap()
		m.Put("ms", round2(nanos(time.Since(t0))/1e6))
		m.Put("status", r.Str("status"))
		detail := r.Detail()
		m.Put("reason", detail.Get("reason"))
		m.Put("stoppedBy", detail.Get("stoppedBy"))
		m.Put("iterations", detail.Get("iterations"))
		m.Put("minHead", detail.Get("minHead"))
		out.Put("solver", m)
	}
	return out, nil
}

// sameValue reports whether two values of a result are written the same.
func sameValue(a, b any) (bool, error) {
	x, err := json.Marshal(a)
	if err != nil {
		return false, err
	}
	y, err := json.Marshal(b)
	if err != nil {
		return false, err
	}
	return string(x) == string(y), nil
}

// whole returns a whole number of a result as an int64, and zero for anything else.
func whole(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case int32:
		return int64(n)
	}
	return 0
}
