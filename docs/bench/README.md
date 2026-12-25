# Benchmarks

Measurements of this implementation, on one machine, with synthetic networks. They are not a
comparison with any other product and they are not results from a plant.

- Machine: 13th Gen Intel Core i7-13645HX (20 logical processors, 24 MiB L3), 32 GB, Linux 7.0,
  NVMe SSD with ext4. Go 1.27.5.
- Date: 2026-12-25. One run per configuration; within it every layout is timed in three rounds,
  in a different order each round, after a warm-up on a small network that is not reported.
- Networks: a tree with fan-out 4, a ring main with seven pieces of equipment on every junction,
  a square mesh; 64, 256 or 1,024 zones; 5% of the zones, chosen at random, receive all zone
  queries (the hot spot). Pipes are sized by the demand behind them.
- **Two kinds of zones.** *Aligned*: a zone is a piece of the piping (a subtree, an arc of the
  ring, a tile of the mesh), so any order that follows the piping keeps it together.
  *Cross-cutting*: a zone takes its members from every branch, as the tools of one type or the
  equipment of one floor do.
- Every result is computed under every layout and compared before anything is timed. The timed
  region allocates nothing; no garbage collection ran during the timed rounds.
- Cells give the median and the 99th percentile in microseconds. The raw output of every run,
  with the spread of the per-round medians, is in [runs.md](runs.md); the JSON files hold
  everything.

To repeat one configuration:

```bash
dist/host/plantflow bench --shape tree --nodes 1000000 --zones 1024 --zoning cross --hotspot 0.05 --queries 1000 --rounds 3
```

## Same kernel, different layout (A0 to A3)

A0 is the random order, A1 depth-first, A2 reverse Cuthill-McKee (and breadth-first), A3 zone
blocks and the access-weighted order.

### `AGG_ZONE` as a scan of the zone's members

The scan bypasses the zone sum the database keeps; with it, the layout would not matter. p50 /
p99 in microseconds:

| Network | Zones | random | dfs | bfs | rcm | zone_blocks | access_weighted |
|---|---|---|---|---|---|---|---|
| tree 100k | aligned | 0.94 / 5.24 | 0.47 / 1.83 | 0.52 / 1.93 | 0.50 / 1.93 | 0.47 / 1.84 | 0.47 / 1.82 |
| tree 100k | cross | 1.04 / 4.98 | 1.04 / 5.30 | 1.12 / 5.98 | 1.11 / 4.69 | 0.54 / 1.97 | 0.54 / 1.42 |
| ring 100k | aligned | 1.05 / 5.06 | 0.59 / 1.74 | 0.58 / 1.49 | 0.56 / 1.61 | 0.57 / 1.79 | 0.56 / 0.87 |
| ring 100k | cross | 1.05 / 6.65 | 0.93 / 5.03 | 0.85 / 4.43 | 0.85 / 4.38 | 0.57 / 1.86 | 0.57 / 1.07 |
| mesh 100k | aligned | 1.16 / 6.49 | 0.67 / 2.52 | 0.76 / 3.62 | 0.75 / 3.11 | 0.58 / 1.29 | 0.59 / 0.93 |
| mesh 100k | cross | 1.21 / 5.50 | 1.18 / 5.48 | 1.13 / 5.75 | 1.12 / 6.87 | 0.60 / 1.43 | 0.60 / 0.90 |
| tree 1M | aligned | 14.72 / 26.76 | 1.81 / 2.74 | 1.92 / 3.30 | 1.89 / 3.40 | 1.81 / 2.82 | 1.81 / 2.61 |
| tree 1M | cross | 10.95 / 30.86 | 9.93 / 24.81 | 6.36 / 17.73 | 6.42 / 18.20 | 3.38 / 4.68 | 3.33 / 4.39 |
| ring 1M | aligned | 8.97 / 31.00 | 2.28 / 4.16 | 2.49 / 4.51 | 1.38 / 3.17 | 2.27 / 4.00 | 2.28 / 3.62 |
| ring 1M | cross | 8.58 / 29.50 | 4.79 / 14.35 | 3.47 / 12.65 | 3.52 / 11.88 | 2.26 / 4.08 | 2.27 / 3.92 |
| mesh 1M | aligned | 6.80 / 18.62 | 1.66 / 4.44 | 2.77 / 9.34 | 2.71 / 8.35 | 1.49 / 2.59 | 1.46 / 2.31 |
| mesh 1M | cross | 7.06 / 18.91 | 6.98 / 18.65 | 6.80 / 18.70 | 6.71 / 18.96 | 1.46 / 2.66 | 1.47 / 2.31 |

At 10 thousand assets every order gives 0.13 to 0.28 us (median); see runs.md.

### `TRACE CONNECTIONS` and `SUBTREE_SUM`

A trace from one piece of equipment is a breadth-first search of its whole component. A subtree
scan sums a subtree holding at least 1/256 of the tree (only trees are verified trees). p50 in
microseconds:

| Network | Zones | TRACE random | dfs | bfs | rcm | zone_blocks | SUBTREE random | dfs | rcm | zone_blocks |
|---|---|---|---|---|---|---|---|---|---|---|
| tree 1M | aligned | 18,610 | 4,409 | 4,129 | 4,129 | 4,705 | 30.6 | 0.38 | 9.1 | 9.5 |
| tree 1M | cross | 17,469 | 4,451 | 4,091 | 4,110 | 12,959 | 29.4 | 0.39 | 9.2 | 24.0 |
| ring 1M | aligned | 18,998 | 6,669 | 6,676 | 4,786 | 6,774 | | | | |
| ring 1M | cross | 19,349 | 6,730 | 6,702 | 4,820 | 12,113 | | | | |
| mesh 1M | aligned | 53,084 | 20,757 | 11,381 | 11,236 | 20,962 | | | | |
| mesh 1M | cross | 52,722 | 20,775 | 11,100 | 11,225 | 40,644 | | | | |

### What this shows

- **Against the random order the layout matters once the data no longer fits in cache.** At one
  million assets the best order for each case cuts the zone scan to between a quarter and an
  eighth of the random order's time (median), a whole-component search to between a quarter and
  a fifth, and the depth-first order makes a subtree scan about 80 times faster. At ten thousand
  assets everything is in cache: the zone scans of all orders lie within 0.15 us of each other.
- **When zones cut across the piping, the zone orders are what the design hoped for.** Against
  the best structural order the zone scan is 1.9 times faster at the median on the tree (3.38
  against 6.36 us), 1.5 times on the ring (2.26 against 3.47) and 4.6 times on the mesh (1.46
  against 6.71), and 3 to 8 times faster at the 99th percentile. The estimated block reads of the
  hot zones fall from about 45,000 to about 150.
- **When zones follow the piping, the classical orders already keep them together.** There the
  zone orders are level with depth-first and reverse Cuthill-McKee (1.81 against 1.81 us on the
  tree), as in the first version of these measurements. Real plant zones are probably a mix: some
  follow a branch, many (a bay, a floor, a tool type) do not.
- **No single order wins everywhere.** The orders that keep cross-cutting zones together scatter
  the piping: a search from one asset takes 2.5 to 3.7 times as long under them as under the
  structural orders, and a subtree scan 60 times as long as under depth-first. Reverse
  Cuthill-McKee and breadth-first are best for searches on the ring and the mesh; depth-first is
  the only order that makes a subtree one contiguous range. That is the case for choosing the
  order from the workload, which is what the compiler does.

### What this does not show

- **Anything about hardware caches directly.** The benchmark asks the operating system for the
  last-level-cache miss counter; on this machine the request is refused
  (`kernel.perf_event_paranoid` is 4), so no miss counts are reported. "Blocks" are counted from
  the layout.
- **A mixed workload priced as one figure.** Each operation is timed on its own. What a layout is
  worth for a given mix is the compiler's decision; it was tested for correctness of that
  decision, not benchmarked.
- **Multi-threaded behaviour, garbage collection under load, or latency through HTTP.** The
  kernels were timed in process, on one goroutine.

## Incremental aggregates (A4)

Bursts of 100 changed readings per commit, 200 commits, zone-block layout. A commit keeps every
zone sum current by applying differences; the alternative is to recompute every zone sum by
scanning. Medians in microseconds, cross-cutting zones (the aligned runs are in runs.md):

| Network | Assets | Commit in memory | Commit with the log forced to the SSD | Recompute every zone sum |
|---|---|---|---|---|
| tree | 10,000 | 54 | 1,960 | 16 |
| tree | 100,000 | 126 | 1,856 | 321 |
| tree | 1,000,000 | 324 | 2,180 | 3,657 |
| ring | 1,000,000 | 239 | 1,961 | 2,705 |
| mesh | 1,000,000 | 165 | 1,769 | 1,624 |

The incremental sums equalled the full recomputation in every one of the 7,200 commits.

- The engine's own work for a commit hardly grows with the network; a recomputation does. At one
  million assets a commit costs a tenth of a recomputation (a fifth with aligned zones, whose
  recomputation is faster).
- A commit that is acknowledged only after the log is on the SSD costs about 2 ms whatever the
  size: the device's flush dominates. If readings arrive in many small batches, that is the
  figure that limits throughput, not the aggregation.
- At ten thousand assets a recomputation (16 us) is cheaper than the engine's commit (54 us).
- Reading one zone sum through the query path takes 2 to 5 us in memory, most of it the query
  path itself (pin, access log, result).

## Scenarios (A4)

Each scenario changes up to one percent of all equipment inside one randomly chosen zone, as a
maintenance plan for one area would; a zone holds about 0.1% of the equipment at one million
assets, so there the scenario changes the whole zone. Demand of one zone for all scenarios, one
million assets, tree, cross-cutting zones:

| Scenarios | Assets changed per scenario | Minimal mode ms | Dense tile ms | State bytes copied | Bytes if every scenario were a full copy |
|---|---|---|---|---|---|
| 256 | 732 (0.1%) | 1.97 | 3.79 | 3,442,176 | 7,427,325,952 |

- 256 scenarios hold 3.4 MB of copied state where full copies would hold 7.4 GB, because the
  changes of one scenario are local. The same number of changes spread at random over the plant
  would touch almost every block.
- For one zone sum the minimal mode (base sum plus the differences of the changed members) is
  faster than the dense tile, which has to be built first. A tile pays off for operations that
  read every lane of every node, such as a batched model run; that was not measured.

## The reference model

One run of the built-in linear model on the committed state, cross-cutting zones (the zoning
does not change the model):

| Network | Assets | Time | Iterations | Status |
|---|---|---|---|---|
| tree | 10,000 | 7 ms | 51 | valid |
| ring | 10,000 | 99 ms | 1,252 | valid |
| mesh | 10,000 | 58 ms | 568 | valid |
| tree | 100,000 | 87 ms | 87 | valid |
| ring | 100,000 | 10.1 s | 12,495 | valid |
| mesh | 100,000 | 1.7 s | 1,772 | valid |
| tree | 1,000,000 | 0.96 s | 87 | valid |
| ring | 1,000,000 | 60 s | 6,848 | invalid: `not_converged`, stopped by the time limit |
| mesh | 1,000,000 | 54 s | 5,171 | valid |

A long ring is badly conditioned for a Jacobi-preconditioned conjugate gradient method; at one
million assets it does not finish within the default limit of 60 seconds and says so. A model
run takes far longer than any query here, which is the situation the design's stop rule
describes: where a solver dominates, the layout of the database is not what limits the whole.

## Against the design's goals

| Goal | Measured here |
|---|---|
| First pass: half the p99 latency of the same kernel on a representative workload, including rebuild cost and memory | Against the random order: met at 100 thousand and one million assets for the zone scan, the search and (depth-first) the subtree scan. Against depth-first and reverse Cuthill-McKee: met for the zone scan when zones cut across the piping (p99 3 to 8 times lower at one million assets), not met when they follow it. A layout build takes 90 to 250 ms at one million assets. End-to-end on a mixed workload: not measured as one figure |
| Long term: ten times the throughput for specific operations | Not claimed. The subtree scan under depth-first order is about 80 times faster than under the random order; the zone scan under the zone orders is up to 4.6 times faster than under the best structural order; both on synthetic networks |
| Stop rule: stop if the gain over a strong baseline is small or the whole is dominated by the solver | On these networks the gain over strong baselines exists for cross-cutting zones and not for aligned ones; a model run costs seconds where a query costs microseconds. Whether real plant zones cut across the piping, and how often the model runs, decides it; that needs real topologies |
