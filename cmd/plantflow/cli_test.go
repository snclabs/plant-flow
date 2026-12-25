package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/snclabs/plant-flow/internal/bench"
	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/gen"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/testkit"
)

// The tests of the Java class CliTest: the packaged program, started as a real process. (The
// Java tests started the built jar; these start the binary that TestMain built.)

func TestVersionHelpAndUsageErrors(t *testing.T) {
	tmp := t.TempDir()
	v := cli(t, "version")
	if v.exit != 0 || strings.TrimSpace(v.out) != "plantflow "+releaseVersion() {
		t.Errorf("version: status %d, output %q, want plantflow %s", v.exit, v.out, releaseVersion())
	}
	h := cli(t, "--help")
	if h.exit != 0 || !strings.Contains(h.out, "plantflow serve") {
		t.Errorf("--help: status %d, output %q", h.exit, h.out)
	}
	exits := func(want int, why string, args ...string) result {
		t.Helper()
		r := cli(t, args...)
		if r.exit != want {
			t.Errorf("plantflow %s: status %d, want %d%s\n%s%s", strings.Join(args, " "), r.exit, want, why, r.out, r.err)
		}
		return r
	}
	contains := func(text, what string) {
		t.Helper()
		if !strings.Contains(text, what) {
			t.Errorf("%q is missing in %q", what, text)
		}
	}
	exits(2, "")
	bad := exits(2, "", "frobnicate")
	contains(bad.err, "unknown command")
	exits(2, ": serving without authentication settings must be refused", "serve")
	open := exits(2, "", "serve", "--insecure-no-auth", "--bind", "0.0.0.0")
	contains(open.err, "loopback")
	exits(2, "", "serve", "--insecure-no-auth", "--colour", "blue")
	exits(2, "", "serve", "--insecure-no-auth", "--port")
	exits(2, "", "serve", "--insecure-no-auth", "--policy", "spiral")
	exits(2, "", "query", "SHOW LAYOUT")
	noTokens := exits(1, "", "serve", "--tokens", filepath.Join(tmp, "missing.json"))
	contains(noTokens.err, "no such tokens file")
	// An argument that no command takes is a mistake, not something to ignore.
	extra := exits(2, "", "serve", "--insecure-no-auth", "extra")
	contains(extra.err, "unexpected argument")
	exits(2, "", "bench", "oops")
	sh := exits(0, "", "serve", "--help")
	contains(sh.out, "plantflow serve")
	exits(2, "", "serve", "--insecure-no-auth", "--port", "70000")
	exits(2, "", "query", "--addr", "not an address", "SHOW LAYOUT")
	exits(2, "", "bench", "--hotspot", "much")
	exits(2, "", "bench", "--zoning", "diagonal")
	// Nobody listens there: a message, not a null.
	refused := exits(1, "", "query", "--addr", "127.0.0.1:1", "SHOW LAYOUT")
	contains(refused.err, "cannot reach the server")
}

func TestTheDemoRunsTheStatementsOfTheDesignDocument(t *testing.T) {
	d := cli(t, "demo")
	if d.exit != 0 {
		t.Fatalf("demo: status %d\n%s", d.exit, d.err)
	}
	lines := strings.Split(strings.TrimSuffix(d.out, "\n"), "\n")
	if len(lines) != 16 {
		t.Fatalf("demo printed %d lines, want 16:\n%s", len(lines), d.out)
	}
	if !strings.HasPrefix(lines[0], "-- TRACE CONNECTIONS") {
		t.Errorf("the first line is %q", lines[0])
	}
	agg := parse(t, lines[3])
	if agg["value"] != json.Number("190") || agg["unit"] != "L/min" || agg["snapshot"] != "V1" {
		t.Errorf("the zone sum is %v %v at %v, want 190 L/min at V1", agg["value"], agg["unit"], agg["snapshot"])
	}
	if got := parse(t, lines[9])["status"]; got != "valid" {
		t.Errorf("the model run of the scenario has status %v, want valid", got)
	}
	if got := parse(t, lines[11])["value"]; got != json.Number("200") {
		t.Errorf("the zone sum of the scenario is %v, want 200", got)
	}
}

func TestAServerKeepsItsDataAcrossAStopAndTheQueryClientReachesIt(t *testing.T) {
	tmp := t.TempDir()
	data := filepath.Join(tmp, "data")
	admin := "cli-admin-token-0123456789"
	reader := "cli-reader-token-0123456789"
	tokens := testkit.WritePrivate(t, filepath.Join(tmp, "tokens.json"), toJSON(t, map[string]any{"tokens": []any{
		map[string]any{"name": "root", "token": admin, "roles": []string{"admin"}},
		map[string]any{"name": "ro", "token": reader, "roles": []string{"reader"}},
	}}))
	// Parameters and tokens go through files: a JSON argument does not survive every shell and
	// operating system unchanged, and a token on the command line shows in the process list.
	params := filepath.Join(tmp, "params.json")
	if err := os.WriteFile(params, []byte(toJSON(t, map[string]any{"p": map[string]any{"EQ-X": 500}})), 0o644); err != nil {
		t.Fatal(err)
	}
	lineSeparator := "\n"
	if runtime.GOOS == "windows" {
		lineSeparator = "\r\n"
	}
	adminFile := testkit.WritePrivate(t, filepath.Join(tmp, "admin.token"), admin+lineSeparator)
	for round := 0; round < 2; round++ {
		policy := "dfs"
		if round == 1 {
			policy = "rcm"
		}
		// Port 0: the system picks a free one, and the server says which in its first line.
		server := startServer(t, "--data", data, "--port", "0", "--tokens", tokens, "--demo", "--policy", policy)
		addr := server.addr()
		if status, body := request(t, "GET", "http://"+addr+"/healthz", "", ""); status != 200 {
			t.Fatalf("the server did not start: /healthz answered %d %s\n%s%s", status, body, server.out, server.err)
		}
		if round == 0 {
			// A reading and a scenario; only the reading may survive the restart.
			q := cli(t, "query", "--addr", addr, "--token-file", adminFile, "--params-file", params,
				"FORK SCENARIO 'tmp' FROM LATEST; PATCH SCENARIO 'tmp' SET demand = :p; SELECT AGG_ZONE('zone_A','cooling_demand') IN SCENARIO 'tmp'")
			if q.exit != 0 {
				t.Fatalf("query: status %d\n%s%s", q.exit, q.out, q.err)
			}
			if !strings.Contains(q.out, `"value":590`) {
				t.Errorf("the zone sum of the scenario is not 590:\n%s", q.out)
			}
			if status, body := request(t, "POST", "http://"+addr+"/v1/events", admin, reading(t, "cli-1", "EQ-X", 60)); status != 200 {
				t.Fatalf("POST /v1/events: %d %s", status, body)
			}
			if badAddr := cli(t, "query", "--addr", addr+"/healthz?x=", "--token", admin, "SHOW LAYOUT"); badAddr.exit != 2 {
				t.Errorf("an address may not choose the route: status %d\n%s%s", badAddr.exit, badAddr.out, badAddr.err)
			}
			if both := cli(t, "query", "--addr", addr, "--params", "{}", "--params-file", params, "SHOW LAYOUT"); both.exit != 2 {
				t.Errorf("--params with --params-file: status %d, want 2", both.exit)
			}
			if denied := cli(t, "query", "--addr", addr, "--token", reader, "FORK SCENARIO 'x' FROM LATEST"); denied.exit != 1 || !strings.Contains(denied.out, "FORBIDDEN") {
				t.Errorf("a reader forking a scenario: status %d, want 1 and FORBIDDEN\n%s", denied.exit, denied.out)
			}
			if none := cli(t, "query", "--addr", addr, "SHOW LAYOUT"); none.exit != 1 || !strings.Contains(none.out, "UNAUTHENTICATED") {
				t.Errorf("a query without a token: status %d, want 1 and UNAUTHENTICATED\n%s", none.exit, none.out)
			}
		} else {
			q := cli(t, "query", "--addr", addr, "--token", reader, "SELECT AGG_ZONE('zone_A','cooling_demand'); SHOW LAYOUT")
			if q.exit != 0 {
				t.Fatalf("query: status %d\n%s%s", q.exit, q.out, q.err)
			}
			results := parse(t, q.out)["results"].([]any)
			first := results[0].(map[string]any)
			if first["value"] != json.Number("150") {
				t.Errorf("the committed reading was lost: zone_A is %v, want 150", first["value"])
			}
			if first["snapshot"] != "V2" {
				t.Errorf("the snapshot is %v, want V2", first["snapshot"])
			}
			if got := results[1].(map[string]any)["detail"].(map[string]any)["policy"]; got != "rcm" {
				t.Errorf("the layout policy after the restart is %v, want rcm", got)
			}
			if sc := cli(t, "query", "--addr", addr, "--token", admin, "SHOW SCENARIOS"); !strings.Contains(sc.out, `"value":[]`) {
				t.Errorf("a scenario survived the restart: %s", sc.out)
			}
		}
		// The Java test destroyed the process and only waited for its end. Here the end must
		// also be a clean one: everything closed, status 0.
		server.stopCleanly(syscall.SIGTERM)
	}
	// The audit trail was written next to the data, and holds no token.
	audit, err := os.ReadFile(filepath.Join(data, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(audit), `"principal":"root"`) {
		t.Errorf("the audit trail does not name the caller:\n%s", audit)
	}
	if strings.Contains(string(audit), admin) || strings.Contains(string(audit), reader) {
		t.Errorf("the audit trail holds a token:\n%s", audit)
	}
}

func TestTheBenchmarkRunsAndChecksItsOwnResults(t *testing.T) {
	tmp := t.TempDir()
	md := filepath.Join(tmp, "bench.md")
	jsonFile := filepath.Join(tmp, "bench.json")
	b := cli(t, "bench", "--shape", "ring", "--nodes", "3000", "--zones", "8", "--queries", "100", "--scenarios", "1,8", "--markdown", md, "--json", jsonFile)
	if b.exit != 0 {
		t.Fatalf("bench: status %d\n%s", b.exit, b.err)
	}
	if !strings.Contains(b.out, "| random |") || !strings.Contains(b.out, "| access_weighted |") {
		t.Errorf("the table of the layouts is missing:\n%s", b.out)
	}
	written, err := os.ReadFile(md)
	if err != nil {
		t.Fatal(err)
	}
	if string(written) != b.out {
		t.Errorf("--markdown wrote something else than was printed:\n%s\n---\n%s", written, b.out)
	}
	text, err := os.ReadFile(jsonFile)
	if err != nil {
		t.Fatal(err)
	}
	report := parse(t, string(text))
	if report["resultsIdenticalAcrossLayouts"] != true {
		t.Errorf("resultsIdenticalAcrossLayouts = %v", report["resultsIdenticalAcrossLayouts"])
	}
	if layouts, _ := report["layouts"].([]any); len(layouts) != 6 {
		t.Errorf("the report has %d layouts, want 6", len(layouts))
	}
	if cube := cli(t, "bench", "--shape", "cube"); cube.exit != 2 {
		t.Errorf("bench --shape cube: status %d, want 2\n%s", cube.exit, cube.err)
	}
}

func TestBenchmarkAndGeneratorsInProcess(t *testing.T) {
	t.Run("benchmark", func(t *testing.T) {
		if raceEnabled {
			// Three full runs with their warm-up take minutes under the race detector. The
			// same assertions run under it in internal/bench, with the warm-up cut short
			// through a hook that only the tests of that package have.
			t.Skip("under the race detector the benchmark is checked by the tests of internal/bench")
		}
		for _, shape := range []string{"tree", "ring", "mesh"} {
			o := bench.DefaultOptions()
			o.Shape = shape
			o.Nodes = 2000
			o.Zones = 9
			o.Queries = 60
			o.BlockNodes = 64
			o.Scenarios = []int{1, 9}
			report, err := bench.Run(o)
			if err != nil {
				t.Fatalf("%s: %v", shape, err)
			}
			if got := report.Get("resultsIdenticalAcrossLayouts"); got != true {
				t.Errorf("%s: resultsIdenticalAcrossLayouts = %v", shape, got)
			}
			a4, _ := report.Get("a4").(*engine.OrderedMap)
			incremental, _ := a4.Get("incrementalAggregate").(*engine.OrderedMap)
			if got := incremental.Get("equalToFullRecomputation"); got != true {
				t.Errorf("%s: equalToFullRecomputation = %v", shape, got)
			}
			solver, _ := a4.Get("solver").(*engine.OrderedMap)
			if got := solver.Get("status"); got != "valid" {
				t.Errorf("%s: the reference model has status %v, want valid", shape, got)
			}
			md := bench.Markdown(report)
			if !strings.Contains(md, "### "+shape) {
				t.Errorf("%s: the markdown lacks its heading:\n%s", shape, md)
			}
			if got, want := !strings.Contains(md, "not a tree"), shape == "tree"; got != want {
				t.Errorf("%s: the markdown says \"not a tree\": %v", shape, !got)
			}
		}
	})
	// Generated networks are valid, connected, and zoned as asked.
	network := func(net *gen.Network, err error) *gen.Network {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return net
	}
	nets := []*gen.Network{
		network(gen.Tree(1000, 4, 16, 1, gen.Aligned)),
		network(gen.Ring(1000, 5, 7, 1, gen.Aligned)),
		network(gen.Mesh(20, 30, 9, 1, gen.Aligned)),
	}
	for i, net := range nets {
		top := testkit.Topology(t, net.Ops)
		l, err := layout.Build(top, layout.DFSOrder(top), layout.DFS, 1, 64)
		if err != nil {
			t.Fatalf("network %d: %v", i, err)
		}
		if roots := layout.Roots(top); len(roots) != 1 {
			t.Errorf("network %d: the network must be one component, has %d", i, len(roots))
		}
		if len(net.Zones) != len(top.Zones) {
			t.Errorf("network %d: %d zones listed, the topology has %d", i, len(net.Zones), len(top.Zones))
		}
		distinct := map[string]bool{}
		for _, id := range net.Equipment {
			distinct[id] = true
		}
		if len(net.Equipment) != len(distinct) {
			t.Errorf("network %d: a piece of equipment is listed twice", i)
		}
		if l.N < 600 {
			t.Errorf("network %d: only %d assets", i, l.N)
		}
		if top.Slot(net.Supply) < 0 {
			t.Errorf("network %d: the supply %q is not an asset", i, net.Supply)
		}
	}
	if !reflect.DeepEqual(network(gen.Tree(50, 2, 4, 3, gen.Aligned)).Ops, network(gen.Tree(50, 2, 4, 3, gen.Aligned)).Ops) {
		t.Error("generation must be repeatable")
	}
	if n := len(gen.Demand(network(gen.Mesh(5, 8, 4, 1, gen.Aligned)), 1, 1, "e")); n != 40 {
		t.Errorf("%d demand events for a mesh of 5 x 8, want 40", n)
	}
}
