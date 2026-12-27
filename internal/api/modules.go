package api

import (
	"github.com/crewlet/crewlet/internal/api/modulesapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
)

// NewModuleSurface is `/modules` over e: the packages this node reaches, and
// the company it runs. One constructor, so the fleet suite serves what a node
// does.
func NewModuleSurface(e *engine.Engine) (*modulesapi.Service, error) {
	return modulesapi.New(modulesapi.Options{
		Packages: e.Modules(), Clock: e.FleetTime(), Company: func() *config.Company {
			if company := e.Company(); company != nil {
				return company.Config
			}
			return nil
		},
	})
}
