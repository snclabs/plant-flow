package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
)

// Every mistake on the command line, through run in this process: the exit status, the one
// line on the error stream, and nothing on the output.
func TestEveryUsageErrorHasItsStatusAndItsMessage(t *testing.T) {
	tmp := t.TempDir()
	missing := filepath.Join(tmp, "missing")
	list := filepath.Join(tmp, "list.json")
	broken := filepath.Join(tmp, "broken.json")
	notPEM := filepath.Join(tmp, "not.pem")
	for file, text := range map[string]string{list: "[1, 2]", broken: `{"p":`, notPEM: "no certificate here\n"} {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The data directory of the refused servers: none of them may create it.
	data := filepath.Join(tmp, "data")
	const (
		addr     = "127.0.0.1:1"
		needAuth = "serve needs --tokens FILE (or --insecure-no-auth on loopback)"
		needAddr = "query needs --addr HOST:PORT and one quoted statement text"
		badAddr  = "--addr must be HOST:PORT"
		numbers  = "--hotspot needs a number and --scenarios a list such as 1,16,64"
		badPort  = "option --port needs a number from 0 to 65535"
		tlsPair  = "give --tls-cert and --tls-key together, or neither"
		badToken = "the token must consist of visible ASCII characters without spaces"
	)
	insecure := func(args ...string) []string {
		return append([]string{"serve", "--insecure-no-auth", "--data", data}, args...)
	}
	query := func(args ...string) []string {
		return append([]string{"query", "--addr", addr}, args...)
	}
	cases := []struct {
		args []string
		exit int
		// message is the line after "plantflow: "; with prefix set, the start of it.
		message string
		prefix  bool
	}{
		// Commands.
		{args: []string{"frobnicate"}, exit: 2, message: "unknown command 'frobnicate' (see plantflow --help)"},
		{args: []string{"-h"}, exit: 2, message: "unknown command '-h' (see plantflow --help)"},
		{args: []string{"Serve"}, exit: 2, message: "unknown command 'Serve' (see plantflow --help)"},
		// The options are read before the command is looked at, as in the Java version.
		{args: []string{"frobnicate", "extra"}, exit: 2, message: "unexpected argument 'extra' (see plantflow --help)"},
		{args: []string{"frobnicate", "--colour"}, exit: 2, message: "option --colour needs a value"},
		// An argument that no command takes.
		{args: []string{"serve", "--insecure-no-auth", "extra"}, exit: 2, message: "unexpected argument 'extra' (see plantflow --help)"},
		{args: []string{"bench", "oops"}, exit: 2, message: "unexpected argument 'oops' (see plantflow --help)"},
		{args: []string{"demo", "now"}, exit: 2, message: "unexpected argument 'now' (see plantflow --help)"},
		{args: []string{"version", "please"}, exit: 2, message: "unexpected argument 'please' (see plantflow --help)"},
		{args: []string{"serve", "-p", "1"}, exit: 2, message: "unexpected argument '-p' (see plantflow --help)"},
		// An unknown option; the first one in the order given.
		{args: insecure("--colour", "blue"), exit: 2, message: "unknown option --colour"},
		{args: insecure("--zeta", "1", "--alpha", "2"), exit: 2, message: "unknown option --zeta"},
		{args: insecure("--port=0", "x"), exit: 2, message: "unknown option --port=0"},
		{args: insecure("--tls"), exit: 2, message: "unknown option --tls"},
		{args: insecure("--token", "x"), exit: 2, message: "unknown option --token"},
		{args: query("--colour", "blue", "SHOW LAYOUT"), exit: 2, message: "unknown option --colour"},
		{args: query("--demo", "SHOW LAYOUT"), exit: 2, message: "unknown option --demo"},
		{args: query("--tls-cert", "x", "SHOW LAYOUT"), exit: 2, message: "unknown option --tls-cert"},
		{args: []string{"bench", "--colour", "blue"}, exit: 2, message: "unknown option --colour"},
		{args: []string{"bench", "--policy", "dfs"}, exit: 2, message: "unknown option --policy"},
		{args: []string{"demo", "--port", "1"}, exit: 2, message: "unknown option --port"},
		{args: []string{"version", "--no-solver"}, exit: 2, message: "unknown option --no-solver"},
		// An option without its value.
		{args: insecure("--port"), exit: 2, message: "option --port needs a value"},
		{args: []string{"serve", "--tokens"}, exit: 2, message: "option --tokens needs a value"},
		{args: []string{"serve", "--tls-cert"}, exit: 2, message: "option --tls-cert needs a value"},
		{args: []string{"query", "--addr"}, exit: 2, message: "option --addr needs a value"},
		{args: query("SHOW LAYOUT", "--token"), exit: 2, message: "option --token needs a value"},
		{args: query("SHOW LAYOUT", "--ca-file"), exit: 2, message: "option --ca-file needs a value"},
		{args: []string{"bench", "--nodes"}, exit: 2, message: "option --nodes needs a value"},
		{args: []string{"version", "--"}, exit: 2, message: "option -- needs a value"},
		// serve.
		{args: []string{"serve"}, exit: 2, message: needAuth},
		{args: []string{"serve", "--data", data, "--demo"}, exit: 2, message: needAuth},
		{args: insecure("--bind", "0.0.0.0"), exit: 2, message: "--insecure-no-auth is only allowed on a loopback address"},
		{args: insecure("--bind", "192.0.2.7"), exit: 2, message: "--insecure-no-auth is only allowed on a loopback address"},
		{args: insecure("--bind", "::"), exit: 2, message: "--insecure-no-auth is only allowed on a loopback address"},
		{args: insecure("--bind", "example.com"), exit: 2, message: "--insecure-no-auth is only allowed on a loopback address"},
		{args: insecure("--bind", ""), exit: 2, message: "option --bind needs an address"},
		{args: insecure("--bind", "[]"), exit: 2, message: "option --bind needs an address"},
		{args: insecure("--port", "70000"), exit: 2, message: badPort},
		{args: insecure("--port", "65536"), exit: 2, message: badPort},
		{args: insecure("--port", "-1"), exit: 2, message: badPort},
		{args: insecure("--port", "http"), exit: 2, message: "option --port needs a whole number"},
		{args: insecure("--port", "7420.0"), exit: 2, message: "option --port needs a whole number"},
		{args: insecure("--port", "99999999999"), exit: 2, message: "option --port needs a whole number"},
		{args: insecure("--port", ""), exit: 2, message: "option --port needs a whole number"},
		// The value of --port is the next argument, whatever it looks like.
		{args: insecure("--port", "--demo"), exit: 2, message: "option --port needs a whole number"},
		{args: insecure("--policy", "spiral"), exit: 2, message: "unknown layout policy 'spiral'"},
		{args: insecure("--policy", ""), exit: 2, message: "unknown layout policy ''"},
		{args: insecure("--block-nodes", "many"), exit: 2, message: "option --block-nodes needs a whole number"},
		{args: insecure("--block-nodes", "100"), exit: 2, message: "blockNodes must be a power of two"},
		{args: insecure("--block-nodes", "0"), exit: 2, message: "blockNodes must be a power of two"},
		{args: insecure("--retention", "long"), exit: 2, message: "option --retention needs a whole number"},
		{args: insecure("--retention", "0"), exit: 2, message: "retention must be at least 1"},
		{args: []string{"serve", "--insecure-no-auth", "--data", ""}, exit: 2, message: "option --data needs a directory"},
		{args: insecure("--tls-cert", "cert.pem"), exit: 2, message: tlsPair},
		{args: insecure("--tls-key", "key.pem"), exit: 2, message: tlsPair},
		{args: insecure("--tls-cert", "", "--tls-key", ""), exit: 2, message: "options --tls-cert and --tls-key need a file each"},
		{args: insecure("--tls-cert", "cert.pem", "--tls-key", ""), exit: 2, message: "options --tls-cert and --tls-key need a file each"},
		// The tokens file is read before the settings of the database are looked at; that it
		// is missing is not a mistake on the command line.
		{args: []string{"serve", "--data", data, "--tokens", missing}, exit: 1, message: missing + ": no such tokens file"},
		{args: []string{"serve", "--data", data, "--tokens", missing, "--policy", "spiral"}, exit: 1, message: missing + ": no such tokens file"},
		{args: []string{"serve", "--data", data, "--tokens", tmp}, exit: 1, message: tmp + ": no such tokens file"},
		// query.
		{args: []string{"query", "SHOW LAYOUT"}, exit: 2, message: needAddr},
		{args: []string{"query"}, exit: 2, message: needAddr},
		{args: query(), exit: 2, message: needAddr},
		{args: query("SHOW LAYOUT", "SHOW SNAPSHOT"), exit: 2, message: needAddr},
		{args: []string{"query", "--addr", "not an address", "SHOW LAYOUT"}, exit: 2, message: badAddr},
		{args: []string{"query", "--addr", "", "SHOW LAYOUT"}, exit: 2, message: badAddr},
		{args: []string{"query", "--addr", "127.0.0.1", "SHOW LAYOUT"}, exit: 2, message: badAddr},
		{args: []string{"query", "--addr", "127.0.0.1:", "SHOW LAYOUT"}, exit: 2, message: badAddr},
		{args: []string{"query", "--addr", ":7420", "SHOW LAYOUT"}, exit: 2, message: badAddr},
		{args: []string{"query", "--addr", "127.0.0.1:7420/healthz?x=", "SHOW LAYOUT"}, exit: 2, message: badAddr},
		{args: []string{"query", "--addr", "127.0.0.1:7420/", "SHOW LAYOUT"}, exit: 2, message: badAddr},
		{args: []string{"query", "--addr", "http://127.0.0.1:7420", "SHOW LAYOUT"}, exit: 2, message: badAddr},
		{args: []string{"query", "--addr", "user@127.0.0.1:7420", "SHOW LAYOUT"}, exit: 2, message: badAddr},
		{args: []string{"query", "--addr", "127.0.0.1:7420#x", "SHOW LAYOUT"}, exit: 2, message: badAddr},
		{args: []string{"query", "--addr", "127.0.0.1:7420\n", "SHOW LAYOUT"}, exit: 2, message: badAddr},
		{args: []string{"query", "--addr", " 127.0.0.1:7420", "SHOW LAYOUT"}, exit: 2, message: badAddr},
		{args: []string{"query", "--addr", "::1:7420", "SHOW LAYOUT"}, exit: 2, message: badAddr},
		{args: []string{"query", "--addr", "[::1]", "SHOW LAYOUT"}, exit: 2, message: badAddr},
		{args: []string{"query", "--addr", "[::1%25eth0]:7420", "SHOW LAYOUT"}, exit: 2, message: badAddr},
		{args: []string{"query", "--addr", "127.0.0.1:123456", "SHOW LAYOUT"}, exit: 2, message: badAddr},
		{args: []string{"query", "--addr", "127.0.0.1:65536", "SHOW LAYOUT"}, exit: 2, message: badAddr},
		{args: []string{"query", "--addr", "127.0.0.1:-1", "SHOW LAYOUT"}, exit: 2, message: badAddr},
		{args: []string{"query", "--addr", "höst:7420", "SHOW LAYOUT"}, exit: 2, message: badAddr},
		{args: query("--params", "{}", "--params-file", list, "SHOW LAYOUT"), exit: 2, message: "give --params or --params-file, not both"},
		{args: query("--params", "[1, 2]", "SHOW LAYOUT"), exit: 2, message: "--params is not a JSON object: the value is not an object"},
		{args: query("--params", `"text"`, "SHOW LAYOUT"), exit: 2, message: "--params is not a JSON object: the value is not an object"},
		{args: query("--params", "null", "SHOW LAYOUT"), exit: 2, message: "--params is not a JSON object: the value is not an object"},
		{args: query("--params", "", "SHOW LAYOUT"), exit: 2, message: "--params is not a JSON object: ", prefix: true},
		{args: query("--params", "{p: 1}", "SHOW LAYOUT"), exit: 2, message: "--params is not a JSON object: ", prefix: true},
		{args: query("--params", "{} {}", "SHOW LAYOUT"), exit: 2, message: "--params is not a JSON object: ", prefix: true},
		{args: query("--params-file", list, "SHOW LAYOUT"), exit: 2, message: "--params-file is not a JSON object: the value is not an object"},
		{args: query("--params-file", broken, "SHOW LAYOUT"), exit: 2, message: "--params-file is not a JSON object: ", prefix: true},
		{args: query("--params-file", missing, "SHOW LAYOUT"), exit: 1, message: "no such file: " + missing},
		{args: query("--token-file", missing, "SHOW LAYOUT"), exit: 1, message: "no such file: " + missing},
		{args: query("--ca-file", notPEM, "SHOW LAYOUT"), exit: 2, message: "--ca-file needs --tls"},
		{args: query("--tls", "--ca-file", missing, "SHOW LAYOUT"), exit: 1, message: "no such file: " + missing},
		{args: query("--tls", "--ca-file", notPEM, "SHOW LAYOUT"), exit: 1, message: notPEM + ": no certificate in PEM form found"},
		{args: query("--token", "two words", "SHOW LAYOUT"), exit: 2, message: badToken},
		{args: query("--token", "line\nbreak", "SHOW LAYOUT"), exit: 2, message: badToken},
		{args: query("--token", "töken-0123456789", "SHOW LAYOUT"), exit: 2, message: badToken},
		// Nobody listens there: a message, not a status alone.
		{args: query("SHOW LAYOUT"), exit: 1, message: "cannot reach the server: ", prefix: true},
		{args: query("--tls", "SHOW LAYOUT"), exit: 1, message: "cannot reach the server: ", prefix: true},
		// bench.
		{args: []string{"bench", "--hotspot", "much"}, exit: 2, message: numbers},
		{args: []string{"bench", "--hotspot", ""}, exit: 2, message: numbers},
		{args: []string{"bench", "--scenarios", "1,x"}, exit: 2, message: numbers},
		{args: []string{"bench", "--scenarios", "1,,8"}, exit: 2, message: numbers},
		{args: []string{"bench", "--scenarios", ""}, exit: 2, message: numbers},
		{args: []string{"bench", "--scenarios", "1.5"}, exit: 2, message: numbers},
		{args: []string{"bench", "--zoning", "diagonal"}, exit: 2, message: "zoning must be aligned or cross"},
		{args: []string{"bench", "--shape", "cube"}, exit: 2, message: "shape must be tree, ring or mesh"},
		{args: []string{"bench", "--nodes", "many"}, exit: 2, message: "option --nodes needs a whole number"},
		{args: []string{"bench", "--zones", "1e3"}, exit: 2, message: "option --zones needs a whole number"},
		{args: []string{"bench", "--queries", "x"}, exit: 2, message: "option --queries needs a whole number"},
		{args: []string{"bench", "--rounds", "x"}, exit: 2, message: "option --rounds needs a whole number"},
		{args: []string{"bench", "--block-nodes", "x"}, exit: 2, message: "option --block-nodes needs a whole number"},
		{args: []string{"bench", "--seed", "x"}, exit: 2, message: "option --seed needs a whole number"},
		{args: []string{"bench", "--seed", "4294967296"}, exit: 2, message: "option --seed needs a whole number"},
		{args: []string{"bench", "--solver-seconds", "x"}, exit: 2, message: "option --solver-seconds needs a whole number"},
		{args: []string{"bench", "--nodes", "4"}, exit: 2, message: "bench needs nodes >= 8, zones >= 1, queries >= 1, rounds >= 1 and a hotspot in (0, 1]"},
		{args: []string{"bench", "--hotspot", "0"}, exit: 2, message: "bench needs nodes >= 8, zones >= 1, queries >= 1, rounds >= 1 and a hotspot in (0, 1]"},
		{args: []string{"bench", "--hotspot", "NaN"}, exit: 2, message: "bench needs nodes >= 8, zones >= 1, queries >= 1, rounds >= 1 and a hotspot in (0, 1]"},
		{args: []string{"bench", "--block-nodes", "100"}, exit: 2, message: "blockNodes must be a power of two"},
	}
	for _, c := range cases {
		r := call(nil, c.args...)
		name := "plantflow " + strings.Join(c.args, " ")
		if r.exit != c.exit {
			t.Errorf("%s: status %d, want %d (%s)", name, r.exit, c.exit, strings.TrimSpace(r.err))
		}
		want := "plantflow: " + c.message
		switch {
		case c.prefix && (!strings.HasPrefix(r.err, want) || len(r.err) == len(want)+1):
			t.Errorf("%s: said %q, want a line that starts with %q and gives a reason", name, r.err, want)
		case !c.prefix && r.err != want+"\n":
			t.Errorf("%s: said %q, want %q", name, r.err, want+"\n")
		}
		if strings.Count(r.err, "\n") != 1 {
			t.Errorf("%s: the message is not one line: %q", name, r.err)
		}
		if r.out != "" {
			t.Errorf("%s: printed %q on the output", name, r.out)
		}
	}
	if _, err := os.Stat(data); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a refused server created its data directory (%v)", err)
	}
}

// A token that cannot be sent is refused without being shown. (The Java version put it into
// the message.)
func TestARefusedTokenIsNotShown(t *testing.T) {
	secret := "secret-part-0123456789"
	for _, token := range []string{secret + " tail", secret + "\tx", "\x01" + secret} {
		r := call(nil, "query", "--addr", "127.0.0.1:1", "--token", token, "SHOW LAYOUT")
		if r.exit != 2 || strings.Contains(r.err+r.out, secret) {
			t.Errorf("token %q: status %d, said %q", token, r.exit, r.err)
		}
		r = call(map[string]string{"PLANTFLOW_TOKEN": token}, "query", "--addr", "127.0.0.1:1", "SHOW LAYOUT")
		if r.exit != 2 || strings.Contains(r.err+r.out, secret) {
			t.Errorf("token %q from the environment: status %d, said %q", token, r.exit, r.err)
		}
	}
}

func TestATokensFileOpenToOthersIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the mode of a file does not describe access on Windows")
	}
	tmp := t.TempDir()
	tokens := tokensFile(t, tmp, "admin")
	if err := os.Chmod(tokens, 0o644); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(tmp, "data")
	r := call(nil, "serve", "--data", data, "--tokens", tokens)
	if r.exit != 1 || !strings.Contains(r.err, "accessible to its owner only") || strings.Contains(r.err, tokenOf("admin")) {
		t.Errorf("status %d, said %q", r.exit, r.err)
	}
	if _, err := os.Stat(data); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the refused server created its data directory (%v)", err)
	}
}

func TestHelpIsPrintedForEveryCommandAndNoArgumentsAreAMistake(t *testing.T) {
	for _, args := range [][]string{
		{"--help"}, {"help"}, {"help", "serve"}, {"--help", "--port"},
		{"serve", "--help"}, {"query", "--help"}, {"bench", "--help"}, {"demo", "--help"}, {"version", "--help"},
		{"serve", "--insecure-no-auth", "--port", "0", "--help"},
		// Help is asked for before the command is looked at, as in the Java version.
		{"frobnicate", "--help"},
	} {
		r := call(nil, args...)
		if r.exit != 0 || r.out != usage || r.err != "" {
			t.Errorf("plantflow %s: status %d, output %q, errors %q; want the usage and status 0", strings.Join(args, " "), r.exit, r.out, r.err)
		}
	}
	if r := call(nil); r.exit != 2 || r.out != usage || r.err != "" {
		t.Errorf("plantflow without arguments: status %d, output %q, errors %q; want the usage and status 2", r.exit, r.out, r.err)
	}
	// --help as the value of an option is a value.
	if r := call(nil, "bench", "--shape", "--help"); r.exit != 2 || r.err != "plantflow: shape must be tree, ring or mesh\n" {
		t.Errorf("bench --shape --help: status %d, said %q", r.exit, r.err)
	}
}

// The usage names every command and every option a command takes, but --token: a token on the
// command line shows in the process list, so the usage points to the file and the environment.
func TestTheUsageNamesEveryOption(t *testing.T) {
	for _, word := range []string{
		"plantflow serve", "plantflow demo", "plantflow query", "plantflow bench", "plantflow version",
		"--data DIR", "--bind ADDR", "--port N", "--tokens FILE", "--insecure-no-auth", "--policy NAME", "--block-nodes N", "--retention N", "--demo",
		"--tls-cert FILE", "--tls-key FILE",
		"--addr HOST:PORT", "--token-file FILE", "--params-file FILE", "--params JSON", "--tls", "--ca-file FILE", "PLANTFLOW_TOKEN",
		"--shape tree|ring|mesh", "--nodes N", "--zones N", "--zoning aligned|cross", "--hotspot F", "--queries N", "--rounds N", "--seed N",
		"--scenarios 1,16,64", "--no-solver", "--solver-seconds N", "--markdown FILE", "--json FILE",
		"insertion, random, dfs, bfs, rcm, zone_blocks, access_weighted",
	} {
		if !strings.Contains(usage, word) {
			t.Errorf("the usage does not name %q", word)
		}
	}
	if strings.Contains(usage, "--token ") {
		t.Error("the usage offers the token on the command line")
	}
	for i, line := range strings.Split(usage, "\n") {
		if len(line) > 100 || strings.TrimRight(line, " \t") != line {
			t.Errorf("line %d of the usage is longer than 100 characters or ends in blanks: %q", i+1, line)
		}
	}
}

func TestVersionPrintsTheVersionBuiltIn(t *testing.T) {
	old := version
	defer func() { version = old }()
	version = "9.8.7-test"
	if r := call(nil, "version"); r.exit != 0 || r.out != "plantflow 9.8.7-test\n" || r.err != "" {
		t.Errorf("version: status %d, output %q, errors %q", r.exit, r.out, r.err)
	}
}

func TestOptionsAreReadAsInTheJavaVersion(t *testing.T) {
	f, rest, err := parseFlags([]string{"first", "--port", "1", "--demo", "second", "--port", "2", "--data", "--tls", "-x", "--no-solver"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"first", "second", "-x"}; !reflect.DeepEqual(rest, want) {
		t.Errorf("arguments %q, want %q", rest, want)
	}
	// Given twice, the last one counts; a switch takes no value; an option takes the next
	// argument as its value whatever it looks like.
	want := map[string]string{"port": "2", "demo": "true", "data": "--tls", "no-solver": "true"}
	if !reflect.DeepEqual(f.values, want) {
		t.Errorf("options %q, want %q", f.values, want)
	}
	if want := []string{"port", "demo", "data", "no-solver"}; !reflect.DeepEqual(f.order, want) {
		t.Errorf("order %q, want %q", f.order, want)
	}
	if n, err := f.integer("port", 7); n != 2 || err != nil {
		t.Errorf("integer(port) = %d, %v", n, err)
	}
	if n, err := f.integer("nodes", 7); n != 7 || err != nil {
		t.Errorf("integer of an option that was not given = %d, %v", n, err)
	}
	for _, text := range []string{"+12", "-12", "0012"} {
		g, _, _ := parseFlags([]string{"--n", text})
		if n, err := g.integer("n", 0); err != nil || (n != 12 && n != -12) {
			t.Errorf("integer(%q) = %d, %v", text, n, err)
		}
	}
	// Whole numbers are those of a Java int.
	for _, text := range []string{"2147483648", "-2147483649", "1_000", "0x10", " 1", "1 ", ""} {
		g, _, _ := parseFlags([]string{"--n", text})
		if n, err := g.integer("n", 0); err == nil {
			t.Errorf("integer(%q) = %d, want it refused", text, n)
		}
	}
	if err := f.known("port", "demo", "data", "no-solver"); err != nil {
		t.Errorf("known: %v", err)
	}
	if _, _, err := parseFlags([]string{"--help", "--insecure-no-auth", "--tls", "--demo", "--no-solver"}); err != nil {
		t.Errorf("the switches need no value: %v", err)
	}
}

func TestScenarioCountsAreReadAsInTheJavaVersion(t *testing.T) {
	for text, want := range map[string][]int{
		"1,16,64":    {1, 16, 64},
		" 1 , 8 ":    {1, 8},
		"7":          {7},
		"1,8,":       {1, 8}, // String.split left out empty parts at the end
		"1,8,,":      {1, 8},
		"+4,-2":      {4, -2},
		"1,\t16\r\n": {1, 16},
	} {
		got, err := scenarioCounts(text)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("scenarioCounts(%q) = %v, %v; want %v", text, got, err, want)
		}
	}
	for _, text := range []string{"", ",1", "1,,8", "a", "1;8", "1.0", "99999999999"} {
		if got, err := scenarioCounts(text); err == nil {
			t.Errorf("scenarioCounts(%q) = %v, want it refused", text, got)
		}
	}
}

// No panic reaches the user: one line and status 1.
func TestAPanicBecomesOneLineAndStatusOne(t *testing.T) {
	var empty map[string]int
	for _, f := range []func() int{
		func() int { panic("it broke\n  goroutine 1 [running]:\n\tmain.main()") },
		func() int { panic(errors.New("an error\r\nwith two lines")) },
		func() int { empty["x"] = 1; return 0 },
		func() int { var p *program; return p.run([]string{"version"}) },
	} {
		var errs bytes.Buffer
		code := guarded(&errs, f)
		said := errs.String()
		if code != 1 || !strings.HasPrefix(said, "plantflow: internal error: ") || strings.Count(said, "\n") != 1 || !strings.HasSuffix(said, "\n") || strings.ContainsAny(said, "\r\t") {
			t.Errorf("status %d, said %q; want status 1 and one line", code, said)
		}
	}
	var errs bytes.Buffer
	if code := guarded(&errs, func() int { return 7 }); code != 7 || errs.Len() != 0 {
		t.Errorf("without a panic: status %d, said %q", code, errs.String())
	}
}

func TestErrorsAreSaidInTheWordsOfTheCommandLine(t *testing.T) {
	_, notThere := os.ReadFile(filepath.Join(t.TempDir(), "nothing"))
	if got := describe(notThere); !strings.HasPrefix(got, "no such file: ") || !strings.HasSuffix(got, "nothing") {
		t.Errorf("a missing file is described as %q", got)
	}
	denied := &fs.PathError{Op: "open", Path: "/etc/secret", Err: fs.ErrPermission}
	if got := describe(denied); got != "access denied: /etc/secret" {
		t.Errorf("a file that may not be read is described as %q", got)
	}
	if got := describe(errors.New("something else")); got != "something else" {
		t.Errorf("another error is described as %q", got)
	}
	// A refusal of the engine is said with its code, and ends the program with status 1.
	var out, errs bytes.Buffer
	p := &program{stdout: &out, stderr: &errs}
	if code := p.report(0, engine.BadRequest("UNKNOWN_ZONE", "no zone 'x'")); code != 1 || errs.String() != "plantflow: UNKNOWN_ZONE: no zone 'x'\n" {
		t.Errorf("status %d, said %q", code, errs.String())
	}
	errs.Reset()
	if code := p.report(0, usagef("wrong %s", "thing")); code != 2 || errs.String() != "plantflow: wrong thing\n" {
		t.Errorf("status %d, said %q", code, errs.String())
	}
	errs.Reset()
	if code := p.report(0, notThere); code != 1 || !strings.HasPrefix(errs.String(), "plantflow: no such file: ") {
		t.Errorf("status %d, said %q", code, errs.String())
	}
	if code := p.report(3, nil); code != 3 {
		t.Errorf("without an error the status is %d, want the one of the command", code)
	}
}
