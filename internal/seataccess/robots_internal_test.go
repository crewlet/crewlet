package seataccess

import (
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
)

// The made-up service the package's own cases keep an agent's account at.
const (
	robotsKind = integration.Kind("robots")
	robots     = Lane("robots")
)

// atRobots is a seat's block there.
func atRobots(block *config.RoleConnection) config.RoleIntegrations {
	return config.RoleIntegrations{Connections: map[string]config.RoleConnection{"robots": *block}}
}
