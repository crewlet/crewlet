package seataccess

import (
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/words"
)

// KindName is an integration as its vendor names itself, for a sentence a
// person reads.
func KindName(kind integration.Kind) string {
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
	return module.ConnectionName(d.Title, c.ConnectionOf(string(kind)), string(kind))
}

// LaneNameIn is [LaneName] for c, as [KindNameIn] is.
func LaneNameIn(c *config.Company, lane Lane) string {
	if lane.Valid() {
		return LaneName(lane)
	}
	return KindNameIn(c, integration.Kind(lane))
}

// KindNamesIn is each of kinds by its name ([KindNameIn]), for a sentence that lists them.
func KindNamesIn(c *config.Company, kinds []string) []words.Said {
	names := make([]words.Said, len(kinds))
	for i, kind := range kinds {
		names[i] = words.Said(KindNameIn(c, integration.Kind(kind)))
	}
	return names
}
