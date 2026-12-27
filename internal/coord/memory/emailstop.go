package memory

import (
	"context"

	"github.com/crewlet/crewlet/internal/coord"
)

// EmailStop reads the stop of the company's email.
func (f *Fleet) EmailStop(context.Context) (coord.EmailStop, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.emailStop == nil {
		return coord.EmailStop{}, false, nil
	}
	return *f.emailStop, true, nil
}

// CreateEmailStop stops email where nobody has.
func (f *Fleet) CreateEmailStop(_ context.Context, s coord.EmailStop) (coord.EmailStop, bool, error) {
	if err := s.Validate(); err != nil {
		return coord.EmailStop{}, false, err
	}
	if err := holdRecord(coord.EmailStopKey(), s, coord.SmallValueBytes); err != nil {
		return coord.EmailStop{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.emailStop != nil {
		return coord.EmailStop{}, false, nil
	}
	f.version++
	s = s.UTC()
	s.Version = f.version
	f.emailStop = &s
	f.notifyEmailStopLocked()
	return s, true, nil
}

// DeleteEmailStop lifts the stop read at version.
func (f *Fleet) DeleteEmailStop(_ context.Context, version uint64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.emailStop == nil || version == 0 || f.emailStop.Version != version {
		return false, nil
	}
	f.emailStop = nil
	f.notifyEmailStopLocked()
	return true, nil
}

// WatchEmailStop streams the stop, the marker, then every change, taken under the same
// lock as the registration, as [Fleet.WatchSeatPauses] does.
func (f *Fleet) WatchEmailStop(ctx context.Context) (<-chan coord.EmailStopUpdate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var current []coord.EmailStopUpdate
	if stop := f.emailStopLocked(); stop != nil {
		current = append(current, coord.EmailStopUpdate{Stop: stop})
	}
	w := newWatcher(append(current, coord.EmailStopUpdate{Current: true})...)
	if f.emailStopWatchers == nil {
		f.emailStopWatchers = map[*watcher[coord.EmailStopUpdate]]struct{}{}
	}
	f.emailStopWatchers[w] = struct{}{}
	return w.serve(ctx, func() {
		f.mu.Lock()
		delete(f.emailStopWatchers, w)
		f.mu.Unlock()
	}), nil
}

// notifyEmailStopLocked tells every watch how the stop stands now.
func (f *Fleet) notifyEmailStopLocked() {
	for w := range f.emailStopWatchers {
		w.push(coord.EmailStopUpdate{Stop: f.emailStopLocked()})
	}
}

// emailStopLocked is a copy of the stop, nil where none stands.
func (f *Fleet) emailStopLocked() *coord.EmailStop {
	if f.emailStop == nil {
		return nil
	}
	s := *f.emailStop
	return &s
}
