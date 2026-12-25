package api_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/snclabs/plant-flow/internal/api"
	"github.com/snclabs/plant-flow/internal/engine"
)

// Tests of what the Go server adds to the Java one or does in its own way: the limits against
// slow and hostile clients, recovery from a panic, TLS, and the strict reading of bodies.

// syncBuffer is a buffer several goroutines may write to.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestAClientThatSendsItsHeaderTooSlowlyIsDisconnected(t *testing.T) {
	s := start(t, func(su *setup) {
		su.before = func(srv *api.Server) {
			srv.SetLimitsForTest(api.TestLimits{ReadHeaderTimeout: 300 * time.Millisecond})
		}
	})
	for _, partial := range []string{"", "GET /hea", "GET /v1/snapshot HTTP/1.1\r\nHost: 127.0.0.1\r\nAuthorization: Bearer " + readerToken + "\r\n"} {
		c, err := net.Dial("tcp", s.api.Addr())
		if err != nil {
			t.Fatal(err)
		}
		begin := time.Now()
		if _, err := io.WriteString(c, partial); err != nil {
			t.Fatal(err)
		}
		_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
		got, err := io.ReadAll(c)
		took := time.Since(begin)
		_ = c.Close()
		if isTimeout(err) {
			t.Errorf("after %q the connection was still open after %v", partial, took)
			continue
		}
		if took < 200*time.Millisecond || took > 5*time.Second {
			t.Errorf("after %q the connection was closed after %v", partial, took)
		}
		if strings.Contains(string(got), " 200") {
			t.Errorf("a request that was never finished was answered: %s", got)
		}
	}
	// A client that is not slow is served, and nothing of the slow ones reached the trail.
	want(t, 200, s.call("GET", "/v1/snapshot", readerToken).status)
	want(t, 1, len(lines(t, s.auditFile)))
}

// A caller with a token who sends the head of a request and then stalls in the body holds a
// place among the computing requests, but only as long as a request may take to arrive.
func TestABodyThatDoesNotArriveGivesItsPlaceBack(t *testing.T) {
	s := start(t, func(su *setup) {
		su.before = func(srv *api.Server) {
			srv.SetLimitsForTest(api.TestLimits{ReadTimeout: 400 * time.Millisecond, BusyWait: 5 * time.Second})
		}
	})
	_, writes := s.api.WorkPlacesForTest()
	var conns []net.Conn
	for i := 0; i < writes; i++ {
		c, err := net.Dial("tcp", s.api.Addr())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		conns = append(conns, c)
		if _, err := io.WriteString(c, "POST /v1/events HTTP/1.1\r\nHost: 127.0.0.1\r\nAuthorization: Bearer "+ingestToken+"\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n{\"events\":["); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(100 * time.Millisecond)
	// Every place for writes is taken now. A real batch waits for one, and gets it when the
	// stalled requests have run out of time.
	begin := time.Now()
	r := s.post("/v1/events", ingestToken, events(t, event("late1", "EQ-X", "demand", demoT0+7, 1, "L/min", "")))
	want(t, 200, r.status, r.raw)
	if took := time.Since(begin); took > 4*time.Second {
		t.Errorf("the batch waited %v", took)
	}
	// The stalled callers are told that their body did not arrive.
	for _, c := range conns {
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		buf := make([]byte, 4096)
		n, _ := c.Read(buf)
		if answer := string(buf[:n]); !strings.HasPrefix(answer, "HTTP/1.1 400") || !strings.Contains(answer, `"code":"BAD_REQUEST"`) {
			t.Errorf("a stalled body was answered with %q", answer)
		}
	}
}

func TestAPanicInAHandlerGivesA500AndTheServerKeepsServing(t *testing.T) {
	stderr := &syncBuffer{}
	s := start(t, func(su *setup) {
		su.workers = 2
		su.before = func(srv *api.Server) {
			srv.SetStderrForTest(stderr)
			srv.AddRouteForTest("/v1/panic", "GET", "reader", false, func() (int, any) {
				var m map[string]int
				m["the secret cause\nof the panic"] = 1 // a write to a nil map panics
				return 200, m
			})
			srv.AddRouteForTest("/v1/panic-write", "POST", "admin", true, func() (int, any) {
				panic(errors.New("another secret cause"))
			})
			srv.AddRouteForTest("/v1/unwritable", "GET", "reader", false, func() (int, any) {
				return 200, map[string]any{"f": func() {}}
			})
		}
	})
	// More panics than there are places for computing requests: a place a panic did not give
	// back would be missed.
	for i := 0; i < 5; i++ {
		r := s.call("GET", "/v1/panic", readerToken)
		want(t, 500, r.status)
		want(t, `{"error":{"code":"INTERNAL","message":"the request failed inside the server"}}`, r.raw)
		r = s.post("/v1/panic-write", adminToken, "{}")
		want(t, 500, r.status)
		want(t, "INTERNAL", r.errorCode())
		if strings.Contains(r.raw, "secret") || strings.Contains(r.raw, "nil map") {
			t.Errorf("the answer says something about the cause: %s", r.raw)
		}
	}
	// A result that cannot be written as JSON is a failure inside the server, too.
	r := s.call("GET", "/v1/unwritable", readerToken)
	want(t, 500, r.status)
	want(t, "INTERNAL", r.errorCode())
	// The server keeps serving, reads and writes.
	want(t, 200, s.call("GET", "/v1/snapshot", readerToken).status)
	want(t, 200, s.query(readerToken, "SHOW LAYOUT").status)
	want(t, 200, s.post("/v1/layout/switch", adminToken, `{"policy":"bfs"}`).status)
	// The operator has a line for every failure, each on one line, with the route.
	log := stderr.String()
	logged := strings.Split(strings.TrimSuffix(log, "\n"), "\n")
	want(t, 11, len(logged), log)
	want(t, "plantflow: request GET /v1/panic failed: panic: assignment to entry in nil map", logged[0])
	want(t, "plantflow: request POST /v1/panic-write failed: panic: another secret cause", logged[1])
	if !strings.HasPrefix(logged[10], "plantflow: an answer could not be written as JSON: ") {
		t.Errorf("the line about the unwritable answer is %q", logged[10])
	}
	// The failures are in the audit trail, with their callers.
	trail := lines(t, s.auditFile)
	first, second := parseLine(t, trail[0]), parseLine(t, trail[1])
	if first["status"] != 500.0 || first["principal"] != "r" || first["path"] != "/v1/panic" || second["status"] != 500.0 || second["principal"] != "root" {
		t.Errorf("the panics were audited as %s and %s", trail[0], trail[1])
	}
	// The trail says what the caller was told, also when the answer could not be written.
	if e := parseLine(t, trail[10]); e["status"] != 500.0 || e["path"] != "/v1/unwritable" {
		t.Errorf("the unwritable answer was audited as %s", trail[10])
	}
}

func TestTheNumberOfConnectionsIsCapped(t *testing.T) {
	s := start(t, func(su *setup) {
		su.before = func(srv *api.Server) { srv.SetLimitsForTest(api.TestLimits{MaxConnections: 4}) }
	})
	// Four connections, each of which was accepted (it got an answer) and stays open.
	var held []*keepAlive
	for i := 0; i < 4; i++ {
		k := s.dial()
		status, err := k.get("/healthz", "", 5*time.Second)
		if err != nil || status != 200 {
			t.Fatalf("connection %d: status %d, %v", i, status, err)
		}
		held = append(held, k)
	}
	// A fifth client connects (it waits in the accept queue of the system), but is not served.
	fifth := s.dial()
	if status, err := fifth.get("/healthz", "", 500*time.Millisecond); !isTimeout(err) {
		t.Fatalf("a fifth connection was served: status %d, %v", status, err)
	}
	// The connections that are open are served on.
	if status, err := held[1].get("/v1/snapshot", readerToken, 5*time.Second); err != nil || status != 200 {
		t.Errorf("an open connection: status %d, %v", status, err)
	}
	// When one of them ends, the waiting client is served: its request was not lost.
	_ = held[0].c.Close()
	if status, err := fifth.answer(5 * time.Second); err != nil || status != 200 {
		t.Errorf("the waiting connection: status %d, %v", status, err)
	}
	// And the next one waits again.
	sixth := s.dial()
	if status, err := sixth.get("/healthz", "", 300*time.Millisecond); !isTimeout(err) {
		t.Fatalf("a connection beyond the cap was served: status %d, %v", status, err)
	}
	for _, k := range held[1:] {
		_ = k.c.Close()
	}
	if status, err := sixth.answer(5 * time.Second); err != nil || status != 200 {
		t.Errorf("the waiting connection: status %d, %v", status, err)
	}
}

func TestRequestsBeyondTheWorkLimitAreToldThatTheServerIsBusy(t *testing.T) {
	entered := make(chan struct{}, 8)
	release := make(chan struct{})
	s := start(t, func(su *setup) {
		su.workers = 2
		su.before = func(srv *api.Server) {
			srv.SetLimitsForTest(api.TestLimits{BusyWait: 300 * time.Millisecond})
			srv.AddRouteForTest("/v1/block", "GET", "reader", false, func() (int, any) {
				entered <- struct{}{}
				<-release
				return 200, map[string]any{"released": true}
			})
		}
	})
	answers := make(chan resp, 2)
	for i := 0; i < 2; i++ {
		go func() { answers <- s.call("GET", "/v1/block", readerToken) }()
	}
	<-entered
	<-entered
	// Both places for reads are taken. A third read waits, and is then told to try again.
	begin := time.Now()
	busy := s.call("GET", "/v1/snapshot", readerToken)
	took := time.Since(begin)
	want(t, 503, busy.status)
	want(t, `{"error":{"code":"BUSY","message":"the server is at its limit of concurrent requests; try again"}}`, busy.raw)
	if took < 250*time.Millisecond || took > 5*time.Second {
		t.Errorf("the busy answer came after %v", took)
	}
	// What needs no place is answered at once: the health check, and every refusal that
	// comes before the work.
	begin = time.Now()
	want(t, 200, s.call("GET", "/healthz", "").status)
	want(t, 401, s.call("GET", "/v1/snapshot", "").status)
	want(t, 403, s.call("GET", "/v1/audit", readerToken).status)
	want(t, 404, s.call("GET", "/v1/nowhere", readerToken).status)
	// Writes are counted apart from reads: readings still get in.
	r := s.post("/v1/events", ingestToken, events(t, event("busy1", "EQ-X", "demand", demoT0+9, 5, "L/min", "")))
	want(t, 200, r.status, r.raw)
	if took := time.Since(begin); took > 250*time.Millisecond*4 {
		t.Errorf("requests that need no place for reads took %v", took)
	}
	// A request that waits gets the place of one that finishes.
	waiting := make(chan resp, 1)
	go func() { waiting <- s.call("GET", "/v1/snapshot", readerToken) }()
	time.Sleep(50 * time.Millisecond)
	close(release)
	want(t, 200, (<-waiting).status)
	for i := 0; i < 2; i++ {
		want(t, 200, (<-answers).status)
	}
	// The busy answer was audited with its caller.
	found := false
	for _, line := range lines(t, s.auditFile) {
		e := parseLine(t, line)
		found = found || (e["status"] == 503.0 && e["principal"] == "r" && e["path"] == "/v1/snapshot")
	}
	if !found {
		t.Error("the busy answer is not in the audit trail")
	}
}

// The time a client has to send its request does not cut off the answer to a request that
// computes for longer than that, a model run for example.
func TestARequestThatComputesLongerThanARequestMayTakeToArriveIsStillAnswered(t *testing.T) {
	s := start(t, func(su *setup) {
		su.before = func(srv *api.Server) {
			srv.SetLimitsForTest(api.TestLimits{ReadHeaderTimeout: 200 * time.Millisecond, ReadTimeout: 200 * time.Millisecond})
			srv.AddRouteForTest("/v1/slow", "GET", "reader", false, func() (int, any) {
				time.Sleep(700 * time.Millisecond)
				return 200, map[string]any{"done": true}
			})
		}
	})
	k := s.dial()
	if status, err := k.get("/v1/slow", readerToken, 10*time.Second); err != nil || status != 200 {
		t.Fatalf("the slow request: status %d, %v", status, err)
	}
	// The connection is still good for the next request.
	if status, err := k.get("/v1/snapshot", readerToken, 10*time.Second); err != nil || status != 200 {
		t.Errorf("the request after the slow one: status %d, %v", status, err)
	}
	want(t, 200, s.call("GET", "/v1/slow", readerToken).status)
}

// postBytes sends a body of the given size (declared with its length, or in chunks) and
// returns the answer.
func (s *server) postBytes(path, token string, size int, chunked bool) (resp, error) {
	// A valid JSON object of exactly that size: the server must refuse it for its size alone.
	body := make([]byte, size)
	for i := range body {
		body[i] = ' '
	}
	copy(body, `{"q":"SHOW LAYOUT"`)
	body[size-1] = '}'
	var rd io.Reader = bytes.NewReader(body)
	if chunked {
		rd = struct{ io.Reader }{rd} // hides the length, so the client sends chunks
	}
	req, err := http.NewRequest("POST", s.base+path, rd)
	if err != nil {
		return resp{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		return resp{}, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return resp{}, err
	}
	r := resp{status: res.StatusCode, header: res.Header, raw: string(raw)}
	checkHeaders(s.t, res.Header, "POST "+path)
	if res.Close != true {
		s.t.Errorf("the connection of a request of %d bytes is kept open", size)
	}
	return r, json.Unmarshal(raw, &r.body)
}

func TestBodiesOf9And40MiBGetAClean413(t *testing.T) {
	s := start(t)
	for _, c := range []struct {
		size    int
		chunked bool
	}{
		{api.MaxBody + 1, false},
		{api.MaxBody + 1, true},
		{9 << 20, false},
		{9 << 20, true},
		{40 << 20, false},
		{40 << 20, true},
	} {
		r, err := s.postBytes("/v1/query", readerToken, c.size, c.chunked)
		if err != nil {
			t.Errorf("%d bytes (chunked %v): %v", c.size, c.chunked, err)
			continue
		}
		want(t, 413, r.status, c.size, c.chunked)
		want(t, `{"error":{"code":"BODY_TOO_LARGE","message":"the request body is larger than 8388608 bytes"}}`, r.raw, c.size, c.chunked)
	}
	// A body of exactly the limit is taken.
	r, err := s.postBytesKeepAlive("/v1/query", readerToken, api.MaxBody)
	if err != nil {
		t.Fatal(err)
	}
	want(t, 200, r.status, r.raw)
	// The refusals were audited, and the server serves on.
	want(t, 200, s.query(readerToken, "SHOW LAYOUT").status)
	trail := lines(t, s.auditFile)
	want(t, 8, len(trail))
	for _, line := range trail[:6] {
		if e := parseLine(t, line); e["status"] != 413.0 || e["principal"] != "r" || e["path"] != "/v1/query" {
			t.Errorf("an oversized body was audited as %s", line)
		}
	}
}

// postBytesKeepAlive is postBytes for a body that is taken.
func (s *server) postBytesKeepAlive(path, token string, size int) (resp, error) {
	body := bytes.Repeat([]byte{' '}, size)
	copy(body, `{"q":"SHOW LAYOUT"`)
	body[size-1] = '}'
	req, err := http.NewRequest("POST", s.base+path, bytes.NewReader(body))
	if err != nil {
		return resp{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	return s.do(req), nil
}

// An oversized body sent without waiting for the answer, as a client does that does not look
// at the answer before it has sent everything: the answer is there to be read all the same.
func TestAnOversizedBodyFromAClientThatSendsEverythingFirstIsAnswered(t *testing.T) {
	s := start(t)
	for _, size := range []int{9 << 20, 40 << 20} {
		c, err := net.Dial("tcp", s.api.Addr())
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetDeadline(time.Now().Add(60 * time.Second))
		head := "POST /v1/query HTTP/1.1\r\nHost: 127.0.0.1\r\nAuthorization: Bearer " + readerToken + "\r\nContent-Type: application/json\r\nContent-Length: " + strconv.Itoa(size) + "\r\n\r\n"
		written := make(chan error, 1)
		go func() {
			if _, err := io.WriteString(c, head); err != nil {
				written <- err
				return
			}
			_, err := c.Write(bytes.Repeat([]byte{' '}, size))
			written <- err
		}()
		buf := make([]byte, 4096)
		n, err := io.ReadAtLeast(c, buf, 12)
		answer := string(buf[:n])
		if err != nil || !strings.HasPrefix(answer, "HTTP/1.1 413") {
			t.Errorf("%d bytes: answered with %q, %v", size, answer, err)
		}
		if !strings.Contains(answer, "Connection: close\r\n") {
			t.Errorf("%d bytes: the answer does not close the connection: %q", size, answer)
		}
		_ = c.Close()
		<-written
	}
}

// selfSigned writes a certificate for 127.0.0.1 and localhost and its key into dir, and
// returns the two files and a pool that trusts the certificate.
func selfSigned(t *testing.T, dir string) (certFile, keyFile string, pool *x509.CertPool) {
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
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool = x509.NewCertPool()
	pool.AddCert(cert)
	return certFile, keyFile, pool
}

func TestTheServerSpeaksTLSWhenGivenACertificate(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile, pool := selfSigned(t, dir)
	s := start(t, func(su *setup) {
		su.options = func(o *api.Options) { o.TLSCertFile, o.TLSKeyFile = certFile, keyFile }
	})
	s.base = "https://127.0.0.1:" + strconv.Itoa(s.api.Port())
	s.client = &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		TLSClientConfig:   &tls.Config{RootCAs: pool},
		ForceAttemptHTTP2: true,
	}}
	defer s.client.CloseIdleConnections()
	// The API over TLS is the API.
	want(t, 200, s.call("GET", "/healthz", "").status)
	want(t, 401, s.call("GET", "/v1/snapshot", "").status)
	r := s.query(readerToken, "SELECT AGG_ZONE('zone_A','cooling_demand')")
	want(t, 200, r.status)
	want[any](t, 190.0, r.result(t, 0)["value"])
	want(t, 403, s.query(readerToken, "FORK SCENARIO 'p' FROM LATEST").status)
	big, err := s.postBytes("/v1/query", readerToken, 9<<20, false)
	if err != nil {
		t.Fatal(err)
	}
	want(t, 413, big.status)
	want(t, "BODY_TOO_LARGE", big.errorCode())
	// TLS 1.2 or newer, and HTTP/1.1 also for a client that offers HTTP/2.
	res, err := s.client.Do(s.request("GET", "/healthz", "", nil))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.TLS == nil || res.TLS.Version < tls.VersionTLS12 {
		t.Errorf("the connection state is %+v", res.TLS)
	}
	want(t, "HTTP/1.1", res.Proto)
	for _, version := range []uint16{tls.VersionTLS12, tls.VersionTLS13} {
		c, err := tls.Dial("tcp", s.api.Addr(), &tls.Config{RootCAs: pool, MinVersion: version, MaxVersion: version})
		if err != nil {
			t.Errorf("TLS version %x: %v", version, err)
			continue
		}
		want(t, version, c.ConnectionState().Version)
		_ = c.Close()
	}
	// Older versions of TLS are refused, and so is a client that does not trust the
	// certificate (by itself) and one that speaks plain HTTP.
	for _, version := range []uint16{tls.VersionTLS10, tls.VersionTLS11} {
		c, err := tls.Dial("tcp", s.api.Addr(), &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS10, MaxVersion: version})
		if err == nil {
			_ = c.Close()
			t.Errorf("a connection with TLS version %x was accepted", version)
		}
	}
	if c, err := tls.Dial("tcp", s.api.Addr(), &tls.Config{}); err == nil {
		_ = c.Close()
		t.Error("a client trusted a certificate it does not know")
	}
	plain := &http.Client{Timeout: 5 * time.Second}
	defer plain.CloseIdleConnections()
	if res, err := plain.Get("http://" + s.api.Addr() + "/healthz"); err == nil {
		if res.StatusCode == 200 {
			t.Error("the TLS port answered plain HTTP")
		}
		_ = res.Body.Close()
	}
	// The audit trail names the caller's address as it does without TLS.
	if e := parseLine(t, lines(t, s.auditFile)[0]); e["remote"] != "127.0.0.1" || e["status"] != 401.0 {
		t.Errorf("the first audited request is %v", e)
	}
	// A server needs both files or neither, and files it can read as what they are.
	db := testDB(t)
	audit := openAudit(t, "")
	for _, o := range []api.Options{
		{Addr: "127.0.0.1:0", TLSCertFile: certFile},
		{Addr: "127.0.0.1:0", TLSKeyFile: keyFile},
		{Addr: "127.0.0.1:0", TLSCertFile: certFile, TLSKeyFile: filepath.Join(dir, "missing.pem")},
		{Addr: "127.0.0.1:0", TLSCertFile: filepath.Join(dir, "missing.pem"), TLSKeyFile: keyFile},
		{Addr: "127.0.0.1:0", TLSCertFile: keyFile, TLSKeyFile: certFile},
		{Addr: "127.0.0.1:0", TLSCertFile: certFile, TLSKeyFile: certFile},
	} {
		if srv, err := api.New(db, testAuth(t), audit, o); err == nil || srv != nil {
			t.Errorf("a server was made with the certificate %q and the key %q", o.TLSCertFile, o.TLSKeyFile)
		}
	}
}

// A slow TLS handshake is under the limits, too: a client that connects to the TLS port and
// says nothing is disconnected.
func TestAClientThatDoesNotFinishTheTLSHandshakeIsDisconnected(t *testing.T) {
	certFile, keyFile, _ := selfSigned(t, t.TempDir())
	s := start(t, func(su *setup) {
		su.options = func(o *api.Options) { o.TLSCertFile, o.TLSKeyFile = certFile, keyFile }
		su.before = func(srv *api.Server) {
			srv.SetLimitsForTest(api.TestLimits{ReadHeaderTimeout: 300 * time.Millisecond, ReadTimeout: 300 * time.Millisecond})
		}
	})
	c, err := net.Dial("tcp", s.api.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	begin := time.Now()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, err = io.ReadAll(c)
	if isTimeout(err) || time.Since(begin) > 5*time.Second {
		t.Errorf("the connection was still open after %v (%v)", time.Since(begin), err)
	}
}

// ----------------------------------------------------------------- bodies ---

// The strictness of the body reader: what is not JSON, not an object, of the wrong type,
// nested too deep or out of range is BAD_JSON, wherever it is, and never read as absent.
func TestBodiesAreReadStrictly(t *testing.T) {
	s := start(t)
	deep := func(n int) string { return strings.Repeat("[", n) + strings.Repeat("]", n) }
	for _, c := range []struct {
		path, token, body string
		status            int
		code              string
	}{
		{"/v1/query", readerToken, ``, 400, "BAD_REQUEST"},
		{"/v1/query", readerToken, ` `, 400, "BAD_JSON"},
		{"/v1/query", readerToken, `null`, 400, "BAD_JSON"},
		{"/v1/query", readerToken, `"SHOW LAYOUT"`, 400, "BAD_JSON"},
		{"/v1/query", readerToken, `5`, 400, "BAD_JSON"},
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT"} x`, 400, "BAD_JSON"},
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT"}{}`, 400, "BAD_JSON"},
		{"/v1/query", readerToken, "\ufeff" + `{"q":"SHOW LAYOUT"}`, 400, "BAD_JSON"},
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT",}`, 400, "BAD_JSON"},
		{"/v1/query", readerToken, `{'q':'SHOW LAYOUT'}`, 400, "BAD_JSON"},
		{"/v1/query", readerToken, `{"q":"SHOW` + "\n" + `LAYOUT"}`, 400, "BAD_JSON"},
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT","n":01}`, 400, "BAD_JSON"},
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT","n":NaN}`, 400, "BAD_JSON"},
		{"/v1/query", readerToken, `{"q":null}`, 400, "BAD_REQUEST"},
		{"/v1/query", readerToken, `{"q":["SHOW LAYOUT"]}`, 400, "BAD_JSON"},
		{"/v1/query", readerToken, `{"q":{"q":"SHOW LAYOUT"}}`, 400, "BAD_JSON"},
		{"/v1/query", readerToken, `{"q":true}`, 400, "BAD_JSON"},
		{"/v1/query", readerToken, `{"Q":"SHOW LAYOUT"}`, 400, "BAD_REQUEST"},
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT","params":"x"}`, 400, "BAD_JSON"},
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT","params":5}`, 400, "BAD_JSON"},
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT","params":false}`, 400, "BAD_JSON"},
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT","params":null}`, 200, ""},
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT","params":{}}`, 200, ""},
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT","unknown":[1,{"x":null}],"q2":5}`, 200, ""},
		// Of a key given twice the last one counts.
		{"/v1/query", readerToken, `{"q":5,"q":"SHOW LAYOUT"}`, 200, ""},
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT","q":5}`, 400, "BAD_JSON"},
		// Nesting and numbers, also in members the route does not read.
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT","x":` + deep(64) + `}`, 200, ""},
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT","x":` + deep(65) + `}`, 400, "BAD_JSON"},
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT","x":` + strings.Repeat(`{"a":`, 64) + `1` + strings.Repeat(`}`, 64) + `}`, 400, "BAD_JSON"},
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT","x":` + strings.Repeat(`{"a":`, 63) + `1` + strings.Repeat(`}`, 63) + `}`, 200, ""},
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT","x":` + deep(5000) + `}`, 400, "BAD_JSON"},
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT","x":1e308}`, 200, ""},
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT","x":1e309}`, 400, "BAD_JSON"},
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT","x":-1E+999}`, 400, "BAD_JSON"},
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT","x":1e-999}`, 200, ""},
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT","x":` + strings.Repeat("9", 308) + `}`, 200, ""},
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT","x":` + strings.Repeat("9", 310) + `}`, 400, "BAD_JSON"},
		{"/v1/query", readerToken, `{"q":"SHOW LAYOUT","x":"1e999 [[[[ \" {{{{"}`, 200, ""},
		{"/v1/query", analystToken, `{"q":"FORK SCENARIO 'n' FROM LATEST; PATCH SCENARIO 'n' SET demand('EQ-X') = :v","params":{"v":1e999}}`, 400, "BAD_JSON"},
		// The options of the compiler.
		{"/v1/layout/compile", adminToken, `{"apply":1}`, 400, "BAD_JSON"},
		{"/v1/layout/compile", adminToken, `{"apply":"true"}`, 400, "BAD_JSON"},
		{"/v1/layout/compile", adminToken, `{"apply":null,"expectedRepetitions":null,"memoryLimitBytes":null,"minGain":null}`, 200, ""},
		{"/v1/layout/compile", adminToken, `{"apply":false,"expectedRepetitions":"100"}`, 400, "BAD_JSON"},
		{"/v1/layout/compile", adminToken, `{"apply":false,"expectedRepetitions":1.5}`, 400, "BAD_JSON"},
		{"/v1/layout/compile", adminToken, `{"apply":false,"expectedRepetitions":1e3}`, 200, ""},
		{"/v1/layout/compile", adminToken, `{"apply":false,"expectedRepetitions":100.0}`, 200, ""},
		{"/v1/layout/compile", adminToken, `{"apply":false,"expectedRepetitions":9223372036854775807}`, 200, ""},
		{"/v1/layout/compile", adminToken, `{"apply":false,"expectedRepetitions":9223372036854775808}`, 400, "BAD_JSON"},
		{"/v1/layout/compile", adminToken, `{"apply":false,"expectedRepetitions":1e15}`, 200, ""},
		{"/v1/layout/compile", adminToken, `{"apply":false,"expectedRepetitions":9e15}`, 400, "BAD_JSON"},
		{"/v1/layout/compile", adminToken, `{"apply":false,"expectedRepetitions":true}`, 400, "BAD_JSON"},
		{"/v1/layout/compile", adminToken, `{"apply":false,"memoryLimitBytes":-1}`, 400, "BAD_OPTION"},
		{"/v1/layout/compile", adminToken, `{"apply":false,"memoryLimitBytes":"1"}`, 400, "BAD_JSON"},
		{"/v1/layout/compile", adminToken, `{"apply":false,"memoryLimitBytes":0}`, 200, ""},
		{"/v1/layout/compile", adminToken, `{"apply":false,"minGain":"0.1"}`, 400, "BAD_JSON"},
		{"/v1/layout/compile", adminToken, `{"apply":false,"minGain":[0.1]}`, 400, "BAD_JSON"},
		{"/v1/layout/compile", adminToken, `{"apply":false,"minGain":0.1}`, 200, ""},
		{"/v1/layout/compile", adminToken, `{"apply":false,"minGain":0}`, 200, ""},
		{"/v1/layout/compile", adminToken, `{"apply":false,"minGain":1}`, 400, "BAD_OPTION"},
		{"/v1/layout/compile", adminToken, `{"apply":false,"minGain":-0.5}`, 400, "BAD_OPTION"},
		{"/v1/layout/compile", adminToken, `[]`, 400, "BAD_JSON"},
		{"/v1/layout/compile", adminToken, ``, 200, ""},
		// The policy of a switch.
		{"/v1/layout/switch", adminToken, `{}`, 400, "UNKNOWN_POLICY"},
		{"/v1/layout/switch", adminToken, ``, 400, "UNKNOWN_POLICY"},
		{"/v1/layout/switch", adminToken, `{"policy":null}`, 400, "UNKNOWN_POLICY"},
		{"/v1/layout/switch", adminToken, `{"policy":""}`, 400, "UNKNOWN_POLICY"},
		{"/v1/layout/switch", adminToken, `{"policy":5}`, 400, "BAD_JSON"},
		{"/v1/layout/switch", adminToken, `{"policy":["rcm"]}`, 400, "BAD_JSON"},
		{"/v1/layout/switch", adminToken, `{"policy":" Zone_Blocks "}`, 200, ""},
		// Readings and connection changes.
		{"/v1/events", ingestToken, `{"events":{}}`, 400, "BAD_JSON"},
		{"/v1/events", ingestToken, `{"events":"x"}`, 400, "BAD_JSON"},
		{"/v1/events", ingestToken, `{"events":null}`, 400, "BAD_EVENT"},
		{"/v1/events", ingestToken, `{"events":[[]]}`, 400, "BAD_EVENT"},
		{"/v1/events", ingestToken, `{"events":[null]}`, 400, "BAD_EVENT"},
		{"/v1/events", ingestToken, `{"events":[{"eventId":7}]}`, 400, "BAD_JSON"},
		{"/v1/events", ingestToken, `{"events":[{"eventId":"s1","assetId":"EQ-X","field":"demand","eventTime":"now","value":1}]}`, 400, "BAD_JSON"},
		{"/v1/events", ingestToken, `{"events":[{"eventId":"s2","assetId":"EQ-X","field":"demand","eventTime":1700000000001,"value":1,"unit":"L/min"},{"eventId":"s3","value":"1"}]}`, 400, "BAD_JSON"},
		{"/v1/topology", adminToken, `{"ops":{}}`, 400, "BAD_JSON"},
		{"/v1/topology", adminToken, `{"ops":null}`, 400, "BAD_OP"},
		{"/v1/topology", adminToken, `{"ops":[null]}`, 400, "BAD_OP"},
		{"/v1/topology", adminToken, `{"ops":[{"op":"set_link_open","id":"A-X","open":"no"}]}`, 400, "BAD_JSON"},
		{"/v1/topology", adminToken, `{"ops":[{"op":"set_link_open","id":"A-X","open":true},{"op":"set_link_open","id":7}]}`, 400, "BAD_JSON"},
	} {
		r := s.post(c.path, c.token, c.body)
		if r.status != c.status || r.errorCode() != c.code {
			t.Errorf("%s %.120s: got %d %s (%s), want %d %s", c.path, c.body, r.status, r.errorCode(), r.errorMessage(), c.status, c.code)
		}
	}
	// Nothing of the refused batches was applied: no reading (s2 came with a bad s3), no
	// connection change, no scenario.
	want(t, "V1", s.db.Current().Token.Snapshot())
	want(t, "T1", s.db.Current().Token.Topology())
	want[any](t, 0.0, s.call("GET", "/v1/snapshot", readerToken).body["scenarios"])
	// The messages say which member was wrong, and what it must be.
	for body, message := range map[string]string{
		`{"q":5}`:                          "'q' must be a string",
		`{"q":"SHOW LAYOUT","params":[1]}`: "'params' must be an object",
		`[1]`:                              "expected a JSON object",
	} {
		want(t, message, s.post("/v1/query", readerToken, body).errorMessage(), body)
	}
	for body, message := range map[string]string{
		`{"apply":"yes"}`:             "'apply' must be true or false",
		`{"expectedRepetitions":1.5}`: "'expectedRepetitions' must be a whole number",
		`{"memoryLimitBytes":"1"}`:    "'memoryLimitBytes' must be a whole number",
		`{"minGain":"x"}`:             "'minGain' must be a number",
		`{"memoryLimitBytes":-1}`:     "memoryLimitBytes must not be negative",
	} {
		want(t, message, s.post("/v1/layout/compile", adminToken, body).errorMessage(), body)
	}
	want(t, "'events' must be an array", s.post("/v1/events", ingestToken, `{"events":{}}`).errorMessage())
	want(t, "the body needs an 'events' array", s.post("/v1/events", ingestToken, `{}`).errorMessage())
	want(t, "'ops' must be an array", s.post("/v1/topology", adminToken, `{"ops":5}`).errorMessage())
	want(t, "the body needs an 'ops' array", s.post("/v1/topology", adminToken, `{}`).errorMessage())
	want(t, "the body needs the statements in 'q'", s.post("/v1/query", readerToken, `{}`).errorMessage())
	want(t, "layout policy is missing", s.post("/v1/layout/switch", adminToken, `{}`).errorMessage())
	want(t, "unknown layout policy 'spiral'", s.post("/v1/layout/switch", adminToken, `{"policy":"spiral"}`).errorMessage())
}

// Text that is not valid Unicode (half of a surrogate pair, written as an escape, or bytes
// that are not UTF-8) is never quietly turned into other text: a name that holds it is not
// the name of anything, and cannot be given to anything.
func TestTextThatIsNotUnicodeDoesNotBecomeAnotherName(t *testing.T) {
	s := start(t)
	// An asset and a scenario whose names are the replacement character, which is what the
	// JSON reader of the standard library makes of text it cannot read.
	top := s.post("/v1/topology", adminToken, `{"ops":[{"op":"add_asset","id":"\ufffd","kind":"equipment","zone":"\ufffd"},{"op":"add_link","id":"L\ufffd","from":"BRANCH-A","to":"\ufffd","directed":true,"conductance":10}]}`)
	want(t, 200, top.status, top.raw)
	want(t, 200, s.query(analystToken, "FORK SCENARIO '\ufffd' FROM LATEST").status)
	half := `\ud800`
	raw := "\xff"
	for _, bad := range []string{half, raw} {
		for _, c := range []struct {
			body   string
			status int
			code   string
		}{
			{`{"q":"SELECT AGG_ZONE('` + bad + `','asset_count')"}`, 404, "UNKNOWN_ZONE"},
			{`{"q":"TRACE CONNECTIONS FROM ASSET '` + bad + `'"}`, 404, "UNKNOWN_ASSET"},
			{`{"q":"SELECT AGG_ZONE('zone_A','demand') IN SCENARIO '` + bad + `'"}`, 404, "UNKNOWN_SCENARIO"},
			{`{"q":"DROP SCENARIO '` + bad + `'"}`, 404, "UNKNOWN_SCENARIO"},
			{`{"q":"FORK SCENARIO '` + bad + `' FROM LATEST"}`, 400, "BAD_SCENARIO_NAME"},
			{`{"q":"PATCH SCENARIO '\ufffd' SET demand('` + bad + `') = 5"}`, 404, "UNKNOWN_ASSET"},
			{`{"q":"PATCH SCENARIO '\ufffd' SET link('L` + bad + `') = CLOSED"}`, 404, "UNKNOWN_LINK"},
			{`{"q":"PATCH SCENARIO '\ufffd' SET demand = :p","params":{"p":{"` + bad + `":5}}}`, 404, "UNKNOWN_ASSET"},
			{`{"q":"PATCH SCENARIO '\ufffd' SET demand = :` + bad + `","params":{"` + bad + `":{"EQ-X":5}}}`, 400, "SYNTAX_ERROR"},
		} {
			r := s.post("/v1/query", adminToken, c.body)
			if r.status != c.status || r.errorCode() != c.code {
				t.Errorf("%q: got %d %s (%s), want %d %s", c.body, r.status, r.errorCode(), r.errorMessage(), c.status, c.code)
			}
		}
		r := s.post("/v1/topology", adminToken, `{"ops":[{"op":"remove_link","id":"L`+bad+`"}]}`)
		if r.status == 200 {
			t.Errorf("a link was removed by the name %q: %s", bad, r.raw)
		}
		r = s.post("/v1/events", ingestToken, `{"events":[{"eventId":"u1`+bad+`","assetId":"`+bad+`","field":"demand","eventTime":`+strconv.FormatInt(demoT0+50, 10)+`,"value":9,"unit":"L/min"}]}`)
		if r.status == 200 && toJSON(t, r.body["outcomes"]) == `["applied"]` {
			t.Errorf("a reading was applied to the asset %q: %s", bad, r.raw)
		}
		r = s.post("/v1/layout/switch", adminToken, `{"policy":"rcm`+bad+`"}`)
		want(t, "UNKNOWN_POLICY", r.errorCode())
	}
	// The scenario, the asset and the link by their real names are untouched and reachable.
	r := s.query(adminToken, "SELECT AGG_ZONE('\ufffd','asset_count') IN SCENARIO '\ufffd'; PATCH SCENARIO '\ufffd' SET demand('\ufffd') = 5, link('L\ufffd') = CLOSED; DROP SCENARIO '\ufffd'")
	want(t, 200, r.status, r.raw)
	want[any](t, 1.0, r.result(t, 0)["value"])
	// A whole pair written as two escapes is one character, and reads as such.
	pair := s.post("/v1/query", analystToken, `{"q":"FORK SCENARIO '\ud83d\ude00' FROM LATEST; SHOW SCENARIOS"}`)
	want(t, 200, pair.status, pair.raw)
	if !strings.Contains(pair.raw, `"name":"`+"\U0001F600"+`"`) {
		t.Errorf("the scenario is listed as %s", pair.raw)
	}
}

// The members of a body are read as a JSON decoder with UseNumber reads them, for every text
// that decoder reads without changing it.
func TestMembersAreReadAsTheStandardDecoderReadsThem(t *testing.T) {
	for _, text := range []string{
		`{}`,
		`{"a":1,"b":-2.5e3,"c":"x","d":true,"e":false,"f":null,"g":[],"h":{},"i":[1,"2",[3,{"4":5}]]}`,
		`{ "a" : { "b" : [ 1 , 2 , { "c" : "\"\\\/\b\f\n\r\t\u00e9\u20ac\ud83d\ude00" } ] } , "n" : 123456789012345678901234567890 }`,
		`{"a":"","":"a","x":{"":{"":[]}},"dup":1,"dup":[2],"0":0,"-0":-0,"e":1E+2,"f":0.000}`,
		"{\"a\":\t[\r\n1 ,\n2]\n}",
		`{"params":{"approved_input":{"EQ-X":110,"EQ-Z":45.5}},"q":"SHOW LAYOUT"}`,
	} {
		got, err := api.DecodeBodyForTest([]byte(text))
		if err != nil {
			t.Errorf("%s: %v", text, err)
			continue
		}
		dec := json.NewDecoder(strings.NewReader(text))
		dec.UseNumber()
		var expected map[string]any
		if err := dec.Decode(&expected); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, expected) {
			t.Errorf("%s:\n got %#v\nwant %#v", text, got, expected)
		}
	}
	// Numbers stay as they were written: no float64 on the way.
	got, err := api.DecodeBodyForTest([]byte(`{"n":9007199254740993,"m":{"k":[0.1e-7]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got["n"] != json.Number("9007199254740993") || !reflect.DeepEqual(got["m"], map[string]any{"k": []any{json.Number("0.1e-7")}}) {
		t.Errorf("the numbers were read as %#v", got)
	}
}

// --------------------------------------------------------------------- fuzz ---

// fuzzRoutes are the routes that take a JSON body.
var fuzzRoutes = []struct{ path, token string }{
	{"/v1/query", adminToken},
	{"/v1/events", ingestToken},
	{"/v1/topology", adminToken},
	{"/v1/layout/compile", adminToken},
	{"/v1/layout/switch", adminToken},
	{"/v1/query", readerToken},
}

// fuzzTarget is the server the fuzzed bodies are sent to, without a network in between. It
// is replaced every so often, so that what the bodies leave behind does not pile up.
var fuzzTarget struct {
	sync.Mutex
	db    *engine.DB
	audit *api.AuditLog
	srv   *api.Server
	runs  int
}

// recorder is the answer of a request that was made without a network.
type recorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (r *recorder) Header() http.Header { return r.header }
func (r *recorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
}
func (r *recorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = 200
	}
	return r.body.Write(p)
}

// serveDirect hands one request to the server, one caller at a time.
func serveDirect(t testing.TB, path, token, contentType string, body []byte) *recorder {
	t.Helper()
	fuzzTarget.Lock()
	defer fuzzTarget.Unlock()
	if fuzzTarget.srv == nil || fuzzTarget.runs >= 500 {
		if fuzzTarget.db != nil {
			_ = fuzzTarget.db.Close()
		}
		c := engine.NewConfig()
		c.BlockNodes = 8
		c.SyncWal = false
		c.VerifyEvery = 1
		c.MaxScenarios = 16
		c.SolveTimeLimitMillis = 2000
		db, err := engine.Open(c)
		if err != nil {
			t.Fatal(err)
		}
		// The demo model is loaded through the routes that are fuzzed.
		audit, err := api.NewAuditLog("")
		if err != nil {
			t.Fatal(err)
		}
		srv, err := api.New(db, testAuth(t), audit, api.Options{Addr: "127.0.0.1:0"})
		if err != nil {
			t.Fatal(err)
		}
		srv.SetStderrForTest(io.Discard)
		fuzzTarget.db, fuzzTarget.audit, fuzzTarget.srv, fuzzTarget.runs = db, audit, srv, 0
		for _, seed := range fuzzSetup {
			rec := &recorder{header: http.Header{}}
			req, _ := http.NewRequest("POST", "http://127.0.0.1"+seed.path, strings.NewReader(seed.body))
			req.Header.Set("Authorization", "Bearer "+adminToken)
			req.Header.Set("Content-Type", "application/json")
			srv.ServeHTTP(rec, req)
			if rec.status != 200 {
				t.Fatalf("setting up %s: %d %s", seed.path, rec.status, rec.body.String())
			}
		}
	}
	fuzzTarget.runs++
	rec := &recorder{header: http.Header{}}
	req, err := http.NewRequest("POST", "http://127.0.0.1"+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.RemoteAddr = "127.0.0.1:50000"
	req.Header.Set("Authorization", "Bearer "+token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	fuzzTarget.srv.ServeHTTP(rec, req)
	return rec
}

// fuzzSetup loads the demo model over HTTP.
var fuzzSetup = []struct{ path, body string }{
	{"/v1/topology", `{"ops":[
		{"op":"add_asset","id":"PCW-SUPPLY","kind":"supply","head":400},
		{"op":"add_asset","id":"BRANCH-A","kind":"junction"},
		{"op":"add_asset","id":"BRANCH-B","kind":"junction"},
		{"op":"add_asset","id":"EQ-X","kind":"equipment","zone":"zone_A"},
		{"op":"add_asset","id":"EQ-Y","kind":"equipment","zone":"zone_A"},
		{"op":"add_asset","id":"EQ-P","kind":"equipment","zone":"zone_B"},
		{"op":"add_link","id":"MAIN-A","from":"PCW-SUPPLY","to":"BRANCH-A","directed":false,"open":true,"conductance":40},
		{"op":"add_link","id":"MAIN-B","from":"PCW-SUPPLY","to":"BRANCH-B","directed":false,"open":true,"conductance":40},
		{"op":"add_link","id":"LOOP-AB","from":"BRANCH-A","to":"BRANCH-B","directed":false,"open":true,"conductance":15},
		{"op":"add_link","id":"A-X","from":"BRANCH-A","to":"EQ-X","directed":true,"open":true,"conductance":10},
		{"op":"add_link","id":"A-Y","from":"BRANCH-A","to":"EQ-Y","directed":true,"open":true,"conductance":10},
		{"op":"add_link","id":"B-P","from":"BRANCH-B","to":"EQ-P","directed":true,"open":true,"conductance":10}]}`},
	{"/v1/events", `{"events":[
		{"eventId":"f1","assetId":"EQ-X","field":"demand","eventTime":1700000000000,"value":100,"unit":"L/min"},
		{"eventId":"f2","assetId":"EQ-Y","field":"demand","eventTime":1700000000000,"value":50,"unit":"L/min"},
		{"eventId":"f3","assetId":"EQ-P","field":"demand","eventTime":1700000000000,"value":70,"unit":"L/min"},
		{"eventId":"f4","assetId":"EQ-X","field":"temperature","eventTime":1700000000000,"value":21.5,"unit":"degC"}]}`},
}

// fuzzBodies are bodies the fuzzer starts from: what every route takes, and what it refuses.
var fuzzBodies = []string{
	``, `{}`, `[]`, `null`, `{"q":5}`, `{not json`,
	`{"q":"SHOW LAYOUT; SHOW SNAPSHOT; SHOW VERSIONS; SHOW SCENARIOS"}`,
	`{"q":"SELECT AGG_ZONE('zone_A','cooling_demand') AT VERSION 1; TRACE CONNECTIONS FROM 'zone_A'; SELECT CONNECTED('EQ-X','EQ-P')"}`,
	`{"q":"FORK SCENARIO 'p' FROM LATEST; PATCH SCENARIO 'p' SET virtual_demand = :in, link('A-Y') = CLOSED, temperature('EQ-X') = :t; SOLVE SCENARIO 'p' USING validated_model; COMPARE SCENARIO 'p' WITH BASE; SELECT AGG_ZONE('zone_A','demand') IN ALL SCENARIOS; DROP SCENARIO 'p'","params":{"in":{"EQ-X":110,"EQ-Y":45.5},"t":31.5}}`,
	`{"q":"PATCH SCENARIO 'p' SET demand = :in","params":{"in":{"EQ-X":"much","\ud800":1e999}}}`,
	`{"q":"SOLVE LATEST USING validated_model; EXPLAIN LOCALITY AGG_ZONE('zone_A','demand'); SELECT SUBTREE_SUM('BRANCH-A')"}`,
	`{"q":"SELEKT","params":[1]}`,
	`{"q":"SELECT AGG_ZONE('nowhere','demand'); SHOW LAYOUT"}`,
	`{"events":[{"eventId":"z1","assetId":"EQ-X","field":"demand","eventTime":1700000001000,"value":120,"unit":"L/min"},{"eventId":"z2","assetId":"EQ-Y","field":"demand","eventTime":1700000001000,"quality":"missing"},{"eventId":"z3","assetId":"nobody","field":"demand","eventTime":5,"value":1,"unit":"m3/h"}]}`,
	`{"events":[{"eventId":"z4","assetId":"EQ-X","field":"pressure","eventTime":1700000002000,"value":"120.5","unit":"kPa","quality":"uncertain"}]}`,
	`{"events":[5,null,[],{}]}`, `{"events":{}}`,
	`{"ops":[{"op":"set_link_open","id":"A-X","open":false},{"op":"add_asset","id":"EQ-N","kind":"equipment","zone":"zone_A"},{"op":"add_link","id":"A-N","from":"BRANCH-A","to":"EQ-N","directed":true,"conductance":10}]}`,
	`{"ops":[{"op":"remove_link","id":"A-Y"},{"op":"remove_asset","id":"EQ-Y"},{"op":"set_asset_zone","id":"EQ-P","zone":"zone_A"},{"op":"set_supply_head","id":"PCW-SUPPLY","head":-0.0},{"op":"set_link_conductance","id":"A-X","conductance":1e-3}]}`,
	`{"ops":[{"op":"add_asset","id":"n1","kind":"equipment","zone":5}]}`, `{"ops":[7]}`,
	`{"apply":false,"expectedRepetitions":1000}`, `{"apply":true,"memoryLimitBytes":1048576,"minGain":0.01}`, `{"apply":"yes"}`, `{"expectedRepetitions":-5}`, `{"minGain":1e999}`,
	`{"policy":"rcm"}`, `{"policy":"zone_blocks"}`, `{"policy":"spiral"}`, `{"policy":5}`,
	`{"x":` + strings.Repeat("[", 70) + strings.Repeat("]", 70) + `}`,
}

// checkAnswer checks an answer of a JSON route: a known status, the headers of the API, and
// a JSON object that is an error exactly when the status says so.
func checkAnswer(t testing.TB, rec *recorder, what string) {
	t.Helper()
	switch rec.status {
	case 200, 400, 403, 404, 409, 415, 429:
	default:
		t.Fatalf("%s: status %d: %s", what, rec.status, rec.body.String())
	}
	checkHeaders(t, rec.header, what)
	var body map[string]json.RawMessage
	if err := json.Unmarshal(rec.body.Bytes(), &body); err != nil {
		t.Fatalf("%s: the answer is not a JSON object: %v: %s", what, err, rec.body.String())
	}
	var e struct {
		Code    *string `json:"code"`
		Message *string `json:"message"`
	}
	raw, isError := body["error"]
	if isError != (rec.status != 200) {
		t.Fatalf("%s: status %d with the body %s", what, rec.status, rec.body.String())
	}
	if isError {
		if err := json.Unmarshal(raw, &e); err != nil || e.Code == nil || *e.Code == "" || e.Message == nil || *e.Message == "" {
			t.Fatalf("%s: the error is %s", what, raw)
		}
		if *e.Code == "INTERNAL" {
			t.Fatalf("%s: %s", what, rec.body.String())
		}
	}
}

// FuzzRequestBodies sends any bytes as the body of the routes that take JSON. Nothing may
// panic (a panic would be answered with 500), and every answer is JSON with a known status.
func FuzzRequestBodies(f *testing.F) {
	for route := range fuzzRoutes {
		for _, body := range fuzzBodies {
			f.Add(uint8(route), true, []byte(body))
		}
	}
	f.Add(uint8(0), false, []byte(`{"q":"SHOW LAYOUT"}`))
	f.Fuzz(func(t *testing.T, route uint8, declared bool, body []byte) {
		r := fuzzRoutes[int(route)%len(fuzzRoutes)]
		contentType := "application/json"
		if !declared {
			contentType = "text/plain"
		}
		rec := serveDirect(t, r.path, r.token, contentType, body)
		checkAnswer(t, rec, r.path)
		if !declared && len(body) > 0 && rec.status != 415 {
			t.Fatalf("%s: a body that was not declared as JSON was answered with %d", r.path, rec.status)
		}
		// The body reader on its own: what it takes, the standard decoder takes too.
		if members, err := api.DecodeBodyForTest(body); err == nil {
			var std map[string]any
			if err := json.Unmarshal(body, &std); err != nil || len(std) != len(members) {
				t.Fatalf("the body reader took %q, which the standard decoder reads as %v (%v)", body, std, err)
			}
		} else {
			var refused *engine.Error
			if !errors.As(err, &refused) || refused.Code != "BAD_JSON" || refused.Status != 400 {
				t.Fatalf("the body reader refused %q with %v", body, err)
			}
		}
	})
}

// The seeds of FuzzRequestBodies, sent to every route.
func TestTheSeedsOfFuzzRequestBodiesAreAnsweredInTheAPIsOwnForm(t *testing.T) {
	statuses := map[int]int{}
	for _, r := range fuzzRoutes {
		for _, body := range fuzzBodies {
			rec := serveDirect(t, r.path, r.token, "application/json", []byte(body))
			checkAnswer(t, rec, r.path+" "+body)
			statuses[rec.status]++
		}
	}
	for _, status := range []int{200, 400, 404, 409} {
		if statuses[status] == 0 {
			t.Errorf("no seed was answered with %d: %v", status, statuses)
		}
	}
}
