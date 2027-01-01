package coord

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// A TRIM FLOOR is what the fleet's trim singleton concluded about one domain,
// published so every node can answer for it: which term came lowest, and for
// how long, are facts of one evaluation and of a series that no other node can
// re-derive (the duty moves on a lease and keeps no memory), so the tick
// writes them, as [NodeStatus] does for an apply.
//
// [TrimFloor.TrimTo] answers "is the trim moving" and may fall; [TrimFloor.Floor]
// answers "what may be gone" and never falls within a generation. Floor is not
// the counted minimum: a minimum that includes a node never exceeds it, so it
// would clear exactly the nodes a write fence exists to refuse. No TTL
// ([PositionRegister]): an expired floor would read as a fleet never trimmed.

// TrimTerm is one term's answer as the tick evaluated it.
//
// A COPY of the arithmetic's own term rather than a reference to it: this
// struct is on the wire between two builds, and the arithmetic's shape is free
// to change inside a release where a published record's is not.
type TrimTerm struct {
	// Name is which term this is — the vocabulary is [statelog]'s TermName.
	Name string `json:"name"`

	// Seq is the highest sequence this term permits removing up to,
	// exclusive, and is meaningful only when Known.
	Seq uint64 `json:"seq"`

	// Known reports whether the term could be evaluated at all. A term
	// nobody could read BLOCKS, so false here is a blocking answer rather
	// than a missing one.
	Known bool `json:"known"`

	// Absent marks a term this domain does not have — a domain that
	// declares no wake feed — which renders `n/a` rather than zero.
	Absent bool `json:"absent,omitempty"`

	// Detail is the term's own sentence, which is what an operator reads
	// when this term is the one blocking.
	Detail string `json:"detail,omitempty"`
}

// TrimFloor is one domain's published floor.
type TrimFloor struct {
	// Domain is which log this is about, and the key.
	Domain string `json:"domain"`

	// Generation is the domain's generation at the tick that wrote this —
	// each log has its own. A floor at a generation the reader is not on
	// names another number space: one BELOW the reader's is a dead space
	// in which nothing the reader could name has been licensed for
	// removal, and one ABOVE it is a space the reader has not reached and
	// cannot compare against. EXCEPT on a log each data node re-anchors for
	// itself (the usage days): there the generations number one
	// stream, so the floor holds for a reader at any of them.
	Generation uint32 `json:"generation"`

	// TrimTo is the exclusive sequence THIS tick concluded may be removed
	// up to. Zero while blocked, and lower than the previous tick's
	// whenever the counted minimum fell — which is why no reader that
	// asks "what may be gone" reads it.
	TrimTo uint64 `json:"trim_to"`

	// Floor is the first sequence every data node must hold: every record below
	// it may have been removed, by this tick or an earlier one at this
	// generation. It is never lower than TrimTo, the previous row's Floor at
	// the same generation, or the stream's first sequence as the tick read it.
	//
	// WRITTEN BEFORE THE PURGE IT LICENSES, so it bounds what is gone rather
	// than reporting it: written after, a write fence reading it in the gap
	// would clear a node the purge has just left below the log.
	Floor uint64 `json:"floor"`

	// Removed is how far the trim has removed records, exclusive, of the stream
	// created at RemovedFrom, zero before it removes any; RemovedFrom is stated either
	// way. APART FROM Floor, which also rises where the log keeps a newer record of the
	// same subject in place of its first: a node short of the log's start lacks what was
	// removed, and nothing of what was replaced. Written before the purge, as Floor is.
	// NO ROW SAYS NOTHING OF IT: one that somebody removed looks like one never written.
	Removed     uint64    `json:"removed,omitempty"`
	RemovedFrom time.Time `json:"removed_from,omitzero"`

	// RemovedAt is the broker's instant of the record right below Removed, zero where the
	// trim could not say it, as where it took Removed from the log's first record. Rows that
	// end there on another record are of the history a restore took away, which the log no
	// longer shows once what was written since is trimmed. On a log each data node re-anchors for itself, the newest instant below
	// Removed: there a record can replace another, and rows past them all are held to it.
	RemovedAt time.Time `json:"removed_at,omitzero"`

	// LeftAt is, on every other log, the broker's instant of the record AT Removed, the first
	// the trim left, zero where it could not say it. RemovedAt is of this log only while that
	// record is its first: a log restored a second time can begin at the same number, and what
	// it held below was another record.
	LeftAt time.Time `json:"left_at,omitzero"`

	// OpenedSeq and OpenedAt name the record that opened the generation in which the rows of the
	// node that trimmed stood, zero where the log didn't show it to be of their history. A reanchor
	// reads from it whether this log ever held a record that a trim took.
	OpenedSeq uint64    `json:"opened_seq,omitempty"`
	OpenedAt  time.Time `json:"opened_at,omitzero"`

	// BlockedBy names the term that came lowest and permitted nothing, or
	// that could not be read. Empty while the trim is advancing.
	BlockedBy string `json:"blocked_by,omitempty"`

	// BlockedSince is when TrimTo last ADVANCED. Only the row can carry it:
	// the duty moves between nodes on a lease, so a value in the holder's
	// memory would reset on every flap and `trim_blocked`, which fires on a
	// block's duration, would never be reached.
	BlockedSince time.Time `json:"blocked_since,omitzero"`

	// UnpurgedSince is when a tick first permitted removing records the log has
	// held at every tick since: a purge the broker keeps refusing, which no term
	// says. Zero while the log follows what is permitted, and on the row for
	// BlockedSince's reason.
	UnpurgedSince time.Time `json:"unpurged_since,omitzero"`

	// Terms is every term's answer, so a blocked trim can be read without
	// running the tick again.
	Terms []TrimTerm `json:"terms,omitempty"`

	// At is when this tick ran and By is which node held the duty. Both
	// are for the operator: a floor nobody has rewritten for an hour is a
	// duty that is not running, which no field inside the decision says.
	At time.Time `json:"at"`
	By string    `json:"by,omitempty"`

	// Version is the store's version of the row as it was read, zero where there is
	// none. Not on the wire.
	Version uint64 `json:"-"`
}

// FloorRegister is the fleet's record of what its trim concluded.
//
// A key class in the positions bucket beside the node rows, holds and backup
// points: all four answer what the log may delete and need no retention, so a
// second bucket would cost a retention decision and a sweep for nothing.
//
// NOTHING REMOVES A FLOOR. The domains are compiled into the build with no
// run-time retirement, and each tick replaces its domain's row wholesale, so
// the register holds one row per domain a build has run.
type FloorRegister interface {
	// PutFloor replaces one domain's floor wholesale, over the row read at f.Version
	// alone, zero for none: false where it changed since.
	//
	// NOT LAST WRITER WINS, though the trim is a fleet singleton: its lease can pass on
	// while a tick runs, and while the next holder judges the terms anew, nobody can find
	// out again what was removed ([TrimFloor.Removed]). That comes from the row before and
	// from the log as the tick read it, so a row written late over one it never read would
	// say of records that are gone that none was removed, and every later row would carry
	// that on. A refused tick purges nothing, and the next reads the row that stands.
	PutFloor(ctx context.Context, f TrimFloor) (written bool, err error)

	// Floor reads ONE domain's row as the store's leader holds it: false where the trim
	// never wrote one, an error where the store did not answer (unknown, never absent).
	//
	// A KEY READ, AND THE REGISTER HAS NO OTHER: every reader names its
	// domains, the write fence only AFTER its write's own read of its subject
	// (the floor theorem's order, statelog's package doc). A listing costs two
	// proposals to a clustered broker's metadata group, which under load ran
	// past the API timeout and refused writes `floor_unknown`.
	//
	// A row that does not decode, or names another domain (comparing two logs'
	// sequences), matches [ErrFloorUnreadable], beside a row that holds its Version alone,
	// for whoever writes it anew; a silent store, [ErrUnavailable].
	Floor(ctx context.Context, domain string) (TrimFloor, bool, error)
}

// ErrFloorUnreadable is a domain's floor row that the register holds and
// cannot read as that domain's floor: its bytes do not decode, or it names
// another domain than the key it is filed under.
//
// A FAULT OF THE ROW, NEVER OF THE STORE, with the opposite remedy: a store
// that does not answer ([ErrUnavailable]) clears by itself, while such a row
// stays until the trim's next tick writes it anew. NEVER READ AS NO ROW, which
// is a floor of zero to a write fence. A refusal names the two apart.
var ErrFloorUnreadable = errors.New("coord: the trim floor row does not read as its domain's floor")

// MaxTrimTerms bounds the terms a floor carries: internal/statelog evaluates
// six, and internal/engine holds the count to this.
const MaxTrimTerms = 8

// MaxTrimTermNameBytes bounds a term's name: a word of internal/statelog's
// TermName vocabulary.
const MaxTrimTermNameBytes = 64

// MaxTrimDetailBytes bounds a term's sentence as stored ([TextBytes]): the
// trim cuts one past it ([FitText]), and a floor's eight at their widest stay
// a small value (ADR-0175).
const MaxTrimDetailBytes = 1 << 10

// FloorKey is a domain's key in the register.
func FloorKey(domain string) string { return DocumentKey(FloorClass, domain) }

// FloorClass is the key class a trim floor is filed under in the positions
// register.
const FloorClass = "floor"

// Validate reports why a floor cannot be written.
func (f TrimFloor) Validate() error {
	if strings.TrimSpace(f.Domain) == "" {
		return fmt.Errorf("coord: a trim floor names no domain — it is the key, " +
			"so a floor without one would be written over another domain's " +
			"conclusion and read as that domain's")
	}
	if f.BlockedBy == "" && f.TrimTo == 0 && len(f.Terms) > 0 {
		return fmt.Errorf("coord: the trim floor for %s permits removing up to 0 "+
			"and names no blocking term: a tick that removed nothing did so for "+
			"a reason, and an empty `blocked_by` is read as a healthy fleet",
			f.Domain)
	}
	switch {
	case !ValidDomainName(f.Domain):
		return fmt.Errorf("coord: a trim floor names %q, which is no domain's name", f.Domain)
	case len(f.Terms) > MaxTrimTerms:
		return fmt.Errorf("coord: the trim floor for %s carries %d terms, past the %d a row holds",
			f.Domain, len(f.Terms), MaxTrimTerms)
	case !plainWithin(f.BlockedBy, MaxTrimTermNameBytes) || !plainWithin(f.By, MaxNodeIDBytes):
		return fmt.Errorf("coord: the trim floor for %s names a blocking term or a node that is "+
			"no term's or node's name", f.Domain)
	}
	for _, t := range f.Terms {
		if !plainWithin(t.Name, MaxTrimTermNameBytes) || TextBytes(t.Detail) > MaxTrimDetailBytes {
			return fmt.Errorf("coord: the trim floor for %s carries a term %q that is no term's "+
				"name or whose sentence is past %d bytes as stored", f.Domain, t.Name, MaxTrimDetailBytes)
		}
	}
	if f.Removed > 0 && f.RemovedFrom.IsZero() {
		return fmt.Errorf("coord: the trim floor for %s says records were removed below %d of "+
			"no stream, which names no records", f.Domain, f.Removed)
	}
	if f.Removed == 0 && !f.RemovedAt.IsZero() {
		return fmt.Errorf("coord: the trim floor for %s dates the newest record removed to %s and "+
			"says none was", f.Domain, f.RemovedAt.UTC().Format(time.RFC3339Nano))
	}
	if f.Floor < f.TrimTo {
		return fmt.Errorf("coord: the trim floor for %s licenses removing up to "+
			"%d and tells every reader it need only hold from %d — the purge "+
			"this row licenses would leave a node the write fence clears below "+
			"the log", f.Domain, f.TrimTo, f.Floor)
	}
	return nil
}

// Blocked reports whether this domain's trim is advancing.
func (f TrimFloor) Blocked() bool { return f.BlockedBy != "" }
