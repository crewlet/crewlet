// Package memory implements the EventQueue contract in one process.
//
// This backend is a SEMANTIC TWIN of a real broker, not a convenience stub,
// because it is the backend every unit test runs on: a divergence here does not
// merely fail to catch a bug, it actively certifies one.
//
// Three properties carry that weight, and each replaced an incident:
//
//   - A (topic, group) pair is a DURABLE SUBSCRIPTION. It exists whether or not
//     anything is attached, retains events published while nothing is, and
//     replays them in order when a consumer attaches. Seat ownership rests
//     entirely on that — a seat between owners must hold its mail, not lose it.
//     A letter published to a mailbox before its subscription exists waits for
//     it. An event on a log with no subscription is dropped, but for a
//     DEAD-LETTER subject, which keeps what reaches it by age, as the broker's
//     dead-letter stream does (see deadletter.go).
//   - Members of a group COMPETE: each event goes to exactly one of them, in
//     rotation. Delivering always to the first-registered member made the
//     double-attach split-brain — two nodes consuming one seat — invisible, so
//     a test asserting "exactly one delivery" passed while a real Shared
//     subscription split the traffic and ran two interleaved turn streams.
//   - A BROKER AND A CLIENT ARE DIFFERENT THINGS. Subscriptions and the mail in
//     them belong to the Broker; attachments, pause holds, quiesce flags and
//     the drain pause belong to a node. For one process the conflation is
//     invisible; for two it inverts the property above — one node's Detach
//     dropped its peer's consumer, and one node's pause hold stopped its
//     peer serving a seat it owned. Broker.Client mints a peer.
//
// What it still does differently, deliberately: DISPATCH IS INLINE. Publish
// drains the backlogs it can reach before returning, so a test can publish and
// assert. A real broker's handler runs later, elsewhere, possibly twice —
// anything a test asserts immediately after Publish is a race in production,
// and this backend cannot tell you that. It gets there without re-entrant
// recursion: a handler that publishes into the subscription it is draining
// flags another pass instead of nesting one (see dispatch.go).
//
// What it models of an OUTAGE is the broker going away whole ([Broker.Fail]),
// because that is the one a real broker's harness can produce too — stopping
// its server — so the suite holds both backends to one answer for it. A
// partition of one client from a broker its peers still reach is not
// modelled: no case could certify it against the backend that ships.
//
// Redelivery matches the broker's shape: the budget counts redeliveries AFTER
// the first delivery (so N+1 total attempts), an exhausted message moves to
// the dead-letter subject rather than being destroyed, and EVERY return that
// puts a message back spends one — a deferral as much as a nak, and the
// partitions a blocked drain never dispatched as much as the one that blocked
// it, but for those a hold stopped and those kept already, which the broker's
// attachment keeps ([subscription.keptBy]). That last clause is the contract's rather than this
// backend's convenience: a free handoff here would model a broker nobody runs
// and certify a bound production does not have. On the only broker this engine
// ships, leaving the mailbox IS the delivery — its counter moves when a
// message is FETCHED — so nothing it drained can be given back for free, and a
// twin whose mailbox is a slice has to charge for a take deliberately.
package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

var log = logging.Get("queue.memory")

// ErrNotStarted is returned on a queue that has not been started, or has been
// stopped, by EVERY publish, subscription and attachment verb, not just the
// ones needing a connection: the contract requires one answer for all of them
// (see queue.EventQueue.Start). A hold taken on a stopped client would survive
// into the next life and leave a restarted queue running and silently deaf.
//
// A sentinel because callers branch on it: a boot-ordering mistake looks
// exactly like a transport failure otherwise.
var ErrNotStarted = fmt.Errorf("memory: event queue is not started: %w", queue.ErrNotLive)

// ErrBrokerDown is what every verb that has to reach the broker answers once
// [Broker.Fail] has taken it away: the contract's [queue.ErrUnavailable], so a
// caller above the queue reads a broker this twin cannot reach exactly as it
// reads a real broker's silence.
var ErrBrokerDown = fmt.Errorf("memory: the broker is down: %w", queue.ErrUnavailable)

// ErrNilHandler is returned when a subscription is registered with no handler.
// Accepting one would attach a consumer that swallows a seat's mail and panics
// on the first delivery.
var ErrNilHandler = errors.New("memory: handler is nil")

const (
	// defaultMaxRedeliveries matches the JetStream backend's budget in TOTAL
	// ATTEMPTS: this constant counts redeliveries AFTER the first delivery,
	// while NATS MaxDeliver counts total deliveries, so 24 here and 25 there
	// are the same budget (writing 25 in both would denote different
	// quantities; see WithDeliveryAttempts, which names the convention).
	//
	// JetStream is the twin to track as the only broker this engine ships. It
	// budgets 25 rather than the 10 a free-handoff broker needs because its
	// deferral spends an attempt, as this twin's does. A default that
	// disagrees calibrates every test to a broker nobody runs. See
	// internal/queue/jetstream/stream.go maxDeliver; if it moves, this moves.
	defaultMaxRedeliveries = 24

	// defaultMaxHistory bounds the published-event log kept for tests and
	// diagnostics (not a mailbox: retention that matters lives in the
	// subscriptions). It is a CEILING against unbounded growth, not a
	// capacity to tune to: a full conformance run peaks at 5 events per
	// broker, and the ceiling exists for a broker that outlives a test
	// binary. Its cost is the reason to keep it finite: entries are live
	// pointers, pinning whole events against GC for the broker's life.
	defaultMaxHistory = 10000
)

// subKey is the (topic, group) pair. Holds and quiesce flags are keyed by the
// PAIR, never by topic alone: keyed by topic they both outlived the attachment
// — so a node that re-acquired a seat attached into a still-paused topic — and
// gated every group on shared subjects like crewlet.events.*.
type subKey struct{ topic, group string }

// Broker is the state a fleet SHARES: subscriptions, the mail in them, the
// broadcast streams, and dead letters.
//
// Every field is guarded by mu, including the per-client state of the Queues
// built from this broker. One lock, not one per structure: a delivery touches
// both halves in one step, and two locks would need an ordering rule.
//
// NEVER, while holding it: run a handler (see dispatch.go) or write a log line.
// A log write goes to a handler this package does not control and can block,
// stalling every subscription and peer. Gather what a line needs, unlock, then
// log (TestNoLogCallHoldsTheBrokerLock).
type Broker struct {
	mu        sync.Mutex
	subs      map[subKey]*subscription
	streams   []*streamSub
	servers   []*serveSub
	listeners []*listenSub

	// unread is the letters of each mailbox that no group reads yet, oldest
	// first, for the first one that does ([Broker.ensureLocked]).
	unread map[string][]unread

	// lastArrival numbers each event published, in the order this broker stored
	// them: the stream sequence's twin ([arrival.nth], [Queue.MailEnd]).
	lastArrival uint64

	// deadLetters is every dead-letter subject's entries, oldest first —
	// a subscription's retired events and what a reader kept
	// ([Queue.KeepDeadLetter]) alike, as one stream holds both on the
	// broker this twin stands for — and lastLetter the last sequence an
	// entry was given: broker-wide, so a sequence names an entry on no
	// other subject. See deadletter.go.
	deadLetters map[string][]letter
	lastLetter  uint64

	// keptIDs is every identity a keep named on a subject within the
	// window ([queue.DeadLetterWindow]), with when its first keep's entry
	// was stored: what makes a second keep of it come to nothing, as the
	// broker this twin stands for collapses a repeated message id within
	// its dead-letter stream's duplicate window. Remembered whether or not
	// the entry is still held — a drop leaves it, as a running broker's
	// delete leaves the id in its window — and let go once the window
	// passes. The broker forgets a dropped entry's id when it restarts and
	// rebuilds its window from the entries it still holds; this twin has no
	// restart to forget it at, so it answers as the running broker does.
	// See deadletter.go.
	keptIDs map[keptID]time.Time

	// repeats is every event id an event topic stored within
	// [queue.EventRepeatWindow], oldest first, and repeatIDs indexes it: what
	// makes a repeat of one come to nothing, as the broker this twin stands
	// for collapses a repeated message id. See repeats.go.
	repeats   []repeat
	repeatIDs map[uuid.UUID]struct{}

	// now is the broker's clock, which an entry is stamped and let go
	// by. The wall clock; only an in-package case replaces it, to reach a
	// retention no test could wait out.
	now func() time.Time

	history    []*events.Event
	maxHistory int

	// down is set by [Broker.Fail] and never cleared.
	down bool

	// busy counts what on this broker can still hand a subscription's
	// handler a delivery: a drain running, and a linger window open. idle
	// is closed exactly while busy is zero, and replaced by an open one
	// when it leaves zero. See [Broker.Idle].
	busy int
	idle chan struct{}
}

// NewBroker returns an empty broker with no clients.
func NewBroker() *Broker {
	idle := make(chan struct{})
	close(idle)
	return &Broker{
		subs:        map[subKey]*subscription{},
		unread:      map[string][]unread{},
		deadLetters: map[string][]letter{},
		keptIDs:     map[keptID]time.Time{},
		repeatIDs:   map[uuid.UUID]struct{}{},
		now:         func() time.Time { return time.Now().UTC() },
		maxHistory:  defaultMaxHistory,
		idle:        idle,
	}
}

// Client mints another node on this broker.
//
// Returned already stopped, like any freshly constructed queue: it models a
// separate process's connection, so it starts and stops on its own schedule.
// Its attachments, pause holds and drain state are its own; the subscriptions
// and the mail in them are shared, because those live here.
func (b *Broker) Client(opts ...Option) *Queue {
	q := &Queue{
		broker:          b,
		maxRedeliveries: defaultMaxRedeliveries,
		pauses:          map[subKey]map[string]struct{}{},
		current:         map[subKey]queue.Attachment{},
		quiescing:       map[subKey]struct{}{},
	}
	// Options are applied under the broker lock because one of them
	// reaches the broker, and a peer minted while its siblings are
	// publishing must not race them. Options are plain field setters for
	// the same reason — one that called back into the queue would
	// deadlock here.
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, opt := range opts {
		opt(q)
	}
	return q
}

// Fail takes the broker away from under every client, for the rest of its
// life: the twin of a broker that stopped or a total partition.
//
// From then on every verb that has to REACH the broker (publish, subscribe,
// ensure, delete, list, stream, serve, ask, broadcast, listen, dead-letter)
// answers [ErrBrokerDown]. A client's OWN attachment verbs (Quiesce, Detach,
// PauseTopic and the like) still answer: they touch no server, and a node
// unsure it owns a seat quiesces it on exactly this outage. No client is
// stopped: the queue is still live ([queue.ErrUnavailable], not ErrNotLive).
//
// ONE-WAY: the real backend's harness can honour "a caller is TOLD" only by
// stopping its server, so a twin that recovered would model what no case holds.
func (b *Broker) Fail() {
	b.mu.Lock()
	b.down = true
	b.mu.Unlock()
	log.Info("memory_broker_failed")
}

// subscription is a durable subscription: retained mail plus whoever is
// attached. The mail outlives every attachment — that is the whole point, it
// is what a seat's inbox holds while no node owns the seat.
type subscription struct {
	topic, group string
	mail         []*events.Event
	members      []*consumer

	// cursor is the round-robin position across the members that can take
	// a delivery right now.
	cursor int

	// redeliveries mirrors the broker's per-message counter.
	redeliveries map[uuid.UUID]int

	// failed is every message one of whose deliveries failed as itself
	// ([queue.Result.FailsMessage]), until it leaves the subscription:
	// what decides whether a message whose budget a return spends is
	// kept with the poison ([queue.RetiredTo]). The broker's own record of
	// it is a mark the fleet shares (internal/queue/jetstream's failure
	// marks); this subscription is the whole fleet's already.
	failed map[uuid.UUID]struct{}

	// draining and the two flags below make inline dispatch re-entrant
	// without recursion: a handler that publishes into the subscription it
	// is draining asks the running pass to go round again rather than
	// starting a nested one. Nesting would interleave two drains over one
	// mailbox and reorder the conversation.
	draining   bool
	drainAgain bool

	// lingered is the events a linger window's flush found waiting in the
	// mailbox: they have waited out their window, so a drain takes them
	// without opening another, and the set is forgotten once the mailbox
	// holds none of them ([lingeredLocked]).
	// Only they: mail published after the flush began has waited for
	// nothing, and opens a window of its own once they are gone (#983) —
	// what the window's flush skips is ITS events' linger, never the next
	// event's.
	lingered map[*events.Event]struct{}

	// drained is the events a drain took out of the mailbox and has not yet
	// dispatched: still waiting for a handler, as the broker's fetched and
	// undispatched messages are, so [Queue.Waiting] counts them beside the
	// mailbox. A partition leaves it when its handler starts, and a
	// partition handed back leaves it for the mailbox.
	drained map[*events.Event]struct{}

	// keptBy is the events a consumer took and has not run, and which: what a hold
	// stopped its drain with, and what a Readmit put back. Unspent, as the broker's
	// attachment keeps them, and charged should that consumer be dropped before they
	// run. KEPT UNTIL IT RUNS, not until a drain takes it: one cut off again leaves
	// it its place ahead of its conversation's lane mail ([queue.Dispatch.Gather]).
	keptBy map[*events.Event]*consumer

	// arrived is when the broker stored each event this subscription holds, by
	// [Broker.lastArrival]'s count, forgotten as the event leaves: the order a
	// readmitted aside delivery goes back in ([Queue.Readmit]). With it, what the
	// event encodes to, which a drain counts ([queue.Filling]).
	arrived map[*events.Event]arrival

	// together is which failed partition each event waiting to come back was in,
	// by lastBatch's count, forgotten as a drain takes it.
	together  map[*events.Event]uint64
	lastBatch uint64
}

// arrival is an event as a subscription received it ([subscription.arrived]).
type arrival struct {
	nth   uint64
	bytes int
	// failed is the failed turn that sent it back last, by lastBatch's count, and zero
	// for one that something else did or nothing.
	failed uint64
}

// bytesOf is what ev, which s holds, encodes to. Read under the broker's lock.
func (s *subscription) bytesOf(ev *events.Event) int { return s.arrived[ev].bytes }

// sentBackLocked records the failed turn that sent ev back, zero for none.
func (s *subscription) sentBackLocked(ev *events.Event, failed uint64) {
	if a, ok := s.arrived[ev]; ok {
		a.failed = failed
		s.arrived[ev] = a
	}
}

func (s *subscription) membersOf(client *Queue) []*consumer {
	var out []*consumer
	for _, m := range s.members {
		if m.client == client {
			out = append(out, m)
		}
	}
	return out
}

// consumer is one attached consumer on a subscription.
//
// Single-event and batch consumers share a record because they share a
// subscription: on a real broker, subscribing twice against the same
// (topic, group) creates two consumers on ONE subscription and both compete for
// its messages. Modelling them as separate registries made the second one
// silently unreachable.
type consumer struct {
	// client is the node this attachment belongs to. Without the
	// back-reference Detach could only mean "drop everyone", which in a
	// fleet is one node tearing down its peer's consumer, and Attachments
	// could only answer a fleet-wide question when the operationally
	// interesting one is "what is THIS node serving?".
	client *Queue
	key    subKey

	handler      queue.Handler
	batchHandler queue.BatchHandler
	batched      bool
	batchKey     queue.BatchKeyFunc
	options      *queue.BatchOptions
	// tried is the messages this consumer has tried alone ([queue.Dispatch]).
	tried queue.TriedAlone

	// window is the open linger window, owned by this consumer and
	// cancelled with it. Per consumer, not per subscription: two clients
	// batching the same seat linger independently, exactly as two
	// processes would.
	window *lingerWindow

	// detached records that this consumer has been dropped, because REMOVING
	// IT FROM THE SUBSCRIPTION IS NOT ENOUGH. Every other gate is read off the
	// subscription or client, which [Broker.drainPass] re-derives each round;
	// a detach is a member LEAVING sub.members, which a loop already holding
	// the *consumer never sees again, and [Broker.deliverBatch] holds one
	// across a partition walk spanning many handler calls. Without the flag a
	// mid-drain detach would go on invoking and ACKING partitions 2..N on a
	// seat already released (internal/node detaches on a lost lease). The
	// jetstream attachment has a flag of the same name, read by blocked().
	//
	// Never cleared: attaching again mints a NEW consumer.
	detached bool

	// aside is what this consumer holds aside ([queue.OutcomeAside]), and
	// readmits the keys readmitted since its running handler began (aside.go).
	aside    []asideEntry
	readmits queue.Readmits
	// saidFull is that the log says its aside list is full ([Broker.sayAsideFull]).
	saidFull bool
}

type streamSub struct {
	owner   *Queue
	pattern string
	handler queue.StreamHandler
	// ctx is the subscription's, detached from its caller's as the broker's
	// consumer outlives the call that made it: what every delivery is handed.
	ctx context.Context

	// pending is what the broker stored for this subscription and has not
	// handed it, in the order it stored them; draining is a publisher handing
	// it over, and gone the subscription withdrawn. All under the broker's
	// lock. See [Broker.drainStream].
	pending  []streamDelivery
	draining bool
	gone     bool
}

// streamDelivery is one event a stream subscription is owed, and the topic it
// was published on.
type streamDelivery struct {
	topic string
	ev    *events.Event
}

// Option configures a Queue at construction.
type Option func(*Queue)

// WithMaxRedeliveries sets how many times a message is redelivered after its
// first delivery before it is dead-lettered.
func WithMaxRedeliveries(n int) Option {
	return func(q *Queue) {
		if n >= 0 {
			q.maxRedeliveries = n
		}
	}
}

// WithMaxHistory bounds the broker's published-event log. It applies to the
// broker this queue is built on, so the last caller wins; peers share one log.
func WithMaxHistory(n int) Option {
	return func(q *Queue) {
		if n > 0 {
			q.broker.maxHistory = n
		}
	}
}

// Contract hands this client the settings the queue CONTRACT defines for every
// backend — [queue.WithNode] among them — in this backend's option shape.
//
// A converter rather than a parallel set of options, so there is one
// vocabulary for what every backend promises alike and the conformance suite
// can build either backend from the same [queue.Option]s.
func Contract(opts ...queue.Option) Option {
	resolved := queue.Resolve(opts...)
	return func(q *Queue) { q.contract = resolved }
}

// Queue is one node's connection to a Broker.
type Queue struct {
	broker          *Broker
	maxRedeliveries int

	// contract is the contract-level settings this client was built with,
	// fixed at construction and read without the lock for that reason.
	contract queue.Options

	// clock is what this client's linger windows are timed on
	// ([lingerClock]): nil is the wall clock, resolved by
	// [Queue.windowClock] alone.
	//
	// It exists for the conformance suite, as [Queue.Quiescing] and
	// [Queue.Lingering] are reported for it: its LingerClock capability
	// builds a client on a clock the case moves, so a case ends a window
	// after a verb rather than racing one. No option a caller outside this
	// package can name sets it: only this package's own tests do, at
	// construction (export_test.go's WithLingerClock). Never a peer's:
	// [Queue.Client] mints another node, whose clock is its own.
	clock lingerClock

	// Everything below is guarded by broker.mu. Node state, not broker
	// state: every gate here describes THIS process's consumer, and a
	// subscription-level answer would let one node's pause hold, or one
	// node's shutdown, stop a peer from serving the seat it owns.
	running bool
	paused  bool
	pauses  map[subKey]map[string]struct{}
	// current is each pair's current attachment and minted the last one
	// this client minted: see [Queue.Attachment]. minted is never reset,
	// a restart included, so no two attachments of this client share a
	// value.
	current   map[subKey]queue.Attachment
	minted    queue.Attachment
	quiescing map[subKey]struct{}
	listeners []queue.PublishListener

	// subscriptionCreates counts the durable subscriptions this client
	// has asked the broker to make. See [Queue.ConsumerProposals].
	//
	// Atomic rather than under broker.mu, because it is read by a test
	// while another client of the same broker may be writing it, and a
	// read that took the broker mutex would be a second reason to hold
	// it that nothing in the contract needs.
	subscriptionCreates atomic.Int64

	// inFlight counts running handlers and is what a drain waits on.
	//
	// The shared [queue.Inflight] rather than a count beside the broker
	// state, because the contract has three backends and this is the one
	// place they used to differ: the twin kept a count under a mutex with
	// a channel closed on the transition to zero (correct), and both real
	// backends used a sync.WaitGroup (a documented misuse — Add may not
	// start from zero concurrently with Wait, which is exactly what a
	// dispatch loop does). One implementation is the fix; the twin's was
	// the one that was right.
	inFlight queue.Inflight
}

// New returns a queue on a fresh broker of its own — the single-process case,
// which is a fleet of one.
func New(opts ...Option) *Queue { return NewBroker().Client(opts...) }

// Client mints another node on the same broker as this one.
//
// It inherits this client's delivery budget, which is the BROKER's policy in
// every real deployment, and NOT its node: a peer is a different node, and one
// that published as this one would name the wrong origin on everything it
// sent. A peer that should name itself takes its own [Contract].
func (q *Queue) Client(opts ...Option) *Queue {
	return q.broker.Client(append([]Option{WithMaxRedeliveries(q.maxRedeliveries)}, opts...)...)
}

// Broker returns the broker this queue is a client of.
func (q *Queue) Broker() *Broker { return q.broker }

// Backend implements queue.EventQueue.
func (q *Queue) Backend() string { return "memory" }

var _ queue.EventQueue = (*Queue)(nil)

// --- lifecycle ------------------------------------------------------------

// Start connects this node. Idempotent, and it clears the one-way delivery
// pause so a queue reused after a drain serves again.
func (q *Queue) Start(context.Context) error {
	q.broker.mu.Lock()
	if q.running {
		q.broker.mu.Unlock()
		return nil
	}
	q.running, q.paused = true, false
	// Clear the process-local gates here as well as in Stop: a hold taken
	// between a Stop and a Start (PauseTopic then Start) would survive into
	// the next life and leave a queue that reports itself running delivering
	// nothing. The invariant is about the START of a life: a started queue is
	// never silently gated by state from a previous one.
	clear(q.pauses)
	clear(q.current)
	clear(q.quiescing)
	q.broker.mu.Unlock()

	log.Info("memory_event_queue_started")
	return nil
}

// Stop closes THIS client. The broker, and every peer, live on.
//
// Attachments, pause holds and quiesce flags are process state; the
// subscriptions and their retained mail are not. Clearing the holds matters: a
// hold that outlived a stop left a reused queue silently deaf.
func (q *Queue) Stop(ctx context.Context) error {
	q.broker.mu.Lock()
	if !q.running {
		q.broker.mu.Unlock()
		return nil
	}
	q.running, q.paused = false, false
	type retired struct {
		sub  *subscription
		dead []deadLetter
	}
	var handedBack []retired
	for _, sub := range q.broker.subs {
		if _, dead := q.dropMembersLocked(sub, "stopping"); len(dead) > 0 {
			handedBack = append(handedBack, retired{sub, dead})
		}
	}
	clear(q.pauses)
	clear(q.current)
	clear(q.quiescing)
	q.broker.streams = slices.DeleteFunc(q.broker.streams, func(s *streamSub) bool {
		if s.owner != q {
			return false
		}
		s.withdrawLocked()
		return true
	})
	// THIS CLIENT'S LISTENERS END WITH ITS CONNECTION, as a core
	// subscription ends when the connection that made it closes; a peer's
	// listeners live on.
	var listening []*listenSub
	q.broker.listeners = slices.DeleteFunc(q.broker.listeners, func(l *listenSub) bool {
		if l.owner == q {
			listening = append(listening, l)
			return true
		}
		return false
	})
	q.broker.mu.Unlock()
	for _, r := range handedBack {
		q.broker.logDeadLetters(ctx, r.sub, r.dead)
	}

	var unfinished error
	for _, l := range listening {
		if err := l.close(ctx); err != nil {
			unfinished = errors.Join(unfinished, fmt.Errorf("listener on %s: %w", l.pattern, err))
		}
	}
	log.Info("memory_event_queue_stopped")
	if unfinished != nil {
		return fmt.Errorf("memory: stop: %w", unfinished)
	}
	return nil
}

// dropMembersLocked removes this client's consumers from a subscription,
// marks them detached, closes any linger window they were holding open and
// hands back what they held aside, for reason; it returns how many it dropped
// and what the hand-back retired, to log once unlocked.
//
// THE MARK AND THE REMOVAL ARE BOTH REQUIRED, for the reason [consumer.detached]
// gives: the removal stops a FUTURE delivery being routed here, and the mark
// stops a drain that is already holding this consumer from finishing on it.
func (q *Queue) dropMembersLocked(sub *subscription, reason string) (int, []deadLetter) {
	mine := sub.membersOf(q)
	if len(mine) == 0 {
		return 0, nil
	}
	var dead []deadLetter
	for _, m := range mine {
		m.detached = true
		q.broker.closeWindowLocked(m)
		dead = append(dead, q.broker.handBackAsideLocked(sub, m, reason)...)
	}
	sub.members = slices.DeleteFunc(sub.members, func(m *consumer) bool { return m.client == q })
	if len(sub.members) == 0 {
		sub.cursor = 0
	}
	return len(mine), dead
}

// --- publishing -----------------------------------------------------------

// Publish records the event, hands it to every subscription on the topic, and
// drains what it can reach before returning.
//
// The event is durable in every mailbox that will hold it before the
// best-effort fan-outs run, so a listener or stream subscriber never observes
// a publish that a subscriber will not.
//
// Everything retained or delivered is DECODED FROM THE WIRE, never the
// publisher's own pointer: a broker is a serialization boundary, and skipping
// it would hide a payload keeping a Go type it loses in transit, a JSON number
// arriving as an int, and one group's handler mutating another's copy.
func (q *Queue) Publish(ctx context.Context, topic string, ev *events.Event) error {
	if ev == nil {
		return errors.New("memory: nil event")
	}
	// THE ORIGIN AND THE INSTANT FIRST, before a byte is written: the wire
	// copy every consumer decodes and the event every listener is handed
	// must name the same node and instant. See [queue.Options.Stamp].
	ev = q.contract.Stamp(ev)
	// Serialised before the lock, and once: the bytes are what every
	// consumer decodes from, so a failure here fails the publish exactly as
	// it would on a real backend rather than half-delivering.
	wire, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("memory: serialize event %s: %w", ev.Type, err)
	}
	// THE SAME CEILING THE REAL BROKER ENFORCES, because the twin is what
	// the tests run on: without this an oversized event publishes cleanly
	// here and is refused in production, which is the one direction a twin
	// must never be wrong in. Measured on the wire bytes rather than on any
	// input length, for the reason queue.ErrTooLarge gives — what a body
	// costs encoded is a property of its bytes.
	if err := queue.EventFits(topic, wire); err != nil {
		return fmt.Errorf("memory: publish %s: %w", ev.Type, err)
	}

	var received events.Event
	if err := json.Unmarshal(wire, &received); err != nil {
		return fmt.Errorf("memory: deserialize event %s: %w", ev.Type, err)
	}

	q.broker.mu.Lock()
	if !q.running {
		q.broker.mu.Unlock()
		return ErrNotStarted
	}
	if q.broker.down {
		q.broker.mu.Unlock()
		return ErrBrokerDown
	}
	if queue.RepeatsCollapse(topic, &received) && q.broker.repeatLocked(received.ID) {
		// STORED AS NOTHING, as the broker collapses the message id: no
		// consumer hears it again. The listeners still do, as on the broker,
		// where they run on the publisher whatever the stream answered.
		listeners := slices.Clone(q.listeners)
		q.broker.mu.Unlock()
		for _, l := range listeners {
			notifyListener(ctx, l, topic, ev)
		}
		return nil
	}
	q.broker.recordHistoryLocked(&received)
	// A DEAD-LETTER SUBJECT KEEPS WHAT IS PUBLISHED TO IT, subscription or
	// none: on the broker this twin stands for it is a stream kept by age
	// rather than for a group, so a publish there is retained, and DeadLettersOn
	// lists it — with no header, since a publish carries none, and the event's
	// bytes its body. Dropped here, as every unsubscribed publish is, the twin
	// certified a dead letter that vanished where the broker keeps it.
	if strings.HasPrefix(topic, topics.DeadLetterPrefix) {
		q.broker.keepLocked(topic, nil, wire)
	}

	q.broker.lastArrival++

	// Every subscription on this topic gets its own copy — that is what a
	// consumer GROUP is. Competition happens between the members of one
	// group, never across groups.
	var targets []*subscription
	for _, sub := range q.broker.subs {
		if sub.topic == topic {
			sub.arrive(decodeWire(wire, &received), arrival{nth: q.broker.lastArrival, bytes: len(wire)})
			targets = append(targets, sub)
		}
	}
	mailbox := topics.IsMailbox(topic)
	if mailbox && len(targets) == 0 {
		q.broker.unread[topic] = append(q.broker.unread[topic],
			unread{ev: decodeWire(wire, &received), arrived: arrival{nth: q.broker.lastArrival, bytes: len(wire)}})
	}
	var hearing []*listenSub
	heard := topics.HeardPrefix + queue.SubjectFor(topic, &received)
	if mailbox {
		hearing = q.broker.listeningLocked(heard)
	}
	listeners := slices.Clone(q.listeners)
	fed := q.broker.feedStreamsLocked(topic, wire, &received)
	q.broker.mu.Unlock()

	logPublished(topic, &received)
	// Listeners see the PUBLISHER'S event, not a decoded copy, because they
	// are a local hook on the local publish path — the event store's writer
	// is one — and they run before anything reaches a wire. Real backends
	// call them the same way. "The publisher's" as stamped: when this
	// client named the origin, what they are handed is the stamped copy,
	// so the row the store writes carries the same node the wire does.
	for _, l := range listeners {
		notifyListener(ctx, l, topic, ev)
	}
	for _, sub := range fed {
		q.broker.drainStream(sub)
	}
	hand(hearing, heard, nil)

	if len(targets) == 0 {
		log.DebugContext(ctx, "event_unsubscribed", "topic", topic, "event_type", ev.Type, "waits", mailbox)
		return nil
	}
	// Sorted so a multi-group topic drains in a stable order; map
	// iteration would make an interleaving of handlers depend on the hash
	// seed, and a flaky test on a shared subject is unfixable.
	slices.SortFunc(targets, func(a, b *subscription) int { return cmp.Compare(a.group, b.group) })
	for _, sub := range targets {
		q.broker.drain(ctx, sub)
	}
	return nil
}

// AddPublishListener registers a listener called inline on every publish
// THROUGH THIS CLIENT. Listeners are a local hook on the local publish path —
// the event store one node writes is not a broker feature — so a peer's
// publishes do not reach them.
func (q *Queue) AddPublishListener(l queue.PublishListener) {
	if l == nil {
		return
	}
	q.broker.mu.Lock()
	defer q.broker.mu.Unlock()
	q.listeners = append(q.listeners, l)
}

func logPublished(topic string, ev *events.Event) {
	// A seat's inbox and an inbound webhook are the two topics an operator
	// reads a log to follow; everything else is debug volume.
	if strings.HasSuffix(topic, ".inbound") || strings.HasSuffix(topic, topics.AgentInboxSuffix) {
		log.Info("event_published", "topic", topic, "event_type", ev.Type)
		return
	}
	log.Debug("event_published", "topic", topic, "event_type", ev.Type)
}

func notifyListener(ctx context.Context, l queue.PublishListener, topic string, ev *events.Event) {
	// A listener failure must not prevent delivery: the publisher's job is
	// the event, not the observer.
	defer func() {
		if r := recover(); r != nil {
			queue.LogListenerPanic(log, topic, ev, r)
		}
	}()
	l(ctx, topic, ev)
}

func (b *Broker) recordHistoryLocked(ev *events.Event) {
	b.history = append(b.history, ev)
	if len(b.history) > b.maxHistory {
		b.history = b.history[len(b.history)-b.maxHistory:]
	}
}

// --- subscribing ----------------------------------------------------------

// Subscribe attaches a competing-consumer handler to topic/group.
func (q *Queue) Subscribe(ctx context.Context, topic, group string, h queue.Handler) error {
	if h == nil {
		return ErrNilHandler
	}
	sub, err := q.attach(topic, group, &consumer{handler: h})
	if err != nil {
		return err
	}
	log.DebugContext(ctx, "subscription_added", "topic", topic, "group", group)
	q.broker.drain(ctx, sub)
	return nil
}

// SubscribeBatch attaches with batched, key-partitioned delivery. opts is read
// live on every cycle, so a config reload changes linger and batch size with no
// re-subscription.
func (q *Queue) SubscribeBatch(
	ctx context.Context,
	topic, group string,
	h queue.BatchHandler,
	key queue.BatchKeyFunc,
	opts *queue.BatchOptions,
) error {
	if h == nil {
		return ErrNilHandler
	}
	if opts == nil {
		opts = queue.DefaultBatchOptions()
	}
	sub, err := q.attach(topic, group, &consumer{
		batchHandler: h,
		batched:      true,
		batchKey:     key,
		options:      opts,
	})
	if err != nil {
		return err
	}
	log.DebugContext(ctx, "batch_subscription_added", "topic", topic, "group", group)
	q.broker.drain(ctx, sub)
	return nil
}

// attach registers a consumer and returns the subscription it joined.
func (q *Queue) attach(topic, group string, c *consumer) (*subscription, error) {
	key := subKey{topic, group}
	q.broker.mu.Lock()
	defer q.broker.mu.Unlock()
	if !q.running {
		return nil, ErrNotStarted
	}
	if q.broker.down {
		return nil, ErrBrokerDown
	}
	// Attaching is an explicit statement of intent to consume, so it
	// clears any quiesce on this key — the same reason Detach does.
	// Without it a stale entry strands the subscription forever: a fenced
	// release detaches (clearing it), an in-flight handler abandoned by
	// that release then defers and puts the key straight back, and from
	// there every future attachment is undeliverable with nothing left to
	// un-quiesce it. A real broker quiesces per attachment, so the twin
	// would have been the only one to strand the seat.
	delete(q.quiescing, key)
	sub, err := q.broker.ensureLocked(topic, group)
	if err != nil {
		return nil, err
	}
	c.client, c.key = q, key
	sub.members = append(sub.members, c)
	return sub, nil
}

// unread is one letter that waits for its mailbox's first group.
type unread struct {
	ev      *events.Event
	arrived arrival
}

// arrive puts one event at the end of the subscription's mail.
func (s *subscription) arrive(ev *events.Event, a arrival) {
	s.arrived[ev] = a
	s.mail = append(s.mail, ev)
}

// readerLocked is the group that reads the mailbox topic, and false where none does.
func (b *Broker) readerLocked(topic string) (string, bool) {
	for key := range b.subs {
		if key.topic == topic {
			return key.group, true
		}
	}
	return "", false
}

// ensureLocked is the subscription of (topic, group), made with the letters that wait
// for one where there was none. A mailbox's second group is refused, as its stream does.
func (b *Broker) ensureLocked(topic, group string) (*subscription, error) {
	key := subKey{topic, group}
	if sub, ok := b.subs[key]; ok {
		return sub, nil
	}
	if topics.IsMailbox(topic) {
		if _, read := b.readerLocked(topic); read {
			return nil, queue.SecondGroup(topic, group)
		}
	}
	sub := &subscription{topic: topic, group: group, redeliveries: map[uuid.UUID]int{},
		failed: map[uuid.UUID]struct{}{}, arrived: map[*events.Event]arrival{}}
	b.subs[key] = sub
	for _, letter := range b.unread[topic] {
		sub.arrive(letter.ev, letter.arrived)
	}
	delete(b.unread, topic)
	return sub, nil
}

// notStartedLocked reports whether this client is down, for the verbs that
// must refuse when it is. Called with broker.mu held, so the check and the
// mutation it guards are one critical section: a two-step "ask, then act"
// would let a Stop land between them and re-open the window this closes.
func (q *Queue) notStartedLocked() bool { return !q.running }

// --- the four attachment verbs --------------------------------------------

// Quiesce stops taking NEW work while staying attached; a running handler
// finishes. Reports whether an attachment existed.
func (q *Queue) Quiesce(_ context.Context, topic, group string) (bool, error) {
	key := subKey{topic, group}
	q.broker.mu.Lock()
	if q.notStartedLocked() {
		q.broker.mu.Unlock()
		return false, ErrNotStarted
	}
	sub, ok := q.broker.subs[key]
	if !ok || len(sub.membersOf(q)) == 0 {
		q.broker.mu.Unlock()
		return false, nil
	}
	q.quiescing[key] = struct{}{}
	q.broker.mu.Unlock()

	log.Info("subscription_quiesced", "topic", topic, "group", group)
	return true, nil
}

// Unquiesce resumes a quiesced attachment and drains what it held back,
// reporting whether it was quiesced.
//
// It deliberately does NOT touch pause holds: a seat resuming from a
// stale-renew window may still be legitimately held by another subsystem (the
// engine's own is the park of a node with no turn engine), and clearing that
// would restart the requeue loop the hold exists to stop.
func (q *Queue) Unquiesce(ctx context.Context, topic, group string) (bool, error) {
	key := subKey{topic, group}
	q.broker.mu.Lock()
	if q.notStartedLocked() {
		q.broker.mu.Unlock()
		return false, ErrNotStarted
	}
	if _, held := q.quiescing[key]; !held {
		q.broker.mu.Unlock()
		return false, nil
	}
	delete(q.quiescing, key)
	sub := q.broker.subs[key]
	q.broker.mu.Unlock()

	log.InfoContext(ctx, "subscription_unquiesced", "topic", topic, "group", group)
	if sub != nil {
		q.broker.drain(ctx, sub)
	}
	return true, nil
}

// Detach drops THIS client's consumers; the subscription and its mail stay.
//
// The non-destructive verb. Undelivered events remain for whoever attaches
// next, in order — the in-process analogue of a broker cursor surviving a
// handoff. A peer's consumer on the same subscription is untouched, which is
// the whole point of the distinction: detaching is a node saying "I have
// stopped serving this seat", never "nobody is serving it".
func (q *Queue) Detach(ctx context.Context, topic, group string) (bool, error) {
	key := subKey{topic, group}
	q.broker.mu.Lock()
	if q.notStartedLocked() {
		q.broker.mu.Unlock()
		return false, ErrNotStarted
	}
	// Holds and the quiesce flag describe THIS attachment, so they are
	// released with it — unconditionally, before the attachment is even
	// looked up. And the attachment ENDS, so a hold asked for it after
	// this is refused. One that outlived a detach, or was taken for it
	// after one, would leave a node that re-attached later silently deaf.
	delete(q.pauses, key)
	delete(q.current, key)
	delete(q.quiescing, key)

	sub, ok := q.broker.subs[key]
	if !ok {
		q.broker.mu.Unlock()
		return false, nil
	}
	dropped, dead := q.dropMembersLocked(sub, "detached")
	q.broker.mu.Unlock()
	q.broker.logDeadLetters(ctx, sub, dead)
	if dropped == 0 {
		return false, nil
	}

	log.Info("subscription_detached", "topic", topic, "group", group, "consumers", dropped)
	return true, nil
}

// EnsureSubscription creates the durable subscription if absent, with no
// consumer attached and positioned at the earliest message.
func (q *Queue) EnsureSubscription(_ context.Context, topic, group string) (bool, error) {
	q.broker.mu.Lock()
	if q.notStartedLocked() {
		q.broker.mu.Unlock()
		return false, ErrNotStarted
	}
	if q.broker.down {
		q.broker.mu.Unlock()
		return false, ErrBrokerDown
	}
	if _, ok := q.broker.subs[subKey{topic, group}]; ok {
		q.broker.mu.Unlock()
		// LOOKED UP AND LEFT ALONE, which is the half of this verb that
		// is not about this backend at all: a durable subscription IS a
		// seat's mailbox, so an "ensure" that re-created one would wipe
		// the mail an unowned seat is holding. Counted as nothing,
		// because nothing was created.
		return false, nil
	}
	_, err := q.broker.ensureLocked(topic, group)
	q.broker.mu.Unlock()
	if err != nil {
		return false, err
	}
	q.subscriptionCreates.Add(1)

	log.Info("subscription_created", "topic", topic, "group", group)
	return true, nil
}

// ConsumerProposals reports how many durable subscriptions THIS client has
// asked the broker to create since it was minted.
//
// The twin's answer to the JetStream backend's number of the same name, so the
// conformance suite certifies "ensuring a mailbox that exists proposes nothing"
// on both. Here a create is a map insert, so the number is not about cost but
// whether the second ensure REACHED the create at all.
//
// DIAGNOSTIC, deliberately not on [queue.EventQueue]: see the JetStream
// backend's method for why a consensus-layer observable stays out of the
// contract.
func (q *Queue) ConsumerProposals() int { return int(q.subscriptionCreates.Load()) }

// DeleteSubscription destroys the subscription and its retained mail.
//
// It detaches this client first if it happens to hold a consumer, but never
// requires one: decommissioning a role cannot depend on which node ran the
// seat.
func (q *Queue) DeleteSubscription(ctx context.Context, topic, group string, end queue.MailEnd) (bool, error) {
	// Checked here as well as inside Detach, so the refusal names the verb
	// the caller actually invoked rather than surfacing as a failure of a
	// step it did not ask for.
	q.broker.mu.Lock()
	stopped := q.notStartedLocked()
	q.broker.mu.Unlock()
	if stopped {
		return false, ErrNotStarted
	}
	if _, err := q.Detach(ctx, topic, group); err != nil {
		return false, err
	}
	key := subKey{topic, group}
	q.broker.mu.Lock()
	if q.broker.down {
		// AFTER THE DETACH, as on the backend that ships: the detach is
		// this client's own state and reaches no broker, so it answers,
		// and only the delete that follows has to reach one. What that
		// leaves — the consumer gone, the mailbox standing — is the state
		// every mailbox is in while no node holds its seat, and a retry
		// finds the detach already done. Refused before the detach, the
		// twin kept consuming a mailbox its caller had asked to destroy,
		// which the real backend never does.
		q.broker.mu.Unlock()
		return false, ErrBrokerDown
	}
	sub, ok := q.broker.subs[key]
	if !ok && topics.IsMailbox(topic) {
		if reader, read := q.broker.readerLocked(topic); read {
			q.broker.mu.Unlock()
			return false, queue.AnothersMailbox(topic, group, reader)
		}
	}
	held := q.broker.unread[topic]
	if ok {
		// WHAT A HANDLER IS AT WORK ON TOO, as the broker still stores it. Not
		// which turn failed on it: that is this subscription's own count.
		for ev, a := range sub.arrived {
			held = append(held, unread{ev: ev, arrived: arrival{nth: a.nth, bytes: a.bytes}})
		}
		slices.SortFunc(held, func(a, b unread) int { return cmp.Compare(a.arrived.nth, b.arrived.nth) })
	}
	delete(q.broker.unread, topic)
	delete(q.broker.subs, key)
	var discarded []*events.Event
	for _, letter := range held {
		if end != 0 && letter.arrived.nth >= uint64(end) && topics.IsMailbox(topic) {
			q.broker.unread[topic] = append(q.broker.unread[topic], letter)
			continue
		}
		discarded = append(discarded, letter.ev)
	}
	q.broker.mu.Unlock()

	// One line per discarded event, and deliberately after the unlock:
	// this is the one log site whose volume is unbounded, so it is also
	// the one that would hold the broker mutex longest.
	for _, ev := range discarded {
		log.InfoContext(ctx, "event_discarded", "topic", topic, "group", group,
			"event_type", ev.Type, "reason", "subscription_deleted")
	}
	if ok {
		log.InfoContext(ctx, "subscription_deleted", "topic", topic, "group", group)
	}
	return ok, nil
}

// MailEnd is the number the next event published here gets
// ([queue.EventQueue.MailEnd]).
func (q *Queue) MailEnd(context.Context, string) (queue.MailEnd, error) {
	q.broker.mu.Lock()
	defer q.broker.mu.Unlock()
	if q.notStartedLocked() {
		return 0, ErrNotStarted
	}
	if q.broker.down {
		return 0, ErrBrokerDown
	}
	return queue.MailEnd(q.broker.lastArrival + 1), nil
}

// ErrNoPattern refuses a listing that names no topic pattern. Reading an empty
// pattern as "everything" would turn a caller's missing argument into the
// widest possible answer; ">" is how a caller asks for everything.
var ErrNoPattern = errors.New("memory: a subscription listing needs a topic pattern; pass \">\" for every subscription")

// ListMail reports every mailbox topic that holds a letter, read by a group or not.
func (q *Queue) ListMail(_ context.Context, topicPattern string) ([]string, error) {
	if topicPattern == "" {
		return nil, ErrNoPattern
	}
	q.broker.mu.Lock()
	defer q.broker.mu.Unlock()
	if q.notStartedLocked() {
		return nil, ErrNotStarted
	}
	if q.broker.down {
		return nil, ErrBrokerDown
	}
	holding := map[string]bool{}
	for topic := range q.broker.unread {
		holding[topic] = true
	}
	for key, sub := range q.broker.subs {
		// THE UNACKNOWLEDGED TOO, which the broker still stores.
		if topics.IsMailbox(key.topic) && len(sub.arrived) > 0 {
			holding[key.topic] = true
		}
	}
	return slices.DeleteFunc(slices.Sorted(maps.Keys(holding)), func(topic string) bool {
		return !topics.Match(topicPattern, topic)
	}), nil
}

// ListSubscriptions reports every durable subscription on this broker whose
// topic matches topicPattern.
//
// The BROKER's subscriptions, not this client's: they are the fleet's shared
// state, and a peer's mailbox is exactly what a sweep on another node has to
// find. Sorted, so a caller walking the result sees the same order twice.
func (q *Queue) ListSubscriptions(_ context.Context, topicPattern string) ([]queue.Subscription, error) {
	if topicPattern == "" {
		return nil, ErrNoPattern
	}
	q.broker.mu.Lock()
	if q.notStartedLocked() {
		q.broker.mu.Unlock()
		return nil, ErrNotStarted
	}
	if q.broker.down {
		q.broker.mu.Unlock()
		return nil, ErrBrokerDown
	}
	out := make([]queue.Subscription, 0, len(q.broker.subs))
	for key := range q.broker.subs {
		// topics.Match, the same matcher SubscribeStream uses, so a pattern
		// means one thing on every verb that takes one.
		if topics.Match(topicPattern, key.topic) {
			out = append(out, queue.Subscription{Topic: key.topic, Group: key.group})
		}
	}
	q.broker.mu.Unlock()
	slices.SortFunc(out, compareSubscriptions)
	return out, nil
}

// MissingSubscriptions reports which of pairs this broker holds no subscription
// for. A priority lane is part of its subscription here, so none is ever without.
func (q *Queue) MissingSubscriptions(_ context.Context, pairs []queue.Subscription) ([]queue.Subscription, error) {
	q.broker.mu.Lock()
	defer q.broker.mu.Unlock()
	if q.notStartedLocked() {
		return nil, ErrNotStarted
	}
	if q.broker.down {
		return nil, ErrBrokerDown
	}
	var missing []queue.Subscription
	for _, pair := range pairs {
		if _, there := q.broker.subs[subKey{topic: pair.Topic, group: pair.Group}]; !there {
			missing = append(missing, pair)
		}
	}
	return missing, nil
}

func compareSubscriptions(a, b queue.Subscription) int {
	if c := strings.Compare(a.Topic, b.Topic); c != 0 {
		return c
	}
	return strings.Compare(a.Group, b.Group)
}

// --- broadcast streams ----------------------------------------------------

// SubscribeStream creates an ephemeral per-caller broadcast subscription:
// every subscriber receives every matching event, and nothing is acked or
// redelivered.
//
// Registered on the BROKER, not on this client, because a broadcast is a
// broker fact: a dashboard attached to one node must see what another node
// publishes, or the twin would model a fleet in which half the traffic is
// invisible. The owning client is recorded so Stop takes down only its own. A
// Gap is never called ([queue.OnStreamGap]): the twin loses nothing.
func (q *Queue) SubscribeStream(ctx context.Context, pattern string, h queue.StreamHandler,
	_ ...queue.StreamOption) (queue.Unsubscribe, error) {
	if h == nil {
		return nil, ErrNilHandler
	}
	if err := queue.StreamPattern(pattern); err != nil {
		return nil, err
	}
	sub := &streamSub{owner: q, pattern: pattern, handler: h, ctx: context.WithoutCancel(ctx)}
	q.broker.mu.Lock()
	if q.notStartedLocked() {
		q.broker.mu.Unlock()
		return nil, ErrNotStarted
	}
	if q.broker.down {
		q.broker.mu.Unlock()
		return nil, ErrBrokerDown
	}
	q.broker.streams = append(q.broker.streams, sub)
	q.broker.mu.Unlock()
	log.Debug("stream_subscription_added", "topic_pattern", pattern)

	return func(context.Context) error {
		q.broker.mu.Lock()
		before := len(q.broker.streams)
		q.broker.streams = slices.DeleteFunc(q.broker.streams, func(s *streamSub) bool { return s == sub })
		removed := before != len(q.broker.streams)
		if removed {
			sub.withdrawLocked()
		}
		q.broker.mu.Unlock()
		if removed {
			log.Debug("stream_subscription_removed", "topic_pattern", pattern)
		}
		return nil
	}, nil
}

// withdrawLocked ends s: what it was owed is dropped, and a drain handing it
// over stops before the next delivery. Under the broker's lock.
func (s *streamSub) withdrawLocked() {
	s.gone = true
	clear(s.pending)
	s.pending = nil
}

// decodeWire returns one consumer's own event, decoded from the bytes the
// publish serialised.
//
// The caller already decoded those bytes once (that is how it holds
// `received`), so a failure here is unreachable. Unlike the coordination
// twin's decode of bytes it only ENCODED (json.Number("1e1000") marshals, then
// fails into float64), a bad number, invalid UTF-8 or a huge string fails at
// ENCODE, so Publish refuses, or decodes identically. Event.UnmarshalJSON
// consults a global type registry, but swallows its own error and falls
// through to the byte-pure envelope decodes. The clone fallback keeps mail
// flowing if that changes (it shares the payload pointer). Nothing is logged:
// this runs under the broker lock.
func decodeWire(wire []byte, received *events.Event) *events.Event {
	var out events.Event
	if err := json.Unmarshal(wire, &out); err != nil {
		return received.Clone()
	}
	return &out
}

// feedStreamsLocked stores one published event for every stream subscription
// its topic matches, each its own copy, and returns the subscriptions fed.
// Under the broker's lock, which is what puts every subscription's events in
// the one order the broker stored them in ([queue.StreamHandler]).
func (b *Broker) feedStreamsLocked(topic string, wire []byte, received *events.Event) []*streamSub {
	var fed []*streamSub
	for _, s := range b.streams {
		// topics.Match, never a private copy: two backends with their own
		// matchers can disagree about which events a dashboard sees, and a
		// subscriber quietly receiving too few looks exactly like a quiet
		// company.
		if !topics.Match(s.pattern, topic) {
			continue
		}
		s.pending = append(s.pending, streamDelivery{topic: topic, ev: decodeWire(wire, received)})
		fed = append(fed, s)
	}
	return fed
}

// drainStream hands s what it is owed, oldest first, unless another publisher
// is already handing it over, who then hands over this too.
//
// ON THE PUBLISHER'S GOROUTINE, AND NO NEW ONE, so a lone publisher's event has
// reached every subscriber when its Publish returns, which the suites read
// their journals by. ONE DRAINER AT A TIME, so two publishers cannot hand one
// subscriber two events at once or out of the broker's order; a handler that
// publishes only queues its event behind its own, with nothing to deadlock on.
// Counted as busy for [Broker.Idle] while it hands anything over.
func (b *Broker) drainStream(s *streamSub) {
	b.mu.Lock()
	if s.draining || s.gone {
		b.mu.Unlock()
		return
	}
	s.draining = true
	b.busyLocked()
	for len(s.pending) > 0 && !s.gone {
		next := s.pending[0]
		s.pending[0] = streamDelivery{}
		s.pending = s.pending[1:]
		b.mu.Unlock()
		deliverStream(s, next.topic, next.ev)
		b.mu.Lock()
	}
	s.draining = false
	b.restLocked()
	b.mu.Unlock()
}

func deliverStream(s *streamSub, topic string, ev *events.Event) {
	// One browser tab closing mid-frame must not take the publisher down
	// with it, nor stop the next subscriber being served.
	defer func() {
		if r := recover(); r != nil {
			queue.LogStreamHandlerPanic(log, topic, ev, r)
		}
	}()
	s.handler(s.ctx, topic, ev)
}

// --- delivery gates -------------------------------------------------------

// PauseDelivery stops dispatching new events to handlers while leaving Publish
// working, so in-flight handlers can emit their terminal events. One-way: once
// paused, the node is shutting down.
func (q *Queue) PauseDelivery(context.Context) error {
	q.broker.mu.Lock()
	if q.paused {
		q.broker.mu.Unlock()
		return nil
	}
	q.paused = true
	q.broker.mu.Unlock()

	log.Info("memory_event_queue_paused")
	return nil
}

// Attachment answers the pair's current attachment on this client, minting
// it on the first read since the pair's last Detach (or this client's last
// start).
func (q *Queue) Attachment(_ context.Context, topic, group string) (queue.Attachment, error) {
	key := subKey{topic, group}
	q.broker.mu.Lock()
	defer q.broker.mu.Unlock()
	if q.notStartedLocked() {
		return 0, ErrNotStarted
	}
	at, ok := q.current[key]
	if !ok {
		q.minted++
		at = q.minted
		q.current[key] = at
	}
	return at, nil
}

// PauseTopic takes one reason's hold on attachment at, if it is still current.
//
// It does NOT create the subscription. A hold is process-local state about one
// attachment and creates nothing remote on a real broker; a twin kinder than
// the broker certifies what no backend does. A stray hold racing a
// DeleteSubscription would also RESURRECT the mailbox of a decommissioned role.
func (q *Queue) PauseTopic(_ context.Context, topic, group string, at queue.Attachment, reason string) error {
	key := subKey{topic, group}
	reason = normalizeReason(reason)
	q.broker.mu.Lock()
	if q.notStartedLocked() {
		q.broker.mu.Unlock()
		return ErrNotStarted
	}
	if cur, ok := q.current[key]; !ok || cur != at {
		q.broker.mu.Unlock()
		return fmt.Errorf("memory: hold %q on %s/%s for attachment %d: %w",
			reason, topic, group, at, queue.ErrAttachmentGone)
	}
	held, ok := q.pauses[key]
	if !ok {
		held = map[string]struct{}{}
		q.pauses[key] = held
	}
	held[reason] = struct{}{}
	q.broker.mu.Unlock()

	log.Info("memory_topic_paused", "topic", topic, "group", group, "reason", reason)
	return nil
}

// ResumeTopic releases one reason's hold on the attachment at names, flushing
// when none remain. Under an attachment that has ended it lifts nothing: the
// Detach that ended it dropped every hold it carried.
//
// A topic stays paused while ANY reason holds it. With one flat hold, a
// second subsystem gating the same inbox would un-gate the first by lifting
// its own hold, on a completely ordinary code path.
func (q *Queue) ResumeTopic(ctx context.Context, topic, group string, at queue.Attachment, reason string) error {
	key := subKey{topic, group}
	reason = normalizeReason(reason)
	q.broker.mu.Lock()
	if q.notStartedLocked() {
		q.broker.mu.Unlock()
		return ErrNotStarted
	}
	if cur, ok := q.current[key]; !ok || cur != at {
		q.broker.mu.Unlock()
		return nil
	}
	held := q.pauses[key]
	if len(held) == 0 {
		q.broker.mu.Unlock()
		return nil
	}
	delete(held, reason)
	if len(held) > 0 {
		remaining := slices.Sorted(maps.Keys(held))
		q.broker.mu.Unlock()
		log.InfoContext(ctx, "memory_topic_still_paused", "topic", topic, "group", group,
			"released", reason, "held_by", remaining)
		return nil
	}
	delete(q.pauses, key)
	sub := q.broker.subs[key]
	backlog := 0
	if sub != nil {
		backlog = len(sub.mail)
	}
	q.broker.mu.Unlock()

	log.InfoContext(ctx, "memory_topic_resumed", "topic", topic, "group", group,
		"reason", reason, "backlog", backlog)
	if sub != nil {
		q.broker.drain(ctx, sub)
	}
	return nil
}

// normalizeReason gives an unnamed hold a name. An empty reason would make
// every anonymous caller share one hold, so the first release would un-gate
// the rest — the exact failure reason-scoping exists to prevent.
func normalizeReason(reason string) string {
	if reason == "" {
		return "default"
	}
	return reason
}

// --- drain protocol -------------------------------------------------------

// InFlightCount reports handler invocations currently mid-flight — the number
// an operator watches converge to zero during a drain.
func (q *Queue) InFlightCount() int { return q.inFlight.Count() }

// WaitForHandlers waits for in-flight handlers, returning how many were still
// running when the wait ended. Zero means a clean drain; non-zero means the
// timeout expired, which is not an error — the caller owns any "too long"
// policy. A non-positive timeout waits until the handlers finish or ctx ends.
func (q *Queue) WaitForHandlers(ctx context.Context, timeout time.Duration) (int, error) {
	return q.inFlight.Wait(ctx, timeout)
}

// enterHandlerLocked and exitHandlerLocked keep their names and their
// broker-lock callers; the counting itself no longer needs that lock.
func (q *Queue) enterHandlerLocked() { q.inFlight.Begin() }
func (q *Queue) exitHandlerLocked()  { q.inFlight.End() }

// Backlog reads the mail a subscription holds without consuming it
// ([queue.EventQueue.Backlog]): its mailbox, a laned topic's marked events
// first as the broker's lane holds them ([Queue.Waiting]), at most limit. Mail
// a drain took and has not dispatched is not in the mailbox, and not read.
func (q *Queue) Backlog(_ context.Context, topic, group string, limit int) ([]*events.Event, error) {
	if err := queue.CheckBacklogLimit(limit); err != nil {
		return nil, err
	}
	q.broker.mu.Lock()
	defer q.broker.mu.Unlock()
	sub, err := q.mailboxLocked(topic, group)
	if err != nil || sub == nil {
		return nil, err
	}
	out := slices.Clone(sub.mail)
	if queue.HasLane(topic) {
		slices.SortStableFunc(out, func(a, b *events.Event) int {
			return cmp.Compare(laneRank(a), laneRank(b))
		})
	}
	return out[:min(len(out), limit)], nil
}

// mailboxLocked is the subscription of topic and group for a read of its mail, nil where there is
// none. Under the broker's lock.
func (q *Queue) mailboxLocked(topic, group string) (*subscription, error) {
	if q.notStartedLocked() {
		return nil, ErrNotStarted
	}
	if q.broker.down {
		return nil, ErrBrokerDown
	}
	return q.broker.subs[subKey{topic, group}], nil
}

// BacklogFrom reads on from a place ([queue.EventQueue.BacklogFrom]): each mailbox's is the last
// letter answered by the count of what arrived, as the broker's is by its stream's sequence.
func (q *Queue) BacklogFrom(_ context.Context, topic, group string, from queue.MailPlace, limit int) (
	[]*events.Event, queue.MailPlace, error) {
	if err := queue.CheckBacklogLimit(limit); err != nil {
		return nil, from, err
	}
	q.broker.mu.Lock()
	defer q.broker.mu.Unlock()
	sub, err := q.mailboxLocked(topic, group)
	if err != nil || sub == nil {
		return nil, from, err
	}
	laned, next := queue.HasLane(topic), from
	inLane := func(ev *events.Event) bool { return laned && queue.Prioritized(ev) }
	nth := func(ev *events.Event) uint64 { return sub.arrived[ev].nth }
	all := slices.DeleteFunc(slices.Clone(sub.mail), func(ev *events.Event) bool {
		return inLane(ev) && nth(ev) <= from.Lane || !inLane(ev) && nth(ev) <= from.Own
	})
	slices.SortStableFunc(all, func(a, b *events.Event) int {
		if laned && laneRank(a) != laneRank(b) {
			return cmp.Compare(laneRank(a), laneRank(b))
		}
		return cmp.Compare(nth(a), nth(b))
	})
	all = all[:min(len(all), limit)]
	for _, ev := range all {
		if inLane(ev) {
			next.Lane = nth(ev)
		} else {
			next.Own = nth(ev)
		}
	}
	return all, next, nil
}

// laneRank orders a laned topic's mail as its two mailboxes hold it: the
// lane's first.
func laneRank(ev *events.Event) int {
	if queue.Prioritized(ev) {
		return 0
	}
	return 1
}

// --- inspection -----------------------------------------------------------
//
// These answer questions the EventQueue contract deliberately does not, and
// that the properties seat ownership rests on cannot be asserted without:
// which subsystem is gating a seat, which
// seats is this node serving. They are exported so that a test never has to
// read the backend's own registry to ask an operationally central question.

// Waiting reports what a subscription holds that no handler is running on
// ([queue.EventQueue.Waiting]): its mailbox, and what a drain took and has not
// dispatched yet. The twin has one mailbox per subscription, so a laned
// topic's priority lane is its marked events, which is exactly what the
// broker's lane holds ([queue.SubjectFor]).
func (q *Queue) Waiting(_ context.Context, topic, group string) (queue.Waiting, error) {
	q.broker.mu.Lock()
	defer q.broker.mu.Unlock()
	if q.notStartedLocked() {
		return queue.Waiting{}, ErrNotStarted
	}
	if q.broker.down {
		return queue.Waiting{}, ErrBrokerDown
	}
	sub, ok := q.broker.subs[subKey{topic, group}]
	if !ok {
		return queue.Waiting{}, nil
	}
	var w queue.Waiting
	count := func(ev *events.Event) {
		if queue.HasLane(topic) && queue.Prioritized(ev) {
			w.Priority++
			return
		}
		w.Background++
	}
	for _, ev := range sub.mail {
		count(ev)
	}
	for ev := range sub.drained {
		count(ev)
	}
	for _, m := range sub.members {
		for _, e := range m.aside {
			count(e.ev)
		}
	}
	return w, nil
}

// DeadLetters reports the events a subscription gave up on, in the order they
// were kept. They live on the pair's two dead-letter subjects, its poison's
// and its unhandled deliveries' ([queue.RetiredTo]), deliberately OUTSIDE the
// crewlet.* subject space so the dashboard's crewlet.events.> stream cannot
// re-surface a poison event as if it were live.
//
// DECODED FROM WHAT THE SUBJECTS KEEP, the bodies [Queue.DeadLetterFrame]
// reads of the entries [Queue.DeadLettersOn] lists, so a dead letter dropped or
// let go is gone from both readings at once.
func (q *Queue) DeadLetters(topic, group string) []*events.Event {
	q.broker.mu.Lock()
	defer q.broker.mu.Unlock()
	kept := slices.Concat(q.broker.lettersLocked(topics.DeadLetter(topic, group)),
		q.broker.lettersLocked(topics.Unhandled(topic, group)))
	slices.SortFunc(kept, func(a, b letter) int { return cmp.Compare(a.seq, b.seq) })
	var out []*events.Event
	for _, l := range kept {
		var ev events.Event
		if err := json.Unmarshal(l.body, &ev); err != nil {
			// NOT AN EVENT, which only a KeepDeadLetter on this pair's
			// own subject can have put here: a reader's bytes, which no
			// subscription retired and this capability does not report.
			continue
		}
		out = append(out, &ev)
	}
	return out
}

// Attachments reports every (topic, group) pair THIS client is attached to.
//
// Scoped to the client, not the broker: a peer's attachment is its own
// business, and a fleet-wide answer would make "attached to exactly the seats I
// own" untestable — the assertion that catches a double-consumer split-brain.
func (q *Queue) Attachments() [][2]string {
	q.broker.mu.Lock()
	defer q.broker.mu.Unlock()
	var out [][2]string
	for key, sub := range q.broker.subs {
		if len(sub.membersOf(q)) > 0 {
			out = append(out, [2]string{key.topic, key.group})
		}
	}
	slices.SortFunc(out, func(a, b [2]string) int {
		return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1]))
	})
	return out
}

// PauseHolds reports the reasons currently holding THIS client's attachment
// paused, sorted. Which subsystem is gating a seat is the first question when
// one goes quiet.
func (q *Queue) PauseHolds(topic, group string) []string {
	q.broker.mu.Lock()
	defer q.broker.mu.Unlock()
	return slices.Sorted(maps.Keys(q.pauses[subKey{topic, group}]))
}

// Quiescing reports whether THIS client has stopped taking work on a
// subscription.
//
// Distinct from a pause: a pause is reason-counted and released by the
// subsystem that took it, while a quiesce is cleared by detaching or by
// attaching again. Both look identical from outside — a seat that is owned,
// attached and silent — which is why each is separately observable.
func (q *Queue) Quiescing(topic, group string) bool {
	q.broker.mu.Lock()
	defer q.broker.mu.Unlock()
	_, held := q.quiescing[subKey{topic, group}]
	return held
}

// Lingering reports whether THIS client holds a batch for a subscription in an
// open linger window: what is published now joins that batch only because the
// window is open.
//
// Read off the window itself, the state that decides the linger, and never a
// copy of it: a window of nothing opens none, because it dispatches inline.
// Reported so the conformance suite can see it — a case asking whether a window
// coalesces publishes into one this reports open.
func (q *Queue) Lingering(topic, group string) bool {
	q.broker.mu.Lock()
	defer q.broker.mu.Unlock()
	sub, ok := q.broker.subs[subKey{topic, group}]
	if !ok {
		return false
	}
	return slices.ContainsFunc(sub.membersOf(q), func(m *consumer) bool { return m.window != nil })
}

// InWindow reports how many events THIS client holds for a subscription in an
// open linger window — the batch the window hands over when it ends — and zero
// while no window of it is open.
//
// Read off the mailbox under the broker's lock, because a window here keeps no
// batch of its own: what its flush takes is the head of the mailbox, up to the
// consumer's cap. Reported so the conformance suite can see it, beside
// [Queue.Lingering]: a case asking whether a window coalesces ends the window
// on a clock it moves once the window holds the event it published into it.
func (q *Queue) InWindow(topic, group string) int {
	q.broker.mu.Lock()
	defer q.broker.mu.Unlock()
	sub, ok := q.broker.subs[subKey{topic, group}]
	if !ok {
		return 0
	}
	for _, m := range sub.membersOf(q) {
		if m.window != nil {
			return min(len(sub.mail), m.options.EffectiveMaxBatch())
		}
	}
	return 0
}

// Idle returns a channel closed while nothing on this broker can hand a
// handler a delivery: no drain running, no linger window open, on any client.
// Reported so a conformance case asserting nothing more was delivered reads its
// journal once nothing could deliver, not after elapsed time. Dispatch is
// inline, so a handler runs only inside a drain, which starts only from a verb
// or a linger window's flush: once the verbs return, the windows are what is
// left, counted until closed undelivered or the flush's drain has returned.
// Broker-wide, because one client's drain runs every member's handler.
//
// THE CHANNEL OF THE MOMENT IT IS ASKED: one returned while busy closes when
// the broker next goes idle; a drain started afterwards needs asking again.
func (b *Broker) Idle() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.idle
}

// busyLocked counts one more thing that can hand a handler a delivery — a
// drain starting, or a linger window opening. See [Broker.Idle].
func (b *Broker) busyLocked() {
	if b.busy == 0 {
		b.idle = make(chan struct{})
	}
	b.busy++
}

// restLocked counts one of them done, and wakes every [Broker.Idle] waiter
// when it was the last. A rest with nothing busy cannot take the count
// negative: it would leave a broker that never reads as idle again.
func (b *Broker) restLocked() {
	if b.busy == 0 {
		return
	}
	b.busy--
	if b.busy == 0 {
		close(b.idle)
	}
}

// StreamSubscriptions reports how many stream subscriptions THIS client holds
// ([Queue.SubscribeStream]): registered, and neither unsubscribed nor ended by
// a Stop.
//
// The twin's answer to the number the JetStream backend reports under the same
// name, and reported so the conformance suite can see it: a case asserting that
// an unsubscribed stream receives nothing reads it after the subscription is
// gone. Here that is the moment its Unsubscribe returns, because publishing
// reads the registrations under the same lock that removes one.
func (q *Queue) StreamSubscriptions() int {
	q.broker.mu.Lock()
	defer q.broker.mu.Unlock()
	n := 0
	for _, s := range q.broker.streams {
		if s.owner == q {
			n++
		}
	}
	return n
}

// History reports every event published through this broker, bounded by
// WithMaxHistory. A debugging affordance, not a mailbox.
func (q *Queue) History() []*events.Event {
	q.broker.mu.Lock()
	defer q.broker.mu.Unlock()
	return slices.Clone(q.broker.history)
}
