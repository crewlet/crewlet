package memory

import (
	"context"
	"slices"

	"github.com/crewlet/crewlet/internal/coord"
)

// FleetSettings reads what the fleet is to have.
func (f *Fleet) FleetSettings(context.Context) (coord.FleetSettings, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fleetSettings == nil {
		return coord.FleetSettings{}, false, nil
	}
	return copyOfFleetSettings(*f.fleetSettings), true, nil
}

// SetFleetSettings writes what the fleet is to have at the version it was read at.
func (f *Fleet) SetFleetSettings(_ context.Context, s coord.FleetSettings) (coord.FleetSettings, bool, error) {
	if err := s.Validate(); err != nil {
		return coord.FleetSettings{}, false, err
	}
	if err := holdRecord(coord.FleetSettingsKey(), s, coord.SmallValueBytes); err != nil {
		return coord.FleetSettings{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	held := uint64(0)
	if f.fleetSettings != nil {
		held = f.fleetSettings.Version
	}
	if s.Version != held {
		return coord.FleetSettings{}, false, nil
	}
	f.version++
	s = copyOfFleetSettings(s.UTC())
	s.Version = f.version
	f.fleetSettings = &s
	for w := range f.fleetSettingsWatchers {
		// Each watcher gets its own copy, as the pause watch's do.
		c := copyOfFleetSettings(s)
		w.push(coord.FleetSettingsUpdate{Settings: &c})
	}
	return copyOfFleetSettings(s), true, nil
}

// WatchFleetSettings streams what the fleet is to have, the marker, then every write, taken under the same
// lock as the registration, as [Fleet.WatchSeatPauses] does.
func (f *Fleet) WatchFleetSettings(ctx context.Context) (<-chan coord.FleetSettingsUpdate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var current []coord.FleetSettingsUpdate
	if f.fleetSettings != nil {
		c := copyOfFleetSettings(*f.fleetSettings)
		current = append(current, coord.FleetSettingsUpdate{Settings: &c})
	}
	w := newWatcher(append(current, coord.FleetSettingsUpdate{Current: true})...)
	if f.fleetSettingsWatchers == nil {
		f.fleetSettingsWatchers = map[*watcher[coord.FleetSettingsUpdate]]struct{}{}
	}
	f.fleetSettingsWatchers[w] = struct{}{}
	return w.serve(ctx, func() {
		f.mu.Lock()
		delete(f.fleetSettingsWatchers, w)
		f.mu.Unlock()
	}), nil
}

// FleetSettingsState reads how far the fleet has come.
func (f *Fleet) FleetSettingsState(context.Context) (coord.FleetSettingsState, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fleetSettingsState.UTC(), f.fleetSettingsState.Version != 0, nil
}

// SetFleetSettingsState writes how far the fleet has come at the version it was read at.
func (f *Fleet) SetFleetSettingsState(_ context.Context,
	s coord.FleetSettingsState) (coord.FleetSettingsState, bool, error) {
	if err := s.Validate(); err != nil {
		return coord.FleetSettingsState{}, false, err
	}
	if err := holdRecord(coord.FleetSettingsStateKey(), s, coord.SmallValueBytes); err != nil {
		return coord.FleetSettingsState{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if s.Version != f.fleetSettingsState.Version {
		return coord.FleetSettingsState{}, false, nil
	}
	f.version++
	f.fleetSettingsState = s.UTC()
	f.fleetSettingsState.Version = f.version
	return f.fleetSettingsState.UTC(), true, nil
}

// copyOfFleetSettings keeps a caller's bytes apart from the store's.
func copyOfFleetSettings(s coord.FleetSettings) coord.FleetSettings {
	s.Settings = slices.Clone(s.Settings)
	return s
}
