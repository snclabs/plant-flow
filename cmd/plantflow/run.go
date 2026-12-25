package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/snclabs/plant-flow/internal/engine"
)

// usage is the text of plantflow --help.
const usage = `plantflow - a database for the connection networks of a plant

Usage:
  plantflow serve [--data DIR] [--bind ADDR] [--port N] (--tokens FILE | --insecure-no-auth)
                  [--policy NAME] [--block-nodes N] [--retention N] [--demo]
                  [--tls-cert FILE --tls-key FILE]
  plantflow demo                       run the design document's statements on a small model
  plantflow query --addr HOST:PORT [--token-file FILE] [--params-file FILE | --params JSON]
                  [--tls [--ca-file FILE]]
                  "STATEMENTS"         the token may also come from PLANTFLOW_TOKEN
  plantflow bench [--shape tree|ring|mesh] [--nodes N] [--zones N] [--zoning aligned|cross]
                  [--hotspot F] [--queries N] [--rounds N] [--block-nodes N] [--seed N]
                  [--scenarios 1,16,64] [--no-solver] [--solver-seconds N]
                  [--markdown FILE] [--json FILE]
  plantflow version

Layout policies: insertion, random, dfs, bfs, rcm, zone_blocks, access_weighted.
`

// The exit statuses of the program.
const (
	exitOK      = 0
	exitFailure = 1 // the command was understood and could not be carried out
	exitUsage   = 2 // the command line was wrong
)

// usageError is a mistake on the command line: it ends the program with status 2. (In the
// Java version this was an IllegalArgumentException.)
type usageError struct {
	message string
}

func (e *usageError) Error() string {
	return e.message
}

func usagef(format string, args ...any) error {
	return &usageError{message: fmt.Sprintf(format, args...)}
}

// program is one run of the command line: where it writes, and what it takes from the process
// around it. Tests put their own in.
type program struct {
	stdout, stderr io.Writer
	// env returns the value of an environment variable, "" when it is not set.
	env func(string) string
	// signals returns a channel that receives the request to stop (SIGINT or SIGTERM), and a
	// function that ends the delivery.
	signals func() (<-chan os.Signal, func())
	// now returns the time in milliseconds since the epoch.
	now func() int64
}

// run runs the command line args (without the program name) and returns the exit status:
// 0 when the command did what it was asked, 1 when it could not, 2 for a mistake on the
// command line. An interrupted command does not return: the process ends by the signal, which
// a shell reports as 130; only serve takes the signal as the request to stop, and returns 0.
func run(args []string, stdout, stderr io.Writer, env func(string) string) int {
	p := &program{stdout: stdout, stderr: stderr, env: env, signals: stopSignals, now: func() int64 { return time.Now().UnixMilli() }}
	return p.run(args)
}

// stopSignals delivers SIGINT and SIGTERM. (On Windows that is Ctrl+C and Ctrl+Break.)
func stopSignals() (<-chan os.Signal, func()) {
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt, syscall.SIGTERM)
	return c, func() { signal.Stop(c) }
}

// guarded runs f and returns its exit status. A panic does not reach the user: it is reported
// in one line and the status is 1.
func guarded(stderr io.Writer, f func() int) (code int) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintln(stderr, "plantflow: internal error: "+oneLine(fmt.Sprint(r)))
			code = exitFailure
		}
	}()
	return f()
}

// oneLine returns s with every line break and tab replaced by a space.
func oneLine(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == '\r' || r == '\t' }), " ")
}

func (p *program) run(args []string) int {
	return p.report(p.dispatch(args))
}

// report returns the exit status of a command: its own when it ended without an error,
// otherwise 2 for a mistake on the command line and 1 for anything else, after saying on the
// error stream what was wrong.
func (p *program) report(code int, err error) int {
	var mistake *usageError
	var refused *engine.Error
	switch {
	case err == nil:
		return code
	case errors.As(err, &mistake):
		fmt.Fprintln(p.stderr, "plantflow: "+mistake.message)
		return exitUsage
	case errors.As(err, &refused):
		fmt.Fprintln(p.stderr, "plantflow: "+refused.Code+": "+refused.Message)
		return exitFailure
	default:
		fmt.Fprintln(p.stderr, "plantflow: "+describe(err))
		return exitFailure
	}
}

// describe returns the text of an error for the user. A file that is not there, or that may
// not be read, is named as such instead of in the words of the operating system.
func describe(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		switch {
		case errors.Is(pe.Err, fs.ErrNotExist):
			return "no such file: " + pe.Path
		case errors.Is(pe.Err, fs.ErrPermission):
			return "access denied: " + pe.Path
		}
	}
	return err.Error()
}

// dispatch runs one command. It returns the exit status of a command that said everything
// itself, or the error that run reports.
func (p *program) dispatch(args []string) (int, error) {
	if len(args) == 0 {
		fmt.Fprint(p.stdout, usage)
		return exitUsage, nil
	}
	if args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(p.stdout, usage)
		return exitOK, nil
	}
	f, rest, err := parseFlags(args[1:])
	if err != nil {
		return 0, err
	}
	if f.has("help") {
		fmt.Fprint(p.stdout, usage)
		return exitOK, nil
	}
	if len(rest) > 0 && args[0] != "query" {
		// An argument that no command takes is a mistake, not something to ignore.
		return 0, usagef("unexpected argument '%s' (see plantflow --help)", rest[0])
	}
	switch args[0] {
	case "version":
		if err := f.known(); err != nil {
			return 0, err
		}
		fmt.Fprintln(p.stdout, "plantflow "+version)
		return exitOK, nil
	case "demo":
		if err := f.known(); err != nil {
			return 0, err
		}
		return p.demo()
	case "serve":
		return p.serve(f)
	case "query":
		return p.query(f, rest)
	case "bench":
		return p.bench(f)
	default:
		return 0, usagef("unknown command '%s' (see plantflow --help)", args[0])
	}
}

// flags holds the options of a command line: --name value, or --name alone for a switch.
type flags struct {
	values map[string]string
	// order lists the names in the order they were given, each once.
	order []string
}

// switches are the options that take no value.
var switches = []string{"demo", "insecure-no-auth", "no-solver", "help", "tls"}

// parseFlags reads the options and returns them with the arguments that are not options.
// An option given twice counts as given the last time.
func parseFlags(args []string) (flags, []string, error) {
	f := flags{values: map[string]string{}}
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "--") {
			rest = append(rest, a)
			continue
		}
		key := a[2:]
		value := "true"
		if !slices.Contains(switches, key) {
			if i+1 >= len(args) {
				return flags{}, nil, usagef("option --%s needs a value", key)
			}
			i++
			value = args[i]
		}
		if _, given := f.values[key]; !given {
			f.order = append(f.order, key)
		}
		f.values[key] = value
	}
	return f, rest, nil
}

func (f flags) has(key string) bool {
	_, ok := f.values[key]
	return ok
}

// get returns the value of an option, "" when it was not given.
func (f flags) get(key string) string {
	return f.values[key]
}

// known refuses the first option that is not one of names.
func (f flags) known(names ...string) error {
	for _, k := range f.order {
		if !slices.Contains(names, k) {
			return usagef("unknown option --%s", k)
		}
	}
	return nil
}

// integer returns the value of an option that takes a whole number, def when it was not
// given. The number must fit 32 bits, as in the Java version.
func (f flags) integer(key string, def int) (int, error) {
	v, ok := f.values[key]
	if !ok {
		return def, nil
	}
	n, err := strconv.ParseInt(v, 10, 32)
	if err != nil {
		return 0, usagef("option --%s needs a whole number", key)
	}
	return int(n), nil
}
