package statelog

import "slices"

// MaintenanceMode is what a node started for.
type MaintenanceMode string

const (
	// ModeNormal starts every publisher.
	ModeNormal MaintenanceMode = "normal"

	// ModeMaintenance starts the broker, its cluster routes, the
	// coordination estate and a read-only store, and NO publisher (no
	// seats, duties, scheduler, applier write side, change feed, API write
	// routes or barrier), so a linearizable read is refused
	// [RefuseMaintenance] ([ReaderDeps.Mode]).
	//
	// Fleet-wide: a move of the company's files to another store (`crewlet
	// objects migrate`) must find nobody who stores one.
	ModeMaintenance MaintenanceMode = "maintenance"
)

// MaintenanceModes are the two.
var MaintenanceModes = []MaintenanceMode{ModeNormal, ModeMaintenance}

// Valid reports whether a mode off the wire is one this build knows.
func (m MaintenanceMode) Valid() bool { return slices.Contains(MaintenanceModes, m) }

// Publishes reports whether a node in this mode starts anything that writes.
func (m MaintenanceMode) Publishes() bool { return m == ModeNormal }
