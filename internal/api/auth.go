// Package api holds the HTTP interface of PlantFlowDB: bearer-token authentication with roles,
// the audit trail, and the server that answers analysis clients.
package api

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"runtime"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The roles a credential may hold.
//
//   - reader: queries on committed versions, EXPLAIN and SHOW;
//   - analyst: reader, plus scenarios (creating, patching, reading, solving, comparing and
//     dropping them) and model runs on committed versions;
//   - ingest: sending readings;
//   - admin: everything, including topology changes, layout compilation, checkpoints and the
//     audit trail.
const (
	RoleReader  = "reader"
	RoleAnalyst = "analyst"
	RoleIngest  = "ingest"
	RoleAdmin   = "admin"
)

// knownRole reports whether role is one of the four role names.
func knownRole(role string) bool {
	switch role {
	case RoleReader, RoleAnalyst, RoleIngest, RoleAdmin:
		return true
	}
	return false
}

// Principal is an authenticated caller. A Principal is immutable and may be shared.
type Principal struct {
	name  string
	roles map[string]struct{} // never modified after the Principal is created
}

// newPrincipal builds a Principal that owns its own copy of the roles.
func newPrincipal(name string, roles ...string) *Principal {
	set := make(map[string]struct{}, len(roles))
	for _, r := range roles {
		set[r] = struct{}{}
	}
	return &Principal{name: name, roles: set}
}

// Name is the name of the credential the caller presented, or "anonymous" on a server without
// authentication.
func (p *Principal) Name() string {
	return p.name
}

// Roles lists the roles the credential was given, in alphabetical order. The roles they imply
// are not listed; ask Has.
func (p *Principal) Roles() []string {
	out := make([]string, 0, len(p.roles))
	for r := range p.roles {
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}

// Has reports whether the caller may act in the given role: an admin may do everything, and an
// analyst may do what a reader may. A nil Principal has no role.
func (p *Principal) Has(role string) bool {
	if p == nil {
		return false
	}
	if _, ok := p.roles[RoleAdmin]; ok {
		return true
	}
	if _, ok := p.roles[role]; ok {
		return true
	}
	if role == RoleReader {
		_, ok := p.roles[RoleAnalyst]
		return ok
	}
	return false
}

// anonymous is every caller of a server without authentication.
var anonymous = newPrincipal("anonymous", RoleAdmin)

// credential is one entry of the table: the digest it was stored under, and who presents it.
type credential struct {
	digest    string
	principal *Principal
}

// Auth is bearer-token authentication with roles.
//
// Only SHA-256 digests of tokens are kept in memory. The tokens file may give either the token
// or its digest ("sha256": "<hex>").
//
// Credentials are added before the server starts. Authenticate may be called from any number of
// goroutines at once, but not while Add or AddDigest is running.
type Auth struct {
	byDigest map[string]credential
	names    map[string]struct{}
	open     bool
}

func newAuth(open bool) *Auth {
	return &Auth{byDigest: map[string]credential{}, names: map[string]struct{}{}, open: open}
}

// Insecure returns an Auth without authentication: every caller is an administrator. For a
// loopback-only test server.
func Insecure() *Auth {
	return newAuth(true)
}

// Empty returns an Auth that knows no credential yet: nobody is authenticated until Add or
// AddDigest has been called.
func Empty() *Auth {
	return newAuth(false)
}

// IsOpen reports whether this Auth lets everybody in (see Insecure).
func (a *Auth) IsOpen() bool {
	return a.open
}

// Digest returns the SHA-256 of a token as 64 lower-case hexadecimal digits, the form the
// tokens file takes under "sha256".
func Digest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Add registers a credential by its token. See AddDigest for the rules.
func (a *Auth) Add(name, token string, roles ...string) error {
	return a.AddDigest(name, Digest(token), roles...)
}

// AddDigest registers a credential by the SHA-256 digest of its token.
//
// The name must have 1 to 64 characters, must not be blank and must not be "-" or "anonymous",
// which the audit trail uses for callers without a credential. The digest must be 64
// hexadecimal digits. Role names are taken in any letter case; at least one is needed. A name
// or a token may be used by one credential only. When an error is returned nothing was added.
func (a *Auth) AddDigest(name, digest string, roles ...string) error {
	if !utf8.ValidString(name) {
		// Such a name would be changed when it is written to the audit trail.
		return errors.New("the name of a credential must be valid UTF-8")
	}
	if isBlank(name) || utf16Len(name) > 64 || name == "-" || name == "anonymous" {
		return errors.New("a credential needs a name of 1 to 64 characters other than '-' and 'anonymous'")
	}
	if !isHexDigest(digest) {
		return fmt.Errorf("the sha256 of '%s' must be 64 hexadecimal digits", name)
	}
	if _, used := a.names[name]; used {
		return fmt.Errorf("the name '%s' is used by two credentials", name)
	}
	set := make([]string, 0, len(roles))
	for _, r := range roles {
		role := asciiLower(r)
		if !knownRole(role) {
			return fmt.Errorf("unknown role '%s'", r)
		}
		set = append(set, role)
	}
	if len(set) == 0 {
		return fmt.Errorf("credential '%s' has no role", name)
	}
	key := asciiLower(digest)
	if _, used := a.byDigest[key]; used {
		return errors.New("the same token is listed twice")
	}
	a.names[name] = struct{}{}
	a.byDigest[key] = credential{digest: key, principal: newPrincipal(name, set...)}
	return nil
}

// isBlank reports whether s is empty or holds white space only. White space is what Java's
// Character.isWhitespace takes for it, so that the same names are accepted as before.
func isBlank(s string) bool {
	for _, r := range s {
		if !javaWhitespace(r) {
			return false
		}
	}
	return true
}

func javaWhitespace(r rune) bool {
	switch {
	case r >= 0x09 && r <= 0x0d, r >= 0x1c && r <= 0x1f:
		return true
	case r == 0x00a0, r == 0x2007, r == 0x202f:
		return false // the non-breaking spaces
	}
	return unicode.In(r, unicode.Zs, unicode.Zl, unicode.Zp)
}

// utf16Len is the length of s in UTF-16 code units, the unit the limits were defined in.
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n++
		if r > 0xffff {
			n++
		}
	}
	return n
}

func isHexDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

// asciiLower lowers the letters A to Z and leaves everything else as it is, so that no other
// character can turn into a letter of a role name.
func asciiLower(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if b[j] >= 'A' && b[j] <= 'Z' {
					b[j] += 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

// FromFile reads the credentials of a tokens file:
//
//	{"tokens":[{"name":..,"token":..|"sha256":..,"roles":[..]}]}
//
// Every error names the file, and the credential where there is one. No error shows a token.
func FromFile(path string) (*Auth, error) {
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: no such tokens file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("%s: cannot open the tokens file: %w", path, cause(err))
	}
	defer f.Close()
	// The file that is checked is the file that is read: both go through this one handle.
	if fi, err = f.Stat(); err != nil {
		return nil, fmt.Errorf("%s: cannot read the tokens file: %w", path, cause(err))
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: no such tokens file", path)
	}
	if err := requirePrivate(path, fi); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("%s: cannot read the tokens file: %w", path, cause(err))
	}
	auth, err := parseTokens(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return auth, nil
}

// cause takes the path and the operation off a file error; the caller names the file itself.
func cause(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// requirePrivate refuses a tokens file that other accounts of the machine can read or change.
func requirePrivate(path string, fi fs.FileInfo) error {
	if runtime.GOOS == "windows" {
		return nil // the mode bits do not describe access there; it is governed by its own lists
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("%s: the tokens file must be accessible to its owner only (chmod 600); it is %s", path, perm.String()[1:])
	}
	return nil
}

// errCredentialShape is the answer to a credential that lacks a part or has one too many.
var errCredentialShape = errors.New("each credential needs a name, roles and either token or sha256")

// parseTokens reads the text of a tokens file. Its errors do not name the file.
func parseTokens(data []byte) (*Auth, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("the tokens file is not valid UTF-8")
	}
	var doc json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil {
		// The messages of the JSON reader show at most the one character it stopped at.
		return nil, fmt.Errorf("not valid JSON: %w", err)
	}
	root, ok := jsonObject(doc)
	if !ok {
		return nil, errors.New("expected a JSON object")
	}
	tokens, ok := jsonArray(root["tokens"])
	if !ok || len(tokens) == 0 {
		return nil, errors.New("no tokens listed")
	}
	auth := newAuth(false)
	for _, item := range tokens {
		// Something that is not an object has none of the fields, like an empty object.
		m, _ := jsonObject(item)
		name, err := jsonString(m, "name")
		if err != nil {
			return nil, err
		}
		roles, hasRoles := jsonArray(m["roles"])
		token, err := jsonString(m, "token")
		if err != nil {
			return nil, err
		}
		sha, err := jsonString(m, "sha256")
		if err != nil {
			return nil, err
		}
		if name == nil || !hasRoles || (token == nil) == (sha == nil) {
			return nil, errCredentialShape
		}
		if token != nil && utf16Len(*token) < 16 {
			return nil, fmt.Errorf("the token of '%s' is shorter than 16 characters", *name)
		}
		if token != nil && !visibleASCII(*token) {
			// Such a token could never be sent in an Authorization header as it is written here.
			return nil, fmt.Errorf("the token of '%s' must consist of visible ASCII characters without spaces", *name)
		}
		rs := make([]string, len(roles))
		for i, r := range roles {
			if jsonKind(r) != '"' || json.Unmarshal(r, &rs[i]) != nil {
				return nil, fmt.Errorf("the roles of '%s' must be strings", *name)
			}
		}
		if token != nil {
			err = auth.Add(*name, *token, rs...)
		} else {
			err = auth.AddDigest(*name, *sha, rs...)
		}
		if err != nil {
			return nil, err
		}
	}
	return auth, nil
}

// visibleASCII reports whether s consists of the characters from '!' to '~' only.
func visibleASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// jsonKind is the first character of a JSON value, which tells its type: '{', '[', '"', 't' or
// 'f', 'n', or a character of a number. It is 0 for a value that is absent.
func jsonKind(raw json.RawMessage) byte {
	raw = bytes.TrimLeft(raw, " \t\r\n")
	if len(raw) == 0 {
		return 0
	}
	return raw[0]
}

// jsonObject reads raw as an object, with the keys as they are written (a struct would match
// them without regard to letter case). It reports false for anything else.
func jsonObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	if jsonKind(raw) != '{' {
		return nil, false
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, false
	}
	return m, true
}

// jsonArray reads raw as an array. It reports false for anything else, also for an absent value
// and for null.
func jsonArray(raw json.RawMessage) ([]json.RawMessage, bool) {
	if jsonKind(raw) != '[' {
		return nil, false
	}
	items := []json.RawMessage{}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, false
	}
	return items, true
}

// jsonString returns the string under key, or nil if the key is absent or null. A value of
// another type is an error: a field that is present but wrong must not be read as if it were
// absent.
func jsonString(m map[string]json.RawMessage, key string) (*string, error) {
	raw := m[key]
	switch jsonKind(raw) {
	case 0, 'n':
		return nil, nil
	case '"':
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			return &s, nil
		}
	}
	return nil, fmt.Errorf("'%s' must be a string", key)
}

// Authenticate returns the caller behind the value of an Authorization header, or nil if the
// header (empty when the request had none) does not carry the token of a credential. The word
// "Bearer" is taken in any letter case. On a server without authentication every caller is
// "anonymous" with the admin role.
func (a *Auth) Authenticate(authorization string) *Principal {
	if a.open {
		return anonymous
	}
	if !hasBearerPrefix(authorization) {
		return nil
	}
	token := strings.TrimFunc(authorization[len(bearerPrefix):], func(r rune) bool { return r <= ' ' })
	if token == "" {
		return nil
	}
	digest := Digest(token)
	c, ok := a.byDigest[digest]
	// The table is keyed by the digest, never by the token. The last word is a comparison whose
	// duration does not depend on where two digests differ.
	if !ok || subtle.ConstantTimeCompare([]byte(digest), []byte(c.digest)) != 1 {
		return nil
	}
	return c.principal
}

const bearerPrefix = "bearer "

// hasBearerPrefix reports whether s starts with "Bearer " in any letter case.
func hasBearerPrefix(s string) bool {
	if len(s) < len(bearerPrefix) {
		return false
	}
	for i := 0; i < len(bearerPrefix); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != bearerPrefix[i] {
			return false
		}
	}
	return true
}
