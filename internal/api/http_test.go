package api_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/snclabs/plant-flow/internal/api"
	"github.com/snclabs/plant-flow/internal/demo"
	"github.com/snclabs/plant-flow/internal/engine"
)

// These are the tests of the Java HttpApiTest that go through the server. (The tests of the
// tokens file and of the audit file on its own are in auth_test.go and audit_test.go.)

// analystToken is the fourth token of the HTTP tests; the others are in audit_test.go.
const analystToken = "analyst-token-0123456789"

// demoT0 is the event time the Java tests load the demo with (IngestTest.T0).
const demoT0 = int64(1_700_000_000_000)

// testDB returns an in-memory database with the demo model, with the settings of the Java
// tests (Check.config()): small blocks, no sync, every commit verified.
func testDB(t testing.TB, change ...func(*engine.Config)) *engine.DB {
	t.Helper()
	c := engine.NewConfig()
	c.BlockNodes = 8
	c.SyncWal = false
	c.VerifyEvery = 1
	for _, f := range change {
		f(c)
	}
	db, err := engine.Open(c)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := demo.Load(db, demoT0); err != nil {
		t.Fatalf("load: %v", err)
	}
	return db
}

// testAuth returns the credentials of the HTTP tests: one caller per role.
func testAuth(t testing.TB) *api.Auth {
	t.Helper()
	auth := api.Empty()
	for _, c := range []struct{ name, token, role string }{
		{"r", readerToken, "reader"}, {"a", analystToken, "analyst"}, {"i", ingestToken, "ingest"}, {"root", adminToken, "admin"},
	} {
		if err := auth.Add(c.name, c.token, c.role); err != nil {
			t.Fatal(err)
		}
	}
	return auth
}

// server is a running server and what the tests need to talk to it.
type server struct {
	t         testing.TB
	db        *engine.DB
	api       *api.Server
	audit     *api.AuditLog
	auditFile string
	base      string // "http://127.0.0.1:port"
	client    *http.Client
}

// setup is what a test may change before the server starts.
type setup struct {
	auth    *api.Auth
	workers int
	options func(*api.Options)
	before  func(*api.Server)
	config  func(*engine.Config)
}

// start starts a server on a free loopback port, over the demo database, with the four
// credentials and an audit file. Everything is closed when the test ends.
func start(t testing.TB, changes ...func(*setup)) *server {
	t.Helper()
	su := &setup{workers: 4}
	for _, f := range changes {
		f(su)
	}
	if su.auth == nil {
		su.auth = testAuth(t)
	}
	var db *engine.DB
	if su.config != nil {
		db = testDB(t, su.config)
	} else {
		db = testDB(t)
	}
	file := filepath.Join(t.TempDir(), "audit.log")
	audit, err := api.NewAuditLog(file)
	if err != nil {
		t.Fatal(err)
	}
	opt := api.Options{Addr: "127.0.0.1:0", Workers: su.workers}
	if su.options != nil {
		su.options(&opt)
	}
	srv, err := api.New(db, su.auth, audit, opt)
	if err != nil {
		t.Fatal(err)
	}
	// A test that leaves connections open must not wait long for the server to close.
	srv.SetLimitsForTest(api.TestLimits{ShutdownGrace: 2 * time.Second})
	if su.before != nil {
		su.before(srv)
	}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	s := &server{t: t, db: db, api: srv, audit: audit, auditFile: file,
		base:   "http://127.0.0.1:" + strconv.Itoa(srv.Port()),
		client: &http.Client{Transport: &http.Transport{}, Timeout: 60 * time.Second}}
	t.Cleanup(func() {
		s.client.CloseIdleConnections()
		if err := srv.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
		_ = audit.Close()
	})
	return s
}

// resp is an answer of the server.
type resp struct {
	status int
	header http.Header
	raw    string
	body   map[string]any
}

// errorCode returns the code of an error answer, or "" if the answer is not one.
func (r resp) errorCode() string {
	e, _ := r.body["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

// errorMessage returns the message of an error answer.
func (r resp) errorMessage() string {
	e, _ := r.body["error"].(map[string]any)
	m, _ := e["message"].(string)
	return m
}

// result returns the i-th result of an answer to a query.
func (r resp) result(t testing.TB, i int) map[string]any {
	t.Helper()
	results, _ := r.body["results"].([]any)
	if i >= len(results) {
		t.Fatalf("the answer has %d results, want result %d: %s", len(results), i, r.raw)
	}
	m, _ := results[i].(map[string]any)
	return m
}

// do sends a request and reads the answer, which must be JSON with the headers every answer
// of the API has.
func (s *server) do(req *http.Request) resp {
	s.t.Helper()
	res, err := s.client.Do(req)
	if err != nil {
		s.t.Fatalf("%s %s: %v", req.Method, req.URL, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		s.t.Fatalf("%s %s: reading the answer: %v", req.Method, req.URL, err)
	}
	r := resp{status: res.StatusCode, header: res.Header, raw: string(raw)}
	checkHeaders(s.t, res.Header, req.Method+" "+req.URL.Path)
	if req.Method != http.MethodHead {
		if err := json.Unmarshal(raw, &r.body); err != nil {
			s.t.Fatalf("%s %s: the answer is not a JSON object: %v: %.200s", req.Method, req.URL, err, raw)
		}
	}
	return r
}

// checkHeaders checks the headers every answer of the API has.
func checkHeaders(t testing.TB, h http.Header, what string) {
	t.Helper()
	if got := h.Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Errorf("%s: Content-Type %q", what, got)
	}
	if got := h.Get("Cache-Control"); got != "no-store" {
		t.Errorf("%s: Cache-Control %q", what, got)
	}
	if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("%s: X-Content-Type-Options %q", what, got)
	}
}

// request builds a request. An empty token sends no Authorization header; a nil body sends no
// body, and any other is declared as JSON.
func (s *server) request(method, path, token string, body *string) *http.Request {
	s.t.Helper()
	var rd io.Reader
	if body != nil {
		rd = strings.NewReader(*body)
	}
	req, err := http.NewRequest(method, s.base+path, rd)
	if err != nil {
		s.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req
}

// call sends a request without a body.
func (s *server) call(method, path, token string) resp {
	s.t.Helper()
	return s.do(s.request(method, path, token, nil))
}

// post sends a JSON body.
func (s *server) post(path, token, body string) resp {
	s.t.Helper()
	return s.do(s.request(http.MethodPost, path, token, &body))
}

// query sends statements to /v1/query.
func (s *server) query(token, q string) resp {
	s.t.Helper()
	return s.post("/v1/query", token, toJSON(s.t, obj{"q": q}))
}

func toJSON(t testing.TB, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// event builds one reading; a nil value, an empty unit and an empty quality are left out.
func event(id, asset, field string, time int64, value any, unit, quality string) obj {
	m := obj{"eventId": id, "assetId": asset, "field": field, "eventTime": time}
	if value != nil {
		m["value"] = value
	}
	if unit != "" {
		m["unit"] = unit
	}
	if quality != "" {
		m["quality"] = quality
	}
	return m
}

// events builds the body of /v1/events.
func events(t testing.TB, list ...any) string {
	t.Helper()
	if list == nil {
		list = []any{}
	}
	return toJSON(t, obj{"events": list})
}

func want[T comparable](t testing.TB, want, got T, what ...any) {
	t.Helper()
	if want != got {
		t.Errorf("%sgot %v, want %v", fmt.Sprintln(what...), got, want)
	}
}

func TestHealthNeedsNoTokenAndEverythingElseDoes(t *testing.T) {
	s := start(t)
	health := s.call("GET", "/healthz", "")
	want(t, 200, health.status)
	want(t, `{"status":"ok"}`, health.raw)
	for _, path := range []string{"/v1/snapshot", "/v1/versions", "/v1/layout", "/v1/corrections", "/v1/audit"} {
		r := s.call("GET", path, "")
		want(t, 401, r.status, path)
		want(t, "UNAUTHENTICATED", r.errorCode())
		want(t, "a valid bearer token is required", r.errorMessage())
	}
	want(t, 401, s.post("/v1/query", "wrong-token-0123456789", "{}").status)
	basic := s.request("GET", "/v1/snapshot", "", nil)
	basic.Header.Set("Authorization", "Basic "+readerToken)
	want(t, 401, s.do(basic).status)
}

func TestRolesLimitWhatACallerMayDo(t *testing.T) {
	s := start(t)
	// A reader queries committed versions.
	r := s.query(readerToken, "SELECT AGG_ZONE('zone_A','cooling_demand') AT VERSION 1")
	want(t, 200, r.status)
	want[any](t, 190.0, r.result(t, 0)["value"])
	want[any](t, "V1", r.result(t, 0)["snapshot"])
	// ... but may not create scenarios, send readings, change connections or read the audit trail.
	want(t, 403, s.query(readerToken, "FORK SCENARIO 'p' FROM LATEST").status)
	want(t, 403, s.query(readerToken, "SHOW LAYOUT; DROP SCENARIO 'p'").status)
	want(t, 403, s.post("/v1/events", readerToken, events(t)).status)
	want(t, 403, s.post("/v1/topology", readerToken, toJSON(t, obj{"ops": list{}})).status)
	want(t, 403, s.post("/v1/layout/switch", readerToken, toJSON(t, obj{"policy": "rcm"})).status)
	want(t, 403, s.post("/v1/layout/compile", analystToken, "{}").status)
	want(t, 403, s.call("POST", "/v1/checkpoint", ingestToken).status)
	want(t, 403, s.call("GET", "/v1/audit", analystToken).status)
	// An analyst works with scenarios and reads; the ingest role only sends readings.
	want(t, 200, s.query(analystToken, "FORK SCENARIO 'p' FROM LATEST; PATCH SCENARIO 'p' SET demand('EQ-X') = 110; SOLVE SCENARIO 'p' USING validated_model").status)
	want(t, 200, s.query(analystToken, "SELECT AGG_ZONE('zone_A','cooling_demand')").status)
	want(t, 403, s.post("/v1/events", analystToken, events(t)).status)
	want(t, 403, s.query(ingestToken, "SHOW LAYOUT").status)
	want(t, 403, s.call("GET", "/v1/snapshot", ingestToken).status)
	// An administrator may do all of it.
	want(t, 200, s.query(adminToken, "DROP SCENARIO 'p'").status)
	want(t, 200, s.call("GET", "/v1/audit", adminToken).status)
}

// The role matrix: every route against every role. A caller without the role of a route gets
// 403 FORBIDDEN with the name of the role, whatever the body would have been.
func TestEveryRouteNeedsItsRole(t *testing.T) {
	s := start(t)
	tokens := map[string]string{"reader": readerToken, "analyst": analystToken, "ingest": ingestToken, "admin": adminToken}
	for _, c := range []struct {
		method, path, role string
		allowed            []string
	}{
		{"POST", "/v1/query", "reader", []string{"reader", "analyst", "admin"}},
		{"POST", "/v1/events", "ingest", []string{"ingest", "admin"}},
		{"POST", "/v1/topology", "admin", []string{"admin"}},
		{"GET", "/v1/snapshot", "reader", []string{"reader", "analyst", "admin"}},
		{"GET", "/v1/versions", "reader", []string{"reader", "analyst", "admin"}},
		{"GET", "/v1/corrections", "reader", []string{"reader", "analyst", "admin"}},
		{"GET", "/v1/layout", "reader", []string{"reader", "analyst", "admin"}},
		{"POST", "/v1/layout/compile", "admin", []string{"admin"}},
		{"POST", "/v1/layout/switch", "admin", []string{"admin"}},
		{"POST", "/v1/checkpoint", "admin", []string{"admin"}},
		{"GET", "/v1/audit", "admin", []string{"admin"}},
	} {
		for role, token := range tokens {
			var r resp
			if c.method == "POST" {
				// Not JSON: a caller who may not use the route is told so before the body
				// is looked at.
				r = s.post(c.path, token, "{not json")
			} else {
				r = s.call(c.method, c.path, token)
			}
			allowed := false
			for _, a := range c.allowed {
				allowed = allowed || a == role
			}
			switch {
			case !allowed:
				want(t, 403, r.status, c.path, role)
				want(t, "FORBIDDEN", r.errorCode(), c.path, role)
				want(t, "this route needs the "+c.role+" role", r.errorMessage(), c.path, role)
			case c.method == "POST":
				want(t, 400, r.status, c.path, role)
				want(t, "BAD_JSON", r.errorCode(), c.path, role)
			default:
				want(t, 200, r.status, c.path, role)
			}
		}
	}
	// Inside /v1/query the statements decide: what plans or runs the model needs the analyst.
	for _, c := range []struct {
		q       string
		analyst bool
	}{
		{"SELECT AGG_ZONE('zone_A','demand')", false},
		{"TRACE CONNECTIONS FROM 'zone_A'", false},
		{"SELECT CONNECTED('EQ-X','EQ-Y')", false},
		{"EXPLAIN LOCALITY TRACE CONNECTIONS FROM 'zone_A'", false},
		{"SHOW SNAPSHOT; SHOW VERSIONS; SHOW LAYOUT", false},
		{"FORK SCENARIO 'm' FROM LATEST", true},
		{"PATCH SCENARIO 'm' SET demand('EQ-X') = 1", true},
		{"SOLVE SCENARIO 'm' USING validated_model", true},
		{"COMPARE SCENARIO 'm' WITH BASE", true},
		{"SELECT AGG_ZONE('zone_A','demand') IN SCENARIO 'm'", true},
		{"SELECT AGG_ZONE('zone_A','demand') IN SCENARIO ''", true},
		{"SELECT AGG_ZONE('zone_A','demand') IN ALL SCENARIOS", true},
		{"TRACE CONNECTIONS FROM 'zone_A' IN SCENARIO 'm'", true},
		{"SOLVE LATEST USING validated_model", true},
		{"SHOW SCENARIOS", true},
		{"SHOW LAYOUT; SHOW LAYOUT; DROP SCENARIO 'm'", true},
	} {
		r := s.query(readerToken, c.q)
		if c.analyst {
			want(t, 403, r.status, c.q)
			want(t, "scenario statements and model runs need the analyst role", r.errorMessage(), c.q)
			if _, has := r.body["results"]; has {
				t.Errorf("%s: a refused script returned results: %s", c.q, r.raw)
			}
		} else {
			want(t, 200, r.status, c.q)
		}
		for _, token := range []string{analystToken, adminToken} {
			if got := s.query(token, c.q).status; got == 403 || got == 401 {
				t.Errorf("%s: status %d for an analyst or administrator", c.q, got)
			}
		}
		want(t, 403, s.query(ingestToken, c.q).status, c.q)
	}
}

func TestReadingsAndConnectionChangesArriveOverHTTP(t *testing.T) {
	s := start(t)
	at := demoT0 + 1000
	r := s.post("/v1/events", ingestToken, events(t,
		event("h1", "EQ-X", "demand", at, 120, "L/min", ""),
		event("h2", "EQ-Y", "demand", at, nil, "", "missing"),
		event("h3", "nobody", "demand", 5, 1, "L/min", "")))
	want(t, 200, r.status)
	want(t, `["applied","applied","rejected:unknown_asset"]`, toJSON(t, r.body["outcomes"]))
	want[any](t, "V2", r.body["snapshot"])
	q := s.query(readerToken, "SELECT AGG_ZONE('zone_A','cooling_demand')")
	want[any](t, 160.0, q.result(t, 0)["value"])
	want[any](t, "partial", q.result(t, 0)["quality"])
	want(t, 400, s.post("/v1/events", ingestToken, "{}").status)
	want(t, "BAD_EVENT", s.post("/v1/events", ingestToken, "{}").errorCode())
	want(t, "BAD_EVENT", s.post("/v1/events", ingestToken, events(t)).errorCode())
	want(t, "BAD_EVENT", s.post("/v1/events", ingestToken, events(t, 5)).errorCode())

	top := s.post("/v1/topology", adminToken, toJSON(t, obj{"ops": list{obj{"op": "set_link_open", "id": "A-X", "open": false}}}))
	want(t, 200, top.status)
	want[any](t, "T2", top.body["topology"])
	want[any](t, 1.0, s.query(readerToken, "TRACE CONNECTIONS FROM 'EQ-X'").result(t, 0)["value"])
	bad := s.post("/v1/topology", adminToken, toJSON(t, obj{"ops": list{obj{"op": "remove_asset", "id": "BRANCH-A"}}}))
	want(t, 400, bad.status)
	want(t, "ASSET_IN_USE", bad.errorCode())
	want(t, "BAD_OP", s.post("/v1/topology", adminToken, "{}").errorCode())
	want(t, "BAD_OP", s.post("/v1/topology", adminToken, toJSON(t, obj{"ops": list{7}})).errorCode())
	want(t, 200, s.call("GET", "/v1/corrections", readerToken).status)
	if versions, _ := s.call("GET", "/v1/versions", readerToken).body["versions"].([]any); len(versions) < 2 {
		t.Errorf("%d versions are listed, want at least 2", len(versions))
	}
}

func TestErrorsCarryACodeAndTheRightStatus(t *testing.T) {
	s := start(t)
	want(t, "SYNTAX_ERROR", s.query(readerToken, "SELEKT").errorCode())
	want(t, 400, s.query(readerToken, "SELEKT").status)
	nf := s.query(readerToken, "SELECT AGG_ZONE('nowhere','demand')")
	want(t, 404, nf.status)
	want(t, "UNKNOWN_ZONE", nf.errorCode())
	want(t, 409, s.query(readerToken, "SELECT SUBTREE_SUM('EQ-X')").status)
	want(t, 404, s.query(readerToken, "SELECT AGG_ZONE('zone_A','demand') AT VERSION 999").status)
	want(t, "BAD_JSON", s.post("/v1/query", readerToken, "{not json").errorCode())
	want(t, "BAD_JSON", s.post("/v1/query", readerToken, "[1]").errorCode())
	want(t, "BAD_REQUEST", s.post("/v1/query", readerToken, "{}").errorCode())
	// A field of the wrong type is refused, not read as if it were absent.
	want(t, "BAD_JSON", s.post("/v1/query", readerToken, `{"q":5}`).errorCode())
	want(t, "BAD_JSON", s.post("/v1/query", readerToken, `{"q":"SHOW LAYOUT","params":[1]}`).errorCode())
	want(t, "BAD_JSON", s.post("/v1/layout/compile", adminToken, `{"apply":"yes"}`).errorCode())
	want(t, "BAD_OPTION", s.post("/v1/layout/compile", adminToken, `{"expectedRepetitions":-5}`).errorCode())
	want(t, "BAD_JSON", s.post("/v1/topology", adminToken, `{"ops":[{"op":"add_asset","id":"n1","kind":"equipment","zone":5}]}`).errorCode())
	want(t, "BAD_JSON", s.post("/v1/events", ingestToken, `{"events":[{"eventId":"t1","assetId":"EQ-X","field":"demand","eventTime":`+strconv.FormatInt(demoT0, 10)+`,"value":"120.5","unit":"L/min"}]}`).errorCode())
	want(t, 405, s.call("GET", "/v1/query", readerToken).status)
	want(t, 405, s.post("/v1/snapshot", readerToken, "{}").status)
	want(t, 404, s.call("GET", "/v1/snapshot/extra", readerToken).status)
	want(t, "UNKNOWN_POLICY", s.post("/v1/layout/switch", adminToken, toJSON(t, obj{"policy": "spiral"})).errorCode())
	want(t, "NO_DATA_DIR", s.call("POST", "/v1/checkpoint", adminToken).errorCode())
	// A script that fails midway says how far it came and returns what it finished.
	partial := s.query(analystToken, "FORK SCENARIO 'kept' FROM LATEST; SELECT AGG_ZONE('nowhere','demand'); FORK SCENARIO 'never' FROM LATEST")
	want(t, 404, partial.status)
	want(t, "UNKNOWN_ZONE", partial.errorCode())
	want[any](t, 1.0, partial.body["completedStatements"])
	if results, _ := partial.body["results"].([]any); len(results) != 1 {
		t.Errorf("the answer holds %d results, want 1: %s", len(results), partial.raw)
	}
	if !strings.HasPrefix(partial.raw, `{"error":{"code":"UNKNOWN_ZONE","message":"no zone 'nowhere' in T1"},"completedStatements":1,"results":[{"op":"FORK_SCENARIO",`) {
		t.Errorf("the answer to a script that failed midway is %s", partial.raw)
	}
	// A script whose first statement fails has completed none, and says so.
	none := s.query(readerToken, "SELECT AGG_ZONE('nowhere','demand'); SHOW LAYOUT")
	want(t, `{"error":{"code":"UNKNOWN_ZONE","message":"no zone 'nowhere' in T1"},"completedStatements":0,"results":[]}`, none.raw)
	// An oversized body is refused before it is parsed.
	tooBig := s.post("/v1/query", readerToken, toJSON(t, obj{"q": strings.Repeat("x", api.MaxBody)}))
	want(t, 413, tooBig.status)
	want(t, "BODY_TOO_LARGE", tooBig.errorCode())
	want(t, "the request body is larger than 8388608 bytes", tooBig.errorMessage())
	want(t, 8*1024*1024, api.MaxBody)
}

func TestParametersTravelInTheRequestAndLayoutRoutesWork(t *testing.T) {
	s := start(t)
	r := s.post("/v1/query", analystToken, `{"q":"FORK SCENARIO 'plan_A' FROM VERSION 1; PATCH SCENARIO 'plan_A' SET virtual_demand = :approved_input; SELECT AGG_ZONE('zone_A','cooling_demand') IN SCENARIO 'plan_A'","params":{"approved_input":{"EQ-X":110,"EQ-Z":45}}}`)
	want(t, 200, r.status)
	want[any](t, 205.0, r.result(t, 2)["value"])
	want[any](t, "virtual", r.result(t, 2)["inputs"])
	sw := s.post("/v1/layout/switch", adminToken, toJSON(t, obj{"policy": "zone_blocks"}))
	want[any](t, true, sw.body["published"])
	layout := s.call("GET", "/v1/layout", readerToken)
	detail, _ := layout.body["detail"].(map[string]any)
	want[any](t, "zone_blocks", detail["policy"])
	compile := s.post("/v1/layout/compile", adminToken, toJSON(t, obj{"apply": false, "expectedRepetitions": 1000}))
	want(t, 200, compile.status)
	if compile.body["decision"] == nil {
		t.Errorf("the compiler's report has no decision: %s", compile.raw)
	}
	snap := s.call("GET", "/v1/snapshot", readerToken)
	want[any](t, 8.0, snap.body["assets"])
	want[any](t, 1.0, snap.body["scenarios"])
}

// The audit trail as the server writes it. (What the trail does with what it is given is
// tested in audit_test.go.)
func TestEveryRequestOverHTTPIsAuditedWithoutValuesOrTokens(t *testing.T) {
	s := start(t)
	s.query(readerToken, "SELECT AGG_ZONE('zone_A','cooling_demand')")
	s.query(readerToken, "FORK SCENARIO 'secret-plan-name' FROM LATEST")
	s.post("/v1/events", ingestToken, events(t, event("aud1", "EQ-X", "demand", demoT0+5, 123.456, "L/min", "")))
	s.call("GET", "/v1/snapshot", "")
	a := s.call("GET", "/v1/audit", adminToken)
	entries, _ := a.body["entries"].([]any)
	// The entries of authenticated callers. A request without a valid token is written to the
	// file and counted, but cannot push these out of memory.
	if len(entries) != 3 {
		t.Fatalf("%d entries, want 3: %s", len(entries), a.raw)
	}
	first := entries[0].(map[string]any)
	want[any](t, "r", first["principal"])
	want[any](t, "/v1/query", first["path"])
	want[any](t, "127.0.0.1", first["remote"])
	want[any](t, "POST", first["method"])
	want[any](t, 200.0, first["status"])
	want[any](t, "AGG_ZONE", first["note"])
	want[any](t, 403.0, entries[1].(map[string]any)["status"])
	want[any](t, "FORK", entries[1].(map[string]any)["note"], "a refused statement is audited by its kind")
	want[any](t, "events=1", entries[2].(map[string]any)["note"])
	want[any](t, 1.0, a.body["unauthenticatedRequests"])
	want[any](t, 0.0, a.body["writeFailures"])
	if !strings.HasPrefix(a.raw, `{"entries":[{"ts":`) || !strings.HasSuffix(a.raw, `],"unauthenticatedRequests":1,"writeFailures":0}`) {
		t.Errorf("the audit answer is %s", a.raw)
	}
	file := readFile(t, s.auditFile)
	fileLines := lines(t, s.auditFile)
	want(t, 5, len(fileLines))
	refused := parseLine(t, fileLines[3])
	want[any](t, "-", refused["principal"])
	want[any](t, 401.0, refused["status"])
	for _, secret := range []string{readerToken, ingestToken, adminToken, "123.456", "secret-plan-name"} {
		if strings.Contains(file, secret) {
			t.Errorf("the audit trail holds %s", secret)
		}
	}
	// The notes of the other routes, the kinds of every statement of a script, and that an
	// unknown path is not written into the trail.
	s.post("/v1/topology", adminToken, toJSON(t, obj{"ops": list{obj{"op": "set_link_open", "id": "A-X", "open": false}, obj{"op": "set_link_open", "id": "A-X", "open": true}}}))
	s.post("/v1/layout/switch", adminToken, `{"policy":"RCM"}`)
	s.post("/v1/layout/compile", adminToken, `{"apply":false}`)
	s.post("/v1/layout/compile", adminToken, `{}`)
	s.query(analystToken, "SHOW LAYOUT; FORK SCENARIO 'x' FROM LATEST; SELECT AGG_ZONE('nowhere','demand'); DROP SCENARIO 'x'")
	s.call("GET", "/v1/secret-path-of-the-caller?token=abc", adminToken)
	s.call("DELETE", "/v1/snapshot", readerToken)
	s.call("POST", "/healthz", "")
	s.call("GET", "/healthz", "")
	s.query(readerToken, "SELEKT 'secret-text'")
	got := lines(t, s.auditFile)[5:]
	wantNotes := []struct {
		principal, method, path string
		status                  float64
		note                    any
	}{
		{"root", "POST", "/v1/topology", 200, "ops=2"},
		{"root", "POST", "/v1/layout/switch", 200, "policy=rcm"},
		{"root", "POST", "/v1/layout/compile", 200, "apply=false"},
		{"root", "POST", "/v1/layout/compile", 200, "apply=false"},
		{"a", "POST", "/v1/query", 404, "SHOW,FORK,AGG_ZONE,DROP"},
		{"-", "GET", "(unknown)", 404, nil},
		{"-", "DELETE", "/v1/snapshot", 405, nil},
		{"-", "POST", "/healthz", 405, nil},
		{"r", "POST", "/v1/query", 400, nil},
	}
	if len(got) != len(wantNotes) {
		t.Fatalf("%d more audit lines, want %d:\n%s", len(got), len(wantNotes), strings.Join(got, "\n"))
	}
	for i, w := range wantNotes {
		e := parseLine(t, got[i])
		if e["principal"] != w.principal || e["method"] != w.method || e["path"] != w.path || e["status"] != w.status || e["note"] != w.note || e["remote"] != "127.0.0.1" {
			t.Errorf("audit line %d is %s, want %+v", i, got[i], w)
		}
	}
	for _, secret := range []string{"secret-path", "abc", "secret-text"} {
		if strings.Contains(readFile(t, s.auditFile), secret) {
			t.Errorf("the audit trail holds %s", secret)
		}
	}
}

func TestTheAPIOffersNoWayToWriteToThePlant(t *testing.T) {
	s := start(t)
	// The only writes are readings and connection changes coming from the plant, and scenarios.
	for _, path := range []string{"/v1/control", "/v1/setpoint", "/v1/command", "/v1/valve", "/v1/write"} {
		r := s.post(path, adminToken, "{}")
		want(t, 404, r.status, path)
		want(t, "NOT_FOUND", r.errorCode(), "an unknown route answers in the API's own form")
		want(t, `{"error":{"code":"NOT_FOUND","message":"no such route"}}`, r.raw)
	}
	for _, stmt := range []string{"SET VALVE 'A-X' CLOSED", "WRITE demand('EQ-X') = 5", "UPDATE assets SET demand = 5", "PATCH PLANT SET demand('EQ-X') = 5"} {
		want(t, "SYNTAX_ERROR", s.query(adminToken, stmt).errorCode(), stmt)
	}
}

func TestAReaderSeesCommittedDataOnlyNotScenariosOrModelRuns(t *testing.T) {
	s := start(t)
	want(t, 200, s.query(analystToken, "FORK SCENARIO 'secret_plan' FROM LATEST; PATCH SCENARIO 'secret_plan' SET demand('EQ-X') = 777").status)
	for _, q := range []string{
		"SHOW SCENARIOS",
		"SELECT AGG_ZONE('zone_A','cooling_demand') IN SCENARIO 'secret_plan'",
		"SELECT AGG_ZONE('zone_A','cooling_demand') IN ALL SCENARIOS",
		"TRACE CONNECTIONS FROM 'zone_A' IN SCENARIO 'secret_plan'",
		"COMPARE SCENARIO 'secret_plan' WITH BASE",
		"SOLVE LATEST USING validated_model",
		"SOLVE VERSION 1 USING validated_model",
		"SHOW LAYOUT; SHOW SCENARIOS",
	} {
		r := s.query(readerToken, q)
		want(t, 403, r.status, q)
		if strings.Contains(r.raw, "777") || strings.Contains(r.raw, "secret_plan") {
			t.Errorf("%s: the refusal shows the plan: %s", q, r.raw)
		}
		want(t, 200, s.query(analystToken, q).status, q)
	}
	for _, q := range []string{"SHOW LAYOUT", "SHOW SNAPSHOT", "SHOW VERSIONS", "SELECT CONNECTED('EQ-X','EQ-Y')", "EXPLAIN LOCALITY AGG_ZONE('zone_A','cooling_demand')"} {
		want(t, 200, s.query(readerToken, q).status, q)
	}
}

func TestABodyMustBeDeclaredAsJSON(t *testing.T) {
	s := start(t)
	body := `{"ops":[{"op":"set_link_open","id":"A-X","open":false}]}`
	for _, typ := range []string{"", "text/plain", "application/x-www-form-urlencoded", "multipart/form-data", "application/jsonx", "text/json", "application/json+x; charset=utf-8", "APPL\u0130CATION/JSON"} {
		req := s.request("POST", "/v1/topology", adminToken, &body)
		req.Header.Del("Content-Type")
		if typ != "" {
			req.Header.Set("Content-Type", typ)
		}
		r := s.do(req)
		want(t, 415, r.status, typ)
		want(t, "UNSUPPORTED_MEDIA_TYPE", r.errorCode(), typ)
		want(t, "send the body with Content-Type: application/json", r.errorMessage(), typ)
	}
	want(t, "T1", s.db.Current().Token.Topology(), "nothing was applied")
	for _, typ := range []string{"Application/JSON; charset=utf-8", "application/json", " application/json ;charset=UTF-8", "APPLICATION/JSON;"} {
		q := `{"q":"SHOW LAYOUT"}`
		req := s.request("POST", "/v1/query", readerToken, &q)
		req.Header.Set("Content-Type", typ)
		want(t, 200, s.do(req).status, typ)
	}
	// A request without a body needs no content type, whatever it declares.
	req := s.request("POST", "/v1/checkpoint", adminToken, nil)
	req.Header.Set("Content-Type", "text/plain")
	want(t, "NO_DATA_DIR", s.do(req).errorCode())
}

func TestAServerWithoutTokensTakesNoRequestABrowserSentFromAnotherSite(t *testing.T) {
	open := start(t, func(su *setup) { su.auth = api.Insecure(); su.workers = 2 })
	body := `{"ops":[{"op":"set_link_open","id":"A-X","open":false}]}`
	// What a page on another site can make a browser send without asking: a plain-text post.
	plain := open.request("POST", "/v1/topology", "", &body)
	plain.Header.Set("Content-Type", "text/plain")
	want(t, 415, open.do(plain).status)
	// With a JSON content type the browser asks first, and it names the page's origin.
	cross := open.request("POST", "/v1/topology", "", &body)
	cross.Header.Set("Origin", "http://evil.example")
	r := open.do(cross)
	want(t, 403, r.status)
	want(t, "CROSS_ORIGIN", r.errorCode())
	want(t, "a server without authentication takes no cross-origin request", r.errorMessage())
	read := open.request("GET", "/v1/audit", "", nil)
	read.Header.Set("Origin", "http://evil.example")
	want(t, 403, open.do(read).status)
	// Any Origin header says that a browser sent the request for a page, also its own origin
	// and the "null" of a sandboxed page.
	for _, origin := range []string{open.base, "null", ""} {
		same := open.request("GET", "/v1/snapshot", "", nil)
		same.Header["Origin"] = []string{origin}
		want(t, "CROSS_ORIGIN", open.do(same).errorCode(), origin)
	}
	want(t, "T1", open.db.Current().Token.Topology(), "nothing was applied")
	// The same server reached under another host name (DNS rebinding).
	port := strconv.Itoa(open.api.Port())
	rebind := open.raw("GET /v1/audit HTTP/1.1\r\nHost: rebind.evil.example:"+port+"\r\nConnection: close\r\n\r\n", 5*time.Second)
	if !strings.HasPrefix(rebind, "HTTP/1.1 403") || !strings.Contains(rebind, "BAD_HOST") {
		t.Errorf("a request with a foreign Host was answered with %s", rebind)
	}
	for _, host := range []string{"127.0.0.1.evil.example", "localhost.evil.example:" + port, "evil.example", "10.0.0.1:" + port, "[::2]:" + port, "0.0.0.0"} {
		answer := open.raw("POST /v1/topology HTTP/1.1\r\nHost: "+host+"\r\nContent-Type: application/json\r\nContent-Length: "+strconv.Itoa(len(body))+"\r\nConnection: close\r\n\r\n"+body, 5*time.Second)
		if !strings.HasPrefix(answer, "HTTP/1.1 403") || !strings.Contains(answer, "BAD_HOST") {
			t.Errorf("a request with the Host %s was answered with %s", host, answer)
		}
	}
	// A request of HTTP/1.0 may come without a Host; it is not from a loopback name either.
	if answer := open.raw("GET /v1/audit HTTP/1.0\r\n\r\n", 5*time.Second); !strings.Contains(answer, " 403") || !strings.Contains(answer, "BAD_HOST") {
		t.Errorf("a request without a Host was answered with %s", answer)
	}
	want(t, "T1", open.db.Current().Token.Topology(), "nothing was applied")
	// The local client is served.
	ok := open.post("/v1/topology", "", body)
	want(t, 200, ok.status, ok.raw)
	want(t, "T2", open.db.Current().Token.Topology())
	local, err := http.NewRequest("GET", "http://localhost:"+port+"/v1/layout", nil)
	if err != nil {
		t.Fatal(err)
	}
	// The name localhost may resolve to ::1 first, where the server does not listen; the
	// request goes to 127.0.0.1 and carries the name in its Host.
	local.URL.Host = "127.0.0.1:" + port
	local.Host = "localhost:" + port
	want(t, 200, open.do(local).status)
	for _, host := range []string{"LOCALHOST", "localhost", "127.0.0.1", "127.1.2.3:" + port, "[::1]:" + port, "[::1]"} {
		answer := open.raw("GET /v1/layout HTTP/1.1\r\nHost: "+host+"\r\nConnection: close\r\n\r\n", 5*time.Second)
		if !strings.HasPrefix(answer, "HTTP/1.1 200") {
			t.Errorf("a request with the Host %s was answered with %s", host, answer)
		}
	}
	// The refusals were audited; nobody was authenticated when they were made.
	trail := lines(t, open.auditFile)
	if len(trail) < 10 {
		t.Fatalf("the audit trail has %d lines", len(trail))
	}
	if e := parseLine(t, trail[1]); e["principal"] != "-" || e["status"] != 403.0 || e["path"] != "/v1/topology" {
		t.Errorf("the cross-origin request was audited as %s", trail[1])
	}
	// With tokens, the origin and the host are not the server's business: the token decides.
	closed := start(t)
	withOrigin := closed.request("GET", "/v1/snapshot", readerToken, nil)
	withOrigin.Header.Set("Origin", "http://dashboard.example")
	withOrigin.Host = "plantflow.example"
	want(t, 200, closed.do(withOrigin).status)
}

func TestLoopbackHostNames(t *testing.T) {
	for _, host := range []string{"localhost", "LocalHost", "localhost:7420", " localhost ", "127.0.0.1", "127.0.0.1:7420", "127.255.255.255", "127.1.22.333", "127.999.999.999:1", "[::1]", "[::1]:7420", "[::1]junk"} {
		if !api.LoopbackHost(host) {
			t.Errorf("%q is not taken for a loopback host", host)
		}
	}
	for _, host := range []string{"", ":", ":7420", "localhost.", "localhost.example", "xlocalhost", "local\u0131host", "127.0.0.1.example", "127.0.0", "127.0.0.1.1", "127.0.0.1234", "127.0.0.", "127..0.1", "127.0.0.x", "128.0.0.1", "1127.0.0.1", "0.0.0.0", "10.0.0.1", "::1", "[::1", "[::2]", "[0:0:0:0:0:0:0:1]", "[]", "evil.example", "127.0.0.1@evil.example", "\u0661\u0662\u0667.0.0.1"} {
		if api.LoopbackHost(host) {
			t.Errorf("%q is taken for a loopback host", host)
		}
	}
}

// raw sends bytes as they are, for requests a well-behaved client would not send, and
// returns what arrived until the answer was complete, the connection ended or the time was up.
func (s *server) raw(request string, timeout time.Duration) string {
	s.t.Helper()
	c, err := net.Dial("tcp", strings.TrimPrefix(s.base, "http://"))
	if err != nil {
		s.t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(timeout))
	go func() { _, _ = io.WriteString(c, request) }()
	var out bytes.Buffer
	buf := make([]byte, 4096)
	for {
		n, err := c.Read(buf)
		out.Write(buf[:n])
		if answerComplete(out.String(), strings.HasPrefix(request, "HEAD")) || err != nil {
			break
		}
	}
	return out.String()
}

// answerComplete reports whether text holds a whole HTTP answer: the head, and as many bytes
// of a body as the head announces.
func answerComplete(text string, head bool) bool {
	end := strings.Index(text, "\r\n\r\n")
	if end < 0 {
		return false
	}
	if head {
		return true
	}
	for _, line := range strings.Split(text[:end], "\r\n") {
		if name, value, found := strings.Cut(line, ":"); found && strings.EqualFold(name, "Content-Length") {
			n, err := strconv.Atoi(strings.TrimSpace(value))
			return err == nil && len(text)-(end+4) >= n
		}
	}
	return false
}

func TestIdleConnectionsDoNotStopTheServer(t *testing.T) {
	s := start(t)
	// More half-sent requests than the server has workers; each would hold one for good if a
	// connection needed a worker to wait on.
	var held []net.Conn
	defer func() {
		for _, c := range held {
			_ = c.Close()
		}
	}()
	for i := 0; i < 64; i++ {
		c, err := net.Dial("tcp", strings.TrimPrefix(s.base, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, c)
		partial := "GET /hea"
		switch i % 4 {
		case 1:
			partial = "POST /v1/query HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n"
		case 3:
			// The same from a caller with a token, who is let in as far as the body.
			partial = "POST /v1/events HTTP/1.1\r\nHost: 127.0.0.1\r\nAuthorization: Bearer " + ingestToken + "\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n{\"events\":["
			if i > 3 {
				partial = ""
			}
		}
		if _, err := io.WriteString(c, partial); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(300 * time.Millisecond)
	begin := time.Now()
	for i := 0; i < 20; i++ {
		want(t, 200, s.call("GET", "/healthz", "").status)
		want(t, 200, s.query(readerToken, "SELECT AGG_ZONE('zone_A','cooling_demand')").status)
	}
	if took := time.Since(begin); took > 10*time.Second {
		t.Errorf("requests were slowed down by idle connections: %v", took)
	}
}

// The audit trail as the server writes it for requests that carry text of the caller's
// choosing. (What the trail does with what it is given is tested in audit_test.go.)
func TestWhatACallerSendsOverHTTPCannotBloatTheAuditTrail(t *testing.T) {
	s := start(t)
	// The method of a request is text the caller chooses. The server of the Go standard
	// library refuses a request head of more than 64 KiB before any handler runs, so a method
	// of 100,000 characters never reaches the trail, whatever the answer is.
	huge := strings.Repeat("A", 100_000)
	// (The requests are sent side by side: the server holds each connection open for a moment
	// after its answer.)
	answers := make(chan string, 20)
	for i := 0; i < 20; i++ {
		go func() {
			answers <- s.raw(huge+" /v1/snapshot HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n", 5*time.Second)
		}()
	}
	for i := 0; i < 20; i++ {
		if answer := <-answers; strings.HasPrefix(answer, "HTTP/1.1 2") {
			t.Fatalf("a method of 100,000 characters was answered with %.60s", answer)
		}
	}
	// A long method that fits the request head reaches the server and is answered in the
	// API's own form, as the Java server answered: 405, and the trail says OTHER.
	long := strings.Repeat("A", 20_000)
	for i := 0; i < 20; i++ {
		answer := s.raw(long+" /v1/snapshot HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n", 5*time.Second)
		if !strings.HasPrefix(answer, "HTTP/1.1 405") || !strings.Contains(answer, "METHOD_NOT_ALLOWED") {
			t.Fatalf("a long method was answered with %.60s", answer)
		}
	}
	// So does a long path, and a long query string.
	for i := 0; i < 20; i++ {
		answer := s.raw("GET /"+strings.Repeat("B", 20_000)+"?"+strings.Repeat("C", 20_000)+" HTTP/1.1\r\nHost: 127.0.0.1\r\nAuthorization: Bearer "+readerToken+"\r\nConnection: close\r\n\r\n", 5*time.Second)
		if !strings.HasPrefix(answer, "HTTP/1.1 404") {
			t.Fatalf("a long path was answered with %.60s", answer)
		}
	}
	// A request is audited before it is answered, so the lines are there by now.
	if size := fileSize(t, s.auditFile); size >= 40*400 {
		t.Errorf("40 refused requests wrote %d bytes to the audit trail", size)
	}
	trail := readFile(t, s.auditFile)
	for _, text := range []string{"AAAA", "BBBB", "CCCC"} {
		if strings.Contains(trail, text) {
			t.Errorf("the audit trail holds %s", text)
		}
	}
	all := lines(t, s.auditFile)
	want(t, 40, len(all))
	if e := parseLine(t, all[0]); e["method"] != "OTHER" || e["status"] != 405.0 || e["path"] != "/v1/snapshot" {
		t.Errorf("the long method was audited as %s", all[0])
	}
	if e := parseLine(t, all[39]); e["method"] != "GET" || e["status"] != 404.0 || e["path"] != "(unknown)" {
		t.Errorf("the long path was audited as %s", all[39])
	}
	// Entries of callers without a token do not displace those of real callers.
	s.query(readerToken, "SHOW LAYOUT")
	for i := 0; i < 1100; i++ {
		s.audit.Record(1, "", "10.0.0.9", "GET", "/v1/snapshot", 401, "")
	}
	entries, _ := s.call("GET", "/v1/audit", adminToken).body["entries"].([]any)
	if len(entries) == 0 || entries[0].(map[string]any)["principal"] != "r" {
		t.Errorf("the entries of real callers were displaced: %v", entries)
	}
}

func TestHeadAndOtherMethodsAreAnsweredInTheAPIsOwnForm(t *testing.T) {
	s := start(t)
	head := s.raw("HEAD /healthz HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n", 5*time.Second)
	if !strings.HasPrefix(head, "HTTP/1.1 200") || strings.Contains(head, "{") {
		t.Errorf("HEAD /healthz was answered with %s", head)
	}
	headRoute := s.raw("HEAD /v1/snapshot HTTP/1.1\r\nHost: 127.0.0.1\r\nAuthorization: Bearer "+readerToken+"\r\nConnection: close\r\n\r\n", 5*time.Second)
	if !strings.HasPrefix(headRoute, "HTTP/1.1 200") {
		t.Errorf("HEAD /v1/snapshot was answered with %s", headRoute)
	}
	if strings.Contains(headRoute, "{") {
		t.Errorf("a HEAD answer has a body: %s", headRoute)
	}
	if !strings.Contains(headRoute, "Content-Type: application/json; charset=utf-8\r\n") {
		t.Errorf("a HEAD answer lacks the headers of the API: %s", headRoute)
	}
	// HEAD is answered like GET in every respect but the body: also when it is refused.
	for _, c := range []struct {
		path, token string
		status      int
	}{
		{"/v1/snapshot", "", 401}, {"/v1/audit", readerToken, 403}, {"/v1/nowhere", readerToken, 404}, {"/v1/query", readerToken, 405},
		{"/v1/versions", readerToken, 200}, {"/v1/layout", readerToken, 200}, {"/v1/corrections", readerToken, 200}, {"/v1/audit", adminToken, 200},
	} {
		r := s.call("HEAD", c.path, c.token)
		want(t, c.status, r.status, "HEAD", c.path)
		want(t, "", r.raw, "HEAD", c.path)
	}
	notAllowed := s.call("DELETE", "/v1/snapshot", readerToken)
	want(t, 405, notAllowed.status)
	want(t, "GET, HEAD", notAllowed.header.Get("Allow"))
	want(t, "METHOD_NOT_ALLOWED", notAllowed.errorCode())
	want(t, "/v1/snapshot takes GET", notAllowed.errorMessage())
	post := s.call("PUT", "/v1/query", readerToken)
	want(t, 405, post.status)
	want(t, "POST", post.header.Get("Allow"))
	want(t, "/v1/query takes POST", post.errorMessage())
	want(t, "POST", s.call("HEAD", "/v1/query", readerToken).header.Get("Allow"))
	health := s.post("/healthz", "", "{}")
	want(t, 405, health.status)
	want(t, "GET, HEAD", health.header.Get("Allow"))
	want(t, "/healthz takes GET", health.errorMessage())
	want(t, 404, s.call("GET", "/healthzXYZ", "").status)
	want(t, 404, s.call("GET", "/", "").status)
	want(t, 404, s.call("GET", "/healthz/", "").status)
	want(t, 404, s.call("GET", "//healthz", "").status)
	want(t, 404, s.call("GET", "/v1/snapshot/", readerToken).status)
	want(t, 404, s.call("GET", "/V1/snapshot", readerToken).status)
	want(t, 200, s.call("GET", "/healthz?probe=1", "").status)
	want(t, 200, s.call("GET", "/v1/snapshot?x=1", readerToken).status)
	// An unknown path is 404 for every method and every caller: the route is looked at first.
	for _, method := range []string{"GET", "POST", "DELETE", "OPTIONS", "PATCH", "BREW"} {
		want(t, 404, s.call(method, "/v1/nowhere", "").status, method)
	}
	// A method the route does not take is 405 before the token is looked at.
	for _, method := range []string{"POST", "PUT", "DELETE", "OPTIONS", "PATCH", "BREW"} {
		r := s.call(method, "/v1/versions", "")
		want(t, 405, r.status, method)
		want(t, "GET, HEAD", r.header.Get("Allow"), method)
	}
}

// The order of the checks: the route, the method, the token, the role, and only then the
// body.
func TestTheChecksComeInTheirOrder(t *testing.T) {
	s := start(t)
	notJSON := "{not json"
	plain := func(method, path, token string) *http.Request {
		req := s.request(method, path, token, &notJSON)
		req.Header.Set("Content-Type", "text/plain")
		return req
	}
	want(t, "NOT_FOUND", s.do(plain("POST", "/v1/nowhere", "")).errorCode())
	want(t, "METHOD_NOT_ALLOWED", s.do(plain("PUT", "/v1/events", "")).errorCode())
	want(t, "UNAUTHENTICATED", s.do(plain("POST", "/v1/events", "")).errorCode())
	want(t, "UNAUTHENTICATED", s.do(plain("POST", "/v1/events", "no-such-token-0123456789")).errorCode())
	want(t, "FORBIDDEN", s.do(plain("POST", "/v1/events", readerToken)).errorCode())
	want(t, "UNSUPPORTED_MEDIA_TYPE", s.do(plain("POST", "/v1/events", ingestToken)).errorCode())
	want(t, "BAD_JSON", s.post("/v1/events", ingestToken, notJSON).errorCode())
	want(t, "BAD_EVENT", s.post("/v1/events", ingestToken, `{"ops":[]}`).errorCode())
	// An oversized body is not read for a caller who may not send it.
	big := strings.Repeat(" ", api.MaxBody+1)
	want(t, 401, s.post("/v1/events", "", big).status)
	want(t, 403, s.post("/v1/events", readerToken, big).status)
	want(t, 413, s.post("/v1/events", ingestToken, big).status)
	// In a query: the body, the text, the parameters, the syntax, the role for the
	// statements, and then the statements one by one.
	want(t, "BAD_REQUEST", s.post("/v1/query", readerToken, `{"params":[1]}`).errorCode())
	want(t, "BAD_JSON", s.post("/v1/query", readerToken, `{"q":"SELEKT","params":[1]}`).errorCode())
	want(t, "SYNTAX_ERROR", s.post("/v1/query", readerToken, `{"q":"FORK SCENARIO 'p' FROM LATEST; SELEKT"}`).errorCode())
	want(t, "FORBIDDEN", s.post("/v1/query", readerToken, `{"q":"SELECT AGG_ZONE('nowhere','demand'); FORK SCENARIO 'p' FROM LATEST"}`).errorCode())
	want(t, "UNKNOWN_ZONE", s.post("/v1/query", analystToken, `{"q":"SELECT AGG_ZONE('nowhere','demand'); FORK SCENARIO 'p' FROM LATEST"}`).errorCode())
	want(t, 200, s.query(analystToken, "FORK SCENARIO 'p' FROM LATEST").status, "no statement of a refused script ran")
}

// Results are written with their fields in the order of the result contract, and text is
// written as it is: no escaping of the characters that matter in HTML only.
func TestAnswersAreWrittenAsJavaWroteThem(t *testing.T) {
	s := start(t)
	r := s.query(readerToken, "SELECT AGG_ZONE('zone_A','cooling_demand')")
	if !strings.HasPrefix(r.raw, `{"results":[{"op":"AGG_ZONE","snapshot":"V1","topology":"T1","layout":"E`) ||
		!strings.Contains(r.raw, `"stale":false,"latest":"V1/T1","computedAt":`) ||
		!strings.HasSuffix(r.raw, `"zone":"zone_A","metric":"cooling_demand","inputs":"observed","value":190,"unit":"L/min","quality":"complete","status":"valid","detail":{"members":3,"usable":3,"missing":0,"uncertain":0,"source":"zone_sum_cache"}}]}`) {
		t.Errorf("the answer to a query is %s", r.raw)
	}
	odd := s.query(analystToken, "FORK SCENARIO '<b>&\u00e9\u2028' FROM LATEST; SELECT AGG_ZONE('<script>','demand')")
	want(t, 404, odd.status)
	// (The line separator U+2028 is the one character both versions write as an escape.)
	if !strings.Contains(odd.raw, `"message":"no zone '<script>' in T1"`) || !strings.Contains(odd.raw, "\"scenario\":\"<b>&\u00e9\\u2028\"") {
		t.Errorf("text was not written as it is: %s", odd.raw)
	}
	if strings.HasSuffix(odd.raw, "\n") || strings.HasSuffix(r.raw, "\n") {
		t.Error("an answer ends with a line feed")
	}
	want(t, strconv.Itoa(len(r.raw)), r.header.Get("Content-Length"))
	snap := s.call("GET", "/v1/snapshot", readerToken)
	if !strings.HasPrefix(snap.raw, `{"snapshot":"V1","topology":"T1","layout":"E`) {
		t.Errorf("the snapshot is described as %s", snap.raw)
	}
	for _, key := range []string{"policy", "assets", "links", "zones", "blockNodes", "verifiedTree", "treeReason", "watermark", "persistent", "scenarios", "scenarioBytes", "retainedVersions", "stats", "health", "recovery", "accessLog"} {
		if _, has := snap.body[key]; !has {
			t.Errorf("the snapshot has no %s: %s", key, snap.raw)
		}
	}
	// What the routes without a body answer.
	versions := s.call("GET", "/v1/versions", readerToken)
	if !strings.HasPrefix(versions.raw, `{"versions":[{`) {
		t.Errorf("the versions are %s", versions.raw)
	}
	want(t, `{"corrections":[]}`, s.call("GET", "/v1/corrections", readerToken).raw)
	if layout := s.call("GET", "/v1/layout", readerToken); !strings.HasPrefix(layout.raw, `{"op":"SHOW_LAYOUT","snapshot":"V1",`) {
		t.Errorf("the layout is %s", layout.raw)
	}
}

// A checkpoint over HTTP, on a database with a data directory.
func TestACheckpointIsWrittenOverHTTP(t *testing.T) {
	dir := t.TempDir()
	s := start(t, func(su *setup) { su.config = func(c *engine.Config) { c.Dir = dir } })
	r := s.call("POST", "/v1/checkpoint", adminToken)
	want(t, 200, r.status, r.raw)
	if lsn, ok := r.body["lsn"].(float64); !ok || lsn < 1 {
		t.Errorf("the checkpoint answered %s", r.raw)
	}
	want(t, 200, s.post("/v1/checkpoint", adminToken, "{}").status)
	want(t, "BAD_JSON", s.post("/v1/checkpoint", adminToken, "[]").errorCode())
	want[any](t, true, s.call("GET", "/v1/snapshot", readerToken).body["persistent"])
	if entries, err := os.ReadDir(dir); err != nil || len(entries) == 0 {
		t.Errorf("the data directory holds %d files (%v)", len(entries), err)
	}
}

// A batch of more readings than the database takes is refused by its size.
func TestABatchOfTooManyReadingsIsRefused(t *testing.T) {
	// The demo model comes with eight readings in one batch.
	s := start(t, func(su *setup) { su.config = func(c *engine.Config) { c.MaxEventsPerBatch = 8 } })
	var nine, eight []any
	for i := 0; i < 9; i++ {
		e := event("b"+strconv.Itoa(i), "EQ-X", "demand", demoT0+int64(i)+1, 100+i, "L/min", "")
		nine = append(nine, e)
		if i < 8 {
			eight = append(eight, e)
		}
	}
	r := s.post("/v1/events", ingestToken, events(t, nine...))
	want(t, 400, r.status)
	want(t, "BATCH_TOO_LARGE", r.errorCode())
	want(t, "a batch may hold at most 8 events", r.errorMessage())
	want(t, "V1", s.db.Current().Token.Snapshot())
	// Also when the rest of the batch is not even made of readings.
	r = s.post("/v1/events", ingestToken, events(t, append(nine, 5, "x")...))
	want(t, "BATCH_TOO_LARGE", r.errorCode())
	// Among the readings the database would take, one that is not a reading is refused as such.
	r = s.post("/v1/events", ingestToken, events(t, eight[0], 5, eight[2], eight[1]))
	want(t, "BAD_EVENT", r.errorCode())
	want(t, "V1", s.db.Current().Token.Snapshot())
	ok := s.post("/v1/events", ingestToken, events(t, eight...))
	want(t, 200, ok.status, ok.raw)
	want[any](t, 8.0, ok.body["applied"])
	// The audit trail counts the readings that were read: one more than the database takes.
	trail := lines(t, s.auditFile)
	if e := parseLine(t, trail[0]); e["status"] != 400.0 || e["note"] != nil {
		t.Errorf("the refused batch was audited as %s", trail[0])
	}
	if e := parseLine(t, trail[3]); e["status"] != 200.0 || e["note"] != "events=8" {
		t.Errorf("the batch was audited as %s", trail[3])
	}
}

// The limits a server has unless a test shortens them.
func TestTheLimitsOfAServer(t *testing.T) {
	db := testDB(t)
	audit := openAudit(t, "")
	for _, c := range []struct{ workers, reads, writes int }{{0, 2, 2}, {-5, 2, 2}, {1, 2, 2}, {2, 2, 2}, {4, 4, 2}, {5, 5, 2}, {6, 6, 3}, {64, 64, 32}} {
		srv, err := api.New(db, testAuth(t), audit, api.Options{Addr: "127.0.0.1:0", Workers: c.workers})
		if err != nil {
			t.Fatal(err)
		}
		reads, writes := srv.WorkPlacesForTest()
		if reads != c.reads || writes != c.writes {
			t.Errorf("%d workers give %d reads and %d writes, want %d and %d", c.workers, reads, writes, c.reads, c.writes)
		}
		busy, header, read, write, idle, headerBytes, connections := srv.DefaultLimitsForTest()
		if busy != 30*time.Second || header != 10*time.Second || read != 60*time.Second || write != 15*time.Minute || idle != 120*time.Second || headerBytes != 64*1024 || connections != 1024 {
			t.Errorf("the limits are %v %v %v %v %v %d %d", busy, header, read, write, idle, headerBytes, connections)
		}
		want(t, 0, srv.Port())
		want(t, "127.0.0.1:0", srv.Addr())
		if err := srv.Close(); err != nil {
			t.Errorf("closing a server that was never started: %v", err)
		}
		if err := srv.Start(); err == nil {
			t.Error("a closed server was started")
		}
	}
	for _, c := range []struct {
		what string
		make func() (*api.Server, error)
	}{
		{"no database", func() (*api.Server, error) { return api.New(nil, testAuth(t), audit, api.Options{Addr: "127.0.0.1:0"}) }},
		{"no auth", func() (*api.Server, error) { return api.New(db, nil, audit, api.Options{Addr: "127.0.0.1:0"}) }},
		{"no audit", func() (*api.Server, error) { return api.New(db, testAuth(t), nil, api.Options{Addr: "127.0.0.1:0"}) }},
		{"no address", func() (*api.Server, error) { return api.New(db, testAuth(t), audit, api.Options{}) }},
		{"an address without a port", func() (*api.Server, error) { return api.New(db, testAuth(t), audit, api.Options{Addr: "127.0.0.1"}) }},
	} {
		if srv, err := c.make(); err == nil || srv != nil {
			t.Errorf("%s: a server was made", c.what)
		}
	}
	// Without tokens the only protection is that the server listens on loopback: no server is
	// made for another address. With tokens the address is the operator's choice.
	for _, addr := range []string{":0", "0.0.0.0:0", "[::]:0", "192.0.2.1:7420", "plantflow.example:7420", "localhost.example:1"} {
		if srv, err := api.New(db, api.Insecure(), audit, api.Options{Addr: addr}); err == nil || srv != nil {
			t.Errorf("a server without authentication was made for %s", addr)
		}
		if _, err := api.New(db, testAuth(t), audit, api.Options{Addr: addr}); err != nil {
			t.Errorf("a server with tokens for %s: %v", addr, err)
		}
	}
	for _, addr := range []string{"127.0.0.1:0", "127.9.8.7:0", "localhost:0", "LocalHost:7420", "[::1]:0"} {
		if _, err := api.New(db, api.Insecure(), audit, api.Options{Addr: addr}); err != nil {
			t.Errorf("a server without authentication for %s: %v", addr, err)
		}
	}
	// An address that cannot be bound is an error of Start, and the server can still be closed.
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	srv, err := api.New(db, testAuth(t), audit, api.Options{Addr: taken.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(); err == nil {
		t.Error("a server started on an address that is taken")
	}
	if err := srv.Close(); err != nil {
		t.Error(err)
	}
}

// Start, Port, Addr and Close.
func TestAServerStartsOnceAndClosesGracefully(t *testing.T) {
	entered := make(chan struct{})
	s := start(t, func(su *setup) {
		su.before = func(srv *api.Server) {
			srv.AddRouteForTest("/v1/slow", "GET", "reader", false, func() (int, any) {
				close(entered)
				time.Sleep(400 * time.Millisecond)
				return 200, map[string]any{"done": true}
			})
		}
	})
	if s.api.Port() <= 0 || s.api.Addr() != "127.0.0.1:"+strconv.Itoa(s.api.Port()) {
		t.Errorf("the server says it listens on %s, port %d", s.api.Addr(), s.api.Port())
	}
	if err := s.api.Start(); err == nil {
		t.Error("a server was started twice")
	}
	// A request that is running when the server is closed is still answered.
	answer := make(chan resp, 1)
	go func() { answer <- s.call("GET", "/v1/slow", readerToken) }()
	<-entered
	begin := time.Now()
	if err := s.api.Close(); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(begin); took < 200*time.Millisecond || took > 5*time.Second {
		t.Errorf("closing took %v", took)
	}
	select {
	case r := <-answer:
		want(t, 200, r.status)
		want(t, `{"done":true}`, r.raw)
	case <-time.After(5 * time.Second):
		t.Fatal("the running request was not answered")
	}
	// Nothing listens any more.
	if c, err := net.DialTimeout("tcp", s.api.Addr(), time.Second); err == nil {
		_ = c.Close()
		t.Error("a closed server still accepts connections")
	}
	if err := s.api.Close(); err != nil {
		t.Errorf("closing twice: %v", err)
	}
	if err := s.api.Start(); err == nil {
		t.Error("a closed server was started again")
	}
}

// Close does not wait for ever: connections that are still open after the time of grace are
// closed.
func TestCloseDoesNotWaitForEverForARunningRequest(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	s := start(t, func(su *setup) {
		su.before = func(srv *api.Server) {
			srv.SetLimitsForTest(api.TestLimits{ShutdownGrace: 300 * time.Millisecond})
			srv.AddRouteForTest("/v1/stuck", "GET", "reader", false, func() (int, any) {
				close(entered)
				<-release
				return 200, map[string]any{}
			})
		}
	})
	defer close(release)
	failed := make(chan error, 1)
	go func() {
		res, err := s.client.Do(s.request("GET", "/v1/stuck", readerToken, nil))
		if err == nil {
			_ = res.Body.Close()
		}
		failed <- err
	}()
	<-entered
	begin := time.Now()
	if err := s.api.Close(); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(begin); took < 250*time.Millisecond || took > 5*time.Second {
		t.Errorf("closing took %v", took)
	}
	select {
	case err := <-failed:
		if err == nil {
			t.Error("the stuck request was answered")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the connection of the stuck request was not closed")
	}
}

// keepAlive sends requests on one connection and reads each answer.
type keepAlive struct {
	t testing.TB
	c net.Conn
	r *bufio.Reader
}

func (s *server) dial() *keepAlive {
	s.t.Helper()
	c, err := net.Dial("tcp", strings.TrimPrefix(s.base, "http://"))
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { _ = c.Close() })
	return &keepAlive{t: s.t, c: c, r: bufio.NewReader(c)}
}

// get sends a GET and returns the status, or an error if no answer came in time.
func (k *keepAlive) get(path, token string, timeout time.Duration) (int, error) {
	k.t.Helper()
	_ = k.c.SetDeadline(time.Now().Add(timeout))
	auth := ""
	if token != "" {
		auth = "Authorization: Bearer " + token + "\r\n"
	}
	if _, err := io.WriteString(k.c, "GET "+path+" HTTP/1.1\r\nHost: 127.0.0.1\r\n"+auth+"\r\n"); err != nil {
		return 0, err
	}
	return k.answer(timeout)
}

// answer reads one answer.
func (k *keepAlive) answer(timeout time.Duration) (int, error) {
	_ = k.c.SetDeadline(time.Now().Add(timeout))
	res, err := http.ReadResponse(k.r, nil)
	if err != nil {
		return 0, err
	}
	_, err = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	return res.StatusCode, err
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// Many callers at once, of every kind: nothing is lost, nothing is mixed up, and the race
// detector sees the server from many goroutines.
func TestManyCallersAtOnce(t *testing.T) {
	s := start(t, func(su *setup) { su.workers = 3 })
	var wg sync.WaitGroup
	for g := 0; g < 12; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				switch (g + i) % 6 {
				case 0:
					r := s.query(readerToken, "SELECT AGG_ZONE('zone_B','cooling_demand')")
					if r.status != 200 || r.result(t, 0)["value"] != 100.0 {
						t.Errorf("zone_B: %s", r.raw)
					}
				case 1:
					name := "g" + strconv.Itoa(g) + "i" + strconv.Itoa(i)
					r := s.query(analystToken, "FORK SCENARIO '"+name+"' FROM LATEST; PATCH SCENARIO '"+name+"' SET demand('EQ-P') = "+strconv.Itoa(g)+"; SELECT AGG_ZONE('zone_B','demand') IN SCENARIO '"+name+"'; DROP SCENARIO '"+name+"'")
					if r.status != 200 || r.result(t, 2)["value"] != float64(g+30) {
						t.Errorf("scenario %s: %s", name, r.raw)
					}
				case 2:
					r := s.post("/v1/events", ingestToken, events(t, event("m"+strconv.Itoa(g)+"-"+strconv.Itoa(i), "EQ-X", "temperature", demoT0+int64(g*100+i), 20+g, "degC", "")))
					if r.status != 200 {
						t.Errorf("events: %s", r.raw)
					}
				case 3:
					if r := s.call("GET", "/v1/snapshot", readerToken); r.status != 200 || r.body["assets"] != 8.0 {
						t.Errorf("snapshot: %s", r.raw)
					}
				case 4:
					if r := s.call("GET", "/v1/audit", adminToken); r.status != 200 {
						t.Errorf("audit: %s", r.raw)
					}
				case 5:
					if r := s.call("GET", "/v1/versions", ""); r.status != 401 {
						t.Errorf("no token: %s", r.raw)
					}
				}
			}
		}(g)
	}
	wg.Wait()
	want[any](t, 190.0, s.query(readerToken, "SELECT AGG_ZONE('zone_A','cooling_demand')").result(t, 0)["value"])
	// Every request was audited: 300 of them, and the one just made.
	want(t, 301, len(lines(t, s.auditFile)))
}
