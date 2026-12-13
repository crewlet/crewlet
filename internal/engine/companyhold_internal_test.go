package engine

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// holdingEngine is an engine with a queue, the fleet store given and its watch
// of the company's hold running, its first answer read.
func holdingEngine(t *testing.T, fleet *coordmem.Fleet) (*Engine, *memory.Queue) {
	t.Helper()
	e, q := engineOn(t)
	e.backends.Fleet = fleet
	budget, endBudget := primeBudget()
	defer endBudget()
	e.awaitCompanyHold(t.Context(), e.startCompanyHold(t.Context()), budget)
	t.Cleanup(e.stopCompanyHold)
	// No person paused anything: this engine runs no pause watch.
	e.pauses.mu.Lock()
	e.pauses.known = true
	e.pauses.mu.Unlock()
	if _, known := e.companyHeld(); !known {
		t.Fatal("the hold's watch gave no first answer within its budget on a healthy store")
	}
	return e, q.(*memory.Queue)
}

// setHold writes the company's hold on the limits record as whatever runs the
// engine does, nil lifting it, keeping every other limit.
func setHold(t *testing.T, fleet *coordmem.Fleet, hold *coord.OperatorHold) {
	t.Helper()
	l, _, err := fleet.OperatorLimits(t.Context())
	if err != nil {
		t.Fatalf("OperatorLimits: %v", err)
	}
	l.Hold, l.SetAt = hold, time.Now()
	if _, ok, err := fleet.SetOperatorLimits(t.Context(), l); err != nil || !ok {
		t.Fatalf("SetOperatorLimits = (%v, %v)", ok, err)
	}
}

func billingHold() *coord.OperatorHold {
	return &coord.OperatorHold{Reason: coord.NoticeBilling, Since: time.Now()}
}

// companyHoldHeld reports whether the hold's own key is on seat's inbox.
func companyHoldHeld(q *memory.Queue, handle string) bool {
	seat := seatOf(handle)
	return slices.Contains(q.PauseHolds(topics.AgentInbox(seat), topics.AgentInboxGroup(seat)),
		companyHoldSpec.hold)
}

// attachHeldSeat runs a seat's inbox through a dispatcher reading this
// engine's copy of the hold, as [Engine.conditionsFor] does, recording each
// turn it starts; run, where set, is the turn itself.
func attachHeldSeat(t *testing.T, e *Engine, q *memory.Queue, handle string,
	run func(ctx context.Context) error) *seatTurns {
	t.Helper()
	turns := &seatTurns{}
	d := &Dispatcher{
		Conditions: func(string) inbox.Conditions {
			hold, known := e.companyHeld()
			return inbox.Conditions{Owned: true, TurnEngineReady: true, AdmitsTriggers: true,
				Held: hold != nil, PauseUnknown: !known}
		},
		Ledgered: inbox.Ledgered,
		Park:     e.park,
		Pause:    e.holdInbox,
		Turn: func(ctx context.Context, req Request) (turn.Result, error) {
			var err error
			if run != nil {
				err = run(ctx)
			}
			turns.mu.Lock()
			defer turns.mu.Unlock()
			for _, ev := range req.Events {
				if task, ok := events.DataAs[*types.TaskAssigned](ev); ok {
					turns.work = append(turns.work, task.TaskID)
				}
			}
			return turn.Result{}, err
		},
	}
	takeInbox(t, e, q, seatOf(handle))
	if err := q.SubscribeBatch(t.Context(), topics.AgentInbox(seatOf(handle)),
		topics.AgentInboxGroup(seatOf(handle)),
		func(ctx context.Context, evs []*events.Event) queue.Result { return d.Dispatch(ctx, handle, evs) },
		func(*events.Event) string { return "one-conversation" }, nil); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
	return turns
}

// A HELD COMPANY ADMITS NO NEW TURN ON ANY NODE AND LOSES NO MAIL, AND
// LIFTING THE HOLD RESUMES ADMISSION. Two nodes read one record: each holds
// the inbox of the seat it runs, the mail waits on the broker, and the lift
// delivers it in order on both.
func TestAHeldCompanyAdmitsNoNewTurnOnAnyNodeAndTheLiftResumes(t *testing.T) {
	t.Parallel()
	fleet := coordmem.NewFleet()
	one, q1 := holdingEngine(t, fleet)
	two, q2 := holdingEngine(t, fleet)
	ceo := attachHeldSeat(t, one, q1, "ceo", nil)
	cto := attachHeldSeat(t, two, q2, "cto", nil)

	setHold(t, fleet, billingHold())
	waitFor(t, "both nodes to hold their seat's inbox", func() bool {
		return companyHoldHeld(q1, "ceo") && companyHoldHeld(q2, "cto")
	})
	for _, task := range []string{"held-1", "held-2"} {
		sendTask(t, q1, "ceo", task)
		sendTask(t, q2, "cto", task)
	}
	// The in-memory queue delivers inline: a turn would have run by now.
	if len(ceo.seen()) != 0 || len(cto.seen()) != 0 {
		t.Fatalf("a held company ran turns: ceo %v, cto %v", ceo.seen(), cto.seen())
	}
	if held, err := one.scheduleHeld(); err != nil || !held {
		t.Errorf("a schedule's fire on a held company = (%v, %v), want it recorded skipped_held", held, err)
	}

	setHold(t, fleet, nil)
	want := []string{"held-1", "held-2"}
	waitFor(t, "the lift to deliver what waited on both nodes", func() bool {
		return slices.Equal(ceo.seen(), want) && slices.Equal(cto.seen(), want)
	})
	if companyHoldHeld(q1, "ceo") || companyHoldHeld(q2, "cto") {
		t.Error("the lift left the hold on an inbox")
	}
	if held, err := one.scheduleHeld(); err != nil || held {
		t.Errorf("a schedule's fire after the lift = (%v, %v), want it sent", held, err)
	}
}

// A RUNNING TURN FINISHES UNDER THE HOLD: the hold set while a turn runs
// neither ends its context nor refuses its result, and the next delivery
// waits for the lift.
func TestARunningTurnFinishesWhenTheCompanyIsHeld(t *testing.T) {
	t.Parallel()
	fleet := coordmem.NewFleet()
	e, q := holdingEngine(t, fleet)
	started, finish := make(chan struct{}), make(chan struct{})
	var ended error
	var first sync.Once
	turns := attachHeldSeat(t, e, q, "ceo", func(ctx context.Context) error {
		first.Do(func() {
			close(started)
			<-finish
			ended = ctx.Err()
		})
		return nil
	})
	// FROM ITS OWN GOROUTINE: the in-memory queue delivers inline, so the
	// publish returns once the turn does.
	published := make(chan struct{})
	go func() {
		defer close(published)
		sendTask(t, q, "ceo", "running")
	}()
	<-started
	setHold(t, fleet, billingHold())
	waitFor(t, "the hold to reach the inbox", func() bool { return companyHoldHeld(q, "ceo") })
	close(finish)
	<-published
	waitFor(t, "the running turn to finish", func() bool {
		return slices.Equal(turns.seen(), []string{"running"})
	})
	if ended != nil {
		t.Errorf("the hold ended the running turn's context: %v", ended)
	}
	sendTask(t, q, "ceo", "after")
	if got := turns.seen(); len(got) != 1 {
		t.Fatalf("a held company started %v", got)
	}
}

// A HELD COMPANY'S SEAT IS ATTACHED ALREADY HELD, and its release leaves no
// record of the hold, which the detach dropped.
func TestAHeldCompanysSeatIsAttachedUnderTheHold(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fleet := coordmem.NewFleet()
	e, q := holdingEngine(t, fleet)
	setHold(t, fleet, billingHold())
	waitFor(t, "the copy to see the hold", func() bool { hold, _ := e.companyHeld(); return hold != nil })
	at, err := q.Attachment(ctx, topics.AgentInbox(ceoSeat), topics.AgentInboxGroup(ceoSeat))
	if err != nil {
		t.Fatalf("Attachment: %v", err)
	}
	if err := e.acquireInbox(ctx, ceoSeat, at); err != nil {
		t.Fatalf("acquireInbox: %v", err)
	}
	if !companyHoldHeld(q, "ceo") {
		t.Fatal("a held company's seat was attached with its inbox unheld")
	}
	if parking := e.hold.parks.parking(ceoSeat); parking == nil || parking.inbox != at {
		t.Errorf("the hold is recorded as %+v, want it for the attachment %v", parking, at)
	}
	e.forgetCompanyHold(ceoSeat)
	if e.hold.parks.parking(ceoSeat) != nil {
		t.Error("a released seat kept its record of the hold")
	}
}

// THE ASSISTANT READS THE HOLD OFF THIS NODE'S COPY: held with its reason while
// it is set, its lift closing what a waiting resume waits on, and a copy not
// read yet a coordination-store condition, never "not held".
func TestTheAssistantReadsTheHoldOffThisNodesCopy(t *testing.T) {
	t.Parallel()
	e, _ := assistantEngine(t, assistantCompany(1_000_000, 500))
	hold := AssistantHold(e)
	if _, _, err := hold.Held(); !errors.Is(err, coord.ErrUnavailable) {
		t.Fatalf("an unread hold = %v, want the coordination store's condition", err)
	}
	e.adoptCompanyHold(t.Context(), billingHold())
	lifted := hold.Lifted()
	if reason, held, err := hold.Held(); err != nil || !held || reason != string(coord.NoticeBilling) {
		t.Fatalf("a held company = (%q, %v, %v), want held for billing", reason, held, err)
	}
	select {
	case <-lifted:
		t.Fatal("the lift was signalled while the company is held")
	default:
	}
	e.adoptCompanyHold(t.Context(), nil)
	select {
	case <-lifted:
	default:
		t.Fatal("the lift did not close what a waiting resume waits on")
	}
	if _, held, err := hold.Held(); err != nil || held {
		t.Errorf("after the lift = (%v, %v), want not held", held, err)
	}
	if !hold.LiftedAt().Equal(e.now()) {
		t.Errorf("the lift is stamped %v, want this node's clock when it saw it, %v",
			hold.LiftedAt(), e.now())
	}
}

// LIFTING THE HOLD LEAVES A PERSON'S PAUSE IN FORCE: each holds the inbox under
// its own key, so the lift takes its own away and the seat a person paused
// stays held under seat_paused, its mail waiting, until they resume it.
//
// Mutation: hold the company under the pause's key, and the lift starts the
// seat a person stopped.
func TestLiftingTheHoldLeavesAPersonsPauseInForce(t *testing.T) {
	t.Parallel()
	fleet := coordmem.NewFleet()
	e, q := holdingEngine(t, fleet)
	budget, endBudget := primeBudget()
	e.startSeatPauses(t.Context(), budget)
	endBudget()
	t.Cleanup(e.stopSeatPauses)
	turns := attachHeldSeat(t, e, q, "ceo", nil)
	pauseSeat(t, fleet, ceoSeat, false)
	setHold(t, fleet, billingHold())
	waitFor(t, "both holds on the inbox", func() bool {
		return pauseHeld(q, ceoSeat) && companyHoldHeld(q, "ceo")
	})

	setHold(t, fleet, nil)
	waitFor(t, "the lift to take its own hold away", func() bool { return !companyHoldHeld(q, "ceo") })
	if !pauseHeld(q, ceoSeat) {
		t.Fatal("the lift took a person's pause off the seat's inbox")
	}
	sendTask(t, q, "ceo", "still-paused")
	if got := turns.seen(); len(got) != 0 {
		t.Fatalf("a paused seat ran %v after the company's hold was lifted", got)
	}
}
