package kv

import (
	"context"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- platform mail ------------------------------------------------------- //

// One record per queued mail, filed in the positions register under a class of
// its own: see internal/coord's platformmail.go. The model retries' verbs
// (modelrecords.go), over the idempotency key.

var platformMailClass = entryClass[coord.PlatformMail]{
	name:   "the platform mail",
	filter: coord.DocumentFilter(coord.PlatformMailClass),
	key:    coord.PlatformMailKey,
	entry:  coord.PlatformMailEntryOf,
	stored: func(m coord.PlatformMail, key string, version uint64) coord.PlatformMail {
		// A RECORD DESCRIBES THE MAIL IT IS FILED UNDER, whatever its body says.
		m.Key, m.Version = key, version
		// A WRITE'S ANSWER HAS NO STORED INSTANT: only a read is told one.
		m.StoredAt = coord.Stored[coord.InPositions]{}
		return m
	},
	// THE FIRST REVISION'S STAMP IS THE QUEUED INSTANT: it was written zero,
	// and every later write carries forward the stamp it read.
	took: func(m coord.PlatformMail, at coord.Stored[coord.InPositions]) coord.PlatformMail {
		m.StoredAt = at
		if m.QueuedAt.IsZero() {
			m.QueuedAt = at
		}
		return m
	},
}

// PlatformMail reads the mail queued under one key.
func (f *FleetStore) PlatformMail(ctx context.Context, key string) (coord.PlatformMail, bool, error) {
	return platformMailClass.read(ctx, f, key)
}

// CountPlatformMail counts the class's live keys over a certified pass that
// delivers each key's headers alone. A sealed body is read only of a mail read by its
// key: one the pass missed, or each where no pass came to its end ([answerUnder]).
func (f *FleetStore) CountPlatformMail(ctx context.Context) (int, error) {
	n := 0
	err := listHeadersUnder(ctx, f.js, f.positions, platformMailClass.filter, platformMailClass.name,
		func(kve jetstream.KeyValueEntry) error {
			if _, ok := coord.PlatformMailEntryOf(kve.Key()); ok {
				n++
			}
			return nil
		})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// ListPlatformMail returns every queued mail, ordered by key.
func (f *FleetStore) ListPlatformMail(ctx context.Context) ([]coord.PlatformMail, error) {
	return platformMailClass.list(ctx, f)
}

// QueuePlatformMail writes m where its key holds no record, handing back the
// one held otherwise: a read, then a create, retried on a lost race as
// ClaimIssueReport is. Its contenders are the retries of one request.
func (f *FleetStore) QueuePlatformMail(ctx context.Context, m coord.PlatformMail) (coord.PlatformMail, bool, error) {
	if err := m.ValidateQueued(); err != nil {
		return coord.PlatformMail{}, false, err
	}
	var stored coord.PlatformMail
	queued := false
	settled, err := casRetry(ctx, &f.positionTrips, "queue the platform mail "+m.Key, func() (bool, error) {
		held, found, err := platformMailClass.read(ctx, f, m.Key)
		if err != nil {
			return false, err
		}
		if found {
			stored, queued = held, false
			return true, nil
		}
		var wrote bool
		stored, wrote, err = platformMailClass.create(ctx, f, m.Key, m)
		queued = wrote
		return wrote, err
	})
	switch {
	case err != nil:
		return coord.PlatformMail{}, false, err
	case !settled:
		return coord.PlatformMail{}, false, contended("QueuePlatformMail", m.Key)
	}
	return stored, queued, nil
}

// UpdatePlatformMail writes m at m.Version; a moved or removed record is a
// lost race.
func (f *FleetStore) UpdatePlatformMail(ctx context.Context, m coord.PlatformMail) (coord.PlatformMail, bool, error) {
	if err := m.ValidateUpdate(); err != nil {
		return coord.PlatformMail{}, false, err
	}
	return platformMailClass.update(ctx, f, m.Key, m, m.Version)
}

// DeletePlatformMail removes m where it still holds at m.Version.
func (f *FleetStore) DeletePlatformMail(ctx context.Context, m coord.PlatformMail) (bool, error) {
	return platformMailClass.remove(ctx, f, m.Key, m.Version)
}
