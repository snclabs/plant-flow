package main

import (
	"crypto/tls"
	"encoding/pem"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// seen is what a stub server was sent.
type seen struct {
	mu       sync.Mutex
	requests int
	method   string
	path     string
	header   http.Header
	body     string
}

func (s *seen) record(r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests++
	s.method, s.path, s.header, s.body = r.Method, r.URL.RequestURI(), r.Header.Clone(), string(body)
}

func (s *seen) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

// stub starts a server that records what it is sent and answers with status and answer. It
// returns what it saw and its address as HOST:PORT.
func stub(t *testing.T, status int, answer string) (*seen, string) {
	t.Helper()
	s := &seen{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.record(r)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)
	return s, strings.TrimPrefix(srv.URL, "http://")
}

func TestTheQueryClientSendsOneJSONRequestAndPrintsTheAnswer(t *testing.T) {
	got, addr := stub(t, 200, `{"results":[]}`)
	r := call(nil, "query", "--addr", addr, "--token", "tok-0123456789abcdef", "--params", ` {"p":{"EQ-X":500},"n":1.50,"big":12345678901234567890,"s":"<&>"} `, "SHOW <LAYOUT> -- é")
	if r.exit != 0 || r.out != `{"results":[]}`+"\n" || r.err != "" {
		t.Errorf("status %d, printed %q, said %q", r.exit, r.out, r.err)
	}
	if got.count() != 1 || got.method != "POST" || got.path != "/v1/query" {
		t.Errorf("the server saw %d request(s), the last %s %s; want one POST /v1/query", got.count(), got.method, got.path)
	}
	if ct := got.header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type is %q, want application/json", ct)
	}
	if auth := got.header.Get("Authorization"); auth != "Bearer tok-0123456789abcdef" {
		t.Errorf("Authorization is %q", auth)
	}
	// The parameters travel as they were written: no number changes on the way.
	if want := `{"q":"SHOW <LAYOUT> -- é","params":{"p":{"EQ-X":500},"n":1.50,"big":12345678901234567890,"s":"<&>"}}`; got.body != want {
		t.Errorf("the body is %s\nwant        %s", got.body, want)
	}
	// Without parameters and without a token: neither is sent.
	r = call(nil, "query", "--addr", addr, "SHOW LAYOUT")
	if r.exit != 0 || got.body != `{"q":"SHOW LAYOUT"}` {
		t.Errorf("status %d, the body is %s", r.exit, got.body)
	}
	if _, sent := got.header["Authorization"]; sent {
		t.Errorf("an Authorization header was sent without a token: %q", got.header.Get("Authorization"))
	}
	// Parameters from a file.
	params := filepath.Join(t.TempDir(), "params.json")
	if err := os.WriteFile(params, []byte("{\n  \"approved_input\": {\"EQ-X\": 110}\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r = call(nil, "query", "--addr", addr, "--params-file", params, "SHOW LAYOUT")
	if want := `{"q":"SHOW LAYOUT","params":{"approved_input":{"EQ-X":110}}}`; r.exit != 0 || got.body != want {
		t.Errorf("status %d, the body is %s, want %s", r.exit, got.body, want)
	}
	// By name as well as by address.
	_, port, _ := strings.Cut(addr, ":")
	if r = call(nil, "query", "--addr", "localhost:"+port, "--token", "tok-0123456789abcdef", "SHOW LAYOUT"); r.exit != 0 || r.err != "" {
		t.Errorf("by name: status %d, said %q", r.exit, r.err)
	}
}

func TestTheExitStatusOfAQueryIsZeroOnlyForStatus200(t *testing.T) {
	for _, status := range []int{400, 401, 403, 404, 409, 500, 503, 201, 204} {
		answer := `{"error":{"code":"SOMETHING"}}`
		if status == 204 {
			answer = ""
		}
		_, addr := stub(t, status, answer)
		r := call(nil, "query", "--addr", addr, "SHOW LAYOUT")
		if r.exit != 1 || r.out != answer+"\n" || r.err != "" {
			t.Errorf("status %d of the server: exit %d, printed %q, said %q; want exit 1 and the body", status, r.exit, r.out, r.err)
		}
	}
}

// The answer of the address that was asked is the answer: a redirect is not followed, and the
// token does not travel on.
func TestTheQueryClientDoesNotFollowARedirect(t *testing.T) {
	elsewhere, target := stub(t, 200, `{"results":[]}`)
	for _, status := range []int{301, 302, 307, 308} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://"+target+"/v1/query", status)
		}))
		r := call(nil, "query", "--addr", strings.TrimPrefix(srv.URL, "http://"), "--token", "tok-0123456789abcdef", "SHOW LAYOUT")
		srv.Close()
		if r.exit != 1 || r.err != "" {
			t.Errorf("redirect %d: exit %d, said %q", status, r.exit, r.err)
		}
	}
	if n := elsewhere.count(); n != 0 {
		t.Errorf("the client followed a redirect %d time(s)", n)
	}
}

func TestWhereTheTokenOfAQueryComesFrom(t *testing.T) {
	got, addr := stub(t, 200, `{}`)
	tmp := t.TempDir()
	file := func(name, content string) string {
		path := filepath.Join(tmp, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const fromFile, fromOption, fromEnv = "file-token-0123456789", "option-token-0123456789", "env-token-0123456789"
	env := map[string]string{"PLANTFLOW_TOKEN": fromEnv}
	for name, c := range map[string]struct {
		env  map[string]string
		args []string
		want string // the Authorization header; "" for none
	}{
		"the environment, when no option gives one":  {env, nil, "Bearer " + fromEnv},
		"--token before the environment":             {env, []string{"--token", fromOption}, "Bearer " + fromOption},
		"--token-file before --token":                {env, []string{"--token", fromOption, "--token-file", file("a", fromFile)}, "Bearer " + fromFile},
		"a file with a line end":                     {nil, []string{"--token-file", file("b", fromFile+"\n")}, "Bearer " + fromFile},
		"a file with a Windows line end":             {nil, []string{"--token-file", file("c", fromFile+"\r\n")}, "Bearer " + fromFile},
		"a file with blanks and lines around":        {nil, []string{"--token-file", file("d", "\n  "+fromFile+" \t\n\n")}, "Bearer " + fromFile},
		"an empty file: no token, not the next best": {env, []string{"--token-file", file("e", "\n")}, ""},
		"an empty --token: no token":                 {env, []string{"--token", ""}, ""},
		"nothing at all":                             {nil, nil, ""},
		"an empty variable":                          {map[string]string{"PLANTFLOW_TOKEN": ""}, nil, ""},
	} {
		r := call(c.env, append(append([]string{"query", "--addr", addr}, c.args...), "SHOW LAYOUT")...)
		if r.exit != 0 || r.err != "" {
			t.Errorf("%s: status %d, said %q", name, r.exit, r.err)
		}
		if auth := got.header.Get("Authorization"); auth != c.want {
			t.Errorf("%s: Authorization is %q, want %q", name, auth, c.want)
		}
	}
	// A file that holds more than a token is refused, and not shown.
	r := call(nil, "query", "--addr", addr, "--token-file", file("f", fromFile+"\nsecond-line-0123456789\n"), "SHOW LAYOUT")
	if r.exit != 2 || strings.Contains(r.err, fromFile) || strings.Contains(r.err, "second-line") {
		t.Errorf("a token file with two lines: status %d, said %q", r.exit, r.err)
	}
}

// The same against the real server: PLANTFLOW_TOKEN is used when no option gives a token, and
// a token file may end with a line end.
func TestAQueryReachesARealServerWithATokenFromTheEnvironmentOrAFile(t *testing.T) {
	tmp := t.TempDir()
	tokens := tokensFile(t, tmp, "reader", "analyst")
	s := serveInProcess(t, "--tokens", tokens, "--port", "0", "--demo")
	const statement = "SELECT AGG_ZONE('zone_A','cooling_demand')"
	env := map[string]string{"PLANTFLOW_TOKEN": tokenOf("reader")}
	if r := call(env, "query", "--addr", s.addr(), statement); r.exit != 0 || !strings.Contains(r.out, `"value":190`) || r.err != "" {
		t.Errorf("with PLANTFLOW_TOKEN: status %d\n%s%s", r.exit, r.out, r.err)
	}
	if r := call(nil, "query", "--addr", s.addr(), statement); r.exit != 1 || !strings.Contains(r.out, "UNAUTHENTICATED") {
		t.Errorf("without a token: status %d\n%s%s", r.exit, r.out, r.err)
	}
	if r := call(env, "query", "--addr", s.addr(), "--token", "wrong-token-0123456789", statement); r.exit != 1 || !strings.Contains(r.out, "UNAUTHENTICATED") {
		t.Errorf("a wrong --token with the right PLANTFLOW_TOKEN: status %d\n%s%s", r.exit, r.out, r.err)
	}
	for _, end := range []string{"\n", "\r\n", ""} {
		file := filepath.Join(tmp, "analyst.token")
		if err := os.WriteFile(file, []byte(tokenOf("analyst")+end), 0o600); err != nil {
			t.Fatal(err)
		}
		// The environment names a reader; the file is what counts, and an analyst may fork.
		r := call(env, "query", "--addr", s.addr(), "--token-file", file, "--params", `{"p":{"EQ-X":500}}`,
			"FORK SCENARIO 's' FROM LATEST; PATCH SCENARIO 's' SET demand = :p; SELECT AGG_ZONE('zone_A','cooling_demand') IN SCENARIO 's'; DROP SCENARIO 's'")
		if r.exit != 0 || !strings.Contains(r.out, `"value":590`) || r.err != "" {
			t.Errorf("token file ending in %q: status %d\n%s%s", end, r.exit, r.out, r.err)
		}
	}
	if code := s.stop(); code != 0 || s.err.String() != "" {
		t.Errorf("serve ended with status %d and said %q", code, s.err)
	}
}

// The same once more with the real program and the real environment of a process.
func TestTheProgramReadsItsTokenFromTheEnvironment(t *testing.T) {
	tmp := t.TempDir()
	tokens := tokensFile(t, tmp, "reader")
	server := startServer(t, "--port", "0", "--tokens", tokens, "--demo")
	q := execute(t, serverBinary, []string{"PLANTFLOW_TOKEN=" + tokenOf("reader")}, "query", "--addr", server.addr(), "SELECT AGG_ZONE('zone_A','cooling_demand')")
	if q.exit != 0 || !strings.Contains(q.out, `"value":190`) || q.err != "" {
		t.Errorf("with PLANTFLOW_TOKEN: status %d\n%s%s", q.exit, q.out, q.err)
	}
	q = execute(t, serverBinary, nil, "query", "--addr", server.addr(), "SHOW LAYOUT")
	if q.exit != 1 || !strings.Contains(q.out, "UNAUTHENTICATED") {
		t.Errorf("without a token: status %d\n%s%s", q.exit, q.out, q.err)
	}
	file := filepath.Join(tmp, "reader.token")
	if err := os.WriteFile(file, []byte(tokenOf("reader")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	q = execute(t, serverBinary, []string{"PLANTFLOW_TOKEN=wrong-token-0123456789"}, "query", "--addr", server.addr(), "--token-file", file, "SHOW LAYOUT")
	if q.exit != 0 || q.err != "" {
		t.Errorf("with a token file that ends in a line end: status %d\n%s%s", q.exit, q.out, q.err)
	}
	server.stopCleanly(os.Interrupt)
}

func TestAQueryWarnsWhenItsTokenLeavesTheMachineWithoutTLS(t *testing.T) {
	const token = "warn-token-0123456789"
	warning := func(host string) string { return "plantflow: sending the token to " + host + " over plain HTTP\n" }
	// Nobody listens on these; the warning comes before the attempt. 0.0.0.0 is not a loopback
	// address although a connection to it stays on the machine.
	for name, c := range map[string]struct {
		env  map[string]string
		args []string
		warn string
	}{
		"--token to another address":         {nil, []string{"--addr", "0.0.0.0:1", "--token", token}, warning("0.0.0.0")},
		"PLANTFLOW_TOKEN to another address": {map[string]string{"PLANTFLOW_TOKEN": token}, []string{"--addr", "0.0.0.0:1"}, warning("0.0.0.0")},
		"to an IPv6 address":                 {nil, []string{"--addr", "[::]:1", "--token", token}, warning("[::]")},
		"with --tls":                         {nil, []string{"--addr", "0.0.0.0:1", "--token", token, "--tls"}, ""},
		"without a token":                    {nil, []string{"--addr", "0.0.0.0:1"}, ""},
		"to 127.0.0.1":                       {nil, []string{"--addr", "127.0.0.1:1", "--token", token}, ""},
		"to another loopback address":        {nil, []string{"--addr", "127.8.9.10:1", "--token", token}, ""},
		"to [::1]":                           {nil, []string{"--addr", "[::1]:1", "--token", token}, ""},
		"to localhost":                       {nil, []string{"--addr", "localhost:1", "--token", token}, ""},
	} {
		r := call(c.env, append(append([]string{"query"}, c.args...), "SHOW LAYOUT")...)
		lines := strings.SplitAfter(r.err, "\n")
		if r.exit != 1 || r.out != "" || strings.Contains(r.err, token) {
			t.Errorf("%s: status %d, printed %q, said %q", name, r.exit, r.out, r.err)
		}
		if c.warn != "" && (lines[0] != c.warn || len(lines) != 3) {
			t.Errorf("%s: said %q, want the warning %q and then why the server was not reached", name, r.err, c.warn)
		}
		if c.warn == "" && strings.Contains(r.err, "plain HTTP") {
			t.Errorf("%s: warned without a reason: %q", name, r.err)
		}
		if !strings.HasPrefix(lines[len(lines)-2], "plantflow: cannot reach the server") {
			t.Errorf("%s: the last line is %q, want \"cannot reach the server\"", name, lines[len(lines)-2])
		}
	}
	for host, want := range map[string]bool{
		"127.0.0.1": true, "127.255.255.254": true, "[::1]": true, "localhost": true, "[::ffff:127.0.0.1]": true,
		"0.0.0.0": false, "[::]": false, "192.0.2.7": false, "[2001:db8::1]": false, "10.0.0.1": false,
	} {
		if got := loopbackHost(host); got != want {
			t.Errorf("loopbackHost(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestAnAddressIsAHostAndAPortAndNothingElse(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:7420", "localhost:1", "a-b.example.com:65535", "[::1]:7420", "[2001:DB8::a]:80", "host:0", "h:00080"} {
		if !hostPort.MatchString(addr) {
			t.Errorf("%q is refused", addr)
		}
	}
	for _, addr := range []string{
		"", ":", "host", "host:", ":80", "host:port", "host:123456", "host:80/", "host:80/x", "host:80?x", "host:80#x", "a b:80", "a@b:80",
		"http://host:80", "host:80:90x", "[::1]", "[::1]:", "::1:80", "[::1%eth0]:80", "[host]:80", "[]:80", "host:80\n", "\nhost:80", "host:8 0", "h\x00st:80", "host_name:80",
	} {
		if hostPort.MatchString(addr) {
			t.Errorf("%q is accepted", addr)
		}
	}
}

// The query client over TLS, against a server of the test: --ca-file names the only
// authority that is trusted.
func TestAQueryOverTLSTrustsTheAuthorityItWasGiven(t *testing.T) {
	got := &seen{}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.record(r)
		_, _ = io.WriteString(w, `{"results":[]}`)
	}))
	// What the server has to say about refused handshakes is expected here.
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "https://")
	tmp := t.TempDir()
	ca := filepath.Join(tmp, "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	const token = "tls-token-0123456789"
	r := call(nil, "query", "--addr", addr, "--tls", "--ca-file", ca, "--token", token, "SHOW LAYOUT")
	if r.exit != 0 || r.out != `{"results":[]}`+"\n" || r.err != "" {
		t.Errorf("--tls --ca-file: status %d, printed %q, said %q", r.exit, r.out, r.err)
	}
	if got.count() != 1 || got.header.Get("Authorization") != "Bearer "+token || got.header.Get("Content-Type") != "application/json" || got.body != `{"q":"SHOW LAYOUT"}` {
		t.Errorf("the server saw %d request(s), the last with %v and %s", got.count(), got.header, got.body)
	}
	// Without the authority, and with another one, the handshake fails and nothing is sent.
	otherCert, _ := selfSigned(t, tmp)
	for name, args := range map[string][]string{
		"without --ca-file":      {"--tls"},
		"with another authority": {"--tls", "--ca-file", otherCert},
	} {
		r := call(nil, append(append([]string{"query", "--addr", addr, "--token", token}, args...), "SHOW LAYOUT")...)
		if r.exit != 1 || r.out != "" || !strings.Contains(r.err, "certificate") || strings.Count(r.err, "\n") != 1 || strings.Contains(r.err, token) {
			t.Errorf("%s: status %d, printed %q, said %q", name, r.exit, r.out, r.err)
		}
	}
	if got.count() != 1 {
		t.Errorf("a request was sent over a connection that was not trusted: %d requests", got.count())
	}
	// --tls to a server that speaks plain HTTP is an error of its own, not "cannot reach".
	_, plain := stub(t, 200, `{}`)
	r = call(nil, "query", "--addr", plain, "--tls", "SHOW LAYOUT")
	if r.exit != 1 || r.out != "" || !strings.HasPrefix(r.err, "plantflow: ") || strings.Contains(r.err, "cannot reach the server") {
		t.Errorf("--tls to a plain server: status %d, printed %q, said %q", r.exit, r.out, r.err)
	}
}
