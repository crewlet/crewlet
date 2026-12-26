package node_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue"
)

// THE ADMISSION OUTSIDE THE MAILBOX.
//
// A seat's mailbox is not the only road to a turn: an executor that finishes
// resumes its turn from the seat's control topic, and a recorded answer's retry
// from the sandbox coordinator's own timer. A draining node went on starting
// full turns through both, past its concurrency ceiling, because only the
// mailbox's handler asked. These cases hold [node.Node.AdmitTurn] to the same
// answers the mailbox always got, for a caller that is not a delivery.

// idleTurn is a mailbox turn that does nothing, for a case about admissions
// made outside the mailbox.
func idleTurn(context.Context, string, []*events.Event) queue.Result { return queue.Ack() }

// admit admits a turn on handle or fails the case.
func admit(ctx context.Context, t *testing.T, n *node.Node, handle string) (context.Context, func()) {
	t.Helper()
	turnCtx, release, err := n.AdmitTurn(ctx, handle, "")
	if err != nil {
		t.Fatalf("AdmitTurn(%s) = %v, want admitted", handle, err)
	}
	return turnCtx, release
}

// admitIn admits a turn of conversation on handle or fails the case.
func admitIn(ctx context.Context, t *testing.T, n *node.Node, handle, conversation string) (context.Context, func()) {
	t.Helper()
	turnCtx, release, err := n.AdmitTurn(ctx, handle, conversation)
	if err != nil {
		t.Fatalf("AdmitTurn(%s, %s) = %v, want admitted", handle, conversation, err)
	}
	return turnCtx, release
}

// admitting runs AdmitTurn off the test goroutine, for an admission expected
// to wait, and reports its answer when it comes.
func admitting(ctx context.Context, n *node.Node, handle string) <-chan error {
	answer := make(chan error, 1)
	go func() {
		_, release, err := n.AdmitTurn(ctx, handle, "")
		if err == nil {
			release()
		}
		answer <- err
	}()
	return answer
}

// A TURN ADMITTED OUTSIDE THE MAILBOX COUNTS AGAINST THE CEILING, and frees its
// slot when it is released, once. The turn behind it is counted as waiting
// ([node.Node.TurnsWaiting]) for as long as it is parked, and no longer.
//
// Mutation: admit without acquiring a slot and the second admission is not
// held; release without freeing it and the waiter is never admitted; leave
// the waiting count up after the wait and it is still one at the end.
func TestATurnAdmittedOutsideTheMailboxHoldsASlot(t *testing.T) {
	t.Parallel()
	g := gatedFleet(t, 1, idleTurn, "ceo", "cto")

	_, release := admit(t.Context(), t, g.n, "ceo")
	if got := g.n.InFlightTurns(); got != 1 {
		t.Fatalf("in flight = %d with one turn admitted, want 1", got)
	}
	waiting := admitting(t.Context(), g.n, "cto")
	within(t, "the second turn to park for the slot", func() bool { return g.n.TurnsWaiting() == 1 })
	select {
	case err := <-waiting:
		t.Fatalf("a second turn was answered (%v) under a ceiling of one", err)
	default:
	}

	release()
	release() // idempotent: a second release frees nothing it does not hold
	select {
	case err := <-waiting:
		if err != nil {
			t.Fatalf("the waiting turn was refused (%v) when the slot freed", err)
		}
	case <-time.After(gateWaitBound):
		t.Fatal("the waiting turn was not admitted when the slot freed")
	}
	within(t, "every slot to be free", func() bool { return g.n.InFlightTurns() == 0 })
	if got := g.n.TurnsWaiting(); got != 0 {
		t.Fatalf("turns waiting = %d once the waiting turn was admitted, want 0", got)
	}
}

// A SEAT THIS NODE DOES NOT HOLD ADMITS NOTHING, and says so by the sentinel a
// caller hands the work back on.
func TestASeatNotHeldHereAdmitsNoTurn(t *testing.T) {
	t.Parallel()
	g := gatedFleet(t, 2, idleTurn, "ceo")

	_, release, err := g.n.AdmitTurn(t.Context(), "nobody", "")
	if !errors.Is(err, node.ErrSeatNotOwned) {
		t.Fatalf("AdmitTurn on a seat this node does not hold = %v, want ErrSeatNotOwned", err)
	}
	if release != nil {
		t.Error("a refusal handed back a release for a slot it never took")
	}
	if got := g.n.InFlightTurns(); got != 0 {
		t.Errorf("in flight = %d after a refusal, want 0", got)
	}
}

// A DRAINING NODE ADMITS NO TURN, ON A SEAT IT STILL HOLDS.
//
// The window this is about: a drain waits for the turns already running, and
// keeps every seat while it does. Ownership still says yes there; the gate is
// what must say no, with the sentinel that tells a caller this node is leaving.
//
// Mutation: drop the drain's gate close, or check only ownership, and the
// admission during the drain is granted.
func TestADrainingNodeAdmitsNoTurn(t *testing.T) {
	t.Parallel()
	running, hold := make(chan struct{}), make(chan struct{})
	var once sync.Once
	g := gatedFleet(t, 2, func(context.Context, string, []*events.Event) queue.Result {
		once.Do(func() { close(running) })
		<-hold
		return queue.Ack()
	}, "ceo", "cto")
	letGo := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(letGo)

	g.send("ceo", "keeps the drain waiting")
	select {
	case <-running:
	case <-time.After(3 * fleetTTL):
		t.Fatal("the turn holding the drain open never started")
	}
	drained := make(chan struct{})
	go func() {
		g.n.Drain(context.WithoutCancel(t.Context()))
		close(drained)
	}()

	var refusal error
	within(t, "the drain to close the gate", func() bool {
		_, release, err := g.n.AdmitTurn(t.Context(), "cto", "")
		if err == nil {
			release()
			return false
		}
		refusal = err
		return true
	})
	if !errors.Is(refusal, node.ErrDraining) {
		t.Fatalf("AdmitTurn during the drain = %v, want ErrDraining", refusal)
	}
	if held := g.n.Host().Held(); len(held) != 2 {
		t.Fatalf("the premise: a drain still waiting holds every seat, holds %v", held)
	}

	letGo()
	select {
	case <-drained:
	case <-time.After(10 * fleetTTL):
		t.Fatal("the drain never completed")
	}
}

// A DRAIN WAITS FOR A TURN NO DELIVERY STARTED.
//
// A recorded answer's retried resume runs on the sandbox coordinator's timer,
// in no queue handler: a drain that waited only for the queue's handlers
// handed the seat back to a peer while that turn was still running on it.
//
// Mutation: wait only for the queue's handlers in the drain and it returns
// with the turn still admitted.
func TestADrainWaitsForATurnNoDeliveryStarted(t *testing.T) {
	t.Parallel()
	g := gatedFleet(t, 2, idleTurn, "ceo")

	_, release := admit(t.Context(), t, g.n, "ceo")
	defer release()
	drained := make(chan struct{})
	go func() {
		g.n.Drain(context.WithoutCancel(t.Context()))
		close(drained)
	}()
	select {
	case <-drained:
		t.Fatal("the drain handed the seats back while a turn was still running on one")
	case <-time.After(200 * time.Millisecond):
	}
	if held := g.n.Host().Held(); len(held) != 1 {
		t.Fatalf("the drain gave a seat back under a running turn: holds %v", held)
	}

	release()
	select {
	case <-drained:
	case <-time.After(10 * fleetTTL):
		t.Fatal("the drain never completed once the turn ended")
	}
}

// A TURN INSIDE A TURN REUSES ITS ADMISSION, and only while it is held.
//
// The inline answer resume runs on the mailbox delivery that carried the
// answer, which already holds the seat's slot. A second slot for the same turn
// would wait for ever under a ceiling of one: the slot it waits on is its own.
// And a context that outlives its turn keeps its values, so a released
// admission it still carries must admit nothing, or a turn started from it
// later would walk past a drain.
//
// Mutation: drop the nested check and the inner admission waits on its own
// slot; drop the released flag from it and the detached context is admitted
// without a slot.
func TestATurnInsideATurnReusesItsAdmission(t *testing.T) {
	t.Parallel()
	g := gatedFleet(t, 1, idleTurn, "ceo", "cto")

	outer, release := admit(t.Context(), t, g.n, "ceo")
	inner := admitting(outer, g.n, "ceo")
	select {
	case err := <-inner:
		if err != nil {
			t.Fatalf("the nested admission on the same seat = %v, want admitted", err)
		}
	case <-time.After(gateWaitBound):
		t.Fatal("the nested admission waited on the slot its own turn holds")
	}
	if got := g.n.InFlightTurns(); got != 1 {
		t.Fatalf("in flight = %d after a nested admission, want the one slot", got)
	}

	// ANOTHER SEAT is another turn, and waits for a slot like any, though
	// it asks under a context carrying this one's admission. Detached from
	// the outer turn's end, so it is still asking once that turn releases.
	detached := context.WithoutCancel(outer)
	other := admitting(detached, g.n, "cto")
	select {
	case err := <-other:
		t.Fatalf("a turn on another seat was answered (%v) inside a full gate", err)
	case <-time.After(100 * time.Millisecond):
	}

	release()
	select {
	case err := <-other:
		if err != nil {
			t.Fatalf("the other seat's turn was refused (%v) once the slot freed", err)
		}
	case <-time.After(gateWaitBound):
		t.Fatal("the other seat's turn was not admitted once the slot freed")
	}

	// RELEASED: the context still carries the admission, and it must take a
	// slot of its own now.
	_, again := admit(detached, t, g.n, "ceo")
	if got := g.n.InFlightTurns(); got != 1 {
		t.Fatalf("in flight = %d for a context whose admission was released, "+
			"want a slot of its own", got)
	}
	again()
}

// THE DRAIN'S CUT ENDS A TURN ADMITTED OUTSIDE THE MAILBOX, as it ends a
// mailbox turn: once the acknowledgements are lost, its work would be run
// again by the seat's next holder.
//
// Mutation: drop the cut watcher from AdmitTurn and the admitted context is
// never cancelled.
func TestTheDrainsCutEndsATurnAdmittedOutsideTheMailbox(t *testing.T) {
	t.Parallel()
	acks := make(chan struct{})
	g := gatedFleetOn(t, 2, func(q queue.EventQueue) queue.EventQueue {
		return losingQueue{EventQueue: q, acks: acks}
	}, idleTurn, "ceo")

	turn, release := admit(t.Context(), t, g.n, "ceo")
	defer release()
	close(acks)
	drained := make(chan struct{})
	go func() {
		g.n.Drain(context.WithoutCancel(t.Context()))
		close(drained)
	}()
	select {
	case <-turn.Done():
	case <-time.After(cutBound):
		t.Fatal("the drain was cut short and the admitted turn was never cancelled")
	}
	select {
	case <-drained:
	case <-time.After(cutBound):
		t.Fatal("the drain cut short never returned")
	}
}

// gateWaitBound is how long a case waits for an admission that should already
// have been answered: it only elapses on a failure.
const gateWaitBound = 2 * time.Second

// A SEAT AT ITS DEFAULT CAP RUNS ONE TURN AT A TIME, whichever road each arrives
// by, and says so when the one running ends, to whoever was refused behind it.
//
// A person's answer reaches its run on the control topic, which no mailbox turn
// waits for. The second turn is refused at once, never queued, and the ending
// is announced so waiting work retries then, not on a timer. AND ONLY THEN: a
// release nobody was refused behind announces nothing (the engine's gate
// releases at once when the seat's model is at its limit).
//
// Mutation: drop the per-seat check and the second admission is granted; drop
// the hook call from the release and the ending is never announced; announce
// every release, and cto's uncontended turn is announced.
func TestASeatRunsOneTurnAtATime(t *testing.T) {
	t.Parallel()
	ended := make(chan string, 4)
	g := gatedFleetWith(t, 4, nil, func(cfg *node.Config) {
		cfg.SeatTurnEnded = func(handle string) { ended <- handle }
	}, idleTurn, "ceo", "cto")

	running, release := admit(t.Context(), t, g.n, "ceo")
	if _, second, err := g.n.AdmitTurn(t.Context(), "ceo", ""); !errors.Is(err, node.ErrSeatFull) {
		if second != nil {
			second()
		}
		t.Fatalf("a second turn on a seat mid-turn = %v, want ErrSeatFull", err)
	}
	if got := g.n.InFlightTurns(); got != 1 {
		t.Fatalf("in flight = %d after a busy refusal, want the one turn's slot", got)
	}
	_, nested := admit(running, t, g.n, "ceo")
	nested()
	_, other := admit(t.Context(), t, g.n, "cto")
	other()
	select {
	case handle := <-ended:
		t.Fatalf("the end of %s's turn was announced, and nobody was refused behind it", handle)
	case <-time.After(200 * time.Millisecond):
	}

	release()
	select {
	case handle := <-ended:
		if handle != "ceo" {
			t.Fatalf("the ending announced is %q, want ceo's", handle)
		}
	case <-time.After(gateWaitBound):
		t.Fatal("the end of ceo's turn was not announced to the turn refused behind it")
	}
	_, again := admit(t.Context(), t, g.n, "ceo")
	again()
	select {
	case handle := <-ended:
		t.Fatalf("the end of %s's second turn was announced, and nobody was refused behind it", handle)
	case <-time.After(200 * time.Millisecond):
	}
}

// A TURN THAT GETS THE SLOT ANOTHER GAVE BACK FINDS THAT TURN'S SEAT FREE, however
// soon it asks: on a node of one slot, the next turn of the seat is admitted from
// inside the release of the one before it.
//
// Mutation: free the slot before the seat, and it is refused with ErrSeatFull.
func TestASlotGivenBackComesWithItsSeat(t *testing.T) {
	t.Parallel()
	g := gatedFleet(t, 1, idleTurn, "ceo")
	running, release := admit(t.Context(), t, g.n, "ceo")
	asked := false
	node.OnSlotFreedForTest(running, func() {
		asked = true
		_, next, err := g.n.AdmitTurn(t.Context(), "ceo", "")
		if err != nil {
			t.Errorf("the seat's next turn = %v as the slot was given back, want it admitted", err)
			return
		}
		next()
	})
	release()
	if !asked {
		t.Fatal("the release gave no slot back")
	}
}

// A SEAT RUNS UP TO ITS CAP OF TURNS, ONE PER CONVERSATION (ADR-0169).
//
// At a cap of two, turns of two conversations run together and a second of one
// of them is refused as busy whatever room is left; a third conversation is
// refused as full. A mailbox delivery of a busy conversation waits, and is
// admitted once that conversation's turn ends, while another's still runs.
//
// Mutation: drop the conversation check and the second turn of "a" is
// admitted; drop the cap and "c" is; count the cap per conversation and the
// second conversation is refused; wake waiters only when the seat empties and
// the mailbox turn of "a" waits on "b", which never ends in the case.
func TestASeatRunsUpToItsCapOneTurnPerConversation(t *testing.T) {
	t.Parallel()
	g := gatedFleetWith(t, 8, nil, func(cfg *node.Config) {
		cfg.SeatTurns = func(string) int { return 2 }
	}, idleTurn, "ceo")

	_, releaseA := admitIn(t.Context(), t, g.n, "ceo", "a")
	_, releaseB := admitIn(t.Context(), t, g.n, "ceo", "b")
	defer releaseB()
	if _, again, err := g.n.AdmitTurn(t.Context(), "ceo", "a"); !errors.Is(err, node.ErrConversationBusy) {
		if again != nil {
			again()
		}
		t.Fatalf("a second turn of a busy conversation = %v, want ErrConversationBusy", err)
	}
	if _, third, err := g.n.AdmitTurn(t.Context(), "ceo", "c"); !errors.Is(err, node.ErrSeatFull) {
		if third != nil {
			third()
		}
		t.Fatalf("a third conversation on a seat at its cap of two = %v, want ErrSeatFull", err)
	}

	waiting := make(chan error, 1)
	go func() {
		_, release, err := g.n.AdmitTurn(node.MailboxTurnForTest(t.Context()), "ceo", "a")
		if err == nil {
			release()
		}
		waiting <- err
	}()
	releaseA()
	select {
	case err := <-waiting:
		if err != nil {
			t.Fatalf("the mailbox turn of conversation a = %v once a's turn ended, want admitted", err)
		}
	case <-time.After(gateWaitBound): //fixedwait:liveness
		t.Fatal("the mailbox turn of conversation a was not admitted once a's turn ended")
	}
}

// A TURN REFUSED ON A BUSY SEAT HEARS IT FREED, HOWEVER CLOSE THE RELEASE.
//
// The refused turn (a resume) waits for the seat's next [Config.SeatTurnEnded],
// and the running turn's release announces one only if somebody was refused
// behind it. Marked once the refusal had let go of the node's lock, a release
// landing in that moment freed the seat, read no refusal, and announced
// nothing: the resume waited for its fifteen-second backstop with the seat
// free. Here the release runs in exactly that moment.
//
// Mutation: mark the refusal after the lock is let go, and the release
// announces nothing.
func TestATurnRefusedAsTheSeatIsReleasedHearsItFreed(t *testing.T) {
	t.Parallel()
	ended := make(chan string, 2)
	g := gatedFleetWith(t, 4, nil, func(cfg *node.Config) {
		cfg.SeatTurnEnded = func(handle string) { ended <- handle }
	}, idleTurn, "ceo")

	_, release := admit(t.Context(), t, g.n, "ceo")
	g.n.OnBusyRefusalForTest(func(string) { release() })
	if _, second, err := g.n.AdmitTurn(t.Context(), "ceo", ""); !errors.Is(err, node.ErrSeatFull) {
		if second != nil {
			second()
		}
		t.Fatalf("a turn on a seat mid-turn = %v, want ErrSeatFull", err)
	}
	select {
	case handle := <-ended:
		if handle != "ceo" {
			t.Fatalf("the ending announced is %q, want ceo's", handle)
		}
	case <-time.After(gateWaitBound):
		t.Fatal("ceo's turn was released as a turn was refused behind it, " +
			"and the refused turn was never told the seat is free")
	}
}

// A SEAT BUSY WITH A TURN THAT DID NOT COME FROM ITS MAILBOX SPENDS NONE OF ITS
// MAIL WAITING FOR IT.
//
// Every hand-back spends one of a message's deliveries, and a seat can be busy
// for hours, so handing back would walk its queued mail into the dead-letter
// subject. The busy turn holds the seat's inbox instead: the mail waits on the
// broker untouched and runs once released, each message once, oldest first,
// with a first delivery's headroom.
//
// Mutation: drop the inbox hold from AdmitTurn, and the deliveries meet the
// busy seat; refuse them instead of waiting, and their headroom is spent.
func TestASeatBusyWithAnotherTurnSpendsNoneOfItsMail(t *testing.T) {
	t.Parallel()
	const queued = 60
	var mu sync.Mutex
	var ran []string
	headroom := map[string]int{}
	turn := func(ctx context.Context, _ string, evs []*events.Event) queue.Result {
		mu.Lock()
		defer mu.Unlock()
		for _, ev := range evs {
			p, _ := events.DataAs[*trigger](ev)
			ran = append(ran, p.Work)
			left, _ := queue.DeliveriesLeftFor(ctx, ev.ID)
			headroom[p.Work] = left
		}
		return queue.Ack()
	}
	g := gatedFleet(t, 4, turn, "ceo")

	_, release := admit(t.Context(), t, g.n, "ceo")
	base := time.Now().UTC()
	for i := range queued {
		ev := events.New(trigger{Work: fmt.Sprintf("w%02d", i)}, events.TraceContext{})
		ev.Timestamp = base.Add(time.Duration(i) * time.Millisecond)
		ev.Payload = map[string]any{notify.PartitionField: fmt.Sprintf("c/ceo/%02d", i)}
		if err := g.q.Publish(t.Context(), inbox("ceo"), ev); err != nil {
			t.Fatalf("Publish: %v", err)
		}
	}
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	early := len(ran)
	mu.Unlock()
	if early != 0 {
		t.Fatalf("%d of the seat's messages ran while another of its turns did", early)
	}

	release()
	within(t, "the held mail to run", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(ran) >= queued
	})
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(ran) != queued {
		t.Fatalf("ran %d turns for %d messages, want each exactly once", len(ran), queued)
	}
	first := headroom["w00"]
	for i, work := range ran {
		if want := fmt.Sprintf("w%02d", i); work != want {
			t.Fatalf("turn %d ran %s, want %s: the held mail runs oldest first", i, work, want)
		}
		if headroom[work] != first || first <= 0 {
			t.Fatalf("%s ran with %d deliveries left, want the %d every untouched message has",
				work, headroom[work], first)
		}
	}
}

// A MAILBOX DELIVERY THAT MEETS A BUSY SEAT WAITS FOR IT, rather than being
// handed back: the one that was fetched before the busy turn's inbox hold took
// effect. It runs once the seat's turn is released, on its first delivery.
//
// Mutation: refuse the mailbox's turn on a busy seat, and the delivery is
// deferred.
func TestAMailboxDeliveryWaitsForABusySeat(t *testing.T) {
	t.Parallel()
	ran := make(chan int, 4)
	turn := func(ctx context.Context, _ string, evs []*events.Event) queue.Result {
		left, _ := queue.DeliveriesLeftFor(ctx, evs[0].ID)
		ran <- left
		return queue.Ack()
	}
	g := gatedFleet(t, 4, turn, "ceo")
	g.send("ceo", "before")
	var full int
	select {
	case full = <-ran:
	case <-time.After(gateWaitBound):
		t.Fatal("the seat's first message never ran")
	}
	// The first turn reported from inside itself, so it may still hold the
	// seat. Wait for it to let go, or the busy turn below is refused by that
	// turn's last moments instead of standing in for the race this case stages.
	eventually(t, "the seat's first turn to let it go", func() bool {
		return !g.n.SeatTurnRunningForTest("ceo")
	})

	// THE BUSY TURN, admitted without its inbox hold, as a turn that won the
	// seat in the moment between the mailbox's fetch and its admission.
	_, release := admit(t.Context(), t, g.n, "ceo")
	g.n.ReleaseSeatTurnHoldForTest("ceo")
	g.send("ceo", "raced")
	select {
	case left := <-ran:
		t.Fatalf("a mailbox turn ran (%d left) beside the seat's running turn", left)
	case <-time.After(300 * time.Millisecond):
	}
	release()
	select {
	case left := <-ran:
		if left != full {
			t.Fatalf("the waiting delivery ran with %d deliveries left, want %d: it was handed back", left, full)
		}
	case <-time.After(gateWaitBound):
		t.Fatal("the waiting delivery never ran once the seat was free")
	}
}

// resumeHook is a queue that runs a hook once, inside the first lift of a
// seat_turn hold, before the lift itself.
type resumeHook struct {
	queue.EventQueue
	mu   sync.Mutex
	hook func()
}

func (q *resumeHook) ResumeTopic(ctx context.Context, topic, group string, at queue.Attachment, reason string) error {
	q.mu.Lock()
	hook := q.hook
	if strings.HasPrefix(reason, node.HoldSeatTurn) {
		q.hook = nil
	}
	q.mu.Unlock()
	if hook != nil && strings.HasPrefix(reason, node.HoldSeatTurn) {
		hook()
	}
	return q.EventQueue.ResumeTopic(ctx, topic, group, at, reason)
}

// A TURN ADMITTED AS THE LAST ONE LETS GO KEEPS ITS OWN HOLD. The release frees
// the seat before it lifts its inbox hold (so held mail dispatched inline finds
// the seat free), and a turn admitted in between takes the inbox hold too.
// Under one reason shared by every such turn, the first turn's lift took the
// second's hold with it: the second ran with the mailbox fetching beside it,
// and the fetched delivery waited on the seat, its ack window running out.
//
// Mutation: hold every admission under the one reason, and the message sent
// while the second turn runs is fetched and waits on it.
func TestATurnAdmittedAsTheLastLetsGoKeepsItsOwnHold(t *testing.T) {
	t.Parallel()
	hooked := &resumeHook{}
	ran := make(chan string, 4)
	turn := func(_ context.Context, _ string, evs []*events.Event) queue.Result {
		p, _ := events.DataAs[*trigger](evs[0])
		ran <- p.Work
		return queue.Ack()
	}
	g := gatedFleetOn(t, 4, func(q queue.EventQueue) queue.EventQueue {
		hooked.EventQueue = q
		return hooked
	}, turn, "ceo")

	_, first := admit(t.Context(), t, g.n, "ceo")
	var second func()
	hooked.mu.Lock()
	hooked.hook = func() {
		// THE NEXT TURN, admitted between the seat freeing and the hold lifting.
		_, second = admit(t.Context(), t, g.n, "ceo")
	}
	hooked.mu.Unlock()
	first()
	if second == nil {
		t.Fatal("the premise: no turn was admitted inside the first one's lift")
	}

	// FETCHED IS THE FAILURE, not run: a delivery fetched beside the second
	// turn waits on the seat inside its handler, and its ack window runs.
	g.send("ceo", "while the second runs")
	time.Sleep(300 * time.Millisecond)
	if n := hooked.InFlightCount(); n != 0 {
		t.Fatalf("the mailbox fetched %d delivery while the second turn ran: its hold went "+
			"with the first's", n)
	}
	second()
	select {
	case <-ran:
	case <-time.After(gateWaitBound):
		t.Fatal("the held message never ran once the second turn let go")
	}
}

// progressStamp is a queue whose seat deliveries state progress the way a
// backend with an acknowledgement window does, and counts the signals.
type progressStamp struct {
	queue.EventQueue
	signals atomic.Int32
}

func (q *progressStamp) SubscribeBatch(ctx context.Context, topic, group string, h queue.BatchHandler,
	key queue.BatchKeyFunc, opts *queue.BatchOptions) error {
	return q.EventQueue.SubscribeBatch(ctx, topic, group,
		func(ctx context.Context, evs []*events.Event) queue.Result {
			return h(queue.WithProgress(ctx, 20*time.Millisecond, func() error {
				q.signals.Add(1)
				return nil
			}), evs)
		}, key, opts)
}

// A MAILBOX DELIVERY WAITING FOR A BUSY SEAT KEEPS TELLING THE QUEUE IT IS
// WORKED ON, so a turn that outlasts the delivery's acknowledgement window
// never hands it back. Without it the wait was bounded by the window alone,
// and a long resumed turn spent a delivery of the mail that waited on it.
//
// Mutation: wait for the seat without signalling, and no signal is sent.
func TestAMailboxDeliveryWaitingForTheSeatSignalsProgress(t *testing.T) {
	t.Parallel()
	stamp := &progressStamp{}
	ran := make(chan struct{}, 2)
	g := gatedFleetOn(t, 4, func(q queue.EventQueue) queue.EventQueue {
		stamp.EventQueue = q
		return stamp
	}, func(context.Context, string, []*events.Event) queue.Result {
		ran <- struct{}{}
		return queue.Ack()
	}, "ceo")

	_, release := admit(t.Context(), t, g.n, "ceo")
	g.n.ReleaseSeatTurnHoldForTest("ceo")
	g.send("ceo", "waits")
	within(t, "the waiting delivery to signal progress", func() bool { return stamp.signals.Load() >= 3 })
	select {
	case <-ran:
		t.Fatal("the delivery ran beside the seat's turn")
	default:
	}
	release()
	select {
	case <-ran:
	case <-time.After(gateWaitBound):
		t.Fatal("the waiting delivery never ran once the seat was free")
	}
}
