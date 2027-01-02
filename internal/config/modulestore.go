package config

import (
	"cmp"

	"github.com/crewlet/crewlet/internal/module/registry"
)

// NodeModules is where this node looks for modules nobody installed yet. What a
// company installed is in its own document ([Company.Modules]).
type NodeModules struct {
	Store string `yaml:"store,omitempty" json:"store,omitempty" js:"maxlen=512" desc:"Container registry address of the store, the signed list of modules the Integrations page offers. Empty = ghcr.io/crewlet/hublet/store. Name your own copy, with every tag of that repository, for a node with no route to it, or none to offer none: modules are then added by address or as files. An installed module never needs the store."`
}

const (
	// DefaultModuleStore is the project's own list.
	DefaultModuleStore = "ghcr.io/crewlet/hublet/store"

	// NoModuleStore is the value that switches the list off.
	NoModuleStore = "none"
)

// IsZero lets an unset block drop out of a JSON round trip.
func (m NodeModules) IsZero() bool { return m == NodeModules{} }

// StoreAddress is the address to read, or [NoModuleStore].
func (m NodeModules) StoreAddress() string { return cmp.Or(m.Store, DefaultModuleStore) }

func (m NodeModules) validate(path Path) error {
	var p problems
	if m.Store != "" && m.Store != NoModuleStore {
		if _, err := registry.ParseReference(m.Store); err != nil {
			p.add(at(path, "store"), ErrShape, "%s; or write none, to offer no list", err)
		}
	}
	return p.err()
}
