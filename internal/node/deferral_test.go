package node_test

import (
	"context"
	"sync/atomic"
	"testing"

	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/queue"
	qmem "github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// quiescer is what both backends report of a stopped mailbox.
type quiescer interface {
	Quiescing(topic, group string) bool
}

// A SEAT WHOSE DELIVERY WAS DEFERRED READS AGAIN BEHIND A RENEW, WHENEVER THAT
// RENEW LANDS. The queue stops the mailbox once the handler has returned, so a
// renew that succeeds while the handler still runs finds it reading; the seat
// was then held, admitting turns, and deaf for the life of the process (#3434).
//
// Mutation: resume only a seat the host noted as unproven, and both are deaf.
func TestADeferredSeatReadsAgainWheneverTheRenewLands(t *testing.T) {
	for _, sub := range substrates()[:2] {
		for name, renewInside := range map[string]bool{
			"a_renew_behind_the_stop": false, "a_renew_before_the_stop": true,
		} {
			t.Run(sub.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				mkQueue, backend := sub.build(t)
				q := mkQueue(t)
				var (
					n     *node.Node
					turns atomic.Int64
				)
				n, err := node.New(node.Config{
					Queue: q, Coord: backend, NodeID: "node-a", Owner: "node-a:1",
					Seats:    func() []placement.Seat { return seats("ceo") },
					LeaseTTL: fleetTTL, HeartbeatInterval: fleetTTL / 4, SweepInterval: fleetTTL / 8,
					Turn: func(ctx context.Context, _ string, _ []*events.Event) queue.Result {
						if turns.Add(1) > 1 {
							return queue.Ack()
						}
						if renewInside {
							n.Host().Heartbeat(ctx)
						}
						return queue.Defer(queue.DeferSeatMoved, "refused once")
					},
				})
				if err != nil {
					t.Fatalf("node.New: %v", err)
				}
				if err := n.Start(t.Context()); err != nil {
					t.Fatalf("node.Start: %v", err)
				}
				t.Cleanup(func() { n.Stop(context.WithoutCancel(t.Context())) })
				within(t, "the seat to attach", func() bool { return len(n.Attached()) == 1 })

				if err := (&fleet{t: t}).publish(q, "ceo", "w1"); err != nil {
					t.Fatalf("Publish: %v", err)
				}
				within(t, "the deferred delivery to come back", func() bool { return turns.Load() == 2 })
			})
		}
	}
}

// A RENEW OPENS NO MAILBOX SOMETHING ELSE CLOSED: a pause hold is another
// subsystem's (a person's pause, a park, a running executor), and a drain stops
// its seats for good while their turns finish and their leases are still renewed.
//
// Mutations: have Unquiesce lift the holds, and the held seat takes its mail;
// drop the drain from [seat.Host]'s condition, and the draining mailbox reads.
func TestARenewOpensNoMailboxSomethingElseClosed(t *testing.T) {
	t.Parallel()
	type rig struct {
		n     *node.Node
		q     *qmem.Queue
		turns atomic.Int64
		at    queue.Attachment
	}
	start := func(t *testing.T, turn func(r *rig, ctx context.Context) queue.Result) *rig {
		q := qmem.NewBroker().Client()
		if err := q.Start(t.Context()); err != nil {
			t.Fatalf("queue.Start: %v", err)
		}
		t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
		r := &rig{q: q}
		n, err := node.New(node.Config{
			Queue: q, Coord: &coordmem.Backend{}, NodeID: "node-a", Owner: "node-a:1",
			Seats:    func() []placement.Seat { return seats("ceo") },
			LeaseTTL: fleetTTL, HeartbeatInterval: fleetTTL / 4, SweepInterval: fleetTTL / 8,
			Turn: func(ctx context.Context, _ string, _ []*events.Event) queue.Result {
				r.turns.Add(1)
				return turn(r, ctx)
			},
		})
		if err != nil {
			t.Fatalf("node.New: %v", err)
		}
		r.n = n
		if err := n.Start(t.Context()); err != nil {
			t.Fatalf("node.Start: %v", err)
		}
		t.Cleanup(func() { n.Stop(context.WithoutCancel(t.Context())) })
		within(t, "the seat to attach", func() bool { return len(n.Attached()) == 1 })
		if r.at, err = q.Attachment(t.Context(), inbox("ceo"), inboxGroup("ceo")); err != nil {
			t.Fatalf("Attachment: %v", err)
		}
		return r
	}
	renews := func(t *testing.T, r *rig) {
		for range 3 {
			r.n.Host().Heartbeat(t.Context())
		}
	}

	t.Run("a_pause_hold", func(t *testing.T) {
		t.Parallel()
		r := start(t, func(r *rig, ctx context.Context) queue.Result {
			if r.turns.Load() > 1 {
				return queue.Ack()
			}
			if err := r.q.PauseTopic(ctx, inbox("ceo"), inboxGroup("ceo"), r.at, "parked"); err != nil {
				t.Errorf("PauseTopic: %v", err)
			}
			return queue.Defer(queue.DeferParked, "parked")
		})
		if err := (&fleet{t: t}).publish(r.q, "ceo", "w1"); err != nil {
			t.Fatalf("Publish: %v", err)
		}
		renews(t, r)
		if got := r.turns.Load(); got != 1 {
			t.Fatalf("%d turns ran on a held mailbox, want the one that took the hold", got)
		}
		if err := r.q.ResumeTopic(t.Context(), inbox("ceo"), inboxGroup("ceo"), r.at, "parked"); err != nil {
			t.Fatalf("ResumeTopic: %v", err)
		}
		within(t, "the mail once the hold is lifted", func() bool { return r.turns.Load() == 2 })
	})

	t.Run("a_drain", func(t *testing.T) {
		t.Parallel()
		started, finish := make(chan struct{}), make(chan struct{})
		r := start(t, func(*rig, context.Context) queue.Result {
			close(started)
			<-finish
			return queue.Ack()
		})
		published, drained := make(chan error, 1), make(chan struct{})
		go func() { published <- (&fleet{t: t}).publish(r.q, "ceo", "w1") }()
		<-started
		go func() { defer close(drained); r.n.Drain(t.Context()) }()
		stopped := func() bool { return quiescer(r.q).Quiescing(inbox("ceo"), inboxGroup("ceo")) }
		within(t, "the drain to stop the mailbox", stopped)
		renews(t, r)
		if !stopped() {
			t.Error("a renew opened the mailbox of a draining node")
		}
		close(finish)
		if err := <-published; err != nil {
			t.Fatalf("Publish: %v", err)
		}
		<-drained
	})
}
