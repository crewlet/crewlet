package kv

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the company's growth -------------------------------------------------- //

// The record of internal/coord's fleetgrowth.go, a positions-register class over [entryClass] with its one entry.

var fleetGrowthClass = entryClass[coord.FleetGrowth]{
	name:   "the company's growth",
	filter: coord.DocumentFilter(coord.FleetGrowthClass),
	key:    coord.FleetGrowthEntryKey,
	entry:  coord.FleetGrowthEntryOf,
	stored: func(g coord.FleetGrowth, _ string, version uint64) coord.FleetGrowth {
		g = g.UTC()
		g.Version = version
		return g
	},
}

// fleetGrowthEntry is the class's one entry, as its key names it.
func fleetGrowthEntry() string {
	entry, _ := coord.FleetGrowthEntryOf(coord.FleetGrowthKey())
	return entry
}

// FleetGrowth reads the last growth.
func (f *FleetStore) FleetGrowth(ctx context.Context) (coord.FleetGrowth, bool, error) {
	return fleetGrowthClass.read(ctx, f, fleetGrowthEntry())
}

// FindFleetGrowth reads it for a server whose engine is down while it waits for the data. NO BUCKET IS MADE: where there is none, nobody
// has asked for a growth.
func FindFleetGrowth(ctx context.Context, js jetstream.JetStream, cfg FleetConfig) (coord.FleetGrowth, bool, error) {
	fleet, err := lookUpPositions(ctx, js, cfg)
	if errors.Is(err, jetstream.ErrBucketNotFound) {
		return coord.FleetGrowth{}, false, nil
	}
	if err != nil {
		return coord.FleetGrowth{}, false, err
	}
	return fleet.FleetGrowth(ctx)
}

// SetFleetGrowth writes it at the version it was read at.
func (f *FleetStore) SetFleetGrowth(ctx context.Context, g coord.FleetGrowth) (coord.FleetGrowth, bool, error) {
	if err := g.Validate(); err != nil {
		return coord.FleetGrowth{}, false, err
	}
	if g.Version == 0 {
		return fleetGrowthClass.create(ctx, f, fleetGrowthEntry(), g)
	}
	return fleetGrowthClass.update(ctx, f, fleetGrowthEntry(), g, g.Version)
}

// WatchFleetGrowth streams it, the marker, then the writes.
func (f *FleetStore) WatchFleetGrowth(ctx context.Context) (<-chan coord.FleetGrowthUpdate, error) {
	return watchEntries(ctx, f, fleetGrowthClass,
		func(v *coord.FleetGrowth, _ string, current bool) coord.FleetGrowthUpdate {
			return coord.FleetGrowthUpdate{Growth: v, Current: current}
		})
}
