package statelog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/words"
)

// ErrReanchorRefused reports a generation transition that was not permitted.
var ErrReanchorRefused = errors.New("statelog: reanchor refused")

// refuseReanchor is a reanchor refused for the reason format says, told to the
// operator in those words ([Telling]) and standing on [ErrReanchorRefused].
func refuseReanchor(format string, args ...any) error {
	return &Telling{Say: fmt.Sprintf(format, args...), Err: ErrReanchorRefused}
}

// stoppedReanchor is a reanchor that stopped on a fault, told to the operator
// as format says (what was committed and what to do) with the fault kept for
// the log.
func stoppedReanchor(fault error, format string, args ...any) error {
	return &Telling{Say: fmt.Sprintf(format, args...), Err: fault}
}

// A REANCHOR MOVES ONE DOMAIN, and the generation it moves is that domain's.
// Every fact it is decided from (the creation instant, the first surviving
// sequence, this node's position, the fleet's high-water mark) is about ONE
// stream, and each domain has its own stream, sequence space and generation
// ([Position] carries the stream beside the generation). Keying every domain's
// checkpoint to the one stream named makes the others' next boot find them
// "recreated", and reanchoring those does the same back: no convergence. So a
// reanchor advances one domain's generation and leaves every other domain's
// checkpoint (generation, sequence, keyed instant) where it was, as the
// positions register, the trim's floors and a join's artefacts already do.

// ReanchorGuard is what an operator must satisfy before a domain's generation
// moves.
type ReanchorGuard struct {
	// Confirm is what the operator typed, which must name the live stream's
	// own creation instant ([ConfirmationOf]): a guard against running the
	// verb on the wrong estate, the one mistake that cannot be undone.
	Confirm string

	// Force overrides the "only the most caught-up node may reanchor" rule, and
	// goes on without records that are gone ([ReanchorInputs.Lacking]); its message
	// must name exactly what may be lost.
	Force bool

	// Discard accepts that a RESTORED log's records these rows do not hold
	// (written after the restore by a node whose rows were the copy's age)
	// are applied nowhere ([ReanchorInputs.Unheld]), or are gone
	// ([ReanchorInputs.Gone]). Without it such a
	// reanchor refuses, naming the newest, since following the log from its
	// end silently loses acknowledged writes. Not Force: Force answers "I
	// cannot ask the fleet who is most caught up", which says nothing about
	// a log's tail, so forcing must not also discard. And that what a RECREATED or
	// ABANDONED one skips is void ([ReanchorInputs.Skipped]).
	Discard bool
}

// ConfirmationOf renders a stream's creation instant the way an operator is
// asked to echo it: RFC 3339 with nanoseconds, the one spelling every surface
// prints (the status read's JSON time, the CLI, a `wrong_stream` refusal).
// Whole seconds would refuse what the CLI printed, since a real broker's
// instant has a fraction.
func ConfirmationOf(created time.Time) string {
	return created.UTC().Format(time.RFC3339Nano)
}

// confirms reports whether what the operator typed names instant, at the
// precision a stream's identity is compared at ([identityResolution]). Parsed,
// not compared as text, so another zone or trailing zeros still confirm; and
// truncated, since a checkpoint row keeps microseconds while the broker
// reports nanoseconds.
func confirms(typed string, instant time.Time) bool {
	at, err := time.Parse(time.RFC3339Nano, typed)
	if err != nil {
		return false
	}
	return at.Truncate(identityResolution).Equal(instant.Truncate(identityResolution))
}

// ConfirmsStream refuses a confirmation that doesn't name the instant stream was created at, live.
func ConfirmsStream(typed, stream string, live time.Time) error {
	switch {
	case live.IsZero():
		// NO INSTANT IS NO CONFIRMATION: the check below would compare
		// against the year one, keying the checkpoint to an unnamed stream.
		return refuseReanchor("%s's creation instant is unknown, so there's "+
			"nothing a confirmation could name. Read the stream again", stream)
	case !confirms(typed, live):
		return refuseReanchor("the confirmation names %q and the "+
			"live stream %s was created at %s. Running this on the wrong estate "+
			"can't be undone", typed, stream, ConfirmationOf(live))
	}
	return nil
}

// ReanchorInputs is everything the guards read, and the one stream they were
// read from.
type ReanchorInputs struct {
	// Node is this node's id, for a refusal that has it evict itself
	// ([ReanchorInputs.Splitting]).
	Node string

	// Stream is the log the operator named, the one these facts were read
	// from. No guard reads it; the log lines carry it so a high-water mark
	// has a stream to be read against.
	Stream string

	// StandsAt is the record this node's applier stands at for good ([Runner.StandsAt]), nil for none.
	StandsAt *BadRecord

	// StreamCreatedAt is the LIVE stream's creation instant, read in the
	// same answer as FirstSeq: ONE value the confirmation is checked
	// against, a `wrong_stream` refusal names and the new checkpoint is
	// keyed to. An instant sampled at boot is stale once the stream is
	// rebuilt under a running node, and keying to it makes the next boot
	// find the domain recreated again.
	StreamCreatedAt time.Time

	// KeyedTo is the instant this domain's checkpoint row was keyed to
	// before the transition, zero with no checkpoint. Equal to
	// StreamCreatedAt, the case is restored rather than recreated
	// ([ReanchorInputs.Case]). The generation record carries it, so the
	// audit names the stream the fleet walked away from.
	KeyedTo time.Time

	// FirstSeq is the live stream's first surviving sequence and LastSeq
	// the last it wrote, both in the SAME answer as StreamCreatedAt: they
	// decide the case ([ReanchorCase]) and its checkpoint, and read
	// separately they can straddle a rebuild. A recreated stream's
	// checkpoint is one below FirstSeq (zero on a fresh stream); a restored
	// one's is LastSeq, or one below Start.
	FirstSeq uint64
	LastSeq  uint64

	// Start is, for the RESTORED case of a domain that claims no identity, the
	// first sequence these rows have to read ([StartAfter]): every node goes on
	// from its own rows there, so what the others wrote after the restore is
	// read, not followed from past its end. Zero for every other case.
	Start uint64

	// Diverged reports that the log holds, at this node's checkpoint,
	// another record than the one the checkpoint names ([ErrLogDiverged],
	// [CheckpointDiverged]): the restored case by another route, a broker
	// back from an older copy and written past these rows before this node
	// looked.
	Diverged bool

	// Repeats is what doing this node's last reanchor of the log AGAIN rests on, nil where
	// that is not the question ([ReanchorRepeated], [RepeatOf]), and Opener the sequence of
	// the record that one appended while the rows have not consumed it, else zero. A log
	// that ends below Opener lost it, wherever Position stands.
	Repeats *Repeat
	Opener  uint64

	// Unheld is, for the RESTORED case of a domain that claims identity,
	// the newest record on the log that writes rows these rows do not hold
	// ([UnheldTail]), nil when none. It and every record above it came
	// after the restore, and following the log from its end applies none of
	// them, so the transition refuses without [ReanchorGuard.Discard]. For the
	// REPEATED case, the newest it makes void ([VoidedTail]), on the same word.
	//
	// Nil for every other case: a recreated log is followed from its first
	// record and an abandoned one from these rows' checkpoint, so each
	// applies everything past its start but for Skipped, as does a restored
	// log of a domain claiming no identity (Start).
	Unheld *TailRecord

	// LackedBelow is the first record that these rows may lack of those a trim took, where Unheld names one and they
	// hold none that it has left, 0 for none ([LackedBelow]).
	LackedBelow uint64

	// Skipped is what those two make void in the generations they skip ([SkippedBy]). It
	// takes [ReanchorGuard.Discard] where a node that isn't evicted wrote any.
	Skipped SkippedRecords

	// Regained is what these rows went on without after a trim and the log holds again ([Regained]). It takes
	// that flag too. Relost is what of that lies below the log's first record on a restored log, nil for none: the
	// restore can have brought it back, and a trim have taken it again.
	Regained RegainedRecords
	Relost   *GoneRecords

	// Behind is what a reanchor leaves out behind an earlier one's record that a trim took ([Behind]). It takes
	// that flag unless the log shows that those writes were refused.
	Behind VoidBehind

	// Opened is the sequence of THIS node's own record opening the
	// generation this reanchor would open, left by an earlier attempt that
	// failed before its checkpoint committed ([OwnGeneration]), zero when
	// none. The restored case's checkpoint goes one below it, and the walk
	// for Unheld stops there: it is this node's transition, not a write
	// made after the restore.
	Opened uint64

	// ReanchoredPeers are the peers, by node id, that already re-anchored THIS
	// stream: they stand at, or opened, a later generation of this domain than this
	// node's checkpoint, or ANY on a stream built since these rows came from the log,
	// whose numbers start again. By name, because the refusal sends the operator to one.
	// ANY refuses, force or no force but where [ReanchorInputs.goesOn]: a second reanchor
	// would open the same generation over a different prefix of the lost history, violating
	// the identity claim for ever with no log to reconcile from.
	//
	// A peer at this node's own generation is not one: the most-caught-up rule below
	// weighs it, or no fleet of two could ever re-anchor. Nor is an EVICTED peer, whose
	// decommissioned row would refuse for ever ([ReanchorInputs.Abandoned]).
	ReanchoredPeers []string

	// FurtherOnDeleted are the peers whose rows, like this node's, are of a stream deleted
	// since, and from a later reanchor, the furthest first. They re-anchored nothing on the
	// live one, but theirs is the later history. ANY refuses, force or no force, as above.
	FurtherOnDeleted []FurtherPeer

	// Elsewhere is every OTHER log a live peer re-anchored past this node's rows.
	// ANY refuses, force or no force: this node adopts that peer's database
	// whole, which a generation only it holds of this log would prevent, and the
	// peer could not adopt this node's either.
	Elsewhere []ReanchoredElsewhere

	// Position is this node's committed sequence at the OLD generation,
	// and Highest the highest any peer published at that generation ON THE
	// SAME STREAM (the one these rows are keyed to, or any when unkeyed),
	// counting only peers holding history the LOG DOES NOT: whose
	// checkpoint record the log lacks or holds another record for, or which
	// name none ([coord.DomainPosition.CheckpointStoredAt]). Another
	// generation or stream is another number space, and a peer on the log
	// loses nothing. Only the most caught-up node may reanchor, since what
	// it did not apply the fleet loses; evicted peers are left out as in
	// ReanchoredPeers.
	Position uint64
	Highest  uint64

	// Trimmed is whether the log was built again under these rows and lost its beginning
	// since, Unplaced the nodes whose eviction on a log without it releases nobody for that, and Lasting
	// those among them whose eviction this node then applies ([Rebuilt]). PassedAt is the
	// highest generation ReanchoredPeers opened or stand at, and Passed the rows the register
	// has of theirs on the live log, or that log up to LastSeq for one with no row: what a
	// forced reanchor opens past, and gives up. PassedAt is also where the trim's floor stands and
	// the highest any row of the register shows ([NumberUsed]): both outlive the record that
	// opened that generation, and this node's rows of it.
	Trimmed           bool
	Unplaced, Lasting []string

	// Gated is the nodes of which the log still holds an eviction or a readmission ([Standings.Gated]): it takes
	// one more of them from rows it takes no other from ([ReanchorInputs.evicts]).
	Gated []string

	// Out is who evicted this node, so that from these rows it can evict nobody ([Rebuilt.Out]).
	Out      string
	PassedAt uint32

	// Trim is what the trim published before it removed what lies below FirstSeq.
	Trim   TrimmedAt
	Passed []GivenUp

	// Reanchors is the reanchors these rows stand after, judged by this log ([JudgeReanchors]).
	Reanchors JudgedReanchors

	// Ahead is every peer Highest was chosen from, whose rows a forced reanchor gives
	// up ([ReanchorPlan.GivenUp]) unless these went through its record.
	Ahead []AheadPeer

	// Kept is what the log's newest generation was opened over and the log lost since, the newest first, and who holds it, this
	// node included ([WhoHolds]).
	Kept []LostRecord

	// Voids is which of Kept goes void: what each generation that this reanchor goes past was opened over and these rows don't hold,
	// the newest first. WHO TOOK THE ROWS IT WAS OPENED OVER HAS IT, and loses it with these ones. Not what [Followed.Held] names.
	Voids []LostRecord

	// Rowless is each other node that the log shows and the register has no row of, where something is lost ([WhoHolds]): a register
	// restored from a copy may lack others too, so nobody can say of a record that no node holds it ([ReanchorInputs.goWith]).
	Rowless []RegisterRow

	// OwnTail is the last record of these rows where the log doesn't hold it, and who else may ([WhoHolds]), nil where it does.
	OwnTail *LostRecord

	// ReadOn is the evicted nodes that count again once they were started and have read on ([WhoHolds]).
	ReadOn []ReadsOn

	// TailGivenUp is who gave these rows up as they are, so that this node takes a snapshot without them by itself. Zero without an
	// OwnTail.
	TailGivenUp RowsGivenUp

	// Others is every other node's row, one that stands evicted included, and OwnEvicted whether this node does.
	Others     []RegisterRow
	OwnEvicted bool

	// AfterEviction is what the refusal that sends to evict [ReanchorInputs.Evictees] gives up ([OnceEvicted]), and EachWay the nodes
	// whose rows would give up what the log holds ([EachWay]).
	AfterEviction VoidedBy
	EachWay       map[string]VoidedBy

	// EvictedOn is the other logs on which one of those stands past this node's rows, or holds what that log lost: the eviction counts there too.
	EvictedOn []words.Said

	// OnLog is every other peer beside Ahead whose rows are of these rows' log, at the record it stands on:
	// such a one loses nothing but where a trim took what it read and these didn't.
	OnLog []GivenUp

	// Peers is where the register has every peer that counts ([ReanchorInputs.Weigh]), an evicted one that read on among them.
	Peers []PeerStanding

	// waitsOn is those of Peers whose rows hold a record that the log lost, by what each node refuses its writes for
	// ([RowsPast]). THE FORCE FLAG DOESN'T CHANGE THAT where nothing is opened: they count until they are evicted.
	waitsOn []string

	// Running is each of [ReanchorInputs.Passes] that the fleet still sees, and RunningUnread why nobody
	// could tell. ANY REFUSES, force or no force ([ReanchorInputs.pastRunning]).
	Running       []SeenPeer
	RunningUnread error

	// Writing is who wrote Unheld, where the fleet still sees that one: it writes on ([ReanchorInputs.writesOn]).
	Writing *SeenPeer

	// Through is the generations of this log these rows went through ([WentThrough]),
	// which its record says ([Decided.From]).
	Through []uint32

	// RegisterReadable reports whether every row of the register could be
	// read. Where not, the comparison above leaves out UnreadRows, or
	// everybody where the store didn't answer, and only an explicit force proceeds.
	RegisterReadable bool

	// UnreadRows is the other nodes whose row is there and can't be read. Everybody else's counts as ever.
	UnreadRows []string

	// FloorUnread is why the trim's floor couldn't be read, nil where it was: whether the trim removed the
	// record of a later generation isn't known then, and only an explicit force opens the next.
	FloorUnread error

	// Generation is THIS DOMAIN's generation, read LOCALLY from its own
	// checkpoint: the verb runs when coordination may be what was lost, and
	// the checkpoint is what every other reader of the generation takes.
	Generation uint32

	// GonePeers is who the plan goes past because an eviction lets it ([Standings.Gone]), and
	// CameBack who was evicted and has gone on since, so that it counts again.
	GonePeers, CameBack []string

	// Abandoned is the highest generation of this domain opened by a node
	// the fleet has EVICTED, when above Generation, else zero: read from the
	// evicted node's position row, its trim floor and its generation records
	// on the log. That generation's history is on no disk the fleet has, so
	// it is no guard (ReanchoredPeers and Highest leave evicted peers out,
	// or every node waits for ever on a donor that is gone), yet not
	// ignored: its NUMBER was used, so the transition opens the one after
	// it, and records written in the skipped generations are VOID where
	// this node follows the log from ([ReanchorPlan.From]).
	Abandoned uint32

	// OwnOpened is the highest generation past these rows' that a record of this node's own
	// opened on the log, 0 for none: an attempt that stopped behind it, which the next finishes.
	// OwnHere is that it says it was opened over these very rows ([OpenedOver]), and
	// OwnElsewhere over others, so nodes may stand in it with those: it isn't these rows' to finish,
	// and they open the one after it.
	OwnOpened             uint32
	OwnHere, OwnElsewhere bool

	// Followed is the generation already open that these rows go on into, nil where they
	// don't ([FollowOf]): then no other case is weighed.
	Followed *Followed

	// ReadBefore is how far this node had read before its database was replaced, where its rows don't hold
	// that and don't come to it ([ReadBefore]), nil otherwise. It takes [ReanchorGuard.Discard].
	ReadBefore *HeldRecord

	// ReadBy is the witness that says so, the register where it is empty. ReadUnread is instead why a witness
	// couldn't be read, over rows that hold nothing: how far they had read is not known ([LostRead.Unread]).
	ReadBy     ReadWitness
	ReadUnread string

	// Readmits is how a readmission of each of [ReanchorInputs.Readmitted] is judged: nil where it's permitted
	// ([PermitReadmission]). One it doesn't name couldn't be judged. FOR THE WORDS ALONE.
	Readmits map[string]error

	// AsksEvicted is whether this node asks that although it stands evicted ([LostRead.Evicted]). FOR THE WORDS ALONE:
	// whether it may open a generation is read again, last ([ReanchorDeps.Evicted]).
	AsksEvicted bool

	// PeersRead is every peer that counts and had read what neither its rows nor the log hold, nor these for all
	// that is known ([PeerReadBefore]).
	PeersRead []PeerRead

	// ClaimsIdentity is the domain's own [Domain.ClaimsIdentity], which
	// decides whether the two fleet guards apply ([PermitReanchor]).
	// [Reanchor] takes it from the domain, never its caller.
	ClaimsIdentity bool

	// Lacks is, on a domain that claims no identity, that the trim or the log's age
	// removed records of this stream these rows never held, and LacksUnread why nobody
	// could say, nil where somebody could ([ReanchorInputs.Lacking]). LacksSince is the broker's instant past which
	// records may be missing: the newest one the rows consumed, or the stream's creation.
	Lacks       bool
	LacksUnread error
	LacksSince  time.Time

	// RemovedAt is, on such a domain, the instant of the newest record the trim removed
	// of this stream ([Removed.NewestAt]). The new checkpoint accounts for it, or what
	// the operator accepted going on without would be found missing again.
	RemovedAt time.Time
}

// Abandon counts gen as one only an evicted node held, or whose record applies nowhere
// ([Rebuilt.Dropped]), where its number is past these rows' ([ReanchorInputs.Abandoned]).
func (in *ReanchorInputs) Abandon(gen uint32) {
	if gen > in.Generation {
		in.Abandoned = max(in.Abandoned, gen)
	}
}

// AbandonStood is [ReanchorInputs.Abandon] for a generation an evicted node stood in, unless
// the log says that one which isn't evicted opened it, this node included: whoever took that
// one's rows stood in it as well, so evicting one of them leaves it the fleet's.
func (in *ReanchorInputs) AbandonStood(gen uint32, openers map[uint32]string, evicted map[string]bool) {
	if opener := openers[gen]; opener == "" || evicted[opener] {
		in.Abandon(gen)
	}
}

// over is the open generation that a reanchor from these facts goes on over, 0 where there is none.
func (in ReanchorInputs) over() uint32 {
	if in.Followed == nil {
		return 0
	}
	return in.Followed.Generation
}

// goesOn is whether [ReanchorGuard.Force] takes this node past peers that stand further
// ([ReanchorInputs.Splitting]): where it can evict none of them, it is the one way on once no node
// at the new generation is left. Every other log refused has to be such a one too.
func (in ReanchorInputs) goesOn() bool {
	return (in.evictsNobody() && len(in.evictable()) == 0 || len(in.ReanchoredPeers) == 0 && len(in.FurtherOnDeleted) == 0) &&
		!slices.ContainsFunc(in.Elsewhere, func(e ReanchoredElsewhere) bool { return !e.Trimmed && !e.OffLog })
}

// evictsNobody is whether no eviction from these rows counts: on a log that lost its beginning since it was
// built again, on one a restore left behind them ([ReanchorInputs.offLog]), on one that begins past them
// ([ReanchorInputs.below]), or below the floor that a trim published ([ReanchorInputs.belowFloor]).
func (in ReanchorInputs) evictsNobody() bool {
	return in.Trimmed || in.offLog() || in.below() || in.belowFloor()
}

// evicts is whether an eviction of node from these rows counts. BELOW THE TRIM'S FLOOR too, where these are left behind
// and the log still holds an earlier word on that node: the write is weighed against that record, and the floor is asked
// about only where there is none ([Publisher.expectOnLog]). NOT WHERE THE LOG BEGINS PAST THESE ROWS: they never apply up to
// that record, so an eviction from them keeps nothing that the force flag gives up.
func (in ReanchorInputs) evicts(node string) bool {
	return !in.evictsNobody() || in.belowFloor() && !in.Trimmed && !in.offLog() && in.Out == "" &&
		len(in.ReanchoredPeers) > 0 && slices.Contains(in.Gated, node)
}

// evictable is the peers that re-anchored the log and whose eviction counts, though these rows can evict no other.
func (in ReanchorInputs) evictable() []string {
	return slices.DeleteFunc(slices.Clone(in.ReanchoredPeers), func(node string) bool { return !in.evicts(node) })
}

// offLog is whether the log is the one these rows came from and holds less than they do, or
// another record at their checkpoint: every write of this node's is then refused. It asks no
// [ReanchorInputs.Case], whose answer names who can be evicted and so asks this.
func (in ReanchorInputs) offLog() bool {
	if in.Followed != nil {
		return in.Followed.Off || in.Followed.Parted || in.Followed.Trimmed
	}
	return IdentityOf(in.KeyedTo, in.StreamCreatedAt, true) == StreamSame &&
		(pastEnd(in.reach(), in.LastSeq) || in.Diverged)
}

// below is whether the log begins past the next record these rows would read, an empty database's
// among them: an eviction from them is refused, since what a trim took may answer it.
func (in ReanchorInputs) below() bool {
	return (in.KeyedTo.IsZero() || IdentityOf(in.KeyedTo, in.StreamCreatedAt, true) == StreamSame) &&
		!Replayable(in.Position, in.FirstSeq)
}

// belowFloor is whether the log holds the next record these rows would read, an empty database's among them, and a
// trim published in their own generation that it may take it. A floor that can't be read says neither
// ([ReanchorInputs.unfloored]).
func (in ReanchorInputs) belowFloor() bool {
	return (in.KeyedTo.IsZero() || IdentityOf(in.KeyedTo, in.StreamCreatedAt, true) == StreamSame) &&
		Replayable(in.Position, in.FirstSeq) && !in.Trim.Evicts(in.Generation, in.Position, in.FirstSeq)
}

// unfloored is refusal, which sends the operator to evict a peer, saying that nobody can tell whether a node can:
// the trim's floor of this log, or of another that the peer re-anchored, couldn't be read, and an eviction is refused
// there until it can ([untold]).
func (in ReanchorInputs) unfloored(refusal error) error {
	var told *Telling
	var logs []words.Said
	for _, e := range in.Elsewhere {
		if log := words.Said(e.Stream); untold(e.FloorUnread) && !slices.Contains(logs, log) {
			logs = append(logs, log)
		}
	}
	// Of those that the log still holds a word on, an eviction asks for no floor ([ReanchorInputs.evicts]).
	known := in.Out == "" && len(in.ReanchoredPeers) > 0 && !slices.ContainsFunc(in.ReanchoredPeers,
		func(node string) bool { return !slices.Contains(in.Gated, node) })
	if untold(in.FloorUnread) && !in.evictsNobody() && !known {
		logs = append([]words.Said{words.Said(in.Stream)}, logs...)
	}
	if len(logs) == 0 || !errors.As(refusal, &told) {
		return refusal
	}
	return &Telling{Say: fmt.Sprintf("%s. The floor that the trim published of %s couldn't be read, so nothing says which "+
		"node can still write an eviction there. "+inAMinute+", before you evict one",
		strings.TrimSuffix(told.Say, "."), words.And(logs)), Err: told.Err}
}

// untold is whether unread, why a trim's floor couldn't be read, keeps everybody from telling who can write an eviction there.
//
// NOT A DAMAGED ROW, which an eviction goes past ([Publisher.clearForZero]): the log's own start decides there, as where no
// trim published a floor. Told to wait for the row, an operator could wait for a trim that waits for the eviction.
func untold(unread error) bool {
	return unread != nil && !errors.Is(unread, coord.ErrFloorUnreadable)
}

// inAMinute is what to do where the store didn't answer.
const inAMinute = "Ask again in a minute"

// askAgain is what to do about stream's floor, which unread kept from being read, before any flag. A DAMAGED ROW STAYS
// until a trim writes it anew ([floorClears]), which only a node in service on the log does, so waiting helps beside one alone.
func askAgain(stream string, unread error) string {
	if !errors.Is(unread, coord.ErrFloorUnreadable) {
		return inAMinute
	}
	return fmt.Sprintf("The trim's row for %s is damaged, and a trim writes it anew only on a node whose rows are in service on "+
		"this log: see \"An unreadable trim floor\" in docs/guides/retention.md. If another node's are, ask again in a minute", stream)
}

// Next is the generation a reanchor opens: the one after every one this domain has used, an
// evicted node's included ([ReanchorInputs.Abandoned]), since that one's record holds its
// subject and a second opening is two histories under one number. NOR BELOW ONE THIS NODE
// OPENED AND DIDN'T FINISH, which stands on the log and would stop its applier.
func (in ReanchorInputs) Next() uint32 {
	next := max(in.Generation+1, in.Abandoned+1, in.PassedAt+1, in.OwnOpened)
	if in.OwnElsewhere {
		next = max(next, in.OwnOpened+1)
	}
	if in.Followed != nil {
		next = max(next, in.Followed.Generation+1)
	}
	return next
}

// Lacking is the refusal of a reanchor that would go on without records only a peer's
// rows still hold, or the database this node had ([ReanchorReplaced]), which the operator
// accepts with [ReanchorGuard.Force]; nil where nothing is missing.
func (in ReanchorInputs) Lacking() error {
	switch {
	case in.Followed != nil:
		return in.Followed.asks(in)
	case in.passed() != nil:
		return in.passed()
	case in.ClaimsIdentity || !in.Lacks && in.LacksUnread == nil:
		return nil
	case errors.Is(in.LacksUnread, ErrRemovedUnstated):
		return refuseReanchor("%s starts at %d now, and whether records that this node's rows lack are gone from below "+
			"that isn't known: no trim's row says any more what was removed. This node adopts a peer's snapshot by itself, "+
			"which brings them. If no node has one to give, re-run with the force flag: what those records held is then missing "+
			"here for good",
			in.Stream, in.FirstSeq)
	case in.LacksUnread != nil:
		return refuseReanchor("%s no longer holds its first records, and whether any this node's rows "+
			"lack are among them isn't known: what the trim removed couldn't be read. "+inAMinute+", or re-run with the "+
			"force flag if going on without them is accepted", in.Stream)
	}
	return refuseReanchor("%s starts at %d now, and records written to it since %s are gone from below "+
		"that. This node's rows never had them: they're in other nodes' rows alone. This node "+
		"adopts a peer's snapshot by itself, which brings them. If no node has one to give, re-run with "+
		"the force flag, which goes on without them", in.Stream, in.FirstSeq,
		in.LacksSince.UTC().Format(time.RFC3339Nano))
}

// passed is the refusal of a reanchor from rows that a trim passed, which the force flag accepts, nil for any other's.
func (in ReanchorInputs) passed() error {
	which, _, err := in.Case()
	gone := in.neverRead()
	if err != nil || which != ReanchorPassed || gone == nil {
		return nil //nolint:nilerr // Case's refusal is reported by Case
	}
	others := "If another data node's rows hold them, start that node, and this one takes its snapshot by itself"
	if holds := in.fuller(); len(holds) > 0 {
		nodes := make([]string, len(holds))
		for i, peer := range holds {
			nodes[i] = peer.Node
		}
		others = fmt.Sprintf("The rows of %s hold more of them: start one of those, and this node takes its snapshot by "+
			"itself", words.And(nodes))
	}
	// THE TRIM'S ROW NAMES ONE RECORD, the last it took, so of rows that end further down nothing is known ([TrimWord]).
	apart := ""
	if in.Position > 0 {
		apart = fmt.Sprintf(" Nothing shows any more whether the log and these rows still agreed up to %d: if the log was "+
			"restored from an older copy and written to while this node was away, these rows lack records from there too.",
			in.Position)
	}
	return refuseReanchor("%s begins at %d now and this node's rows end at %d in generation %d, so records %d to %d are gone "+
		"from it and these rows never had them.%s %s. %s. Otherwise nothing brings them back: re-run with the force flag, "+
		"which opens the next generation from these rows and what the log holds. THAT MAKES THE LOSS FINAL, of any "+
		"eviction among them too: look at `crewlet retention status` afterwards. A node that comes back later takes this "+
		"one's rows", in.Stream, in.FirstSeq, in.Position, in.Generation, gone.From, gone.To, apart, in.putBack(), others)
}

// FurtherPeer is a peer of [ReanchorInputs.FurtherOnDeleted].
type FurtherPeer struct {
	Node string

	// Level is whether the number its reanchor opens is none above this node's own, as
	// [ReanchoredElsewhere.Level].
	Level bool
}

// ReanchoredElsewhere is one other log a peer already re-anchored.
type ReanchoredElsewhere struct {
	// Stream is that log, and Peer who re-anchored it.
	Stream string
	Peer   string

	// Needs is whether Peer's rows hold what the log being re-anchored lost, so
	// that it has to be re-anchored there as well. Where they don't, the verb
	// refuses on Peer too: that log goes on from its own records.
	Needs bool

	// Behind is whether this node stands past Peer's rows of a log as well, by its
	// own reanchor or an adopted one, so that neither can adopt from the other any
	// more.
	Behind bool

	// Level is whether Peer's number on that log is none above this node's own, as on one
	// that was built again: this node then doesn't adopt Peer's snapshot by itself.
	Level bool

	// Deleted is whether Peer's rows of that log are of a stream deleted since, as this
	// node's are ([ReanchorInputs.FurtherOnDeleted]).
	Deleted bool

	// Trimmed is [ReanchorInputs.Trimmed] of that log, or that it begins past this node's rows, or that a trim
	// may take what they would read next and it holds no word on Peer. OffLog is whether a restore left it
	// behind them ([ReanchorInputs.offLog]).
	Trimmed, OffLog bool

	// FloorUnread is why the trim's floor of that log couldn't be read, so that nothing says whether an eviction
	// of Peer would be taken there. Nil where it was, where the log holds a word on Peer, or with Trimmed or OffLog.
	FloorUnread error
}

// Evictees is the peers that the refusal of these facts sends the operator to evict, by name ([ReanchorInputs.splitting]).
func (in ReanchorInputs) Evictees() (nodes []string) {
	if !in.ClaimsIdentity {
		return nil
	}
	if len(in.ReanchoredPeers) > 0 {
		return in.ReanchoredPeers
	}
	for _, peer := range in.FurtherOnDeleted {
		nodes = append(nodes, peer.Node)
	}
	if len(nodes) == 0 && len(in.Elsewhere) > 0 {
		nodes = []string{in.Elsewhere[0].Peer}
	}
	return nodes
}

// Splitting is the refusal no flag waives but where [ReanchorInputs.goesOn], nil where
// nothing splits the fleet: a peer re-anchored this log past these rows, or stands further
// on the one that was deleted, or re-anchored another log. It says the split a reanchor
// would make, then what to do instead.
//
// WHERE THERE IS NOTHING TO RE-ANCHOR the first is left to [ReanchorInputs.Case], whose
// refusal names those peers itself.
func (in ReanchorInputs) Splitting() error {
	if adopt := in.adoption(); adopt != nil {
		return adopt
	}
	splitting := in.splitting()
	if splitting == nil {
		return nil
	}
	refusal := in.unfloored(in.withCameBack(in.evictingGivesUp(splitting)))
	var told *Telling
	if in.goesOn() || !errors.As(refusal, &told) { // [ReanchorInputs.forced] says it of every row that the flag goes past
		return refusal
	}
	names := slices.Clone(in.ReanchoredPeers)
	for _, peer := range in.FurtherOnDeleted {
		names = append(names, peer.Node)
	}
	for _, other := range in.Elsewhere {
		names = append(names, other.Peer)
	}
	return &Telling{Say: strings.TrimSuffix(told.Say, ".") + in.earlierReading(names), Err: told.Err}
}

// earlierReading is what follows a sentence on nodes where the rows of some can't be read now, "" where all can: it goes by what
// those last said.
func (in ReanchorInputs) earlierReading(nodes []string) string {
	by := slices.DeleteFunc(slices.Clone(in.UnreadRows), func(node string) bool { return !slices.Contains(nodes, node) })
	if len(by) == 0 {
		return ""
	}
	return ". That goes by an earlier reading of the register: " + SayRowsUnread(by)
}

// Refused is refused, [ReanchorInputs.Case]'s, with what isn't known of the peers whose eviction it names.
func (in ReanchorInputs) Refused(refused error) error {
	if len(in.ReanchoredPeers) == 0 {
		return refused
	}
	return in.unfloored(in.withCameBack(in.evictingGivesUp(refused)))
}

// splitting is [ReanchorInputs.Splitting] without what isn't known of the evictions it names.
func (in ReanchorInputs) splitting() error {
	if !in.ClaimsIdentity || in.served() {
		return nil
	}
	if len(in.ReanchoredPeers) > 0 {
		if which, _, err := in.Case(); err == nil {
			return in.splittingPassed(which)
		}
	}
	if len(in.FurtherOnDeleted) > 0 {
		return in.splittingFurther()
	}
	if len(in.Elsewhere) > 0 {
		return in.splittingElsewhere()
	}
	return nil
}

// splittingPassed is [ReanchorInputs.Splitting] where a peer already re-anchored this log.
func (in ReanchorInputs) splittingPassed(which ReanchorCase) error {
	have, snapshot, evict := reanchoredPast(in.ReanchoredPeers)
	if which == ReanchorReplaced && in.Followed.undecided() && !in.Followed.Trimmed {
		// THIS NODE'S DATABASE IS THE ONE IT HAD, or nobody stood where it was: it is only left behind, as
		// it is without that generation.
		in.Followed = nil
		if left, _, err := in.Case(); err == nil {
			which = left
		}
	}
	if in.Out != "" && !in.goesOn() {
		return refuseReanchor("%s already re-anchored %s past this node's rows. %s. %s", have, in.Stream,
			in.adopting(snapshot, in.ReanchoredPeers), in.outRemedy())
	}
	if which == ReanchorReplaced && in.Followed != nil {
		alone := ""
		switch {
		case in.goesOn() && in.opensOver():
			final := ""
			if in.Followed.Asks() {
				final = " THAT MAKES THE LOSS FINAL."
			}
			missing := in.Followed.missing(in)
			if in.Followed.gone() != nil {
				missing += fmt.Sprintf(" What that took and only the rows of %s hold may be lost with them.",
					words.And(in.ReanchoredPeers))
			}
			alone = fmt.Sprintf(" From these rows it can evict nobody. So where no other node is left that can, stop %s and re-run "+
				"with the force flag, which opens the next generation from what the log holds.%s%s A node that comes "+
				"back afterwards takes this one's rows, whatever only its own held.", words.And(in.ReanchoredPeers),
				missing, final)
		case in.Followed.Off:
			alone = " From these rows it can evict nobody. They're all that generation was opened over, so where no " +
				"other node is left that can, re-run with the force flag, which gives up nothing."
		}
		adopt := fmt.Sprintf("Adopt %s, which holds all of it: this node does so by itself while one is there to give", snapshot)
		if own, sure := in.tailBeside(in.ReanchoredPeers); own != nil && !in.TailGivenUp.Made() {
			adopt = in.tailKeepsOut(own, snapshot, in.ReanchoredPeers) + ". " + in.Followed.putsBack(in) +
				" To take the snapshot all the same, stop this node. Then " +
				EvictOrMoveAside + ". " + AsksOnce
		} else if own != nil {
			adopt = fmt.Sprintf("Adopt %s: this node does so by itself while one is there to give. That %s", snapshot,
				in.givesTailUp(own, sure))
		}
		return refuseReanchor("%s rows of generation %d of %s or a later one, and %s since that was opened. %s. A peer that's gone "+
			"for good is evicted (%s) before you re-run.%s", have, in.Followed.Generation, in.Stream, in.Followed.behind(), adopt,
			evict, alone)
	}
	if which == ReanchorRecreated && !in.KeyedTo.IsZero() {
		adopt := fmt.Sprintf("Adopt %s instead. A node at a lower generation than that peer's does so by itself. Any other does "+
			"once you stop it, ", snapshot)
		if own, _ := in.tailBeside(in.ReanchoredPeers); own != nil && !in.TailGivenUp.Made() {
			adopt = in.tailKeepsOut(own, snapshot, in.ReanchoredPeers) + ". It does once you stop it, "
		}
		return refuseReanchor("%s already re-anchored %s, and this node's rows are "+
			"from before that log was built again. A second reanchor would apply what the log holds "+
			"now over rows it was never written for, with nothing left to reconcile the two from. "+
			"%s"+MoveAside+" and start it, which gives up what only its "+
			"rows hold. "+AsksOnce+". %s", have, in.Stream, adopt, in.pastRemedy())
	}
	they := "it stands"
	if len(in.ReanchoredPeers) > 1 {
		they = "they stand"
	}
	gone := fmt.Sprintf("A peer that's gone for good is evicted (%s) before you "+
		"re-run: an evicted peer's generation is abandoned, not the fleet's", evict)
	switch {
	case in.offLog():
		gone = in.aloneRemedy(evict, "the log ends before its rows do")
	case in.below():
		gone = in.aloneRemedy(evict, fmt.Sprintf("the log begins at %d, past the next record its rows would read", in.FirstSeq))
	case in.belowFloor() && len(in.evictable()) > 0:
		gone = in.someRemedy()
	case in.belowFloor():
		gone = in.aloneRemedy(evict, fmt.Sprintf("its rows end at %d, and a trim may take what is below %d at any time",
			in.Position, in.Trim.Floor))
	}
	return refuseReanchor("%s already re-anchored %s: %s at a "+
		"later generation of it than this node's %d. A second reanchor from "+
		"this node's rows would open that generation over a different prefix "+
		"of the lost history, and the identity claim would be violated "+
		"silently and for ever, with no log left to reconcile the two from. "+
		"%s. %s", have, in.Stream, they, in.Generation, in.adopting(snapshot, in.ReanchoredPeers), gone)
}

// evictedBefore is refusal, which may be nil, saying of each evicted node further along, or among those it sends to, why this
// doesn't count: it may have read on since, and NOBODY HAD GIVEN THAT UP when it was evicted. Its rows go on only once it's readmitted, so
// that is the first step to them, BY THE RULE THAT JUDGES IT ([ReanchorInputs.readmits]).
func (in ReanchorInputs) evictedBefore(refusal error, among ...string) error {
	ahead := in.further()
	var told *Telling
	var nodes []string
	for _, node := range in.EvictedPeers() {
		if slices.Contains(among, node) || slices.ContainsFunc(ahead, func(p AheadPeer) bool { return p.Node == node }) {
			nodes = append(nodes, node)
		}
	}
	if len(nodes) == 0 || !errors.As(refusal, &told) {
		return refusal
	}
	said := strings.TrimSuffix(told.Say, ".")
	for _, group := range in.byGate(nodes) {
		is, it, its, all := "is evicted, but nothing shows that this covers all it has read", "it", "its", "it"
		up := "stop it and evict it again here"
		if len(group) > 1 {
			is, it, its, all = "are evicted, but nothing shows that this covers all they have read", "one of them", "their", words.And(group)
			up = "stop each of them and evict it again here"
		}
		here, where := " here", ""
		if !in.evicts(group[0]) { // NOR DOES A READMISSION from here land, by the same rule
			here, where = "", ". The readmission takes a node that isn't evicted and follows the log, which this one doesn't. If there's none, "
			if in.FirstSeq <= 1 {
				where += "start a data node under another id with an empty database for it"
			} else { // an empty one can't read on, and the log no longer says who counts ([ReanchorDeps.stood])
				where += fmt.Sprintf("run the verb on %s all the same: the answer there says whether the force flag takes those rows on", it)
			}
			up = fmt.Sprintf("stop %s and re-run with the force flag", all) // which goes past none that runs
		}
		verb, can := in.readmitVerb(group...)
		way := fmt.Sprintf("To go on with %s rows, readmit %s%s FIRST (%s)%s%s", its, it, here, verb, thenReanchor(verb), where)
		if !can {
			ways := make([]string, len(group))
			for i, node := range group {
				ways[i] = fmt.Sprintf("Of %s: %s", node, in.readmits(node).cannot())
			}
			way = strings.Join(ways, ". ")
		}
		if more := fmt.Sprintf(". %s %s: an eviction gives up nothing of what came after it. %s. To give them up, %s", words.And(group), is,
			way, up); !strings.Contains(said, more) { // said already where both flags are asked for ([ReanchorInputs.alsoVoids])
			said += more
		}
	}
	return &Telling{Say: said, Err: told.Err}
}

// evictAgain is what an operator does about a peer whose eviction no longer counts.
func evictAgain(peer string) string {
	return fmt.Sprintf("If its rows go on, adopt them. If it's to go for good, stop it, evict it again (`crewlet "+
		"retention evict %s -confirm %s`), which gives up what only its rows hold, and re-run", peer, peer)
}

// withCameBack is refusal, saying of each peer that was evicted that this doesn't count.
func (in ReanchorInputs) withCameBack(refusal error) error {
	var told *Telling
	if len(in.CameBack) == 0 || in.Out != "" && !in.goesOn() || !errors.As(refusal, &told) {
		return refusal
	}
	it, went := "it", "it went"
	if len(in.CameBack) > 1 {
		it, went = "them", "they went"
	}
	return &Telling{Say: fmt.Sprintf("%s. The eviction of %s on the log doesn't let this node past %s: %s on since, "+
		"the record doesn't say how a node stood, or this reanchor would make it void. Stop %s before you evict again",
		strings.TrimSuffix(told.Say, "."), words.And(in.CameBack), it, went, it), Err: told.Err}
}

// splittingFurther is it where peers stand further on the stream that was deleted.
func (in ReanchorInputs) splittingFurther() error {
	peers := make([]string, len(in.FurtherOnDeleted))
	for i, peer := range in.FurtherOnDeleted {
		peers[i] = peer.Node
	}
	first, there := in.FurtherOnDeleted[0], peers[0]
	hold := "holds"
	if len(peers) > 1 {
		hold, there = "hold", first.Node+", the furthest of them,"
	}
	return refuseReanchor("%s %s rows from a later reanchor of %s than this node's, made before that log was "+
		"deleted, so the history to go on with is there. %s", words.And(peers), hold, in.Stream,
		furtherRemedy(first, there, in.Stream)+in.pastFurther(peers))
}

// pastRemedy is how this node's rows go on where peers re-anchored a log built again: by the
// peers' eviction, or over [ReanchorGuard.Force] where this node can write none.
func (in ReanchorInputs) pastRemedy() string {
	if !in.Trimmed {
		return rebuiltRemedy
	}
	unplaced, back := "", ""
	if of := slices.DeleteFunc(slices.Clone(in.Unplaced), func(node string) bool {
		return !slices.Contains(in.ReanchoredPeers, node)
	}); len(of) > 0 {
		unplaced = fmt.Sprintf(" So the eviction of %s there releases nobody.", words.And(of))
	}
	if lasting := slices.DeleteFunc(slices.Clone(in.Lasting), func(node string) bool {
		return node == in.Node // which its own record brings back
	}); len(lasting) > 0 {
		back = fmt.Sprintf(". This node then applies the eviction of %s, so readmit it here once it has taken this node's snapshot",
			words.And(lasting))
	}
	peers := words.And(in.ReanchoredPeers)
	return fmt.Sprintf("That log lost its first records since, so nobody can tell whether who wrote an eviction "+
		"there was evicted itself before that.%s A snapshot can only come from a node at that log's "+
		"newest generation, so start one if any is left. If none is, stop %s and re-run here with the force "+
		"flag. That gives up what only their rows hold, and what they were told is applied: one that comes back "+
		"takes this node's snapshot. It gives up something here too: this node counts again, whoever evicted it, and "+
		"where a generation record is left on the log, that says who else is evicted, not this node's rows. So look "+
		"at `crewlet retention status` afterwards%s", unplaced, peers, back)
}

// outRemedy is what to do about peers past a node that is evicted itself, from whose rows no eviction
// counts: another node readmits it. ONE STARTED EMPTY can, wherever it comes to stand.
func (in ReanchorInputs) outRemedy() string {
	peers, their := words.And(in.ReanchoredPeers), "its"
	if len(in.ReanchoredPeers) > 1 {
		their = "their"
	}
	back := in.readmits(in.Node)
	if back.refuse != "" {
		left := ""
		if back.left != "" {
			left = ". While one of them is, this one goes on without its rows. " + back.left
		}
		return fmt.Sprintf("If none of those nodes is left, this one can't evict them: %s, and %s%s", in.Out, back.refuse, left)
	}
	return fmt.Sprintf("If none of those nodes is left, this one can't evict them yet: %s, and going past them makes "+
		"void what counts it again. A node left behind as this one is, and not evicted there, can readmit it (%s). "+
		"If there's none, start a data node under another id with an empty "+
		"database. It gets its state from the log, or this node's snapshot where the log lost its beginning. If it comes "+
		"to stand where %s did, go on with its snapshot in the same way, which gives up what only this node's rows hold. If it "+
		"stops where this one did, readmit this node on it. Then evict %s here and re-run, which gives up what only "+
		"%s rows hold", in.Out, back.verb, peers, peers, their)
}

// someRemedy is it where this node can evict only those of whom the log still holds a word ([ReanchorInputs.evictable]).
func (in ReanchorInputs) someRemedy() string {
	some := in.evictable()
	_, _, evict := reanchoredPast(some)
	says := fmt.Sprintf("Where %s is gone for good, evict it here (%s) and re-run: the log still holds an earlier eviction or "+
		"readmission of it, so it takes this one", words.Or(some), evict)
	others := slices.DeleteFunc(slices.Clone(in.ReanchoredPeers), in.evicts)
	if len(others) == 0 {
		return says
	}
	return fmt.Sprintf("%s. It takes none of %s from these rows, since they end at %d and a trim may take what is below %d at "+
		"any time. Once the others are evicted, the verb says how to go past %s", says, words.And(others), in.Position,
		in.Trim.Floor, words.And(others))
}

// aloneRemedy is what to do about peers that re-anchored a log on which this node can evict nobody,
// and since why: another node does, or [ReanchorGuard.Force] stands in where none is left THAT CAN: one that runs may be left behind
// by the same trim or restore, and two such nodes would be sent to one another.
func (in ReanchorInputs) aloneRemedy(evict, since string) string {
	peers, they, it := words.And(in.ReanchoredPeers), "it comes", "its"
	if len(in.ReanchoredPeers) > 1 {
		they, it = "they come", "their"
	}
	return fmt.Sprintf("That gives up what only this node's rows hold, and an eviction among it has to be made "+
		"again. This node can evict nobody here, since %s. So where %s is to go for "+
		"good and another node that counts is up, evict it there (%s) and re-run. If there's none, or it refuses that as well, stop %s "+
		"and re-run here with the force flag. That gives up what only %s rows hold, and what was answered from them "+
		"as applied: when %s back, %s rows are replaced with this node's snapshot", since, peers, evict, peers, it, they, it)
}

// splittingElsewhere is it where a peer re-anchored another log, by whether that peer has
// this one to re-anchor.
func (in ReanchorInputs) splittingElsewhere() error {
	stream, first := in.Stream, in.Elsewhere[0]
	if first.Deleted {
		return in.splittingDeleted(first)
	}
	logs := make([]words.Said, 0, len(in.Elsewhere))
	for _, e := range in.Elsewhere {
		if e.Peer == first.Peer {
			logs = append(logs, words.Said(e.Stream))
		}
	}
	instead := fmt.Sprintf("Re-anchor %s on %s too, with `-force` if it refuses because this node reaches "+
		"further, which gives up what only this node holds. This node then adopts its snapshot by itself. "+unlessKept,
		stream, first.Peer)
	if !first.Needs {
		instead = fmt.Sprintf("%s's rows end within %s, so there's nothing to re-anchor there: that log "+
			"goes on from its own records. To give up what only this node holds past them, stop this node, "+
			MoveAside+" and start it, and it adopts %s's snapshot. "+AsksOnce, first.Peer, stream, first.Peer)
	}
	if first.Level {
		instead = fmt.Sprintf("If %s's rows reach past %s too, re-anchor it there. Then stop this node, "+
			MoveAside+" and start it, and it adopts %s's snapshot. That gives up what only this node holds. "+AsksOnce,
			first.Peer, stream, first.Peer)
	}
	gone := fmt.Sprintf("If %s is gone for good, evict it (`crewlet retention evict %s -confirm %s`) before you "+
		"re-run", first.Peer, first.Peer, first.Peer)
	if first.Behind {
		// Each was told to go on at the other, and neither could adopt. THE ONE THAT GOES ON
		// EVICTS THE OTHER, also over rows of a deleted stream ([Publisher.gateRebuilt]).
		instead = fmt.Sprintf("This node stands past %s's rows of another log as well, so neither can adopt from "+
			"the other any more. One of the two has to be evicted, and what only its rows hold is given up. To go "+
			"on with %s's rows, stop this node, evict it there (`crewlet retention evict %s -confirm %s`) and "+
			"re-anchor there every log %s names", first.Peer, first.Peer, in.Node, in.Node, first.Peer)
		gone = fmt.Sprintf("To go on with this node's, stop %s, evict it here (`crewlet retention evict %s "+
			"-confirm %s`) and re-run", first.Peer, first.Peer, first.Peer)
	}
	if in.goesOn() {
		gone += fmt.Sprintf(". Each of those logs takes no eviction from this node: it lost its first records since "+
			"it was built again, or a restore left it behind this node's rows, or it begins past them or a trim may take "+
			"the next record they would read. If no node is left that can evict "+
			"%s there, re-run with the force flag instead, on each of them too", first.Peer)
	}
	return refuseReanchor("%s already re-anchored %s past this node's rows. A snapshot is adopted whole, so "+
		"once each of two nodes has re-anchored a log, neither can adopt from the other. %s. %s", first.Peer,
		words.And(logs), instead, gone)
}

// splittingDeleted is [ReanchorInputs.splittingElsewhere] where the peer re-anchored a stream
// that was deleted since: its rows of that log are to be re-anchored again, and first. An
// emptied node stands in nobody's way.
func (in ReanchorInputs) splittingDeleted(first ReanchoredElsewhere) error {
	remedy := furtherRemedy(FurtherPeer{Node: first.Peer, Level: first.Level}, first.Peer,
		first.Stream+" and every other log it names")
	if first.Behind {
		remedy = fmt.Sprintf("This node stands past %s's rows of another log as well, so one of the two has to "+
			"give up what only its rows hold. Stop that one, "+MoveAside+" and start it. Then re-anchor on the "+
			"other every log it names, and the emptied one adopts its snapshot. "+AsksOnce+". If %s is gone for good, evict it "+
			"here instead (`crewlet retention evict %s -confirm %s`) and re-run", first.Peer, first.Peer,
			first.Peer, first.Peer)
	}
	remedy += in.pastFurther([]string{first.Peer})
	return refuseReanchor("%s holds rows from a later reanchor of %s than this node's, made before that log was "+
		"deleted. A snapshot is adopted whole, so the node whose rows go on re-anchors every log. %s", first.Peer,
		first.Stream, remedy)
}

// pastFurther ends either refusal where that eviction is refused too ([ReanchorInputs.goesOn]), or the last
// node left would be sent back and forth between the two.
func (in ReanchorInputs) pastFurther(peers []string) string {
	if !in.goesOn() {
		return ""
	}
	they, their := "it comes", "its"
	if len(peers) > 1 {
		they, their = "they come", "their"
	}
	return fmt.Sprintf(". A log that was built again and lost its first records, or that begins past this node's "+
		"rows, takes no eviction from this node. So if no node is left that can evict %s there, stop %s and re-run "+
		"with the force flag. That gives up what only %s rows hold: when %s back, %s rows are replaced with this "+
		"node's snapshot", words.And(peers), words.And(peers), their, they, their)
}

// furtherRemedy is what to do about a peer that stands further on a deleted stream: logs are
// re-anchored there, on it as there names it, and one that never comes back is evicted here.
// This node then adopts by itself only below the number that opens, [FurtherPeer.Level].
func furtherRemedy(peer FurtherPeer, there, logs string) string {
	adopts := fmt.Sprintf("This node then adopts its snapshot by itself. Where this node's rows hold what the "+
		"snapshot lacks, it keeps them, says so (`%s`) and waits for your decision", StopUndecidedRebuilt)
	if peer.Level {
		adopts = fmt.Sprintf("Then stop this node, "+MoveAside+" and start it, and it adopts %s's snapshot, which "+
			"gives up what only this node's rows hold. "+AsksOnce, peer.Node)
	}
	return fmt.Sprintf("Re-anchor %s on %s first. %s. Only if %s is gone for good, evict it (`crewlet "+
		"retention evict %s -confirm %s`) and re-run", logs, there, adopts, peer.Node, peer.Node, peer.Node)
}

// ReanchorCase is which of the things that can happen to a log, or to the rows
// that follow it, a reanchor is answering. Each puts the new generation's
// checkpoint in a different place, and the wrong place loses records or
// applies them twice. A same-instant stream that ends at or past the
// checkpoint, holds there the record it names, and continues in no abandoned
// generation is none of them: there is nothing to re-anchor
// ([ReanchorInputs.Case] refuses it). A named string, so an unknown value off
// the wire is a value rather than a panic.
type ReanchorCase string

const (
	// ReanchorRecreated is a stream with another creation instant than the
	// one the rows are keyed to, or rows keyed to none: deleted and remade
	// or rebuilt, its sequences restarted. The rows hold none of its
	// records, so the checkpoint goes one below its first surviving sequence.
	ReanchorRecreated ReanchorCase = "recreated"

	// ReanchorRestored is the stream the rows are keyed to, brought back
	// from an older copy: it ends below their checkpoint, or was written
	// past it and holds another record there ([ReanchorInputs.Diverged]).
	// Its records are a PREFIX of the rows' history, so the checkpoint goes
	// at the log's END, or where each node follows its own rows, one below the
	// first record written since ([ReanchorInputs.Start]): replayed into a
	// higher generation they outrank every row's version and roll every object
	// back to the copy. What copy-age nodes wrote to the restored log sits below the end, so a
	// reanchor over any these rows lack runs only on the operator's word
	// ([ReanchorInputs.Unheld], [ReanchorGuard.Discard]).
	ReanchorRestored ReanchorCase = "restored"

	// ReanchorAbandoned is the stream the rows are keyed to, continuing in a
	// generation only an evicted node held (it re-anchored and was evicted
	// before any peer adopted from it). The checkpoint STAYS where the rows
	// are, in the generation after the evicted node's, and the domain
	// applies everything past it except records written in the skipped
	// generations, which are void ([ReanchorPlan.From]): applied here they
	// would mix two histories. Records other nodes wrote in this node's own
	// generation are the history these rows continue, and are kept.
	ReanchorAbandoned ReanchorCase = "abandoned"

	// ReanchorPassed is the stream the rows are keyed to, whose trim went past them: an older copy of the
	// database, and the log begins after the next record it would read. A node whose rows hold more gives them
	// its snapshot. Where there is none, they go on from ONE BELOW THE LOG'S FIRST RECORD and without what lay
	// between ([ReanchorInputs.Gone]), which only the operator may accept ([ReanchorGuard.Force]).
	ReanchorPassed ReanchorCase = "passed"

	// ReanchorLost is the stream the rows are keyed to, which holds everything they lack and less than this node
	// had read before its database was replaced ([ReanchorInputs.ReadBefore]). The checkpoint STAYS where the rows
	// are, and what the log holds past it is applied. IN A NEW GENERATION, though nothing on the log is void: an
	// older copy of the database put back later stands at numbers that were given out twice, and is refused by it.
	ReanchorLost ReanchorCase = "lost"

	// ReanchorServed is [ReanchorLost] while another node that counts serves the log as it is, from rows that end within
	// it ([ServedBy]). NOTHING IS OPENED: the others go on without what this node had read already, and a generation of
	// its own would only refuse them until each had its snapshot. This node's word is taken back ([KnownRead.GivenUp]).
	ReanchorServed ReanchorCase = "served"

	// ReanchorRepeated is a log this node already re-anchored, as recreated or abandoned,
	// and that came back from a copy older than that before the rows consumed the record
	// of it ([Opener]). They still lack everything between, and the restored case would
	// skip it, so the checkpoint STAYS where they are, as that reanchor meant it. Every
	// generation after the one they stood at before it is void, the lost one's number
	// included: only another node's opener of it can be on the log.
	ReanchorRepeated ReanchorCase = "repeated"

	// ReanchorReplaced is a generation that stands open and that these rows are from before. This
	// node opened it or wrote in it, and its database was replaced since, by an older copy or an
	// empty one; or an evicted node opened it over the very rows these are. They go on into THAT
	// generation ([Followed]), so nothing is appended. Where they end up other than the rows
	// there, or short of what this node had read there, the next is opened over it ([ReanchorPlan.Opens]).
	ReanchorReplaced ReanchorCase = "replaced"
)

// Repeat is what a reanchor done again takes over from the ones a restore undid: From is the
// generation the rows stood at before the first of them ([Opener.From]).
type Repeat struct {
	From uint32
}

// RepeatOf is whether the rows at checkpoint cp can go on from where they stand once the
// log has lost their [Opener], nil where they cannot or none is outstanding. with is the
// earlier ones it lost along with it ([LostWith]), ends are the log's, and another whether
// it holds another record at the checkpoint itself.
//
// NOT AFTER A LOST RESTORED REANCHOR, which put the checkpoint at an end these rows held
// everything below: the restored case says that again, over the end there is now. NOR WHERE
// THE LOG LOST MORE than the opener, the record they stand on or the next one, since
// going on from there would skip or mix what stands in its place.
func RepeatOf(cp Checkpoint, with []Opener, ends LogEnds, another bool) *Repeat {
	if cp.Opener.Seq <= cp.At.Seq || another || pastEnd(cp.At.Seq, ends.Last) ||
		!Replayable(cp.At.Seq, ends.First) {
		return nil
	}
	repeat := &Repeat{}
	for _, lost := range append([]Opener{cp.Opener}, with...) {
		if lost.Restored {
			return nil
		}
		repeat.From = lost.From
	}
	return repeat
}

// Valid reports whether c is one of the cases.
func (c ReanchorCase) Valid() bool {
	switch c {
	case ReanchorRecreated, ReanchorRestored, ReanchorAbandoned, ReanchorPassed, ReanchorLost, ReanchorServed,
		ReanchorRepeated, ReanchorReplaced:
		return true
	}
	return false
}

// ReanchorPlan is what a permitted reanchor does: the generation it moves the
// domain to, which case it is answering, and the sequence the new checkpoint
// sits at.
type ReanchorPlan struct {
	Generation uint32
	Case       ReanchorCase
	Cursor     uint64

	// From is the generation the rows stood at before the transition, for the REPEATED
	// case before the first one it does again ([Repeat]), and 0 for the RECREATED one of a
	// domain that claims identity: the new stream's numbers start again, and these rows went
	// through none of them ([Decided.From]). A record written in a generation
	// strictly between From and Generation (one only an evicted node held,
	// [ReanchorInputs.Abandoned]) is void wherever this checkpoint is followed
	// from: consumed, its anchor advanced, applied into no row.
	From uint32

	// Discarded is the newest record the operator accepted discarding (a
	// restored log's record these rows did not hold, or one the plan skips,
	// [ReanchorGuard.Discard]), applied on no node from here, and nil when
	// nothing is discarded.
	Discarded *TailRecord

	// OpenerGone is the newest generation given up with them whose opening record a trim took, 0 for none:
	// what its rows held is given up too, and can't be named ([SkippedRecords.OpenerGone]).
	OpenerGone uint32

	// VoidOfEvicted is how many records of evicted nodes it makes void as well, where the
	// facts counted them to the end ([SkippedRecords.Evicted]).
	VoidOfEvicted int
	// NewestVoid is the newest of those and VoidWriters whose they are, also where they weren't counted to the end.
	NewestVoid  *TailRecord
	VoidWriters []string

	// Refused is the refused writes that it leaves out behind an earlier reanchor's record that a trim took,
	// nil for none ([VoidBehind.Refused]). Nobody was asked, so the answer is what says it.
	Refused *RefusedWrites

	// ReadBefore is what the operator accepted losing with a database replaced before
	// ([ReanchorInputs.ReadBefore]), nil for nothing.
	ReadBefore *HeldRecord

	// ServedBy is, for the SERVED case, who serves the log as it is, so that Generation is no new one.
	// WritesWaitOn is whose rows hold what the log lost: no node writes to it until each is evicted.
	ServedBy, WritesWaitOn []string

	// Gone is what the operator accepted going on without ([ReanchorInputs.Gone], and in the
	// RECREATED case [ReanchorInputs.beginning]), nil where nothing is. Lost is what the generations it goes past were opened over
	// ([ReanchorInputs.Voids]), and for the REPLACED case first how far rows that these ones lack had
	// read ([Followed.Lost]). BY WHAT THE LOG HOLDS WHEN IT RUNS: more can be gone by then than
	// the refusal named that the operator answers with [ReanchorGuard.Force].
	Gone *GoneRecords
	Lost LostReadings

	// Then is, for the REPLACED case, a later generation that only evicted nodes held, 0 for
	// none: the applier stops at it, and a second reanchor goes past it.
	Then uint32

	// Opens is, for the REPLACED case, that Generation is a new one, over the one these rows go
	// on into, which is From: they end up other than the rows there, or short of what this node had read
	// there ([ReanchorInputs.opensOver]).
	// HoldsMore is then that nothing is lost, and Holders who may hold what is ([Followed.everyHolder]).
	Opens, HoldsMore bool
	Holders          []string

	// Evicted is, for the REPLACED case, who an eviction of the generation it goes on in keeps
	// out ([Followed.Evicted]), and in every case who of GivenUp an older eviction on the log does. The operator
	// hears it here, not from the alarm of that node.
	Evicted []EvictedThere

	// GivenUp is the peers further on whose rows the operator accepted losing over
	// [ReanchorGuard.Force]. Each adopts though nobody else holds what it does
	// ([GivenUp.Covers]). A peer whose rows the log holds needs no naming ([DecidedBy]).
	GivenUp []GivenUp

	// Unread is who else it went past there, by a row that can't be read ([ReanchorInputs.UnreadRows]): nobody can say how far
	// such a node had read.
	Unread []string

	// StaleAfter is, for the RESTORED case, the sequence of the generation
	// record the transition appended, else zero. A record after it written
	// in a generation below Generation is void wherever this checkpoint is
	// followed from ([ReasonOvertaken]), but for a node gate: other nodes
	// write in the old generation until they learn of the move, decided from
	// rows the reanchor did not keep. An abandoned reanchor keeps such records, since
	// there the other nodes' rows are the history these continue.
	StaleAfter uint64
}

// keeps is the generation up to which the reanchors before this one stay on record, as what the
// log's records below this one's are read by. ALL OF THEM but for the lost ones a REPEATED one
// does again, and none on a log built again, which is another history. A restored one's
// checkpoint is past all they judged, so they judge nothing after it ([reanchorRow.until]).
func (p ReanchorPlan) keeps() uint32 {
	if p.Case == ReanchorRecreated {
		return 0
	}
	return p.From
}

// Case is which case these facts describe and where the new checkpoint goes,
// or a refusal when they describe none. A pure function of one reading, so
// the status read before confirming and the transition after agree. Rows
// keyed to no instant (no checkpoint) are the recreated case, but where another
// serves the log: they come from there, and only what the node had read itself
// is asked about ([ReanchorServed]).
func (in ReanchorInputs) Case() (ReanchorCase, uint64, error) {
	if in.Followed != nil {
		return ReanchorReplaced, in.Followed.Cursor, nil
	}
	if in.KeyedTo.IsZero() && in.OwnOpened <= in.Generation && len(in.ReanchoredPeers) == 0 {
		if served := in.servedBy(); len(served) > 0 && in.asksRowless() {
			return ReanchorServed, in.Position, nil
		} else if len(served) > 0 {
			// WHATEVER THE FLAGS: a generation opened here would stop who serves the log.
			serves := "serves"
			if len(served) > 1 {
				serves = "serve"
			}
			return "", 0, refuseReanchor("this node has no rows of %s yet and asks about nothing it had read, and %s %s that "+
				"log as it is, so there's nothing to re-anchor. Leave this node running: it follows the log by itself, and "+
				"takes a snapshot first where a trim removed what it would begin with", in.Stream, words.And(served), serves)
		}
		if in.StandsAt != nil {
			return "", 0, in.refusedAtRecord()
		}
	}
	if IdentityOf(in.KeyedTo, in.StreamCreatedAt, !in.KeyedTo.IsZero()) != StreamSame {
		// ONE BELOW THE FIRST SURVIVING SEQUENCE (zero on a fresh stream):
		// everything the stream still holds is un-applied here.
		if in.FirstSeq == 0 {
			return ReanchorRecreated, 0, nil
		}
		return ReanchorRecreated, in.FirstSeq - 1, nil
	}
	if in.offLog() {
		if in.Repeats != nil {
			return ReanchorRepeated, in.Position, nil
		}
		// AT THE LOG'S END: the rows hold every record the restored copy
		// kept ([ReanchorRestored]). One below this node's own generation
		// record where an earlier attempt appended it ([ReanchorInputs.Opened]),
		// so the resumed applier applies it first, as [Reanchor] places it.
		if in.Opened > 0 {
			return ReanchorRestored, in.Opened - 1, nil
		}
		if in.Start > 0 {
			return ReanchorRestored, min(in.Start-1, in.LastSeq), nil
		}
		return ReanchorRestored, in.LastSeq, nil
	}
	if in.ClaimsIdentity && in.below() && (in.OwnOpened <= in.Generation || len(in.ReanchoredPeers) > 0) {
		return ReanchorPassed, in.FirstSeq - 1, nil
	}
	if in.Abandoned > in.Generation {
		// AT THE ROWS' OWN CHECKPOINT: the log holds everything past it,
		// and what it holds in the abandoned generations is void.
		return ReanchorAbandoned, in.Position, nil
	}
	if in.OwnOpened > in.Generation && in.OwnHere && in.lostRead() && len(in.ReanchoredPeers) == 0 {
		// THIS CASE'S OWN ATTEMPT, stopped before it committed: no other leaves rows that the log goes on from. It is
		// finished whoever serves the log below it, since every applier stops at its record.
		return ReanchorLost, in.Position, nil
	}
	if in.OwnOpened > in.Generation && len(in.ReanchoredPeers) == 0 {
		// ROWS FROM BEFORE THIS NODE'S OWN REANCHOR, which left them past the log's end, on
		// another stream or below a generation nobody holds: these are not the rows it ran on.
		return "", 0, refuseReanchor("%s holds this node's own record that opened generation %d, and "+
			"this node's rows are older than that: its database was replaced by an older copy. The "+
			"applier stops at that record, and a reanchor can't bring rows that old on. If you still have "+
			"the database it replaced, %s. If you don't have it, do the same with this node's newest backup. %s", in.Stream, in.OwnOpened,
			in.back("the replaced database"), in.withoutReplaced())
	}
	if in.lostRead() && len(in.ReanchoredPeers) == 0 {
		if len(in.servedBy()) > 0 {
			return ReanchorServed, in.Position, nil
		}
		return ReanchorLost, in.Position, nil
	}
	// NAME WHO MOVED IT ON, where somebody did: a node a peer re-anchored
	// past acts on that peer.
	onward := "the applier follows it, a node below its first surviving " +
		"sequence adopts a peer's snapshot instead, and a node a peer " +
		"re-anchored past adopts from that peer (or, if the peer is gone for " +
		"good, re-anchors once it's evicted)"
	if len(in.ReanchoredPeers) > 0 {
		have, snapshot, evict := reanchoredPast(in.ReanchoredPeers)
		adopt := in.adopting(snapshot, in.ReanchoredPeers)
		onward = fmt.Sprintf("%s re-anchored it past this node. %s. Or evict a peer that's gone for good (%s) and re-run", have, adopt, evict)
		if in.OwnOpened > in.Generation {
			onward = fmt.Sprintf("this node opened generation %d itself, so its database was replaced by an older "+
				"copy since, and other nodes went on from there. %s. Or evict a peer that's gone for "+
				"good (%s) and re-run", in.OwnOpened, adopt, evict)
		}
		if in.belowFloor() {
			// NO EVICTION IS NAMED: this log takes none from rows below the trim's floor.
			past := fmt.Sprintf("%s re-anchored it past this node", have)
			if in.OwnOpened > in.Generation {
				past = fmt.Sprintf("this node opened generation %d itself, so its database was replaced since, and other "+
					"nodes went on from there", in.OwnOpened)
			}
			if own, sure := in.tailBeside(in.ReanchoredPeers); own == nil || in.TailGivenUp.Made() {
				adopt = fmt.Sprintf("Adopt %s: this node takes it by itself while a node is there to give one", snapshot)
				if own != nil {
					adopt += ". That " + in.givesTailUp(own, sure)
				}
			}
			onward = fmt.Sprintf("%s. %s. A trim may take what is below %d at any time, so from these rows this node can evict nobody. %s. %s",
				past, adopt, in.Trim.Floor, in.putBack(), in.withoutReplaced())
			if len(in.evictable()) > 0 {
				onward = fmt.Sprintf("%s. %s. %s", past, adopt, in.someRemedy())
			}
		}
	}
	if in.StandsAt != nil && len(in.ReanchoredPeers) == 0 {
		return "", 0, in.refusedAtRecord()
	}
	onward += in.earlierReading(in.ReanchoredPeers)
	// ROWS BELOW THE LOG'S FIRST RECORD are not promised what it may have removed, and those right below it not
	// that they agree with it: only the trim's row can say that ([TrimWord]).
	holds := "on the record the checkpoint names. It still holds every record the rows are missing"
	if in.Position > 0 && in.Position+1 == in.FirstSeq {
		holds = fmt.Sprintf("but starts at %d, right above it, so it no longer shows whether the two agree up to there. "+
			"The node asks the trim's row that, and logs `statelog_checkpoint_unverified` where it doesn't say. What came "+
			"after is all on the log", in.FirstSeq)
	} else if !Replayable(in.Position, in.FirstSeq) {
		holds = fmt.Sprintf("but starts at %d, past the next record. It may no longer hold every record "+
			"the rows are missing, and a reanchor brings none of them back", in.FirstSeq)
	}
	return "", 0, refuseReanchor("%s is the stream this node's rows are keyed "+
		"to (created %s) and it ends at %d, at or past this node's checkpoint "+
		"at %d, %s, so there's nothing to re-anchor: %s",
		in.Stream, ConfirmationOf(in.StreamCreatedAt), in.LastSeq, in.Position, holds, onward)
}

// refusedAtRecord is the refusal of a reanchor on a node that stands at a bad record of its own log: NEVER THAT THE APPLIER
// FOLLOWS THE LOG, nor that it holds what the rows are missing.
func (in ReanchorInputs) refusedAtRecord() error {
	on := fmt.Sprintf("%s is the stream this node's rows are keyed to (created %s) and ends at %d. This node's rows stand at %d "+
		"and don't go on from there", in.Stream, ConfirmationOf(in.StreamCreatedAt), in.LastSeq, in.Position)
	if in.KeyedTo.IsZero() {
		on = fmt.Sprintf("this node has no rows of %s yet and gets none", in.Stream)
	}
	return refuseReanchor("%s: %s. A re-anchor opens a generation where the rows stand, so that record comes next again. %s", on,
		in.StandsAt.said(), in.StandsAt.remedy())
}

// withoutReplaced is what is left to a node whose rows no reanchor brings on, once no better database
// of its own is there. AN EMPTY ONE ALWAYS GOES ON, with what the log still holds, so the cost of a
// trimmed log is said first.
func (in ReanchorInputs) withoutReplaced() string {
	empty := "Otherwise stop it, " + MoveAside + " and start it empty. It then takes another data node's rows, or, " +
		"where no other serves this log, you re-anchor it once more"
	if in.FirstSeq <= 1 {
		return empty + ". That gives up what only the older copy holds. " + AsksOnce
	}
	return fmt.Sprintf("%s, with the force flag. WITHOUT ANOTHER NODE THAT LOSES what the trim took below %d and only the "+
		"older copy still holds: this node goes on with what the log holds from there. So keep the files you moved. "+AsksOnce, empty,
		in.FirstSeq)
}

// reanchoredPast names the peers that re-anchored a log past this node, as the
// subject of "have", with the snapshot this node adopts from them and the
// eviction that releases a peer gone for good, in the number the set has.
func reanchoredPast(peers []string) (have, snapshot, evict string) {
	if len(peers) == 1 {
		return words.And(peers) + " has", "its snapshot",
			fmt.Sprintf("`crewlet retention evict %s -confirm %s`", peers[0], peers[0])
	}
	return words.And(peers) + " have", "a snapshot from one of them",
		"`crewlet retention evict <node> -confirm <node>` for each"
}

// reach is how far these rows stand on the log they came from: at the checkpoint, or at
// the [Opener] they were still to consume.
func (in ReanchorInputs) reach() uint64 { return max(in.Position, in.Opener) }

// GoneRecords are the records of a log from the sequence From to To, which it no longer
// holds and these rows never had, or may lack ([Followed.Trimmed]).
type GoneRecords struct {
	From uint64 `json:"from"`
	To   uint64 `json:"to"`
}

// String is the range as a log line carries it, empty for none.
func (g *GoneRecords) String() string {
	if g == nil {
		return ""
	}
	return fmt.Sprintf("%d-%d", g.From, g.To)
}

// with is the one range over g's records and more's, either of them nil or empty for none.
func (g *GoneRecords) with(more *GoneRecords) *GoneRecords {
	switch {
	case more == nil || more.From > more.To:
		return g
	case g == nil:
		return more
	}
	return &GoneRecords{From: min(g.From, more.From), To: max(g.To, more.To)}
}

// Gone is every record that a reanchor from these rows goes on without because it is gone from the log, or may:
// those they never read ([ReanchorInputs.neverRead]), and those they went on without before ([ReanchorInputs.Relost]).
func (in ReanchorInputs) Gone() *GoneRecords { return in.neverRead().with(in.Relost) }

// neverRead is, for the RESTORED and the PASSED case of a domain that claims identity, what was written past
// these rows' checkpoint and trimmed before anybody looked: following the log from its end
// goes on without it, and nothing on the log can name it any more. Nil where the log begins
// at or below the record after the checkpoint, as in every case that follows it from there, unless these
// rows hold nothing it has left ([ReanchorInputs.LackedBelow]): then those below may be another's too.
func (in ReanchorInputs) neverRead() *GoneRecords {
	which, _, err := in.Case()
	switch {
	case err != nil || which != ReanchorRestored && which != ReanchorPassed || !in.ClaimsIdentity:
		return nil
	case !Replayable(in.Position, in.FirstSeq):
		return &GoneRecords{From: in.Position + 1, To: in.FirstSeq - 1}
	case in.LackedBelow > 0 && in.LackedBelow < in.FirstSeq:
		return &GoneRecords{From: in.LackedBelow, To: in.FirstSeq - 1}
	}
	return nil
}

// beginning is the records a trim took off the log before rows that follow it from its start could read
// them, nil where it still begins at its first. The force flag is what goes on without them.
func (in ReanchorInputs) beginning() *GoneRecords {
	if in.FirstSeq <= 1 {
		return nil
	}
	return &GoneRecords{From: 1, To: in.FirstSeq - 1}
}

// Discarding is the refusal a reanchor of these facts makes unless the operator
// accepts discarding what it names ([ReanchorGuard.Discard]), and nil when it
// discards nothing: the restored case over a log holding records these rows do
// not, or that held some it has since lost ([ReanchorInputs.neverRead]), and the
// repeated one over what other nodes wrote in the generations it skips
// ([ReanchorInputs.Unheld]). A method of the facts, like
// [ReanchorInputs.Case], so the status and the transition agree.
func (in ReanchorInputs) Discarding() error {
	if in.served() {
		return in.losing(nil) // no record becomes void
	}
	return in.losing(in.evictedRuns(in.behindSaid(in.regaining(in.discarding()))))
}

// discarding is [ReanchorInputs.Discarding] of the log's records alone.
func (in ReanchorInputs) discarding() error {
	switch {
	case in.Skipped.Newest == nil && in.unsure():
		return refuseReanchor("this node stood in generation %d of %s, whose opening record a trim removed. %s. If so, "+
			"no node applied what the log still holds of generation %d after it, and a reanchor here does. %s. Otherwise "+
			"re-run with the discard flag, which goes on over generation %d and gives up any later one", in.Followed.Generation,
			in.Stream, in.Followed.Unsure, in.Followed.Generation, in.putBack(), in.Followed.Generation)
	case in.Skipped.Newest == nil:
	case in.Followed.undecided(), in.Followed != nil && in.Followed.Off && in.Skipped.Newest.Seq <= in.Followed.Cursor:
		return in.Skipped.unnamed(in.Followed.dropping(in, in.Skipped))
	default:
		return in.Skipped.unnamed(in.skipping())
	}
	// ONLY THESE TWO DISCARD; Case reports its own refusal.
	which, _, caseErr := in.Case()
	gone := in.neverRead()
	if caseErr != nil || in.Unheld == nil && gone == nil || which != ReanchorRestored && which != ReanchorRepeated {
		return nil //nolint:nilerr // see above: Case's refusal is reported by Case
	}
	if in.Unheld == nil {
		return refuseReanchor("%s was restored from an older copy, written to since and trimmed: it "+
			"starts at %d now. Its records from %d to %d are gone, and this node's rows never had them, "+
			"so what they wrote is lost to whoever it was acknowledged to. If another node's rows hold "+
			"them, keep them by not re-anchoring this node: replace its rows with that node's (stop it, "+
			MoveAside+" and start it again), which gives up what only this node's rows hold. "+AsksOnce+". Or go on "+
			"without them: re-run with the discard flag", in.Stream, in.FirstSeq, gone.From, gone.To)
	}
	if which == ReanchorRepeated {
		return refuseReanchor("%s was restored from a copy older than this node's reanchor of "+
			"it, and holds records written in a generation another node opened. The newest is %s, "+
			"stored at %s. They don't fit this node's rows, so a reanchor here applies them on no "+
			"node, and what they wrote is lost to whoever it was acknowledged to. Keep them instead "+
			"by not re-anchoring this node: replace its rows with those of a node in that generation "+
			"(stop it, "+MoveAside+" and start it again), which gives up what only this node's rows "+
			"hold. "+AsksOnce+".%s Or keep this node's rows: re-run with the discard flag.%s", in.Stream,
			*in.Unheld, in.Unheld.StoredAt.UTC().Format(time.RFC3339Nano), in.readmitFirst(), in.writesOn())
	}
	lost := ""
	if gone != nil {
		lost = fmt.Sprintf(" Its records from %d to %d, which these rows never had either, are gone "+
			"from it already.", gone.From, gone.To)
	}
	if gone != nil && Replayable(in.Position, in.FirstSeq) {
		lost = fmt.Sprintf(" Its records from %d to %d are gone from it already. These rows hold none of those it has "+
			"left, so they went another way somewhere below %d and may lack those too, which nothing names any more.",
			gone.From, gone.To, in.FirstSeq)
	}
	return refuseReanchor("%s was restored from an older copy and holds records "+
		"this node's rows don't. The newest that writes rows is %s, stored at "+
		"%s. A restored reanchor follows the log from its end, %d, so they would "+
		"be applied on no node: every other node adopts this node's snapshot, and "+
		"what they wrote is lost to whoever it was acknowledged to. Keep them "+
		"instead by not re-anchoring this node: replace its rows with a peer's "+
		"that followed the log (stop it, "+MoveAside+" and "+
		"start it again: %s), which gives "+
		"up what only this node's rows hold. "+AsksOnce+".%s If this node's database was replaced by an older copy, the "+
		"replaced one can hold them, and so can this node's newest backup: %s. "+
		"Or discard them: re-run with the "+
		"discard flag. %s%s%s", in.Stream, *in.Unheld,
		in.Unheld.StoredAt.UTC().Format(time.RFC3339Nano), in.LastSeq, in.startedEmpty(), in.readmitFirst(), in.back("either"),
		unheldCaveat(*in.Unheld), in.writesOn(), lost)
}

// startedEmpty is where a node that starts without its rows takes others from. NEVER THE LOG where a trim took its
// beginning: with nobody to give a snapshot such a node stands empty.
func (in ReanchorInputs) startedEmpty() string {
	if in.FirstSeq <= 1 {
		return "it replays the log or adopts a snapshot"
	}
	return fmt.Sprintf("it adopts a snapshot. That takes a node that has one to give, since the log starts at %d and can't "+
		"be replayed", in.FirstSeq)
}

// readmitFirst is what comes before that where the node that wrote [ReanchorInputs.Unheld] stands evicted: its rows
// hold it, so it is to be back before anybody gives them up, and this node can take its snapshot. Empty for any other.
func (in ReanchorInputs) readmitFirst() string {
	node := in.Unheld.Writer
	if node == "" || !slices.Contains(in.GonePeers, node) {
		return ""
	}
	return fmt.Sprintf(" %s, which wrote that record, is evicted. Its rows hold that record, so if its database still "+
		"exists, start it FIRST%s.", node, in.thenReadmit(", ", node))
}

// unsure is whether these rows go on over a generation of which it isn't known that none came after it
// ([Followed.Unsure]).
func (in ReanchorInputs) unsure() bool { return in.Followed != nil && in.Followed.Unsure != "" }

// skipping refuses a reanchor that makes void what a node that counts wrote, naming the way that
// loses nothing first: this node's own records mean its database was replaced since, and
// another's are in that one's rows.
func (in ReanchorInputs) skipping() error {
	lost := in.Skipped
	keeps := "None of them is evicted. If one can still come back with its rows, start it, and this node " +
		"takes its snapshot, which keeps them. " + unlessKept + ". "
	if slices.Contains(lost.Writers, in.Node) {
		keeps = "This node wrote there, so its database was replaced since, by an older copy or an empty one. " + in.putBack() + ". "
	} else if lost.Unstood > 0 {
		keeps = fmt.Sprintf("No record of this node stands in generation %d, and a trim removed the one that opened it. So "+
			"it may have been opened by a node that was evicted, or this node stood there and lost that with its database. "+
			"%s. If one that wrote there can still come back with its rows, start it%s. This node "+
			"then takes its snapshot, which keeps them. "+unlessKept+". ", lost.Unstood, in.putBack(), in.thenReadmit(". Where it's evicted, ", in.evictedOthers()...))
	}
	return refuseReanchor("%s holds %s by %s that this node's rows don't, in generations this reanchor "+
		"skips. They'd be applied on no node, and what they wrote is lost to whoever it was acknowledged to. "+
		"The newest is %s, stored at %s. %sOtherwise no way is left that keeps them: re-run with the discard flag, which gives "+
		"them up for good",
		in.Stream, lost.count(), words.And(lost.Writers), *lost.Newest,
		lost.Newest.StoredAt.UTC().Format(time.RFC3339Nano), keeps)
}

// unnamed is refusal, and that the flag it asks for gives up more than the records it names
// ([SkippedRecords.OpenerGone]).
func (s SkippedRecords) unnamed(refusal error) error {
	var told *Telling
	if s.OpenerGone == 0 || !errors.As(refusal, &told) {
		return refusal
	}
	return &Telling{Say: fmt.Sprintf("%s. THAT GIVES UP MORE THAN THOSE RECORDS: a trim removed the one that opened "+
		"generation %d, so nothing on the log says which rows it was opened with, and what those held and this node's "+
		"don't is lost too", told.Say, s.OpenerGone), Err: told.Err}
}

// unheldCaveat is what a restored reanchor's refusal says about how sure its
// "not held" is — see tail.go.
func unheldCaveat(r TailRecord) string {
	if !r.LedgerLostBefore.IsZero() {
		return fmt.Sprintf("(This node's operation ledger may have lost rows from "+
			"before %s to a retention sweep, and this record's operation was minted "+
			"before that, so "+
			"its rows may hold the record after all: if they do, the discard flag "+
			"discards nothing.)", r.LedgerLostBefore.UTC().Format(time.RFC3339Nano))
	}
	return "(The ledger names every record these rows applied since it last lost " +
		"any, those held from a peer's snapshot included, so this one is not " +
		"among them, unless a gate dropped it, which writes no row; then the " +
		"discard flag discards nothing.)"
}

// heldFurther is the refusal of going on in or over in.Followed while the rows of a peer that counts
// reach further than these and hold history the log doesn't: what these lack may be in them, and that
// peer goes on with it once this node is evicted. nil where there is none.
func (in ReanchorInputs) heldFurther() error {
	ahead := in.further()
	if len(ahead) == 0 {
		return nil
	}
	var holds []string
	reached := make([]words.Said, 0, len(ahead))
	for _, peer := range ahead {
		if in.beyond(peer.GivenUp) {
			reached = append(reached, words.Said(fmt.Sprintf("%s reached %d in generation %d", peer.Node, peer.Seq, peer.Generation)))
		}
	}
	if len(reached) > 0 {
		holds = append(holds, words.And(reached)+", holding history the log doesn't")
	}
	keep, takes := "TO LOSE NOTHING", "it then takes those rows"
	if own := in.parted(ahead); own != "" {
		holds = append(holds, own)
		keep, takes = "TO KEEP WHAT THEY HOLD", "it then takes those rows, which gives up what only its own hold"
	}
	to := furthestOf(givenOf(ahead))
	gives, some := in.EachWay[to]
	if some || slices.ContainsFunc(in.Followed.Held, func(r LostRecord) bool { return !r.heldBy(to) }) {
		keep = "TO KEEP WHAT THEY HOLD"
	}
	if some {
		takes += fmt.Sprintf(". Going on there gives up %s", gives.said())
	}
	way := fmt.Sprintf("evict this node (`crewlet retention evict %s -confirm %s`), re-anchor on %s, let this node take the snapshot of "+
		"that, and readmit it there then: %s", in.Node, in.Node, to, takes)
	if slices.ContainsFunc(in.Others, func(r RegisterRow) bool { return r.Node == to && r.Evicted }) {
		// WITH BOTH EVICTED NEITHER GOES ON, and neither can readmit the other.
		keep = "TO KEEP WHAT THEY HOLD"
		way = fmt.Sprintf("readmit %s as said below and re-run here before anything else: the answer then says how its rows go on", to)
	}
	return in.evictedBefore(refuseReanchor("this node's database was replaced, or its reanchor stopped, and its rows reach %d in generation "+
		"%d. %s. %s, so those rows may hold what this node would go on without. %s, "+
		"%s. If a peer named here is gone for good, evict it on a node this log takes an eviction "+
		"from and re-run. If no such node is left, re-run with the force flag. Either gives up what only that peer's rows "+
		"hold", in.reach(), in.Generation, in.putBack(), strings.Join(holds, ". Besides, "), keep, way))
}

// surpassed is the refusal of a reanchor here while a peer's rows hold history that the log and these
// rows don't, nil where none does.
func (in ReanchorInputs) surpassed() error {
	return in.evictedBefore(in.surpassedBy())
}

func (in ReanchorInputs) surpassedBy() error {
	ahead := in.further()
	if len(ahead) == 0 {
		return nil
	}
	own, nodes := in.parted(ahead), make([]string, len(ahead))
	for i, peer := range ahead {
		nodes[i] = peer.Node
	}
	ahead = slices.DeleteFunc(ahead, func(p AheadPeer) bool { return !in.beyond(p.GivenUp) })
	if past := in.goingPast(); past.served() {
		return past.beside(nodes, ahead, own)
	}
	if may := in.mayServe(); len(may.away)+len(may.silent) > 0 {
		// WHO MAY SERVE THE LOG COMES FIRST ([ReanchorInputs.mayServeFirst]): a reanchor on one of nodes would keep it out.
		return refuseReanchor("%s. What to do about that, this command says once another node serves the log",
			strings.Join(held(ahead, own), ". Besides, "))
	}
	if len(ahead) == 0 {
		return refuseReanchor("this node is at %d in generation %d, and %s. No reanchor keeps what both hold. To go on "+
			"with the rows of %s, re-anchor there instead. To go on with this node's, evict it on a node this log takes "+
			"an eviction from (`crewlet retention evict <node> -confirm <node>`) and re-run. If no such node is left, "+
			"re-run with the force flag. Either gives up what only that peer's rows hold", in.reach(), in.Generation,
			own, words.And(nodes))
	}
	if own != "" {
		own = " Besides, " + own + "."
	}
	reached := make([]words.Said, len(ahead))
	for i, peer := range ahead {
		reached[i] = words.Said(fmt.Sprintf("%s reached %d", peer.Node, peer.Seq))
	}
	return refuseReanchor("this node is at %d and %s "+
		"holding history the log doesn't.%s Only the most caught-up node "+
		"may reanchor, because everything above its own position is what "+
		"the reanchor discards; re-anchor on %s instead. If a peer named here is gone for good, evict it on a node "+
		"this log takes an eviction from (`crewlet retention evict <node> -confirm <node>`) and re-run. If no such "+
		"node is left, re-run with the force flag. Either gives up what only that peer's rows hold", in.reach(),
		words.And(reached), own, furthestOf(givenOf(ahead)))
}

// beside is [ReanchorInputs.surpassed] where another node serves the log, which a reanchor on one of nodes would stop
// there: so it sends nobody to one, nor to the force flag, past which no node could write to it. ahead are those of nodes
// that stand past these rows, and own what the others hold.
func (in ReanchorInputs) beside(nodes []string, ahead []AheadPeer, own string) error {
	serves, waits, serve, them := in.servedBy(), "", "serves", "it"
	on := "a node that isn't evicted and follows the log"
	if at := slices.IndexFunc(serves, func(node string) bool { return !in.standing(node).Evicted }); at >= 0 {
		on = serves[at]
	}
	if len(serves) > 1 {
		serve, them = "serve", "them"
	}
	if len(in.waitsOn) > 0 {
		waits = fmt.Sprintf(", but no node can write to it until the rows of %s are given up", words.And(in.waitsOn))
		nodes = slices.Compact(slices.Sorted(slices.Values(slices.Concat(nodes, in.waitsOn))))
	}
	return refuseReanchor("%s. %s %s %s without that%s. To go on beside %s, evict %s on %s (`crewlet retention evict "+
		"<node> -confirm <node>`), or stop it, "+MoveAside+" and start it again, and re-run. Either gives up what only "+
		"that peer's rows hold", strings.Join(held(ahead, own), ". Besides, "), words.And(serves), serve, in.Stream, waits, them,
		words.And(nodes), on)
}

// held is what the rows of ahead, and own of the others past these rows, hold that the log lost.
func held(ahead []AheadPeer, own string) []string {
	holds := make([]string, 0, len(ahead)+1)
	for _, peer := range ahead {
		holds = append(holds, fmt.Sprintf("%q reached %d, holding history the log doesn't", peer.Node, peer.Seq))
	}
	if own != "" {
		holds = append(holds, own)
	}
	return holds
}

// PermitReanchor decides whether the transition may run, to which generation,
// and where it puts the checkpoint.
//
// The two fleet guards (a peer already re-anchored, a peer further along)
// apply only to a domain that claims identity: two independent reanchors keep
// two prefixes of a history no log holds, so two nodes at one checkpoint
// would hold different rows. Without the claim (the usage days), coverage
// differs per node by construction, each node re-anchoring its own copy is
// the recovery, and the refusal's remedy (adopting a peer's snapshot) would
// replace every domain's rows to repair one log's.
func PermitReanchor(in ReanchorInputs, guard ReanchorGuard) (ReanchorPlan, error) {
	plan, err := in.permit(guard)
	if err != nil && !guard.Force {
		err = in.unlooked(err)
	}
	return plan, in.saidOfDamaged(err)
}

func (in ReanchorInputs) permit(guard ReanchorGuard) (ReanchorPlan, error) {
	if guard.Force {
		in = in.goingPast()
	}
	if guard.Confirm == "" && !in.StreamCreatedAt.IsZero() {
		return ReanchorPlan{}, refuseReanchor("confirm the live stream's creation instant "+
			"(%s). This declares every position this node holds on %s "+
			"stale, and there's no undo", ConfirmationOf(in.StreamCreatedAt), in.Stream)
	}
	if err := ConfirmsStream(guard.Confirm, in.Stream, in.StreamCreatedAt); err != nil {
		return ReanchorPlan{}, err
	}
	return in.weigh(guard)
}

// told is refusal with [ReanchorInputs.OutFirst] BEFORE it, since an operator who evicts another node from an evicted one has two that
// are. It stands on all that refusal does, and one that tells nobody anything stays as it is.
func (in ReanchorInputs) told(refusal error) error {
	said, tells := Tell(refusal)
	first := in.OutFirst(said)
	if !tells || first == "" {
		return refusal
	}
	stands := refusal
	if own, itself := refusal.(*Telling); itself { //nolint:errorlint // one inside another error keeps what that adds
		stands = own.Err
	}
	return &Telling{Say: first + ". " + said, Err: stands}
}

// OutFirst is what a node that stands evicted is told before anything else: how its rows go on ([ReanchorInputs.outSaid]), and where
// nobody gave up all they hold, that they keep it from a snapshot and what ends that. ONE PLACE FOR EVERY ANSWER, those that name no
// snapshot included, "" where shown, what else the operator reads, says so itself.
func (in ReanchorInputs) OutFirst(shown ...string) string {
	all := strings.Join(shown, "\n")
	first, own := in.outSaid(all), in.OwnTail
	if len(in.ReanchoredPeers) > 0 {
		own, _ = in.tailBeside(in.ReanchoredPeers)
	} else if !in.tailAsked() {
		own = nil
	}
	if !in.OwnEvicted || own == nil || in.TailGivenUp.evictedAlready() == "" || strings.Contains(all, "evict it once more") ||
		first == "" && len(in.ReanchoredPeers) == 0 {
		return first
	}
	keeps := fmt.Sprintf("This node's rows hold %s, and nothing shows that its eviction covers that. So it adopts no snapshot by itself "+
		"that may lack what they hold. To give that up, evict it once more", own)
	if first == "" {
		return keeps
	}
	return first + ". " + keeps
}

// outSaid says of a node that stands evicted that its rows go on only once it's readmitted, and where that counts. "" for any other,
// where shown, what else the operator reads, says how, and where nobody is evicted or outlasted: it follows the log, or takes up a
// generation that is there, or gives up what its own database asks about.
func (in ReanchorInputs) outSaid(all string) string {
	back := in.readmits(in.Node)
	says := fmt.Sprintf("`crewlet retention readmit %s -confirm %s", in.Node, in.Node) // with the flag or without
	if !in.OwnEvicted || strings.Contains(all, says) || back.refuse != "" && strings.Contains(all, back.refuse) {
		return ""
	}
	which, _, err := in.Case()
	if in.apart() == nil {
		switch {
		case err != nil && len(in.ReanchoredPeers) == 0, which == ReanchorServed, which == ReanchorReplaced && !in.opensOver():
			return ""
		}
	}
	var runs, away []string
	for _, peer := range in.Peers {
		if !peer.Evicted && (peer.Serves || peer.Evicts) {
			if peer.Runs {
				runs = append(runs, peer.Node)
			} else {
				away = append(away, peer.Node)
			}
		}
	}
	const evicted = "This node is evicted, so no node applies what it writes: no eviction made here, and no reanchor of its rows. "
	const out = evicted + "To go on with its rows, "
	forced := in.FirstSeq > 1 && err == nil && in.forcedPast(which, which == ReanchorReplaced && in.opensOver(), false)
	switch cannot := back.cannot(); {
	case cannot != "" && forced:
		return evicted + cannot + ". " + flagAlone
	case cannot != "":
		return evicted + cannot
	case len(runs) > 0:
		return fmt.Sprintf(out+"readmit it FIRST on %s (%s), and ask here again", words.Or(runs), back.verb)
	case len(away) > 0:
		return fmt.Sprintf(out+"start %s and readmit it there FIRST (%s), and ask here again", words.Or(away), back.verb)
	}
	none := noneFollows
	if in.FirstSeq <= 1 {
		none = "If there's none, start a data node under another id with an empty database for it"
	} else if forced {
		none = "If there's none, the force flag takes them on all the same"
	}
	return fmt.Sprintf(out+"readmit it FIRST (%s) on a node that isn't evicted and follows the log, and ask here again. The register "+
		"shows no such node. %s", back.verb, none)
}

// weigh is permit once the stream is confirmed.
func (in ReanchorInputs) weigh(guard ReanchorGuard) (ReanchorPlan, error) {
	// WHICH CASE, BEFORE THE FLEET: a stream holding every record the rows
	// are missing leaves no guard below anything to weigh.
	which, cursor, err := in.Case()
	running := make([]string, len(in.Running))
	for i, peer := range in.Running {
		running[i] = peer.Node
	}
	if refusal := in.evictedBefore(in.apart(), running...); refusal != nil {
		return ReanchorPlan{}, refusal // the rest would send each to the other
	}
	if err != nil {
		return ReanchorPlan{}, in.Refused(err)
	}
	if which == ReanchorServed {
		return in.permitServed(guard)
	}
	if guard.Force {
		// BEFORE ANY QUESTION ABOUT RECORDS: no answer to one lets it go on.
		if refusal := in.pastRunning(); refusal != nil {
			return ReanchorPlan{}, refusal
		}
	}
	if adopt := in.adoption(); adopt != nil {
		return ReanchorPlan{}, adopt // no answer to anything below leads elsewhere while that one serves
	}
	// THEN WHAT IT WOULD DISCARD, which only the operator may accept: before
	// the fleet guards, as a fact about the log whichever node runs the verb.
	discards := in.evictedRuns(in.behindSaid(in.regaining(in.discarding())))
	asks := discards != nil && !guard.Discard
	if asks && in.Skipped.Newest == nil && in.BroughtBack().Newest == nil && in.Behind.Newest() == nil &&
		!in.unsure() {
		return ReanchorPlan{}, in.alsoUnlisted(in.Followed.besides(in, in.losing(discards)), guard)
	}
	if refusal := in.Splitting(); refusal != nil && (!guard.Force || !in.goesOn()) {
		if in.goesOn() {
			refusal = in.alsoVoids(in.forced(which), guard)
		}
		return ReanchorPlan{}, refusal
	}
	if which == ReanchorReplaced {
		return in.permitFollowing(guard)
	}
	if asks {
		// WHAT IT SKIPS comes after the peers: a live one's rows hold that, and lose none of it.
		return ReanchorPlan{}, in.alsoUnlisted(in.losing(discards), guard)
	}
	if refusal := in.forced(which); refusal != nil && !guard.Force {
		return ReanchorPlan{}, in.alsoVoids(refusal, guard)
	}
	if (in.lostRead() || len(in.voidsAsked()) > 0) && !guard.Discard {
		return ReanchorPlan{}, in.losing(nil)
	}
	next := in.Next()
	if next > MaxGeneration {
		return ReanchorPlan{}, refuseReanchor("%s is at generation %d, the last "+
			"the packed position can carry", in.Stream, next-1)
	}
	// DERIVED LOCALLY, from this domain's checkpoint and what the caller
	// read: the verb runs when the broker estate is lost, so it cannot need
	// a coordination read. An abandoned generation only raises it.
	plan := ReanchorPlan{Generation: next, Case: which, Cursor: cursor, From: in.Generation, ReadBefore: in.ReadBefore}
	switch {
	case which == ReanchorRepeated:
		plan.From = in.Repeats.From
	case which == ReanchorRecreated && in.ClaimsIdentity:
		plan.From = 0
	}
	if discards != nil {
		plan.Discarded, plan.Gone = in.Unheld, in.Gone()
	}
	switch {
	case which == ReanchorRecreated && in.ClaimsIdentity:
		plan.Gone = in.beginning()
	case which == ReanchorPassed:
		plan.Gone = in.Gone()
	}
	if in.Skipped.Newest != nil {
		plan.Discarded, plan.OpenerGone = in.Skipped.Newest, in.Skipped.OpenerGone
	}
	plan.Discarded = newerOf(newerOf(plan.Discarded, in.BroughtBack().Newest), in.Behind.Newest())
	plan.Refused = in.Behind.refused()
	if !in.Skipped.AtLeast {
		plan.VoidOfEvicted = in.Skipped.Evicted
	}
	plan.NewestVoid, plan.VoidWriters = in.Skipped.NewestEvicted, in.Skipped.EvictedWriters
	plan.Lost = in.voidsLost()
	if guard.Force {
		plan.GivenUp, plan.Unread = in.givenUp(), in.UnreadRows
	}
	return plan, nil
}

// Asked is what stands before a reanchor of these facts once the discard flag is given, as an operator is told before they
// run it. At most one is set.
//
//   - forcing is all that the force flag goes past ([ReanchorInputs.forced]), where that flag lets it through.
//   - barred is why nothing does. Where [ReanchorInputs.Case] refuses, that is its answer.
//
// BY THE PERMISSION ITSELF, its last words included, never by a list beside it: one that left somebody out printed a command that gave
// up their rows without a word. in.Running has to be filled in, or a node that runs is taken for one that the flag goes past.
func (in ReanchorInputs) Asked() (forcing, barred error) {
	guard := ReanchorGuard{Confirm: ConfirmationOf(in.StreamCreatedAt), Discard: true}
	_, asked := PermitReanchor(in, guard)
	if asked == nil {
		return nil, nil
	}
	if _, _, err := in.Case(); err != nil || in.apart() != nil {
		return nil, asked
	}
	guard.Force = true
	stopped := in
	stopped.Running = nil
	if _, err := stopped.permit(guard); err != nil {
		return nil, in.saidOfDamaged(err) // BY WHO RUNS: one that does is stopped first, whatever else it takes
	}
	if _, err := PermitReanchor(in, guard); err != nil {
		nodes, run, it, its := make([]string, len(in.Running)), "runs", "it is", "its"
		for i, peer := range in.Running {
			nodes[i] = peer.Node
		}
		if len(nodes) > 1 {
			run, it, its = "run", "they are", "their"
		}
		return nil, joined(asked, fmt.Sprintf("THE FORCE FLAG DOESN'T HELP WHILE %s %s or may come back: no flag gives up %s "+
			"rows then. If %s to go for good, stop %s first and ask again", words.And(nodes), run, its, it, words.And(nodes)))
	}
	return asked, nil
}

// forced is ALL that the force flag goes past in a reanchor from these facts in the case which, in one refusal; nil where it goes
// past nothing. ONE ANSWER NAMES EVERYBODY, or whoever gave the flag for the first would learn of the others afterwards.
func (in ReanchorInputs) forced(which ReanchorCase) error {
	var refusal error
	if which != ReanchorServed && in.goesOn() {
		refusal = in.Splitting()
	}
	further := in.surpassed
	if which == ReanchorReplaced {
		further = func() error {
			if !in.Followed.Unseen && !in.Followed.Asks() {
				return nil // it gives nothing up there that a peer's rows could hold
			}
			return in.heldFurther()
		}
	}
	if in.Followed != nil && !in.Followed.Unread {
		if in.ClaimsIdentity {
			refusal = andAlso(refusal, further())
		}
		if refusal == nil {
			refusal = in.Lacking()
		} else {
			refusal = in.Followed.besides(in, refusal) // the same in fewer words
		}
	} else {
		refusal = andAlso(refusal, in.Lacking())
		if in.ClaimsIdentity {
			refusal = andAlso(refusal, further())
		}
	}
	if !in.ClaimsIdentity {
		return refusal // every node re-anchors its own copy of such a log
	}
	refusal = in.withReadElsewhere(refusal)
	if opens := which != ReanchorServed && (which != ReanchorReplaced || in.opensOver()); opens && in.FloorUnread != nil {
		refusal = andAlso(refusal, in.unnumbered())
	}
	switch {
	case len(in.UnreadRows) > 0:
		refusal = in.besideUnread(refusal)
	case !in.RegisterReadable && (in.Followed == nil || !in.Followed.Unread):
		refusal = andAlso(refusal, in.registerUnread(which))
	}
	if in.beginning() != nil && (which == ReanchorRecreated || which == ReanchorReplaced && in.opensOver()) {
		refusal = andAlso(refusal, in.lostBeginning(slices.Contains(in.Unplaced, in.Node)))
	}
	return refusal
}

// andAlso is refusal and also in one, each of which may be nil: the same flag accepts both.
func andAlso(refusal, also error) error {
	if refusal == nil {
		return also
	}
	if said, told := Tell(also); told {
		return joined(refusal, said)
	}
	return refusal
}

// registerUnread is the refusal while nobody's row of the register can be read.
func (in ReanchorInputs) registerUnread(which ReanchorCase) error {
	switch which {
	case ReanchorServed:
		return refuseReanchor("the positions register couldn't be read whole, so whether another node still holds that is " +
			"unknown. Re-run in a minute, or with the force flag, which doesn't wait for it")
	case ReanchorReplaced:
		return refuseReanchor("the positions register couldn't be read, so whether another node stands in that generation is " +
			"unknown, whose rows this node would take. " + unasked + ". Re-run in a minute, or with the force flag if none does")
	}
	return refuseReanchor("the positions register couldn't be read, so whether this is the most caught-up node is unknown, and " +
		"whatever it didn't apply is what the fleet loses. " + unasked + ". Re-run with the force flag if that's accepted")
}

// besideUnread is refusal, which the force flag accepts and which may be nil, with what only the nodes hold whose rows of the
// register can't be read. AN EVICTED ONE IS AMONG THEM: only its row would show that it read nothing since.
func (in ReanchorInputs) besideUnread(refusal error) error {
	had, hold := "it", "it holds"
	if len(in.UnreadRows) > 1 {
		had, hold = "each of them", "they hold"
	}
	evicted, out := "", slices.DeleteFunc(in.evictedOthers(), func(node string) bool { return !slices.Contains(in.UnreadRows, node) })
	if len(out) == 1 {
		evicted = fmt.Sprintf(" %s is evicted, which gives up nothing of what it read since.", words.And(out))
	} else if len(out) > 1 {
		evicted = fmt.Sprintf(" %s are evicted, which gives up nothing of what they read since.", words.And(out))
	}
	return joined(refusal, fmt.Sprintf("%s, so nobody can say how far %s had read this log.%s %s. Re-run with the force flag if "+
		"it's accepted that what only %s is lost", rowsUnread(in.UnreadRows), had, evicted, rowsReadAgain(in.UnreadRows), hold))
}

// rowsUnread is that the rows of nodes can't be read.
func rowsUnread(nodes []string) string {
	if len(nodes) == 1 {
		return nodes[0] + "'s row in the positions register can't be read"
	}
	return fmt.Sprintf("the rows of %s in the positions register can't be read", words.And(nodes))
}

// rowsReadAgain is how they read again.
func rowsReadAgain(nodes []string) string {
	if len(nodes) == 1 {
		return fmt.Sprintf("Start %s, which writes it again. If it runs already, it is a newer build than this node: upgrade this one", nodes[0])
	}
	return fmt.Sprintf("Start each of %s, which writes its row again. One that runs already is a newer build than this node: "+
		"upgrade this one", words.And(nodes))
}

// SayRowsUnread is that the rows of nodes can't be read, and how they read again.
func SayRowsUnread(nodes []string) string { return rowsUnread(nodes) + ". " + rowsReadAgain(nodes) }

// served is whether these facts are the [ReanchorServed] case.
func (in ReanchorInputs) served() bool {
	which, _, err := in.Case()
	return err == nil && which == ReanchorServed
}

// permitServed is [PermitReanchor] for the SERVED case. A PEER THAT MAY HOLD MORE COMES FIRST all the same: going on here
// gives that up on this node. Nothing else a reanchor asks about is lost, since no record becomes void.
func (in ReanchorInputs) permitServed(guard ReanchorGuard) (ReanchorPlan, error) {
	if refusal := in.forced(ReanchorServed); refusal != nil && !guard.Force {
		if !guard.Discard {
			refusal = in.losing(refusal)
		}
		return ReanchorPlan{}, refusal
	}
	if !guard.Discard {
		return ReanchorPlan{}, in.losing(nil)
	}
	return ReanchorPlan{Generation: in.Generation, Case: ReanchorServed, Cursor: in.Position, From: in.Generation,
		ReadBefore: in.ReadBefore, ServedBy: in.servedBy(), WritesWaitOn: in.waitsOn, Unread: in.UnreadRows}, nil
}

// through is the generations the rows of plan's went through: those of the one it opens another over, and 0,
// which is the log's own ([WentThrough]).
func (in ReanchorInputs) through(plan ReanchorPlan) []uint32 {
	if !plan.Opens {
		return in.Through
	}
	return append([]uint32{0}, in.Followed.through()...)
}

// reopens is in for a reanchor that opens the generation after gen. ITS OWN EARLIER RECORD of gen is of other
// rows or says less than this run has to, and no node reads a second one under that number: the next one says
// it, and makes gen void. What gen holds was not counted, since it was the one to open.
func (d ReanchorDeps) reopens(ctx context.Context, spec StreamSpec, in ReanchorInputs, gen uint32) (ReanchorInputs, error) {
	in.OwnOpened = gen + 1
	skipped, err := SkippedBy(ctx, d.Domain, spec, d.Record, d.Stream, in, d.PeerGone)
	if err != nil {
		return in, stoppedReanchor(err, "what was written to %s in generation %d, which this reanchor would skip as well, "+
			"couldn't be read. Nothing was committed. %s", in.Stream, gen, WalkRemedy(err))
	}
	in.Skipped = skipped
	return in, nil
}

// asksForAll is refused, what the operator is told instead of a reanchor. ONE THAT ASKS FOR THE DISCARD FLAG
// NAMES ALL IT GIVES UP: this run would come to skip its own earlier generation as well ([ReanchorDeps.reopens]),
// and with the flag nobody would be asked about that.
func (d ReanchorDeps) asksForAll(ctx context.Context, spec StreamSpec, in ReanchorInputs, guard ReanchorGuard, refused error) error {
	if in.Discarding() == nil || guard.Discard {
		return refused
	}
	given := guard
	given.Discard = true
	plan, err := PermitReanchor(in, given)
	if err != nil || plan.Case == ReanchorServed || plan.Case == ReanchorReplaced && !plan.Opens {
		return refused
	}
	in.Through = in.through(plan)
	_, _, reopen, err := reanchorStanding(ctx, d, spec, in, plan, given)
	if err != nil || !reopen {
		return refused //nolint:nilerr // that refusal comes once this one is answered
	}
	if in, err = d.reopens(ctx, spec, in, plan.Generation); err != nil {
		return err
	}
	if _, err = PermitReanchor(in, guard); err != nil {
		return err
	}
	return refused
}

// unnumbered is the refusal of opening a generation while the trim's floor can't be read.
//
// BESIDE A DAMAGED ROW IT NAMES WHERE NO WAIT HELPS: with every node's rows off the log, as after it was built again, the
// trim that would write the row waits for this reanchor.
func (in ReanchorInputs) unnumbered() error {
	last := "If the floor stays unreadable and no other node is left whose rows could stand there, re-run with the force flag"
	if errors.Is(in.FloorUnread, coord.ErrFloorUnreadable) {
		last = "If none's are, no trim comes before this reanchor, so don't wait for one: re-run with the force flag, unless a " +
			"node that re-anchored this log could still come back"
	}
	return refuseReanchor("the floor that %s's trim published couldn't be read, so whether the trim removed the "+
		"record of a later generation isn't known, and this reanchor could open that number a second time, over "+
		"other rows. %s. %s", in.Stream, askAgain(in.Stream, in.FloorUnread), last)
}

// unasked is what else nobody can say without the positions register, so that the force flag goes past it.
const unasked = "Nor is it known what this node had read, if its database was replaced since, nor which generation " +
	"numbers other nodes have used"

// permitFollowing is [PermitReanchor] for the REPLACED case, once no peer that counts is as far:
// what is lost for good is all there is to accept, since the generation is open already.
func (in ReanchorInputs) permitFollowing(guard ReanchorGuard) (ReanchorPlan, error) {
	if refusal := in.forced(ReanchorReplaced); refusal != nil && !guard.Force {
		return ReanchorPlan{}, in.alsoVoids(refusal, guard)
	}
	if discards := in.Discarding(); discards != nil && !guard.Discard {
		return ReanchorPlan{}, discards
	}
	plan := ReanchorPlan{Generation: in.Followed.Generation, Case: ReanchorReplaced, Cursor: in.Followed.Cursor,
		From: in.Followed.From, Discarded: newerOf(in.Skipped.Newest, in.BroughtBack().Newest),
		OpenerGone: in.Skipped.OpenerGone, ReadBefore: in.ReadBefore}
	plan.Lost = in.voidsLost()
	if in.Followed.Trimmed {
		plan.OpenerGone = max(plan.OpenerGone, in.Followed.Generation)
	}
	if !in.Skipped.AtLeast {
		plan.VoidOfEvicted = in.Skipped.Evicted
	}
	plan.NewestVoid, plan.VoidWriters = in.Skipped.NewestEvicted, in.Skipped.EvictedWriters
	if guard.Force {
		plan.Unread = in.UnreadRows
	}
	if !in.opensOver() {
		plan.Evicted = in.Followed.Evicted
		if in.Abandoned > plan.Generation {
			plan.Then = in.Abandoned
		}
		return plan, nil
	}
	plan.Opens, plan.Generation, plan.From = true, in.Next(), in.Followed.Generation
	plan.Holders, plan.Evicted = in.Followed.everyHolder(), in.Followed.Evicted
	if plan.Generation > MaxGeneration {
		return ReanchorPlan{}, refuseReanchor("%s is at generation %d, the last the packed position can carry",
			in.Stream, plan.Generation-1)
	}
	plan.Gone, plan.Lost = in.Followed.gone(), append(in.Followed.lost(), plan.Lost...)
	plan.HoldsMore, plan.GivenUp = !in.Followed.Asks() && !in.lostRead(), in.givenUp()
	return plan, nil
}

// GenerationRecord is the one record a reanchor appends: the domain's own
// statement of the transition, on the stream it adopts.
type GenerationRecord struct {
	// Subject is the domain's generation subject for the new generation:
	// the arbitration unit, so two operators deriving the same number
	// contend on it and exactly one record lands.
	Subject Subject

	// OpID is the record's operation id, and its message id.
	OpID string

	// Payload is the record as the domain encodes it.
	Payload []byte
}

// GenerationFacts is what a domain's generation record is written from.
type GenerationFacts struct {
	// Generation is the one the transition moves to, and Case what it is
	// answering, which the record's account of why has to say.
	Generation uint32
	Case       ReanchorCase

	// Discarded is the newest record the operator accepted discarding
	// ([ReanchorPlan.Discarded]), nil when the transition discards none.
	Discarded *TailRecord

	// Gone is [ReanchorPlan.Gone], and Lost [ReanchorPlan.Lost].
	Gone *GoneRecords
	Lost LostReadings

	// GivenUp is [ReanchorPlan.GivenUp].
	GivenUp []GivenUp

	// Gates is what the record says of the node gates on the log ([Decided.Gates]).
	Gates DecidedGates

	// Rows is every reanchor the re-anchored rows stand after, this one first ([Decided.Rows]).
	Rows []ReanchoredRows

	// Inputs are the facts the transition was decided from.
	Inputs ReanchorInputs

	// By names the operator as the audit trail records them, ByKind their
	// actor kind (the vocabulary [iam.ActorFor] records under) and
	// OperatorID the credential they acted through: the three columns every
	// write carries, read for every domain by [GenerationFacts.Author].
	// Writer is this node.
	By         string
	ByKind     iam.ActorKind
	OperatorID string
	Writer     string

	// At is the authored instant.
	At time.Time
}

// Author is the party a generation record names as its author, in the actor
// vocabulary ([iam.ActorKind]) every domain's audit columns use, and false
// where the facts name nobody (a blank By): then the record is the node's,
// under [GenerationFacts.Writer], never an empty author column. One mapping for every domain, since one
// reanchor names one party and the audit feed reads the histories side by
// side; a domain only maps the kind into its own columns. A kind the
// vocabulary does not hold (the zero value included) is an OPERATOR, as
// [iam.ActorFor] reads it. An operator with no credential is a credential
// acting under its own login, so its name stands in for the credential there
// only: under another kind it would put a seat's or person's handle there.
func (f GenerationFacts) Author() (iam.Actor, bool) {
	if strings.TrimSpace(f.By) == "" {
		return iam.Actor{}, false
	}
	kind := f.ByKind
	if !kind.Valid() {
		kind = iam.ActorOperator
	}
	operator := f.OperatorID
	if operator == "" && kind == iam.ActorOperator {
		operator = f.By
	}
	return iam.Actor{Name: f.By, Kind: kind, OperatorID: operator}, true
}

// GenerationEncoder is the one step of a reanchor only the targeted domain can
// take: saying, in its own record format, that the transition happened.
// Declared here because the transition is the caller. Required of every
// domain: "keeps no record" is a claim the domain makes (the usage log does),
// not something a nil leaves unsaid.
type GenerationEncoder interface {
	// GenerationRecord encodes the record, and reports false for a domain
	// that keeps none.
	GenerationRecord(f GenerationFacts) (GenerationRecord, bool, error)

	// GenerationSubject is the subject generation gen's record is published
	// on, and false for a domain that keeps none: how a reader of the log
	// learns which generations were opened, and by whom ([GenerationOpeners]).
	GenerationSubject(gen uint32) (Subject, bool)

	// GenerationDecided reads back out of a record whose rows it decided about.
	GenerationDecided(payload []byte) (Decided, error)
}

// ReanchorStream is the live log as the transition needs it: the append, the
// per-subject probe that tells a lost race from nothing at all, a read of the
// record a lost race lost to, and a LIVE reading of the stream's creation
// instant. Declared here because the transition is the caller.
type ReanchorStream interface {
	// VerifiedReader because the transition decodes what it reads back
	// (whose record opened a generation, the tail its rows do not hold) and
	// the log holds signed frames.
	VerifiedReader

	// StandingReads because the log says who is evicted on it, this node too.
	StandingReads

	// AppendAfter is [Appender.Append] at an expectation of zero, and lands only as the log's next record
	// after end: a log that moved rejects it ([opensNamed]). THE ONE APPEND HERE, so that no record of a
	// reanchor lands past what it read.
	AppendAfter(ctx context.Context, subject, msgID string, end uint64, body []byte) (seq uint64, duplicate bool, err error)

	// CreatedAt is the stream's creation instant ([StreamCreatedAt]) as a
	// reading reports it NOW: read on every call, never cached.
	CreatedAt(ctx context.Context) (time.Time, error)
}

// LogReader reads one record of a log back by its sequence: its subject, its
// bytes and the broker's own instant for it, and false with a nil error for a
// sequence the log no longer holds. Declared here because the framework is
// the caller, for the paths that address the log rather than follow it with
// a consumer.
//
// AT IS CALLED FROM SEVERAL GOROUTINES AT ONCE ([walkBack]).
type LogReader interface {
	At(ctx context.Context, seq uint64) (subject string, payload []byte,
		storedAt time.Time, ok bool, err error)
}

// ReanchorConsumer is this node's own reader of the targeted log, as the
// transition needs it: moved to the new checkpoint before that checkpoint
// commits.
type ReanchorConsumer interface {
	Reset(ctx context.Context, after uint64) error
}

// ReanchorRunner is the targeted domain's applier, as the transition needs it:
// re-keyed to the stream it adopted, and to the record its new checkpoint
// names, once the checkpoint has committed. [Runner.Reanchored] is the
// implementation.
type ReanchorRunner interface {
	Reanchored(cp Checkpoint) error
}

// ReanchorDeps is everything the transition needs that it does not own.
type ReanchorDeps struct {
	// Domain is the domain being re-anchored, and Spec the ONE LOG of it
	// whose stream the operator confirmed: its checkpoint is the only one
	// this writes, since a generation is a coordinate in one stream's number
	// space and a domain's other logs keep theirs.
	Domain Domain
	Spec   StreamSpec

	// Stream is that domain's live log, Record its own generation record,
	// Consumer this node's reader of the log, and Runner its applier.
	Stream   ReanchorStream
	Record   GenerationEncoder
	Consumer ReanchorConsumer
	Runner   ReanchorRunner

	// Evicted reports this node's own eviction from the domain, nil for a
	// domain with no eviction gate: the reader the write path's fence 0
	// asks, so the reanchor refuses on exactly what a write would.
	Evicted func(ctx context.Context) (bool, error)

	// Evictions is what this node's rows hold of the domain's evictions, needed of a domain
	// with an eviction gate alone ([EvictionProbe]).
	Evictions func(ctx context.Context) ([]EvictionRow, error)

	// PeerGone is asked again once this node's own record is on the log.
	PeerGone PeerGone

	// Readers is what every other node the log counts says it reads there, for a generation
	// record that needs a field ([RecordFields]).
	Readers func(ctx context.Context) (LogReaders, error)

	// BeforeLoss, nil for nothing to do, is called once a reanchor that gives records up is permitted
	// ([ReanchorInputs.givesUp]), and before anything of it is written, by the caller either
	// ([ReanchorServed]). Its error stops the reanchor.
	BeforeLoss func(ctx context.Context) error

	// DB is the replicated estate, which holds the checkpoint.
	DB Estate

	// By, ByKind and OperatorID name the operator for the record
	// ([GenerationFacts.By]); all three travel, or the record misnames the
	// actor's kind and credential. NodeID is this node, the writer the
	// eviction gate compares against.
	By         string
	ByKind     iam.ActorKind
	OperatorID string
	NodeID     string

	// CompletionBudget bounds the steps after the generation record is
	// appended, which run on a context DETACHED from the caller's
	// ([Reanchor]); zero is [ReanchorCompletionBudget].
	CompletionBudget time.Duration

	// Logger is where this writes. Nil is the package's own component
	// logger, never silence (loggerOr).
	Logger *slog.Logger
	Now    func() time.Time
}

// ReanchorCompletionBudget is how long a reanchor's steps after its append get
// when the caller names no budget of its own.
//
// TWO MINUTES: the steps are dominated by rebuilding this node's consumer (a
// delete and a create of a replicated object), and two minutes is a whole
// bring-up's ceiling on a broker with no peers. A clustered caller passes its
// clustered bring-up's longer budget, each create there being a raft round
// trip ([ReanchorDeps.CompletionBudget]).
const ReanchorCompletionBudget = 2 * time.Minute

// resolved is these deps with every optional one defaulted, and the only
// value [Reanchor] reads them from: a method so a test can assert the
// defaults, since Reanchor keeps nothing to inspect.
func (d ReanchorDeps) resolved() ReanchorDeps {
	d.Logger = loggerOr(d.Logger)
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.CompletionBudget <= 0 {
		d.CompletionBudget = ReanchorCompletionBudget
	}
	return d
}

// Reanchor runs one domain's generation transition, and reports what it did.
//
// The step order is its crash matrix: decide ([PermitReanchor], then the
// eviction gate), append the generation record ([opensNamed]), move
// this node's consumer, commit the checkpoint alone, and re-key the applier,
// which clears the recreated or past-end verdict without a restart. A crash
// before the commit leaves the domain as it was, and a re-run finds its own
// record. Every checkpoint sits below that record, so the resumed applier
// applies it first, and the audit row is derived from it rather than written
// beside the checkpoint, where no replay could reproduce it. Object versions
// are not rewritten: the broker arbitrates on the ANCHOR, and one below the
// current generation is already "no anchor" under the floor theorem.
func Reanchor(ctx context.Context, d ReanchorDeps, in ReanchorInputs, guard ReanchorGuard) (ReanchorPlan, error) {
	plan, err := reanchor(ctx, d, in, guard)
	// EVERY REFUSAL LEAVES BY HERE, so what each has to say beside its own reason ([ReanchorInputs.told]) is added once, and one that
	// comes to be can't miss it.
	if !errors.Is(err, ErrReanchorRefused) {
		return plan, err
	}
	in.ClaimsIdentity, in.Node = d.Domain.ClaimsIdentity(), d.NodeID // as it was judged
	if guard.Force {
		in = in.goingPast()
	}
	return plan, in.told(err)
}

func reanchor(ctx context.Context, d ReanchorDeps, in ReanchorInputs, guard ReanchorGuard) (ReanchorPlan, error) {

	switch {
	case d.Domain == nil:
		return ReanchorPlan{}, errors.New("statelog: a reanchor names no domain, " +
			"and a reanchor moves exactly one: the one whose stream the operator " +
			"confirmed")
	case d.DB == nil:
		return ReanchorPlan{}, errors.New("statelog: a reanchor has no store")
	case d.Stream == nil || d.Record == nil || d.Consumer == nil || d.Runner == nil:
		return ReanchorPlan{}, fmt.Errorf("statelog: a reanchor of %s is missing "+
			"its log, its generation record, its consumer or its applier, and a "+
			"partial one leaves the domain unable to follow the stream it "+
			"adopted", d.Domain.Name())
	case d.NodeID == "":
		return ReanchorPlan{}, fmt.Errorf("statelog: a reanchor of %s has no node "+
			"id, and the generation record is stamped with it for the eviction gate",
			d.Domain.Name())
	}
	spec := d.Spec
	if err := spec.Instantiates(d.Domain); err != nil {
		return ReanchorPlan{}, err
	}
	if in.Stream != spec.Name {
		return ReanchorPlan{}, fmt.Errorf("statelog: a reanchor of %s was handed "+
			"facts about %q, and every one of them has to be about %s's own "+
			"stream (%s)", d.Domain.Name(), in.Stream, d.Domain.Name(), spec.Name)
	}
	t, err := newTables(d.Domain, spec)
	if err != nil {
		return ReanchorPlan{}, err
	}
	d = d.resolved()

	// THE DOMAIN SAYS WHETHER IT CLAIMS IDENTITY, never the caller: a
	// caller filling it wrongly would waive the fleet guards.
	in.ClaimsIdentity, in.Node = d.Domain.ClaimsIdentity(), d.NodeID
	// WHAT A REPLACED DATABASE HAD READ IS ASKED ABOUT LAST ([ReanchorInputs.ReadBefore]): one flag accepts that and
	// what the log holds, which isn't counted whole until it's known which generation this opens. SERVED opens none, and
	// rows that hold nothing yet are another case without that question.
	if guard.Force {
		in = in.goingPast()
	}
	first := in
	first.ReadBefore, first.ReadUnread = nil, ""
	plan, err := PermitReanchor(first, guard)
	if err != nil || plan.Case == ReanchorReplaced && !plan.Opens || in.served() {
		plan, err = PermitReanchor(in, guard)
	}
	if err != nil {
		return ReanchorPlan{}, d.asksForAll(ctx, spec, in, guard, err)
	}
	if plan.Case == ReanchorServed {
		// NOTHING OF THE LOG OR ITS ROWS CHANGES. The caller takes back what this node's own database says, so what that
		// loss needs is done by then.
		if err = stillConfirmed(ctx, d.Stream, in); err == nil {
			err = d.beforeLoss(ctx, in, plan, guard)
		}
		if err != nil {
			return ReanchorPlan{}, err
		}
		return plan, nil
	}
	if plan.Case == ReanchorRestored && !in.ClaimsIdentity && in.Start == 0 {
		return ReanchorPlan{}, fmt.Errorf("statelog: a reanchor of %s was handed no first "+
			"record to follow the restored log from, and its end would skip what was "+
			"written since", d.Domain.Name())
	}
	if plan.Case == ReanchorReplaced && !plan.Opens {
		d.Logger.WarnContext(ctx, "statelog_reanchor_started",
			"domain", d.Domain.Name(), "generation", plan.Generation, "case", string(plan.Case),
			"stream", in.Stream, "stream_created_at", in.StreamCreatedAt,
			"keyed_to", in.KeyedTo, "position", in.Position, "last_seq", in.LastSeq,
			"cursor", plan.Cursor, "from_generation", in.Generation, "forced", guard.Force)
		if err = d.beforeLoss(ctx, in, plan, guard); err != nil {
			return ReanchorPlan{}, err
		}
		post, cancel := context.WithTimeout(context.WithoutCancel(ctx), d.CompletionBudget)
		defer cancel()
		if err = d.follow(post, t, spec, in, plan); err != nil {
			return ReanchorPlan{}, err
		}
		d.reanchored(ctx, in, plan)
		return plan, nil
	}
	in.Through = in.through(plan)
	says, stays, reopen, err := reanchorStanding(ctx, d, spec, in, plan, guard)
	if err == nil && reopen {
		if in, err = d.reopens(ctx, spec, in, plan.Generation); err != nil {
			return ReanchorPlan{}, err
		}
		if plan, err = PermitReanchor(in, guard); err == nil {
			says, stays, _, err = reanchorStanding(ctx, d, spec, in, plan, guard)
		}
	} else if err == nil {
		plan, err = PermitReanchor(in, guard)
	}
	if err != nil {
		if !guard.Force {
			err = in.unlooked(err) // it can ask for that flag too
		}
		return ReanchorPlan{}, err
	}
	plan.Evicted = append(plan.Evicted, stays...)
	gen := plan.Generation
	at := Position{Stream: spec.Name, Generation: gen, Seq: plan.Cursor}
	if err = at.Valid(); err != nil {
		return ReanchorPlan{}, err
	}
	d.Logger.WarnContext(ctx, "statelog_reanchor_started",
		"domain", d.Domain.Name(), "generation", gen, "case", string(plan.Case),
		"stream", in.Stream, "stream_created_at", in.StreamCreatedAt,
		"keyed_to", in.KeyedTo, "position", in.Position, "last_seq", in.LastSeq,
		"cursor", plan.Cursor, "from_generation", plan.From, "forced", guard.Force,
		"discarding", discardedSeq(plan), "gone", plan.Gone.String())

	// OVER WHICH ROWS, read before the record that says it.
	stood, before, _, err := reanchoredCheckpoint(ctx, d.DB, spec.Name)
	if err == nil && in.ClaimsIdentity && plan.keeps() > 0 {
		before, err = before.standOn(ctx, d.Domain, spec, d.DB, d.Stream, in)
	}
	if err != nil {
		return ReanchorPlan{}, err
	}
	missed := missing(before, in, plan)
	if plan.Opens {
		if before, err = in.Followed.stands().standOn(ctx, d.Domain, spec, d.DB, d.Stream, in); err != nil {
			return ReanchorPlan{}, err
		}
	}
	before = before.endedBy(gen)
	var lacked uint64
	if plan.Case == ReanchorRestored && in.ClaimsIdentity {
		if lacked, err = lackedFrom(ctx, d.Domain, spec, d.DB, d.Stream, in.Generation, in.FirstSeq,
			plan.Cursor); err != nil {
			return ReanchorPlan{}, stoppedReanchor(err, "which records of %s this node's rows go on without couldn't be "+
				"read, and its generation record says so. Nothing was committed. %s", in.Stream, WalkRemedy(err))
		}
	}
	sayRows := saysRows(stood, before, in, plan, lacked, missed)

	// THE RECORD, first-writer-wins at an expectation of zero on its own
	// subject. A crash after it leaves the record: the re-run derives the
	// same generation and finds its own record ([generationIsOurs]).
	record, keeps, err := d.Record.GenerationRecord(GenerationFacts{
		Generation: gen, Case: plan.Case, Discarded: plan.Discarded,
		Gone: plan.Gone, Lost: plan.Lost, GivenUp: plan.GivenUp,
		Gates: says, Rows: sayRows, Inputs: in,
		By: d.By, ByKind: d.ByKind, OperatorID: d.OperatorID, Writer: d.NodeID,
		At: d.Now().UTC(),
	})
	if err != nil {
		return ReanchorPlan{}, fmt.Errorf("statelog: encode %s's generation %d "+
			"record: %w", d.Domain.Name(), gen, err)
	}
	var opened uint64
	if keeps {
		if err = d.readable(ctx, in, record.Payload, guard); err != nil {
			return ReanchorPlan{}, err
		}
		// BEFORE THE RECORD, so that a refusal of what landed since the log was read leaves
		// none of a generation nobody goes on in.
		if err = nobodyMeanwhile(ctx, d, spec, in, gen, guard); err != nil {
			return ReanchorPlan{}, err
		}
	}
	if err = d.beforeLoss(ctx, in, plan, guard); err != nil {
		return ReanchorPlan{}, err
	}
	if keeps {
		var landed SkippedRecords
		if opened, landed, err = opensNamed(ctx, d, spec, in, plan, guard, record); err != nil {
			return ReanchorPlan{}, fmt.Errorf("statelog: publish %s's generation "+
				"%d: %w", d.Domain.Name(), gen, err)
		}
		plan.VoidOfEvicted, plan.NewestVoid = plan.VoidOfEvicted+landed.Evicted, newerOf(plan.NewestVoid, landed.NewestEvicted)
		plan.VoidWriters = eachOnce(plan.VoidWriters, landed.EvictedWriters)
	}

	// FROM HERE ON, NOT THE CALLER'S CONTEXT: the record is on the log, so
	// the generation is open whatever happens, and a caller giving up (the
	// CLI waits a bounded time; the API runs this on the request's context)
	// must not leave it open with nothing committed. Bounded by
	// [ReanchorDeps.CompletionBudget]. Then the instant is read again.
	post, cancelPost := context.WithTimeout(context.WithoutCancel(ctx), d.CompletionBudget)
	defer cancelPost()
	if err = stillConfirmed(post, d.Stream, in); err != nil {
		return ReanchorPlan{}, err
	}
	var opener Opener
	if keeps {
		// BY THE BROKER'S INSTANT TOO, since another node's record can land on the very
		// sequence once a restore has taken this one.
		_, payload, openedAt, ok, readErr := d.Stream.At(post, opened)
		if readErr == nil && !ok {
			readErr = errors.New("the log holds no record there")
		}
		if readErr == nil {
			var env Envelope
			if env, readErr = d.Domain.Envelope(payload); readErr == nil && (env.Gen != gen || env.Writer != d.NodeID) {
				readErr = fmt.Errorf("the log holds a record of generation %d by %s there", env.Gen, env.Writer)
			}
		}
		if readErr != nil {
			return ReanchorPlan{}, stoppedReanchor(readErr, "%s's generation %d is open at sequence "+
				"%d, and its record couldn't be read back, which the new checkpoint names. Nothing "+
				"else is committed; re-run the reanchor", d.Domain.Name(), gen, opened)
		}
		opener = Opener{Generation: gen, Seq: opened, StoredAt: AppliedInstant(openedAt), From: plan.From,
			Restored: plan.Case == ReanchorRestored}
	}

	// THE RESTORED CASE FOLLOWS THE LOG FROM ONE BELOW ITS OWN RECORD, not
	// the end it read: what a copy-age node wrote in between would otherwise
	// apply at the new generation over these rows, and a re-run's checkpoint
	// would sit above its own record, applying it nowhere. All that gives up was
	// named before ([opensNamed]).
	if keeps && plan.Case == ReanchorRestored {
		plan.Cursor, plan.StaleAfter = opened-1, opened
		at.Seq = plan.Cursor
	}

	// STILL COUNTED, over what landed below the record meanwhile: another node can have
	// evicted this one since the log was read, and then no node applies the record.
	var evicted []EvictionRow
	var takenOver []takenGate
	var held []EvictionRow
	// BY THE RECORD, never by what the rows hold: most hold no eviction at all.
	comesBack := keeps && says.Back && (plan.Case == ReanchorRepeated || plan.Case == ReanchorPassed)
	if comesBack {
		// THESE ROWS STAY AS THEY ARE but for this node: they read the log on from below an
		// eviction of it that its record says is over.
		if held, err = d.evictions(post); err != nil {
			return ReanchorPlan{}, err
		}
	}
	if keeps {
		if evicted, takenOver, err = stillStands(post, d, spec, plan, opened); err != nil {
			return ReanchorPlan{}, err
		}
	}

	if plan.Opens {
		if err = d.opensOver(post, t, spec, in, plan, opener, sayRows, says.Back); err != nil {
			return ReanchorPlan{}, err
		}
		d.reanchored(ctx, in, plan)
		return plan, nil
	}

	// THIS NODE'S CONSUMER, BEFORE THE CHECKPOINT, so one that cannot be
	// moved leaves nothing committed: the broker never moves a consumer's
	// start itself, and one left at the old checkpoint on a rebuilt stream
	// starts past every record the applier waits for.
	if err = d.Consumer.Reset(post, plan.Cursor); err != nil {
		return ReanchorPlan{}, stoppedReanchor(err, "this node's %s consumer "+
			"couldn't be moved to sequence %d of the adopted stream. Nothing is "+
			"committed, so re-running the reanchor repeats it", d.Domain.Name(),
			plan.Cursor)
	}

	// THE RECORD THE NEW CHECKPOINT NAMES, which the applier verifies the
	// log against from here on ([Runner.VerifyCheckpoint]); none one below a
	// rebuilt stream's first record or at 0. Read before the transaction so
	// no broker round trip holds the writer; the sequence is below the
	// generation record, so nothing moves it meanwhile.
	var names time.Time
	if plan.Cursor > 0 {
		_, _, storedAt, ok, readErr := d.Stream.At(post, plan.Cursor)
		if readErr != nil {
			return ReanchorPlan{}, stoppedReanchor(readErr, "%s's record at sequence "+
				"%d, which the new checkpoint names, couldn't be read. Nothing is "+
				"committed, so re-running the reanchor repeats it", d.Domain.Name(),
				plan.Cursor)
		}
		if ok {
			// IN THE STORE'S ENCODING ([AppliedInstant]), like every path
			// setting the checkpoint's instant: the runner keeps it until
			// its next commit, and a stance or `retention status` read must
			// not see the broker's nanoseconds in the node's zone.
			names = AppliedInstant(storedAt)
		}
	}

	placed := Checkpoint{At: at, KeyedTo: in.StreamCreatedAt, StoredAt: names, Opener: opener}
	if !in.RemovedAt.IsZero() {
		placed.NewestAt = AppliedInstant(in.RemovedAt)
	}

	past := uint64(0) // of a deleted log, all of it
	if plan.Case != ReanchorRecreated {
		if past, err = d.leftOutPast(post, t, in, plan.Cursor, lacked); err != nil {
			return ReanchorPlan{}, stoppedReanchor(err, "what this node's rows left out couldn't be held against %s. Nothing "+
				"is committed, so re-running the reanchor repeats it", spec.Name)
		}
	}

	// THE ONE CHECKPOINT, and with it who is evicted. A log built again is read from its
	// beginning, so of the deleted one's only those this record carries stay, each from the
	// record on: a log deleted again before the applier comes to it would lose them. Where
	// that beginning is gone these rows also hold this node back as of its record, as that
	// says ([DecidedGates.Back]), or they would apply an eviction of it from below. A
	// restored log is followed from that record on, so the rows take what it says of every
	// gate below. Any other's are what the rows went on from.
	if err := d.DB.Tx(post, func(tx *sql.Tx) error {
		if probe, gated := d.Domain.(EvictionProbe); gated && keeps &&
			(plan.Case == ReanchorRecreated || plan.Case == ReanchorRestored || comesBack) {
			set := evicted
			own := uint64(Position{Stream: spec.Name, Generation: gen, Seq: opened}.Packed())
			switch plan.Case {
			case ReanchorRecreated:
				set = slices.DeleteFunc(set, func(row EvictionRow) bool { return row.From != own })
			case ReanchorRepeated, ReanchorPassed:
				set = slices.DeleteFunc(held, func(row EvictionRow) bool { return row.NodeID == d.NodeID })
			}
			if says.Back && plan.Case != ReanchorRestored {
				set = append(set, EvictionRow{NodeID: d.NodeID, At: opener.StoredAt, From: own - 1,
					Readmitted: own, Back: true})
			}
			if err := probe.SetEvictions(post, tx, spec.Name, set); err != nil {
				return err
			}
		}
		row := reanchorRow{from: plan.From, staleAfter: plan.StaleAfter, takenOver: takenOver, held: sayRows[0].Held,
			lacked: lacked, missed: missed}
		if err := t.reanchorCursor(post, tx, placed, row, plan.keeps(), past, d.Now()); err != nil {
			return err
		}
		return t.endReanchors(post, tx, before)
	}); err != nil {
		return ReanchorPlan{}, fmt.Errorf("statelog: move %s's checkpoint into "+
			"generation %d: %w", d.Domain.Name(), gen, err)
	}

	// THE APPLIER, re-keyed to what just committed.
	if err := d.Runner.Reanchored(placed); err != nil {
		return ReanchorPlan{}, fmt.Errorf("statelog: re-key %s's applier to %s: %w",
			d.Domain.Name(), at, err)
	}

	d.reanchored(ctx, in, plan)
	return plan, nil
}

// reanchored writes THE ONE COMPLETION LINE. Who asked is in the API's `reanchored` line and the
// generation record, not a fact this has.
func (d ReanchorDeps) reanchored(ctx context.Context, in ReanchorInputs, plan ReanchorPlan) {
	d.Logger.WarnContext(ctx, "statelog_reanchored",
		"domain", d.Domain.Name(), "generation", plan.Generation, "case", string(plan.Case),
		"stream", in.Stream, "stream_created_at", in.StreamCreatedAt,
		"cursor", plan.Cursor, "prev_last_seq_seen", in.Highest,
		"discarded", discardedSeq(plan), "gone", plan.Gone.String(), "lost", plan.Lost.String(),
		"detail", reanchoredDetail(plan, in.ClaimsIdentity))
}

// discardedSeq is the sequence of the newest record a plan discards, and 0 when
// it discards none: what the two log lines carry of it.
func discardedSeq(plan ReanchorPlan) uint64 {
	if plan.Discarded == nil {
		return 0
	}
	return plan.Discarded.Seq
}

// reanchoredDetail is the completion line's account of what the transition
// kept and what it could not, which differs by case.
func reanchoredDetail(plan ReanchorPlan, claimsIdentity bool) string {
	c := plan.Case
	const common = "; its applier resumes without a restart, every position " +
		"below this generation is comparable and safely stale, and no other " +
		"domain's checkpoint moved"
	if c == ReanchorRestored && !claimsIdentity {
		return "the log was restored from an older copy: this domain follows it from " +
			"the first record written since, and replays none that the rows already " +
			"hold" + common
	}
	if c == ReanchorRestored {
		return "the log was restored from an older copy: the rows already hold " +
			"every record it kept, so this domain follows it from its end and " +
			"replays none of them" + common + "; what the rows hold past the " +
			"copy is on no log, so every other node adopts this node's snapshot " +
			"rather than replaying"
	}
	if c == ReanchorAbandoned {
		return "the log continued in a generation only an evicted node held: " +
			"this domain follows it from its own checkpoint in the generation " +
			"after that one, and the records written in the generations it " +
			"skipped are void here" + common + "; every other node adopts this " +
			"node's snapshot"
	}
	if c == ReanchorPassed {
		return "a trim had removed the records after these rows' checkpoint, and no node had them left to give: " +
			"this domain goes on without those, from the first record the log holds" + common + "; every other node " +
			"adopts this node's snapshot"
	}
	if c == ReanchorLost {
		return "the log ends before what this node had read, and the database that held the rest was replaced: this " +
			"domain follows it from its own checkpoint, and applies all it holds" + common + "; every other node " +
			"adopts this node's snapshot"
	}
	if c == ReanchorRepeated {
		return "the log was restored from a copy older than this node's last reanchor of " +
			"it, before the rows had read that one's record: this domain follows it from " +
			"its own checkpoint again, and the records written in every generation between " +
			"the one they stood at then and this one are void here" + common + "; every other node adopts this " +
			"node's snapshot"
	}
	if plan.Opens {
		return "this node's database was replaced since an earlier generation was opened, and its rows end up " +
			"other than the ones there, or short of what it had read there: this domain reads the log again from where the rows it has and the log agree, " +
			"in a generation opened over that one" + common + "; every other node adopts this node's snapshot"
	}
	if c == ReanchorReplaced {
		return "this generation was open already, and this node's rows end up as every node's in it: this domain " +
			"reads the log again from where the rows and the log agree, and drops what every other node dropped" +
			common + "; no record was appended"
	}
	return "the log was recreated: this domain follows it from the first " +
		"record it holds" + common + "; records that were on the old stream " +
		"and were never applied here are not recovered"
}

// settledGeneration is what became of the append of gen's record to subject, by the broker's answer.
func settledGeneration(ctx context.Context, d ReanchorDeps, spec StreamSpec, subject string, gen uint32, seq uint64,
	duplicate bool, err error) (uint64, error) {

	switch f, detail := classify(err); f {
	case faultNone:
		if !duplicate {
			// LANDED AT ZERO: the subject held nothing but this record.
			return seq, nil
		}
		return seq, generationIsOurs(ctx, d, subject, seq, gen)
	// EACH REFUSAL WITH ITS OWN REMEDY: a full log is cleared by raising its
	// ceiling, the other two by nothing a re-run changes. What the broker
	// said goes to this node's log lines.
	case faultFull:
		return 0, stoppedReanchor(errors.New(detail), "%s is at its ceiling, so the "+
			"broker refused the generation record and nothing landed. Raise the "+
			"ceiling (%s), then re-run the reanchor", spec.Name, raiseCeiling)
	case faultTooLarge:
		return 0, stoppedReanchor(errors.New(detail), "the broker refused the "+
			"generation record as larger than %s takes, so nothing landed, and "+
			"re-running the reanchor won't change that. The lines this node "+
			"logged name the limit", spec.Name)
	case faultRefused:
		return 0, stoppedReanchor(errors.New(detail), "the broker refused to store "+
			"the generation record on %s, so nothing landed, and re-running the "+
			"reanchor won't change that. The lines this node logged say what the "+
			"broker answered", spec.Name)
	case faultRejected, faultUnknown:
		held, found, probe := d.Stream.LastSeq(ctx, subject)
		switch {
		case probe != nil:
			return 0, stoppedReanchor(fmt.Errorf("the append was not acknowledged "+
				"(%w) and whether %s holds a record could not be read: %w", err,
				subject, probe), "the generation record wasn't acknowledged, and "+
				"whether it landed couldn't be read. Re-run the reanchor")
		case !found:
			return 0, stoppedReanchor(err, "the generation record wasn't "+
				"acknowledged and nothing landed. Re-run the reanchor")
		}
		return held, generationIsOurs(ctx, d, subject, held, gen)
	}
	return 0, err
}

// generationIsOurs reads the record a generation subject holds at seq and
// refuses unless this node wrote it. The subject holds one record, so an
// append refused, unanswered or acknowledged as a DUPLICATE lost to it: a
// re-run's own record is carried on from, but another node's means two nodes
// opened the generation from their own rows, two histories under one number
// that no log reconciles, so no force or unreadable register reaches past
// this. Duplicates need the read too: a clustered broker checks its dedupe
// window before the expectation, so a colliding message id is acked as landed.
// Every answer but "ours" stops before anything commits: an unreadable record
// is an error to re-run, and one that cannot say who wrote it is refused.
func generationIsOurs(ctx context.Context, d ReanchorDeps, subject string, seq uint64,
	gen uint32) error {

	got, payload, _, ok, err := d.Stream.At(ctx, seq)
	switch {
	case err != nil:
		return stoppedReanchor(err, "the generation already holds a record, at "+
			"sequence %d, and it couldn't be read to learn whose it is. Nothing "+
			"was committed; re-run the reanchor", seq)
	case !ok:
		return stoppedReanchor(fmt.Errorf("%s held a record at sequence %d and "+
			"the log no longer has it", subject, seq), "the generation held a "+
			"record at sequence %d and the log no longer has it, so whose it was "+
			"is unknown. Nothing was committed; re-run the reanchor", seq)
	case got != subject:
		return stoppedReanchor(fmt.Errorf("the broker named sequence %d as %s's "+
			"and holds a record of %s there", seq, subject, got), "the broker "+
			"named sequence %d as the generation's and holds another record "+
			"there. Nothing was committed; re-run the reanchor", seq)
	}
	env, err := d.Domain.Envelope(payload)
	if err != nil {
		return &Telling{Say: fmt.Sprintf("%s's generation %d is already opened by "+
			"a record at sequence %d of %s that this build can't read, so whether "+
			"this node wrote it can't be told, and a second opening of one "+
			"generation is the one thing this must not do", d.Domain.Name(), gen,
			seq, d.Spec.Name), Err: fmt.Errorf("%w: %w", ErrReanchorRefused, err)}
	}
	if env.Writer == d.NodeID {
		return nil
	}
	writer := env.Writer
	if writer == "" {
		writer = "a writer that did not say who it was"
	}
	// FOUND ONLY WHERE IT LANDED SINCE THE LOG WAS READ, and whether anybody stands in it
	// isn't known here: the next run weighs that node, and says what to do about it.
	return refuseReanchor("%s's generation %d was already opened by %s, at "+
		"sequence %d of %s, while this node re-anchored it. A second opening "+
		"from this node's rows would put two histories under one generation "+
		"number, which nothing on the log could ever reconcile. Nothing was "+
		"committed. Re-run the reanchor: it says whether to adopt %s's "+
		"snapshot or, if it's gone for good, to evict it",
		d.Domain.Name(), gen, writer, seq, d.Spec.Name, writer)
}

// nobodyMeanwhile refuses a reanchor where another node opened a generation below gen since
// the log was read ([openedMeanwhile]). It asks before this one's record lands.
func nobodyMeanwhile(ctx context.Context, d ReanchorDeps, spec StreamSpec, in ReanchorInputs, gen uint32,
	guard ReanchorGuard) error {

	others, err := openedMeanwhile(ctx, d, spec, in, gen, guard)
	if err != nil {
		return stoppedReanchor(err, "whether another node opened a generation of %s below %d meanwhile couldn't "+
			"be read. Nothing was committed; re-run the reanchor", d.Domain.Name(), gen)
	}
	if len(others) == 0 {
		return nil
	}
	// EVERY ONE, since the force flag goes past them all when it is given again.
	var writers []string
	newest := uint32(0)
	for _, other := range others {
		newest = max(newest, other.gen)
		if !slices.Contains(writers, other.writer) {
			writers = append(writers, other.writer)
		}
	}
	opened, it := fmt.Sprintf("generation %d", newest), "it"
	if len(others) > 1 {
		opened = fmt.Sprintf("generations up to %d", newest)
	}
	if len(writers) > 1 {
		it = "them"
	}
	_, _, evict := reanchoredPast(writers)
	mine := fmt.Sprintf("stop %s, evict %s here (%s) and re-run", words.And(writers), it, evict)
	if in.Trimmed || in.below() || in.belowFloor() {
		// NO EVICTION IS TAKEN from a node left behind there ([ReanchorInputs.goesOn]).
		mine = fmt.Sprintf("stop %s and re-run with the force flag", words.And(writers))
	} else if in.offLog() {
		mine = fmt.Sprintf("stop %s, evict %s (%s) on another node that counts and re-run or, if none is left, "+
			"re-run with the force flag", words.And(writers), it, evict)
	}
	return refuseReanchor("%s opened %s of %s while this node re-anchored it. Nothing was committed, and only one node's rows can go "+
		"on. For those of %s, stop this node, evict it there (`crewlet retention evict %s -confirm %s`) and "+
		"re-anchor the log there if it asks for that. For this node's, %s. Either gives up what only the other rows hold", words.And(writers), opened, in.Stream,
		words.Or(writers), d.NodeID, d.NodeID, mine)
}

// stillConfirmed reads the stream's instant again and refuses unless it is the
// one the operator confirmed. Called after the append: the confirmation was
// checked against an earlier reading, and a stream rebuilt in between took the
// record under a name the operator never saw, so the checkpoint keyed to the
// confirmed instant must not commit. An instant is never reissued, so the same
// one on both sides is the same stream throughout.
func stillConfirmed(ctx context.Context, stream ReanchorStream, in ReanchorInputs) error {
	live, err := stream.CreatedAt(ctx)
	if err != nil {
		return &Telling{Say: fmt.Sprintf("%s's creation instant couldn't be read "+
			"again after the generation record, so which stream it went to is "+
			"unknown and nothing was committed. Re-run the reanchor", in.Stream),
			Err: fmt.Errorf("%w: %w", ErrReanchorRefused, err)}
	}
	if IdentityOf(in.StreamCreatedAt, live, true) != StreamSame {
		return refuseReanchor("%s was created at %s when this reanchor read it and "+
			"at %s now. It was rebuilt again while the reanchor ran, and nothing "+
			"was committed; confirm the new instant and re-run",
			in.Stream, ConfirmationOf(in.StreamCreatedAt), ConfirmationOf(live))
	}
	return nil
}
