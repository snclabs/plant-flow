# From the design document to the code

This page follows the technical design (PlantFlowDB, 2026-12-24) section by section and says
where each statement is implemented, which test checks it, and where this version differs or
stops short. Paths are relative to `internal/`; a test named here is a Go test function in the
`_test.go` files of the same package.

The design's plan for the first weeks names Java. This implementation is in Go: the same
contiguous arrays (slices of `int32`, `int64`, `float64`), one static binary, and a race
detector and a fuzzer in the standard tooling. A first version in Java was written, reviewed
and corrected, and then ported; the Go code was checked against it value for value before the
Java code was removed (see [verification.md](verification.md)).

## 01 Use case: the connection network as first-class data

| Design | Implementation | Test |
|---|---|---|
| Supply, branches, zones of equipment, loops | `model/topology.go`: assets (supply, junction, equipment), links (direction, open state, conductance), zones | `model`: `TestBuildsAndIndexes`, `TestRandomChangesAgreeWithAPlainModel` |
| Real-time aggregation by zone, with sensor quality and recent changes | `engine/queries.go` (`AggZone`), `engine/ingest.go` | `engine`: `TestABatchIsOneNewVersionWithTheResultContract`, `TestRandomStreamsMatchTheOracleEventByEvent` |
| Logical connectivity now or at a point in time | `Queries.Trace`, `Queries.Connected`, `AS OF VERSION` | `kernel`: `TestReachMatchesTheOracleWithLoopsDirectionsAndClosedLinks`; `engine`: `TestTraceResolvesZonesAndAssetsAndRefusesAmbiguity` |
| Virtual comparison isolated from the real state | `engine/queries_scenario.go` (`Fork`, `Patch`, `Compare`) | `engine`: `scenario_test.go` |
| Read-only towards PLC, DCS, SCADA | No route or statement writes to the plant | `api`: `TestTheAPIOffersNoWayToWriteToThePlant` |

## 02 Operation-footprint compiler

| Design | Implementation | Test |
|---|---|---|
| Record which operation reads which data together | `engine/accesslog.go`, keyed by stable names. Only operations that read the layout are logged: a zone sum taken from the snapshot or a subtree sum taken from the index costs the same under any layout and is counted apart | `engine`: `TestQueriesFillTheAccessLogByStableName`, `TestWorkThatNeverReadsTheLayoutCannotMoveIt` |
| Footprint contract per operation | See the table below | |
| Score `J(P) = Σ w_ij·I[block(P_i) ≠ block(P_j)] + λC + μM` | `layout/cost.go`. For a scan the pairs are all pairs of members, counted as `(g² − Σ c_b²)/2` without enumerating them; for a search they are the links among the visited assets (`EdgeCutWithin`), because a search reads an asset together with its neighbours | `layout`: `TestCostFormulaMatchesAHandCount`, `TestSplitPairsEqualsBruteForceCount`, `TestTheLinkCutAmongSomeAssetsEqualsABruteForceCount` |
| Adopt only if `R × (t_old − t_new) > build + switch`, memory within the limit, p99 not worse, results verified | `engine/footprintcompiler.go`. In addition a candidate must be better by a margin (`minGain`, 5%) in score and in measured time, so that two layouts of nearly equal merit are not switched back and forth; `R` is the work logged since the previous compilation; the memory figure is the layout plus the state a switch holds in addition | `engine`: `TestEachAdoptionCriterionCanRejectOnItsOwn`, `TestTwoLayoutsOfNearlyEqualMeritAreNotSwitchedBackAndForth`, `TestTheExpectedRepetitionsAreTheWorkSinceThePreviousCompilation`, `TestTheMemoryCriterionCountsTheStateASwitchHoldsInAddition` |
| Benchmark, then atomic epoch switch | `FootprintCompiler.Compile`, `DB.PublishCandidate` | `engine`: `compiler_test.go`, `layoutswitch_test.go` |

Footprint contracts as implemented:

| Operation | Storage and access | What is returned |
|---|---|---|
| `SUBTREE_SUM` | Preorder interval of a verified tree; one contiguous range under the depth-first layout, block summaries for whole blocks, a Fenwick tree for the latest version | Exact sum of the additive field only; refused (`NOT_A_TREE`) when the graph has a loop, parallel links or two supplies in one component. The tree is the structure of the links whatever their open state; the result says so |
| `CONNECTED` / `TRACE CONNECTIONS` | Breadth-first search over CSR arrays with open flags and directions; loops allowed | Model connectivity, marked `guarantee: model_connectivity_only` |
| `AGG_ZONE` | Zone membership lists; the demand sum of every zone is carried in each snapshot and updated by differences | Aggregate of one data version, with members, usable, missing and uncertain counts |
| `SCENARIO_SOLVE` | Shared topology, copy-on-write state blocks, dense lane tiles for batches | Status valid or invalid, convergence, residual, the versions used, the model version |

## 03 Memory layout

| Design | Implementation | Test |
|---|---|---|
| Stable id separated from physical index | `model.Topology` (ids, slots) and `layout.Layout` (`Phys`, `Slot`) | `layout`: `layout_test.go` |
| CSR: `offset[n+1]`, `neighbor[2m]`, `edgeId[2m]` | `Layout.Offset`, `Neighbor`, `EdgeLink`, plus `EdgeDir`, all `[]int32` / `[]uint8` | `layout`: `TestEveryPolicyGivesAValidLayoutOfRandomNetworks` |
| SoA state: pressure, temperature, demand, status | `state/plantstate.go`, in blocks of `BlockNodes` assets | `state`: `plantstate_test.go` |
| Tree interval `[tin, tout)` with Fenwick point update and range sum | `layout.TreeIndex`, `kernel.Fenwick`, `engine/subtreeindex.go` | `layout`: `TestTreeIndexMatchesTheOracleUnderEveryLayout`; `kernel`: `TestFenwickMatchesPrefixSums` |
| General graphs keep loops, several supplies, direction, open conditions; no subtree sums on them | `layout.Build` records the reason instead of an index | `layout`: `TestLoopsParallelLinksAndTwoSuppliesAreNotAVerifiedTree` |
| Orderings: random, DFS, RCM, zone blocks, access weighted (and BFS, insertion) | `layout/orderings.go`; every traversal is iterative | `layout`: `layout_test.go`, `chain_test.go` (a chain of one million assets) |

Difference: "optional read-only projections for a solver with another order" are not built. The
solver reads the layout in use.

## 04 Versioned topology

| Design | Implementation | Test |
|---|---|---|
| `TopologyVersion`, `DataVersion`, `LayoutEpoch` | `engine/token.go` | every engine test |
| Readers pin an epoch; a new layout is built, catches up with tracked changes, and is published atomically; the old one is reclaimed after its last reader | `engine/snapshots.go` (`Pin`, `publish`, `reclaimEpochs`), `engine/layoutchange.go` | `engine`: `layoutswitch_test.go`, `TestTheCurrentVersionStaysReadableByItsNumberWhileALayoutIsPublished`, `TestPinsAndReclamationRaceWithoutAPinOnAReclaimedEpoch` |
| Sensor change: stable asset id, event id, event time, ingest time, value, unit, quality; dedupe by id | `engine/event.go`, `engine/ingest.go`, `engine/dedupe.go` | `engine`: `ingest_test.go`, `ingest_oracle_test.go` |
| Connection change raises the topology version and invalidates indices | `engine/topology.go` | `engine`: `topologycommit_test.go` |
| Late arrival and missing values: watermark, quality mark, revision; never zero for missing | `engine/ingest.go`, `state/quality.go`. The watermark never runs ahead of the server's clock, and readings stamped more than a tolerance ahead are refused | `engine`: `TestALateReadingBecomesACorrectionAndIsMarked`, `TestAMissingReadingIsNeverTurnedIntoZero`, `TestAReadingStampedAheadOfTheClockIsRefusedAndHarmsNobody` |
| Restart: checkpoint and log replay by stable id; no physical index in the log or the API | `wal/wal.go`, `engine/checkpoint.go`, `engine/replay.go` | `engine`: `recovery_test.go`, `recovery_oracle_test.go`, `durability_test.go`; `wal`: all |
| Derived result carries its token, time, status, model version; a sensor commit does not wait for a solver | `engine/solveoutcome.go`, `Queries.SolveVersion` | `engine`: `TestSensorCommitsDoNotWaitForARunningModelAndItsResultIsMarkedStale`, `TestConcurrentSolvesOfOneSnapshotRunTheModelOnce` |

Reading of the design: `VERSION n` in a query is the data version. A connection change does not
create a data version, so one data version can exist under two topology versions; `AS OF VERSION
n` answers with the latest topology that version was held under, and the result names both.

## 05 Change-set runtime

| Design | Implementation | Test |
|---|---|---|
| Change set between commits, dirty zones, update of the same version's aggregates | `engine/ingest.go` (`commitPlan`) | `engine`: `TestRandomStreamsMatchTheOracleEventByEvent` |
| Exact increments for additive aggregates | Demand is stored as whole thousandths in an `int64`, so an incremental sum equals a full recomputation bit for bit; one reading may be at most 1,000,000 L/min, so no sum can overflow; `Config.VerifyEvery` recomputes and compares, and on a mismatch rebuilds every sum and the subtree index | `Stats.IncrementalMismatch` is asserted to be 0 in every randomized test; `TestNoSumOfAcceptedReadingsCanOverflow` |
| Connectivity is rechecked on the changed graph, not derived from subtree sums | Component labels are computed per topology version, lazily | `kernel`, `engine`: `differential_test.go` |
| Hydraulic or thermal change: hand to a verified solver; accept a local solve only if residual and convergence pass | Warm start from the base solution with an iteration budget, accepted only if it meets the same criteria; otherwise the full solve | `engine`: `TestAModelRunSaysWhatItUsedAndWhetherItMayBeUsed`, `TestAScenarioHasTheSameStatusWhetherOrNotItsBaseWasSolvedBefore`; `solver`: all |
| Non-convergence, uncertainty: invalid or stale, kept apart from usable results | `engine/modelrunner.go`: `missing_input`, `no_supply`, `not_converged`, `mass_balance`, `negative_head`, `unsupplied_demand`, `reverse_flow`; a valid run on uncertain inputs has quality `uncertain` | `engine`: `modelregression_test.go` |

The acceptance rule of the solver is the mass balance, recomputed from the heads, at every node,
relative to the flow through that node. A small residual of the linear system alone is not
accepted: with a stiff link next to a supply the residual can be small while a node is litres
per minute out of balance (`solver`: `TestAStiffLinkNextToTheSupplyIsNeverCalledConvergedWhileANodeIsOutOfBalance`).

## 06 Scenario lanes

| Design | Implementation | Test |
|---|---|---|
| Share the base snapshot and keep only differences (copy-on-write blocks) | `PlantState.With` copies only the field arrays of touched blocks; `engine/scenario.go` | `engine`: `TestOnlyChangedBlocksAreCopied`; `state`: `TestANewVersionSharesWhatItDidNotChange` |
| Minimal mode | Base zone sum plus the differences of patched members | `engine`: `TestSparseDenseAndScanAgreeForManyScenarios` (and its oracle form) |
| Dense mode: node-block × field × lane tiles | `engine/queries_scenario.go` (`denseZoneDemand`); the batch solver `solver.SolveBatch` interleaves lanes the same way | same test; `solver`: `TestABatchGivesEachLaneWhatItWouldGetAlone` |
| Split a run that exceeds the memory bound | `Config.MaxTileBytes`; all scenarios together are bounded by `Config.MaxScenarioBytes` | `engine`: `TestATileLargerThanTheMemoryBoundIsSplitAndOneLaneTooLargeIsRefused`, `TestAllScenariosTogetherHoldABoundedAmountOfState` |

Difference: the batch solver exists and is tested, but `SOLVE SCENARIO` runs one scenario at a
time; there is no statement that solves all scenarios in one batch yet.

## 07 Service interface

The proposed grammar is implemented as written, with additions; see
[query-language.md](query-language.md) and [http-api.md](http-api.md). The result contract
(`snapshot`, `topology`, `layout`, `value`, `unit`, `quality`, `status`, plus `inputs`, `stale`,
`latest`) is produced by `engine/queryresult.go` and checked in `pql`:
`TestRunsTheDesignDocumentScriptEndToEnd`.

`EXPLAIN LOCALITY` reports `layout`, `blockReads` (estimated), `rebuildCost` (measured),
`cacheScope` and `stale`. The design's `llcMisses: measured_if_available` is implemented in the
benchmark, not in `EXPLAIN`: the benchmark tries to read the processor's last-level-cache miss
counter and reports `unavailable` with the reason when the operating system does not allow it.

Authentication, roles, limits and an audit trail are in `api/auth.go`, `api/audit.go`,
`api/http.go` (`api`: `http_test.go`, `http_limits_test.go`).

## 08 Differentiation and 09 Validation

The comparison A0 to A4 is the `bench` command (`bench/`). Results measured on the development
machine are in [bench/](bench/README.md). They are measurements of this implementation on one
host, not a claim about other systems.

Differences from the validation plan:

- The harness is the project's own, not JMH (the implementation is not on the JVM). It warms the
  code up first, times every layout in several rounds in rotated order, pools the samples, and
  reports p50, p95, p99, throughput and the spread between rounds.
- LLC misses are read only where the operating system permits; on the development machine it
  does not, so none are reported.
- The largest size run here is one million assets.

## What is not in this version

- A site-validated hydraulic or thermal model. The built-in model (`solver/solver.go`) is a
  linear steady-state reference; every result says `modelValidation:
  reference_model_not_site_validated`.
- Scenarios are kept in memory and end with the process. They have no owner.
- Time-series history of readings. Only the current value per asset and field, and the retained
  snapshots, are kept; retained versions older than the last checkpoint do not survive a restart.
- Replication and encryption at rest.
