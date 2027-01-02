package engine

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// WHAT A BEAT ASKS A LOG, and no log costs another its turn: each has a chain of questions of its own, all
// of them at once within the beat's one term ([beatTerm]). One after another in a fixed order, a log that
// says how it stands and answers no read of a record used that term up, and with every answer a second late
// the logs at the end of the order were never asked, beat after beat.
//
// ONE CHAIN AND NO SHARES OF IT: a log's questions are the same reads of its records, so one that doesn't
// answer the first answers none of them.

// beatReading is what a beat read once for all of its logs, at at: the register, or why it is unread, and the
// floors.
type beatReading struct {
	at       time.Time
	register registerRows
	rowsErr  error
	floors   publishedFloors
}

// logBeat is what one beat made of one log.
type logBeat struct {
	// pos is the log's part of this node's row, and behind whether its rows owe work.
	pos    coord.DomainPosition
	behind bool

	// below is whether this node needs a join because of it.
	below bool

	// generations, holder, lost and truncation are why the beat couldn't tell which generation the fleet is on,
	// who holds a later one, whether the log lost the record these rows need next, and whether a peer's rows
	// hold what it lost.
	generations, holder, lost, truncation error

	// unanswered is that the log said nothing, or the beat ended before it had answered all: NOT that anything
	// about it is fine. What was found before stands.
	unanswered bool
}

// beatsOn is what this beat makes of each of held, in held's order, of which looks is what they said.
func (s *stateLog) beatsOn(ctx context.Context, held []*runningLog, looks []logLook, by beatReading) []logBeat {
	s.keepsRead(false)
	found := make([]logBeat, len(held))
	var all sync.WaitGroup
	for i, running := range held {
		all.Go(func() { found[i] = s.beatOn(ctx, running, looks[i], by) })
		// BESIDE THAT CHAIN: neither turns on the other, and this asks for each record that a node says it read.
		all.Go(func() {
			s.lookForLostEmail(ctx, running, by.register.judged(), looks[i].stats, errors.Join(by.rowsErr, looks[i].err))
		})
	}
	all.Wait()
	return found
}

// beatOn asks running's log all that a beat does, and hands its runner what comes out.
func (s *stateLog) beatOn(ctx context.Context, running *runningLog, look logLook, by beatReading) (of logBeat) {
	name, at, rows := running.domain.Name(), look.stance.At, by.register.judged()
	var refusedOver []string // the peers whose rows show a generation this node's was passed by
	of.unanswered, of.generations = look.err != nil, by.rowsErr
	if look.stance.Unread != nil {
		// NOTHING IS JUDGED BY A PLACE NOBODY KNOWS: the row names the log's beginning, which
		// keeps the trim from what these rows may lack ([statelog.Stance.Unread]). WORK IS OWED,
		// so the lag grows as over a frozen checkpoint: the last one read would say caught up.
		of.pos, of.behind = positionOf(running, look.stance), true
		of.below = running.runner.StaysUnplaced() // the join weighs what a snapshot may replace ([stateLog.rowsOf])
		return of
	}
	if by.rowsErr == nil {
		// The fleet's generation, for the one way a node falls out of step that
		// its own log cannot show: a peer re-anchored past it. An evicted peer's
		// is not the fleet's, so a decommissioned peer that re-anchored does not
		// send this node after a donor that no longer exists.
		fleet := s.fleetGenerationOf(ctx, running.domain, by.register, by.floors, running.log,
			func(context.Context, string) (jetstream.LogStats, error) { return look.stats, look.err }, at.Generation)
		if of.generations = fleet.err; fleet.err == nil {
			if of.below = passedByAReanchor(running.domain, at, true, fleet.newest); of.below {
				refusedOver = fleet.over
				s.keepShown(ctx, running, by.register, refusedOver)
			}
			of.holder = s.observePassed(ctx, running, at, of.below, fleet, look.err)
		}
	}
	of.pos = positionOf(running, look.stance)
	// The progress observation rides this loop, the one place that
	// looks every interval, keeping a health read pure ([progress]).
	// Behind is read from the broker's last sequence, not the consumer's
	// backlog: an idle node owes nothing, and a stall needs owed work.
	of.behind = backlogOf(look.stats, look.err, at.Seq, running.progress.owed())
	if look.err != nil {
		return of
	}
	stats := look.stats
	// How long behind, for the request path ([runningLog.lagNanos]).
	running.observeLag(stats.LastSeq, at.Seq)
	// Below: a record this node needs is gone, so it adopts as a boot
	// would. Asked as the join asks it, or the rejoin it requests adopts
	// nothing, on every retry. What a row that can't be read removed is
	// not known, which is not nothing ([statelog.Removed.Unstated]).
	gone, _ := by.floors.removed(name, stats.CreatedAt, stats.LastSeq)
	stood := logRows{at: at.Seq, consumed: look.stance.StoredAt, keyed: look.stance.KeyedTo, created: stats.CreatedAt}
	of.below = of.below || lacksRemoved(running.domain, stood, stats.FirstSeq, gone, by.at)
	// Whether it is even the same log: a stream rebuilt under a
	// running node restarts at generation 0 from 1, invisible to the
	// sequence terms once it passes this node's checkpoint. Its
	// creation instant goes to the runner, whose verdict reads and
	// writes refuse on (a zero-expectation write also hands one over
	// without waiting for this beat), with the end paired with `at`
	// read before this answer: the only order in which a checkpoint
	// past the end means another history rather than a record landing
	// between reads, what fence 0 refuses on.
	s.observeStream(ctx, name, running.runner, look.stance, stats)
	// Whether the log still holds, at the checkpoint, the record it
	// consumed there: the loop asks before applying past it; this
	// covers a node with nothing to apply (a restored log written
	// exactly to its checkpoint), a stopped one, and a broker
	// restored between the loop's moments. One direct read a beat.
	verifyErr := s.verifyCheckpoint(ctx, name, running.runner)
	// AFTER THAT, so that no beat takes this question back before the other stands.
	s.judgesReadAgain(ctx, running, look.stance)
	if !unansweredAtCheckpoint(ctx, verifyErr) && !running.unjudged.Load() {
		running.verified()
	}
	of.below = s.observeLacking(ctx, running, at, stats) || of.below
	// ON THE READING THE PASSED VERDICT WAS JUDGED FROM, both of these: whether the
	// log lost the record this node applies next, which a peer that applied it brings
	// by its snapshot (loggap.go), and whether a peer's rows hold records it lost,
	// which refuses this node's writes of it.
	if of.generations == nil {
		var lost bool
		lost, of.lost = s.observeGap(ctx, running, look.stance, stats, rows)
		of.below = of.below || lost
		var truncation *statelog.Truncation
		var over []string
		truncation, over, of.truncation = s.truncation(ctx, running, truncationReading{
			register: by.register, at: at, first: stats.FirstSeq, last: stats.LastSeq,
			standing: running.runner.Truncation(), looks: &running.looks,
		})
		if of.truncation == nil {
			s.keepShown(ctx, running, by.register, over)
			s.observeTruncation(ctx, name, running.runner, look.stance, truncation)
			s.dropShown(ctx, running, by.register, slices.Concat(refusedOver, over))
		}
	}
	// A recreation verdict the live instant contradicts
	// ([statelog.Runner.RecreationStale]): only a join re-keys it
	// and a reanchor refuses such rows, so a rejoin is asked for,
	// which finds every domain current and re-keys each runner.
	of.below = of.below || running.runner.RecreationStale(stats.CreatedAt)
	of.unanswered = ctx.Err() != nil
	return of
}

// observePassed hands running's runner the generation the fleet is on, passed being whether a peer re-anchored
// the log past the one at is of: the join's own predicate, so the rejoin this requests is one the join acts on.
// The runner is told first, which refuses reads and writes of the domain until the adoption lands. unheard is
// why the log said nothing, nil where it did.
//
// WHO HOLDS THE GENERATION a verdict names comes from the same reading: the remedy its refusals name moves
// (evicting the peer that opened it leaves nothing to adopt, [statelog.Runner.RecheckPassed]).
func (s *stateLog) observePassed(ctx context.Context, running *runningLog, at statelog.Position,
	passed bool, fleet fleetGeneration, unheard error) (holder error) {

	name := running.domain.Name()
	if passed && running.runner.ObserveFleetGeneration(fleet.newest) {
		log.WarnContext(ctx, "statelog_generation_passed",
			"domain", name, "stream", running.spec.Name,
			"generation", at.Generation, "fleet_generation", fleet.newest,
			"detail", "a peer re-anchored this log past the generation "+
				"this node's rows are at, so the log now continues from "+
				"that peer's rows; this node refuses reads and writes of "+
				"the domain and adopts a snapshot from a peer at the new "+
				"generation")
	}
	_, lifted, holder := running.runner.RecheckPassed(ctx, s.passedHolders(running, fleet, unheard))
	if lifted {
		log.InfoContext(ctx, "statelog_generation_not_passed",
			"node", s.nodeID, "domain", name, "stream", running.spec.Name, "generation", at.Generation,
			"detail", "no node's row stands past this node's generation of this log any more, "+
				"and the log holds no record that opened a later one: this node goes on "+
				"from its own rows")
	}
	return holder
}

// positionOf is where this node stands on running's log, as its row says it.
//
// The instant the rows are keyed to rides beside the generation, which alone cannot say which stream a sequence
// is on ([coord.DomainPosition.StreamCreatedAt]); the record the checkpoint stands on lets a peer tell a node on
// the log from one whose history the log lost ([coord.DomainPosition.CheckpointStoredAt]).
func positionOf(running *runningLog, stance statelog.Stance) coord.DomainPosition {
	if stance.Unread != nil {
		// NOT THE LIVE STREAM either, on which a 0 would be its beginning. What the node had read, and that the log diverged from its
		// rows, the beat adds: neither is taken back by its damage.
		return coord.DomainPosition{Unplaced: true}
	}
	pos := coord.DomainPosition{
		Seq: stance.At.Seq, Generation: stance.At.Generation, AppliedThrough: stance.At.Seq,
		StreamCreatedAt: stance.KeyedTo, CheckpointStoredAt: stance.StoredAt,
		OpenerSeq: stance.Opener.Seq, OpenerStoredAt: stance.Opener.StoredAt,
	}
	// AppliedThrough is lower when something is deferred; the two
	// numbers tell a lagging node from a stalled one (a position that
	// advances while nothing is applied is what a retained record
	// produces).
	if deferral, held := running.runner.Deferred(); held {
		pos.Deferred = 1
		if deferral.Position.Seq > 0 {
			pos.AppliedThrough = deferral.Position.Seq - 1
		}
	}
	return pos
}

// sayUnread says what a beat couldn't tell about running's log, and why. The runner hears it where that is
// about the generations, so that a node which can't find out says so once it lasts.
//
// THE LAST TWO NOT WHERE THE BEAT ENDED before the log had answered: [stateLog.sayUnanswered] has them.
func (s *stateLog) sayUnread(ctx context.Context, running *runningLog, of logBeat) {
	say := func(event string, err error, detail string) {
		log.WarnContext(ctx, event, "node", s.nodeID, "domain", running.domain.Name(), "error", err.Error(), "detail", detail)
	}
	if of.generations != nil {
		say("statelog_generations_unread", of.generations, "which generation the fleet is on for this log could "+
			"not be established this beat, so neither whether a peer "+
			"re-anchored past this node nor whether a peer's rows hold "+
			"records the log lost is judged; both verdicts stay where "+
			"they were until a beat can read them together")
		running.runner.PassedUnread()
	}
	if of.holder != nil {
		say("statelog_generation_holder_unread", of.holder, "whether the node that opened the generation this "+
			"node's rows were passed by is evicted, or still running, "+
			"could not be read, so the remedy its refusals name stays as "+
			"it was until a beat can")
		running.runner.PassedUnread()
	}
	// NOT WHILE AN ADOPTION HAS THE FILE CLOSED, which may be this one's.
	if of.lost != nil && !of.unanswered && !errors.Is(of.lost, store.ErrNoEstate) {
		say("statelog_records_lost_unread", of.lost, "this node's checkpoint stands still, and whether the "+
			"log still holds the record after it, or a peer applied it, "+
			"could not be read this beat; the next asks again")
	}
	if of.truncation != nil && !of.unanswered {
		say("statelog_truncation_unread", of.truncation, "whether a peer's rows hold records this log lost "+
			"could not be established this beat; the verdict stays "+
			"where it was until one can")
	}
}

// sayUnanswered says which logs a beat didn't get a full answer of, in one line and as that changes: as long as a
// log has no leader, or the broker is slow, it is the same list beat after beat.
func (s *stateLog) sayUnanswered(ctx context.Context, domains string) {
	if domains == s.unanswered {
		return
	}
	s.unanswered = domains
	if domains == "" {
		log.InfoContext(ctx, "statelog_heartbeat_answered", "node", s.nodeID,
			"detail", "every log answered all that a heartbeat asks")
		return
	}
	log.WarnContext(ctx, "statelog_heartbeat_unanswered", "node", s.nodeID, "domains", domains,
		"detail", "these logs didn't answer all that a heartbeat asks before it ended, so whether each still holds "+
			"the records this node applied, and those it needs next, isn't known. That is no finding: what was found "+
			"before stands, and every heartbeat asks all of them again. Written as the list changes")
}
