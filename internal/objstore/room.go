package objstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Room is how many more bytes the company may store under the storage limit
// whatever runs the engine sets. HELD AT WRITE TIME, here, because a store
// may keep no quota of its own (an S3-compatible bucket with none), and every
// write of the company's files passes through [Store].
type Room interface {
	// Left answers the bytes left under the limit, at or below zero once it
	// is reached, and false where no limit holds. An error is unknown, and
	// refuses the put rather than letting it past.
	Left(ctx context.Context) (int64, bool, error)

	// Took tells it a put stored n bytes, which count until a count of the
	// rows names them.
	Took(n int64)
}

// ErrStorageLimit is a put refused because the company's files reached their
// storage limit, answered inside a [*Full] so every surface refuses it as it
// refuses a store with no room.
var ErrStorageLimit = errors.New("objstore: the company's files reached their storage limit")

// storageLimitRemedy is [Full.Remedy] for the limit: the room is made by
// deleting files or by whatever runs the engine raising it.
const storageLimitRemedy = "an administrator deletes files or whatever runs the engine raises the " +
	"company's storage limit"

// limitFull is the refusal of a put past the storage limit.
func limitFull() *Full { return &Full{Remedy: storageLimitRemedy, Err: ErrStorageLimit} }

// LimitRoom holds every later put to r. Set once, as the node builds its
// store and before any put.
func (s *Store) LimitRoom(r Room) { s.room = r }

// Fits refuses n more bytes past the storage limit, as a [*Full]: for bytes
// that reach the store without passing through [Store.Put] (a presigned put),
// asked before the client is handed the address.
func (s *Store) Fits(ctx context.Context, n int64) error {
	if s.room == nil {
		return nil
	}
	left, capped, err := s.room.Left(ctx)
	switch {
	case err != nil:
		return fmt.Errorf("objstore: read the storage limit: %w: %w", ErrUnanswered, err)
	case capped && (left <= 0 || n > left):
		return limitFull()
	}
	return nil
}

// StoredBytes is the statement answering how many bytes the objects tables
// name take, each object once however many rows name it (a version carrying
// a file names the object its last version did). No argument.
func StoredBytes(tables []ReferenceTable) (string, error) {
	if len(tables) == 0 {
		return "", errors.New("objstore: a count of the bytes no table names")
	}
	parts := make([]string, 0, len(tables))
	for _, t := range tables {
		if err := t.Validate(); err != nil {
			return "", err
		}
		parts = append(parts, `SELECT `+t.Key+` AS object, `+t.Size+` AS size FROM `+t.Table+
			` WHERE `+t.Key+` IS NOT NULL`)
	}
	return `SELECT COALESCE(SUM(size), 0) FROM (` + strings.Join(parts, ` UNION `) + `)`, nil
}
