package statelog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/store"
)

// CONTRACT 1: A STREAM'S IDENTITY, and what a consumer must do when it moves.
//
// A stream deleted and remade restarts its sequences at 1 and is EMPTY: every
// position a node holds names a space that no longer exists, and a consumer
// reading it sees nothing and reports nothing. Only the creation instant
// detects it: a recreated stream's sequences are plausible, and an empty stream
// and an emptied one have one count. WHICH instant, not simply the broker's,
// is [StreamCreatedAt]'s to say ([CreatedAtKey]).
//
// One named contract, because every consumer of a durable stream has the
// hazard: [Runner] answers with a generation, a compacted changelog (no
// checkpoint, no generation) refuses the work; both need one comparison.

// StreamState is what a consumer has learned about a stream's identity.
type StreamState int

const (
	// StreamFirstSight is a stream this node has no record of. It is NOT a
	// recreation: a fresh node, a fresh company and a newly added consumer
	// all reach it, and refusing there would make a first boot an outage.
	StreamFirstSight StreamState = iota

	// StreamSame is the stream this node last saw.
	StreamSame

	// StreamRecreated is a DIFFERENT stream wearing the same name. Every
	// position below is meaningless and everything the old one held is
	// gone.
	StreamRecreated

	// StreamUnknown is a creation instant that could not be established: the
	// broker did not answer, or answered a zero instant. Read as same, a node
	// resumes against a stream it cannot identify; read as recreated, it
	// tears down a healthy node over a broker blip.
	StreamUnknown
)

// String renders the state for a log line.
func (s StreamState) String() string {
	switch s {
	case StreamFirstSight:
		return "first_sight"
	case StreamSame:
		return "same"
	case StreamRecreated:
		return "recreated"
	}
	return "unknown"
}

// CreatedAtKey is the stream METADATA key the create that made a stream stamps
// its creation instant under, the one [StreamCreatedAt] answers (ADR-0083).
//
// Not the broker's instant: a snapshot restore (`nats stream restore`, or a
// `crewlet backup` restore) gives back every record and consumer position but
// dates the stream to the RESTORE, so every restored log would read as
// recreated. A restore keeps the configuration, so the stamp rides there
// ([StampCreatedAt]); a restored stream is judged by where its log ends
// ([ErrAheadOfLog]) and its record at the checkpoint ([ErrLogDiverged]), and
// one the engine provisions after a loss is stamped anew. A stream an identity
// check reads must be stamped by its creator, or its restore is a recreation
// again; an operator copying a stamp onto another stream declares one history.
const CreatedAtKey = "crewlet.created_at"

// StampCreatedAt returns the metadata of a stream about to be created, with
// its creation instant at stamped under [CreatedAtKey].
//
// A NEW MAP: a stream specification is often a value several creates share.
func StampCreatedAt(metadata map[string]string, at time.Time) map[string]string {
	out := make(map[string]string, len(metadata)+1)
	maps.Copy(out, metadata)
	out[CreatedAtKey] = at.UTC().Format(time.RFC3339Nano)
	return out
}

// StreamCreatedAt is the creation instant a stream's identity is keyed to: the
// instant stamped into its configuration when it was created ([CreatedAtKey]),
// and the broker's own for a stream that carries none.
//
// THE ONE READING for every consumer that compares an instant (the applier and
// its log's reads, the memory changelog, the backup), held by
// TestOnlyStreamCreatedAtReadsAStreamsCreationInstant: two readings for one
// stream is one of them calling a restored stream recreated.
//
// A STAMP THAT DOES NOT PARSE IS AN ERROR, never the broker's instant instead:
// unknown is not same ([StreamUnknown]). It names the key and the value, since
// the remedy is the stream's configuration.
func StreamCreatedAt(info *jetstream.StreamInfo) (time.Time, error) {
	if info == nil {
		return time.Time{}, errors.New("statelog: the broker answered no stream " +
			"information to read a creation instant from")
	}
	stamp, stamped := info.Config.Metadata[CreatedAtKey]
	if !stamped {
		return info.Created.UTC(), nil
	}
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return time.Time{}, fmt.Errorf("statelog: stream %s carries %s %q, which is not "+
			"an RFC 3339 instant, so it cannot be told from a recreated stream — set it "+
			"to the instant the stream was created at, as the engine stamps it: %w",
			info.Config.Name, CreatedAtKey, stamp, err)
	}
	return at.UTC(), nil
}

// identityResolution is the precision at which two observations of one instant
// are the same observation.
//
// A MICROSECOND, what [store.EncodeTime] keeps, while the broker reports
// nanoseconds: compared exactly, every boot after the first reads a recreation.
const identityResolution = time.Microsecond

// AppliedInstant is the broker's instant for a record as every applier is
// handed it ([Record.StoredAt], [ApplyOptions.StoredAt]): the store's encoding
// of it, UTC at a microsecond, read back through the store's decode.
//
// ONE VALUE ON EVERY NODE AND EVERY PATH, which the broker's own is not: the
// client reports nanoseconds in the node's zone, a deferred record carries the
// deferred table's encoding, and a document encodes what it is handed, so two
// nodes would hold different bytes for one record, the difference
// [Domain.ClaimsIdentity] asserts there is none of. Exported for a harness
// that calls a domain's applier by hand, which must hand it this, as the loop
// does. The store's helpers, never a copy: the deferred table is written
// through them, and a second spelling would drift from it.
func AppliedInstant(t time.Time) time.Time { return store.DecodeTime(store.EncodeTime(t)) }

// IdentityOf compares a stream's current creation instant against the one this
// node recorded.
//
// A PURE FUNCTION, so every consumer reaches one verdict, testable without a
// broker.
func IdentityOf(recorded, current time.Time, known bool) StreamState {
	if current.IsZero() {
		return StreamUnknown
	}
	if !known || recorded.IsZero() {
		return StreamFirstSight
	}
	if current.Truncate(identityResolution).Equal(recorded.Truncate(identityResolution)) {
		return StreamSame
	}
	return StreamRecreated
}

// ErrStreamRecreated reports a stream that is not the one this node last saw.
//
// The caller's response is never a retry: what it derived from that stream is
// stale in a way no re-read repairs, so it refuses the work rather than serve
// an empty answer.
var ErrStreamRecreated = errors.New("statelog: the stream was recreated")

// foreignStream is a stream an applier's positions do not belong to: the
// instant of the one its rows were derived from, and the instant of the one the
// broker now serves under the same name.
type foreignStream struct {
	keyed, live time.Time

	// confirmed is whether a live reading found the two apart, rather than the
	// instant this runner was built or left with ([Runner.Halted]).
	confirmed bool
}

// err is the one sentence every refusal over a foreign stream carries — the
// applier's stop, a read's `wrong_stream` and a write's — so an operator reads
// the same two instants and the same remedy wherever they meet it.
//
// THE REMEDY IS THE OPERATOR'S, never a retry: a re-read reads the same
// mismatch, and following the rebuilt stream declares lost whatever the old
// one held that this node never applied, which no node may decide alone.
func (f foreignStream) err(domain, stream string) error {
	return fmt.Errorf("%w: %s's rows are keyed to the stream created at %s and "+
		"the broker's %s was created at %s, so every position this node holds — "+
		"its checkpoint, every arbitration anchor, every version — names a "+
		"sequence that stream counts differently, and neither a read nor a write "+
		"can be answered from them; an operator re-anchors it with `crewlet "+
		"retention reanchor -stream %s`",
		ErrStreamRecreated, domain, f.keyed.UTC().Format(time.RFC3339Nano),
		stream, f.live.UTC().Format(time.RFC3339Nano), stream)
}

// ErrAheadOfLog reports a checkpoint past the log's own last sequence: a
// position the log has never reached, and therefore a position in a history
// the log does not hold.
//
// ITS OWN SENTINEL BESIDE [ErrStreamRecreated], because the creation instant
// cannot show it: a broker restored from a copy older than this node's rows
// keeps its stream, instant and all, and only where the log ENDS differs. Both
// refuse `wrong_stream` with one remedy; the sentinel tells them apart.
var ErrAheadOfLog = errors.New("statelog: this node's checkpoint is past the log's end")

// ErrGenerationPassed reports a domain a peer has re-anchored while this node's
// rows stayed in the generation before: the fleet's history now continues from
// the re-anchored peer's rows, which this node's are not.
//
// ITS OWN SENTINEL BESIDE [ErrStreamRecreated] and [ErrAheadOfLog]: a node
// whose checkpoint was below a restored end sees neither, its log looks like
// its own history, and its rows miss everything the re-anchoring peer held
// past the copy. The history exists on that peer, so the node usually ADOPTS
// its snapshot on its own, through the ordinary join; the words name no peer
// because a generation only an evicted node opened has none to adopt, and one
// this node's failed reanchor opened is finished by running it again
// ([passedGeneration.err] names which).
var ErrGenerationPassed = errors.New("statelog: the log moved past this node's generation")

// ErrLogDiverged reports a log whose record at this node's checkpoint is not the
// record this node consumed there: the log continues a history these rows are
// not.
//
// ITS OWN SENTINEL BESIDE [ErrAheadOfLog], whose finding lasts only while the
// restored log ENDS below the checkpoint; once anything writes past it, what
// still separates the histories is the record at the checkpoint's sequence,
// which on one stream never changes ([Runner.VerifyCheckpoint]). A member not
// caught up answers that it has no record, never another one, so the finding
// is STICKY: nothing on the log brings these rows level, and applying past the
// checkpoint would put a second history on top of them.
var ErrLogDiverged = errors.New("statelog: the log's record at this node's checkpoint is not the one it consumed")

// ErrUncompared is that nobody held the rows against the log, since something else that it takes couldn't be read: this node's
// database, for a divergence found before, or the trim's row, for the record it removed there. THE LOG'S LEADER SAID NOTHING
// of the rows then, unlike where it answers that it can't read the record.
var ErrUncompared = errors.New("statelog: the rows weren't compared with the log, since something else that it takes couldn't be read")

// divergedLog is what established that a log diverged from an applier's rows:
// the checkpoint, the broker instant of the record the checkpoint names, and
// the instant of the record that shows it: the log's own at the same sequence, or a
// newer one below it ([writtenSince]). The consumed
// instant is never zero: a checkpoint that names no record is compared with
// nothing ([Runner.VerifyCheckpoint]).
//
// Where opener is set, the rows had not consumed the record at it: it is the generation
// record of the reanchor that placed their checkpoint ([Opener]).
type divergedLog struct {
	at             Position
	opener         bool
	consumed, held time.Time
}

// about reports whether d was found against the rows at checkpoint cp, by the record it
// is judged by. Any other is about rows a reanchor or an adoption replaced.
//
// OF ROWS KNOWN BY THE LAST RECORD THEY READ it is one found there or later: their checkpoint may have stood on a barrier
// past it, and what replaced the rows was opened, or stored, after what d was found by.
func (d divergedLog) about(cp Checkpoint) bool {
	cp = cp.Judged()
	if cp.LastRead {
		return !cp.StoredAt.IsZero() && (d.at.Generation > cp.At.Generation ||
			d.at.Generation == cp.At.Generation && d.at.Seq >= cp.At.Seq &&
				!d.consumed.Truncate(identityResolution).Before(cp.StoredAt.Truncate(identityResolution)))
	}
	return d.at == cp.At && !cp.StoredAt.IsZero() && SameRecord(d.consumed, cp.StoredAt)
}

// err is the one sentence every refusal over a diverged log carries — the
// applier's stop, a read's `wrong_stream` and a write's.
func (d divergedLog) err(stream string) error {
	if d.opener {
		return fmt.Errorf("%w: this node re-anchored %s at generation %d, the broker stored the "+
			"record of that at sequence %d at %s, and before this node's rows had read it the broker "+
			"was restored from a copy older than that. The log holds, or held until it was trimmed, at "+
			"or below %d, one stored at %s instead, so it continues a history these rows are not; "+
			"nothing past their checkpoint is applied, neither a read nor a write can be answered from "+
			"them, and an operator re-anchors them with `crewlet retention reanchor -stream %s` or "+
			"replaces them with a peer's",
			ErrLogDiverged, stream, d.at.Generation, d.at.Seq, d.consumed.UTC().Format(time.RFC3339Nano),
			d.at.Seq, d.held.UTC().Format(time.RFC3339Nano), stream)
	}
	// "AT OR BELOW", NEVER "PAST": a log written exactly to the checkpoint's
	// sequence holds nothing past it.
	return fmt.Errorf("%w: this node's checkpoint on %s is at sequence %d, on the "+
		"record the broker stored at %s, and the log holds, or held until it was "+
		"trimmed, at or below %d, one stored at %s that these rows never consumed — the "+
		"broker was restored from a copy older than they are and has been written since, "+
		"so the log continues a history they are not; nothing past the checkpoint is applied, neither a "+
		"read nor a write can be answered from these rows, and an operator "+
		"re-anchors them with `crewlet retention reanchor -stream %s` (the restored "+
		"case) or replaces them with a peer's",
		ErrLogDiverged, stream, d.at.Seq, d.consumed.UTC().Format(time.RFC3339Nano),
		d.at.Seq, d.held.UTC().Format(time.RFC3339Nano), stream)
}

// ErrLogTruncated reports a log that has lost records a PEER's rows hold: a
// node on the same stream, in the same generation and not evicted, stands past
// the log's end, says the log diverged from its rows, or has a checkpoint this node
// found another record at.
//
// A finding about the FLEET, not this node: its rows are the log's own
// history, so its reads are served, but its writes wait for the operator's
// choice. If the peer's rows are kept (a restored reanchor), a write from here
// applies nowhere after it was acknowledged. An eviction or a readmission is
// the exception ([Request.NodeGate]): evicting the peer is one of the choices.
var ErrLogTruncated = errors.New("statelog: the log lost records a peer's rows hold")

// Truncation is what established that the log lost records a peer's rows hold:
// the peer, its checkpoint, where the log ends, and whether the log holds another
// record there, by the peer's word or this node's look, rather than ending below it.
type Truncation struct {
	Peer     string
	Seq      uint64
	Last     uint64
	Diverged bool

	// Unplaced is that the peer can't say where its rows are ([coord.DomainPosition.Unplaced]): Seq is then how far it had read.
	Unplaced bool

	// Said is set where the peer's row can't be read now, and this rests on what it last said.
	Said PeerSaid

	// since is when the runner holding this verdict first held one
	// ([Runner.Rewound]).
	since time.Time
}

// err is the one sentence every refusal over a truncated log carries.
func (t Truncation) err(stream string) error {
	if t.Unplaced {
		return t.unplacedErr(stream)
	}
	what := fmt.Sprintf("stands at sequence %d of %s, which ends at %d", t.Seq, stream, t.Last)
	if t.Diverged {
		what = fmt.Sprintf("applied another record at %d than %s holds there, or held until it was trimmed", t.Seq, stream)
	}
	return fmt.Errorf("%w: peer %s %s%s — the broker was restored from a copy older "+
		"than that node's rows, which hold records the log lost; a write from here "+
		"would be applied nowhere if the operator keeps those rows (a restored "+
		"reanchor of that node), so this node refuses its writes of the log until "+
		"the operator decides — `crewlet retention reanchor -stream %s` on the "+
		"one node chosen for every such log, that peer's rows replaced with "+
		"another's, or its eviction (`crewlet retention evict`), which gives up what only its rows hold — and serves its reads, which are the log's own history",
		ErrLogTruncated, t.Peer, what, t.Said.goesBy(), stream)
}

// unplacedErr is err for a peer that can't say where its rows are. IT SENDS NOBODY THERE, as no reanchor goes on from such rows.
func (t Truncation) unplacedErr(stream string) error {
	what := fmt.Sprintf("had read %s up to %d, and the log ends at %d", stream, t.Seq, t.Last)
	if t.Diverged {
		what = fmt.Sprintf("had read another record at %d than %s holds there, or held until it was trimmed", t.Seq, stream)
	}
	return fmt.Errorf("%w: the database of peer %s can't say where its rows are, and that node %s%s — the broker was restored from a "+
		"copy older than what it had read, so its rows may hold records the log lost. This node refuses its writes of the log until "+
		"the operator decides — with %[2]s stopped, `crewlet retention reanchor -stream %[5]s` on the one node chosen for every such "+
		"log, never on that peer, or that peer's rows replaced with another's, or its eviction (`crewlet retention evict`), which gives up what only its rows hold — and "+
		"serves its reads, which are the log's own history", ErrLogTruncated, t.Peer, what, t.Said.goesBy(), stream)
}

// RowsPast asks log, which ends at last, which record it holds where a peer's rows at stand, whose row says itself whether
// the log diverged there: past is what the log lost of them, nil for no finding, and on whether it holds their very record.
// ONE RULE for whose rows a node refuses its writes over and for whom a reanchor names as holding them up.
//
// ONLY ANOTHER RECORD THERE IS A DIVERGENCE. The peer's own says that an end below it was a lagging member's. NONE there
// says nothing below the end: the record was trimmed, or the member asked has not caught up. Read as a divergence, a peer
// down for longer than the log keeps would stop every write.
func RowsPast(ctx context.Context, log LogReader, last uint64, at GivenUp, diverged bool) (past *Truncation, on bool, err error) {
	lost := &Truncation{Peer: at.Node, Seq: at.Seq, Last: last, Diverged: diverged}
	switch {
	case diverged:
		return lost, false, nil
	case at.Seq == 0:
		return nil, true, nil
	}
	_, _, stored, held, err := log.At(ctx, at.Seq)
	switch {
	case err != nil:
		return nil, false, fmt.Errorf("statelog: read the record at peer %s's checkpoint %d: %w", at.Node, at.Seq, err)
	case held && !at.StoredAt.IsZero() && !SameRecord(stored, at.StoredAt):
		lost.Diverged = true
		return lost, false, nil
	case held:
		return nil, true, nil
	case at.Seq > last:
		return lost, false, nil
	}
	return nil, false, nil
}

// HoldsRecord reports whether log holds, at seq, the record the broker stored at
// storedAt — a checkpoint's record, named by its sequence and its instant.
//
// FALSE for everything else: a sequence the log no longer holds or never
// reached, another record there, a zero instant. A caller weighs every false
// as history the log may have lost.
func HoldsRecord(ctx context.Context, log LogReader, seq uint64, storedAt time.Time) (bool, error) {
	if seq == 0 || storedAt.IsZero() {
		return false, nil
	}
	_, _, held, ok, err := log.At(ctx, seq)
	if err != nil {
		return false, fmt.Errorf("statelog: read the record at sequence %d: %w", seq, err)
	}
	return ok && SameRecord(held, storedAt), nil
}

// SameRecord reports whether two broker instants name one record at one
// sequence, at the resolution a checkpoint row keeps, for the reason
// [identityResolution] gives.
func SameRecord(a, b time.Time) bool {
	return a.Truncate(identityResolution).Equal(b.Truncate(identityResolution))
}

// passedGeneration is a verdict that the log moved past this applier's rows' generation: what was judged, and what this node's asks for a
// snapshot came to since. APART, since the second changes while the first is judged again, and says nothing of it
// ([Runner.RecheckPassed]).
type passedGeneration struct {
	passedJudged
	passedAsks
}

// passedJudged is what established it: the checkpoint the rows stand at, the generation the log is on, the node whose record showed it
// (empty where the positions register did), and who holds that generation — which is what decides the remedy.
type passedJudged struct {
	at     Position
	fleet  uint32
	writer string
	holder passedHolder

	// seq and stored name the record that showed it, zero where none did. While the log holds
	// that one it says who wrote in the generation, whether or not a restore took the record
	// that opened it ([Runner.RecheckPassed]).
	seq    uint64
	stored time.Time

	// said is the peer whose row shows it and can't be read now, zero where that isn't so.
	said PeerSaid

	// vanished is a writer that opened the generation and is gone, with nobody in
	// the register standing at it, so this node never asks ([Runner.RecheckPassed]).
	vanished bool
}

// passedAsks is what this node's asks for a snapshot came to.
type passedAsks struct {
	// waits is why this node's last ask for a snapshot brings none until somebody
	// acts, and empty while one can still come ([Runner.SnapshotAsked]).
	waits StopCause

	// coming is since when every ask that was answered was told a snapshot is coming, and
	// zero where the last one was not ([Runner.SnapshotComing]).
	coming time.Time

	// kept is what [StopUndecided] waits over, as an operator reads it
	// ([Runner.SnapshotKeptOut]), and besides what follows it ([BesidesSaid]). Said
	// already, so two verdicts stay comparable.
	kept, besides string

	// noRows is whether, over those, this node's own rows can't be chosen ([KeepsNoRows]).
	noRows bool

	// unasked and unread are this node's failures to find out whether a snapshot is
	// coming: asks of the fleet that ended before anybody answered
	// ([Runner.SnapshotUnasked]), and heartbeats that could not read who holds the
	// generation ([Runner.PassedUnread]), without which no ask is made.
	unasked, unread failures
}

// failures is how often in a row something failed, and since when.
type failures struct {
	count int
	since time.Time
}

// another is f after one more failure, at.
func (f failures) another(at time.Time) failures {
	if f.count == 0 {
		f.since = at
	}
	f.count++
	return f
}

// lasting is whether f is worth somebody's attention at now. MORE THAN ONE, since
// asks can be minutes apart and one that failed says nothing of the next; AND FOR
// LONGER THAN [StallGrace], since heartbeats are seconds apart and a broker that
// restarts fails several.
func (f failures) lasting(now time.Time) bool {
	return f.count > 1 && now.Sub(f.since) > StallGrace
}

// SnapshotAwaited is how long peers may answer that a snapshot is coming, and offer none,
// before somebody is told ([StopNotOffered]). A JUDGEMENT, not derived: nothing bounds how
// long a peer may take to copy its estate. It rests on this node asking every five minutes
// at the widest, so an hour is about a dozen answers in a row without an offer. Too short
// for a very large estate costs an alarm that says to wait.
const SnapshotAwaited = time.Hour

// waitsOver is what a node a peer re-anchored past waits for somebody over, and
// empty while nobody has to act at now.
//
// WHAT THIS NODE LAST LEARNED STANDS until it learns otherwise, so a failure to
// find out speaks only where nothing else does.
func (p passedGeneration) waitsOver(now time.Time) StopCause {
	switch {
	case p.vanished:
		return StopNoDonor
	case p.waits == "" && (p.unasked.lasting(now) || p.unread.lasting(now)):
		return StopNotAsked
	case p.waits == "" && !p.coming.IsZero() && now.Sub(p.coming) > SnapshotAwaited:
		return StopNotOffered
	}
	return p.waits
}

// passedHolder is who holds the generation a log moved to past this node's
// rows, as far as this node can tell: the fact the remedy turns on.
type passedHolder int

const (
	// passedByPeer: a live peer holds the generation, or nothing yet says
	// none does. This node adopts its snapshot on its own.
	passedByPeer passedHolder = iota

	// passedByEvicted: only evicted nodes ever held it, so there is no
	// snapshot to adopt; the remedy is this node's own reanchor, which voids
	// that generation.
	passedByEvicted

	// passedByOwnAttempt: the record opening it is this node's own, from a
	// reanchor that did not complete; running it again completes it.
	passedByOwnAttempt
)

// err is the one sentence every refusal over a passed generation carries — the
// applier's stop, a read's `wrong_stream` and a write's. THE REMEDY FOLLOWS
// [passedHolder]: promising adoption where no peer holds the generation leaves
// a node waiting for ever on a repair that cannot come. rebuilt is a log built again
// under these rows as well.
func (p passedGeneration) err(domain, stream string, rebuilt bool) error {
	lead := fmt.Sprintf("%s's rows are at generation %d of %s", domain, p.at.Generation, stream)
	who := "a peer"
	if p.writer != "" {
		who = "peer " + p.writer
	}
	switch p.holder {
	case passedByOwnAttempt:
		return fmt.Errorf("%w: %s and the log carries this node's own record opening "+
			"generation %d, appended by a reanchor of it that did not complete or before "+
			"this node's database was replaced — the "+
			"log continues in that generation while these rows' checkpoint is still in "+
			"the one before, so neither a read nor a write can be answered from them "+
			"until an operator re-runs the reanchor (`crewlet retention reanchor "+
			"-stream %s`), which completes it from that record or says what these rows lack",
			ErrGenerationPassed, lead, p.fleet, stream)
	case passedByEvicted:
		return fmt.Errorf("%w: %s and the log continues in generation %d, which %s "+
			"opened and only nodes the fleet has evicted hold — there is no snapshot "+
			"at that generation to adopt, so neither a read nor a write can be answered "+
			"from these rows until an operator re-anchors this stream on this node (`crewlet "+
			"retention reanchor -stream %s`), which goes on in that generation where these "+
			"rows hold all it was opened over, and past it from their own checkpoint otherwise",
			ErrGenerationPassed, lead, p.fleet, who, stream)
	}
	if p.said.Peer != "" {
		who = "peer " + p.said.Peer
	}
	adopts := fmt.Errorf("%w: %s and %s has re-anchored it to generation %d%s, so the "+
		"history the log now continues is that peer's rows rather than these — "+
		"neither a read nor a write can be answered from them, and nothing on the log "+
		"can bring them level; this node adopts a snapshot from a peer at generation "+
		"%d, which it asks the fleet for on its own. %s",
		ErrGenerationPassed, lead, who, p.fleet, p.said.goesBy(), p.fleet, asksReanchor(stream))
	if rebuilt {
		// BOTH ARE WRAPPED: this node's expectations are sequences on another
		// stream, so the one write it still makes takes them off the live log
		// ([Publisher.gateRebuilt]).
		return fmt.Errorf("%w (%w)", adopts, ErrStreamRecreated)
	}
	return adopts
}

// finding is which verdict on an applier's history speaks for its rows.
type finding int

const (
	foundNothing finding = iota
	foundRecreated
	foundPassed
	foundDiverged
	foundLostRead
)

// findingOf is the verdict that speaks where several hold: ONE ORDER for the
// refusals ([Runner.StreamIdentity]) and the alarm ([Runner.Halted]), or one
// asks for what the other says to leave alone.
//
// A live peer's generation before every other: its snapshot answers them all,
// while the reanchor a recreation asks for is refused here ([PermitReanchor]).
// Otherwise the recreation, which that reanchor ends whoever opened a generation.
//
// What this node had read and lost speaks last: it asks about a log whose rows are its own.
func findingOf(foreign *foreignStream, passed *passedGeneration, diverged *divergedLog, lost *LostRead,
	ahead *aheadOfLog) finding {

	switch {
	case passed != nil && passed.holder == passedByPeer:
		return foundPassed
	case foreign != nil:
		return foundRecreated
	case passed != nil:
		return foundPassed
	case diverged != nil:
		return foundDiverged
	case lost != nil && ahead == nil: // rows past the log's end are re-anchored, which asks about both
		return foundLostRead
	}
	return foundNothing
}

// pastEnd reports a checkpoint past a log's last sequence — [Health.AheadOfLog],
// the zero fence's own reading and [Runner.ObserveEnd] ask it in one spelling.
//
// ONE PREDICATE, so the read path, the write path and their verdict cannot
// drift on the boundary. A checkpoint EQUAL to the end is not past it: it is
// every caught-up node.
func pastEnd(checkpoint, last uint64) bool { return checkpoint > last }

// aheadOfLog is one reading that found an applier's checkpoint past its log's
// end: the checkpoint the reading was paired with, and the end it reported.
type aheadOfLog struct {
	at   Position
	last uint64

	// opener is the sequence of the generation record above at that the rows follow the
	// log to ([Opener]), zero for none.
	opener uint64

	// since is when an applier's verdict of it began ([Runner.Rewound]), zero
	// on a fence's own reading.
	since time.Time
}

// reach is how far on the log the rows stand, the record they follow it to included.
func (a aheadOfLog) reach() uint64 { return max(a.at.Seq, a.opener) }

// err is the one sentence every refusal over a checkpoint past the log's end
// carries, a write's at fence 0 and at the zero fence alike. It names why no
// write can be answered: the log's next append lands at a sequence this node's
// applier has passed, a record it never applies nor resolves (an arbitrated
// write would read as a ledger contract violation, an additive one as
// applied), yet one on the log for every other node. The remedy is the
// operator's ([foreignStream.err]).
func (a aheadOfLog) err(stream string) error {
	if a.opener > a.at.Seq && !pastEnd(a.at.Seq, a.last) {
		return fmt.Errorf("%w: this node re-anchored %s at generation %d, which it recorded at sequence %d, "+
			"and the log ends at %d. The broker was restored from a copy older than that before this "+
			"node's rows had read the record, so the next one in its place is another history's; neither "+
			"a read nor a write can be answered from these rows, and an operator re-anchors them with "+
			"`crewlet retention reanchor -stream %s`", ErrAheadOfLog, stream, a.at.Generation, a.opener,
			a.last, stream)
	}
	return fmt.Errorf("%w: this node's checkpoint on %s is at sequence %d and the "+
		"log ends at %d, so its rows hold records at sequences the log has never "+
		"issued — the stream was rebuilt under it, or the broker was restored from "+
		"a copy older than those rows, which keeps the stream's creation instant — "+
		"and whatever the log appends next lands at a sequence this node has "+
		"already passed and will never apply; neither a read nor a write can be "+
		"answered from these rows, and an operator re-anchors them with `crewlet "+
		"retention reanchor -stream %s`",
		ErrAheadOfLog, stream, a.at.Seq, a.last, stream)
}

// RecordedIdentity reads the creation instant this node last recorded for a
// stream, from its OWN estate.
//
// A per-node observation: two nodes may have seen a stream at different
// moments, and a donated snapshot must not carry the donor's answer. Not the
// replicated checkpoint table either: the backup manifest and adoption read
// its every row as a DOMAIN, and a recipient refuses an artefact naming a
// domain it does not register.
func RecordedIdentity(ctx context.Context, db *store.DB, stream string) (
	time.Time, bool, error) {

	var created int64
	err := db.Read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx,
			`SELECT created_at FROM stream_identity WHERE stream = ?`,
			stream).Scan(&created)
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return time.Time{}, false, nil
	case err != nil:
		return time.Time{}, false, fmt.Errorf(
			"statelog: read %s's recorded identity: %w", stream, err)
	}
	return store.DecodeTime(created), true, nil
}

// RecordIdentity writes what this node has seen.
//
// LAST WRITER WINS: it records the operator's decision (a reanchor) to follow
// a recreated stream, so the next boot reads it as the same stream.
func RecordIdentity(ctx context.Context, db *store.DB, stream string,
	created, now time.Time) error {

	if created.IsZero() {
		return nil
	}
	return db.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO stream_identity (stream, created_at, seen_at)
			VALUES (?, ?, ?)
			ON CONFLICT (stream) DO UPDATE SET
				created_at = excluded.created_at, seen_at = excluded.seen_at`,
			stream, store.EncodeTime(created), store.EncodeTime(now))
		if err != nil {
			return fmt.Errorf("statelog: record %s's identity: %w", stream, err)
		}
		return nil
	})
}
