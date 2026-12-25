# Faults put into the code to test the tests

`scripts/mutation_check.py` applies each fault alone to a copy of the sources and runs the whole
suite (`go test ./...`, without the race detector). "Caught by" is the number of failing tests
and one of them. Faults 1 to 30 are the ones used for the Java version; 31 to 51 cover the rules
added when the code was hardened. Paths are relative to `internal/`.

First run on 2026-12-25: 49 of 51 caught. Two survived, and both pointed at real holes in the
tests:

- **17**: every test of the saving criterion used zero expected repetitions, so a check of
  "saving > 0" passed them as well as "saving > cost". A case with a positive saving below the
  cost was added.
- **37**: the race between a reader counting its pin and the reclamation of the same epoch has a
  window a few instructions wide, which the stress tests never hit. A test seam now opens that
  window, and a test runs a layout switch inside it.

Both are caught since. Run `python3 scripts/mutation_check.py 17 37` to see it.

| # | Fault | File | Caught by |
|---|---|---|---|
| 1 | Reach ignores closed links | `kernel/kernel.go` | 25: `kernel.TestEveryKernelGivesTheSameAnswerUnderEveryLayoutAndBlockSize` |
| 2 | Reach ignores direction | `kernel/kernel.go` | 15: `kernel.TestEveryKernelGivesTheSameAnswerUnderEveryLayoutAndBlockSize` |
| 3 | Zone increment drops the new value | `engine/ingest.go` | 47: `engine.TestTheSubtreeIndexIsBuiltAnewWhenItDoesNotDescribeTheSnapshotBeforeACommit` |
| 4 | Equal event time overwrites | `engine/ingest.go` | 3: `engine.TestAnOlderReadingDoesNotOverwriteANewerOne` |
| 5 | Late readings are not marked | `engine/ingest.go` | 10: `engine.TestADataDirectoryWrittenByTheJavaVersionIsRead` |
| 6 | No dedupe against earlier batches | `engine/ingest.go` | 23: `engine.TestADataDirectoryWrittenByTheJavaVersionIsRead` |
| 7 | Block summary keeps the old value | `state/plantstate.go` | 4: `state.TestSummariesFollowQuality` |
| 8 | Log accepts a bad checksum | `wal/wal.go` | 4: `wal.TestDamageInTheMiddleOfTheLastSegmentStopsTheStartAndChangesNothing` |
| 9 | Scenario aggregate ignores patches | `engine/queries_scenario.go` | 25: `engine.TestLoopedNetworks` |
| 10 | Results are never stale | `engine/queryresult.go` | 4: `engine.TestQueriesOlderVersionsStayReadableUntilRetentionDropsThem` |
| 11 | An empty sum is reported as zero | `engine/queries.go` | 11: `engine.TestLoopedNetworks` |
| 12 | Missing demand is solved as zero | `engine/modelrunner.go` | 3: `engine.TestAJunctionWhoseDemandReadingWentBadIsAMissingInputNotZero` |
| 13 | Checkpoint forgets event times | `engine/checkpoint.go` | 5: `engine.TestADataDirectoryWrittenByTheJavaVersionIsRead` |
| 14 | Model has the wrong sign of demand | `solver/solver.go` | 38: `solver.TestAChainHasTheHeadsOhmsLawGives` |
| 15 | Bar converted with the wrong factor | `engine/units.go` | 4: `engine.TestUnitsOfEveryField` |
| 16 | Every caller has every role | `api/auth.go` | 12: `api.TestTokenFilesAreValidated` |
| 17 | Compiler ignores the saving criterion | `engine/footprintcompiler.go` | survived the first run; since then 1: `engine.TestEachAdoptionCriterionCanRejectOnItsOwn` |
| 18 | State not moved by id on asset change | `engine/topology.go` | 10: `engine.TestTheSubtreeIndexIsBuiltAnewWhenItDoesNotDescribeTheSnapshotBeforeACommit` |
| 19 | AS OF answers with the latest version | `engine/snapshots.go` | 10: `engine.TestQueriesFillTheAccessLogByStableName` |
| 20 | Dense tile mixes lanes | `engine/queries_scenario.go` | 13: `engine.TestVerifiedTrees` |
| 21 | Pins are never released | `engine/snapshots.go` | 13: `engine.TestEverythingAtOnceLeavesWholeSnapshotsAndALogThatSaysTheSame` |
| 22 | Subtree index is not updated | `engine/ingest.go` | 21: `engine.TestADataDirectoryWrittenByTheJavaVersionIsRead` |
| 23 | Checkpoint forgets seen event ids | `engine/checkpoint.go` | 6: `engine.TestTheSameHistoryGivesWhatTheJavaVersionGave` |
| 24 | Layout catch-up skips tracked changes | `engine/ingest.go` | 4: `engine.TestEverythingAtOnceLeavesWholeSnapshotsAndALogThatSaysTheSame` |
| 25 | Depth-first order visits the largest neighbour first | `layout/orderings.go` | 4: `layout.TestLayoutsEqualTheJavaReference` |
| 26 | Reverse flow is not checked | `engine/modelrunner.go` | 3: `engine.TestARealFlowAgainstADirectedLinkIsStillFound` |
| 27 | Unsupplied demand is accepted | `engine/modelrunner.go` | 4: `engine.TestAResultOfAnOlderRevisionIsNotKeptAsTheScenariosResult` |
| 28 | Zone change keeps old aggregates | `engine/topology.go` | 14: `engine.TestADataDirectoryWrittenByTheJavaVersionIsRead` |
| 29 | Scenario patches reach the base state | `state/plantstate.go` | 70: `state.TestANewVersionSharesWhatItDidNotChange` |
| 30 | Quality uncertain is reported complete | `kernel/kernel.go` | 10: `kernel.TestQualityOfAnAggregateIsNeverSilentlyComplete` |
| 31 | Damage followed by an intact record passes as a torn tail | `wal/wal.go` | 2: `wal.TestDamageInTheMiddleOfTheLastSegmentStopsTheStartAndChangesNothing` |
| 32 | Data directory lock is shared | `wal/lock_unix.go` | 2: `wal.TestADataDirectoryHasOneOwnerAtATime` |
| 33 | Log keeps going after a failed sync | `wal/wal.go` | 2: `wal.TestWhenTheLogCannotBeTrustedItStopsInsteadOfDriftingFromMemory` |
| 34 | Newest event time not clamped to the arrival time | `engine/ingest.go` | 5: `engine.TestRandomStreamsMatchTheOracleEventByEvent` |
| 35 | Future-time bound taken in seconds, not milliseconds | `engine/ingest.go` | 6: `engine.TestRandomStreamsMatchTheOracleEventByEvent` |
| 36 | Remembered event ids are not capped | `engine/ingest.go` | 4: `engine.TestTheCapOnRememberedIdsNeverForgetsTheNewestMinute` |
| 37 | Epoch reclaimed by check-then-act, not compare-and-swap | `engine/snapshots.go` | survived the first run; since then 1: `engine.TestAPinRacingTheReclamationOfItsEpochLooksAgain` |
| 38 | Solver called converged on the residual alone | `solver/solver.go` | 3: `solver.TestABatchGivesEveryLaneWhatASingleRunWouldAlsoWithStiffLinks` |
| 39 | Reverse-flow noise ignores the node imbalances | `engine/modelrunner.go` | 2: `engine.TestATreeFedDownstreamOnlyHasNoReverseFlowWhateverTheSolverRoundsTo` |
| 40 | Negative head is accepted | `engine/modelrunner.go` | 3: `engine.TestAValidRunReportsTheHeadsOfTheNetwork` |
| 41 | A network without supply is not refused | `engine/modelrunner.go` | 1: `engine.TestANetworkWithoutAnySupplyIsNotAValidRun` |
| 42 | Access log counts work served from the zone sum | `engine/queries.go` | 2: `engine.TestQueriesFillTheAccessLogByStableName` |
| 43 | Compiler has no minimum gain | `engine/footprintcompiler.go` | 2: `engine.TestEachAdoptionCriterionCanRejectOnItsOwn` |
| 44 | A reader may read scenarios | `pql/statement.go` | 11: `pql.TestAnEmptyNameIsANameAndNotADefault` |
| 45 | Open mode takes cross-origin requests | `api/http.go` | 1: `api.TestAServerWithoutTokensTakesNoRequestABrowserSentFromAnotherSite` |
| 46 | A body not declared as JSON is accepted | `api/http.go` | 4: `api.TestABodyMustBeDeclaredAsJSON` |
| 47 | Analyst does not imply reader | `api/auth.go` | 13: `api.TestRolesImplyOtherRoles` |
| 48 | Audit trail keeps unauthenticated entries in memory | `api/audit.go` | 6: `api.TestEveryRequestIsAuditedWithoutValuesOrTokens` |
| 49 | Scenario byte bound never refuses | `engine/queries_scenario.go` | 1: `engine.TestAllScenariosTogetherHoldABoundedAmountOfState` |
| 50 | A dropped scenario stays usable | `engine/queries_scenario.go` | 1: `engine.TestAStatementThatRacedWithADropDoesNotAnswerForAScenarioThatIsGone` |
| 51 | A recreated asset inherits the old asset's state | `engine/topology.go` | 5: `engine.TestADataDirectoryWrittenByTheJavaVersionIsRead` |
