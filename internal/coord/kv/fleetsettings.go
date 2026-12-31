package kv

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the settings of the whole fleet --------------------------------------- //

// The two records of internal/coord's fleetsettings.go, each a positions-register class of its own over
// [entryClass] with its one entry.

var fleetSettingsClass = entryClass[coord.FleetSettings]{
	name:   "the settings of the whole fleet",
	filter: coord.DocumentFilter(coord.FleetSettingsClass),
	key:    coord.FleetSettingsEntryKey,
	entry:  coord.FleetSettingsEntryOf,
	stored: func(s coord.FleetSettings, _ string, version uint64) coord.FleetSettings {
		s = s.UTC()
		s.Version = version
		return s
	},
}

var fleetSettingsStateClass = entryClass[coord.FleetSettingsState]{
	name:   "how far the settings of the whole fleet have come",
	filter: coord.DocumentFilter(coord.FleetSettingsStateClass),
	key:    coord.FleetSettingsStateEntryKey,
	entry:  coord.FleetSettingsStateEntryOf,
	stored: func(s coord.FleetSettingsState, _ string, version uint64) coord.FleetSettingsState {
		s = s.UTC()
		s.Version = version
		return s
	},
}

// fleetSettingsEntry is the one entry of both classes, as its key names it.
func fleetSettingsEntry() string {
	entry, _ := coord.FleetSettingsEntryOf(coord.FleetSettingsKey())
	return entry
}

// FleetSettings reads what the fleet is to have.
func (f *FleetStore) FleetSettings(ctx context.Context) (coord.FleetSettings, bool, error) {
	return fleetSettingsClass.read(ctx, f, fleetSettingsEntry())
}

// FindFleetSettings reads what the fleet is to have for a node that starts and has opened none of its stores
// yet, all of which it makes with what this says, and in how many copies the broker keeps the record. NO BUCKET
// IS MADE: where there is none yet, nobody has set anything, and the copies are 0. An election, which this node's
// own start may have begun, is waited out by each of the reads.
func FindFleetSettings(ctx context.Context, js jetstream.JetStream, cfg FleetConfig) (coord.FleetSettings, int, error) {
	fleet, err := lookUpPositions(ctx, js, cfg)
	if errors.Is(err, jetstream.ErrBucketNotFound) {
		return coord.FleetSettings{}, 0, nil
	}
	if err != nil {
		return coord.FleetSettings{}, 0, err
	}
	facts, err := readBucket(ctx, js, fleet.positions)
	if err != nil {
		return coord.FleetSettings{}, 0, err
	}
	held, _, err := fleet.FleetSettings(ctx)
	return held, facts.replicas, err
}

// SetFleetSettings writes what the fleet is to have at the version it was read at.
func (f *FleetStore) SetFleetSettings(ctx context.Context, s coord.FleetSettings) (coord.FleetSettings, bool, error) {
	if err := s.Validate(); err != nil {
		return coord.FleetSettings{}, false, err
	}
	if s.Version == 0 {
		return fleetSettingsClass.create(ctx, f, fleetSettingsEntry(), s)
	}
	return fleetSettingsClass.update(ctx, f, fleetSettingsEntry(), s, s.Version)
}

// WatchFleetSettings streams what the fleet is to have, the marker, then the writes.
func (f *FleetStore) WatchFleetSettings(ctx context.Context) (<-chan coord.FleetSettingsUpdate, error) {
	return watchEntries(ctx, f, fleetSettingsClass,
		func(v *coord.FleetSettings, _ string, current bool) coord.FleetSettingsUpdate {
			return coord.FleetSettingsUpdate{Settings: v, Current: current}
		})
}

// FleetSettingsState reads how far the fleet has come.
func (f *FleetStore) FleetSettingsState(ctx context.Context) (coord.FleetSettingsState, bool, error) {
	return fleetSettingsStateClass.read(ctx, f, fleetSettingsEntry())
}

// SetFleetSettingsState writes how far the fleet has come at the version it was read at.
func (f *FleetStore) SetFleetSettingsState(ctx context.Context,
	s coord.FleetSettingsState) (coord.FleetSettingsState, bool, error) {
	if err := s.Validate(); err != nil {
		return coord.FleetSettingsState{}, false, err
	}
	if s.Version == 0 {
		return fleetSettingsStateClass.create(ctx, f, fleetSettingsEntry(), s)
	}
	return fleetSettingsStateClass.update(ctx, f, fleetSettingsEntry(), s, s.Version)
}
