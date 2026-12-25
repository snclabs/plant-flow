package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/snclabs/plant-flow/internal/testkit"
)

// The program as a file, built once per test run: binary without the race detector, and
// serverBinary with it when the tests themselves run under it (otherwise the same file).
// Both are empty when there is no go command to build them with; noBinary then says so.
var (
	binary       string
	serverBinary string
	noBinary     string
)

func TestMain(m *testing.M) {
	os.Exit(testMain(m))
}

func testMain(m *testing.M) int {
	goTool, err := exec.LookPath("go")
	if err != nil {
		noBinary = "the go command is not on PATH, so the program cannot be built: tests that start it as a process are skipped"
		return m.Run()
	}
	dir, err := os.MkdirTemp("", "plantflow-cli-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)
	build := func(name string, flags ...string) (string, bool) {
		exe := filepath.Join(dir, name)
		if runtime.GOOS == "windows" {
			exe += ".exe"
		}
		args := append([]string{"build", "-o", exe, "-ldflags", "-X main.version=" + releaseVersion()}, flags...)
		if out, err := exec.Command(goTool, append(args, ".")...).CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "building the program failed: %v\n%s", err, out)
			return "", false
		}
		return exe, true
	}
	plain, ok := build("plantflow")
	if !ok {
		return 1
	}
	checked := plain
	if raceEnabled {
		// The server and the query client run under the race detector as the tests do. The
		// benchmark does not: its warm-up alone would take minutes.
		if checked, ok = build("plantflow-race", "-race"); !ok {
			return 1
		}
	}
	binary, serverBinary = plain, checked
	return m.Run()
}

// releaseVersion returns the version the program is released as: the content of the file
// VERSION at the root of the repository.
func releaseVersion() string {
	text, err := os.ReadFile(filepath.Join("..", "..", "VERSION"))
	if err != nil {
		return "dev"
	}
	return strings.TrimSpace(string(text))
}

// result is what a run of the program left behind.
type result struct {
	exit     int
	out, err string
}

// cleanEnv returns the environment of the test without the variable the query client reads,
// followed by extra.
func cleanEnv(extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "PLANTFLOW_TOKEN=") {
			env = append(env, kv)
		}
	}
	return append(env, extra...)
}

// execute starts exe as a process and waits for its end.
func execute(t *testing.T, exe string, env []string, args ...string) result {
	t.Helper()
	if exe == "" {
		t.Skip(noBinary)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Env = cleanEnv(env...)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("plantflow %s: the command did not finish", strings.Join(args, " "))
	}
	if _, exited := err.(*exec.ExitError); err != nil && !exited {
		t.Fatalf("plantflow %s: %v", strings.Join(args, " "), err)
	}
	noRace(t, errs.String())
	return result{exit: cmd.ProcessState.ExitCode(), out: out.String(), err: errs.String()}
}

// cli runs the program as a process, as the Java test did with the jar.
func cli(t *testing.T, args ...string) result {
	t.Helper()
	exe := serverBinary
	if len(args) > 0 && args[0] == "bench" {
		exe = binary
	}
	return execute(t, exe, nil, args...)
}

// noRace fails the test when the race detector of a process reported something.
func noRace(t *testing.T, stderr string) {
	t.Helper()
	if strings.Contains(stderr, "DATA RACE") {
		t.Errorf("the race detector of the program reported:\n%s", stderr)
	}
}

// call runs the command line in this process.
func call(env map[string]string, args ...string) result {
	var out, errs bytes.Buffer
	code := run(args, &out, &errs, func(key string) string { return env[key] })
	return result{exit: code, out: out.String(), err: errs.String()}
}

// watch collects what a program writes and tells when its first line is complete.
type watch struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	first chan struct{}
	once  sync.Once
}

func newWatch() *watch {
	return &watch{first: make(chan struct{})}
}

func (w *watch) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	if bytes.IndexByte(w.buf.Bytes(), '\n') >= 0 {
		w.once.Do(func() { close(w.first) })
	}
	return len(p), nil
}

func (w *watch) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// firstLine returns the first line written, without its end.
func (w *watch) firstLine() string {
	line, _, _ := strings.Cut(w.String(), "\n")
	return strings.TrimSuffix(line, "\r")
}

// listening is the first line of a server: the Java form, and ", TLS" at its end when the
// server was given a certificate.
var listening = regexp.MustCompile(`^plantflow (\S+) listening on (\S+):([0-9]+)( \(no authentication\))?, data (.+), snapshot (V[0-9]+)(, TLS)?$`)

// portOf returns the port a first line names; the test fails when the line is not in the form
// of a server's first line.
func portOf(t *testing.T, line string) string {
	t.Helper()
	m := listening.FindStringSubmatch(line)
	if m == nil {
		t.Fatalf("the first line of the server is %q", line)
	}
	return m[3]
}

// How long a server may take to say that it listens, and to stop.
const (
	startTimeout = 60 * time.Second
	stopTimeout  = 60 * time.Second
)

// serverProcess is a server running as a process of its own.
type serverProcess struct {
	t        *testing.T
	cmd      *exec.Cmd
	out, err *watch
	exited   chan struct{}
	line     string // the first line it printed
	port     string // the port that line names
}

// startServer starts "plantflow serve" with args and waits for its first line.
func startServer(t *testing.T, args ...string) *serverProcess {
	t.Helper()
	if serverBinary == "" {
		t.Skip(noBinary)
	}
	s := &serverProcess{t: t, out: newWatch(), err: newWatch(), exited: make(chan struct{})}
	s.cmd = exec.Command(serverBinary, append([]string{"serve"}, args...)...)
	s.cmd.Env = cleanEnv()
	s.cmd.Stdout, s.cmd.Stderr = s.out, s.err
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = s.cmd.Wait()
		close(s.exited)
	}()
	t.Cleanup(func() {
		select {
		case <-s.exited:
		default:
			_ = s.cmd.Process.Kill()
			<-s.exited
		}
	})
	select {
	case <-s.out.first:
	case <-s.exited:
		t.Fatalf("the server did not start: exit status %d\n%s%s", s.cmd.ProcessState.ExitCode(), s.out, s.err)
	case <-time.After(startTimeout):
		t.Fatalf("the server did not say that it listens\n%s%s", s.out, s.err)
	}
	s.line = s.out.firstLine()
	s.port = portOf(t, s.line)
	return s
}

func (s *serverProcess) addr() string {
	return "127.0.0.1:" + s.port
}

// stop sends the signal and returns the exit status of the server, -1 when the signal ended
// it. Windows has no such signals: the process is ended there, as Process.destroy ended it in
// the Java test.
func (s *serverProcess) stop(sig os.Signal) int {
	s.t.Helper()
	var err error
	if runtime.GOOS == "windows" {
		err = s.cmd.Process.Kill()
	} else {
		err = s.cmd.Process.Signal(sig)
	}
	if err != nil {
		s.t.Fatalf("stopping the server: %v", err)
	}
	select {
	case <-s.exited:
	case <-time.After(stopTimeout):
		s.t.Fatal("the server did not stop")
	}
	noRace(s.t, s.err.String())
	return s.cmd.ProcessState.ExitCode()
}

// stopCleanly stops the server and fails the test unless it closed everything and returned 0.
func (s *serverProcess) stopCleanly(sig os.Signal) {
	s.t.Helper()
	code := s.stop(sig)
	if runtime.GOOS != "windows" && code != 0 {
		s.t.Errorf("the server ended with status %d after %v, want 0\n%s", code, sig, s.err)
	}
}

// inProcess is a server running in this process, through the same code as the program.
type inProcess struct {
	t        *testing.T
	out, err *watch
	signals  chan os.Signal
	done     chan int
	stopped  bool
	line     string
	port     string
}

// serveInProcess runs "plantflow serve" with args in a goroutine and waits for its first line.
// The server is stopped at the end of the test unless the test did it.
func serveInProcess(t *testing.T, args ...string) *inProcess {
	t.Helper()
	s := &inProcess{t: t, out: newWatch(), err: newWatch(), signals: make(chan os.Signal, 1), done: make(chan int, 1)}
	p := &program{
		stdout:  s.out,
		stderr:  s.err,
		env:     func(string) string { return "" },
		signals: func() (<-chan os.Signal, func()) { return s.signals, func() {} },
		now:     func() int64 { return time.Now().UnixMilli() },
	}
	go func() { s.done <- p.run(append([]string{"serve"}, args...)) }()
	select {
	case <-s.out.first:
	case code := <-s.done:
		t.Fatalf("the server did not start: status %d\n%s%s", code, s.out, s.err)
	case <-time.After(startTimeout):
		t.Fatalf("the server did not say that it listens\n%s%s", s.out, s.err)
	}
	t.Cleanup(func() {
		if !s.stopped {
			s.stop()
		}
	})
	s.line = s.out.firstLine()
	s.port = portOf(t, s.line)
	return s
}

func (s *inProcess) addr() string {
	return "127.0.0.1:" + s.port
}

// stop sends the request to stop and returns the status serve ended with.
func (s *inProcess) stop() int {
	s.t.Helper()
	s.stopped = true
	s.signals <- os.Interrupt
	select {
	case code := <-s.done:
		return code
	case <-time.After(stopTimeout):
		s.t.Fatal("the server did not stop")
		return -1
	}
}

// httpClient is the client of the tests' own requests: no proxy, no connection kept.
var httpClient = &http.Client{
	Timeout:   60 * time.Second,
	Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true},
}

// request sends one request and returns the status and the body of the answer. A body is sent
// as JSON; token is the bearer token, "" for none.
func request(t *testing.T, method, url, token, body string) (int, string) {
	t.Helper()
	var payload io.Reader
	if body != "" {
		payload = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, payload)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	text, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	return resp.StatusCode, string(text)
}

// eventClock stamps the readings of the tests: every one later than the one before, and later
// than the readings of the demo model, which a server stamps with the time of its start. (A
// reading that is not newer than the value it would replace is not applied.)
var eventClock atomic.Int64

// reading returns the body of POST /v1/events for one demand reading of an asset.
func reading(t *testing.T, eventID, asset string, value float64) string {
	t.Helper()
	stamp := max(time.Now().UnixMilli()+1000, eventClock.Load()+1)
	eventClock.Store(stamp)
	return toJSON(t, map[string]any{"events": []any{map[string]any{
		"eventId": eventID, "assetId": asset, "field": "demand", "eventTime": stamp, "value": value, "unit": "L/min",
	}}})
}

func toJSON(t *testing.T, v any) string {
	t.Helper()
	text, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// parse reads a JSON object, numbers kept as they are written.
func parse(t *testing.T, text string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("not a JSON object: %v\n%s", err, text)
	}
	return m
}

// tokensFile writes a tokens file with one credential per role name given, each with the
// token "<role>-token-0123456789", and returns its path.
func tokensFile(t *testing.T, dir string, roles ...string) string {
	t.Helper()
	var list []any
	for _, r := range roles {
		list = append(list, map[string]any{"name": r, "token": tokenOf(r), "roles": []string{r}})
	}
	return testkit.WritePrivate(t, filepath.Join(dir, "tokens.json"), toJSON(t, map[string]any{"tokens": list}))
}

func tokenOf(role string) string {
	return role + "-token-0123456789"
}

// selfSigned writes a certificate for 127.0.0.1 and localhost and its key into dir and returns
// the two files. The certificate is its own authority.
func selfSigned(t *testing.T, dir string) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "plantflow test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1)},
		DNSNames:              []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	testkit.WritePrivate(t, certFile, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})))
	testkit.WritePrivate(t, keyFile, string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})))
	return certFile, keyFile
}
