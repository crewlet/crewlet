package kv

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the last restore that is over ----------------------------------------- //

var restoreOverClass = entryClass[coord.RestoreOver]{
	name:   "the last restore that is over",
	filter: coord.DocumentFilter(coord.RestoreOverClass),
	key:    coord.RestoreOverEntryKey,
	entry:  coord.RestoreOverEntryOf,
	stored: func(r coord.RestoreOver, _ string, version uint64) coord.RestoreOver {
		r.At, r.Version = r.At.UTC(), version
		return r
	},
}

// restoreOverEntry is the record's entry, as its key names it.
func restoreOverEntry() string {
	entry, _ := coord.RestoreOverEntryOf(coord.RestoreOverKey())
	return entry
}

// RestoreOver reads the last restore that is over.
func (f *FleetStore) RestoreOver(ctx context.Context) (coord.RestoreOver, bool, error) {
	return restoreOverClass.read(ctx, f, restoreOverEntry())
}

// FindRestoreOver reads it for a server that has opened none of its stores: one that waits for a restore's end, or is to start beside one that
// does. NO BUCKET IS MADE: where there is none, no restore has got that far.
func FindRestoreOver(ctx context.Context, js jetstream.JetStream, cfg FleetConfig) (coord.RestoreOver, bool, error) {
	fleet, err := lookUpPositions(ctx, js, cfg)
	if errors.Is(err, jetstream.ErrBucketNotFound) {
		return coord.RestoreOver{}, false, nil
	}
	if err != nil {
		return coord.RestoreOver{}, false, err
	}
	return fleet.RestoreOver(ctx)
}

// SetRestoreOver records r in place of any before it.
func (f *FleetStore) SetRestoreOver(ctx context.Context, r coord.RestoreOver) error {
	if err := r.Validate(); err != nil {
		return err
	}
	settled, err := casRetry(ctx, &f.positionTrips, "record that a restore is over", func() (bool, error) {
		held, found, err := f.RestoreOver(ctx)
		switch {
		case err != nil:
			return false, err
		case !found:
			_, made, failed := restoreOverClass.create(ctx, f, restoreOverEntry(), r)
			return made, failed
		case held.Restore == r.Restore:
			return true, nil
		}
		_, ok, err := restoreOverClass.update(ctx, f, restoreOverEntry(), r, held.Version)
		return ok, err
	})
	switch {
	case err != nil:
		return err
	case !settled:
		return contended("SetRestoreOver", restoreOverEntry())
	}
	return nil
}
