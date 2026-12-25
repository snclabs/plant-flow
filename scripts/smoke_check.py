"""Checks of scripts/smoke.sh against a running server. Usage: smoke_check.py PORT TOKENS PHASE"""
import json
import sys
import time
import urllib.error
import urllib.request

port, tokens, phase = sys.argv[1], json.load(open(sys.argv[2])), sys.argv[3]
step = 0


def call(method, path, role=None, body=None, content_type="application/json"):
    req = urllib.request.Request("http://127.0.0.1:%s%s" % (port, path), method=method,
                                 data=None if body is None else json.dumps(body).encode())
    if body is not None:
        req.add_header("Content-Type", content_type)
    if role:
        req.add_header("Authorization", "Bearer " + tokens[role])
    try:
        with urllib.request.urlopen(req, timeout=30) as r:
            return r.status, json.load(r)
    except urllib.error.HTTPError as e:
        return e.code, json.load(e)


def query(role, q, params=None):
    return call("POST", "/v1/query", role, {"q": q, "params": params or {}})


def ok(cond, what):
    global step
    step += 1
    print(("ok   %2d  " if cond else "FAIL %2d  ") % step + what)
    if not cond:
        sys.exit(1)


if phase == "first":
    s, r = query("reader", "SELECT AGG_ZONE('zone_A','cooling_demand') AT VERSION 1")
    v = r["results"][0]
    ok(s == 200 and v["value"] == 190 and v["unit"] == "L/min" and v["snapshot"] == "V1" and v["status"] == "valid",
       "zone_A demand is 190 L/min at V1, with versions, unit, quality and status")
    s, r = query("reader", "TRACE CONNECTIONS FROM 'zone_A'")
    ok(r["results"][0]["guarantee"] == "model_connectivity_only" and r["results"][0]["detail"]["connectedToSupply"],
       "trace reaches the supply and says it is model connectivity only")
    ok(query("reader", "FORK SCENARIO 'p' FROM LATEST")[0] == 403, "a reader may not create a scenario")
    ok(call("GET", "/v1/snapshot")[0] == 401, "no token, no answer")
    ok(call("POST", "/v1/query", "reader", {"q": "SHOW LAYOUT"}, content_type="text/plain")[0] == 415,
       "a body that is not declared as JSON is refused")
    ok(call("GET", "/v1/nowhere", "reader")[0] == 404 and call("DELETE", "/v1/snapshot", "reader")[0] == 405,
       "unknown routes and methods are answered in the API's own form")
    s, r = query("analyst", "FORK SCENARIO 'plan_A' FROM VERSION 1; PATCH SCENARIO 'plan_A' SET virtual_demand = :approved_input; "
                 "SOLVE SCENARIO 'plan_A' USING validated_model; SELECT AGG_ZONE('zone_A','cooling_demand') IN SCENARIO 'plan_A'; "
                 "COMPARE SCENARIO 'plan_A' WITH BASE", {"approved_input": {"EQ-X": 110}})
    ok(s == 200 and r["results"][2]["status"] == "valid" and r["results"][3]["value"] == 200 and r["results"][3]["inputs"] == "virtual",
       "scenario plan_A: forked, patched, solved (valid), zone_A is 200 L/min, marked virtual")
    s, r = query("reader", "SELECT AGG_ZONE('zone_A','cooling_demand')")
    ok(r["results"][0]["value"] == 190, "production state is unchanged by the scenario")
    ok(query("reader", "SELECT AGG_ZONE('zone_A','cooling_demand') IN SCENARIO 'plan_A'")[0] == 403
       and query("reader", "SHOW SCENARIOS")[0] == 403 and query("reader", "SOLVE LATEST USING validated_model")[0] == 403,
       "a reader sees committed data only: no scenario, no model run")
    now = int(time.time() * 1000)
    s, r = call("POST", "/v1/events", "ingest", {"events": [
        {"eventId": "smoke-1", "assetId": "EQ-X", "field": "demand", "eventTime": now, "value": 60, "unit": "L/min"},
        {"eventId": "smoke-1", "assetId": "EQ-X", "field": "demand", "eventTime": now, "value": 61, "unit": "L/min"},
        {"eventId": "smoke-2", "assetId": "EQ-Y", "field": "demand", "eventTime": now, "quality": "missing"}]})
    ok(s == 200 and r["outcomes"] == ["applied", "duplicate", "applied"] and r["snapshot"] == "V2",
       "readings committed as V2; the duplicate event id is applied once")
    s, r = query("reader", "SELECT AGG_ZONE('zone_A','cooling_demand')")
    v = r["results"][0]
    ok(v["value"] == 100 and v["quality"] == "partial" and v["detail"]["missing"] == 1,
       "a missing reading is left out and reported, not counted as zero")
    s, r = query("analyst", "SELECT AGG_ZONE('zone_A','cooling_demand') IN SCENARIO 'plan_A'")
    ok(r["results"][0]["value"] == 200 and r["results"][0]["stale"] is True, "the scenario still stands on V1 and says it is stale")
    s, r = call("POST", "/v1/topology", "admin", {"ops": [{"op": "set_link_open", "id": "A-Z", "open": False}]})
    ok(s == 200 and r["topology"] == "T2" and r["snapshot"] == "V2", "closing a link is topology version T2, data stays V2")
    s, r = call("POST", "/v1/layout/switch", "admin", {"policy": "rcm"})
    ok(s == 200 and r["published"], "the layout was switched while the server runs")
    s, r = query("reader", "SELECT AGG_ZONE('zone_A','cooling_demand'); EXPLAIN LOCALITY AGG_ZONE('zone_A','cooling_demand')")
    ok(r["results"][0]["value"] == 100 and r["results"][1]["detail"]["layout"] == "rcm"
       and "llcMisses" not in r["results"][1]["detail"], "same answer in the new layout; EXPLAIN gives no unmeasured counter")
    ok(call("POST", "/v1/checkpoint", "admin")[0] == 200, "checkpoint written")
    now += 1
    s, r = call("POST", "/v1/events", "ingest", {"events": [
        {"eventId": "smoke-3", "assetId": "EQ-Z", "field": "demand", "eventTime": now, "value": 45.5, "unit": "L/min"}]})
    ok(r["snapshot"] == "V3", "one more commit after the checkpoint, in the log only")
else:
    s, r = query("analyst", "SELECT AGG_ZONE('zone_A','cooling_demand'); SHOW LAYOUT; SHOW SCENARIOS; TRACE CONNECTIONS FROM 'EQ-Z'")
    v = r["results"][0]
    ok(s == 200 and v["value"] == 105.5 and v["snapshot"] == "V3" and v["topology"] == "T2",
       "after the restart: V3 / T2 and the same sum (checkpoint plus log replay)")
    ok(r["results"][1]["detail"]["policy"] == "zone_blocks", "the restart chose another layout and the data is the same")
    ok(r["results"][2]["value"] == [], "scenarios did not survive the restart, by design")
    ok(r["results"][3]["value"] == 1, "the closed link is still closed")
    now = int(time.time() * 1000)
    s, r = call("POST", "/v1/events", "ingest", {"events": [
        {"eventId": "smoke-1", "assetId": "EQ-X", "field": "demand", "eventTime": now, "value": 1, "unit": "L/min"}]})
    ok(r["outcomes"] == ["duplicate"], "the event id seen before the restart is still a duplicate")
    s, r = call("GET", "/v1/audit", "admin")
    ok(s == 200 and len(r["entries"]) >= 2, "the audit trail records requests")
