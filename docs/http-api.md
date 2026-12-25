# HTTP API and operation

PlantFlowDB runs as a read-only sidecar inside the plant network: it takes readings and
connection changes from a historian or an asset model, and answers analysis clients. It has no
route that writes to a control system.

## Starting

```bash
sh scripts/build.sh
```

```bash
dist/host/plantflow serve --data /var/lib/plantflow --port 7420 --tokens /etc/plantflow/tokens.json
```

| Option | Default | Meaning |
|---|---|---|
| `--data DIR` | in memory | Directory of the log, checkpoints and the audit trail. Created for its owner only. One server at a time may hold it |
| `--bind ADDR` | `127.0.0.1` | Address to listen on |
| `--port N` | `7420` | Port; `0` lets the system pick one. The first line printed names the port in use |
| `--tokens FILE` | | Credentials (below). Required unless `--insecure-no-auth` |
| `--insecure-no-auth` | off | No authentication; accepted only on a loopback address |
| `--tls-cert FILE`, `--tls-key FILE` | | Serve HTTPS (TLS 1.2 or later) with this certificate and key |
| `--policy NAME` | `dfs` | Layout policy after a start and after connection changes: `insertion`, `random`, `dfs`, `bfs`, `rcm`, `zone_blocks`, `access_weighted` |
| `--block-nodes N` | `512` | Assets per state block; a power of two |
| `--retention N` | `64` | Snapshots kept for `AS OF VERSION` |
| `--demo` | off | Load a small made-up model if the database is empty |

Without `--tls-cert` the server speaks plain HTTP: keep it on loopback, or put a TLS-terminating
proxy in front of it. It prints a warning when it listens on another address without TLS.

The server stops cleanly on SIGINT or SIGTERM: requests that are running may finish, then the
database is closed.

## Credentials and roles

```json
{"tokens": [
  {"name": "dashboard", "token": "at-least-16-characters", "roles": ["reader"]},
  {"name": "planning",  "sha256": "<64 hex digits: the digest of the token>", "roles": ["analyst"]},
  {"name": "historian", "token": "...", "roles": ["ingest"]},
  {"name": "operator",  "token": "...", "roles": ["admin"]}
]}
```

Clients send `Authorization: Bearer <token>`. Only SHA-256 digests are kept in memory.

The tokens file must be accessible to its owner only (`chmod 600`); the server refuses to start
otherwise. A token is at least 16 visible ASCII characters without spaces. Names are unique, 1
to 64 characters, and not `-` or `anonymous`.

| Role | May |
|---|---|
| `reader` | Query committed versions, `EXPLAIN`, `SHOW SNAPSHOT / VERSIONS / LAYOUT`, read snapshot, versions, layout, corrections |
| `analyst` | Everything a reader may, plus scenarios (`FORK`, `PATCH`, `SOLVE`, `COMPARE`, `DROP`, reading and listing them) and model runs on committed versions |
| `ingest` | Send readings |
| `admin` | Everything, including connection changes, layout switch and compilation, checkpoints, the audit trail |

Scenarios have no owner: every analyst can read and drop every scenario.

A server started with `--insecure-no-auth` treats every caller as an administrator. It therefore
refuses requests that carry an `Origin` header (a browser sent them from another site) and
requests whose `Host` is not `localhost`, `127.x.x.x` or `[::1]`.

## Routes

| Route | Role | Body | Answer |
|---|---|---|---|
| `GET /healthz` | none | | `{"status":"ok"}` |
| `POST /v1/query` | reader (analyst for scenario statements and model runs) | `{"q": "...", "params": {...}}` | `{"results": [...]}` |
| `POST /v1/events` | ingest | `{"events": [...]}` | Outcome per event, the new snapshot |
| `POST /v1/topology` | admin | `{"ops": [...]}` | The new topology version |
| `GET /v1/snapshot` | reader | | Versions, sizes, counters, health, recovery report |
| `GET /v1/versions` | reader | | Retained snapshots |
| `GET /v1/corrections` | reader | | Late readings applied as corrections |
| `GET /v1/layout` | reader | | Layout in use and the state of the layout epochs |
| `POST /v1/layout/switch` | admin | `{"policy": "rcm"}` | Whether the switch was published |
| `POST /v1/layout/compile` | admin | `{"apply": true}`, optionally `"expectedRepetitions"`, `"memoryLimitBytes"`, `"minGain"` | The compiler's report and decision |
| `POST /v1/checkpoint` | admin | | The log position covered |
| `GET /v1/audit` | admin | | The last 200 audit entries of authenticated callers, and counters |

Every answer is JSON, errors included: `{"error": {"code": "...", "message": "..."}}`.

- A body is sent with `Content-Type: application/json` and may be at most 8 MiB (`415`, `413`).
- A field of the wrong type is an error (`400 BAD_JSON`), never read as absent.
- Unknown routes answer `404 NOT_FOUND`, other methods `405` with an `Allow` header. `HEAD` works
  on every `GET` route.
- When more requests are computing than the server allows at once, a request waits up to 30
  seconds and is then answered `503 BUSY`. Reads and writes are counted apart, so queries cannot
  hold up readings.
- A client that sends its request too slowly is disconnected.

### Readings

```json
{"events": [
  {"eventId": "hist-000123", "assetId": "EQ-X", "field": "demand",
   "eventTime": 1798000000000, "value": 110, "unit": "L/min", "quality": "good"},
  {"eventId": "hist-000124", "assetId": "EQ-Y", "field": "demand",
   "eventTime": 1798000000000, "quality": "missing"}
]}
```

| Field | Unit stored | Units accepted | Range |
|---|---|---|---|
| `demand` | L/min | `L/min`, `m3/h`, `L/s` | 0 to 1,000,000 L/min |
| `pressure` | kPa | `kPa`, `Pa`, `bar`, `MPa`, `psi` | within 1e9 |
| `temperature` | degC | `degC`, `K`, `degF` | within 1e9 |
| `status` | code 0..255 | `code` or none | whole numbers |

A batch is one commit and one new data version (at most 100,000 events). Outcome per event:

| Outcome | Meaning |
|---|---|
| `applied` | The value is now current |
| `correction` | Applied, but it arrived after the watermark had passed its event time; the value is marked late and aggregates that hold it report `uncertain` |
| `superseded` | A reading of the same asset and field with the same or a newer event time is already stored; state unchanged |
| `duplicate` | The event id was seen before |
| `rejected:<reason>` | Not accepted: `unknown_asset`, `unknown_field`, `unknown_unit`, `missing_unit`, `missing_event_id`, `invalid_event_id`, `missing_event_time`, `event_time_in_future`, `too_old`, `unknown_quality`, `missing_value`, `value_with_missing_quality`, `invalid_value`, `negative_demand`, `invalid_status`, `out_of_range` |

Rules worth knowing:

- A reading replaces the stored one only if its event time is **newer**. A revised value for the
  same sample time must carry a later time.
- A reading without a value (quality `missing` or `bad`) marks the field as missing. A missing
  value is left out of aggregates and counted in `detail.missing`; it is never replaced by zero.
- A reading stamped more than 5 minutes ahead of the server's clock is refused
  (`event_time_in_future`): a sender whose clock runs ahead would otherwise have its later,
  correctly stamped readings dropped as superseded. A reading that is ahead by less is taken, but
  never moves the watermark past the server's clock, so it cannot make other senders' readings
  late.
- Event ids are remembered for 24 hours of event time, and at most one million of them. Readings
  older than the horizon are refused as `too_old`. When the bound on ids is reached the oldest
  are forgotten early (`stats.dedupeEvicted`); a resent reading is then answered `superseded`
  instead of `duplicate`, and still cannot be applied twice.

### Connection changes

```json
{"ops": [
  {"op": "add_asset", "id": "EQ-N", "kind": "equipment", "zone": "zone_A"},
  {"op": "add_link", "id": "A-N", "from": "BRANCH-A", "to": "EQ-N", "directed": true, "conductance": 10},
  {"op": "set_link_open", "id": "A-Y", "open": false}
]}
```

Operations: `add_asset`, `remove_asset`, `add_link`, `remove_link`, `set_link_open`,
`set_asset_zone`, `set_supply_head`, `set_link_conductance`. A batch is applied as a whole or not
at all, and becomes the next topology version. The data version does not change. A batch that
changes nothing in the end (a valve closed and opened again) is not a new version. An asset
removed and added again under the same id is a new asset: it starts without readings.

Ids are valid text of at most 128 characters without control characters.

## Durability and recovery

Every commit is appended to the log and forced to the device before it is acknowledged. A
checkpoint holds the whole committed state; a start reads the newest checkpoint it can load and
replays the log after it. The server writes a checkpoint every 5,000 commits or 256 MiB of
logged readings, and on request.

- A commit that was cut short by a crash is dropped; everything before it is recovered.
- A checkpoint that is damaged or cannot be loaded is set aside in favour of the previous one.
  Two usable ones are kept.
- Damage anywhere else stops the start with an error and changes nothing on disk. It is never
  skipped silently.
- If the device fails in a way that leaves the log in an unknown state (a failed sync, or a
  partial record that could not be removed), the server stops accepting commits and says so in
  `health`; a restart recovers from the log. A commit whose answer was an error at that moment
  may or may not be there after the restart.
- The log and the checkpoints name assets and links by id only. The layout policy, the block
  size and the layout epoch are not stored; a restart may choose any of them.
- A restart keeps the latest version and everything in the log after the last checkpoint. Older
  versions that were retained for `AS OF VERSION` before the restart are not kept beyond that.

`GET /v1/snapshot` reports what recovery found under `recovery`, and under `health`:

| Field | Meaning |
|---|---|
| `acceptingCommits` | False once the server has stopped taking commits |
| `stopped`, `logFailure` | Why, if it has |
| `lastCheckpointError` | The last automatic checkpoint failed (commits are not affected; the log grows until one succeeds) |
| `lastIntegrityEvent` | An incrementally kept sum differed from its recomputation; all sums and the subtree index were rebuilt |

Scenarios are not stored. They end with the process. All scenarios together may hold at most
1 GiB of state that differs from their base; a patch that would pass that is refused.

Limits of this version: one checkpoint is one JSON document and must stay below 2 GiB (in the
order of ten million assets); commits wait while a checkpoint is written.

## The audit trail

`audit.log` in the data directory holds one JSON line per request: time, caller name, remote
address, method, route, status, and for queries the statement kinds. It holds no token, no
parameter value and no query text; text taken from a request is cut to a fixed length. The file
is readable by its owner only and is rotated once to `audit.log.1` at 16 MiB.

Requests without a valid token are written to the file and counted, but `GET /v1/audit` shows
the entries of authenticated callers only, so that a flood of unauthenticated requests cannot
hide them.

## The command-line client

```bash
PLANTFLOW_TOKEN=... dist/host/plantflow query --addr 127.0.0.1:7420 "SELECT AGG_ZONE('zone_A','cooling_demand'); SHOW LAYOUT"
```

The token comes from `PLANTFLOW_TOKEN` or `--token-file FILE` (a token on the command line shows
in the process list). Parameters come from `--params-file FILE` or `--params JSON`. Use `--tls`
(and `--ca-file FILE` for a private certificate authority) for a server that serves HTTPS.
