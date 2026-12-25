# Verification

What was checked, how, and what was not. Everything here was run on one Linux x86-64 machine
with Go 1.27.5; macOS and Windows are covered by the CI workflow. Nothing was run against a real
plant, historian or solver.

## How the code came about

The design's plan names Java. A first version was written in Java (0.1.0). Five independent
reviews then read it line by line, one each for the engine, the log and recovery, the HTTP
interface and its security, the queries and the model, and the layouts and the benchmark, and
reproduced what they found with failing tests: about sixty defects, from a log that dropped
acknowledged commits without an error to a model run reported valid with wrong heads. All were
fixed in the Java code, each with a test.

The corrected Java code was then the specification for this Go implementation. Every package
was checked against it by running both on the same inputs:

| Package | Checked against the Java code |
|---|---|
| `solver` | 2,818 solves of 400 generated networks (stiff links, closed links, several supplies, warm starts, batches): iterations, residuals, imbalances and every head identical to the bit |
| `state` | 400,000 conversions and casts identical to the bit |
| `layout`, `kernel` | 9 networks under every policy and three block sizes: every order, every layout array, the tree index, every cost, every search, every sum and float aggregate (1,224 reference lines in `testdata`) |
| `wal` | The same writes give byte-identical directories; each side reads the other's; 21 kinds of damage give the same outcome, message and directory |
| `engine` | Directories written by the Java engine are read by Go and the reverse; 5 random histories of 90 steps (readings, connection changes, layout switches, checkpoints, restarts) give the same outcome for every event, the same versions, watermarks and state |
| `gen` | 113 generated networks and their demand identical (digests in `testdata`) |
| `pql` | 1.14 million texts parsed by both: the same statements or the same error, code and position, apart from a few keywords spelled with look-alike non-ASCII letters, which Java accepted by accident and Go refuses |
| `bench` | Every value that does not depend on time (checksums, sizes, block counts, solver results) equal for five configurations |

Reading the Java code closely enough to port it found more than ten further defects, which the
Go code does not have: among them an endless loop in the network generator for a tree with one
zone, a scenario that could be created on a closed database, a scenario dropped during a batch
that still appeared in its result, and a credential check that changed the credentials it
refused. The Java code
was removed once the Go code passed all of the above.

## How the tests are built

**An oracle.** `internal/testkit/oracle.go` is a second implementation of the database's
contract, written against the specification with maps and strings: no layouts, no blocks, no
indices, no code shared with the engine (a test checks its imports). It applies connection
changes, classifies readings (applied, correction, superseded, duplicate, rejected with reason),
and answers zone sums, reachability, connectivity and subtree sums by brute force. Tests run the
same operations on the engine and the oracle and compare every answer, including version
numbers and the outcome of every event.

**Seeded randomness.** Random tests use fixed seeds, so a failure repeats. Their size scales with
the environment variable `PLANTFLOW_SCALE`.

**Results must not depend on the layout.** Wherever a layout can be chosen, tests run all seven
policies and several block sizes and require identical answers.

**The race detector.** Every test also runs under `go test -race`, including the stress tests
that run readers, writers, connection changes, layout switches, scenarios and model runs at
once.

**Fuzzing.** Six fuzz targets feed arbitrary input to the query parser, the query executor, the
HTTP request bodies, the readings, the connection changes, and recovery from a data directory
with one byte flipped, a file cut or deleted. For recovery the property is: the database opens to
the state after some prefix of the acknowledged commits, or refuses to open; it never invents or
mixes data.

**The real program.** Tests build the binary and start it as a process: the server across a
restart under another layout with the real client, SIGTERM and SIGINT, two servers on one data
directory, TLS, and every usage error. `scripts/smoke.sh` does the same from the shell.

## What the tests cover

| Area | Package | What is asserted |
|---|---|---|
| Topology | `model` | Every operation and refusal code, atomic batches, a batch that changes nothing, ids that are not valid text, immutability, the checkpoint form; random batches against a plain model |
| State | `state` | Copy-on-write sharing down to the field array, block summaries, older versions unchanged, remapping, conversions |
| Layouts | `layout` | Each policy is a deterministic permutation; CSR arrays equal the links by id; tree intervals; non-trees refused with a reason; the cost formulas against brute force; a chain of one million assets |
| Kernels | `kernel` | Reachability with loops, directions and closed links; components; three ways to sum agree; float aggregates independent of storage order; Fenwick trees; a search that allocates nothing |
| Model | `solver` | Hand-solved chains, loops and two supplies; unsupplied demand; stiff links never called converged while a node is out of balance; iteration and time limits; batch equals single |
| Log | `wal` | The log cut at every byte; a flipped bit in every record (damage before an intact record is corruption, never a torn tail); one owner per directory; a failing device stops the log; segments of bounded size; damaged and unloadable checkpoints; the on-disk format byte for byte |
| Ingest | `engine` | The result contract; dedupe and its bound; units; every refusal reason; missing is never zero; late, superseded and future readings; random streams against the oracle event by event |
| Versions and layouts | `engine` | Retention and `AS OF`; pins and epoch reclamation under races; a layout built during commits catches up; the current version stays readable during a switch |
| Recovery | `engine` | Restart equals the oracle under another policy and block size; a crash at every commit and inside every commit; device failures; commits too large for one record; directories of the Java version |
| Scenarios and model runs | `engine` | Isolation; copied blocks only; the memory bound; every reason a run is invalid; races of solve, patch and drop; minimal, dense and scan agree with the oracle |
| Compiler | `engine` | Each criterion rejects on its own; the access log counts only work that reads the layout; no back-and-forth switching; searches scored by the links they cut |
| Whole engine | `engine` | Random histories of 250 steps of everything, against the oracle after every step |
| Query language | `pql` | Every statement form; about fifty malformed statements; generated and mutated text; the design document's script end to end |
| HTTP | `api` | Every route and role; error codes; bodies (size, type, wrong field types); the audit trail; open-mode origin and host checks; idle and slow connections; concurrency limits; TLS; panics |
| Program | `cmd/plantflow` | Every command and usage error; the server across restarts; signals; the second server; TLS; tokens from a file or the environment |

## Size of the suite

459 test functions and 6 fuzz targets, 26,901 lines of tests for 18,485 lines of code.
Statement coverage, measured over the whole module by the whole suite (`-coverpkg`), is 95.1%.
By package, by that package's own tests:

| Package | Coverage | Package | Coverage |
|---|---|---|---|
| `kernel`, `gen`, `demo` | 100% | `solver` | 96.6% |
| `pql` | 99.5% | `model` | 96.0% |
| `state` | 98.9% | `api` | 95.7% |
| `layout` | 98.7% | `engine` | 95.3% |
| `bench` | 89.0% | `cmd/plantflow` | 87.5% |
| `wal` | 86.8% (most of the rest handles file-system calls that fail, such as a short read or a failed rename, which needs a failing disk to reach) | | |

The suite runs in about a minute, and in about three minutes under the race detector. With
`PLANTFLOW_SCALE=20` the random histories against the oracle grow to 160 histories of 250 steps
and 240 random streams of readings; they pass in 15 seconds on 20 cores.

## Were the tests able to fail?

A passing suite proves little if it cannot fail. `scripts/mutation_check.py` puts one deliberate
fault at a time into a copy of the code and runs the whole suite against it. The 51 faults are
the defects the design or the code comments say must not happen: the 30 used for the Java
version, and 21 more for the rules added when the code was hardened. They are listed with the
test that caught each in [mutants.md](mutants.md).

The first run caught 49 of the 51. The two that survived pointed at real holes: no test had a
saving that was positive but smaller than the cost of a switch, and no test reached the window
in which a reader counts its pin while the same epoch is being reclaimed. Both tests were added,
and all 51 faults are caught since.

Fifty-one hand-picked faults are a spot check, not a measure of how much the tests would catch
in general.

## How to run it

```bash
go test ./...
```

```bash
PLANTFLOW_SCALE=5 go test ./internal/engine/
```

```bash
go test -race ./...
```

```bash
go test -run '^$' -fuzz '^FuzzRecovery$' -fuzztime 60s ./internal/engine/
```

```bash
sh scripts/smoke.sh
```

```bash
python3 scripts/mutation_check.py
```

## Not verified

- No run against a real historian, asset model, PLC, DCS or SCADA system, and no real plant
  topology.
- The model is a reference; no comparison with EPANET or a site model was made.
- No hardware cache-miss measurement: the operating system of the development machine refuses
  the counter, so that code path has run only with a simulated counter.
- The lock of the data directory on Windows, and the server's signal handling on Windows, have
  only run in CI.
- Sizes above one million assets were not run. One checkpoint is one JSON document and must stay
  below 2 GiB, which a network of about ten million assets would reach.
