// Package objstore is the fleet's object store: bytes too large to carry in a
// replicated row, kept in a store every node reaches, one object per upload.
//
// # What is replicated, and where the bytes go
//
// ADR-0026. Everything the company has to agree on — that a file exists, what
// it is called, which project it is in, which object holds its bytes and what
// those bytes hash to — stays in the replicated estate, held whole on every
// data node and derived from a state log like any other row. The BYTES go to
// a [Backend]: the fleet's own NATS JetStream object store by default
// (natsobj), replicated across the broker's members exactly as every stream
// is, or an S3-compatible bucket (s3obj) where the deployment has one. Either
// is one store the whole fleet shares, so no node decides on its own what to
// hold, fetch or repair — the backend does the copies.
//
// THERE ARE SEVERAL WHILE THE FILES ARE MOVED ([Keeping]): a put goes into one
// of them, a read asks each that may hold the object, a delete removes it from
// all, and only whoever moves the files copies any (internal/objstore/move).
//
// # One object per upload, under a key minted for it
//
// An upload is streamed into ONE object under a [Key] minted for that upload
// alone — a UUIDv7, so it carries the instant it was minted and is never
// minted twice — and the row that records the file names the [Object]: the
// key, the SHA-256 of the whole content and its size. A key is never derived
// from the content: content addressing was what made two files share a
// stored copy, and a shared copy is one a writer can be re-using at the moment
// the collector deletes it. A key named by one write and no other has no such
// moment, which is what lets a deletion take no lock (ADR-0027) — and it is
// why the rule is written as "a key is named only by the write that uploaded
// it": a gesture that named an existing key from a second write would bring
// the race back.
//
// What it costs is that nothing is shared: a file written twice with the same
// bytes is two objects, and a moved file is uploaded again. The seat's own
// write skips content the file already holds, and the collector deletes the
// object a write replaced at its next pass once that object is past the
// grace — which is measured from the object's upload, never from its
// replacement, so a replaced object older than a day goes within the hour.
//
// # Every read is checked against the row
//
// [Store.Open] hashes and counts every byte it hands out against the row's
// [Object] and HOLDS BACK THE BYTE THAT COMPLETES THE FILE until the whole of
// it is verified, so no reader — a download, a backup — is ever handed the
// end of a file whose content is not the one recorded: a download of a
// damaged object ends short of its Content-Length rather than whole.
//
// # The backend is dumb; the store is not
//
// A [Backend] is a streaming store of opaque names: a put reads its reader to
// io.EOF itself (through [Fill]) and leaves nothing findable when it fails, a
// get refuses a context with no deadline rather than pick a bound of its own,
// and a listing never hands back a name it cannot date ([ErrUndated]). What a
// name means is this package's grammar and the collector's judgement, never a
// backend's. Everything judged about bytes lives in [Store]: it mints the key,
// hashes and counts on the way in, and bounds each read by [ReadBudget] and
// [Stall]. Ordered listing ([Ranged]), batch delete ([BatchDeleter]), direct
// uploads ([Presigner]) and usage ([Reserver]) are capabilities a backend may
// advertise, each certified by objstoretest, never verbs every backend owes.
// A full store is a refusal ([Full]) carrying the backend's own remedy, never
// a failure to retry. [MiBPace] is the one floor every transfer is held to, so
// no bound is retuned out from under another.
//
// # The buffers a put holds
//
// A backend holds what a put sends in buffers of its own, and every buffer is
// taken from its backend's node-wide [Buffers], whose whole the node's memory
// lines count (each backend's BufferBytes, internal/nodebudget): the s3
// backend's first part of each upload (its later parts are spares, taken only
// while free), the broker's one message of each put. A take is charged what
// it allocates: a whole part or message, or one byte past what the body says
// it holds ([MostOf]; a put through [Store] says at most its limit), the byte
// that shows it ended. It is given back once the buffer is freed, after the
// last request that may still name it, so an upload in parts holds its first
// for its whole life. Takes wait in arrival order, so a whole part waiting is
// never passed by small puts behind it.
//
// NO TAKE IS NESTED. A put takes once, before it reads its body, and no body
// a put reads makes a put of its own: every caller's is bytes in memory, a
// file, a request's body, a pipe from a box's sealer or another backend's get
// (a migration's copy). A body that put from inside its own read could wait
// for a share behind the one its put holds, and an exhausted budget would
// never free. A share lives as long as its put: the backend's side is held to
// [Stall] and each request's [MiBPace] budget; the body's side to its caller,
// whose context ends the put at its next read ([ContextReader]) and whose
// bodies are paced (an upload's at [MiBPace]) or the node's own.
//
// # Served reads wait their turn
//
// A read whose bytes go to an outside client goes through [Store.OpenServed]
// and a backend's [Served] get, which the serving surfaces' interfaces name:
// a client paces it, and nothing the engine's own work waits for, neither a
// connection nor a buffer, is held at that pace. On s3 it is ONE STREAMING
// REQUEST holding one connection and no buffer.
//
// ONE ADMISSION FOR EVERY BACKEND: at most [ServedReads] stream per node, and
// more wait their turn in arrival order, for as long as their caller waits
// (its context ends the wait, and nothing else does), each budget and stall
// watchdog starting at the turn. Each backend's served term counts what that
// many hold (its BufferBytes), and [StreamedGzips] of them a compressor
// ([Store.TakeGzip]). s3's served transport is capped at the same count, so a
// request never waits a second time inside it.
//
// A TURN WAITED FOR IS NEITHER A STALL NOR SPENT BUDGET ([WaitingTurn]): every
// budget ([WithBudget], each read's [ReadBudget] and each s3 request's) and
// every stall watchdog counts from the moment the request has its connection.
// A queue is the backend's order, never the backend stopping; judged from the
// open, a download was ended a minute into its wait, an accidental cap on the
// queue. Shedding load, if it is ever wanted, is an explicit admission limit
// that refuses at once, never a deadline that happens to run out in a queue.
//
// THE HOOK RIDES THE CONTEXT, NOT [Backend]: the wait happens inside the HTTP
// transport, which sees only the request and its context, and one request
// belongs to a nest of budgets (an s3 request's inside a Store read's), each
// of which must not count it. The context is what carries a request's place
// in that nest down to the transport; a method on the backend would have to
// map each transport request back to its read.
//
// # What checking every byte costs, measured
//
// A put hashes every byte it stores and a read every byte it hands out, once
// each, so ONE STREAM'S VERIFIED THROUGHPUT IS BOUNDED BY THE NODE'S SHA-256
// RATE, whatever the backend — and a verified read costs the backend's stream
// plus that hash, byte for byte, since the two run one after the other.
// `make bench` measures it (internal/objstore/objstoretest's Bench; each
// backend's package doc keeps its own figures). On four vCPUs of a KVM Intel
// Xeon at 2.1 GHz with SHA instructions, Go 1.27.2, 2026-10-10: SHA-256
// itself ran at 1.27–1.33 GB/s (BenchmarkHashOf); a verified whole read of
// 16 MiB at 536–621 MB/s from the broker's member and from the S3 fake over
// https, where the same backends' unverified streams ran at 776–1,423 MB/s;
// and eight verified reads at once at 1.2–1.7 GB/s together. On four vCPUs of
// a Xeon WITHOUT SHA instructions BenchmarkHashOf measured 324–353 MB/s, and
// every verified stream there is held to that. Every read figure here, and in
// each backend's doc, is WARM — of an object written moments before, read
// from memory rather than from a disk or a provider's colder storage — so it
// is the most a read gets rather than what every read does. Either way
// [MiBPace]'s floor, about 35 KB/s, is four orders of magnitude under one
// healthy stream, and eight downloads at 60 MB/s each spend under half of one
// core on hashing — about one and a third on a CPU without the instructions.
//
// # The company's storage limit
//
// ADR-0199. Whatever runs the engine may hold the company's files to one byte
// limit, and every put through a [Store] takes its room as its bytes move
// ([Room]), under the room's lock so puts at once never share the last of it:
// refused as a [*Full] past it, since a store need not hold a quota of its
// own. What is used is counted from the rows that name objects
// ([StoredBytes]), never by listing the store, plus what reservations hold.
// Bytes a reservation already holds, and rewrites of what the rows already
// name, go through [Store.Unlimited].
//
// # The inventory is the estate
//
// Which objects SHOULD exist is not a list this package keeps: every row that
// refers to an object names it, and the declared tables
// (internal/objstore/references) are the whole inventory. Each declared table
// is Required, Retired, Derived or Expendable (ADR-0081): all four keep the
// objects their rows name from collection, and only a Required table's are
// audited, and copied, counted or asked after by a backup — any other's
// bytes ride a `nats` backup's stream snapshot uncounted, like anything else
// the bucket holds — while a store move copies a Required table's objects and
// a Derived one's. The first Derived objects are a repository's published
// layers, which one Gitlet node builds and every other installs only once it has
// checked them, and which a restore leaves to be published again (ADR-0091).
// The collector (internal/objstore/collect) deletes what
// nothing names once it is past a grace measured both from when the backend
// stored it and from when its key was minted — and [RecordWithin] is the bound
// on the write that names a key that makes the second of those safe. It also
// abandons, past the same grace, the uploads a backend began and never
// finished ([Backend.Pending]), which no listing of the objects shows.
//
// A REQUIRED DECLARATION ALSO NAMES ITS LOG, and how one record of it names
// objects ([ReferenceTable.Records], the domain's own decoder): a backup
// restores a copy of the rows and replays the log from the copy's position, so
// what it owes is what the copy names AND what every record it replays names
// (ADR-0082). The collector reads rows alone and never the log.
//
// # The clock skew every rule is held to
//
// [AssumedClockSkew] bounds every rule that judges an instant one machine
// stamped by another machine's clock: collect.PendingGrace against
// [RecordWithin] (a key's mint instant on the collector's clock); gitlet's
// RetireGrace, PruneGrace, PushDaysKept and holds; sandbox's capture, standby,
// box-read, ledger, handed-lapse and row-timed waits; statelog's ages; signedask's
// channels; and authapi's mark of an issuer's disable. Each is argued at its rule
// or in docs/guides/deployment.md. What the coordination store stamps is not
// among them: it is judged on its own bucket's clock (ADR-0210). Nor is what a
// backend stamps, an object's Written or an upload's Started: the collector
// judges each on the backend's own clock ([Backend.Clock]).
package objstore

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Hash is a SHA-256 digest of some bytes, as lowercase hex: the whole content
// of a file, as its row records it and every read is checked against.
//
// NOT A NAME. An object is stored under its [Key]; a digest says what the
// bytes are, never where they are.
type Hash string

// ErrBadHash is a string that is not a SHA-256 digest.
var ErrBadHash = errors.New("objstore: not a SHA-256 digest")

// HashOf is the digest of b.
func HashOf(b []byte) Hash {
	sum := sha256.Sum256(b)
	return Hash(hex.EncodeToString(sum[:]))
}

// ParseHash accepts a digest, refusing anything else by name.
func ParseHash(s string) (Hash, error) {
	h := Hash(s)
	if !h.Valid() {
		return "", fmt.Errorf("%w: %q", ErrBadHash, s)
	}
	return h, nil
}

// Valid reports whether h is sixty-four lowercase hex digits.
func (h Hash) Valid() bool {
	if len(h) != sha256.Size*2 {
		return false
	}
	for _, c := range []byte(h) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Key names one object: a UUIDv7 minted for the upload that stored it.
//
// RANDOM, so no two uploads share a name, which lets the collector delete
// without a lock. TIME-ORDERED, carrying its minting instant ([Key.Minted]),
// so a write naming a key too old to name safely is refused ([RecordWithin])
// with no field beside it.
//
// ONE SPELLING: [ParseKey] accepts only the canonical lowercase version 7
// UUID (no upper case, `urn:uuid:`, braces, bare hex, other versions). A
// second spelling would be a second name in the store, one the collector may
// not judge.
type Key uuid.UUID

// ErrBadKey is a string that is not an object key.
var ErrBadKey = errors.New("objstore: not an object key")

// KeyAt mints a key at t: its first forty-eight bits are t in milliseconds,
// and the rest random but for the version and variant bits.
//
// THE INSTANT IS AN ARGUMENT because the store mints on its own clock
// ([NewStoreAt]) — the key's minting instant is what a write and the
// collector judge its age by, so a test of either has to be able to mint one
// at the instant its clock says. The library's own v7 constructor reads the
// wall clock and nothing else.
func KeyAt(t time.Time) Key {
	var k Key
	ms := t.UnixMilli()
	if ms < 0 {
		ms = 0
	}
	var stamp [8]byte
	binary.BigEndian.PutUint64(stamp[:], uint64(ms))
	copy(k[:6], stamp[2:])
	// crypto/rand.Read never fails: it crashes the program rather than
	// answer fewer random bytes than asked.
	_, _ = rand.Read(k[6:])
	k[6] = k[6]&0x0f | 0x70 // version 7
	k[8] = k[8]&0x3f | 0x80 // the RFC 4122 variant
	return k
}

// ParseKey accepts the canonical spelling of an object key, refusing every
// other by name.
func ParseKey(s string) (Key, error) {
	u, err := uuid.Parse(s)
	switch {
	case err != nil:
		return Key{}, fmt.Errorf("%w: %q: %w", ErrBadKey, s, err)
	case u.String() != s:
		return Key{}, fmt.Errorf("%w: %q is not the canonical lowercase spelling of one", ErrBadKey, s)
	case u.Version() != 7 || u.Variant() != uuid.RFC4122:
		return Key{}, fmt.Errorf("%w: %q is not a version 7 UUID", ErrBadKey, s)
	}
	return Key(u), nil
}

// String is the key's canonical spelling.
func (k Key) String() string { return uuid.UUID(k).String() }

// IsZero reports whether k is no key — what a row that names no object
// carries.
func (k Key) IsZero() bool { return k == Key{} }

// Compare orders two keys as their canonical spellings sort: -1, 0 or +1.
//
// THE SPELLING'S ORDER AND THE BYTES' ORDER ARE ONE ORDER, because the
// canonical form is lowercase hex with its dashes at fixed places and every
// hex digit sorts below every letter in it, so each digit sorts as the nibble
// it spells. That one order is how a backend that lists in order lists the
// names keys are stored under ([Ranged]), how a table's key column sorts them
// — a keyset page of it, which SQL orders by the spelling, walks keys in
// exactly this order — and so a range of keys a pass holds in memory can be
// matched against either.
func (k Key) Compare(o Key) int { return bytes.Compare(k[:], o[:]) }

// Minted is the instant the key was minted at, to the millisecond, in UTC.
func (k Key) Minted() time.Time {
	var stamp [8]byte
	copy(stamp[2:], k[:6])
	return time.UnixMilli(int64(binary.BigEndian.Uint64(stamp[:]))).UTC()
}

// MarshalText is the key's canonical spelling; the zero key has none.
func (k Key) MarshalText() ([]byte, error) {
	if k.IsZero() {
		return nil, fmt.Errorf("%w: the zero key names no object", ErrBadKey)
	}
	return []byte(k.String()), nil
}

// UnmarshalText reads a key strictly ([ParseKey]).
func (k *Key) UnmarshalText(text []byte) error {
	parsed, err := ParseKey(string(text))
	if err != nil {
		return err
	}
	*k = parsed
	return nil
}

// Namespace is what every object's name begins with in a backend: the engine's
// own corner of the store.
//
// A NAMESPACE RATHER THAN THE BARE KEY, so the collector claims only names the
// engine wrote: an S3 bucket shared with another application under an empty
// prefix may hold objects named by UUIDs of its own, and a bare key would make
// every one of them look like the engine's. The backup's copy of an S3 store
// keeps the same layout, so it restores with one sync.
const Namespace = "files/"

// Name is the name k's object is stored under in a backend.
func (k Key) Name() string { return Namespace + k.String() }

// KeyOfName reads a backend name back as a key, refusing a name that is not
// one the store would have written — which is what the collector judges by.
func KeyOfName(name string) (Key, error) {
	rest, ok := strings.CutPrefix(name, Namespace)
	if !ok {
		return Key{}, fmt.Errorf("%w: %q is not under %q", ErrBadKey, name, Namespace)
	}
	return ParseKey(rest)
}

// Object is one stored object as a row names it: its key, and the digest and
// size of the bytes the upload streamed into it.
//
// THE ROW CARRIES THE DIGEST, never the backend: a bucket cannot hold a
// whole-object SHA-256 for an upload sent in parts, and a reader trusting a
// backend's own account of its bytes would be trusting the thing it is
// checking. [Store.Open] checks every byte against this.
//
// THE KEY IS OMITTED WHEN ZERO rather than refused at encoding: a zero Object
// is a value an operation's body may carry and must cross a wire, and what
// refuses it is [Object.Validate] wherever an object is named — a key that is
// present, though, is only ever its canonical spelling ([Key.MarshalText]).
type Object struct {
	Key  Key   `json:"key,omitzero"`
	Hash Hash  `json:"hash"`
	Size int64 `json:"size"`
}

// Validate refuses an object a row could not name: no key, a digest that is
// not one, or a negative size.
func (o Object) Validate() error {
	switch {
	case o.Key.IsZero():
		return fmt.Errorf("%w: an object names no key", ErrBadKey)
	case !o.Hash.Valid():
		return fmt.Errorf("%w: the object's digest %q", ErrBadHash, o.Hash)
	case o.Size < 0:
		return fmt.Errorf("objstore: an object of %d bytes", o.Size)
	}
	return nil
}

// RecordWithin is how long after its key was minted a write may still name an
// object: the write is refused once the key is older than this by the clock
// of the node deciding it (tracker's PutFile).
//
// The collector deletes an object no row names once past a grace
// (collect.PendingGrace). Unbounded, a write naming an old key could land
// AFTER a collection pinned the estate, naming bytes just deleted. With this
// bound a key the collector judges can no longer be named: the grace exceeds
// this by more than twice [AssumedClockSkew]. TWELVE HOURS: half the
// collector's day, above the slowest accepted upload (worklet.MaxFileBytes at
// the [MiBPace] floor: 8.5 hours, plus the write after). One test in
// internal/objstore/references pins both inequalities.
const RecordWithin = 12 * time.Hour

// AssumedClockSkew is the most any node's clock (or that of the broker member
// leading the position register) may stand from the fleet's, the median of
// the data nodes' clocks: what the `clock_skew` alarm raises past, and the
// bound under every rule judging an instant one machine stamped by another's
// clock (the package doc lists them). Any TWO held machines differ by up to
// TWICE it, so each margin takes twice it. Every node is measured (ADR-0201);
// an external NATS server not leading the register is not: run NTP on all. AN
// HOUR: further off means no NTP, and the doubled hour fits every margin.
const AssumedClockSkew = time.Hour

// identifier is what a declared table or column may be spelled as, since each
// is written into a statement.
var identifier = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

// ReferenceTable is a replicated table whose rows keep objects alive: every
// non-NULL value in its Key column names an object the company refers to,
// and the row beside it says what that object's bytes must be.
//
// DECLARED BY THE CONSUMER that owns the table, and collected in one list
// (internal/objstore/references) that the collector, its audit and the backup
// build their queries from. A table naming objects but missing from that list
// destroys data: its objects read as unreferenced and are collected a day
// after they were written, so a test holds the list against the schema. Every
// declaration states its [Standing].
type ReferenceTable struct {
	// Domain is the state log whose applier writes the table. A pass must
	// be current on THAT log before it may call an object unnamed, so the
	// declaration says which one — and a declared table whose domain this
	// node reads no estate of is refused rather than read as empty.
	Domain string

	Table string

	// Key is the column naming the object — NULL on a row that names
	// none, which every statement here leaves out; Hash and Size are the
	// columns holding what its bytes must hash to and how many there are,
	// which the backup verifies its copy against.
	Key  string
	Hash string
	Size string

	// Owner is the columns that say which row names an object, in the
	// order a person reads them — a project and a path — so a lost object
	// is reported as the file it belonged to rather than as a key nobody
	// can look up.
	Owner []string

	// Standing is whether the rows are references the company is owed
	// ([Required]: kept from collection, audited, accounted for by every
	// backup, copied by a store move), retired ones whose rows only keep
	// their objects from collection for a grace ([Retired]), or derived ones
	// naming objects the engine can build again, kept from collection while
	// a row names them and copied by a store move, and nothing else
	// ([Derived]), or expendable ones naming objects a reader goes on
	// without, kept from collection while a row names them and nothing else
	// ([Expendable]). Stated by every declaration — see [Standing] for why
	// there is no default.
	Standing Standing

	// Log is the stream of the state log whose applier writes the table —
	// Domain's log, by its stream name — and Deferred the table where that
	// domain's applier keeps the records of it this node could not apply
	// yet (statelog's DeferredTable).
	//
	// WHAT A BACKUP READS PAST ITS STORE COPY (internal/backup, ADR-0082): a
	// restore brings the copy back and replays that log from the copy's
	// position — and a build that can read a deferred record applies it —
	// so the objects the restored rows name include every object a record
	// of either names. A Required table states both
	// ([ReferenceTable.ValidateLog]); any other may leave them empty, since no
	// backup carries its objects (ADR-0081).
	Log      string
	Deferred string

	// Records reads ONE record of Log (its body, opened from the signed frame
	// and verified under the fleet keyring: recordseal's Verifier, ADR-0031)
	// and answers every row of THIS table it writes: the row
	// ([RecordReference.NamedBy], spelled with [JoinOwner]) and the object it
	// names once applied, or none for a row left naming nothing. Nil for a
	// record writing no row of the table; [ErrRecordUnreadable] (wrapped) for
	// one this build cannot read that may write one.
	//
	// THE DECLARING DOMAIN'S OWN DECODE, shared with its applier and held to
	// it by the domain's test. WHETHER an unreadable record MAY write the
	// table is answered from what every build reads of it (the tracker's kind
	// and stated scope), never from this build's applier.
	Records func(payload []byte) ([]RecordReference, error)
}

// RecordReference is what one record of a declared table's log writes into
// one row of the table.
type RecordReference struct {
	// NamedBy is the row, as [ReferenceTable.ScanReferences] spells it:
	// [JoinOwner] over the declaration's owner values.
	NamedBy string

	// Object is what the row names once the record applies, where Names.
	Object Object

	// Names is false for a record that leaves the row naming no object — a
	// removal.
	Names bool
}

// ErrRecordUnreadable is a record of a declared table's log that this build
// cannot read and that may write the table — a newer build's, or one of a kind
// this build has never heard of. A backup refuses rather than guesses, since
// the record may name an object the restore needs (internal/backup).
var ErrRecordUnreadable = errors.New("objstore: a log record this build cannot read may name an object")

// JoinOwner is how a row's owner values read as one name — "/" between them, in
// the order a declaration's Owner columns list them: a project and a path.
//
// THE ONE JOIN: [ReferenceTable.ScanReferences] spells a row's name with it
// and a domain's [ReferenceTable.Records] spells a record's with it, so the
// two can never be spelled two ways. A function rather than a method on the
// declaration because a domain's Records is a value IN its declaration, and
// reaching the declaration from inside it would be an initialisation cycle.
func JoinOwner(owner ...string) string { return strings.Join(owner, "/") }

// Standing is what a declared table's rows are to the company: references it
// is owed, retired ones kept for a grace, or derived ones the engine can
// build again (ADR-0081); every consumer reads its duties off this table:
//
//	Standing    Kept from collection  Audited  Carried by a backup  Copied by a store move  Declares a log
//	Required    yes                   yes      yes                  yes                     yes
//	Retired     yes, for its grace    no       no                   no                      no
//	Derived     yes, while named      no       no                   yes                     no
//	Expendable  yes, while named      no       no                   no                      no
//
// A backup recurs and is rarely restored, so it skips rebuildable bytes. NO
// DEFAULT: the zero value is refused ([ReferenceTable.Validate]).
type Standing string

const (
	// Required is a live reference: the object is part of something the
	// company holds — a file's bytes. It keeps the object from collection,
	// the collector's audit asks the store for it, and a backup accounts for
	// it: copied on `s3`, asked after once the bucket's stream snapshot is
	// taken on `nats`, and recorded lost where the store does not hold it.
	Required Standing = "required"

	// Retired is a reference the company has stopped relying on and keeps
	// only for a grace — a replaced object a reader that has not caught up
	// may still be fetching. It keeps the object from collection and does
	// nothing else: the audit never asks after it, and no backup copies,
	// counts or asks after it — on `nats` its bytes ride the bucket's stream
	// snapshot like any other object the bucket holds, uncounted. Its
	// domain deletes the row once the grace has passed, and the
	// collector's next pass deletes the object as it deletes any object
	// nothing names.
	Retired Standing = "retired"

	// Derived is a reference to an object the engine can build again from
	// Required rows (an index over a repository's packs): losing one costs a
	// rebuild, not data. Kept from collection while a row names it and copied
	// by a store move ([PassMove]), skipped by the audit (`objects_missing`
	// alarms lost DATA) and by backups, since a restored row naming a missing
	// object is built again; a move that cannot read one whole leaves it.
	//
	// IT OWES NO GRACE, unlike Retired: every reader goes on without it when
	// a read fails, so the domain may delete the row the moment it replaces
	// what it names (internal/objstore/references).
	Derived Standing = "derived"

	// Expendable is a reference to an object nothing is owed and nothing
	// builds again, which a reader goes on without: a box a conversation's
	// last turn left, sealed for its next turn (ADR-0204). Kept from
	// collection while a row names it, and nothing else: never audited, never
	// carried by a backup, and left behind by a store move, after which the
	// next turn starts in a new box, told why. Unlike Retired it owes no
	// grace, since its domain bounds the row's life itself; unlike Derived no
	// move copies it, since it is gigabytes a conversation may never resume.
	Expendable Standing = "expendable"
)

// Standings is every [Standing], in the order [Standing]'s table lists them.
var Standings = []Standing{Required, Retired, Derived, Expendable}

// Valid reports whether s is one of [Standings] — never the zero value.
func (s Standing) Valid() bool { return slices.Contains(Standings, s) }

// Validate refuses a declaration that cannot be read safely: no domain, no
// owner, no standing, or a table or column spelled as anything but a plain
// identifier.
func (t ReferenceTable) Validate() error {
	if strings.TrimSpace(t.Domain) == "" {
		return fmt.Errorf("objstore: %s names objects and no state log that writes it", t.Table)
	}
	if len(t.Owner) == 0 {
		return fmt.Errorf("objstore: %s names objects and no column saying whose", t.Table)
	}
	switch {
	case t.Standing == "":
		return fmt.Errorf("objstore: %s declares no Standing: set objstore.Required "+
			"(its objects are audited and a backup carries them), objstore.Retired "+
			"(they are only kept from collection until its domain deletes the row) or "+
			"objstore.Derived (an object the engine can build again: kept from "+
			"collection while named, never audited, never copied, counted or asked "+
			"after by a backup) or objstore.Expendable (an object a reader goes on "+
			"without: kept from collection while named and nothing else) — none is "+
			"a default", t.Table)
	case !t.Standing.Valid():
		return fmt.Errorf("objstore: %s declares Standing %q, which is not "+
			"objstore.Required, objstore.Retired, objstore.Derived or objstore.Expendable",
			t.Table, t.Standing)
	}
	for _, name := range append([]string{t.Table, t.Key, t.Hash, t.Size}, t.Owner...) {
		if !identifier.MatchString(name) {
			return fmt.Errorf("objstore: %q (declared by %s) is not an identifier "+
				"this package will write into a statement", name, t.Table)
		}
	}
	return nil
}

// ValidateLog refuses a Required declaration that does not say which log
// writes it, where its domain keeps the records of it it could not apply, or
// how one record of that log names its objects; no other standing needs any of
// them, since no backup carries its objects.
//
// APART FROM [ReferenceTable.Validate], which every reader of a declaration
// asks: the collector reads rows alone, never a log, and a table its suite
// declares to exercise the collection needs no reader of a log nobody writes.
// The backup asks both, and the one list's gate holds every declaration it
// carries to both (internal/objstore/references).
func (t ReferenceTable) ValidateLog() error {
	if err := t.Validate(); err != nil {
		return err
	}
	if t.Standing != Required {
		return nil
	}
	var missing []string
	if strings.TrimSpace(t.Log) == "" {
		missing = append(missing, "Log (its domain's stream)")
	}
	if !identifier.MatchString(t.Deferred) {
		missing = append(missing, "Deferred (its domain's deferred-record table)")
	}
	if t.Records == nil {
		missing = append(missing, "Records (its domain's reader of one record)")
	}
	if len(missing) > 0 {
		return fmt.Errorf("objstore: %s is Required and does not say how its log names "+
			"objects: set %s — a backup carries what the log a restore replays names, "+
			"and cannot read a log it is not told about", t.Table, strings.Join(missing, ", "))
	}
	return nil
}

// DeferredRecordsAfter is the statement answering the next n records of the
// log the declaring domain's applier deferred, in log order, its one argument
// the packed position the page before ended at (0 for the first): each one's
// position and its bytes, as the framework keeps them (statelog's
// deferred-record table, whose columns every domain's shares).
//
// A PAGE, NEVER THE TABLE: the deferred records of a node that sat out a long
// rolling upgrade are every record of a newer version and every later one
// whose scope met one, each as large as a record may be, and the framework
// walks that backlog in pages itself rather than loading it whole. The
// position is the table's INTEGER PRIMARY KEY, so each page is a seek.
func (t ReferenceTable) DeferredRecordsAfter(n int) (string, error) {
	if n <= 0 {
		return "", fmt.Errorf("objstore: a page of %d deferred records", n)
	}
	if err := t.ValidateLog(); err != nil {
		return "", err
	}
	if t.Standing != Required {
		return "", fmt.Errorf("objstore: %s is declared %s, and no backup reads the "+
			"records its log deferred", t.Table, t.Standing)
	}
	return `SELECT position, payload FROM ` + t.Deferred +
		` WHERE position > ? ORDER BY position LIMIT ` + fmt.Sprint(n), nil
}

// ObjectsAmong is the statement answering which of n given keys the table
// names, its n arguments the keys asked about. The collector asks it of a
// BATCH of the keys a backend listed, so a pass holds one batch in memory
// rather than the company's whole inventory, and each question is n seeks of
// the key column's index rather than a scan. A NULL key matches no IN list,
// so a row naming no object is never an answer.
//
// ASKED OF EVERY DECLARED TABLE, whatever its standing: a retired, derived or
// expendable row keeps its object from collection exactly as a live one does.
func (t ReferenceTable) ObjectsAmong(n int) (string, error) {
	if n <= 0 {
		return "", fmt.Errorf("objstore: a question about %d objects", n)
	}
	if err := t.Validate(); err != nil {
		return "", err
	}
	return `SELECT DISTINCT ` + t.Key + ` FROM ` + t.Table + ` WHERE ` + t.Key +
		` IN (?` + strings.Repeat(`, ?`, n-1) + `)`, nil
}

// ReferencesAfter is the statement answering the next page of at most n rows
// naming an object, in key order after its one argument (the last key of the
// page before, or "" for the first): key, digest, size, then owner columns.
//
// A KEYSET PAGE ON THE KEY COLUMN'S INDEX ([ReferenceTable.WalkOf]); NULL is
// excluded by name, since a row naming no object is no reference. ONLY FOR A
// TABLE SOME PASS WALKS (Required, or Derived for a store move: [Pass.Reads]);
// refused for a retired one. Which pass may walk which table is the walk's to
// refuse before this is built: the audit's and a backup's refuse a derived one.
func (t ReferenceTable) ReferencesAfter(n int) (string, error) {
	if n <= 0 {
		return "", fmt.Errorf("objstore: a page of %d references", n)
	}
	if err := t.Validate(); err != nil {
		return "", err
	}
	if !walked(t.Standing) {
		return "", fmt.Errorf("objstore: %s is declared %s: its rows keep objects from "+
			"collection and name none any pass is owed, so nothing walks them as "+
			"references — the audit and a backup read Required tables alone, a store "+
			"move Required and Derived ones", t.Table, t.Standing)
	}
	return `SELECT ` + t.Key + `, ` + t.Hash + `, ` + t.Size + `, ` +
		strings.Join(t.Owner, `, `) + ` FROM ` + t.Table +
		` WHERE ` + t.Key + ` IS NOT NULL AND ` + t.Key + ` > ?` +
		` ORDER BY ` + t.Key + ` LIMIT ` + fmt.Sprint(n), nil
}

// ReferencesAmong is the statement answering every row naming one of n given
// keys, its n arguments the keys asked about, each row in
// [ReferenceTable.ReferencesAfter]'s columns — so [ReferenceTable.ScanReferences]
// decodes it. A backup asks it of the keys the records past its copy name, to
// learn which the copy names too and as what, with n seeks of the key column's
// index rather than a read of the bytes it carried; a move of the objects to
// another backend, of what each one it copies has to be (internal/objstore/move).
//
// ONLY FOR A TABLE A BACKUP CARRIES ([PassBackup] — a Required one), since both
// ask what the company is owed, and refused for any other: a consumer that
// asked it of one has forgotten to leave the table out, and fails here.
func (t ReferenceTable) ReferencesAmong(n int) (string, error) {
	if n <= 0 {
		return "", fmt.Errorf("objstore: a question about %d references", n)
	}
	if err := t.Validate(); err != nil {
		return "", err
	}
	if !PassBackup.Reads(t.Standing) {
		return "", fmt.Errorf("objstore: %s is declared %s: its rows name no object a "+
			"backup carries, so nothing asks which of them it names", t.Table, t.Standing)
	}
	return `SELECT ` + t.Key + `, ` + t.Hash + `, ` + t.Size + `, ` +
		strings.Join(t.Owner, `, `) + ` FROM ` + t.Table +
		` WHERE ` + t.Key + ` IN (?` + strings.Repeat(`, ?`, n-1) + `)`, nil
}

// Rows is the part of a statement's result the decoders below read — what
// *sql.Rows offers, so a decoder is exercised without a database.
type Rows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
}

// ScanObjectsAmong hands visit every key rows answers to [ReferenceTable.ObjectsAmong]'s
// statement over t. The caller closes rows.
//
// THE DECODER LIVES BESIDE THE STATEMENT because the columns are this
// package's: the collector and the backup each read these rows, and a
// private decoder in each was two copies of one column layout that nothing
// held to the statement or to each other — a column added here would be
// fixed in one and mis-scanned by the other.
func (t ReferenceTable) ScanObjectsAmong(rows Rows, visit func(Key) error) error {
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return err
		}
		k, err := ParseKey(raw)
		if err != nil {
			return fmt.Errorf("%s.%s: %w", t.Table, t.Key, err)
		}
		if err := visit(k); err != nil {
			return err
		}
	}
	return rows.Err()
}

// ScanReferences hands visit every row rows answers to [ReferenceTable.ReferencesAfter]'s
// statement over t: the [Object] the row names, and namedBy — the row's owner
// columns joined by [JoinOwner], the file a person would look the object up as.
// The caller closes rows; see [ReferenceTable.ScanObjectsAmong] for why the
// decoder is here.
func (t ReferenceTable) ScanReferences(rows Rows, visit func(obj Object, namedBy string) error) error {
	var (
		key, hash string
		size      int64
		owner     = make([]sql.NullString, len(t.Owner))
	)
	dest := []any{&key, &hash, &size}
	for i := range owner {
		dest = append(dest, &owner[i])
	}
	parts := make([]string, len(owner))
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		k, err := ParseKey(key)
		if err != nil {
			return fmt.Errorf("%s.%s: %w", t.Table, t.Key, err)
		}
		h, err := ParseHash(hash)
		if err != nil {
			return fmt.Errorf("%s.%s of %s: %w", t.Table, t.Hash, k, err)
		}
		for i, o := range owner {
			parts[i] = o.String
		}
		if err := visit(Object{Key: k, Hash: h, Size: size}, JoinOwner(parts...)); err != nil {
			return err
		}
	}
	return rows.Err()
}
