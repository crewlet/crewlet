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
	if err := m.ValidateQueued(); err != nil {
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
	m.StoredAt = stamp[coord.InPositions](f)
	m.QueuedAt = m.StoredAt
	return writeAnswer(f.platformMail.storeLocked(f, m.Key, m), coord.Stored[coord.InPositions]{}), true, nil
}

// writeAnswer is a stored mail as a write answers it, as the KV does: no
// stamp of the revision written, and the queued instant as it was written.
func writeAnswer(m coord.PlatformMail, queued coord.Stored[coord.InPositions]) coord.PlatformMail {
	m.StoredAt, m.QueuedAt = coord.Stored[coord.InPositions]{}, queued
	return m
}

// UpdatePlatformMail writes m at m.Version; a moved or removed record is a
// lost race.
func (f *Fleet) UpdatePlatformMail(_ context.Context, m coord.PlatformMail) (coord.PlatformMail, bool, error) {
	if err := m.ValidateUpdate(); err != nil {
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
	m.StoredAt = stamp[coord.InPositions](f)
	return writeAnswer(f.platformMail.storeLocked(f, m.Key, m), m.QueuedAt), true, nil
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
