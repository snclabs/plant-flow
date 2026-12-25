package api

import (
	"io"
	"net/http"
	"time"
)

// Hooks for the tests of the server. They must be used before Start.

// TestLimits are the limits of a server that tests shorten. A zero field keeps the default.
type TestLimits struct {
	BusyWait          time.Duration
	ReadHeaderTimeout time.Duration
	ReadTimeout       time.Duration
	IdleTimeout       time.Duration
	ShutdownGrace     time.Duration
	MaxConnections    int
}

// SetLimitsForTest replaces the limits that are set in l.
func (s *Server) SetLimitsForTest(l TestLimits) {
	if l.BusyWait > 0 {
		s.limits.busyWait = l.BusyWait
	}
	if l.ReadHeaderTimeout > 0 {
		s.limits.readHeaderTimeout = l.ReadHeaderTimeout
	}
	if l.ReadTimeout > 0 {
		s.limits.readTimeout = l.ReadTimeout
	}
	if l.IdleTimeout > 0 {
		s.limits.idleTimeout = l.IdleTimeout
	}
	if l.ShutdownGrace > 0 {
		s.limits.shutdownGrace = l.ShutdownGrace
	}
	if l.MaxConnections > 0 {
		s.limits.maxConnections = l.MaxConnections
	}
}

// DefaultLimitsForTest returns the limits a new server has: the time to wait for a place, to
// read a request head, to read a request, to answer, to idle, the size of a request head and
// the number of connections.
func (s *Server) DefaultLimitsForTest() (busy, header, read, write, idle time.Duration, headerBytes, connections int) {
	l := s.limits
	return l.busyWait, l.readHeaderTimeout, l.readTimeout, l.writeTimeout, l.idleTimeout, l.maxHeaderBytes, l.maxConnections
}

// WorkPlacesForTest returns how many reads and how many writes may compute at one time.
func (s *Server) WorkPlacesForTest() (reads, writes int) {
	return cap(s.reads), cap(s.writes)
}

// SetStderrForTest sends the lines about failures inside the server to w.
func (s *Server) SetStderrForTest(w io.Writer) {
	s.stderr = w
}

// AddRouteForTest adds a route whose handler is f; f returns the status and the body.
func (s *Server) AddRouteForTest(path, method, role string, write bool, f func() (int, any)) {
	s.route(path, method, role, write, func(*Server, http.ResponseWriter, *http.Request, *Principal) (reply, error) {
		status, body := f()
		return reply{status: status, body: body}, nil
	})
}

// LoopbackHost is loopbackHost.
func LoopbackHost(host string) bool {
	return loopbackHost(host)
}

// DecodeBodyForTest reads the bytes of a request body as the server does and returns its
// members as Go values (see decodeJSON), or the refusal.
func DecodeBodyForTest(data []byte) (map[string]any, error) {
	b, err := parseBody(data)
	if err != nil {
		return nil, err
	}
	out := make(map[string]any, len(b))
	for k, v := range b {
		out[k] = decodeJSON(v)
	}
	return out, nil
}
