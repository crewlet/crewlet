package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/seat"
)

// sandboxWithModelDoc is [sandboxCompanyDoc] with a model, so a seat on it has
// a turn engine and only the condition a case sets refuses its work.
//
// THE KEY IS A LITERAL, never called: how a `${VAR}` credential resolves is the
// secrets and credential-pool cases' subject, and a reference here made every
// case on this company set the variable through the process environment, which
// forbids running it beside any other.
const sandboxWithModelDoc = `
name: Nimbus
providers:
  llm:
    zulu:
      model: claude-sonnet-5
  sandbox:
    fake: true
roles:
  - name: SWE
    handle: swe
    llm: zulu
    sandbox: {max_concurrent_runs: 1}
`

// pauseHolds is what a queue reports holding a seat's inbox under.
type pauseHolds interface {
	PauseHolds(topic, group string) []string
}

// inboxHolds is every reason the engine's queue holds a seat's inbox under.
func inboxHolds(t *testing.T, e *Engine, handle string) []string {
	t.Helper()
	q, ok := e.backends.Queue.(pauseHolds)
	if !ok {
		t.Fatalf("the engine's queue (%T) does not report its holds", e.backends.Queue)
	}
	id := seatIn(t, e, handle)
	return q.PauseHolds(topics.AgentInbox(id), topics.AgentInboxGroup(id))
}

// seatIn is the id the running company derives for a seat's handle — what its
// inbox, its pause and its hold are keyed by. Asked of the company rather than
// spelled from the handle, because a subject built from the handle is one
// nothing holds, and every assertion over it would pass by being empty.
func seatIn(t *testing.T, e *Engine, handle string) uuid.UUID {
	t.Helper()
	c := e.Company()
	if c == nil || c.Org == nil {
		t.Fatalf("no company to derive seat %q's id in", handle)
	}
	id, ok := org.DeriveAgentID(c.Org.Name, handle)
	if !ok {
		t.Fatalf("seat %q derives no id", handle)
	}
	return id
}

// A SEAT ITS RUNNING JOB HOLDS HAS ITS INBOX HELD, by the runtime the engine
// builds — the wiring between the coordinator that decides the hold and the
// queue it is taken on, which a coordinator test with a spy for a hold cannot
// see. Recovered with the seat, and taken before its mailbox opens, so the
// first message waiting on it is not fetched beside the job.
func TestTheEngineHoldsTheInboxOfASeatItsJobHolds(t *testing.T) {
	t.Parallel()
	e := sandboxNode(t, nil)
	seedRunningRun(t, e, "wk-held", "box-1")
	applyOK(t, e, sandboxDoc(""))
	waitHeld(t, e, "swe")
	eventually(t, "the seat's running job to hold its inbox", func() bool {
		return slices.Contains(inboxHolds(t, e, "swe"), string(inbox.HoldSandbox))
	})
	if !e.SeatHeldBySandbox("swe") {
		t.Fatal("the inbox is held for a seat the screening does not call held")
	}
}

// A DELIVERY THAT REACHES A HELD SEAT RETRIES THE HOLD the queue refused, through
// the dispatcher the engine builds: the coordinator counts the seat held by its
// running job, but its hold did not land, so the seat's mail reaches the
// screening — which defers it and asks the coordinator, current when the
// delivery arrives, for the hold again.
func TestADeliveryThatReachesAHeldSeatTakesTheHoldTheQueueRefused(t *testing.T) {
	t.Parallel()
	e := sandboxNode(t, nil)
	applyOK(t, e, sandboxWithModelDoc)
	waitHeld(t, e, "swe")
	rt := e.sandbox.Load()
	hold := &refusedOnce{inner: seatHold{engine: e}}
	coordinator, err := sandbox.NewCoordinator(sandbox.CoordinatorOptions{
		Fleet:    sandboxtest.Fleet(nil),
		Pushes:   noPushes{},
		Audience: noAudience{}, Answers: e.answers, Queue: e.backends.Queue, Pending: rt.pending,
		Manager: rt.coordinator.Manager(), Resume: &resumeSpy{}, Hold: hold,
		Lease: e.launchFence,
	})
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	t.Cleanup(coordinator.Stop)
	e.sandbox.Store(&sandboxRuntime{pending: rt.pending, coordinator: coordinator})

	seedRunningRun(t, e, "t-raced", "box-raced")
	recoverHeld(t, e, coordinator, "swe")
	if !e.SeatHeldBySandbox("swe") {
		t.Fatal("the running job does not hold its seat")
	}
	if slices.Contains(inboxHolds(t, e, "swe"), string(inbox.HoldSandbox)) {
		t.Fatal("the premise: the queue refused the hold")
	}

	got := e.mailboxTurn(t.Context(), "swe", []*events.Event{{ID: uuid.New(), Type: "task_assigned"}})
	if got.Outcome != queue.OutcomeDefer {
		t.Errorf("outcome = %v, want the delivery deferred at the head", got.Outcome)
	}
	if !slices.Contains(inboxHolds(t, e, "swe"), string(inbox.HoldSandbox)) {
		t.Fatal("the delivery that reached the held seat did not take the hold the queue refused, " +
			"so every later message reaches the screening too")
	}
}

// refusedOnce is a [sandbox.SeatHold] the queue refuses the first time.
type refusedOnce struct {
	mu      sync.Mutex
	inner   sandbox.SeatHold
	refused bool
}

func (h *refusedOnce) Hold(ctx context.Context, handle string, at queue.Attachment) error {
	h.mu.Lock()
	first := !h.refused
	h.refused = true
	h.mu.Unlock()
	if first {
		return fmt.Errorf("the queue refused the hold")
	}
	return h.inner.Hold(ctx, handle, at)
}

func (h *refusedOnce) Release(ctx context.Context, handle string, at queue.Attachment) error {
	return h.inner.Release(ctx, handle, at)
}

func (h *refusedOnce) Readmit(ctx context.Context, handle, key, turn string, except ...uuid.UUID) (int, error) {
	return h.inner.Readmit(ctx, handle, key, turn, except...)
}

// EACH REFUSAL NAMES WHAT IT WAITS ON, which is what lets a retried resume wait
// for that rather than re-check on a timer. Two are clocks: a lease is re-proved
// by the renew the host makes once a heartbeat, so ownership is re-checked one
// heartbeat on; the rest are events the engine passes on.
func TestMayResumeAnswerNamesWhatEachRefusalWaitsOn(t *testing.T) {
	t.Parallel()
	e := sandboxNode(t, nil)
	before := time.Now()
	refusal, refused := e.mayResumeAnswer(t.Context(), "swe")
	if !refused || refusal.Condition != waitOwnership {
		t.Fatalf("an unheld seat = %+v (%v), want refused on ownership", refusal, refused)
	}
	if beat := e.node.Host().HeartbeatInterval(); refusal.Until.Shown().Before(before.Add(beat)) ||
		refusal.Until.Shown().After(time.Now().Add(beat)) {
		t.Errorf("ownership waits until %v, want one heartbeat (%v) on", refusal.Until, beat)
	}

	applyOK(t, e, sandboxWithModelDoc)
	waitHeld(t, e, "swe")
	if refusal, refused := e.mayResumeAnswer(t.Context(), "swe"); refused {
		t.Fatalf("a held, unpaused seat with a model was refused: %+v", refusal)
	}

	swe := seatIn(t, e, "swe")
	e.pauses.mu.Lock()
	e.pauses.pauses[swe] = coord.SeatPause{Seat: swe, By: "ana"}
	e.pauses.mu.Unlock()
	if refusal, refused := e.mayResumeAnswer(t.Context(), "swe"); !refused ||
		refusal.Condition != waitPause || !refusal.Until.IsZero() {
		t.Errorf("a paused seat = %+v (%v), want refused on the pause, which no clock lifts",
			refusal, refused)
	}
	e.pauses.mu.Lock()
	delete(e.pauses.pauses, swe)
	e.pauses.mu.Unlock()

	// THE COMPANY'S HOLD, which only its lift moves (companyhold.go).
	e.hold.mu.Lock()
	e.hold.hold = &coord.OperatorHold{Reason: coord.NoticeLimit, Since: time.Now()}
	e.hold.mu.Unlock()
	if refusal, refused := e.mayResumeAnswer(t.Context(), "swe"); !refused ||
		refusal.Condition != waitHold || !refusal.Until.IsZero() ||
		!strings.Contains(refusal.Reason, "on hold (limit)") {
		t.Errorf("a held company = %+v (%v), want refused on the hold, which no clock lifts",
			refusal, refused)
	}
	e.hold.mu.Lock()
	e.hold.hold = nil
	e.hold.mu.Unlock()

	e.notify.mu.Lock()
	e.notify.admits = func() bool { return false }
	e.notify.mu.Unlock()
	if refusal, refused := e.mayResumeAnswer(t.Context(), "swe"); !refused ||
		refusal.Condition != waitPosture {
		t.Errorf("a node refusing new work = %+v (%v), want refused on the posture", refusal, refused)
	}
}

// A BUDGET REFUSAL NAMES WHEN ITS WINDOW TURNS OVER, which is the instant a
// retried resume waits for: Berlin's midnight, an hour after the day was spent.
// AND A STARVED WINDOW HOLDS A RESUME AS A FULL ONE DOES: every answer's resume
// relaunches the executor, and a window with less room than a launch needs
// refuses that launch as surely as one with none — admitted, the attempt was
// refused at its launch, and the next was admitted into the same refusal until
// the answer's attempts were spent and the answer declined.
//
// Mutation: hold on a refusing window alone and the starved row is admitted.
func TestABudgetRefusalNamesTheEndOfItsWindow(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cap, floor string
		spent      int
	}{
		"a spent window":   {cap: "100", floor: "0", spent: 100},
		"a starved window": {cap: "100", floor: "50", spent: 60},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newFlooredParkRig(t, tc.cap, tc.floor)
			r.spend(t, tc.spent)
			refusal, held := r.e.budgetHold(t.Context(), r.e.Company(), "lead", nil)
			if !held || refusal.Reason == "" || refusal.Condition != waitBudget {
				t.Fatalf("budgetHold = %+v, %v, want the window holding the resume", refusal, held)
			}
			if !refusal.Until.Equal(deadlineAt(berlinMidnight)) {
				t.Errorf("the refusal lifts at %v, want the day's end %v", refusal.Until, berlinMidnight)
			}
		})
	}
}

// resumeSpy is a [sandbox.Resumer] that records what it resumed, failing the
// first `failing` of them the way a node that cannot resume the run does.
type resumeSpy struct {
	mu      sync.Mutex
	turns   []string
	failing int
}

func (r *resumeSpy) Resume(_ context.Context, req sandbox.ResumeRequest) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.turns = append(r.turns, req.Run.TurnID)
	if r.failing > 0 {
		r.failing--
		return fmt.Errorf("%w: the runner is still being built", sandbox.ErrResumeUnavailable)
	}
	return nil
}

func (r *resumeSpy) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.turns)
}

// AN ANSWER A PERSON'S PAUSE HELD BACK RESUMES THE MOMENT THEY RESUME THE SEAT —
// not at the next re-check, which is minutes away, and not before.
//
// The engine's own admission refuses the retry while the seat is paused; the
// pause watch hearing the resume is the signal, and the engine passes it on.
func TestAPausedAnswerResumesWhenThePersonResumesTheSeat(t *testing.T) {
	t.Parallel()
	e := sandboxNode(t, nil)
	applyOK(t, e, sandboxWithModelDoc)
	waitHeld(t, e, "swe")
	coordinator, resumer := spyRuntime(t, e)

	// A RUN WHOSE ANSWER IS RECORDED AND OWED, on a seat a person paused.
	swe := seatIn(t, e, "swe")
	e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: swe,
		Pause: &coord.SeatPause{Seat: swe, By: "ana"}})
	answeredRun(t, e.answers, e.sandbox.Load().pending, "t-paused")
	recoverHeld(t, e, coordinator, "swe")
	time.Sleep(200 * time.Millisecond)
	if n := resumer.count(); n != 0 {
		t.Fatalf("%d resumes ran on a paused seat", n)
	}

	e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: swe})
	eventually(t, "the held-back answer to resume once the seat is resumed", func() bool {
		return resumer.count() == 1
	})
}

// A PAUSE THAT LANDS WHILE AN ANSWER WAITS FOR ONE OF THE NODE'S TURNS HOLDS IT
// BACK: the answer's retry asks the seat's conditions before that wait, which has
// no bound on a full node, so they are asked again once it has its turn. Its run
// stays answered and unclaimed, and the lift resumes it.
//
// Mutation: ask the gate the budget and the limits alone, and the answer resumes
// on the paused seat as soon as the turn frees.
func TestAPauseThatLandsWhileAnAnswerWaitsForATurnHoldsItBack(t *testing.T) {
	t.Parallel()
	refused := make(chan sandbox.Refusal, 1)
	e := newSandboxNodeWith(t, nil, func(o *Options) {
		o.Bootstrap.Node.MaxConcurrent = 1
		o.resumeGate = func(next sandbox.TurnGate) sandbox.TurnGate {
			return func(ctx context.Context, handle, conversation string, route sandbox.ResumeRoute,
			) (context.Context, func(), error) {
				admitted, release, err := next(ctx, handle, conversation, route)
				var said *sandbox.TurnRefused
				if errors.As(err, &said) {
					select {
					case refused <- said.Refusal:
					default:
					}
				}
				return admitted, release, err
			}
		}
	})
	if err := e.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	applyOK(t, e, sandboxWithModelDoc)
	waitHeld(t, e, "swe")
	coordinator, resumer := spyRuntimeGated(t, e, e.turnGate())

	// THE NODE'S ONE TURN IS TAKEN, and the answer let past the seat's
	// conditions waits for it.
	_, release, err := e.node.AdmitTurn(t.Context(), "swe", "")
	if err != nil {
		t.Fatalf("AdmitTurn: %v", err)
	}
	t.Cleanup(release)
	pending := e.sandbox.Load().pending
	answeredRun(t, e.answers, pending, "t-waits")
	recoverHeld(t, e, coordinator, "swe")
	eventually(t, "the answer to wait for the node's one turn", func() bool {
		return e.node.TurnsWaiting() > 0
	})

	swe := seatIn(t, e, "swe")
	e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: swe,
		Pause: &coord.SeatPause{Seat: swe, By: "ana"}})
	release()
	eventually(t, "the answer to be refused or resumed", func() bool {
		return len(refused) > 0 || resumer.count() > 0
	})
	if n := resumer.count(); n != 0 {
		t.Fatalf("%d resumes ran on a seat paused while its answer waited for a turn", n)
	}
	if got := <-refused; got.Condition != waitPause {
		t.Errorf("the answer waits on %q (%s), want the pause", got.Condition, got.Reason)
	}
	// ITS TURN GIVEN BACK AT ONCE: held, a paused seat would keep a full node's place.
	soon, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, next, err := e.node.AdmitTurn(soon, "swe", "")
	if err != nil {
		t.Fatalf("AdmitTurn = %v once the answer was refused, want the node's one turn free", err)
	}
	next()
	if run, _, err := pending.Get(t.Context(), "t-waits"); err != nil || run.Status != sandbox.StatusAnswered {
		t.Errorf("the run is %q (%v), want it answered and unclaimed", run.Status, err)
	}

	e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: swe})
	eventually(t, "the answer to resume once the pause lifted", func() bool {
		return resumer.count() == 1
	})
}

// recoverHeld recovers a seat's runs on coordinator under the lease the
// engine's seat host holds the seat by, as the seat's acquisition does — the
// lease the coordinator then writes on the seat's behalf under.
func recoverHeld(t *testing.T, e *Engine, coordinator *sandbox.Coordinator, handle string) {
	t.Helper()
	fence, held := e.launchFence(handle)
	if !held {
		t.Fatalf("the premise: this node holds %s", handle)
	}
	if err := coordinator.RecoverSeat(t.Context(), handle, fence.Owner, fence.Epoch,
		e.inboxOf(seatIn(t, e, handle)), nil); err != nil {
		t.Fatalf("RecoverSeat: %v", err)
	}
}

// spyRuntime swaps the engine's sandbox runtime for one whose coordinator
// resumes into a recorder, keeping everything else — the store, the manager,
// the seat hold and the engine's own admission — so what a case observes is
// the engine's half: the refusal it names and the signal it sends.
func spyRuntime(t *testing.T, e *Engine) (*sandbox.Coordinator, *resumeSpy) {
	t.Helper()
	return spyRuntimeGated(t, e, nil)
}

// spyRuntimeGated is [spyRuntime] with its resumes admitted through gate.
func spyRuntimeGated(t *testing.T, e *Engine, gate sandbox.TurnGate) (*sandbox.Coordinator, *resumeSpy) {
	t.Helper()
	rt := e.sandbox.Load()
	if rt == nil {
		t.Fatal("the node runs no sandbox")
	}
	resumer := &resumeSpy{}
	coordinator, err := sandbox.NewCoordinator(sandbox.CoordinatorOptions{
		Fleet:    sandboxtest.Fleet(nil),
		Pushes:   noPushes{},
		Audience: noAudience{}, Answers: e.answers, Queue: e.backends.Queue, Pending: rt.pending,
		Manager: rt.coordinator.Manager(), Resume: resumer,
		Hold: seatHold{engine: e}, Admit: e.mayResumeAnswer, Lease: e.launchFence, Gate: gate,
	})
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	t.Cleanup(coordinator.Stop)
	e.sandbox.Store(&sandboxRuntime{pending: rt.pending, coordinator: coordinator})
	return coordinator, resumer
}

// AN ANSWER WAITING ON A MODEL RESUMES WITH THE APPLY THAT BRINGS ONE: the
// apply is the event, and the engine passes it on.
func TestAnAnswerWaitingOnAModelResumesWithTheApplyThatBringsOne(t *testing.T) {
	t.Parallel()
	e := sandboxNode(t, nil)
	applyOK(t, e, sandboxDoc(""))
	waitHeld(t, e, "swe")
	coordinator, resumer := spyRuntime(t, e)
	answeredRun(t, e.answers, e.sandbox.Load().pending, "t-model")
	recoverHeld(t, e, coordinator, "swe")
	time.Sleep(200 * time.Millisecond)
	if n := resumer.count(); n != 0 {
		t.Fatalf("%d resumes ran in a company with no model", n)
	}

	applyOK(t, e, sandboxWithModelDoc)
	eventually(t, "the answer to resume with the apply that brought a model", func() bool {
		return resumer.count() == 1
	})
}

// AN ANSWER THE POSTURE HELD BACK RESUMES ON THE RECONCILE TICK THAT FINDS THE
// NODE ADMITTING WORK AGAIN — the only place the posture moves.
func TestAnAnswerThePostureHeldBackResumesOnTheTickThatAdmitsWork(t *testing.T) {
	t.Parallel()
	e := sandboxNode(t, nil)
	applyOK(t, e, sandboxWithModelDoc)
	waitHeld(t, e, "swe")
	var admitting atomic.Bool
	e.notify.mu.Lock()
	e.notify.admits = admitting.Load
	e.notify.mu.Unlock()
	coordinator, resumer := spyRuntime(t, e)
	answeredRun(t, e.answers, e.sandbox.Load().pending, "t-posture")
	recoverHeld(t, e, coordinator, "swe")
	time.Sleep(200 * time.Millisecond)
	if n := resumer.count(); n != 0 {
		t.Fatalf("%d resumes ran on a node refusing new work", n)
	}

	r, err := e.NewReconciler(t.Context(), ReconcilerOptions{Store: e.backends.Store, Fleet: e.backends.Fleet,
		Queue: e.backends.Queue, NodeID: "node-posture"})
	if err != nil {
		t.Fatalf("NewReconciler: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); r.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })

	admitting.Store(true)
	r.nudged <- struct{}{}
	eventually(t, "the answer to resume on the tick that admits work", func() bool {
		return resumer.count() == 1
	})
}

// AN ANSWER A SEAT INHERITS RESUMES AS THE SEAT IS ESTABLISHED, not a heartbeat
// later.
//
// The seat's preparation retries a run whose answer a previous holder never
// resumed, from inside the acquisition, where no turn is admitted and the
// refusal names ownership. An establishment is not a renew's admission edge,
// so unless the host reports it the retry sleeps a heartbeat (15 s default).
//
// Deterministic: retries are hand-cranked and the first answer's is fired from
// inside the acquisition (the store call the recovery makes for the second).
func TestAnInheritedAnswerResumesAsItsSeatIsEstablished(t *testing.T) {
	t.Parallel()
	e := sandboxNode(t, nil)
	applyOK(t, e, sandboxWithModelDoc)
	waitHeld(t, e, "swe")
	host := e.node.Host()
	heartbeat := host.HeartbeatInterval()

	rt := e.sandbox.Load()
	retries := &capturedRetries{}
	store := &claimWitness{PendingStore: rt.pending, during: func() { retries.fire() }}
	resumer := &resumeSpy{}
	var refusedForOwnership atomic.Int32
	admit := func(ctx context.Context, handle string) (sandbox.Refusal, bool) {
		refusal, refused := e.mayResumeAnswer(ctx, handle)
		if refused && refusal.Condition == waitOwnership {
			refusedForOwnership.Add(1)
		}
		return refusal, refused
	}
	coordinator, err := sandbox.NewCoordinator(sandbox.CoordinatorOptions{
		Fleet:    sandboxtest.Fleet(nil),
		Pushes:   noPushes{},
		Audience: noAudience{}, Answers: e.answers, Queue: e.backends.Queue, Pending: store,
		Manager: rt.coordinator.Manager(), Resume: resumer,
		Hold: seatHold{engine: e}, Admit: admit, After: retries.after, Lease: e.launchFence,
	})
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	t.Cleanup(coordinator.Stop)
	e.sandbox.Store(&sandboxRuntime{pending: store, coordinator: coordinator})

	// TWO ANSWERS THE SEAT'S LAST HOLDER RECORDED, and the seat changes hands.
	answeredRun(t, e.answers, rt.pending, "t-first")
	answeredRun(t, e.answers, rt.pending, "t-second")
	if !host.Release(t.Context(), "swe", seat.ReasonPlacement) {
		t.Fatal("the seat was not released")
	}
	host.Sweep(t.Context())
	waitHeld(t, e, "swe")
	if refusedForOwnership.Load() == 0 {
		t.Fatal("the premise: no inherited answer was refused while its seat was establishing")
	}

	deadline := time.Now().Add(heartbeat / 3)
	for slices.ContainsFunc(retries.delays(), func(d time.Duration) bool { return d > 0 }) {
		if time.Now().After(deadline) {
			t.Fatalf("the inherited answers wait %v after their seat was established, want them "+
				"re-checked at once rather than a %v heartbeat later", retries.delays(), heartbeat)
		}
		time.Sleep(10 * time.Millisecond)
	}
	// ONE AFTER THE OTHER: a seat at its default cap resumes one of its runs at
	// a time (sandbox.SeatFull), so the second is resumed once the first has let
	// go of the seat, on the re-check that letting go arms.
	for range 3 {
		if resumer.count() == 2 {
			break
		}
		retries.fire()
	}
	if n := resumer.count(); n != 2 {
		t.Fatalf("%d resumes, want both inherited answers resumed", n)
	}
}

// claimWitness is a store that runs during() inside every ownership claim — a
// call a seat's recovery makes from inside its acquisition.
type claimWitness struct {
	sandbox.PendingStore
	during func()
}

func (s *claimWitness) ClaimOwnership(ctx context.Context, turnID, owner string, epoch int64) (bool, error) {
	s.during()
	return s.PendingStore.ClaimOwnership(ctx, turnID, owner, epoch)
}

// capturedRetries is a coordinator scheduler a case fires by hand, keeping the
// delay each call was armed with.
type capturedRetries struct {
	mu  sync.Mutex
	due []*capturedRetry
}

type capturedRetry struct {
	delay time.Duration
	f     func()
	done  bool
}

func (c *capturedRetries) after(d time.Duration, f func()) func() bool {
	call := &capturedRetry{delay: d, f: f}
	c.mu.Lock()
	c.due = append(c.due, call)
	c.mu.Unlock()
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		if call.done {
			return false
		}
		call.done = true
		return true
	}
}

// fire runs every call armed and not cancelled.
func (c *capturedRetries) fire() {
	c.mu.Lock()
	var due []*capturedRetry
	for _, call := range c.due {
		if !call.done {
			call.done = true
			due = append(due, call)
		}
	}
	c.due = nil
	c.mu.Unlock()
	for _, call := range due {
		call.f()
	}
}

// delays are the delays of the calls armed and not yet run or cancelled.
func (c *capturedRetries) delays() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []time.Duration
	for _, call := range c.due {
		if !call.done {
			out = append(out, call.delay)
		}
	}
	return out
}

// A NODE THAT STOPS ITS SANDBOX STOPS THE ANSWERS IT WAS RETRYING. The resume
// of a recorded answer failed and its retry is a second away; the node is
// shutting down, and the retry must not run against a node on its way out —
// the answer is on the run, and the seat's next holder drives it.
func TestStoppingTheSandboxStopsTheAnswersItWasRetrying(t *testing.T) {
	t.Parallel()
	e := sandboxNode(t, nil)
	applyOK(t, e, sandboxWithModelDoc)
	waitHeld(t, e, "swe")
	coordinator, resumer := spyRuntime(t, e)
	resumer.mu.Lock()
	resumer.failing = 1
	resumer.mu.Unlock()
	answeredRun(t, e.answers, e.sandbox.Load().pending, "t-stop")
	recoverHeld(t, e, coordinator, "swe")
	eventually(t, "the first attempt to fail", func() bool { return resumer.count() == 1 })

	e.stopSandbox()
	time.Sleep(answerRetryFirst + 500*time.Millisecond)
	if n := resumer.count(); n != 1 {
		t.Fatalf("%d resumes, want only the one before the stop: a retry ran on a stopped node", n)
	}
}

// answerRetryFirst is how long the first retry of a failed resume waits —
// the coordinator's own one second.
const answerRetryFirst = time.Second

// answeredRun records a run on the swe seat that asked a question and whose
// answer is recorded and owed its resume, sealed under seal as the node that
// recorded it would have.
func answeredRun(t *testing.T, seal *sandbox.AnswerSeal, store sandbox.PendingStore, turnID string) {
	t.Helper()
	ctx := t.Context()
	// THE SEAT'S ID, as every run's row carries it: what an answer the run
	// lets go of is handed back to. A row without it is one whose ending can
	// never finish, which holds the seat for good.
	seatID, _ := org.DeriveAgentID("Nimbus", "swe")
	if _, err := store.BeginLaunch(ctx, sandbox.PendingRun{
		TurnID: turnID, AgentID: seatID.String(), AgentHandle: "swe", Role: "SWE",
		Harness: "claude-code", ConversationKey: "slack:C1:1.0", PartitionKey: "slack:C1:1.0",
		CreatedAt: time.Now().UTC(),
	}, sandbox.Fence{}); err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	if _, err := store.MarkSuspended(ctx, turnID, sandbox.Suspension{
		Launch: sandboxtest.JobOf(t, store, turnID), State: json.RawMessage(`{"messages":[]}`)}); err != nil {
		t.Fatalf("MarkSuspended: %v", err)
	}
	asked := time.Now().UTC()
	sandboxtest.Ask(t, store, turnID, sandboxtest.Question("which branch?", sandbox.AskToRequester))
	if err := store.MarkAwaiting(ctx, turnID, sandbox.Clarification{AskedAt: asked}); err != nil {
		t.Fatalf("MarkAwaiting: %v", err)
	}
	run, _, err := store.Get(ctx, turnID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	reply := events.New(types.ExternalNotification{NotificationSource: "slack", Body: "use main"},
		events.TraceContext{})
	reply.ID, reply.Timestamp = uuid.New(), asked.Add(time.Second)
	raw, err := json.Marshal(reply)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	answer, err := seal.Seal(run, sandbox.AnswerWords{Text: "use main", Via: types.AnswerViaChat,
		By: "ana", ByKind: "human"}, sandbox.RecordedAnswer{
		EventIDs: []string{reply.ID.String()}, Events: []json.RawMessage{raw},
		PostedAt: reply.Timestamp, RecordedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if _, won, err := store.RecordAnswer(ctx, turnID, run.LaunchID, answer, sandbox.Fence{}); err != nil || !won {
		t.Fatalf("RecordAnswer = %v, %v", won, err)
	}
}

// A RESUMED SEGMENT REFUSED FOR BUDGET IS HELD ON THE WINDOW THAT REFUSES IT,
// never lost and never retried at once. Its relaunch — a reviewer's send-back,
// or the run an answer carries on — was refused below the executor floor: the
// coordinator holds the job collected, its seat behind it, until that window
// turns over ([sandbox.ErrResumeHeld]). Abandoned for having acted, the turn was
// lost for a budget; handed back for an ordinary retry, each attempt ran the
// review again into the same refusal.
//
// Mutation: answer the refusal with the plain error and nothing holds; hold on
// any error and a failure that is not the budget's waits a window out.
func TestAResumeRefusedForBudgetIsHeldOnItsWindow(t *testing.T) {
	t.Parallel()
	r := newFlooredParkRig(t, "100", "50")
	r.spend(t, 60)
	refused := executorHeadroom(t.Context(), staticRemaining{left: 40}, launchFloor{static: 50})
	held := r.e.heldByBudget(t.Context(), r.e.Company(), "lead", refused)
	if held == nil || !errors.Is(held, sandbox.ErrResumeHeld) ||
		held.Refusal.Condition != waitBudget || !held.Refusal.Until.Equal(deadlineAt(berlinMidnight)) {
		t.Fatalf("held = %+v, want the resume held on the day that starves it, until %v",
			held, berlinMidnight)
	}
	if !errors.Is(held, toolloop.ErrBudgetExhausted) {
		t.Error("the hold hides the refusal it is for")
	}
	if other := r.e.heldByBudget(t.Context(), r.e.Company(), "lead",
		errors.New("the runner could not be built")); other != nil {
		t.Errorf("a failure that is not the budget's is held: %+v", other)
	}
	roomy := newFlooredParkRig(t, "100", "50")
	if turned := roomy.e.heldByBudget(t.Context(), roomy.e.Company(), "lead", refused); turned != nil {
		t.Errorf("a refusal whose window has room again is held: %+v", turned)
	}
}
