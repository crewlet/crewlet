package coord

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// RestoreOver is the last restore onto the company's cluster that is over: every copy of every stream it wrote is whole. One record, written
// by the server that had the backup, which tells the others too: ONE THAT DIDN'T HEAR IT waits still for the end of that restore, and finds
// it here once it has the cluster back.
//
// BY THE RESTORE'S OWN ID, since the backup may hold the record of an earlier one, which says nothing of this. It is never taken back, so a
// read that comes late only has somebody ask again, and none has to be proven to be the newest.
type RestoreOver struct {
	Restore uuid.UUID `json:"restore"`
	At      time.Time `json:"at"`

	// Streams is the sequence that each stream ended at by then: a copy that ends lower isn't whole, though every server's were alike. One that
	// was made since begins anew.
	Streams map[string]uint64 `json:"streams,omitempty"`

	// Version is the store's version of the record as read. Not on the wire.
	Version uint64 `json:"-"`
}

// ErrInvalidRestoreOver refuses a record that says of no restore that it is over, or not when.
var ErrInvalidRestoreOver = errors.New("coord: the end of a restore was refused")

// MaxRestoredStreams and MaxRestoredStreamName bound [RestoreOver.Streams], for the record to stay a small value ([SmallValueBytes]). A company
// has some sixty streams, whatever it holds, and the longest name of one is half as long.
const (
	MaxRestoredStreams    = 128
	MaxRestoredStreamName = 64
)

// RecordsRestored is whether the record can hold a stream of that name: letters, digits, "-" and "_", as JSON writes each in one byte.
func RecordsRestored(name string) bool {
	return name != "" && len(name) <= MaxRestoredStreamName && !strings.ContainsFunc(name, func(c rune) bool {
		return (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_'
	})
}

// Validate refuses a record without its restore or its instant, and one of more streams than it holds.
func (r RestoreOver) Validate() error {
	switch {
	case r.Restore == uuid.Nil:
		return fmt.Errorf("%w: it needs which restore is over", ErrInvalidRestoreOver)
	case r.At.IsZero():
		return fmt.Errorf("%w: it needs when it was", ErrInvalidRestoreOver)
	case len(r.Streams) > MaxRestoredStreams:
		return fmt.Errorf("%w: it names %d streams, and it takes up to %d", ErrInvalidRestoreOver, len(r.Streams), MaxRestoredStreams)
	}
	for name := range r.Streams {
		if !RecordsRestored(name) {
			return fmt.Errorf("%w: a stream's name takes 1 to %d letters, digits, - and _, and one is %q", ErrInvalidRestoreOver, MaxRestoredStreamName, name)
		}
	}
	return nil
}

// RestoreOverClass is the record's class in the positions register.
const RestoreOverClass = "restore_over"

const restoreOverEntry = "last"

// RestoreOverKey is the record's key.
func RestoreOverKey() string { return RestoreOverEntryKey(restoreOverEntry) }

// RestoreOverEntryKey spells an entry's key in the class.
func RestoreOverEntryKey(entry string) string { return DocumentKey(RestoreOverClass, entry) }

// RestoreOverEntryOf names the entry a key holds, false for any other key.
func RestoreOverEntryOf(key string) (string, bool) {
	entry, ok := serverOf(RestoreOverClass, key)
	return entry, ok && entry == restoreOverEntry
}

// RestoresOver is the company's one record of the last restore that is over.
type RestoresOver interface {
	// RestoreOver reads it, false where none is recorded.
	RestoreOver(ctx context.Context) (RestoreOver, bool, error)

	// SetRestoreOver records r in place of any before it. Of the same restore again it writes nothing, so one whose answer was lost is
	// written again.
	SetRestoreOver(ctx context.Context, r RestoreOver) error
}
