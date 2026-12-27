package seataccess_test

import (
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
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
