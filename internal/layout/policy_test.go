package layout_test

import (
	"testing"

	"github.com/snclabs/plant-flow/internal/layout"
)

func TestPoliciesKeepTheNamesAndTheOrderOfTheJavaEnum(t *testing.T) {
	want := []struct {
		policy layout.Policy
		name   string
		label  string
	}{
		{layout.Insertion, "INSERTION", "insertion"},
		{layout.Random, "RANDOM", "random"},
		{layout.DFS, "DFS", "dfs"},
		{layout.BFS, "BFS", "bfs"},
		{layout.RCM, "RCM", "rcm"},
		{layout.ZoneBlocks, "ZONE_BLOCKS", "zone_blocks"},
		{layout.AccessWeighted, "ACCESS_WEIGHTED", "access_weighted"},
	}
	all := layout.Policies()
	if len(all) != len(want) {
		t.Fatalf("%d policies", len(all))
	}
	for i, w := range want {
		if all[i] != w.policy || int(w.policy) != i {
			t.Fatalf("policy %d is %v", i, all[i])
		}
		if w.policy.String() != w.name || w.policy.Label() != w.label {
			t.Fatalf("policy %d is called %s and %s", i, w.policy.String(), w.policy.Label())
		}
		for _, text := range []string{w.label, w.name, " " + w.label + "\t"} {
			if p, err := layout.ParsePolicy(text); err != nil || p != w.policy {
				t.Fatalf("%q: %v, %v", text, p, err)
			}
		}
		if p, err := layout.ParseOptionalPolicy(&w.label); err != nil || p != w.policy {
			t.Fatalf("%q: %v, %v", w.label, p, err)
		}
	}
	// Changing the returned slice does not change the next one.
	all[0] = layout.RCM
	if layout.Policies()[0] != layout.Insertion {
		t.Fatal("the list of policies is shared")
	}
	if s := layout.Policy(99).Label(); s != "policy(99)" {
		t.Fatalf("label of an unknown policy: %s", s)
	}
}

// What the Java version made of each text, taken from a run of it.
func TestPolicyNamesAreParsedAsTheJavaVersionDid(t *testing.T) {
	for _, c := range []struct {
		text string
		want layout.Policy
		err  string
	}{
		{"dfs", layout.DFS, ""},
		{" DFS ", layout.DFS, ""},
		{"\tRcm\n", layout.RCM, ""},
		{"zone_blocks", layout.ZoneBlocks, ""},
		{"Zone-Blocks", 0, "unknown layout policy 'Zone-Blocks'"},
		{"", 0, "unknown layout policy ''"},
		{" ", 0, "unknown layout policy ' '"},
		// Java upper-cased with the full Unicode mapping: the long s is an S, the sharp s is
		// SS and the dotless i is an I.
		{"dfſ", layout.DFS, ""},
		{"acceß_weighted", layout.AccessWeighted, ""},
		{"ınsertıon", layout.Insertion, ""},
		{"ACCESS_WEIGHTED", layout.AccessWeighted, ""},
		// A no-break space is not cut off; a control character is.
		{"bfs ", 0, "unknown layout policy 'bfs '"},
		{"random\x00", layout.Random, ""},
		{"İnsertion", 0, "unknown layout policy 'İnsertion'"},
		{"ﬁ", 0, "unknown layout policy 'ﬁ'"},
	} {
		p, err := layout.ParsePolicy(c.text)
		if c.err == "" {
			if err != nil || p != c.want {
				t.Errorf("%q: %v, %v; want %v", c.text, p, err, c.want)
			}
		} else if err == nil || err.Error() != c.err {
			t.Errorf("%q: %v, %v; want the error %q", c.text, p, err, c.err)
		}
	}
	if _, err := layout.ParseOptionalPolicy(nil); err != layout.ErrPolicyMissing {
		t.Errorf("no name: %v", err)
	}
}
