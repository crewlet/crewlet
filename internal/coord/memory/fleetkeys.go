package memory

import (
	"context"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the fleet's keys -------------------------------------------------------- //

// newFleetKeyRecords is the model retries' class machinery (modelrecords.go) over an entry for each key and each use of one. An
// entry holds slices, so what is stored, read and handed to a watch is each a copy of its own.
func newFleetKeyRecords() entryRecords[coord.FleetKey, coord.FleetKeyUpdate] {
	return entryRecords[coord.FleetKey, coord.FleetKeyUpdate]{
		stamp: func(k coord.FleetKey, version uint64) coord.FleetKey {
			k = k.Clone()
			k.Version = version
			return k
		},
		update: func(k *coord.FleetKey, name string, current bool) coord.FleetKeyUpdate {
			if k != nil {
				own := k.Clone()
				k = &own
			}
			return coord.FleetKeyUpdate{Key: k, Name: name, Current: current}
		},
	}
}

// FleetKeys reads every entry, by its name.
func (f *Fleet) FleetKeys(context.Context) ([]coord.FleetKey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.fleetKeys.sortedLocked()
	for i := range out {
		out[i] = out[i].Clone()
	}
	return out, nil
}

// CreateFleetKey writes one that isn't there.
func (f *Fleet) CreateFleetKey(_ context.Context, k coord.FleetKey) (coord.FleetKey, bool, error) {
	if err := k.Validate(); err != nil {
		return coord.FleetKey{}, false, err
	}
	return f.storeFleetKey(k, 0)
}

// UpdateFleetKey writes a key's own at the version it was read at.
func (f *Fleet) UpdateFleetKey(_ context.Context, k coord.FleetKey) (coord.FleetKey, bool, error) {
	if err := k.ValidateChange(); err != nil {
		return coord.FleetKey{}, false, err
	}
	if k.Version == 0 {
		return coord.FleetKey{}, false, nil
	}
	return f.storeFleetKey(k, k.Version)
}

// storeFleetKey writes k over the entry at version, 0 for none.
func (f *Fleet) storeFleetKey(k coord.FleetKey, version uint64) (coord.FleetKey, bool, error) {
	name := k.Name()
	if err := holdRecord(coord.FleetKeyKey(name), k, coord.SmallValueBytes); err != nil {
		return coord.FleetKey{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fleetKeys.records[name].Version != version {
		return coord.FleetKey{}, false, nil
	}
	return f.fleetKeys.storeLocked(f, name, k).Clone(), true, nil
}

// WatchFleetKeys streams every entry, the marker, then the writes.
func (f *Fleet) WatchFleetKeys(ctx context.Context) (<-chan coord.FleetKeyUpdate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fleetKeys.watchLocked(ctx, f), nil
}
