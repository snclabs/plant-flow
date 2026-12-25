package api_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/snclabs/plant-flow/internal/api"
)

// obj is a JSON object in a test.
type obj = map[string]any

// list is a JSON array in a test.
type list = []any

// tokens builds the text of a tokens file from its credentials.
func tokens(t *testing.T, credentials ...any) string {
	t.Helper()
	if credentials == nil {
		credentials = list{}
	}
	b, err := json.Marshal(obj{"tokens": credentials})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// writePrivate writes a file that only its owner can access, replacing what was there.
func writePrivate(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTokenFilesAreValidated(t *testing.T) {
	tmp := t.TempDir()
	f := filepath.Join(tmp, "tokens.json")
	writePrivate(t, f, tokens(t,
		obj{"name": "ops", "token": "0123456789abcdef-ops", "roles": list{"reader", "analyst"}},
		obj{"name": "hashed", "sha256": api.Digest("0123456789abcdef-hashed"), "roles": list{"admin"}}))
	auth, err := api.FromFile(f)
	if err != nil {
		t.Fatal(err)
	}
	if !auth.Authenticate("Bearer 0123456789abcdef-ops").Has("analyst") {
		t.Error("ops is not an analyst")
	}
	if !auth.Authenticate("bearer 0123456789abcdef-ops").Has("reader") {
		t.Error("ops is not a reader when the scheme is written in lower case")
	}
	if auth.Authenticate("Bearer 0123456789abcdef-ops").Has("ingest") {
		t.Error("ops may ingest")
	}
	if !auth.Authenticate("Bearer 0123456789abcdef-hashed").Has("ingest") {
		t.Error("the admin given by digest may not ingest")
	}
	if p := auth.Authenticate("Bearer nope"); p != nil {
		t.Errorf("an unknown token is %q", p.Name())
	}
	if p := auth.Authenticate(""); p != nil {
		t.Errorf("no header is %q", p.Name())
	}
	if p := auth.Authenticate("Bearer "); p != nil {
		t.Errorf("an empty token is %q", p.Name())
	}
	if auth.IsOpen() {
		t.Error("an Auth read from a file is open")
	}
	if !api.Insecure().Authenticate("").Has("admin") {
		t.Error("an open Auth does not make its caller an admin")
	}
	good := "0123456789abcdefgh"
	bads := []string{
		"not json",
		"{}",
		tokens(t),
		tokens(t, obj{"name": "x", "roles": list{"reader"}}),
		tokens(t, obj{"name": "x", "token": "short", "roles": list{"reader"}}),
		tokens(t, obj{"name": "x", "token": good, "roles": list{"king"}}),
		tokens(t, obj{"name": "x", "token": good, "roles": list{}}),
		tokens(t, obj{"name": "x", "token": good, "sha256": "ab", "roles": list{"reader"}}),
		tokens(t, obj{"name": "x", "token": good, "roles": list{"reader"}}, obj{"name": "y", "token": good, "roles": list{"admin"}}),
		tokens(t, 7),
		// A digest that no token can have, a token that no header can carry, names that would
		// make audit lines ambiguous, and fields of the wrong type.
		tokens(t, obj{"name": "x", "sha256": "zz", "roles": list{"reader"}}),
		tokens(t, obj{"name": "x", "sha256": "", "roles": list{"reader"}}),
		tokens(t, obj{"name": "x", "token": " " + good, "roles": list{"reader"}}),
		tokens(t, obj{"name": "x", "token": "0123456789 abcdefgh", "roles": list{"reader"}}),
		tokens(t, obj{"name": "x", "token": good, "roles": list{"reader"}}, obj{"name": "x", "token": good + "2", "roles": list{"admin"}}),
		tokens(t, obj{"name": "", "token": good, "roles": list{"reader"}}),
		tokens(t, obj{"name": "-", "token": good, "roles": list{"reader"}}),
		tokens(t, obj{"name": "anonymous", "token": good, "roles": list{"reader"}}),
		tokens(t, obj{"name": 5, "token": good, "roles": list{"reader"}}),
		tokens(t, obj{"name": "x", "token": good, "roles": list{5}}),
	}
	for _, bad := range bads {
		writePrivate(t, f, bad)
		auth, err := api.FromFile(f)
		if err == nil {
			t.Errorf("accepted: %s", bad)
			continue
		}
		if auth != nil {
			t.Errorf("an Auth came back with the error for: %s", bad)
		}
		if !strings.HasPrefix(err.Error(), f+": ") {
			t.Errorf("the error does not name the file: %v", err)
		}
		if strings.Contains(err.Error(), good) || strings.Contains(err.Error(), "0123456789 abcdefgh") {
			t.Errorf("the error shows a token: %v", err)
		}
	}
	if _, err := api.FromFile(filepath.Join(tmp, "missing.json")); err == nil {
		t.Error("a missing file was accepted")
	}
}

func TestATokensFileOthersCanReadIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX file system")
	}
	f := filepath.Join(t.TempDir(), "tokens.json")
	text := tokens(t, obj{"name": "ops", "token": "0123456789abcdef-ops", "roles": list{"reader"}})
	if err := os.WriteFile(f, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		perms string
		mode  os.FileMode
	}{{"rw-r-----", 0o640}, {"rw----r--", 0o604}, {"rw--w----", 0o620}, {"rwxrwxrwx", 0o777}} {
		if err := os.Chmod(f, c.mode); err != nil {
			t.Fatal(err)
		}
		_, err := api.FromFile(f)
		if err == nil {
			t.Errorf("%s: accepted", c.perms)
			continue
		}
		if !strings.Contains(err.Error(), "chmod 600") {
			t.Errorf("%s: %v", c.perms, err)
		}
		if strings.Contains(err.Error(), "0123456789abcdef-ops") {
			t.Errorf("%s: the error must not show the token: %v", c.perms, err)
		}
		// The message says what the file is, in the form ls shows it.
		if !strings.HasSuffix(err.Error(), "it is "+c.perms) || !strings.HasPrefix(err.Error(), f+": ") {
			t.Errorf("%s: %v", c.perms, err)
		}
	}
	if err := os.Chmod(f, 0o400); err != nil {
		t.Fatal(err)
	}
	auth, err := api.FromFile(f)
	if err != nil {
		t.Fatal(err)
	}
	if auth.Authenticate("Bearer 0123456789abcdef-ops") == nil {
		t.Error("the token of a private file is not known")
	}
}

// The tests below are not in the Java suite. They pin down what the Java code does where its
// tests are silent, and what is specific to the Go version.

func TestRolesImplyOtherRoles(t *testing.T) {
	auth := api.Empty()
	for _, c := range [][]string{
		{"r", "reader-token-0123456789", "reader"},
		{"a", "analyst-token-0123456789", "analyst"},
		{"i", "ingest-token-0123456789", "ingest"},
		{"root", "admin-token-0123456789", "admin"},
		{"both", "both-token-0123456789", "Ingest", "READER", "reader"},
	} {
		if err := auth.Add(c[0], c[1], c[2:]...); err != nil {
			t.Fatal(err)
		}
	}
	all := []string{api.RoleReader, api.RoleAnalyst, api.RoleIngest, api.RoleAdmin}
	want := map[string][]bool{
		"reader-token-0123456789":  {true, false, false, false},
		"analyst-token-0123456789": {true, true, false, false},
		"ingest-token-0123456789":  {false, false, true, false},
		"admin-token-0123456789":   {true, true, true, true},
		"both-token-0123456789":    {true, false, true, false},
	}
	for token, has := range want {
		p := auth.Authenticate("Bearer " + token)
		if p == nil {
			t.Fatalf("%s is not authenticated", token)
		}
		for i, role := range all {
			if p.Has(role) != has[i] {
				t.Errorf("%s: Has(%s) = %v", p.Name(), role, !has[i])
			}
		}
	}
	both := auth.Authenticate("Bearer both-token-0123456789")
	if both.Name() != "both" || strings.Join(both.Roles(), ",") != "ingest,reader" {
		t.Errorf("%s has %v", both.Name(), both.Roles())
	}
	// A role name is matched as it is; only an admin has roles that do not exist.
	if both.Has("READER") || !auth.Authenticate("Bearer admin-token-0123456789").Has("king") {
		t.Error("role names are matched loosely")
	}
	var nobody *api.Principal
	if nobody.Has(api.RoleReader) {
		t.Error("nobody is a reader")
	}
	open := api.Insecure()
	if !open.IsOpen() || api.Empty().IsOpen() {
		t.Error("IsOpen is wrong")
	}
	if p := open.Authenticate("Basic whatever"); p.Name() != "anonymous" || strings.Join(p.Roles(), ",") != "admin" {
		t.Errorf("an open Auth gives %s %v", p.Name(), p.Roles())
	}
	if api.Empty().Authenticate("Bearer admin-token-0123456789") != nil {
		t.Error("an Auth without credentials lets somebody in")
	}
}

func TestTheAuthorizationHeaderIsReadAsJavaReadIt(t *testing.T) {
	auth := api.Empty()
	token := "0123456789abcdef-ops"
	if err := auth.Add("ops", token, "reader"); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"Bearer " + token, "BEARER " + token, "bEaReR " + token, "Bearer   " + token + " \t", "Bearer \x01" + token + "\x00"} {
		if p := auth.Authenticate(h); p == nil || p.Name() != "ops" {
			t.Errorf("%q is not taken", h)
		}
	}
	for _, h := range []string{"", "Bearer", "Bearer ", "Bearer    ", "Bearer" + token, "Bearer\t" + token, " Bearer " + token, "Basic " + token, token,
		"Bearer " + token + "x", "Bearer " + strings.ToUpper(token), "Bearer " + api.Digest(token), "Bearer " + token + " " + token, "Bearer \u00a0" + token} {
		if p := auth.Authenticate(h); p != nil {
			t.Errorf("%q is taken for %s", h, p.Name())
		}
	}
}

func TestDigestIsTheSha256InHex(t *testing.T) {
	if d := api.Digest(""); d != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Error(d)
	}
	if d := api.Digest("abc"); d != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Error(d)
	}
	// A digest is accepted in either letter case.
	auth := api.Empty()
	if err := auth.AddDigest("upper", strings.ToUpper(api.Digest("0123456789abcdef-up")), "reader"); err != nil {
		t.Fatal(err)
	}
	if p := auth.Authenticate("Bearer 0123456789abcdef-up"); p == nil || p.Name() != "upper" {
		t.Error("a digest written in upper case does not match its token")
	}
}

func TestCredentialsAreValidatedWhenAdded(t *testing.T) {
	d := api.Digest("0123456789abcdefgh")
	long64 := strings.Repeat("n", 64)
	cases := []struct {
		name, digest string
		roles        []string
		want         string // part of the message; "" if the credential is fine
	}{
		{"x", d, []string{"reader"}, ""},
		{long64, d, []string{"reader"}, ""},
		{"a name with spaces", d, []string{"reader"}, ""},
		{"\u00a0", d, []string{"reader"}, ""}, // a non-breaking space is not white space to Java
		{long64 + "n", d, []string{"reader"}, "1 to 64 characters"},
		{strings.Repeat("\U0001F600", 33), d, []string{"reader"}, "1 to 64 characters"}, // 66 UTF-16 units
		{"", d, []string{"reader"}, "1 to 64 characters"},
		{" \t\n", d, []string{"reader"}, "1 to 64 characters"},
		{"\u2003\x1c", d, []string{"reader"}, "1 to 64 characters"},
		{"-", d, []string{"reader"}, "other than '-' and 'anonymous'"},
		{"anonymous", d, []string{"reader"}, "other than '-' and 'anonymous'"},
		{"bad\xffname", d, []string{"reader"}, "valid UTF-8"},
		{"x", "", []string{"reader"}, "the sha256 of 'x' must be 64 hexadecimal digits"},
		{"x", d[:63], []string{"reader"}, "64 hexadecimal digits"},
		{"x", d + "0", []string{"reader"}, "64 hexadecimal digits"},
		{"x", d[:63] + "g", []string{"reader"}, "64 hexadecimal digits"},
		{"x", d, []string{"king"}, "unknown role 'king'"},
		{"x", d, []string{"reader", "Admin "}, "unknown role 'Admin '"},
		{"x", d, []string{"ADM\u0130N"}, "unknown role"}, // no letter but A to Z turns into one of a role
		{"x", d, nil, "credential 'x' has no role"},
	}
	for _, c := range cases {
		err := api.Empty().AddDigest(c.name, c.digest, c.roles...)
		if c.want == "" {
			if err != nil {
				t.Errorf("%q: %v", c.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q %q %v: %v", c.name, c.digest, c.roles, err)
		}
	}

	auth := api.Empty()
	if err := auth.Add("first", "0123456789abcdefgh", "reader"); err != nil {
		t.Fatal(err)
	}
	if err := auth.Add("first", "another-token-0123456789", "reader"); err == nil || err.Error() != "the name 'first' is used by two credentials" {
		t.Errorf("a name used twice: %v", err)
	}
	err := auth.Add("second", "0123456789abcdefgh", "admin")
	if err == nil || err.Error() != "the same token is listed twice" {
		t.Errorf("a token used twice: %v", err)
	}
	// A credential that was refused changes nothing: the token still belongs to the first, and
	// the names of refused credentials are free.
	if p := auth.Authenticate("Bearer 0123456789abcdefgh"); p == nil || p.Name() != "first" || p.Has("admin") {
		t.Error("a refused credential took over the token of another")
	}
	if auth.Authenticate("Bearer another-token-0123456789") != nil {
		t.Error("a refused credential is known")
	}
	if err := auth.Add("third", "third-token-0123456789", "king"); err == nil {
		t.Error("an unknown role was accepted")
	}
	if err := auth.Add("third", "third-token-0123456789", "ingest"); err != nil {
		t.Errorf("the name of a refused credential is taken: %v", err)
	}
	if err := auth.Add("second", "second-token-0123456789", "admin"); err != nil {
		t.Errorf("the name of a refused credential is taken: %v", err)
	}
}

func TestATokensFileIsReadStrictly(t *testing.T) {
	tmp := t.TempDir()
	f := filepath.Join(tmp, "tokens.json")
	good := "0123456789abcdefgh"
	secret := "s3cret-token-ABCDEFGH"
	cred := func(fields string) string { return `{"tokens":[` + fields + `]}` }
	cases := []struct {
		text string
		want string // the message after the file name; "" if the file is fine
	}{
		{cred(`{"name":"x","token":"` + good + `","roles":["reader"]}`), ""},
		{" \n" + cred(`{"name":"x","sha256":"`+api.Digest(good)+`","roles":["Reader","ADMIN"],"comment":[1,2]}`) + "\r\n\t", ""},
		{cred(`{"name":"x","token":"` + good + `","sha256":null,"roles":["reader"]}`), ""},
		{cred(`{"name":"x","token":"0123456789abcdef","roles":["reader"]}`), ""},
		{cred(`{"name":"x","token":"!\"#$%&'()*+,-./:;<=>?@[\\]^_{|}~","roles":["reader"]}`), ""},

		{``, "not valid JSON: "},
		{`{"tokens":[`, "not valid JSON: "},
		{cred(`{"name":"x","token":"`+secret+`","roles":["reader"]}`) + "}", "not valid JSON: "},
		{`{"tokens":[{"name":"x","token":"` + secret, "not valid JSON: "},
		{"{\"tokens\":[{\"name\":\"x\xff\",\"token\":\"" + secret + "\",\"roles\":[\"reader\"]}]}", "the tokens file is not valid UTF-8"},
		{`null`, "expected a JSON object"},
		{`[]`, "expected a JSON object"},
		{`"` + secret + `"`, "expected a JSON object"},
		{`{}`, "no tokens listed"},
		{`{"tokens":null}`, "no tokens listed"},
		{`{"tokens":[]}`, "no tokens listed"},
		{`{"tokens":{"name":"x"}}`, "no tokens listed"},
		{`{"tokens":"` + secret + `"}`, "no tokens listed"},
		// Keys are matched as they are written.
		{`{"Tokens":[{"name":"x","token":"` + good + `","roles":["reader"]}]}`, "no tokens listed"},
		{cred(`{"Name":"x","token":"` + good + `","roles":["reader"]}`), "each credential needs a name, roles and either token or sha256"},
		{cred(`7`), "each credential needs a name, roles and either token or sha256"},
		{cred(`null`), "each credential needs a name, roles and either token or sha256"},
		{cred(`["x"]`), "each credential needs a name, roles and either token or sha256"},
		{cred(`{}`), "each credential needs a name, roles and either token or sha256"},
		{cred(`{"name":null,"token":"` + secret + `","roles":["reader"]}`), "each credential needs a name, roles and either token or sha256"},
		{cred(`{"name":"x","token":"` + secret + `"}`), "each credential needs a name, roles and either token or sha256"},
		{cred(`{"name":"x","token":"` + secret + `","roles":null}`), "each credential needs a name, roles and either token or sha256"},
		{cred(`{"name":"x","token":"` + secret + `","roles":"reader"}`), "each credential needs a name, roles and either token or sha256"},
		{cred(`{"name":"x","token":"` + secret + `","roles":{"reader":true}}`), "each credential needs a name, roles and either token or sha256"},
		{cred(`{"name":"x","roles":["reader"]}`), "each credential needs a name, roles and either token or sha256"},
		{cred(`{"name":"x","token":"` + secret + `","sha256":"` + api.Digest(secret) + `","roles":["reader"]}`), "each credential needs a name, roles and either token or sha256"},
		{cred(`{"name":5,"token":"` + secret + `","roles":["reader"]}`), "'name' must be a string"},
		{cred(`{"name":["x"],"token":"` + secret + `","roles":["reader"]}`), "'name' must be a string"},
		{cred(`{"name":"x","token":1234567890123456,"roles":["reader"]}`), "'token' must be a string"},
		{cred(`{"name":"x","token":["` + secret + `"],"roles":["reader"]}`), "'token' must be a string"},
		{cred(`{"name":"x","sha256":true,"roles":["reader"]}`), "'sha256' must be a string"},
		{cred(`{"name":"x","token":"` + secret + `","sha256":{},"roles":["reader"]}`), "'sha256' must be a string"},
		{cred(`{"name":"ops","token":"0123456789abcde","roles":["reader"]}`), "the token of 'ops' is shorter than 16 characters"},
		{cred(`{"name":"ops","token":"","roles":["reader"]}`), "the token of 'ops' is shorter than 16 characters"},
		{cred(`{"name":"ops","token":"` + secret + ` ","roles":["reader"]}`), "the token of 'ops' must consist of visible ASCII characters without spaces"},
		{cred(`{"name":"ops","token":"` + secret + `\t","roles":["reader"]}`), "the token of 'ops' must consist of visible ASCII characters without spaces"},
		{cred(`{"name":"ops","token":"` + secret + `\u007f","roles":["reader"]}`), "the token of 'ops' must consist of visible ASCII characters without spaces"},
		{cred(`{"name":"ops","token":"` + secret + `é","roles":["reader"]}`), "the token of 'ops' must consist of visible ASCII characters without spaces"},
		{cred(`{"name":"ops","token":"` + secret + `","roles":["reader",5]}`), "the roles of 'ops' must be strings"},
		{cred(`{"name":"ops","token":"` + secret + `","roles":["reader",null]}`), "the roles of 'ops' must be strings"},
		{cred(`{"name":"ops","token":"` + secret + `","roles":[["reader"]]}`), "the roles of 'ops' must be strings"},
		{cred(`{"name":"ops","token":"` + secret + `","roles":["king"]}`), "unknown role 'king'"},
		{cred(`{"name":"ops","token":"` + secret + `","roles":[]}`), "credential 'ops' has no role"},
		{cred(`{"name":"ops","sha256":"` + secret + `","roles":["reader"]}`), "the sha256 of 'ops' must be 64 hexadecimal digits"},
		{cred(`{"name":"anonymous","token":"` + secret + `","roles":["reader"]}`), "a credential needs a name of 1 to 64 characters other than '-' and 'anonymous'"},
		{cred(`{"name":"ops","token":"` + secret + `","roles":["reader"]},{"name":"ops","token":"` + good + `","roles":["reader"]}`), "the name 'ops' is used by two credentials"},
		{cred(`{"name":"ops","token":"` + secret + `","roles":["reader"]},{"name":"ops2","sha256":"` + api.Digest(secret) + `","roles":["reader"]}`), "the same token is listed twice"},
	}
	for _, c := range cases {
		writePrivate(t, f, c.text)
		auth, err := api.FromFile(f)
		if c.want == "" {
			if err != nil {
				t.Errorf("%s: %v", c.text, err)
			}
			continue
		}
		if err == nil || auth != nil {
			t.Errorf("accepted: %s", c.text)
			continue
		}
		if !strings.HasPrefix(err.Error(), f+": "+c.want) {
			t.Errorf("%s:\n  got  %v\n  want %s: %s", c.text, err, f, c.want)
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("the error shows the token: %v", err)
		}
	}

	// Something that is not a file.
	if _, err := api.FromFile(tmp); err == nil || err.Error() != tmp+": no such tokens file" {
		t.Errorf("a directory: %v", err)
	}
	missing := filepath.Join(tmp, "missing.json")
	if _, err := api.FromFile(missing); err == nil || err.Error() != missing+": no such tokens file" {
		t.Errorf("a missing file: %v", err)
	}
}

func TestATokensFileIsReachedThroughALink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX file system")
	}
	tmp := t.TempDir()
	f := filepath.Join(tmp, "tokens.json")
	link := filepath.Join(tmp, "link.json")
	writePrivate(t, f, tokens(t, obj{"name": "ops", "token": "0123456789abcdef-ops", "roles": list{"reader"}}))
	if err := os.Symlink(f, link); err != nil {
		t.Skip(err)
	}
	// What counts is the file, not the link, whose own mode says nothing.
	if _, err := api.FromFile(link); err != nil {
		t.Error(err)
	}
	if err := os.Chmod(f, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := api.FromFile(link); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Errorf("a link to a file others can read: %v", err)
	}
}

func TestManyCallersAuthenticateAtOnce(t *testing.T) {
	auth := api.Empty()
	names := []string{"r", "a", "i", "root"}
	for _, n := range names {
		if err := auth.Add(n, n+"-token-0123456789", "reader"); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				n := names[(g+i)%len(names)]
				if p := auth.Authenticate("Bearer " + n + "-token-0123456789"); p == nil || p.Name() != n || !p.Has(api.RoleReader) {
					t.Errorf("%s is not authenticated", n)
					return
				}
				if auth.Authenticate("Bearer wrong-token-0123456789") != nil {
					t.Error("a wrong token is authenticated")
					return
				}
			}
		}(g)
	}
	wg.Wait()
}
