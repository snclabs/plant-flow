package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/snclabs/plant-flow/internal/api"
)

// The tokens of the HTTP tests. No audit line may hold one.
const (
	readerToken = "reader-token-0123456789"
	ingestToken = "ingest-token-0123456789"
	adminToken  = "admin-token-0123456789"
)

// t0 is the time the readings of the tests carry.
const t0 int64 = 1_798_000_000_000

// Characters with a special place in an audit line, and the escapes of the two line separators
// as the file has them. (They are put together here so that this source holds neither the
// characters nor their escapes.)
var (
	lineSep     = string(rune(0x2028))
	paraSep     = string(rune(0x2029))
	replacement = string(utf8.RuneError)
)

const (
	escLineSep = `\u` + "2028"
	escParaSep = `\u` + "2029"
)

func openAudit(t *testing.T, path string) *api.AuditLog {
	t.Helper()
	audit, err := api.NewAuditLog(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = audit.Close() })
	return audit
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Size()
}

// lines returns the lines of a file. Every line must have its line feed.
func lines(t *testing.T, path string) []string {
	t.Helper()
	text := readFile(t, path)
	if text == "" {
		return nil
	}
	if !strings.HasSuffix(text, "\n") {
		t.Fatalf("%s does not end with a line feed", path)
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

// parseLine reads one audit line as a client would, into a map.
func parseLine(t *testing.T, line string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		t.Fatalf("%v: %s", err, line)
	}
	return m
}

// The audit-trail half of the Java test of the same name: what the server records for the
// requests of that test, and what the trail then holds.
func TestEveryRequestIsAuditedWithoutValuesOrTokens(t *testing.T) {
	file := filepath.Join(t.TempDir(), "audit.log")
	audit := openAudit(t, file)
	// A query, a query that was refused, a batch of readings, and a request without a token.
	audit.Record(t0+10, "r", "127.0.0.1", "POST", "/v1/query", 200, "AGG_ZONE")
	audit.Record(t0+11, "r", "127.0.0.1", "POST", "/v1/query", 403, "FORK")
	audit.Record(t0+12, "i", "127.0.0.1", "POST", "/v1/events", 200, "events=1")
	audit.Record(t0+13, "", "127.0.0.1", "GET", "/v1/snapshot", 401, "")
	// GET /v1/audit answers with this, and is itself recorded afterwards.
	entries := audit.Recent(200)
	counters := audit.Counters()
	audit.Record(t0+14, "root", "127.0.0.1", "GET", "/v1/audit", 200, "")

	// The entries of authenticated callers. A request without a valid token is written to the
	// file and counted, but cannot push these out of memory.
	if len(entries) != 3 {
		t.Fatalf("%d entries", len(entries))
	}
	first := entries[0]
	if first.Principal != "r" || first.Path != "/v1/query" || first.Remote != "127.0.0.1" || first.Status != 200 || first.Note != "AGG_ZONE" {
		t.Errorf("the first entry is %+v", first)
	}
	if entries[1].Status != 403 || entries[1].Note != "FORK" {
		t.Errorf("a refused statement is audited by its kind: %+v", entries[1])
	}
	if entries[2].Note != "events=1" {
		t.Errorf("the third entry is %+v", entries[2])
	}
	if !reflect.DeepEqual(counters, map[string]any{"unauthenticatedRequests": int64(1), "writeFailures": int64(0)}) {
		t.Errorf("the counters are %v", counters)
	}

	text := readFile(t, file)
	all := lines(t, file)
	if len(all) != 5 {
		t.Fatalf("%d lines", len(all))
	}
	refused := parseLine(t, all[3])
	if refused["principal"] != "-" || refused["status"] != float64(401) {
		t.Errorf("the request without a token is %v", refused)
	}
	for _, secret := range []string{readerToken, ingestToken, adminToken, "123.456", "secret-plan-name"} {
		if strings.Contains(text, secret) {
			t.Errorf("the audit trail holds %s", secret)
		}
	}

	// The lines are those the Java version wrote: the keys ts, principal, remote, method, path,
	// status and note in this order, note and remote only when given.
	want := []string{
		`{"ts":1798000000010,"principal":"r","remote":"127.0.0.1","method":"POST","path":"/v1/query","status":200,"note":"AGG_ZONE"}`,
		`{"ts":1798000000011,"principal":"r","remote":"127.0.0.1","method":"POST","path":"/v1/query","status":403,"note":"FORK"}`,
		`{"ts":1798000000012,"principal":"i","remote":"127.0.0.1","method":"POST","path":"/v1/events","status":200,"note":"events=1"}`,
		`{"ts":1798000000013,"principal":"-","remote":"127.0.0.1","method":"GET","path":"/v1/snapshot","status":401}`,
		`{"ts":1798000000014,"principal":"root","remote":"127.0.0.1","method":"GET","path":"/v1/audit","status":200}`,
	}
	if !reflect.DeepEqual(all, want) {
		t.Errorf("the file holds\n%s", text)
	}
	// What GET /v1/audit sends has the same form.
	body, err := json.Marshal(map[string]any{"entries": entries})
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != `{"entries":[`+strings.Join(want[:3], ",")+`]}` {
		t.Errorf("the entries are sent as %s", body)
	}
	// A request whose address is not known has no remote.
	audit.Record(1, "", "", "GET", "/v1/versions", 401, "")
	audit.Record(-2, "r", "", "HEAD", "/v1/versions", 200, "n")
	all = lines(t, file)
	if all[5] != `{"ts":1,"principal":"-","method":"GET","path":"/v1/versions","status":401}` || all[6] != `{"ts":-2,"principal":"r","method":"HEAD","path":"/v1/versions","status":200,"note":"n"}` {
		t.Errorf("without a remote:\n%s\n%s", all[5], all[6])
	}
}

// The audit-trail half of the Java test of the same name.
func TestWhatACallerSendsCannotBloatTheAuditTrail(t *testing.T) {
	file := filepath.Join(t.TempDir(), "audit.log")
	audit := openAudit(t, file)
	// The method of a request is text the caller chooses, with no length limit of ours.
	method := strings.Repeat("A", 100_000)
	if api.Method(method) != "OTHER" {
		t.Errorf("the method is audited as %.20s", api.Method(method))
	}
	for i := 0; i < 20; i++ {
		audit.Record(t0, "", "127.0.0.1", method, "/v1/snapshot", 405, "")
	}
	if size := fileSize(t, file); size >= 20*400 {
		t.Errorf("20 refused requests wrote %d bytes to the audit trail", size)
	}
	if strings.Contains(readFile(t, file), "AAAA") {
		t.Error("the audit trail holds the method as it was sent")
	}
	for _, line := range lines(t, file) {
		if parseLine(t, line)["method"] != "OTHER" {
			t.Errorf("the method is recorded as %s", line)
		}
	}
	// Other text of a request is cut to a fixed length.
	long := strings.Repeat("p", 100_000)
	audit.Record(t0, long, long, "GET", long, 200, long)
	cutText := strings.Repeat("p", 256) + "..."
	if e := audit.Recent(1)[0]; e.Principal != cutText || e.Remote != cutText || e.Path != cutText || e.Note != cutText {
		t.Errorf("long text is kept as %d, %d, %d and %d bytes", len(e.Principal), len(e.Remote), len(e.Path), len(e.Note))
	}
	all := lines(t, file)
	if last := all[len(all)-1]; len(last) > 4*259+120 || strings.Count(last, cutText) != 4 {
		t.Errorf("long text wrote a line of %d bytes", len(last))
	}
	audit.Record(t0, "", long, "GET", long, 401, long)
	if size := fileSize(t, file); size >= 20*400+2*1200 {
		t.Errorf("the audit trail has %d bytes", size)
	}

	// Entries of callers without a token do not displace those of real callers.
	other := filepath.Join(t.TempDir(), "audit.log")
	audit = openAudit(t, other)
	audit.Record(t0, "r", "127.0.0.1", "POST", "/v1/query", 200, "SHOW")
	for i := 0; i < 1100; i++ {
		audit.Record(1, "", "10.0.0.9", "GET", "/v1/snapshot", 401, "")
	}
	entries := audit.Recent(200)
	if len(entries) != 1 || entries[0].Principal != "r" {
		t.Errorf("the entries are %+v", entries)
	}
	if n := audit.Counters()["unauthenticatedRequests"]; n != int64(1100) {
		t.Errorf("%v requests without a token were counted", n)
	}
	// They are written to the file all the same.
	if n := len(lines(t, other)); n != 1101 {
		t.Errorf("the file has %d lines", n)
	}
}

func TestTheAuditFileIsRotatedAtItsSizeLimit(t *testing.T) {
	tmp := t.TempDir()
	f := filepath.Join(tmp, "small-audit.log")
	small, err := api.NewAuditLogSized(f, 2048)
	if err != nil {
		t.Fatal(err)
	}
	defer small.Close()
	for i := 0; i < 200; i++ {
		small.Record(int64(i), "ops", "127.0.0.1", "GET", "/v1/snapshot", 200, fmt.Sprintf("n=%d", i))
	}
	if size := fileSize(t, f); size > 2048 {
		t.Errorf("the file is %d bytes", size)
	}
	previous := filepath.Join(tmp, "small-audit.log.1")
	if _, err := os.Stat(previous); err != nil {
		t.Fatal(err)
	}
	if size := fileSize(t, previous); size > 2048 {
		t.Errorf("the previous file is %d bytes", size)
	}
	if !strings.Contains(readFile(t, f), "n=199") {
		t.Error("the newest entry is not in the file")
	}
	if n := len(small.Recent(1000)); n != 200 {
		t.Errorf("%d entries in memory", n)
	}

	// Beyond the Java test: nothing is lost between the two files at a rotation, both hold
	// whole lines only, and nothing failed.
	old, cur := lines(t, previous), lines(t, f)
	if got, want := parseLine(t, cur[0])["ts"].(float64), parseLine(t, old[len(old)-1])["ts"].(float64)+1; got != want {
		t.Errorf("the file starts at entry %v, the previous one ends before %v", got, want)
	}
	for i, line := range append(old, cur...) {
		if want := parseLine(t, old[0])["ts"].(float64) + float64(i); parseLine(t, line)["ts"] != want {
			t.Fatalf("line %d is %s", i, line)
		}
	}
	if n := small.Counters()["writeFailures"]; n != int64(0) {
		t.Errorf("%v write failures", n)
	}
	if err := small.Close(); err != nil {
		t.Error(err)
	}
}

// The tests below are not in the Java suite.

func TestMethodsAreAuditedByAKnownNameOrAsOther(t *testing.T) {
	for _, m := range []string{"GET", "HEAD", "POST", "PUT", "DELETE", "PATCH", "OPTIONS"} {
		if api.Method(m) != m {
			t.Errorf("%s is audited as %s", m, api.Method(m))
		}
	}
	for _, m := range []string{"", "get", "Get", "GET ", " GET", "TRACE", "CONNECT", "PROPFIND", "GET\n", "\"}"} {
		if api.Method(m) != "OTHER" {
			t.Errorf("%q is audited as %s", m, api.Method(m))
		}
	}
	audit := openAudit(t, "")
	audit.Record(1, "r", "", "TRACE", "/", 405, "")
	if e := audit.Recent(1)[0]; e.Method != "OTHER" {
		t.Errorf("recorded as %s", e.Method)
	}
}

func TestAuditTextIsEscapedAsJavaEscapedIt(t *testing.T) {
	file := filepath.Join(t.TempDir(), "audit.log")
	audit := openAudit(t, file)
	note := "a\"b\\c\nd\re\tf\x00g\x1fh\x7fi" + lineSep + "j" + paraSep + "k<>&/é\U0001F600\b\f"
	audit.Record(7, "o'ps", "::1", "GET", "/v1/\"x\"", 200, note)
	want := `{"ts":7,"principal":"o'ps","remote":"::1","method":"GET","path":"/v1/\"x\"","status":200,` +
		`"note":"a\"b\\c\nd\re\tf\u0000g\u001fh\u007fi` + escLineSep + `j` + escParaSep + `k<>&/é` + "\U0001F600" + `\u0008\u000c"}`
	all := lines(t, file)
	if len(all) != 1 || all[0] != want {
		t.Fatalf("the line is\n%s\nwant\n%s", all, want)
	}
	// The line is JSON that reads back as what was recorded.
	var back api.AuditEntry
	if err := json.Unmarshal([]byte(all[0]), &back); err != nil {
		t.Fatal(err)
	}
	entry := audit.Recent(1)[0]
	if back != entry || back.Note != note || back.Path != `/v1/"x"` {
		t.Errorf("read back as %+v", back)
	}
	// An entry marshals to its line, whichever way the writer treats '<', '>' and '&'.
	var plain bytes.Buffer
	enc := json.NewEncoder(&plain)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(entry); err != nil {
		t.Fatal(err)
	}
	if plain.String() != want+"\n" {
		t.Errorf("an entry is marshalled as\n%s", plain.String())
	}
	escaped, err := json.Marshal([]api.AuditEntry{entry})
	if err != nil {
		t.Fatal(err)
	}
	var again []api.AuditEntry
	if err := json.Unmarshal(escaped, &again); err != nil || len(again) != 1 || again[0] != entry {
		t.Errorf("%v: %s", err, escaped)
	}
	// An entry put together elsewhere is still written as valid JSON.
	odd, err := json.Marshal(api.AuditEntry{Ts: 1, Principal: "p", Method: "GET", Path: "/\xff", Status: 200})
	if wantOdd := `{"ts":1,"principal":"p","method":"GET","path":"/\u` + `fffd","status":200}`; err != nil || string(odd) != wantOdd {
		t.Errorf("%v: %s", err, odd)
	}
}

func TestAuditTextIsCutToAFixedLength(t *testing.T) {
	file := filepath.Join(t.TempDir(), "audit.log")
	audit := openAudit(t, file)
	smile := "\U0001F600" // two UTF-16 code units, four bytes
	cases := []struct{ in, want string }{
		{strings.Repeat("x", 256), strings.Repeat("x", 256)},
		{strings.Repeat("x", 257), strings.Repeat("x", 256) + "..."},
		{strings.Repeat("é", 256), strings.Repeat("é", 256)},
		{strings.Repeat("é", 300), strings.Repeat("é", 256) + "..."},
		{strings.Repeat(smile, 128), strings.Repeat(smile, 128)},
		{strings.Repeat(smile, 129), strings.Repeat(smile, 128) + "..."},
		// A character is not cut in half.
		{strings.Repeat("x", 255) + smile + "tail", strings.Repeat("x", 255) + "..."},
		{strings.Repeat("x", 254) + smile + "tail", strings.Repeat("x", 254) + smile + "..."},
		// Bytes that are not UTF-8 would not survive in a JSON line.
		{"/v1/\xff\xfe", "/v1/" + replacement + replacement},
		{strings.Repeat("\xff", 300), strings.Repeat(replacement, 256) + "..."},
		{"...", "..."},
	}
	for i, c := range cases {
		audit.Record(int64(i), c.in, c.in, "GET", c.in, 200, c.in)
		e := audit.Recent(1)[0]
		if e.Principal != c.want || e.Remote != c.want || e.Path != c.want || e.Note != c.want {
			t.Errorf("case %d: %q is kept as %q", i, c.in, e.Path)
		}
	}
	text := readFile(t, file)
	if !utf8.ValidString(text) {
		t.Error("the file is not UTF-8")
	}
	entries := audit.Recent(len(cases))
	for i, line := range lines(t, file) {
		var back api.AuditEntry
		if err := json.Unmarshal([]byte(line), &back); err != nil || back != entries[i] {
			t.Errorf("line %d reads back as %+v (%v)", i, back, err)
		}
	}
}

func TestTheNewestThousandEntriesAreKeptInMemory(t *testing.T) {
	audit := openAudit(t, "")
	if got := audit.Recent(10); got == nil || len(got) != 0 {
		t.Errorf("an empty trail gives %v", got)
	}
	if b, err := json.Marshal(audit.Recent(10)); err != nil || string(b) != "[]" {
		t.Errorf("an empty trail is sent as %s (%v)", b, err)
	}
	for i := 0; i < 2500; i++ {
		audit.Record(int64(i), "ops", "", "GET", "/v1/snapshot", 200, "")
		if i == 4 {
			if got := audit.Recent(3); len(got) != 3 || got[0].Ts != 2 || got[2].Ts != 4 {
				t.Errorf("the last three of five are %+v", got)
			}
			if got := audit.Recent(200); len(got) != 5 || got[0].Ts != 0 || got[4].Ts != 4 {
				t.Errorf("all five are %+v", got)
			}
		}
	}
	all := audit.Recent(5000)
	if len(all) != 1000 {
		t.Fatalf("%d entries", len(all))
	}
	for i, e := range all {
		if e.Ts != int64(1500+i) {
			t.Fatalf("entry %d is %d", i, e.Ts)
		}
	}
	if got := audit.Recent(200); len(got) != 200 || got[0].Ts != 2300 || got[199].Ts != 2499 {
		t.Errorf("the last 200 run from %d to %d", got[0].Ts, got[len(got)-1].Ts)
	}
	if got := audit.Recent(1000); len(got) != 1000 || got[0].Ts != 1500 {
		t.Errorf("the last 1000 start at %d", got[0].Ts)
	}
	for _, limit := range []int{0, -1, -1 << 31} {
		if got := audit.Recent(limit); got == nil || len(got) != 0 {
			t.Errorf("Recent(%d) gives %d entries", limit, len(got))
		}
	}
	// What Recent returns belongs to the caller.
	got := audit.Recent(1)
	got[0].Principal = "changed"
	if audit.Recent(1)[0].Principal != "ops" {
		t.Error("a caller can change the trail")
	}
	if c := audit.Counters(); c["unauthenticatedRequests"] != int64(0) || c["writeFailures"] != int64(0) || len(c) != 2 {
		t.Errorf("the counters are %v", c)
	}
}

func TestTheAuditFileIsPrivateAndAppendedTo(t *testing.T) {
	tmp := t.TempDir()
	file := filepath.Join(tmp, "audit.log")
	private := func(path string) {
		t.Helper()
		if runtime.GOOS == "windows" {
			return
		}
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if perm := fi.Mode().Perm(); perm&0o077 != 0 || perm&0o600 != 0o600 {
			t.Errorf("%s is %v", path, perm)
		}
	}
	first, err := api.NewAuditLogSized(file, 1024)
	if err != nil {
		t.Fatal(err)
	}
	private(file)
	first.Record(1, "ops", "", "GET", "/v1/snapshot", 200, "")
	first.Record(2, "", "", "GET", "/v1/snapshot", 401, "")
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Errorf("closing twice: %v", err)
	}
	// After Close the trail goes on in memory only.
	first.Record(3, "ops", "", "GET", "/v1/snapshot", 200, "")
	if n := len(first.Recent(10)); n != 2 {
		t.Errorf("%d entries in memory", n)
	}
	if c := first.Counters(); c["writeFailures"] != int64(0) || c["unauthenticatedRequests"] != int64(1) {
		t.Errorf("the counters are %v", c)
	}
	if n := len(lines(t, file)); n != 2 {
		t.Fatalf("%d lines after Close", n)
	}

	// A start appends to the file it finds, and counts what is in it towards the limit.
	second, err := api.NewAuditLogSized(file, 1024)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if n := len(second.Recent(10)); n != 0 {
		t.Errorf("%d entries in memory after a start", n)
	}
	second.Record(4, "ops", "", "GET", "/v1/snapshot", 200, "")
	if all := lines(t, file); len(all) != 3 || parseLine(t, all[0])["ts"] != float64(1) || parseLine(t, all[2])["ts"] != float64(4) {
		t.Errorf("the file holds %v", all)
	}
	filler := strings.Repeat("f", 200)
	rotatedAfter := 0
	for i := 1; i <= 4 && rotatedAfter == 0; i++ {
		// Each line has between 256 and 341 bytes: the first fits beside the three lines that
		// are there, the fourth cannot.
		second.Record(5, "ops", "", "GET", "/v1/snapshot", 200, filler)
		if _, err := os.Stat(file + ".1"); err == nil {
			rotatedAfter = i
		}
	}
	if rotatedAfter < 2 {
		t.Fatalf("the file found at the start was not counted: rotated after %d more lines", rotatedAfter)
	}
	if old := lines(t, file+".1"); parseLine(t, old[0])["ts"] != float64(1) {
		t.Errorf("the previous file starts with %s", old[0])
	}
	private(file)
	private(file + ".1")

	// A file that cannot be opened is an error at the start, not later.
	if _, err := api.NewAuditLog(filepath.Join(tmp, "no-such-directory", "audit.log")); err == nil {
		t.Error("a file in a missing directory was opened")
	}
	if _, err := api.NewAuditLog(tmp); err == nil {
		t.Error("a directory was opened as the audit file")
	}
	// A limit below 1024 bytes is taken as 1024.
	tiny, err := api.NewAuditLogSized(filepath.Join(tmp, "tiny.log"), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer tiny.Close()
	for i := 0; i < 8; i++ {
		tiny.Record(int64(i), "ops", "", "GET", "/v1/snapshot", 200, "")
	}
	if n := len(lines(t, filepath.Join(tmp, "tiny.log"))); n != 8 {
		t.Errorf("a tiny limit left %d lines", n)
	}
}

func TestAnAuditLineThatCannotBeWrittenIsCountedAndFailsNobody(t *testing.T) {
	tmp := t.TempDir()
	file := filepath.Join(tmp, "audit.log")
	// The file cannot be rotated while a directory that is not empty stands where the previous
	// file goes.
	block := file + ".1"
	if err := os.MkdirAll(filepath.Join(block, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	audit, err := api.NewAuditLogSized(file, 1024)
	if err != nil {
		t.Fatal(err)
	}
	defer audit.Close()
	for i := 0; i < 40; i++ {
		audit.Record(int64(i), "ops", "127.0.0.1", "GET", "/v1/snapshot", 200, "")
	}
	kept := len(lines(t, file))
	failures := audit.Counters()["writeFailures"].(int64)
	if failures == 0 || int64(kept)+failures != 40 {
		t.Errorf("%d lines were written and %d failures counted", kept, failures)
	}
	if size := fileSize(t, file); size > 1024 {
		t.Errorf("the file grew to %d bytes", size)
	}
	// The entries are in memory all the same.
	if got := audit.Recent(100); len(got) != 40 || got[39].Ts != 39 {
		t.Errorf("%d entries in memory", len(got))
	}
	// Once the obstacle is gone the trail goes on.
	if err := os.RemoveAll(block); err != nil {
		t.Fatal(err)
	}
	audit.Record(40, "ops", "127.0.0.1", "GET", "/v1/snapshot", 200, "after")
	if n := audit.Counters()["writeFailures"]; n != failures {
		t.Errorf("the failures went from %d to %v", failures, n)
	}
	if n := len(lines(t, block)); n != kept {
		t.Errorf("the previous file has %d lines", n)
	}
	if all := lines(t, file); len(all) != 1 || parseLine(t, all[0])["note"] != "after" {
		t.Errorf("the file holds %v", all)
	}
}

func TestManyGoroutinesRecordAtOnce(t *testing.T) {
	const (
		writers = 16
		each    = 400
		limit   = 8192
	)
	tmp := t.TempDir()
	file := filepath.Join(tmp, "audit.log")
	audit, err := api.NewAuditLogSized(file, limit)
	if err != nil {
		t.Fatal(err)
	}
	defer audit.Close()

	stop := make(chan struct{})
	var readers sync.WaitGroup
	for r := 0; r < 4; r++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				entries := audit.Recent(200)
				for i := 1; i < len(entries); i++ {
					// Entries of one writer stay in the order it recorded them.
					if entries[i].Principal == entries[i-1].Principal && entries[i].Ts <= entries[i-1].Ts {
						t.Errorf("%+v comes after %+v", entries[i], entries[i-1])
						return
					}
				}
				if _, err := json.Marshal(entries); err != nil {
					t.Error(err)
					return
				}
				c := audit.Counters()
				if c["unauthenticatedRequests"].(int64) < 0 || c["writeFailures"].(int64) != 0 {
					t.Errorf("the counters are %v", c)
					return
				}
			}
		}()
	}
	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			name := fmt.Sprintf("writer-%02d", w)
			for i := 0; i < each; i++ {
				if i%2 == 0 {
					audit.Record(int64(i), name, "127.0.0.1", "POST", "/v1/query", 200, fmt.Sprintf("w=%d,i=%d", w, i))
				} else {
					audit.Record(int64(i), "", "10.0.0.9", strings.Repeat("M", i), "/v1/snapshot", 401, "")
				}
			}
		}(w)
	}
	wg.Wait()
	close(stop)
	readers.Wait()

	c := audit.Counters()
	if c["unauthenticatedRequests"] != int64(writers*each/2) || c["writeFailures"] != int64(0) {
		t.Errorf("the counters are %v", c)
	}
	entries := audit.Recent(5000)
	if len(entries) != 1000 {
		t.Errorf("%d entries in memory", len(entries))
	}
	last := map[string]int64{}
	for _, e := range entries {
		if prev, seen := last[e.Principal]; seen && e.Ts <= prev {
			t.Fatalf("%s: entry %d comes after entry %d", e.Principal, e.Ts, prev)
		}
		last[e.Principal] = e.Ts
	}
	for w := 0; w < writers; w++ {
		if ts, ok := last[fmt.Sprintf("writer-%02d", w)]; ok && ts != each-2 {
			t.Errorf("the newest entry of writer %d is %d", w, ts)
		}
	}
	// Both files hold whole lines only, within the limit, and the newest lines are there.
	total := 0
	for _, path := range []string{file + ".1", file} {
		if size := fileSize(t, path); size > limit {
			t.Errorf("%s is %d bytes", path, size)
		}
		for _, line := range lines(t, path) {
			var e api.AuditEntry
			if err := json.Unmarshal([]byte(line), &e); err != nil {
				t.Fatalf("%v: %s", err, line)
			}
			if e.Method != "POST" && e.Method != "OTHER" {
				t.Fatalf("a line with the method %s", e.Method)
			}
			total++
		}
	}
	if total == 0 || total > writers*each {
		t.Errorf("%d lines in the two files", total)
	}
	if err := audit.Close(); err != nil {
		t.Error(err)
	}
}
