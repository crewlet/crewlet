package statelog_test

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// replyMargin is the margin these cases mark a request with, and askerSlack what
// each asker leaves beyond it: a wait the margin bounds ends askerSlack in, one
// it does not runs a whole margin later, to the deadline.
const (
	replyMargin = time.Second
	askerSlack  = 400 * time.Millisecond
)

// asked is a request its asker waits for across a wire, until margin and slack
// from now ([statelog.WithReplyMargin]), and the deadline it stops listening at.
func asked(t *testing.T) (context.Context, time.Time) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), replyMargin+askerSlack)
	t.Cleanup(cancel)
	deadline, _ := ctx.Deadline()
	return statelog.WithReplyMargin(ctx, replyMargin), deadline
}

// armedWaits is the instant every wait a fake was handed was armed to end at,
// in order: the deadline of the context it waited on, or the zero instant for
// one with none. A nil *armedWaits records nothing.
type armedWaits struct {
	mu  sync.Mutex
	ats []time.Time
}

func (w *armedWaits) note(ctx context.Context) {
	if w == nil {
		return
	}
	at, _ := ctx.Deadline()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ats = append(w.ats, at)
}

func (w *armedWaits) all() []time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.ats)
}

// armedToAnswerBy fails a case whose request made no wait, or one not armed to
// end exactly a reply's margin before its asker stops listening. A wait armed to
// the deadline answers nobody, and one armed as what was left of the margin at a
// clock reading ends late by every stall before the arming. The instant is held
// exactly and the clock never read, so a correct node passes on any machine.
func armedToAnswerBy(t *testing.T, what string, armed []time.Time, deadline time.Time) {
	t.Helper()
	if len(armed) == 0 {
		t.Fatalf("%s never waited, so nothing showed what bounds its wait", what)
	}
	want := deadline.Add(-replyMargin)
	for _, at := range armed {
		if !at.Equal(want) {
			t.Fatalf("%s armed a wait to end %v before its asker stops listening, want the %v "+
				"margin exactly — a wait that runs to the deadline answers nobody (ends at %v, "+
				"want %v)", what, deadline.Sub(at), replyMargin, at, want)
		}
	}
}

// answeredAt fails a bubbled case whose answer came at any instant but a reply's
// margin before its asker stops listening. In a synctest bubble the clock moves
// only while every goroutine waits, so the instant is the wait's own end, exactly.
// It holds a wait no fake sees (a read's own wait on its barrier).
func answeredAt(t *testing.T, what string, deadline time.Time) {
	t.Helper()
	if left := time.Until(deadline); left != replyMargin {
		t.Fatalf("%s was answered %v before its asker stops listening, want the %v margin "+
			"exactly — a wait that runs to the deadline answers nobody", what, left, replyMargin)
	}
}

// unreadStore is an estate a case's read must never reach: a read whose barrier
// never commits is refused before it opens a transaction. It holds no database,
// since a store's goroutines would sit in a bubble and its I/O never waits
// durably.
type unreadStore struct{ t *testing.T }

func (unreadStore) Opening() uint64 { return 0 }

func (s unreadStore) Read(context.Context, func(*sql.Tx) error) error {
	s.t.Error("the read reached the store, though its barrier never committed")
	return errors.New("the read reached the store")
}

// unreachedWaiter is a node that never reaches the position a read waits for,
// and waits until it is told to stop; armed, when set, records each wait's end.
type unreachedWaiter struct {
	at    statelog.Position
	armed *armedWaits
}

func (w unreachedWaiter) Reached() statelog.Position { return w.at }

func (w unreachedWaiter) WaitReached(ctx context.Context, _ statelog.Position) error {
	w.armed.note(ctx)
	<-ctx.Done()
	return ctx.Err()
}

func (w unreachedWaiter) WaitApplied(ctx context.Context, _ statelog.ScopeSet, _ statelog.Position) error {
	w.armed.note(ctx)
	<-ctx.Done()
	return ctx.Err()
}

// heldAppender takes a barrier's append and holds it until the case ends, a
// broker that does not answer; began is closed as the first append arrives.
type heldAppender struct {
	release, began chan struct{}
	once           *sync.Once
}

func newHeldAppender(t *testing.T) heldAppender {
	t.Helper()
	a := heldAppender{release: make(chan struct{}), began: make(chan struct{}), once: &sync.Once{}}
	t.Cleanup(func() { close(a.release) })
	return a
}

func (a heldAppender) Append(ctx context.Context, _, _ string, _ *uint64, _ []byte) (uint64, bool, error) {
	a.once.Do(func() { close(a.began) })
	select {
	case <-a.release:
		return 0, false, errors.New("the case ended")
	case <-ctx.Done():
		return 0, false, ctx.Err()
	}
}

func (heldAppender) LastSeq(context.Context, string) (uint64, bool, error) { return 0, false, nil }

// heldIndex is a read index whose every barrier is held ([heldAppender]).
func heldIndex(t *testing.T, held heldAppender, members func() int) *statelog.ReadIndex {
	t.Helper()
	index, err := statelog.NewReadIndex(probeDomain{}, specOf(probeDomain{}), held,
		members, testSigner(t, probeDomain{}), noCeiling(t), probeEncode, func() uint32 { return 1 }, nil)
	if err != nil {
		t.Fatalf("NewReadIndex: %v", err)
	}
	return index
}

// A READ ASKED ACROSS A WIRE SAYS IT IS BEHIND WHILE ITS ASKER IS STILL
// LISTENING. The node never reaches the read's position and the asker stops
// listening long before statelog.ReadBudget; the wait ends a margin short of the
// deadline, refused `behind` and saying it ran out of what the asker left.
func TestAServedReadSaysItIsBehindWhileItsAskerListens(t *testing.T) {
	t.Parallel()
	if replyMargin+askerSlack >= statelog.ReadBudget {
		t.Fatalf("the premise: the asker's %v must end before the read's own %v wait would",
			replyMargin+askerSlack, statelog.ReadBudget)
	}
	waits := &armedWaits{}
	r := newReader(t, newStubStore(t), healthy, unreachedWaiter{at: healthy().Position, armed: waits}, nil)
	q := pointQuery(statelog.ReadSession)
	q.Session = statelog.Position{Stream: probeStream, Generation: 1, Seq: 9_000}

	ctx, deadline := asked(t)
	_, err := r.Read(ctx, q, func(*sql.Tx) error { return nil })
	armedToAnswerBy(t, "a read behind its position", waits.all(), deadline)
	var refusal *statelog.Refused
	if !errors.As(err, &refusal) || refusal.Code != statelog.RefuseBehind {
		t.Fatalf("a read that never reaches its position answered %v, want refused %q", err,
			statelog.RefuseBehind)
	}
	if !strings.Contains(refusal.Detail, "all its asker's attempt left") {
		t.Errorf("the refusal reads %q, which does not say the asker's time is what ran out",
			refusal.Detail)
	}
}

// A LINEARIZABLE READ'S BARRIER ENDS WHERE ITS ASKER'S ATTEMPT DOES, less the
// margin. The barrier's append is held (a broker that does not answer) and
// statelog.ElectionBarrierBudget outlasts the asker; the read is refused
// `no_quorum` (the log is three members') a margin short of the deadline, saying
// the asker's time is what ran out.
//
// IN A SYNCTEST BUBBLE: no fake sees the barrier wait's end, so the bubble holds
// the answer to that instant ([answeredAt]).
func TestAServedReadsBarrierEndsWhileItsAskerListens(t *testing.T) {
	t.Parallel()
	if replyMargin+askerSlack >= statelog.ElectionBarrierBudget {
		t.Fatalf("the premise: the asker's %v must end before the barrier's own %v would",
			replyMargin+askerSlack, statelog.ElectionBarrierBudget)
	}
	synctest.Test(t, func(t *testing.T) {
		r := newReader(t, unreadStore{t}, healthy, &stubWaiter{at: healthy().Position},
			heldIndex(t, newHeldAppender(t), members(3)))

		ctx, deadline := asked(t)
		_, err := r.Read(ctx, pointQuery(statelog.ReadLinearizable), func(*sql.Tx) error { return nil })
		answeredAt(t, "a read whose barrier is held", deadline)
		var refusal *statelog.Refused
		if !errors.As(err, &refusal) || refusal.Code != statelog.RefuseNoQuorum {
			t.Fatalf("a read whose barrier never committed answered %v, want refused %q", err,
				statelog.RefuseNoQuorum)
		}
		if !strings.Contains(refusal.Detail, "all its asker's attempt left") {
			t.Errorf("the refusal reads %q, which does not say the asker's time is what ran out",
				refusal.Detail)
		}
	})
}

// A SERVED READ ON A FULL LOG IS STILL TOLD THE LOG IS FULL: only a barrier
// whose wait the asker's attempt ended is refused as having run out of it. A
// barrier the broker refused is the broker's answer whatever request it was
// for, and `log_full` names the ceiling an operator has to raise where
// `no_quorum` sends them to look for an election.
func TestAServedReadOnAFullLogIsToldTheLogIsFull(t *testing.T) {
	t.Parallel()
	index, err := statelog.NewReadIndex(probeDomain{}, specOf(probeDomain{}), fullLog(),
		members(1), testSigner(t, probeDomain{}), noCeiling(t), probeEncode, func() uint32 { return 1 }, nil)
	if err != nil {
		t.Fatalf("NewReadIndex: %v", err)
	}
	r := newReader(t, newStubStore(t), healthy, &stubWaiter{at: healthy().Position}, index)

	ctx, _ := asked(t)
	_, err = r.Read(ctx, pointQuery(statelog.ReadLinearizable), func(*sql.Tx) error { return nil })
	var refusal *statelog.Refused
	if !errors.As(err, &refusal) || refusal.Code != statelog.RefuseLogFull {
		t.Fatalf("a served read whose barrier the full log refused answered %v, want refused %q",
			err, statelog.RefuseLogFull)
	}
}

// A READER THAT HANGS UP DURING ITS BARRIER IS TOLD ITS OWN ENDING, never a
// refusal: a caller walking away says nothing about the broker, and refused
// `no_quorum` it was counted on every graph an operator reads as a majority
// that failed to agree.
func TestAReaderThatHangsUpDuringItsBarrierIsToldItsOwnEnding(t *testing.T) {
	t.Parallel()
	held := newHeldAppender(t)
	r := newReader(t, newStubStore(t), healthy, &stubWaiter{at: healthy().Position}, heldIndex(t, held, members(3)))

	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-held.began
		cancel()
	}()
	_, err := r.Read(ctx, pointQuery(statelog.ReadLinearizable), func(*sql.Tx) error { return nil })
	var refusal *statelog.Refused
	if !errors.Is(err, context.Canceled) || errors.As(err, &refusal) {
		t.Fatalf("a reader that hung up during its barrier was answered %v, want its own ending", err)
	}
}

// A WRITE ASKED ACROSS A WIRE ANSWERS WHILE ITS ASKER IS STILL LISTENING, in
// each of its three waits for this node's applier: its own record's resolution
// answers `pending`, and its waits for the caller's session and for a peer's
// record ahead refuse `behind`. Each has the publisher's default budget, which
// outlasts the asker, so the asker's attempt ends each a margin short of its
// deadline, and each answer that names its bound says so.
func TestAServedWriteAnswersWhileItsAskerListens(t *testing.T) {
	t.Parallel()
	if replyMargin+askerSlack >= statelog.DefaultResolveBudget {
		t.Fatalf("the premise: the asker's %v must end before the write's own %v wait would",
			replyMargin+askerSlack, statelog.DefaultResolveBudget)
	}
	// served is a write's request, given the publisher's default budget so
	// the asker's attempt, not the harness's short one, is what ends a wait.
	served := func(t *testing.T) (context.Context, time.Time) {
		ctx, deadline := asked(t)
		return statelog.WithResolveBudget(ctx, statelog.DefaultResolveBudget), deadline
	}
	t.Run("resolution", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.applier.mu.Lock()
		h.applier.auto = false // this node never reaches its own record
		h.applier.mu.Unlock()

		ctx, deadline := served(t)
		res, err := h.pub.Publish(ctx, sessionWrite(probeSubject("a"), "op-1",
			statelog.Position{}, func() {}))
		armedToAnswerBy(t, "a write that never resolves here", h.applier.armed.all(), deadline)
		if err != nil || res.Outcome != statelog.OutcomePending {
			t.Fatalf("the write answered %q (%v), want pending", res.Outcome, err)
		}
	})

	for _, tc := range []struct {
		name string
		// arrange puts this node behind the position the write waits for,
		// returning the session the write carries.
		arrange func(t *testing.T, h *harness) statelog.Position
	}{
		{name: "session", arrange: func(_ *testing.T, h *harness) statelog.Position {
			h.applier.mu.Lock()
			h.applier.stalled = true // the caller's own write is never reached
			h.applier.mu.Unlock()
			return statelog.Position{Stream: probeStream, Generation: 1, Seq: 9_000}
		}},
		{name: "behind", arrange: func(t *testing.T, h *harness) statelog.Position {
			peer, _, err := h.log.Append(t.Context(), probePrefix+".object.a", "peer-op", nil,
				signedByPeer(t, h, []byte("peer")))
			if err != nil {
				t.Fatalf("the peer's write: %v", err)
			}
			h.anchorAt(probeSubject("a"), peer-1) // behind a peer's record...
			h.applier.mu.Lock()
			h.applier.stalled = true // ...that this node never reaches
			h.applier.mu.Unlock()
			return statelog.Position{}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			session := tc.arrange(t, h)

			ctx, deadline := served(t)
			_, err := h.pub.Publish(ctx, sessionWrite(probeSubject("a"), "op-1", session, func() {}))
			armedToAnswerBy(t, "a write behind its position", h.applier.armed.all(), deadline)
			var refusal *statelog.Unavailable
			if !errors.As(err, &refusal) || refusal.Reason != statelog.ReasonBehind {
				t.Fatalf("the write answered %v, want refused behind", err)
			}
			if !strings.Contains(refusal.Detail, "all its asker's attempt left") {
				t.Errorf("the refusal reads %q, which does not say the asker's time is what "+
					"ran out", refusal.Detail)
			}
		})
	}
}

// A WAIT IS BOUNDED BY THE REQUEST IT BELONGS TO AND BY NO OTHER. On a request
// asked across a wire a wait ends at the margin when that comes before its own
// budget, and at its budget when that comes first; a context DETACHED from the
// request — a rollback, a teardown, which outlives it on purpose — carries its
// values and keeps its own bounds, with no deadline or with a later one of its
// own; and nothing is marked that has no deadline, or no positive margin.
func TestAWaitIsBoundedByTheRequestItBelongsToAndNoOther(t *testing.T) {
	t.Parallel()
	const budget = 2 * time.Second
	request, cancel := context.WithTimeout(t.Context(), replyMargin+askerSlack)
	defer cancel()
	served := statelog.WithReplyMargin(request, replyMargin)
	passed, cancelPassed := context.WithTimeout(t.Context(), replyMargin/2)
	defer cancelPassed()
	later, cancelLater := context.WithTimeout(context.WithoutCancel(served), time.Minute)
	defer cancelLater()

	for _, tc := range []struct {
		name   string
		ctx    context.Context
		budget time.Duration
		asker  bool
		// within is the bound's most; an asker's bound is at least none.
		within time.Duration
	}{
		{name: "the asker's attempt comes first", ctx: served, budget: budget, asker: true,
			within: askerSlack},
		{name: "the wait's own budget comes first", ctx: served, budget: askerSlack / 4,
			within: askerSlack / 4},
		{name: "a request whose margin has already passed", budget: budget, asker: true,
			ctx: statelog.WithReplyMargin(passed, replyMargin)},
		{name: "detached from the request", ctx: context.WithoutCancel(served), budget: budget,
			within: budget},
		{name: "detached, with a later deadline of its own", ctx: later, budget: budget,
			within: budget},
		{name: "no request at all", ctx: t.Context(), budget: budget, within: budget},
	} {
		t.Run(tc.name, func(t *testing.T) {
			waitCtx, cancel, bound := statelog.WaitWithin(tc.ctx, tc.budget)
			defer cancel()
			if bound.Asker != tc.asker || bound.Within > tc.within || bound.Within < 0 ||
				(!tc.asker && bound.Within != tc.within) {
				t.Fatalf("the wait is bounded %+v, want asker=%v within at most %v", bound,
					tc.asker, tc.within)
			}
			deadline, ok := waitCtx.Deadline()
			if !ok || time.Until(deadline) > bound.Within {
				t.Fatalf("the wait's context ends in %v, past its %v bound", time.Until(deadline),
					bound.Within)
			}
		})
	}

	for _, unmarked := range []struct {
		name   string
		ctx    context.Context
		margin time.Duration
	}{
		{name: "no deadline", ctx: context.WithoutCancel(request), margin: replyMargin},
		{name: "no margin", ctx: request},
		{name: "a negative margin", ctx: request, margin: -time.Second},
	} {
		if got := statelog.WithReplyMargin(unmarked.ctx, unmarked.margin); got != unmarked.ctx {
			t.Errorf("a context with %s was marked a served request", unmarked.name)
		}
	}
}

// A WAIT ENDS WHERE THE CLOCK'S READING PUT IT, HOWEVER LATE IT IS ARMED. The
// clock is read a whole stall before the wait is armed, and the wait still ends
// at its asker's answer-by instant where that comes first, and at its budget past
// the reading where that does; the bound names the wait from the reading to that
// end. Armed as what was left, either bound ran on by the stall.
//
// IN A SYNCTEST BUBBLE, where a timer fires at exactly its time, so the end is
// held to the instant and to nothing about how late the machine wakes the case.
func TestAWaitEndsWhereTheClocksReadingPutItHoweverLateItIsArmed(t *testing.T) {
	t.Parallel()
	// stall is how long before the wait is armed the clock is read: a reply's
	// margin, so a bound re-anchored by it runs to the asker's deadline.
	const stall = replyMargin
	for _, tc := range []struct {
		name   string
		budget time.Duration
		asker  bool
	}{
		{name: "the asker's instant comes first", budget: statelog.ReadBudget, asker: true},
		// Ahead of the asker's instant at the reading, and behind it once armed.
		{name: "the wait's own budget comes first", budget: stall + askerSlack/2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, deadline := asked(t)
				answerBy := deadline.Add(-replyMargin)
				armed := time.Now()
				read := armed.Add(-stall)
				want := read.Add(tc.budget)
				if tc.asker {
					want = answerBy
				}
				if !armed.Add(want.Sub(read)).After(answerBy) {
					t.Fatalf("the premise: armed as what was left of it, the %v bound would "+
						"still end by the asker's instant", want.Sub(read))
				}

				waitCtx, cancel, bound := statelog.WaitWithinFrom(ctx, tc.budget, read)
				defer cancel()
				if bound.Asker != tc.asker || bound.Within != want.Sub(read) {
					t.Fatalf("the wait is bounded %+v, want asker=%v within %v of the clock's "+
						"reading", bound, tc.asker, want.Sub(read))
				}
				<-waitCtx.Done()
				if ended := time.Now(); !ended.Equal(want) {
					t.Fatalf("the wait ended %v after it was armed, want %v: the asker must be "+
						"answered %v after it was armed, and a stall of %v between reading the "+
						"clock and arming the wait moved its end", ended.Sub(armed),
						want.Sub(armed), answerBy.Sub(armed), stall)
				}
			})
		})
	}
}
