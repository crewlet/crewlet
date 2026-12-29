package engine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
)

// EMAIL STOPS WHERE ITS LOG LOST RECORDS THAT A NODE HAD READ, as when the broker of a running fleet comes back from an
// older copy: one of them may have said that an answer was sent, or an email erased. The stop stands before this node
// writes that log again, so whichever way an operator goes on (a reanchor, an eviction, another node's rows) finds it.
//
// THE REGISTER REMEMBERS THE FINDING, and the record beside the stop the answer ([coord.EmailLoss]). A node's row says
// what it had read, also once the node is evicted or its rows are replaced, so every look asks the log for each of those
// records anew. A node that starts writes no email before its first look, which finds what it knew before.
//
// THE REFUSAL KEEPS THE EMAILS IN, so the stop can wait for a second look where the first may be wrong ([lossVerdict]).

// lookAgainAfter is how much later the second look comes at a log that ends too early: half a heartbeat, which the next
// one is past and one that something else wakes at once ([stateLog.heartbeatNudge]) is not.
const lookAgainAfter = statelog.PositionHeartbeat / 2

// lostEmail is what this node knows of records that the log of emails lost. The zero value has not looked, and refuses.
type lostEmail struct {
	// looking is held through a look, which asks the broker. unread is that the one before failed, and said that the
	// log names what was found.
	looking      sync.Mutex
	unread, said bool

	// mu is over what every write of an email asks, which so waits for no broker: whether this node writes them, and what
	// was found and is not answered. Only a look changes the two, and reads them without it.
	mu     sync.Mutex
	serves bool
	found  map[readRecord]foundLost
}

// readRecord names a record of the log of emails that a node had read: when the log was made, its number, and when the
// broker stored it, both instants in the microseconds that a row keeps.
type readRecord struct {
	log    int64
	seq    uint64
	stored int64
}

// storedAt is when the broker stored it.
func (r readRecord) storedAt() time.Time { return time.UnixMicro(r.stored).UTC() }

// recordReader is who had read a record: a node, whether it is this one and stands there, and whether it says itself that
// the log holds another in its place.
type recordReader struct {
	node          string
	own, diverged bool
}

// foundLost is a record that the log lost: who had read it, since when this node knows, and whether it is sure.
type foundLost struct {
	recordReader
	since time.Time
	sure  bool
}

// lossVerdict is what one look says of a record.
type lossVerdict int

const (
	// lossUnsaid is no sign. A trim took the record, or a damaged file, and then whoever lacks it goes no further
	// (loggap.go). Or it is of an earlier log, and this node's rows bring all that was read of that.
	lossUnsaid lossVerdict = iota
	// lossNone is that the log holds it, which alone ends a finding.
	lossNone
	// lossMaybe is that the log ends before it. A member of the broker's cluster that has just come to lead the log can
	// say so and be wrong, until it has caught up.
	lossMaybe
	// lossSure is another record in its place, or another log, which no reading makes up.
	lossSure
)

// recordsRead is every record that rows and own, where this node's rows stand, say was read of the log of emails.
func recordsRead(rows []coord.NodePositions, own coord.DomainPosition, node string) map[readRecord]recordReader {
	read := map[readRecord]recordReader{}
	add := func(by recordReader, log, stored time.Time, seq uint64) {
		// A CHECKPOINT WITHOUT AN INSTANT names no record: a reanchor put it where the log held none.
		if seq == 0 || log.IsZero() || stored.IsZero() {
			return
		}
		r := readRecord{log: log.UnixMicro(), seq: seq, stored: stored.UnixMicro()}
		if was, already := read[r]; already {
			by = recordReader{node: was.node, own: was.own || by.own, diverged: was.diverged || by.diverged}
		}
		read[r] = by
	}
	at := func(by recordReader, pos coord.DomainPosition) {
		pos = pos.Judged()
		add(by, pos.StreamCreatedAt, pos.CheckpointStoredAt, pos.Seq)
	}
	at(recordReader{node: node, own: true}, own)
	for _, row := range rows {
		if pos, runs := row.Domains[emaildomain.Domain{}.Name()]; runs {
			at(recordReader{node: row.NodeID, diverged: pos.LogDiverged}, pos)
			add(recordReader{node: row.NodeID}, pos.Stood.StreamCreatedAt, pos.Stood.StoredAt, pos.Stood.Seq)
		}
	}
	return read
}

// lookForLostEmail is a heartbeat's look at the log of emails, on what the heartbeat read of the register and of it. Of
// any other log it does nothing, nor without the register, which leaves things as the look before did.
func (s *stateLog) lookForLostEmail(ctx context.Context, running *runningLog, rows []coord.NodePositions, unread error,
	stats jetstream.LogStats) {

	if running.domain.Name() != (emaildomain.Domain{}).Name() || unread != nil {
		return
	}
	s.lostEmail.looking.Lock()
	defer s.lostEmail.looking.Unlock()
	s.looked(ctx, s.lookAt(ctx, running, rows, stats))
}

// lookBeforeWriting is this node's first look where a write comes before the first heartbeat's does. LOOKED FOR HERE,
// rather than refused until then: a server's first email after its start would be sent away.
func (s *stateLog) lookBeforeWriting() {
	running := s.Domain(emaildomain.Domain{}.Name())
	if running == nil || !errors.Is(s.lostEmail.refusal(), emailUnasked) {
		return
	}
	s.lostEmail.looking.Lock()
	defer s.lostEmail.looking.Unlock()
	if !errors.Is(s.lostEmail.refusal(), emailUnasked) {
		return // the heartbeat has looked meanwhile
	}
	// AS LONG AS A READ WAITS for the broker, since a write waits for this.
	ctx, cancel := context.WithTimeout(s.run, statelog.ReadBudget)
	defer cancel()
	rows, err := s.fleet.Positions(ctx)
	if err == nil {
		var stats jetstream.LogStats
		if stats, err = running.log.Stats(ctx); err == nil {
			err = s.lookAt(ctx, running, rows, stats)
		}
	}
	s.looked(s.run, err)
}

// lookAt asks the log for every record that a node had read, stops email for those it lost and nobody was told of, and
// lets this node write emails where there is none. Under lostEmail.looking.
func (s *stateLog) lookAt(ctx context.Context, running *runningLog, rows []coord.NodePositions, stats jetstream.LogStats) error {
	l := &s.lostEmail
	stance := running.runner.Stance()
	own := coord.DomainPosition{Seq: stance.At.Seq, StreamCreatedAt: stance.KeyedTo, CheckpointStoredAt: stance.StoredAt,
		OpenerSeq: stance.Opener.Seq, OpenerStoredAt: stance.Opener.StoredAt}
	read := recordsRead(rows, own, s.nodeID)
	own = own.Judged()
	for _, row := range rows {
		if at := row.Domains[running.domain.Name()]; at.Generation > stance.At.Generation && sameStream(at.StreamCreatedAt, stats.CreatedAt) {
			own = coord.DomainPosition{} // a reanchor of another node's rows passed these, which decide nothing any more
		}
	}
	for r, was := range l.found {
		// A ROW THAT SAYS IT NO MORE ends no finding.
		if _, says := read[r]; !says {
			read[r] = recordReader{node: was.node}
		}
	}
	lost, heldAll := map[readRecord]foundLost{}, l.said
	for r, by := range read {
		verdict, err := verdictOf(ctx, running, stats, own, r, by)
		if err != nil {
			return err
		}
		is, before := l.found[r]
		if verdict == lossNone || verdict == lossUnsaid && !before {
			continue
		}
		if !before {
			is.since = time.Now()
		}
		is.recordReader, is.sure = by, is.sure || verdict == lossSure
		lost[r], heldAll = is, heldAll && !before
	}
	if heldAll {
		l.said = false
		log.WarnContext(ctx, "email_log_lost_records_cleared", "node", s.nodeID, "domain", running.domain.Name(), "last_seq", stats.LastSeq,
			"detail", "the log of the agents' emails holds the records after all that it seemed to have lost: a member of the "+
				"broker's cluster had not caught up. Email isn't stopped for it")
	}
	if len(lost) == 0 {
		l.set(true, nil)
		return nil
	}
	told, err := s.fleet.EmailLoss(ctx)
	if err != nil {
		l.set(false, lost)
		return fmt.Errorf("engine: read which losses of the log of emails the company was told of: %w", err)
	}
	for r, is := range lost {
		// A NODE THAT HAD NO EMAIL ITSELF can't speak for one whose own rows hold what was lost.
		if told.Covers(r.storedAt()) && (told.Stopped || !is.own) {
			delete(lost, r)
		}
	}
	if len(lost) > 0 {
		l.set(false, lost)
		return s.answerLostEmail(ctx, running, stance, stats, lost)
	}
	if !l.serves {
		if arrived, readErr := s.stopArrived(ctx); readErr != nil || !arrived {
			return readErr
		}
	}
	l.set(true, nil)
	return nil
}

// verdictOf is what the log, whose ends stats reads, says of r, which by had read. own is where this node's rows stand,
// zero where they decide nothing.
func verdictOf(ctx context.Context, running *runningLog, stats jetstream.LogStats, own coord.DomainPosition, r readRecord,
	by recordReader) (lossVerdict, error) {

	switch live := stats.CreatedAt.UnixMicro(); {
	case r.log > live:
		// AN OLDER LOG CAME BACK, from before the one that r was on.
		return lossSure, nil
	case r.log < live:
		// A LOG MADE ANEW gets what the rows bring that it is re-anchored on. These lack what was read after them.
		if r.log == own.StreamCreatedAt.UnixMicro() && r.stored > own.CheckpointStoredAt.UnixMicro() {
			return lossSure, nil
		}
		return lossUnsaid, nil
	case by.diverged:
		return lossSure, nil
	case r.seq < stats.FirstSeq:
		return lossUnsaid, nil
	}
	_, _, stored, held, err := running.log.At(ctx, r.seq)
	switch {
	case err != nil:
		return lossUnsaid, fmt.Errorf("engine: ask the log of emails for its record %d, which node %s had read: %w", r.seq, by.node, err)
	case held && stored.UnixMicro() == r.stored:
		return lossNone, nil
	case held:
		return lossSure, nil
	case r.seq > stats.LastSeq:
		return lossMaybe, nil
	}
	return lossUnsaid, nil
}

// answerLostEmail has email stopped for lost, once a finding among them is sure or was made twice, or writes down that
// there is none to stop. This node goes on refusing until the look after it, which finds that its own copy says so too.
func (s *stateLog) answerLostEmail(ctx context.Context, running *runningLog, stance statelog.Stance, stats jetstream.LogStats,
	lost map[readRecord]foundLost) error {

	holds, err := s.emailHeld(ctx, running.log)
	if err == nil && !holds && !statelog.Replayable(stance.At.Seq, stats.FirstSeq) {
		err = errors.New("engine: this node's rows lack records that a trim removed from the log of emails, so whether there is an " +
			"email isn't known before it has another node's")
	}
	if err != nil || holds {
		s.sayLost(ctx, running, stats, lost)
	}
	if err != nil {
		return err
	}
	due := !holds
	for _, is := range lost {
		due = due || is.sure || time.Since(is.since) >= lookAgainAfter
	}
	if !due {
		return nil
	}
	loss, err := lossOf(ctx, running, stats, lost)
	if err != nil {
		return err
	}
	loss.Stopped = holds
	if holds {
		if _, err = stopEmailAnew(ctx, s.fleet, lossStops(loss)); err != nil {
			return fmt.Errorf("engine: stop email for what its log lost: %w", err)
		}
	}
	if err = tellEmailLoss(ctx, s.fleet, loss); err == nil && !holds {
		s.lostEmail.set(true, nil)
	}
	return err
}

// lossOf is the run of records that running's log lost: up to the newest of lost, from after the newest one that the log
// kept from before the oldest.
func lossOf(ctx context.Context, running *runningLog, stats jetstream.LogStats, lost map[readRecord]foundLost) (coord.EmailLoss, error) {
	oldest, newest := int64(math.MaxInt64), int64(math.MinInt64)
	for r := range lost {
		oldest, newest = min(oldest, r.stored), max(newest, r.stored)
	}
	seq, _, since, err := running.log.Since(ctx, time.UnixMicro(oldest))
	if !since {
		seq = stats.LastSeq + 1
	}
	var after time.Time
	if err == nil {
		after, _, err = running.log.Before(ctx, seq)
	}
	if err != nil {
		return coord.EmailLoss{}, fmt.Errorf("engine: read what the log of emails kept from before its loss: %w", err)
	}
	return coord.EmailLoss{After: after, Upto: time.UnixMicro(newest).UTC()}, nil
}

// tellEmailLoss writes down that loss is answered, beside what was before it.
func tellEmailLoss(ctx context.Context, fleet coord.EmailStops, loss coord.EmailLoss) error {
	for {
		told, err := fleet.EmailLoss(ctx)
		next := told.With(loss)
		if err == nil && next.After.Equal(told.After) && next.Upto.Equal(told.Upto) && next.Stopped == told.Stopped {
			return nil
		}
		written := false
		if err == nil {
			written, err = fleet.SetEmailLoss(ctx, next)
		}
		if err != nil {
			return fmt.Errorf("engine: write down which loss of the log of emails the company was told of: %w", err)
		}
		if written {
			return nil
		}
	}
}

// stopArrived is whether this node's own copy of the stop is what the store holds, or none stands. An email goes by the
// copy ([Engine.emailOn]), which a node that had lost the store can hold for longer than the refusal.
func (s *stateLog) stopArrived(ctx context.Context) (bool, error) {
	if s.emailStopped == nil {
		return true, nil
	}
	stop, stands, err := s.fleet.EmailStop(ctx)
	if err != nil {
		return false, fmt.Errorf("engine: read the stop of email: %w", err)
	}
	copied, _ := s.emailStopped()
	return !stands || copied != nil && copied.Version == stop.Version, nil
}

// emailLogLost opens why a loss stops email: after is when the last record was stored that the log kept, zero for none.
func emailLogLost(after time.Time) string {
	what := "The broker came back without the agents' email log, which began anew. "
	if !after.IsZero() {
		what = "The broker came back from an older copy, whose email log ends on " + after.UTC().Format("2 January 2006, 15:04 UTC") + ". "
	}
	return what + mayGoOutAgain
}

// lossStops is the stop for loss over whatever stands ([stopEmailAnew]): the engine's own gains it ([lostAgain]), and a
// person's gives way.
func lossStops(loss coord.EmailLoss) func(coord.EmailStop) coord.EmailStop {
	return func(stood coord.EmailStop) coord.EmailStop {
		says := emailLogLost(loss.After)
		switch {
		case stood.ByKind != iam.ActorSystem:
			return coord.EmailStop{By: engineActor, ByKind: iam.ActorSystem, Reason: says + thenResume(stood)}
		case strings.HasPrefix(stood.Reason, says) && !loss.Upto.After(stood.At):
			// ANOTHER NODE STOPPED IT for this very loss, or this one did before it could write that down.
			return stood
		}
		return lostAgain(stood, byBroker, loss.Upto)
	}
}

// emailIdentity is what the log of emails refuses a write over: what its runner does, and what the log lost while email
// isn't stopped for it.
type emailIdentity struct {
	*statelog.Runner
	log *stateLog
}

// identityFor is what a write of domain is refused over.
func (s *stateLog) identityFor(domain statelog.Domain, runner *statelog.Runner) statelog.Identity {
	if domain.Name() == (emaildomain.Domain{}).Name() && s.fleet != nil {
		return emailIdentity{Runner: runner, log: s}
	}
	return runner
}

// Truncated is [statelog.Identity]'s, which every write of the log but a node gate asks.
func (i emailIdentity) Truncated() error {
	if err := i.Runner.Truncated(); err != nil {
		return err
	}
	i.log.lookBeforeWriting()
	return i.log.lostEmail.refusal()
}

// writesRefused is why running's writes are refused until an operator has decided about its log or, on the log of emails,
// email is stopped for what it lost. A look not made yet refuses none, since the write makes it.
func (s *stateLog) writesRefused(running *runningLog) error {
	err := running.runner.Truncated()
	if err == nil && s.fleet != nil && running.domain.Name() == (emaildomain.Domain{}).Name() {
		if refused := s.lostEmail.refusal(); !errors.Is(refused, emailUnasked) {
			return refused
		}
	}
	return err
}

// emailRefused is why this node writes no email while its log lost records: a refusal as one over what a peer's rows hold.
type emailRefused string

func (r emailRefused) Error() string { return string(r) }

// Is has it cross to another node as that one does.
func (emailRefused) Is(target error) bool { return target == statelog.ErrLogTruncated }

const (
	emailUnasked emailRefused = "engine: this node has yet to ask the log of the agents' emails for the records that a node had read"
	emailGoesOn  emailRefused = "engine: the log of the agents' emails lost records that a node had read, and email isn't stopped for it yet"
)

// refusal is why this node writes no email, nil where it does.
func (l *lostEmail) refusal() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case l.serves:
		return nil
	case len(l.found) == 0:
		return emailUnasked
	}
	return emailGoesOn
}

// set has this node write emails or not, over what was found and is not answered.
func (l *lostEmail) set(serves bool, found map[readRecord]foundLost) {
	l.said = l.said && !serves
	l.mu.Lock()
	defer l.mu.Unlock()
	l.serves, l.found = serves, found
}

// sayLost names what was found, once until this node writes emails again.
func (s *stateLog) sayLost(ctx context.Context, running *runningLog, stats jetstream.LogStats, lost map[readRecord]foundLost) {
	if s.lostEmail.said {
		return
	}
	s.lostEmail.said = true
	var newest readRecord
	for r := range lost {
		if r.stored > newest.stored {
			newest = r
		}
	}
	log.ErrorContext(ctx, "email_log_lost_records", "node", s.nodeID, "domain", running.domain.Name(),
		"seq", newest.seq, "stored_at", rfc3339(newest.storedAt()), "read_by", lost[newest].node, "last_seq", stats.LastSeq,
		"detail", "the log of the agents' emails lost records that a node had read, as when its broker comes back from an older copy, "+
			"and one of them may have said that an answer was sent. This node writes no email until the company's email is stopped "+
			"for it (`email_stopped`). Where the log only ends too early, it looks once more first, with its next heartbeat")
}

// looked ends a look: one that failed has the next write ask again before it, as a start does, or a verdict that the
// runner reached meanwhile could lift with nothing in its place. It is named once until one succeeds.
func (s *stateLog) looked(ctx context.Context, err error) {
	l := &s.lostEmail
	if err != nil {
		l.set(false, l.found)
	}
	if err != nil && !l.unread && ctx.Err() == nil {
		log.WarnContext(ctx, "email_log_unjudged", "node", s.nodeID, "error", err.Error(),
			"detail", "this node could not ask whether the log of the agents' emails lost records that a node had read, or could not "+
				"stop email for those it lost. It writes none until it can, and tries again with every heartbeat")
	}
	l.unread = err != nil
}

// lostEmailToo is what the line that names the ways on after a loss adds for the log of emails.
func lostEmailToo(domain string) string {
	if domain != (emaildomain.Domain{}).Name() {
		return ""
	}
	return ". Whichever it is, the company's email is stopped first (`email_stopped`) if it has any, and until then this node writes none"
}

// emailRowsUntold is what the rows at cp hold of the log of emails that it lost and nobody was told of, nil for any other
// log. NO SNAPSHOT REPLACES THEM, an evicted node's neither, since they are what shows the loss: this node comes up on
// them, and its heartbeats see to it.
func (s *stateLog) emailRowsUntold(ctx context.Context, domain statelog.Domain, log *jetstream.DomainLog, stats jetstream.LogStats,
	cp statelog.Checkpoint) (*statelog.LostRows, error) {

	stored := cp.Judged().StoredAt
	if domain.Name() != (emaildomain.Domain{}).Name() || stored.IsZero() || !sameStream(cp.KeyedTo, stats.CreatedAt) {
		return nil, nil
	}
	lost, err := statelog.RowsTheLogLost(ctx, log, s.db, stats.CreatedAt,
		statelog.LogEnds{First: stats.FirstSeq, Last: stats.LastSeq}, cp, s.trimWord(domain))
	if err != nil || lost == nil {
		return nil, err
	}
	told, err := s.fleet.EmailLoss(ctx)
	if err != nil || told.Stopped && told.Covers(stored) {
		return nil, err
	}
	held, err := s.emailHeld(ctx, log)
	if err != nil || !held {
		return nil, err
	}
	return lost, nil
}
