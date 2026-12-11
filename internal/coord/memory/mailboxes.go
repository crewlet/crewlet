package memory

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the seat mailbox registry ----------------------------------------- //

// Mailbox reads one record.
func (f *Fleet) Mailbox(_ context.Context, seat uuid.UUID) (coord.MailboxRecord, bool, error) {
	if seat == uuid.Nil {
		return coord.MailboxRecord{}, false, errors.New("coord/memory: a mailbox record needs a seat id")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	rec, ok := f.mailboxes[seat]
	return rec, ok, nil
}

// Mailboxes returns every record, ordered by seat id.
func (f *Fleet) Mailboxes(context.Context) ([]coord.MailboxRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]coord.MailboxRecord, 0, len(f.mailboxes))
	for _, rec := range f.mailboxes {
		out = append(out, rec)
	}
	slices.SortFunc(out, func(a, b coord.MailboxRecord) int {
		return cmp.Compare(a.Seat.String(), b.Seat.String())
	})
	return out, nil
}

// CreateMailbox writes a new record, leaving an existing one alone.
func (f *Fleet) CreateMailbox(_ context.Context, rec coord.MailboxRecord) (coord.MailboxRecord, bool, error) {
	if rec.Seat == uuid.Nil {
		return coord.MailboxRecord{}, false, errors.New("coord/memory: a mailbox record needs a seat id")
	}
	if err := rec.Check(); err != nil {
		return coord.MailboxRecord{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.mailboxes[rec.Seat]; exists {
		return coord.MailboxRecord{}, false, nil
	}
	stored := f.storeMailboxLocked(rec)
	return stored, true, nil
}

// UpdateMailbox writes a record at the version it was read at.
func (f *Fleet) UpdateMailbox(_ context.Context, rec coord.MailboxRecord) (coord.MailboxRecord, bool, error) {
	if rec.Seat == uuid.Nil {
		return coord.MailboxRecord{}, false, errors.New("coord/memory: a mailbox record needs a seat id")
	}
	if err := rec.Check(); err != nil {
		return coord.MailboxRecord{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	current, ok := f.mailboxes[rec.Seat]
	if !ok || current.Version != rec.Version {
		return coord.MailboxRecord{}, false, nil
	}
	return f.storeMailboxLocked(rec), true, nil
}

// DeleteMailbox removes a record at a version.
func (f *Fleet) DeleteMailbox(_ context.Context, seat uuid.UUID, version uint64) (bool, error) {
	if seat == uuid.Nil {
		return false, errors.New("coord/memory: a mailbox record needs a seat id")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	current, ok := f.mailboxes[seat]
	if !ok || current.Version != version {
		return false, nil
	}
	delete(f.mailboxes, seat)
	return true, nil
}

// storeMailboxLocked writes a record under the held lock with the next
// store-wide version, a mark written without its stamp taking the twin's
// stamp now, and answers as the KV backend's write does: the caller's record
// at that version, no stamp it did not carry (ADR-0208).
func (f *Fleet) storeMailboxLocked(rec coord.MailboxRecord) coord.MailboxRecord {
	f.version++
	rec.Version = f.version
	stored := rec
	if stored.Absent && stored.AbsentSince.IsZero() {
		stored.AbsentSince = stamp[coord.InMailboxes](f)
	}
	if stored.Retiring && stored.RetiringSince.IsZero() {
		stored.RetiringSince = stamp[coord.InMailboxes](f)
	}
	f.mailboxes[rec.Seat] = stored
	return rec
}
