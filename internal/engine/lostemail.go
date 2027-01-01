package engine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
)

// EMAIL STOPS WHERE ITS LOG LOST RECORDS THAT A NODE HAD READ, as when the broker of a running fleet comes back from an
// older copy: one of them may have said that an answer was sent, or an email erased. The stop stands before this node
// writes that log again, so whichever way an operator goes on (a reanchor, an eviction, another node's rows) finds it.
//
// THE REGISTER REMEMBERS WHAT A NODE HAD READ, and the record beside the stop which losses are answered
// ([coord.EmailLosses]). So every look asks the log for each of those records anew, and a node that starts, and writes no
// email before its first look, finds what it knew before. ONE LIMIT: the row of a node that runs says it only until the
// node reads a newer record, as an eviction's, which is written while emails are refused. From then on a loss that isn't
// answered yet is known to the nodes that found it and to nobody after them.

// lookAgainAfter is how much later the second look comes at a log that ends too early: half a heartbeat, which the next
// one is past and one that something else wakes at once ([stateLog.heartbeatNudge]) is not.
const lookAgainAfter = statelog.PositionHeartbeat / 2

// rowsAnewAfter is how long looks have to succeed again, after one that failed or that met a register older than this node
// had left it ([stateLog.registerWentBack]), before one that finds nothing counts. THE REGISTER COMES BACK WITH THE BROKER
// and can be as old as its copy. By then every node that runs has said anew what it had read: within a heartbeat, and half
// a one for whoever reached the broker later.
const rowsAnewAfter = statelog.PositionHeartbeat + lookAgainAfter

// lostEmail is what this node knows of records that the log of emails lost. The zero value has not looked, and refuses.
type lostEmail struct {
	// wrote is what this node's row in the register says of when it was written, once the store has taken it, zero before
	// the first. Under [stateLog.publishing].
	wrote time.Time

	// looking is held through a look, which asks the broker, and is over what one look keeps for the next: what the log
	// lost and email isn't stopped for, whether the engine's log names it, whether the last look failed, and since when
	// they succeed again, zero once they have for [rowsAnewAfter].
	looking sync.Mutex
	found   map[readRecord]foundLost
	said    bool
	unread  bool
	again   time.Time
	// now is the clock that looks go by, nil for the machine's. A case holds its own.
	now func() time.Time

	// mu is over what every write of an email asks. No look holds it while it asks the broker, so no write waits for one:
	// whether this node has looked, why it writes no email, nil where it does, and what is closed for whoever waits for the
	// first look, nil while nobody does.
	mu     sync.Mutex
	looked bool
	why    error
	first  chan struct{}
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
	// lossUnsaid is no sign. A trim took the record, or a file of the broker's is damaged, whether it says so or not, and
	// whoever lacks the record then goes no further (loggap.go). Or it is of an earlier log, and this node's rows bring all
	// that was read of that.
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

// lookForLostEmail is a heartbeat's look at the log of emails, on what the heartbeat read of the register and of the log.
// unread is why it could not read one of the two. Of any other log it does nothing.
func (s *stateLog) lookForLostEmail(ctx context.Context, running *runningLog, rows []coord.NodePositions,
	stats jetstream.LogStats, unread error) {

	if running.domain.Name() != (emaildomain.Domain{}).Name() {
		return
	}
	l := &s.lostEmail
	l.looking.Lock()
	defer l.looking.Unlock()
	why := unread
	if why == nil {
		if l.unread || s.registerWentBack(rows) {
			l.again = l.clock()
		}
		why = s.lookAt(ctx, running, rows, stats)
	}
	failed := why != nil && !errors.Is(why, errRowsAwaited) && !errors.As(why, new(emailGoesOn))
	if failed {
		if !l.unread && ctx.Err() == nil {
			log.WarnContext(ctx, "email_log_unjudged", "node", s.nodeID, "error", why.Error(),
				"detail", "this node could not ask whether the log of the agents' emails lost records that a node had read, or could "+
					"not stop email for those it lost. It tries again with every heartbeat, and writes no email before it could and "+
					"every node has said anew what it had read")
		}
		l.again = time.Time{}
		if len(l.found) > 0 {
			why = emailGoesOn{over: why}
		} else {
			why = fmt.Errorf("engine: this node can't tell whether the log of the agents' emails lost records that a node had read: %w", why)
		}
	}
	l.unread = failed
	l.conclude(why)
}

// registerWentBack is whether rows are older than what this node wrote into the register last, as where its broker came back
// from an older copy between two beats, neither of which failed.
func (s *stateLog) registerWentBack(rows []coord.NodePositions) bool {
	own := slices.IndexFunc(rows, func(row coord.NodePositions) bool { return row.NodeID == s.nodeID })
	return !s.lostEmail.wrote.IsZero() && (own < 0 || rows[own].At.Before(s.lostEmail.wrote))
}

// lookAt asks the log for every record that a node had read, has email stopped for those it lost and nobody was told of,
// and answers why this node writes no email yet, nil where it does. Under lostEmail.looking.
func (s *stateLog) lookAt(ctx context.Context, running *runningLog, rows []coord.NodePositions, stats jetstream.LogStats) error {
	l := &s.lostEmail
	stance := running.runner.Stance()
	if stance.Unread != nil {
		return stance.Unread
	}
	own := coord.DomainPosition{Seq: stance.At.Seq, StreamCreatedAt: stance.KeyedTo, CheckpointStoredAt: stance.StoredAt,
		OpenerSeq: stance.Opener.Seq, OpenerStoredAt: stance.Opener.StoredAt}
	read := recordsRead(rows, own, s.nodeID)
	own = own.Judged()
	for _, row := range rows {
		if at := row.Domains[running.domain.Name()].LastPlace(); at.Generation > stance.At.Generation && sameStream(at.StreamCreatedAt, stats.CreatedAt) {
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
			is.since = l.clock()
		}
		is.recordReader, is.sure = by, verdict == lossSure
		lost[r], heldAll = is, heldAll && !before
	}
	if heldAll {
		log.WarnContext(ctx, "email_log_lost_records_cleared", "node", s.nodeID, "domain", running.domain.Name(), "last_seq", stats.LastSeq,
			"detail", "the log of the agents' emails holds the records after all that it seemed to have lost: a member of the "+
				"broker's cluster had not caught up. Email isn't stopped for it")
	}
	l.said = l.said && !heldAll
	if l.found = lost; len(lost) > 0 {
		told, err := s.fleet.EmailLosses(ctx)
		if err != nil {
			return fmt.Errorf("engine: read which losses of the log of emails the company was told of: %w", err)
		}
		for r, is := range lost {
			// A NODE THAT HAD NO EMAIL ITSELF can't speak for one whose own rows hold what was lost.
			if answered, stopped := told.Answered(r.storedAt()); stopped || answered && !is.own {
				delete(lost, r)
			}
		}
	}
	if len(lost) > 0 {
		l.conclude(emailGoesOn{}) // before the stop stands, which takes its time
		answered, err := s.answerLostEmail(ctx, running, stance, stats, lost)
		if err != nil {
			return err
		}
		if !answered {
			return emailGoesOn{}
		}
	}
	l.found, l.said = nil, false
	// EMAIL GOES BY THIS NODE'S COPY of the stop ([Engine.emailOn]), which a watch keeps. The store it watches comes back
	// with the broker too, so each look takes what the store says now.
	if s.readEmailStop != nil {
		if err := s.readEmailStop(ctx); err != nil {
			return err
		}
	}
	if !l.again.IsZero() && l.clock().Sub(l.again) < rowsAnewAfter {
		return errRowsAwaited
	}
	l.again = time.Time{}
	return nil
}

// verdictOf asks the log of emails what became of r, which by had read. stats has the log's ends, and own is where this
// node's rows stand, zero where they decide nothing.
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
	case errors.Is(err, jsapi.ErrUnread):
		return lossUnsaid, nil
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
// there is none to stop, and answers whether it did either.
func (s *stateLog) answerLostEmail(ctx context.Context, running *runningLog, stance statelog.Stance, stats jetstream.LogStats,
	lost map[readRecord]foundLost) (answered bool, err error) {

	holds, err := s.emailHeld(ctx, running.log)
	if err == nil && !holds && !statelog.Replayable(stance.At.Seq, stats.FirstSeq) {
		err = errors.New("engine: this node's rows lack records that a trim removed from the log of emails, so whether there is an " +
			"email isn't known before it has another node's")
	}
	if err != nil || holds {
		s.sayLost(ctx, running, stats, lost)
	}
	if err != nil {
		return false, err
	}
	due := !holds
	for _, is := range lost {
		due = due || is.sure || s.lostEmail.clock().Sub(is.since) >= lookAgainAfter
	}
	if !due {
		return false, nil
	}
	loss, err := lossOf(ctx, running, stats, lost)
	if err != nil {
		return false, err
	}
	loss.Stopped = holds
	if holds {
		if _, err = stopEmailAnew(ctx, s.fleet, lossStops(loss)); err != nil {
			return false, fmt.Errorf("engine: stop email for what its log lost: %w", err)
		}
	}
	err = tellEmailLoss(ctx, s.fleet, loss)
	return err == nil, err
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

// tellEmailLoss writes down that loss is answered, beside those before it.
func tellEmailLoss(ctx context.Context, fleet coord.EmailStops, loss coord.EmailLoss) error {
	for {
		told, err := fleet.EmailLosses(ctx)
		next, written := told.With(loss), false
		if err == nil {
			if slices.Equal(next.Runs, told.Runs) {
				return nil
			}
			written, err = fleet.SetEmailLosses(ctx, next)
		}
		if err != nil {
			return fmt.Errorf("engine: write down which loss of the log of emails the company was told of: %w", err)
		}
		if written {
			return nil
		}
	}
}

// emailLogLost opens why a loss stops email: after is when the last record was stored that the log kept, zero for none.
func emailLogLost(after time.Time) string {
	what := "The broker came back without the agents' email log, which began anew. "
	if !after.IsZero() {
		what = "The broker came back from an older copy whose email log ends on " + after.UTC().Format("2 January 2006, 15:04 UTC") + ". "
	}
	return what + mayGoOutAgain
}

// lossStops is the stop for loss over whatever stands ([stopEmailAnew]): the engine's own gains it ([lostAgain]), and a
// person's gives way.
func lossStops(loss coord.EmailLoss) func(coord.EmailStop) coord.EmailStop {
	return func(stood coord.EmailStop) coord.EmailStop {
		switch {
		case stood.ByKind != iam.ActorSystem:
			stood = coord.EmailStop{By: engineActor, ByKind: iam.ActorSystem, Reason: emailLogLost(loss.After) + thenResume(stood)}
		case stood.Lost.Holds(loss):
			// ANOTHER NODE STOPPED IT for this very loss, or this one did before it could write that down.
			return stood
		default:
			stood = lostAgain(stood, byBroker, time.Now())
		}
		stood.Lost = loss
		return stood
	}
}

// emailIdentity is what the log of emails refuses a write over: what its runner does, and what the log lost while email
// isn't stopped for it, or while this node can't tell.
type emailIdentity struct {
	*statelog.Runner
	log *stateLog
}

// identityFor is what a write of domain is refused over.
func (s *stateLog) identityFor(domain statelog.Domain, runner *statelog.Runner) statelog.Identity {
	var by statelog.Identity = runner
	if domain.Name() == (emaildomain.Domain{}).Name() && s.fleet != nil {
		by = emailIdentity{Runner: runner, log: s}
	}
	return heldIdentity{Identity: by, unverified: func() bool {
		running := s.Domain(domain.Name())
		return running != nil && running.unverified.Load()
	}}
}

// heldIdentity refuses a write too while the rows that it would be decided from were held against no record of
// their log ([runningLog.unverified]), as no read is served of them. The broker's own check of the sequence a write
// expects is not enough: a log that came back from an older copy may hold another record at just that one.
type heldIdentity struct {
	statelog.Identity
	unverified func() bool
}

// Truncated is [statelog.Identity]'s.
func (i heldIdentity) Truncated() error {
	if err := i.Identity.Truncated(); err != nil {
		return err
	}
	if i.unverified() {
		return errUnverified
	}
	return nil
}

// Truncated is [statelog.Identity]'s, which every write of the log but a node gate asks.
func (i emailIdentity) Truncated() error {
	if err := i.Runner.Truncated(); err != nil {
		return err
	}
	return i.log.lostEmail.refusal()
}

// writesRefused is why running's writes are refused while its reads are served, nil where they are not: the log lost what a
// node had read, and an operator hasn't decided about it or, on the log of emails, email isn't stopped for it. Or this node
// can't ask the log of emails. A node that has yet to look refuses nobody, since a write waits for its look.
func (s *stateLog) writesRefused(running *runningLog) *statelog.DomainRefusal {
	refused := running.runner.Truncated()
	if refused == nil && s.fleet != nil && running.domain.Name() == (emaildomain.Domain{}).Name() {
		if refused = s.lostEmail.refusal(); errors.Is(refused, errEmailUnasked) {
			return nil
		}
	}
	if refused == nil {
		return nil
	}
	return &statelog.DomainRefusal{Code: string(statelog.TruncatedReason(refused)), Detail: refused.Error()}
}

var (
	errEmailUnasked = errors.New("engine: this node has yet to ask the log of the agents' emails for the records that a node had read")
	errRowsAwaited  = errors.New("engine: this node has only just reached the company's storage again, and waits for every node to " +
		"say anew what it had read of the log of the agents' emails")
)

// emailGoesOn is that the log of emails lost records that a node had read and email isn't stopped for it yet, over what if
// that failed. A REFUSAL AS ONE OVER WHAT A PEER'S ROWS HOLD, and it crosses to another node as that one does.
type emailGoesOn struct{ over error }

func (e emailGoesOn) Error() string {
	const says = "engine: the log of the agents' emails lost records that a node had read, and email isn't stopped for it yet"
	if e.over != nil {
		return says + ": " + e.over.Error()
	}
	return says
}

func (e emailGoesOn) Unwrap() error { return e.over }

func (emailGoesOn) Is(target error) bool { return target == statelog.ErrLogTruncated }

// clock is what time it is for a look.
func (l *lostEmail) clock() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
}

// refusal is why this node writes no email, nil where it does.
func (l *lostEmail) refusal() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.looked {
		return errEmailUnasked
	}
	return l.why
}

// conclude has this node write emails, or none over why.
func (l *lostEmail) conclude(why error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.looked, l.why = true, why; l.first != nil {
		close(l.first)
		l.first = nil
	}
}

// firstLook waits until this node has looked, or ctx ends. The heartbeat looks as the node starts, and a server's first
// email that comes before it would be sent away.
func (l *lostEmail) firstLook(ctx context.Context) error {
	l.mu.Lock()
	if !l.looked && l.first == nil {
		l.first = make(chan struct{})
	}
	first := l.first
	l.mu.Unlock()
	if first == nil {
		return nil
	}
	select {
	case <-first:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%w: %w", errEmailUnasked, ctx.Err())
	}
}

// sayLost names what was found, once until it is answered.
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
	told, err := s.fleet.EmailLosses(ctx)
	if err != nil {
		return nil, err
	}
	if _, stopped := told.Answered(stored); stopped {
		return nil, nil
	}
	held, err := s.emailHeld(ctx, log)
	if err != nil || !held {
		return nil, err
	}
	return lost, nil
}
