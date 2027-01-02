package engine

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/ledger/ledgerstore"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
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
// aside and the inbox holds at the cap it asks for.
type besideDispatcher struct {
	*Dispatcher
	asked, ran, sandboxHolds int
	aside                    [][]*events.Event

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
		HoldSandbox: func(context.Context, string) { b.sandboxHolds++ },
		Now:         time.Now,
	}
	return b
}

// personsMessage is a person's chat message to swe in conversation.
func personsMessage(conversation string) *events.Event {
	ev := events.New(types.ExternalNotification{NotificationSource: "chatlet", SourceEventType: "post",
		Sender: "ana", Body: "can you look at this", Addressed: true,
		Comment: &types.NotificationComment{}}, events.TraceContext{})
	ev.Payload = map[string]any{notify.ConversationField: conversation, notify.PartitionField: conversation}
	return ev
}

// A DELIVERY BELOW THE CAP WAITS ASIDE ON THE RUN IT RELATES TO, OR STARTS A
// TURN BESIDE THE SEAT'S RUNS (ADR-0169). What the seat's runs answer is
// carried out: a key sets the delivery aside under it and starts nothing; none
// starts a turn; a store that cannot say defers it; one past what the inbox
// keeps aside waits aside as the others do; one whose every wake the routing settled is
// acknowledged as worked; one whose wait could not be recorded is offered again,
// never left behind passes nobody told of it. At the cap the inbox hold stays
// and the runs are not asked.
//
// Mutation: start a turn on a keyed answer, defer one past the room, or set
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
		// room is how many more the inbox keeps aside.
		room int
		// err is what recording the wait answers.
		err     error
		outcome queue.Outcome
		ran     int
		aside   int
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
		"past what the inbox keeps aside, it is set aside": {conds: free, beside: waits, room: 0,
			outcome: queue.OutcomeAside, aside: 1},
		"a wait that could not be recorded defers it": {conds: free, beside: waits, room: queue.MaxAside,
			err: errors.New("the store did not answer"), outcome: queue.OutcomeDefer, aside: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBesideDispatcher(tc.conds, tc.beside)
			b.asideErr = tc.err
			ctx := queue.WithAsideRoom(t.Context(), func() int { return tc.room })
			got := b.Dispatch(ctx, "swe", []*events.Event{personsMessage("chat:C1")})
			if got.Outcome != tc.outcome || b.ran != tc.ran || len(b.aside) != tc.aside {
				t.Fatalf("outcome %v, %d turns, %d aside; want %v, %d, %d",
					got.Outcome, b.ran, len(b.aside), tc.outcome, tc.ran, tc.aside)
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
// in place of the one a seat's recovery tells its coordinator: most cases here
// recover no seat, and a hold for no attachment is refused.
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

// besideRigCapped is [besideRig] with swe's seat capped at limit, whose coordinator
// with has set up first.
func besideRigCapped(t *testing.T, limit int,
	with ...func(*routerRig, *sandbox.CoordinatorOptions)) (*routerRig, *sandbox.Coordinator) {

	t.Helper()
	r := newRouterRig(t)
	return r, besideRigOf(t, r, limit, with...)
}

// besideRigOf is [besideRigCapped]'s coordinator over r.
func besideRigOf(t *testing.T, r *routerRig, limit int,
	with ...func(*routerRig, *sandbox.CoordinatorOptions)) *sandbox.Coordinator {

	t.Helper()
	coordinator := coordinatorOn(t, r, limit, with...)
	if err := coordinator.OnStarted(t.Context(), types.ExecutorLaunched{AgentHandle: "swe", TurnID: "run-1"}); err != nil {
		t.Fatalf("OnStarted: %v", err)
	}
	if count := coordinator.SeatCount("swe"); count.Holding != 1 {
		t.Fatalf("the seat counts %+v, want run-1 holding it", count)
	}
	return coordinator
}

// coordinatorOn is a coordinator over r's store and engine, which r's engine runs its
// boxes through from here on, with swe's seat capped at limit. It counts no run yet.
func coordinatorOn(t *testing.T, r *routerRig, limit int,
	with ...func(*routerRig, *sandbox.CoordinatorOptions)) *sandbox.Coordinator {

	t.Helper()
	provider, runner := sandbox.NewFakeProvider(), sandbox.NewFakeRunner("claude-code")
	runner.TakesNotes = true
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers: map[sandbox.Placement]sandbox.Provider{sandbox.Direct: provider},
		Runners:   map[string]sandbox.Runner{"claude-code": runner},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	opts := sandbox.CoordinatorOptions{
		Fleet:   sandboxtest.Fleet(nil),
		Answers: testAnswers(), Pushes: noPushes{}, Audience: noAudience{}, Queue: r.q, Pending: r.store,
		Manager: manager, Resume: &resumeSpy{}, Hold: attachedHold{seatHold{engine: r.e}},
		SeatCap: func(string) int { return limit },
	}
	for _, set := range with {
		set(r, &opts)
	}
	coordinator, err := sandbox.NewCoordinator(opts)
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	t.Cleanup(coordinator.Stop)
	r.e.useSandbox(r.store, coordinator)
	return coordinator
}

// A BUSY SEAT'S WAKE IS ROUTED TO THE RUN IT RELATES TO AND WAITS ASIDE UNTIL THE
// RUN LEAVES; AN UNRELATED ONE STARTS BESIDE IT. The requester's follow-ups in
// the run's conversation are filed for its job and set aside under the
// conversation, and another writer's there with them; one in another
// conversation starts at once. As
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
	if got := r.filed(t); !slices.Contains(got, read.ID.String()) || !slices.Contains(got, unread.ID.String()) ||
		!slices.Contains(got, other.ID.String()) {
		t.Fatalf("the run's record holds wakes %v, want both follow-ups and the other writer's message", got)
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
// the seat router does ([Engine.workOf]): the requester's comment on a change
// run-1 opened, in the change's conversation and about no item of the run's, is
// filed for the run's job and set aside under its key until the run leaves, then
// runs unread; the comment before the run opened the change relates to none of
// its work and starts at once.
//
// Mutation: hand relatedRuns no written set, and the second comment starts beside.
func TestAWakeAboutWhatARunWroteWaitsAsideOnIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, coordinator := besideRig(t)
	ran := subscribeBeside(t, r)

	before := r.commentOn(t, "lead", "c-1", "rename the flag before it merges", 7)
	if got := ran(); len(got) != 1 || !slices.Equal(got[0], []string{before.ID.String()}) {
		t.Fatalf("turns ran on %v, want the comment on a change the run never wrote, beside it", got)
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

	after := r.commentOn(t, "lead", "c-1", "and drop the old flag with it", 8)
	if got := ran(); len(got) != 1 {
		t.Fatalf("turns ran on %v, want the comment on the change the run opened waiting aside on it", got)
	}
	if got := r.filed(t); !slices.Contains(got, after.ID.String()) {
		t.Fatalf("the run's record holds wakes %v, want the comment on the change it opened", got)
	}

	runLeaves(t, r, coordinator)
	if got := ran(); len(got) != 2 || !slices.Equal(got[1], []string{after.ID.String()}) {
		t.Fatalf("after the run left, turns ran on %v, want the comment it never read, readmitted", got)
	}
}

// A MESSAGE ABOUT A RUN UNDER REVIEW WAITS BEHIND THE ONES BEFORE IT. The run's job has
// ended and its turn is being checked: it takes no message now, but it still holds its
// slot and what waits on it. A person who takes back what they asked would otherwise
// have the newer comment worked first, beside the review, and the one they took back
// worked last.
//
// Mutation: relate a message only to the runs that can still take one, and this goes red.
func TestAMessageAboutARunUnderReviewWaitsBehindTheOlderOne(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, coordinator := besideRig(t)
	ran := subscribeBeside(t, r)
	ledger := newBridgeLedger(r.store)
	ledger.bind(sandbox.OpenedJob{LaunchID: r.job, Round: mustRow(t, r.store, "run-1").Round})
	if err := ledger.Record(ctx, "run-1", mcpbridge.Call{Call: tools.Call{Name: "code_open_change"}, Seq: 1,
		StartedAt: time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC),
		Wrote:     []types.WrittenRecord{types.ConversationWritten(gitlet.ChangeConversation("c-1"))}}); err != nil {
		t.Fatalf("record the call that opened the change: %v", err)
	}

	asked := r.commentOn(t, "lead", "c-1", "drop the old flag", 7)
	if err := r.store.SetStatus(ctx, "run-1", sandbox.StatusResumed, sandbox.Fence{}); err != nil {
		t.Fatalf("SetStatus: %v", err)
	}
	if err := coordinator.OnStarted(ctx, types.ExecutorLaunched{AgentHandle: "swe", TurnID: "run-1"}); err != nil {
		t.Fatalf("OnStarted: %v", err)
	}
	tookBack := r.commentOn(t, "lead", "c-1", "no, keep it for one release", 8)
	if got := ran(); len(got) != 0 {
		t.Fatalf("turns ran on %v beside the run under review, want both comments waiting for it", got)
	}

	runLeaves(t, r, coordinator)
	if got, want := slices.Concat(ran()...), []string{asked.ID.String(), tookBack.ID.String()}; !slices.Equal(got, want) {
		t.Fatalf("after the run left, turns ran on %v, want the comments in the order they were written: %v", got, want)
	}
}

// A WAKE SCREENED AS ITS SEAT IS PAUSED WAITS ON THE INBOX, NOT ON THE RUN. A
// person pauses the seat between the dispatcher's gates and the routing: the
// message about the run's work is handed to no run, is not set aside where the
// lift's read would not find it, and starts no turn. Once the seat is resumed
// it reaches the run it is about.
//
// Mutation: route on what the gates answered, or set the message aside behind the
// run it was not handed to, and this goes red.
func TestAWakeScreenedAsItsSeatIsPausedReachesItsRunAtTheResume(t *testing.T) {
	t.Parallel()
	r, _ := besideRig(t)
	chartRigFor(t, r)
	r.e.runSteers.store = runLogRead{PendingStore: r.store,
		meanwhile: sync.OnceFunc(func() { foldPause(t.Context(), r.e, false) })}
	ev := r.post(t, "ceo", "chat:C1", "and add a down step", 7)
	ran := subscribeBeside(t, r, screensHolds(t))
	if got := ran(); len(got) != 0 {
		t.Fatalf("turns ran on %v, want none on a paused seat", got)
	}
	if got := r.filed(t); len(got) != 0 {
		t.Fatalf("a paused seat's run was handed %v, want nothing until the resume", got)
	}
	foldResume(t.Context(), r.e)
	if got := r.filed(t); !slices.Equal(got, []string{ev.ID.String()}) {
		t.Fatalf("once the seat was resumed the run's record holds %v, want the message", got)
	}
	if got := ran(); len(got) != 0 {
		t.Errorf("turns ran on %v beside the run the message is about", got)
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
	return readBy(t, r, "run-1")
}

// readBy is [readByRun] for the run of turn.
func readBy(t *testing.T, r *routerRig, turn string) string {
	t.Helper()
	ctx, job := t.Context(), mustRow(t, r.store, turn).LaunchID
	box := boundInbox(t, r.runs, r.store, turn, job)
	viewHolds(t, box, 1)
	taken := box.Take(ctx, mcpbridge.SteerEventToolBatch, hookCall())
	settled, err := r.store.SettleHook(ctx, turn, sandbox.HookSettle{Launch: job, Held: []string{takeOf(t, taken)}})
	if err != nil {
		t.Fatal(err)
	}
	r.runs.confirmed(ctx, mustRow(t, r.store, turn), settled)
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
		Ledgered: inbox.Ledgered, Completions: r.ledger, Now: time.Now,
		Turn: func(_ context.Context, req Request) (turn.Result, error) {
			mu.Lock()
			defer mu.Unlock()
			ran = append(ran, wakeIDsOf(req.Events))
			return turn.Result{Decision: phase.Done}, nil
		},
		Beside: r.e.beside, AwaitRuns: r.e.awaitRuns, RunsRead: r.e.runsRead, Intake: r.e.intake,
		Started: r.e.noteStarted, SetAside: r.e.setAside,
		HoldSandbox: r.e.holdSandboxSeat, Settled: r.e.settleWaiting,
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

// A LEAD'S MESSAGE ABOUT NO RUN'S WORK WAITS FOR THE RUN UNTIL ITS END WAITS FOR NOTHING BUT ITS SESSION,
// which may take hours to save: the run reads nothing more. Until then the messages of one conversation wait
// together, the end decided between them, and then start in their order, as a later one does at once. What is
// about the run's work goes on waiting for it, whenever it was written. So it is for a run that the first of
// them carried on in a meet, and that ends before its next job opens.
//
// Mutations: let the run go as its end is decided, or never, each where it works and where it waits in a
// meet; or wait for nothing that is about its work.
func TestALeadsMessageWaitsForARunUntilItsEndOnlySaves(t *testing.T) {
	t.Parallel()
	for _, state := range []string{runWorks, runWaitsInMeet} {
		t.Run(state, func(t *testing.T) { t.Parallel(); leadsMessagesBesideAnEnd(t, state) })
	}
}

// leadsMessagesBesideAnEnd is [TestALeadsMessageWaitsForARunUntilItsEndOnlySaves] for a run in state.
func leadsMessagesBesideAnEnd(t *testing.T, state string) {
	t.Helper()
	ctx := t.Context()
	r := newChartRig(t)
	heads, retries := newHeadLog(), &capturedRetries{}
	coordinator := besideRigOf(t, r, 2, func(_ *routerRig, opts *sandbox.CoordinatorOptions) {
		opts.Restore, opts.Sessions, opts.Keep = headRestore{heads}, executorRecordsOf(heads, nil), conversingKeep{}
		// NO RETRY BEFORE THE RECOVERY IS OVER: an engine's seat takes no mail until then, and this inbox is open.
		opts.After = retries.after
	})
	r.e.runWaits.deliver = func(context.Context, sandbox.PendingRun) error { return nil } // No next job opens.
	t.Cleanup(r.e.stopRunWaits)
	ran := subscribeBeside(t, r)
	var want []string
	startedOn := func(when string, evs ...*events.Event) {
		t.Helper()
		for _, ev := range evs {
			want = append(want, ev.ID.String())
		}
		// WAITED FOR: a hand-back still going runs a message posted meanwhile itself, after the post returned.
		waitFor(t, "the turns "+when, func() bool { return len(slices.Concat(ran()...)) >= len(want) })
		if got := slices.Concat(ran()...); !slices.Equal(got, want) {
			t.Fatalf("%s turns had run on %v, want %v", when, got, want)
		}
	}
	ledger := newBridgeLedger(r.store)
	ledger.bind(sandbox.OpenedJob{LaunchID: r.job, Round: mustRow(t, r.store, "run-1").Round})
	if err := ledger.Record(ctx, "run-1", mcpbridge.Call{Call: tools.Call{Name: "code_open_change"}, Seq: 1,
		StartedAt: time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC),
		Wrote:     []types.WrittenRecord{types.ConversationWritten(gitlet.ChangeConversation("c-1"))}}); err != nil {
		t.Fatalf("record the call that opened the change: %v", err)
	}
	r.putIn(t, "run-1", state, "")
	r.recount(t, "run-1")
	row := mustRow(t, r.store, "run-1")
	saving := sandbox.SessionCapture{LaunchSeq: row.LaunchSeq, CaptureSeq: 1, Launch: row.LaunchID,
		State: sandbox.CaptureBegun, Final: true, Through: new(0), At: time.Now().UTC(), Harness: "claude-code",
		HarnessVersion: "2.1.310", SessionID: "s-1", ArchiveFormat: 1}
	if took, err := r.store.StampCapture(ctx, "run-1", saving); err != nil || !took {
		t.Fatalf("StampCapture = %v, %v", took, err)
	}
	if owed, err := coordinator.OweEnd(ctx, "run-1", executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted},
		sandbox.EndFacts{}); err != nil || !owed {
		t.Fatalf("OweEnd = %v, %v", owed, err)
	}

	plan := r.post(t, "boss", "chat:C2", "deploy it to staging", 7)
	flag := r.commentOn(t, "boss", "c-1", "drop the old flag with it", 8)
	startedOn("while the run was on")
	if wait := mustRow(t, r.store, "run-1").MeetWait; state == runWaitsInMeet && !wait.Over() {
		t.Fatalf("premise: the run's wait in the meet is %+v, want it carried on by the message", wait)
	}
	if _, ok, err := r.store.DecideEnding(ctx, "run-1", sandbox.Decision{
		License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}}); err != nil || !ok {
		t.Fatalf("DecideEnding = %v, %v", ok, err)
	}
	stop := r.post(t, "boss", "chat:C2", "no, wait for me", 9)
	startedOn("once the end was decided")

	// THE NEXT HOLDER FINISHES THE END: its retry comes to the wait for the session.
	if err := coordinator.RecoverSeat(ctx, "swe", "node-b:1", 2, 1, nil); err != nil {
		t.Fatalf("RecoverSeat: %v", err)
	}
	go retries.fire() // It waits there for the session.
	startedOn("as the end waited for the session", plan, stop)
	startedOn("for somebody else in that conversation", r.post(t, "ceo", "chat:C2", "and for Monday?", 10))
	startedOn("for the lead elsewhere", r.post(t, "boss", "chat:C3", "who is on call?", 11))
	rename := r.commentOn(t, "boss", "c-1", "and rename the other one", 12)
	startedOn("for the ended run's change")

	saving.State, saving.Reason = sandbox.CaptureRefused, "the object store had no room for the session"
	if took, err := r.store.StampCapture(ctx, "run-1", saving); err != nil || !took {
		t.Fatalf("StampCapture = %v, %v", took, err)
	}
	startedOn("once the run was gone", flag, rename)
}

// EVERY MESSAGE OF AN ENDED RUN'S CONVERSATION WAITS WITHOUT SPENDING A DELIVERY, more of them than the inbox
// keeps aside too: the run, in its harness's passes, has no slot, and a message put back each time would use
// up its tries. Once the run is gone they run, each once and in order.
//
// Mutation: put back a message past the bound rather than leave it on the inbox.
func TestEveryMessageBehindAnEndedRunWaitsPastTheBound(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, coordinator := besideRigCapped(t, 1)
	aside := 0
	ran := subscribeBeside(t, r, func(_ *routerRig, d *Dispatcher) {
		setAside := d.SetAside
		d.SetAside = func(ctx context.Context, handle string, at besideAnswer, evs []*events.Event) error {
			aside += len(evs)
			return setAside(ctx, handle, at, evs)
		}
	})
	runFinishes(t, r, coordinator)
	if count := coordinator.SeatCount("swe"); count.Holding != 0 || count.Waiting != 1 {
		t.Fatalf("premise: the seat counts %+v, want the run with no slot and its conversation kept", count)
	}
	var want []string
	for i := range queue.MaxAside + 3 {
		want = append(want, r.post(t, "ceo", "chat:C1", "and this", uint64(100+i)).ID.String())
	}
	if aside != queue.MaxAside+1 || len(ran()) != 0 {
		t.Fatalf("%d messages wait aside and turns ran on %v, want %d aside, the rest left on the inbox", aside,
			ran(), queue.MaxAside+1)
	}
	run := mustRow(t, r.store, "run-1")
	if _, won, err := r.store.ClaimPasses(ctx, "run-1", r.job, sandbox.PassCollector{ID: "c-1"}); err != nil || !won {
		t.Fatalf("ClaimPasses = %v, %v", won, err)
	}
	if _, won, err := r.store.CollectPasses(ctx, "run-1", sandbox.PassCollection{Ending: run.Ending.ID, Launch: r.job,
		Collector: "c-1"}); err != nil || !won {
		t.Fatalf("CollectPasses = %v, %v", won, err)
	}
	if _, gone, err := r.store.Finish(ctx, "run-1", run.Ending.ID); err != nil || !gone {
		t.Fatalf("Finish = %v, %v", gone, err)
	}
	if err := coordinator.OnStarted(ctx, types.ExecutorLaunched{AgentHandle: "swe", TurnID: "run-1"}); err != nil {
		t.Fatalf("OnStarted: %v", err)
	}
	if got := slices.Concat(ran()...); !slices.Equal(got, want) {
		t.Fatalf("once the run was gone turns ran on %d messages, want each of the %d once, in order:\n%v\n%v",
			len(got), len(want), got, want)
	}
}

// A LEAD'S MESSAGES IN THE ROOM OF A RUN THAT ENDS STAY IN THEIR ORDER where another run is at work: the
// one written once the end was decided waits for the ended run as the one before it does, and both join the
// other as that run leaves. Joining it at once, the later one would be read first: here, the correction
// before what it corrects.
//
// Mutation: in leadRun leave a run whose end is decided out of its own room.
func TestALeadsMessagesInAnEndedRunsRoomStayInOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const room = chatlet.Source + ":room-1"
	r := chartRigFor(t, newRouterRigFor(t, "lead", room+":root-a"))
	coordinator := besideRigOf(t, r, 3)
	ran := subscribeBeside(t, r)
	recount := func(turn string) {
		if err := coordinator.OnStarted(ctx, types.ExecutorLaunched{AgentHandle: "swe", TurnID: turn}); err != nil {
			t.Fatalf("OnStarted %s: %v", turn, err)
		}
	}
	r.startRun(t, "run-2", "chat:C9")
	recount("run-2")
	plan := r.postChatlet(t, "boss", room+":root-b", "deploy it to staging", 7)
	if here, other := r.heldBy(t, "run-1"), r.heldBy(t, "run-2"); here != 1 || other != 0 {
		t.Fatalf("premise: the room's run was given %d messages and the other %d, want the first for the room's", here, other)
	}
	decided, ok, err := r.store.DecideEnding(ctx, "run-1", sandbox.Decision{
		License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}})
	if err != nil || !ok {
		t.Fatalf("DecideEnding = %v, %v", ok, err)
	}
	stop := r.postChatlet(t, "boss", room+":root-b", "no, wait for me", 8)
	if held, turns := r.heldBy(t, "run-2"), ran(); held != 0 || len(turns) != 0 {
		t.Errorf("beside the ended run the other holds %d messages and turns ran on %v, want both to wait", held, turns)
	}
	if _, gone, err := r.store.Finish(ctx, "run-1", decided.Ending.ID); err != nil || !gone {
		t.Fatalf("Finish = %v, %v", gone, err)
	}
	recount("run-1")
	var got []string
	for _, wake := range r.wakesOn(t, "run-2") {
		got = append(got, wake.ID)
	}
	if want := []string{plan.ID.String(), stop.ID.String()}; !slices.Equal(got, want) || len(ran()) != 0 {
		t.Errorf("once the run was gone the other was given %v and turns ran on %v, want it given %v", got, ran(), want)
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

// A PERSON WHOSE MESSAGE IS A RUN'S IS TOLD THAT THE RUN TAKES IT IN: of the run's own
// conversation, or of its work wherever they wrote, never that the seat is on other
// work.
//
// Mutation: tell the second as one about none of the seat's runs is told, and this goes
// red.
func TestAPersonIsToldTheRunTheirMessageIsAboutTakesItIn(t *testing.T) {
	t.Parallel()
	r, _ := besideRig(t)
	chartRigFor(t, r)
	r.wroteIn(t, "run-1", "chat:C9")
	subscribeBeside(t, r)
	for conversation, want := range map[string]string{"chat:C1": asideLine, "chat:C9": asideRunLine} {
		if told := toldOf(r, r.post(t, "ceo", conversation, "and mind the EU region", 7)); told != want {
			t.Errorf("a message in %s was told %q, want %q", conversation, told, want)
		}
	}
}

// A MESSAGE BEHIND A FINISHED RUN WHOSE BOX IS STILL TO BE KEPT IS TOLD THAT, not that the
// seat works: in the run's conversation or another it served, and over what it was told while
// the run worked. Beside another run at work on the conversation it is told of that one.
//
// Mutation: drop the box from setAside or from beside, tell it by [waitsTold.first], or pass
// over a run at work in onlyKeepsBox, and this goes red.
func TestAMessageBehindABoxStillToBeKeptIsToldSo(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, coordinator := besideRig(t)
	chartRigFor(t, r)
	r.wroteIn(t, "run-1", "chat:C9")
	subscribeBeside(t, r)
	early := r.post(t, "ceo", "chat:C1", "and mind the EU region", 7)
	if told := toldOf(r, early); told != asideLine {
		t.Fatalf("while the run works its message was told %q, want %q", told, asideLine)
	}
	if err := r.store.AttachSandbox(ctx, "run-1", sandbox.BoxRef{SandboxID: "box-1", CommandID: "cmd-1",
		Placement: string(sandbox.Direct), Node: "node-b", Harness: "claude-code"}, sandbox.Fence{}); err != nil {
		t.Fatal(err)
	}
	if run, decided, err := r.store.DecideEnding(ctx, "run-1", sandbox.Decision{Reclaim: true, License: sandbox.License{
		WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}}); err != nil || !decided || !run.KeepingBox() {
		t.Fatalf("decide run-1's ending: %v, %v, its box still to be kept: %v", decided, err, run.KeepingBox())
	}
	for _, conversation := range []string{"chat:C1", "chat:C9"} {
		if told := toldOf(r, r.post(t, "ceo", conversation, "is it done", 7)); told != asideBoxLine {
			t.Errorf("a message in %s was told %q, want %q", conversation, told, asideBoxLine)
		}
	}
	at, err := r.e.beside(ctx, "swe", []*events.Event{early})
	if err != nil {
		t.Fatalf("beside: %v", err)
	}
	if err := r.e.setAside(ctx, "swe", at, []*events.Event{early}); err != nil {
		t.Fatalf("setAside: %v", err)
	}
	if told := toldOf(r, early); told != asideBoxLine {
		t.Errorf("set aside again, the earlier message was told %q, want %q", told, asideBoxLine)
	}
	if count := coordinator.SeatCount("swe"); count.Holding != 1 {
		t.Fatalf("the seat counts %+v, want run-1 holding it", count)
	}
	all := func(sandbox.PendingRun) bool { return true }
	kept, works := mustRow(t, r.store, "run-1"), sandbox.PendingRun{TurnID: "run-2", Status: sandbox.StatusRunning}
	if !onlyKeepsBox([]sandbox.PendingRun{kept}, all) || onlyKeepsBox([]sandbox.PendingRun{kept, works}, all) ||
		onlyKeepsBox([]sandbox.PendingRun{works}, all) {
		t.Error("a run at work on the conversation is what holds it up, whatever box waits beside it")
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
	if first.Hastened != sandbox.HasteForMail || first.Until.Since(first.Since) >= passesOwnBound {
		t.Fatalf("the passes read %+v, want their end brought forward for the message", first)
	}
	r.post(t, "lead", "chat:C1", "and ping me after", 8)
	if again := mustRow(t, r.store, "run-1").JobPasses(); !again.Until.Equal(first.Until) {
		t.Errorf("a second message moved the passes' end from %v to %v", first.Until, again.Until)
	}
}

// NOR IN ONE WHOSE TURN'S END IS STILL TO RECORD, its executor log silent: its writer is told that, and
// not that a harness is at work, which is over.
//
// Mutation: tell it as any finishing run's.
func TestASecondTurnWaitsForTheFirstOnesEndToBeRecorded(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, coordinator := besideRig(t)
	ran := subscribeBeside(t, r)
	decided, ok, err := r.store.DecideEnding(ctx, "run-1", sandbox.Decision{
		License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}})
	if err != nil || !ok {
		t.Fatalf("DecideEnding = %v, %v", ok, err)
	}
	if _, owed, err := r.store.OweEnd(ctx, "run-1", []byte(`{"outcome":"completed"}`), sandbox.EndFacts{}); err != nil || !owed {
		t.Fatalf("OweEnd = %v, %v", owed, err)
	}
	if won, err := r.store.MoveToFinishing(ctx, "run-1", decided.Ending.ID); err != nil || !won {
		t.Fatalf("MoveToFinishing = %v, %v", won, err)
	}
	if err := coordinator.OnStarted(ctx, types.ExecutorLaunched{AgentHandle: "swe", TurnID: "run-1"}); err != nil {
		t.Fatalf("OnStarted: %v", err)
	}
	if count := coordinator.SeatCount("swe"); count.Holding != 0 || count.Waiting != 1 {
		t.Fatalf("the seat counts %+v, want run-1 waiting and holding no slot", count)
	}
	followUp := r.post(t, "lead", "chat:C1", "use staging, not production", 7)
	if got := ran(); len(got) != 0 {
		t.Fatalf("turns ran on %v beside the end still to record", got)
	}
	r.e.waitsTold.mu.Lock()
	defer r.e.waitsTold.mu.Unlock()
	if why := r.e.waitsTold.told["swe\x00"+followUp.ID.String()]; why != asideEndLine {
		t.Errorf("the follow-up's writer was told %q, want %q", why, asideEndLine)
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
	if p := mustRow(t, r.store, "run-1").JobPasses(); p.Hastened != sandbox.HasteForMail || p.Until.Since(p.Since) >= passesOwnBound {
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
			if p := mustRow(t, r.store, "run-1").JobPasses(); (p.Hastened == sandbox.HasteForMail) == read {
				t.Errorf("the passes read %+v, want them hastened %v", p, !read)
			}
		})
	}
}

// A RUN IS HANDED A MESSAGE ABOUT ITS WORK THOUGH THE INBOX TAKES NO NEW MAIL: with more aside
// than it keeps, one of them handed back and run, the router still reads what arrives on the
// lane, and files it on the run's record. The inbox takes it up once enough has run.
//
// Mutations, each red: read the inbox only while it is held; take new mail past the bound.
func TestARunIsHandedItsMailWhileTheInboxTakesNone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _ := besideRigCapped(t, 3)
	r.e.followSeat("swe", true)
	t.Cleanup(r.e.stopRouters)
	const waiting = queue.MaxAside + 6
	seqs := map[string]bool{}
	for i := range waiting {
		conversation := "chat:W" + strconv.Itoa(i)
		seqs[conversation] = true
		r.post(t, "ceo", conversation, "and this", uint64(100+i))
	}
	var mu sync.Mutex
	aside, free := 0, map[string]bool{}
	ran := subscribeBeside(t, r, func(r *routerRig, d *Dispatcher) {
		beside, setAside := d.Beside, d.SetAside
		d.Beside = func(ctx context.Context, handle string, evs []*events.Event) (besideAnswer, error) {
			conversation, _ := evs[0].Payload[notify.ConversationField].(string)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case !seqs[conversation]:
				return beside(ctx, handle, evs)
			case free[conversation]:
				return besideAnswer{}, nil
			}
			return besideAnswer{Key: conversation}, nil
		}
		d.SetAside = func(ctx context.Context, handle string, at besideAnswer, evs []*events.Event) error {
			if !seqs[at.Key] {
				return setAside(ctx, handle, at, evs)
			}
			mu.Lock()
			defer mu.Unlock()
			aside += len(evs)
			return nil
		}
	})
	if aside != waiting {
		t.Fatalf("%d messages wait aside, want all %d", aside, waiting)
	}
	// runs hands back what waits under the i-th conversation, which then starts its turn.
	runs := func(i int) {
		conversation := "chat:W" + strconv.Itoa(i)
		mu.Lock()
		free[conversation] = true
		mu.Unlock()
		if n, err := r.q.Readmit(ctx, r.subject, r.group, conversation); err != nil || n != 1 {
			t.Fatalf("Readmit = %d, %v, want the one that waits", n, err)
		}
	}
	runs(0)
	if got := len(ran()); got != 1 {
		t.Fatalf("%d turns ran, want the one handed back", got)
	}
	about := messageIn("ceo", "chat:C1", "use staging, not production", 7, true)
	queue.Prioritize(about)
	if err := r.q.Publish(ctx, r.subject, about); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the message to be on the run's record", func() bool {
		return slices.Equal(r.filed(t), []string{about.ID.String()})
	})
	left := func() int {
		t.Helper()
		page, err := r.q.Backlog(ctx, r.subject, r.group, 10)
		if err != nil {
			t.Fatal(err)
		}
		return len(page)
	}
	if got := left(); got != 1 {
		t.Fatalf("%d messages lie on the inbox, want the run's, untaken with more aside than the bound", got)
	}
	for i := 1; i < waiting-queue.MaxAside; i++ {
		runs(i)
	}
	if got := left(); got != 0 {
		t.Errorf("%d messages lie on the inbox with room again, want none", got)
	}
}
