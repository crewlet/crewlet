// Package node wires the fleet layer into something runnable: a broker
// client, a coordination backend, and a seat host that owns which seats this
// process runs.
//
// It is deliberately thin. Everything interesting already lives in the
// packages it composes — the queue contract, the lease algebra, the placement
// math — and this is where they meet the one behaviour none of them can
// express alone: WHEN A SEAT IS ACQUIRED, ITS MAILBOX IS ATTACHED, and when
// it is released the mailbox is let go, in an order that never leaves a seat
// consuming work it no longer owns.
//
// That ordering is the whole point, and it is why the fleet suite exercises
// this package rather than the seat host directly. Every HOLD of the mailbox
// is taken for the attachment this acquisition makes: the attachment
// ([queue.Attachment]) is read FIRST and handed to the seat's preparation
// ([Config.SeatReady]), which takes whatever hold the mailbox must be attached
// under (a person's pause), and this node's own turn holds name it too, so a
// hold asked after the release's detach is refused rather than carried onto
// the next attachment.
//
// The second thing that belongs here for the same reason is that every seat in
// the COMPANY has a mailbox, whether or not this node will ever run it: the
// queue knows about subscriptions and nothing about seats, the seat host knows
// about seats and nothing about subscriptions. See [Node.EnsureMailboxes],
// which converges that rather than re-creating it.
//
// The third is the ADMISSION every turn on this node passes, whatever road it
// arrives by: [Node.AdmitTurn], which the mailbox's handler and the sandbox
// coordinator's resume both ask before they start one (ADR-0063): the seat
// owned fresh, a slot under node.max_concurrent, room under the seat's cap
// with no other turn of its conversation, no drain.
// TestEveryTurnStartIsAdmitted fails on a road to turn.Run that skips it.
//
// # Wakes
//
// A wake waits for its mailbox, so nothing that sends one asks whether the
// mailbox is there: the broker keeps a letter until the seat's one group has
// acked it, and a group made later starts at the oldest. One sent to a seat that
// has left the company gets no reader; the retirement sweep finds it by the letter
// and deletes it (internal/maintenance).
//
// # Drain
//
// [Node.BeginDrain] is [Node.Drain]'s first step alone, exported for a stop
// decided before the node has started, which cannot run a whole drain yet.
// Drain waits within its bound for every seat that step cut to be given back
// ([seat.Host.AwaitCut]): a cut seat is out of the held set, and its give-back
// must not run on beside the teardown.
package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/seat"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// TurnFunc runs one seat's turn for a batch of triggering events.
//
// It returns the queue outcome directly, so the decision a turn reaches about
// its delivery — done, failed, or "I have lost this seat" — travels back to
// the broker unchanged rather than being re-derived here.
type TurnFunc func(ctx context.Context, handle string, evs []*events.Event) queue.Result

// Config configures a node.
type Config struct {
	// Queue is this node's broker client. Required.
	Queue queue.EventQueue

	// Coord is the coordination backend. Required.
	Coord coord.Backend

	// Mailboxes records each agent seat's mailbox with the fleet BEFORE the
	// node creates it, so a mailbox whose seat later leaves the company can
	// be retired rather than retained for ever. Nil records nothing, which
	// is a node with no fleet store: there is no shared record to keep, and
	// nothing will ever retire what it creates.
	Mailboxes MailboxRegistry

	// NodeID is the stable node identity; Owner is this process
	// incarnation. Both required — see seat.Config for why they differ.
	NodeID string
	Owner  string

	// Seats returns the company's seats, read fresh each sweep.
	Seats func() []placement.Seat

	// Profile is what this node is: its roles and labels.
	Profile placement.NodeProfile

	// Loads is what each seat uses of a node on average, and Room what this node
	// has for them: what the seats are spread over the nodes by, see
	// [seat.Config].Loads and Room. Nil spreads them by number.
	Loads func(context.Context) (map[uuid.UUID]placement.Load, error)
	Room  func() placement.Load

	// Lacks is what this node's machine is without of what the seats need: see
	// [seat.Config].Lacks. Nil lacks nothing.
	Lacks func() []placement.Thing

	// Removed is whether somebody removed a node from the fleet: see [seat.Config].Removed.
	Removed func(node string) bool

	// Status is what this node is DOING, advertised to peers on the
	// presence heartbeat. Nil publishes none, which reads as "did not
	// say" rather than as an idle node.
	//
	// The beat bounds it, and an error means it did not answer: see
	// [seat.Config].Status.
	Status func(context.Context) (coord.NodeStatus, error)

	// GitBackground is what this node's git cache gives its background
	// work now, written on every beat beside the status and never in it:
	// see [seat.Config].GitBackground. Nil on a node without the gitlet role.
	GitBackground func() int64

	// PresenceClaimed is told each new epoch this node's presence is claimed
	// at: see [seat.Config].PresenceClaimed. Nil tells nobody.
	PresenceClaimed func(epoch int64)

	// RoleNeeded is whether the company needs a role at all right now,
	// asked by the fleet's unmanned-role check: see [seat.Config].RoleNeeded.
	// Nil needs every role.
	RoleNeeded func(placement.NodeRole) bool

	// Turn runs a seat's turn. Required.
	Turn TurnFunc

	// SeatReady runs as this node takes a seat, BEFORE its mailbox is
	// attached, and a failure refuses the seat. inbox is the attachment of
	// the seat's mailbox this acquisition makes ([queue.Attachment]), which
	// every hold is taken FOR until release: a hold taken here is in force when
	// the mailbox attaches, so a paused seat is attached already held.
	//
	// Before, because of the ordering OnAcquire enforces: a seat mid-detached-run
	// must have its runs recovered and its mail parked before anything can
	// deliver, or the first message starts a second turn beside a live executor.
	SeatReady func(ctx context.Context, seat placement.Seat, lease coord.Lease, inbox queue.Attachment) error

	// SeatsAdmitted reports whether this node may take on NEW seats right
	// now. Nil always admits. It gates the CLAIM only — see
	// [seat.Config.Ready] for why it is neither the seat list nor the
	// acquire hook.
	SeatsAdmitted func(ctx context.Context) bool

	// SeatsServiceable reports whether this node may KEEP the seats it
	// holds, and names what stopped it when the answer is no. Nil keeps
	// them. It is the opposite direction from SeatsAdmitted and fires on a
	// different class of fault — a node that cannot serve its seats' work
	// at all; see [seat.Config.Serviceable].
	SeatsServiceable func(ctx context.Context) (bool, string)

	// BrokerLink reports whether the broker answers this node: [seat.Config.BrokerLink].
	BrokerLink func() error

	// SeatAdmitted runs when a seat this node holds STARTS ADMITTING TURNS:
	// once its acquisition is established (mailbox attached, [seat.Host.MayStart]
	// yes), and again whenever a renew resumes a mailbox that had stopped: its
	// ownership could not be proven, or a delivery was deferred
	// ([Node.OnAdmission]).
	// Nil does nothing. It tells what was refused for want of an admitting seat
	// (the engine's: a recorded answer's resume) that the refusal has lifted,
	// and never fails anything. Handed THE WHOLE SEAT, as every seat hook is:
	// waiters are filed by id or handle, and resolving the other through a
	// company view that may have moved would be wrong.
	SeatAdmitted func(ctx context.Context, seat placement.Seat)

	// SeatTurns is how many turns a seat runs at once on this node, at most
	// one per conversation ([Node.AdmitTurn]): the engine's, from the seat's
	// sandbox.max_concurrent_runs, and math.MaxInt for a seat no number limits.
	// Nil, or an answer below one, is one.
	SeatTurns func(handle string) int

	// SeatTurnEnded runs when a turn admitted on a seat ([Node.AdmitTurn])
	// is released after another turn was refused behind it ([ErrSeatFull],
	// [ErrConversationBusy]),
	// so what was refused learns at that moment that it may try again. Not
	// for a release nobody waited behind. Nil does nothing. It never fails
	// anything: the turn is already over.
	//
	// The engine's is a recorded answer whose resume arrived while another
	// of the seat's turns was running, and waits for it to end rather than
	// re-checking on a timer.
	SeatTurnEnded func(handle string)

	// SeatDone runs after the mailbox is detached. It never fails a
	// release: the seat is already gone from this node, and its durable
	// state belongs to the store rather than to this process.
	SeatDone func(ctx context.Context, seat placement.Seat)

	// SeatPlaced runs once an acquired seat is established here, with the
	// lease of its tenure, and SeatReleased once a release's teardown is
	// proven, with the lease that ended and why: together, which node held
	// the seat when, so the time no node held it can be read back. Nil does
	// nothing; neither fails the claim or the release.
	SeatPlaced   func(ctx context.Context, seat placement.Seat, lease coord.Lease)
	SeatReleased func(ctx context.Context, seat placement.Seat, lease coord.Lease, reason seat.ReleaseReason)

	// Keeps is the seats a drain goes on holding once the node's turns are over, by handle, each
	// with how much work it is held for, for as long as there are any: every other is released
	// as soon as they are named, and so is one that is named no more. Nil keeps none.
	Keeps func(ctx context.Context) iter.Seq[map[string]int]

	// BatchOptions tunes inbox coalescing. Nil uses the defaults.
	BatchOptions *queue.BatchOptions

	// TurnHolds is what one turn of the seat holds of a conversation's mail, by the
	// seat's handle: the rest waits for the next. Nil holds whatever a drain brings.
	TurnHolds func(handle string) queue.TurnHolds

	// MaxConcurrent bounds how many turns this process runs at once
	// (Tier A `node.max_concurrent`). Zero takes [DefaultMaxConcurrent];
	// there is no unbounded — see [gate].
	MaxConcurrent int

	// LeaseTTL, HeartbeatInterval and SweepInterval override the seat
	// host's timings. Zero uses its defaults, which are the measured
	// production values; a test shrinks them so a fleet settles in
	// milliseconds rather than in tens of seconds.
	//
	// The TTL is not free to choose independently of the coordination
	// backend: a store whose expiry is bucket-wide can only honour one,
	// and a backend that silently accepted a different one would be lying
	// about when a lease expires. Configure both from the same value.
	LeaseTTL          time.Duration
	HeartbeatInterval time.Duration
	SweepInterval     time.Duration
}

// acksLoss is what a node asks of its queue about the connection every
// delivery is settled over: the jetstream backend's [jetstream.Queue.AcksLost],
// closed once that connection is closed for good.
//
// DECLARED HERE, by the one consumer, rather than on the queue contract: the
// memory twin settles nothing over a connection that can be lost, so it has
// nothing to promise and does not have this — and a queue that does not is one
// whose drain is never cut short, which is the true answer for it. Asked of
// the queue itself rather than handed in beside it, so the node cannot be
// given one queue's deliveries and another's signal.
type acksLoss interface {
	AcksLost() <-chan struct{}
}

// MailboxRegistry is the fleet record a node writes before it creates a seat's
// mailbox. Declared here, by the consumer; internal/maintenance implements it,
// beside the sweep that reads the record back.
type MailboxRegistry interface {
	// Register records that the seat's mailbox exists or is about to, and
	// returns once the node may create it. It may wait: a retirement of the
	// seat's previous mailbox that is still deleting it has to finish first,
	// or the subscription this node creates is deleted under it.
	//
	// THE WHOLE SEAT, because the record is filed under the id its mailbox
	// is named by and carries the handle as the label a person reads.
	Register(ctx context.Context, seat placement.Seat) error
}

// Node is one process's participation in a company.
type Node struct {
	cfg  Config
	log  *slog.Logger
	host *seat.Host

	// turns is the per-node concurrency gate every turn passes through.
	turns *gate

	// running is the turns each seat has admitted and not yet released, by
	// handle: up to its cap, one per conversation ([Node.AdmitTurn]).
	// Guarded by mu.
	running map[string]*seatTurns
	// admissions numbers the admissions that hold a seat's inbox, so each
	// holds it under a reason of its own ([HoldSeatTurn]).
	admissions atomic.Uint64
	// refusedBusy, where set, runs as a turn refused on a busy seat lets go
	// of mu, for a case that stands the seat's release in that moment.
	refusedBusy func(handle string)

	// acksLost is the queue's [acksLoss] signal, and nil — never closed —
	// for a queue without one.
	acksLost <-chan struct{}

	// cut is closed by a drain that stops waiting for the turns, and ends
	// every turn running then or started after. See [Node.Drain]. Never
	// closed otherwise — a drain that can wait, waits. A channel rather than
	// a context held here, because what it carries is one node-lifetime fact
	// and not a request's scope: each turn's own context stays the
	// delivery's, threaded in.
	cut     chan struct{}
	cutOnce sync.Once

	// kept is how much work a drain still holds seats for ([Config.Keeps]).
	kept atomic.Int64

	// attached records which seats this node currently consumes, so a
	// release detaches exactly what an acquire attached. Guarded because
	// the seat host calls hooks from its own goroutines.
	//
	// KEYED ON THE SEAT'S ID, as its lease and its mailbox are, with its
	// handle beside it for the diagnostics.
	mu       sync.Mutex
	attached map[uuid.UUID]string
	// inboxes is the attachment of each seat's mailbox this node is taking
	// or holds, from the start of its acquisition to its release's detach:
	// what this node's own holds on the mailbox are taken for
	// ([Node.holdInbox], [HoldSeatStarting]). Under mu.
	inboxes map[uuid.UUID]seatInbox

	// mail is what this node knows about the company's mailboxes, and the
	// convergence loop's own lifetime. See mailboxes.go.
	mail   *mailboxes
	loopMu sync.Mutex
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// seatInbox is a seat's mailbox as one acquisition of the seat attaches it.
type seatInbox struct {
	at queue.Attachment
	// reached is closed by the attachment's first delivery, which nothing holds
	// back any more.
	reached chan struct{}
}

// New builds a node.
func New(cfg Config) (*Node, error) {
	var errs []error
	if cfg.Queue == nil {
		errs = append(errs, errors.New("node: Queue is required"))
	}
	if cfg.Turn == nil {
		errs = append(errs, errors.New("node: Turn is required"))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}

	n := &Node{
		cfg:      cfg,
		log:      logging.Get("node").With("node_id", cfg.NodeID),
		attached: map[uuid.UUID]string{},
		inboxes:  map[uuid.UUID]seatInbox{},
		running:  map[string]*seatTurns{},
		mail:     newMailboxes(),
		turns:    newGate(cfg.MaxConcurrent),
		cut:      make(chan struct{}),
	}
	if q, ok := cfg.Queue.(acksLoss); ok {
		n.acksLost = q.AcksLost()
	}

	host, err := seat.New(seat.Config{
		Backend:           cfg.Coord,
		Owner:             cfg.Owner,
		NodeID:            cfg.NodeID,
		Seats:             cfg.Seats,
		Ready:             cfg.SeatsAdmitted,
		Serviceable:       cfg.SeatsServiceable,
		AtWork:            n.atWork,
		BrokerLink:        cfg.BrokerLink,
		Profile:           cfg.Profile,
		Loads:             cfg.Loads,
		Room:              cfg.Room,
		Lacks:             cfg.Lacks,
		Removed:           cfg.Removed,
		Status:            cfg.Status,
		GitBackground:     cfg.GitBackground,
		PresenceClaimed:   cfg.PresenceClaimed,
		RoleNeeded:        cfg.RoleNeeded,
		Hooks:             n,
		TTL:               cfg.LeaseTTL,
		HeartbeatInterval: cfg.HeartbeatInterval,
		SweepInterval:     cfg.SweepInterval,
	})
	if err != nil {
		return nil, fmt.Errorf("node: %w", err)
	}
	n.host = host
	return n, nil
}

// Host exposes the seat host, for callers that need to inspect ownership or
// drive a sweep directly.
func (n *Node) Host() *seat.Host { return n.host }

// ID is the STABLE node identity, the same across restarts. It is the
// stickiness hint a duty claim carries, so a restarted node tends to get its
// own duties back.
func (n *Node) ID() string { return n.cfg.NodeID }

// Owner is this process INCARNATION, which is what a lease is held under.
//
// Distinct from ID, and the distinction is load-bearing: two processes sharing
// an owner string would both believe they hold the same duty at the same
// epoch, which is the one way a fleet singleton becomes two.
func (n *Node) Owner() string { return n.cfg.Owner }

// Start begins claiming seats and consuming their mail.
//
// THE MAILBOXES BEFORE THE CLAIMING: attaching a claimed seat makes a missing one
// too, but without the record it is retired by ([Config.Mailboxes]). The loop that
// keeps them converged starts AFTER the host, because the first pass has already
// run here and a second one racing the host's own first sweep would buy nothing.
func (n *Node) Start(ctx context.Context) error {
	if err := n.cfg.Queue.Start(ctx); err != nil {
		return fmt.Errorf("node: start queue: %w", err)
	}
	n.EnsureMailboxes(ctx)
	n.host.Start(ctx)

	// The goroutine's lifetime belongs to this node: it is cancelled by
	// Stop and waited for there, so a stopped node is one that has
	// finished converging rather than one still holding a broker call.
	n.loopMu.Lock()
	defer n.loopMu.Unlock()
	if n.cancel != nil {
		return nil
	}
	loopCtx, cancel := context.WithCancel(ctx)
	n.cancel = cancel
	n.wg.Go(func() { n.converge(loopCtx) })
	return nil
}

// Stop gives up every seat and stops consuming.
func (n *Node) Stop(ctx context.Context) {
	// THE CONVERGENCE FIRST, and waited for: it talks to the broker, and
	// a pass still in flight while the host releases its seats would be
	// creating mailboxes for a company this process has stopped serving.
	n.stopConverging()

	// The seat host's own stop releases every held seat, and each release
	// detaches that seat's mailbox through OnRelease — so by the time this
	// returns the node consumes nothing.
	//
	// It does NOT stop the queue. A node is GIVEN its broker client, and
	// whoever opened it decides when it closes: the engine's backends stop
	// it in the one order that is correct (see engine.Backends.Close), and
	// a caller that lent the backends keeps them after the engine stops.
	// Stopping it here took the broker down through a layer that had no
	// way to know it was not the owner.
	n.host.Stop(ctx)
}

// stopConverging cancels the mailbox loop and waits for it.
//
// UNDER loopMu FOR THE WHOLE OF IT, including the wait: a WaitGroup may not be
// counted up from zero concurrently with a Wait, and [Node.Start] adds to this
// one under the same lock. The loop itself never takes it, so there is nothing
// for the wait to deadlock against — what it costs is that a Start racing a
// Stop queues behind it, which is the correct order for those two anyway.
func (n *Node) stopConverging() {
	n.loopMu.Lock()
	defer n.loopMu.Unlock()
	if n.cancel != nil {
		n.cancel()
		n.cancel = nil
	}
	n.wg.Wait()
}

// BeginDrain is [Node.Drain]'s first step alone: this node stops claiming,
// gives up its presence, and cuts every seat it is still taking
// ([seat.Host.BeginDrain]), and nothing waits for a turn or gives a seat back.
//
// EXPORTED FOR A STOP DECIDED BEFORE THE NODE HAS STARTED, which cannot run a
// whole drain yet: an engine cancelled during the seat host's first pass begins
// the drain here so the pass claims nothing more and cuts what it is
// establishing ([github.com/crewlet/crewlet/internal/engine.Engine.Start]).
//
// Its presence give-back is a step of the allowance the stop ctx carries, or of
// one this node's TTL begins ([seat.WithinStop]), shared with Drain's own.
func (n *Node) BeginDrain(ctx context.Context) {
	n.host.BeginDrain(seat.WithinStop(context.WithoutCancel(ctx), n.host.TTL()))
}

// drainLogInterval is how often a drain says how much work is left.
//
// It is a REPORTING cadence, not a deadline — see Drain for why there is no
// deadline — so it is sized for a human watching a deploy: often enough that
// the console does not look hung, rare enough that a ten-minute turn does not
// print a hundred lines.
const drainLogInterval = 10 * time.Second

// Drain is this node's graceful departure; it returns once its seats are
// handed back, the ones it cut while being taken included.
//  1. Stop claiming, give up presence ([Node.BeginDrain]); cut seats being taken.
//  2. Quiesce held seats: no NEW work, renewals continue so turns finish.
//  3. Once no handler or turn runs ([Node.waitInFlight]), release the seats (mailbox
//     intact, lease given back), each that [Config.Keeps] names once it doesn't; then
//     wait for each cut seat's give-back ([seat.Host.AwaitCut]), which no release reaches.
//
// Step 3 waits INDEFINITELY, bounded only by ctx: a turn parked mid-LLM-round makes
// progress a timer cannot see. One it stops waiting for is CUT: left running, it would
// work beside the next holder of its seat, which runs it again. NOTHING REVERSES A
// DRAIN: [Node.ResumeClaiming] has no production caller.
func (n *Node) Drain(ctx context.Context) {
	// THE STOP THIS DRAIN IS PART OF, free of ctx's cancellation. A caller's
	// deadline bounds the WAIT ALONE: presence and seat give-backs run on the
	// STOP'S ONE ALLOWANCE ([seat.StopBudget]), since an expired context there
	// lapses every seat on a full TTL, exactly when a caller passed a deadline.
	// The allowance is the caller's stop's, or one begun from this node's TTL
	// ([seat.WithinStop]): one heartbeat interval (15 s at 45 s), the largest
	// strictly inside the leases it races. Never a bound of the drain's own: a
	// second clock over the same give-backs could only agree or cut one short.
	stop := seat.WithinStop(context.WithoutCancel(ctx), n.host.TTL())
	n.BeginDrain(stop)

	// THE GATE FIRST, before the mailboxes quiesce. Quiescing stops NEW
	// deliveries, but a turn already delivered and parked behind a slot is
	// past that point — and it has not called a model or fired a side
	// effect, so it is the one kind of in-flight work that costs nothing
	// to abandon. Without this, a backlog admitted before the quiesce runs
	// full execute → review turns one after another through a
	// shutdown that waits for them indefinitely.
	n.turns.close()

	// Quiescing is what makes the wait terminate on a busy seat. Without
	// it the mailbox keeps feeding this node work for as long as its peers
	// keep publishing, and "wait until nothing is running" never comes
	// true. It is also the reversible verb — a drain that turns out to be
	// a shed can be undone, which PauseDelivery could not offer.
	for _, s := range n.host.HeldSeats() {
		if err := n.OnAdmission(ctx, s, false); err != nil {
			n.log.Warn("drain_quiesce_failed", "handle", s.Handle, "error", err)
		}
	}

	// THE WAIT ENDS THE MOMENT THE ACKS ARE LOST ([acksLoss]: the connection
	// every delivery is settled over, closed for good), before or during the
	// drain. No outcome can then be recorded, so the broker hands each delivery
	// to the next seat holder and finishing here would duplicate its side
	// effects: every running turn is CANCELLED (one-way: a later turn is
	// cancelled as it starts), seats released as usual. A lost coordination
	// connection alone does not cut: its acks still land. A watcher, not a check
	// per interval, as ten seconds of unrecorded side effects is too long. The
	// deferred cancel ends it.
	wait, endWait := context.WithCancel(ctx)
	defer endWait()
	if n.acksLost != nil {
		go func() {
			select {
			case <-n.acksLost:
				endWait()
			case <-wait.Done():
			}
		}()
	}

	for {
		remaining, err := n.waitInFlight(wait)
		if n.acksGone() {
			n.cutOnce.Do(func() { close(n.cut) })
			if remaining > 0 {
				n.log.Warn("drain_cut", "in_flight", remaining,
					"detail", "the queue's own broker connection is closed for "+
						"good, so nothing the running turns conclude can be "+
						"acknowledged and each would be run again by whichever "+
						"node takes its seat: they are cancelled rather than "+
						"waited for")
			}
			break
		}
		if err == nil && remaining == 0 {
			break
		}
		if err != nil || ctx.Err() != nil {
			n.log.Warn("drain_abandoned", "in_flight", remaining,
				"error", cmp.Or(context.Cause(ctx), err),
				"detail", "the turns still running are cancelled, and whichever node "+
					"takes each seat runs its turn again")
			n.cutOnce.Do(func() { close(n.cut) })
			// THEIR ACKS STILL LAND, so each cut turn is given one interval to end
			// and hand its delivery back: unsettled, it reaches the seat's next
			// holder only once its ack window has run out.
			if left, _ := n.waitInFlight(stop); left > 0 {
				n.log.Warn("drain_cut_turns_unsettled", "in_flight", left)
			}
			break
		}
		n.log.Info("drain_in_progress", "in_flight", remaining)
	}

	if n.cfg.Keeps != nil && !n.acksGone() {
		for kept := range n.cfg.Keeps(ctx) {
			work := 0
			for _, pieces := range kept {
				work += pieces
			}
			n.kept.Store(int64(work))
			n.host.ReleaseAll(stop, seat.ReasonDrain, slices.Collect(maps.Keys(kept))...)
		}
		n.kept.Store(0)
	}
	n.host.ReleaseAll(stop, seat.ReasonDrain)
	// BOUNDED BY ctx, as the wait for turns is: a cut hook that reads its
	// context returns at once, and its give-back is a step of the stop's
	// allowance, so only a hook that ignores its cut is waited for here, and
	// only for as long as the caller lets the drain run.
	giving := n.host.AwaitCut(ctx)
	if giving > 0 {
		n.log.Warn("drain_cut_seats_unsettled", "seats", giving, "error", ctx.Err(),
			"detail", "a seat cut while it was being taken is still being given "+
				"back by the claim that took it, whose acquire hook has not "+
				"returned since its cut; it is given back once that hook "+
				"returns, before this node's seat host stops")
	}
	n.log.Info("drain_complete", "still_held", len(n.host.Held())+giving)
}

// Unfinished is how much work this node has running: whichever is more of the two
// counts a drain waits for ([Node.waitInFlight]), since most turns are on both, and
// what it holds seats for after that ([Config.Keeps]).
func (n *Node) Unfinished() int {
	return max(n.cfg.Queue.InFlightCount(), n.turns.inFlight()) + int(n.kept.Load())
}

// waitInFlight waits up to one [drainLogInterval] for this node's work to end,
// and reports how much is left.
//
// TWO COUNTS, because neither covers the other. The queue's handlers are every
// delivery being worked, a turn among them or not (a control-topic event that
// starts none). The gate's slots are every turn ([Node.AdmitTurn]), whether a
// delivery started it or not: a recorded answer's retried resume runs on the
// sandbox coordinator's own timer and holds a slot and no handler. The slots
// are waited for once no handler is left, since a handler that admits a turn
// holds its slot no longer than itself. Each wait is one reporting interval,
// so a drain still logs at least that often.
func (n *Node) waitInFlight(ctx context.Context) (int, error) {
	handlers, err := n.cfg.Queue.WaitForHandlers(ctx, drainLogInterval)
	if err != nil || handlers > 0 {
		return handlers, err
	}
	return n.turns.waitIdle(ctx, drainLogInterval)
}

// --- seat.Hooks -----------------------------------------------------------

// OnAcquire attaches the seat's mailbox — LAST, after everything the first
// turn will need is ready.
//
// The order matters and is the reason this hook exists at all: a seat that
// receives work before its runtime is up runs its first turn against a
// half-built engine. Attaching last means the mailbox is the final thing to
// open, so the first event to arrive meets a seat that can serve it.
func (n *Node) OnAcquire(ctx context.Context, s placement.Seat, lease coord.Lease) error {
	handle := s.Handle
	inbox, group := topics.AgentInbox(s.ID), topics.AgentInboxGroup(s.ID)
	if inbox == "" {
		// A seat with no id has no mailbox. Refusing here rather than
		// attaching to a subject nobody publishes to is what keeps the
		// failure loud.
		return fmt.Errorf("node: seat %q has no inbox subject: it derives no "+
			"seat id, and a mailbox is named by the id", handle)
	}

	// THE ATTACHMENT THIS ACQUISITION MAKES, read first: every hold of the
	// mailbox from here, the seat's preparation's included, is taken for it,
	// so the queue refuses one that was decided while this node held the
	// seat before and asked after that holding's release, rather than carry
	// it onto this attachment.
	at, err := n.cfg.Queue.Attachment(ctx, inbox, group)
	if err != nil {
		return fmt.Errorf("node: read the attachment seat %q's mailbox is taken under: %w", handle, err)
	}
	reached := make(chan struct{})
	n.mu.Lock()
	n.inboxes[s.ID] = seatInbox{at: at, reached: reached}
	n.mu.Unlock()

	if n.cfg.SeatReady != nil {
		if err = n.cfg.SeatReady(ctx, s, lease, at); err != nil {
			// The seat is REFUSED rather than attached anyway: a seat
			// whose in-flight runs could not be recovered would take new
			// work beside an executor nothing is tracking.
			return fmt.Errorf("node: preparing seat %q: %w", handle, err)
		}
	}

	opts := n.cfg.BatchOptions
	if opts == nil {
		opts = queue.DefaultBatchOptions()
	}
	if n.cfg.TurnHolds != nil {
		opts = opts.Holding(n.cfg.TurnHolds(handle))
	}
	// NOTHING IS HANDED OVER BEFORE THE SEAT MAY RUN IT ([HoldSeatStarting]). A
	// seat given back before then drops the hold with its attachment
	// ([Node.OnRelease]).
	if err = n.cfg.Queue.PauseTopic(ctx, inbox, group, at, HoldSeatStarting); err != nil {
		return fmt.Errorf("node: hold seat %q's mailbox while the seat starts: %w", handle, err)
	}
	reach := sync.OnceFunc(func() { close(reached) })
	err = n.cfg.Queue.SubscribeBatch(ctx, inbox, group,
		func(ctx context.Context, evs []*events.Event) queue.Result {
			reach()
			return n.runTurn(ctx, handle, evs)
		},
		partitionKey,
		opts,
	)
	if err != nil {
		return fmt.Errorf("node: attach seat %q: %w", handle, err)
	}

	n.mu.Lock()
	n.attached[s.ID] = handle
	n.mu.Unlock()
	n.log.Info("seat_attached", "handle", handle, "epoch", lease.Epoch)
	return nil
}

// OnEstablished opens the seat's mailbox, now that the seat admits turns, and
// passes that on ([Config.SeatPlaced], [Config.SeatAdmitted]).
//
// THE MAIL FIRST: each of the two may wait for the broker, the engine's SeatPlaced
// for a publish's whole bound, and no turn needs either. A recorded answer whose
// resume SeatAdmitted starts holds the mailbox itself.
func (n *Node) OnEstablished(ctx context.Context, s placement.Seat, lease coord.Lease) {
	n.openInbox(ctx, s)
	if n.cfg.SeatPlaced != nil {
		n.cfg.SeatPlaced(ctx, s, lease)
	}
	if n.cfg.SeatAdmitted != nil {
		n.cfg.SeatAdmitted(ctx, s)
	}
}

// openInbox lifts [HoldSeatStarting] from the attachment the seat was taken with,
// and no other reason's hold. A seat released since has lost that attachment and
// the hold with it, and the lift lifts nothing of the next one.
//
// IT RETURNS ONCE THE MAILBOX IS OPEN, not once the mail that waited has been
// worked. A queue may run that on the caller, as the in-memory one does, and a turn
// there would hold up the claims behind it and keep the seat's lock. So the lift has
// a goroutine of its own, which outlasts this call only as that turn's.
func (n *Node) openInbox(ctx context.Context, s placement.Seat) {
	n.mu.Lock()
	box, taken := n.inboxes[s.ID]
	n.mu.Unlock()
	if !taken {
		return
	}
	lifted := make(chan struct{})
	go func() {
		defer close(lifted)
		err := n.cfg.Queue.ResumeTopic(context.WithoutCancel(ctx), topics.AgentInbox(s.ID),
			topics.AgentInboxGroup(s.ID), box.at, HoldSeatStarting)
		if err != nil && !errors.Is(err, queue.ErrNotLive) {
			n.log.Warn("seat_start_hold_not_lifted", "handle", s.Handle, "error", err)
		}
	}()
	select {
	case <-lifted:
	case <-box.reached:
	}
}

// runTurn is a mailbox delivery's turn, admitted as every turn on this node is
// ([Node.AdmitTurn]).
//
// A seat at its cap, or busy with the partition's conversation, is WAITED FOR,
// never refused, so its mail spends no delivery on it (see [Node.AdmitTurn]).
// Any other refusal DEFERS the delivery rather than failing it: the events are healthy and nothing has been done with them, so
// leaving them unacked hands them straight on, to the seat's successor, rather
// than waiting out a redelivery timer.
func (n *Node) runTurn(ctx context.Context, handle string, evs []*events.Event) queue.Result {
	ctx, release, err := n.AdmitTurn(mailboxTurn(ctx), handle, notify.ConversationIdentityOfAll(evs))
	if err != nil {
		cause := queue.DeferDraining
		if errors.Is(err, ErrSeatNotOwned) {
			cause = queue.DeferSeatMoved
		}
		return queue.Defer(cause, err.Error())
	}
	defer release()
	return n.cfg.Turn(ctx, handle, evs)
}

// OnRelease detaches the seat's mailbox.
//
// Reporting an error means the teardown could NOT be proven, and the seat
// host keeps the lease in response: a seat this process may still be
// consuming must not be handed to a peer.
func (n *Node) OnRelease(ctx context.Context, s placement.Seat, lease coord.Lease, reason seat.ReleaseReason) error {
	handle := s.Handle
	inbox, group := topics.AgentInbox(s.ID), topics.AgentInboxGroup(s.ID)
	if inbox == "" {
		return nil
	}
	// A queue that is NOT LIVE has torn the mailbox down already: it
	// consumes nothing, so the detach this hook exists to prove is proven.
	// Reading it as a failure would keep the lease on the one path where
	// this node is trying to hand the seat back — a drain — and strand the
	// seat for a full TTL. Through the contract's sentinel, never a
	// backend's own: nothing above internal/queue may know which is running.
	if _, err := n.cfg.Queue.Detach(ctx, inbox, group); err != nil && !errors.Is(err, queue.ErrNotLive) {
		return fmt.Errorf("node: detach seat %q: %w", handle, err)
	}

	n.mu.Lock()
	delete(n.attached, s.ID)
	delete(n.inboxes, s.ID)
	n.mu.Unlock()
	if n.cfg.SeatDone != nil {
		n.cfg.SeatDone(ctx, s)
	}
	if n.cfg.SeatReleased != nil {
		n.cfg.SeatReleased(ctx, s, lease, reason)
	}
	n.log.Info("seat_detached", "handle", handle, "reason", reason.String())
	return nil
}

// OnAdmission quiesces a seat's mailbox as its ownership becomes uncertain, and
// resumes a quiesced one behind every renew that proves it.
//
// This is the half that makes a store blip survivable. A node that cannot
// prove ownership stops taking NEW work but keeps the seat; when a renew
// succeeds again the consumer must be told to resume, or the seat stays
// owned, attached, and permanently deaf. A deferral quiesces it too, on its own
// ([queue.OutcomeDefer]), and nothing but the queue knows when, so the resume
// asks the queue. A mailbox that reads already is one local look: no request,
// no line, and no [Config.SeatAdmitted].
func (n *Node) OnAdmission(ctx context.Context, s placement.Seat, admitted bool) error {
	handle := s.Handle
	inbox, group := topics.AgentInbox(s.ID), topics.AgentInboxGroup(s.ID)
	if inbox == "" {
		return nil
	}
	var (
		changed bool
		err     error
	)
	if admitted {
		changed, err = n.cfg.Queue.Unquiesce(ctx, inbox, group)
	} else {
		changed, err = n.cfg.Queue.Quiesce(ctx, inbox, group)
	}
	// Same reading as OnRelease: a queue that is not live delivers nothing,
	// so an admission change against one has already taken effect.
	if err != nil && !errors.Is(err, queue.ErrNotLive) {
		return fmt.Errorf("node: set admission for %q: %w", handle, err)
	}
	if !changed {
		return nil
	}
	if !admitted {
		n.log.Debug("seat_inbox_stopped", "handle", handle)
		return nil
	}
	n.log.Info("seat_inbox_resumed", "handle", handle)
	// THE SAME EDGE AS AN ESTABLISHMENT, for whatever was refused while
	// ownership could not be proven — see [Config.SeatAdmitted].
	if n.cfg.SeatAdmitted != nil {
		n.cfg.SeatAdmitted(ctx, s)
	}
	return nil
}

// ResumeClaiming undoes [Node.Drain] for a node that is staying: it re-opens
// the gate, re-admits the quiesced seats and tells the host to claim again, in
// that order so no delivery arrives at a shut gate.
//
// NO PRODUCTION CALLER: [github.com/crewlet/crewlet/internal/engine.Reconciler]'s
// shed gates ADMISSION and never drains the node, and the engine's Drain is
// one-way (it latches a flag the HTTP surface refuses new work on), so a resume
// here would serve turns while its routes answer 503. Do not reach for it as
// though the engine used it.
//
// It is not the inverse of [Node.Stop]: Stop releases the seats; this is for a
// node that still holds them.
func (n *Node) ResumeClaiming(ctx context.Context) {
	n.turns.open()
	for _, s := range n.host.HeldSeats() {
		if err := n.OnAdmission(ctx, s, true); err != nil {
			n.log.Warn("resume_admit_failed", "handle", s.Handle, "error", err)
		}
	}
	n.host.ResumeClaiming(ctx)
}

// InFlightTurns is how many turns hold a concurrency slot right now.
func (n *Node) InFlightTurns() int { return n.turns.inFlight() }

// TurnsWaiting is how many turns are parked for a concurrency slot right now,
// because the node is at node.max_concurrent. A turn counts
// here from the moment it asks for a slot until it takes one or gives up.
func (n *Node) TurnsWaiting() int { return int(n.turns.waiting.Load()) }

// acksGone reports whether the queue's [acksLoss] signal has closed. A queue
// without one leaves the channel nil, which never has, and the default arm
// answers that.
func (n *Node) acksGone() bool {
	select {
	case <-n.acksLost:
		return true
	default:
		return false
	}
}

// Attached reports the seats this node currently consumes, by the handle each
// was attached under. Diagnostics and the fleet suite's "attached to exactly
// what I own" assertion read it.
func (n *Node) Attached() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Collect(maps.Values(n.attached))
}

// AttachedSeats reports the seats this node currently consumes, by id — the
// question a reader of a seat's state asks ("is this node's copy current?"),
// which must not depend on the handle the seat answered to when it arrived.
func (n *Node) AttachedSeats() []uuid.UUID {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Collect(maps.Keys(n.attached))
}

// partitionKey groups a seat's inbox into the batches one turn is given.
//
// [notify.KeyOf], not a copy: the field name and fallback prefix live in one
// place. THE PARTITION KEY is the merge unit, not the durable conversation
// identity ([notify.ConversationIdentityOf]): for a direct message it is
// deliberately finer, since a thread reply merged with unrelated top-level
// pings would name one of two reply targets.
//
// An event naming no conversation gets a key of its OWN, derived from its id,
// so it is never coalesced: merging two unrelated triggers loses one of them.
func partitionKey(ev *events.Event) string { return notify.KeyOf(ev) }
