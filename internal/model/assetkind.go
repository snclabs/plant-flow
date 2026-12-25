package model

import "strings"

// AssetKind says what an asset is in the network model.
type AssetKind uint8

const (
	// Supply is a supply or return header held at a fixed head.
	Supply AssetKind = iota
	// Junction is a branch point without demand of its own.
	Junction
	// Equipment draws cooling water.
	Equipment
)

var kindLabels = [...]string{"supply", "junction", "equipment"}

// Label returns the lower-case name used in operations, checkpoints and the API.
func (k AssetKind) Label() string {
	if int(k) < len(kindLabels) {
		return kindLabels[k]
	}
	return "unknown"
}

// String returns the upper-case name of the kind, such as SUPPLY.
func (k AssetKind) String() string {
	return strings.ToUpper(k.Label())
}

// ParseAssetKind reads a kind from its label, in any letter case. An empty label and an unknown
// one are refused with the code BAD_KIND.
func ParseAssetKind(s string) (AssetKind, error) {
	if s == "" {
		return 0, newError("BAD_KIND", "asset kind is missing")
	}
	switch strings.ToLower(s) {
	case "supply":
		return Supply, nil
	case "junction":
		return Junction, nil
	case "equipment":
		return Equipment, nil
	}
	return 0, newError("BAD_KIND", "unknown asset kind '"+s+"'")
}
