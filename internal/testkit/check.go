package testkit

import (
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"os"
	"slices"
	"strconv"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
)

// Config returns the settings most tests start from: small blocks, no sync of the log, and
// every commit checked against a full recomputation.
func Config() *engine.Config {
	c := engine.NewConfig()
	c.BlockNodes = 8
	c.SyncWal = false
	c.VerifyEvery = 1
	return c
}

// WritePrivate writes a file that only its owner may read, as a tokens file must be, and
// returns its path.
func WritePrivate(t testing.TB, file, content string) string {
	t.Helper()
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	// WriteFile leaves the mode of a file that existed before.
	if err := os.Chmod(file, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// Open opens a database, which must succeed, and closes it when the test ends unless the test
// did so itself.
func Open(t testing.TB, c *engine.Config) *engine.DB {
	t.Helper()
	db, err := engine.Open(c)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// Code returns the code of a refusal of the engine. The test fails when err is nil or anything
// else.
func Code(t testing.TB, err error) string {
	t.Helper()
	var refusal *engine.Error
	if !errors.As(err, &refusal) {
		t.Fatalf("want a refusal of the engine (*engine.Error), got %v", err)
	}
	return refusal.Code
}

// answer returns the result of a query, which must not have been refused.
func answer(t testing.TB, what string) func(*engine.QueryResult, error) *engine.QueryResult {
	return func(r *engine.QueryResult, err error) *engine.QueryResult {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: refused: %v", what, err)
		}
		return r
	}
}

// refusal returns the code with which a query was refused; it must have been.
func refusal(t testing.TB, what string) func(*engine.QueryResult, error) string {
	return func(r *engine.QueryResult, err error) string {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: answered, not refused: %v", what, r.ToMap())
		}
		return Code(t, err)
	}
}

func same[T comparable](t testing.TB, want, got T, what string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
}

func quality(agg Agg) string {
	if agg.Members == 0 || agg.Usable == 0 {
		return "empty"
	}
	if agg.Usable < agg.Members {
		return "partial"
	}
	if agg.Unclean > 0 {
		return "uncertain"
	}
	return "complete"
}

// Sum fails the test when the result of a demand sum (of a zone, a subtree, or a zone of a
// scenario) is not the sum the oracle gives: value, quality, the counts of the detail, status
// and unit.
func Sum(t testing.TB, r *engine.QueryResult, want Agg, what string) {
	t.Helper()
	q := quality(want)
	same(t, q, r.Str("quality"), what+": quality")
	if q == "empty" {
		if !r.Has("value") || r.Get("value") != nil {
			t.Fatalf("%s: an empty sum must have no value, got %v", what, r.Get("value"))
		}
	} else {
		same(t, any(float64(want.Sum)/1000.0), r.Get("value"), what+": value")
	}
	d := r.Detail()
	if d == nil {
		t.Fatalf("%s: the result has no detail", what)
	}
	same(t, any(int(want.Members)), d.Get("members"), what+": members")
	same(t, any(int(want.Usable)), d.Get("usable"), what+": usable")
	same(t, any(int(want.Members-want.Usable)), d.Get("missing"), what+": missing")
	same(t, any(int(want.Unclean)), d.Get("uncertain"), what+": uncertain")
	same(t, "valid", r.Str("status"), what+": status")
	same(t, "L/min", r.Str("unit"), what+": unit")
}

// Verify compares the latest state of a database with the oracle: the versions, the size of
// the network, every zone sum, whether the network is a verified tree, and for a sample of
// random assets every kind of query (traces in each direction, connectivity, subtree sums),
// then a trace from a random zone. r chooses the samples.
func Verify(t testing.TB, db *engine.DB, o *Oracle, r *rand.Rand, samples int) {
	t.Helper()
	q := db.Queries()
	same(t, "T"+strconv.FormatInt(o.TopologyVersion, 10), db.Current().Token.Topology(), "topology version")
	same(t, "V"+strconv.FormatInt(o.DataVersion, 10), db.Current().Token.Snapshot(), "data version")
	same(t, o.Assets.Len(), db.Current().Layout.N, "assets")
	same(t, o.Links.Len(), db.Current().Layout.M, "links")
	zoneSet := map[string]bool{}
	for _, a := range o.Assets.Values() {
		if a.Zone != "" {
			zoneSet[a.Zone] = true
		}
	}
	zones := sortedKeys(zoneSet)
	for _, z := range zones {
		res := answer(t, "zone "+z)(q.AggZone(z, "cooling_demand", nil))
		Sum(t, res, o.ZoneDemand(z, nil), "zone "+z)
		same(t, false, res.Stale(), "zone "+z+": stale")
		same(t, "observed", res.Str("inputs"), "zone "+z+": inputs")
		count := answer(t, "asset count of "+z)(q.AggZone(z, "asset_count", nil))
		same(t, any(int(o.ZoneDemand(z, nil).Members)), count.Get("value"), "asset count of "+z)
	}
	same(t, "UNKNOWN_ZONE", refusal(t, "a zone that does not exist")(q.AggZone("no-such-zone", "cooling_demand", nil)), "a zone that does not exist")
	ids := o.Assets.IDs()
	tree := o.IsVerifiedTree()
	same(t, tree, db.Current().Layout.Tree != nil, "verified tree")
	for k := 0; k < samples && len(ids) > 0; k++ {
		a := ids[r.Intn(len(ids))]
		b := ids[r.Intn(len(ids))]
		for _, dir := range []string{"any", "downstream", "upstream"} {
			what := "trace " + a + " " + dir
			want := o.Reach([]string{a}, dir, nil)
			Trace(t, answer(t, what)(q.Trace(a, "asset", dir, nil)), o, want, what)
		}
		undirected := o.Copy()
		for _, l := range undirected.Links.Values() {
			l.Directed = false
		}
		what := "connected " + a + " " + b
		joined := slices.Contains(undirected.Reach([]string{a}, "any", nil), b)
		same(t, any(joined), answer(t, what)(q.Connected(a, b, nil)).Get("value"), what)
		if tree {
			Sum(t, answer(t, "subtree "+a)(q.SubtreeSum(a, nil)), o.Subtree(a), "subtree "+a)
		} else {
			same(t, "NOT_A_TREE", refusal(t, "subtree "+a)(q.SubtreeSum(a, nil)), "subtree "+a)
		}
	}
	if len(zones) > 0 {
		z := zones[r.Intn(len(zones))]
		var starts []string
		for _, a := range o.Assets.Values() {
			if a.Zone == z {
				starts = append(starts, a.ID)
			}
		}
		what := "trace zone " + z
		Trace(t, answer(t, what)(q.Trace(z, "zone", "any", nil)), o, o.Reach(starts, "any", nil), what)
	}
}

// Trace fails the test when the result of a trace is not what the oracle gives: want holds the
// ids the trace must have reached, sorted, and o the assets they are looked up in.
func Trace(t testing.TB, tr *engine.QueryResult, o *Oracle, want []string, what string) {
	t.Helper()
	same(t, any(len(want)), tr.Get("value"), what+": reached")
	d := tr.Detail()
	if d == nil {
		t.Fatalf("%s: the result has no detail", what)
	}
	supplies := []string{}
	zones := map[string]int{}
	for _, id := range want {
		a := o.Assets.Get(id)
		if a.Kind == "supply" {
			supplies = append(supplies, id)
		}
		if a.Zone != "" {
			zones[a.Zone]++
		}
	}
	if got, ok := d.Get("supplies").([]string); !ok || !slices.Equal(got, supplies) {
		t.Fatalf("%s: supplies: got %v, want %v", what, d.Get("supplies"), supplies)
	}
	same(t, any(len(supplies) > 0), d.Get("connectedToSupply"), what+": connectedToSupply")
	if got, ok := d.Get("zones").(map[string]int); !ok || !maps.Equal(got, zones) {
		t.Fatalf("%s: zones: got %v, want %v", what, d.Get("zones"), zones)
	}
	listed := want
	if len(listed) > 100 {
		listed = listed[:100]
	}
	if got, ok := d.Get("assets").([]string); !ok || !slices.Equal(got, listed) {
		t.Fatalf("%s: assets: got %v, want %v", what, d.Get("assets"), listed)
	}
	same(t, any(len(want) > 100), d.Get("truncated"), what+": truncated")
	same(t, "model_connectivity_only", tr.Str("guarantee"), what+": guarantee")
}

// Context returns t with a text put in front of every failure message, so that a helper such
// as Verify says in which step of a long history it failed.
func Context(t testing.TB, format string, args ...any) testing.TB {
	return &context{TB: t, prefix: fmt.Sprintf(format, args...) + ": "}
}

// context is a testing.TB that names where a failure happened.
type context struct {
	testing.TB
	prefix string
}

func (c *context) Error(args ...any) {
	c.TB.Helper()
	c.TB.Error(c.prefix + fmt.Sprint(args...))
}

func (c *context) Errorf(format string, args ...any) {
	c.TB.Helper()
	c.TB.Error(c.prefix + fmt.Sprintf(format, args...))
}

func (c *context) Fatal(args ...any) {
	c.TB.Helper()
	c.TB.Fatal(c.prefix + fmt.Sprint(args...))
}

func (c *context) Fatalf(format string, args ...any) {
	c.TB.Helper()
	c.TB.Fatal(c.prefix + fmt.Sprintf(format, args...))
}
