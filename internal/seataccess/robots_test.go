package seataccess_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// The made-up service these tests keep an agent's account at
// (moduletest.Robots), driven through seataccesstest's fake vendor.
const (
	robotsKind = integration.Kind("robots")
	robots     = seataccess.Lane("robots")
)

// atRobots is a seat's block there, and none at all for nil.
func atRobots(block *config.RoleConnection) config.RoleIntegrations {
	if block == nil {
		return config.RoleIntegrations{}
	}
	return config.RoleIntegrations{Connections: map[string]config.RoleConnection{"robots": *block}}
}

// atRobotsWith is a company connected to the robots, whose definition it has read.
func atRobotsWith(t *testing.T, roles ...config.Role) *config.Company {
	t.Helper()
	c := &config.Company{Name: "Acme", Roles: roles,
		Modules: map[string]config.Module{"robots": {Source: "ghcr.io/acme/crewlet-robots", Version: "1.0.0",
			Digest: moduletest.Digest}},
		Integrations: config.Integrations{Connections: map[string]config.Connection{"robots": {}}}}
	if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: moduletest.Robots}); err != nil {
		t.Fatal(err)
	}
	return c
}
