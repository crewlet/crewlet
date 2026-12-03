package memory

import (
	"context"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- platform mail ------------------------------------------------------- //

// The model retries' class machinery (modelrecords.go), keyed by the mail's
// idempotency key.

func newPlatformMail() entryRecords[coord.PlatformMail, coord.PlatformMail] {
	return entryRecords[coord.PlatformMail, coord.PlatformMail]{
		stamp: func(v coord.PlatformMail, version uint64) coord.PlatformMail {
			v.QueuedAt, v.Deadline, v.NextAt = v.QueuedAt.UTC(), v.Deadline.UTC(), v.NextAt.UTC()
			v.Version = version
			return v
		},
		update: func(v *coord.PlatformMail, _ string, _ bool) coord.PlatformMail {
			if v == nil {
				return coord.PlatformMail{}
			}
			return *v
		},
	}
}

// PlatformMail reads the mail queued under one key.
func (f *Fleet) PlatformMail(_ context.Context, key string) (coord.PlatformMail, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.platformMail.records[key]
	return m, ok, nil
}

// CountPlatformMail counts the queued mail.
func (f *Fleet) CountPlatformMail(context.Context) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.platformMail.records), nil
}

// ListPlatformMail returns every queued mail, ordered by key.
func (f *Fleet) ListPlatformMail(context.Context) ([]coord.PlatformMail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.platformMail.sortedLocked(), nil
}

// QueuePlatformMail writes m where its key holds no record, handing back the
// one held otherwise.
func (f *Fleet) QueuePlatformMail(_ context.Context, m coord.PlatformMail) (coord.PlatformMail, bool, error) {
	if err := m.Validate(); err != nil {
		return coord.PlatformMail{}, false, err
	}
	if err := holdRecord(coord.PlatformMailKey(m.Key), m, coord.SmallValueBytes); err != nil {
		return coord.PlatformMail{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if held, ok := f.platformMail.records[m.Key]; ok {
		return held, false, nil
	}
	return f.platformMail.storeLocked(f, m.Key, m), true, nil
}

// UpdatePlatformMail writes m at m.Version; a moved or removed record is a
// lost race.
func (f *Fleet) UpdatePlatformMail(_ context.Context, m coord.PlatformMail) (coord.PlatformMail, bool, error) {
	if err := m.Validate(); err != nil {
		return coord.PlatformMail{}, false, err
	}
	if err := holdRecord(coord.PlatformMailKey(m.Key), m, coord.SmallValueBytes); err != nil {
		return coord.PlatformMail{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	held, ok := f.platformMail.records[m.Key]
	if !ok || m.Version == 0 || held.Version != m.Version {
		return coord.PlatformMail{}, false, nil
	}
	return f.platformMail.storeLocked(f, m.Key, m), true, nil
}

// DeletePlatformMail removes m where it still holds at m.Version.
func (f *Fleet) DeletePlatformMail(_ context.Context, m coord.PlatformMail) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	held, ok := f.platformMail.records[m.Key]
	if !ok || m.Version == 0 || held.Version != m.Version {
		return false, nil
	}
	f.platformMail.removeLocked(m.Key)
	return true, nil
}
