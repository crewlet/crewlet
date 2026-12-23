package node

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/seat"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// mailboxes is what this node believes about the company's mailboxes.
//
// EVERYTHING HERE IS DERIVED FROM THE BROKER, never from what this node did:
// a set filled by "I created these" outlives the consumers it describes, and a
// recreated stream has none, so a node trusting its memory would leave every
// seat without a mailbox and nothing to say so ([Node.EnsureMailboxes]).
//
// Guarded by its own mutex, not the node's (which guards the attachment map the
// seat host's hooks write). Never held across a broker call.
type mailboxes struct {
	// pass is the one slot whole convergence passes take in turn
	// ([mailboxes.enter]). The loop's tick, a config apply and a wake's
	// confirmation drive them concurrently, and without it an apply landing
	// on a tick sends the broker two creates for every seat the revision
	// added, which is the cost this pass exists to remove. A pass with
	// nothing to do makes no broker call, so the wait is normally on nothing.
	//
	// Order is pass -> mu, never the reverse; mu is taken only by the small
	// accessors below and never held across a broker call.
	pass chan struct{}

	mu sync.Mutex

	// ensured is the seats the broker has said it holds a mailbox for,
	// plus the ones this pass has just made. KEYED ON THE SEAT'S ID, which
	// is what its mailbox is named by. Pruned to the company's current
	// seats on every pass: a seat that leaves the company and comes back is
	// one whose mailbox the retirement sweep may have deleted in between
	// (see [MailboxRegistry]), so remembering it across its absence is how
	// a returning seat gets no mailbox.
	ensured map[uuid.UUID]struct{}

	// seededAt is when ensured was last taken from the broker's own
	// listing. Zero means never, which is a node that has not converged
	// once yet.
	seededAt time.Time

	// missingSince is when this node first failed to make a seat's
	// mailbox, and alarmedAt when it last said so out loud. Both are
	// cleared the moment the mailbox exists.
	missingSince map[uuid.UUID]time.Time
	alarmedAt    map[uuid.UUID]time.Time
}

func newMailboxes() *mailboxes {
	return &mailboxes{
		pass:         make(chan struct{}, 1),
		ensured:      map[uuid.UUID]struct{}{},
		missingSince: map[uuid.UUID]time.Time{},
		alarmedAt:    map[uuid.UUID]time.Time{},
	}
}

// EnsureMailboxes converges the durable subscription behind every agent seat
// in the company — not just the ones this node claims.
//
// A DURABLE SUBSCRIPTION IS A SEAT'S MAILBOX: it retains what is published
// while nothing is attached, and publishing to a topic no subscription covers
// DROPS THE EVENT SILENTLY: during boot, a rollout, and permanently for a seat
// no live node's placement matches. EVERY seat, not this node's share.
//
// Exported because the node's start, the config apply (a revision that ADDS a
// role adds a seat whose mail is dropped until it has a mailbox), the
// convergence loop and a wake to an unconfirmed seat ([Node.Wakes]) run it.
func (n *Node) EnsureMailboxes(ctx context.Context) {
	n.ensureMailboxes(ctx, n.cfg.Seats())
}

// EnsureMailboxesFor converges the mailboxes of the seats given rather than of
// the company the node is serving: the seats of a revision an apply is about
// to publish.
//
// IT EXISTS FOR THE ORDER AN APPLY RUNS IN. A revision's parties are indexed
// before it is published, so that a delivery naming a seat it adds resolves
// from that moment, and a seat that resolves is a seat a wake is published
// to. Its mailbox has to exist first: the company the
// node serves does not have that seat yet, so neither [Node.EnsureMailboxes]
// nor [Node.Wakes] would make it, and the stream drops what is published to a
// subject with no consumer. The same pass, the same set and the same
// registration as every other caller; only the seat list differs.
func (n *Node) EnsureMailboxesFor(ctx context.Context, seats []placement.Seat) {
	n.ensureMailboxes(ctx, seats)
}

// ensureMailboxes is the pass both of those run, over one seat list: a
// convergence, not a sweep. A create is a proposal through the broker's Raft
// group even for an existing consumer, so one per seat per apply cost N
// replicated writes (docs/concepts/scaling.md). So it asks first:
//
//   - The existing mailboxes are SEEDED FROM THE BROKER by one listing over the
//     seat-inbox subject space, diffed against the company's seats.
//   - Only the difference is ensured; nothing missing and a fresh seed means no
//     broker call.
//   - The seed is re-taken once older than the seat lease TTL (how long the
//     fleet tolerates an unserved seat): a recreated stream has lost its
//     consumers, which a node reading its own memory would never notice.
func (n *Node) ensureMailboxes(ctx context.Context, company []placement.Seat) {
	if !n.mail.enter(ctx) {
		n.reportInterrupted(ctx)
		return
	}
	defer n.mail.leave()

	// ONE CEILING OVER THE WHOLE PASS, because a pass that does have work
	// is one replicated create PER SEAT in a row and each carries its own
	// per-create budget. A company of thirty seats on a wedged metadata
	// group would otherwise hold the boot for thirty of them, serially —
	// the product again, which is the bound [jsprovision.SequenceBudget]
	// exists to replace.
	//
	// It reads the topology off the queue, so a solo node keeps the short
	// one and nothing here has to be told which it is.
	if c, ok := n.cfg.Queue.(interface {
		Clustered() jsprovision.Clustered
	}); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.Clustered().SequenceBudget())
		defer cancel()
	}

	// ONE READ of the seat list for the walk and the line that reports it.
	// Two reads straddled an apply that changed the seats, and the log then
	// claimed a count the walk never covered.
	seats := addressable(company)

	missing, stale := n.mail.diff(seats, n.host.TTL(), time.Now())
	if len(missing) == 0 && !stale {
		// THE STEADY STATE, and it is silent: every seat in the company
		// has a mailbox and the set saying so is younger than a lease.
		// No listing, no create, nothing sent to the broker at all.
		n.log.Debug("seat_mailboxes_converged", "seats", len(seats))
		return
	}

	if listed, ok := n.listMailboxes(ctx); ok {
		// THE BROKER DECIDES, replacing whatever this node believed. A
		// consumer it has just created and not yet reported back costs
		// one redundant ensure on this pass, which is a create that
		// returns the consumer that is already there; a consumer that is
		// GONE and remembered as present costs a seat its mail for the
		// life of the process.
		missing = n.mail.adopt(seats, listed, time.Now())
	} else if len(missing) == 0 {
		// The listing is the only thing that could have told this pass
		// anything, and it did not. Nothing is known to be missing, so
		// there is nothing to do but come back on the next tick.
		return
	}

	// BEST EFFORT PER SEAT: a failed create stays OUT of the set so the next
	// tick retries it, and a seat still missing one TTL later raises
	// [Node.alarmMissingMailbox] (*still failing* is news, one failure is not).
	created := 0
	for _, s := range missing {
		handle := s.Handle
		inbox, group := topics.AgentInbox(s.ID), topics.AgentInboxGroup(s.ID)
		// REGISTERED FIRST: once the seat leaves the company its handle is gone
		// from the org the name derives from, and the record is what retirement
		// runs on. A failed registration is logged and the mailbox created
		// anyway: lost mail is worse than one the sweep registers next tick.
		if n.cfg.Mailboxes != nil {
			if err := n.cfg.Mailboxes.Register(ctx, s); err != nil {
				if ctx.Err() != nil {
					n.reportInterrupted(ctx)
					return
				}
				n.log.Warn("seat_mailbox_unregistered", "handle", handle, "error", err,
					"detail", "the mailbox is created anyway; until the maintenance sweep "+
						"registers it, it cannot be retired if this seat is removed")
			}
		}
		made, err := n.cfg.Queue.EnsureSubscription(ctx, inbox, group)
		if errors.Is(err, queue.ErrNotLive) {
			// The queue is not live, which is not a fault here: either it is
			// not started yet — the boot apply runs before Start and Start
			// does this again a moment later — or its broker client closed
			// the connection for good (jetstream.ErrConnectionLost), which
			// the node stops for on its own. Returning rather than
			// continuing, because every remaining seat would report the
			// same thing — one honest line beats seven identical warnings
			// about a state the node is already acting on.
			n.log.Debug("seat_mailboxes_deferred",
				"detail", "the queue is not live: not started yet, in which "+
					"case the node's own start creates these, or stopping "+
					"for a connection its broker client closed for good")
			return
		}
		if err != nil {
			if ctx.Err() != nil {
				// The pass ran out of ceiling, or the node is
				// stopping. Neither says anything about this seat,
				// so it must not start the clock on an alarm about
				// one.
				n.reportInterrupted(ctx)
				return
			}
			n.alarmMissingMailbox(s, err)
			continue
		}
		n.mail.ensuredNow(s.ID)
		if made {
			created++
		}
	}
	if created == 0 {
		return
	}
	// "provisioned" RATHER THAN "created", because on a fleet booting
	// together this counts what THIS node found absent and then made —
	// and two members that create one mailbox in the same instant are
	// both handed it, with no way to tell which one's create did it. See
	// [queue.EventQueue.EnsureSubscription]. Reading these lines across a
	// fleet, the counts can sum to more than the company has seats.
	//
	// ONLY WHEN SOMETHING WAS MADE. This line used to close every walk,
	// which was once per boot and once per apply; it now runs on the seat
	// sweep's cadence, where a pass that changed nothing is the normal
	// case and an unconditional INFO would be the loudest thing in the log.
	n.log.Info("seat_mailboxes_ready", "seats", len(seats), "provisioned", created)
}

// addressable is the seats of a company that can hold a mailbox at all, in the
// order the org lists them.
//
// A seat that derives no inbox subject is skipped rather than refused: the
// seat list is whatever the current revision says, and a pass that failed on
// one unroutable entry would deny every seat after it a mailbox.
func addressable(seats []placement.Seat) []placement.Seat {
	out := make([]placement.Seat, 0, len(seats))
	for _, s := range seats {
		if topics.AgentInbox(s.ID) == "" || topics.AgentInboxGroup(s.ID) == "" {
			continue
		}
		out = append(out, s)
	}
	return out
}

// listMailboxes asks the broker which seats it holds an inbox mailbox for,
// reporting false when it could not say.
//
// THE PAIR IS WHAT IDENTIFIES ONE, never the subject: a consumer on a seat's
// inbox subject under some other group belongs to somebody else, and counting
// it as the seat's mailbox would leave that seat with none. [topics.MailboxSeat]
// is the inverse of the grammar that built the name, and the control
// subscription it also recognises is deliberately not counted here — this pass
// creates inboxes, and a seat whose control subscription exists is not a seat
// whose inbox does.
func (n *Node) listMailboxes(ctx context.Context) (map[uuid.UUID]struct{}, bool) {
	subs, err := n.cfg.Queue.ListSubscriptions(ctx, topics.AgentInboxPrefix+">")
	if err != nil {
		if !errors.Is(err, queue.ErrNotLive) && ctx.Err() == nil {
			n.log.Warn("seat_mailboxes_unlisted", "error", err,
				"detail", "the broker did not say which mailboxes it holds, so this pass "+
					"falls back to what this node already knew and ensures only what that "+
					"leaves missing; a mailbox deleted since is not noticed until a listing "+
					"answers again")
		}
		return nil, false
	}
	out := make(map[uuid.UUID]struct{}, len(subs))
	for _, sub := range subs {
		id, ok := topics.MailboxSeat(sub.Topic, sub.Group)
		if !ok || sub.Group != topics.AgentInboxGroup(id) {
			continue
		}
		// A MAILBOX WITHOUT ITS PRIORITY LANE IS NOT A MAILBOX YET: a
		// person's message to the seat is published to the lane and would
		// reach nobody. Left out, it is ensured on this pass like a missing
		// one, which completes it (queue.Subscription.Partial).
		if sub.Partial {
			continue
		}
		out[id] = struct{}{}
	}
	return out, true
}

// reportInterrupted says a pass stopped early, and tells the two reasons
// apart because one of them is routine and the other is not.
//
// A CANCEL is this node stopping, which happens on every clean shutdown and
// is worth a debug line at most. A DEADLINE is the pass's own ceiling, or its
// caller's, running out against a broker that is not answering, in this pass or
// in the one it waited for: it leaves seats without mailboxes and is worth saying.
func (n *Node) reportInterrupted(ctx context.Context) {
	detail := "the pass stopped before every seat's mailbox was created; " +
		"the next tick, apply or start runs it again"
	if errors.Is(ctx.Err(), context.Canceled) {
		n.log.Debug("seat_mailboxes_interrupted", "error", ctx.Err(), "detail", detail)
		return
	}
	n.log.Warn("seat_mailboxes_interrupted", "error", ctx.Err(), "detail", detail)
}

// alarmMissingMailbox reports a seat this node could not give a mailbox.
//
// ONE LEASE TTL, and the threshold is not this alarm's own (ADR-0015): a failed
// create is retried every tick, so alarming on the first would fire for a
// condition that clears itself. A seat without a mailbox for as long as the
// fleet tolerates an unserved seat is dropping mail nothing else will report.
//
// READ FROM THE HOST rather than copied from [seat.SeatLeaseTTL] (the ADR's
// second clause): a deployment that shortens its lease shortens this with it.
//
// Re-raised on that interval, not every tick, for the reason
// [seat.UndeadAlarmInterval] gives: one stuck seat must not fill a log.
func (n *Node) alarmMissingMailbox(seat placement.Seat, cause error) {
	handle := seat.Handle
	now := time.Now()
	ttl := n.host.TTL()
	outstanding, alarm := n.mail.missing(seat.ID, ttl, now)
	if !alarm {
		// Logged all the same, because a cause that never reaches the log
		// is a cause nobody has when the alarm does fire.
		n.log.Debug("seat_mailbox_ensure_failed", "handle", handle, "error", cause,
			"outstanding", outstanding)
		return
	}
	n.log.Warn("seat_mailbox_unavailable", "handle", handle, "error", cause,
		"outstanding", outstanding, "grace", ttl,
		"detail", "this seat has had no mailbox for longer than a seat lease, so every "+
			"event published to it — every webhook, notification and scheduled trigger — "+
			"is being dropped rather than retained. The next tick retries it")
}

// enter takes the pass slot, reporting false where ctx ended first.
//
// A SLOT AND NOT A MUTEX, whose Lock ends only with the pass in flight: a caller
// with a bound of its own (the scheduler's tick, through [Node.ConfirmMailbox])
// would wait out another's hung broker call.
func (m *mailboxes) enter(ctx context.Context) bool {
	select {
	case m.pass <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// leave gives the slot [mailboxes.enter] took back.
func (m *mailboxes) leave() { <-m.pass }

// --- the set ---------------------------------------------------------------

// diff reports the seats with no known mailbox, and whether the set is old
// enough that the broker has to be asked again.
//
// It PRUNES to the company's current seats as it goes, which is both why the
// maps stay bounded in a process that reconfigures often and why a seat that
// left and came back is ensured again rather than assumed.
func (m *mailboxes) diff(seats []placement.Seat, ttl time.Duration, now time.Time) (
	missing []placement.Seat, stale bool) {

	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked(seats)
	for _, s := range seats {
		if _, ok := m.ensured[s.ID]; !ok {
			missing = append(missing, s)
		}
	}
	return missing, now.Sub(m.seededAt) > ttl
}

// adopt replaces the set with what the broker answered, and reports what the
// company's seats are still missing.
func (m *mailboxes) adopt(seats []placement.Seat, listed map[uuid.UUID]struct{},
	now time.Time) []placement.Seat {

	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensured = map[uuid.UUID]struct{}{}
	var missing []placement.Seat
	for _, s := range seats {
		if _, ok := listed[s.ID]; ok {
			m.ensured[s.ID] = struct{}{}
			delete(m.missingSince, s.ID)
			delete(m.alarmedAt, s.ID)
			continue
		}
		missing = append(missing, s)
	}
	m.seededAt = now
	return missing
}

// has reports whether the set holds a mailbox for the seat.
func (m *mailboxes) has(id uuid.UUID) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.ensured[id]
	return ok
}

// ensuredNow records a mailbox this node has just been told exists.
func (m *mailboxes) ensuredNow(id uuid.UUID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensured[id] = struct{}{}
	delete(m.missingSince, id)
	delete(m.alarmedAt, id)
}

// missing records a failed ensure and reports how long this seat has been
// without a mailbox, and whether that is now worth saying out loud.
func (m *mailboxes) missing(id uuid.UUID, ttl time.Duration, now time.Time) (time.Duration, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	since, known := m.missingSince[id]
	if !known {
		since = now
		m.missingSince[id] = since
	}
	outstanding := now.Sub(since)
	if outstanding <= ttl {
		return outstanding, false
	}
	if last, alarmed := m.alarmedAt[id]; alarmed && now.Sub(last) < ttl {
		return outstanding, false
	}
	m.alarmedAt[id] = now
	return outstanding, true
}

func (m *mailboxes) pruneLocked(seats []placement.Seat) {
	keep := make(map[uuid.UUID]struct{}, len(seats))
	for _, s := range seats {
		keep[s.ID] = struct{}{}
	}
	for id := range m.ensured {
		if _, ok := keep[id]; !ok {
			delete(m.ensured, id)
		}
	}
	for id := range m.missingSince {
		if _, ok := keep[id]; !ok {
			delete(m.missingSince, id)
			delete(m.alarmedAt, id)
		}
	}
}

// --- the loop --------------------------------------------------------------

// converge runs [Node.EnsureMailboxes] on the seat sweep's own cadence.
//
// ON THE SWEEP'S CADENCE AND NOT ON ITS TICK, because the seat host has no
// hook for one and a mailbox is not the host's business: the host decides
// which seats THIS node runs, and a mailbox belongs to the company whoever
// runs the seat. Sharing the interval is what makes the two converge together
// — a seat that becomes claimable and a seat that becomes reachable are the
// same event from an operator's side.
//
// A pass that has nothing to do sends nothing to the broker, which is why this
// can run at the sweep's rate at all; see [Node.EnsureMailboxes].
func (n *Node) converge(ctx context.Context) {
	ticker := time.NewTicker(n.convergeEvery())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		n.EnsureMailboxes(ctx)
	}
}

// convergeEvery is this node's sweep interval, defaulted the way the seat host
// defaults its own so the two cannot drift apart when a deployment shortens it.
func (n *Node) convergeEvery() time.Duration {
	if n.cfg.SweepInterval > 0 {
		return n.cfg.SweepInterval
	}
	return seat.SweepInterval
}
