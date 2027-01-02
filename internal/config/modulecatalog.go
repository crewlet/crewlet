package config

import (
	"cmp"

	"github.com/crewlet/crewlet/internal/module/registry"
)

// NodeModules is where this node looks for modules nobody installed yet. What a
// company installed is in its own document ([Company.Modules]).
type NodeModules struct {
	Catalog string `yaml:"catalog,omitempty" json:"catalog,omitempty" js:"maxlen=512" desc:"Container registry address of the catalog, the signed list of modules the Integrations page offers. Empty = ghcr.io/crewlet/hublet/catalog. Name your own copy, with every tag of that repository, for a node with no route to it, or none to offer none: modules are then added by address or as files. An installed module never needs the catalog."`
}

const (
	// DefaultModuleCatalog is the project's own list.
	DefaultModuleCatalog = "ghcr.io/crewlet/hublet/catalog"

	// NoModuleCatalog is the value that switches the list off.
	NoModuleCatalog = "none"
)

// IsZero lets an unset block drop out of a JSON round trip.
func (m NodeModules) IsZero() bool { return m == NodeModules{} }

// CatalogAddress is the address to read, or [NoModuleCatalog].
func (m NodeModules) CatalogAddress() string { return cmp.Or(m.Catalog, DefaultModuleCatalog) }

func (m NodeModules) validate(path Path) error {
	var p problems
	if m.Catalog != "" && m.Catalog != NoModuleCatalog {
		if _, err := registry.ParseReference(m.Catalog); err != nil {
			p.add(at(path, "catalog"), ErrShape, "%s; or write none, to offer no list", err)
		}
	}
	return p.err()
}
