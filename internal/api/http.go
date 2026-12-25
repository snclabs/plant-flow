package api

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
	"github.com/snclabs/plant-flow/internal/pql"
)

// MaxBody is the largest accepted request body, in bytes.
const MaxBody = 8 << 20

// The limits of the server. A Server takes them when it is made; tests shorten some.
const (
	// defaultBusyWait is how long a request waits for a place among the computing requests
	// before it is answered with 503 BUSY.
	defaultBusyWait = 30 * time.Second
	// defaultReadHeaderTimeout is how long a client may take to send the head of a request.
	defaultReadHeaderTimeout = 10 * time.Second
	// defaultReadTimeout is how long a client may take to send a whole request.
	defaultReadTimeout = 60 * time.Second
	// defaultWriteTimeout is how long answering may take, from the end of the request head to
	// the last byte of the response; a model run may take a while.
	defaultWriteTimeout = 15 * time.Minute
	// defaultIdleTimeout is how long a connection may stay open between two requests.
	defaultIdleTimeout = 120 * time.Second
	// defaultMaxHeaderBytes is the largest accepted request head.
	defaultMaxHeaderBytes = 64 << 10
	// defaultMaxConnections is the largest number of connections open at one time.
	defaultMaxConnections = 1024
	// defaultShutdownGrace is how long Close waits for running requests to finish.
	defaultShutdownGrace = 10 * time.Second
	// drainLimit is how much of an oversized body is read and thrown away, so that the client
	// receives the answer instead of a reset connection.
	drainLimit = 4 * MaxBody
)

// Options are the settings of a Server.
type Options struct {
	// Addr is the address to listen on, as net.Listen takes it: "127.0.0.1:7420", or
	// "127.0.0.1:0" for a port chosen by the system.
	Addr string
	// Workers is the number of requests that may compute at one time; at least 2 are allowed
	// whatever it says. Writes (readings, connection changes, layout changes, checkpoints)
	// are counted apart from reads, at half this number and at least 2, so that queries
	// cannot starve the ingest path.
	Workers int
	// TLSCertFile and TLSKeyFile name a certificate and its private key in PEM form. With
	// both set the server speaks HTTPS (TLS 1.2 or newer); with neither, plain HTTP. Setting
	// one without the other is an error.
	TLSCertFile, TLSKeyFile string
}

// limits are the bounds a Server puts on its clients.
type limits struct {
	busyWait          time.Duration
	readHeaderTimeout time.Duration
	readTimeout       time.Duration
	writeTimeout      time.Duration
	idleTimeout       time.Duration
	maxHeaderBytes    int
	maxConnections    int
	shutdownGrace     time.Duration
}

// reply is the answer of a route: the status, the body and what the audit trail should say.
type reply struct {
	status int
	body   any
	note   string
}

// handler answers a request that was authenticated and authorised for its route.
type handler func(s *Server, w http.ResponseWriter, r *http.Request, who *Principal) (reply, error)

// route is one path of the API.
type route struct {
	method string
	role   string
	write  bool
	handle handler
}

// refusal is a refusal decided by the server itself, with what the audit trail should say.
type refusal struct {
	status  int
	code    string
	message string
	note    string
	allow   string // the value of the Allow header of a 405
}

func (e *refusal) Error() string {
	return e.message
}

// errorInfo is the "error" member of an error answer.
type errorInfo struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// errorBody is the body of an error answer.
type errorBody struct {
	Error errorInfo `json:"error"`
}

// queryErrorBody is the body of the answer to a script that failed midway: the error, how
// many statements completed, and their results.
type queryErrorBody struct {
	Error               errorInfo             `json:"error"`
	CompletedStatements int                   `json:"completedStatements"`
	Results             []*engine.QueryResult `json:"results"`
}

func errorOf(code, message string) errorBody {
	return errorBody{Error: errorInfo{Code: code, Message: message}}
}

// member is one member of a JSON object that is written in a fixed order.
type member struct {
	key   string
	value any
}

// object is a JSON object whose members are written in the order given.
type object []member

// MarshalJSON writes the members in their order.
func (o object) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, m := range o {
		if i > 0 {
			buf.WriteByte(',')
		}
		key, err := encodeJSON(m.key)
		if err != nil {
			return nil, err
		}
		value, err := encodeJSON(m.value)
		if err != nil {
			return nil, err
		}
		buf.Write(key)
		buf.WriteByte(':')
		buf.Write(value)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// encodeJSON writes a value as JSON the way the Java version did: the characters <, > and &
// are written as they are, and nothing follows the value.
func encodeJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}), nil
}

// Server is the HTTP interface: a read-only sidecar for analysis clients.
//
// It accepts readings and connection changes coming from the plant's historian or asset
// model, and answers queries. No route sends anything to a control system.
//
// Every connection the server accepts is served by a goroutine of its own, so a client that
// opens connections and sends nothing cannot take anything away from everybody else; the
// limits of the server (time to send a request, time to answer, size of the request head,
// number of connections) end such connections. The work itself is bounded separately: a fixed
// number of requests may compute at once, reads and writes counted apart so that queries
// cannot starve the ingest path.
//
// The server speaks HTTP/1.1 only, also over TLS, so that every limit that is counted per
// connection holds per request.
type Server struct {
	db     *engine.DB
	auth   *Auth
	audit  *AuditLog
	opt    Options
	limits limits
	routes map[string]*route
	reads  chan struct{} // one token per computing read
	writes chan struct{} // one token per computing write
	tls    *tls.Config   // nil for plain HTTP
	stderr io.Writer     // where failures inside the server are reported

	closing chan struct{} // closed when Close begins

	mu      sync.Mutex
	srv     *http.Server
	ln      net.Listener
	done    chan struct{} // closed when the serving goroutine has ended
	started bool
	closed  bool
}

// New returns a server for db that is not listening yet; see Start.
//
// auth says who may call (see Auth; with Insecure every caller is an administrator, and the
// server then refuses requests that a browser sent from another site, see ServeHTTP), and
// every request is recorded in audit. An error is returned for a missing argument, an address
// that is not host:port, an Auth without authentication together with an address that is not
// a loopback address (127.x.x.x, ::1 or the name localhost), a certificate without a key or a
// key without a certificate, and a certificate that cannot be loaded.
func New(db *engine.DB, auth *Auth, audit *AuditLog, opt Options) (*Server, error) {
	if db == nil || auth == nil || audit == nil {
		return nil, errors.New("the server needs a database, an Auth and an AuditLog")
	}
	if opt.Addr == "" {
		return nil, errors.New("the server needs an address to listen on")
	}
	host, _, err := net.SplitHostPort(opt.Addr)
	if err != nil {
		return nil, fmt.Errorf("the address to listen on must be host:port: %w", err)
	}
	if auth.IsOpen() && !loopbackAddress(host) {
		// Without tokens the only protection is that the server listens on loopback.
		return nil, errors.New("a server without authentication listens on a loopback address only")
	}
	if (opt.TLSCertFile == "") != (opt.TLSKeyFile == "") {
		return nil, errors.New("TLS needs both a certificate file and a key file")
	}
	work := max(2, opt.Workers)
	s := &Server{
		db:    db,
		auth:  auth,
		audit: audit,
		opt:   opt,
		limits: limits{
			busyWait:          defaultBusyWait,
			readHeaderTimeout: defaultReadHeaderTimeout,
			readTimeout:       defaultReadTimeout,
			writeTimeout:      defaultWriteTimeout,
			idleTimeout:       defaultIdleTimeout,
			maxHeaderBytes:    defaultMaxHeaderBytes,
			maxConnections:    defaultMaxConnections,
			shutdownGrace:     defaultShutdownGrace,
		},
		routes:  map[string]*route{},
		reads:   make(chan struct{}, work),
		writes:  make(chan struct{}, max(2, work/2)),
		stderr:  os.Stderr,
		closing: make(chan struct{}),
	}
	if opt.TLSCertFile != "" {
		cert, err := tls.LoadX509KeyPair(opt.TLSCertFile, opt.TLSKeyFile)
		if err != nil {
			return nil, fmt.Errorf("cannot load the TLS certificate: %w", err)
		}
		s.tls = &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{cert},
			NextProtos:   []string{"http/1.1"},
		}
	}
	s.route("/v1/query", http.MethodPost, RoleReader, false, (*Server).query)
	s.route("/v1/events", http.MethodPost, RoleIngest, true, (*Server).events)
	s.route("/v1/topology", http.MethodPost, RoleAdmin, true, (*Server).topology)
	s.route("/v1/snapshot", http.MethodGet, RoleReader, false, (*Server).snapshot)
	s.route("/v1/versions", http.MethodGet, RoleReader, false, func(s *Server, _ http.ResponseWriter, _ *http.Request, _ *Principal) (reply, error) {
		return reply{status: 200, body: object{{"versions", s.db.Versions()}}}, nil
	})
	s.route("/v1/corrections", http.MethodGet, RoleReader, false, func(s *Server, _ http.ResponseWriter, _ *http.Request, _ *Principal) (reply, error) {
		return reply{status: 200, body: object{{"corrections", s.db.Corrections()}}}, nil
	})
	s.route("/v1/layout", http.MethodGet, RoleReader, false, func(s *Server, _ http.ResponseWriter, _ *http.Request, _ *Principal) (reply, error) {
		return reply{status: 200, body: s.db.Queries().ShowLayout()}, nil
	})
	s.route("/v1/layout/compile", http.MethodPost, RoleAdmin, true, (*Server).compile)
	s.route("/v1/layout/switch", http.MethodPost, RoleAdmin, true, (*Server).switchLayout)
	s.route("/v1/checkpoint", http.MethodPost, RoleAdmin, true, (*Server).checkpoint)
	s.route("/v1/audit", http.MethodGet, RoleAdmin, false, (*Server).auditTrail)
	return s, nil
}

func (s *Server) route(path, method, role string, write bool, h handler) {
	s.routes[path] = &route{method: method, role: role, write: write, handle: h}
}

// Start binds the address and serves in the background. It returns the error of binding; a
// server can be started once.
func (s *Server) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("the server is closed")
	}
	if s.started {
		return errors.New("the server was started before")
	}
	ln, err := net.Listen("tcp", s.opt.Addr)
	if err != nil {
		return err
	}
	// The limit of connections is counted below TLS: a connection takes its place before the
	// handshake, not after.
	var serving net.Listener = newLimitListener(ln, s.limits.maxConnections)
	if s.tls != nil {
		serving = tls.NewListener(serving, s.tls)
	}
	s.srv = &http.Server{
		Handler:           s,
		ReadHeaderTimeout: s.limits.readHeaderTimeout,
		ReadTimeout:       s.limits.readTimeout,
		WriteTimeout:      s.limits.writeTimeout,
		IdleTimeout:       s.limits.idleTimeout,
		MaxHeaderBytes:    s.limits.maxHeaderBytes,
		// HTTP/1.1 only: an empty, non-nil map turns HTTP/2 off.
		TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){},
		// What the server of the standard library has to say is about clients that broke off
		// or sent something that is not HTTP; a caller could fill the log with it at will.
		ErrorLog: log.New(io.Discard, "", 0),
	}
	s.ln = ln
	s.done = make(chan struct{})
	s.started = true
	go func(srv *http.Server, done chan struct{}) {
		defer close(done)
		_ = srv.Serve(serving)
	}(s.srv, s.done)
	return nil
}

// Port returns the port the server listens on, or 0 before Start.
func (s *Server) Port() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln == nil {
		return 0
	}
	if a, ok := s.ln.Addr().(*net.TCPAddr); ok {
		return a.Port
	}
	return 0
}

// Addr returns the address the server listens on as "host:port", with the port that was
// bound. Before Start it is the address of the Options.
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln == nil {
		return s.opt.Addr
	}
	return s.ln.Addr().String()
}

// Close stops the server. It stops accepting connections at once, lets the requests that are
// running finish for a bounded time (ten seconds), and then closes what is left; a request
// that is still computing then is not interrupted, but its answer is lost. Closing twice, or
// a server that was never started, is not an error.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	close(s.closing)
	srv, done := s.srv, s.done
	s.mu.Unlock()
	if srv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.limits.shutdownGrace)
	defer cancel()
	err := srv.Shutdown(ctx)
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		err = srv.Close()
	}
	<-done
	return err
}

// loopbackAddress reports whether host, the host of an address to listen on, is the name
// localhost or a loopback address.
func loopbackAddress(host string) bool {
	if asciiLower(host) == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// loopbackHost reports whether host, the Host of a request, is one of the names a
// loopback-only server is reached by: localhost, 127.x.x.x or [::1], with or without a port.
func loopbackHost(host string) bool {
	h := asciiLower(strings.TrimFunc(host, func(r rune) bool { return r <= ' ' }))
	if strings.HasPrefix(h, "[") {
		end := strings.IndexByte(h, ']')
		return end > 0 && h[1:end] == "::1"
	}
	if colon := strings.LastIndexByte(h, ':'); colon >= 0 {
		h = h[:colon]
	}
	if h == "localhost" {
		return true
	}
	// 127 and three more groups of one to three digits.
	parts := strings.Split(h, ".")
	if len(parts) != 4 || parts[0] != "127" {
		return false
	}
	for _, p := range parts[1:] {
		if len(p) < 1 || len(p) > 3 {
			return false
		}
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return false
			}
		}
	}
	return true
}

// outcome is what became of a request: what is answered and what is audited.
type outcome struct {
	who    string // the caller's name, "" when not authenticated
	path   string // the route, or "(unknown)"
	status int
	body   any
	note   string
	allow  string
	close  bool
}

// ServeHTTP answers one request.
//
// The checks come in this order: the route (404 NOT_FOUND), the method (405
// METHOD_NOT_ALLOWED with an Allow header), on a server without tokens the origin and the
// host (403 CROSS_ORIGIN, 403 BAD_HOST), the token (401 UNAUTHENTICATED), the role (403
// FORBIDDEN), a place among the computing requests (503 BUSY), and only then the body.
// Every answer is JSON, and every request but a successful /healthz is recorded in the audit
// trail.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	head := r.Method == http.MethodHead
	if r.URL.Path == "/healthz" && (r.Method == http.MethodGet || head) {
		status, out := s.encode(200, object{{"status", "ok"}})
		write(w, status, out, head, false)
		return
	}
	o := s.dispatch(w, r)
	// The answer is put into its final form before the request is audited, so that the trail
	// says what the caller was told.
	status, out := s.encode(o.status, o.body)
	s.audit.Record(s.db.Config().Clock(), o.who, remoteIP(r), r.Method, o.path, status, o.note)
	if o.allow != "" {
		w.Header().Set("Allow", o.allow)
	}
	write(w, status, out, head, o.close)
}

// remoteIP returns the address of the caller without the port.
func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// dispatch runs a request and turns whatever comes of it, a panic included, into an outcome.
func (s *Server) dispatch(w http.ResponseWriter, r *http.Request) (o outcome) {
	o.path = r.URL.Path
	defer func() {
		if p := recover(); p != nil {
			// The caller gets an answer and the operator a line to go by. The response says
			// nothing about the cause.
			s.failed(r, o.path, fmt.Sprintf("panic: %v", p))
			o.status, o.body, o.note, o.allow, o.close = 500, errorOf("INTERNAL", "the request failed inside the server"), "", "", false
		}
	}()
	rep, err := s.serve(w, r, &o)
	if err == nil {
		o.status, o.body, o.note = rep.status, rep.body, rep.note
		return o
	}
	var ref *refusal
	var refused *engine.Error
	var invalid *model.Error
	switch {
	case errors.As(err, &ref):
		o.status, o.body, o.note, o.allow = ref.status, errorOf(ref.code, ref.message), ref.note, ref.allow
		o.close = ref.status == 413
	case errors.As(err, &refused):
		o.status, o.body = refused.Status, errorOf(refused.Code, refused.Message)
		o.close = refused.Status == 413
	case errors.As(err, &invalid):
		o.status, o.body = 400, errorOf(invalid.Code, invalid.Message)
	default:
		s.failed(r, o.path, err.Error())
		o.status, o.body = 500, errorOf("INTERNAL", "the request failed inside the server")
	}
	return o
}

// failed reports a failure inside the server on standard error, in one line. The path is the
// route, never text of the caller's choosing.
func (s *Server) failed(r *http.Request, path, cause string) {
	fmt.Fprintf(s.stderr, "plantflow: request %s %s failed: %s\n", Method(r.Method), path, oneLine(cause))
}

// serve makes the checks that come before a handler, and runs the handler.
func (s *Server) serve(w http.ResponseWriter, r *http.Request, o *outcome) (reply, error) {
	path, method := r.URL.Path, r.Method
	head := method == http.MethodHead
	if path == "/healthz" {
		return reply{}, &refusal{status: 405, code: "METHOD_NOT_ALLOWED", message: "/healthz takes GET", allow: "GET, HEAD"}
	}
	rt := s.routes[path]
	if rt == nil {
		// The path is the caller's text; the audit trail gets a fixed word instead.
		o.path = "(unknown)"
		return reply{}, &refusal{status: 404, code: "NOT_FOUND", message: "no such route"}
	}
	get := rt.method == http.MethodGet
	if !(rt.method == method || (get && head)) {
		allow := rt.method
		if get {
			allow = "GET, HEAD"
		}
		return reply{}, &refusal{status: 405, code: "METHOD_NOT_ALLOWED", message: path + " takes " + rt.method, allow: allow}
	}
	if s.auth.IsOpen() {
		// Without tokens the only protection is that the server listens on loopback. A page in
		// a browser on the same machine can still reach it, so a request that a browser sent
		// across origins, or that names the server by another host name, is refused.
		if _, sent := r.Header["Origin"]; sent {
			return reply{}, &refusal{status: 403, code: "CROSS_ORIGIN", message: "a server without authentication takes no cross-origin request"}
		}
		if !loopbackHost(r.Host) {
			return reply{}, &refusal{status: 403, code: "BAD_HOST", message: "a server without authentication answers to a loopback host name only"}
		}
	}
	p := s.auth.Authenticate(r.Header.Get("Authorization"))
	if p == nil {
		return reply{}, &refusal{status: 401, code: "UNAUTHENTICATED", message: "a valid bearer token is required"}
	}
	o.who = p.Name()
	if !p.Has(rt.role) {
		return reply{}, &refusal{status: 403, code: "FORBIDDEN", message: "this route needs the " + rt.role + " role"}
	}
	gate := s.reads
	if rt.write {
		gate = s.writes
	}
	if err := s.acquire(gate); err != nil {
		return reply{}, err
	}
	defer func() { <-gate }()
	return rt.handle(s, w, r, p)
}

// acquire takes a place among the computing requests, waiting for one for a bounded time.
func (s *Server) acquire(gate chan struct{}) error {
	select {
	case gate <- struct{}{}:
		return nil
	default:
	}
	timer := time.NewTimer(s.limits.busyWait)
	defer timer.Stop()
	select {
	case gate <- struct{}{}:
		return nil
	case <-timer.C:
		return &refusal{status: 503, code: "BUSY", message: "the server is at its limit of concurrent requests; try again"}
	case <-s.closing:
		return &refusal{status: 503, code: "BUSY", message: "the server is shutting down"}
	}
}

// encode writes the body of an answer as JSON. A body that cannot be written is a failure
// inside the server: nothing of it is sent, and the status becomes 500.
func (s *Server) encode(status int, body any) (int, []byte) {
	out, err := encodeJSON(body)
	if err != nil {
		fmt.Fprintf(s.stderr, "plantflow: an answer could not be written as JSON: %s\n", oneLine(err.Error()))
		return 500, []byte(`{"error":{"code":"INTERNAL","message":"the request failed inside the server"}}`)
	}
	return status, out
}

// write sends an answer: the status, the headers every answer has, and the body. The answer
// to HEAD has no body.
func write(w http.ResponseWriter, status int, out []byte, head, closeAfter bool) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if closeAfter {
		h.Set("Connection", "close")
	}
	if head {
		w.WriteHeader(status)
		return
	}
	h.Set("Content-Length", strconv.Itoa(len(out)))
	w.WriteHeader(status)
	_, _ = w.Write(out)
}

// oneLine puts text on one line of bounded length, for a line on standard error.
func oneLine(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > 500 {
		text = strings.ToValidUTF8(text[:500], "") + "..."
	}
	return text
}

// tooLarge is the refusal of a body of more than MaxBody bytes.
func tooLarge() error {
	return engine.NewError(413, "BODY_TOO_LARGE", "the request body is larger than "+strconv.Itoa(MaxBody)+" bytes")
}

// drain reads and throws away a moderate rest of an oversized body, so that the client
// receives the answer instead of a reset connection; a larger rest is not worth reading, and
// the connection is closed. A client that is still waiting to be told to send the body (it
// sent Expect: 100-continue) is not asked for it.
func drain(r *http.Request) {
	if r.Header.Get("Expect") != "" {
		return
	}
	_, _ = io.CopyN(io.Discard, r.Body, drainLimit)
}

// readBody returns the request body as a JSON object; a request without a body gives an
// empty one. A body must be declared as JSON: a form or plain-text post, which a browser sends
// across origins without asking, is not taken for one.
func readBody(w http.ResponseWriter, r *http.Request) (jsonBody, error) {
	if r.ContentLength > MaxBody {
		// Nothing of an oversized body is kept.
		drain(r)
		return nil, tooLarge()
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBody))
	if err != nil {
		var over *http.MaxBytesError
		if errors.As(err, &over) {
			drain(r)
			return nil, tooLarge()
		}
		// The client broke off, or took too long.
		return nil, &refusal{status: 400, code: "BAD_REQUEST", message: "the request body could not be read"}
	}
	if len(data) == 0 {
		return jsonBody{}, nil
	}
	media, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	media = asciiLower(strings.TrimFunc(media, func(r rune) bool { return r <= ' ' }))
	if media != "application/json" {
		return nil, engine.NewError(415, "UNSUPPORTED_MEDIA_TYPE", "send the body with Content-Type: application/json")
	}
	return parseBody(data)
}

// query runs the statements in "q" with the parameters in "params".
func (s *Server) query(w http.ResponseWriter, r *http.Request, who *Principal) (reply, error) {
	req, err := readBody(w, r)
	if err != nil {
		return reply{}, err
	}
	text, err := req.str("q")
	if err != nil {
		return reply{}, err
	}
	if text == nil {
		return reply{}, engine.BadRequest("BAD_REQUEST", "the body needs the statements in 'q'")
	}
	params, err := req.object("params")
	if err != nil {
		return reply{}, err
	}
	statements, err := pql.Parse(*text)
	if err != nil {
		return reply{}, err
	}
	names := make([]string, len(statements))
	analyst := false
	for i, st := range statements {
		analyst = analyst || st.NeedsAnalyst()
		names[i] = st.Kind.String()
	}
	kinds := strings.Join(names, ",")
	// Every statement is authorised before the first one runs.
	if analyst && !who.Has(RoleAnalyst) {
		return reply{}, &refusal{status: 403, code: "FORBIDDEN", message: "scenario statements and model runs need the analyst role", note: kinds}
	}
	results := make([]*engine.QueryResult, 0, len(statements))
	for _, st := range statements {
		res, err := pql.Execute(s.db, st, params)
		if err != nil {
			var refused *engine.Error
			if !errors.As(err, &refused) {
				return reply{}, err
			}
			// A script that fails midway says how far it came and returns what it finished.
			return reply{
				status: refused.Status,
				body:   queryErrorBody{Error: errorInfo{Code: refused.Code, Message: refused.Message}, CompletedStatements: len(results), Results: results},
				note:   kinds,
			}, nil
		}
		results = append(results, res)
	}
	return reply{status: 200, body: object{{"results", results}}, note: kinds}, nil
}

// events takes a batch of readings.
func (s *Server) events(w http.ResponseWriter, r *http.Request, _ *Principal) (reply, error) {
	req, err := readBody(w, r)
	if err != nil {
		return reply{}, err
	}
	list, err := req.array("events")
	if err != nil {
		return reply{}, err
	}
	if list == nil {
		return reply{}, engine.BadRequest("BAD_EVENT", "the body needs an 'events' array")
	}
	// A batch larger than the database takes is not read to its end: the database refuses it
	// by its size, and it gets one event more than it takes to say so.
	most := s.db.Config().MaxEventsPerBatch
	var events []engine.SensorEvent
	err = eachElement(list, func(element json.RawMessage) (bool, error) {
		e, err := engine.EventFromJSON(element)
		if err != nil {
			return false, err
		}
		events = append(events, e)
		return len(events) <= most, nil
	})
	if err != nil {
		return reply{}, err
	}
	report, err := s.db.Ingest(events)
	if err != nil {
		return reply{}, err
	}
	return reply{status: 200, body: report.ToMap(), note: "events=" + strconv.Itoa(len(events))}, nil
}

// topology takes a batch of connection changes.
func (s *Server) topology(w http.ResponseWriter, r *http.Request, _ *Principal) (reply, error) {
	req, err := readBody(w, r)
	if err != nil {
		return reply{}, err
	}
	list, err := req.array("ops")
	if err != nil {
		return reply{}, err
	}
	if list == nil {
		return reply{}, engine.BadRequest("BAD_OP", "the body needs an 'ops' array")
	}
	var ops []model.Op
	err = eachElement(list, func(element json.RawMessage) (bool, error) {
		op, err := model.OpFromJSON(element)
		if err != nil {
			return false, err
		}
		ops = append(ops, op)
		return true, nil
	})
	if err != nil {
		return reply{}, err
	}
	changed, err := s.db.ApplyTopology(ops)
	if err != nil {
		return reply{}, err
	}
	return reply{status: 200, body: changed, note: "ops=" + strconv.Itoa(len(ops))}, nil
}

// snapshot describes the current state. The members are those of DB.Describe, in the order
// in which SHOW SNAPSHOT lists them.
func (s *Server) snapshot(_ http.ResponseWriter, _ *http.Request, _ *Principal) (reply, error) {
	if d := s.db.Queries().ShowSnapshot().Detail(); d != nil {
		return reply{status: 200, body: d}, nil
	}
	return reply{status: 200, body: s.db.Describe()}, nil
}

// compile runs the footprint compiler.
func (s *Server) compile(w http.ResponseWriter, r *http.Request, _ *Principal) (reply, error) {
	req, err := readBody(w, r)
	if err != nil {
		return reply{}, err
	}
	o := engine.NewOptions()
	apply, err := req.boolean("apply")
	if err != nil {
		return reply{}, err
	}
	o.Apply = apply != nil && *apply
	reps, err := req.whole("expectedRepetitions")
	if err != nil {
		return reply{}, err
	}
	if reps != nil {
		o.ExpectedRepetitions = reps
	}
	limit, err := req.whole("memoryLimitBytes")
	if err != nil {
		return reply{}, err
	}
	if limit != nil {
		if *limit < 0 {
			return reply{}, engine.BadRequest("BAD_OPTION", "memoryLimitBytes must not be negative")
		}
		o.MemoryLimitBytes = *limit
	}
	gain, err := req.num("minGain")
	if err != nil {
		return reply{}, err
	}
	if gain != nil {
		o.MinGain = *gain
	}
	report, err := s.db.Compiler().Compile(o)
	if err != nil {
		return reply{}, err
	}
	return reply{status: 200, body: report, note: "apply=" + strconv.FormatBool(o.Apply)}, nil
}

// switchLayout builds and publishes the layout of the policy in "policy".
func (s *Server) switchLayout(w http.ResponseWriter, r *http.Request, _ *Principal) (reply, error) {
	req, err := readBody(w, r)
	if err != nil {
		return reply{}, err
	}
	name, err := req.str("policy")
	if err != nil {
		return reply{}, err
	}
	p, err := layout.ParseOptionalPolicy(name)
	if err != nil {
		return reply{}, engine.BadRequest("UNKNOWN_POLICY", err.Error())
	}
	report, err := s.db.SwitchLayout(p)
	if err != nil {
		return reply{}, err
	}
	return reply{status: 200, body: report, note: "policy=" + p.Label()}, nil
}

// checkpoint writes a checkpoint. The route takes no fields, but a body that is sent must
// still be a JSON object.
func (s *Server) checkpoint(w http.ResponseWriter, r *http.Request, _ *Principal) (reply, error) {
	if _, err := readBody(w, r); err != nil {
		return reply{}, err
	}
	lsn, err := s.db.Checkpoint()
	if err != nil {
		return reply{}, err
	}
	return reply{status: 200, body: object{{"lsn", lsn}}}, nil
}

// auditTrail returns the last 200 audit entries of authenticated callers, and the counters.
func (s *Server) auditTrail(_ http.ResponseWriter, _ *http.Request, _ *Principal) (reply, error) {
	out := object{{"entries", s.audit.Recent(200)}}
	counters := s.audit.Counters()
	names := make([]string, 0, len(counters))
	for name := range counters {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		out = append(out, member{name, counters[name]})
	}
	return reply{status: 200, body: out}, nil
}
