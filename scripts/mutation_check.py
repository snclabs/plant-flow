#!/usr/bin/env python3
"""Mutation check: shows that the test suite can fail.

Each mutant is one deliberate fault: one text replacement in one source file, a defect that the
design or a code comment says must not happen. For every mutant the repository is copied to a
fresh temporary directory, the fault is put into the copy, and the whole suite is run there with
`go test -count=1 -json ./...`. A mutant is CAUGHT when at least one test fails, SURVIVED when
the suite passes, and DID NOT COMPILE when the build fails. A pattern that does not occur exactly
once is SKIPPED and counts as not applied.

Usage:
    python3 scripts/mutation_check.py [--list] [--build-only] [--markdown FILE] [index ...]

    index          run only these mutants (numbers as --list prints them); default all
    --list         print the mutants and exit
    --build-only   do not run the tests: in one temporary copy, apply each mutant in turn and run
                   `go build ./... && go vet ./...` (a quick check that the list is usable)
    --markdown F   write the result table to F

The `go` command is taken from PATH (for the offline toolchain, first run
`. ~/.local/share/splice-toolchain/env.sh`). The suite of one mutant may run for at most
PLANTFLOW_MUTATION_TIMEOUT seconds (default 900); a suite that is still running then is stopped
and the mutant counts as caught by the timeout.

Exit status: 0 when every mutant was applied and caught, 1 otherwise, 2 for a usage error.
Standard library only.
"""
import argparse
import json
import os
import shutil
import signal
import subprocess
import sys
import tempfile
import time

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
IGNORED = (".git", "dist", "data")


def m(name, path, old, new):
    return {"name": name, "file": "internal/" + path, "old": old, "new": new}


# Each entry: a short name, the file (under internal/), the exact old text (it must occur exactly
# once in that file), the new text. Entries 1 to 30 are the faults of the Java version
# (docs/mutants.md), in the same order; the rest cover rules added when the code was hardened.
MUTANTS = [
    # --- The faults of the Java version ---------------------------------------------------
    m("Reach ignores closed links", "kernel/kernel.go",
      "if !open[e] || dir[e]&dirMask == 0 {",
      "if dir[e]&dirMask == 0 {"),
    m("Reach ignores direction", "kernel/kernel.go",
      "if !open[e] || dir[e]&dirMask == 0 {",
      "if !open[e] || dir[e] == 0 {"),
    m("Zone increment drops the new value", "engine/ingest.go",
      "agg.Sum += c.fixed",
      "agg.Sum += 0"),
    m("Equal event time overwrites", "engine/ingest.go",
      "applies := a.time > last",
      "applies := a.time >= last"),
    m("Late readings are not marked", "engine/ingest.go",
      "q |= state.Late",
      "q |= 0"),
    m("No dedupe against earlier batches", "engine/ingest.go",
      "if _, dup := db.seen[a.id]; dup {",
      'if _, dup := db.seen["#"+a.id]; dup {'),
    m("Block summary keeps the old value", "state/plantstate.go",
      "b.demandSum -= b.demand[off]",
      "b.demandSum -= 0"),
    m("Log accepts a bad checksum", "wal/wal.go",
      "if crc32.Checksum(rec, castagnoli) != crc {",
      "if false && crc32.Checksum(rec, castagnoli) != crc {"),
    m("Scenario aggregate ignores patches", "engine/queries_scenario.go",
      "for p, patch := range sc.demandPatches {",
      "for p, patch := range map[int32]demandPatch{} {"),
    m("Results are never stale", "engine/queryresult.go",
      'r.put("stale", !token.SameData(latest))',
      'r.put("stale", false)'),
    m("An empty sum is reported as zero", "engine/queries.go",
      'if quality == "empty" {',
      'if quality == "none" {'),
    m("Missing demand is solved as zero", "engine/modelrunner.go",
      "if len(missing) > 0 {",
      "if len(missing) < 0 {"),
    m("Checkpoint forgets event times", "engine/checkpoint.go",
      "last[f][slot] = *when",
      "last[f][slot] = NoWatermark"),
    m("Model has the wrong sign of demand", "solver/solver.go",
      "s := -demand[i]",
      "s := demand[i]"),
    m("Bar converted with the wrong factor", "engine/units.go",
      "return value * 100.0",
      "return value * 1000.0"),
    m("Every caller has every role", "api/auth.go",
      "return ok\n\t}\n\treturn false\n}",
      "return ok\n\t}\n\treturn true\n}"),
    m("Compiler ignores the saving criterion", "engine/footprintcompiler.go",
      "if !(saving > cost) {",
      "if !(saving > 0) {"),
    m("State not moved by id on asset change", "engine/topology.go",
      "old = s.Topology.Slot(id)",
      "old = int32(slot)"),
    m("AS OF answers with the latest version", "engine/snapshots.go",
      "return found, nil",
      "return db.current.Load(), nil"),
    m("Dense tile mixes lanes", "engine/queries_scenario.go",
      "base := bi*b*k + lane",
      "base := bi * b * k"),
    m("Pins are never released", "engine/snapshots.go",
      "p.info.pins.Add(-1)",
      "p.info.pins.Add(0)"),
    m("Subtree index is not updated", "engine/ingest.go",
      "db.subtreeIndex.update(s, next, changes)",
      "db.subtreeIndex.update(s, next, nil)"),
    m("Checkpoint forgets seen event ids", "engine/checkpoint.go",
      "for id, t := range db.seen {",
      "for id, t := range map[string]int64{} {"),
    m("Layout catch-up skips tracked changes", "engine/ingest.go",
      "db.tracker.changes = append(db.tracker.changes, pl.changes...)",
      "db.tracker.changes = append(db.tracker.changes, pl.changes[:0]...)"),
    m("Depth-first order visits the largest neighbour first", "layout/orderings.go",
      "v := neighbor[c]",
      "v := neighbor[offset[u]+offset[u+1]-1-c]"),
    m("Reverse flow is not checked", "engine/modelrunner.go",
      "if len(reverse) > 0 {",
      "if len(reverse) < 0 {"),
    m("Unsupplied demand is accepted", "engine/modelrunner.go",
      "if len(res.Unsupplied) > 0 {",
      "if len(res.Unsupplied) < 0 {"),
    m("Zone change keeps old aggregates", "engine/topology.go",
      "if a.Structural() || a.ZonesChanged {\n\t\tzones = zoneDemand(l, st)",
      "if a.Structural() {\n\t\tzones = zoneDemand(l, st)"),
    m("Scenario patches reach the base state", "state/plantstate.go",
      "b.demand = slices.Clone(b.demand)",
      "b.demand = b.demand[:len(b.demand):len(b.demand)]"),
    m("Quality uncertain is reported complete", "kernel/kernel.go",
      "if unclean > 0 {",
      "if unclean < 0 {"),
    # --- Rules added when the code was hardened -------------------------------------------
    m("Damage followed by an intact record passes as a torn tail", "wal/wal.go",
      'return corrupt("damaged record at offset %d of %s is followed by an intact record at offset %d; '
      'this is not a torn final write", pos, name, pos+int64(q))',
      "break"),
    m("Data directory lock is shared", "wal/lock_unix.go",
      "syscall.LOCK_EX|syscall.LOCK_NB",
      "syscall.LOCK_SH|syscall.LOCK_NB"),
    m("Log keeps going after a failed sync", "wal/wal.go",
      '} else if synced {\n\t\t\tl.failed = "sync failed: " + err.Error()',
      '} else if synced {\n\t\t\t_ = "sync failed: " + err.Error()'),
    m("Newest event time not clamped to the arrival time", "engine/ingest.go",
      "maxT = max(maxT, min(a.time, now))",
      "maxT = max(maxT, a.time)"),
    m("Future-time bound taken in seconds, not milliseconds", "engine/ingest.go",
      "if e.EventTimeMillis > now+db.cfg.MaxFutureMillis {",
      "if e.EventTimeMillis > now+db.cfg.MaxFutureMillis*1000 {"),
    m("Remembered event ids are not capped", "engine/ingest.go",
      "for len(db.seen) > db.cfg.MaxDedupeIds && db.seenByTime.len() > 1 {",
      "for false && len(db.seen) > db.cfg.MaxDedupeIds && db.seenByTime.len() > 1 {"),
    m("Epoch reclaimed by check-then-act, not compare-and-swap", "engine/snapshots.go",
      "info.pins.CompareAndSwap(0, math.MinInt64/2)",
      "info.pins.Load() == 0 && info.pins.Load() > math.MinInt64/2"),
    m("Solver called converged on the residual alone", "solver/solver.go",
      "res.Converged = Balanced(p, head, demand, opt.VerifyTolerance)",
      "res.Converged = rel <= opt.Tolerance"),
    m("Reverse-flow noise ignores the node imbalances", "engine/modelrunner.go",
      "noise := math.Max(reverseFlowTolerance, res.SumImbalance)",
      "noise := reverseFlowTolerance"),
    m("Negative head is accepted", "engine/modelrunner.go",
      "if len(negative) > 0 {",
      "if len(negative) < 0 {"),
    m("A network without supply is not refused", "engine/modelrunner.go",
      "if !slices.Contains(problem.Fixed, true) {",
      "if len(problem.Fixed) == 0 {"),
    m("Access log counts work served from the zone sum", "engine/queries.go",
      "case metricDemand:\n\t\tq.db.accessLog.ServedWithoutScan()",
      "case metricDemand:\n\t\tq.db.accessLog.AggZone(zone)"),
    m("Compiler has no minimum gain", "engine/footprintcompiler.go",
      "MinGain:          0.05,",
      "MinGain:          0,"),
    m("A reader may read scenarios", "pql/statement.go",
      'st.HasScenario || st.Scenario != "" ||',
      "false ||"),
    m("Open mode takes cross-origin requests", "api/http.go",
      'r.Header["Origin"]',
      'r.Header["origin"]'),
    m("A body not declared as JSON is accepted", "api/http.go",
      'if media != "application/json" {',
      'if media != "application/json" && media != "text/plain" {'),
    m("Analyst does not imply reader", "api/auth.go",
      "if role == RoleReader {",
      "if role == RoleAnalyst {"),
    m("Audit trail keeps unauthenticated entries in memory", "api/audit.go",
      "a.unauthenticated++\n\t} else if len(a.ring) < auditRing {",
      "a.unauthenticated++\n\t}\n\tif len(a.ring) < auditRing {"),
    m("Scenario byte bound never refuses", "engine/queries_scenario.go",
      "if total > db.cfg.MaxScenarioBytes && bytes > sc.copiedBytes {",
      "if total > db.cfg.MaxScenarioBytes && bytes < sc.copiedBytes {"),
    m("A dropped scenario stays usable", "engine/queries_scenario.go",
      'return NotFound("UNKNOWN_SCENARIO", "scenario \'"+sc.Name+"\' was dropped")',
      "return nil"),
    m("A recreated asset inherits the old asset's state", "engine/topology.go",
      "removed[ops[i].ID] = true",
      "removed[ops[i].ID] = false"),
]


def module_path():
    with open(os.path.join(ROOT, "go.mod"), encoding="utf-8") as f:
        for line in f:
            if line.startswith("module "):
                return line.split()[1]
    raise SystemExit("mutation_check: no module line in go.mod")


def copy_repo():
    tmp = tempfile.mkdtemp(prefix="plantflow-mutant-")
    dest = os.path.join(tmp, "src")
    shutil.copytree(ROOT, dest, ignore=shutil.ignore_patterns(*IGNORED), symlinks=True)
    return tmp, dest


def apply(dest, mutant):
    """Applies a mutant to the copy at dest. Returns None, or the reason it was not applied."""
    path = os.path.join(dest, mutant["file"])
    try:
        with open(path, encoding="utf-8", newline="") as f:
            text = f.read()
    except OSError as e:
        return "SKIPPED (%s)" % e.strerror
    n = text.count(mutant["old"])
    if n != 1:
        return "SKIPPED (pattern found %d times)" % n
    with open(path, "w", encoding="utf-8", newline="") as f:
        f.write(text.replace(mutant["old"], mutant["new"]))
    return None


def run(cmd, cwd, timeout):
    """Runs cmd in its own process group. Returns (returncode or None on timeout, stdout, stderr)."""
    proc = subprocess.Popen(cmd, cwd=cwd, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                            start_new_session=True)
    try:
        out, err = proc.communicate(timeout=timeout)
        return proc.returncode, out, err
    except subprocess.TimeoutExpired:
        try:
            os.killpg(proc.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        out, err = proc.communicate()
        return None, out, err


def short(pkg):
    return pkg.rsplit("/", 1)[-1]


def parse_events(stdout):
    """Reads `go test -json` output. Returns (failed tests as [(pkg, test)], failed packages,
    packages whose build failed)."""
    failed, failed_pkgs, build_failed = [], [], set()
    seen = set()
    for raw in stdout.decode("utf-8", "replace").splitlines():
        raw = raw.strip()
        if not raw.startswith("{"):
            continue
        try:
            ev = json.loads(raw)
        except ValueError:
            continue
        action, pkg, test = ev.get("Action"), ev.get("Package", ""), ev.get("Test")
        if action == "build-fail":
            build_failed.add(ev.get("ImportPath", pkg))
        elif action == "fail" and test:
            # A failing subtest also fails its parent: count top-level tests only.
            name = test.split("/", 1)[0]
            if (pkg, name) not in seen:
                seen.add((pkg, name))
                failed.append((pkg, name))
        elif action == "fail":
            failed_pkgs.append(pkg)
            if ev.get("FailedBuild"):
                build_failed.add(pkg)
        elif action == "output" and any(s in ev.get("Output", "") for s in ("[build failed]", "[setup failed]")):
            build_failed.add(pkg)
    return failed, failed_pkgs, build_failed


def check(index, mutant, module, timeout):
    """Runs one mutant. Returns a result dict."""
    result = {"index": index, "mutant": mutant}
    tmp, dest = copy_repo()
    try:
        reason = apply(dest, mutant)
        if reason:
            result.update(kind="skipped", text=reason)
            return result
        started = time.monotonic()
        code, out, err = run(["go", "test", "-count=1", "-json", "./..."], dest, timeout)
        result["seconds"] = time.monotonic() - started
        failed, failed_pkgs, build_failed = parse_events(out)
        if code is None:
            result.update(kind="caught", count=len(failed),
                          example="timeout after %d s" % timeout)
            return result
        if build_failed or (code != 0 and not failed and not failed_pkgs):
            result.update(kind="nocompile", detail=(err.decode("utf-8", "replace").strip()
                                                     or ", ".join(sorted(build_failed)))[:2000])
            return result
        if failed:
            home = module + "/" + os.path.dirname(mutant["file"])
            local = [f for f in failed if f[0] == home]
            pkg, test = (local or failed)[0]
            result.update(kind="caught", count=len(failed), example="%s.%s" % (short(pkg), test))
            return result
        if failed_pkgs or code != 0:
            result.update(kind="caught", count=0,
                          example="package %s failed outside a test" % short((failed_pkgs or ["?"])[0]))
            return result
        result.update(kind="survived")
        return result
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


def line_of(r):
    nn = "%02d" % r["index"]
    name = r["mutant"]["name"]
    kind = r["kind"]
    if kind == "caught":
        if r["count"]:
            return "%s CAUGHT by %d tests (e.g. %s): %s" % (nn, r["count"], r["example"], name)
        return "%s CAUGHT (%s): %s" % (nn, r["example"], name)
    if kind == "survived":
        return "%s SURVIVED: %s" % (nn, name)
    if kind == "nocompile":
        return "%s DID NOT COMPILE: %s" % (nn, name)
    return "%s %s: %s" % (nn, r["text"], name)


def cell(r):
    kind = r["kind"]
    if kind == "caught":
        if r["count"]:
            return "%d: `%s`" % (r["count"], r["example"])
        return r["example"]
    if kind == "survived":
        return "**survived**"
    if kind == "nocompile":
        return "**did not compile**"
    return "**not applied** (%s)" % r["text"]


def write_markdown(path, results):
    lines = ["| # | Fault | File | Caught by |", "|---|---|---|---|"]
    for r in results:
        lines.append("| %d | %s | `%s` | %s |" % (
            r["index"], r["mutant"]["name"], r["mutant"]["file"][len("internal/"):], cell(r)))
    with open(path, "w", encoding="utf-8") as f:
        f.write("\n".join(lines) + "\n")


def build_only(selected, timeout):
    """Applies each mutant in turn to one copy and runs go build and go vet; restores the file
    after each. Returns the exit status."""
    tmp, dest = copy_repo()
    bad = 0
    try:
        for i in selected:
            mutant = MUTANTS[i - 1]
            path = os.path.join(dest, mutant["file"])
            with open(path, encoding="utf-8", newline="") as f:
                original = f.read()
            reason = apply(dest, mutant)
            if reason:
                print("%02d %s: %s" % (i, reason, mutant["name"]), flush=True)
                bad += 1
                continue
            try:
                problem = None
                for cmd in (["go", "build", "./..."], ["go", "vet", "./..."]):
                    code, out, err = run(cmd, dest, timeout)
                    if code != 0:
                        problem = "%s: %s" % (" ".join(cmd[:2]), "timeout" if code is None
                                              else (err or out).decode("utf-8", "replace").strip())
                        break
                if problem:
                    bad += 1
                    print("%02d FAILS %s: %s" % (i, problem, mutant["name"]), flush=True)
                else:
                    print("%02d applies once, builds and vets: %s" % (i, mutant["name"]), flush=True)
            finally:
                with open(path, "w", encoding="utf-8", newline="") as f:
                    f.write(original)
    finally:
        shutil.rmtree(tmp, ignore_errors=True)
    print("%d mutants, %d usable, %d not" % (len(selected), len(selected) - bad, bad))
    return 1 if bad else 0


def main():
    ap = argparse.ArgumentParser(description="Put one fault at a time into a copy of the code and run the tests.")
    ap.add_argument("indices", nargs="*", type=int, help="mutants to run (default: all)")
    ap.add_argument("--list", action="store_true", help="print the mutants and exit")
    ap.add_argument("--markdown", metavar="FILE", help="write the result table to FILE")
    ap.add_argument("--build-only", action="store_true",
                    help="apply each mutant and run go build and go vet instead of the tests")
    args = ap.parse_args()

    for i in args.indices:
        if not 1 <= i <= len(MUTANTS):
            ap.error("no mutant %d (there are %d)" % (i, len(MUTANTS)))
    selected = args.indices or list(range(1, len(MUTANTS) + 1))

    if args.list:
        for i in selected:
            mt = MUTANTS[i - 1]
            print("%02d %s  [%s]" % (i, mt["name"], mt["file"]))
        return 0

    try:
        timeout = int(os.environ.get("PLANTFLOW_MUTATION_TIMEOUT", "900"))
    except ValueError:
        ap.error("PLANTFLOW_MUTATION_TIMEOUT must be a whole number of seconds")
    if timeout < 1:
        ap.error("PLANTFLOW_MUTATION_TIMEOUT must be positive")
    if shutil.which("go") is None:
        print("mutation_check: go is not on PATH (run . ~/.local/share/splice-toolchain/env.sh first)",
              file=sys.stderr)
        return 2

    if args.build_only:
        return build_only(selected, timeout)

    module = module_path()
    results = []
    for i in selected:
        r = check(i, MUTANTS[i - 1], module, timeout)
        results.append(r)
        print(line_of(r), flush=True)
        if r["kind"] == "nocompile" and r.get("detail"):
            print("   " + r["detail"].replace("\n", "\n   "), flush=True)

    counts = {k: sum(1 for r in results if r["kind"] == k) for k in ("caught", "survived", "nocompile", "skipped")}
    print("\n%d mutants: %d caught, %d survived, %d did not compile, %d not applied" % (
        len(results), counts["caught"], counts["survived"], counts["nocompile"], counts["skipped"]))
    if args.markdown:
        write_markdown(args.markdown, results)
        print("table written to " + args.markdown)
    return 1 if counts["survived"] or counts["nocompile"] or counts["skipped"] else 0


if __name__ == "__main__":
    sys.exit(main())
