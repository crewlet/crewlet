package kv

import (
	"bytes"
	"context"
	"errors"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the watches' runs -------------------------------------------------- //

// WatchRun is one watch's record, false where none.
func (f *FleetStore) WatchRun(ctx context.Context, watch string) ([]byte, bool, error) {
	if watch == "" {
		return nil, false, errors.New("coord/kv: a watch's run is read by the watch's id")
	}
	entry, err := f.get(ctx, f.positions, coord.WatchRunKey(watch))
	switch {
	case errors.Is(err, jetstream.ErrKeyNotFound):
		return nil, false, nil
	case err != nil:
		return nil, false, unavailable("read watch "+watch+"'s run", err)
	}
	return bytes.Clone(entry.Value()), true, nil
}

// WatchRuns is every record, by watch id.
func (f *FleetStore) WatchRuns(ctx context.Context) (map[string][]byte, error) {
	out := map[string][]byte{}
	err := f.eachUnder(ctx, f.positions, coord.WatchRunFilter(), "the watches' runs",
		func(kve jetstream.KeyValueEntry) error {
			if watch, ok := coord.WatchRunOf(kve.Key()); ok {
				out[watch] = bytes.Clone(kve.Value())
			}
			return nil
		})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// PutWatchRun writes one watch's record, replacing any it holds.
func (f *FleetStore) PutWatchRun(ctx context.Context, watch string, value []byte) error {
	if watch == "" {
		return errors.New("coord/kv: a watch's run names the watch")
	}
	if _, err := f.positions.Put(ctx, coord.WatchRunKey(watch), value); err != nil {
		return unavailable("write watch "+watch+"'s run", err)
	}
	return nil
}

// DeleteWatchRun drops one watch's record; none kept is no error.
//
// PURGED, the standing rule for a bucket no clock ages: see markers.go.
func (f *FleetStore) DeleteWatchRun(ctx context.Context, watch string) error {
	if watch == "" {
		return errors.New("coord/kv: a watch's run names the watch")
	}
	err := f.positions.Purge(ctx, coord.WatchRunKey(watch))
	if err != nil && !errors.Is(err, jetstream.ErrKeyNotFound) {
		return unavailable("drop watch "+watch+"'s run", err)
	}
	return nil
}
