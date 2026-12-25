# Query language

Statements end with `;`. Keywords are case-insensitive. Names are quoted with single quotes; a
quote inside a name is doubled. `--` starts a comment. `AS OF VERSION n` and `AT VERSION n` mean
the same, and `n` is a data version (`V<n>` in results). Without a version clause a statement
runs on the latest snapshot.

There is no statement that changes committed state or sends anything to the plant.

A request may hold at most 100 statements and 65,536 characters.

## Statements

```sql
-- Connectivity of the model (not a statement about flow or pressure)
TRACE CONNECTIONS FROM 'zone_A' AS OF VERSION 100;
TRACE CONNECTIONS FROM ASSET 'EQ-X' DIRECTION UPSTREAM;      -- ANY (default), UPSTREAM, DOWNSTREAM
TRACE CONNECTIONS FROM ZONE 'zone_A' IN SCENARIO 'plan_A';
SELECT CONNECTED('EQ-X', 'PCW-SUPPLY') AT VERSION 100;       -- ignores direction

-- Aggregates
SELECT AGG_ZONE('zone_A', 'cooling_demand') AT VERSION 100;
SELECT AGG_ZONE('zone_A', 'cooling_demand') IN SCENARIO 'plan_A';
SELECT AGG_ZONE('zone_A', 'cooling_demand') IN ALL SCENARIOS;
SELECT SUBTREE_SUM('BRANCH-A');                              -- verified trees only

-- Virtual scenarios; production state is never changed
FORK SCENARIO 'plan_A' FROM VERSION 100;                     -- or FROM LATEST
PATCH SCENARIO 'plan_A' SET virtual_demand = :approved_input;
PATCH SCENARIO 'plan_A' SET demand('EQ-X') = 110, link('A-Y') = CLOSED;
SOLVE SCENARIO 'plan_A' USING validated_model;
COMPARE SCENARIO 'plan_A' WITH BASE;                         -- or WITH SCENARIO 'plan_B'
DROP SCENARIO 'plan_A';

-- The model on a committed version
SOLVE LATEST USING validated_model;
SOLVE VERSION 100 USING 'linear-network-v1';                 -- a model name may be quoted

-- What an operation costs in the layout in use
EXPLAIN LOCALITY AGG_ZONE('zone_A', 'cooling_demand');
EXPLAIN LOCALITY SUBTREE_SUM('BRANCH-A');
EXPLAIN LOCALITY TRACE CONNECTIONS FROM 'zone_A';

SHOW SNAPSHOT; SHOW VERSIONS; SHOW SCENARIOS; SHOW LAYOUT;
```

`TRACE ... FROM 'x'` takes a zone if a zone has that name, otherwise an asset; if both exist the
statement must say `ZONE` or `ASSET`.

`SUBTREE_SUM` sums the tree that the links form, whatever their open state or direction: a
subtree below a closed valve is still summed, and the result says so
(`detail.scope: structural_tree_ignores_link_state`). `TRACE CONNECTIONS` honours both.

## Who may run what

Over HTTP a `reader` may run statements on committed versions: `TRACE`, `CONNECTED`, `AGG_ZONE`,
`SUBTREE_SUM`, `EXPLAIN`, and `SHOW SNAPSHOT / VERSIONS / LAYOUT`. Everything that touches a
scenario (creating, changing, reading, comparing, listing) and every model run needs `analyst`:
a scenario is somebody's plan before it is approved, and a model run costs seconds, not
microseconds.

## Metrics of AGG_ZONE

| Metric | Meaning | Unit |
|---|---|---|
| `cooling_demand` (also `demand`, `virtual_demand`) | Exact sum of demand | L/min |
| `avg_pressure`, `min_pressure`, `max_pressure` | Over usable pressure values | kPa |
| `avg_temperature`, `min_temperature`, `max_temperature` | Over usable temperature values | degC |
| `asset_count` | Members of the zone | assets |

## Parameters

A `:name` in `PATCH ... SET` is taken from the request's `params` object.

- `field = :name` expects an object of asset id to number: `{"approved_input": {"EQ-X": 110}}`.
- `field('asset') = :name` expects a number.

A virtual demand must lie between 0 and 1,000,000 L/min, and cannot be given to a supply (the
model gives a supply a head, not a demand).

## The result contract

Every result carries what it was computed from:

```json
{
  "op": "AGG_ZONE",
  "snapshot": "V100", "topology": "T12", "layout": "E18",
  "stale": false, "latest": "V100/T12",
  "value": 190, "unit": "L/min",
  "quality": "complete", "status": "valid",
  "inputs": "observed",
  "detail": {"members": 3, "usable": 3, "missing": 0, "uncertain": 0, "source": "zone_sum_cache"}
}
```

| Field | Values |
|---|---|
| `snapshot`, `topology`, `layout` | Data version, topology version, layout epoch |
| `stale` | True when newer data or topology has been committed than this result used. A newer layout epoch alone does not make a result stale: the data is the same |
| `quality` | `complete`; `uncertain` (a usable value is uncertain or arrived late); `partial` (a member has no usable value); `empty` (no member has one: `value` is `null`, never 0) |
| `status` | `valid` or `invalid`. An invalid model run must not be used for an operating decision |
| `inputs` | `observed` (committed readings), `virtual` (a scenario), `model` (output of the model) |
| `basis` | On model output: `observed` for a run on a committed version, `virtual` for a run on a scenario |
| `guarantee` | `model_connectivity_only` on connectivity results |

`AGG_ZONE ... IN ALL SCENARIOS` returns one entry per scenario, each with its own `snapshot`,
`topology`, `stale`, `missing` and `uncertain`, and `latest` for the whole result.

`COMPARE` lists the assets and virtual valves (`changedLinks`) that differ, and the demand of
every zone that differs. A `delta` is given only when both sides cover the same members; when a
member has no usable value on one side the delta is `null` and the quality is `partial`.

`EXPLAIN LOCALITY` marks every number as `estimated` or `measured_nanos`. It reports no
`llcMisses`: a query does not read hardware counters. (The benchmark can, where the operating
system allows it.)

## Model runs

`validated_model` resolves to the built-in reference model `linear-network-v1`. Its results carry
`modelValidation: reference_model_not_site_validated`. A valid run has quality `uncertain`
instead of `complete` when a demand reading it used was uncertain or late
(`detail.uncertainInputs`). A run is `invalid` with a `reason` when:

| Reason | Meaning |
|---|---|
| `missing_input` | Equipment has no usable demand value, or a reading of any asset was reported bad. Neither is assumed to draw nothing |
| `no_supply` | The network has no supply: there is nothing to solve |
| `unsupplied_demand` | Demand exists where no supply reaches over open links |
| `negative_head` | The supply cannot carry the demand: the linear model would need a head below zero somewhere |
| `reverse_flow` | The solution pushes flow against a directed link |
| `not_converged` | The iteration did not reach a solution whose mass balance holds at every node; `detail.stoppedBy` says why (`iteration_limit`, `time_limit`, `precision`, `breakdown`) |
| `mass_balance` | What the supplies deliver differs from what is drawn |

A model run is limited in time (60 seconds by default). A network with a link that is many
orders of magnitude stiffer than the others (a conductance ratio beyond about 1e8 next to a
supply) cannot be balanced in double precision and is reported as `not_converged`.

## Errors

Errors have a `code`: `SYNTAX_ERROR`, `UNKNOWN_ZONE`, `UNKNOWN_ASSET`, `UNKNOWN_LINK`,
`UNKNOWN_SCENARIO`, `UNKNOWN_METRIC`, `UNKNOWN_FIELD`, `UNKNOWN_MODEL`, `VERSION_NOT_RETAINED`,
`NOT_A_TREE`, `AMBIGUOUS_START`, `BAD_DIRECTION`, `BAD_START_KIND`, `BAD_PATCH`,
`BAD_PARAMETER`, `MISSING_PARAMETER`, `BAD_SCENARIO_NAME`, `SCENARIO_EXISTS`,
`TOO_MANY_SCENARIOS`, `DIFFERENT_BASE`, `MEMORY_LIMIT`, `UNSUPPORTED`, `QUERY_TOO_LONG`,
`TOO_MANY_STATEMENTS`.

A syntax error anywhere means nothing runs: the whole text is parsed first. A script that fails
while running stops at its first failing statement. Statements before it have taken effect (a
forked scenario stays); the response says how many completed.
