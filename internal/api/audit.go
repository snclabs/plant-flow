package api

import (
	"os"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// DefaultMaxBytes is the size at which the audit file is rotated unless another is given.
const DefaultMaxBytes int64 = 16 * 1024 * 1024

const (
	auditRing    = 1000 // entries kept in memory
	auditMaxText = 256  // length, in UTF-16 code units, that text from a request is cut to
)

// AuditEntry is one line of the audit trail. Its JSON form is the line as it is written to the
// file: the keys ts, principal, remote, method, path, status and note in this order, remote and
// note only when they are not empty.
type AuditEntry struct {
	// Ts is the time of the request in milliseconds since the epoch.
	Ts int64 `json:"ts"`
	// Principal is the name of the caller's credential, or "-" for a caller that was not
	// authenticated.
	Principal string `json:"principal"`
	// Remote is the address the request came from; empty if it is not known.
	Remote string `json:"remote,omitempty"`
	// Method is one of the known method names, or "OTHER".
	Method string `json:"method"`
	// Path is the route that was asked for.
	Path string `json:"path"`
	// Status is the HTTP status the request was answered with.
	Status int `json:"status"`
	// Note says what was done, such as the statement kinds of a query; empty if there is nothing
	// to say.
	Note string `json:"note,omitempty"`
}

// MarshalJSON writes the entry as the audit file holds it.
func (e AuditEntry) MarshalJSON() ([]byte, error) {
	return e.appendJSON(make([]byte, 0, 160)), nil
}

func (e AuditEntry) appendJSON(b []byte) []byte {
	b = append(b, `{"ts":`...)
	b = strconv.AppendInt(b, e.Ts, 10)
	b = append(b, `,"principal":`...)
	b = appendQuoted(b, e.Principal)
	if e.Remote != "" {
		b = append(b, `,"remote":`...)
		b = appendQuoted(b, e.Remote)
	}
	b = append(b, `,"method":`...)
	b = appendQuoted(b, e.Method)
	b = append(b, `,"path":`...)
	b = appendQuoted(b, e.Path)
	b = append(b, `,"status":`...)
	b = strconv.AppendInt(b, int64(e.Status), 10)
	if e.Note != "" {
		b = append(b, `,"note":`...)
		b = appendQuoted(b, e.Note)
	}
	return append(b, '}')
}

// appendQuoted writes s as a JSON string in the form the audit file has always had: the short
// escapes for the quote, the backslash, line feed, carriage return and tab; the six-character
// escape with four lower-case hexadecimal digits for the other control characters, for DEL and
// for the two Unicode line separators U+2028 and U+2029; everything else as it is. A byte that
// is not UTF-8 is written as the escape of U+FFFD.
func appendQuoted(b []byte, s string) []byte {
	const hexDigits = "0123456789abcdef"
	b = append(b, '"')
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == '"':
			b = append(b, '\\', '"')
		case r == '\\':
			b = append(b, '\\', '\\')
		case r == '\n':
			b = append(b, '\\', 'n')
		case r == '\r':
			b = append(b, '\\', 'r')
		case r == '\t':
			b = append(b, '\\', 't')
		case r == utf8.RuneError && size == 1:
			b = append(b, '\\', 'u', 'f', 'f', 'f', 'd')
		case r < 0x20 || r == 0x7f || r == 0x2028 || r == 0x2029:
			b = append(b, '\\', 'u', hexDigits[r>>12&0xf], hexDigits[r>>8&0xf], hexDigits[r>>4&0xf], hexDigits[r&0xf])
		default:
			b = append(b, s[i:i+size]...)
		}
		i += size
	}
	return append(b, '"')
}

// cut limits text taken from a request to auditMaxText UTF-16 code units, followed by "..."
// where something was left out. A character is kept whole or not at all, and bytes that are not
// UTF-8 are replaced by U+FFFD, so that what is kept in memory is what the file says.
func cut(s string) string {
	if len(s) <= auditMaxText && utf8.ValidString(s) {
		return s
	}
	var b strings.Builder
	units := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		width := 1
		if r > 0xffff {
			width = 2
		}
		if units+width > auditMaxText {
			b.WriteString("...")
			break
		}
		b.WriteRune(r) // an invalid byte decodes as U+FFFD
		units += width
		i += size
	}
	return b.String()
}

// Method returns the method as audited: one of the known names, or OTHER. Never text chosen by
// a caller.
func Method(raw string) string {
	switch raw {
	case "GET", "HEAD", "POST", "PUT", "DELETE", "PATCH", "OPTIONS":
		return raw
	}
	return "OTHER"
}

// AuditLog is the audit trail: who asked for what and how it ended. Entries name the caller,
// the route and the statement kinds, never parameter values or tokens.
//
// The trail is bounded. Text taken from a request is cut to a fixed length, the file is rotated
// once to <name>.1 when it reaches its size limit, and the entries kept in memory for
// GET /v1/audit are those of authenticated callers: requests without a valid token are written
// to the file and counted, but cannot push real entries out of memory.
//
// An AuditLog may be used from any number of goroutines at once.
type AuditLog struct {
	mu       sync.Mutex
	ring     []AuditEntry // the newest auditRing entries of authenticated callers
	oldest   int          // index of the oldest entry once the ring is full
	path     string       // "" for a trail kept in memory only
	maxBytes int64
	out      *os.File // nil without a file, after Close, and while the file could not be reopened
	closed   bool
	written  int64 // size of the file

	unauthenticated int64
	writeFailures   int64
}

// NewAuditLog opens the audit trail in the file at path, with the default size limit. The file
// is created if it does not exist, accessible to its owner only; an existing file is appended
// to. With an empty path the trail is kept in memory only.
func NewAuditLog(path string) (*AuditLog, error) {
	return NewAuditLogSized(path, DefaultMaxBytes)
}

// NewAuditLogSized is NewAuditLog with the size, in bytes, at which the file is rotated. A
// limit below 1024 is taken as 1024.
func NewAuditLogSized(path string, maxBytes int64) (*AuditLog, error) {
	a := &AuditLog{path: path, maxBytes: max(1024, maxBytes)}
	if path != "" {
		if err := a.openLocked(); err != nil {
			return nil, err
		}
	}
	return a, nil
}

// openLocked opens the file for appending, creating it if needed, and takes its size.
func (a *AuditLog) openLocked() error {
	f, err := os.OpenFile(a.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	a.out = f
	a.written = fi.Size()
	return nil
}

// Record records one request.
//
// nowMillis is the time in milliseconds since the epoch. principal is the name of the caller's
// credential, or "" for a caller that was not authenticated: such a request is written to the
// file as "-" and counted, but not kept in memory. remote is the caller's address and note what
// was done; either is left out of the entry when it is "". method is the method as the caller
// sent it; it is recorded as one of the known names or "OTHER". Text is cut to a fixed length.
//
// Record never fails: a line that could not be written is counted (see Counters), and the entry
// is still kept in memory.
func (a *AuditLog) Record(nowMillis int64, principal, remote, method, path string, status int, note string) {
	e := AuditEntry{
		Ts:        nowMillis,
		Principal: "-",
		Remote:    cut(remote),
		Method:    Method(method),
		Path:      cut(path),
		Status:    status,
		Note:      cut(note),
	}
	if principal != "" {
		e.Principal = cut(principal)
	}
	line := append(e.appendJSON(make([]byte, 0, 160)), '\n')

	a.mu.Lock()
	defer a.mu.Unlock()
	if principal == "" {
		a.unauthenticated++
	} else if len(a.ring) < auditRing {
		a.ring = append(a.ring, e)
	} else {
		a.ring[a.oldest] = e
		a.oldest = (a.oldest + 1) % auditRing
	}
	if a.path == "" || a.closed {
		return
	}
	if err := a.writeLocked(line); err != nil {
		// The request has already been answered; the in-memory trail still holds the entry.
		a.writeFailures++
	}
}

func (a *AuditLog) writeLocked(line []byte) error {
	if a.out == nil {
		// The file could not be reopened after an earlier rotation. Try again.
		if err := a.openLocked(); err != nil {
			return err
		}
	}
	if a.written > 0 && a.written+int64(len(line)) > a.maxBytes {
		if err := a.rotateLocked(); err != nil {
			return err
		}
	}
	n, err := a.out.Write(line)
	a.written += int64(n)
	return err
}

// rotateLocked keeps one previous file: the trail on disk never exceeds about twice the size
// limit. Whether or not the file could be moved, it is opened again.
func (a *AuditLog) rotateLocked() error {
	err := a.out.Close()
	a.out = nil
	if err == nil {
		err = os.Rename(a.path, a.path+".1")
	}
	if openErr := a.openLocked(); openErr != nil {
		return openErr
	}
	return err
}

// Recent returns the newest entries of authenticated callers, at most limit of them and at most
// the 1000 kept in memory, oldest first. The result is never nil and belongs to the caller.
func (a *AuditLog) Recent(limit int) []AuditEntry {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := min(max(0, limit), len(a.ring))
	out := make([]AuditEntry, n)
	// The entries are in order from a.oldest on, wrapping around. (Until the ring is full
	// a.oldest is 0.)
	start := a.oldest + len(a.ring) - n
	for i := range out {
		out[i] = a.ring[(start+i)%len(a.ring)]
	}
	return out
}

// Counters returns the counters for operators: "unauthenticatedRequests", the requests without
// a valid token, and "writeFailures", the lines that could not be written. Both are int64.
func (a *AuditLog) Counters() map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	return map[string]any{
		"unauthenticatedRequests": a.unauthenticated,
		"writeFailures":           a.writeFailures,
	}
}

// Close closes the file. Requests recorded afterwards are kept in memory only. Closing twice is
// not an error.
func (a *AuditLog) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	if a.out == nil {
		return nil
	}
	err := a.out.Close()
	a.out = nil
	return err
}
