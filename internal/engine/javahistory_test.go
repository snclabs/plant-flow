package engine_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/layout"
	"github.com/snclabs/plant-flow/internal/model"
)

// testdata/java/histories.txt holds random histories (readings of every kind, connection
// changes, layout switches, checkpoints and restarts) together with what the Java engine
// answered at every step: the outcome of every event, the versions, the watermark, and at
// some steps a hash of everything the database held. The test runs the same steps through
// this package and expects the same answers.
//
// The file was written by a small driver around the Java engine of version 0.1.x, which is no
// longer part of the repository. It is a list of steps. A step is one line, followed by its
// arguments (one line each, where the first line gives their number) and by one line that
// starts with "= " and holds the answer of the Java engine:
//
//	round blockNodes policy maxDedupeIds       a new, empty database in a new directory
//	now millis                                 the clock is set
//	topo n, then n operations as JSON          = changed|unchanged T V  or  = error CODE
//	ingest n, then n events                    = outcomes V watermark
//	    an event is: id asset field time value unit quality, with ~ for "not given"
//	switch policy                              = published true|false
//	checkpoint                                 = ok
//	restart blockNodes policy                  = ok
//	dump                                       = the SHA-256 of what the database holds
//
// This is not the port of the Java tests that use the oracle (those come with the test kit):
// here the reference is the Java engine itself.

// historyDump is Hist.dump: what the database holds by stable ids, and its counters.
func historyDump(db *engine.DB) string {
	s := db.Current()
	text := javaDump(db)
	// Hist.dump has the policy after the first three lines of Gen.dump, and the versions and
	// the counters at the end.
	head := strings.SplitAfterN(text, "\n", 4)
	var b strings.Builder
	b.WriteString(head[0] + head[1] + head[2])
	fmt.Fprintf(&b, "policy %s tree=%v\n", s.Layout.Policy.Label(), s.Layout.Tree != nil)
	b.WriteString(head[3])
	for _, v := range db.Versions() {
		fmt.Fprintf(&b, "version %v %v %v\n", v["snapshot"], v["topology"], v["committedAt"])
	}
	stats := db.Describe()["stats"].(map[string]any)
	for _, k := range []string{"dataCommits", "topologyCommits", "layoutSwitches", "eventsApplied", "eventsCorrection", "eventsSuperseded", "eventsDuplicate", "eventsRejected", "incrementalVerified", "incrementalMismatch", "dedupeEvicted"} {
		fmt.Fprintf(&b, "stat %s %v\n", k, stats[k])
	}
	return b.String()
}

func TestRandomHistoriesGiveWhatTheJavaVersionGave(t *testing.T) {
	lines := strings.Split(strings.TrimRight(string(readFile(t, filepath.Join("testdata", "java", "histories.txt"))), "\n"), "\n")
	now := int64(0)
	var db *engine.DB
	var dir string
	var maxDedupeIds int
	config := func(blockNodes, policy string) *engine.Config {
		c := engine.NewConfig()
		c.Dir = dir
		c.SyncWal = false
		c.VerifyEvery = 1
		c.Retention = 5
		c.AllowedLatenessMillis = 30_000
		c.DedupeHorizonMillis = 300_000
		c.MaxFutureMillis = 60_000
		c.MaxDedupeIds = maxDedupeIds
		c.MaxCorrections = 12
		c.Clock = func() int64 { return now }
		var err error
		if c.BlockNodes, err = strconv.Atoi(blockNodes); err != nil {
			t.Fatal(err)
		}
		if c.Policy, err = layout.ParsePolicy(policy); err != nil {
			t.Fatal(err)
		}
		return c
	}
	steps := map[string]int{}
	for i := 0; i < len(lines); i++ {
		at := i + 1
		step := strings.Fields(lines[i])
		steps[step[0]]++
		// take returns the next n lines, the arguments of the step.
		take := func() []string {
			n, err := strconv.Atoi(step[1])
			if err != nil {
				t.Fatalf("line %d: %v", at, err)
			}
			args := lines[i+1 : i+1+n]
			i += n
			return args
		}
		// answer compares what this package answered with the next line.
		answer := func(got string) {
			t.Helper()
			i++
			if lines[i] != "= "+got {
				t.Fatalf("line %d (%s): the Java version answered\n%s\nthis one\n= %s", at, lines[at-1], lines[i], got)
			}
		}
		switch step[0] {
		case "round":
			if db != nil {
				closeDB(t, db)
			}
			dir = filepath.Join(t.TempDir(), "round")
			var err error
			if maxDedupeIds, err = strconv.Atoi(step[3]); err != nil {
				t.Fatal(err)
			}
			db = open(t, config(step[1], step[2]))
		case "now":
			var err error
			if now, err = strconv.ParseInt(step[1], 10, 64); err != nil {
				t.Fatal(err)
			}
		case "topo":
			var ops []model.Op
			for _, arg := range take() {
				op, err := model.OpFromJSON([]byte(arg))
				if err != nil {
					t.Fatalf("line %d: %v", at, err)
				}
				ops = append(ops, op)
			}
			rep, err := db.ApplyTopology(ops)
			var refused *model.Error
			switch {
			case errors.As(err, &refused):
				answer("error " + refused.Code)
			case err != nil:
				t.Fatalf("line %d: %v", at, err)
			default:
				word := "unchanged "
				if rep["changed"] == true {
					word = "changed "
				}
				answer(word + db.Current().Token.Topology() + " " + db.Current().Token.Snapshot())
			}
		case "ingest":
			var events []engine.SensorEvent
			for _, arg := range take() {
				f := strings.Split(arg, " ")
				if len(f) != 7 {
					t.Fatalf("line %d: %q", at, arg)
				}
				e := engine.SensorEvent{EventID: f[0], AssetID: f[1], Field: f[2]}
				var err error
				if e.EventTimeMillis, err = strconv.ParseInt(f[3], 10, 64); err != nil {
					t.Fatal(err)
				}
				if f[4] != "~" {
					v, err := strconv.ParseFloat(f[4], 64)
					if err != nil {
						t.Fatal(err)
					}
					e.Value = &v
				}
				if f[5] != "~" {
					e.Unit = f[5]
				}
				if f[6] != "~" {
					e.Quality = &f[6]
				}
				events = append(events, e)
			}
			rep, err := db.Ingest(events)
			if err != nil {
				t.Fatalf("line %d: %v", at, err)
			}
			answer(strings.Join(rep.Outcomes, ",") + " " + rep.Token.Snapshot() + " " + strconv.FormatInt(rep.WatermarkMillis, 10))
		case "switch":
			policy, err := layout.ParsePolicy(step[1])
			if err != nil {
				t.Fatal(err)
			}
			rep, err := db.SwitchLayout(policy)
			if err != nil {
				t.Fatalf("line %d: %v", at, err)
			}
			answer(fmt.Sprint("published ", rep["published"]))
		case "checkpoint":
			mustCheckpoint(t, db)
			answer("ok")
		case "restart":
			closeDB(t, db)
			db = open(t, config(step[1], step[2]))
			answer("ok")
		case "dump":
			if err := consistent(db.Current()); err != nil {
				t.Fatalf("line %d: %v", at, err)
			}
			text := historyDump(db)
			sum := sha256.Sum256([]byte(text))
			i++
			if lines[i] != "= "+hex.EncodeToString(sum[:]) {
				t.Fatalf("line %d: the database does not hold what the Java version held there; it holds\n%s", at, text)
			}
		default:
			t.Fatalf("line %d: %q", at, lines[i])
		}
	}
	// The file must hold what it is meant to test.
	for _, word := range []string{"round", "topo", "ingest", "switch", "checkpoint", "restart", "dump"} {
		isTrue(t, steps[word] >= 5, "only ", steps[word], " steps of the kind ", word)
	}
}
