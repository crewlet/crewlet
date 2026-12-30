package memory

import (
	"context"
	"slices"

	"github.com/crewlet/crewlet/internal/coord"
)

// ObjectBackends reads where the company's files are.
func (f *Fleet) ObjectBackends(context.Context) (coord.ObjectBackends, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return copyOfObjectBackends(f.objectBackends), f.objectBackends.Version != 0, nil
}

// SetObjectBackends writes where they are at the version it was read at.
func (f *Fleet) SetObjectBackends(_ context.Context, b coord.ObjectBackends) (coord.ObjectBackends, bool, error) {
	if err := b.Validate(); err != nil {
		return coord.ObjectBackends{}, false, err
	}
	if err := holdRecord(coord.ObjectBackendsKey(), b, coord.SmallValueBytes); err != nil {
		return coord.ObjectBackends{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if b.Version != f.objectBackends.Version {
		return coord.ObjectBackends{}, false, nil
	}
	f.version++
	f.objectBackends = copyOfObjectBackends(b)
	f.objectBackends.Version = f.version
	for w := range f.objectBackendsWatchers {
		// Each watcher gets its own copy, as the pause watch's do.
		c := copyOfObjectBackends(f.objectBackends)
		w.push(coord.ObjectBackendsUpdate{Backends: &c})
	}
	return copyOfObjectBackends(f.objectBackends), true, nil
}

// WatchObjectBackends streams where they are, the marker, then every write, taken under the same lock as the
// registration, as [Fleet.WatchSeatPauses] does.
func (f *Fleet) WatchObjectBackends(ctx context.Context) (<-chan coord.ObjectBackendsUpdate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var current []coord.ObjectBackendsUpdate
	if f.objectBackends.Version != 0 {
		c := copyOfObjectBackends(f.objectBackends)
		current = append(current, coord.ObjectBackendsUpdate{Backends: &c})
	}
	w := newWatcher(append(current, coord.ObjectBackendsUpdate{Current: true})...)
	if f.objectBackendsWatchers == nil {
		f.objectBackendsWatchers = map[*watcher[coord.ObjectBackendsUpdate]]struct{}{}
	}
	f.objectBackendsWatchers[w] = struct{}{}
	return w.serve(ctx, func() {
		f.mu.Lock()
		delete(f.objectBackendsWatchers, w)
		f.mu.Unlock()
	}), nil
}

// ObjectBackendsStand compares the version under the lock that every write takes.
func (f *Fleet) ObjectBackendsStand(_ context.Context, version uint64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return version != 0 && version == f.objectBackends.Version, nil
}

// copyOfObjectBackends keeps a caller's bytes apart from the store's.
func copyOfObjectBackends(b coord.ObjectBackends) coord.ObjectBackends {
	b.In.Settings, b.Also = slices.Clone(b.In.Settings), slices.Clone(b.Also)
	for i := range b.Also {
		b.Also[i].Settings = slices.Clone(b.Also[i].Settings)
	}
	if b.Next != nil {
		next := *b.Next
		next.Settings = slices.Clone(next.Settings)
		b.Next = &next
	}
	if b.Emptying != nil {
		emptying := *b.Emptying
		b.Emptying = &emptying
	}
	return b
}
