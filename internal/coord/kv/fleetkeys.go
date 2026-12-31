package kv

import (
	"context"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the fleet's keys -------------------------------------------------------- //

// fleetKeyClass is internal/coord's fleetkeys.go, a positions-register class of its own over [entryClass] with an entry for
// each key and for each use of one.
var fleetKeyClass = entryClass[coord.FleetKey]{
	name:   "the fleet's keys",
	filter: coord.DocumentFilter(coord.FleetKeyClass),
	key:    coord.FleetKeyKey,
	entry:  coord.FleetKeyNameOf,
	stored: func(k coord.FleetKey, _ string, version uint64) coord.FleetKey {
		k = k.Clone()
		k.Version = version
		return k
	},
}

// FleetKeys reads every entry, by its name.
func (f *FleetStore) FleetKeys(ctx context.Context) ([]coord.FleetKey, error) {
	return fleetKeyClass.list(ctx, f)
}

// CreateFleetKey writes one that isn't there.
func (f *FleetStore) CreateFleetKey(ctx context.Context, k coord.FleetKey) (coord.FleetKey, bool, error) {
	if err := k.Validate(); err != nil {
		return coord.FleetKey{}, false, err
	}
	return fleetKeyClass.create(ctx, f, k.Name(), k)
}

// UpdateFleetKey writes a key's own at the version it was read at.
func (f *FleetStore) UpdateFleetKey(ctx context.Context, k coord.FleetKey) (coord.FleetKey, bool, error) {
	if err := k.ValidateChange(); err != nil {
		return coord.FleetKey{}, false, err
	}
	return fleetKeyClass.update(ctx, f, k.Name(), k, k.Version)
}

// WatchFleetKeys streams every entry, the marker, then the writes.
func (f *FleetStore) WatchFleetKeys(ctx context.Context) (<-chan coord.FleetKeyUpdate, error) {
	return watchEntries(ctx, f, fleetKeyClass, func(k *coord.FleetKey, name string, current bool) coord.FleetKeyUpdate {
		return coord.FleetKeyUpdate{Key: k, Name: name, Current: current}
	})
}
