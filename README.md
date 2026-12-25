# PlantFlowDB

**A database that understands the physical network of a plant.**

[Website](https://snclabs.github.io/plant-flow/) · [한국어](README.ko.md)

PlantFlowDB is a special-purpose database for the connection networks of a plant: piping,
process cooling water (PCW), power. It treats the network itself as first-class data. Assets,
links and zones are stored by stable id; the graph is laid out in memory for the operations that
are actually run on it; committed sensor state, the connection model and the memory layout each
have their own version; and virtual operating plans run next to the committed state without
touching it.

It is a research MVP of the PlantFlowDB technical design, written in Go with the standard
library only. It is not a product, and nothing in it has been validated on a site.

```mermaid
flowchart LR
  A["Assets, links, zones<br/>(historian, asset model)"] --> B["Footprint compiler<br/>score, verify, measure"]
  B --> C["Contiguous arrays<br/>CSR graph, SoA state blocks"]
  C --> D["Results with versions,<br/>unit, quality, status"]
```

## What it does

| | |
|---|---|
| **Real-time aggregates** | Cooling demand per zone with sensor quality. Sums are exact, updated by differences on each commit and checked against a full recomputation. A missing reading is left out and reported; it is never counted as zero. |
| **Connectivity** | What is reachable over open links, loops included, with or against the flow direction, now or at an earlier version. A path in the model is reported as model connectivity only, never as a promise of flow or pressure. |
| **Virtual comparison** | Fork a scenario from a version, change demand or close a link in it, run the model, compare with the committed state. Scenarios share every state block they did not change. |
| **Memory layout as part of the design** | The same network can be stored in random, depth-first, breadth-first, reverse Cuthill-McKee, zone-block or access-weighted order. A compiler scores the candidates from the log of what was queried, verifies and measures the best one, and switches to it atomically only if the saving covers the cost. |
| **Results that explain themselves** | Every answer names the data version, topology version and layout epoch it used, its unit, quality and status, whether its input was observed, virtual or model output, and whether newer data exists. |

It reads from the plant and never writes to it: there is no route and no statement that sends a
command to a PLC, DCS or SCADA system.

## Quick start

You need Go 1.25 or later to build. The result is one static binary with no other dependency.

```bash
sh scripts/build.sh
```

```bash
dist/host/plantflow demo
```

The demo loads a small made-up cooling water model and runs the statements of the design
document:

```sql
TRACE CONNECTIONS FROM 'zone_A' AS OF VERSION 1;
SELECT AGG_ZONE('zone_A', 'cooling_demand') AT VERSION 1;
FORK SCENARIO 'plan_A' FROM VERSION 1;
PATCH SCENARIO 'plan_A' SET virtual_demand = :approved_input;
SOLVE SCENARIO 'plan_A' USING validated_model;
SELECT AGG_ZONE('zone_A', 'cooling_demand') IN SCENARIO 'plan_A';
COMPARE SCENARIO 'plan_A' WITH BASE;
EXPLAIN LOCALITY AGG_ZONE('zone_A', 'cooling_demand');
```

```json
{"op":"AGG_ZONE","snapshot":"V1","topology":"T1","layout":"E2","stale":false,"latest":"V1/T1",
 "zone":"zone_A","metric":"cooling_demand","inputs":"observed","value":190,"unit":"L/min",
 "quality":"complete","status":"valid",
 "detail":{"members":3,"usable":3,"missing":0,"uncertain":0,"source":"zone_sum_cache"}}
```

As a server, with the demo model and no authentication (loopback only):

```bash
dist/host/plantflow serve --insecure-no-auth --demo
```

```bash
dist/host/plantflow query --addr 127.0.0.1:7420 "SELECT AGG_ZONE('zone_A','cooling_demand'); SHOW LAYOUT"
```

For real use give it a data directory and a tokens file, and TLS if it leaves the host; see
[docs/http-api.md](docs/http-api.md) and [SECURITY.md](SECURITY.md).

## How it is built

- **Stable ids and physical indices are separate.** `model.Topology` knows assets by id. A
  `layout.Layout` maps them to physical indices for one ordering and holds the graph as CSR
  arrays (`Offset[n+1]`, `Neighbor[2m]`, `EdgeLink[2m]`, all `[]int32`). Physical indices never
  appear in the log, a checkpoint or the API, so a restart may pick any layout.
- **State is structure-of-arrays in blocks.** Pressure, temperature, demand and status are
  separate arrays cut into blocks of 512 assets. A new version copies only the field arrays of
  the blocks it changes; committed versions, historical versions and scenarios all use this.
- **Three versions.** `TopologyVersion` (assets, links, attributes), `DataVersion` (committed
  readings), `LayoutEpoch` (ordering and index mapping). A reader pins a snapshot; a new layout
  is built aside, catches up with the commits made meanwhile, and is published with one atomic
  pointer store. The old epoch is reclaimed after its last reader.
- **Exact arithmetic for what is summed.** Demand is kept as whole thousandths in an `int64`, so
  an incremental sum equals a full recomputation bit for bit, and the accepted range makes an
  overflow impossible.
- **One writer, a write-ahead log, checkpoints.** A commit is logged and forced to the device
  before it is acknowledged. One process at a time holds a data directory. Recovery drops a write
  that was cut short, refuses any other damage, and falls back to the previous checkpoint if the
  newest cannot be loaded. If the device fails in a way that leaves the log in doubt, the server
  stops taking commits rather than acknowledge what it may not have.
- **A reference model, used conservatively.** The built-in model is a linear steady-state
  network solved by preconditioned conjugate gradients. A run counts only if the mass balance,
  recomputed from the heads, holds at every node. A run with missing inputs, no supply,
  unsupplied demand, a head below zero, flow against a directed link or no convergence is
  returned as `invalid`, not approximated.

[docs/design-mapping.md](docs/design-mapping.md) follows the design document section by section
and names the code and the test for each statement, and what this version leaves out.

The design's plan names Java for the first weeks. A first version was written in Java, reviewed
and corrected, and then ported to Go, checked value for value against the Java code; see
[docs/verification.md](docs/verification.md).

## Verification

```bash
go test ./...
```

```bash
sh scripts/smoke.sh
```

The tests compare the engine with an oracle: a naive reference model written with maps and
strings only, sharing no code with the engine. Seeded random histories of readings, connection
changes, layout switches, compilations, checkpoints, restarts, historical reads and scenarios
are run on both, and a sample of every query kind must agree after every step. Other tests cut
the log at every byte, crash at every commit, fail the device on purpose, run readers against
writers and layout switches under the race detector, start the real binary as a process, and
check that results are identical under every layout. Fuzz tests feed arbitrary input to the
parser, the HTTP bodies, the readings, the connection changes and recovery. The tests were
themselves checked by breaking the code on purpose. See [docs/verification.md](docs/verification.md).

## Measurements

`plantflow bench` runs the comparison the design asks for: the same kernels and inputs under
different layouts (A0 random, A1 depth-first, A2 reverse Cuthill-McKee, A3 zone blocks and
access weighted), then incremental aggregation and scenario tiles (A4). Results for 10 thousand
to 1 million assets on the development machine, for zones that follow the piping and for zones
that cut across it, are in [docs/bench/README.md](docs/bench/README.md), with what they do and
do not show.

In short, at one million assets:

- Against the random order, the best layout for each case cut the median zone scan to between a
  quarter and an eighth, a whole-component search to between a quarter and a fifth, and (under
  the depth-first order) a subtree scan to an eightieth. At ten thousand assets, where everything
  fits in cache, the layout made no measurable difference.
- **When zones cut across the piping**, as a bay, a floor or a tool type does, the zone-block and
  access-weighted orders scanned a zone 1.5 to 4.6 times faster at the median, and 3 to 8 times
  faster at the 99th percentile, than the best of depth-first, breadth-first and reverse
  Cuthill-McKee. **When zones follow the piping**, those classical orders already keep a zone
  together and the zone orders gained nothing. The zone orders make searches 2.5 to 3.7 times
  slower, so no single order is best for every operation.
- A commit of 100 readings that keeps every zone sum current cost a tenth to a fifth of
  recomputing the sums, and the sums were identical. Forcing the log to the SSD before each
  acknowledgement added about 2 ms per commit.
- 256 scenarios, each changing one zone, held 3.4 MB of copied state where full copies would
  hold 7.4 GB.

These are measurements of this implementation on one machine. They are not a comparison with any
other product, and the design's goals (half the p99 latency, tenfold throughput for specific
operations) are goals to test, not results claimed here.

## Limits

- The model is a linear reference network, not a validated hydraulic or thermal model of a
  cooling water system. Real pipe losses are not linear.
- Scenarios live in memory and end with the process. They have no owner.
- Only the current value per asset and field is kept, plus the retained snapshots. It is not a
  historian.
- No replication and no encryption at rest.
- Hardware cache-miss counters are read by the benchmark only where the operating system allows
  it; on the development machine it does not.
- Tested on Linux x86-64; built and tested in CI for macOS and Windows.

## Documentation

[Design mapping](docs/design-mapping.md) · [Query language](docs/query-language.md) ·
[HTTP API and operation](docs/http-api.md) · [Verification](docs/verification.md) ·
[Benchmarks](docs/bench/README.md) · [Security](SECURITY.md) · [Changelog](CHANGELOG.md)

## License

Apache License 2.0.
