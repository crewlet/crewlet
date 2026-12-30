package coord

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
)

// THE HARNESS MEMORY THAT WAITS: what a run changed in its harness's own
// memory, sealed, while no node can apply it to the executor log. Whichever
// node next takes from or launches the seat applies what waits, oldest first.
//
// A RECORD IS A HEAD AND A BODY. The body is the engine's, sealed, and nothing
// here reads it. The head is what a reader needs without it: whose capture it
// is, how much waits, and every object the capture keeps in the object store
// by reference, which the object collector reads (ADR-0206). The two land in
// one write, so no body is stored whose objects nothing names.
//
// ITS OWN BUCKET, WITH NO AGE: the executor log would have an older data node
// defer the record, and a run's row goes as the run finishes.

// WHERE THE BROKER HAS ROOM FOR IT ALONE. The bucket reserves its ceiling when a
// data node makes it, after the logs and the files have theirs, and only where
// that leaves the other coordination records enough. So every writer is held to
// one ceiling by the broker, a node that cannot read the broker's room included.
// A company without the bucket keeps no queue: nothing waits, and a create is
// refused.

// ErrNoHarnessPendingRoom refuses a capture for good: the company keeps no queue
// for harness memory, or keeps a full one. Never [ErrUnavailable], which a
// store that does not answer is.
var ErrNoHarnessPendingRoom = errors.New("coord: no room for harness memory to wait")

// ErrHarnessPendingUnread is a waiting record whose key or head does not read, so
// what it names is unknown. A node's sweep removes one a day after its capture.
var ErrHarnessPendingUnread = errors.New("coord: a record of waiting harness memory does not read")

// HarnessPendings is the captures that wait. A company that keeps no queue
// answers every read and removal as an empty one does.
type HarnessPendings interface {
	// KeepsHarnessPending reports whether the company keeps a queue at all, so a
	// caller that would file sets no time aside where none could be. True may
	// still be a full one.
	KeepsHarnessPending(ctx context.Context) (bool, error)
	// HarnessPendingHeads is the head of every capture that waits, by seat,
	// then harness, then oldest first ([SortHarnessPending]). A head that is
	// missing or does not read FAILS the call, never left out: the collector
	// would delete the objects it names. One listed may be gone by its fetch.
	HarnessPendingHeads(ctx context.Context) ([]HarnessPendingHead, error)
	// ListHarnessPending is what waits of one seat's, or of every seat's where
	// handle is empty, with the records it could not read beside the heads it
	// could: for a reader that works the rest past one of them. An error is a
	// store that did not answer.
	ListHarnessPending(ctx context.Context, handle string) (HarnessPendingListing, error)
	// HarnessPending is the capture filed under id, body and all, false where
	// it no longer waits.
	HarnessPending(ctx context.Context, id HarnessPendingID) (HarnessPending, bool, error)
	// CreateHarnessPending files p where nothing waits under its id, reporting
	// whether it did. [ErrNoHarnessPendingRoom] is a refusal: p is not filed.
	// After any other error p may have been: asked again with the SAME id,
	// false says it was.
	CreateHarnessPending(ctx context.Context, p HarnessPending) (bool, error)
	// UpdateHarnessPending writes p over its record at p.Version, answering
	// the record's head as written and whether that version still held. A
	// version of zero never holds, and a p that states no FiledAt is refused:
	// the store's stamp of this write is not when the capture was filed. [ErrNoHarnessPendingRoom] leaves the record
	// as it was: a store near its ceiling may refuse a change it would take in
	// place of the old record, so a caller keeps one record's room spare.
	UpdateHarnessPending(ctx context.Context, p HarnessPending) (HarnessPendingHead, bool, error)
	// PurgeHarnessPending removes id's record at or below version, reporting
	// whether it removed one: a newer record stays. It leaves no marker, and a
	// store at its limit takes it. False too where it removed one by a request whose
	// answer was a refusal, or came to nobody: the next finds none.
	PurgeHarnessPending(ctx context.Context, id HarnessPendingID, version uint64) (bool, error)
	// PurgeUnreadHarnessPending is [HarnessPendings.PurgeHarnessPending] of a
	// record that does not read, by its key as a listing named it, which may
	// name no capture. Neither its head nor its body is opened.
	PurgeUnreadHarnessPending(ctx context.Context, u UnreadHarnessPending) (bool, error)
	// HarnessPendingBytes is what the bucket stores now, on one replica, which
	// the engine holds its bound on the company's waiting captures to.
	HarnessPendingBytes(ctx context.Context) (int64, error)
}

// HarnessPendingClass is the key class the captures are filed under.
const HarnessPendingClass = "harness_pending"

// HarnessPendingVersion is the version of the record this build writes. A
// reader meets a newer one in its head, which only ever grows fields, and
// leaves the body alone ([HarnessPendingHead.Readable]).
const HarnessPendingVersion = 2

// The bounds on what waits.
const (
	// MaxHarnessPendingCaptures is the most captures of one seat and harness
	// that wait: a day of turns that each write memory, at the thirty a day a
	// seat is declared to run (internal/executordomain's
	// LinearizableReadsPerSeatDay), rounded up to a power of two.
	MaxHarnessPendingCaptures = 32

	// MaxHarnessPendingSeatBytes is the most those captures store together:
	// the widest one (4.7 MB) beside a day of the usual, 31 of 84 KiB (Claude
	// Code's full index and a 4 KB note, sealed), is 7.4 MB.
	MaxHarnessPendingSeatBytes = 8 << 20

	// HarnessPendingMaxBytes is the queue's ceiling, reserved whole on every
	// replica: the engine's bound for a company of a hundred agent seats or
	// more (internal/engine's harnessPendingBound), and a quarter of the
	// gibibyte the coordination records grow in, so the rest keep 768 MiB.
	HarnessPendingMaxBytes = 256 << 20

	// MaxHarnessPendingBytes is the most one record stores, head and body
	// together. The widest is about 4.7 MB: a set at its two mebibytes sealed
	// and encoded, 640 changes and the base each was made from, every path
	// escaped sixfold (coordtest's WidestHarnessPending). The rest is room for
	// fields. Under [MaxValueBytes], so a leaf's read carries it back.
	MaxHarnessPendingBytes = 5 << 20

	// MaxHarnessPendingHeadBytes is the most of that a head takes. The broker
	// keeps a message's headers in 16 bits (64 KiB), the write's own beside
	// it; the widest head, [MaxHarnessPendingDatabases] at their widest, is
	// 47 KB, under three keyring keys.
	MaxHarnessPendingHeadBytes = 48 << 10

	// MaxHarnessPendingDatabases is the most databases one capture changes:
	// what a head holds at the widest path, far past the two Codex keeps. A
	// capture that changes more files the first and names the rest on its run.
	MaxHarnessPendingDatabases = 64

	// MaxHarnessPendingIDBytes bounds a turn's id, a launch's and an operation
	// id, the longest a UUID and a name (internal/statelog's
	// MaxCallerOpIDBytes).
	MaxHarnessPendingIDBytes = 128

	// MaxHarnessNameBytes and MaxHarnessPathBytes bound a harness's name and a
	// kept file's path, internal/executorkeep's own bounds, which a test holds
	// these to.
	MaxHarnessNameBytes = 32
	MaxHarnessPathBytes = 256
)

// maxHarnessPendingMillis is the last instant a key's thirteen digits hold, in
// the year 2286.
const maxHarnessPendingMillis = 9_999_999_999_999

// HarnessPendingID names one capture that waits: its seat and harness, when it
// was taken, and its operation id. TakenAt is kept to the millisecond.
type HarnessPendingID struct {
	Handle  string
	Harness string
	TakenAt time.Time
	OpID    string
}

// HarnessPendingHead is what a waiting capture states without its body.
type HarnessPendingHead struct {
	// ID is the key's, never the wire's.
	ID HarnessPendingID `json:"-"`
	// V is the version of the record, its body's shape included.
	V int `json:"v"`
	// Turn and Launch are the run's that made the changes, so a record whose
	// body this build cannot read is still settled on that run.
	Turn   string `json:"turn"`
	Launch string `json:"launch"`
	// Changes is how many files the capture changes, databases included: none
	// where a run's last take found nothing changed and waits its turn to
	// clear what an earlier take of the run left on its row.
	Changes int `json:"changes"`
	// Bytes is the body's size, which the store states as it writes it.
	Bytes int `json:"bytes"`
	// Objects is every object the record names, in its body or its head: what
	// the object collector keeps ([HarnessPendingObjects]). The one field it
	// reads, so a newer build's record keeps an object this one knows no use
	// for. [EncodeHarnessPending] states it, whatever a caller set.
	Objects []objstore.Key `json:"objects"`
	// Databases is every change of a database the capture holds. Always
	// stated, empty where there is none: a head without it does not read.
	Databases []HarnessPendingDatabase `json:"databases"`
	// Keys is every keyring key something in the record is sealed under, each
	// once and in order: what a rotation waits out before it drops one. None
	// where the capture only removes files.
	Keys []string `json:"keys,omitempty"`
	// FiledAt is when the store first held the record, BY ITS OWN CLOCK, which
	// is what the records its capture is applied beside are timed by; the ID's
	// instant is a node's, and orders the queue alone. The store stamps a
	// record filed, so only one written again states it.
	FiledAt time.Time `json:"filed_at,omitzero"`
	// Version is the store's version of the record as it was read. Not on the
	// wire.
	Version uint64 `json:"-"`
}

// Readable reports whether this build reads the record's body.
func (h HarnessPendingHead) Readable() bool { return h.V >= 1 && h.V <= HarnessPendingVersion }

// HarnessPendingDatabase is one waiting change of a database: the object its
// new content is sealed in, with that content's digest and size, or its
// removal.
type HarnessPendingDatabase struct {
	Path    string       `json:"path" untrusted:"name"`
	Digest  string       `json:"digest,omitempty"`
	Size    int64        `json:"size,omitempty"`
	Object  objstore.Key `json:"object,omitzero"`
	Removed bool         `json:"removed,omitempty"`
}

// HarnessPending is one capture that waits, whole.
type HarnessPending struct {
	HarnessPendingHead
	// Body is the capture, sealed by the engine.
	Body []byte
}

// HarnessPendingListing is what waits, as one listing read it.
type HarnessPendingListing struct {
	// Heads is every head that read, as [SortHarnessPending] orders them.
	Heads []HarnessPendingHead
	// Unread is every record whose head did not, by key.
	Unread []UnreadHarnessPending
}

// UnreadHarnessPending is a waiting record whose key or head does not read. THE
// ENGINE REMOVES ONE, so neither ever changes shape under this class
// (TestAWaitingRecordKeepsTheShapeAnOlderNodeReads). A head that reads and is of a
// newer version is no such record: it waits for a node of that build.
type UnreadHarnessPending struct {
	// Key is its key as the store holds it, and ID what the key names: zero
	// where it names no capture.
	Key string
	ID  HarnessPendingID
	// Version is the store's version of the record as it was listed.
	Version uint64
	// Err is why it does not read, naming its key.
	Err error
}

// Validate refuses a key a listing cannot have named: one outside the captures'
// own, or one with a wildcard in it, which a purge would take for every record
// it matches.
func (u UnreadHarnessPending) Validate() error {
	parts := strings.Split(u.Key, KeySeparator)
	if len(parts) < 2 || parts[0] != HarnessPendingClass ||
		slices.ContainsFunc(parts[1:], func(p string) bool { return p == "" || p == "*" || p == ">" }) {
		return fmt.Errorf("coord: %q is no key of waiting harness memory", u.Key)
	}
	return nil
}

// Whole is every head of the listing, or why one did not read: the answer for
// a reader to whom a record left out would be a record that is not there. The
// error is an [ErrHarnessPendingUnread].
func (l HarnessPendingListing) Whole() ([]HarnessPendingHead, error) {
	if len(l.Unread) > 0 {
		return nil, fmt.Errorf("%w: %w", ErrHarnessPendingUnread, l.Unread[0].Err)
	}
	return l.Heads, nil
}

// Sort puts the listing in the order its fields state.
func (l HarnessPendingListing) Sort() {
	SortHarnessPending(l.Heads)
	slices.SortFunc(l.Unread, func(a, b UnreadHarnessPending) int { return cmp.Compare(a.Key, b.Key) })
}

// SortHarnessPending orders heads by seat, then harness, then the order their
// captures were taken in: the order a seat's are applied in.
func SortHarnessPending(heads []HarnessPendingHead) {
	slices.SortFunc(heads, func(a, b HarnessPendingHead) int {
		return cmp.Or(cmp.Compare(a.ID.Handle, b.ID.Handle), cmp.Compare(a.ID.Harness, b.ID.Harness),
			a.ID.TakenAt.Compare(b.ID.TakenAt), cmp.Compare(a.ID.OpID, b.ID.OpID))
	})
}

// HarnessPendingKey is id's key, its instant in milliseconds.
func HarnessPendingKey(id HarnessPendingID) string {
	return DocumentKey(HarnessPendingClass, id.Handle, id.Harness,
		fmt.Sprintf("%013d", id.TakenAt.UnixMilli()), id.OpID)
}

// HarnessPendingIDOf is the id a key names, false for a key of another shape.
func HarnessPendingIDOf(key string) (HarnessPendingID, bool) {
	segs, ok := DocumentSegments(key)
	if !ok || len(segs) != 5 || segs[0] != HarnessPendingClass {
		return HarnessPendingID{}, false
	}
	ms, err := strconv.ParseInt(segs[3], 10, 64)
	if err != nil {
		return HarnessPendingID{}, false
	}
	id := HarnessPendingID{Handle: segs[1], Harness: segs[2], TakenAt: time.UnixMilli(ms).UTC(), OpID: segs[4]}
	if id.Validate() != nil || HarnessPendingKey(id) != key {
		return HarnessPendingID{}, false
	}
	return id, true
}

// Validate refuses an id no key is built from.
func (id HarnessPendingID) Validate() error {
	ms := id.TakenAt.UnixMilli()
	switch {
	case id.Handle == "" || !plainWithin(id.Handle, iam.MaxLogin):
		return fmt.Errorf("coord: a waiting capture names its seat's handle, at most %d plain bytes", iam.MaxLogin)
	case id.Harness == "" || !plainWithin(id.Harness, MaxHarnessNameBytes):
		return fmt.Errorf("coord: a waiting capture names its harness, at most %d plain bytes", MaxHarnessNameBytes)
	case ms <= 0 || ms > maxHarnessPendingMillis:
		return fmt.Errorf("coord: a waiting capture was taken at %v, which its key does not hold", id.TakenAt)
	case id.OpID == "" || !plainWithin(id.OpID, MaxHarnessPendingIDBytes):
		return fmt.Errorf("coord: a waiting capture names its operation id, at most %d plain bytes",
			MaxHarnessPendingIDBytes)
	}
	return nil
}

// EncodeHarnessPending is p's head as every backend stores it, its Bytes the
// body's, or why p cannot be filed. A record past [MaxHarnessPendingBytes] is
// [ErrValueTooLarge].
func EncodeHarnessPending(p HarnessPending) (string, error) {
	head := p.HarnessPendingHead
	if err := head.ID.Validate(); err != nil {
		return "", err
	}
	switch {
	case head.V != HarnessPendingVersion:
		return "", fmt.Errorf("coord: a waiting capture of version %d is not this build's to write, which writes %d",
			head.V, HarnessPendingVersion)
	case head.Turn == "" || !plainWithin(head.Turn, MaxHarnessPendingIDBytes),
		head.Launch == "" || !plainWithin(head.Launch, MaxHarnessPendingIDBytes):
		return "", fmt.Errorf("coord: a waiting capture names its turn and its launch, each at most %d plain bytes",
			MaxHarnessPendingIDBytes)
	case len(p.Body) == 0:
		return "", errors.New("coord: a waiting capture has no body")
	case len(head.Databases) > MaxHarnessPendingDatabases:
		return "", fmt.Errorf("coord: a waiting capture changes %d databases, past the %d one names",
			len(head.Databases), MaxHarnessPendingDatabases)
	case head.Changes < 0 || head.Changes < len(head.Databases):
		return "", fmt.Errorf("coord: a waiting capture of %d changes names %d databases", head.Changes,
			len(head.Databases))
	}
	paths := make(map[string]bool, len(head.Databases))
	for _, d := range head.Databases {
		if err := d.write(); err != nil {
			return "", err
		}
		if paths[d.Path] {
			return "", fmt.Errorf("coord: a waiting capture changes the database %q twice", d.Path)
		}
		paths[d.Path] = true
	}
	if head.Databases == nil {
		head.Databases = []HarnessPendingDatabase{}
	}
	// STATED EVEN WHERE EMPTY, and never the caller's, so the list and the
	// databases cannot disagree.
	head.Objects = make([]objstore.Key, 0, len(head.Databases))
	for _, d := range head.Databases {
		if !d.Removed {
			head.Objects = append(head.Objects, d.Object)
		}
	}
	head.Bytes = len(p.Body)
	// NOT ESCAPED FOR HTML, so a path's byte takes two at most, and the widest
	// head fits its header.
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(head); err != nil {
		return "", fmt.Errorf("coord: encode a waiting capture's head: %w", err)
	}
	raw := string(bytes.TrimSpace(out.Bytes()))
	key := HarnessPendingKey(head.ID)
	if err := HoldValue(key+"'s head", len(raw), MaxHarnessPendingHeadBytes); err != nil {
		return "", err
	}
	if err := HoldValue(key, len(raw)+len(p.Body), MaxHarnessPendingBytes); err != nil {
		return "", err
	}
	return raw, nil
}

// write refuses a change of a database this build does not write.
func (d HarnessPendingDatabase) write() error {
	if len(d.Path) > MaxHarnessPathBytes || !utf8.ValidString(d.Path) || strings.ContainsFunc(d.Path, unicode.IsControl) {
		return fmt.Errorf("coord: a waiting database's path %q is not text of at most %d bytes", d.Path,
			MaxHarnessPathBytes)
	}
	return d.read()
}

// read refuses a change of a database that names neither an object nor a
// removal, or both.
func (d HarnessPendingDatabase) read() error {
	switch {
	case d.Path == "":
		return errors.New("coord: a waiting database names no path")
	case d.Removed && (!d.Object.IsZero() || d.Digest != "" || d.Size != 0):
		return fmt.Errorf("coord: the waiting database %q is removed and names content", d.Path)
	case !d.Removed && (d.Object.IsZero() || !objstore.Hash(d.Digest).Valid() || d.Size < 0):
		return fmt.Errorf("coord: the waiting database %q names no object, digest and size, and is not removed", d.Path)
	}
	return nil
}

// WrittenAgain refuses p where it does not say when it was first filed, which
// its record would then lose.
func (p HarnessPending) WrittenAgain() error {
	if p.FiledAt.IsZero() {
		return fmt.Errorf("coord: the capture %s is written again and does not say when it was filed",
			HarnessPendingKey(p.ID))
	}
	return nil
}

// DecodeHarnessPendingHead reads the head stored under id at version, by a write
// the store stamped at stored: when it was filed, where it states no other. A NEWER
// build's reads too, by the fields this one knows; one that states no list of
// its objects or its databases, a database whose object its list lacks, or a
// change of a database that is neither an object nor a removal, is
// an error, since what it names cannot be told from nothing.
func DecodeHarnessPendingHead(id HarnessPendingID, raw string, version uint64, stored time.Time) (
	HarnessPendingHead, error) {

	unread := func(err error) error {
		return fmt.Errorf("coord: the head of the harness memory waiting under %s does not read: %w",
			HarnessPendingKey(id), err)
	}
	if raw == "" {
		return HarnessPendingHead{}, unread(errors.New("it has none"))
	}
	var head HarnessPendingHead
	if err := json.Unmarshal([]byte(raw), &head); err != nil {
		return HarnessPendingHead{}, unread(err)
	}
	if head.V < 1 {
		return HarnessPendingHead{}, unread(errors.New("it states no version"))
	}
	if head.Objects == nil {
		return HarnessPendingHead{}, unread(errors.New("it does not say which objects it names"))
	}
	if head.Databases == nil {
		return HarnessPendingHead{}, unread(errors.New("it does not say which databases wait"))
	}
	if slices.ContainsFunc(head.Objects, objstore.Key.IsZero) {
		return HarnessPendingHead{}, unread(errors.New("it lists an object with no key"))
	}
	for _, d := range head.Databases {
		if err := d.read(); err != nil {
			return HarnessPendingHead{}, unread(err)
		}
		if !d.Removed && !slices.Contains(head.Objects, d.Object) {
			return HarnessPendingHead{}, unread(fmt.Errorf("the database %q is in an object its list does not name",
				d.Path))
		}
	}
	// TO THE MILLISECOND ITS KEY KEEPS, whatever instant the caller named it by.
	id.TakenAt = time.UnixMilli(id.TakenAt.UnixMilli()).UTC()
	head.ID, head.Version = id, version
	if head.FiledAt.IsZero() {
		head.FiledAt = stored
	}
	head.FiledAt = head.FiledAt.UTC()
	return head, nil
}

// HarnessPendingObjects lists every object a waiting capture names, whatever
// its version: what the object collector keeps (ADR-0206). An unread store or
// head raises, never answering no objects.
func HarnessPendingObjects(ctx context.Context, pending HarnessPendings) ([]objstore.Key, error) {
	heads, err := pending.HarnessPendingHeads(ctx)
	if err != nil {
		return nil, err
	}
	var keys []objstore.Key
	for _, h := range heads {
		keys = append(keys, h.Objects...)
	}
	return keys, nil
}
