package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/statelog"
)

// REANCHORING: the one recovery for a recreated stream, whose sequences restart
// at 1, so every position held on it names a vanished number space. The rows
// are the record of truth and the stream a replay window: the rows survive, and
// a new GENERATION makes an old position comparably stale (a lower anchor forms
// `expect = 0`, a lower client cursor is refused by name). ONE DOMAIN, the one
// named, and NO RESTART: only its loop halts and restarts, and every other
// domain stays put ([statelog.Reanchor]). Old-stream records never applied here
// are not recovered. The case sets where the log is followed FROM
// ([statelog.ReanchorCase] says where, and why).

// ReanchorRequest is what an operator asked for.
type ReanchorRequest struct {
	// Stream is which log was recreated, and Confirm its creation instant as
	// the operator read it: proof they looked at what they re-anchor.
	Stream  string
	Confirm string

	// Force overrides the most-caught-up rule, for a fleet whose register
	// cannot say which node that is. It never overrides a peer that already
	// re-anchored the stream: its rows are the fleet's history in that
	// generation, and a second reanchor diverges silently
	// ([statelog.PermitReanchor]).
	Force bool

	// Discard accepts that a restored log's records this node's rows do not
	// hold — written after the restore — are applied on no node
	// ([statelog.ReanchorGuard.Discard]).
	Discard bool

	// By is who ran it: the author, the kind of party and the credential. The
	// generation record is published as them, all three
	// ([statelog.ReanchorDeps.By]), so every node's audit row names the
	// operator, not this node, and the credential they really acted through.
	By iam.Actor
}

// Reanchor runs one domain's generation transition, through the domain's own
// record ([registration.Generation]).
//
// It refuses, naming the peer, while a live peer has already re-anchored: its
// rows are the fleet's history in that generation, and a second opening of the
// number over another prefix is irreconcilable, so this node adopts its
// snapshot. An EVICTED peer's generation is abandoned and the transition opens
// the next ([statelog.ReanchorAbandoned]). The apply loop, the checkpoint's
// only other writer, is halted first, or a batch it commits afterwards writes
// the old generation back; it restarts on success (re-keyed), else only if it
// was running, so a mistyped confirmation leaves a healthy domain its applier.
func (e *Engine) Reanchor(ctx context.Context, req ReanchorRequest) (done Reanchored, err error) {
	if req.By.Name == "" {
		return Reanchored{}, refused("a reanchor names who ran it: " +
			"it's the one gesture that declares a log's history unreachable, and " +
			"every node's audit row records who did")
	}
	running, err := e.runningStream(req.Stream)
	if err != nil {
		return Reanchored{}, err
	}
	c := e.core.Load()
	s := c.log
	record, err := generationEncoder(running.domain)
	if err != nil {
		return Reanchored{}, err
	}
	name := running.domain.Name()
	stream := reanchorStreamOf(running)

	// ONE RECOVERY AT A TIME, with a runtime adoption: that replaces the
	// replicated file whole, and this writes a checkpoint in it.
	s.recovering.Lock()
	defer s.recovering.Unlock()
	if err = s.reanchorable(ctx, running); err != nil {
		return Reanchored{}, err
	}
	if err = running.unheld(); err != nil {
		return Reanchored{}, err
	}

	wasRunning := s.haltApplier(name)
	completed := false
	defer func() {
		switch {
		case completed:
			// The transition already moved the consumer to the
			// checkpoint it committed, before committing it.
			s.launchApplier(name)
		case wasRunning:
			// A TEARDOWN, so it outlives a caller that has gone: the
			// loop it restores is the one this call ended.
			s.resumeApplier(context.WithoutCancel(ctx), name)
		}
	}()

	in, err := e.reanchorInputs(ctx, running)
	if err != nil {
		return Reanchored{}, err
	}
	if in.ClaimsIdentity {
		if in.Elsewhere, err = e.reanchoredElsewhere(ctx, running); err != nil {
			return Reanchored{}, err
		}
		if err = e.replacedElsewhere(ctx, running, &in, time.Time{}); err != nil {
			return Reanchored{}, err
		}
		e.runningPast(ctx, &in)
		if in.RunningUnread != nil && req.Force {
			log.WarnContext(ctx, "retention_reanchor_forced_unjudged", "stream", req.Stream, "nodes", in.Passes(),
				"by", req.By.Name, "operator", req.By.OperatorID, "error", in.RunningUnread.Error(),
				"detail", "which nodes are live or away could not be read, so nothing established that those "+
					"this reanchor may go past are gone; the operator forced it")
		}
	}
	var beforeLoss func(context.Context) error
	if name == (emaildomain.Domain{}).Name() {
		beforeLoss = func(ctx context.Context) error {
			var failed error
			done.EmailStopped, done.EmailStoppedAlready, failed = e.stopReanchoredEmail(ctx, running)
			return failed
		}
	}
	done.ReanchorPlan, err = statelog.Reanchor(ctx, statelog.ReanchorDeps{
		Domain:   running.domain,
		Spec:     running.spec,
		Stream:   stream,
		Record:   record,
		Consumer: running.consumer,
		Runner:   running.runner,
		Evicted:  running.evicted,
		DB:       s.estate(),

		BeforeLoss: beforeLoss,

		PeerGone:  running.gonePeer(s),
		Evictions: running.evictionsOf(s),
		Readers:   func(ctx context.Context) (statelog.LogReaders, error) { return e.readersOf(ctx, running) },
		// The operator in the three columns every write carries, in the
		// actor vocabulary every domain's generation record reads.
		By: req.By.Name, ByKind: req.By.Kind, OperatorID: req.By.OperatorID,
		NodeID: c.nodeID,
		// This broker's bring-up budget for the steps after the append: the
		// consumer's rebuild is a delete and a create, a raft round trip
		// each when clustered ([statelog.ReanchorCompletionBudget]).
		CompletionBudget: s.clustered.SequenceBudget(),
		Now:              time.Now,
	}, in, statelog.ReanchorGuard{Confirm: req.Confirm, Force: req.Force, Discard: req.Discard})
	if err != nil {
		return done, err
	}
	defer func() {
		if err == nil {
			done.StillEvicted = s.stillEvicted(ctx)
		}
	}()
	if done.Case == statelog.ReanchorServed {
		// NOTHING MOVED, so its applier goes on as it stood, and it serves from here on.
		if err = s.takesReadBack(ctx, running, done.ReadBefore); err != nil {
			done.ReanchorPlan = statelog.ReanchorPlan{}
			return done, err
		}
		s.publishPositions(ctx)
		s.nudgeSnapshot()
		return done, nil
	}
	completed = true
	// THE FLEET IS TOLD AT ONCE: every peer left in the old generation adopts
	// a snapshot from the new one ([passedByAReanchor]), learning of it from
	// this node's position row. Waiting for the heartbeat leaves them serving
	// the old generation up to ten seconds; waiting for the snapshot interval
	// leaves them nothing to adopt for up to a day.
	if err = s.decidedRead(ctx, req.Stream); err != nil {
		// The re-anchor stands. The node asks once more after a restart, and running it again answers that.
		log.WarnContext(ctx, "statelog_read_to_unwritten", "node", s.nodeID, "stream", req.Stream, "error", err.Error())
	}
	s.forgetSkip()
	s.publishPositions(ctx)
	s.nudgeSnapshot()
	// A reanchor of the usage log owes every day again: a day this node published
	// into what the log lost may be in no peer's rows. Other nodes republish on
	// the row above; this node's publisher is woken by the relaunched applier's
	// first drain ([stateLog.onDrained], internal/usage's republish.go).
	// No log line here: [statelog.Reanchor] writes `statelog_reanchored`, and a
	// second one would make one transition read as two.
	return done, nil
}

// runningPast fills in which of the peers in would go past still run or come back, and whether who wrote what
// a restored log holds beyond these rows does, as an eviction of each is judged ([Engine.nodeSeen]), within
// its budget: the applier is halted meanwhile.
func (e *Engine) runningPast(ctx context.Context, in *statelog.ReanchorInputs) {
	if e.backends == nil {
		return
	}
	judge, cancel := context.WithTimeout(ctx, GateJudgeBudget)
	defer cancel()
	for _, node := range in.Passes() {
		seen, err := e.nodeSeen(judge, node)
		if err != nil {
			in.RunningUnread = err
			return
		}
		if seen.There() {
			in.Running = append(in.Running, statelog.SeenPeer{Node: node, NodeSeen: seen})
		}
	}
	if in.Unheld != nil && in.Unheld.Writer != in.Node {
		// ONLY FOR THE QUESTION'S WORDS: unread, it says nothing of it.
		if seen, err := e.nodeSeen(judge, in.Unheld.Writer); err == nil && seen.Live {
			in.Writing = &statelog.SeenPeer{Node: in.Unheld.Writer, NodeSeen: seen}
		}
	}
}

// generationEncoder is the domain's own record of a reanchor, or its
// declaration that it keeps none.
//
// Read off the register, like [barrierEncoder]: a record's shape is the
// domain's, and [checkRegister] refuses at boot an entry that states none, so a
// domain that could never be re-anchored is refused by name, not found
// mid-incident. The error arm is for a domain the register does not hold.
func generationEncoder(domain statelog.Domain) (statelog.GenerationEncoder, error) {
	entry, found := registrationFor(domain.Name())
	if !found || entry.Generation == nil {
		return nil, fmt.Errorf("engine: domain %q is registered and has no "+
			"generation record, so a recreated log of it could never be re-anchored",
			domain.Name())
	}
	return entry.Generation, nil
}

// reanchorStream is a domain log as [statelog.Reanchor] needs it: an append
// that SIGNS, reads that OPEN what they read, the per-subject probe the log
// already has, and its creation instant read LIVE from the broker.
//
// Both halves of the frame (ADR-0031), because the transition does both: the
// generation record is the one record no write authority publishes, so an
// unsigned append would open a generation every applier drops as tampered; and
// it reads back what it appended, and a restored tail, through the embedded
// [statelog.VerifiedLog], since the raw log answers the signature and every
// decode would fail.
type reanchorStream struct {
	statelog.VerifiedLog
	log    *jetstream.DomainLog
	signer *recordseal.Signer
}

// reanchorStreamOf is running's log as a reanchor writes and reads it, under
// this domain's own signer and verifier.
func reanchorStreamOf(running *runningLog) reanchorStream {
	return reanchorStream{
		VerifiedLog: statelog.VerifiedLog{Log: running.log, Verifier: running.verifier},
		log:         running.log, signer: running.signer,
	}
}

func (r reanchorStream) AppendAfter(ctx context.Context, subject, msgID string, end uint64, body []byte) (uint64, bool, error) {
	return r.log.AppendAfter(ctx, subject, msgID, end, r.signer.Seal(body))
}

func (r reanchorStream) LastSeq(ctx context.Context, subject string) (uint64, bool, error) {
	return r.log.LastSeq(ctx, subject)
}

func (r reanchorStream) Next(ctx context.Context, filter string, from uint64) (uint64, bool, error) {
	return r.log.Next(ctx, filter, from)
}

func (r reanchorStream) Span(ctx context.Context) (created time.Time, first, last uint64, err error) {
	return r.log.Span(ctx)
}

func (r reanchorStream) CreatedAt(ctx context.Context) (time.Time, error) {
	stats, err := r.log.Stats(ctx)
	if err != nil {
		return time.Time{}, err
	}
	return stats.CreatedAt.UTC(), nil
}

// reanchorInputs reads the facts the permission check is decided from, here
// rather than in the arithmetic, so every refusal is reachable in a table test.
//
// The stream is read LIVE, once: its instant and both ends decide the case and
// key and position the checkpoint, which a boot-time sample would key to a
// stream rebuilt since. Unreadable, it is an error, never a zero (a zero first
// sequence claims a stream nobody looked at). Everything else fails into a fact
// the check weighs and names (an unreadable register leaves RegisterReadable
// false, refused unless forced). EVICTED peers count for neither fleet rule
// ([stateLog.evictedOn]); what they opened is [statelog.ReanchorInputs.Abandoned],
// read off the log too, since a node that died before its position row opened
// a generation no row names.
func (e *Engine) reanchorInputs(ctx context.Context, running *runningLog) (statelog.ReanchorInputs, error) {
	in, err := e.reanchorFacts(ctx, running, time.Time{})
	if err == nil {
		err = e.restoredTail(ctx, running, &in)
	}
	return in, err
}

// errTimeUp ends a status whose caller won't wait for a whole walk over the log
// ([Engine.ReanchorStatusWithin]).
var errTimeUp = errors.New("engine: the time was up before the log was read")

// walkUntil runs walk, whose time goes with a log's length, until by, zero for as long as it
// takes: [errTimeUp] where that was too short.
func walkUntil(ctx context.Context, by time.Time, walk func(context.Context) error) error {
	if by.IsZero() {
		return walk(ctx)
	}
	reading, cancel := context.WithDeadline(ctx, by)
	defer cancel()
	// A TIME ALREADY UP BEGINS NO WALK: a read can still answer on a context that is done, and what is
	// known would then hang on which came first.
	if reading.Err() != nil && ctx.Err() == nil {
		return errTimeUp
	}
	err := walk(reading)
	if err != nil && reading.Err() != nil && ctx.Err() == nil {
		return errTimeUp
	}
	return err
}

// reanchorFacts is [Engine.reanchorInputs] without what the reanchor would lose
// ([Engine.restoredTail]). It walks the log where that may have gone on without these rows, until
// by ([walkUntil]): on [errTimeUp] the answer holds the log and the rows, and no case is known.
func (e *Engine) reanchorFacts(ctx context.Context, running *runningLog, by time.Time) (statelog.ReanchorInputs, error) {
	stream := running.spec.Name
	stats, err := running.log.Stats(ctx)
	if err != nil {
		return statelog.ReanchorInputs{}, reanchorUnread(err, "%s couldn't be read, "+
			"so neither its creation instant nor its first sequence (what the "+
			"checkpoint would be keyed to and positioned at) is known", stream)
	}
	// THE CHECKPOINT ROW, not the runner's memory of it: the generation the
	// transition derives from and the instant the rows are keyed to are the
	// durable ones, and the loop that would move them is halted.
	checkpoint, err := e.core.Load().log.placeToReanchor(ctx, running)
	if err != nil {
		return statelog.ReanchorInputs{}, err
	}
	in := streamFacts(stream, stats, checkpoint.At, checkpoint.KeyedTo)
	// AND WHETHER THE LOG STILL HOLDS THE RECORD THE ROW NAMES, read now: the
	// case is decided from the log as the operator asks, and a restored log
	// written past this node's rows is the restored case before any
	// verification runs. Unreadable refuses, as the stream does. A rebuilt
	// stream differs at every sequence too, but [statelog.ReanchorInputs.Case]
	// decides that case by the instant first.
	s := e.core.Load().log
	trim := s.trimWord(running.domain)
	_, in.Diverged, err = statelog.CheckpointDiverged(ctx, running.log, checkpoint, trim)
	if err != nil {
		return statelog.ReanchorInputs{}, reanchorUnread(err, "whether %s still "+
			"holds the record at this node's checkpoint couldn't be read, and it "+
			"decides whether this is the restored case", stream)
	}
	// OR THE RUNNER'S VERDICT (found earlier, or recalled from the node estate
	// after a restart): the one statement surviving the log losing the
	// checkpoint's record, without which a node every read and write refuses
	// would have nothing to re-anchor.
	onLog := !in.Diverged
	in.Diverged = in.Diverged || running.runner.Diverged()
	if in.Opener = checkpoint.Opener.Seq; in.Opener > 0 {
		// THE RECORD THE ROWS STAND ON, by itself, now that the log is judged by the one
		// above it: whether they can go on from there ([statelog.RepeatOf]).
		stands := checkpoint
		stands.Opener = statelog.Opener{}
		_, another, standsErr := statelog.CheckpointDiverged(ctx, running.log, stands, trim)
		if standsErr != nil {
			return statelog.ReanchorInputs{}, reanchorUnread(standsErr, "whether %s still holds the record "+
				"this node's rows stand on couldn't be read, and it decides whether they can go on from "+
				"there", stream)
		}
		onLog = !another
		var with []statelog.Opener
		earlier, lostErr := statelog.EarlierOpeners(ctx, s.estate().Reader(), checkpoint)
		if lostErr == nil {
			with, lostErr = statelog.LostWith(ctx, running.log, checkpoint, earlier, stats.LastSeq, trim)
		}
		if lostErr != nil {
			return statelog.ReanchorInputs{}, reanchorUnread(lostErr, "which of this node's earlier "+
				"reanchors %s still holds couldn't be read, and it decides what this one makes void", stream)
		}
		in.Repeats = statelog.RepeatOf(checkpoint, with, statelog.LogEnds{First: stats.FirstSeq, Last: stats.LastSeq}, another)
	}
	in.ClaimsIdentity = running.domain.ClaimsIdentity()
	if !in.ClaimsIdentity {
		// NO FLEET GUARD APPLIES, and no generation is anybody's but this
		// node's own: every node re-anchors its own copy of such a log.
		which, _, _ := in.Case()
		switch {
		case which == statelog.ReanchorRecreated && !in.KeyedTo.IsZero():
			gone, floorErr := s.removedOf(running.domain)(ctx, stats.CreatedAt, stats.LastSeq)
			if floorErr == nil && !gone.Told() {
				floorErr = statelog.ErrRemovedUnstated
			}
			if stats.FirstSeq > 1 {
				in.LacksUnread = floorErr
			}
			in.Lacks = in.LacksUnread == nil && lacksRemoved(running.domain, rowsOn(checkpoint, stats),
				stats.FirstSeq, gone, time.Now())
			in.RemovedAt = gone.NewestAt
			in.LacksSince = stats.CreatedAt
		case which == statelog.ReanchorRestored:
			from, fromErr := s.restoredFrom(ctx, running, checkpoint, stats.CreatedAt)
			if from.start == 0 {
				return statelog.ReanchorInputs{}, reanchorUnread(fromErr, "the first record of %s "+
					"written after the restore couldn't be read, and this node's rows go on "+
					"from there", stream)
			}
			in.Start, in.LacksSince = from.start, checkpoint.NewestAt
			in.Lacks, in.LacksUnread, in.RemovedAt = from.lacks && fromErr == nil, fromErr, from.removedAt
		}
		return in, nil
	}
	domain := running.domain.Name()
	c := e.core.Load()
	self := c.nodeID
	in.Node = self

	// UNREADABLE IS NOT "no peers": that outage is when re-anchoring is most
	// tempting and least justified, so RegisterReadable stays false and the
	// permission refuses on it; the read's error goes no further.
	//
	// ONE NODE'S ROW THAT CAN'T BE READ HIDES THAT NODE ALONE: the others count as ever, or the force flag would
	// give up what they hold without a word. ITS NODE COUNTS BY WHAT IT LAST SAID, as a heartbeat judges it, or a log
	// refused over that would have nothing to re-anchor. It may have read more since, which the force flag accepts.
	register, readErr := c.log.registerNow(ctx)
	in.UnreadRows = register.hidden(self)
	rows := register.judged()
	// A FLOOR SHOWS A GENERATION WHOSE RECORD THE TRIM REMOVED, so one that can't be read
	// leaves open whether the next number is free.
	floors := readFloorsOf(ctx, c.log.fleet, registeredNames())
	floor, published, floorErr := floors.row(domain)
	in.FloorUnread = floorErr
	if floorErr == nil && published {
		in.Trim = trimOf(floor, stats, self)
	}
	err = walkUntil(ctx, by, func(ctx context.Context) (walkErr error) {
		in.Reanchors, walkErr = statelog.JudgeReanchors(ctx, running.domain, running.spec, c.log.estate().Reader(),
			running.standing(), in)
		return walkErr
	})
	if errors.Is(err, errTimeUp) {
		return in, err
	}
	if err != nil {
		return statelog.ReanchorInputs{}, reanchorUnread(err, "whether %s still is the log that the reanchors of this node's "+
			"rows were written on couldn't be read. %s", stream, statelog.WalkRemedy(err))
	}
	past := pastOf(in.Generation, in.KeyedTo, in.StreamCreatedAt)
	var candidates []string
	if readErr == nil {
		for _, row := range rows {
			// WHATEVER GENERATION IT STANDS IN: one of an earlier one counts too ([statelog.ReanchorInputs.Weighs]).
			if _, runs := row.Domains[domain]; runs && row.NodeID != self {
				candidates = append(candidates, row.NodeID)
			}
		}
	}
	floorPast := floorErr == nil && published && past.passed(floorStands(floor))
	if floorPast && floor.By != "" && floor.By != self {
		candidates = append(candidates, floor.By)
	}
	enc, err := generationEncoder(running.domain)
	if err != nil {
		return statelog.ReanchorInputs{}, err
	}
	openers, err := statelog.GenerationOpeners(ctx, running.domain, running.spec, enc,
		running.standing(), past.after())
	if err != nil {
		return statelog.ReanchorInputs{}, reanchorUnread(err, "which generations of %s "+
			"are already open couldn't be read off its log, so the one this "+
			"reanchor would open is unknown", stream)
	}
	rebuilt, err := c.log.rebuiltOf(ctx, running)
	if err != nil {
		return statelog.ReanchorInputs{}, reanchorUnread(err, "who counts on %s, which was built again, "+
			"couldn't be read off it", stream)
	}
	in.Trimmed, in.Unplaced, in.Lasting = rebuilt.Trimmed, rebuilt.Unplaced, rebuilt.Lasting
	in.Out = rebuilt.Out
	for _, gen := range rebuilt.Dropped {
		// OPENED BY NOBODY: no node applies the record, yet the number is taken.
		delete(openers, gen)
		in.Abandon(gen)
	}
	for gen, writer := range openers {
		if writer == self {
			in.OwnOpened = max(in.OwnOpened, gen)
		} else if writer != "" {
			candidates = append(candidates, writer)
		}
	}
	if in.OwnOpened > in.Generation && in.ClaimsIdentity {
		if in.OwnHere, in.OwnElsewhere, err = statelog.OpenedOver(ctx, running.domain, running.spec, enc, running.standing(),
			c.log.estate().Reader(), in.StreamCreatedAt, in.OwnOpened); err != nil {
			return statelog.ReanchorInputs{}, reanchorUnread(err, "over which rows this node opened generation %d of "+
				"%s couldn't be read", in.OwnOpened, stream)
		}
	}
	var stamps statelog.Stamps
	err = walkUntil(ctx, by, func(ctx context.Context) (walkErr error) {
		stamps, walkErr = c.log.stampsPast(ctx, running, enc, in, past, len(openers) > 0)
		return walkErr
	})
	if errors.Is(err, errTimeUp) {
		return in, err
	}
	if err != nil {
		return statelog.ReanchorInputs{}, reanchorUnread(err, "in which generations of %s its records were written "+
			"couldn't be read, and each such number is used. %s", stream, statelog.WalkRemedy(err))
	}
	unopened := stamps.Unopened(openers)
	for _, gen := range unopened {
		candidates = append(candidates, stamps[gen]...)
	}
	evicted, err := c.log.goneOn(ctx, running.domain, running.spec, running.standing(), candidates, true)
	if err != nil {
		return statelog.ReanchorInputs{}, reanchorUnread(err, "whether the peers ahead "+
			"of this node on %s are evicted couldn't be read, and an evicted "+
			"peer's generation is abandoned where a live one's is the fleet's", stream)
	}
	for _, gen := range unopened {
		// ONE THAT A RECORD'S STAMP ALONE SHOWS, a restore having taken the one that opened it,
		// counts as if who wrote in it had: a node that isn't evicted holds its history.
		live := slices.IndexFunc(stamps[gen], func(node string) bool { return node != self && !evicted[node] })
		if live < 0 {
			in.Abandon(gen)
			continue
		}
		openers[gen] = stamps[gen][live]
	}
	gone := func(ctx context.Context, nodes ...string) (map[string]bool, error) {
		return c.log.goneOn(ctx, running.domain, running.spec, running.standing(), nodes, false)
	}
	own, ownErr := ownRow(ctx, c.log.fleet, rows, readErr != nil || slices.Contains(register.unread, self), self)
	furthest := c.log.furthestRead(running.domain, own.Domains[domain].Stood, in.StreamCreatedAt)
	stood := furthest.Stood
	facts := statelog.FollowFacts{OnLog: onLog,
		Wrote:   func(gen uint32) bool { return stamps.Of(gen, self) },
		Stamped: slices.Collect(maps.Keys(stamps)),
		In: func(gen uint32) []string {
			return append(slices.Clone(stamps[gen]), stoodIn(rows, domain, gen, in.StreamCreatedAt)...)
		},
		Stood: stood, Unread: ownErr != nil,
		Evictions: running.evictionsOf(c.log),
		Gone: func(ctx context.Context, node string) (bool, error) {
			out, goneErr := gone(ctx, node)
			return out[node], goneErr
		}}
	in.Followed, err = statelog.FollowOf(ctx, running.domain, running.spec, enc, running.standing(),
		c.log.estate().Reader(), in, facts)
	if err == nil {
		in.ReadBefore, err = statelog.ReadBefore(ctx, c.log.estate().Reader(), running.log, in, stood,
			c.log.ownRead(running.spec.Name).Asked)
		in.ReadBy = furthest.By
	}
	if lost := running.runner.LostRead(); err == nil && lost != nil {
		in.AsksEvicted = lost.Evicted != ""
		if in.ReadBefore == nil && lost.Unread != "" {
			in.ReadBy, in.ReadUnread = lost.By, lost.Unread
		}
	}
	if err == nil && in.Followed != nil {
		// NOTHING UP TO THERE BECOMES VOID, so an eviction this node wrote once that generation
		// had readmitted it counts as it does for everybody. What is past it does where these
		// rows open the next one.
		evicted, err = c.log.goneOver(ctx, running.domain, running.spec, running.standing(), candidates,
			in.Register(), 0)
	}
	if err != nil {
		return statelog.ReanchorInputs{}, reanchorUnread(err, "whether this node's rows go on into a generation of "+
			"%s that stands open already couldn't be read", stream)
	}
	if from := in.Followed.PassesFrom(); from > 0 {
		past = pastRows{own: from - 1, keyed: in.StreamCreatedAt, created: in.StreamCreatedAt}
		maps.DeleteFunc(openers, func(gen uint32, _ string) bool { return gen < from })
	}

	if readErr == nil {
		in.RegisterReadable = len(register.unread) == 0
		highest := in.Generation // of in.Highest
		for _, row := range rows {
			if row.NodeID == self || evicted[row.NodeID] {
				continue
			}
			// THE SAME STREAM ONLY, AND NO LATER GENERATION THAN THESE ROWS ARE
			// BESIDE ([statelog.ReanchorInputs.Weighs]): a sequence on another
			// stream (a node up with no rows after the rebuild counts the new
			// one from 1) is in another number space and says nothing about
			// who went further along the one this node's rows came from.
			//
			// ONE THAT CAN'T SAY WHERE ITS ROWS ARE COUNTS WHERE IT LAST STOOD, like one whose row still reads there.
			at, runs := row.Domains[domain]
			at = at.LastPlace().Judged()
			if !runs || !in.Weighs(at.Generation) || !sameStream(at.StreamCreatedAt, in.KeyedTo) {
				continue
			}
			// AND ONLY A PEER HOLDING HISTORY THE LOG DOES NOT: one whose
			// checkpoint record the log holds loses nothing THAT THE LOG HOLDS
			// to a reanchor following it, whatever its sequence (what it wrote
			// after a restore is the discard question, and what the log lost
			// below that record is [statelog.WhoHolds]'s). Counted, it would refuse
			// every reanchor of a node the log DIVERGED from, leaving only
			// the force flag, which also waives this rule. A checkpoint past
			// the log's end, another record at its sequence, or none named is
			// history the log may have lost, and counts.
			onLog, holdErr := statelog.HoldsRecord(ctx, running.log, at.Seq, at.CheckpointStoredAt)
			if holdErr != nil {
				return statelog.ReanchorInputs{}, reanchorUnread(holdErr, "whether the log "+
					"holds peer %s's checkpoint record at %d of %s couldn't be read, "+
					"and it decides whether that peer holds history a reanchor "+
					"would lose", row.NodeID, at.Seq, stream)
			}
			peer := statelog.GivenUp{Node: row.NodeID, Generation: at.Generation, Seq: at.Seq, StoredAt: at.CheckpointStoredAt}
			if onLog {
				if in.Beside(at.Generation) {
					in.OnLog = append(in.OnLog, peer)
				}
				continue
			}
			holds, holdErr := statelog.RowsHold(ctx, running.domain, running.spec, c.log.estate().Reader(), peer)
			if holdErr != nil {
				return statelog.ReanchorInputs{}, reanchorUnread(holdErr, "whether this node's rows hold "+
					"peer %s's checkpoint record at %d of %s couldn't be read, and it decides whether that peer "+
					"holds history a reanchor would lose", row.NodeID, at.Seq, stream)
			}
			in.Ahead = append(in.Ahead, statelog.AheadPeer{GivenUp: peer, Held: holds})
			if at.Generation > highest || at.Generation == highest && at.Seq > in.Highest {
				highest, in.Highest = at.Generation, at.Seq
			}
		}
		for _, row := range rows {
			at, runs := row.Domains[domain]
			if !runs || row.NodeID == self || evicted[row.NodeID] ||
				at.Unplaced && slices.ContainsFunc(in.Ahead, func(p statelog.AheadPeer) bool { return p.Node == row.NodeID }) {
				continue // the last by what it had read already
			}
			lost, readErr := statelog.PeerReadBefore(ctx, running.domain, running.spec, c.log.estate().Reader(), running.log, in,
				row.NodeID, at)
			if readErr != nil {
				return statelog.ReanchorInputs{}, reanchorUnread(readErr, "whether %s or this node's rows hold record %d, up "+
					"to which peer %s had read it before it lost its rows, couldn't be read", stream, at.Stood.Seq, row.NodeID)
			}
			if lost != nil {
				in.PeersRead = append(in.PeersRead, *lost)
			}
		}
		abandonsStood(&in, rows, domain, past, openers, evicted)
	}
	in.ReanchoredPeers, in.FurtherOnDeleted = reanchoredPeers(rows, domain, past, openers, self, evicted)
	if len(in.ReanchoredPeers) > 0 {
		in.AfterEviction = statelog.VoidedBy{Uncounted: true} // UNTIL IT IS COUNTED: a status can be out of time before that
	}
	if err = c.log.weighEvictions(ctx, running, &in, rows, past, openers, evicted); err != nil {
		return statelog.ReanchorInputs{}, reanchorUnread(err, "which peers of %s were evicted couldn't be read", stream)
	}
	if err = passedAt(ctx, &in, rows, domain, openers, running.log); err != nil {
		return statelog.ReanchorInputs{}, reanchorUnread(err, "the last record of %s, which bounds what a peer "+
			"with no position row can hold, couldn't be read", stream)
	}
	if floorPast && evicted[floor.By] {
		in.AbandonStood(floor.Generation, openers, evicted)
	}
	if floorPast && sameStream(floor.RemovedFrom, in.StreamCreatedAt) {
		// WHOEVER PUBLISHED IT, this node included: rows may stand in that generation though no
		// record says so and no row of a peer's does. One of a deleted log numbers nothing here.
		in.PassedAt = max(in.PassedAt, floor.Generation)
	}
	in.PassedAt = max(in.PassedAt, statelog.NumberUsed(time.Time{}, 0, stood, in.StreamCreatedAt))
	for _, row := range append(slices.Clip(rows), own) {
		at := row.Domains[domain]
		in.PassedAt = max(in.PassedAt, statelog.NumberUsed(at.StreamCreatedAt, at.Generation, at.Stood, in.StreamCreatedAt))
	}
	for gen, writer := range openers {
		if evicted[writer] {
			in.Abandon(gen)
		}
	}
	runs, err := c.log.runNow(ctx)
	if err != nil {
		return statelog.ReanchorInputs{}, reanchorUnread(err, "which of the other nodes run couldn't be read, and where one "+
			"serves %s no generation is opened", stream)
	}
	others, out, err := c.log.othersOn(ctx, running, register, self, runs)
	if err != nil {
		return statelog.ReanchorInputs{}, reanchorUnread(err, "which nodes may still hold what %s lost couldn't be "+
			"read, and a reanchor would give it up without naming them", stream)
	}
	in.OwnEvicted = out[self]
	// WHO SERVES IT NOW no row says that can't be read now.
	if err = in.Weigh(ctx, running.log, standingPeers(register.read, domain, self, in.StreamCreatedAt, runs, evicted, out), openers,
		evicted); err != nil {
		return statelog.ReanchorInputs{}, reanchorUnread(err, "whether the other nodes follow %s couldn't be read, "+
			"and only one that does has a snapshot to give", stream)
	}
	if err = statelog.WhoHolds(ctx, running.domain, running.spec, enc, c.log.estate().Reader(), running.standing(),
		statelog.LogPlaces{Log: running.log, Trim: trim, Wrote: stamps}, &in, others, facts.Gone); err != nil {
		return statelog.ReanchorInputs{}, reanchorUnread(err, "which nodes may still hold what %s lost couldn't be "+
			"read, and a reanchor would give it up without naming them", stream)
	}
	if in.Readmits, err = c.log.readmits(ctx, running, in.Others, register); err != nil {
		return statelog.ReanchorInputs{}, reanchorUnread(err, "whether this node is evicted from %s couldn't be read", stream)
	}
	if in.Through, err = statelog.WentThrough(ctx, c.log.estate().Reader(), running.domain, running.spec, enc,
		running.standing(), in.Generation); err != nil {
		return statelog.ReanchorInputs{}, reanchorUnread(err, "which generations of %s this node's rows went "+
			"through couldn't be read, and a node of one it leaves out would wait for a decision made here", stream)
	}
	return in, nil
}

// ownRow is node's last row in the register, of rows, or asked for alone where its isn't known to be among them: unlisted.
func ownRow(ctx context.Context, fleet coord.PositionRegister, rows []coord.NodePositions, unlisted bool,
	node string) (coord.NodePositions, error) {

	if unlisted {
		row, _, err := fleet.PositionsOf(ctx, node)
		return row, err
	}
	if i := slices.IndexFunc(rows, func(row coord.NodePositions) bool { return row.NodeID == node }); i >= 0 {
		return rows[i], nil
	}
	return coord.NodePositions{}, nil
}

// standingPeers is where the register has every peer of self's in domain that counts, which of them run ([stateLog.runNow]), and which
// stand evicted: NOT EVERY SUCH ONE IS gone, since one that read on after its eviction counts.
func standingPeers(rows []coord.NodePositions, domain, self string, created time.Time,
	runs func(coord.NodePositions) bool, gone, evicted map[string]bool) (peers []statelog.PeerStanding) {

	for _, row := range rows {
		at, holds := row.Domains[domain]
		if !holds || row.NodeID == self || gone[row.NodeID] {
			continue
		}
		at = at.LastPlace().Judged()
		peers = append(peers, statelog.PeerStanding{Live: sameStream(at.StreamCreatedAt, created), Created: created,
			Runs: runs(row), Asks: at.Asks != nil && *at.Asks, AsksNothing: at.Asks != nil && !*at.Asks,
			Diverged: at.LogDiverged, Stood: at.Stood, Unplaced: at.Unplaced, Evicted: evicted[row.NodeID],
			GivenUp: statelog.GivenUp{Node: row.NodeID, Generation: at.Generation, Seq: at.Seq, StoredAt: at.CheckpointStoredAt}})
	}
	return peers
}

// othersOn is the row of every node but self on running's log, and which of them and self stand evicted. ONE THAT CAN'T BE
// READ IS THERE BY ITS NAME ALONE, though its node last said where it stood: it may have read more since, and nobody can tell what.
func (s *stateLog) othersOn(ctx context.Context, running *runningLog, register registerRows, self string,
	runs func(coord.NodePositions) bool) (out []statelog.RegisterRow, evicted map[string]bool, err error) {

	unread := register.hidden(self)
	nodes := append(slices.Clone(unread), self)
	for _, row := range register.read {
		at, holds := row.Domains[running.domain.Name()]
		if !holds || row.NodeID == self {
			continue
		}
		at = at.LastPlace()
		nodes = append(nodes, row.NodeID)
		out = append(out, statelog.RegisterRow{Node: row.NodeID, Runs: runs(row),
			Held: statelog.HeldRecord{StreamCreatedAt: at.StreamCreatedAt, Generation: at.Generation, Seq: at.Seq,
				StoredAt: at.CheckpointStoredAt},
			Opener: statelog.Opener{Generation: at.Generation, Seq: at.OpenerSeq, StoredAt: at.OpenerStoredAt}, Stood: at.Stood, Unplaced: at.Unplaced})
	}
	for _, node := range unread {
		out = append(out, statelog.RegisterRow{Node: node, Unread: true})
	}
	evicted, err = s.evictedOn(ctx, running.domain, running.spec, running.standing(), nodes)
	if err != nil {
		return nil, nil, err
	}
	for i := range out {
		out[i].Evicted = evicted[out[i].Node]
	}
	slices.SortFunc(out, func(a, b statelog.RegisterRow) int { return strings.Compare(a.Node, b.Node) })
	return out, evicted, nil
}

// readmits is [statelog.ReanchorInputs.Readmits]: how the readmission of each of others that is evicted from running's log is
// judged, and this node's, over one reading. ONE THAT CAN'T BE JUDGED ISN'T IN IT, and the command says why.
func (s *stateLog) readmits(ctx context.Context, running *runningLog, others []statelog.RegisterRow,
	register registerRows) (map[string]error, error) {

	out, err := s.evictedOn(ctx, running.domain, running.spec, running.standing(), []string{s.nodeID})
	if err != nil {
		return nil, err
	}
	var nodes []string
	if out[s.nodeID] {
		nodes = append(nodes, s.nodeID)
	}
	for _, row := range others {
		if row.Evicted {
			nodes = append(nodes, row.Node)
		}
	}
	return s.readmitsOf(ctx, nodes, register.read, register.unread), nil
}

// readmitsOf judges the readmission of each of nodes by the rows of the register, as the gate does ([permitsReadmission]).
func (s *stateLog) readmitsOf(ctx context.Context, nodes []string, rows []coord.NodePositions, unread []string) map[string]error {
	if len(nodes) == 0 {
		return nil
	}
	bounds, failed := s.readmissionBounds(ctx, s.readFloors(ctx), rows, unread)
	judged := make(map[string]error, len(nodes))
	for _, node := range nodes {
		_, err := permitsReadmission(node, rows, unread, bounds, failed, false)
		if _, unjudged := errors.AsType[*ReadmissionUnjudged](err); !unjudged {
			judged[node] = err
		}
	}
	return judged
}

// runNow is which of the nodes that the register has a row of run as this is asked ([runsNow]).
func (s *stateLog) runNow(ctx context.Context) (func(coord.NodePositions) bool, error) {
	if s.live == nil {
		return func(coord.NodePositions) bool { return false }, nil
	}
	live, err := s.live(ctx)
	if err != nil {
		return nil, err
	}
	now, err := coord.ReadStoreNow[coord.InPositions](ctx, s.fleet)
	if err != nil {
		return nil, err
	}
	return func(row coord.NodePositions) bool { return runsNow(row, now, live) }, nil
}

// runsNow is whether row's node runs at now: it holds its presence, and the store took the row too lately for the node to
// have stopped since ([donorRowFresh]). BOTH: a row outlives its node by weeks, and one that only just came back stands
// where its last row has it only once it says so again.
func runsNow(row coord.NodePositions, now coord.StoreNow[coord.InPositions], live []statelog.Presence) bool {
	return !now.IsZero() && !row.StoredAt.IsZero() && !row.StoredAt.StoodFor(now, donorRowFresh) &&
		slices.ContainsFunc(live, func(p statelog.Presence) bool { return p.NodeID == row.NodeID })
}

// stoodIn is who stands in generation gen of domain's log, created at created, by its row.
func stoodIn(rows []coord.NodePositions, domain string, gen uint32, created time.Time) (nodes []string) {
	for _, row := range rows {
		at, runs := row.Domains[domain]
		if at = at.LastPlace(); runs && at.Generation == gen && sameStream(at.StreamCreatedAt, created) {
			nodes = append(nodes, row.NodeID)
		}
	}
	return nodes
}

// abandonsStood gives up every generation past these rows that only evicted nodes stood in ([statelog.ReanchorInputs.AbandonStood]).
func abandonsStood(in *statelog.ReanchorInputs, rows []coord.NodePositions, domain string, past pastRows, openers map[uint32]string,
	evicted map[string]bool) {

	for _, row := range rows {
		if at, runs := row.Domains[domain]; runs && evicted[row.NodeID] && past.passed(at) {
			in.AbandonStood(at.LastPlace().Generation, openers, evicted)
		}
	}
}

// weighEvictions fills in who the reanchor goes past because an eviction lets it, and which
// of the peers it can't go past were evicted all the same.
func (s *stateLog) weighEvictions(ctx context.Context, running *runningLog, in *statelog.ReanchorInputs,
	rows []coord.NodePositions, past pastRows, openers map[uint32]string, gone map[string]bool) error {

	stands := map[string]bool{}
	for _, row := range rows {
		if at, runs := row.Domains[running.domain.Name()]; runs && past.overtakenBy(at) {
			stands[row.NodeID] = true
		}
	}
	for _, writer := range openers {
		stands[writer] = true
	}
	counted := slices.Clone(in.ReanchoredPeers)
	for _, peer := range in.FurtherOnDeleted {
		counted = append(counted, peer.Node)
	}
	for _, node := range slices.Sorted(maps.Keys(stands)) {
		if gone[node] {
			in.GonePeers = append(in.GonePeers, node)
		}
	}
	evicted, err := s.evictedOn(ctx, running.domain, running.spec, running.standing(), counted)
	for _, node := range counted {
		if evicted[node] {
			in.CameBack = append(in.CameBack, node)
		}
	}
	if err == nil && len(in.ReanchoredPeers) > 0 {
		in.Gated, err = s.gatedOn(ctx, running)
	}
	return err
}

// stampsPast is who wrote in the generations of running's log past these rows
// ([statelog.StampsPast]). READ ONLY WHERE THE LOG MAY HAVE GONE ON WITHOUT THEM, since each record
// is a read of the broker: another log than the rows', one that lacks what they had read or what they'd
// read next, one that holds a later generation's record, or one the applier stopped at.
func (s *stateLog) stampsPast(ctx context.Context, running *runningLog, enc statelog.GenerationEncoder,
	in statelog.ReanchorInputs, past pastRows, opened bool) (statelog.Stamps, error) {

	short := in.Diverged || max(in.Position, in.Opener) > in.LastSeq
	stopped := errors.Is(running.runner.StreamIdentity(), statelog.ErrGenerationPassed)
	if !past.rebuilt && !short && !opened && !stopped && statelog.Replayable(in.Position, in.FirstSeq) {
		return nil, nil
	}
	var after uint64
	if in.FirstSeq > 0 {
		after = in.FirstSeq - 1
	}
	if !past.rebuilt && !short {
		after = max(after, in.Position)
	}
	return statelog.StampsPast(ctx, running.domain, running.spec, enc, s.estate().Reader(), running.standing(),
		in.Generation, past.after(), after, in.LastSeq)
}

// passedAt fills in how far the peers that re-anchored the log stand, and with which rows
// ([statelog.ReanchorInputs.PassedAt]).
//
// ONE WITH NO ROW THERE, gone from the register or lost before it published one, opened a
// generation all the same. All it can hold in it is on this log, so its end bounds that.
func passedAt(ctx context.Context, in *statelog.ReanchorInputs, rows []coord.NodePositions, domain string,
	openers map[uint32]string, log statelog.LogReader) error {

	unlisted := map[string]uint32{}
	for gen, writer := range openers {
		if slices.Contains(in.ReanchoredPeers, writer) {
			in.PassedAt = max(in.PassedAt, gen)
			unlisted[writer] = max(unlisted[writer], gen)
		}
	}
	for _, row := range rows {
		at, runs := row.Domains[domain]
		if at = at.LastPlace().Judged(); runs && slices.Contains(in.ReanchoredPeers, row.NodeID) &&
			sameStream(at.StreamCreatedAt, in.StreamCreatedAt) {
			in.PassedAt = max(in.PassedAt, at.Generation)
			in.Passed = append(in.Passed, statelog.GivenUp{Node: row.NodeID, Generation: at.Generation, Seq: at.Seq,
				StoredAt: at.CheckpointStoredAt})
			delete(unlisted, row.NodeID)
		}
	}
	if len(unlisted) == 0 {
		return nil
	}
	_, _, last, _, err := log.At(ctx, in.LastSeq)
	if err != nil {
		return err
	}
	for _, node := range slices.Sorted(maps.Keys(unlisted)) {
		in.Passed = append(in.Passed, statelog.GivenUp{Node: node, Generation: unlisted[node], Seq: in.LastSeq,
			StoredAt: last})
	}
	return nil
}

// uncounted is how much of what a reanchor would do a status knows once its time was up.
type uncounted int

const (
	countedAll  uncounted = iota
	countedPart           // the case, not all the reanchor would lose
	countedNone           // not even the case
)

// reanchorInputsWithin is [Engine.reanchorInputs], with every other log that asks the same,
// walking the log for no longer than within, 0 for as long as it takes. Where that was too short,
// in says what was found by that time, and nothing may be re-anchored on it.
func (e *Engine) reanchorInputsWithin(ctx context.Context, running *runningLog,
	within time.Duration) (in statelog.ReanchorInputs, left uncounted, err error) {

	var by time.Time
	if within > 0 {
		by = time.Now().Add(within)
	}
	if in, err = e.reanchorFacts(ctx, running, by); errors.Is(err, errTimeUp) {
		return in, countedNone, nil
	}
	if err != nil {
		return in, countedAll, err
	}
	err = walkUntil(ctx, by, func(ctx context.Context) error { return e.restoredTail(ctx, running, &in) })
	if err == nil {
		err = e.replacedElsewhere(ctx, running, &in, by)
	}
	if errors.Is(err, errTimeUp) {
		return in, countedPart, nil
	}
	return in, countedAll, err
}

// onceEvicted is what evicting nodes gives up of what running's log holds ([statelog.OnceEvicted]). Where that can't be read the
// refusal says that it isn't counted: a number is no reason to withhold the way on. Nor where all of nodes are taken as evicted
// already: THE FACTS ASK THIS AGAIN while they name anybody past these rows, and would without end.
func (e *Engine) onceEvicted(ctx context.Context, running *runningLog, enc statelog.GenerationEncoder, nodes []string) statelog.VoidedBy {
	then, further := running.evicting(nodes)
	if !further {
		return statelog.VoidedBy{Uncounted: true}
	}
	after, err := e.reanchorInputs(ctx, then)
	if err != nil {
		log.WarnContext(ctx, "retention_reanchor_uncounted", "stream", running.spec.Name, "nodes", nodes, "error", err.Error())
		return statelog.VoidedBy{Uncounted: true}
	}
	return statelog.OnceEvicted(ctx, then.domain, then.spec, enc, then.standing(), after, then.gonePeer(e.core.Load().log))
}

// restoredTail fills in what a RESTORED or a REPEATED reanchor of an identity-claiming
// domain would discard: this node's own record opening the next generation, when an
// earlier attempt already appended it ([statelog.ReanchorInputs.Opened]), and
// the newest record below that — or below the log's end — that writes rows
// these do not hold ([statelog.ReanchorInputs.Unheld]).
//
// Run LAST, after the fleet: the next generation follows every one this domain
// used, an evicted node's included, and only then is the subject an earlier
// attempt would have written known. An unreadable log refuses: whether the
// reanchor loses writes is the question.
func (e *Engine) restoredTail(ctx context.Context, running *runningLog, in *statelog.ReanchorInputs) error {
	if !in.ClaimsIdentity {
		return nil // every node re-anchors its own copy of such a log
	}
	c := e.core.Load()
	enc, err := generationEncoder(running.domain)
	if err != nil {
		return err
	}
	// ONLY THESE CASES have a tail to fill — and a case that cannot be
	// decided names none, since the transition refuses it in its own words.
	which, _, _ := in.Case()
	stream := running.spec.Name
	// FIRST, since a refusal says it before anybody evicts, and a status can run out of time.
	if len(in.ReanchoredPeers) > 0 {
		in.AfterEviction = e.onceEvicted(ctx, running, enc, in.ReanchoredPeers)
	}
	if in.EachWay, err = statelog.EachWay(ctx, running.domain, running.spec, enc, running.standing(), *in,
		running.gonePeer(c.log)); err != nil {
		return reanchorUnread(err, "what %s holds that a reanchor here or on another node would give up couldn't be read", stream)
	}
	if in.Regained, in.Relost, err = statelog.Regained(ctx, running.domain, running.spec, enc, running.standing(), *in); err != nil {
		return reanchorUnread(err, "what %s holds again that this node's rows went on without couldn't be read, "+
			"so what a reanchor would lose is unknown", stream)
	}
	if in.Behind, err = statelog.Behind(ctx, running.domain, running.spec, enc, running.standing(), *in); err != nil {
		return reanchorUnread(err, "what %s holds behind an earlier reanchor's record that a trim took couldn't be read, "+
			"so what a reanchor would lose is unknown", stream)
	}
	if which != statelog.ReanchorRestored && which != statelog.ReanchorRepeated {
		if in.Skipped, err = statelog.SkippedBy(ctx, running.domain, running.spec, enc, running.standing(), *in,
			running.gonePeer(c.log)); err != nil {
			return reanchorUnread(err, "what was written to %s in the generations this reanchor would skip "+
				"couldn't be read, so what it would lose is unknown", stream)
		}
		return nil
	}
	next := in.Next()
	opened, own, err := statelog.OwnGeneration(ctx, running.domain, running.spec, enc,
		running.standing(), next, c.nodeID)
	if err != nil {
		return reanchorUnread(err, "whether an earlier reanchor of %s on this node already "+
			"opened generation %d couldn't be read off the log", stream, next)
	}
	bound := in.LastSeq
	if own {
		in.Opened, bound = opened, opened-1
	}
	if which == statelog.ReanchorRepeated {
		in.Unheld, err = statelog.VoidedTail(ctx, running.domain, running.spec, enc, running.standing(),
			statelog.RepeatVoids{From: in.Repeats.From, Opens: next, After: in.Position, Last: bound,
				Node: c.nodeID, Gone: running.gonePeer(c.log), Below: in.Opened})
		if err != nil {
			return reanchorUnread(err, "what other nodes wrote to %s in the generations this reanchor would "+
				"make void couldn't be read", stream)
		}
		return nil
	}
	in.Unheld, err = statelog.UnheldTail(ctx, running.domain, running.spec,
		c.log.estate().Reader(), running.standing(), in.Generation, in.FirstSeq, bound)
	if err != nil {
		return reanchorUnread(err, "couldn't read whether %s holds records written "+
			"after the restore that this node's rows lack, and a restored reanchor "+
			"would apply them on no node", stream)
	}
	if in.Unheld == nil || in.FirstSeq <= 1 {
		return nil
	}
	if in.LackedBelow, err = statelog.LackedBelow(ctx, running.domain, running.spec, enc, c.log.estate().Reader(),
		running.standing(), *in, bound); err != nil {
		return reanchorUnread(err, "how much of what %s holds this node's rows lack couldn't be read, and what a trim "+
			"took of that is lost too", stream)
	}
	return nil
}

// sameStream reports whether a peer's position can be on the stream this node's
// rows are keyed to.
//
// Rows keyed to no instant (no checkpoint row, [statelog.CheckpointOf]) count
// every peer as on their stream: the answer feeds the most-caught-up refusal,
// so a node that cannot place itself treats every peer as possibly ahead. Every
// peer row names its instant ([coord.DomainPosition.StreamCreatedAt]), so one
// that does not is on no stream and never counted.
func sameStream(peer, keyed time.Time) bool {
	return keyed.IsZero() || statelog.IdentityOf(keyed, peer, true) == statelog.StreamSame
}

// ErrUnknownStream reports a stream that is not a domain log this node runs: a
// mistyped name, or a node with no core runtime (one without `data`, or an
// engine built by hand; every data node [New] builds runs every domain's log).
//
// A sentinel, because nothing about it is transient, while a stream that could
// not be READ is the broker's to answer: a mistyped name is not told to retry,
// nor a blinking broker that the log does not exist.
var ErrUnknownStream = errors.New("engine: not a domain log this node runs")

// runningStream is the running domain whose log is stream, or an
// [UnknownStreamError] naming the streams there are.
func (e *Engine) runningStream(stream string) (*runningLog, error) {
	s, err := e.stateLogOf()
	if err != nil {
		return nil, &UnknownStreamError{Stream: stream}
	}
	running := s.logOf(stream)
	if running == nil {
		return nil, &UnknownStreamError{Stream: stream, Streams: registeredStreams()}
	}
	return running, nil
}

// StreamGeneration is the generation the named stream's domain stands at on
// this node: its applier's committed checkpoint, read from memory with no
// broker round trip — the same number the trim, the publisher and the
// positions heartbeat read.
func (e *Engine) StreamGeneration(stream string) (uint32, error) {
	running, err := e.runningStream(stream)
	if err != nil {
		return 0, err
	}
	return running.runner.Committed().Generation, nil
}

// streamFacts is the part of a reanchor's inputs that ONE reading of the stream
// and ONE of the checkpoint row answer.
//
// Shared by [Engine.ReanchorStatus] and the transition, so both name the case
// from the same facts by the same rule ([statelog.ReanchorInputs.Case]) and the
// operator gets the case they confirmed.
func streamFacts(stream string, stats jetstream.LogStats, at statelog.Position,
	keyed time.Time) statelog.ReanchorInputs {

	return statelog.ReanchorInputs{
		Stream:          stream,
		StreamCreatedAt: stats.CreatedAt.UTC(),
		KeyedTo:         keyed,
		FirstSeq:        stats.FirstSeq,
		LastSeq:         stats.LastSeq,
		Generation:      at.Generation,
		Position:        at.Seq,
	}
}

// ReanchorView is what an operator reads before confirming a reanchor.
type ReanchorView struct {
	// CreatedAt is the LIVE stream's creation instant: the value the
	// confirmation has to echo.
	CreatedAt time.Time

	// Generation is the generation the domain's checkpoint stands at.
	Generation uint32

	// Case is what a reanchor run now would answer — the log recreated,
	// restored from an older copy, continuing in a generation only an evicted
	// peer held, or to be re-anchored again — and Cursor the sequence it would put the new
	// checkpoint at. Case is empty when there is nothing to re-anchor, and
	// Refusal then says why, in the transition's own words.
	Case    statelog.ReanchorCase
	Cursor  uint64
	Refusal string

	// Discards is, for the restored case, the newest record on the log writing
	// rows this node's do not hold (written after the restore, so applied on no
	// node once the log is followed from its end), and for any other the newest
	// it makes void in a generation it skips, nil when none. Discarding it
	// takes [ReanchorRequest.Discard]; Discarding says why, in the
	// transition's own words.
	Discards   *statelog.TailRecord
	Discarding string

	// Gone is, for the restored case and a log built again, the records the log lost to the trim
	// that this node's rows never had ([statelog.ReanchorInputs.Gone]), nil when none: Discarding
	// then says so, and going on without them takes [ReanchorRequest.Discard] as well.
	Gone *statelog.GoneRecords

	// Uncounted says that the time was up before every record a reanchor could lose was
	// looked at ([Engine.ReanchorStatusWithin]): without Discarding, whether it loses any is then
	// unknown, and without a Case and a Refusal nothing is. Empty once the count is whole.
	Uncounted string

	// Splitting says why a reanchor here would split the fleet, in the
	// transition's own words: a peer's rows go on, not this node's
	// ([statelog.ReanchorInputs.Splitting]). Empty when none do, and nothing the
	// operator passes waives it, but for the force flag where it says so.
	Splitting string

	// Lacking says that records of the log are gone which this node's rows never
	// held, so that a peer's snapshot is what repairs it, or the database this node
	// had before, in the transition's own words ([statelog.ReanchorInputs.Lacking]). Empty when none are.
	// [ReanchorRequest.Force] goes on without them.
	Lacking string

	// ReadElsewhere says that another node had read more of the log than anybody's rows are shown to hold, so that its
	// snapshot comes first ([statelog.ReanchorInputs.ReadElsewhere]). Empty where none did.
	// [ReanchorRequest.Force] goes on without it.
	ReadElsewhere string

	// LeavesOut says, where the reanchor gives something up, that later records which build on it
	// may be left out as well ([statelog.Runner.LeavesOut]). Empty where nothing is given up, or
	// on a log that leaves none out.
	LeavesOut string

	// GivesBack says, where the reanchor gives something up, what of a domain a loss gives back that
	// somebody had taken away ([givesBack]), to look at again afterwards. Empty where nothing is given
	// up, or on a log whose domain names nothing.
	GivesBack string

	// Evicted says of a node that stands evicted that its rows go on only once it's readmitted, and where that counts, so that
	// nobody evicts another one first ([statelog.ReanchorInputs.OutFirst]). Empty for any other, or where the answer says how.
	Evicted string

	// OwnSnapshot is this node's newest snapshot, where that reads this log further than the rows and the
	// log do, nil otherwise: it can go back to that first ([Engine.AdoptOwnSnapshot]), or Refused says why not.
	OwnSnapshot *OwnSnapshot

	// OwnCopy is whether each data node follows this log from its own rows
	// ([statelog.Domain.ClaimsIdentity] is false).
	OwnCopy bool
}

// ReanchorStatus is what an operator reads before running a reanchor: the LIVE
// stream's creation instant the confirmation has to echo (the one a
// `wrong_stream` refusal names), the domain's generation, and which case a
// reanchor would answer, so they know whether the log is followed from its
// first record, its end or this node's checkpoint.
//
// It reads the transition's own inputs ([Engine.reanchorInputs]), fleet
// included, since the abandoned case is a fact about the register and the log
// together. The guards are not run (whether this node may is the transition's
// answer), but for the one no flag waives ([ReanchorView.Splitting]). An
// unreadable stream is an error that is NOT [ErrUnknownStream]: the log exists and
// the broker did not answer.
func (e *Engine) ReanchorStatus(ctx context.Context, stream string) (ReanchorView, error) {
	return e.ReanchorStatusWithin(ctx, stream, 0)
}

// ReanchorStatusWithin is [Engine.ReanchorStatus] for a caller that won't wait for minutes: the
// log is walked for no longer than within ([ReanchorView.Uncounted]), 0 for as long as it takes.
func (e *Engine) ReanchorStatusWithin(ctx context.Context, stream string, within time.Duration) (ReanchorView, error) {
	running, err := e.runningStream(stream)
	if err != nil {
		return ReanchorView{}, err
	}
	if err = e.core.Load().log.reanchorable(ctx, running); err != nil {
		return ReanchorView{}, err
	}
	in, left, err := e.reanchorInputsWithin(ctx, running, within)
	if err != nil {
		return ReanchorView{}, fmt.Errorf("engine: read what a reanchor of %s would "+
			"be decided from: %w", stream, err)
	}
	view := ReanchorView{CreatedAt: in.StreamCreatedAt, Generation: in.Generation, OwnCopy: !in.ClaimsIdentity}
	if left == countedNone {
		view.Uncounted = fmt.Sprintf("the time was up before %s was read, so what a reanchor would do isn't known. "+
			"`crewlet retention reanchor -stream %s` reads all of it before it asks for a confirmation", stream, stream)
		view.sayFirst(in)
		return view, nil
	}
	if in.ClaimsIdentity { // BEFORE ANY REFUSAL IS WORDED, as for the verb: one says what isn't known of the other logs
		if in.Elsewhere, err = e.reanchoredElsewhere(ctx, running); err != nil {
			return ReanchorView{}, fmt.Errorf("engine: read who re-anchored the other logs: %w", err)
		}
	}
	if view.Case, view.Cursor, err = in.Case(); err != nil {
		view.Refusal = toldOrError(in.Refused(err))
	}
	if discarding := in.Discarding(); discarding != nil {
		view.Discards, view.Gone, view.Discarding = in.Unheld, in.Gone(), toldOrError(discarding)
		if in.Skipped.Newest != nil {
			view.Discards = in.Skipped.Newest
		}
		if view.Discards == nil {
			view.Discards = in.BroughtBack().Newest
		}
		if view.Discards == nil {
			view.Discards = in.Behind.Newest()
		}
	}
	if in.ClaimsIdentity {
		own, readErr := e.core.Load().log.offersSnapshot(ctx, running)
		if readErr != nil {
			return ReanchorView{}, readErr
		}
		view.OwnSnapshot = own
	}

	if left == countedPart {
		view.Uncounted = fmt.Sprintf("the time was up before every record of %s was looked at, so what a reanchor "+
			"would lose isn't known in full. `crewlet retention reanchor -stream %s` counts to the end before it "+
			"asks for a confirmation", stream, stream)
	}
	if lacking := in.Lacking(); lacking != nil {
		view.Lacking = toldOrError(lacking)
	}
	if read := in.ReadElsewhere(); read != nil {
		view.ReadElsewhere = toldOrError(read)
	}
	if splitting := in.Splitting(); splitting != nil {
		view.Splitting = toldOrError(splitting)
	}
	back, _ := running.domain.(givesBack)
	view.sayWhatElseGoes(in, running.runner.LeavesOut(), back)
	view.sayFirst(in)
	return view, nil
}

// sayFirst sets [ReanchorView.Evicted], which an operator needs before doing what the rest of the view says, once that is there: BY
// WHAT IS SHOWN OF IT, which is one refusal alone where there is one.
func (v *ReanchorView) sayFirst(in statelog.ReanchorInputs) {
	shown := []string{v.Discarding, v.Lacking, v.ReadElsewhere}
	if v.Case == "" {
		shown = []string{v.Refusal}
	} else if v.Splitting != "" {
		shown = []string{v.Splitting}
	}
	v.Evicted = in.OutFirst(shown...)
}

// givesBack is a domain some of whose records take something away from somebody, so that giving one up
// gives it back. The sentence says what, and what to do about it.
type givesBack interface{ GivesBack() string }

// sayWhatElseGoes sets [ReanchorView.LeavesOut] and [ReanchorView.GivesBack] where the reanchor of in gives something up,
// once the rest of the view says so. SO DOES ONE THAT SENDS THE OPERATOR TO EVICT what wrote it: nothing asks about that after the
// eviction. A LOG BUILT AGAIN THAT LOST ITS BEGINNING says it here: the force flag for that is
// asked for only once somebody has confirmed ([statelog.ReanchorInputs.WithoutBeginning]).
func (v *ReanchorView) sayWhatElseGoes(in statelog.ReanchorInputs, leavesOut bool, back givesBack) {
	gone, first := in.WithoutBeginning(), ""
	if gone != nil {
		first = fmt.Sprintf("%s lost its first records (%d to %d), so what they wrote is given up unless a node that "+
			"holds it is left. ", in.Stream, gone.From, gone.To)
	} else if v.Discarding+v.Lacking+v.ReadElsewhere == "" && (v.Splitting+v.Refusal == "" || !in.EvictingGivesUp()) {
		return
	}
	if leavesOut {
		v.LeavesOut = first + "Records that were written later and build on what is given up may be left out too. " +
			"`crewlet retention status` counts them afterwards and names the newest"
		first = ""
	}
	if back != nil {
		v.GivesBack = first + back.GivesBack()
	}
}

// trimOf is what floor says of the log that is as log, read on node self: nothing where it is of an earlier one, or
// says nothing of its first record.
func trimOf(floor coord.TrimFloor, log jetstream.LogStats, self string) statelog.TrimmedAt {
	if !sameStream(floor.RemovedFrom, log.CreatedAt) || max(floor.Floor, floor.Removed) < log.FirstSeq {
		return statelog.TrimmedAt{}
	}
	return statelog.TrimmedAt{Known: true, Generation: floor.Generation, Own: floor.By == self, Floor: floor.Floor,
		// AS [nextRemoved] TELLS IT.
		Before: max(floor.Floor, floor.Removed) > log.LastSeq+1, Left: floor.Removed, LeftAt: floor.LeftAt,
		Opened: statelog.Opener{Seq: floor.OpenedSeq, StoredAt: floor.OpenedAt}}
}

// pastRows is what of a log's generations is past one node's rows of it: the numbers above
// own, and on a log REBUILT since the rows came from it every number on the new stream,
// created then. Its numbers start again, so another node's 1 there is past rows at 3.
type pastRows struct {
	own            uint32
	rebuilt        bool
	keyed, created time.Time
}

// pastOf is it for rows at generation own keyed to the instant keyed, on a log whose
// stream was created at created.
func pastOf(own uint32, keyed, created time.Time) pastRows {
	return pastRows{own: own, keyed: keyed, created: created,
		rebuilt: statelog.IdentityOf(keyed, created, true) != statelog.StreamSame}
}

// after is the generation past which the log's openers are past the rows.
func (p pastRows) after() uint32 {
	if p.rebuilt {
		return 0
	}
	return p.own
}

// passed is whether at's NUMBER is one past the rows', so that a reanchor of theirs opens
// none it could be taken for: on the live stream as [pastRows.overtakenBy], and on one the
// log had before by the number alone, where the rows are on such a one too.
func (p pastRows) passed(at coord.DomainPosition) bool {
	at = at.LastPlace()
	if sameStream(at.StreamCreatedAt, p.created) {
		return at.Generation > p.after()
	}
	return p.rebuilt && at.Generation > p.own
}

// overtakenBy is whether a peer standing at at re-anchored the log past the rows, or adopted
// from one that did: the later history is the peer's. Of two nodes it holds for one at most.
//
// NUMBERS ARE COMPARED WITHIN ONE STREAM, since each starts again. Rows of two streams that
// were both deleted go by which was created later: 1 there was opened after 3 on the one
// before. At 0 a node re-anchored nothing, so whoever did is past it on any stream. A row
// that states no stream is weighed by its number, and a node that can't say where its rows are by where it last stood.
func (p pastRows) overtakenBy(at coord.DomainPosition) bool {
	switch at = at.LastPlace(); {
	case sameStream(at.StreamCreatedAt, p.created):
		return at.Generation > p.after()
	case !p.rebuilt:
		return false
	case at.StreamCreatedAt.IsZero() || sameStream(at.StreamCreatedAt, p.keyed):
		return at.Generation > p.own
	}
	return at.Generation > 0 && (p.own == 0 || at.StreamCreatedAt.After(p.keyed))
}

// reanchoredPeers names every peer that has already re-anchored this domain's
// stream past this node's rows, by where it stands or by the generation record of its
// that is among openers. One definition, because the permission check counts them and
// the refusal names them. Apart from them, further: who stands past the rows on a stream
// deleted since, and re-anchored nothing on the live one, the furthest first.
//
// A generation moves only by a reanchor or by adopting the snapshot of a node
// that ran one, so such a peer holds the fleet's history in it, whatever it
// applied since. A peer at this node's OWN generation is not one: a generation
// cannot say which stream a sequence is on, and every peer still on the lost
// stream stands there, so the most-caught-up rule weighs it instead
// ([statelog.ReanchorInputs]). Nor is an EVICTED peer ([stateLog.evictedOn]).
func reanchoredPeers(rows []coord.NodePositions, domain string, past pastRows, openers map[uint32]string,
	self string, evicted map[string]bool) (reanchored []string, further []statelog.FurtherPeer) {

	live, stands := map[string]bool{}, map[string]coord.DomainPosition{}
	for _, row := range rows {
		if at, runs := row.Domains[domain]; runs && past.overtakenBy(at) {
			live[row.NodeID], stands[row.NodeID] = sameStream(at.LastPlace().StreamCreatedAt, past.created), at.LastPlace()
		}
	}
	for _, writer := range openers {
		live[writer] = true
	}
	for _, node := range slices.Sorted(maps.Keys(live)) {
		switch {
		case node == "" || node == self || evicted[node]:
		case live[node]:
			reanchored = append(reanchored, node)
		default:
			// The number it opens next is one past its own.
			further = append(further, statelog.FurtherPeer{Node: node, Level: stands[node].Generation < past.own})
		}
	}
	slices.SortStableFunc(further, func(a, b statelog.FurtherPeer) int {
		switch at, by := stands[a.Node], stands[b.Node]; {
		case pastOf(at.Generation, at.StreamCreatedAt, past.created).overtakenBy(by):
			return 1
		case pastOf(by.Generation, by.StreamCreatedAt, past.created).overtakenBy(at):
			return -1
		}
		return 0
	})
	return reanchored, further
}
