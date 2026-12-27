package seataccess

import (
	"cmp"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
)

// KindName is an integration as its vendor names itself, for a sentence a
// person reads: Atlassian for the account Jira and Confluence share.
func KindName(kind integration.Kind) string {
	if kind == integration.KindAtlassian {
		return "Atlassian"
	}
	if lanes := LanesOf(kind); len(lanes) == 1 {
		return LaneName(lanes[0])
	}
	return string(kind)
}

// KindNameIn is [KindName] for c, whose connections are called what their
// modules are. One of a name its owner chose, as a second account at the same
// app has, says that name too.
func KindNameIn(c *config.Company, kind integration.Kind) string {
	d, ok := c.Connected(string(kind))
	if !ok || kind.Valid() {
		return KindName(kind)
	}
	installed := cmp.Or(c.Integrations.Connections[string(kind)].Module, string(kind))
	return module.ConnectionName(d.Title, installed, string(kind))
}

// LaneNameIn is [LaneName] for c, as [KindNameIn] is.
func LaneNameIn(c *config.Company, lane Lane) string {
	if lane.Valid() {
		return LaneName(lane)
	}
	return KindNameIn(c, integration.Kind(lane))
}
