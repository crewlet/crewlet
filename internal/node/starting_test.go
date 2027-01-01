package node_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue"
	qmem "github.com/crewlet/crewlet/internal/queue/memory"
	seathost "github.com/crewlet/crewlet/internal/seat"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// firstTurns records, for each piece of work, how many deliveries it had left when
// its turn ran.
type firstTurns struct {
	mu   sync.Mutex
	left map[string][]int
}

func (f *firstTurns) run(ctx context.Context, _ string, evs []*events.Event) queue.Result {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.left == nil {
		f.left = map[string][]int{}
	}
	for _, ev := range evs {
		left, _ := queue.DeliveriesLeftFor(ctx, ev.ID)
		p, _ := events.DataAs[*trigger](ev)
		f.left[p.Work] = append(f.left[p.Work], left)
	}
	return queue.Ack()
}

func (f *firstTurns) of(work string) []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.left[work])
}

func sendTo(t *testing.T, q queue.EventQueue, handle, work string) {
	t.Helper()
	ev := events.New(trigger{Work: work}, events.TraceContext{})
	ev.Payload = map[string]any{notify.PartitionField: "c/" + work}
	if err := q.Publish(t.Context(), inbox(handle), ev); err != nil {
		t.Fatalf("Publish(%s, %s): %v", handle, work, err)
	}
}

// THE MAIL THAT WAITED FOR A SEAT IS WORKED AS THE SEAT STARTS, ON ITS FIRST
// DELIVERY. Handed over while the seat was still being taken, it was deferred: that
// spent a delivery and stopped the inbox until the lease was next renewed, so an
// agent sat idle beside its mail for up to 15 seconds. As many deliveries are left of
// it as of mail sent to the seat once it runs.
//
// THE LEASE IS THE SHIPPED ONE, not the suite's: a turn starts only within one heartbeat
// of the last renewal ([seathost.Host.MayStart]), and the suite's is half a second. A
// renewal that a busy machine holds up for longer defers mail too, the later as well.
//
// Mutation: attach without the hold, or never lift it.
func TestTheMailThatWaitedForASeatIsWorkedOnItsFirstDelivery(t *testing.T) {
	t.Parallel()
	for _, sub := range substratesLeasing(seathost.SeatLeaseTTL) {
		t.Run(sub.name, func(t *testing.T) {
			t.Parallel()
			mk, backend := sub.build(t)
			company := func() []placement.Seat { return seats("ceo", "cto", "pm") }
			sender := mk(t)
			for _, s := range company() {
				if _, err := sender.EnsureSubscription(t.Context(), inbox(s.Handle), inboxGroup(s.Handle)); err != nil {
					t.Fatalf("EnsureSubscription: %v", err)
				}
				sendTo(t, sender, s.Handle, "waited-"+s.Handle)
			}
			var turns firstTurns
			n, err := node.New(node.Config{
				Queue: mk(t), Coord: backend, NodeID: "node-a", Owner: "node-a:1", Seats: company,
				LeaseTTL: seathost.SeatLeaseTTL, SweepInterval: fleetTTL / 8, Turn: turns.run,
			})
			if err != nil {
				t.Fatalf("node.New: %v", err)
			}
			if err := n.Start(t.Context()); err != nil {
				t.Fatalf("node.Start: %v", err)
			}
			t.Cleanup(func() { n.Stop(context.WithoutCancel(t.Context())) })
			for _, s := range company() {
				eventually(t, s.Handle+"'s mail to be worked", func() bool { return len(turns.of("waited-"+s.Handle)) > 0 })
				sendTo(t, sender, s.Handle, "later-"+s.Handle)
				eventually(t, s.Handle+"'s later mail to be worked", func() bool { return len(turns.of("later-"+s.Handle)) > 0 })
				if waited, later := turns.of("waited-"+s.Handle), turns.of("later-"+s.Handle); !slices.Equal(waited, later) {
					t.Errorf("%s: deliveries left of the mail that waited %v, of later mail %v: want the same, one turn each",
						s.Handle, waited, later)
				}
			}
		})
	}
}

// comes waits for ch to hand something over or close, and reports whether it did.
func comes[T any](t *testing.T, what string, ch <-chan T) (T, bool) {
	t.Helper()
	select {
	case v := <-ch:
		return v, true
	case <-time.After(30 * time.Second): //fixedwait:liveness
		t.Errorf("waited 30 s for %s", what)
		var none T
		return none, false
	}
}

// startingQueue is the twin with the attach under the case's hand.
type startingQueue struct {
	*qmem.Queue
	attach func(ctx context.Context, attach func() error) error
}

func (q *startingQueue) SubscribeBatch(ctx context.Context, topic, group string, h queue.BatchHandler,
	key queue.BatchKeyFunc, opts *queue.BatchOptions) error {

	return q.attach(ctx, func() error { return q.Queue.SubscribeBatch(ctx, topic, group, h, key, opts) })
}

// WHAT ENDS THE HOLD OF A STARTING SEAT, in every way a start ends: the seat is
// established, or it is given back and the hold goes with the attachment. Kept past
// either, it would leave the seat deaf here or on its next start.
//
// AND NO OTHER HOLD: a seat that a person paused, or whose run a box still holds,
// stays held once it has started.
//
// Mutation: lift nothing on the establishment, lift every reason, or leave the
// detach out of a start that failed.
func TestAStartingSeatsHoldEndsWithItsStart(t *testing.T) {
	t.Parallel()
	refused := errors.New("the broker refused the attach")
	for _, c := range []struct {
		name string
		// attach stands in for the attach; drain is called from inside it where the
		// case drains the node then.
		attach func(ctx context.Context, attach func() error, drain func()) error
		ready  []string
		want   []string
		held   bool
	}{
		{name: "established", held: true,
			attach: func(_ context.Context, attach func() error, _ func()) error { return attach() }},
		{name: "established, with holds of others", held: true,
			ready: []string{pausedHold, "sandbox"}, want: []string{"sandbox", pausedHold},
			attach: func(_ context.Context, attach func() error, _ func()) error { return attach() }},
		{name: "the attach failed",
			attach: func(context.Context, func() error, func()) error { return refused }},
		{name: "cut by a drain once attached",
			attach: func(ctx context.Context, attach func() error, drain func()) error {
				if err := attach(); err != nil {
					return err
				}
				drain()
				<-ctx.Done()
				return ctx.Err()
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var n *node.Node
			attached := make(chan []string, 1)
			q := &startingQueue{Queue: qmem.New()}
			q.attach = func(ctx context.Context, attach func() error) error {
				select {
				case attached <- q.PauseHolds(inbox("ceo"), inboxGroup("ceo")):
				default:
				}
				return c.attach(ctx, attach, func() {
					go n.Drain(context.WithoutCancel(ctx))
				})
			}
			if err := q.Start(t.Context()); err != nil {
				t.Fatalf("queue.Start: %v", err)
			}
			t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
			placed := make(chan struct{}, 1)
			var err error
			n, err = node.New(node.Config{
				Queue: q, Coord: &coordmem.Backend{}, NodeID: "node-a", Owner: "node-a:1", Seats: seatsOf("ceo"),
				// ONE START: nothing tries the seat again inside the case.
				LeaseTTL: 4 * time.Hour, HeartbeatInterval: time.Hour, SweepInterval: time.Hour,
				SeatReady: func(ctx context.Context, s placement.Seat, _ coord.Lease, at queue.Attachment) error {
					for _, hold := range c.ready {
						if err := q.PauseTopic(ctx, inbox(s.Handle), inboxGroup(s.Handle), at, hold); err != nil {
							return err
						}
					}
					return nil
				},
				SeatPlaced: func(context.Context, placement.Seat, coord.Lease) { placed <- struct{}{} },
				Turn:       func(context.Context, string, []*events.Event) queue.Result { return queue.Ack() },
			})
			if err != nil {
				t.Fatalf("node.New: %v", err)
			}
			if err := n.Start(t.Context()); err != nil {
				t.Fatalf("node.Start: %v", err)
			}
			t.Cleanup(func() { n.Stop(context.WithoutCancel(t.Context())) })

			if got, ok := comes(t, "the seat's attach", attached); ok && !slices.Contains(got, node.HoldSeatStarting) {
				t.Errorf("the seat attached under the holds %v, want %q among them", got, node.HoldSeatStarting)
			}
			eventually(t, "the start's hold to end", func() bool {
				return slices.Equal(q.PauseHolds(inbox("ceo"), inboxGroup("ceo")), c.want)
			})
			if got := len(n.Attached()) == 1; got != c.held {
				t.Errorf("the seat is attached: %v, want %v", got, c.held)
			}
			if got := len(placed) == 1; got != c.held {
				t.Errorf("the seat was established: %v, want %v", got, c.held)
			}
		})
	}
}

// A SEAT'S MAIL WAITS FOR NEITHER HOOK THAT ITS START ENDS IN, and neither waits for
// the mail's turn. The engine's SeatPlaced publishes, for as long as a broker that
// does not answer lets it; and a queue that runs the turn on whoever lifts the hold
// would keep the seat's lock, and every claim behind it, for the turn's length.
//
// Mutation: lift the hold behind SeatPlaced, or on the hook's own goroutine.
func TestASeatsFirstTurnAndItsHooksDoNotWaitForEachOther(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"the turn", "the hook"} {
		t.Run(first+" ends first", func(t *testing.T) {
			t.Parallel()
			turned, placed := make(chan struct{}), make(chan struct{})
			q := qmem.New()
			if err := q.Start(t.Context()); err != nil {
				t.Fatalf("queue.Start: %v", err)
			}
			t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
			if _, err := q.EnsureSubscription(t.Context(), inbox("ceo"), inboxGroup("ceo")); err != nil {
				t.Fatalf("EnsureSubscription: %v", err)
			}
			sendTo(t, q, "ceo", "waited")
			n, err := node.New(node.Config{
				Queue: q, Coord: &coordmem.Backend{}, NodeID: "node-a", Owner: "node-a:1", Seats: seatsOf("ceo"),
				LeaseTTL: 4 * time.Hour, HeartbeatInterval: time.Hour, SweepInterval: time.Hour,
				SeatPlaced: func(context.Context, placement.Seat, coord.Lease) {
					if first == "the turn" {
						comes(t, "the turn, which waited for the hook", turned)
					}
					close(placed)
				},
				Turn: func(context.Context, string, []*events.Event) queue.Result {
					if first == "the hook" {
						comes(t, "the hook, which waited for the turn", placed)
					}
					close(turned)
					return queue.Ack()
				},
			})
			if err != nil {
				t.Fatalf("node.New: %v", err)
			}
			if err := n.Start(t.Context()); err != nil {
				t.Fatalf("node.Start: %v", err)
			}
			t.Cleanup(func() { n.Stop(context.WithoutCancel(t.Context())) })
			comes(t, "the turn to end", turned)
			comes(t, "the hook to end", placed)
		})
	}
}

// slowLift is the twin with every lift of a hold behind a wait of the case's.
type slowLift struct {
	*qmem.Queue
	wait func()
}

func (q slowLift) ResumeTopic(ctx context.Context, topic, group string, at queue.Attachment, reason string) error {
	q.wait()
	return q.Queue.ResumeTopic(ctx, topic, group, at, reason)
}

// AN ESTABLISHED SEAT'S MAILBOX IS OPEN: the hook that reports it has waited for the
// lift, and leaves nothing of it running.
//
// Mutation: start the lift and return.
func TestAnEstablishedSeatsMailboxIsOpen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		q := slowLift{qmem.New(), func() { time.Sleep(time.Second) }}
		if err := q.Start(t.Context()); err != nil {
			t.Fatalf("queue.Start: %v", err)
		}
		n, err := node.New(node.Config{
			Queue: q, Coord: &coordmem.Backend{}, NodeID: "node-a", Owner: "node-a:1", Seats: seatsOf("ceo"),
			Turn: func(context.Context, string, []*events.Event) queue.Result { return queue.Ack() },
		})
		if err != nil {
			t.Fatalf("node.New: %v", err)
		}
		ceo, lease := seat("ceo"), coord.Lease{Resource: coord.SeatResource(seatID("ceo")), Epoch: 1}
		if err := n.OnAcquire(t.Context(), ceo, lease); err != nil {
			t.Fatalf("OnAcquire: %v", err)
		}
		if got := q.PauseHolds(inbox("ceo"), inboxGroup("ceo")); !slices.Equal(got, []string{node.HoldSeatStarting}) {
			t.Fatalf("the seat attached under the holds %v, want its start's alone", got)
		}
		n.OnEstablished(t.Context(), ceo, lease)
		if got := q.PauseHolds(inbox("ceo"), inboxGroup("ceo")); len(got) != 0 {
			t.Errorf("the seat is established and its mailbox still held under %v", got)
		}
		if err := q.Stop(t.Context()); err != nil {
			t.Errorf("queue.Stop: %v", err)
		}
	})
}

// lateLift is the twin with a starting seat's lift kept back at the first thing it
// asks the queue, until the case lets it go.
type lateLift struct {
	*qmem.Queue
	lifting atomic.Bool
	asked   chan struct{}
	let     chan struct{}
	lifted  chan queue.Attachment
}

func (q *lateLift) Attachment(ctx context.Context, topic, group string) (queue.Attachment, error) {
	if q.lifting.CompareAndSwap(true, false) {
		q.asked <- struct{}{}
		<-q.let
	}
	return q.Queue.Attachment(ctx, topic, group)
}

func (q *lateLift) ResumeTopic(ctx context.Context, topic, group string, at queue.Attachment, reason string) error {
	if q.lifting.CompareAndSwap(true, false) {
		q.asked <- struct{}{}
		<-q.let
	}
	defer func() { q.lifted <- at }()
	return q.Queue.ResumeTopic(ctx, topic, group, at, reason)
}

// A LIFT THAT COMES LATE LIFTS NOTHING OF THE SEAT'S NEXT START HERE. The hold is the
// attachment's, and the seat may have been given back and taken again since.
//
// Mutation: ask the queue for the attachment as the lift is made.
func TestALateLiftLeavesTheSeatsNextStartHeld(t *testing.T) {
	t.Parallel()
	q := &lateLift{Queue: qmem.New(), asked: make(chan struct{}), let: make(chan struct{}), lifted: make(chan queue.Attachment, 8)}
	if err := q.Start(t.Context()); err != nil {
		t.Fatalf("queue.Start: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	n, err := node.New(node.Config{
		Queue: q, Coord: &coordmem.Backend{}, NodeID: "node-a", Owner: "node-a:1", Seats: seatsOf("ceo"),
		Turn: func(context.Context, string, []*events.Event) queue.Result { return queue.Ack() },
	})
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	// THE HOOKS BY HAND, in the order the seat host calls them.
	ceo, lease := seat("ceo"), coord.Lease{Resource: coord.SeatResource(seatID("ceo")), Epoch: 1}
	if err := n.OnAcquire(t.Context(), ceo, lease); err != nil {
		t.Fatalf("OnAcquire: %v", err)
	}
	q.lifting.Store(true)
	established := make(chan struct{})
	go func() {
		defer close(established)
		n.OnEstablished(t.Context(), ceo, lease)
	}()
	if _, ok := comes(t, "the first start's lift", q.asked); !ok {
		return
	}
	if err := n.OnRelease(t.Context(), ceo, lease, seathost.ReasonDrain); err != nil {
		t.Fatalf("OnRelease: %v", err)
	}
	lease.Epoch++
	if err := n.OnAcquire(t.Context(), ceo, lease); err != nil {
		t.Fatalf("OnAcquire again: %v", err)
	}
	next, err := q.Attachment(t.Context(), inbox("ceo"), inboxGroup("ceo"))
	if err != nil {
		t.Fatalf("Attachment: %v", err)
	}
	close(q.let)
	comes(t, "the first start's hook to return", established)
	if first, ok := comes(t, "the first start's lift to be made", q.lifted); ok && first == next {
		t.Errorf("the first start's lift named the attachment of the next, %v", next)
	}
	if got := q.PauseHolds(inbox("ceo"), inboxGroup("ceo")); !slices.Equal(got, []string{node.HoldSeatStarting}) {
		t.Errorf("the next start's holds are %v once the first start's lift came, want its own still there", got)
	}
}
