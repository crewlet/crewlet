package node_test

// The fleet suite. This is the architecture's proof, and it is deliberately
// not a unit test of anything: it runs TWO real nodes against ONE broker and
// ONE coordination store, and asserts the five properties seat ownership
// exists to provide.
//
// Every property here has failed at least once, and each failure was invisible
// from a single node — which is why this suite runs two.

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	coordkv "github.com/crewlet/crewlet/internal/coord/kv"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/jetstreamtest"
	qmem "github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// trigger is the event a seat's turn runs for.
type trigger struct {
	Work string `json:"work"`
}

func (trigger) EventType() string { return "test.trigger" }

func init() { events.Register[trigger]() }

// fleetTTL is short so a suite run does not wait out production timings. The
// behaviours are the same at any scale; the numbers themselves are pinned by
// the measurement harnesses in the backend packages.
const fleetTTL = 2 * time.Second

// --- the two substrates ---------------------------------------------------
//
// The suite runs against BOTH the in-memory twins and the real embedded
// stack. "The same suite passes on the twin" is itself an exit criterion: a
// twin that models the broker wrongly must fail here rather than certify a
// bug in CI.

type substrate struct {
	name  string
	build func(t *testing.T) (mkQueue func(t *testing.T) queue.EventQueue, backend coord.Backend)
}

func substrates() []substrate { return substratesLeasing(fleetTTL) }

// substratesLeasing is the substrates for a case whose leases last ttl: a store forgets
// a lease that long after its last renewal, whatever the node that holds it asked for.
func substratesLeasing(ttl time.Duration) []substrate {
	return []substrate{
		{
			name: "twin",
			build: func(t *testing.T) (func(*testing.T) queue.EventQueue, coord.Backend) {
				broker := qmem.NewBroker()
				backend := &coordmem.Backend{}
				return func(t *testing.T) queue.EventQueue {
					q := broker.Client()
					if err := q.Start(t.Context()); err != nil {
						t.Fatalf("queue.Start: %v", err)
					}
					t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
					return q
				}, backend
			},
		},
		{
			name: "embedded",
			build: func(t *testing.T) (func(*testing.T) queue.EventQueue, coord.Backend) {
				srv, err := jetstream.StartServer(t.Context(), jetstream.Config{
					FetchWait:  25 * time.Millisecond,
					NakDelay:   25 * time.Millisecond,
					NakCeiling: 50 * time.Millisecond,
					AckWait:    2 * time.Second,
				})
				if err != nil {
					t.Fatalf("StartServer: %v", err)
				}
				t.Cleanup(srv.Shutdown)

				admin, err := srv.Client(t.Context())
				if err != nil {
					t.Fatalf("admin client: %v", err)
				}
				t.Cleanup(func() { _ = admin.Stop(context.WithoutCancel(t.Context())) })

				// SOLO, because the broker under this substrate is: one
				// server with no peers, provisioned exactly as the engine
				// provisions a single node (clusteredStream is false there).
				// The cluster substrate below is the one that says Clustered.
				backend, err := coordkv.Open(t.Context(), admin.JetStream(), admin.JetStream(),
					coordkv.Config{TTL: ttl, Reach: coordkv.InProcess})
				if err != nil {
					t.Fatalf("coord kv: %v", err)
				}
				return func(t *testing.T) queue.EventQueue {
					q, err := srv.Client(t.Context())
					if err != nil {
						t.Fatalf("client: %v", err)
					}
					t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
					return q
				}, backend
			},
		},
		{
			// The production fleet topology, and the only substrate that
			// exercises the mechanisms a fleet actually depends on:
			// replication, quorum, leader election, placement. Its
			// clients connect to DIFFERENT members, as separate
			// processes would — a suite where every node talks to one
			// server proves nothing about the cluster.
			//
			// Slow to stand up (cluster formation, then quorum writes).
			// The substrates run side by side, each case on a fleet of its
			// own, so a failure on the twin or the single server — the
			// same failure — still reports before this one has formed.
			name: "cluster",
			build: func(t *testing.T) (func(*testing.T) queue.EventQueue, coord.Backend) {
				c := jetstreamtest.StartCluster(t, 3, jetstream.Config{
					FetchWait:  25 * time.Millisecond,
					NakDelay:   25 * time.Millisecond,
					NakCeiling: 50 * time.Millisecond,
					AckWait:    2 * time.Second,
				})
				admin := c.Client(t, 0)
				// CLUSTERED, because the broker under this substrate is:
				// without it the buckets are provisioned on the SOLO budget
				// against a three-member metadata group.
				backend, err := coordkv.Open(t.Context(), admin.JetStream(), admin.JetStream(), coordkv.Config{
					TTL: ttl, Replicas: len(c.Servers), Clustered: true, Reach: coordkv.InProcess,
				})
				if err != nil {
					t.Fatalf("coord kv: %v", err)
				}
				// Round-robin over the members, so consecutive nodes in a
				// test land on different servers.
				var next atomic.Int64
				return func(t *testing.T) queue.EventQueue {
					i := int(next.Add(1)-1) % len(c.Servers)
					return c.Client(t, i)
				}, backend
			},
		},
	}
}

// --- harness --------------------------------------------------------------

// fleet is a company plus the nodes running it.
type fleet struct {
	t       *testing.T
	seats   []string
	mkQueue func(*testing.T) queue.EventQueue
	backend coord.Backend

	// pinned constrains a seat's placement, under mu: a case may send a seat
	// elsewhere with the fleet running, as an applied revision does.
	pinned map[string]placement.SeatPlacement

	// holdOnAcquire names the pause holds every node's seat preparation
	// ([node.Config.SeatReady]) takes on a seat's mailbox, for the
	// attachment the node hands it, for the cases about a seat a person
	// paused. Set before any node starts.
	holdOnAcquire func(seat uuid.UUID) []string

	// during, when set, runs inside every turn before it is recorded, under
	// the turn's own context, for the cases about what happens to a seat with
	// a turn at work. Set before any node starts.
	during func(ctx context.Context, node, handle string)

	// queues is each started node's own broker client, by node id: a pause
	// hold lives on the client that took it.
	queues map[string]queue.EventQueue

	mu    sync.Mutex
	turns []turnRecord
}

// turnRecord is one turn a node ran, so the suite can assert WHICH node did
// what — the fact a single-node test can never see.
type turnRecord struct {
	node   string
	handle string
	work   []string
}

func newFleet(t *testing.T, sub substrate, seats ...string) *fleet {
	mk, backend := sub.build(t)
	return &fleet{t: t, seats: seats, mkQueue: mk, backend: backend}
}

func (f *fleet) seatList() []placement.Seat {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]placement.Seat, len(f.seats))
	for i, h := range f.seats {
		out[i] = placement.Seat{ID: seatID(h), Handle: h, Placement: f.pinned[h]}
	}
	return out
}

// pin sends a seat to one node alone: one that is not in the fleet, so that it
// stays unclaimed, or another than the one that holds it, so that it moves.
func (f *fleet) pin(handle, node string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pinned == nil {
		f.pinned = map[string]placement.SeatPlacement{}
	}
	f.pinned[handle] = placement.SeatPlacement{Node: node}
}

// seatReady is a node's [node.Config.SeatReady] on q: the holds holdOnAcquire
// names, each taken for the attachment the acquisition hands it, as the
// engine's preparation takes a person's pause hold. Nil without holdOnAcquire.
func (f *fleet) seatReady(q queue.EventQueue) func(context.Context, placement.Seat, coord.Lease, queue.Attachment) error {
	if f.holdOnAcquire == nil {
		return nil
	}
	return func(ctx context.Context, s placement.Seat, _ coord.Lease, at queue.Attachment) error {
		for _, hold := range f.holdOnAcquire(s.ID) {
			if err := q.PauseTopic(ctx, inbox(s.Handle), inboxGroup(s.Handle), at, hold); err != nil {
				return err
			}
		}
		return nil
	}
}

// start brings up a node and returns it.
func (f *fleet) start(id string) *node.Node {
	f.t.Helper()
	q := f.mkQueue(f.t)
	f.mu.Lock()
	if f.queues == nil {
		f.queues = map[string]queue.EventQueue{}
	}
	f.queues[id] = q
	f.mu.Unlock()

	n, err := node.New(node.Config{
		Queue:             q,
		Coord:             f.backend,
		NodeID:            id,
		Owner:             id + ":1",
		Seats:             f.seatList,
		LeaseTTL:          fleetTTL,
		HeartbeatInterval: fleetTTL / 4,
		SweepInterval:     fleetTTL / 8,
		SeatReady:         f.seatReady(q),
		Turn: func(ctx context.Context, handle string, evs []*events.Event) queue.Result {
			if f.during != nil {
				f.during(ctx, id, handle)
			}
			work := make([]string, len(evs))
			for i, e := range evs {
				if p, ok := events.DataAs[*trigger](e); ok {
					work[i] = p.Work
				}
			}
			f.mu.Lock()
			f.turns = append(f.turns, turnRecord{node: id, handle: handle, work: work})
			f.mu.Unlock()
			return queue.Ack()
		},
	})
	if err != nil {
		f.t.Fatalf("node.New(%s): %v", id, err)
	}
	if err := n.Start(f.t.Context()); err != nil {
		f.t.Fatalf("node.Start(%s): %v", id, err)
	}
	f.t.Cleanup(func() { n.Stop(context.WithoutCancel(f.t.Context())) })
	return n
}

// ensureMailboxes creates every seat's subscription with nothing attached.
//
// Deliberately explicit in the suite: a test that let attachment create the
// subscription would never exercise a mailbox that nobody has attached to.
//
// It used to say the engine did this behind a singleton duty. Nothing did —
// EnsureSubscription had no caller anywhere outside this file — and the suite
// doing it by hand is exactly why nobody noticed. [node.Node.EnsureMailboxes]
// does it now, for every seat in the company, which is what
// an_unplaceable_seat_still_retains_its_mail below certifies.
func (f *fleet) ensureMailboxes() {
	f.t.Helper()
	q := f.mkQueue(f.t)
	for _, h := range f.seats {
		if _, err := q.EnsureSubscription(f.t.Context(), inbox(h), inboxGroup(h)); err != nil {
			f.t.Fatalf("EnsureSubscription(%s): %v", h, err)
		}
	}
}

func (f *fleet) send(handle string, work ...string) {
	f.t.Helper()
	q := f.mkQueue(f.t)
	for _, w := range work {
		if err := f.publish(q, handle, w); err != nil {
			f.t.Fatalf("Publish(%s, %s): %v", handle, w, err)
		}
	}
}

// sendBeside sends an item whose turn the case keeps at work, off the test
// goroutine: the in-memory broker runs a turn inside the publish that brings
// it. What it returns waits for that publish, for once the turn may end.
func (f *fleet) sendBeside(handle, work string) (sent func()) {
	f.t.Helper()
	q, published := f.mkQueue(f.t), make(chan error, 1)
	go func() { published <- f.publish(q, handle, work) }()
	return func() {
		f.t.Helper()
		if err := <-published; err != nil {
			f.t.Errorf("Publish(%s, %s): %v", handle, work, err)
		}
	}
}

func (f *fleet) publish(q queue.EventQueue, handle, work string) error {
	ev := events.New(trigger{Work: work}, events.TraceContext{})
	ev.Payload = map[string]any{notify.PartitionField: "c/" + handle}
	return q.Publish(f.t.Context(), inbox(handle), ev)
}

func (f *fleet) records() []turnRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.turns)
}

// workSeen returns the work items handled for a seat, in the order handled.
func (f *fleet) workSeen(handle string) []string {
	var out []string
	for _, r := range f.records() {
		if r.handle == handle {
			out = append(out, r.work...)
		}
	}
	return out
}

// nodesThatRan returns which nodes ran a turn for a seat.
func (f *fleet) nodesThatRan(handle string) []string {
	seen := map[string]struct{}{}
	for _, r := range f.records() {
		if r.handle == handle {
			seen[r.node] = struct{}{}
		}
	}
	out := slices.Sorted(maps.Keys(seen))
	return out
}

// eventually polls until cond holds or the deadline passes.
//
// The budget is a MULTIPLE OF THE LEASE TTL, not a wall-clock number: every
// convergence waited on is counted in sweeps (TTL/8) and heartbeats (TTL/4), so
// a fixed number stops meaning the same thing when fleetTTL changes.
//
// 30x is deliberately generous, against this package's OWN load: cases run side
// by side (up to four, three-member clusters among them, all under the race
// detector) and a goroutine can lose the scheduler for whole seconds. It costs
// nothing on a pass: a holding condition returns on the next 20 ms poll, and
// only a failure waits the budget out.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * fleetTTL)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// --- the exit criteria ----------------------------------------------------

func TestFleet(t *testing.T) {
	t.Parallel()
	for _, sub := range substrates() {
		t.Run(sub.name, func(t *testing.T) {
			t.Parallel()
			t.Run("every_seat_is_owned_by_exactly_one_node", func(t *testing.T) {
				t.Parallel()
				f := newFleet(t, sub, "ceo", "cto", "pm", "eng")
				f.ensureMailboxes()
				a, b := f.start("node-a"), f.start("node-b")

				eventually(t, "both nodes to hold seats", func() bool {
					return len(a.Attached()) > 0 && len(b.Attached()) > 0
				})
				eventually(t, "every seat to be claimed", func() bool {
					return len(a.Attached())+len(b.Attached()) == len(f.seats)
				})

				// The property that matters is not the split, it is that
				// nothing is held twice: two nodes consuming one inbox is
				// the split brain every other guarantee rests on.
				held := append(append([]string{}, a.Attached()...), b.Attached()...)
				slices.Sort(held)
				if len(slices.Compact(slices.Clone(held))) != len(held) {
					t.Errorf("a seat is held by both nodes: %v", held)
				}
			})

			// A SEAT NOBODY CAN CLAIM STILL KEEPS ITS MAIL.
			//
			// A pinned seat (to a node that is down, or a label nobody has) is
			// attached by nobody for good. The sweep reports it unplaceable; its
			// mailbox must also keep the work, with a reader that any node made:
			// the harness does NOT pre-create mailboxes.
			t.Run("an_unplaceable_seat_still_retains_its_mail", func(t *testing.T) {
				t.Parallel()
				f := newFleet(t, sub, "ceo", "ghost")
				f.pin("ghost", "node-that-does-not-exist")
				a := f.start("node-a")

				eventually(t, "the claimable seat to be held", func() bool {
					return len(a.Attached()) == 1
				})
				if held := a.Attached(); held[0] != "ceo" {
					t.Fatalf("attached %v, want only the placeable seat", held)
				}
				broker := f.mkQueue(t)
				eventually(t, "the unplaceable seat's mailbox", func() bool {
					there, err := holdsMailbox(t.Context(), broker, inbox("ghost"), inboxGroup("ghost"))
					return err == nil && there
				})

				f.send("ghost", "w1", "w2")

				// Nothing runs it — that is the point, and correct. What
				// must be true is that the work is still THERE, so the seat
				// does its backlog the moment a matching node appears.
				if got := f.workSeen("ghost"); len(got) != 0 {
					t.Fatalf("an unplaceable seat ran %v", got)
				}
				b := f.start("node-that-does-not-exist")
				eventually(t, "the pinned seat to be claimed", func() bool {
					return len(b.Attached()) == 1
				})
				eventually(t, "the retained mail to be delivered", func() bool {
					return len(f.workSeen("ghost")) == 2
				})
			})

			// NOTHING THAT SENDS A WAKE ASKS FOR THE SEAT'S MAILBOX: one sent before any
			// node has made it is worked once, by whoever comes, ahead of what came after.
			//
			// Mutation: let go of a letter whose topic has no group, and it is never worked.
			t.Run("a_wake_sent_before_the_mailbox_is_worked_once", func(t *testing.T) {
				t.Parallel()
				f := newFleet(t, sub, "ceo")
				f.send("ceo", "early")
				f.start("node-a")
				f.send("ceo", "late")
				eventually(t, "the later wake to be worked", func() bool {
					return slices.Contains(f.workSeen("ceo"), "late")
				})
				if got, want := f.workSeen("ceo"), []string{"early", "late"}; !slices.Equal(got, want) {
					t.Fatalf("the seat worked %v, want %v", got, want)
				}
			})

			t.Run("a_trigger_reaches_only_the_owner", func(t *testing.T) {
				t.Parallel()
				f := newFleet(t, sub, "ceo", "cto")
				f.ensureMailboxes()
				f.start("node-a")
				f.start("node-b")
				eventually(t, "seats to settle", func() bool {
					return len(f.ownersSettled()) == 2
				})

				f.send("ceo", "w1")
				eventually(t, "the turn to run", func() bool {
					return len(f.workSeen("ceo")) == 1
				})

				// Exactly one node ran it. A fleet-wide consumer group
				// would let either node pick it up, and the seat would
				// have no memory continuity at all.
				if ran := f.nodesThatRan("ceo"); len(ran) != 1 {
					t.Errorf("the trigger ran on %v, want exactly one node", ran)
				}
			})

			t.Run("unclaimed_mail_survives_and_is_delivered_on_claim", func(t *testing.T) {
				t.Parallel()
				f := newFleet(t, sub, "ceo")
				// The subscription exists; nothing is attached to it. This
				// is an unowned seat, and its mail must wait.
				f.ensureMailboxes()
				f.send("ceo", "w1", "w2")

				// Nothing may have run: there was no owner.
				time.Sleep(200 * time.Millisecond)
				if got := f.workSeen("ceo"); len(got) != 0 {
					t.Fatalf("work ran with no owner: %v", got)
				}

				f.start("node-a")
				eventually(t, "the backlog to be delivered", func() bool {
					return len(f.workSeen("ceo")) == 2
				})
				if got := f.workSeen("ceo"); got[0] != "w1" || got[1] != "w2" {
					t.Errorf("backlog arrived as %v, want [w1 w2] — order was lost", got)
				}
			})

			t.Run("a_seats_mail_survives_the_whole_fleet_restarting", func(t *testing.T) {
				t.Parallel()
				// The stronger form of the previous criterion, and the one
				// a deploy actually performs: every node stops, so for a
				// while NOTHING holds the seat or consumes its subject,
				// and then a fresh fleet arrives. Mail published in that
				// gap must be there when it does.
				//
				// This is where an in-memory mailbox and a durable one
				// look different for the first time — a subscription that
				// only exists while a consumer is attached loses
				// everything here, and every earlier criterion still
				// passes.
				f := newFleet(t, sub, "ceo", "cto")
				f.ensureMailboxes()
				a, b := f.start("node-a"), f.start("node-b")
				eventually(t, "the fleet to settle", func() bool {
					return len(a.Attached())+len(b.Attached()) == 2
				})
				f.send("ceo", "before")
				eventually(t, "the first turn", func() bool {
					return len(f.workSeen("ceo")) == 1
				})

				// The whole fleet goes away, cleanly.
				stop := context.WithoutCancel(t.Context())
				a.Stop(stop)
				b.Stop(stop)
				eventually(t, "every seat to be unowned", func() bool {
					return len(f.ownersSettled()) == 0
				})

				// Published into a company with no engine running at all.
				f.send("ceo", "during-the-gap")
				time.Sleep(200 * time.Millisecond)
				if got := f.workSeen("ceo"); len(got) != 1 {
					t.Fatalf("work ran with the whole fleet down: %v", got)
				}

				// A fresh fleet, with node identities a redeploy would
				// produce rather than the ones that just left.
				f.start("node-c")
				f.start("node-d")
				eventually(t, "the new fleet to work the gap's mail", func() bool {
					return len(f.workSeen("ceo")) == 2
				})
				if got := f.workSeen("ceo"); got[1] != "during-the-gap" {
					t.Errorf("the restarted fleet saw %v, want during-the-gap second", got)
				}
				last := f.records()[len(f.records())-1]
				if last.node != "node-c" && last.node != "node-d" {
					t.Errorf("the post-restart turn ran on %s, want one of the new nodes", last.node)
				}
			})

			t.Run("a_handoff_preserves_the_seats_mail", func(t *testing.T) {
				t.Parallel()
				f := newFleet(t, sub, "ceo")
				f.ensureMailboxes()
				a := f.start("node-a")
				eventually(t, "node-a to hold the seat", func() bool {
					return len(a.Attached()) == 1
				})

				f.send("ceo", "w1")
				eventually(t, "the first turn", func() bool {
					return len(f.workSeen("ceo")) == 1
				})

				// node-a leaves the way a drain does: voluntarily, with
				// the mailbox handed back intact.
				a.Drain(context.WithoutCancel(t.Context()))
				eventually(t, "node-a to let the seat go", func() bool {
					return len(a.Attached()) == 0
				})

				// Work published while NOBODY owns the seat must still be
				// there when a successor arrives.
				f.send("ceo", "w2")
				b := f.start("node-b")
				eventually(t, "node-b to take the seat", func() bool {
					return len(b.Attached()) == 1
				})
				eventually(t, "the successor to run the pending work", func() bool {
					return len(f.workSeen("ceo")) == 2
				})

				if got := f.workSeen("ceo"); got[1] != "w2" {
					t.Errorf("after handoff the seat saw %v, want w2 second", got)
				}
				// And it ran on the successor, not on the node that left.
				last := f.records()[len(f.records())-1]
				if last.node != "node-b" {
					t.Errorf("the post-handoff turn ran on %s, want node-b", last.node)
				}
			})

			// A SEAT MOVES BETWEEN TURNS, NEVER UNDER ONE.
			//
			// The company sends ceo to node-b with a turn of its at work on
			// node-a. Released there and then, the seat's mailbox detaches and
			// the broker ends the turn it was delivering: node-b started the
			// work over, or dropped it where the turn had already written
			// outside the engine.
			//
			// Mutation: release without asking what is at work, and ceo is gone
			// from node-a while its turn runs.
			t.Run("a_seat_moves_once_its_turn_is_over", func(t *testing.T) {
				t.Parallel()
				f := newFleet(t, sub, "ceo", "cto")
				f.ensureMailboxes()
				finish := make(chan struct{})
				endTurns := sync.OnceFunc(func() { close(finish) })
				defer endTurns()
				var working, cut atomic.Int32
				f.during = func(ctx context.Context, node, _ string) {
					if node != "node-a" {
						return
					}
					working.Add(1)
					select {
					case <-finish:
					case <-ctx.Done():
						cut.Add(1)
					}
				}
				a := f.start("node-a")
				eventually(t, "node-a to hold both seats", func() bool {
					return len(a.Attached()) == 2
				})
				ceo, cto := f.sendBeside("ceo", "w1"), f.sendBeside("cto", "w1")
				eventually(t, "both turns to be at work", func() bool { return working.Load() == 2 })

				b := f.start("node-b")
				f.pin("ceo", "node-b")
				a.Host().Sweep(t.Context())
				if held := a.Attached(); len(held) != 2 || cut.Load() != 0 {
					t.Errorf("node-a is attached to %v with %d of its turns cut, want ceo "+
						"kept until its turn is over", held, cut.Load())
				}

				endTurns()
				ceo()
				cto()
				eventually(t, "node-b to take the seat given up", func() bool {
					return slices.Equal(b.Attached(), []string{"ceo"}) && slices.Equal(a.Attached(), []string{"cto"})
				})
				// A SECOND ITEM EACH, worked after everything a seat still had:
				// a turn started over would stand between the two.
				f.send("ceo", "w2")
				f.send("cto", "w2")
				for _, handle := range f.seats {
					eventually(t, handle+"'s second turn", func() bool {
						return slices.Contains(f.workSeen(handle), "w2")
					})
					if got := f.workSeen(handle); !slices.Equal(got, []string{"w1", "w2"}) {
						t.Errorf("%s worked %v, want each item once", handle, got)
					}
				}
				if got := cut.Load(); got != 0 {
					t.Errorf("%d turns were ended by their seat's release", got)
				}
			})

			t.Run("a_drain_under_an_expired_deadline_still_returns_the_leases", func(t *testing.T) {
				t.Parallel()
				// Drain's own doc invites a caller to bound it with a
				// deadline, and then handed that context to step 3 — the
				// step whose entire purpose is giving the leases back. An
				// expired one made the release a no-op, so every seat sat
				// dark for a full TTL: the exact cost the step exists to
				// avoid, paid precisely when a caller took the advice.
				//
				// Latent only because every caller in the tree, this
				// suite included, passes WithoutCancel.
				f := newFleet(t, sub, "ceo")
				f.ensureMailboxes()
				a := f.start("node-a")
				eventually(t, "node-a to hold the seat", func() bool {
					return len(a.Attached()) == 1
				})

				expired, cancel := context.WithCancel(t.Context())
				cancel()
				a.Drain(expired)

				// SYNCHRONOUSLY, straight off the coordination store, and
				// deliberately not through eventually(): an unreleased
				// lease lapses on its own after one TTL, so any wait long
				// enough to be reliable is also long enough to hide the
				// bug. The whole value of the give-back is that the seat
				// is free the instant the drain returns.
				if owned := f.ownersSettled(); len(owned) != 0 {
					t.Fatalf("the drain returned no leases: %v still owned, so a "+
						"successor must wait out a full TTL before it can claim", owned)
				}
				// The presence too, given back first: left to lapse, it has
				// peers dividing the seats by a node that will never claim
				// again for a TTL.
				presence, err := f.backend.Get(t.Context(), coord.NodeResource("node-a"))
				if err != nil {
					t.Fatalf("reading node-a's presence: %v", err)
				}
				if presence != nil {
					t.Fatalf("node-a's presence is still held by %s after the drain: "+
						"it was given back on the expired deadline", presence.Owner)
				}
				eventually(t, "node-a to let the seat go", func() bool {
					return len(a.Attached()) == 0
				})
			})

			t.Run("a_node_that_lost_its_lease_starts_no_turn", func(t *testing.T) {
				t.Parallel()
				// A node PARTITIONED FROM THE STORE, not a peer robbing a live
				// holder: node-a's renewals fail, its lease lapses, node-b claims
				// the seat, and node-a stays ATTACHED to a mailbox it no longer
				// owns. A renew ERROR keeps the seat (an unreachable store proves
				// nothing), so ownership freshness, not the consumer, must stop it.
				// TWO defences: OnAdmission quiesces the mailbox, MayStart refuses
				// a turn that arrives anyway. This case sits in the window where
				// the first must hold (published once node-a stopped admitting but
				// before its lease lapsed), the only one enterable
				// deterministically; MayStart is pinned in the seat package.
				f := newFleet(t, sub, "ceo")
				cut := &partitionable{Backend: f.backend}
				f.backend = cut

				a := f.start("node-a")
				eventually(t, "node-a to hold the seat", func() bool {
					return len(a.Attached()) == 1
				})
				f.ensureMailboxes()
				b := f.start("node-b")

				// From here node-a cannot prove it still owns the seat.
				// It KEEPS it — an unreachable store is not evidence of
				// anything — so what has to stop it working is
				// admission, not ownership.
				cut.isolate("node-a:1")
				eventually(t, "node-a to stop admitting work", func() bool {
					_, ok := a.Host().MayStart("ceo")
					return !ok
				})
				if len(a.Attached()) != 1 {
					t.Fatalf("node-a detached itself (attached=%v) — the case this "+
						"asserts about no longer arises", a.Attached())
				}

				// Published into a mailbox node-a is still consuming. If
				// attachment were what gated a turn, node-a would take
				// it right now.
				f.send("ceo", "w-after-loss")
				eventually(t, "node-b to take over the lapsed seat", func() bool {
					return len(b.Attached()) == 1
				})
				eventually(t, "the successor to run the work", func() bool {
					return len(f.workSeen("ceo")) >= 1
				})
				// Settle, so a late second delivery would be caught.
				time.Sleep(fleetTTL)

				if ran := f.nodesThatRan("ceo"); !slices.Equal(ran, []string{"node-b"}) {
					t.Errorf("the work ran on %v, want only node-b — node-a acted on a "+
						"seat whose lease it had lost", ran)
				}
				if got := f.workSeen("ceo"); len(got) != 1 {
					t.Errorf("the trigger was worked %d times (%v), want exactly once",
						len(got), got)
				}
			})
		})
	}
}

// ownersSettled reports the seats currently claimed by anyone.
func (f *fleet) ownersSettled() []string {
	var out []string
	for _, h := range f.seats {
		if l, err := f.backend.Get(f.t.Context(), coord.SeatResource(seatID(h))); err == nil && l != nil {
			out = append(out, h)
		}
	}
	return out
}

// partitionable wraps a coordination backend so ONE owner's renewals fail
// while every other call keeps working.
//
// That asymmetry is the point. A node cut off from the store is the only way
// a live seat actually changes hands under load, and it is not something the
// contract's own fault injector models: that one fails calls for everybody,
// which stalls the whole fleet rather than isolating a member of it.
//
// Renew is the single method it cuts. Failing reads too would be a different
// scenario — a node that cannot even find out what it holds — and failing
// TryAcquire would let the isolated node quietly re-claim the seat its peer
// had just taken, which is the outcome under test.
type partitionable struct {
	coord.Backend

	mu     sync.Mutex
	cutOff map[string]struct{}
}

// isolate makes every subsequent renewal by this owner report the store as
// unreachable, the way a network partition does.
func (p *partitionable) isolate(owner string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cutOff == nil {
		p.cutOff = map[string]struct{}{}
	}
	p.cutOff[owner] = struct{}{}
}

func (p *partitionable) Renew(
	ctx context.Context, resource, owner string, epoch int64, ttl time.Duration,
) (bool, error) {
	p.mu.Lock()
	_, cut := p.cutOff[owner]
	p.mu.Unlock()
	if cut {
		// An ERROR, never (false, nil): the contract reads false as "this
		// lease is definitively no longer yours", which would have the
		// node drop the seat immediately and skip the very window —
		// attached, unowned — this test exists to look at.
		return false, fmt.Errorf("%w: partitioned", coord.ErrUnavailable)
	}
	return p.Backend.Renew(ctx, resource, owner, epoch, ttl)
}
