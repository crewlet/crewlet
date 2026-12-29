package coord

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/jsoncarry"
)

// THE MARKS THAT THE COMPANY'S OWN COLLECTORS LEFT in an object store that others may reach ([ObjectStores.CollectorMarks],
// ADR-0027). One that is there and that this record doesn't name was left by another company's, or by those of a copy of
// this one, whose record is as this one was when the copy was made.

// CollectorMarks is which marks they left in one store.
type CollectorMarks struct {
	// Store is the store's name, as the engine calls it: which one it is, and not how that is reached.
	Store string `json:"store"`

	// Marks is what each was left under, the oldest first, at most [MaxCollectorMarks].
	Marks []uuid.UUID `json:"marks"`

	// Extra is what a later build says of them that this one can't read.
	Extra map[string]json.RawMessage `json:"-"`

	// Version is the store's version of the record as it was read. Not on the wire.
	Version uint64 `json:"-"`
}

// MaxCollectorMarks is how many marks a record keeps: more than are in the store at a time, since one that was taken away
// may still be listed for a while, and one whose put wasn't answered may still come.
const MaxCollectorMarks = 32

var collectorMarksFields = jsoncarry.Names(CollectorMarks{})

// MarshalJSON writes the record with what a later build keeps on it.
func (m CollectorMarks) MarshalJSON() ([]byte, error) {
	type plain CollectorMarks
	return jsoncarry.Encode(plain(m), m.Extra)
}

// UnmarshalJSON reads the record, and keeps what this build can't read.
func (m *CollectorMarks) UnmarshalJSON(data []byte) error {
	type plain CollectorMarks
	var p plain
	extra, err := jsoncarry.Decode(data, &p, collectorMarksFields)
	if err != nil {
		return err
	}
	*m = CollectorMarks(p)
	m.Extra = extra
	return nil
}

// ErrInvalidCollectorMarks refuses a record that [CollectorMarks.Validate] refuses.
var ErrInvalidCollectorMarks = errors.New("coord: the record of a collector's marks was refused")

// Validate refuses a record of no store or of one with a name past any that [ObjectBackend.Settings] can say, of too many
// marks, or of one that was left under nothing.
func (m CollectorMarks) Validate() error {
	switch {
	case m.Store == "" || TextBytes(m.Store) > MaxObjectBackendBytes:
		return fmt.Errorf("%w: it needs the name of the object store that they are in, of at most %d bytes as stored",
			ErrInvalidCollectorMarks, MaxObjectBackendBytes)
	case len(m.Marks) > MaxCollectorMarks:
		return fmt.Errorf("%w: it has %d, and at most %d", ErrInvalidCollectorMarks, len(m.Marks), MaxCollectorMarks)
	case slices.Contains(m.Marks, uuid.Nil):
		return fmt.Errorf("%w: one of them was left under nothing", ErrInvalidCollectorMarks)
	}
	return nil
}

// CollectorMarksClass is the records' class in the positions register.
const CollectorMarksClass = "collector_marks"

// CollectorMarksEntry names the record of the marks in the object store called store: its digest, since a store's name is
// longer than a key may be.
func CollectorMarksEntry(store string) string {
	sum := sha256.Sum256([]byte(store))
	return hex.EncodeToString(sum[:])
}

// CollectorMarksKey spells the key of the record that [CollectorMarksEntry] names entry.
func CollectorMarksKey(entry string) string { return DocumentKey(CollectorMarksClass, entry) }

// CollectorMarksEntryOf names the entry a key of the class holds, false for any other key.
func CollectorMarksEntryOf(key string) (string, bool) {
	entry, ok := serverOf(CollectorMarksClass, key)
	if sum, err := hex.DecodeString(entry); !ok || err != nil || hex.EncodeToString(sum) != entry || len(sum) != sha256.Size {
		return "", false
	}
	return entry, true
}
