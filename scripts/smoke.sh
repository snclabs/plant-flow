#!/bin/sh
# Starts the real server from dist/host/plantflow on a port the system picks, with a fresh data
# directory, exercises it over HTTP with every role, restarts it under another layout and checks
# that committed data survived. Needs: go (to build), python3.
set -eu
ROOT=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
sh "$ROOT/scripts/build.sh" >/dev/null
BIN=$ROOT/dist/host/plantflow
command -v python3 >/dev/null 2>&1 || { echo "smoke.sh: python3 is required" >&2; exit 2; }
WORK=$(mktemp -d "${TMPDIR:-/tmp}/plantflow-smoke.XXXXXX")
PID=''
cleanup() {
	[ -n "$PID" ] && kill "$PID" 2>/dev/null && wait "$PID" 2>/dev/null || true
	rm -rf "$WORK"
}
trap cleanup EXIT
trap 'exit 130' INT TERM
# A tokens file must be readable by its owner only; the server refuses any other.
( umask 077
python3 - "$WORK/tokens.json" <<'PY'
import json, secrets, sys
tokens = {r: secrets.token_urlsafe(24) for r in ("reader", "analyst", "ingest", "admin")}
json.dump({"tokens": [{"name": r, "token": t, "roles": [r]} for r, t in tokens.items()]}, open(sys.argv[1], "w"))
json.dump(tokens, open(sys.argv[1] + ".plain", "w"))
PY
)
PORT=''
start() {
	# Port 0: the system picks a free one, and the server says which in its first line.
	"$BIN" serve --data "$WORK/data" --port 0 --tokens "$WORK/tokens.json" --demo --policy "$1" >"$WORK/server.log" 2>&1 &
	PID=$!
	i=0
	while :; do
		PORT=$(sed -n 's/.* listening on 127\.0\.0\.1:\([0-9][0-9]*\).*/\1/p' "$WORK/server.log" | head -1)
		[ -n "$PORT" ] && break
		i=$((i + 1))
		if [ "$i" -ge 100 ] || ! kill -0 "$PID" 2>/dev/null; then
			echo "smoke.sh: the server did not start" >&2
			cat "$WORK/server.log" >&2
			exit 1
		fi
		sleep 0.1
	done
}
stop() {
	# SIGTERM asks the server to close its listener, the database and the audit trail; a server
	# that did so ends with status 0.
	kill "$PID"
	status=0
	wait "$PID" 2>/dev/null || status=$?
	PID=''
	if [ "$status" -ne 0 ]; then
		echo "FAIL      the server ended with status $status after SIGTERM, not 0" >&2
		cat "$WORK/server.log" >&2
		exit 1
	fi
}
start dfs
python3 "$ROOT/scripts/smoke_check.py" "$PORT" "$WORK/tokens.json.plain" first
stop
start zone_blocks
python3 "$ROOT/scripts/smoke_check.py" "$PORT" "$WORK/tokens.json.plain" second
stop
# The same data directory cannot be served twice at once.
start dfs
if "$BIN" serve --data "$WORK/data" --port 0 --tokens "$WORK/tokens.json" >"$WORK/second.log" 2>&1; then
	echo "FAIL      a second server opened the same data directory" >&2
	exit 1
fi
grep -q "in use" "$WORK/second.log" || { echo "FAIL      the second server did not say the directory is in use" >&2; cat "$WORK/second.log" >&2; exit 1; }
echo "ok        a second server on the same data directory is refused"
stop
echo "ok        every server closed cleanly on SIGTERM (status 0)"
echo "smoke test passed"
