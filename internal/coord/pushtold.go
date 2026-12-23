package coord

import (
	"context"
	"fmt"
	"regexp"
	"sync"
	"time"

	"github.com/google/uuid"
)

// WHAT A PERSON WAS TOLD ON THEIR DEVICES, or saw for themselves first: one
// record per person with a device, so that whichever node tells them next says
// nothing twice (internal/pushduty, its one writer). ONLY WHAT TELLS ONE THING
// FROM ANOTHER IS KEPT, a digest of its name and when it came to wait: what it
// says is read again from where it lives, and a person's Inbox is none of this
// register's. No age: its writer drops what waits no longer, and the record with
// the person's last device. It lives in the positions register.

// PushTold is what one person's devices need not say again.
type PushTold struct {
	// Person is whose it is, by id, and the record's entry.
	Person string `json:"person"`
	// Dated is each thing told that says when it came to wait, with that
	// instant: dated later, the same thing has something new to say. By the part
	// of the engine it waits in (personpush.Source), whose next whole answer says
	// whether it still does, and then by its entry.
	//fleettime:local only ever held against the same thing's own instant, read again where it was stamped
	Dated map[string]map[string]time.Time `json:"dated,omitempty"`
	// Before is the instant up to which everything dated was told, whether or
	// not Dated still holds it; zero while Dated never outgrew its bound.
	//fleettime:local as Dated's
	Before time.Time `json:"before,omitzero"`
	// Marked is each thing told that does not say when, held as Dated's are, with
	// its mark: a higher one has something new to say.
	Marked map[string]map[string]int64 `json:"marked,omitempty"`
	// Version is the store's version of the record as it was read. Not on the wire.
	Version uint64 `json:"-"`
}

// What a record may hold.
const (
	// MaxPushToldDated and MaxPushToldMarked are the most things a record holds,
	// at which its widest fits the register's small class. What waits on one
	// person and says when is a page of each inbox beside their questions and
	// their chat; what does not is a handful of conditions.
	MaxPushToldDated  = 256
	MaxPushToldMarked = 128

	// MaxPushToldSources is the most parts of the engine either names, and
	// MaxPushToldSourceBytes the longest one's name.
	MaxPushToldSources     = 16
	MaxPushToldSourceBytes = 16

	// PushToldEntryBytes is the length of the digest a thing is held under.
	PushToldEntryBytes = 8
)

// The shapes a source and an entry are held to, compiled at first use for the
// insight records' reason.
var (
	pushToldSourceShape = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(fmt.Sprintf(`^[a-z][a-z_]{0,%d}$`, MaxPushToldSourceBytes-1))
	})
	pushToldEntryShape = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(fmt.Sprintf(`^[A-Za-z0-9_-]{%d}$`, PushToldEntryBytes))
	})
)

// Validate refuses a record that is not the shape this file promises.
func (t PushTold) Validate() error {
	if uuid.Validate(t.Person) != nil {
		return fmt.Errorf("coord: what was told on somebody's devices must name them by id")
	}
	if !t.Before.IsZero() && t.Before.Location() != time.UTC {
		return errPushToldInstant
	}
	if err := validateTold(t.Dated, MaxPushToldDated, func(at time.Time) error {
		if at.IsZero() || at.Location() != time.UTC {
			return errPushToldInstant
		}
		return nil
	}); err != nil {
		return err
	}
	return validateTold(t.Marked, MaxPushToldMarked, func(int64) error { return nil })
}

var errPushToldInstant = fmt.Errorf("coord: a dated thing told is held with its instant, in UTC")

// validateTold holds one half of a record to its bound and its names' shapes,
// and what each thing is held with to value.
func validateTold[V any](told map[string]map[string]V, most int, value func(V) error) error {
	if len(told) > MaxPushToldSources {
		return fmt.Errorf("coord: what was told on somebody's devices waits in at most %d parts of the engine",
			MaxPushToldSources)
	}
	var held int
	for source, entries := range told {
		if !pushToldSourceShape().MatchString(source) {
			return fmt.Errorf("coord: a thing told waits in a part of the engine by name")
		}
		if held += len(entries); held > most {
			return fmt.Errorf("coord: what was told on somebody's devices holds at most %d dated things and %d "+
				"that are not", MaxPushToldDated, MaxPushToldMarked)
		}
		for entry, v := range entries {
			if !pushToldEntryShape().MatchString(entry) {
				return fmt.Errorf("coord: a thing told is held under a digest of %d characters", PushToldEntryBytes)
			}
			if err := value(v); err != nil {
				return err
			}
		}
	}
	return nil
}

// PushToldClass is the key class of these records in the positions register.
const PushToldClass = "push_told"

// PushToldKey is the key of a person's record.
func PushToldKey(person string) string { return DocumentKey(PushToldClass, person) }

// PushToldEntryOf recovers the person from a key of this class, reporting false
// for a key of another class or one this grammar did not write.
func PushToldEntryOf(key string) (string, bool) {
	segments, ok := DocumentSegments(key)
	if !ok || len(segments) != 2 || segments[0] != PushToldClass || segments[1] == "" {
		return "", false
	}
	return segments[1], true
}

// PushTolds is what the people with a device were told on it.
type PushTolds interface {
	// ListPushTold returns every person's record, ordered by person. It RAISES
	// where the store cannot be read: a writer that took that for "told
	// nothing" would tell everybody everything again.
	ListPushTold(ctx context.Context) ([]PushTold, error)

	// PutPushTold writes t at t.Version, zero for a person who has no record,
	// and answers it as it is now held; false is another writer's coming first.
	PutPushTold(ctx context.Context, t PushTold) (PushTold, bool, error)

	// DeletePushTold removes t where it still holds at t.Version.
	DeletePushTold(ctx context.Context, t PushTold) (bool, error)
}
