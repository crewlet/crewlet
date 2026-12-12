package memory

import (
	"context"

	"github.com/crewlet/crewlet/internal/coord"
)

// OperatorLimits reads the company's operator limits.
func (f *Fleet) OperatorLimits(context.Context) (coord.OperatorLimits, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.operatorLimits == nil {
		return coord.OperatorLimits{}, false, nil
	}
	return *f.operatorLimits, true, nil
}

// SetOperatorLimits writes the limits at the version they were read at.
func (f *Fleet) SetOperatorLimits(_ context.Context, l coord.OperatorLimits) (coord.OperatorLimits, bool, error) {
	if err := l.Validate(); err != nil {
		return coord.OperatorLimits{}, false, err
	}
	if err := holdRecord(coord.OperatorLimitsKey(), l, coord.SmallValueBytes); err != nil {
		return coord.OperatorLimits{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	held := uint64(0)
	if f.operatorLimits != nil {
		held = f.operatorLimits.Version
	}
	if l.Version != held {
		return coord.OperatorLimits{}, false, nil
	}
	f.version++
	l = l.UTC()
	l.Version = f.version
	f.operatorLimits = &l
	for w := range f.limitWatchers {
		// Each watcher gets its own copy, as the pause watch's do.
		c := l
		w.push(coord.OperatorLimitsUpdate{Limits: &c})
	}
	return l, true, nil
}

// WatchOperatorLimits streams the record, the marker, then every write, taken
// under the same lock as the registration, as [Fleet.WatchSeatPauses] does.
func (f *Fleet) WatchOperatorLimits(ctx context.Context) (<-chan coord.OperatorLimitsUpdate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var current []coord.OperatorLimitsUpdate
	if f.operatorLimits != nil {
		c := *f.operatorLimits
		current = append(current, coord.OperatorLimitsUpdate{Limits: &c})
	}
	w := newWatcher(append(current, coord.OperatorLimitsUpdate{Current: true})...)
	if f.limitWatchers == nil {
		f.limitWatchers = map[*watcher[coord.OperatorLimitsUpdate]]struct{}{}
	}
	f.limitWatchers[w] = struct{}{}
	return w.serve(ctx, func() {
		f.mu.Lock()
		delete(f.limitWatchers, w)
		f.mu.Unlock()
	}), nil
}
