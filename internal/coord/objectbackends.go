package coord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/jsoncarry"
)

// WHERE THE COMPANY'S FILES ARE: one record that every node goes by (ADR-0026). The first node to open an object
// store writes it, and from then on it says for all of them where a new file goes, since nodes that put files into
// different stores would split the company's between them with nothing failing.
//
// THE FILES MAY BE IN SEVERAL while somebody has them moved. internal/objstore/move holds the argument for the
// order of its steps, each of which is one write of this record at the version it was read at.

// ObjectBackends is where the company's files are.
type ObjectBackends struct {
	// In is the backend that every new file goes into.
	In ObjectBackend `json:"in"`

	// Also is each other that may still hold some, the one left last first.
	Also []ObjectBackend `json:"also,omitempty"`

	// Next is the one that new files are to go into next, nil for none. Every node that runs opens it ahead of that, and
	// looks for no file in it: it has none yet that isn't in another. So whoever named the wrong one takes it back at once.
	Next *ObjectBackend `json:"next,omitempty"`

	// Closed is whether whoever moves the files looks into the others for the last time once this is written. What
	// is put into one of them from then on is found by nobody, so nothing may come to name it
	// ([ObjectStores.ObjectBackendsStand]).
	Closed bool `json:"closed"`

	// Emptying is that what the files left behind in the store that the fleet keeps itself is taken away, nil for nothing. NO
	// ENTRY NAMES THAT STORE MEANWHILE: whoever wants the files back in it takes this out in the write that names it.
	Emptying *Emptying `json:"emptying,omitempty"`

	// Extra is what a later build keeps on the record that this one can't read.
	Extra map[string]json.RawMessage `json:"-"`

	// Version is the store's version of the record as it was read. Not on the wire.
	Version uint64 `json:"-"`
}

// ObjectBackend is one of them.
type ObjectBackend struct {
	// Settings are which one it is, as a node's file has them under `store.objects`, in JSON and with no
	// credential among them: where Told, each is there as the ${NAME} that it is kept under.
	Settings json.RawMessage `json:"settings"`

	// Told is whether they are all that a node needs to open it, whatever its own file says: the whole fleet was
	// told of it. Else a node's file named it, and only one whose file names the same can, by what that says.
	Told bool `json:"told"`

	// GivenUp is whether somebody said that it is gone for good, of one that files may still be in: what it gives back all
	// the same is copied, and nothing waits for the rest.
	GivenUp bool `json:"given_up"`

	// Extra is what a later build says of it that this one can't read.
	Extra map[string]json.RawMessage `json:"-"`
}

// Emptying is how the fleet's own store, the bucket on its broker, comes to hold nothing once the files are elsewhere. A
// provider's bucket is its owner's to empty.
type Emptying struct {
	// From is when it may begin. Until then the files can go back there and find all that they left.
	From fleettime.Deadline `json:"from"`

	// Through is the last that the store had got when it began, by the store's own count, 0 until then: all up to there goes.
	// NOBODY NAMES THAT STORE WHILE THIS STANDS, since whoever empties it may still have a request on its way that takes away
	// all of it.
	Through uint64 `json:"through"`

	// Extra is what a later build says of it that this one can't read.
	Extra map[string]json.RawMessage `json:"-"`
}

var (
	objectBackendsFields = jsoncarry.Names(ObjectBackends{})
	objectBackendFields  = jsoncarry.Names(ObjectBackend{})
	emptyingFields       = jsoncarry.Names(Emptying{})
)

// MarshalJSON writes the record with what a later build keeps on it.
func (b ObjectBackends) MarshalJSON() ([]byte, error) {
	type plain ObjectBackends
	return jsoncarry.Encode(plain(b), b.Extra)
}

// UnmarshalJSON reads the record, and keeps what this build can't read.
func (b *ObjectBackends) UnmarshalJSON(data []byte) error {
	type plain ObjectBackends
	var p plain
	extra, err := jsoncarry.Decode(data, &p, objectBackendsFields)
	if err != nil {
		return err
	}
	*b = ObjectBackends(p)
	b.Extra = extra
	return nil
}

// MarshalJSON writes it with what a later build says of it.
func (b ObjectBackend) MarshalJSON() ([]byte, error) {
	type plain ObjectBackend
	return jsoncarry.Encode(plain(b), b.Extra)
}

// UnmarshalJSON reads it, and keeps what this build can't read.
func (b *ObjectBackend) UnmarshalJSON(data []byte) error {
	type plain ObjectBackend
	var p plain
	extra, err := jsoncarry.Decode(data, &p, objectBackendFields)
	if err != nil {
		return err
	}
	*b = ObjectBackend(p)
	b.Extra = extra
	return nil
}

// MarshalJSON writes it with what a later build says of it.
func (e Emptying) MarshalJSON() ([]byte, error) {
	type plain Emptying
	return jsoncarry.Encode(plain(e), e.Extra)
}

// UnmarshalJSON reads it, and keeps what this build can't read.
func (e *Emptying) UnmarshalJSON(data []byte) error {
	type plain Emptying
	var p plain
	extra, err := jsoncarry.Decode(data, &p, emptyingFields)
	if err != nil {
		return err
	}
	*e = Emptying(p)
	e.Extra = extra
	return nil
}

// Same reports whether b is reached just as o is, whatever somebody said of either.
func (b ObjectBackend) Same(o ObjectBackend) bool {
	return b.Told == o.Told && bytes.Equal(b.Settings, o.Settings)
}

// Named is each backend that the record names: In first, and Next last.
func (b ObjectBackends) Named() []ObjectBackend {
	named := append([]ObjectBackend{b.In}, b.Also...)
	if b.Next != nil {
		named = append(named, *b.Next)
	}
	return named
}

const (
	// MaxObjectBackends is the most backends that the record names: the one the files go to, the one they come from,
	// and one more that they were on their way out of, or are to go to next, when somebody changed their mind.
	MaxObjectBackends = 3

	// MaxObjectBackendBytes is the most that [ObjectBackend.Settings] takes as stored, so that a record of as many
	// as there may be is a small value ([SmallValueBytes]).
	MaxObjectBackendBytes = 5 << 10
)

// ErrInvalidObjectBackends refuses a record that [ObjectBackends.Validate] refuses.
var ErrInvalidObjectBackends = errors.New("coord: the record of where the company's files are was refused")

// Validate refuses a record that says of no backend which one it is, or that takes too much.
func (b ObjectBackends) Validate() error {
	named := b.Named()
	switch {
	case len(named) > MaxObjectBackends:
		return fmt.Errorf("%w: it names %d object stores, and at most %d", ErrInvalidObjectBackends, len(named),
			MaxObjectBackends)
	case b.Closed && len(b.Also) == 0:
		return fmt.Errorf("%w: it closes the other object stores and names none", ErrInvalidObjectBackends)
	case b.In.GivenUp || b.Next != nil && b.Next.GivenUp:
		return fmt.Errorf("%w: it gives up an object store that files go into", ErrInvalidObjectBackends)
	case b.Emptying != nil && b.Emptying.From.IsZero():
		return fmt.Errorf("%w: it empties an object store, and doesn't say from when on", ErrInvalidObjectBackends)
	}
	for _, one := range named {
		stored, err := json.Marshal(one.Settings)
		switch {
		case err != nil || len(stored) == 0 || stored[0] != '{':
			return fmt.Errorf("%w: an object store's settings are no JSON object", ErrInvalidObjectBackends)
		case len(stored) > MaxObjectBackendBytes:
			return fmt.Errorf("%w: an object store's settings take %d bytes stored, and at most %d",
				ErrInvalidObjectBackends, len(stored), MaxObjectBackendBytes)
		}
	}
	return nil
}

// The record's class in the positions register, that of what a put asks of it, and the one entry each holds.
const (
	ObjectBackendsClass      = "object_backends"
	ObjectBackendsStandClass = "object_backends_stand"
	objectBackendsEntry      = "fleet"
)

// ObjectBackendsKey is the record's key.
func ObjectBackendsKey() string { return ObjectBackendsEntryKey(objectBackendsEntry) }

// ObjectBackendsEntryKey spells an entry's key in the record's class, whose one entry [ObjectBackendsKey] names.
func ObjectBackendsEntryKey(entry string) string { return DocumentKey(ObjectBackendsClass, entry) }

// ObjectBackendsEntryOf names the entry a key of the record's class holds, false for any other key.
func ObjectBackendsEntryOf(key string) (string, bool) {
	entry, ok := serverOf(ObjectBackendsClass, key)
	return entry, ok && entry == objectBackendsEntry
}

// ObjectBackendsStandKey is the key that [ObjectStores.ObjectBackendsStand] writes.
func ObjectBackendsStandKey() string {
	return DocumentKey(ObjectBackendsStandClass, objectBackendsEntry)
}

// ObjectStores is what the whole fleet has to agree on about the object store (ADR-0026): where its files are, how far
// they have come to where they are to be, which marks its collectors left there, and what they last found.
//
// No lock (ADR-0027): an object's key is minted for its one upload, so no writer re-uses an object the collector
// could be deleting.
type ObjectStores interface {
	// ObjectBackends reads where the company's files are, false where no node has opened a store yet. An error is
	// UNKNOWN: the caller must not open a backend it could not check.
	ObjectBackends(ctx context.Context) (ObjectBackends, bool, error)

	// SetObjectBackends writes b at the version it was read at (0: none written yet), and reports false, writing
	// nothing, where another write moved it first.
	SetObjectBackends(ctx context.Context, b ObjectBackends) (ObjectBackends, bool, error)

	// WatchObjectBackends streams the record, the marker, then the writes, of which a reader that is behind may be
	// handed the last alone. The channel closes when ctx ends or the watch stops hearing the store.
	WatchObjectBackends(ctx context.Context) (<-chan ObjectBackendsUpdate, error)

	// ObjectBackendsStand reports whether the record is still the one read at version. A node asks it once an
	// object is stored and before anything names it.
	//
	// ASKED BY A WRITE, of an entry of its own, that is taken only while the record is at version. A read may be
	// answered by a member that lost the others and has not heard of a later record: the object would be named, and
	// be in a backend that nobody looks into any more.
	//
	// ASKED OF A RECORD THAT WAS JUST READ, since versions alone are compared: once the store was put back from an
	// older copy, another record may come to the version of one that somebody still goes by.
	ObjectBackendsStand(ctx context.Context, version uint64) (bool, error)

	// FilesMove reads how far the files have come to the store that they are to be in, false where no node ever looked.
	FilesMove(ctx context.Context) (FilesMove, bool, error)

	// SetFilesMove writes m, as [ObjectStores.SetObjectBackends] does the record.
	SetFilesMove(ctx context.Context, m FilesMove) (FilesMove, bool, error)

	// CollectorMarks reads which marks the company's own collectors left: a record for each object store that they ever left
	// one in.
	CollectorMarks(ctx context.Context) ([]CollectorMarks, error)

	// SetCollectorMarks writes m as that of its store, as [ObjectStores.SetObjectBackends] does its record.
	SetCollectorMarks(ctx context.Context, m CollectorMarks) (CollectorMarks, bool, error)

	// RecordObjectCollection stores what the collector last found, an
	// opaque value its owner (internal/engine) encodes, replacing the last
	// one: the duty moves between nodes, and every node's status surface
	// reads the latest report whoever wrote it.
	RecordObjectCollection(ctx context.Context, value []byte) error

	// ObjectCollection reads the last report, false when none was ever
	// written.
	ObjectCollection(ctx context.Context) ([]byte, bool, error)
}

// ObjectBackendsUpdate is one answer of [ObjectStores.WatchObjectBackends].
type ObjectBackendsUpdate struct {
	// Backends is the record, nil where none was ever written (or on the marker).
	Backends *ObjectBackends

	// Current marks the end of what existed when the watch started; every update after it is a change.
	Current bool
}
