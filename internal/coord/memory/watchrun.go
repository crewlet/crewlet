package memory

import (
	"bytes"
	"context"
	"errors"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the watches' runs -------------------------------------------------- //

// errNoWatch is a run asked of no watch.
var errNoWatch = errors.New("coord/memory: a watch's run names the watch")

// WatchRun is one watch's record, false where none.
func (f *Fleet) WatchRun(_ context.Context, watch string) ([]byte, bool, error) {
	if watch == "" {
		return nil, false, errNoWatch
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	value, ok := f.watchRuns[watch]
	return bytes.Clone(value), ok, nil
}

// WatchRuns is every record, by watch id.
func (f *Fleet) WatchRuns(context.Context) (map[string][]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string][]byte, len(f.watchRuns))
	for watch, value := range f.watchRuns {
		out[watch] = bytes.Clone(value)
	}
	return out, nil
}

// PutWatchRun writes one watch's record, replacing any it holds.
func (f *Fleet) PutWatchRun(_ context.Context, watch string, value []byte) error {
	if watch == "" {
		return errNoWatch
	}
	if err := coord.HoldValue(coord.WatchRunKey(watch), len(value), coord.SmallValueBytes); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.watchRuns[watch] = bytes.Clone(value)
	return nil
}

// DeleteWatchRun drops one watch's record; none kept is no error.
func (f *Fleet) DeleteWatchRun(_ context.Context, watch string) error {
	if watch == "" {
		return errNoWatch
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.watchRuns, watch)
	return nil
}
