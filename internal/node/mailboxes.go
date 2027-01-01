package node

import (
	"context"
	"errors"
	"fmt"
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
	// ([mailboxes.enter]). The loop's tick and a config apply drive them
	// concurrently, and without it an apply landing on a tick sends the
	// broker two creates for every seat the revision added, which is the
	// cost this pass exists to remove. A pass with nothing to do makes no
	// broker call, so the wait is normally on nothing.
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
	// answer. Zero means never, which is a node that has not converged
	// once yet.
	seededAt time.Time

	// begun is each seat this node began to ensure and has not seen come
	// through, whatever ended that: a refusal, the pass's deadline, a stop. Its
	// mailbox's NAME proves nothing meanwhile, since the broker goes on naming
	// a consumer that none of its servers could open.
	begun map[uuid.UUID]struct{}

	// unmade is the alarm's clock of each seat known to have no mailbox. APART
	// FROM begun: a create cut off says of no seat that it has none.
	unmade map[uuid.UUID]*overdue

	// unsaid is the broker not saying which mailboxes exist, cleared by its
	// next answer. APART FROM unmade: silence says of no seat that it has none.
	unsaid overdue
}

// overdue is a condition the next pass may find cleared: since when it stands, and
// when it was last said out loud.
type overdue struct{ since, said time.Time }

// outlasts reports how long the condition has stood, and whether that is worth saying:
// once it has outlasted ttl, and again each ttl after that.
func (o *overdue) outlasts(ttl time.Duration, now time.Time) (time.Duration, bool) {
	stood := now.Sub(o.since)
	if stood <= ttl || !o.said.IsZero() && now.Sub(o.said) < ttl {
		return stood, false
	}
	o.said = now
	return stood, true
}

func newMailboxes() *mailboxes {
	return &mailboxes{
		pass:    make(chan struct{}, 1),
		ensured: map[uuid.UUID]struct{}{},
		begun:   map[uuid.UUID]struct{}{},
		unmade:  map[uuid.UUID]*overdue{},
	}
}

// EnsureMailboxes converges the durable subscription behind every agent seat in
// the company, not this node's share. A letter waits without one, but a seat no
// node serves gets its reader, the record it is retired by and an alarm only from
// here: the node's start, its convergence loop and a config apply run it.
//
// A CONVERGENCE, NOT A SWEEP: a create is a replicated write even for an existing
// consumer (docs/concepts/scaling.md). So it asks the broker which are missing
// ([Node.missingMailboxes]), ensures only those, and asks again once that answer is
// older than the seat lease TTL: a recreated stream has lost its consumers, and
// nothing announces it. NO ANSWER ENDS THE PASS: nobody is known to be without a
// mailbox then, and looking each up waits out an election per seat.
func (n *Node) EnsureMailboxes(ctx context.Context) {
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
	seats := addressable(n.cfg.Seats())

	missing, stale := n.mail.diff(seats, n.host.TTL(), time.Now())
	if len(missing) == 0 && !stale {
		// THE STEADY STATE, and it is silent: every seat in the company
		// has a mailbox and the set saying so is younger than a lease.
		// No question, no create, nothing sent to the broker at all.
		n.log.Debug("seat_mailboxes_converged", "seats", len(seats))
		return
	}

	// THE BROKER DECIDES, replacing whatever this node believed: a consumer that is
	// GONE and remembered as present leaves a seat's mail waiting for the life of
	// the process.
	asked := time.Now()
	named, err := n.missingMailboxes(ctx, seats)
	if err != nil {
		n.reportUnsaid(ctx, asked, len(seats), len(missing), err)
		return
	}
	unmade := n.mail.adopt(seats, named, time.Now())

	// BEST EFFORT PER SEAT: a failed create stays OUT of the set so the next
	// tick retries it, and a seat still missing one TTL later raises
	// [Node.alarmMissingMailbox] (*still failing* is news, one failure is not).
	created := 0
	for i, s := range unmade {
		handle := s.Handle
		inbox, group := topics.AgentInbox(s.ID), topics.AgentInboxGroup(s.ID)
		// REGISTERED FIRST: once the seat leaves the company its handle is gone
		// from the org the name derives from, and the record is what retirement
		// runs on. A failed registration is logged and the mailbox created
		// anyway: a seat whose mail nobody takes is worse than a mailbox the
		// sweep registers next tick.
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
		n.mail.begin(s.ID)
		made, err := n.cfg.Queue.EnsureSubscription(ctx, inbox, group)
		if errors.Is(err, queue.ErrNotLive) {
			// Returning rather than continuing: every remaining seat would
			// report the same thing.
			n.reportDeferred()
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
			if jsprovision.Unplaceable(err) {
				// TOO FEW SERVERS IS THE STREAM'S ANSWER, which the next
				// create would wait out as long to hear again. The broker
				// said that the rest are missing too, so they count as it.
				// "No leader" and silence end nothing: each can be this
				// mailbox's alone, a group of its own.
				for _, rest := range unmade[i+1:] {
					n.alarmMissingMailbox(rest, fmt.Errorf("the pass ended at %s's mailbox: %w", handle, err))
				}
				break
			}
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

// missingMailboxes is which of seats the broker holds no inbox mailbox for, or one
// without its priority lane, where a person's message would wait for nobody.
//
// THE PAIR IS WHAT IDENTIFIES ONE, never the subject: a consumer on a seat's inbox
// subject under another group belongs to somebody else, and the seat's control
// subscription is not its inbox.
func (n *Node) missingMailboxes(ctx context.Context, seats []placement.Seat) ([]placement.Seat, error) {
	pairs := make([]queue.Subscription, 0, len(seats))
	byPair := make(map[queue.Subscription]placement.Seat, len(seats))
	for _, s := range seats {
		pair := queue.Subscription{Topic: topics.AgentInbox(s.ID), Group: topics.AgentInboxGroup(s.ID)}
		pairs = append(pairs, pair)
		byPair[pair] = s
	}
	missing, err := n.cfg.Queue.MissingSubscriptions(ctx, pairs)
	if err != nil {
		return nil, err
	}
	out := make([]placement.Seat, 0, len(missing))
	for _, pair := range missing {
		out = append(out, byPair[pair])
	}
	return out, nil
}

// reportUnsaid says that the broker did not answer which mailboxes exist, asked at
// asked: one line for the whole pass, once that has lasted a seat lease, on the terms
// [Node.alarmMissingMailbox] states for one seat's. unknown is how many of the seats
// this node doesn't know to have a mailbox.
func (n *Node) reportUnsaid(ctx context.Context, asked time.Time, seats, unknown int, err error) {
	switch {
	case errors.Is(err, queue.ErrNotLive):
		n.reportDeferred()
		return
	case errors.Is(ctx.Err(), context.Canceled):
		// A DEADLINE IS NO EXCUSE: the broker was silent until then.
		n.reportInterrupted(ctx)
		return
	}
	ttl := n.host.TTL()
	outstanding, alarm := n.mail.unanswered(asked, ttl, time.Now())
	if !alarm {
		n.log.Debug("seat_mailboxes_unanswered", "error", err, "outstanding", outstanding)
		return
	}
	n.log.Warn("seat_mailboxes_unlisted", "error", err, "outstanding", outstanding, "grace", ttl,
		"seats", seats, "unknown", unknown,
		"detail", "for longer than a seat lease the broker has not said which seats have a "+
			"mailbox. One that has keeps it; one that has none gets none until the broker "+
			"answers, and its mail waits in the stream. The next pass asks again")
}

// reportDeferred says a pass met a queue that is not live, which is no fault here:
// not started yet (the boot apply runs before Start, and the node's own start does
// this again), or its broker client closed the connection for good
// (jetstream.ErrConnectionLost), which the node stops for on its own.
func (n *Node) reportDeferred() {
	n.log.Debug("seat_mailboxes_deferred",
		"detail", "the queue is not live: not started yet, in which "+
			"case the node's own start creates these, or stopping "+
			"for a connection its broker client closed for good")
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
// fleet tolerates an unserved seat has mail no node takes, unreported elsewhere.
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
			"waits and no turn takes it. The next tick retries it")
}

// enter takes the pass slot, reporting false where ctx ended first.
//
// A SLOT AND NOT A MUTEX, whose Lock ends only with the pass in flight: an apply
// with a bound of its own, or a node that is stopping, would wait out another's
// hung broker call.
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

// adopt replaces the set with what the broker answered, and reports which of the
// company's seats to ensure: the missing, and each whose create this node has begun and
// not seen come through, which a name does not settle ([mailboxes.begun]).
func (m *mailboxes) adopt(seats, missing []placement.Seat, now time.Time) []placement.Seat {
	m.mu.Lock()
	defer m.mu.Unlock()
	absent := make(map[uuid.UUID]struct{}, len(missing))
	for _, s := range missing {
		absent[s.ID] = struct{}{}
	}
	m.ensured = make(map[uuid.UUID]struct{}, len(seats))
	var ensure []placement.Seat
	for _, s := range seats {
		_, gone := absent[s.ID]
		if _, open := m.begun[s.ID]; gone || open {
			ensure = append(ensure, s)
			continue
		}
		m.ensured[s.ID] = struct{}{}
		delete(m.unmade, s.ID)
	}
	m.seededAt = now
	m.unsaid = overdue{}
	return ensure
}

// unanswered records that the broker did not say which mailboxes exist when asked at
// asked, and reports for how long it has not and whether that is now worth saying.
func (m *mailboxes) unanswered(asked time.Time, ttl time.Duration, now time.Time) (time.Duration, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.unsaid.since.IsZero() {
		m.unsaid.since = asked
	}
	return m.unsaid.outlasts(ttl, now)
}

// begin records that this node is about to ensure a seat's mailbox. BEFORE the call, so
// that no way out of it has to remember to; only [mailboxes.ensuredNow] takes it back.
func (m *mailboxes) begin(id uuid.UUID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.begun[id] = struct{}{}
}

// ensuredNow records a mailbox this node has just been told exists.
func (m *mailboxes) ensuredNow(id uuid.UUID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensured[id] = struct{}{}
	delete(m.begun, id)
	delete(m.unmade, id)
}

// missing records a failed ensure and reports how long this seat has been
// without a mailbox, and whether that is now worth saying out loud.
func (m *mailboxes) missing(id uuid.UUID, ttl time.Duration, now time.Time) (time.Duration, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	failing, known := m.unmade[id]
	if !known {
		failing = &overdue{since: now}
		m.unmade[id] = failing
	}
	return failing.outlasts(ttl, now)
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
	for id := range m.begun {
		if _, ok := keep[id]; !ok {
			delete(m.begun, id)
		}
	}
	for id := range m.unmade {
		if _, ok := keep[id]; !ok {
			delete(m.unmade, id)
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
