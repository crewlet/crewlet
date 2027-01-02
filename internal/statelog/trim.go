package statelog

import (
	"fmt"

	"slices"
	"sort"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// TermName is one of the six things that must permit a record's removal. Named
// because `blocked_by` is what an operator reads when a log grows and the trim
// does not advance.
type TermName string

const (
	// TermApplied is the lowest committed position over the COUNTED SET.
	//
	// The committed sequence, not the applied-through one: the latter would
	// let one un-upgraded node holding a record it cannot decode block the
	// fleet's trim for ever; the former is safe as a deferred record's bytes
	// are durable before the checkpoint moves over it. The purge bound is
	// exclusive, so the record AT that sequence stays, keeping a counted
	// node's checkpoint record on a log that has DIVERGED from its rows
	// ([ErrLogDiverged]); an evicted node's may go, its verdict being in its
	// own estate ([NodeEstate]).
	TermApplied TermName = "applied"

	// TermMinHold is the lowest live hold. A joining node holds the tail it
	// is about to replay, for the whole transfer and until its own position
	// is published, since a boot's join runs before anything counts the
	// node ([AdoptDeps.Hold]). A hold pins until the trim has watched it
	// go unrenewed past [TrimHoldStale] ([HoldWatch], [HoldTail]).
	TermMinHold TermName = "min_hold"

	// TermBackupFloor is what has left the host. A company that never backs
	// up never trims, by design: the log is the only copy of what no node
	// has applied yet.
	TermBackupFloor TermName = "backup_floor"

	// TermSnapshotFloor is the k-th HIGHEST verified snapshot position over
	// the counted set: the minimum blocks for ever on a node that has not
	// snapshotted yet, and the maximum makes one donor's disk the whole
	// fleet's recovery plan.
	TermSnapshotFloor TermName = "snapshot_floor"

	// TermFeedAckFloor is how far the wake feed has scanned. A record the
	// feed has not seen is one nobody has been told about.
	TermFeedAckFloor TermName = "feed_ack_floor"

	// TermAgeFloor is the newest sequence older than the age floor. Like
	// every term it enters [Trim]'s minimum, so it is a LOWER bound on how
	// long the log keeps a record, never a ceiling on retention, and says
	// nothing about any node's own store file.
	TermAgeFloor TermName = "age_floor"
)

// TermNames are the six, in the order a blocked trim reports them.
var TermNames = []TermName{
	TermApplied, TermMinHold, TermBackupFloor,
	TermSnapshotFloor, TermFeedAckFloor, TermAgeFloor,
}

// Valid reports whether a term name off the wire is one this build knows.
func (t TermName) Valid() bool { return slices.Contains(TermNames, t) }

// SeqUnbounded is the [Term.Seq] of a term that DOES NOT BIND: the identity of
// [Trim]'s minimum, the largest value so that it loses every comparison, not a
// position.
//
// It never leaves this package as a number: no fleet reaches 2^64, and a JSON
// number (a float64) cannot even represent it. A report says [TermUnbounded].
const SeqUnbounded = ^uint64(0)

// Term is one term's answer.
//
// THREE-VALUED: a term permits removal up to a sequence, refuses, or CANNOT BE
// READ, and the third blocks as the second does. Treating it as satisfied is
// how a trim advances past a node that could not report.
type Term struct {
	// Name is which term this is.
	Name TermName

	// Seq is the highest sequence this term permits removing up to,
	// exclusive. Meaningful only when Known.
	Seq uint64

	// Known reports whether this term could be evaluated at all.
	Known bool

	// Detail says why it is unknown, or why it is where it is, for the
	// operator reading a blocked trim.
	Detail string

	// Absent marks a term this domain does not have, rather than one that
	// could not be read (no wake feed: [Domain.FeedGroup] empty). An absent
	// term is `n/a`, not zero.
	Absent bool
}

// TrimDecision is what one tick concluded.
type TrimDecision struct {
	// To is the exclusive sequence the trim may remove up to. Zero when
	// blocked.
	To uint64

	// BlockedBy names the first term that could not be read, or that
	// permits nothing. Empty when the trim may proceed.
	BlockedBy TermName

	// Detail is that term's own reason.
	Detail string

	// Terms is every term's answer, for the operator surface.
	Terms []Term
}

// Blocked reports whether this tick may remove anything.
func (d TrimDecision) Blocked() bool { return d.BlockedBy != "" }

// Trim decides how far a tick may remove, from the terms as evaluated.
//
// THE TERMS ENTER A MINIMUM, so each can only move the trim point DOWN: each is
// a floor, not a horizon, and the age term is a LOWER bound on how long the log
// keeps a record. A term that could not be READ blocks, as an unreadable floor
// does on the read path; an ABSENT term is skipped, `n/a` not being zero.
func Trim(terms []Term) TrimDecision {
	d := TrimDecision{Terms: terms}
	first := true
	for _, name := range TermNames {
		for _, t := range terms {
			if t.Name != name || t.Absent {
				continue
			}
			if !t.Known {
				d.BlockedBy, d.Detail = t.Name, t.Detail
				d.To = 0
				return d
			}
			if first || t.Seq < d.To {
				d.To, first = t.Seq, false
			}
		}
	}
	if first {
		d.BlockedBy = TermApplied
		d.Detail = "no term was evaluated at all, so nothing licenses removing anything"
		return d
	}
	if d.To == 0 {
		// One term permits nothing yet: ordinary on a young fleet, not a
		// fault.
		d.BlockedBy, d.Detail = lowest(terms), "this term permits removing nothing yet"
	}
	return d
}

// lowest names the term holding the trim at zero.
func lowest(terms []Term) TermName {
	for _, name := range TermNames {
		for _, t := range terms {
			if t.Name == name && !t.Absent && t.Known && t.Seq == 0 {
				return t.Name
			}
		}
	}
	return TermApplied
}

// NodePosition is one counted node's report, as the register holds it.
type NodePosition struct {
	// NodeID is whose report this is.
	NodeID string

	// Unread is that its row can't be read, so nothing here says where it stands: it counts, at no known place.
	Unread bool

	// Unplaced is that the node itself can't say ([coord.DomainPosition.Unplaced]).
	Unplaced bool

	// Generation and Seq are its committed position.
	Generation uint32
	Seq        uint64

	// StreamCreatedAt is the creation instant of the stream Seq was counted on, and
	// LogDiverged that the log holds another record there
	// ([coord.DomainPosition]): either way Seq is none of this log's.
	StreamCreatedAt time.Time
	LogDiverged     bool

	// SnapshotSeq is its newest VERIFIED local snapshot's position, and
	// HasSnapshot is false when it holds none.
	SnapshotSeq uint64
	HasSnapshot bool

	// SnapshotGeneration is the generation the snapshot's sequences belong
	// to, SEPARATE from Generation: a node reports its position every
	// [PositionHeartbeat] but snapshots daily, so an artefact from before a
	// reanchor sits on a row already on the new generation, naming a
	// sequence space that no longer exists.
	SnapshotGeneration uint32

	// At is when it last reported.
	At time.Time
}

// Hold is one live pin on the log's tail.
type Hold struct {
	Owner      string
	Generation uint32
	Seq        uint64

	// Silent is how long the trim has watched the hold's newest write
	// stand unrenewed ([HoldWatch]); zero at first sight.
	Silent time.Duration
}

// TrimInputs is everything a tick reads, already fetched, kept apart from the
// fetching so the six terms are a pure function a test exercises without a
// live fleet.
type TrimInputs struct {
	// Generation is this domain's current generation. A term reported at a
	// LOWER one is unknown and blocks: its sequences name a dead number
	// space ([TrimInputs.unplaced]).
	Generation uint32

	// FleetTime is the fleet's time this tick, on which the backup's age is
	// judged: BackupAt is a proof its taker stamped on the same time.
	FleetTime fleettime.Clock

	// Counted is every node the fleet counts, including any that has
	// reported no position yet.
	Counted []NodePosition

	// CountedReadable reports whether the counted set could be read at all:
	// the register listed, and the live data nodes listed.
	CountedReadable bool

	// CountedUnknown is WHY it could not, for a blocked term to name: empty
	// means the register did not list; otherwise the caller says what else
	// was unknown (the live data nodes it could not list).
	CountedUnknown string

	// Holds are the live pins. One watched unrenewed for longer than
	// HoldStale is ignored ([TrimHoldStale]).
	Holds []Hold

	// HoldsReadable reports whether they could be listed.
	HoldsReadable bool

	// BackupFloor is what has left the host, and BackupAt when the copy
	// started ([coord.BackupPoint.At]).
	BackupFloor    uint64
	BackupAt       fleettime.Proved
	BackupFloorGen uint32
	HasBackupFloor bool

	// BackupAcked is whether that is what a person acknowledged, so another backup moves
	// nothing until somebody acknowledges it (`backup_floor: operator`).
	BackupAcked bool

	// BackupMaxAge is how stale that may be before the term refuses.
	BackupMaxAge time.Duration

	// FeedAckFloor is how far the wake feed has scanned; HasFeed is false
	// for a domain whose [Domain.FeedGroup] is empty, whose term is absent,
	// not zero.
	FeedAckFloor uint64
	HasFeed      bool
	FeedReadable bool

	// AgeFloor is the newest sequence older than the configured age, and
	// AgeUnread why the log would not say how old its records are: a tick that
	// cannot read that removes nothing, and says so like any term it cannot read.
	AgeFloor  uint64
	AgeUnread string

	// HoldStale is how long the trim may watch a hold stand unrenewed
	// before it is ignored.
	HoldStale time.Duration

	// EachOwn marks a log each data node re-anchors for itself
	// ([Domain.ClaimsIdentity] false), and LogEnd is the log's last sequence.
	// See [TrimInputs.unplaced].
	EachOwn bool
	LogEnd  uint64

	// StreamCreatedAt is the live stream's creation instant ([TrimInputs.elsewhere]).
	StreamCreatedAt time.Time
}

// unplaced is why a sequence somebody reported at generation is none of this
// log's as it stands, and empty for one that is.
//
// A LOWER GENERATION names a dead number space, except on a log each node
// re-anchors for itself: there the generations are one stream's, and nodes go on
// standing at two of them. What shows a sequence from before a restore, there and
// where no generation was opened since, is that it stands past the log's end.
func (in TrimInputs) unplaced(generation uint32, seq uint64) string {
	switch {
	case !in.EachOwn && generation < in.Generation:
		return fmt.Sprintf("is at generation %d and this log is on %d, so it names a sequence space that "+
			"no longer exists", generation, in.Generation)
	case in.pastEnd(seq):
		return fmt.Sprintf("is at %d, past this log's end at %d, so it counts records the log lost", seq, in.LogEnd)
	}
	return ""
}

// pastEnd is a sequence past the log's end, from before a restore, whoever names it and whether
// it was read just now or is remembered. A tick reads the end after what it is held against, so
// nothing newer looks like one; the look before the purge doesn't,
// and one put since then costs a tick. A log that ends at zero has nothing to trim, and only
// one each node re-anchors is judged on it.
func (in TrimInputs) pastEnd(seq uint64) bool {
	return seq > in.LogEnd && (in.EachOwn || in.LogEnd > 0)
}

// elsewhere is why the position a node reported is on another history than this log,
// and empty for one that is on it. Neither the number nor the generation shows it: a
// log built anew grows past the position a node that was down left on the deleted one,
// and the trim would remove what that node has yet to read.
func (in TrimInputs) elsewhere(n NodePosition) string {
	switch {
	case n.LogDiverged:
		return fmt.Sprintf("is at %d, where this log holds, or held until it was trimmed, another record than the one "+
			"it applied", n.Seq)
	case IdentityOf(n.StreamCreatedAt, in.StreamCreatedAt, true) == StreamRecreated:
		return fmt.Sprintf("is at %d of a stream created %s, and this log's was created %s", n.Seq,
			ConfirmationOf(n.StreamCreatedAt), ConfirmationOf(in.StreamCreatedAt))
	}
	return in.unplaced(n.Generation, n.Seq)
}

// Terms evaluates the six from what was read.
func (in TrimInputs) Terms() []Term {
	age := Term{Name: TermAgeFloor, Seq: in.AgeFloor, Known: true, Detail: fmt.Sprintf(
		"the newest sequence older than the configured age is %d", in.AgeFloor)}
	if in.AgeUnread != "" {
		age = Term{Name: TermAgeFloor, Detail: "how old the log's records are could not be read: " + in.AgeUnread}
	}
	return []Term{
		in.applied(),
		in.minHold(),
		in.backup(),
		in.snapshotFloor(),
		in.feed(),
		age,
	}
}

// applied is the lowest committed position over the counted set.
func (in TrimInputs) applied() Term {
	if !in.CountedReadable {
		return Term{Name: TermApplied, Detail: in.countedUnknown(
			"which nodes are counted and where they are is unknown")}
	}
	if len(in.Counted) == 0 {
		return Term{Name: TermApplied, Detail: "the fleet counts no nodes, which " +
			"cannot be true while this one is running"}
	}
	lowest := SeqUnbounded
	var who string
	for _, n := range in.Counted {
		if n.Unread {
			// NOT AT WHAT ITS ROW LAST SAID: a node goes back where its database is replaced, and what it
			// has to read again from there would be removed.
			return Term{Name: TermApplied, Detail: fmt.Sprintf("%s's row in the positions register can't be read, so how "+
				"far it has applied this log is unknown. Start it once if it is down, which writes that row again, or "+
				"upgrade this node if a newer build runs there. If it is gone for good, evict it (`crewlet retention "+
				"evict %s -confirm %s`), which gives up what only its rows hold", n.NodeID, n.NodeID, n.NodeID)}
		}
		if n.Unplaced {
			return Term{Name: TermApplied, Detail: fmt.Sprintf("%s can't say how far it has applied this log, as its "+
				"database is damaged there. While it runs it takes another data node's snapshot by itself, and its alarm "+
				"`log_stopped` names what else can be done. If it is gone for good, evict it (`crewlet retention evict %s "+
				"-confirm %s`), which gives up what only its rows hold", n.NodeID, n.NodeID, n.NodeID)}
		}
		if why := in.elsewhere(n); why != "" {
			// UNKNOWN, NOT OLD, whichever sequence it names. Only the node or its
			// eviction ends it, so the detail says both.
			return Term{Name: TermApplied, Detail: fmt.Sprintf("%s's last reported position %s. Start it, and "+
				"re-anchor it if it asks for that, or remove it once you know it is gone for "+
				"good (`crewlet fleet remove %s -confirm %s`)", n.NodeID, why, n.NodeID, n.NodeID)}
		}
		if n.Seq < lowest {
			lowest, who = n.Seq, n.NodeID
		}
	}
	// The register has no expiry, so an offline counted node pins this term
	// indefinitely, whatever the age setting; only an eviction frees it, and
	// that deletes nothing on the machine.
	// ONE COUNTED NODE IS NOBODY'S STRAGGLER: "furthest behind" would make a
	// healthy single node read as a fleet member to bring back or evict.
	if len(in.Counted) == 1 {
		return Term{Name: TermApplied, Seq: lowest, Known: true, Detail: fmt.Sprintf(
			"%s, the only counted node, has applied through %d", who, lowest)}
	}
	return Term{Name: TermApplied, Seq: lowest, Known: true, Detail: fmt.Sprintf(
		"%s is the furthest behind of %d counted nodes, at %d",
		who, len(in.Counted), lowest)}
}

// countedUnknown is a term's detail when the counted set could not be read:
// why, and what that leaves unknown.
func (in TrimInputs) countedUnknown(unknown string) string {
	why := in.CountedUnknown
	if why == "" {
		why = "the positions register could not be listed"
	}
	return why + ", so " + unknown
}

// Held is what the holds, and the counted nodes where there are any, permit removing, as [Trim] decides over every term.
func (in TrimInputs) Held() TrimDecision {
	terms := []Term{in.minHold()}
	if len(in.Counted) > 0 {
		terms = append(terms, in.applied())
	}
	return Trim(terms)
}

// minHold is the lowest live pin. A hold watched unrenewed past HoldStale is
// read past, and the detail names it, as the one sign of a crashed holder.
func (in TrimInputs) minHold() Term {
	if !in.HoldsReadable {
		return Term{Name: TermMinHold, Detail: "the holds could not be listed"}
	}
	lowest := SeqUnbounded
	var who string
	var live int
	var past []string
	for _, h := range in.Holds {
		// A HOLD WATCHED UNRENEWED PAST THE BOUND IS IGNORED ([TrimHoldStale]).
		if in.HoldStale > 0 && h.Silent > in.HoldStale {
			past = append(past, h.Owner+", unrenewed for "+h.Silent.Round(time.Second).String())
			continue
		}
		if why := in.unplaced(h.Generation, h.Seq); why != "" {
			return Term{Name: TermMinHold, Detail: "the hold held by " + h.Owner + " " + why}
		}
		live++
		if h.Seq < lowest {
			lowest, who = h.Seq, h.Owner
		}
	}
	readPast := ""
	if len(past) > 0 {
		readPast = "; the trim read past " + strings.Join(past, "; ")
	}
	if live == 0 {
		// Nothing pinned is not a refusal: it permits what the other
		// terms do.
		if readPast != "" {
			return Term{Name: TermMinHold, Seq: SeqUnbounded, Known: true,
				Detail: "nothing else pins the log" + readPast}
		}
		return Term{Name: TermMinHold, Seq: SeqUnbounded, Known: true,
			Detail: "nothing is pinning the log"}
	}
	return Term{Name: TermMinHold, Seq: lowest, Known: true, Detail: fmt.Sprintf(
		"%s pins the log at %d%s", who, lowest, readPast)}
}

// backup is what has left the host.
func (in TrimInputs) backup() Term {
	if !in.HasBackupFloor {
		// No backup, no trim, by design ([TermBackupFloor]).
		return Term{Name: TermBackupFloor, Detail: "no backup has been recorded, " +
			"so nothing has left this host and the log is the only copy of what " +
			"no node has applied yet"}
	}
	if why := in.unplaced(in.BackupFloorGen, in.BackupFloor); why != "" {
		newer := "take a new backup"
		if in.BackupAcked {
			newer += " and acknowledge it with `crewlet retention ack`"
		}
		return Term{Name: TermBackupFloor, Detail: fmt.Sprintf("the newest backup, taken at %s, %s; %s",
			in.BackupAt.Shown().UTC().Format(time.RFC3339), why, newer)}
	}
	// NEVER FRESH LATE: the copy is judged at the latest the fleet's time can
	// be, against its start at the earliest, so a node behind or a taker
	// ahead refuses early rather than trim on a copy past the policy.
	if in.BackupMaxAge > 0 && !in.BackupAt.Fresh(in.FleetTime, in.BackupMaxAge) {
		return Term{Name: TermBackupFloor, Detail: fmt.Sprintf(
			"the newest backup is %s old, past the %s this deployment accepts",
			in.BackupAt.Age(in.FleetTime).Round(time.Second), in.BackupMaxAge)}
	}
	return Term{Name: TermBackupFloor, Seq: in.BackupFloor, Known: true,
		Detail: fmt.Sprintf("the newest backup covers up to %d", in.BackupFloor)}
}

// snapshotFloor is the k-th highest verified snapshot position, and the trim
// may not pass one past it.
func (in TrimInputs) snapshotFloor() Term {
	if !in.CountedReadable {
		return Term{Name: TermSnapshotFloor, Detail: in.countedUnknown(
			"how many nodes hold a snapshot is unknown")}
	}
	// A SOLO FLEET IS SATISFIED BY CONSTRUCTION, not deadlocked: no
	// snapshot loop runs there, and a single node recovers from a backup,
	// which the backup term gates.
	if len(in.Counted) < 2 {
		return Term{Name: TermSnapshotFloor, Seq: SeqUnbounded, Known: true,
			Detail: "a single node takes no snapshots; it is recovered from a " +
				"backup, which the backup term gates"}
	}
	var have []uint64
	var stale, past int
	for _, n := range in.Counted {
		if !n.HasSnapshot {
			continue
		}
		if in.unplaced(n.SnapshotGeneration, n.SnapshotSeq) != "" ||
			!in.EachOwn && n.SnapshotGeneration > in.Generation {
			// A SNAPSHOT FROM ANOTHER GENERATION IS NOT A DONOR, nor a
			// block: nobody on this generation can adopt it, so the
			// node holds none. Counted, it would license removing
			// records no adoptable artefact covers. One past the log's
			// end is refused by every joiner alike ([StandingOfCopy]).
			if in.pastEnd(n.SnapshotSeq) {
				past++
			} else {
				stale++
			}
			continue
		}
		have = append(have, n.SnapshotSeq)
	}
	k := min(len(in.Counted), SnapshotDonorsRequired)
	if len(have) < k {
		detail := fmt.Sprintf(
			"%d of %d counted nodes hold a verified snapshot and %d are needed, "+
				"so that losing any one donor still leaves a usable artefact",
			len(have), len(in.Counted), k)
		if stale > 0 {
			detail += fmt.Sprintf(", and %d more hold one from an earlier generation, which names a "+
				"sequence space this log no longer has", stale)
		}
		if past > 0 {
			detail += fmt.Sprintf(", and %d more hold one from before the log lost records, past its end", past)
		}
		return Term{Name: TermSnapshotFloor, Detail: detail}
	}
	sort.Slice(have, func(i, j int) bool { return have[i] > have[j] })
	kth := have[k-1]
	// The trim may not pass the k-th snapshot's own position: a record at
	// it is the first one a node adopting that artefact has to replay.
	return Term{Name: TermSnapshotFloor, Seq: kth + 1, Known: true, Detail: fmt.Sprintf(
		"%d node(s) hold a snapshot and the %d-th highest is at %d",
		len(have), k, kth)}
}

// feed is how far the wake feed has scanned.
func (in TrimInputs) feed() Term {
	if !in.HasFeed {
		// ABSENT, NOT ZERO: with no consumer to wait on, `0` would block
		// the trim for ever on a term the domain does not have.
		return Term{Name: TermFeedAckFloor, Absent: true,
			Detail: "this domain has no wake feed"}
	}
	if !in.FeedReadable {
		return Term{Name: TermFeedAckFloor, Detail: "the wake consumer could not be read"}
	}
	return Term{Name: TermFeedAckFloor, Seq: in.FeedAckFloor, Known: true,
		Detail: fmt.Sprintf("the wake feed has scanned past %d", in.FeedAckFloor)}
}

// TrimInterval is how often the trim evaluates the six terms, applies what
// they permit and publishes what it concluded.
//
// FIFTEEN MINUTES: a tick costs a handful of round trips per domain (a stream
// info, a register listing, one or two reads for the age floor), and
// buys a cleared term (a backup landing, a node catching up) freeing disk
// within a quarter hour rather than at the next restart.
//
// Declared beside the arithmetic, not the loop, because it is also the trim's
// RESOLUTION: `blocked_since` moves only on a tick, so a block is dated and
// seen to clear up to one interval late. The `trim_blocked` alarm adds one of
// it to its window from this constant, never a copy (ADR-0015).
const TrimInterval = 15 * time.Minute

// TrimHoldStale is how long the trim must watch one write of a hold stand
// unrenewed before it ignores the hold ([HoldWatch]).
//
// FOUR HEARTBEATS, as for every cached coordination fact: a holder may miss
// three beats and be alive, so a longer silence is a crashed holder, and
// pinning the log for ever on it would let one failed join stop the fleet
// trimming. A live holder renews on [TrimHoldHeartbeat] ([HoldTail]). At the
// trim's cadence a crashed holder's last write is ignored at its second listing.
//
// IGNORED, NOT DELETED: an owner's key has one writer (its release, or its
// next pin replacing it), and a trim deleting what it judged stale would race
// the renewal and drop a live pin.
const TrimHoldStale = 4 * coord.ReconcileInterval

// TrimHoldHeartbeat is how often a holder renews its pin on the replay tail
// ([HoldTail]).
//
// A QUARTER OF [TrimHoldStale], so a holder may miss three beats and still be
// believed. Declared once, beside its bound, for every holder: a heartbeat
// slower than the bound would have the trim ignore a live pin.
const TrimHoldHeartbeat = TrimHoldStale / 4
