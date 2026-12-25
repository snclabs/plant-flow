### tree, aligned zones, 10000 assets, 9999 links

64 zones (3 hot), 1000 zone and subtree queries and 200 searches per round, 3 rounds, block 512 assets, go1.27.5 linux/amd64, 20 processors.

Cells are p50 / p99 in microseconds over all rounds, then the lowest and highest per-round median in brackets.

| Layout | Build ms | Edge cut | Hot-zone blocks (est.) | AGG_ZONE scan | TRACE BFS | SUBTREE scan |
|---|---|---|---|---|---|---|
| random | 0.98 | 9538 | 60 | 0.18 / 0.21 (0.18-0.18) | 57.45 / 70.31 (57.19-57.96) | 0.18 / 0.31 (0.18-0.18) |
| dfs | 0.99 | 75 | 4 | 0.13 / 0.14 (0.13-0.13) | 42.25 / 46.49 (42.15-42.54) | 0.08 / 0.23 (0.08-0.08) |
| bfs | 1.0 | 9488 | 10 | 0.14 / 0.16 (0.14-0.14) | 40.53 / 45.62 (40.42-41.02) | 0.16 / 0.33 (0.16-0.16) |
| rcm | 0.98 | 9713 | 11 | 0.14 / 0.16 (0.14-0.14) | 41.08 / 45.78 (40.88-41.45) | 0.16 / 0.44 (0.16-0.16) |
| zone_blocks | 0.93 | 142 | 3 | 0.13 / 0.14 (0.13-0.14) | 42.71 / 45.53 (42.65-42.78) | 0.16 / 0.38 (0.16-0.16) |
| access_weighted | 0.43 | 158 | 3 | 0.13 / 0.13 (0.13-0.13) | 42.39 / 46.75 (42.31-42.56) | 0.16 / 0.3 (0.16-0.16) |

Event bursts of 100 readings (zone-block layout, in memory, no log): a commit that keeps every zone sum current by differences p50 52.89 us (p99 343.69); recomputing every zone sum by a scan p50 13.65 us; reading one zone sum through the query path p50 2.32 us. The incremental sums equalled the recomputation in every round.

Event bursts of 100 readings (zone-block layout, log forced to the device before each acknowledgement): a commit that keeps every zone sum current by differences p50 1774.36 us (p99 3065.33); recomputing every zone sum by a scan p50 42.37 us; reading one zone sum through the query path p50 16.87 us. The incremental sums equalled the recomputation in every round.

| Scenarios | Assets patched per scenario (% of equipment) | Minimal mode ms | Dense tile ms | Tile bytes | State bytes copied | Bytes if every scenario were a full copy |
|---|---|---|---|---|---|---|
| 1 | 64.0 (0.85%) | 0.01 | 0.01 | 4608 | 4608 | 296960 |
| 16 | 65.38 (0.87%) | 0.02 | 0.07 | 73728 | 92160 | 4751360 |
| 64 | 66.58 (0.89%) | 0.09 | 0.25 | 294912 | 364032 | 19005440 |
| 256 | 66.96 (0.89%) | 0.34 | 1.27 | 1179648 | 1502208 | 76021760 |

Reference model run: 4.32 ms, 51 iterations, status valid.

Peak resident memory of the process: 52708 kB.

Last-level-cache misses: unavailable (perf_event_open: permission denied (kernel.perf_event_paranoid is 4)).

### tree, cross zones, 10000 assets, 9999 links

64 zones (3 hot), 1000 zone and subtree queries and 200 searches per round, 3 rounds, block 512 assets, go1.27.5 linux/amd64, 20 processors.

Cells are p50 / p99 in microseconds over all rounds, then the lowest and highest per-round median in brackets.

| Layout | Build ms | Edge cut | Hot-zone blocks (est.) | AGG_ZONE scan | TRACE BFS | SUBTREE scan |
|---|---|---|---|---|---|---|
| random | 0.54 | 9538 | 60 | 0.26 / 0.28 (0.26-0.26) | 58.37 / 75.86 (58.24-58.64) | 0.18 / 0.31 (0.17-0.18) |
| dfs | 0.4 | 75 | 60 | 0.26 / 0.29 (0.26-0.26) | 41.15 / 44.78 (41.08-42.03) | 0.08 / 0.13 (0.08-0.08) |
| bfs | 0.7 | 9488 | 60 | 0.26 / 0.29 (0.26-0.26) | 40.6 / 47.84 (40.56-40.71) | 0.16 / 0.29 (0.16-0.16) |
| rcm | 0.42 | 9713 | 60 | 0.26 / 0.28 (0.26-0.26) | 40.66 / 45.29 (40.46-40.73) | 0.16 / 0.28 (0.16-0.16) |
| zone_blocks | 0.52 | 9509 | 3 | 0.23 / 0.25 (0.23-0.23) | 69.9 / 73.52 (69.86-70.03) | 0.18 / 0.3 (0.18-0.18) |
| access_weighted | 0.59 | 9485 | 3 | 0.23 / 0.25 (0.23-0.23) | 45.08 / 48.45 (44.86-45.17) | 0.18 / 0.38 (0.18-0.18) |

Event bursts of 100 readings (zone-block layout, in memory, no log): a commit that keeps every zone sum current by differences p50 53.66 us (p99 260.28); recomputing every zone sum by a scan p50 16.32 us; reading one zone sum through the query path p50 2.3 us. The incremental sums equalled the recomputation in every round.

Event bursts of 100 readings (zone-block layout, log forced to the device before each acknowledgement): a commit that keeps every zone sum current by differences p50 1960.16 us (p99 3384.43); recomputing every zone sum by a scan p50 101.4 us; reading one zone sum through the query path p50 18.83 us. The incremental sums equalled the recomputation in every round.

| Scenarios | Assets patched per scenario (% of equipment) | Minimal mode ms | Dense tile ms | Tile bytes | State bytes copied | Bytes if every scenario were a full copy |
|---|---|---|---|---|---|---|
| 1 | 75.0 (1.0%) | 0.01 | 0.01 | 9216 | 9216 | 296960 |
| 16 | 75.0 (1.0%) | 0.03 | 0.11 | 147456 | 115200 | 4751360 |
| 64 | 75.0 (1.0%) | 0.09 | 0.46 | 589824 | 414720 | 19005440 |
| 256 | 75.0 (1.0%) | 0.72 | 4.72 | 2359296 | 1516032 | 76021760 |

Reference model run: 7.17 ms, 51 iterations, status valid.

Peak resident memory of the process: 48644 kB.

Last-level-cache misses: unavailable (perf_event_open: permission denied (kernel.perf_event_paranoid is 4)).

### ring, aligned zones, 9993 assets, 9993 links

64 zones (3 hot), 1000 zone and subtree queries and 200 searches per round, 3 rounds, block 512 assets, go1.27.5 linux/amd64, 20 processors.

Cells are p50 / p99 in microseconds over all rounds, then the lowest and highest per-round median in brackets.

| Layout | Build ms | Edge cut | Hot-zone blocks (est.) | AGG_ZONE scan | TRACE BFS | SUBTREE scan |
|---|---|---|---|---|---|---|
| random | 0.46 | 9473 | 60 | 0.27 / 0.57 (0.26-0.52) | 78.23 / 103.82 (77.81-78.38) | not a tree |
| dfs | 0.31 | 4385 | 7 | 0.25 / 0.27 (0.25-0.25) | 64.85 / 71.11 (64.65-65.83) | not a tree |
| bfs | 0.3 | 273 | 3 | 0.23 / 0.28 (0.23-0.26) | 65.26 / 71.41 (65.2-65.46) | not a tree |
| rcm | 0.32 | 190 | 4 | 0.23 / 0.29 (0.23-0.26) | 46.46 / 53.6 (46.35-46.49) | not a tree |
| zone_blocks | 0.31 | 793 | 4 | 0.25 / 0.27 (0.25-0.25) | 64.7 / 70.97 (64.34-65.2) | not a tree |
| access_weighted | 0.36 | 747 | 3 | 0.24 / 0.26 (0.24-0.24) | 65.15 / 70.65 (64.9-65.55) | not a tree |

Event bursts of 100 readings (zone-block layout, in memory, no log): a commit that keeps every zone sum current by differences p50 48.4 us (p99 215.44); recomputing every zone sum by a scan p50 16.51 us; reading one zone sum through the query path p50 2.2 us. The incremental sums equalled the recomputation in every round.

Event bursts of 100 readings (zone-block layout, log forced to the device before each acknowledgement): a commit that keeps every zone sum current by differences p50 1877.48 us (p99 2294.24); recomputing every zone sum by a scan p50 82.36 us; reading one zone sum through the query path p50 19.09 us. The incremental sums equalled the recomputation in every round.

| Scenarios | Assets patched per scenario (% of equipment) | Minimal mode ms | Dense tile ms | Tile bytes | State bytes copied | Bytes if every scenario were a full copy |
|---|---|---|---|---|---|---|
| 1 | 87.0 (1.0%) | 0.01 | 0.01 | 4608 | 4608 | 296960 |
| 16 | 87.0 (1.0%) | 0.04 | 0.07 | 73728 | 87552 | 4751360 |
| 64 | 87.0 (1.0%) | 0.7 | 0.52 | 294912 | 387072 | 19005440 |
| 256 | 87.0 (1.0%) | 1.58 | 2.38 | 1179648 | 1516032 | 76021760 |

Reference model run: 103.46 ms, 1252 iterations, status valid.

Peak resident memory of the process: 49796 kB.

Last-level-cache misses: unavailable (perf_event_open: permission denied (kernel.perf_event_paranoid is 4)).

### ring, cross zones, 9993 assets, 9993 links

64 zones (3 hot), 1000 zone and subtree queries and 200 searches per round, 3 rounds, block 512 assets, go1.27.5 linux/amd64, 20 processors.

Cells are p50 / p99 in microseconds over all rounds, then the lowest and highest per-round median in brackets.

| Layout | Build ms | Edge cut | Hot-zone blocks (est.) | AGG_ZONE scan | TRACE BFS | SUBTREE scan |
|---|---|---|---|---|---|---|
| random | 0.39 | 9473 | 59 | 0.27 / 0.31 (0.26-0.28) | 78.75 / 93.26 (78.66-78.81) | not a tree |
| dfs | 0.3 | 4385 | 59 | 0.26 / 0.34 (0.26-0.26) | 64.96 / 69.88 (64.57-65.34) | not a tree |
| bfs | 0.29 | 273 | 30 | 0.24 / 0.26 (0.24-0.24) | 65.5 / 70.64 (65.15-65.8) | not a tree |
| rcm | 0.32 | 190 | 58 | 0.26 / 0.3 (0.26-0.26) | 46.83 / 51.42 (46.4-47.67) | not a tree |
| zone_blocks | 0.34 | 1853 | 4 | 0.24 / 0.27 (0.24-0.24) | 56.88 / 61.84 (56.5-57.23) | not a tree |
| access_weighted | 0.33 | 1915 | 3 | 0.24 / 0.25 (0.24-0.24) | 57.26 / 60.54 (57.0-57.43) | not a tree |

Event bursts of 100 readings (zone-block layout, in memory, no log): a commit that keeps every zone sum current by differences p50 52.17 us (p99 286.29); recomputing every zone sum by a scan p50 17.55 us; reading one zone sum through the query path p50 2.65 us. The incremental sums equalled the recomputation in every round.

Event bursts of 100 readings (zone-block layout, log forced to the device before each acknowledgement): a commit that keeps every zone sum current by differences p50 1923.74 us (p99 2722.7); recomputing every zone sum by a scan p50 80.87 us; reading one zone sum through the query path p50 18.83 us. The incremental sums equalled the recomputation in every round.

| Scenarios | Assets patched per scenario (% of equipment) | Minimal mode ms | Dense tile ms | Tile bytes | State bytes copied | Bytes if every scenario were a full copy |
|---|---|---|---|---|---|---|
| 1 | 87.0 (1.0%) | 0.01 | 0.01 | 4608 | 4608 | 296960 |
| 16 | 87.0 (1.0%) | 0.03 | 0.06 | 73728 | 92160 | 4751360 |
| 64 | 87.0 (1.0%) | 0.09 | 0.24 | 294912 | 382464 | 19005440 |
| 256 | 87.0 (1.0%) | 0.48 | 1.53 | 1179648 | 1497600 | 76021760 |

Reference model run: 99.23 ms, 1252 iterations, status valid.

Peak resident memory of the process: 50152 kB.

Last-level-cache misses: unavailable (perf_event_open: permission denied (kernel.perf_event_paranoid is 4)).

### mesh, aligned zones, 10001 assets, 19801 links

64 zones (3 hot), 1000 zone and subtree queries and 200 searches per round, 3 rounds, block 512 assets, go1.27.5 linux/amd64, 20 processors.

Cells are p50 / p99 in microseconds over all rounds, then the lowest and highest per-round median in brackets.

| Layout | Build ms | Edge cut | Hot-zone blocks (est.) | AGG_ZONE scan | TRACE BFS | SUBTREE scan |
|---|---|---|---|---|---|---|
| random | 0.79 | 18854 | 60 | 0.27 / 0.5 (0.27-0.28) | 198.2 / 205.9 (198.15-198.28) | not a tree |
| dfs | 0.79 | 4689 | 10 | 0.27 / 0.29 (0.27-0.27) | 180.33 / 188.14 (179.59-180.73) | not a tree |
| bfs | 0.84 | 2574 | 12 | 0.28 / 0.3 (0.28-0.28) | 92.66 / 107.0 (92.56-92.79) | not a tree |
| rcm | 0.81 | 2575 | 11 | 0.28 / 0.31 (0.28-0.28) | 78.35 / 86.8 (78.26-78.71) | not a tree |
| zone_blocks | 0.81 | 2429 | 4 | 0.25 / 0.28 (0.24-0.25) | 180.53 / 189.16 (180.26-180.96) | not a tree |
| access_weighted | 0.91 | 2283 | 3 | 0.25 / 0.26 (0.25-0.25) | 180.7 / 189.77 (180.13-181.61) | not a tree |

Event bursts of 100 readings (zone-block layout, in memory, no log): a commit that keeps every zone sum current by differences p50 58.82 us (p99 484.32); recomputing every zone sum by a scan p50 15.74 us; reading one zone sum through the query path p50 2.42 us. The incremental sums equalled the recomputation in every round.

Event bursts of 100 readings (zone-block layout, log forced to the device before each acknowledgement): a commit that keeps every zone sum current by differences p50 1673.67 us (p99 2589.41); recomputing every zone sum by a scan p50 46.82 us; reading one zone sum through the query path p50 11.09 us. The incremental sums equalled the recomputation in every round.

| Scenarios | Assets patched per scenario (% of equipment) | Minimal mode ms | Dense tile ms | Tile bytes | State bytes copied | Bytes if every scenario were a full copy |
|---|---|---|---|---|---|---|
| 1 | 100.0 (1.0%) | 0.01 | 0.01 | 4608 | 4608 | 296960 |
| 16 | 100.0 (1.0%) | 0.03 | 0.04 | 73728 | 82944 | 4751360 |
| 64 | 100.0 (1.0%) | 0.15 | 0.41 | 294912 | 359424 | 19005440 |
| 256 | 100.0 (1.0%) | 0.44 | 2.6 | 1179648 | 1474560 | 76021760 |

Reference model run: 62.73 ms, 568 iterations, status valid.

Peak resident memory of the process: 49460 kB.

Last-level-cache misses: unavailable (perf_event_open: permission denied (kernel.perf_event_paranoid is 4)).

### mesh, cross zones, 10001 assets, 19801 links

64 zones (3 hot), 1000 zone and subtree queries and 200 searches per round, 3 rounds, block 512 assets, go1.27.5 linux/amd64, 20 processors.

Cells are p50 / p99 in microseconds over all rounds, then the lowest and highest per-round median in brackets.

| Layout | Build ms | Edge cut | Hot-zone blocks (est.) | AGG_ZONE scan | TRACE BFS | SUBTREE scan |
|---|---|---|---|---|---|---|
| random | 1.6 | 18854 | 60 | 0.28 / 0.58 (0.28-0.28) | 197.01 / 213.44 (196.16-197.61) | not a tree |
| dfs | 1.15 | 4689 | 60 | 0.27 / 0.33 (0.27-0.27) | 179.15 / 191.41 (176.6-181.27) | not a tree |
| bfs | 0.87 | 2574 | 60 | 0.28 / 0.35 (0.28-0.28) | 78.5 / 88.26 (74.02-81.06) | not a tree |
| rcm | 0.99 | 2575 | 60 | 0.28 / 0.34 (0.28-0.28) | 75.92 / 86.27 (70.95-79.0) | not a tree |
| zone_blocks | 0.84 | 18868 | 3 | 0.24 / 0.26 (0.24-0.25) | 145.33 / 170.61 (142.04-146.81) | not a tree |
| access_weighted | 1.06 | 18561 | 3 | 0.25 / 0.26 (0.25-0.25) | 162.08 / 186.17 (160.53-163.78) | not a tree |

Event bursts of 100 readings (zone-block layout, in memory, no log): a commit that keeps every zone sum current by differences p50 52.05 us (p99 459.46); recomputing every zone sum by a scan p50 15.55 us; reading one zone sum through the query path p50 2.26 us. The incremental sums equalled the recomputation in every round.

Event bursts of 100 readings (zone-block layout, log forced to the device before each acknowledgement): a commit that keeps every zone sum current by differences p50 1907.05 us (p99 8249.59); recomputing every zone sum by a scan p50 45.95 us; reading one zone sum through the query path p50 19.17 us. The incremental sums equalled the recomputation in every round.

| Scenarios | Assets patched per scenario (% of equipment) | Minimal mode ms | Dense tile ms | Tile bytes | State bytes copied | Bytes if every scenario were a full copy |
|---|---|---|---|---|---|---|
| 1 | 100.0 (1.0%) | 0.01 | 0.01 | 4608 | 4608 | 296960 |
| 16 | 100.0 (1.0%) | 0.03 | 0.08 | 73728 | 96768 | 4751360 |
| 64 | 100.0 (1.0%) | 0.15 | 0.32 | 294912 | 405504 | 19005440 |
| 256 | 100.0 (1.0%) | 0.54 | 1.68 | 1179648 | 1571328 | 76021760 |

Reference model run: 57.73 ms, 568 iterations, status valid.

Peak resident memory of the process: 49632 kB.

Last-level-cache misses: unavailable (perf_event_open: permission denied (kernel.perf_event_paranoid is 4)).

### tree, aligned zones, 100000 assets, 99999 links

256 zones (13 hot), 1000 zone and subtree queries and 200 searches per round, 3 rounds, block 512 assets, go1.27.5 linux/amd64, 20 processors.

Cells are p50 / p99 in microseconds over all rounds, then the lowest and highest per-round median in brackets.

| Layout | Build ms | Edge cut | Hot-zone blocks (est.) | AGG_ZONE scan | TRACE BFS | SUBTREE scan |
|---|---|---|---|---|---|---|
| random | 8.65 | 99499 | 2126 | 0.94 / 5.24 (0.92-0.96) | 863.43 / 954.83 (863.15-863.83) | 3.26 / 14.62 (3.26-3.26) |
| dfs | 6.41 | 1388 | 25 | 0.47 / 1.83 (0.47-0.47) | 414.75 / 448.44 (413.75-416.24) | 0.3 / 1.24 (0.29-0.3) |
| bfs | 6.23 | 99488 | 70 | 0.52 / 1.93 (0.52-0.52) | 409.91 / 437.75 (407.68-417.13) | 2.19 / 3.28 (2.18-2.19) |
| rcm | 5.97 | 99554 | 67 | 0.5 / 1.93 (0.5-0.5) | 410.72 / 440.56 (410.5-411.11) | 2.18 / 5.26 (2.17-2.2) |
| zone_blocks | 5.08 | 1740 | 24 | 0.47 / 1.84 (0.47-0.47) | 431.25 / 498.29 (430.52-431.76) | 2.22 / 3.84 (2.22-2.22) |
| access_weighted | 5.13 | 1751 | 23 | 0.47 / 1.82 (0.47-0.47) | 429.54 / 502.71 (427.74-430.87) | 2.22 / 4.03 (2.22-2.22) |

Event bursts of 100 readings (zone-block layout, in memory, no log): a commit that keeps every zone sum current by differences p50 131.36 us (p99 404.47); recomputing every zone sum by a scan p50 147.63 us; reading one zone sum through the query path p50 2.97 us. The incremental sums equalled the recomputation in every round.

Event bursts of 100 readings (zone-block layout, log forced to the device before each acknowledgement): a commit that keeps every zone sum current by differences p50 1881.79 us (p99 2652.2); recomputing every zone sum by a scan p50 357.86 us; reading one zone sum through the query path p50 9.36 us. The incremental sums equalled the recomputation in every round.

| Scenarios | Assets patched per scenario (% of equipment) | Minimal mode ms | Dense tile ms | Tile bytes | State bytes copied | Bytes if every scenario were a full copy |
|---|---|---|---|---|---|---|
| 1 | 256.0 (0.34%) | 0.01 | 0.01 | 13824 | 4608 | 2910208 |
| 16 | 256.0 (0.34%) | 0.06 | 0.12 | 221184 | 115200 | 46563328 |
| 64 | 256.0 (0.34%) | 0.22 | 1.26 | 884736 | 506880 | 186253312 |
| 256 | 265.65 (0.35%) | 0.94 | 5.75 | 3538944 | 2041344 | 745013248 |

Reference model run: 79.01 ms, 87 iterations, status valid.

Peak resident memory of the process: 242120 kB.

Last-level-cache misses: unavailable (perf_event_open: permission denied (kernel.perf_event_paranoid is 4)).

### tree, cross zones, 100000 assets, 99999 links

256 zones (13 hot), 1000 zone and subtree queries and 200 searches per round, 3 rounds, block 512 assets, go1.27.5 linux/amd64, 20 processors.

Cells are p50 / p99 in microseconds over all rounds, then the lowest and highest per-round median in brackets.

| Layout | Build ms | Edge cut | Hot-zone blocks (est.) | AGG_ZONE scan | TRACE BFS | SUBTREE scan |
|---|---|---|---|---|---|---|
| random | 8.62 | 99499 | 2207 | 1.04 / 4.98 (1.01-1.06) | 871.43 / 930.16 (868.89-873.57) | 3.26 / 14.3 (3.25-3.26) |
| dfs | 6.34 | 1388 | 2537 | 1.04 / 5.3 (1.04-1.05) | 413.45 / 443.01 (413.27-413.87) | 0.3 / 1.07 (0.29-0.3) |
| bfs | 5.51 | 99488 | 2543 | 1.12 / 5.98 (1.09-1.15) | 407.37 / 435.88 (405.77-408.26) | 2.2 / 3.2 (2.18-2.27) |
| rcm | 5.5 | 99554 | 2541 | 1.11 / 4.69 (1.08-1.15) | 408.79 / 435.19 (407.16-412.78) | 2.21 / 3.38 (2.18-2.32) |
| zone_blocks | 6.63 | 99500 | 24 | 0.54 / 1.97 (0.54-0.54) | 686.38 / 795.57 (677.76-689.11) | 3.21 / 8.71 (3.2-3.21) |
| access_weighted | 6.53 | 99462 | 22 | 0.54 / 1.42 (0.54-0.54) | 664.4 / 747.02 (661.47-666.85) | 3.26 / 8.59 (3.25-3.27) |

Event bursts of 100 readings (zone-block layout, in memory, no log): a commit that keeps every zone sum current by differences p50 126.05 us (p99 349.91); recomputing every zone sum by a scan p50 321.47 us; reading one zone sum through the query path p50 3.13 us. The incremental sums equalled the recomputation in every round.

Event bursts of 100 readings (zone-block layout, log forced to the device before each acknowledgement): a commit that keeps every zone sum current by differences p50 1856.18 us (p99 2280.91); recomputing every zone sum by a scan p50 646.27 us; reading one zone sum through the query path p50 12.23 us. The incremental sums equalled the recomputation in every round.

| Scenarios | Assets patched per scenario (% of equipment) | Minimal mode ms | Dense tile ms | Tile bytes | State bytes copied | Bytes if every scenario were a full copy |
|---|---|---|---|---|---|---|
| 1 | 293.0 (0.39%) | 0.01 | 0.01 | 9216 | 4608 | 2910208 |
| 16 | 293.0 (0.39%) | 0.06 | 0.08 | 147456 | 105984 | 46563328 |
| 64 | 293.0 (0.39%) | 0.24 | 0.33 | 589824 | 516096 | 186253312 |
| 256 | 292.98 (0.39%) | 0.91 | 2.1 | 2359296 | 2115072 | 745013248 |

Reference model run: 87.27 ms, 87 iterations, status valid.

Peak resident memory of the process: 247156 kB.

Last-level-cache misses: unavailable (perf_event_open: permission denied (kernel.perf_event_paranoid is 4)).

### ring, aligned zones, 99993 assets, 99993 links

256 zones (13 hot), 1000 zone and subtree queries and 200 searches per round, 3 rounds, block 512 assets, go1.27.5 linux/amd64, 20 processors.

Cells are p50 / p99 in microseconds over all rounds, then the lowest and highest per-round median in brackets.

| Layout | Build ms | Edge cut | Hot-zone blocks (est.) | AGG_ZONE scan | TRACE BFS | SUBTREE scan |
|---|---|---|---|---|---|---|
| random | 6.41 | 99506 | 2191 | 1.05 / 5.06 (1.04-1.1) | 895.48 / 973.27 (892.5-896.38) | not a tree |
| dfs | 4.75 | 44027 | 32 | 0.59 / 1.74 (0.58-0.59) | 653.18 / 693.59 (649.77-656.65) | not a tree |
| bfs | 4.81 | 3145 | 31 | 0.58 / 1.49 (0.57-0.58) | 656.28 / 694.07 (652.53-666.08) | not a tree |
| rcm | 5.4 | 1931 | 29 | 0.56 / 1.61 (0.56-0.56) | 473.0 / 508.22 (469.11-479.22) | not a tree |
| zone_blocks | 4.21 | 17563 | 23 | 0.57 / 1.79 (0.57-0.58) | 654.56 / 687.06 (654.41-654.81) | not a tree |
| access_weighted | 3.9 | 17479 | 22 | 0.56 / 0.87 (0.56-0.57) | 654.91 / 691.73 (654.01-656.54) | not a tree |

Event bursts of 100 readings (zone-block layout, in memory, no log): a commit that keeps every zone sum current by differences p50 114.62 us (p99 276.75); recomputing every zone sum by a scan p50 252.61 us; reading one zone sum through the query path p50 3.08 us. The incremental sums equalled the recomputation in every round.

Event bursts of 100 readings (zone-block layout, log forced to the device before each acknowledgement): a commit that keeps every zone sum current by differences p50 1931.61 us (p99 3312.36); recomputing every zone sum by a scan p50 601.1 us; reading one zone sum through the query path p50 14.2 us. The incremental sums equalled the recomputation in every round.

| Scenarios | Assets patched per scenario (% of equipment) | Minimal mode ms | Dense tile ms | Tile bytes | State bytes copied | Bytes if every scenario were a full copy |
|---|---|---|---|---|---|---|
| 1 | 343.0 (0.39%) | 0.01 | 0.01 | 4608 | 9216 | 2910208 |
| 16 | 342.13 (0.39%) | 0.07 | 0.05 | 73728 | 138240 | 46563328 |
| 64 | 341.25 (0.39%) | 0.26 | 0.25 | 294912 | 497664 | 186253312 |
| 256 | 341.77 (0.39%) | 0.95 | 1.13 | 1179648 | 2018304 | 745013248 |

Reference model run: 10205.07 ms, 12495 iterations, status valid.

Peak resident memory of the process: 255028 kB.

Last-level-cache misses: unavailable (perf_event_open: permission denied (kernel.perf_event_paranoid is 4)).

### ring, cross zones, 99993 assets, 99993 links

256 zones (13 hot), 1000 zone and subtree queries and 200 searches per round, 3 rounds, block 512 assets, go1.27.5 linux/amd64, 20 processors.

Cells are p50 / p99 in microseconds over all rounds, then the lowest and highest per-round median in brackets.

| Layout | Build ms | Edge cut | Hot-zone blocks (est.) | AGG_ZONE scan | TRACE BFS | SUBTREE scan |
|---|---|---|---|---|---|---|
| random | 5.8 | 99506 | 2203 | 1.05 / 6.65 (1.03-1.09) | 917.03 / 1033.46 (914.17-918.76) | not a tree |
| dfs | 4.83 | 44027 | 1204 | 0.93 / 5.03 (0.93-0.93) | 652.62 / 696.46 (650.93-654.19) | not a tree |
| bfs | 4.55 | 3145 | 658 | 0.85 / 4.43 (0.83-0.87) | 654.77 / 691.64 (653.85-655.85) | not a tree |
| rcm | 4.96 | 1931 | 630 | 0.85 / 4.38 (0.84-0.85) | 471.32 / 500.21 (470.93-472.39) | not a tree |
| zone_blocks | 5.24 | 29891 | 24 | 0.57 / 1.86 (0.57-0.58) | 655.43 / 704.42 (651.69-657.94) | not a tree |
| access_weighted | 6.45 | 29763 | 22 | 0.57 / 1.07 (0.57-0.57) | 650.37 / 735.74 (647.92-653.2) | not a tree |

Event bursts of 100 readings (zone-block layout, in memory, no log): a commit that keeps every zone sum current by differences p50 113.53 us (p99 231.11); recomputing every zone sum by a scan p50 250.47 us; reading one zone sum through the query path p50 2.91 us. The incremental sums equalled the recomputation in every round.

Event bursts of 100 readings (zone-block layout, log forced to the device before each acknowledgement): a commit that keeps every zone sum current by differences p50 2156.09 us (p99 2557.16); recomputing every zone sum by a scan p50 656.96 us; reading one zone sum through the query path p50 15.57 us. The incremental sums equalled the recomputation in every round.

| Scenarios | Assets patched per scenario (% of equipment) | Minimal mode ms | Dense tile ms | Tile bytes | State bytes copied | Bytes if every scenario were a full copy |
|---|---|---|---|---|---|---|
| 1 | 343.0 (0.39%) | 0.01 | 0.01 | 9216 | 9216 | 2910208 |
| 16 | 341.69 (0.39%) | 0.07 | 0.07 | 147456 | 138240 | 46563328 |
| 64 | 341.58 (0.39%) | 0.24 | 0.32 | 589824 | 516096 | 186253312 |
| 256 | 341.74 (0.39%) | 0.93 | 2.18 | 2359296 | 2045952 | 745013248 |

Reference model run: 10069.27 ms, 12495 iterations, status valid.

Peak resident memory of the process: 258944 kB.

Last-level-cache misses: unavailable (perf_event_open: permission denied (kernel.perf_event_paranoid is 4)).

### mesh, aligned zones, 99857 assets, 199081 links

256 zones (13 hot), 1000 zone and subtree queries and 200 searches per round, 3 rounds, block 512 assets, go1.27.5 linux/amd64, 20 processors.

Cells are p50 / p99 in microseconds over all rounds, then the lowest and highest per-round median in brackets.

| Layout | Build ms | Edge cut | Hot-zone blocks (est.) | AGG_ZONE scan | TRACE BFS | SUBTREE scan |
|---|---|---|---|---|---|---|
| random | 14.52 | 198082 | 2222 | 1.16 / 6.49 (1.14-1.18) | 2644.52 / 2777.98 (2641.46-2647.73) | not a tree |
| dfs | 12.4 | 48732 | 85 | 0.67 / 2.52 (0.67-0.67) | 1928.24 / 2002.42 (1928.08-1929.23) | not a tree |
| bfs | 13.44 | 81959 | 254 | 0.76 / 3.62 (0.76-0.77) | 844.76 / 1015.53 (843.72-848.53) | not a tree |
| rcm | 12.9 | 81962 | 253 | 0.75 / 3.11 (0.74-0.75) | 849.75 / 994.79 (848.6-851.18) | not a tree |
| zone_blocks | 10.6 | 28978 | 20 | 0.58 / 1.29 (0.58-0.59) | 1943.2 / 2019.82 (1941.2-1945.62) | not a tree |
| access_weighted | 10.18 | 29035 | 22 | 0.59 / 0.93 (0.58-0.61) | 1944.07 / 2022.18 (1941.16-1945.98) | not a tree |

Event bursts of 100 readings (zone-block layout, in memory, no log): a commit that keeps every zone sum current by differences p50 124.18 us (p99 432.46); recomputing every zone sum by a scan p50 163.21 us; reading one zone sum through the query path p50 2.87 us. The incremental sums equalled the recomputation in every round.

Event bursts of 100 readings (zone-block layout, log forced to the device before each acknowledgement): a commit that keeps every zone sum current by differences p50 2025.79 us (p99 2758.72); recomputing every zone sum by a scan p50 383.3 us; reading one zone sum through the query path p50 9.07 us. The incremental sums equalled the recomputation in every round.

| Scenarios | Assets patched per scenario (% of equipment) | Minimal mode ms | Dense tile ms | Tile bytes | State bytes copied | Bytes if every scenario were a full copy |
|---|---|---|---|---|---|---|
| 1 | 400.0 (0.4%) | 0.01 | 0.01 | 9216 | 9216 | 2910208 |
| 16 | 391.25 (0.39%) | 0.08 | 0.08 | 147456 | 124416 | 46563328 |
| 64 | 392.53 (0.39%) | 0.26 | 0.33 | 589824 | 502272 | 186253312 |
| 256 | 390.29 (0.39%) | 1.04 | 2.18 | 2359296 | 2092032 | 745013248 |

Reference model run: 1727.32 ms, 1772 iterations, status valid.

Peak resident memory of the process: 355244 kB.

Last-level-cache misses: unavailable (perf_event_open: permission denied (kernel.perf_event_paranoid is 4)).

### mesh, cross zones, 99857 assets, 199081 links

256 zones (13 hot), 1000 zone and subtree queries and 200 searches per round, 3 rounds, block 512 assets, go1.27.5 linux/amd64, 20 processors.

Cells are p50 / p99 in microseconds over all rounds, then the lowest and highest per-round median in brackets.

| Layout | Build ms | Edge cut | Hot-zone blocks (est.) | AGG_ZONE scan | TRACE BFS | SUBTREE scan |
|---|---|---|---|---|---|---|
| random | 13.18 | 198082 | 2175 | 1.21 / 5.5 (1.19-1.23) | 2603.64 / 2781.09 (2600.27-2606.93) | not a tree |
| dfs | 11.35 | 48732 | 2391 | 1.18 / 5.48 (1.17-1.19) | 1925.94 / 2003.68 (1922.64-1928.87) | not a tree |
| bfs | 12.21 | 81959 | 2208 | 1.13 / 5.75 (1.11-1.14) | 841.7 / 1000.75 (841.41-843.05) | not a tree |
| rcm | 13.47 | 81962 | 2279 | 1.12 / 6.87 (1.11-1.13) | 848.08 / 996.5 (845.36-850.2) | not a tree |
| zone_blocks | 12.39 | 198916 | 23 | 0.6 / 1.43 (0.59-0.61) | 2140.07 / 2492.82 (2133.98-2147.33) | not a tree |
| access_weighted | 12.9 | 198827 | 22 | 0.6 / 0.9 (0.57-0.6) | 2106.22 / 2374.24 (2103.46-2108.45) | not a tree |

Event bursts of 100 readings (zone-block layout, in memory, no log): a commit that keeps every zone sum current by differences p50 126.88 us (p99 568.82); recomputing every zone sum by a scan p50 162.22 us; reading one zone sum through the query path p50 2.84 us. The incremental sums equalled the recomputation in every round.

Event bursts of 100 readings (zone-block layout, log forced to the device before each acknowledgement): a commit that keeps every zone sum current by differences p50 1830.45 us (p99 2635.5); recomputing every zone sum by a scan p50 388.94 us; reading one zone sum through the query path p50 9.5 us. The incremental sums equalled the recomputation in every round.

| Scenarios | Assets patched per scenario (% of equipment) | Minimal mode ms | Dense tile ms | Tile bytes | State bytes copied | Bytes if every scenario were a full copy |
|---|---|---|---|---|---|---|
| 1 | 390.0 (0.39%) | 0.01 | 0.01 | 9216 | 9216 | 2910208 |
| 16 | 390.06 (0.39%) | 0.09 | 0.08 | 147456 | 129024 | 46563328 |
| 64 | 390.06 (0.39%) | 0.27 | 0.33 | 589824 | 539136 | 186253312 |
| 256 | 390.06 (0.39%) | 1.02 | 2.12 | 2359296 | 2110464 | 745013248 |

Reference model run: 1737.06 ms, 1772 iterations, status valid.

Peak resident memory of the process: 335836 kB.

Last-level-cache misses: unavailable (perf_event_open: permission denied (kernel.perf_event_paranoid is 4)).

### tree, aligned zones, 1000000 assets, 999999 links

1024 zones (51 hot), 1000 zone and subtree queries and 200 searches per round, 3 rounds, block 512 assets, go1.27.5 linux/amd64, 20 processors.

Cells are p50 / p99 in microseconds over all rounds, then the lowest and highest per-round median in brackets.

| Layout | Build ms | Edge cut | Hot-zone blocks (est.) | AGG_ZONE scan | TRACE BFS | SUBTREE scan |
|---|---|---|---|---|---|---|
| random | 219.92 | 999498 | 36739 | 14.72 / 26.76 (14.55-15.09) | 18610.17 / 21242.31 (18060.42-18738.44) | 30.64 / 70.59 (30.21-30.91) |
| dfs | 97.84 | 15342 | 147 | 1.81 / 2.74 (1.81-1.81) | 4408.91 / 4770.65 (4367.08-4435.23) | 0.38 / 1.67 (0.36-0.41) |
| bfs | 92.36 | 999488 | 368 | 1.92 / 3.3 (1.92-1.92) | 4128.66 / 4315.77 (4111.16-4140.5) | 9.13 / 13.29 (9.11-9.14) |
| rcm | 98.35 | 999466 | 352 | 1.89 / 3.4 (1.89-1.9) | 4128.9 / 4342.83 (4122.75-4138.49) | 9.14 / 13.68 (9.11-9.23) |
| zone_blocks | 113.54 | 15644 | 142 | 1.81 / 2.82 (1.81-1.81) | 4705.2 / 5087.7 (4688.32-4721.13) | 9.48 / 15.81 (9.43-9.58) |
| access_weighted | 104.51 | 15820 | 146 | 1.81 / 2.61 (1.81-1.81) | 4713.55 / 5047.44 (4700.56-4719.49) | 9.42 / 13.85 (9.4-9.45) |

Event bursts of 100 readings (zone-block layout, in memory, no log): a commit that keeps every zone sum current by differences p50 302.2 us (p99 736.62); recomputing every zone sum by a scan p50 1476.96 us; reading one zone sum through the query path p50 4.31 us. The incremental sums equalled the recomputation in every round.

Event bursts of 100 readings (zone-block layout, log forced to the device before each acknowledgement): a commit that keeps every zone sum current by differences p50 2059.38 us (p99 2276.23); recomputing every zone sum by a scan p50 1573.58 us; reading one zone sum through the query path p50 7.45 us. The incremental sums equalled the recomputation in every round.

| Scenarios | Assets patched per scenario (% of equipment) | Minimal mode ms | Dense tile ms | Tile bytes | State bytes copied | Bytes if every scenario were a full copy |
|---|---|---|---|---|---|---|
| 1 | 256.0 (0.03%) | 0.01 | 0.02 | 18432 | 9216 | 29012992 |
| 16 | 832.0 (0.11%) | 0.18 | 0.17 | 294912 | 239616 | 464207872 |
| 64 | 796.0 (0.11%) | 0.62 | 0.68 | 1179648 | 912384 | 1856831488 |
| 256 | 739.0 (0.1%) | 2.28 | 5.23 | 4718592 | 3428352 | 7427325952 |

Reference model run: 742.48 ms, 87 iterations, status valid.

Peak resident memory of the process: 2580092 kB.

Last-level-cache misses: unavailable (perf_event_open: permission denied (kernel.perf_event_paranoid is 4)).

### tree, cross zones, 1000000 assets, 999999 links

1024 zones (51 hot), 1000 zone and subtree queries and 200 searches per round, 3 rounds, block 512 assets, go1.27.5 linux/amd64, 20 processors.

Cells are p50 / p99 in microseconds over all rounds, then the lowest and highest per-round median in brackets.

| Layout | Build ms | Edge cut | Hot-zone blocks (est.) | AGG_ZONE scan | TRACE BFS | SUBTREE scan |
|---|---|---|---|---|---|---|
| random | 190.54 | 999498 | 39180 | 10.95 / 30.86 (10.78-14.48) | 17469.32 / 19671.38 (17454.61-17507.97) | 29.37 / 70.14 (28.74-29.97) |
| dfs | 100.95 | 15342 | 43752 | 9.93 / 24.81 (9.81-10.12) | 4451.1 / 4656.25 (4426.53-4470.91) | 0.39 / 1.71 (0.39-0.4) |
| bfs | 100.87 | 999488 | 47764 | 6.36 / 17.73 (6.18-6.67) | 4090.67 / 4327.93 (4084.3-4097.01) | 9.29 / 12.96 (9.23-9.37) |
| rcm | 106.71 | 999466 | 47649 | 6.42 / 18.2 (6.22-6.76) | 4109.66 / 4362.15 (4109.56-4109.89) | 9.17 / 13.41 (9.13-9.24) |
| zone_blocks | 131.36 | 999026 | 147 | 3.38 / 4.68 (3.36-3.41) | 12958.83 / 13844.96 (12937.45-12982.35) | 23.98 / 53.95 (23.69-24.56) |
| access_weighted | 144.75 | 999025 | 148 | 3.33 / 4.39 (3.31-3.35) | 12994.48 / 14001.24 (12895.85-13045.08) | 23.59 / 49.54 (23.5-23.76) |

Event bursts of 100 readings (zone-block layout, in memory, no log): a commit that keeps every zone sum current by differences p50 323.78 us (p99 711.38); recomputing every zone sum by a scan p50 3657.4 us; reading one zone sum through the query path p50 4.54 us. The incremental sums equalled the recomputation in every round.

Event bursts of 100 readings (zone-block layout, log forced to the device before each acknowledgement): a commit that keeps every zone sum current by differences p50 2180.03 us (p99 11103.35); recomputing every zone sum by a scan p50 3786.22 us; reading one zone sum through the query path p50 7.97 us. The incremental sums equalled the recomputation in every round.

| Scenarios | Assets patched per scenario (% of equipment) | Minimal mode ms | Dense tile ms | Tile bytes | State bytes copied | Bytes if every scenario were a full copy |
|---|---|---|---|---|---|---|
| 1 | 733.0 (0.1%) | 0.02 | 0.03 | 13824 | 13824 | 29012992 |
| 16 | 732.5 (0.1%) | 0.13 | 0.13 | 221184 | 216576 | 464207872 |
| 64 | 732.5 (0.1%) | 0.49 | 0.55 | 884736 | 852480 | 1856831488 |
| 256 | 732.45 (0.1%) | 1.97 | 3.79 | 3538944 | 3442176 | 7427325952 |

Reference model run: 955.32 ms, 87 iterations, status valid.

Peak resident memory of the process: 2680700 kB.

Last-level-cache misses: unavailable (perf_event_open: permission denied (kernel.perf_event_paranoid is 4)).

### ring, aligned zones, 999993 assets, 999993 links

1024 zones (51 hot), 1000 zone and subtree queries and 200 searches per round, 3 rounds, block 512 assets, go1.27.5 linux/amd64, 20 processors.

Cells are p50 / p99 in microseconds over all rounds, then the lowest and highest per-round median in brackets.

| Layout | Build ms | Edge cut | Hot-zone blocks (est.) | AGG_ZONE scan | TRACE BFS | SUBTREE scan |
|---|---|---|---|---|---|---|
| random | 124.58 | 999492 | 39322 | 8.97 / 31.0 (8.86-10.33) | 18998.27 / 20945.16 (18961.92-19119.37) | not a tree |
| dfs | 99.84 | 441005 | 203 | 2.28 / 4.16 (2.27-2.3) | 6668.92 / 6847.19 (6665.14-6679.04) | not a tree |
| bfs | 89.53 | 31043 | 246 | 2.49 / 4.51 (2.48-2.51) | 6675.64 / 6941.44 (6670.61-6679.22) | not a tree |
| rcm | 93.48 | 18758 | 245 | 1.38 / 3.17 (1.37-1.53) | 4786.49 / 5006.15 (4776.39-4797.01) | not a tree |
| zone_blocks | 108.48 | 327585 | 146 | 2.27 / 4.0 (2.26-2.29) | 6774.29 / 6947.08 (6760.28-6785.83) | not a tree |
| access_weighted | 101.93 | 328409 | 148 | 2.28 / 3.62 (2.28-2.28) | 6779.08 / 6938.33 (6764.36-6796.76) | not a tree |

Event bursts of 100 readings (zone-block layout, in memory, no log): a commit that keeps every zone sum current by differences p50 302.78 us (p99 817.64); recomputing every zone sum by a scan p50 2714.29 us; reading one zone sum through the query path p50 4.51 us. The incremental sums equalled the recomputation in every round.

Event bursts of 100 readings (zone-block layout, log forced to the device before each acknowledgement): a commit that keeps every zone sum current by differences p50 1743.15 us (p99 2272.22); recomputing every zone sum by a scan p50 2764.27 us; reading one zone sum through the query path p50 7.63 us. The incremental sums equalled the recomputation in every round.

| Scenarios | Assets patched per scenario (% of equipment) | Minimal mode ms | Dense tile ms | Tile bytes | State bytes copied | Bytes if every scenario were a full copy |
|---|---|---|---|---|---|---|
| 1 | 854.0 (0.1%) | 0.01 | 0.02 | 13824 | 13824 | 29012992 |
| 16 | 854.0 (0.1%) | 0.16 | 0.17 | 221184 | 221184 | 464207872 |
| 64 | 854.33 (0.1%) | 0.53 | 0.68 | 884736 | 870912 | 1856831488 |
| 256 | 854.38 (0.1%) | 3.6 | 4.31 | 3538944 | 3419136 | 7427325952 |

Reference model run: 60363.4 ms, 6464 iterations, status invalid (not_converged, time_limit).

Peak resident memory of the process: 2490820 kB.

Last-level-cache misses: unavailable (perf_event_open: permission denied (kernel.perf_event_paranoid is 4)).

### ring, cross zones, 999993 assets, 999993 links

1024 zones (51 hot), 1000 zone and subtree queries and 200 searches per round, 3 rounds, block 512 assets, go1.27.5 linux/amd64, 20 processors.

Cells are p50 / p99 in microseconds over all rounds, then the lowest and highest per-round median in brackets.

| Layout | Build ms | Edge cut | Hot-zone blocks (est.) | AGG_ZONE scan | TRACE BFS | SUBTREE scan |
|---|---|---|---|---|---|---|
| random | 184.64 | 999492 | 39174 | 8.58 / 29.5 (8.51-8.64) | 19348.56 / 25232.85 (19231.06-19623.18) | not a tree |
| dfs | 128.14 | 441005 | 11727 | 4.79 / 14.35 (4.55-5.01) | 6729.53 / 7020.85 (6709.41-6746.74) | not a tree |
| bfs | 140.31 | 31043 | 6569 | 3.47 / 12.65 (3.27-3.76) | 6702.29 / 6958.93 (6690.91-6712.94) | not a tree |
| rcm | 131.66 | 18758 | 6494 | 3.52 / 11.88 (3.43-3.6) | 4820.43 / 5098.06 (4810.82-4847.02) | not a tree |
| zone_blocks | 132.29 | 451116 | 146 | 2.26 / 4.08 (2.24-2.29) | 12112.57 / 13927.97 (12024.9-12288.4) | not a tree |
| access_weighted | 161.96 | 450154 | 147 | 2.27 / 3.92 (2.24-2.29) | 12322.82 / 15227.51 (11993.43-13402.4) | not a tree |

Event bursts of 100 readings (zone-block layout, in memory, no log): a commit that keeps every zone sum current by differences p50 238.92 us (p99 383.67); recomputing every zone sum by a scan p50 2705.06 us; reading one zone sum through the query path p50 4.81 us. The incremental sums equalled the recomputation in every round.

Event bursts of 100 readings (zone-block layout, log forced to the device before each acknowledgement): a commit that keeps every zone sum current by differences p50 1960.63 us (p99 2331.99); recomputing every zone sum by a scan p50 2776.02 us; reading one zone sum through the query path p50 7.83 us. The incremental sums equalled the recomputation in every round.

| Scenarios | Assets patched per scenario (% of equipment) | Minimal mode ms | Dense tile ms | Tile bytes | State bytes copied | Bytes if every scenario were a full copy |
|---|---|---|---|---|---|---|
| 1 | 854.0 (0.1%) | 0.02 | 0.02 | 13824 | 13824 | 29012992 |
| 16 | 854.0 (0.1%) | 0.14 | 0.12 | 221184 | 221184 | 464207872 |
| 64 | 854.55 (0.1%) | 0.53 | 0.53 | 884736 | 847872 | 1856831488 |
| 256 | 854.41 (0.1%) | 2.04 | 3.67 | 3538944 | 3423744 | 7427325952 |

Reference model run: 60303.01 ms, 6848 iterations, status invalid (not_converged, time_limit).

Peak resident memory of the process: 2605092 kB.

Last-level-cache misses: unavailable (perf_event_open: permission denied (kernel.perf_event_paranoid is 4)).

### mesh, aligned zones, 1000001 assets, 1998001 links

1024 zones (51 hot), 1000 zone and subtree queries and 200 searches per round, 3 rounds, block 512 assets, go1.27.5 linux/amd64, 20 processors.

Cells are p50 / p99 in microseconds over all rounds, then the lowest and highest per-round median in brackets.

| Layout | Build ms | Edge cut | Hot-zone blocks (est.) | AGG_ZONE scan | TRACE BFS | SUBTREE scan |
|---|---|---|---|---|---|---|
| random | 243.57 | 1996936 | 39080 | 6.8 / 18.62 (6.6-7.28) | 53084.27 / 55680.47 (52992.24-53241.74) | not a tree |
| dfs | 225.32 | 499006 | 535 | 1.66 / 4.44 (1.62-1.71) | 20756.84 / 21196.91 (20740.87-20759.72) | not a tree |
| bfs | 236.75 | 1823724 | 3145 | 2.77 / 9.34 (2.65-3.05) | 11380.89 / 17250.29 (11336.62-11430.31) | not a tree |
| rcm | 216.58 | 1823748 | 3062 | 2.71 / 8.35 (2.68-2.75) | 11236.03 / 15819.66 (11145.49-11339.96) | not a tree |
| zone_blocks | 213.52 | 419310 | 151 | 1.49 / 2.59 (1.49-1.5) | 20961.7 / 21390.48 (20955.91-20977.9) | not a tree |
| access_weighted | 218.49 | 423229 | 148 | 1.46 / 2.31 (1.46-1.46) | 20965.69 / 21373.46 (20959.0-20967.41) | not a tree |

Event bursts of 100 readings (zone-block layout, in memory, no log): a commit that keeps every zone sum current by differences p50 169.33 us (p99 243.32); recomputing every zone sum by a scan p50 1625.57 us; reading one zone sum through the query path p50 3.92 us. The incremental sums equalled the recomputation in every round.

Event bursts of 100 readings (zone-block layout, log forced to the device before each acknowledgement): a commit that keeps every zone sum current by differences p50 1628.25 us (p99 3482.81); recomputing every zone sum by a scan p50 1689.26 us; reading one zone sum through the query path p50 7.64 us. The incremental sums equalled the recomputation in every round.

| Scenarios | Assets patched per scenario (% of equipment) | Minimal mode ms | Dense tile ms | Tile bytes | State bytes copied | Bytes if every scenario were a full copy |
|---|---|---|---|---|---|---|
| 1 | 1024.0 (0.1%) | 0.02 | 0.02 | 13824 | 13824 | 29012992 |
| 16 | 980.56 (0.1%) | 0.22 | 0.21 | 221184 | 207360 | 464207872 |
| 64 | 979.03 (0.1%) | 0.84 | 0.79 | 884736 | 857088 | 1856831488 |
| 256 | 978.27 (0.1%) | 3.53 | 6.0 | 3538944 | 3405312 | 7427325952 |

Reference model run: 56001.96 ms, 5171 iterations, status valid.

Peak resident memory of the process: 7015616 kB.

Last-level-cache misses: unavailable (perf_event_open: permission denied (kernel.perf_event_paranoid is 4)).

### mesh, cross zones, 1000001 assets, 1998001 links

1024 zones (51 hot), 1000 zone and subtree queries and 200 searches per round, 3 rounds, block 512 assets, go1.27.5 linux/amd64, 20 processors.

Cells are p50 / p99 in microseconds over all rounds, then the lowest and highest per-round median in brackets.

| Layout | Build ms | Edge cut | Hot-zone blocks (est.) | AGG_ZONE scan | TRACE BFS | SUBTREE scan |
|---|---|---|---|---|---|---|
| random | 247.86 | 1996936 | 39240 | 7.06 / 18.91 (6.44-7.64) | 52721.95 / 57120.36 (52242.21-53177.37) | not a tree |
| dfs | 233.87 | 499006 | 43662 | 6.98 / 18.65 (6.69-7.18) | 20775.34 / 21237.16 (20760.88-20783.97) | not a tree |
| bfs | 242.92 | 1823724 | 46095 | 6.8 / 18.7 (6.65-6.88) | 11099.66 / 16670.74 (11099.66-11133.47) | not a tree |
| rcm | 240.35 | 1823748 | 45468 | 6.71 / 18.96 (6.63-6.76) | 11225.34 / 16422.81 (11225.34-11238.14) | not a tree |
| zone_blocks | 233.68 | 1997978 | 147 | 1.46 / 2.66 (1.4-1.48) | 40643.78 / 46312.01 (40638.7-40679.45) | not a tree |
| access_weighted | 228.74 | 1997949 | 148 | 1.47 / 2.31 (1.42-1.47) | 39113.67 / 45138.92 (38921.02-39352.37) | not a tree |

Event bursts of 100 readings (zone-block layout, in memory, no log): a commit that keeps every zone sum current by differences p50 165.31 us (p99 206.85); recomputing every zone sum by a scan p50 1623.8 us; reading one zone sum through the query path p50 4.26 us. The incremental sums equalled the recomputation in every round.

Event bursts of 100 readings (zone-block layout, log forced to the device before each acknowledgement): a commit that keeps every zone sum current by differences p50 1769.32 us (p99 2413.45); recomputing every zone sum by a scan p50 1688.95 us; reading one zone sum through the query path p50 8.03 us. The incremental sums equalled the recomputation in every round.

| Scenarios | Assets patched per scenario (% of equipment) | Minimal mode ms | Dense tile ms | Tile bytes | State bytes copied | Bytes if every scenario were a full copy |
|---|---|---|---|---|---|---|
| 1 | 977.0 (0.1%) | 0.02 | 0.01 | 13824 | 13824 | 29012992 |
| 16 | 976.5 (0.1%) | 0.22 | 0.15 | 221184 | 207360 | 464207872 |
| 64 | 976.52 (0.1%) | 0.79 | 0.53 | 884736 | 843264 | 1856831488 |
| 256 | 976.57 (0.1%) | 2.94 | 3.92 | 3538944 | 3423744 | 7427325952 |

Reference model run: 54477.48 ms, 5171 iterations, status valid.

Peak resident memory of the process: 6996288 kB.

Last-level-cache misses: unavailable (perf_event_open: permission denied (kernel.perf_event_paranoid is 4)).

