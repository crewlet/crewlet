package node_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/queue"
	qmem "github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// A DRAIN WAITS FOR THE SEATS IT CUT TO BE GIVEN BACK, within its own bound.
//
// A cut seat leaves the held set at once, so the drain's release never reaches
// it: the claim taking it gives it back once its hook returns, and a drain
// returning earlier would report done while that teardown and lease give-back
// still ran. The hook honours its cut and is held unwinding until the drain
// returns, so the drain must spend its whole bound waiting; the bound's length
// decides nothing, since a drain that does not wait returns long before it.
//
// Mutation: drop the drain's wait for the seats it cut ([seat.Host.AwaitCut]),
// and the drain returns with its bound still running.
func TestADrainWaitsForTheSeatsItCutWithinItsBound(t *testing.T) {
	t.Parallel()
	const ttl = 3 * time.Second
	broker := qmem.NewBroker()
	client := func() queue.EventQueue {
		q := broker.Client()
		if err := q.Start(t.Context()); err != nil {
			t.Fatalf("queue.Start: %v", err)
		}
		t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
		return q
	}
	nodeQueue, publisher := client(), client()
	if _, err := publisher.EnsureSubscription(t.Context(), inbox("ceo"), inboxGroup("ceo")); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}

	var (
		company  atomic.Bool // the seat appears only once the node has started
		entered  = make(chan struct{})
		unwind   = make(chan struct{})
		cutOnce  sync.Once
		wasCut   atomic.Bool
		doneOnce sync.Once
		gaveBack = make(chan struct{})
	)
	n, err := node.New(node.Config{
		Queue: nodeQueue, Coord: &coordmem.Backend{},
		NodeID: "node-a", Owner: "node-a:1",
		Seats: func() []placement.Seat {
			if !company.Load() {
				return nil
			}
			return seats("ceo")
		},
		LeaseTTL: ttl, HeartbeatInterval: ttl / 4, SweepInterval: ttl / 8,
		Turn: func(context.Context, string, []*events.Event) queue.Result {
			return queue.Ack()
		},
		// A HOOK THAT HONOURS ITS CUT, then takes until unwind to return.
		SeatReady: func(ctx context.Context, _ placement.Seat, _ coord.Lease, _ queue.Attachment) error {
			cutOnce.Do(func() { close(entered) })
			<-ctx.Done()
			wasCut.Store(true)
			<-unwind
			return ctx.Err()
		},
		SeatDone: func(context.Context, placement.Seat) {
			doneOnce.Do(func() { close(gaveBack) })
		},
	})
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	if err := n.Start(t.Context()); err != nil {
		t.Fatalf("node.Start: %v", err)
	}
	t.Cleanup(func() { n.Stop(context.WithoutCancel(t.Context())) })
	// BEFORE THE STOP, so a case that fails below lets the hook return rather
	// than leaving the stop waiting on the claim that runs it.
	var unwound sync.Once
	t.Cleanup(func() { unwound.Do(func() { close(unwind) }) })

	company.Store(true)
	n.Host().Resweep()
	select {
	case <-entered:
	case <-time.After(3 * ttl): //fixedwait:liveness
		t.Fatal("the premise: the node never began taking the seat")
	}

	bound, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	n.Drain(bound)

	if bound.Err() == nil {
		t.Error("the drain returned with its bound still running while the seat it cut " +
			"was still being given back: it reported done beside a give-back in flight")
	}
	if !wasCut.Load() {
		t.Error("the drain did not cut the seat that was being taken")
	}
	select {
	case <-gaveBack:
		t.Error("the premise: the seat was given back inside the drain, so the case " +
			"proves nothing about a give-back the drain has to wait for")
	default:
	}

	unwound.Do(func() { close(unwind) })
	select {
	case <-gaveBack:
	case <-time.After(3 * ttl): //fixedwait:liveness
		t.Fatal("the seat the drain cut was never given back once its hook returned")
	}
	if held := n.Host().Held(); len(held) != 0 {
		t.Errorf("the node still holds %v after the cut seat was given back", held)
	}
}

// A DRAIN THAT STOPS WAITING ENDS ITS TURNS, AND HANDS THEIR SEATS ON ONCE THEY HAVE
// SETTLED, whichever road each turn came by: one left running works beside the next
// holder of its seat, which runs it again. One that doesn't end holds the drain up no
// longer than an interval.
//
// Mutation: don't cut the turns as the wait ends, and the one no delivery started runs
// on; don't wait for the cut ones, and their seats are given up under them.
func TestADrainThatStopsWaitingEndsItsTurnsFirst(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		settles bool
	}{
		{name: "the turns end as they are cut", settles: true},
		{name: "a turn ignores its cut"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				settle := make(chan struct{})
				var cut atomic.Int32
				work := func(ctx context.Context) {
					<-ctx.Done()
					cut.Add(1)
					<-settle
				}
				g := gatedFleet(t, 2, func(ctx context.Context, _ string, _ []*events.Event) queue.Result {
					work(ctx)
					return queue.Ack()
				}, "ceo", "cto")
				settled := sync.OnceFunc(func() { close(settle) })
				t.Cleanup(settled)
				g.send("ceo", "work")
				turn, release := admit(t.Context(), t, g.n, "cto")
				go func() {
					defer release()
					work(turn)
				}()
				synctest.Wait()
				if n := g.n.Unfinished(); n != 2 {
					t.Fatalf("the premise: %d turns run, want 2", n)
				}

				ctx, stopWaiting := context.WithCancel(t.Context())
				defer stopWaiting()
				drained := make(chan struct{})
				go func() {
					defer close(drained)
					g.n.Drain(ctx)
				}()
				synctest.Wait()
				if n := cut.Load(); n != 0 {
					t.Fatalf("%d turns were ended while the drain waits for them", n)
				}

				stopWaiting()
				synctest.Wait()
				if n := cut.Load(); n != 2 {
					t.Fatalf("%d of the 2 turns were ended as the drain stopped waiting", n)
				}
				if held := g.n.Host().Held(); len(held) != 2 {
					t.Errorf("the node holds %v with both cut turns still ending, want both seats", held)
				}
				if tc.settles {
					settled()
				}
				select {
				case <-drained:
				case <-time.After(time.Minute):
					t.Fatal("the drain never ended")
				}
				if held := g.n.Host().Held(); len(held) != 0 {
					t.Errorf("the node still holds %v after its drain", held)
				}
			})
		})
	}
}
