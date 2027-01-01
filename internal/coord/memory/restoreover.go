package memory

import (
	"context"
	"maps"

	"github.com/crewlet/crewlet/internal/coord"
)

// RestoreOver reads the last restore that is over.
func (f *Fleet) RestoreOver(context.Context) (coord.RestoreOver, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	is := f.restoreOver
	is.Streams = maps.Clone(is.Streams)
	return is, is.Version != 0, nil
}

// SetRestoreOver records r in place of any before it.
func (f *Fleet) SetRestoreOver(_ context.Context, r coord.RestoreOver) error {
	if err := r.Validate(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.restoreOver.Restore != r.Restore {
		f.version++
		r.At, r.Version, r.Streams = r.At.UTC(), f.version, maps.Clone(r.Streams)
		f.restoreOver = r
	}
	return nil
}
