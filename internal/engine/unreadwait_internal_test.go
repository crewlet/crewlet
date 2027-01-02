package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/ledger/ledgerstore"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/workkey"
	"github.com/crewlet/crewlet/internal/worklet"
)

// looks is a coordinator's alarms, each fired by the case.
type looks struct {
	mu    sync.Mutex
	armed []*look
	// clock arms each alarm instead, where set; made counts them either way.
	clock func(time.Duration, func()) func() bool
	made  int
}

type look struct {
	wait time.Duration
	run  func()
}

func (l *looks) after(wait time.Duration, run func()) func() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.made++; l.clock != nil {
		return l.clock(wait, run)
	}
	a := &look{wait, run}
	l.armed = append(l.armed, a)
	return func() bool { return l.take(a) }
}

// count is how many alarms were armed so far.
func (l *looks) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.made
}

func (l *looks) take(a *look) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	i := slices.Index(l.armed, a)
	if i >= 0 {
		l.armed = slices.Delete(l.armed, i, i+1)
	}
	return i >= 0
}

// pass runs every alarm armed by now, waiting for none.
func (l *looks) pass() {
	l.mu.Lock()
	due := l.armed
	l.armed = nil
	l.mu.Unlock()
	for _, a := range due {
		a.run()
	}
}

// fire waits for an alarm, runs every one armed by then, and answers the longest wait of them.
func (l *looks) fire(t *testing.T) time.Duration {
	t.Helper()
	var due []*look
	waitFor(t, "the seat's runs to be asked for again", func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		due, l.armed = l.armed, nil
		return len(due) > 0
	})
	var waited time.Duration
	for _, a := range due {
		waited = max(waited, a.wait)
		a.run()
	}
	return waited
}

// silentStoreRig is swe's seat with run-1 at work below its cap, over q, whose deliveries are
// dispatched.
type silentStoreRig struct {
	*routerRig
	seat  *sandbox.Coordinator
	q     parkQueue
	parts []*atomic.Value // what does not answer, one each ([silentStoreRig.silent])
	looks *looks
	asked *atomic.Int32 // listings of the seat's runs

	mu    sync.Mutex
	ran   []string
	spent int // the most deliveries one message had spent as it was handed over
	kept  int // messages set aside, each time it was
}

// countedListing counts the listings of a seat's runs.
type countedListing struct {
	sandbox.PendingStore
	asked *atomic.Int32
}

func (s countedListing) ListActiveForSeat(ctx context.Context, handle string) ([]sandbox.PendingRun, error) {
	s.asked.Add(1)
	return s.PendingStore.ListActiveForSeat(ctx, handle)
}

// unreadParts is what a delivery beside a run reads of the store to be decided.
var unreadParts = []string{partRuns, partLog, partLedger}

// partDispatcher is the completion ledger as the dispatcher alone asks it.
const partDispatcher = "the dispatcher's read of the ledger"

// partHurry is the write that has a run's harness hurry for a message that waits on it.
const partHurry = "the write that hurries the run"

// silent has parts not answer, and every other.
func (u *silentStoreRig) silent(parts ...string) {
	for i, part := range u.parts {
		part.Store("")
		if i < len(parts) {
			part.Store(parts[i])
		}
	}
}

// unansweredWorked is the dispatcher's ledger, the router's own, so that one silent is silent
// for both: asked what was worked, it then names nothing.
type unansweredWorked struct {
	ledgerstore.Completions
	parts []*atomic.Value
}

func (l unansweredWorked) Worked(ctx context.Context, handle string, keys []string) map[string]bool {
	if slices.ContainsFunc(l.parts, func(part *atomic.Value) bool {
		return part.Load() == partLedger || part.Load() == partDispatcher
	}) {
		return nil
	}
	return l.Completions.Worked(ctx, handle, keys)
}

// unreadAttempts is how many deliveries a message has in these cases.
const unreadAttempts = 4

func newSilentStoreRig(t *testing.T, q parkQueue) *silentStoreRig {
	t.Helper()
	ctx := t.Context()
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(ctx)) })
	u := &silentStoreRig{q: q, looks: &looks{}, asked: new(atomic.Int32)}
	u.routerRig, u.seat = besideRigCapped(t, 2, func(r *routerRig, o *sandbox.CoordinatorOptions) {
		for range unreadParts {
			u.parts = append(u.parts, r.silence())
		}
		r.runs.store = countedListing{r.runs.store, u.asked}
		r.e.backends.Queue, o.Queue, o.Pending, o.After = q, q, r.runs.store, u.looks.after
	})
	if _, err := q.EnsureSubscription(ctx, u.subject, u.group); err != nil {
		t.Fatal(err)
	}
	return u
}

// subscribe has the seat's mail dispatched.
func (u *silentStoreRig) subscribe(t *testing.T) {
	t.Helper()
	d := &Dispatcher{Ledgered: inbox.Ledgered, Completions: unansweredWorked{u.runs.completions, u.parts}, Now: time.Now,
		Turn: func(_ context.Context, req Request) (turn.Result, error) {
			u.mu.Lock()
			defer u.mu.Unlock()
			u.ran = append(u.ran, wakeIDsOf(req.Events)...)
			return turn.Result{Decision: phase.Done}, nil
		},
		Beside: u.e.beside, AwaitRuns: u.e.awaitRuns, RunsRead: u.e.runsRead, Intake: u.e.intake,
		Started: u.e.noteStarted, SetAside: u.setAside, HoldSandbox: u.e.holdSandboxSeat,
		Settled: u.e.settleWaiting, Gone: u.e.deliveryGone}
	if err := u.q.SubscribeBatch(t.Context(), u.subject, u.group,
		func(ctx context.Context, evs []*events.Event) queue.Result {
			if left, known := queue.DeliveriesLeft(ctx); known {
				u.mu.Lock()
				u.spent = max(u.spent, unreadAttempts-1-left)
				u.mu.Unlock()
			}
			got := d.Dispatch(ctx, "swe", evs)
			if got.Outcome == queue.OutcomeAside {
				u.mu.Lock()
				u.kept += len(evs)
				u.mu.Unlock()
			}
			return got
		}, notify.KeyOf, nil); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
}

// setAside is the engine's, refused while the store takes no write for a run.
func (u *silentStoreRig) setAside(ctx context.Context, handle string, at besideAnswer, evs []*events.Event) error {
	if at.Run != "" && slices.ContainsFunc(u.parts, func(part *atomic.Value) bool { return part.Load() == partHurry }) {
		return errStoreDown
	}
	return u.e.setAside(ctx, handle, at, evs)
}

// keptAside is how many messages were set aside, each time it was.
func (u *silentStoreRig) keptAside() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.kept
}

func (u *silentStoreRig) send(t *testing.T, conversation, words string, seq uint64) string {
	t.Helper()
	ev := messageIn("ceo", conversation, words, seq, true)
	if err := u.q.Publish(t.Context(), u.subject, ev); err != nil {
		t.Fatal(err)
	}
	return ev.ID.String()
}

func (u *silentStoreRig) turns() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.ran)
}

// renewed is the seat's renewal, which starts an inbox a deferral stopped.
func (u *silentStoreRig) renewed(t *testing.T) {
	t.Helper()
	if _, err := u.q.Unquiesce(t.Context(), u.subject, u.group); err != nil {
		t.Fatalf("Unquiesce: %v", err)
	}
}

// givenUp is how many of the seat's messages were retired.
func (u *silentStoreRig) givenUp(t *testing.T) int {
	t.Helper()
	n := 0
	for _, failed := range []bool{false, true} {
		kept, err := u.q.DeadLettersOn(t.Context(), queue.RetiredTo(u.subject, u.group, failed))
		if err != nil {
			t.Fatalf("DeadLettersOn: %v", err)
		}
		n += len(kept)
	}
	return n
}

// unreadQueues opens each backend, a message given up after [unreadAttempts] deliveries.
var unreadQueues = map[string]func(t *testing.T) parkQueue{
	"memory": func(t *testing.T) parkQueue {
		q := memory.New(memory.WithMaxRedeliveries(unreadAttempts - 1))
		if err := q.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		return q
	},
	"jetstream": func(t *testing.T) parkQueue {
		srv, err := jetstream.StartServer(t.Context(), jetstream.Config{StoreDir: brokertest.TempDir(t),
			StoreMaxBytes: brokertest.StoreMaxBytes, MaxDeliver: unreadAttempts, FetchWait: 25 * time.Millisecond})
		if err != nil {
			t.Fatalf("StartServer: %v", err)
		}
		t.Cleanup(srv.Shutdown)
		q, err := srv.Client(t.Context())
		if err != nil {
			t.Fatalf("Client: %v", err)
		}
		return q
	},
}

// NEW MAIL BESIDE A RUN AT WORK OUTLIVES AN HOUR IN WHICH THE STORE CANNOT SAY WHAT THE RUN
// WORKS ON, whichever of the reads is silent, and all at once: no delivery is spent, none
// given up, and once the store answers each message runs, a conversation's in order. However
// much waits, the silent listing is asked once a wait.
//
// Mutations, each red: defer instead of setting aside; take no hold; hand back without asking
// for the listing; leave the hold on once it answered.
func TestMailOutlivesAStoreThatCannotSayWhatTheRunsWorkOn(t *testing.T) {
	t.Parallel()
	for backend, open := range unreadQueues {
		for name, parts := range map[string][]string{partRuns: {partRuns}, partLog: {partLog},
			partLedger: {partLedger}, "all of them": unreadParts} {

			t.Run(backend+"/"+name, func(t *testing.T) {
				t.Parallel()
				u := newSilentStoreRig(t, open(t))
				u.silent(parts...)
				first := u.send(t, "chat:C2", "what is the build status", 7)
				other := u.send(t, "chat:C3", "and the release date", 8)
				second := u.send(t, "chat:C2", "of main, I mean", 9)
				u.subscribe(t)
				waitFor(t, "the seat's mail to wait", func() bool { return u.seat.AwaitsRuns(t.Context(), "swe") })
				asked := u.asked.Load()
				waits := int32(0)
				for silence := time.Duration(0); silence < time.Hour; waits++ {
					u.renewed(t)
					silence += u.looks.fire(t)
				}
				if got := u.asked.Load() - asked; parts[0] == partRuns && got != waits {
					t.Errorf("the silent listing was asked for %d times in %d waits, want once each", got, waits)
				}
				if got := u.turns(); len(got) != 0 {
					t.Fatalf("turns ran on %v while nothing said what the seat's run works on", got)
				}
				// WHAT THE LAST LOOK HANDED BACK WAITS AGAIN before the store answers: met by its
				// answer, it would run with no look left to wait for.
				waitFor(t, "the seat's mail to wait again", func() bool { return u.seat.AwaitsRuns(t.Context(), "swe") })
				u.silent()
				u.renewed(t)
				u.looks.fire(t)
				waitFor(t, "every waiting message to run", func() bool { return len(u.turns()) == 3 })
				ran := u.turns()
				if !slices.Contains(ran, other) || slices.Index(ran, first) < 0 ||
					slices.Index(ran, first) > slices.Index(ran, second) {
					t.Errorf("turns ran on %v, want %s before %s, and %s", ran, first, second, other)
				}
				if got := u.givenUp(t); got != 0 {
					t.Errorf("%d messages were given up", got)
				}
				u.mu.Lock()
				spent := u.spent
				u.mu.Unlock()
				if spent != 0 {
					t.Errorf("a message had spent %d deliveries on the wait, want none", spent)
				}
				// THE INBOX FLOWS AGAIN, and the next silence waits anew.
				next := u.send(t, "chat:C4", "hello", 10)
				waitFor(t, "a message after the silence to run", func() bool { return slices.Contains(u.turns(), next) })
			})
		}
	}
}

// THE WAITS GROW WHILE A MESSAGE STAYS UNDECIDED, whether the store leaves a read of what
// decides it unanswered or refuses the write that has its run hurry for it; and ONCE IT IS
// DECIDED the next silence is waited out from a second again, though it was never routed, as
// one found worked as it comes back.
//
// Mutations, each red: forget the wait as soon as the seat's runs were read; forget it only for
// a message that was routed.
func TestAWaitGrowsUntilItsMessageIsDecided(t *testing.T) {
	t.Parallel()
	for _, part := range []string{partLog, partHurry} {
		t.Run(part, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			u := newSilentStoreRig(t, unreadQueues["memory"](t))
			u.silent(part)
			u.subscribe(t)
			sent := u.send(t, "chat:C1", "and mind the EU region", 7)
			for _, want := range []time.Duration{1, 2, 4, 8, 16, 30, 30} {
				waitFor(t, "the message to wait", func() bool { return u.seat.AwaitsRuns(ctx, "swe") })
				if got := u.looks.fire(t); got < want*time.Second*4/5 || got > want*time.Second*6/5 {
					t.Fatalf("the store was asked again after %s, want about %s", got, want*time.Second)
				}
			}
			waitFor(t, "the message to wait", func() bool { return u.seat.AwaitsRuns(ctx, "swe") })
			if err := u.ledger.Record(ctx, "swe", workkey.Derive([]string{sent}), "another turn", time.Now()); err != nil {
				t.Fatal(err)
			}
			u.looks.fire(t)
			if u.seat.AwaitsRuns(ctx, "swe") || len(u.turns()) != 0 {
				t.Fatalf("the message found worked waits on, or ran: %v", u.turns())
			}
			u.send(t, "chat:C1", "and the US one", 8)
			waitFor(t, "the next message to wait", func() bool { return u.seat.AwaitsRuns(ctx, "swe") })
			if got := u.looks.fire(t); got > 2*time.Second {
				t.Errorf("the next silence was first asked about after %s, want about a second", got)
			}
		})
	}
}

// ONLY A DELIVERY THAT WAS DECIDED ENDS A WAIT, whatever was decided: one that is offered again,
// for the store's silence, this node's state or a failure, leaves the next wait as long as it
// would have been.
//
// Mutations, each red: count a deferral, a NAK or a wait for the seat's runs as decided; count
// only a delivery that a turn starts on.
func TestOnlyADecidedDeliveryEndsAWait(t *testing.T) {
	t.Parallel()
	failed := errors.New("the record did not answer")
	gate := func(r queue.Result, settles bool) func(*Dispatcher) {
		return func(d *Dispatcher) {
			d.Meet = func(context.Context, string, []*events.Event, inbox.Conditions,
				inbox.Screening) (*sandbox.RoomClaim, queue.Result, bool) {
				return nil, r, settles
			}
		}
	}
	paused := func(parks error) func(*Dispatcher) {
		return func(d *Dispatcher) {
			d.Conditions = func(string) inbox.Conditions {
				return inbox.Conditions{Owned: true, TurnEngineReady: true, AdmitsTriggers: true, Paused: true}
			}
			d.Park = func(context.Context, string, []*events.Event) error { return parks }
		}
	}
	notOurs := func(d *Dispatcher) {
		d.Conditions = func(string) inbox.Conditions { return inbox.Conditions{} }
	}
	emailUnheard := func(d *Dispatcher) {
		d.StandingEmails = func(_ context.Context, _ string, evs []*events.Event) ([]*events.Event, besideAnswer) {
			return evs, besideAnswer{Key: sandbox.EmailKey, Unheard: true}
		}
	}
	waitsForMeet := queue.Aside(sandbox.UnreadMeetKey(uuid.New()), meetUnreadReason)
	for name, tc := range map[string]struct {
		gate    func(*Dispatcher)
		decided bool
	}{
		"a turn starts on it":               {gate(queue.Result{}, false), true},
		"it is done with":                   {gate(queue.Ack(), true), true},
		"it waits for a run":                {gate(queue.Aside("chat:C1", "a run works it"), true), true},
		"it is parked":                      {paused(nil), true},
		"it waits for the runs to be read":  {gate(queue.Aside(sandbox.UnreadKey, unreadReason), true), false},
		"it waits for its meet to be read":  {gate(waitsForMeet, true), false},
		"it is deferred":                    {gate(queue.Defer(queue.DeferExecutorHolds, "not now"), true), false},
		"a record it needs did not answer":  {gate(queue.NakNode(failed), true), false},
		"it failed":                         {gate(queue.Nak(failed), true), false},
		"it could not be parked":            {paused(failed), false},
		"this node may not work it for now": {notOurs, false},
		"an email has no room to wait in":   {emailUnheard, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			told := 0
			d := &Dispatcher{RunsRead: func(context.Context, string) { told++ }}
			tc.gate(d)
			ev := events.New(types.MeetMessage{MeetID: uuid.New(), Seq: 2, From: "cto", Text: "hi", AsksAnswer: true},
				events.NewTrace())
			_, outcome, _ := d.decide(t.Context(), "swe", []*events.Event{ev}, &holding{events: []*events.Event{ev}})
			if (told == 1) != tc.decided || told > 1 {
				t.Errorf("answered %v, the wait was ended %d times; want it ended: %v", outcome, told, tc.decided)
			}
		})
	}
}

// THE LEDGER SILENT FOR THE DISPATCHER ALONE keeps no new message waiting: what decides that
// it is no work of the seat's run answered, so it runs at once.
//
// Mutation: have mail wait whenever the ledger names nothing worked.
func TestALedgerSilentForTheDispatcherAloneHoldsNothingUp(t *testing.T) {
	t.Parallel()
	u := newSilentStoreRig(t, unreadQueues["memory"](t))
	u.silent(partDispatcher)
	u.subscribe(t)
	sent := u.send(t, "chat:C2", "what is the build status", 7)
	waitFor(t, "the message to run", func() bool { return slices.Contains(u.turns(), sent) })
	if u.seat.AwaitsRuns(t.Context(), "swe") {
		t.Error("the seat's mail waits though its runs were read")
	}
}

// A DELIVERY THAT STILL ARRIVES DURING THE WAIT JOINS IT, and asks the silent store nothing: each
// question of its own would hold it for as long as the store takes not to answer.
//
// Mutation: have every delivery ask for itself.
func TestADeliveryDuringASilentWaitAsksNothing(t *testing.T) {
	t.Parallel()
	u := newSilentStoreRig(t, unreadQueues["memory"](t))
	u.silent(partRuns)
	arrives := func(seq uint64) {
		t.Helper()
		ev := messageIn("ceo", "chat:C2", "what is the build status", seq, true)
		if at, err := u.e.beside(t.Context(), "swe", []*events.Event{ev}); err != nil || at.Key != sandbox.UnreadKey {
			t.Fatalf("a delivery beside runs nobody can list was answered %+v, %v; want it to wait for them", at, err)
		}
	}
	before := u.asked.Load()
	arrives(9)
	first := u.asked.Load()
	if first == before {
		t.Fatal("the premise: the first delivery did not ask for the seat's runs")
	}
	arrives(10)
	if again := u.asked.Load() - first; again != 0 {
		t.Errorf("a delivery during the wait asked for the seat's runs %d times, want none", again)
	}
}

// PAST WHAT THE INBOX KEEPS ASIDE THE WAIT COSTS NO DELIVERY EITHER, whichever of the reads is
// silent and for an hour: each look hands the message back, and it finds its place again. Once
// the store answers it runs, once, and the one behind it, which the full inbox had not taken.
//
// Mutation: defer one past the bound, and it is given up within minutes.
func TestAFullListCostsASilentWaitNoDelivery(t *testing.T) {
	t.Parallel()
	for backend, open := range unreadQueues {
		for _, part := range unreadParts {
			t.Run(backend+"/"+part, func(t *testing.T) {
				t.Parallel()
				u := newSilentStoreRig(t, open(t))
				u.subscribe(t)
				for i := range queue.MaxAside {
					u.send(t, "chat:C1", fmt.Sprintf("more of run-1's conversation %d", i), uint64(10+i))
				}
				waitFor(t, "run-1's mail to wait aside", func() bool { return u.keptAside() == queue.MaxAside })
				u.silent(part)
				stranger := u.send(t, "chat:C2", "what is the build status", 100)
				behind := u.send(t, "chat:C2", "of main, I mean", 101)
				waitFor(t, "the message to wait", func() bool { return u.seat.AwaitsRuns(t.Context(), "swe") })
				for silence := time.Duration(0); silence < time.Hour; {
					u.renewed(t)
					silence += u.looks.fire(t)
				}
				if got := u.givenUp(t); got != 0 {
					t.Fatalf("%d messages were given up in an hour in which %s was silent", got, part)
				}
				if got := u.turns(); len(got) != 0 {
					t.Fatalf("turns ran on %v while nothing said what the seat's run works on", got)
				}
				waitFor(t, "the message to wait again", func() bool { return u.seat.AwaitsRuns(t.Context(), "swe") })
				u.silent()
				u.renewed(t)
				u.looks.fire(t)
				waitFor(t, "both messages to run", func() bool { return len(u.turns()) >= 2 })
				if got := u.turns(); !slices.Equal(got, []string{stranger, behind}) {
					t.Errorf("turns ran on %v, want %s and then %s, once each", got, stranger, behind)
				}
				u.mu.Lock()
				defer u.mu.Unlock()
				if u.spent != 0 {
					t.Errorf("a message had spent %d deliveries, want none", u.spent)
				}
			})
		}
	}
}

// THE NOTICE OF AN END A RUN MADE waits like other mail while the runs it is offered to cannot
// be read, or one parked in a meet cannot be carried on: it is acknowledged as soon as they were
// offered it, so none would hear of it after.
//
// Mutation: take no notice of the wait there, and the end is acknowledged untold.
func TestAnEndNobodyCouldBeToldOfWaits(t *testing.T) {
	t.Parallel()
	end := events.New(types.ExternalNotification{NotificationSource: worklet.Source,
		Metadata: map[string]string{worklet.MetaEndedIn: "run-2",
			worklet.MetaSeatEnd: string(worklet.SeatEndTold)}}, events.TraceContext{})
	for _, key := range []string{sandbox.UnreadKey, sandbox.UnreadMeetKey(uuid.New())} {
		d := &Dispatcher{Ledgered: inbox.Ledgered, Now: time.Now,
			StaleWakes: func(_ context.Context, _ string, evs []*events.Event) (left, ends []*events.Event) {
				return evs, evs
			},
			Beside: func(context.Context, string, []*events.Event) (besideAnswer, error) {
				return besideAnswer{Key: key, Again: true}, nil
			},
			Turn: func(context.Context, Request) (turn.Result, error) {
				t.Error("a turn ran on the notice of an end")
				return turn.Result{}, nil
			}}
		if got := d.Dispatch(t.Context(), "swe", []*events.Event{end}); got.Outcome != queue.OutcomeAside ||
			got.Key != key {
			t.Errorf("the notice was answered %+v, want it waiting under %s", got, key)
		}
	}
}

// A MESSAGE WHOSE RUN COULD NOT BE TOLD TO HURRY FOR IT waits for the store too, and is
// deferred only where nothing would hand it back.
//
// Mutation: defer where the record took no hurry.
func TestASilentRecordHasTheMessageWait(t *testing.T) {
	t.Parallel()
	evs := []*events.Event{personsMessage("chat:C1")}
	for name, tc := range map[string]struct {
		awaits func(context.Context, string, error) bool
		want   queue.Outcome
	}{
		"handed back once the store answers": {want: queue.OutcomeAside,
			awaits: func(context.Context, string, error) bool { return true }},
		"nothing would hand it back": {want: queue.OutcomeDefer,
			awaits: func(context.Context, string, error) bool { return false }},
		"no coordinator": {want: queue.OutcomeDefer},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := &Dispatcher{AwaitRuns: tc.awaits,
				SetAside: func(_ context.Context, _ string, at besideAnswer, _ []*events.Event) error {
					if at.Finishing != "" {
						return errStoreDown
					}
					return nil
				}}
			got := d.waitAside(t.Context(), "swe", evs, besideAnswer{Key: "chat:C1", Run: "run-1", Finishing: "job-1"}, "")
			if got.Outcome != tc.want || tc.want == queue.OutcomeAside && got.Key != sandbox.UnreadKey {
				t.Errorf("the message was answered %+v, want %v", got, tc.want)
			}
		})
	}
}
