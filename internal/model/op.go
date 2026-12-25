package model

import (
	"encoding/json"
	"math"
)

// The names of the operations, as they appear in Op.Op, in the log and in the API.
const (
	OpAddAsset           = "add_asset"
	OpRemoveAsset        = "remove_asset"
	OpAddLink            = "add_link"
	OpRemoveLink         = "remove_link"
	OpSetLinkOpen        = "set_link_open"
	OpSetAssetZone       = "set_asset_zone"
	OpSetSupplyHead      = "set_supply_head"
	OpSetLinkConductance = "set_link_conductance"
)

// Op is one change to the topology. Operations name assets and links by their stable ids only;
// a physical index never appears here, in the log or in the API.
//
// A text field that is not given is the empty string, and a number or flag that is not given is
// nil. The JSON form has the keys below; "op" and "id" are always written, the others only when
// they are given.
type Op struct {
	// Op is the name of the operation, one of the Op... constants.
	Op string `json:"op"`
	// ID is the id of the asset or link the operation is about.
	ID string `json:"id"`
	// Kind is the label of the asset kind, for add_asset.
	Kind string `json:"kind,omitempty"`
	// Zone is the zone name, for add_asset and set_asset_zone; empty for no zone.
	Zone string `json:"zone,omitempty"`
	// Head is the fixed head of a supply in kPa, for add_asset and set_supply_head.
	Head *float64 `json:"head,omitempty"`
	// From is the id of the asset a new link starts at.
	From string `json:"from,omitempty"`
	// To is the id of the asset a new link ends at.
	To string `json:"to,omitempty"`
	// Directed says whether a new link carries flow from From to To only.
	Directed *bool `json:"directed,omitempty"`
	// Open says whether a link is open, for add_link and set_link_open.
	Open *bool `json:"open,omitempty"`
	// Conductance is in (L/min)/kPa, for add_link and set_link_conductance.
	Conductance *float64 `json:"conductance,omitempty"`
}

// AddAsset returns the operation that adds an asset. An empty zone means no zone.
func AddAsset(id string, kind AssetKind, zone string, head float64) Op {
	return Op{Op: OpAddAsset, ID: id, Kind: kind.Label(), Zone: zone, Head: &head}
}

// RemoveAsset returns the operation that removes an asset, which must have no links left.
func RemoveAsset(id string) Op {
	return Op{Op: OpRemoveAsset, ID: id}
}

// AddLink returns the operation that adds a link between two assets.
func AddLink(id, from, to string, directed, open bool, conductance float64) Op {
	return Op{Op: OpAddLink, ID: id, From: from, To: to, Directed: &directed, Open: &open, Conductance: &conductance}
}

// RemoveLink returns the operation that removes a link.
func RemoveLink(id string) Op {
	return Op{Op: OpRemoveLink, ID: id}
}

// SetLinkOpen returns the operation that opens or closes a link.
func SetLinkOpen(id string, open bool) Op {
	return Op{Op: OpSetLinkOpen, ID: id, Open: &open}
}

// SetAssetZone returns the operation that moves an asset to a zone. An empty zone takes it out
// of its zone.
func SetAssetZone(id, zone string) Op {
	return Op{Op: OpSetAssetZone, ID: id, Zone: zone}
}

// SetSupplyHead returns the operation that sets the fixed head of a supply.
func SetSupplyHead(id string, head float64) Op {
	return Op{Op: OpSetSupplyHead, ID: id, Head: &head}
}

// SetLinkConductance returns the operation that sets the conductance of a link.
func SetLinkConductance(id string, conductance float64) Op {
	return Op{Op: OpSetLinkConductance, ID: id, Conductance: &conductance}
}

// MarshalJSON writes the operation in its log and API form. A number that is not finite cannot
// be written as JSON and is left out; no accepted operation has one where it counts.
func (o Op) MarshalJSON() ([]byte, error) {
	type plain Op
	p := plain(o)
	if p.Head != nil && !finite(p.Head) {
		p.Head = nil
	}
	if p.Conductance != nil && !finite(p.Conductance) {
		p.Conductance = nil
	}
	return json.Marshal(p)
}

// UnmarshalJSON reads the operation with OpFromJSON, with the same strictness.
func (o *Op) UnmarshalJSON(raw []byte) error {
	op, err := OpFromJSON(raw)
	if err != nil {
		return err
	}
	*o = op
	return nil
}

// OpFromJSON reads one operation from its JSON form.
//
// A value that is not an object is refused with the code BAD_OP. A known key whose value has the
// wrong JSON type (for example "zone": 5) is refused with the code BAD_JSON, never read as if
// it were absent; a null is the same as an absent key, and unknown keys are ignored. Text that
// is not valid Unicode is not refused here: it is kept as it is, and Topology.Apply refuses it
// where it matters.
func OpFromJSON(raw json.RawMessage) (Op, error) {
	rec, ok, err := readRecord(raw)
	if err != nil {
		return Op{}, err
	}
	if !ok {
		return Op{}, newError("BAD_OP", "a topology operation must be an object")
	}
	var o Op
	if o.Op, err = rec.str("op"); err != nil {
		return Op{}, err
	}
	if o.ID, err = rec.str("id"); err != nil {
		return Op{}, err
	}
	if o.Kind, err = rec.str("kind"); err != nil {
		return Op{}, err
	}
	if o.Zone, err = rec.str("zone"); err != nil {
		return Op{}, err
	}
	if o.Head, err = rec.num("head"); err != nil {
		return Op{}, err
	}
	if o.From, err = rec.str("from"); err != nil {
		return Op{}, err
	}
	if o.To, err = rec.str("to"); err != nil {
		return Op{}, err
	}
	if o.Directed, err = rec.boolean("directed"); err != nil {
		return Op{}, err
	}
	if o.Open, err = rec.boolean("open"); err != nil {
		return Op{}, err
	}
	if o.Conductance, err = rec.num("conductance"); err != nil {
		return Op{}, err
	}
	return o, nil
}

// finite reports whether d is given and is neither NaN nor infinite.
func finite(d *float64) bool {
	return d != nil && !math.IsNaN(*d) && !math.IsInf(*d, 0)
}
