package main

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/pql"
)

// plainHTTPWarning is what a server says that listens beyond the machine without TLS.
func plainHTTPWarning(bind string) string {
	return "plantflow: listening on " + bind + " over plain HTTP; tokens and data cross the network unencrypted unless a TLS-terminating proxy is in front (or the server is given --tls-cert and --tls-key)\n"
}

// reopen opens the data directory of a server that has ended. It must succeed at once: the
// server may not have left the directory locked.
func reopen(t *testing.T, dir string) *engine.DB {
	t.Helper()
	cfg := engine.NewConfig()
	cfg.Dir = dir
	db, err := engine.Open(cfg)
	if err != nil {
		t.Fatalf("the data directory cannot be opened after the server ended: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// zoneA returns the demand sum of zone_A of the demo model.
func zoneA(t *testing.T, db *engine.DB) float64 {
	t.Helper()
	results, err := pql.Run(db, "SELECT AGG_ZONE('zone_A','cooling_demand')", nil)
	if err != nil {
		t.Fatal(err)
	}
	return results[0].Num("value")
}

// refused reports whether nobody listens on addr any more.
func refused(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err == nil {
		_ = c.Close()
	}
	return err != nil
}

func TestServeSaysWhereItListensAndStopsWhenAsked(t *testing.T) {
	old := version
	defer func() { version = old }()
	version = "1.2.3"
	s := serveInProcess(t, "--insecure-no-auth", "--port", "0")
	if want := "plantflow 1.2.3 listening on 127.0.0.1:" + s.port + " (no authentication), data in memory, snapshot V0"; s.line != want {
		t.Errorf("the first line is %q, want %q", s.line, want)
	}
	if s.port == "0" {
		t.Error("the first line names port 0, not the port that was bound")
	}
	if status, body := request(t, "GET", "http://"+s.addr()+"/healthz", "", ""); status != 200 {
		t.Errorf("/healthz: %d %s", status, body)
	}
	// Without tokens every caller is an administrator.
	if status, body := request(t, "POST", "http://"+s.addr()+"/v1/query", "", `{"q":"SHOW SNAPSHOT"}`); status != 200 {
		t.Errorf("POST /v1/query: %d %s", status, body)
	}
	if code := s.stop(); code != 0 {
		t.Errorf("serve ended with status %d, want 0", code)
	}
	if !refused(s.addr()) {
		t.Error("the server still listens after it was stopped")
	}
	if said := s.err.String(); said != "" {
		t.Errorf("a server on loopback said %q", said)
	}
	if printed := s.out.String(); printed != s.line+"\n" {
		t.Errorf("the server printed %q, want its first line only", printed)
	}
}

func TestServeNamesItsDataAndLoadsTheDemoOnlyIntoAnEmptyDatabase(t *testing.T) {
	tmp := t.TempDir()
	data := filepath.Join(tmp, "data")
	tokens := tokensFile(t, tmp, "admin", "ingest")
	s := serveInProcess(t, "--data", data, "--tokens", tokens, "--port", "0", "--demo", "--bind", "localhost")
	if want := "plantflow " + version + " listening on localhost:" + s.port + ", data " + data + ", snapshot V1"; s.line != want {
		t.Errorf("the first line is %q, want %q", s.line, want)
	}
	if status, body := request(t, "POST", "http://"+s.addr()+"/v1/events", tokenOf("ingest"), reading(t, "serve-1", "EQ-X", 60)); status != 200 {
		t.Fatalf("POST /v1/events: %d %s", status, body)
	}
	if status, _ := request(t, "POST", "http://"+s.addr()+"/v1/query", "", `{"q":"SHOW SNAPSHOT"}`); status != 401 {
		t.Errorf("a query without a token was answered with %d, want 401", status)
	}
	if code := s.stop(); code != 0 {
		t.Fatalf("serve ended with status %d\n%s", code, s.err)
	}
	// The demo is loaded into an empty database only: the second start finds V2 and leaves it.
	again := serveInProcess(t, "--data", data, "--tokens", tokens, "--port", "0", "--demo")
	if !strings.HasSuffix(again.line, ", data "+data+", snapshot V2") {
		t.Errorf("the first line of the second start is %q, want snapshot V2", again.line)
	}
	if code := again.stop(); code != 0 {
		t.Fatalf("serve ended with status %d\n%s", code, again.err)
	}
	db := reopen(t, data)
	if got := db.Current().Token.Snapshot(); got != "V2" {
		t.Errorf("the data directory holds %s, want V2", got)
	}
	if got := zoneA(t, db); got != 150 {
		t.Errorf("zone_A is %v, want 150", got)
	}
	if said := s.err.String() + again.err.String(); said != "" {
		t.Errorf("the servers said %q", said)
	}
}

func TestServeListensOnAnIPv6AddressWithOrWithoutBrackets(t *testing.T) {
	probe, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skipf("this machine has no IPv6 loopback address: %v", err)
	}
	_ = probe.Close()
	for _, bind := range []string{"::1", "[::1]"} {
		s := serveInProcess(t, "--insecure-no-auth", "--port", "0", "--bind", bind)
		// The line names the address as it was given, as the Java version did.
		if want := "plantflow " + version + " listening on " + bind + ":" + s.port + " (no authentication), data in memory, snapshot V0"; s.line != want {
			t.Errorf("--bind %s: the first line is %q, want %q", bind, s.line, want)
		}
		if status, body := request(t, "GET", "http://[::1]:"+s.port+"/healthz", "", ""); status != 200 {
			t.Errorf("--bind %s: /healthz: %d %s", bind, status, body)
		}
		r := call(nil, "query", "--addr", "[::1]:"+s.port, "SHOW SNAPSHOT")
		if r.exit != 0 || r.err != "" {
			t.Errorf("--bind %s: query: status %d\n%s%s", bind, r.exit, r.out, r.err)
		}
		if code := s.stop(); code != 0 || s.err.String() != "" {
			t.Errorf("--bind %s: serve ended with status %d and said %q", bind, code, s.err)
		}
	}
}

func TestTheDataDirectoryIsCreatedForItsOwnerOnly(t *testing.T) {
	tmp := t.TempDir()
	data := filepath.Join(tmp, "plant", "a", "data")
	s := serveInProcess(t, "--insecure-no-auth", "--port", "0", "--data", data)
	if code := s.stop(); code != 0 {
		t.Fatalf("serve ended with status %d\n%s", code, s.err)
	}
	mode := func(path string) os.FileMode {
		t.Helper()
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return fi.Mode().Perm()
	}
	if fi, err := os.Stat(data); err != nil || !fi.IsDir() {
		t.Fatalf("the data directory was not created: %v", err)
	}
	if runtime.GOOS == "windows" {
		return // the mode of a file does not describe access there
	}
	for _, dir := range []string{data, filepath.Dir(data), filepath.Dir(filepath.Dir(data))} {
		if got := mode(dir); got != 0o700 {
			t.Errorf("%s was created with mode %v, want rwx------", dir, got)
		}
	}
	if got := mode(filepath.Join(data, "audit.log")); got != 0o600 {
		t.Errorf("the audit trail has mode %v, want rw-------", got)
	}
	// A directory that exists is left as it is.
	shared := filepath.Join(tmp, "shared")
	if err := os.Mkdir(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	s = serveInProcess(t, "--insecure-no-auth", "--port", "0", "--data", shared)
	if code := s.stop(); code != 0 {
		t.Fatalf("serve ended with status %d\n%s", code, s.err)
	}
	if got := mode(shared); got != 0o755 {
		t.Errorf("an existing data directory was changed to mode %v", got)
	}
}

func TestServeUsesTheSettingsOfTheCommandLine(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	s := serveInProcess(t, "--insecure-no-auth", "--port", "0", "--data", data, "--demo", "--policy", "ZONE_BLOCKS", "--block-nodes", "16", "--retention", "3")
	status, body := request(t, "POST", "http://"+s.addr()+"/v1/query", "", `{"q":"SHOW LAYOUT"}`)
	if status != 200 {
		t.Fatalf("SHOW LAYOUT: %d %s", status, body)
	}
	detail := parse(t, body)["results"].([]any)[0].(map[string]any)["detail"].(map[string]any)
	if detail["policy"] != "zone_blocks" {
		t.Errorf("the layout policy is %v, want zone_blocks", detail["policy"])
	}
	if !strings.Contains(body, `"blockNodes":16`) {
		t.Errorf("the block size is not 16: %s", body)
	}
	// Three snapshots stay: after five more commits version 1 is gone.
	for i := 0; i < 5; i++ {
		if status, body := request(t, "POST", "http://"+s.addr()+"/v1/events", "", reading(t, "keep-"+strconv.Itoa(i), "EQ-X", float64(60+i))); status != 200 {
			t.Fatalf("POST /v1/events: %d %s", status, body)
		}
	}
	if status, body := request(t, "POST", "http://"+s.addr()+"/v1/query", "", `{"q":"SELECT AGG_ZONE('zone_A','cooling_demand') AT VERSION 1"}`); status == 200 || !strings.Contains(body, "VERSION_NOT_RETAINED") {
		t.Errorf("version 1 is still answered with --retention 3: %d %s", status, body)
	}
	if code := s.stop(); code != 0 || s.err.String() != "" {
		t.Errorf("serve ended with status %d and said %q", code, s.err)
	}
}

// If anything fails after the database was opened, it is closed again before the error is
// reported: the data directory must not stay locked.
func TestAFailureAfterOpeningTheDatabaseLeavesNothingLocked(t *testing.T) {
	tmp := t.TempDir()
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	_, port, _ := net.SplitHostPort(taken.Addr().String())
	garbage := filepath.Join(tmp, "garbage.pem")
	if err := os.WriteFile(garbage, []byte("-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cert, key := selfSigned(t, tmp)
	for name, c := range map[string]struct {
		args []string
		says string
	}{
		"the port is taken":            {[]string{"--port", port}, "plantflow: listen tcp 127.0.0.1:" + port},
		"the certificate is not one":   {[]string{"--port", "0", "--tls-cert", garbage, "--tls-key", key}, "plantflow: cannot load the TLS certificate: "},
		"the key is not one":           {[]string{"--port", "0", "--tls-cert", cert, "--tls-key", garbage}, "plantflow: cannot load the TLS certificate: "},
		"the certificate is not there": {[]string{"--port", "0", "--tls-cert", filepath.Join(tmp, "no.pem"), "--tls-key", key}, "plantflow: no such file: " + filepath.Join(tmp, "no.pem")},
		"the address cannot be bound":  {[]string{"--port", "0", "--bind", "192.0.2.7", "--tls-cert", cert, "--tls-key", key}, "plantflow: listen tcp 192.0.2.7:0"},
	} {
		data := filepath.Join(tmp, strings.ReplaceAll(name, " ", "-"))
		tokens := tokensFile(t, tmp, "admin")
		r := call(nil, append([]string{"serve", "--data", data, "--tokens", tokens, "--demo"}, c.args...)...)
		if r.exit != 1 || !strings.HasPrefix(r.err, c.says) || strings.Count(r.err, "\n") != 1 || r.out != "" {
			t.Errorf("%s: status %d, printed %q, said %q; want status 1 and a line that starts with %q", name, r.exit, r.out, r.err, c.says)
		}
		// In one process a second open of a directory that is still open is refused like one
		// of another process, so this open shows that the first was closed.
		db := reopen(t, data)
		if got := db.Current().Token.Snapshot(); got != "V1" {
			t.Errorf("%s: the data directory holds %s, want the demo model at V1", name, got)
		}
		if err := db.Close(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// What fails before the database is opened leaves nothing behind at all.
	file := filepath.Join(tmp, "a-file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if r := call(nil, "serve", "--insecure-no-auth", "--port", "0", "--data", file); r.exit != 1 || !strings.HasPrefix(r.err, "plantflow: ") || r.out != "" {
		t.Errorf("a data directory that is a file: status %d, said %q", r.exit, r.err)
	}
	if r := call(nil, "serve", "--insecure-no-auth", "--port", "0", "--data", filepath.Join(file, "below")); r.exit != 1 || !strings.HasPrefix(r.err, "plantflow: ") || r.out != "" {
		t.Errorf("a data directory below a file: status %d, said %q", r.exit, r.err)
	}
}

func TestASecondServerOnTheSameDataDirectoryIsRefusedInProcess(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	first := serveInProcess(t, "--insecure-no-auth", "--port", "0", "--data", data, "--demo")
	second := call(nil, "serve", "--insecure-no-auth", "--port", "0", "--data", data)
	if want := "plantflow: the data directory " + data + " is in use by another PlantFlowDB\n"; second.exit != 1 || second.err != want || second.out != "" {
		t.Errorf("the second server: status %d, printed %q, said %q; want status 1 and %q", second.exit, second.out, second.err, want)
	}
	// The first is not disturbed, and after its end the directory is free.
	if status, body := request(t, "POST", "http://"+first.addr()+"/v1/events", "", reading(t, "second-1", "EQ-X", 60)); status != 200 {
		t.Errorf("POST /v1/events to the first server: %d %s", status, body)
	}
	if code := first.stop(); code != 0 {
		t.Fatalf("serve ended with status %d\n%s", code, first.err)
	}
	third := serveInProcess(t, "--insecure-no-auth", "--port", "0", "--data", data)
	if !strings.HasSuffix(third.line, "snapshot V2") {
		t.Errorf("the first line after the restart is %q, want snapshot V2", third.line)
	}
	if code := third.stop(); code != 0 {
		t.Errorf("serve ended with status %d\n%s", code, third.err)
	}
}

func TestASecondServerOnTheSameDataDirectoryIsRefused(t *testing.T) {
	tmp := t.TempDir()
	data := filepath.Join(tmp, "data")
	tokens := tokensFile(t, tmp, "admin")
	first := startServer(t, "--data", data, "--port", "0", "--tokens", tokens, "--demo")
	second := execute(t, serverBinary, nil, "serve", "--data", data, "--port", "0", "--tokens", tokens)
	if second.exit != 1 || !strings.Contains(second.err, "in use") || second.out != "" {
		t.Errorf("the second server: status %d, printed %q, said %q; want status 1 and \"in use\"", second.exit, second.out, second.err)
	}
	if want := "plantflow: the data directory " + data + " is in use by another PlantFlowDB\n"; second.err != want {
		t.Errorf("the second server said %q, want %q", second.err, want)
	}
	if status, body := request(t, "GET", "http://"+first.addr()+"/healthz", "", ""); status != 200 {
		t.Errorf("the first server no longer answers: %d %s", status, body)
	}
	first.stopCleanly(syscall.SIGTERM)
	// Now the directory is free.
	third := startServer(t, "--data", data, "--port", "0", "--tokens", tokens)
	third.stopCleanly(syscall.SIGTERM)
}

// SIGTERM and SIGINT close the server, the database and the audit trail: status 0, the data
// directory can be opened again at once, and it holds the last commit.
func TestAStopSignalClosesEverythingAndKeepsTheLastCommit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot send a signal to another process")
	}
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		t.Run(sig.String(), func(t *testing.T) {
			tmp := t.TempDir()
			data := filepath.Join(tmp, "data")
			tokens := tokensFile(t, tmp, "ingest", "reader")
			server := startServer(t, "--data", data, "--port", "0", "--tokens", tokens, "--demo")
			status, body := request(t, "POST", "http://"+server.addr()+"/v1/events", tokenOf("ingest"), reading(t, "last-1", "EQ-X", 60))
			if status != 200 || parse(t, body)["snapshot"] != "V2" {
				t.Fatalf("POST /v1/events: %d %s", status, body)
			}
			if code := server.stop(sig); code != 0 {
				t.Fatalf("the server ended with status %d after %v, want 0\n%s", code, sig, server.err)
			}
			if said := server.err.String(); said != "" {
				t.Errorf("the server said %q while it stopped", said)
			}
			if printed := server.out.String(); printed != server.line+"\n" {
				t.Errorf("the server printed %q, want its first line only", printed)
			}
			// At once: no waiting for a lock to go away.
			db := reopen(t, data)
			if got := db.Current().Token.Snapshot(); got != "V2" {
				t.Errorf("the data directory holds %s, want the last commit V2", got)
			}
			if got := zoneA(t, db); got != 150 {
				t.Errorf("zone_A is %v, want 150: the last commit was lost", got)
			}
			if !refused(server.addr()) {
				t.Error("something still listens on the port of the server")
			}
			// The audit trail was closed with the request in it.
			audit, err := os.ReadFile(filepath.Join(data, "audit.log"))
			if err != nil || !strings.Contains(string(audit), `"path":"/v1/events"`) || !strings.HasSuffix(string(audit), "\n") {
				t.Errorf("the audit trail does not end with the request: %v\n%s", err, audit)
			}
		})
	}
}

// A request that is being answered when the signal comes is answered, not cut off.
func TestAStopSignalLetsARunningRequestFinish(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot send a signal to another process")
	}
	server := startServer(t, "--insecure-no-auth", "--port", "0", "--demo")
	// A request whose head has arrived and whose body has not is a running request.
	c, err := net.DialTimeout("tcp", server.addr(), 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	body := `{"q":"SELECT AGG_ZONE('zone_A','cooling_demand')"}`
	head := "POST /v1/query HTTP/1.1\r\nHost: " + server.addr() + "\r\nContent-Type: application/json\r\nConnection: close\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n"
	if _, err := c.Write([]byte(head + body[:10])); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // let the server read the head
	if err := server.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // let the server begin to close
	if _, err := c.Write([]byte(body[10:])); err != nil {
		t.Fatalf("the connection of the running request was closed: %v", err)
	}
	_ = c.SetReadDeadline(time.Now().Add(30 * time.Second))
	answer := make([]byte, 0, 4096)
	buf := make([]byte, 4096)
	for {
		n, err := c.Read(buf)
		answer = append(answer, buf[:n]...)
		if err != nil {
			break
		}
	}
	if !strings.HasPrefix(string(answer), "HTTP/1.1 200 ") || !strings.Contains(string(answer), `"value":190`) {
		t.Errorf("the running request was answered with %q", answer)
	}
	select {
	case <-server.exited:
	case <-time.After(stopTimeout):
		t.Fatal("the server did not stop")
	}
	noRace(t, server.err.String())
	if code := server.cmd.ProcessState.ExitCode(); code != 0 {
		t.Errorf("the server ended with status %d, want 0\n%s", code, server.err)
	}
}

func TestServeWithTLSAnswersTheQueryClient(t *testing.T) {
	tmp := t.TempDir()
	cert, key := selfSigned(t, tmp)
	tokens := tokensFile(t, tmp, "reader")
	token := testWriteToken(t, tmp, tokenOf("reader"))
	server := startServer(t, "--port", "0", "--tokens", tokens, "--demo", "--tls-cert", cert, "--tls-key", key)
	if !strings.HasSuffix(server.line, ", data in memory, snapshot V1, TLS") {
		t.Errorf("the first line is %q, want it to end with TLS", server.line)
	}
	q := cli(t, "query", "--addr", server.addr(), "--tls", "--ca-file", cert, "--token-file", token, "SELECT AGG_ZONE('zone_A','cooling_demand')")
	if q.exit != 0 || !strings.Contains(q.out, `"value":190`) || q.err != "" {
		t.Errorf("query --tls --ca-file: status %d\n%s%s", q.exit, q.out, q.err)
	}
	// The certificate also names localhost.
	q = cli(t, "query", "--addr", "localhost:"+server.port, "--tls", "--ca-file", cert, "--token-file", token, "SHOW SNAPSHOT")
	if q.exit != 0 || q.err != "" {
		t.Errorf("query --tls --ca-file by name: status %d\n%s%s", q.exit, q.out, q.err)
	}
	// Without the authority the certificate of the test is not trusted, and nothing is sent.
	q = cli(t, "query", "--addr", server.addr(), "--tls", "--token-file", token, "SHOW SNAPSHOT")
	if q.exit != 1 || !strings.Contains(q.err, "certificate") || q.out != "" {
		t.Errorf("query --tls without the authority: status %d, printed %q, said %q", q.exit, q.out, q.err)
	}
	// Another authority is not this one.
	other := filepath.Join(tmp, "other")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	otherCert, _ := selfSigned(t, other)
	q = cli(t, "query", "--addr", server.addr(), "--tls", "--ca-file", otherCert, "--token-file", token, "SHOW SNAPSHOT")
	if q.exit != 1 || !strings.Contains(q.err, "certificate") || q.out != "" {
		t.Errorf("query --tls with another authority: status %d, printed %q, said %q", q.exit, q.out, q.err)
	}
	// Plain HTTP is not spoken on this port.
	q = cli(t, "query", "--addr", server.addr(), "--token-file", token, "SHOW SNAPSHOT")
	if q.exit != 1 || strings.Contains(q.out, `"results"`) {
		t.Errorf("query without --tls to a TLS server: status %d, printed %q, said %q", q.exit, q.out, q.err)
	}
	server.stopCleanly(syscall.SIGTERM)
	if said := server.err.String(); said != "" {
		t.Errorf("the server said %q", said)
	}
}

// testWriteToken writes a token into a file of its own, with a line end as an editor leaves
// it, and returns the path.
func testWriteToken(t *testing.T, dir, token string) string {
	t.Helper()
	file := filepath.Join(dir, "token")
	if err := os.WriteFile(file, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestServeWarnsWhenItListensBeyondTheMachineWithoutTLS(t *testing.T) {
	tmp := t.TempDir()
	tokens := tokensFile(t, tmp, "reader")
	cert, key := selfSigned(t, tmp)
	// Every address of the machine, without TLS: the warning, after the first line.
	s := serveInProcess(t, "--tokens", tokens, "--port", "0", "--bind", "0.0.0.0")
	if want := "plantflow " + version + " listening on 0.0.0.0:" + s.port + ", data in memory, snapshot V0"; s.line != want {
		t.Errorf("the first line is %q, want %q", s.line, want)
	}
	if status, _ := request(t, "GET", "http://"+s.addr()+"/healthz", "", ""); status != 200 {
		t.Errorf("/healthz: %d", status)
	}
	if code := s.stop(); code != 0 {
		t.Errorf("serve ended with status %d", code)
	}
	if said := s.err.String(); said != plainHTTPWarning("0.0.0.0") {
		t.Errorf("the server said %q, want %q", said, plainHTTPWarning("0.0.0.0"))
	}
	// With TLS there is nothing to warn about.
	s = serveInProcess(t, "--tokens", tokens, "--port", "0", "--bind", "0.0.0.0", "--tls-cert", cert, "--tls-key", key)
	if code := s.stop(); code != 0 || s.err.String() != "" {
		t.Errorf("with TLS: serve ended with status %d and said %q", code, s.err)
	}
	// Neither on loopback, by address or by name.
	for _, bind := range []string{"127.0.0.1", "localhost", "127.0.0.2"} {
		probe, err := net.Listen("tcp", net.JoinHostPort(bind, "0"))
		if err != nil {
			continue // macOS has 127.0.0.1 only
		}
		_ = probe.Close()
		s = serveInProcess(t, "--tokens", tokens, "--port", "0", "--bind", bind)
		if code := s.stop(); code != 0 || s.err.String() != "" {
			t.Errorf("--bind %s: serve ended with status %d and said %q", bind, code, s.err)
		}
	}
	for addr, want := range map[string]bool{
		"127.0.0.1:7420": true, "127.9.9.9:1": true, "[::1]:7420": true, "[::ffff:127.0.0.1]:80": true,
		"0.0.0.0:7420": false, "[::]:7420": false, "192.0.2.7:7420": false, "[fe80::1%eth0]:7420": false, "[::1%lo]:7420": true,
		"": false, "127.0.0.1": false, "localhost:7420": false,
	} {
		if got := loopbackBound(addr); got != want {
			t.Errorf("loopbackBound(%q) = %v, want %v", addr, got, want)
		}
	}
	for host, want := range map[string]bool{
		"127.0.0.1": true, "127.1.2.3": true, "::1": true, "localhost": true, "LocalHost": true,
		"0.0.0.0": false, "::": false, "192.0.2.7": false, "example.com": false, "localhost.example.com": false, "": false,
	} {
		if got := loopbackBind(host); got != want {
			t.Errorf("loopbackBind(%q) = %v, want %v", host, got, want)
		}
	}
}
