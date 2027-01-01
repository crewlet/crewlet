package coord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Position is where a node stands in one domain's log: a TRIPLE, not a
// sequence. Stream names the log (a recreated stream restarts at 1, so a bare
// number from before compares as current); Generation counts recreations, so
// an old position is comparable and safely stale; Seq is the broker's
// sequence within the generation.
type Position struct {
	Stream     string `json:"stream"`
	Generation uint32 `json:"generation"`
	Seq        uint64 `json:"seq"`
}

// DomainPosition is what one node has done with one domain's log.
//
// Seq is the record it has CONSUMED (its checkpoint); AppliedThrough the
// prefix it has APPLIED, lower whenever a record was retained (one needing a
// field this build does not read). One number would make a node applying nothing look
// caught up; the trim reads Seq, a reader's coverage question AppliedThrough.
type DomainPosition struct {
	Seq            uint64 `json:"seq"`
	Generation     uint32 `json:"generation"`
	AppliedThrough uint64 `json:"applied_through"`

	// Unplaced reports that this node can't say how far its rows have the log, as its database's own word of that is
	// damaged. THE PLACE ON THIS ROW IS THEN NONE, on no stream, never the log's beginning; Stood still says what the node
	// had read, and [DomainPosition.LastPlace] is for who asks where it stood.
	Unplaced bool `json:"unplaced,omitempty"` //wiregate:absent-is-false a node that knows where its rows are

	// StreamCreatedAt is the creation instant of the stream this node's
	// checkpoint is KEYED TO, which is not the one the broker serves while
	// this node knows its log was rebuilt under it. A generation cannot stand
	// in for it: a stream deleted and remade keeps the generation and counts
	// from 1, and a reanchor's guards ask whether a peer went further on the
	// stream this node's rows came from; without it every peer on the lost
	// stream reads as caught up on the live one, and no node could re-anchor.
	// ZERO IS UNKNOWN, never "no stream" (this build publishes it of every place,
	// [statelog.Runner.KeyedTo]): a reader never counts such a row as on its own.
	StreamCreatedAt time.Time `json:"stream_created_at,omitzero"`

	// CheckpointStoredAt is the broker's instant for the record at this
	// node's checkpoint, and with Seq it NAMES that record: after a broker
	// restored from an older copy is written past a node's rows, one sequence
	// holds different records in the log and in the rows. A peer asks with it
	// whether this node's history is the log's: only a node whose record the
	// log lacks or holds differently is weighed against a reanchoring node's
	// position ([statelog.ReanchorInputs.Highest]). ZERO IS UNKNOWN, weighed
	// as history the log may not hold.
	CheckpointStoredAt time.Time `json:"checkpoint_stored_at,omitzero"`

	// OpenerSeq and OpenerStoredAt name the generation record of the reanchor that
	// placed this node's checkpoint, while its rows have not consumed it: every copy of
	// the log holds the record at that checkpoint, and only this node's history holds
	// this one. Zero for none. [DomainPosition.Judged] is how a peer reads them.
	OpenerSeq      uint64    `json:"opener_seq,omitempty"` //wiregate:absent-is-zero rows that no reanchor opened
	OpenerStoredAt time.Time `json:"opener_stored_at,omitzero"`

	// Stood is the newest generation of this log that the node's rows ever stood in, which the row
	// carries on where the database under it is replaced ([StoodIn]). Zero is none known: a row from
	// before the node stood in one, or an older build's.
	Stood StoodIn `json:"stood,omitzero"`

	// Snapshot is the newest VERIFIED snapshot this node holds, and its
	// generation travels with it: a snapshot from before a reanchor is not
	// a donor for a node that needs one after it, and a bare sequence
	// could not say so.
	SnapshotSeq        uint64    `json:"snapshot_seq,omitempty"`        //wiregate:absent-is-zero a node that offers no snapshot
	SnapshotGeneration uint32    `json:"snapshot_generation,omitempty"` //wiregate:absent-is-zero read beside snapshot_seq alone
	SnapshotAt         time.Time `json:"snapshot_at,omitzero"`

	// Deferred is how many records this node has retained rather than
	// applied. Zero on a healthy node, and the number an operator reads
	// beside AppliedThrough to tell a lagging node from a stalled one.
	Deferred int `json:"deferred,omitempty"` //wiregate:absent-is-zero nothing deferred

	// LogDiverged reports that the log holds, at this node's checkpoint,
	// another record than the one it consumed: a broker restored from an
	// older copy was written past this node's rows, so each holds history the
	// other lacks. PUBLISHED because nothing else on the row shows it (its
	// position is where a lagging node's is), and every other node on that
	// log refuses its own writes while this says so, as for a peer past the
	// log's end, until the operator picks the history the fleet keeps.
	LogDiverged bool `json:"log_diverged,omitempty"` //wiregate:absent-is-false a node on the log it reads

	// Asks reports that this node had read more of the log than its rows and the log hold, or can't say whether, and
	// serves nothing of it until somebody decides ([statelog.LostRead]). Stood shows the first alone, and a node that
	// asks what was lost must not be taken for one that goes on without it ([statelog.ServedBy]). NIL IS A ROW THAT DOESN'T
	// SAY, as an older build's, and never one that asks nothing.
	Asks *bool `json:"asks,omitempty"`
}

// Judged is the position by the record that says whether the log holds this node's
// history: the one at its checkpoint, or the opener its rows have still to consume. Its
// Seq is how far the node's rows reach on the log, never what they consumed.
func (p DomainPosition) Judged() DomainPosition {
	if p.OpenerSeq > p.Seq {
		p.Seq, p.CheckpointStoredAt = p.OpenerSeq, p.OpenerStoredAt
	}
	return p
}

// LastPlace is p, and of a node that can't say where its rows are the place it had read to: for WHICH GENERATION A NODE STOOD IN, and
// whether an eviction still names it. Its damage takes neither back. NEVER FOR WHAT ITS ROWS HOLD, or what it can give, but where a reanchor
// asks what it MAY GIVE UP of them: nobody can show that they hold less.
func (p DomainPosition) LastPlace() DomainPosition {
	if p.Unplaced {
		p.Generation, p.Seq = p.Stood.Generation, p.Stood.Seq
		p.StreamCreatedAt, p.CheckpointStoredAt = p.Stood.StreamCreatedAt, p.Stood.StoredAt
	}
	return p
}

// StoodIn is the furthest that a node ever read a log: the newest record that its rows consumed, and the
// generation they stood in. NOT the record that opened it: a restore can take that one alone, and what was read
// after it was then lost unasked.
//
// BY MORE THAN ITS NUMBERS, which another log has too, and which a restore can give out twice on one.
// StreamCreatedAt is that log's, apart from the row's own, which changes with the database. A reanchor asks with
// it before it drops what this node had read, in an evicted peer's generation or with a database replaced since:
// the eviction gave up what only that peer had. IT NAMES AN EARLIER LOG until the node stands in a generation of
// the one built in its place, so that a database lost in between is asked about too.
type StoodIn struct {
	StreamCreatedAt time.Time
	Generation      uint32
	Seq             uint64
	StoredAt        time.Time
}

// MarshalJSON writes s as a row stores it: the generation, the sequence, and both instants to the microsecond that two
// readings of one are compared at. NUMBERS WITHOUT NAMES, since every log's take room in a node's widest row: named, or
// with the instants written out, they cost the reads that fit in [sandbox.MediaReadersRoom] their spare second.
func (s StoodIn) MarshalJSON() ([]byte, error) {
	return json.Marshal([...]any{s.Generation, s.Seq, s.StreamCreatedAt.UnixMicro(), s.StoredAt.UnixMicro()})
}

// UnmarshalJSON reads what [StoodIn.MarshalJSON] wrote.
func (s *StoodIn) UnmarshalJSON(raw []byte) error {
	var out StoodIn
	var created, stored int64
	if err := json.Unmarshal(raw, &[...]any{&out.Generation, &out.Seq, &created, &stored}); err != nil {
		return err
	}
	out.StreamCreatedAt, out.StoredAt = time.UnixMicro(created).UTC(), time.UnixMicro(stored).UTC()
	*s = out
	return nil
}

// NodePositions is one node's row in the register: every domain it runs, and
// when it last said so. One key per node, not a bucket per domain: a domain
// costs a map entry rather than a bucket with its own retention, replicas and
// sweep, and the trim asks about every domain at once anyway.
type NodePositions struct {
	NodeID string `json:"node_id"`

	// At is when the node said so, by ITS OWN clock: the writer stamps it,
	// and where a writer left it zero the store's client fills it, in the
	// writer's process and from the same clock.
	At            time.Time `json:"at"`
	EngineVersion string    `json:"engine_version,omitempty"`

	// StoredAt is the instant the store took the row this one was read from,
	// by the STORE's clock (on the KV backend the stream leader's), filled by
	// every [PositionRegister.ReadablePositions] and never written, so no writer can
	// claim what the broker's clock read. Beside At (the writer's clock at the
	// same write) every row says how far its writer's clock stands from the
	// broker's, and since one broker clock stores every row, how far nodes'
	// clocks stand from each other: the engine's `clock_skew` alarm
	// (internal/engine, clockskew.go). ZERO ON A ROW NOTHING READ BACK, which a
	// reader takes as nothing measured.
	StoredAt Stored[InPositions] `json:"-"`

	// AckWithin is how long this node's PREVIOUS write of its row took from
	// its stamp (At) to the store's acknowledgement, on its monotonic clock:
	// the most its row's offset (StoredAt less At) can err by, which a clock
	// measure's error bound reads (internal/engine, fleetclock.go). The
	// previous write's, since a write learns its own only once stored, and
	// the two cross the same link to the same leader a beat apart. Zero is a
	// row with no earlier write timed, one an older build wrote, or one that a
	// restore put back, whose offset measures no clock.
	AckWithin time.Duration `json:"ack_within,omitempty"` //wiregate:absent-is-zero no write of its was timed

	// KeptSince and KeptTo are the run of rows this one goes on with: the
	// store's stamps of the first and of the last of them, copied off the row
	// before this one as its node read it back ([NodePositions.Kept]). A
	// register that takes no writes keeps every row as it was, so no node's
	// silence shows in it but beside another's that went on. Zero begins a run.
	KeptSince Stored[InPositions] `json:"kept_since,omitzero"`
	KeptTo    Stored[InPositions] `json:"kept_to,omitzero"`

	// LastRan is when an engine last ran on the node, on a row written before the start of the one
	// there was over, copied off the row before ([NodePositions.Ran]): a node that fails each start
	// goes on writing rows and runs none. Zero is one that ran as it wrote the row.
	LastRan Stored[InPositions] `json:"last_ran,omitzero"`

	// Domains is this node's position on each log it runs, keyed by the
	// log's domain name.
	Domains map[string]DomainPosition `json:"domains"`

	// SnapshotBytes is the size of the artefact the per-domain snapshot
	// positions came from, the node's one artefact of the replicated estate.
	// On the row, not each domain: a snapshot is ONE file covering every
	// domain, and N copies of its size could disagree.
	SnapshotBytes int64 `json:"snapshot_bytes,omitempty"` //wiregate:absent-is-zero a node that offers no snapshot

	// SnapshotSkip is why this node holds no current snapshot, in its own
	// loop's words, empty when it holds one: the operator's answer to "why can
	// this node not donate" after a failed join, which an absent snapshot
	// position cannot give (a full disk, a lag, a loop not yet run).
	SnapshotSkip string `json:"snapshot_skip,omitempty"`
}

// Kept is since when p's node has kept its row, as it was read back: since its run
// of rows began, or since this one where the last before it is older than within, or
// later than it (the store's clock was set back in between), or nobody said. Each stamp is the store's, so a node that was suspended, or that
// restarted in between, is judged as any other.
func (p NodePositions) Kept(within time.Duration) Stored[InPositions] {
	if p.KeptTo.IsZero() || p.StoredAt.Before(p.KeptTo) || p.StoredAt.Since(p.KeptTo) > within {
		return p.StoredAt
	}
	return p.KeptSince
}

// Ran is when an engine last ran on p's node, as it was read back.
func (p NodePositions) Ran() Stored[InPositions] { return lastRan(p.LastRan, p.StoredAt) }

// lastRan is what a row stored at stored says of when its node last ran, said on it. THE EARLIER OF
// THE TWO: the store's clock may have been set back in between, and a node that fails its starts
// would count as having just run until it had caught up. The first row of a node that never ran is
// where its count begins.
func lastRan(said, stored Stored[InPositions]) Stored[InPositions] {
	if !said.IsZero() && said.Before(stored) {
		return said
	}
	return stored
}

// PositionRegister is the fleet's record of where every node stands.
//
// NO TTL: the trim reads these rows to decide what every node has finished
// with, so an expired row reads as a node that applied NOTHING, pinning the
// trim for ever or letting it delete records that node still needs. And NO ROW
// EVER LEAVES, by clock or by anybody: an absent node stops pinning the trim
// through an audited EVICTION's tombstone ([statelog.CountedSet], once older
// than the fence window), and its row is what a READMISSION is judged by
// ([statelog.PermitReadmission]), so a removal verb would invite wiring it into
// the eviction. The register is bounded by the node ids a deployment has ever
// configured: each node replaces its own row, so only one that is gone leaves one.
// A restore alone writes others' rows, before any node runs on what it restored.
type PositionRegister interface {
	// PutPositions writes this node's row, replacing it wholesale. Last writer
	// wins, correctly: only the node writes its row, so a compare-and-set
	// would only fail a heartbeat on a value no other process changes.
	PutPositions(ctx context.Context, p NodePositions) error

	// ReadablePositions reads every node's row, each with the instant the store took
	// it ([NodePositions.StoredAt]), and names the nodes whose row doesn't decode in unread,
	// in order: NO ROW ENDS THE READ OF THE OTHERS, and what an unread one means is the
	// caller's to say. The whole register, because most callers want it (the fleet view, a
	// donor search); per-node reads would be N round trips for one answer.
	ReadablePositions(ctx context.Context) (rows []NodePositions, unread []string, err error)

	// PositionsOf reads one node's row, false where the register has none: what a write
	// that names one node asks, which may not wait on a listing. A row that doesn't decode
	// matches [ErrPositionsUnreadable]; a silent store, [ErrUnavailable].
	PositionsOf(ctx context.Context, nodeID string) (NodePositions, bool, error)
}

// ErrPositionsUnreadable is a node's row that the register holds and this build can't decode. A FAULT
// OF THE ROW, NEVER OF THE STORE: asking again answers the same, and only its own node's next write,
// which replaces it whole, ends it.
var ErrPositionsUnreadable = errors.New("coord: the positions row does not decode")

// UnreadableRow is [ErrPositionsUnreadable] naming whose row it is.
type UnreadableRow struct {
	Node string
	Err  error // what decoding it says
}

func (u *UnreadableRow) Error() string {
	return fmt.Sprintf("%v: %s: the trim takes a minimum across these rows, so a row skipped here raises that minimum "+
		"and deletes records a node still needs: %v", ErrPositionsUnreadable, PositionKey(u.Node), u.Err)
}

func (u *UnreadableRow) Unwrap() []error { return []error{ErrPositionsUnreadable, u.Err} }

// MaxEngineVersionBytes bounds the engine version a row names: a release's
// tag or a pseudo-version (internal/version), a few dozen bytes.
const MaxEngineVersionBytes = 128

// MaxSnapshotSkipBytes bounds the snapshot loop's skip reason a row names: a
// word of internal/statelog's closed SkipReason table.
const MaxSnapshotSkipBytes = 64

// WidestFleet is the most nodes that a read of what each of them records is given room for. REASONED: every data node
// holds the whole estate, so a fleet runs a handful of nodes, and the largest that the docs describe is a dozen. A
// larger one works, but across a link at the slowest pace such a read can take longer than it has.
const WidestFleet = 16

// PositionKey is a node's key in the register.
//
// The register holds every key class whose retention is NONE, and only those:
// the trim's inputs and answer, and records a decision or their own stamp ends
// (each class's doc says what an age would break). They share one bucket
// because each bucket costs a replica count, a sweep and a retention decision.
// A listing over any class MUST filter on the first segment: a hold decoded as
// a positions row is a node id of "" with zero domains, pinning the trim's
// floor at zero for ever. The chat read state wants the same retention but is
// NOT a class here: the busiest record would order every flush through the raft
// group serving the trim ([ChatReads], chatread.go's "Why a bucket of its own").
func PositionKey(nodeID string) string { return DocumentKey(PositionClass, nodeID) }

// PositionClass is the key class a node's row is filed under in the register.
const PositionClass = "node"

// Validate reports why a row cannot be written. A row with no node id would
// read back as somebody else's progress: the one error here that corrupts
// another node's answer rather than this one's.
func (p NodePositions) Validate() error {
	if p.NodeID == "" {
		return fmt.Errorf("coord: a positions row needs a node id: an "+
			"unattributed row is read as some other node's progress, and the "+
			"trim takes a minimum across them (%d domain(s) offered)",
			len(p.Domains))
	}
	switch {
	case !plainWithin(p.NodeID, MaxNodeIDBytes):
		return fmt.Errorf("coord: a positions row's node id is no node id: at most %d plain bytes",
			MaxNodeIDBytes)
	case len(p.Domains) > MaxLogDomains:
		return fmt.Errorf("coord: node %s offers positions on %d logs, past the %d a row holds",
			p.NodeID, len(p.Domains), MaxLogDomains)
	case p.AckWithin < 0:
		return fmt.Errorf("coord: node %s's positions row says its last write was acknowledged %v "+
			"before its stamp", p.NodeID, p.AckWithin)
	case !plainWithin(p.EngineVersion, MaxEngineVersionBytes):
		return fmt.Errorf("coord: node %s's engine version is past %d plain bytes", p.NodeID,
			MaxEngineVersionBytes)
	case !plainWithin(p.SnapshotSkip, MaxSnapshotSkipBytes):
		return fmt.Errorf("coord: node %s's snapshot skip is no skip reason: at most %d plain bytes",
			p.NodeID, MaxSnapshotSkipBytes)
	}
	for name, d := range p.Domains {
		if !ValidDomainName(name) {
			return fmt.Errorf("coord: node %s offered a position for a domain that is no "+
				"domain's name: %q", p.NodeID, name)
		}
		if d.AppliedThrough > d.Seq {
			return fmt.Errorf("coord: node %s reports domain %q applied through "+
				"%d with a checkpoint of %d: a node cannot have applied past "+
				"what it has consumed", p.NodeID, name, d.AppliedThrough, d.Seq)
		}
	}
	return nil
}
