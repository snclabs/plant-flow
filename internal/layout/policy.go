// Package layout assigns physical indices to the assets of a topology. It holds the layout
// policies (Policy), the orderings they stand for (Order and the ...Order functions), the
// immutable memory layout built from an ordering (Layout) and the relocation score of a layout
// (Evaluate and the functions it is made of).
package layout

import (
	"errors"
	"strconv"
	"strings"
)

// Policy says how physical indices are assigned to assets. The numeric values are the ordinals
// of the Java enum.
type Policy uint8

const (
	// Insertion is the order assets were added in.
	Insertion Policy = iota
	// Random is a seeded shuffle: the baseline with no locality (A0).
	Random
	// DFS is the depth-first preorder from each component's root (A1). Subtrees are contiguous.
	DFS
	// BFS is the breadth-first order from each component's root.
	BFS
	// RCM is reverse Cuthill-McKee (A2).
	RCM
	// ZoneBlocks puts the assets of one zone next to each other, depth-first inside a zone (A3).
	ZoneBlocks
	// AccessWeighted orders the zones by how often they were queried, hottest first (A3).
	AccessWeighted
)

// policyNames holds the upper-case names of the policies, as the Java enum constants were
// written, in ordinal order.
var policyNames = [...]string{"INSERTION", "RANDOM", "DFS", "BFS", "RCM", "ZONE_BLOCKS", "ACCESS_WEIGHTED"}

// policyLabels holds the lower-case names, in ordinal order.
var policyLabels = [...]string{"insertion", "random", "dfs", "bfs", "rcm", "zone_blocks", "access_weighted"}

// ErrPolicyMissing is the error for a policy name that was not given at all (null in Java).
var ErrPolicyMissing = errors.New("layout policy is missing")

// Policies returns all policies in ordinal order. The caller owns the returned slice.
func Policies() []Policy {
	return []Policy{Insertion, Random, DFS, BFS, RCM, ZoneBlocks, AccessWeighted}
}

// Label returns the lower-case name of the policy ("insertion", "random", "dfs", "bfs", "rcm",
// "zone_blocks", "access_weighted"). It is the name used in configuration and in the API.
func (p Policy) Label() string {
	if int(p) < len(policyLabels) {
		return policyLabels[p]
	}
	return "policy(" + strconv.Itoa(int(p)) + ")"
}

// String returns the upper-case name of the policy, as the Java enum constant was written
// ("INSERTION", "RANDOM", "DFS", "BFS", "RCM", "ZONE_BLOCKS", "ACCESS_WEIGHTED").
func (p Policy) String() string {
	if int(p) < len(policyNames) {
		return policyNames[p]
	}
	return "Policy(" + strconv.Itoa(int(p)) + ")"
}

// ParsePolicy parses a policy name. Characters up to the space character are cut from both
// ends and the case of letters does not matter. Any other text, including the empty string, is
// refused with the error "unknown layout policy '...'", which quotes s as it was given.
//
// The Java function also took null and refused it as missing. A Go string cannot be null: use
// ParseOptionalPolicy where the name may be absent.
func ParsePolicy(s string) (Policy, error) {
	name := strings.TrimFunc(s, func(r rune) bool { return r <= ' ' })
	// Java upper-cased the name with the full Unicode mapping before it looked it up. For the
	// names of the policies that differs from the mapping of strings.ToUpper in one character
	// only: the sharp s becomes "SS" (so that it can stand for the middle of ACCESS_WEIGHTED).
	// The few other characters that grow into ASCII letters give "FF", "FI", "FL" or "ST",
	// which no name contains.
	name = strings.ToUpper(strings.ReplaceAll(name, "ß", "SS"))
	for i, known := range policyNames {
		if name == known {
			return Policy(i), nil
		}
	}
	return 0, errors.New("unknown layout policy '" + s + "'")
}

// ParseOptionalPolicy is ParsePolicy for a name that may be absent: nil is refused with
// ErrPolicyMissing ("layout policy is missing"), as null was in Java. Any other input is parsed
// by ParsePolicy.
func ParseOptionalPolicy(s *string) (Policy, error) {
	if s == nil {
		return 0, ErrPolicyMissing
	}
	return ParsePolicy(*s)
}
