package statelog

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// BarrierKind is the subject kind of the one subject that names no object.
//
// It is a kind anyway because an applier faults on a kind it has no case for:
// a domain that forgot the barrier stops at the first linearizable read rather
// than skipping a record it does not know.
const BarrierKind = "barrier"

// FrameworkScope is the one-byte scope every FRAMEWORK record declares: one
// that writes no domain row on any node (the barrier, [TrimmedKind]).
//
// It intersects no read's closure, since such a record makes nothing stale; a
// scope overlapping a real object would make every read of it wait behind the
// record, and every linearizable read behind its own barrier. One sentinel for
// them all, not one each: each new one-byte path is another chance to collide
// with a domain's scope alphabet (the tracker's whole-domain path is `t`).
const FrameworkScope = "s"

// ReadIndex is the framework's own: what makes a position authoritative is a
// fact about the BROKER, not about any domain.
//
// It appends a barrier rather than asking for the cluster leader, which a
// member answers from its own memory, so an isolated former leader names
// itself with a stale last sequence. A PubAck at N proves N committed: by a
// quorum, acknowledged from the apply path by that term's leader, on several
// members; by the sole member, on disk under an always-fsync, on one. So an
// unconfirmed barrier is a missed quorum on several members but the member's
// own stalled write on one, and the index counts its log's members
// ([ReadIndex.unconfirmed]).
type ReadIndex struct {
	log     Appender
	stream  string
	subject string
	domain  string
	encode  func(Envelope) ([]byte, error)
	gen     func() uint32
	metrics *metrics.Recorder

	// members is how many members store the log, read at each refusal rather
	// than at build: an operator may re-replicate a stream under a running node.
	members func() int

	// admission holds barriers out of the log's gate reserve like any
	// ordinary append: they go on as long as reads do, and would spend the
	// room kept for an eviction.
	admission Admission

	mu sync.Mutex
	// inflight is the append running, if any; Read says who may join it.
	inflight *barrierRun
	// last is the newest append that committed, and reached when one last showed
	// a position asked about to be on the log ([ReadIndex.Beyond]).
	last    *barrierRun
	reached time.Time
}

// barrierRun is one in-flight barrier append and everybody waiting on it.
type barrierRun struct {
	started time.Time
	done    chan struct{}
	seq     uint64
	gen     uint32
	err     error
	// leaderless is the last answer that the log had no leader while the
	// run waits an election out, nil once anything else answered: what a
	// reader that leaves mid-run is told ([ReadIndex.Read]).
	leaderless atomic.Pointer[error]
}

// SoloBarrierBudget bounds a barrier on a log ONE member stores, where no
// election is involved.
//
// Five seconds is two orders of magnitude past a healthy barrier's p99 (3.6 ms
// measured), so a barrier still uncommitted is the member's own stalled write,
// `broker_stalled` ([ReadIndex.unconfirmed]). Not lengthened for a stalling disk:
// a budget that outlasts one holds every linearizable read on the node as long,
// where a refusal naming the stall is one its caller can act on.
const SoloBarrierBudget = 5 * time.Second

// ElectionBarrierBudget bounds a barrier on a log SEVERAL members store: one
// election of the log's leader at the pinned broker's raft settings
// ([jsprovision.Election]: the 9 s longest election timeout, server/raft.go:329,
// and the new leader's first 1 s heartbeat, raft.go:332), waited out inside it,
// against 42–62 ms for a healthy barrier there. A barrier uncommitted past it
// is `no_quorum`.
const ElectionBarrierBudget = jsprovision.Election

// barrierBudget is the budget of a barrier on a log members store.
func barrierBudget(members int) time.Duration {
	if members > 1 {
		return ElectionBarrierBudget
	}
	return SoloBarrierBudget
}

// NewReadIndex builds the read index of the log spec names, appending to its
// own barrier subject. One per log, single-flighted per log: a barrier proves
// one stream's end, so a reader of one log never waits on another's append.
//
// signer is the domain's fleet keyring signer: a barrier is signed like any
// record. members is how many members store the log as its broker last
// reported it (the stream's own replication factor, never Tier A's floor),
// which decides what an unconfirmed barrier means ([ReadIndex]). admission
// is the log's gate reserve ([Reserve]), the one its other ordinary appends
// on this node pass: required of a domain that keeps one, refused on one
// that keeps none.
func NewReadIndex(d Domain, spec StreamSpec, log Appender, members func() int, signer *recordseal.Signer,
	admission Admission, encode func(Envelope) ([]byte, error), gen func() uint32,
	rec *metrics.Recorder) (*ReadIndex, error) {
	if err := spec.Instantiates(d); err != nil {
		return nil, err
	}
	if members == nil {
		return nil, fmt.Errorf("statelog: read index for %q has no member count, and "+
			"a barrier that did not commit means something different on one member",
			d.Name())
	}
	// SIGNED: an unsigned barrier would let anything the broker admits
	// satisfy a linearizable read's proof of quorum.
	signed, err := signing(log, signer, d.Name())
	if err != nil {
		return nil, err
	}
	if encode == nil {
		return nil, fmt.Errorf("statelog: read index for %q has no encoder", d.Name())
	}
	switch {
	case ReservationOf(d).Kept && admission == nil:
		return nil, fmt.Errorf("statelog: read index for %q has no admission, so "+
			"its barriers would fill the gate reserve an eviction needs", d.Name())
	case !ReservationOf(d).Kept && admission != nil:
		return nil, fmt.Errorf("statelog: read index for %q was given an "+
			"admission, and its log keeps no gate reserve", d.Name())
	}
	if gen == nil {
		return nil, fmt.Errorf("statelog: read index for %q has no generation source", d.Name())
	}
	return &ReadIndex{
		log:       signed,
		stream:    spec.Name,
		subject:   wireSubject(spec.SubjectPrefix, Subject{Kind: BarrierKind}),
		domain:    d.Name(),
		encode:    encode,
		gen:       gen,
		metrics:   rec,
		members:   members,
		admission: admission,
	}, nil
}

// unconfirmed is what a barrier on this log that did not commit is refused
// as; ranOut is whether its wait ran out of time (its budget, or what its
// asker's attempt left) rather than ending on an error.
//
// On several members it is `no_quorum` however it ended: a majority did not
// commit it in time, or no leader answered. On one it never is, since no
// majority or election is involved and [ElectionRetryHint] describes nothing:
// a timeout is the member's own stalled write (`broker_stalled`), an error
// first a broker that did not answer (`broker_unreachable`).
func (r *ReadIndex) unconfirmed(ranOut bool) ReadRefusal {
	switch {
	case r.members() > 1:
		return RefuseNoQuorum
	case ranOut:
		return RefuseBrokerStalled
	}
	return RefuseBrokerUnreachable
}

// Read returns the read index a linearizable read rests on: the position of a
// barrier the broker committed after the caller arrived. The read then waits
// for every row-writing record before it ([Reader.Read]) and for no barrier,
// which writes no row and is reached once decoded ([Runner.Reached]).
//
// Readers coalesce onto one append, but each may use only an append that
// STARTED AFTER IT ARRIVED: one already in flight bounds nothing it asked
// about, and would answer a stale position with a quorum's authority. So a
// caller arriving mid-flight waits that run out and takes the next. Its
// arrival is taken once, never on waking: retaken, every waiter but the first
// went round again (TestReadersThatArriveDuringOneBarrierAreServedByTheNext).
func (r *ReadIndex) Read(ctx context.Context) (Position, error) {
	return r.since(ctx, time.Now())
}

// since is [ReadIndex.Read] for a caller that arrived at arrived.
func (r *ReadIndex) since(ctx context.Context, arrived time.Time) (Position, error) {
	for {
		run, mine := r.claim()
		if mine {
			r.run(ctx, run)
		}
		select {
		case <-ctx.Done():
			if answer := run.leaderless.Load(); answer != nil {
				return Position{}, &jsprovision.NoLeader{Group: r.stream, Answer: *answer, Err: ctx.Err()}
			}
			return Position{}, ctx.Err()
		case <-run.done:
		}
		if run.err != nil {
			return Position{}, run.err
		}
		if !run.started.Before(arrived) {
			return Position{Stream: r.stream, Generation: run.gen, Seq: run.seq}, nil
		}
		// The run started before we arrived, so it bounds nothing for this
		// reader; the next starts after this one ended.
	}
}

// End is the last record the log held as the caller arrived, or one that came right after:
// the one before the barrier [ReadIndex.Read] answers. Whatever is decided on rows that no
// [Reader.Read] hands over waits for it: a write ([Request.WholeLog]), an engine's own check
// ([Reader.End]).
func (r *ReadIndex) End(ctx context.Context) (Position, error) {
	at, err := r.Read(ctx)
	if err != nil {
		return Position{}, err
	}
	return waitsThrough(at), nil
}

// EndCheckInterval is how long [ReadIndex.Beyond] appends nothing after it found
// a position on the log: a node that only lags is behind the next question's
// position too, and each append would add to what it owes. A MINUTE: a node
// lagging all day appends [EndChecksPerDay], some 400 KiB of a log whose ceiling
// is never below 64 MiB, and a log that loses its end just after is found then.
const EndCheckInterval = time.Minute

// EndChecksPerDay is the most barriers one lagging node's checks put on a log in
// a day, which the log's census counts ([Census.Background]).
const EndChecksPerDay = int(24 * time.Hour / EndCheckInterval)

// Beyond reports whether at, a position somebody held on this log before asked,
// lies past the log's end, and where that end is: a log restored from an older
// copy lost it, and no node will reach it until the log has grown there again.
//
// A BARRIER DECIDES, never the broker's word on its last sequence, which a former
// leader answers from its own memory: one committed at or below at took that
// place, so nothing was there. False is a position on the log, or one nobody can
// say that of now; an error is an append that proved nothing.
//
// ONE APPEND ANSWERS EVERYBODY who asked before it started, those who come once it
// has committed included, and none follows within [EndCheckInterval] of one that
// found a position on the log.
func (r *ReadIndex) Beyond(ctx context.Context, at Position, asked time.Time) (end Position, beyond bool, err error) {
	r.mu.Lock()
	last, quiet := r.last, !r.reached.IsZero() && time.Since(r.reached) < EndCheckInterval
	r.mu.Unlock()
	switch {
	case last != nil && !last.started.Before(asked):
		end = Position{Stream: r.stream, Generation: last.gen, Seq: last.seq}
	case quiet:
		return Position{}, false, nil
	default:
		if end, err = r.since(ctx, asked); err != nil {
			return Position{}, false, err
		}
	}
	if end.Generation == at.Generation && end.Seq <= at.Seq {
		return end, true, nil
	}
	r.mu.Lock()
	r.reached = time.Now()
	r.mu.Unlock()
	return Position{}, false, nil
}

// claim joins the in-flight run or becomes it.
//
// It takes no arrival time: a new run is stamped when the lock is won, after
// EVERY caller already waiting, which is what [ReadIndex.Read] compares. One
// caller's arrival would hand the run's other members a bound predating them.
func (r *ReadIndex) claim() (*barrierRun, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.inflight != nil {
		return r.inflight, false
	}
	run := &barrierRun{started: time.Now(), done: make(chan struct{})}
	r.inflight = run
	return run, true
}

// run performs the append and releases everybody waiting on it.
func (r *ReadIndex) run(ctx context.Context, run *barrierRun) {
	// Detached from this caller's cancellation and bounded by its own
	// budget ([barrierBudget]): the append is shared, and a reader that walks
	// away must not cancel it for the readers behind it. The values travel,
	// so the append keeps its trace.
	appendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), barrierBudget(r.members()))
	go func() {
		defer cancel()
		defer func() {
			r.mu.Lock()
			r.inflight = nil
			if run.err == nil {
				r.last = run
			}
			r.mu.Unlock()
			close(run.done)
		}()
		started := time.Now()
		// The generation is read once, BEFORE the append: read after, a
		// reanchor during the append would stamp a sequence from before it.
		run.gen = r.gen()
		// IT NEEDS NOTHING, FOR EVER: a barrier a build cannot decode is
		// deferred, a permanent read outage on that node.
		env := Envelope{
			Kind:    BarrierKind,
			Subject: Subject{Kind: BarrierKind},
			Gen:     run.gen,
			Scope:   ScopeSet{Paths: []string{FrameworkScope}},
		}
		body, err := r.encode(env)
		if err != nil {
			// Logged here, once, for [frameworkAppendError]'s reason.
			log.Warn("statelog_barrier_unconfirmed", "subject", r.subject,
				"stage", "encode", "error", err.Error())
			run.err = fmt.Errorf("statelog: encode a barrier: %w", err)
			return
		}
		// NO OP ID: a repeated id inside the dedupe window is answered
		// from the window with no raft round trip, a PubAck nothing
		// confirmed, so a duplicate here is refused below. A log with no
		// leader is waited out, admission and append alike, appended
		// again until one is heard ([ReadIndex.appendThroughElection]).
		ack, err := r.appendThroughElection(appendCtx, run, body)
		if err != nil && appendCtx.Err() != nil && ack.unadmitted == nil && r.members() > 1 {
			err = r.unansweredThrough(ctx, err)
		}
		var none *jsprovision.NoLeader
		switch {
		case errors.As(err, &none):
			log.Warn("statelog_barrier_unconfirmed", "subject", r.subject,
				"stage", "election", "error", err.Error())
			run.err = err
			return
		case err != nil && ack.unadmitted != nil:
			run.err = err
			return
		case err != nil:
			run.err = frameworkAppendError(BarrierKind, r.subject, err)
			if refused := (*Unavailable)(nil); !errors.As(run.err, &refused) {
				// Logged here, once per append, for
				// [frameworkAppendError]'s reason.
				log.Warn("statelog_barrier_unconfirmed", "subject", r.subject,
					"stage", "append", "error", err.Error())
			}
			return
		}
		if ack.duplicate {
			run.err = &Unavailable{
				Reason: ReasonSkew,
				Detail: fmt.Sprintf("the broker served the barrier on %s out of "+
					"its duplicate window, so its sequence proves nothing about "+
					"the log's end — a barrier must carry no message id",
					r.subject),
			}
			return
		}
		run.seq = ack.seq
		if r.metrics != nil {
			r.metrics.Observe(metrics.StatelogBarrierDuration, time.Since(started),
				metrics.Attrs{"domain": r.domain})
			r.metrics.Add(metrics.StatelogBarrierAppends, 1,
				metrics.Attrs{"domain": r.domain})
		}
	}()
}

// unheard is what an append nobody heard means, err its answer: a log with no
// leader, waited out ([jsprovision.Unheard]), unless the broker holds no such
// stream, which no wait clears and which is refused at once. Found by asking
// for the barrier subject's last record, which a stream that is there answers
// once it has a leader.
func (r *ReadIndex) unheard(ctx context.Context, err error) error {
	if _, _, probe := r.log.LastSeq(ctx, r.subject); jsprovision.StreamAbsent(probe) {
		return &Unavailable{
			Reason: ReasonBrokerRefused,
			Detail: fmt.Sprintf("the %s stream is absent: the barrier's append on %s was "+
				"heard by nobody and the broker holds no such stream, so no wait clears it",
				r.stream, r.subject),
			Cause: err,
		}
	}
	return jsprovision.Unheard(err)
}

// unansweredThrough is err, a barrier's append nobody answered for its whole
// budget on a log several members store, as [jsprovision.NoLeader] where a read
// only the log's leader answers goes unanswered too, asked once for one
// [jsprovision.ReadTerm]: members that have not yet seen their leader go
// swallow the append and answer nothing leaderless. Else err: a leader
// answers, and the log did not commit the barrier.
func (r *ReadIndex) unansweredThrough(ctx context.Context, err error) error {
	detached := context.WithoutCancel(ctx)
	probe, cancel := context.WithTimeout(detached, jsprovision.ReadTerm)
	defer cancel()
	_, _, perr := r.log.LastSeq(probe, r.subject)
	if perr == nil || (!jsprovision.Unanswered(detached, perr) && !jsprovision.Leaderless(perr)) {
		return err
	}
	return &jsprovision.NoLeader{Group: r.stream, Err: err,
		Answer: fmt.Errorf("nobody answered its append, nor a read only its leader answers: %w", perr)}
}

// barrierAck is one barrier's append as the broker answered it, or unadmitted,
// its admission's refusal: nothing was appended.
type barrierAck struct {
	seq        uint64
	duplicate  bool
	unadmitted error
}

// appendThroughElection admits and appends one barrier inside ctx, again
// while the log answers it has no leader ([jsprovision.ThroughElection]), each
// such answer noted on run for a reader that leaves before it ends. Held out
// of the reserve, and refused `log_full` at the ordinary ceiling like any
// ordinary append. On a log several members store an append nobody answers is
// SENT AGAIN, every earlier one still out and the first answer taken
// ([jsprovision.ReadBounded]): a member that has not yet seen its leader go
// swallows it, and only one sent once a new leader leads lands. A second
// barrier is harmless, writing no row; one member holds no election to wait.
func (r *ReadIndex) appendThroughElection(ctx context.Context, run *barrierRun,
	body []byte) (barrierAck, error) {

	once := func(ctx context.Context) (barrierAck, error) {
		release := func() {}
		if r.admission != nil {
			var err error
			if release, err = r.admission.Admit(ctx, appendBytes(body)); err != nil {
				// AN ANSWER, never the hedge's silence, though its
				// cause may be a reading nobody answered: the
				// admission decided, and asking it again is its own.
				return barrierAck{unadmitted: err}, nil
			}
		}
		defer release()
		seq, duplicate, err := r.log.Append(ctx, r.subject, "", nil, body)
		if errors.Is(err, jetstream.ErrNoStreamResponse) {
			err = r.unheard(ctx, err)
		}
		if jsprovision.Leaderless(err) {
			// NOTED AS IT IS HEARD, for a reader that leaves meanwhile:
			// on a log several members store the hedge asks again past
			// it ([jsprovision.ReadBounded]) and returns only when
			// something answers or its budget ends.
			run.leaderless.Store(&err)
		}
		return barrierAck{seq: seq, duplicate: duplicate}, err
	}
	replicated := r.members() > 1
	return jsprovision.ThroughElection(ctx, r.stream, func(ctx context.Context) (barrierAck, error) {
		var (
			got barrierAck
			err error
		)
		if replicated {
			got, err = jsprovision.ReadBounded(ctx, ElectionBarrierBudget, once, nil)
		} else {
			got, err = once(ctx)
		}
		if got.unadmitted != nil {
			err = got.unadmitted
		}
		if jsprovision.Leaderless(err) {
			run.leaderless.Store(&err)
		} else {
			run.leaderless.Store(nil)
		}
		return got, err
	})
}

// frameworkAppendError is what an append of a framework record the broker
// did not store (a barrier, a trimmed record) means to whoever waits on it,
// decided by the same [classify] a write's append is.
//
// A refusal the broker NAMED is that refusal, its words the remedy on the
// detail: a full log refuses every barrier until an operator resizes it, so
// it is `log_full`, never a retryable missed quorum. What nobody answered, or
// an answer that the record may yet land ([faultUnsettled]; with no message
// id, a stream restarting under a committed entry), stays unclassified: the
// unconfirmed barrier ([ReadIndex.unconfirmed]). Its caller logs that error
// once per append, as the transport's words, and readers are told only
// [barrierRefusal]'s sentence.
func frameworkAppendError(record, subject string, err error) error {
	switch f, detail := classify(err); f {
	case faultFull:
		return &Unavailable{
			Reason: ReasonLogFull,
			Detail: fmt.Sprintf("the broker refused to store the %s record on %s: "+
				"%s; a full log refuses appends rather than dropping records, "+
				"so raise the stream's byte ceiling or unblock the trim "+
				"(`crewlet retention status` names the term holding it)",
				record, subject, detail),
			Cause: err,
		}
	case faultTooLarge, faultRefused:
		// A framework record is a few hundred bytes, so too large means a
		// limit refusing every record; either way the broker decided, and
		// the detail carries its words (for a limit, which and what moves it).
		return &Unavailable{
			Reason: ReasonBrokerRefused,
			Detail: fmt.Sprintf("the broker refused to store the %s record on %s: %s",
				record, subject, detail),
			Cause: err,
		}
	}
	return fmt.Errorf("statelog: append a %s record on %s: %w", record, subject, err)
}
