package engine

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/ledger/ledgerstore"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/workkey"
)

// unparkedRig plays one message of swe's through its inbox on node-a, whose coordination store
// does not take the park of the turn it starts.
type unparkedRig struct {
	*seatMoves
	holder         *sandbox.Coordinator
	tries          *capturedRetries
	subject, group string
	limit          atomic.Int32 // the most runs the seat holds: two, unless a case says

	mu      sync.Mutex
	results []queue.Result
}

// newUnparkedRig is the rig whose store answers the park as says has it; as runs first, as the
// turn parks.
func newUnparkedRig(t *testing.T, says storeSays, as func(*unparkedRig)) *unparkedRig {
	t.Helper()
	r := &unparkedRig{tries: &capturedRetries{}}
	r.limit.Store(2)
	r.seatMoves = newSeatMoves(t, wakeSaying(t, "fix the flaky test"), func(m *seatMoves, _ string) {
		m.store.says.Store(&says)
		if as != nil {
			as(r)
		}
	})
	r.holder = coordinatorOf(t, r.e, r.store, "node-a", r.a, r.wired, func(o *sandbox.CoordinatorOptions) {
		o.After = r.tries.after
	})
	r.next = coordinatorOf(t, r.e, r.inner, "node-b", claimed(seatClaim{7, true}), r.wired)
	r.e.useSandbox(r.store, r.holder)
	r.e.dispatch = r.d
	var err error
	if r.subject, r.group, err = (seatHold{engine: r.e}).inboxOf("swe"); err != nil {
		t.Fatal(err)
	}
	r.subscribes(t)
	return r
}

// wired has a coordinator hold swe's inbox and mark its messages as the engine's does.
func (r *unparkedRig) wired(o *sandbox.CoordinatorOptions) {
	o.Hold = attachedHold{seatHold{engine: r.e}}
	o.SeatCap = func(string) int { return int(r.limit.Load()) }
	o.WakesWorked = func(ctx context.Context, run sandbox.PendingRun) error {
		return (&Engine{runSteers: &runSteers{completions: r.ledger}}).wakesWorked(ctx, run)
	}
}

func (r *unparkedRig) subscribes(t *testing.T) {
	t.Helper()
	if err := r.e.backends.Queue.SubscribeBatch(t.Context(), r.subject, r.group,
		func(ctx context.Context, evs []*events.Event) queue.Result {
			got := r.d.Dispatch(ctx, "swe", evs)
			r.mu.Lock()
			defer r.mu.Unlock()
			r.results = append(r.results, got)
			return got
		}, notify.KeyOf, nil); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
}

// over ends the message's run, its row gone, and has c count the seat again.
func (r *unparkedRig) over(t *testing.T, c *sandbox.Coordinator) {
	t.Helper()
	run, decided, err := r.inner.DecideEnding(t.Context(), r.turns[0], sandbox.Decision{
		License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}})
	if err != nil || !decided || run.Ending == nil {
		t.Fatalf("DecideEnding = %v, %v", decided, err)
	}
	if _, finished, err := r.inner.Finish(t.Context(), run.TurnID, run.Ending.ID); err != nil || !finished {
		t.Fatalf("Finish = %v, %v", finished, err)
	}
	if err := c.OnStarted(t.Context(), types.ExecutorLaunched{AgentHandle: "swe", TurnID: run.TurnID}); err != nil {
		t.Fatalf("OnStarted: %v", err)
	}
}

// outcomes is how each dispatch of the message ended so far.
func (r *unparkedRig) outcomes() []queue.Outcome {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]queue.Outcome, 0, len(r.results))
	for _, res := range r.results {
		out = append(out, res.Outcome)
	}
	return out
}

// arrives puts the message on the inbox and holds that it waits for its turn's park.
func (r *unparkedRig) arrives(t *testing.T) {
	t.Helper()
	if err := r.e.backends.Queue.Publish(t.Context(), r.subject, r.wake); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if got := r.outcomes(); !slices.Equal(got, []queue.Outcome{queue.OutcomeAside}) {
		t.Fatalf("the message was answered %v as its turn's park is owed, want it set aside", got)
	}
	if worked, _, _ := r.is(t); worked {
		t.Fatal("the message counts as worked before its turn's park is on the run")
	}
}

// settles holds that the message comes to be acknowledged, worked by the one turn.
func (r *unparkedRig) settles(t *testing.T, want ...queue.Outcome) {
	t.Helper()
	waitFor(t, "the message handed back", func() bool { return len(r.outcomes()) >= len(want) })
	if got := r.outcomes(); !slices.Equal(got, want) {
		t.Fatalf("the message was answered %v, want %v", got, want)
	}
	if worked, _, _ := r.is(t); !worked || len(r.turns) != 1 {
		t.Fatalf("worked %v after %d turns, want worked by the first", worked, len(r.turns))
	}
}

// A MESSAGE IS WORKED ONCE THE PARK OF ITS TURN IS ON THE RUN, NOT BEFORE: it waits aside
// until the store takes the park, or says the run is over, and is acknowledged then without
// a second turn: at once, or as its run leaves where that run fills the seat and so holds
// the inbox. Where the ledger does not take its mark it goes on waiting.
//
// Mutations, each red: acknowledge the message as the turn returns; hand it back without
// its mark; give up on a mark the ledger refused.
func TestAMessageWaitsForTheParkOfItsTurn(t *testing.T) {
	jane := janeStops()
	for name, tc := range map[string]struct {
		meanwhile func(*testing.T, *unparkedRig)
		refused   bool // the ledger takes no mark at the first try
		full      bool // the turn's run is all the seat holds
	}{
		"the park lands": {},
		"the park lands and its run fills the seat":      {full: true},
		"the park lands and the ledger refuses its mark": {refused: true},
		"a person stops the seat's work": {meanwhile: func(t *testing.T, r *unparkedRig) {
			r.e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: jane.Seat, Pause: &jane})
		}},
		"a person stops the seat's work and the ledger refuses": {refused: true,
			meanwhile: func(t *testing.T, r *unparkedRig) {
				r.e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: jane.Seat, Pause: &jane})
			}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newUnparkedRig(t, storeSays{refuses: errStoreDown}, nil)
			if tc.full {
				r.limit.Store(1)
			}
			ledger := &ledgerRefusing{Completions: r.ledger}
			r.d.Completions = ledger
			r.arrives(t)
			r.tries.fire()
			if got := r.outcomes(); len(got) != 1 {
				t.Fatalf("the message was answered %v while the store is silent, want it waiting", got)
			}

			key := workkey.Derive([]string{r.wake.ID.String()})
			r.store.says.Store(&storeSays{})
			if tc.meanwhile != nil {
				tc.meanwhile(t, r)
			}
			if tc.refused {
				ledger.refused.Store(&key)
				r.tries.fire()
				if got := r.outcomes(); len(got) != 1 || len(r.tries.delays()) == 0 {
					t.Fatalf("with its mark refused the message was answered %v and %d tries are armed, want it waiting for one",
						got, len(r.tries.delays()))
				}
				ledger.refused.Store(nil)
			}
			r.tries.fire()
			// THE LEDGER ALONE IS ASKED: the message is on its way back meanwhile.
			if len(r.ledger.Worked(t.Context(), "swe", []string{key})) != 1 {
				t.Fatal("the message does not count as worked though its turn's park is settled")
			}
			if tc.full {
				r.over(t, r.holder)
			}
			r.settles(t, queue.OutcomeAside, queue.OutcomeAck)
			if tc.meanwhile != nil {
				r.e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: jane.Seat})
				r.settles(t, queue.OutcomeAside, queue.OutcomeAck)
			}
		})
	}
}

// A NODE THAT STOPS ON AN UNANSWERED PARK HANDS THE MESSAGE ON: it makes no try again, so
// whether the turn comes back is its next holder's to find out.
//
// Mutation: count the message as worked, as where another launch has the run.
func TestANodeThatStopsOnAnUnansweredParkHandsItsMessageOn(t *testing.T) {
	r := newUnparkedRig(t, storeSays{refuses: errStoreDown}, func(r *unparkedRig) { r.holder.Stop() })
	got := r.dispatch(t)
	if worked, _, _ := r.is(t); got.Outcome != queue.OutcomeDefer || got.Cause != queue.DeferSeatMoved || worked {
		t.Fatalf("the message ended %+v, worked %v; want it handed on", got, worked)
	}
}

// THE SEAT'S NEXT HOLDER WORKS A MESSAGE ONCE, whether its turn's park landed or not. One
// that never did is ended as lost and its message worked anew; one whose answer alone was
// lost is parked, so its message is marked before the inbox opens, and stays so once the
// run is over and its row gone.
//
// Mutations, each red: mark nothing at the recovery; mark the message of a run that is lost.
func TestTheNextHolderWorksAMessageOfAnOwedParkOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		unheard, over bool
		turns         int
	}{
		"the park never landed":                       {turns: 2},
		"the park landed unheard":                     {unheard: true, turns: 1},
		"the park landed unheard and the run is over": {unheard: true, over: true, turns: 1},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			r := newUnparkedRig(t, storeSays{refuses: errStoreDown, unheard: tc.unheard}, nil)
			r.arrives(t)
			if _, err := r.e.backends.Queue.Detach(ctx, r.subject, r.group); err != nil {
				t.Fatalf("Detach: %v", err)
			}
			r.a.Store(&seatClaim{})
			r.holder.Stop()
			r.e.useSandbox(r.inner, r.next)
			r.store.says.Store(&storeSays{})

			if err := r.next.RecoverSeat(ctx, "swe", "node-b:1", 7, noSeatInbox, nil); err != nil {
				t.Fatalf("RecoverSeat: %v", err)
			}
			if worked, _, _ := r.is(t); worked != tc.unheard {
				t.Fatalf("after the recovery the message is worked %v, want %v", worked, tc.unheard)
			}
			if tc.over {
				r.over(t, r.next)
			}
			r.subscribes(t)
			waitFor(t, "the message handed to the next holder", func() bool { return len(r.outcomes()) == 2 })
			worked, _, _ := r.is(t)
			if got := r.outcomes()[1]; got != queue.OutcomeAck || !worked || len(r.turns) != tc.turns {
				t.Fatalf("the next holder answered %v, worked %v after %d turns; want it acknowledged after %d",
					got, worked, len(r.turns), tc.turns)
			}
		})
	}
}

// launchesAgain puts run-1's row back to launching, as an owed park leaves it, and recounts.
func launchesAgain(t *testing.T, r *routerRig, coordinator *sandbox.Coordinator) {
	t.Helper()
	if err := r.store.SetStatus(t.Context(), "run-1", sandbox.StatusLaunching, sandbox.Fence{}); err != nil {
		t.Fatalf("SetStatus: %v", err)
	}
	if err := coordinator.OnStarted(t.Context(), types.ExecutorLaunched{AgentHandle: "swe", TurnID: "run-1"}); err != nil {
		t.Fatalf("OnStarted: %v", err)
	}
	if run, count := mustRow(t, r.store, "run-1"), coordinator.SeatCount("swe"); run.Status != sandbox.StatusLaunching ||
		count.Holding != 1 {
		t.Fatalf("the premise: run-1 is %s and the seat counts %+v, want launching and holding", run.Status, count)
	}
}

// MAIL OF THE CONVERSATION WAITS WHILE THE TURN'S PARK IS OWED, whoever wrote it: its run
// still launches, and a turn started on it would work beside that run. So too where the
// seat's runs cannot be listed, which another conversation's mail then waits out as well.
//
// Mutation: leave a launching run out of what keeps a conversation busy.
func TestMailOfTheConversationWaitsWhileItsRunLaunches(t *testing.T) {
	t.Parallel()
	for name, silent := range map[string]bool{"the store answers": false, "the store is silent": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			quiet := new(atomic.Bool)
			r, coordinator := besideRigCapped(t, 2, func(r *routerRig, o *sandbox.CoordinatorOptions) {
				o.Pending = listingSilent{r.store, quiet}
			})
			launchesAgain(t, r, coordinator)
			ran := subscribeBeside(t, r)
			quiet.Store(silent)
			newer := r.post(t, "lead", "chat:C1", "and ping me after", 8)
			other := r.post(t, "ceo", "chat:C1", "and fix the logo", 9)
			stranger := r.post(t, "ceo", "chat:C2", "what is the build status", 10)
			for _, got := range ran() {
				if slices.Contains(got, newer.ID.String()) || slices.Contains(got, other.ID.String()) {
					t.Fatalf("a turn ran on %v beside the run that launches in its conversation", got)
				}
			}
			started := slices.ContainsFunc(ran(), func(ids []string) bool { return slices.Contains(ids, stranger.ID.String()) })
			if started == silent {
				t.Errorf("another conversation's message started a turn: %v, want %v", started, !silent)
			}
		})
	}
}

// A MESSAGE THAT WAITS FOR ITS TURN'S PARK IS NEVER OFFERED TO THAT TURN'S RUN, which was
// started for it: not by the held seat's read of its inbox, nor as another run leaves, nor
// as the run parks. Marked worked and handed back it is acknowledged, and runs nothing.
//
// Mutation: set it aside under the run's own key, and the run's leaving hands it back.
func TestAMessageWaitingForItsTurnsParkIsNotOfferedToItsRun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, coordinator := besideRig(t)
	launchesAgain(t, r, coordinator)
	key := sandbox.ParkKey("run-1")
	var ranMu sync.Mutex
	var ran []string
	d := &Dispatcher{Ledgered: inbox.Ledgered, Completions: r.ledger, Now: time.Now,
		Turn: func(_ context.Context, req Request) (turn.Result, error) {
			ranMu.Lock()
			defer ranMu.Unlock()
			ran = append(ran, wakeIDsOf(req.Events)...)
			return turn.Result{}, nil
		},
		Beside: r.e.beside, Intake: r.e.intake, Started: r.e.noteStarted, SetAside: r.e.setAside,
		HoldAside: r.e.holdAside, HoldSandbox: r.e.holdSandboxSeat, Settled: r.e.settleWaiting,
		Gone: r.e.deliveryGone}
	var mu sync.Mutex
	handed := map[string][]queue.Outcome{}
	if err := r.q.SubscribeBatch(ctx, r.subject, r.group, func(ctx context.Context, evs []*events.Event) queue.Result {
		id := evs[0].ID.String()
		mu.Lock()
		first := len(handed) == 0
		mu.Unlock()
		res := queue.Aside(key, "the park is owed")
		if !first {
			res = d.Dispatch(ctx, "swe", evs)
		}
		mu.Lock()
		handed[id] = append(handed[id], res.Outcome)
		mu.Unlock()
		return res
	}, notify.KeyOf, nil); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
	times := func(ev *events.Event) []queue.Outcome {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(handed[ev.ID.String()])
	}
	woke := r.post(t, "lead", "chat:C1", "fix the flaky test", 7)
	control := r.post(t, "lead", "chat:C1", "use staging", 8)
	still := func(when string) {
		t.Helper()
		if got := times(woke); !slices.Equal(got, []queue.Outcome{queue.OutcomeAside}) {
			t.Fatalf("%s: the message that woke the run was handed over as %v, want once", when, got)
		}
		if slices.Contains(r.filed(t), woke.ID.String()) {
			t.Fatalf("%s: the run was offered the message that woke it", when)
		}
	}
	still("set aside")
	if !slices.Contains(r.filed(t), control.ID.String()) {
		t.Fatalf("the control: a follow-up is not offered to the run: %v", r.filed(t))
	}
	// THE HELD SEAT'S OWN READ of its inbox, which files what it finds for the run.
	r.e.routeSeat(ctx, "swe", r.subject, r.group, newSeatRoute())
	still("the seat's inbox read")
	if _, err := coordinator.HandBack(ctx, "swe", sandbox.AnyRunKey); err != nil {
		t.Fatalf("HandBack: %v", err)
	}
	still("any run's key handed back")
	runLeaves(t, r, coordinator)
	if got := times(control); len(got) < 2 {
		t.Fatalf("the control: the follow-up was not handed back as the run parked: %v", got)
	}
	still("the run parked")
	if err := r.ledger.Record(ctx, "swe", workkey.Derive([]string{woke.ID.String()}), "", time.Now()); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if n, err := r.q.Readmit(ctx, r.subject, r.group, key); err != nil || n != 1 {
		t.Fatalf("Readmit = %d, %v, want the one message", n, err)
	}
	if got := times(woke); !slices.Equal(got, []queue.Outcome{queue.OutcomeAside, queue.OutcomeAck}) {
		t.Fatalf("marked worked and readmitted, the message was answered %v, want acknowledged", got)
	}
	if slices.Contains(r.filed(t), woke.ID.String()) {
		t.Fatal("the run was offered the message as it was acknowledged")
	}
	// THE FOLLOW-UP THE RUN NEVER READ runs as its own turn once the run parks; the message
	// that woke the run never does.
	ranMu.Lock()
	defer ranMu.Unlock()
	if !slices.Equal(ran, []string{control.ID.String()}) {
		t.Fatalf("turns ran on %v, want the unread follow-up %s alone (the run was woken for %s)", ran, control.ID, woke.ID)
	}
}

// ledgerSilent is a completion ledger that answers no read while silent.
type ledgerSilent struct {
	ledgerstore.Completions
	silent *atomic.Bool
}

func (l ledgerSilent) Worked(ctx context.Context, handle string, keys []string) map[string]bool {
	if l.silent.Load() {
		return nil
	}
	return l.Completions.Worked(ctx, handle, keys)
}

func (l ledgerSilent) WorkedBy(ctx context.Context, handle string, keys []string) (map[string]string, error) {
	if l.silent.Load() {
		return nil, errUnread
	}
	return l.Completions.WorkedBy(ctx, handle, keys)
}

// listingSilent is a run store that lists no seat's runs while silent.
type listingSilent struct {
	sandbox.PendingStore
	silent *atomic.Bool
}

func (s listingSilent) ListActiveForSeat(ctx context.Context, handle string) ([]sandbox.PendingRun, error) {
	if s.silent.Load() {
		return nil, errStoreDown
	}
	return s.PendingStore.ListActiveForSeat(ctx, handle)
}

// handBacksCounted counts the hand-backs of what waits for the ledger that are done, which
// on the in-memory queue is once what each handed back was dispatched and settled.
type handBacksCounted struct {
	queue.EventQueue
	done atomic.Int32
}

func (q *handBacksCounted) Readmit(ctx context.Context, topic, group, key string, except ...uuid.UUID) (int, error) {
	n, err := q.EventQueue.Readmit(ctx, topic, group, key, except...)
	if key == ledgerKey {
		q.done.Add(1)
	}
	return n, err
}

// A MESSAGE HANDED OVER BEFORE SPENDS NO DELIVERY ON A SILENT LEDGER: it waits aside, looked
// at again after a second and then twice as long each time, thirty seconds at most, and runs
// once the ledger says no turn worked it. So too where the seat's runs cannot be listed
// either. A new message starts its turn meanwhile.
//
// Mutations, each red: take a silent ledger for one that says not worked; defer the message
// instead; have a new one wait as well.
func TestAMessageHandedOverBeforeWaitsForASilentLedger(t *testing.T) {
	t.Parallel()
	for name, listing := range map[string]bool{"the ledger alone": false, "the ledger and the runs' listing": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			quiet, unlisted, alarms := new(atomic.Bool), new(atomic.Bool), &fakeAlarms{}
			r, _ := besideRigCapped(t, 4, func(r *routerRig, o *sandbox.CoordinatorOptions) {
				o.Pending = listingSilent{r.store, unlisted}
			})
			r.e.ledgerWaits.after = alarms.after
			handed := &handBacksCounted{EventQueue: r.e.backends.Queue}
			r.e.backends.Queue = handed
			var mu sync.Mutex
			var left []int
			var ran []string
			failed := false
			d := &Dispatcher{Ledgered: inbox.Ledgered, Completions: ledgerSilent{r.ledger, quiet}, Now: time.Now,
				Beside: r.e.beside, Intake: r.e.intake, Started: r.e.noteStarted, SetAside: r.e.setAside,
				HoldAside: r.e.holdAside, HoldSandbox: r.e.holdSandboxSeat, Settled: r.e.settleWaiting,
				Gone: r.e.deliveryGone, LedgerWaits: r.e.waitForLedger, LedgerAnswers: r.e.ledgerAnswers,
				Turn: func(_ context.Context, req Request) (turn.Result, error) {
					mu.Lock()
					defer mu.Unlock()
					if !failed {
						// THE NODE WENT AS IT RAN, and the store with it.
						failed = true
						quiet.Store(true)
						unlisted.Store(listing)
						return turn.Result{}, errStoreDown
					}
					ran = append(ran, wakeIDsOf(req.Events)...)
					return turn.Result{}, nil
				}}
			if err := r.q.SubscribeBatch(ctx, r.subject, r.group, func(ctx context.Context, evs []*events.Event) queue.Result {
				if n, known := queue.DeliveriesLeft(ctx); known && queue.HandedOverBefore(ctx) {
					mu.Lock()
					left = append(left, n)
					mu.Unlock()
				}
				return d.Dispatch(ctx, "swe", evs)
			}, notify.KeyOf, nil); err != nil {
				t.Fatalf("SubscribeBatch: %v", err)
			}
			looks := func() []int {
				mu.Lock()
				defer mu.Unlock()
				return slices.Clone(left)
			}
			turns := func() []string {
				mu.Lock()
				defer mu.Unlock()
				return slices.Clone(ran)
			}

			again := r.post(t, "ceo", "chat:C2", "what is the build status", 7)
			var waits []time.Duration
			for look := 1; look <= 7; look++ {
				waitFor(t, "the message looked at again", func() bool {
					return len(looks()) == look && len(alarms.live()) == 1 && int(handed.done.Load()) == look-1
				})
				waits = append(waits, alarms.live()[0].wait)
				if look < 7 {
					alarms.live()[0].fire()
				}
			}
			if got := looks(); slices.Min(got) != got[0] || len(turns()) != 0 {
				t.Fatalf("its deliveries left were %v over the looks and turns ran on %v, want none spent and none run", got, turns())
			}
			if want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second,
				30 * time.Second, 30 * time.Second}; !slices.Equal(waits, want) {
				t.Errorf("it waited %v, want %v", waits, want)
			}

			unlisted.Store(false)
			fresh := r.post(t, "ceo", "chat:C3", "and the release date", 8)
			if got := turns(); !slices.Equal(got, []string{fresh.ID.String()}) {
				t.Fatalf("turns ran on %v beside the silent ledger, want the new message alone", got)
			}
			quiet.Store(false)
			alarms.live()[0].fire()
			waitFor(t, "the message run", func() bool { return len(turns()) == 2 })
			if got := turns(); got[1] != again.ID.String() {
				t.Fatalf("turns ran on %v, want the message that waited last", got)
			}
		})
	}
}

// ON ITS LAST DELIVERY A MESSAGE RUNS BESIDE A SILENT LEDGER, perhaps twice: set aside, a
// release of its seat would cost it the delivery it does not have, and it would be given up.
//
// Mutation: have it wait whatever it has left.
func TestAMessageOnItsLastDeliveryDoesNotWaitForTheLedger(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		headroom queue.Headroom
		unasked  bool // nothing here would hand it back
		outcome  queue.Outcome
	}{
		"deliveries left":               {headroom: queue.Headroom{Left: 1, Again: true}, outcome: queue.OutcomeAside},
		"its last delivery":             {headroom: queue.Headroom{Left: 0, Again: true}, outcome: queue.OutcomeAck},
		"a new message":                 {headroom: queue.Headroom{Left: 24}, outcome: queue.OutcomeAck},
		"nothing would hand it back":    {headroom: queue.Headroom{Left: 1, Again: true}, unasked: true, outcome: queue.OutcomeAck},
		"a new one on its last as well": {headroom: queue.Headroom{Left: 0}, outcome: queue.OutcomeAck},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			quiet := new(atomic.Bool)
			quiet.Store(true)
			ran := 0
			d := &Dispatcher{Ledgered: inbox.Ledgered, Now: time.Now,
				Completions: ledgerSilent{ledgerstore.NewMemoryCompletions(), quiet},
				LedgerWaits: func(string) besideAnswer {
					if tc.unasked {
						return besideAnswer{}
					}
					return besideAnswer{Key: ledgerKey, Again: true}
				},
				Turn: func(context.Context, Request) (turn.Result, error) { ran++; return turn.Result{}, nil }}
			ev := personsMessage("chat:C1")
			tc.headroom.ID = ev.ID
			got := d.Dispatch(queue.WithHeadroom(t.Context(), []queue.Headroom{tc.headroom}), "swe", []*events.Event{ev})
			if got.Outcome != tc.outcome || ran != map[queue.Outcome]int{queue.OutcomeAck: 1}[tc.outcome] {
				t.Fatalf("answered %v after %d turns, want %v", got.Outcome, ran, tc.outcome)
			}
		})
	}
}

// ledgerCounts is a completion ledger that counts the keys it is asked for and the marks it
// takes, and answers as broken has it.
type ledgerCounts struct {
	ledgerstore.Completions
	reads, writes     int
	unread, unwritten error
}

func (l *ledgerCounts) WorkedBy(ctx context.Context, handle string, keys []string) (map[string]string, error) {
	l.reads += len(keys)
	if l.unread != nil {
		return nil, l.unread
	}
	return l.Completions.WorkedBy(ctx, handle, keys)
}

func (l *ledgerCounts) Record(ctx context.Context, handle, key, turnID string, at time.Time) error {
	l.writes++
	if l.unwritten != nil {
		return l.unwritten
	}
	return l.Completions.Record(ctx, handle, key, turnID, at)
}

// A RECOVERY WRITES ONLY THE MARKS THAT ARE MISSING, and answers what it could not write. The
// cost is stated: two reads for each message, one more for one a run handed back before, and
// no write once the marks are there, whoever wrote them.
//
// Mutations, each red: write every mark each time; leave out the mark of one handed back.
func TestARecoveryMarksAMessageOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	first, second := personsMessage("chat:C1"), personsMessage("chat:C2")
	plain, handed := first.ID.String(), second.ID.String()
	run := sandbox.PendingRun{TurnID: "run-2", AgentHandle: "swe", WakeIDs: []string{plain, handed}}
	ledger := &ledgerCounts{Completions: ledgerstore.NewMemoryCompletions()}
	e := &Engine{runSteers: &runSteers{completions: ledger}}
	// ONE MESSAGE WAS HANDED BACK by a run that read it, whose own turn is run-2.
	for _, key := range []string{workkey.Derive([]string{handed}), handedBackKey(handed)} {
		if err := ledger.Completions.Record(ctx, "swe", key, "run-1", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	marks := func(what string, reads, writes int) {
		t.Helper()
		ledger.reads, ledger.writes = 0, 0
		if err := e.wakesWorked(ctx, run); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if ledger.reads != reads || ledger.writes != writes {
			t.Errorf("%s: %d reads and %d writes, want %d and %d", what, ledger.reads, ledger.writes, reads, writes)
		}
	}
	ledger.unwritten = errStoreDown
	if err := e.wakesWorked(ctx, run); !errors.Is(err, errStoreDown) {
		t.Fatalf("with no mark written it answers %v, want why", err)
	}
	ledger.unwritten = nil
	marks("the first recovery", 5, 2)
	marks("the second", 5, 0)
	ledger.unread = errUnread
	if err := e.wakesWorked(ctx, run); !errors.Is(err, errUnread) {
		t.Fatalf("with no mark read it answers %v, want why", err)
	}
	ledger.unread = nil
	d := &Dispatcher{Completions: ledger, Ledgered: inbox.Ledgered}
	for _, ev := range []*events.Event{first, second} {
		if left, _ := d.dropWorked(ctx, "swe", []*events.Event{ev}); len(left) != 0 {
			t.Errorf("the message %s runs again after the recovery", ev.ID)
		}
	}
}
