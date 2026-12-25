# Changelog

## [0.2.0] - 2026-12-25

The implementation is now in Go (standard library only, one static binary). The first version
was written in Java, reviewed by several independent readers, corrected, and then ported; the Go
code was checked against the corrected Java code value for value before the Java code was
removed. The HTTP API, the query language and the files in a data directory are unchanged, apart
from what is listed here. A data directory written by 0.1.0 is read by 0.2.0.

### Changed

- **Language and build.** `sh scripts/build.sh` builds `dist/host/plantflow`; `--all` builds for
  Linux, macOS and Windows on amd64 and arm64. A JDK is no longer needed.
- **Roles.** Reading, listing and comparing scenarios and running the model now need the
  `analyst` role; a `reader` sees committed data only.
- **Request bodies** must be sent with `Content-Type: application/json`. A field of the wrong
  JSON type is an error instead of being read as absent.
- **The tokens file** must be accessible to its owner only, or the server does not start.
- **Readings.** One reading may be at most 1,000,000 L/min (was 1e12), which makes it impossible
  for a sum to overflow. A reading stamped more than 5 minutes ahead of the server's clock is
  refused (was 24 hours), and the watermark never runs ahead of the clock.
- **Model runs.** A run is accepted only if the mass balance holds at every node relative to
  the flow through that node. New reasons for an invalid run: `no_supply`, `negative_head`,
  `mass_balance`; `not_converged` says why it stopped. A valid run on uncertain inputs has quality
  `uncertain`. Scenario runs say `inputs: model`, `basis: virtual`.
- **The layout compiler** logs only operations that read the layout, scores a search by the
  links it cuts, needs a margin of 5% before it switches, and counts the work since its previous
  run.
- **The benchmark** warms up first, times every layout in several rounds in rotated order,
  allocates nothing while timing, and can generate zones that cut across the piping
  (`--zoning cross`).

### Added

- TLS for the server (`--tls-cert`, `--tls-key`) and the client (`--tls`, `--ca-file`).
- A lock on the data directory: one server at a time.
- Log segments of bounded size, recovery with bounded memory, checkpoints triggered by logged
  bytes as well as by record count.
- Limits: request and response time, concurrent connections and work, the state all scenarios
  hold together, remembered event ids, the time of a model run, the size of the audit trail.
- `health` in `GET /v1/snapshot`; `SECURITY.md`.
- `plantflow query --token-file`, `--params-file` and the `PLANTFLOW_TOKEN` environment variable.
- Tests against an independent oracle at up to sixty times the default size, fuzz tests of the
  parser, the request bodies, the readings, the connection changes and of recovery from a
  damaged data directory, and the race detector on every test.

### Fixed

Defects found by review of 0.1.0 (each has a test now):

- Damage in the middle of the newest log segment was taken for a torn final write: the commits
  after it were dropped and the file truncated, without an error.
- Two processes could open the same data directory and lose each other's commits.
- A log segment could grow beyond what recovery was able to read.
- An id that was not valid text was written to the log as another id, so a restart renamed the
  asset or could not start.
- After a failed write the log went on although the file no longer matched what had been
  acknowledged.
- A commit was reported as failed when the automatic checkpoint after it failed.
- While a layout was being published the current version could not be read by its number, or
  was answered with an older topology.
- One reading stamped far ahead of the clock made every other sender's readings late, or had
  them refused.
- The memory of event ids grew without bound and was written into every checkpoint.
- A model run could be reported valid with heads that were wrong (stiff links next to a
  supply), and a correct run could be refused for reverse flow that was rounding noise.
- A reading whose value had the wrong JSON type was stored as an explicit "missing".
- An asset removed and added again in one batch inherited the readings of the removed one.
- An unauthenticated client could freeze the server with a few idle connections, or fill memory
  and disk through the audit trail.
- A server without tokens could be driven by a web page open in a browser on the same machine.
- The scenario limit could be passed by concurrent forks; listing scenarios waited for a running
  model; a scenario dropped during a model run still returned a result.
- The layout compiler could switch a layout for work that never read it, and switch back and
  forth between two layouts of equal merit; a negative number of expected repetitions made a
  slower layout look like a saving.
- The benchmark's published figures for the depth-first subtree scan at 10 and 100 thousand
  assets were warm-up effects, and its scenario figures described a tenth of the stated change.

## [0.1.0] - 2026-12-24

First version: the research MVP of the PlantFlowDB technical design, in Java.

- Topology of assets, links and zones by stable id, as immutable versions.
- Memory layouts: insertion, random, depth-first, breadth-first, reverse Cuthill-McKee, zone
  blocks, access weighted; CSR adjacency and block-wise structure-of-arrays state.
- Kernels: zone aggregates, connectivity over loops with direction and open state, subtree sums
  on verified trees.
- Versioned snapshots (topology version, data version, layout epoch), reader pins, atomic layout
  switch with catch-up, epoch reclamation.
- Ingest with deduplication, units, quality, watermark, late corrections; missing values are
  never replaced by zero.
- Exact incremental zone sums, verified against full recomputation.
- Write-ahead log and checkpoints by stable id; recovery from a torn tail or a damaged checkpoint.
- Virtual scenarios on copy-on-write state blocks; minimal and dense (lane tile) batch execution.
- Reference model (linear steady-state network) with conservative acceptance rules.
- Operation-footprint compiler: score, correctness check, measurement, adoption criteria.
- Query language, HTTP API with roles and an audit trail, command line, benchmark.
