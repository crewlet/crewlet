package api

import (
	"github.com/crewlet/crewlet/internal/api/modulesapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/module/modulecatalog"
	"github.com/crewlet/crewlet/internal/module/registry"
)

// NewModuleSurface is `/modules` over e: the packages this node reaches, the
// company it runs and the catalog it is set to read. One constructor, so the
// fleet suite serves what a node does.
func NewModuleSurface(e *engine.Engine, set config.NodeModules) (*modulesapi.Service, error) {
	keys, err := modulecatalog.Keys()
	if err != nil {
		return nil, err
	}
	catalog, err := modulecatalog.NewReader(set.CatalogAddress(), keys, registry.Own())
	if err != nil {
		return nil, err
	}
	return modulesapi.New(modulesapi.Options{
		Packages: e.Modules(), Catalog: catalog, Clock: e.FleetTime(), Company: func() *config.Company {
			if company := e.Company(); company != nil {
				return company.Config
			}
			return nil
		},
	})
}
