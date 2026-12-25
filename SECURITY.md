# Security policy

## Reporting a vulnerability

Report vulnerabilities **privately**, through the repository's private vulnerability reporting:

1. Open <https://github.com/snclabs/plant-flow/security/advisories/new> (the repository's
   **Security** tab, then **Report a vulnerability**).
2. Describe the problem, the version (`plantflow version`), how the server was started, and the
   steps to reproduce it.

Do not open a public issue, pull request or discussion for a vulnerability, and do not include
tokens or plant data in a report. If private reporting is unavailable to you, open a public
issue that says only that you have a security report and asks for a private contact; give no
details there.

The maintainers aim to acknowledge a report within a few working days and to agree on a
disclosure date. A fix is released as a new version and described in the changelog. These are
intentions of a small research project, not a service-level agreement.

## Supported versions

Only the latest version receives fixes. No release has been published yet; until one is,
"latest" means the current `main` branch.

## What the server does to protect itself

- **Read-only towards the plant.** There is no route and no statement that sends anything to a
  PLC, DCS or SCADA system. It takes readings and connection changes in, and answers queries.
- **Authentication.** Bearer tokens of at least 16 characters; only their SHA-256 digests are
  kept in memory. The tokens file must be accessible to its owner only, or the server refuses to
  start. Running without tokens (`--insecure-no-auth`) is accepted on a loopback address only,
  and such a server refuses requests that a browser sent from another site or that name it by
  another host name.
- **Roles.** `reader` sees committed data only. Scenarios (somebody's unapproved plan) and model
  runs need `analyst`. Readings need `ingest`. Connection changes, layout changes, checkpoints
  and the audit trail need `admin`.
- **Input.** A request body must be declared as JSON and may be at most 8 MiB. A field of the
  wrong type is an error, never read as absent. Identifiers must be valid text without control
  characters.
- **Limits.** Time limits for reading a request and for writing a response, a limit on
  concurrent work (reads and writes counted apart), on scenarios and the state they hold
  together, on remembered event ids, on the time of a model run, and on the audit trail (size
  on disk, length of every text taken from a request).
- **Audit trail.** One line per request: time, caller, remote address, method, route, status and
  the statement kinds. No token, no parameter value, no query text.
- **Data directory.** One owner at a time (a lock file); created for its owner only. Damage in
  the log is reported and stops the start; it is never skipped silently. When the device fails
  in a way that leaves the log in an unknown state, the server stops accepting commits instead
  of acknowledging data it may not have.

## What it does not do

- **No encryption at rest and no replication.** Protect the data directory with the file
  system's own means and back it up.
- **TLS is optional.** Without `--tls-cert` and `--tls-key` the server speaks plain HTTP: keep it
  on loopback or put a TLS-terminating proxy in front of it. The server prints a warning when it
  listens on another address without TLS.
- **No per-user ownership of scenarios.** Every analyst can read and drop every scenario.
- **The model is a reference.** A valid model run is not evidence about a real plant; see the
  README.

## In scope

- Bypassing authentication, or acting above the role of a token.
- Reading a scenario or the audit trail without the role for it.
- A request, with or without a token, that makes the server crash, hang, or use memory, disk or
  CPU beyond the documented limits.
- Tokens, parameter values or query text reaching the audit trail, a log or an error message.
- An acknowledged commit that is lost, or a refused one that appears, without a device error.
- Any way to make the server send something to a control system.

## Out of scope

- A server started with `--insecure-no-auth` being used by another local user of the same
  machine. That is its documented behaviour; do not run it on a shared machine.
- Findings that need the `admin` role, access to the tokens file or to the data directory.
- Volumetric denial of service from the network.

## Hardening checklist

- [ ] Start with `--tokens`; never expose a server started with `--insecure-no-auth`.
- [ ] Keep the listener on loopback or a private network, or enable TLS (or a proxy that does).
- [ ] Give every client its own token with the lowest role that works, usually `reader`.
- [ ] Keep `admin` tokens out of application configuration.
- [ ] Give the server its own account; keep the tokens file and the data directory readable by
      that account only.
- [ ] Pass tokens to `plantflow query` through `PLANTFLOW_TOKEN` or `--token-file`, not on the
      command line.
- [ ] Back up the data directory (stop the server or take a checkpoint first).
- [ ] Watch `health` in `GET /v1/snapshot`: `acceptingCommits`, `logFailure`,
      `lastCheckpointError`, `lastIntegrityEvent`.
