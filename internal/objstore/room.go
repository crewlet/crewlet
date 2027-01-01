package objstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Room is the company's storage limit as this node holds it (ADR-0199). HELD
// AT WRITE TIME, here, because a store may keep no quota of its own (an
// S3-compatible bucket with none), and every write of the company's files
// passes through [Store].
type Room interface {
	// Hold opens a hold for bytes about to move, nil where no limit holds.
	// An error is unknown, and refuses the bytes rather than letting them
	// past.
	Hold(ctx context.Context) (Hold, error)

	// Reserved tells the room the upload reservation ledger as it was read
	// or written at revision, by a question sent at asked: its live holds'
	// bytes, counted while held reports the last of them still holds, as the
	// ledger's reader judges it on the fleet's time (ADR-0203). Of two on
	// their way at once the higher revision stands, and else the later.
	Reserved(asked time.Time, revision uint64, bytes int64, held func() bool)

	// Named counts n bytes a record named out of a reservation: stored, they
	// count until a count of the rows names them.
	Named(n int64)
}

// Hold is room taken for bytes on their way into the store. TAKEN UNDER THE
// ROOM'S LOCK as the bytes move, so two writers cannot both take the last of
// it; ended once, by whichever of Stored and Release comes first.
type Hold interface {
	// Take holds n more bytes, false (taking nothing) where the company is
	// at its limit or n would pass it.
	Take(n int64) bool

	// Stored ends the hold with what it took stored, which counts until a
	// count of the rows names it.
	Stored()

	// Release ends the hold with nothing it took stored.
	Release()
}

// Held is a [Hold] as a writer uses it. The zero Held is no limit, which
// takes anything.
type Held struct{ h Hold }

// Take holds n more bytes, refused as a [*Full] where they would pass the
// limit, or where the company is at it.
func (h Held) Take(n int64) error {
	if h.h == nil || h.h.Take(n) {
		return nil
	}
	return limitFull()
}

// Stored ends the hold with what it took stored.
func (h Held) Stored() {
	if h.h != nil {
		h.h.Stored()
	}
}

// Release ends the hold with nothing it took stored; after Stored, nothing.
func (h Held) Release() {
	if h.h != nil {
		h.h.Release()
	}
}

// ErrStorageLimit is a put refused because the company's files reached their
// storage limit, answered inside a [*Full] so every surface refuses it as it
// refuses a store with no room.
var ErrStorageLimit = errors.New("objstore: the company's files reached their storage limit")

// storageLimitRemedy is [Full.Remedy] for the limit: the room is made by
// deleting files or by whatever runs the engine raising it.
const storageLimitRemedy = "an administrator deletes files or whatever runs the engine raises the " +
	"company's storage limit"

// limitFull is the refusal of bytes past the storage limit.
func limitFull() *Full { return &Full{Remedy: storageLimitRemedy, Err: ErrStorageLimit} }

// LimitRoom holds every later put to r. Set once, as the node builds its
// store and before any put or [Store.Unlimited].
func (s *Store) LimitRoom(r Room) { s.room = r }

// Hold opens a hold on the storage limit for bytes that reach the store
// without passing through its put: an upload intent's, taken before its
// reservation is written and released once the room counts the reservation.
func (s *Store) Hold(ctx context.Context) (Held, error) {
	if s.room == nil {
		return Held{}, nil
	}
	h, err := s.room.Hold(ctx)
	if err != nil {
		return Held{}, fmt.Errorf("objstore: read the storage limit: %w: %w", ErrUnanswered, err)
	}
	return Held{h: h}, nil
}

// Reserved tells the storage limit what the upload reservation ledger holds
// ([Room.Reserved]).
func (s *Store) Reserved(asked time.Time, revision uint64, bytes int64, held func() bool) {
	if s.room != nil {
		s.room.Reserved(asked, revision, bytes, held)
	}
}

// Named tells the storage limit that a record named n bytes a reservation
// held ([Room.Named]).
func (s *Store) Named(n int64) {
	if s.room != nil {
		s.room.Named(n)
	}
}

// Unlimited is this store with its puts held to no storage limit, for bytes
// the limit already holds or never counts (ADR-0199): an upload's, which its
// reservation holds, and a maintenance rewrite of what the rows already name.
func (s *Store) Unlimited() *Store {
	u := *s
	u.room = nil
	return &u
}

// Amount is so many objects, and the bytes that they take.
type Amount struct {
	Objects int
	Bytes   int64
}

// Add has a be that many objects more, which take bytes.
func (a *Amount) Add(objects int, bytes int64) {
	a.Objects += objects
	a.Bytes += bytes
}

// Stored is the statement answering how many objects tables name and how many
// bytes they take, each object once however many rows name it (a version
// carrying a file names the object its last version did). No argument.
func Stored(tables []ReferenceTable) (string, error) {
	if len(tables) == 0 {
		return "", errors.New("objstore: a count of the objects no table names")
	}
	parts, once := make([]string, 0, len(tables)), ""
	if len(tables) == 1 {
		once = `DISTINCT ` // There is no UNION to do it.
	}
	for _, t := range tables {
		if err := t.Validate(); err != nil {
			return "", err
		}
		parts = append(parts, `SELECT `+once+t.Key+` AS object, `+t.Size+` AS size FROM `+t.Table+
			` WHERE `+t.Key+` IS NOT NULL`)
	}
	return `SELECT COUNT(*), COALESCE(SUM(size), 0) FROM (` + strings.Join(parts, ` UNION `) + `)`, nil
}
