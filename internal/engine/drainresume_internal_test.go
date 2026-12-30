package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/execstate"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// A DRAINING NODE STARTS NO TURN THROUGH A LAUNCH'S COMPLETION. The drain
// closes the turn gate and quiesces every inbox, but the box's waiter keeps
// running and a completion it fires reaches the seat's CONTROL topic, which
// nothing quiesced: the coordinator would resume the turn on a leaving node.
//
// These cases drive that road end to end: a real engine, the coordinator its
// builder wires ([Engine.buildSandboxRuntime]) and the waiter firing
// completions to the control topic as in production. The box is `direct`, so
// that waiter is this node's own (ADR-0065). Only what runs inside the box is
// a double.

// drainRig is one engine over a store and a stream that outlive it, holding the
// swe seat with its executor in its box.
type drainRig struct {
	b        config.Bootstrap
	provider *sandbox.FakeProvider
	runner   *sandbox.FakeRunner
	boxID    string

	// collected counts the box collections any engine on the rig made.
	collected atomic.Int32

	// gate, when set, wraps the gate each engine on the rig resumes through
	// ([Options.resumeGate]).
	gate func(sandbox.TurnGate) sandbox.TurnGate

	// doc, when set, is the company each engine on the rig boots with, in
	// place of companyWithoutSandboxDoc: its swe seat is the one the rig's
	// runs are on.
	doc string

	// bridge, when set, is the tool bridge each engine on the rig serves its
	// runs' sessions on, in place of the one its environment would build.
	bridge *mcpbridge.Bridge

	// room, when set, is what each engine on the rig has for its boxes' runs.
	room sandbox.BoxRoom

	// entry, when set, is the one entry each engine's seats launch and answer on
	// ([withLaunchModels]), in place of [reviewer], from before it takes a seat.
	entry *harness.Provider

	// heard, when set, hears each event an engine on the rig publishes, from before
	// it takes a seat.
	heard queue.PublishListener

	// broker, when set, wraps the queue each engine on the rig publishes and
	// consumes on, from before anything runs on it ([Options.wrapQueue]). Handed
	// by its own type, so a wrapper that embeds it keeps all its methods.
	broker func(*jetstream.Queue) queue.EventQueue

	// programs, when set, is what each engine on the rig runs the programs of its
	// company's modules on ([Options.programs]).
	programs func() programHost

	mu sync.Mutex
	// controls is each engine's watch on its seats' control handlers
	// ([drainRig.control]).
	controls map[*Engine]*controlWatch
}

// controlWatch is one engine's sandbox control handlers as they run
// ([Options.controlHandler]): how many are mid-flight, and what each that
// returned answered. A case waits on these, never on the queue's whole
// in-flight count, which every other attachment's handlers move too (#2658).
type controlWatch struct {
	mu       sync.Mutex
	running  int
	answered []queue.Result
}

// wrap counts h's runs on w.
func (w *controlWatch) wrap(h queue.Handler) queue.Handler {
	return func(ctx context.Context, ev *events.Event) (res queue.Result) {
		w.mu.Lock()
		w.running++
		w.mu.Unlock()
		defer func() {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.running--
			w.answered = append(w.answered, res)
		}()
		return h(ctx, ev)
	}
}

// mark is how many control handlers have returned so far: a case takes it
// just before its trigger, so what it then waits on counts only the handlers
// that trigger ran, never one an earlier step left behind.
func (w *controlWatch) mark() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.answered)
}

// returned reports whether no control handler is mid-flight and at least n
// have returned since mark, and what it saw, for a case's message.
func (w *controlWatch) returned(mark, n int) (bool, string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	since := len(w.answered) - mark
	return w.running == 0 && since >= n,
		fmt.Sprintf("%d mid-flight, %d returned since the trigger", w.running, since)
}

// deferredOn reports whether a control handler that returned since mark
// deferred its delivery on cause.
func (w *controlWatch) deferredOn(mark int, cause queue.DeferCause) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, res := range w.answered[mark:] {
		if res.Outcome == queue.OutcomeDefer && res.Cause == cause {
			return true
		}
	}
	return false
}

// control is e's [controlWatch].
func (r *drainRig) control(e *Engine) *controlWatch {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.controls[e]
}

// handlersReturn waits until no control handler of e is mid-flight and at
// least n have returned since mark ([controlWatch.mark]). At least, not
// exactly: a waiter may announce the run again while the case waits.
func (r *drainRig) handlersReturn(t *testing.T, e *Engine, what string, mark, n int) {
	t.Helper()
	w := r.control(e)
	var seen string
	// WHAT IT SAW, on a timeout: still running, or fewer returned than asked.
	defer func() {
		if t.Failed() {
			t.Logf("%s: %s, want none mid-flight and %d returned", what, seen, n)
		}
	}()
	eventually(t, what, func() bool {
		done, now := w.returned(mark, n)
		seen = now
		return done
	})
}

func newDrainRig(t *testing.T) *drainRig {
	t.Helper()
	b := testBootstrap(t)
	dir := brokertest.TempDir(t)
	b.Store.Path = filepath.Join(dir, "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(dir, "stream"))
	SeedStore(t, &b)
	r := &drainRig{b: b, provider: sandbox.NewFakeProvider(), runner: sandbox.NewFakeRunner("claude-code")}
	r.runner.CollectFunc = func(context.Context) error {
		r.collected.Add(1)
		return nil
	}
	box, err := r.provider.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	r.boxID = box.ID()
	return r
}

// start boots an engine on the rig, with the rig's box behind its coordinator
// and its waiter polling, and waits for it to hold the swe seat with its
// control topic attached.
func (r *drainRig) start(t *testing.T) *Engine {
	t.Helper()
	b := r.b
	watch := &controlWatch{}
	var wrap func(queue.EventQueue) queue.EventQueue
	if r.broker != nil {
		wrap = func(under queue.EventQueue) queue.EventQueue { return r.broker(under.(*jetstream.Queue)) }
	}
	e, err := New(t.Context(), Options{
		Bootstrap: &b, Company: parseCompany(t, cmp.Or(r.doc, companyWithoutSandboxDoc)),
		SandboxPollInterval: 50 * time.Millisecond,
		resumeGate:          r.gate,
		controlHandler:      watch.wrap,
		wrapQueue:           wrap,
		programs:            r.programs,
		Bridge:              r.bridge,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	r.mu.Lock()
	if r.controls == nil {
		r.controls = map[*Engine]*controlWatch{}
	}
	r.controls[e] = watch
	r.mu.Unlock()
	t.Cleanup(func() { e.Stop(context.Background()) })
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers: map[sandbox.Placement]sandbox.Provider{sandbox.Direct: r.provider},
		Runners:   map[string]sandbox.Runner{"claude-code": r.runner},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if r.room != (sandbox.BoxRoom{}) {
		e.boxMemory.Store(&boxMemory{room: r.room})
	}
	// THE ENGINE'S OWN COORDINATOR, built as a code-enabled company's is,
	// so the admission it resumes under is the one production wires.
	rt, err := e.buildSandboxRuntime(manager)
	if err != nil {
		t.Fatalf("buildSandboxRuntime: %v", err)
	}
	e.sandboxSeats = map[string]bool{}
	e.sandbox.Store(rt)
	// AND ITS WAITER, which a code-enabled company's boot starts beside it,
	// and which runs through a drain: its keepalive is what keeps the box.
	if err := e.startSandboxWaiter(t.Context()); err != nil {
		t.Fatalf("startSandboxWaiter: %v", err)
	}
	if r.heard != nil {
		e.backends.Queue.AddPublishListener(r.heard)
	}
	if r.entry != nil {
		withLaunchModels(t, e, r.entry)
	}
	if err := e.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitHeld(t, e, "swe")
	eventually(t, "the swe seat's control topic to be attached", func() bool {
		return e.sandboxSeatAttached("swe")
	})
	// A REVIEWER THAT ENDS THE TURN, so a resume the rig admits ends in its
	// first round and settles the run, once. A model answering in prose left
	// the review undecided, the turn sent itself back to a second round whose
	// relaunch this company cannot make, and the failed resume handed its
	// claim back to be collected again: "collected once" was then a race with
	// the case's own poll. A case needing another model installs it after.
	if r.entry == nil {
		withModels(t, e, reviewer)
	}
	return e
}

// reviewer is a model whose every review ends the turn, on the real tool
// session, and whose every other call answers "done". It ends it as failed:
// the rig's run awaits its reply by a tool its job never calls, so a done
// would be sent back as undelivered ([turn.OverrideDone]).
var reviewer = phasedHarness{model: "opus", pick: func(offered []string) llmtest.Run {
	if offers(offered, runner.SubmitReviewTool) {
		return calling(runner.SubmitReviewTool, map[string]any{
			"decision": "failed", "notes": "a rig's turn: nothing here to deliver",
		}, llm.Usage{})
	}
	return calling(runner.SubmitWorkTool, map[string]any{
		"outcome": "blocked", "summary": "nothing to do here", "evidence": "a rig's turn",
	}, llm.Usage{})
}}

// countingReviewer is [reviewer], counting the reviews it was asked for: every
// call but one that offers no tools, a park's probe.
//
// IT DECIDES, so the resume it reviews ends the run. A model that answers in
// prose never decides: the turn goes to a second round the rig's company cannot
// launch, the resume fails, and its retry collects and reviews the job again.
type countingReviewer struct {
	asked atomic.Int32

	// hold, when set, keeps each review out until it is closed.
	hold chan struct{}
}

func (*countingReviewer) Model() string { return "opus" }

func (m *countingReviewer) Complete(ctx context.Context, req llm.Request) (*llm.Completion, error) {
	if req.Tools != nil {
		m.asked.Add(1)
		if m.hold != nil {
			select {
			case <-m.hold:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	return reviewer.Complete(ctx, req)
}

// settledOnce waits until t1's run is over and holds what brought it back to
// one resume: the box collected once more than collected, and model, which
// refused until then, asked for one review.
//
// NOT ONE ADMISSION: the gate may let in a copy of the completion that then
// loses the claim, and does nothing. Only a claim that wins collects the box,
// and none can win once the run's record is gone, so the counts are final.
func (r *drainRig) settledOnce(t *testing.T, e *Engine, model *countingReviewer, collected int32) {
	t.Helper()
	eventually(t, "the kept completion's resume to settle its run", func() bool {
		return r.settled(t, e, "t1")
	})
	if got := r.collected.Load() - collected; got != 1 {
		t.Errorf("the kept completion was collected %d times once its wait ended, want once", got)
	}
	if got := model.asked.Load(); got != 1 {
		t.Errorf("the kept completion was reviewed %d times once its wait ended, want once", got)
	}
}

// settled reports whether the run of turnID is over: its record is gone, so
// nothing can claim or collect it again.
func (r *drainRig) settled(t *testing.T, e *Engine, turnID string) bool {
	t.Helper()
	store := sandbox.NewCoordStore(e.backends.Fleet, e.FleetTime)
	return !askStore(t, "whether "+turnID+" is over", func(ctx context.Context) (bool, error) {
		_, found, err := store.Get(ctx, turnID)
		return found, err
	})
}

// stopWaiter stops e's waiter, which drives the rig's direct box (ADR-0065),
// so nothing announces a completion again behind a case's back.
func stopWaiter(e *Engine) {
	if w := e.sandboxWaiter.Load(); w != nil {
		w.Stop()
	}
}

// announcementsAnswered waits until every announcement e's stopped waiter made
// is answered: the seat's control mail is read from its group's ack floor, so
// one in a handler still counts. One delivered after a case's signal could
// bring the job back in the signal's place.
func announcementsAnswered(t *testing.T, e *Engine) {
	t.Helper()
	agentID, _ := org.DeriveAgentID("Nimbus", "swe")
	eventually(t, "every announcement the stopped waiter made to be answered", func() bool {
		mail, err := e.backends.Queue.Backlog(t.Context(), topics.AgentControl(agentID),
			topics.AgentControlGroup(agentID), 8)
		return err == nil && len(mail) == 0
	})
}

// answers is a model that answers every call.
type answers struct{}

func (answers) Model() string { return "opus" }

func (answers) Complete(context.Context, llm.Request) (*llm.Completion, error) {
	return &llm.Completion{Content: "done", Model: "opus"}, nil
}

// withModels serves e's current company with a registry of the one entry
// given, as an apply that configured it would.
func withModels(t *testing.T, e *Engine, entry llm.Provider) {
	t.Helper()
	reg, err := phase.NewRegistry([]phase.Entry{{Key: "default", Provider: entry}})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	c := *e.Company()
	c.Models = reg
	e.epoch.current.Store(&c)
}

// withLaunchModels is [withModels] for a case whose resumes relaunch their run:
// e's current company served with a registry of the one harness entry
// given, and the catalogue this node's coordinator launches on as the epoch's
// own, as an apply that configured both would. The entry is what an answer's
// relaunch picks from ([firstCallMembers]).
func withLaunchModels(t *testing.T, e *Engine, entry *harness.Provider) {
	t.Helper()
	reg, err := phase.NewRegistry([]phase.Entry{{Key: "default", Provider: entry}})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	c := *e.Company()
	c.Models = reg
	c.catalogue = e.sandboxManager()
	if c.catalogue == nil {
		t.Fatal("the node runs no sandbox to launch on")
	}
	e.epoch.current.Store(&c)
}

// seedRun records a launch on the swe seat whose job is running in the
// rig's box, the turn that launched it parked on it, as the node that launched
// it leaves it for the waiter: the executor's round, its parked turn state of
// a version this build resumes. The job finishes when the case calls
// [sandbox.FakeRunner.Finish].
func (r *drainRig) seedRun(t *testing.T, e *Engine, turnID string) {
	t.Helper()
	r.seedRunOn(t, e, turnID, e.id)
}

// seedRunOn is [drainRig.seedRun] of a run node launched, its box on that node's
// host.
func (r *drainRig) seedRunOn(t *testing.T, e *Engine, turnID, node string) {
	t.Helper()
	ctx := t.Context()
	store := sandbox.NewCoordStore(e.backends.Fleet, e.FleetTime)
	agentID, _ := org.DeriveAgentID("Nimbus", "swe")
	if _, err := store.BeginLaunch(ctx, sandbox.PendingRun{
		TurnID: turnID, AgentID: agentID.String(), AgentHandle: "swe", Role: "SWE",
		Harness: "claude-code", CreatedAt: time.Now().UTC(),
		Placement: string(sandbox.Direct), LaunchNode: node, Reply: "tool",
		TaskDescription: "fix the flaky test",
	}, sandbox.Fence{}); err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	if err := store.AttachSandbox(ctx, turnID, sandbox.BoxRef{
		SandboxID: r.boxID, CommandID: "cmd-1", Harness: "claude-code",
		Placement: string(sandbox.Direct), Node: node,
	}, sandbox.Fence{}); err != nil {
		t.Fatalf("AttachSandbox: %v", err)
	}
	blob, err := execstate.Encode(execstate.State{Version: execstate.Version, Round: 1, Task: "fix the flaky test"})
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if suspended, err := store.MarkSuspended(ctx, turnID, sandbox.Suspension{Launch: sandboxtest.JobOf(t, store, turnID),
		State: blob, Iteration: 1}); err != nil || !suspended {
		t.Fatalf("MarkSuspended = (%v, %v), want the run open to the poll", suspended, err)
	}
}

// run is turnID's row on the rig's store ([storedRun]).
func (r *drainRig) run(t *testing.T, e *Engine, turnID string) sandbox.PendingRun {
	t.Helper()
	return storedRun(t, sandbox.NewCoordStore(e.backends.Fleet, e.FleetTime), turnID)
}

// deferred reports whether the swe seat's control attachment is quiesced, which
// only a deferral does to it, and leaves it as it found it. The queue answers
// the question only by resuming the attachment ([queue.EventQueue.Unquiesce]),
// so a quiesced one is quiesced again at once: the consume loop looks at the
// flag once per fetch interval, and a delivery it does take in between is
// deferred by a node that still refuses.
func deferred(t *testing.T, e *Engine) bool {
	t.Helper()
	agentID, _ := org.DeriveAgentID("Nimbus", "swe")
	control, group := topics.AgentControl(agentID), topics.AgentControlGroup(agentID)
	was, err := e.backends.Queue.Unquiesce(t.Context(), control, group)
	if err != nil {
		t.Fatalf("Unquiesce: %v", err)
	}
	if was {
		if _, err := e.backends.Queue.Quiesce(t.Context(), control, group); err != nil {
			t.Fatalf("Quiesce: %v", err)
		}
	}
	return was
}

// THE COMPLETION THAT ARRIVES DURING A DRAIN IS LEFT FOR THE SEAT'S NEXT
// HOLDER, AND THAT HOLDER RESUMES IT.
//
// Mutation: drop the admission from the coordinator's completion route, or the
// engine's gate from its wiring, and the draining node claims and collects the
// run; map a drain refusal to a Nak and the control attachment is never
// quiesced, so the broker hands the completion straight back to the node that
// is leaving for as long as it drains; record the drain's refusal as owed, and
// the job's record is written for a delivery the drain hands on.
func TestADrainingNodeLeavesACompletionForTheSeatsNextHolder(t *testing.T) {
	t.Parallel()
	r := newDrainRig(t)
	e := r.start(t)
	r.seedRun(t, e, "t1")
	fired := firedCompletions(e)
	// ANOTHER ATTACHMENT'S HANDLER, mid-flight as the drain starts and done
	// before the completion arrives: the queue's whole in-flight count moves
	// with it, so only the control handler's own return answers the wait.
	released := unrelatedHandler(t, e)

	// A TURN IN FLIGHT KEEPS THE DRAIN OPEN, as the two did when the engine
	// was told to stop. Admitted as every turn is, so the drain waits on its
	// slot.
	_, finish, err := e.node.AdmitTurn(t.Context(), "swe", "")
	if err != nil {
		t.Fatalf("AdmitTurn: %v", err)
	}
	t.Cleanup(finish)
	drained := make(chan struct{})
	go func() {
		e.Drain(context.Background())
		close(drained)
	}()
	eventually(t, "the drain to close the node's turn gate", func() bool {
		_, release, err := e.node.AdmitTurn(t.Context(), "swe", "")
		if err == nil {
			release()
			return false
		}
		return errors.Is(err, node.ErrDraining)
	})
	turns := e.node.InFlightTurns()
	released()

	// THE JOB FINISHES minutes into the drain, and the waiter fires.
	mark := r.control(e).mark()
	r.runner.Finish(sandbox.Result{Success: true, Text: "fixed the flaky test"})
	select {
	case <-fired:
	case <-time.After(20 * time.Second):
		t.Fatal("the waiter never fired the finished job's completion")
	}
	// DEFERRED, or collected by a node that went on to resume it: either
	// ends the wait, and only the first is right.
	eventually(t, "the draining node to defer the completion", func() bool {
		return r.collected.Load() > 0 || deferred(t, e)
	})
	r.handlersReturn(t, e, "the deferred completion's handler to return", mark, 1)
	if !r.control(e).deferredOn(mark, queue.DeferDraining) {
		t.Fatal("no control handler deferred the completion on the drain")
	}
	if got := e.node.InFlightTurns(); got != turns {
		t.Errorf("turns in flight rose from %d to %d on a draining node", turns, got)
	}
	if got := r.collected.Load(); got != 0 {
		t.Fatalf("the draining node collected the box %d times", got)
	}
	if got := r.run(t, e, "t1"); got.Status != sandbox.StatusRunning || got.Collected {
		t.Fatalf("run = %q (collected %v), want it untouched for the seat's next holder",
			got.Status, got.Collected)
	}
	// AND OWING NOTHING: a delivery handed on is never acknowledged, so the
	// drain's refusal writes nothing on the job's record.
	if got := r.run(t, e, "t1"); got.Launch.RefusalOwed != "" {
		t.Fatalf("the job's record owes %q after the drain's refusal; want nothing written for a delivery "+
			"handed on", got.Launch.RefusalOwed)
	}

	finish()
	select {
	case <-drained:
	case <-time.After(30 * time.Second):
		t.Fatal("the drain never completed once its turn ended")
	}
	if got := r.run(t, e, "t1"); got.Status != sandbox.StatusRunning || got.Collected {
		t.Fatalf("after the drain, run = %q (collected %v), want it still left for the "+
			"seat's next holder", got.Status, got.Collected)
	}
	e.Stop(context.Background())

	// THE NEXT HOLDER, this node after its restart, collects the box the
	// drain left alone, on the completion its own waiter fires for the run
	// the drain left running.
	r.start(t)
	eventually(t, "the restarted node to collect the run the drain left", func() bool {
		return r.collected.Load() > 0
	})
}

// A REFUSED COMPLETION IS HANDED BACK BY THE CONDITION ITS REFUSAL NAMES (the
// package doc's "A refused completion is handed back by the condition it
// names"): a draining node defers; a condition that clears by waiting, a
// provider's limit here that this build names nowhere, is acked, and the
// waiter announces the run again (TestAnUnclaimedCompletionIsAnnouncedAgain);
// a failure the refusal does not explain is a Nak. A completion marked
// sandbox.ErrUnannounced, or whose refusal record the store did not take
// (sandbox.ErrStoreSilent), is never acknowledged: a Nak, or deferred where a
// drain or a seat let go of hands it on.
//
// Mutation: key on node.ErrDraining and the limit is a Nak; defer every refusal
// and a blipped seat quiesces its topic; acknowledge either unowed refusal.
func TestARefusedCompletionIsHandedBackByItsCondition(t *testing.T) {
	t.Parallel()
	refusal := func(cond sandbox.Condition, cause error) error {
		return errors.Join(sandbox.ErrResumeUnavailable, &sandbox.TurnRefused{Cause: cause,
			Refusal: sandbox.Refusal{Condition: cond, Reason: cause.Error()}})
	}
	// unannounced is err as the coordinator hands back a delivery while the
	// clock on its box's host runs.
	unannounced := func(err error) error { return fmt.Errorf("%w: %w", sandbox.ErrUnannounced, err) }
	// unrecorded is a refusal the coordinator could not write on the job's
	// record as owed, as it hands it back: the store's silence alone.
	unrecorded := fmt.Errorf("%w: sandbox: recording the refusal of t1's completion: nats: timeout",
		sandbox.ErrStoreSilent)
	for name, tc := range map[string]struct {
		err  error
		want queue.Outcome
	}{
		"settled":                    {err: nil, want: queue.OutcomeAck},
		"the node is draining":       {err: refusal(sandbox.Draining, node.ErrDraining), want: queue.OutcomeDefer},
		"the seat is not provable":   {err: refusal(waitOwnership, node.ErrSeatNotOwned), want: queue.OutcomeAck},
		"a provider's limit":         {err: refusal("provider_limit", errors.New("provider limit reached")), want: queue.OutcomeAck},
		"a refusal naming no wait":   {err: refusal("", errors.New("refused")), want: queue.OutcomeNak},
		"the seat is held elsewhere": {err: fmt.Errorf("%w: seat held elsewhere", sandbox.ErrResumeUnavailable), want: queue.OutcomeNak},
		"the seat was let go of":     {err: refusal(sandbox.SeatLost, sandbox.ErrSeatNotHeld), want: queue.OutcomeDefer},
		"a newer lease, unconfirmed": {err: fmt.Errorf("record: %w", sandbox.ErrSeatNotHeld), want: queue.OutcomeNak},
		"the store failed":           {err: errors.New("store unavailable"), want: queue.OutcomeNak},
		"a wait no waiter announces again": {err: unannounced(refusal(waitOwnership, node.ErrSeatNotOwned)),
			want: queue.OutcomeNak},
		"a limit no waiter announces again": {err: unannounced(refusal("provider_limit",
			errors.New("provider limit reached"))), want: queue.OutcomeNak},
		"a drain no waiter announces again": {err: unannounced(refusal(sandbox.Draining, node.ErrDraining)),
			want: queue.OutcomeDefer},
		"a seat let go of, no waiter announcing again": {err: refusal(sandbox.SeatLost,
			unannounced(sandbox.ErrSeatNotHeld)), want: queue.OutcomeDefer},
		"nothing settled while no waiter announces again": {err: fmt.Errorf("%w: its run is not settled",
			sandbox.ErrUnannounced), want: queue.OutcomeNak},
		"a wait whose record the store did not take": {err: unrecorded, want: queue.OutcomeNak},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := controlOutcome(t.Context(), tc.err).Outcome; got != tc.want {
				t.Errorf("controlOutcome(%v) = %s, want %s", tc.err, got, tc.want)
			}
		})
	}
}

// A STORE'S SILENCE IS THIS NODE'S FAILURE, NEVER THE MESSAGE'S, and so is every failure
// controlOutcome hands back as the node's (queue.NakNode): the store's silence or no waiter
// to announce the job (sandbox.ErrStoreSilent, sandbox.ErrUnannounced), what the queue tells
// as its node's (queue.NodeFault), a condition of the infrastructure (nodesFailure), a row a
// newer lease owns (sandbox.ErrSeatNotHeld not named SeatLost), a claim the recovery gate
// refused (sandbox.ErrSeatRecovering) and an answer that finds its run between two jobs
// (sandbox.ErrRunBetweenJobs). A failure of the completion itself, past its deadline among
// them, stays the message's. The package doc's "Everything else on the control topic NAKs"
// says why.
//
// Mutation: hand any of these back with queue.Nak, ask queue.NodeFault alone
// after a refusal that waits, or read every condition as the node's: red.
func TestAStoreSilenceIsNeverTheMessagesFailure(t *testing.T) {
	t.Parallel()
	live := t.Context()
	stopped, stop := context.WithCancel(live)
	stop()
	silent := fmt.Errorf("sandbox: collecting t1: %w: sandbox: read run t1: nats: timeout", sandbox.ErrStoreSilent)
	unannounced := func(err error) error { return fmt.Errorf("%w: %w", sandbox.ErrUnannounced, err) }
	refusal := errors.Join(sandbox.ErrResumeUnavailable, &sandbox.TurnRefused{Cause: node.ErrSeatNotOwned,
		Refusal: sandbox.Refusal{Condition: waitOwnership, Reason: node.ErrSeatNotOwned.Error()}})
	refused := errors.New("nats: no responders available for request")
	unanswered := fmt.Errorf("%w: nats: no responders available for request", queue.ErrUnavailable)
	for name, tc := range map[string]struct {
		err     error
		nodes   bool
		stopped bool
	}{
		"a step the store did not answer":       {err: silent, nodes: true},
		"a claim the store did not answer":      {err: fmt.Errorf("sandbox: claiming t1: %w", silent), nodes: true},
		"a hand-back no waiter announces again": {err: unannounced(silent), nodes: true},
		"a refusal no waiter announces again":   {err: unannounced(refusal), nodes: true},
		"a renewal the broker did not take":     {err: fmt.Errorf("%w; %w", unannounced(silent), refused), nodes: true},
		"nothing settled while no waiter announces again": {
			err: fmt.Errorf("%w: its run is not settled", sandbox.ErrUnannounced), nodes: true},
		"a park the store did not record": {err: fmt.Errorf("sandbox: parking t1: %w", silent), nodes: true},
		"the question's announcement the broker did not take": {
			err: fmt.Errorf("sandbox: announcing the question t1 asked: %w", unanswered), nodes: true},
		"the question's announcement to a queue no longer live": {
			err:   fmt.Errorf("sandbox: announcing the question t1 asked: %w: draining", queue.ErrNotLive),
			nodes: true},
		"a collection this node's stop cut short": {
			err: fmt.Errorf("sandbox: collecting t1 was interrupted: %w", context.Canceled), nodes: true,
			stopped: true},
		"a resume the coordination store failed": {err: fmt.Errorf("sandbox: resuming t1: "+
			"engine: read the rebase: %w: nats: timeout", coord.ErrUnavailable), nodes: true},
		"a resume that failed": {err: errors.New("sandbox: resuming t1: the model provider did not answer")},
		"a resume that ran past its deadline": {err: fmt.Errorf("sandbox: resuming t1: runner: %w",
			context.DeadlineExceeded)},
		"a relaunch a sandbox provider did not answer": {err: fmt.Errorf("sandbox: resuming t1: %w",
			sandbox.Because(sandbox.WhyProviderUnavailable, errors.New("docker: the daemon did not answer"))),
			nodes: true},
		"a relaunch this node's configuration cannot start": {err: fmt.Errorf("sandbox: resuming t1: %w",
			sandbox.Because(sandbox.WhyConfiguration, errors.New("docker: the runtime refused the image"))),
			nodes: true},
		"a refusal's record a newer lease's row refused": {err: fmt.Errorf("sandbox: the refusal of t1's "+
			"completion (refused) is not recorded: %w", sandbox.ErrSeatNotHeld), nodes: true},
		"a claim the seat's recovery gate refused": {err: fmt.Errorf("sandbox: claiming t1: "+
			"sandbox: claiming run t1 of seat \"swe\": %w", sandbox.ErrSeatRecovering), nodes: true},
		"an answer that came between two of its run's jobs": {
			err: fmt.Errorf("%w: run t1", sandbox.ErrRunBetweenJobs), nodes: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := live
			if tc.stopped {
				ctx = stopped
			}
			got := controlOutcome(ctx, tc.err)
			if got.Outcome != queue.OutcomeNak {
				t.Fatalf("controlOutcome(%v) = %s; want it handed back for a retry", tc.err, got.Outcome)
			}
			if got.FailsMessage() == tc.nodes {
				t.Fatalf("controlOutcome(%v) counts it as the message's own failure: %v; want %v", tc.err,
					got.FailsMessage(), !tc.nodes)
			}
		})
	}
}

// A RESUME ANOTHER NODE OR BUILD CAN MAKE IS THIS NODE'S FAILURE ON THE CONTROL
// TOPIC, CAUSE BY CAUSE, and one no node gets past stays the message's: a
// parked state a newer build wrote, a retired one an older live node reads, a
// reply kind this build does not know, no applied company and a seat not in
// this node's company are each queue.NakNode; a refusal naming nothing to wait
// on, a parked state that is no state, a run with no reply kind and one with no
// parked state are queue.Nak. A seat not held here is deferred as SeatLost
// (TestARefusedCompletionIsHandedBackByItsCondition).
//
// Mutation: drop sandbox.ErrResumeElsewhere from controlOutcome, hand every
// ErrResumeUnavailable back as the node's, or mark any cause with the other
// error, and its row goes red.
func TestAResumeAnotherNodeCanMakeIsTheNodesOnTheControlTopic(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	parked := func(blob string) sandbox.PendingRun {
		return sandbox.PendingRun{TurnID: "t1", AgentHandle: "app", Status: sandbox.StatusRunning,
			ExecuteState: json.RawMessage(blob)}
	}
	alone := &resumer{engine: &Engine{backends: &Backends{Coord: coordmem.New()}}}
	// AN OLDER NODE STILL LIVE, which reads the version this build retired.
	older := coordmem.New()
	present(ctx, t, older, "node-older", execstate.Version-1)
	besideOlder := &resumer{engine: &Engine{backends: &Backends{Coord: older}, testNode: "node-self"}}
	acme := &org.Organization{Name: "Acme"}
	acme.Normalize()
	elsewhere := &Engine{backends: &Backends{Coord: coordmem.New()}}
	elsewhere.epoch.current.Store(&Company{Org: acme})
	current := runParkedAtVersion(t, execstate.Version)
	resume := func(r *resumer, run sandbox.PendingRun) error {
		return r.resume(ctx, sandbox.ResumeRequest{Run: run})
	}
	for name, tc := range map[string]struct {
		err   error
		nodes bool
	}{
		"a parked state a newer build wrote": {
			err: resume(alone, runParkedAtVersion(t, execstate.Version+1)), nodes: true},
		"a retired state an older node still reads": {
			err: resume(besideOlder, runParkedAtVersion(t, execstate.Version-1)), nodes: true},
		"a reply kind this build does not know": {
			err: replyErr(sandbox.PendingRun{TurnID: "t1", Reply: "later"}), nodes: true},
		"a node with no applied company":    {err: resume(alone, current), nodes: true},
		"a seat not in this node's company": {err: resume(&resumer{engine: elsewhere}, current), nodes: true},
		"a refusal that names nothing to wait on": {err: fmt.Errorf("%w: %w", sandbox.ErrResumeUnavailable,
			&sandbox.TurnRefused{Cause: errors.New("refused"), Refusal: sandbox.Refusal{Reason: "refused"}})},
		"a parked state that is no state": {err: resume(alone, parked(`[1, 2]`))},
		"a run with no reply kind":        {err: replyErr(sandbox.PendingRun{TurnID: "t1"})},
		"a run with no parked state":      {err: resume(alone, parked(``))},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if !errors.Is(tc.err, sandbox.ErrResumeUnavailable) {
				t.Fatalf("the premise: %v is a resume this node cannot make", tc.err)
			}
			got := controlOutcome(ctx, tc.err)
			if got.Outcome != queue.OutcomeNak {
				t.Fatalf("controlOutcome(%v) = %s; want it handed back for a retry", tc.err, got.Outcome)
			}
			if got.FailsMessage() == tc.nodes {
				t.Fatalf("controlOutcome(%v) counts it as the message's own failure: %v; want %v",
					tc.err, got.FailsMessage(), !tc.nodes)
			}
		})
	}
}

// replyErr is the failure resumeReply answers a run's reply kind with.
func replyErr(run sandbox.PendingRun) error {
	_, err := resumeReply(run)
	return err
}

// A COMPLETION REFUSED ON A CONDITION THAT CLEARS BY WAITING RESUMES ONCE IT
// CLEARS, AND ONCE ONLY, WITHOUT ANY DELIVERY BEING HANDED BACK. The condition
// is a provider's limit, which no code here names (the hand-back keys on its
// kind): every completion the waiter fires meanwhile is refused and acked, so
// the control attachment is never quiesced. Once it clears, the run is
// collected once, by the signal (readmitResumes, the waiter stopped), by the
// waiter's next announcement alone (at most twenty poll intervals after its
// last, a second at this rig's cadence), or by both racing, which the
// at-most-once claim settles.
//
// Mutation: drop the kept completion from the coordinator's Readmit and the
// signalled case never collects; defer or Nak the refusal and it is spent.
func TestACompletionRefusedOnAWaitResumesOnceItClears(t *testing.T) {
	t.Parallel()
	const waitLimit sandbox.Condition = "provider_limit"
	for name, tc := range map[string]struct{ signal, poll bool }{
		"woken by the signal": {signal: true},
		"woken by the poll":   {poll: true},
		"woken by both":       {signal: true, poll: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newDrainRig(t)
			var limited atomic.Bool
			limited.Store(true)
			var refusals atomic.Int32
			r.gate = func(next sandbox.TurnGate) sandbox.TurnGate {
				return func(ctx context.Context, handle, conversation string, route sandbox.ResumeRoute) (context.Context, func(), error) {
					if limited.Load() {
						refusals.Add(1)
						return nil, nil, &sandbox.TurnRefused{Cause: errors.New("provider limit reached"),
							Refusal: sandbox.Refusal{Condition: waitLimit, Reason: "provider limit reached"}}
					}
					return next(ctx, handle, conversation, route)
				}
			}
			e := r.start(t)
			r.seedRun(t, e, "t1")

			mark := r.control(e).mark()
			r.runner.Finish(sandbox.Result{Success: true, Text: "fixed the flaky test"})
			// TWO REFUSALS: the waiter announced the run again after the
			// first was acked, which a quiesced attachment would not take.
			eventually(t, "the waiter's completions to be refused twice", func() bool {
				return refusals.Load() >= 2
			})
			r.handlersReturn(t, e, "the refused completions' handlers to return", mark, 2)
			if deferred(t, e) {
				t.Fatal("a completion refused on a wait quiesced the seat's control topic")
			}
			if got := r.run(t, e, "t1"); got.Status != sandbox.StatusRunning || got.Collected {
				t.Fatalf("run = %q (collected %v) while the limit held, want it unclaimed",
					got.Status, got.Collected)
			}

			if !tc.poll {
				e.sandboxWaiter.Load().Stop()
			}
			limited.Store(false)
			if tc.signal {
				e.readmitResumes(waitLimit, "swe")
			}
			// SETTLED, NOT MERELY CLAIMED: a claim's status leaves running
			// too, and a resume that failed would give it back to be
			// collected again. With the record gone nothing can.
			eventually(t, "the run to be settled once the limit cleared", func() bool {
				return r.settled(t, e, "t1")
			})
			if got := r.collected.Load(); got != 1 {
				t.Fatalf("the run was collected %d times, want once", got)
			}
		})
	}
}

// firedCompletions signals each completion the engine publishes, so a case can
// wait for the waiter to fire.
func firedCompletions(e *Engine) <-chan struct{} {
	fired := make(chan struct{}, 1)
	e.backends.Queue.AddPublishListener(func(_ context.Context, _ string, ev *events.Event) {
		if ev.Type == (types.ExecutorFinished{}).EventType() {
			select {
			case fired <- struct{}{}:
			default:
			}
		}
	})
	return fired
}

// A DRAIN WAITS FOR A RESUME ADMITTED BEFORE IT, and refuses the next one.
//
// The admission here is the one the coordinator's resume takes through the
// engine's gate ([Engine.admitResume]) on either route, a recorded answer's
// retry included, which runs on the coordinator's own timer and in no queue
// handler. A drain that waited only for the queue's handlers handed the seat
// back under it.
//
// Mutation: wait only for the queue's handlers in the node's drain and it
// returns with the resume still running; map a drain refusal to no condition
// and the next resume's wait names nothing.
func TestADrainWaitsForAResumeAdmittedBeforeIt(t *testing.T) {
	t.Parallel()
	r := newDrainRig(t)
	e := r.start(t)

	_, release, err := e.admitResume(t.Context(), "swe", "", sandbox.ResumeAnswer)
	if err != nil {
		t.Fatalf("admitResume on a serving node: %v", err)
	}
	t.Cleanup(release)
	drained := make(chan struct{})
	go func() {
		e.Drain(context.Background())
		close(drained)
	}()

	// THE DRAIN'S REFUSAL, which the seat's own (its one turn is running)
	// precedes until the drain has closed the gate.
	var refused *sandbox.TurnRefused
	eventually(t, "the drain to refuse the next resume", func() bool {
		_, next, err := e.admitResume(t.Context(), "swe", "", sandbox.ResumeCompletion)
		if err == nil {
			next()
			return false
		}
		return errors.As(err, &refused) && !errors.Is(err, node.ErrSeatFull)
	})
	if refused.Condition != sandbox.Draining || !errors.Is(refused, node.ErrDraining) {
		t.Fatalf("a resume on a draining node was refused as %+v, want it waiting on %q "+
			"with the node's drain as its cause", refused.Refusal, sandbox.Draining)
	}
	select {
	case <-drained:
		t.Fatal("the drain finished while a resume admitted before it was still running")
	case <-time.After(300 * time.Millisecond):
	}
	if held := e.node.Host().Held(); len(held) != 1 {
		t.Fatalf("the drain gave the seat back under a running resume: holds %v", held)
	}

	release()
	select {
	case <-drained:
	case <-time.After(30 * time.Second):
		t.Fatal("the drain never completed once the resume ended")
	}
}

// A DRAIN WAITS FOR NO OTHER NODE'S READ OF A BOX, AND GIVES THE CLAIM BACK
// BEFORE THE SEAT. A collection that waits on another node's host holds a slot, so
// the drain would wait out the read's whole budget, over an hour. Its claim is back
// before its slot is, and the seat goes after the last slot
// ([TestADrainWaitsForAResumeAdmittedBeforeIt]), so the next holder finds a run it
// may claim.
//
// Mutations, each red: say nothing of the drain to the coordinator; give the slot
// back before the claim.
func TestADrainGivesBackAClaimThatWaitsOnAnotherNodesHost(t *testing.T) {
	t.Parallel()
	r := newDrainRig(t)
	var e *Engine
	atRelease := make(chan sandbox.PendingRun, 8)
	r.gate = func(next sandbox.TurnGate) sandbox.TurnGate {
		return func(ctx context.Context, handle, conversation string, route sandbox.ResumeRoute) (context.Context, func(), error) {
			turn, release, err := next(ctx, handle, conversation, route)
			if err != nil {
				return turn, release, err
			}
			return turn, sync.OnceFunc(func() { atRelease <- r.run(t, e, "t1"); release() }), nil
		}
	}
	e = r.start(t)
	r.seedRunOn(t, e, "t1", "node-z")
	asked, end := make(chan struct{}, 8), make(chan struct{})
	stop, err := e.backends.Queue.Serve(t.Context(), boxReadSubject("node-z"), queue.ConcurrentAnswers,
		func(context.Context, []byte) ([]byte, error) {
			asked <- struct{}{}
			<-end
			return nil, errors.New("this host answers nothing")
		})
	if err != nil {
		t.Fatalf("serve node-z's reads: %v", err)
	}
	t.Cleanup(func() { close(end); _ = stop(context.Background()) })
	run := r.run(t, e, "t1")
	agentID, _ := org.DeriveAgentID("Nimbus", "swe")
	if err := e.backends.Queue.Publish(t.Context(), topics.AgentControl(agentID), events.New(types.ExecutorFinished{
		Agent: run.AgentID, AgentHandle: "swe", RoleName: run.Role, TurnID: "t1", LaunchID: run.LaunchID,
		SandboxID: run.SandboxID, Harness: run.Harness}, events.TraceContext{})); err != nil {
		t.Fatalf("announce the completion: %v", err)
	}
	select {
	case <-asked:
	case <-time.After(30 * time.Second): //fixedwait:liveness
		t.Fatal("node-z was never asked for its box")
	}
	if got := r.run(t, e, "t1"); got.Status != sandbox.StatusResumed {
		t.Fatalf("the run is %s while its box is asked for, want it claimed", got.Status)
	}

	drained := make(chan struct{})
	go func() { e.Drain(context.Background()); close(drained) }()
	select {
	case <-drained:
	case <-time.After(30 * time.Second): //fixedwait:liveness
		t.Fatal("the drain waits for another node's read")
	}
	select {
	case got := <-atRelease:
		if got.Status != sandbox.StatusRunning || got.Launch.CollectFailures != 0 {
			t.Errorf("as its slot was given back the run was %s with %d failed collections, want it unclaimed and "+
				"uncounted", got.Status, got.Launch.CollectFailures)
		}
	default:
		t.Error("the drain ended with the collection's slot still held")
	}
	if held := e.node.Host().Held(); len(held) != 0 {
		t.Errorf("the drained node still holds %v", held)
	}
}

// A RESUMED TURN TAKES A SLOT UNDER node.max_concurrent: it is a full turn, so
// with the node at its ceiling a completion waits for a slot before it claims
// the run, and runs the moment one frees.
//
// THE WAIT IS OBSERVED, NOT SLEPT ON: the handler is seen parked for the slot
// ([node.Node.TurnsWaiting]), which it can only be before its claim; an
// ungated completion is seen collected instead. Either ends the wait, and only
// the first is right.
//
// Mutation: drop the gate from the engine's coordinator and the completion is
// collected and resumed beside the turn holding the only slot.
func TestAResumedTurnTakesASlotUnderTheNodesCeiling(t *testing.T) {
	t.Parallel()
	r := newDrainRig(t)
	r.b.Node.MaxConcurrent = 1
	e := r.start(t)
	r.seedRun(t, e, "t1")
	fired := firedCompletions(e)

	_, release, err := e.node.AdmitTurn(t.Context(), "swe", "")
	if err != nil {
		t.Fatalf("AdmitTurn: %v", err)
	}
	t.Cleanup(release)
	r.runner.Finish(sandbox.Result{Success: true, Text: "fixed the flaky test"})
	select {
	case <-fired:
	case <-time.After(20 * time.Second):
		t.Fatal("the waiter never fired the finished job's completion")
	}
	eventually(t, "the completion to park for the node's one slot", func() bool {
		return e.node.TurnsWaiting() > 0 || r.collected.Load() > 0
	})
	if got := r.collected.Load(); got != 0 {
		t.Fatalf("the completion was collected %d times while the node's one slot was held", got)
	}
	if got := r.run(t, e, "t1"); got.Status != sandbox.StatusRunning {
		t.Fatalf("run = %q while the node was at its ceiling, want it unclaimed", got.Status)
	}

	release()
	eventually(t, "the completion to be collected once the slot freed", func() bool {
		return r.collected.Load() > 0
	})
}

// unrelatedHandler starts a handler on an attachment of e's queue that is not
// the seat's control topic, and returns once it is mid-flight; the returned
// func lets it finish and waits for it to.
func unrelatedHandler(t *testing.T, e *Engine) func() {
	t.Helper()
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	if err := e.backends.Queue.Subscribe(t.Context(), "t.unrelated", "g",
		func(context.Context, *events.Event) queue.Result {
			once.Do(func() {
				close(entered)
				<-release
				close(done)
			})
			return queue.Ack()
		}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	if err := e.backends.Queue.Publish(t.Context(), "t.unrelated",
		&events.Event{ID: uuid.New(), Type: "notification"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	eventually(t, "the unrelated handler to start", func() bool { return closed(entered) })
	return func() {
		close(release)
		eventually(t, "the unrelated handler to finish", func() bool { return closed(done) })
	}
}

// closed reports whether ch is closed.
func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}
