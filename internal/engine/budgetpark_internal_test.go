package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// The budget park, end to end over the in-memory queue: a seat whose capped
// window is refusing is not handed work it cannot run, and its mail comes back
// when the window turns over or a revision raises the ceiling.

// parkedAt is the instant the park cases run at: 23:00 in Berlin on a
// Wednesday, an hour before the company's day turns over.
var parkedAt = time.Date(2026, time.September, 23, 21, 0, 0, 0, time.UTC)

// berlinMidnight is when the Berlin day of parkedAt ends.
var berlinMidnight = time.Date(2026, time.September, 23, 22, 0, 0, 0, time.UTC)

// fakeAlarms is the park's alarm, fired by the test rather than by time.
type fakeAlarms struct {
	mu    sync.Mutex
	armed []*fakeAlarm
}

// fakeAlarm is one armed alarm. A FIRED ALARM IS SPENT, as a timer that
// fired is: live() stops counting it, so an alarm the code under test fails
// to arm again after one fires is seen missing rather than counted twice.
type fakeAlarm struct {
	mu      *sync.Mutex
	wait    time.Duration
	fn      func()
	stopped bool
}

// fire runs the alarm, spent first, as a timer's goroutine runs after the
// timer has fired.
func (a *fakeAlarm) fire() {
	a.mu.Lock()
	a.stopped = true
	a.mu.Unlock()
	a.fn()
}

func (a *fakeAlarm) Stop() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	was := !a.stopped
	a.stopped = true
	return was
}

func (f *fakeAlarms) after(d time.Duration, fn func()) alarm {
	f.mu.Lock()
	defer f.mu.Unlock()
	a := &fakeAlarm{mu: &f.mu, wait: d, fn: fn}
	f.armed = append(f.armed, a)
	return a
}

// live is every alarm armed and not stopped.
func (f *fakeAlarms) live() []*fakeAlarm {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*fakeAlarm
	for _, a := range f.armed {
		if !a.stopped {
			out = append(out, a)
		}
	}
	return out
}

// parkQueue is a queue that also says what stops a seat's inbox, as every
// backend does.
type parkQueue interface {
	queue.EventQueue
	Quiescing(topic, group string) bool
	PauseHolds(topic, group string) []string
}

// parkRig is an engine over a queue, the in-memory one but where a case opens
// another, and the in-memory fleet, a dispatcher wired with the budget stage, and
// a turn that records that it ran.
type parkRig struct {
	e      *Engine
	q      parkQueue
	fleet  *coordmem.Fleet
	alarms *fakeAlarms

	mu  sync.Mutex
	now time.Time
	ran int
	// handed counts deliveries the dispatcher was handed.
	handed int
	// worked is every trigger a turn was run on, in the order the turns
	// ran, and left the deliveries each had left as its turn ran.
	worked []uuid.UUID
	left   []int
	// current is the request of the turn the rig's dispatcher runs now, or
	// ran last, which a turn the case plays launches for ([parkRig.turning]).
	current Request
	turnFn  func() (turn.Result, error)
	// mailbox is the Lead's inbox handler, which [parkRig.retake] attaches
	// again.
	mailbox queue.BatchHandler
}

// turning is the request of the turn the rig's dispatcher is running.
func (r *parkRig) turning() Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.current
}

func (r *parkRig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

// stopped reports whether a deferral has stopped the Lead's inbox.
func (r *parkRig) stopped() bool {
	return r.q.Quiescing(topics.AgentInbox(seatOf("lead")), topics.AgentInboxGroup(seatOf("lead")))
}

func (r *parkRig) runs() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ran
}

// leadDoc is the park cases' company: one Lead whose day is capped at %d, and
// %f the executor's floor (turn_engine.executor_min_budget_tokens) — 0 for the
// cases about a FULL window, so "room" means a token of it.
const leadDoc = `
name: Acme
timezone: Europe/Berlin
turn_engine:
  executor_min_budget_tokens: %f
roles:
  - name: Lead
    handle: lead
    token_budget:
      day: %d
`

// leadCompany is leadDoc with the day's ceiling and the executor's floor.
func leadCompany(t *testing.T, dayCeiling, floor string) *Company {
	t.Helper()
	return companyFor(t, strings.NewReplacer("%d", dayCeiling, "%f", floor).Replace(leadDoc))
}

func newParkRig(t *testing.T, dayCeiling string) *parkRig {
	t.Helper()
	return newFlooredParkRig(t, dayCeiling, "0")
}

// newFlooredParkRig is [newParkRig] under an executor floor.
func newFlooredParkRig(t *testing.T, dayCeiling, floor string) *parkRig {
	t.Helper()
	return newParkRigOver(t, memory.New(), dayCeiling, floor)
}

// newParkRigOver is [newFlooredParkRig] over q, which it starts and stops.
func newParkRigOver(t *testing.T, q parkQueue, dayCeiling, floor string) *parkRig {
	t.Helper()
	if err := q.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.Background()) })
	r := &parkRig{q: q, fleet: coordmem.NewFleet(), alarms: &fakeAlarms{}, now: parkedAt}
	r.e = &Engine{backends: &Backends{Queue: q, Fleet: r.fleet}}
	r.e.epoch.current.Store(leadCompany(t, dayCeiling, floor))
	// THE ENGINE'S CLOCK, which the park's question, its alarm and the
	// meter the question is asked through all read.
	r.e.clock = r.clock
	r.e.budgetParks.after = r.alarms.after
	r.e.providerParks.after = r.alarms.after

	d := &Dispatcher{
		Budget:     r.e.budgetPark,
		Provider:   r.e.providerPark,
		FleetEmpty: r.e.fleetEmptyPark,
		// AND WHAT A DELIVERY THE SEAT IS DONE WITH LEAVES OF ITS WAIT, as a
		// node's dispatcher is wired ([Engine.buildDispatcher]).
		Gone: r.e.budgetDeliveryGone,
		Turn: func(ctx context.Context, req Request) (turn.Result, error) {
			r.mu.Lock()
			r.ran++
			r.current = req
			for _, ev := range req.Events {
				r.worked = append(r.worked, ev.ID)
				left, _ := queue.DeliveriesLeftFor(ctx, ev.ID)
				r.left = append(r.left, left)
			}
			fn := r.turnFn
			r.mu.Unlock()
			if fn != nil {
				return fn()
			}
			return turn.Result{}, nil
		},
	}
	r.mailbox = func(ctx context.Context, evs []*events.Event) queue.Result {
		r.mu.Lock()
		r.handed++
		r.mu.Unlock()
		return d.Dispatch(ctx, "lead", evs)
	}
	r.retake(t)
	return r
}

// retake takes the Lead's seat on this rig's node, as a node's acquisition
// does: the attachment of its inbox recorded, then the inbox attached.
func (r *parkRig) retake(t *testing.T) {
	t.Helper()
	inbox, group := topics.AgentInbox(seatOf("lead")), topics.AgentInboxGroup(seatOf("lead"))
	takeInbox(t, r.e, r.q, seatOf("lead"))
	if err := r.q.SubscribeBatch(t.Context(), inbox, group, r.mailbox,
		func(ev *events.Event) string { return ev.ID.String() },
		queue.DefaultBatchOptions()); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
}

// release lets the Lead's seat go as a node's release does, in its order: the
// inbox detached, which drops every hold on it and ends its attachment, then
// the engine told (the attachment forgotten and the seat's budget park with it).
func (r *parkRig) release(t *testing.T) {
	t.Helper()
	if _, err := r.q.Detach(t.Context(), topics.AgentInbox(seatOf("lead")),
		topics.AgentInboxGroup(seatOf("lead"))); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	r.e.detachInbox(seatOf("lead"))
	r.e.forgetBudgetPark(seatOf("lead"))
}

// spend puts tokens on the Lead's counters in the windows of the rig's clock.
func (r *parkRig) spend(t *testing.T, tokens int) {
	t.Helper()
	r.spendIn(t.Context(), t, tokens)
}

// spendIn is [parkRig.spend] under ctx, for a caller that holds a context of
// its own: a turn's frame the rig plays charges under the frame's context.
func (r *parkRig) spendIn(ctx context.Context, t *testing.T, tokens int) {
	t.Helper()
	c := r.e.Company()
	id, ok := c.Org.AgentIDFor(c.Org.AgentSeatByHandle("lead"))
	if !ok {
		t.Fatal("the Lead has no agent id")
	}
	berlin := c.Config.Location()
	if _, err := r.fleet.PostCharge(ctx, coord.AgentScope(id.String()), tokens,
		windowsAt(r.clock(), berlin)); err != nil {
		t.Fatalf("PostCharge: %v", err)
	}
}

// leadDay is the Lead's day on its counter, in the windows of the rig's clock.
func (r *parkRig) leadDay(t *testing.T) coord.WindowUsage {
	t.Helper()
	c := r.e.Company()
	id, ok := c.Org.AgentIDFor(c.Org.AgentSeatByHandle("lead"))
	if !ok {
		t.Fatal("the Lead has no agent id")
	}
	u, err := r.fleet.Used(t.Context(), coord.AgentScope(id.String()),
		windowsAt(r.clock(), c.Config.Location()))
	if err != nil {
		t.Fatalf("Used: %v", err)
	}
	return u.In(period.Day)
}

// deliver publishes one trigger to the Lead's inbox, which the in-memory queue
// hands to the dispatcher before Publish returns.
func (r *parkRig) deliver(t *testing.T) {
	t.Helper()
	ev := &events.Event{ID: uuid.New(), Type: "task_assigned", Timestamp: r.clock()}
	if err := r.q.Publish(t.Context(), topics.AgentInbox(seatOf("lead")), ev); err != nil {
		t.Fatalf("Publish: %v", err)
	}
}

func (r *parkRig) holds() []string {
	return r.q.PauseHolds(topics.AgentInbox(seatOf("lead")), topics.AgentInboxGroup(seatOf("lead")))
}

// renew does what every successful renew of the seat host does
// ([node.Node.OnAdmission]): it resumes the attachment a deferral quiesced.
func (r *parkRig) renew(t *testing.T) {
	t.Helper()
	if _, err := r.q.Unquiesce(t.Context(), topics.AgentInbox(seatOf("lead")), topics.AgentInboxGroup(seatOf("lead"))); err != nil {
		t.Fatalf("Unquiesce: %v", err)
	}
}

// A SEAT WHOSE WINDOW IS SPENT IS PARKED UNTIL IT TURNS OVER, AND ITS MAIL IS
// DELIVERED THEN.
//
// Before the park, the delivery ran a turn that was refused on its first
// charge and NAKed, and every redelivery was refused the same way until the
// broker dead-lettered it: a seat that ran out at ten in the morning lost its
// mail for the rest of the day.
func TestASpentSeatIsParkedUntilItsWindowTurnsOver(t *testing.T) {
	t.Parallel()
	r := newParkRig(t, "100")
	r.spend(t, 100)

	r.deliver(t)
	if got := r.runs(); got != 0 {
		t.Fatalf("a seat with its day spent ran %d turns; it cannot run a round", got)
	}
	if !slices.Contains(r.holds(), pauseReasonBudget) {
		t.Fatalf("holds = %v, want the budget hold on the Lead's inbox", r.holds())
	}
	if !r.stopped() {
		t.Error("the park did not stop the inbox: its delivery was not deferred")
	}
	alarms := r.alarms.live()
	if len(alarms) != 1 || alarms[0].wait != berlinMidnight.Sub(parkedAt) {
		t.Fatalf("alarms = %+v, want one set for Berlin's midnight, an hour away", alarms)
	}

	// The renew resumes the attachment; the hold keeps it from being handed
	// the mail again.
	r.renew(t)
	if got := r.runs(); got != 0 {
		t.Fatalf("the renew handed the parked seat its mail: %d turns ran", got)
	}

	// Midnight in Berlin: the day turns over, the alarm fires, and the
	// held delivery runs in a window with room.
	r.mu.Lock()
	r.now = berlinMidnight.Add(time.Second)
	r.mu.Unlock()
	alarms[0].fire()
	if got := r.runs(); got != 1 {
		t.Fatalf("after the window turned over %d turns ran, want the held one", got)
	}
	if h := r.holds(); slices.Contains(h, pauseReasonBudget) {
		t.Errorf("the budget hold outlived the window it waited on: %v", h)
	}
}

// A PARK SPENDS NOTHING OF THE MAIL ITS DRAIN HAD IN HAND, on both backends. The
// park holds the inbox AND defers its delivery, and the rest of the drain waits
// for the hold to lift: handed back instead, it would be dead-lettered by a park
// that meets it on its last delivery.
//
// Mutation: hand the rest back under a hold where the inbox is quiesced too, and
// each has one delivery fewer on JetStream.
func TestAParkSpendsNoDeliveryOfTheMailBehindIt(t *testing.T) {
	t.Parallel()
	const attempts = 5
	for name, open := range map[string]func(t *testing.T) parkQueue{
		"memory_twin": func(*testing.T) parkQueue {
			return memory.New(memory.WithMaxRedeliveries(attempts - 1))
		},
		"embedded_jetstream": func(t *testing.T) parkQueue {
			srv, err := jetstream.StartServer(t.Context(), jetstream.Config{
				StoreDir: brokertest.TempDir(t), StoreMaxBytes: brokertest.StoreMaxBytes,
				MaxDeliver: attempts, FetchWait: 25 * time.Millisecond,
			})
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
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newParkRigOver(t, open(t), "100", "0")
			r.spend(t, 100)
			// THREE CONVERSATIONS IN ONE DRAIN: published while no node has the
			// seat, and once the loop let go of has ended, whose last pull would
			// take one and spend a delivery of it.
			r.release(t)
			waitFor(t, "the released inbox's loop to end", func() bool { return len(loopsOf(r.q)) == 0 })
			for range 3 {
				r.deliver(t)
			}
			r.retake(t)
			waitFor(t, "the first delivery to park the seat", func() bool {
				return r.stopped() && slices.Contains(r.holds(), pauseReasonBudget) &&
					len(r.alarms.live()) == 1 &&
					!slices.ContainsFunc(loopsOf(r.q), func(l jetstream.Loop) bool { return !l.Parked })
			})
			r.renew(t)

			r.mu.Lock()
			r.now = berlinMidnight.Add(time.Second)
			handed := r.handed
			r.mu.Unlock()
			if handed != 1 {
				t.Fatalf("%d deliveries reached the dispatcher, want the one that parked the seat", handed)
			}
			r.alarms.live()[0].fire()
			waitFor(t, "every delivery to be worked", func() bool { return r.runs() == 3 })

			r.mu.Lock()
			defer r.mu.Unlock()
			left := slices.Sorted(slices.Values(r.left))
			if want := []int{attempts - 2, attempts - 1, attempts - 1}; !slices.Equal(left, want) {
				t.Errorf("the turns had %v deliveries left, want %v: the park spends its own "+
					"delivery and no other", left, want)
			}
		})
	}
}

// loopsOf is q's consume loops that have not ended, each parked once it has done
// with what it had in hand as its inbox was stopped. The in-memory queue has none:
// it has done as its handler returns.
func loopsOf(q parkQueue) []jetstream.Loop {
	if js, ok := q.(*jetstream.Queue); ok {
		return js.Loops()
	}
	return nil
}

// A PARK IS THE GATE'S REFUSAL, AND THE COUNTER RECORDS IT.
//
// The Lead's day was filled by a post-charge — a collected executor launch, a
// background pass — which refuses nothing and stamps nothing, so no turn ever
// had a charge refused there: every delivery was parked before one could run.
// Unrecorded, that window held every message its seat was sent while its
// refused_at, "last refused" on every screen and `crewlet budgets show` said
// nothing had ever been refused. The record spends nothing.
//
// Mutation: drop the park's record, and the day carries no stamp.
func TestAParkIsRecordedAsTheGatesRefusal(t *testing.T) {
	t.Parallel()
	r := newParkRig(t, "100")
	r.spend(t, 100)
	if day := r.leadDay(t); !day.RefusedAt.IsZero() {
		t.Fatalf("setup: the post-charge stamped the Lead's day at %v", day.RefusedAt)
	}

	from := time.Now()
	r.deliver(t)
	if r.runs() != 0 || !slices.Contains(r.holds(), pauseReasonBudget) {
		t.Fatalf("precondition: the seat is not parked (runs %d, holds %v)", r.runs(), r.holds())
	}
	day := r.leadDay(t)
	if day.RefusedAt.Before(from) || day.RefusedAt.After(time.Now()) {
		t.Fatalf("the Lead's day refused_at = %v, want the instant the park turned its "+
			"delivery away (in [%v, now])", day.RefusedAt, from)
	}
	if day.Used != 100 {
		t.Errorf("the Lead's day holds %d after the park, want the 100 spent and nothing more", day.Used)
	}
}

// A SEAT WITH ROOM LEAVES NO REFUSAL: its delivery runs, and nothing is
// recorded on its counter — a stamp there would tell every screen the gate is
// refusing a seat it let through.
func TestASeatWithRoomIsNotRecordedAsRefused(t *testing.T) {
	t.Parallel()
	r := newParkRig(t, "100")
	fleet, refusals := counted(r.fleet, nil)
	r.e.backends.Fleet = fleet
	r.spend(t, 99)
	r.deliver(t)
	if r.runs() != 1 {
		t.Fatalf("a seat with a token of room left ran %d turns", r.runs())
	}
	if got := refusals.refused(); len(got) != 0 {
		t.Errorf("refusals recorded = %v for a seat the park let through", got)
	}
}

// A REVISION THAT RAISES THE CEILING RELEASES THE PARK AT ONCE, without waiting
// for the window: the room it waited for exists now.
func TestARaisedCeilingReleasesTheParkAtOnce(t *testing.T) {
	t.Parallel()
	r := newParkRig(t, "100")
	r.spend(t, 100)
	r.deliver(t)
	if r.runs() != 0 || !slices.Contains(r.holds(), pauseReasonBudget) {
		t.Fatalf("precondition: the seat is not parked (runs %d, holds %v)", r.runs(), r.holds())
	}
	r.renew(t)

	// An unrelated revision — the same ceilings — leaves the park alone.
	same := leadCompany(t, "100", "0")
	r.e.epoch.current.Store(same)
	r.e.reconcileBudgetParks(t.Context(), same)
	if r.runs() != 0 {
		t.Fatal("a revision that changed no ceiling released the park")
	}

	raised := leadCompany(t, "1000", "0")
	r.e.epoch.current.Store(raised)
	r.e.reconcileBudgetParks(t.Context(), raised)
	if got := r.runs(); got != 1 {
		t.Fatalf("after the ceiling was raised %d turns ran, want the held one at once", got)
	}
	if len(r.alarms.live()) != 0 {
		t.Error("the released park left its alarm armed")
	}
}

// A SEAT WITH ROOM IS NOT PARKED, and a seat nothing caps is never asked about.
func TestASeatWithRoomRunsAndIsNotParked(t *testing.T) {
	t.Parallel()
	r := newParkRig(t, "100")
	r.spend(t, 99)
	r.deliver(t)
	if r.runs() != 1 || len(r.holds()) != 0 {
		t.Fatalf("a seat with a token of room left: runs %d, holds %v", r.runs(), r.holds())
	}
}

// A TURN REFUSED MID-FLIGHT PARKS THE SEAT rather than NAKing into the same
// refusal: the window had room when the delivery was claimed and none by the
// turn's round.
func TestATurnRefusedMidFlightParksTheSeat(t *testing.T) {
	t.Parallel()
	r := newParkRig(t, "100")
	r.mu.Lock()
	r.turnFn = func() (turn.Result, error) {
		// The round that did not fit: the counter stamps the window.
		r.spend(t, 100)
		return turn.Result{}, &toolloop.BudgetError{Scope: "agent", Used: 100, Limit: 100,
			Period: period.Day, Window: "2026-09-23", ResetsAt: time.Date(2026, 9, 24, 0, 0, 0, 0, time.UTC)}
	}
	r.mu.Unlock()
	r.deliver(t)
	if r.runs() != 1 || !slices.Contains(r.holds(), pauseReasonBudget) {
		t.Fatalf("a turn refused mid-flight: runs %d, holds %v; want the seat parked",
			r.runs(), r.holds())
	}
	// PARKED BY THE TURN'S OWN DISPOSITION, not by a NAK whose redelivery
	// the budget stage then parks: that path spends a second delivery of
	// the message on a refusal already known.
	r.mu.Lock()
	handed := r.handed
	r.mu.Unlock()
	if handed != 1 {
		t.Errorf("the delivery was handed over %d times, want once: the refused turn "+
			"was NAKed into a redelivery rather than parked", handed)
	}
}

// A SEAT WHOSE WINDOW LEAVES LESS THAN A LAUNCH NEEDS IS PARKED UNTIL IT TURNS
// OVER, exactly as a full one is — and a revision that lowers the floor
// releases it at once.
//
// Every turn launches its executor, and a launch below the floor is refused
// ([executorHeadroom]): a seat with room, but less than the floor, refused
// every delivery at its launch and took the redelivery into the same refusal
// until the broker dead-lettered it. The window has room, so the counter is
// stamped with nothing: no charge was refused.
//
// Mutation: drop the floor from the budget stage, and the starved seat runs.
func TestASeatBelowTheExecutorFloorIsParkedUntilItsWindowTurnsOver(t *testing.T) {
	t.Parallel()
	r := newFlooredParkRig(t, "100", "50")
	fleet, refusals := counted(r.fleet, nil)
	r.e.backends.Fleet = fleet
	r.spend(t, 60)

	r.deliver(t)
	if got := r.runs(); got != 0 || !slices.Contains(r.holds(), pauseReasonBudget) {
		t.Fatalf("a seat with 40 tokens left under a floor of 50: runs %d, holds %v; want it "+
			"parked", got, r.holds())
	}
	if got := refusals.refused(); len(got) != 0 {
		t.Errorf("refusals recorded = %v for a window with room: no charge was refused", got)
	}
	alarms := r.alarms.live()
	if len(alarms) != 1 || alarms[0].wait != berlinMidnight.Sub(parkedAt) {
		t.Fatalf("alarms = %+v, want one set for Berlin's midnight", alarms)
	}
	r.renew(t)

	// A revision that lowers the floor under what the window has left
	// releases the park at once.
	lowered := leadCompany(t, "100", "30")
	r.e.epoch.current.Store(lowered)
	r.e.reconcileBudgetParks(t.Context(), lowered)
	if got := r.runs(); got != 1 {
		t.Fatalf("after the floor was lowered %d turns ran, want the held one at once", got)
	}

	// And a starved seat parked again waits out its window as a full one does.
	r.spend(t, 20)
	r.renew(t)
	r.deliver(t)
	if got := r.runs(); got != 1 || !slices.Contains(r.holds(), pauseReasonBudget) {
		t.Fatalf("a seat with 20 tokens left under a floor of 30: runs %d, holds %v", got, r.holds())
	}
	alarms = r.alarms.live()
	if len(alarms) != 1 {
		t.Fatalf("alarms = %+v, want the second park's", alarms)
	}
	r.renew(t)
	r.mu.Lock()
	r.now = berlinMidnight.Add(time.Second)
	r.mu.Unlock()
	alarms[0].fire()
	if got := r.runs(); got != 2 {
		t.Fatalf("after the window turned over %d turns ran, want the held one", got)
	}
}

// A NODE'S DISPATCHER DROPS THE WAIT OF A DELIVERY THAT IS GONE, AND NO OTHER.
// What the seat's park recorded for a delivery whose launch was refused below
// its floor is read by that delivery's every try until the dispatcher says it
// will not come back ([Dispatcher.Gone]): then nothing reads it again, and
// kept it would grow the seat's record for as long as the node holds the seat.
// Dropped for that delivery alone: the seat's other parked delivery keeps the
// window its next try is owed.
//
// Mutation: leave the node's dispatcher without the drop, drop nothing, or
// drop the seat's every wait with one delivery's, and the case goes red.
func TestANodesDispatcherDropsTheWaitOfADeliveryThatIsGoneAndNoOther(t *testing.T) {
	t.Parallel()
	r := newParkRig(t, "100")
	// THE NODE'S OWN WIRING, every hook the case does not hand it the
	// engine's, as a node's is built.
	d := r.e.buildDispatcher(Options{Dispatch: &Dispatcher{}}, r.e.backends)
	seat := seatOf("lead")
	day := sandbox.BudgetWindow{Period: period.Day, Label: "2026-09-22"}
	gone := []*events.Event{{ID: uuid.New(), Type: "task_assigned"}, {ID: uuid.New(), Type: "task_assigned"}}
	parked := []*events.Event{{ID: uuid.New(), Type: "task_assigned"}}
	r.e.floorWaits.parked(seat, deliveryOf(gone), day)
	r.e.floorWaits.parked(seat, deliveryOf(parked), day)
	if d.Gone == nil {
		t.Fatal("a node's dispatcher drops nothing of a delivery that is gone")
	}
	d.Gone(t.Context(), "lead", gone)
	if left := r.e.floorWaits.waited(seat, deliveryOf(gone)); len(left) != 0 {
		t.Errorf("the seat keeps the wait %+v of a delivery that is gone", left)
	}
	if kept := r.e.floorWaits.waited(seat, deliveryOf(parked)); len(kept) != 1 || kept[0] != day {
		t.Errorf("the seat's other parked delivery keeps %+v, want the window %+v its next try is owed", kept, day)
	}
}

// A LAUNCH REFUSED BELOW THE FLOOR MID-FLIGHT PARKS THE SEAT too: the window
// had room for a launch when the delivery was claimed, and the turn's own
// context took it under the floor before the launch.
func TestALaunchRefusedBelowTheFloorParksTheSeat(t *testing.T) {
	t.Parallel()
	r := newFlooredParkRig(t, "100", "50")
	r.mu.Lock()
	r.turnFn = func() (turn.Result, error) {
		r.spend(t, 60)
		return turn.Result{}, executorHeadroom(t.Context(), staticRemaining{left: 40}, launchFloor{static: 50})
	}
	r.mu.Unlock()
	r.deliver(t)
	if r.runs() != 1 || !slices.Contains(r.holds(), pauseReasonBudget) {
		t.Fatalf("a launch refused below the floor: runs %d, holds %v; want the seat parked",
			r.runs(), r.holds())
	}
	r.mu.Lock()
	handed := r.handed
	r.mu.Unlock()
	if handed != 1 {
		t.Errorf("the delivery was handed over %d times, want once: the refused launch was "+
			"NAKed into a redelivery rather than parked", handed)
	}
}

// A FIRST LAUNCH HELD BELOW ITS CONTINUED FLOOR PARKS THE SEAT ON THAT FLOOR. A
// turn's first launch that continues its conversation's session needs that
// session's context beside its brief, more than the static floor; refused
// between the two, the delivery is parked — never NAKed into the same refusal —
// on the floor the launch was refused below, where a window with room for the
// static floor alone is not a window with room.
//
// Mutation: park on the static floor, and a check goes red.
func TestAFirstLaunchHeldBelowItsContinuedFloorParksTheSeatOnThatFloor(t *testing.T) {
	t.Parallel()
	r := newFlooredParkRig(t, "100", "30")
	r.mu.Lock()
	r.turnFn = func() (turn.Result, error) {
		// FIFTY LEFT: room for the static floor of thirty, and none for a
		// launch whose session's last request carried fifty beside a brief
		// of ten.
		r.spend(t, 50)
		return turn.Result{}, executorHeadroom(t.Context(), staticRemaining{left: 50},
			launchFloor{static: 30}.continuing(50, 10))
	}
	r.mu.Unlock()
	r.deliver(t)
	r.mu.Lock()
	handed := r.handed
	r.mu.Unlock()
	if r.runs() != 1 || handed != 1 || !slices.Contains(r.holds(), pauseReasonBudget) {
		t.Fatalf("a first launch refused below its continued floor: runs %d, handed %d, holds %v; want the "+
			"seat parked", r.runs(), handed, r.holds())
	}
}

// THE REFUSING WINDOW IS THE ONE THAT ENDS LAST, across both scopes, and a
// spent window counts whether or not the gate has stamped it yet.
func TestTheParkWaitsOutTheWindowThatEndsLast(t *testing.T) {
	t.Parallel()
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	windows := windowsAt(parkedAt, berlin)
	u := func(scope string, used map[period.Period]int) coord.Usage {
		out := coord.Unspent(scope, windows)
		for i, p := range period.Periods {
			out.Windows[i].Used = used[p]
		}
		return out
	}
	for _, tc := range []struct {
		name      string
		org, seat coord.Caps
		used      map[string]coord.Usage
		want      period.Period
		refusing  bool
	}{
		{"the org's day and the seat's month: the month",
			coord.Caps{period.Day: 10}, coord.Caps{period.Month: 50},
			map[string]coord.Usage{
				coord.OrgScope: u(coord.OrgScope, map[period.Period]int{period.Day: 10}),
				"agent:x":      u("agent:x", map[period.Period]int{period.Month: 50}),
			}, period.Month, true},
		{"the org's week over the seat's day",
			coord.Caps{period.Week: 10}, coord.Caps{period.Day: 5},
			map[string]coord.Usage{
				coord.OrgScope: u(coord.OrgScope, map[period.Period]int{period.Week: 10}),
				"agent:x":      u("agent:x", map[period.Period]int{period.Day: 5}),
			}, period.Week, true},
		{"room everywhere",
			coord.Caps{period.Day: 10}, coord.Caps{period.Day: 5},
			map[string]coord.Usage{
				coord.OrgScope: u(coord.OrgScope, map[period.Period]int{period.Day: 9}),
				"agent:x":      u("agent:x", map[period.Period]int{period.Day: 4}),
			}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := &meter{
				budgets: usageReader(tc.used), agentScope: "agent:x",
				basis: budgetBasis{org: tc.org, seat: tc.seat, zone: berlin},
				clock: fleetOn(func() time.Time { return parkedAt }),
			}
			got, refusing, err := m.refusing(t.Context())
			if err != nil {
				t.Fatalf("refusing: %v", err)
			}
			if refusing != tc.refusing || got.Window.Period != tc.want {
				t.Fatalf("refusing = (%+v, %v), want the %q window", got, refusing, tc.want)
			}
		})
	}

	// A STAMP BELOW THE CEILING IS A CEILING RAISED SINCE, and parks nothing.
	// The gate counts the round it refuses, so the window it refused in read
	// past the old ceiling; under one raised since, it has room again, and the
	// stamp stays until an admitted charge clears it. A park taken on the
	// stamp would hold the seat back from the only charge that could.
	stamped := u(coord.OrgScope, map[period.Period]int{period.Day: 60})
	stamped.Windows[0].RefusedAt = parkedAt.Add(-time.Minute)
	m := &meter{
		budgets:    usageReader{coord.OrgScope: stamped},
		agentScope: "agent:x", basis: budgetBasis{org: coord.Caps{period.Day: 100}, zone: berlin},
		clock: fleetOn(func() time.Time { return parkedAt }),
	}
	if got, refusing, err := m.refusing(t.Context()); err != nil || refusing {
		t.Fatalf("a stamped day with room = (%+v, %v, %v), want it not refusing", got, refusing, err)
	}
}

// A SEAT PARKED ON A REFUSED ROUND RUNS ONCE ITS CEILING IS RAISED.
//
// The ordinary way a seat is parked: its turn's round is refused, which stamps
// the window and counts the round past the ceiling. Raising the ceiling is the
// documented way out before the window turns over, and the release asks the
// counters again under the new ceiling. While the park read the stamp as
// "refusing", that second ask parked the seat again on the stamp alone — and a
// stamp is cleared only by an admitted charge, which a parked seat can never
// make — so the raise released nothing until midnight.
func TestARaisedCeilingReleasesASeatParkedOnARefusedRound(t *testing.T) {
	t.Parallel()
	r := newParkRig(t, "100")
	m := r.e.meterFor(r.e.Company(), "lead")
	if m == nil {
		t.Fatal("the Lead has no meter")
	}
	m.clock = fleetOn(r.clock)
	r.mu.Lock()
	r.turnFn = func() (turn.Result, error) {
		r.mu.Lock()
		r.turnFn = nil
		r.mu.Unlock()
		// The round that did not fit, through the real meter: refused,
		// stamped and counted.
		got, err := m.Spend(t.Context(), 150)
		if err != nil || got.OK {
			t.Errorf("the round = (%+v, %v), want it refused", got, err)
		}
		return turn.Result{}, &toolloop.BudgetError{Scope: got.Scope, Used: got.Used, Limit: got.Limit}
	}
	r.mu.Unlock()
	r.deliver(t)
	if r.runs() != 1 || !slices.Contains(r.holds(), pauseReasonBudget) {
		t.Fatalf("precondition: the refused turn did not park the seat (runs %d, holds %v)",
			r.runs(), r.holds())
	}
	r.renew(t)

	raised := leadCompany(t, "1000", "0")
	r.e.epoch.current.Store(raised)
	r.e.reconcileBudgetParks(t.Context(), raised)
	if got := r.runs(); got != 2 {
		t.Fatalf("after the ceiling was raised %d turns ran, want the held delivery run at "+
			"once (holds %v): the park held the seat on the refusal stamp", got, r.holds())
	}
	if slices.Contains(r.holds(), pauseReasonBudget) {
		t.Errorf("the budget hold outlived the raise: %v", r.holds())
	}
}

// AN UNREADABLE COUNTER DOES NOT PARK. The turn's own meter is the gate and
// fails closed, so a store blip must not hold a seat's mail.
func TestAnUnreadableCounterDoesNotPark(t *testing.T) {
	t.Parallel()
	r := newParkRig(t, "100")
	r.e.backends.Fleet = unreachableFleet{fleetBase: r.fleet}
	r.deliver(t)
	if r.runs() != 1 || len(r.holds()) != 0 {
		t.Fatalf("an unreadable counter: runs %d, holds %v; want the turn run unparked",
			r.runs(), r.holds())
	}
}

// usageReader answers Used from a fixed table.
type usageReader map[string]coord.Usage

func (u usageReader) Used(_ context.Context, scope string, w coord.Windows) (coord.Usage, error) {
	if got, ok := u[scope]; ok {
		return got, nil
	}
	return coord.Unspent(scope, w), nil
}

func (usageReader) Charge(context.Context, coord.ChargeRequest) (coord.Spend, error) {
	return coord.Spend{}, errors.New("not used by these cases")
}

func (usageReader) PostCharge(context.Context, string, int, coord.Windows) (coord.Spend, error) {
	return coord.Spend{}, errors.New("not used by these cases")
}

func (usageReader) Refuse(context.Context, string, coord.Caps, coord.Windows) (coord.Usage, error) {
	return coord.Usage{}, errors.New("not used by these cases")
}

// unreachableFleet is a fleet whose counters cannot be read. Embedded through
// an alias, because coord.Fleet has a method named Fleet that a field of that
// name would shadow.
type unreachableFleet struct{ fleetBase }

type fleetBase = coord.Fleet

func (unreachableFleet) Used(context.Context, string, coord.Windows) (coord.Usage, error) {
	return coord.Usage{}, errors.New("the coordination store is unreachable")
}

// A RELEASED SEAT TAKES ITS ALARM AND ITS HOLD WITH IT, and a stopping node
// disarms every alarm: an alarm left armed would fire into a seat a peer now
// serves, or into a queue client that has closed. A park asked between the
// release's detach and its forget (a turn refused mid-flight) names the ended
// attachment, and the queue refuses it, so its hold never keeps the seat deaf
// on this node once it comes back (the package doc's "A seat parked until an
// instant").
//
// Mutation: take a park's hold for the inbox's current attachment rather than
// the one the seat held, and the park asked between the detach and the forget
// holds the inbox the seat comes back to.
func TestAParkEndsWithItsSeatAndWithTheNode(t *testing.T) {
	t.Parallel()
	r := newParkRig(t, "100")
	r.spend(t, 100)
	r.deliver(t)
	if len(r.alarms.live()) != 1 || !slices.Contains(r.holds(), pauseReasonBudget) {
		t.Fatalf("precondition: %d alarms armed and holds %v, want the park's alarm and hold",
			len(r.alarms.live()), r.holds())
	}
	// THE RELEASE'S DETACH, and a park asked before the release tells the
	// engine: a turn refused mid-flight parks once the turn has run.
	if _, err := r.q.Detach(t.Context(), topics.AgentInbox(seatOf("lead")),
		topics.AgentInboxGroup(seatOf("lead"))); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	if _, parked, err := r.e.budgetPark(t.Context(), "lead", nil, nil); !errors.Is(err, queue.ErrAttachmentGone) || parked {
		t.Fatalf("a park asked once the release detached the inbox = %v, %v; want it refused", parked, err)
	}
	r.e.detachInbox(seatOf("lead"))
	r.e.forgetBudgetPark(seatOf("lead"))
	if n := len(r.alarms.live()); n != 0 {
		t.Fatalf("a released seat left %d alarms armed", n)
	}
	if holds := r.holds(); slices.Contains(holds, pauseReasonBudget) {
		t.Fatalf("a released seat's inbox is still held %v: a park asked after its detach left its hold", holds)
	}

	// The seat comes back to this node, and the attachment is live again.
	// The mail it kept is handed over and parks again, on the counters it
	// finds.
	r.retake(t)
	if len(r.alarms.live()) != 1 || r.runs() != 0 {
		t.Fatalf("precondition: %d alarms armed and %d turns run after parking again",
			len(r.alarms.live()), r.runs())
	}
	r.e.stopBudgetParks()
	if n := len(r.alarms.live()); n != 0 {
		t.Fatalf("a stopping node left %d alarms armed", n)
	}
}

// A PARKED SEAT WAKES NO EARLIER THAN ITS WINDOW ENDS ON THE FLEET'S TIME: on a
// node whose clock runs 10 s ahead, measured within a second, the alarm is
// armed for the window's end at the fleet's earliest edge, 11 s past the hour
// its own clock reads, so no peer still cuts the old day when the mail runs.
// Mutation: the wait measured on the engine's own clock.
func TestAParkedSeatWakesNoEarlierThanItsWindowEndsOnFleetTime(t *testing.T) {
	t.Parallel()
	r := newParkRig(t, "100")
	r.e.fleetTime = newFleetClock()
	r.e.fleetTime.reading.Store(&clockReading{fleet: &fleetMeasure{offset: 10 * time.Second, within: time.Second}})
	r.spend(t, 100)
	r.deliver(t)
	want := time.Hour + 11*time.Second // parkedAt is an hour before berlinMidnight
	if alarms := r.alarms.live(); len(alarms) != 1 || alarms[0].wait != want {
		t.Fatalf("alarms = %+v, want one set %v out: Berlin's midnight on the fleet's earliest edge",
			alarms, want)
	}
}
