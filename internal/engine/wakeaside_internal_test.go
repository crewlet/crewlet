package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/ledger/ledgerstore"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/workkey"
)

// besideDispatcher is a dispatcher whose seat's runs answer every delivery
// what beside says, counting the turns it starts, the deliveries it sets
// aside and the inbox holds it asks for.
type besideDispatcher struct {
	*Dispatcher
	asked, ran, holds, sandboxHolds int
	aside                           [][]*events.Event

	// asideErr is what SetAside answers.
	asideErr error
}

func newBesideDispatcher(conds inbox.Conditions,
	beside func(ctx context.Context, evs []*events.Event) (besideAnswer, error)) *besideDispatcher {

	b := &besideDispatcher{}
	b.Dispatcher = &Dispatcher{
		Ledgered:    inbox.Ledgered,
		Completions: ledgerstore.NewMemoryCompletions(),
		Conditions:  func(string) inbox.Conditions { return conds },
		Turn: func(context.Context, Request) (turn.Result, error) {
			b.ran++
			return turn.Result{Decision: phase.Done}, nil
		},
		Beside: func(ctx context.Context, _ string, evs []*events.Event) (besideAnswer, error) {
			b.asked++
			return beside(ctx, evs)
		},
		SetAside: func(_ context.Context, _ string, _ besideAnswer, evs []*events.Event) error {
			b.aside = append(b.aside, evs)
			return b.asideErr
		},
		HoldAside: func(_ context.Context, _ string, full func() bool) bool {
			b.holds++
			return full()
		},
		HoldSandbox:  func(context.Context, string) { b.sandboxHolds++ },
		NoteDeferred: func(string) {},
		Now:          time.Now,
	}
	return b
}

// personsMessage is a person's chat message to swe in conversation.
func personsMessage(conversation string) *events.Event {
	ev := events.New(types.ExternalNotification{NotificationSource: "chatlet", SourceEventType: "post",
		Sender: "ana", Body: "can you look at this", Addressed: true}, events.TraceContext{})
	ev.Payload = map[string]any{notify.ConversationField: conversation, notify.PartitionField: conversation}
	return ev
}

// A DELIVERY BELOW THE CAP WAITS ASIDE ON THE RUN IT RELATES TO, OR STARTS A
// TURN BESIDE THE SEAT'S RUNS (ADR-0169). What the seat's runs answer is
// carried out: a key sets the delivery aside under it and starts nothing; none
// starts a turn; a store that cannot say defers it; one past what the inbox
// keeps aside holds the inbox; one whose every wake the routing settled is
// acknowledged as worked; one whose wait could not be recorded is offered again,
// never left behind passes nobody told of it. At the cap the inbox hold stays
// and the runs are not asked.
//
// Mutation: start a turn on a keyed answer, set aside past the room, or set
// aside whatever SetAside answered, and this goes red.
func TestADeliveryBelowTheCapWaitsAsideOnTheRunItRelatesToOrStartsBeside(t *testing.T) {
	t.Parallel()
	free := inbox.Conditions{Owned: true, TurnEngineReady: true, AdmitsTriggers: true}
	waits := func(context.Context, []*events.Event) (besideAnswer, error) {
		return besideAnswer{Key: "chat:C1", Run: "run-1", Rule: ruleConversation}, nil
	}
	for name, tc := range map[string]struct {
		conds  inbox.Conditions
		beside func(context.Context, []*events.Event) (besideAnswer, error)
		// room is how many more the inbox keeps aside, and again how many by the
		// time it would be held for being full.
		room, again int
		// err is what recording the wait answers.
		err     error
		outcome queue.Outcome
		ran     int
		aside   int
		holds   int
	}{
		"waiting on a run, it is set aside": {conds: free, beside: waits, room: queue.MaxAside,
			outcome: queue.OutcomeAside, aside: 1},
		"related to no run, it starts beside them": {conds: free, room: queue.MaxAside,
			beside:  func(context.Context, []*events.Event) (besideAnswer, error) { return besideAnswer{}, nil },
			outcome: queue.OutcomeAck, ran: 1},
		"a store that cannot say defers it": {conds: free, room: queue.MaxAside,
			beside: func(context.Context, []*events.Event) (besideAnswer, error) {
				return besideAnswer{}, errors.New("the store did not answer")
			},
			outcome: queue.OutcomeDefer},
		"past what the inbox keeps aside, the inbox is held": {conds: free, beside: waits, room: 0,
			outcome: queue.OutcomeDefer, holds: 1},
		"a wait that could not be recorded defers it": {conds: free, beside: waits, room: queue.MaxAside,
			err: errors.New("the store did not answer"), outcome: queue.OutcomeDefer, aside: 1},
		"with room again by the time it would be held, it is set aside": {conds: free, beside: waits, room: 0,
			again: 1, outcome: queue.OutcomeAside, aside: 1, holds: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBesideDispatcher(tc.conds, tc.beside)
			b.asideErr = tc.err
			ctx := queue.WithAsideRoom(t.Context(), func() int { return max(tc.room, tc.again*b.holds) })
			got := b.Dispatch(ctx, "swe", []*events.Event{personsMessage("chat:C1")})
			if got.Outcome != tc.outcome || b.ran != tc.ran || len(b.aside) != tc.aside || b.holds != tc.holds {
				t.Fatalf("outcome %v, %d turns, %d aside, %d holds; want %v, %d, %d, %d",
					got.Outcome, b.ran, len(b.aside), b.holds, tc.outcome, tc.ran, tc.aside, tc.holds)
			}
			if got.Outcome == queue.OutcomeAside && got.Key != "chat:C1" {
				t.Fatalf("set aside under %q, want the run's conversation", got.Key)
			}
		})
	}

	t.Run("at the cap the hold stays and the runs are not asked", func(t *testing.T) {
		t.Parallel()
		atCap := free
		atCap.SeatHeldBySandbox = true
		b := newBesideDispatcher(atCap, waits)
		got := b.Dispatch(t.Context(), "swe", []*events.Event{personsMessage("chat:C1")})
		if got.Outcome != queue.OutcomeDefer || got.Cause != queue.DeferExecutorHolds || b.asked != 0 ||
			b.sandboxHolds != 1 {
			t.Fatalf("at the cap: %v (%s), runs asked %d times, %d holds; want deferred under the "+
				"executor's hold, asked never", got.Outcome, got.Cause, b.asked, b.sandboxHolds)
		}
	})

	t.Run("a delivery whose wakes the routing settled is acknowledged", func(t *testing.T) {
		t.Parallel()
		var b *besideDispatcher
		b = newBesideDispatcher(free, func(ctx context.Context, evs []*events.Event) (besideAnswer, error) {
			for _, ev := range evs {
				if err := b.Completions.Record(ctx, "swe", workkey.Derive([]string{ev.ID.String()}),
					"run-1", time.Now()); err != nil {
					t.Errorf("Record: %v", err)
				}
			}
			return waits(ctx, evs)
		})
		got := b.Dispatch(t.Context(), "swe", []*events.Event{personsMessage("chat:C1")})
		if got.Outcome != queue.OutcomeAck || b.ran != 0 || len(b.aside) != 0 {
			t.Fatalf("outcome %v, %d turns, %d aside; want acknowledged as worked", got.Outcome, b.ran,
				len(b.aside))
		}
	})
}

// attachedHold is the engine's inbox hold taken for the attachment the inbox has,
// in place of the one a seat's recovery tells its coordinator: no case here
// recovers its seat, and a hold for no attachment is refused.
type attachedHold struct{ seatHold }

func (h attachedHold) attachment(ctx context.Context, handle string) (queue.Attachment, error) {
	subject, group, err := h.inboxOf(handle)
	if err != nil {
		return 0, err
	}
	return h.engine.backends.Queue.Attachment(ctx, subject, group)
}

func (h attachedHold) Hold(ctx context.Context, handle string, _ queue.Attachment) error {
	at, err := h.attachment(ctx, handle)
	if err != nil {
		return err
	}
	return h.seatHold.Hold(ctx, handle, at)
}

func (h attachedHold) Release(ctx context.Context, handle string, _ queue.Attachment) error {
	at, err := h.attachment(ctx, handle)
	if err != nil {
		return err
	}
	return h.seatHold.Release(ctx, handle, at)
}

// besideRig is [newRouterRig]'s engine with a coordinator counting run-1 on
// swe's seat, capped at two, whose inbox hold and readmits are the engine's own.
func besideRig(t *testing.T) (*routerRig, *sandbox.Coordinator) {
	t.Helper()
	return besideRigCapped(t, 2)
}

// besideRigCapped is [besideRig] with swe's seat capped at limit.
func besideRigCapped(t *testing.T, limit int) (*routerRig, *sandbox.Coordinator) {
	t.Helper()
	r := newRouterRig(t)
	provider, runner := sandbox.NewFakeProvider(), sandbox.NewFakeRunner("claude-code")
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers: map[sandbox.Placement]sandbox.Provider{sandbox.Direct: provider},
		Runners:   map[string]sandbox.Runner{"claude-code": runner},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	coordinator, err := sandbox.NewCoordinator(sandbox.CoordinatorOptions{
		Fleet:   sandboxtest.Fleet(nil),
		Answers: testAnswers(), Pushes: noPushes{}, Audience: noAudience{}, Queue: r.q, Pending: r.store,
		Manager: manager, Resume: &resumeSpy{}, Hold: attachedHold{seatHold{engine: r.e}},
		SeatCap: func(string) int { return limit },
	})
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	t.Cleanup(coordinator.Stop)
	r.e.useSandbox(r.store, coordinator)
	if err := coordinator.OnStarted(t.Context(), types.ExecutorLaunched{AgentHandle: "swe", TurnID: "run-1"}); err != nil {
		t.Fatalf("OnStarted: %v", err)
	}
	if count := coordinator.SeatCount("swe"); count.Holding != 1 {
		t.Fatalf("the seat counts %+v, want run-1 holding it", count)
	}
	return r, coordinator
}

// A BUSY SEAT'S WAKE IS ROUTED TO THE RUN IT RELATES TO AND WAITS ASIDE UNTIL THE
// RUN LEAVES; AN UNRELATED ONE STARTS BESIDE IT. The requester's follow-ups in
// the run's conversation are filed for its job and set aside under the
// conversation; another writer's there, a triage candidate, waits with them; a
// stranger's in another conversation starts at once, with no model asked. As
// the run leaves, the coordinator readmits the conversation: the follow-up the
// run read is dropped as joined, the unread one runs as a turn of its own, and
// so does the other writer's.
//
// Mutation: start a wake of the run's conversation beside it, readmit before the
// run leaves, or drop the unread follow-up with the read one, and this goes red.
func TestABusySeatsWakeIsRoutedSetAsideAndReadmittedAsTheRunLeaves(t *testing.T) {
	t.Parallel()
	r, coordinator := besideRig(t)
	ran := subscribeBeside(t, r)

	read := r.post(t, "lead", "chat:C1", "use staging, not production", 7)
	if taken := readByRun(t, r); !strings.Contains(taken, "use staging") {
		t.Fatalf("the hook was not handed the follow-up set aside: %s", taken)
	}

	unread := r.post(t, "lead", "chat:C1", "and ping me after", 8)
	other := r.post(t, "ceo", "chat:C1", "and fix the logo", 9)
	stranger := r.post(t, "ceo", "chat:C2", "what is the build status", 10)
	if got := ran(); len(got) != 1 || !slices.Equal(got[0], []string{stranger.ID.String()}) {
		t.Fatalf("turns ran on %v, want the stranger's message alone, beside the run", got)
	}
	if got := r.filed(t); !slices.Contains(got, read.ID.String()) || !slices.Contains(got, unread.ID.String()) {
		t.Fatalf("the run's record holds wakes %v, want both follow-ups", got)
	}

	runLeaves(t, r, coordinator)
	var after []string
	for _, turnRan := range ran()[1:] {
		after = append(after, turnRan...)
	}
	slices.Sort(after)
	want := []string{unread.ID.String(), other.ID.String()}
	slices.Sort(want)
	if !slices.Equal(after, want) {
		t.Fatalf("after the run left, turns ran on %v, want the unread follow-up and the other "+
			"writer's message, and never the follow-up the run read", after)
	}
}

// A WAKE ABOUT A RECORD A RUN WROTE WAITS ASIDE ON THAT RUN; THE SAME WAKE BEFORE
// THE RUN WROTE IT STARTS BESIDE IT. The screen reads each run's written set as
// the seat router does ([Engine.writtenOf]): the requester's review of a change
// run-1 opened, in the change's conversation and about no item of the run's, is
// filed for the run's job and set aside under its key until the run leaves, then
// runs unread; the review before the run opened the change relates to none of
// its work and starts at once.
//
// Mutation: hand relatedRun no written set, and the second review starts beside.
func TestAWakeAboutWhatARunWroteWaitsAsideOnIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, coordinator := besideRig(t)
	ran := subscribeBeside(t, r)

	before := r.reviewOf(t, "lead", "c-1", "rename the flag before it merges", 7)
	if got := ran(); len(got) != 1 || !slices.Equal(got[0], []string{before.ID.String()}) {
		t.Fatalf("turns ran on %v, want the review of a change the run never wrote, beside it", got)
	}

	row := mustRow(t, r.store, "run-1")
	ledger := newBridgeLedger(r.store)
	ledger.bind(sandbox.OpenedJob{LaunchID: r.job, Round: row.Round})
	opened := mcpbridge.Call{Call: tools.Call{Name: "code_open_change"}, Seq: 1,
		StartedAt: time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC),
		Wrote:     []types.WrittenRecord{types.ConversationWritten(gitlet.ChangeConversation("c-1"))}}
	if err := ledger.Record(ctx, "run-1", opened); err != nil {
		t.Fatalf("record the call that opened the change: %v", err)
	}

	after := r.reviewOf(t, "lead", "c-1", "and drop the old flag with it", 8)
	if got := ran(); len(got) != 1 {
		t.Fatalf("turns ran on %v, want the review of the change the run opened waiting aside on it", got)
	}
	if got := r.filed(t); !slices.Contains(got, after.ID.String()) {
		t.Fatalf("the run's record holds wakes %v, want the review of the change it opened", got)
	}

	runLeaves(t, r, coordinator)
	if got := ran(); len(got) != 2 || !slices.Equal(got[1], []string{after.ID.String()}) {
		t.Fatalf("after the run left, turns ran on %v, want the review it never read, readmitted", got)
	}
}

// A WAKE ROUTED AS ITS SEAT IS PAUSED STARTS NO TURN, WHOEVER ASKED. A model is
// asked about it, for up to [decisionTimeout]; the run it relates to stops
// meanwhile, and a person's pause keeps the wake from starting as it does any
// other. The seat's router asks as often as the delivery does, since it reads the
// inbox as a message lands, and the delivery waits for it. Once the seat is
// resumed the wake runs, once, and no model is asked of it again.
//
// Mutation: start it on what the gates answered before the model was asked, or
// count only what the delivery asked itself, and a turn runs on a paused seat.
func TestAWakeRoutedAsItsSeatIsPausedStartsNoTurn(t *testing.T) {
	t.Parallel()
	for name, byRouter := range map[string]bool{
		"asked by the delivery":                   false,
		"asked by the router the delivery awaits": true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, coordinator := besideRig(t)
			asking, awaited := make(chan struct{}), make(chan struct{})
			asked := decisionRun("request", "it asks for work of its own")
			asked.Responses[0].Writing = func() {
				if byRouter {
					close(asking)
					<-awaited
				}
				foldPause(t.Context(), r.e, false)
				runLeaves(t, r, coordinator)
			}
			newTriageRigFor(t, r, asked)
			ev := r.post(t, "boss", "chat:C2", "and add a down step", 7)

			var router sync.WaitGroup
			if byRouter {
				router.Go(func() {
					route := r.e.seatRoute("swe")
					route.mu.Lock()
					defer route.mu.Unlock()
					r.e.routeSeat(t.Context(), "swe", r.subject, r.group, route.memo)
				})
				<-asking
				// The delivery reads each run's log, then waits for the router.
				r.e.runSteers.store = runLogRead{PendingStore: r.store,
					meanwhile: sync.OnceFunc(func() { close(awaited) })}
			}
			ran := subscribeBeside(t, r, screensHolds(t))
			router.Wait()
			if got := ran(); len(got) != 0 {
				t.Fatalf("turns ran on %v, want none on a paused seat", got)
			}
			foldResume(t.Context(), r.e)
			if got := ran(); len(got) != 1 || !slices.Equal(got[0], []string{ev.ID.String()}) {
				t.Fatalf("once the seat was resumed turns ran on %v, want the message, once", got)
			}
			if asked := len(r.model.Seen()); asked != 1 {
				t.Errorf("a model was asked %d times of one message, want once", asked)
			}
		})
	}
}

// A WAKE ITS RUN READ WHILE ANOTHER WAS ROUTED IS NOT RUN AGAIN. A lead's two
// messages come as one delivery: the first is input and joins the run, which reads
// it and stops while a model is asked about the second. The second alone starts a
// turn.
//
// Mutation: start the delivery on what the ledger said before the model was asked,
// and the message the run read is worked twice.
func TestAWakeItsRunReadWhileAnotherWasRoutedIsNotRunAgain(t *testing.T) {
	t.Parallel()
	r, coordinator := besideRig(t)
	second := decisionRun("request", "it asks for work of its own")
	second.Responses[0].Writing = func() {
		if taken := readByRun(t, r); !strings.Contains(taken, "the EU region") {
			t.Errorf("the run was not handed the message that joined it: %s", taken)
		}
		runLeaves(t, r, coordinator)
	}
	newTriageRigFor(t, r, decisionRun("input", "a fact the work needs"), second)
	r.post(t, "boss", "chat:C2", "the customer is on the EU region", 7)
	unread := r.post(t, "boss", "chat:C2", "and add a down step", 8)
	ran := subscribeBeside(t, r)
	if got := ran(); len(got) != 1 || !slices.Equal(got[0], []string{unread.ID.String()}) {
		t.Fatalf("turns ran on %v, want the message the run never read, alone", got)
	}
}

// runLogRead is a run store that has something happen as a run's log is read,
// before it answers.
type runLogRead struct {
	sandbox.PendingStore
	meanwhile func()
}

func (s runLogRead) TurnLog(ctx context.Context, run sandbox.PendingRun) (sandbox.BridgeLog, error) {
	s.meanwhile()
	return s.PendingStore.TurnLog(ctx, run)
}

// readByRun has run-1 read the one wake filed for it, recorded as worked by its
// turn, and answers what its hook was handed.
func readByRun(t *testing.T, r *routerRig) string {
	t.Helper()
	ctx := t.Context()
	box := boundInbox(t, r.runs, r.store, "run-1", r.job)
	viewHolds(t, box, 1)
	taken := box.Take(ctx, mcpbridge.SteerEventToolBatch, hookCall())
	settled, err := r.store.SettleHook(ctx, "run-1", sandbox.HookSettle{Launch: r.job, Held: []string{takeOf(t, taken)}})
	if err != nil {
		t.Fatal(err)
	}
	r.runs.confirmed(ctx, mustRow(t, r.store, "run-1"), settled)
	return taken
}

// subscribeBeside subscribes to swe's inbox a dispatcher screening with r's
// engine's own routing, once each of with has set what its case needs,
// answering the wakes of each turn it started.
func subscribeBeside(t *testing.T, r *routerRig, with ...func(*routerRig, *Dispatcher)) func() [][]string {
	t.Helper()
	var mu sync.Mutex
	var ran [][]string
	d := &Dispatcher{
		Ledgered: inbox.Ledgered, Completions: r.ledger, Now: time.Now, NoteDeferred: func(string) {},
		Turn: func(_ context.Context, req Request) (turn.Result, error) {
			mu.Lock()
			defer mu.Unlock()
			ran = append(ran, wakeIDsOf(req.Events))
			return turn.Result{Decision: phase.Done}, nil
		},
		Beside: r.e.beside, Intake: r.e.intake, Started: r.e.noteStarted, SetAside: r.e.setAside,
		HoldAside: r.e.holdAside, HoldSandbox: r.e.holdSandboxSeat, Settled: r.e.settleWaiting,
		Gone: r.e.deliveryGone,
	}
	for _, set := range with {
		set(r, d)
	}
	if err := r.q.SubscribeBatch(t.Context(), r.subject, r.group,
		func(ctx context.Context, evs []*events.Event) queue.Result { return d.Dispatch(ctx, "swe", evs) },
		notify.KeyOf, nil); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
	return func() [][]string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(ran)
	}
}

// runLeaves takes run-1 out of Holding, parked on a question, and has the
// coordinator recount it: the transition that readmits what waited on it.
func runLeaves(t *testing.T, r *routerRig, coordinator *sandbox.Coordinator) {
	t.Helper()
	parks(t, r, coordinator, "run-1")
}

// parks is [runLeaves] for the run of turn.
func parks(t *testing.T, r *routerRig, coordinator *sandbox.Coordinator, turn string) {
	t.Helper()
	ctx := t.Context()
	if err := r.store.SetStatus(ctx, turn, sandbox.StatusAwaiting, sandbox.Fence{}); err != nil {
		t.Fatalf("SetStatus: %v", err)
	}
	if err := coordinator.OnStarted(ctx, types.ExecutorLaunched{AgentHandle: "swe", TurnID: turn}); err != nil {
		t.Fatalf("OnStarted: %v", err)
	}
}

// A WAKE SET ASIDE IS TOLD WHY ONCE, AND A REASON ITS ROUTING TOLD FIRST STANDS.
// A delivery is set aside again each time a readmit finds its run still there,
// and its person is told on the routing's own memory ([waitsTold]), so the
// aside's line is told once, and never over a reason the routing told first.
//
// Mutation: tell the aside's line by [waitsTold.tell], and the routing's line
// is replaced by it.
func TestAWakeSetAsideIsToldWhyOnce(t *testing.T) {
	t.Parallel()
	var told waitsTold
	if !told.first("swe", "w1", asideLine) {
		t.Fatal("a wake set aside for the first time was not told why")
	}
	if told.first("swe", "w1", asideLine) || told.first("swe", "w1", runsAfterLine) {
		t.Fatal("a wake set aside again was told again")
	}
	if !told.tell("swe", "w2", runsAfterLine) || told.first("swe", "w2", asideLine) {
		t.Fatal("setting aside a wake the routing told why it waits told over that reason")
	}
	told.forget("swe", []string{"w1"})
	if !told.first("swe", "w1", asideLine) {
		t.Fatal("a wake that ran and came back was not told again")
	}
}

// A SECOND TURN NEVER STARTS IN A WAITING RUN'S CONVERSATION (ADR-0176). Parked
// on another run, run-1 is a turn still in flight on its conversation: its
// requester's follow-up there neither answers the wait nor starts a turn, but
// waits aside, its writer told once that the work waits on the run; as run-1
// resumes, the follow-up is handed back, screened against it running, and
// joins it.
//
// Mutation: free a waiting run's keys at its park, and a turn starts on the
// follow-up; readmit nothing at the resume, and it never joins.
func TestASecondTurnNeverStartsInAWaitingRunsConversation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, coordinator := besideRig(t)
	ran := subscribeBeside(t, r)
	wait := &sandbox.RunWait{Turn: "run-2", Seat: "swe", Reason: "its branch goes first"}
	if got, err := r.store.RecordAsk(ctx, "run-1", r.job, sandbox.Ask{Question: sandbox.RunWaitQuestion(wait.Reason),
		Wait: wait}); err != nil || got != sandbox.AskRecorded {
		t.Fatalf("RecordAsk of run-1's wait = %v, %v", got, err)
	}
	runLeaves(t, r, coordinator)
	if count := coordinator.SeatCount("swe"); count.Holding != 0 || count.Waiting != 1 {
		t.Fatalf("the seat counts %+v, want run-1 waiting and holding no slot", count)
	}

	followUp := r.post(t, "lead", "chat:C1", "use staging, not production", 7)
	if got := ran(); len(got) != 0 {
		t.Fatalf("turns ran on %v in the waiting run's conversation", got)
	}
	r.e.waitsTold.mu.Lock()
	why := r.e.waitsTold.told["swe\x00"+followUp.ID.String()]
	r.e.waitsTold.mu.Unlock()
	if why != asideWaitLine {
		t.Errorf("the follow-up's writer was told %q, want %q", why, asideWaitLine)
	}
	if got := mustRow(t, r.store, "run-1"); got.Answer != nil {
		t.Fatalf("the follow-up was taken as the answer to the wait: %+v", got.Answer)
	}

	if err := r.store.SetStatus(ctx, "run-1", sandbox.StatusRunning, sandbox.Fence{}); err != nil {
		t.Fatalf("SetStatus: %v", err)
	}
	if err := coordinator.OnStarted(ctx, types.ExecutorLaunched{AgentHandle: "swe", TurnID: "run-1"}); err != nil {
		t.Fatalf("OnStarted: %v", err)
	}
	if got := ran(); len(got) != 0 {
		t.Fatalf("turns ran on %v once the waiting run resumed", got)
	}
	if got := r.filed(t); !slices.Contains(got, followUp.ID.String()) {
		t.Fatalf("the run's record holds wakes %v, want the follow-up handed back at its resume", got)
	}
}

// A SECOND TURN NEVER STARTS IN A FINISHING RUN'S CONVERSATION (ADR-2865). Its
// turn over while its harness runs its own passes in the box the
// conversation's next turn would take, run-1 holds no slot and keeps its keys:
// its requester's follow-up waits aside, its writer told the run is wrapping
// up, and no turn starts on it.
//
// Mutation: drop the finishing status from keepsKeys, and a turn starts on the
// follow-up; drop the finishing case from setAside, and its writer is told the
// run waits on another.
func TestASecondTurnNeverStartsInAFinishingRunsConversation(t *testing.T) {
	t.Parallel()
	r, coordinator := besideRig(t)
	ran := subscribeBeside(t, r)
	runFinishes(t, r, coordinator)
	if count := coordinator.SeatCount("swe"); count.Holding != 0 || count.Waiting != 1 {
		t.Fatalf("the seat counts %+v, want run-1 finishing, waiting and holding no slot", count)
	}

	followUp := r.post(t, "lead", "chat:C1", "use staging, not production", 7)
	if got := ran(); len(got) != 0 {
		t.Fatalf("turns ran on %v in the finishing run's conversation", got)
	}
	r.e.waitsTold.mu.Lock()
	why := r.e.waitsTold.told["swe\x00"+followUp.ID.String()]
	r.e.waitsTold.mu.Unlock()
	if why != asideFinishingLine {
		t.Errorf("the follow-up's writer was told %q, want %q", why, asideFinishingLine)
	}
	first := mustRow(t, r.store, "run-1").JobPasses()
	if !first.ForMail || first.Until.Since(first.Since) >= passesOwnBound {
		t.Fatalf("the passes read %+v, want their end brought forward for the message", first)
	}
	r.post(t, "lead", "chat:C1", "and ping me after", 8)
	if again := mustRow(t, r.store, "run-1").JobPasses(); !again.Until.Equal(first.Until) {
		t.Errorf("a second message moved the passes' end from %v to %v", first.Until, again.Until)
	}
}

// A MESSAGE HASTENS THE PASSES A RELAUNCH WAITS ON, AND IS TOLD THE RUN IS STILL
// AT WORK (ADR-2865): its turn goes on once they end, so its writer is not told it
// is over.
//
// Mutation: hasten a finishing run's passes alone, or tell every message that
// waits on passes that the turn is over, and it goes red.
func TestAMessageHastensThePassesARelaunchWaitsOn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _ := besideRig(t)
	subscribeBeside(t, r)
	if _, won, err := r.store.MarkFinishing(ctx, "run-1", r.job, []sandbox.HarnessPass{sandbox.PassMemory},
		passesOwnBound); err != nil || !won {
		t.Fatalf("MarkFinishing = %v, %v", won, err)
	}
	if _, won, err := r.store.ClaimForResume(ctx, "run-1", sandbox.CompletionTail(r.job), sandbox.Fence{}); err != nil ||
		!won {
		t.Fatalf("ClaimForResume = %v, %v", won, err)
	}
	ev := r.post(t, "lead", "chat:C1", "use staging, not production", 7)
	r.e.waitsTold.forget("swe", []string{ev.ID.String()})
	if err := r.e.setAside(ctx, "swe", besideAnswer{Key: "chat:C1", Run: "run-1", Rule: ruleConversation,
		Finishing: r.job}, []*events.Event{ev}); err != nil {
		t.Fatalf("setAside: %v", err)
	}
	if p := mustRow(t, r.store, "run-1").JobPasses(); !p.ForMail || p.Until.Since(p.Since) >= passesOwnBound {
		t.Errorf("the passes read %+v, want their end brought forward for the message", p)
	}
	r.e.waitsTold.mu.Lock()
	why := r.e.waitsTold.told["swe\x00"+ev.ID.String()]
	r.e.waitsTold.mu.Unlock()
	if why != asideLine {
		t.Errorf("the message's writer was told %q, want %q", why, asideLine)
	}
}

// A FINISHING RUN IS NO REASON TO WAIT FOR A SEAT THAT DECIDES WHAT IT TAKES ON: its
// turn is over and it holds no slot. What the seat put off starts as the run comes to
// its passes, once, and new work beside the passes alone starts unasked.
//
// Mutation: count a finishing run as working in takesOn or workingRuns, and the second
// message is put to the seat; free [sandbox.AnyRunKey] at the passes' end alone, and the
// first waits for them.
func TestAFinishingRunHoldsNoWorkBackFromASeatThatDecides(t *testing.T) {
	t.Parallel()
	r, coordinator, ran := intakeRig(t, intakeRun(intakeFinishFirst))
	putOff := r.post(t, "ceo", "chat:C2", "what is the build status", 7)
	if got := ran(); len(got) != 0 {
		t.Fatalf("turns ran on %v, want the message waiting", got)
	}
	runFinishes(t, r, coordinator)
	started := [][]string{{putOff.ID.String()}}
	if got := ran(); !slices.EqualFunc(got, started, slices.Equal[[]string]) {
		t.Fatalf("turns ran on %v once the run came to its passes, want %v", got, started)
	}
	beside := r.post(t, "ceo", "chat:C3", "and the release date", 8)
	started = append(started, []string{beside.ID.String()})
	if got := ran(); !slices.EqualFunc(got, started, slices.Equal[[]string]) {
		t.Errorf("turns ran on %v beside the passes, want %v", got, started)
	}
	if asked := len(decisionsAsked(r)); asked != 1 {
		t.Errorf("the seat was asked %d times, want once, never beside the passes alone", asked)
	}
}

// passesOwnBound is the bound [runFinishes] gives run-1's passes.
const passesOwnBound = time.Hour

// runFinishes ends run-1's turn while its harness runs its passes, and has the
// coordinator recount it.
func runFinishes(t *testing.T, r *routerRig, coordinator *sandbox.Coordinator) {
	t.Helper()
	ctx := t.Context()
	if _, won, err := r.store.MarkFinishing(ctx, "run-1", r.job, []sandbox.HarnessPass{sandbox.PassMemory},
		passesOwnBound); err != nil || !won {
		t.Fatalf("MarkFinishing = %v, %v", won, err)
	}
	decided, ok, err := r.store.DecideEnding(ctx, "run-1", sandbox.Decision{
		License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}})
	if err != nil || !ok {
		t.Fatalf("DecideEnding = %v, %v", ok, err)
	}
	if won, err := r.store.MoveToFinishing(ctx, "run-1", decided.Ending.ID); err != nil || !won {
		t.Fatalf("MoveToFinishing = %v, %v", won, err)
	}
	if err := coordinator.OnStarted(ctx, types.ExecutorLaunched{AgentHandle: "swe", TurnID: "run-1"}); err != nil {
		t.Fatalf("OnStarted: %v", err)
	}
}

// MAIL SET ASIDE WHILE THE RUN WORKED IS JUDGED AGAIN AS ITS PASSES START: one
// the run never read waits on them alone and hastens them; one it read is
// worked, and cuts no memory short for a message nobody waits on.
//
// Mutations: hand no mail back as the run starts to finish, and the unread one
// waits out the passes' own bound; hasten before the worked are dropped, and
// the read one cuts them.
func TestOnlyUnreadMailHastensAFinishingRunsPasses(t *testing.T) {
	t.Parallel()
	for name, read := range map[string]bool{"read": true, "unread": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, coordinator := besideRig(t)
			ran := subscribeBeside(t, r)
			r.post(t, "lead", "chat:C1", "use staging, not production", 7)
			if read {
				box := boundInbox(t, r.runs, r.store, "run-1", r.job)
				viewHolds(t, box, 1)
				taken := box.Take(ctx, mcpbridge.SteerEventToolBatch, hookCall())
				settled, err := r.store.SettleHook(ctx, "run-1",
					sandbox.HookSettle{Launch: r.job, Held: []string{takeOf(t, taken)}})
				if err != nil {
					t.Fatal(err)
				}
				r.runs.confirmed(ctx, mustRow(t, r.store, "run-1"), settled)
			}
			runFinishes(t, r, coordinator)
			if got := ran(); len(got) != 0 {
				t.Fatalf("turns ran on %v in the finishing run's conversation", got)
			}
			if p := mustRow(t, r.store, "run-1").JobPasses(); p.ForMail == read {
				t.Errorf("the passes read %+v, want them hastened %v", p, !read)
			}
		})
	}
}
