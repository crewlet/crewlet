package jetstream

import (
	"context"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
)

// delivery pairs a decoded event with the message it must be acked through,
// its stream sequence (zero where its metadata will not parse), the wait it came back
// from where this node handed it back on one ([attachment.gather]), whether it is
// held for the next drain ([attachment.keepForNextDrain]), so its return spends
// nothing, and whether it was taken with the gate already shut, over a pull a
// hold found open ([attachment.setBack]).
type delivery struct {
	msg        mail
	ev         *events.Event
	seq        uint64
	wait       sharedWait
	readmitted bool
	gateShut   bool
}

func eventOf(d delivery) *events.Event { return d.ev }

// SubscribeBatch attaches with batched, key-partitioned delivery.
//
// The cycle: drain what the broker holds (plus a linger window),
// partition by the key [queue.BatchKeyFunc] derives, dispatch one handler
// call per partition oldest-partition-first, and ack per partition. A
// failing partition never blocks or replays a different one from the same
// drain. Ten comments on one issue thus cost one agent turn, and what queued
// while an agent was busy coalesces into one batch.
func (q *Queue) SubscribeBatch(
	ctx context.Context,
	topic, group string,
	h queue.BatchHandler,
	key queue.BatchKeyFunc,
	opts *queue.BatchOptions,
) error {
	if opts == nil {
		opts = queue.DefaultBatchOptions()
	}
	return q.attach(ctx, topic, group, func(ctx context.Context, a *attachment) {
		for {
			if ctx.Err() != nil {
				return
			}
			// THE LOOP TOP [Queue.Loops] reports: the gate is read once,
			// and what it said is what the loop then does.
			shut := a.readGate()
			a.atTop(ctx, shut)
			if shut != "" {
				if a.waitOpen(ctx) != nil {
					return
				}
				continue
			}
			batch := a.drain(ctx, opts)
			if len(batch) == 0 {
				continue
			}
			// A stop or a hold that landed DURING the linger window must
			// not be flushed past: a paused inbox starts no turn. Set the
			// batch straight back ([attachment.setBack]). A cancelled context is teardown, so the
			// loop ends; a hold is released in place (ResumeTopic), so the
			// loop must `continue` as at its top — ending it would leave
			// the seat attached, owning its lease, and silently reading
			// nothing for the rest of the process's life.
			if ctx.Err() != nil {
				a.handBackUndispatched(ctx, batch, handBackStopping)
				return
			}
			if shut := a.gate(); shut != "" {
				a.setBack(ctx, batch, shut)
				continue
			}
			a.dispatchBatch(ctx, batch, h, key, opts)
		}
	})
}

// drain collects one cycle's worth of deliveries, then sends the spaced returns
// the loop owes behind them, or behind none waiting; a failed fetch keeps them
// owed ([attachment.sendSpaced]).
//
// Options are read HERE, once per cycle, so a live config reload takes effect
// on the next batch with no re-subscription — and once the cycle's FIRST
// MESSAGE IS IN HAND, not when the cycle starts: an idle cycle parks up to a
// poll ([Queue.fetchWait]) in that first fetch, and options read before it
// would apply a reload landing meanwhile only to the batch after the burst it
// was meant for. The window is measured from the first message, so that
// instant also says how long it is. A read the broker did not answer
// ([errUnanswered]) ends the drain with nothing ([attachment.keepPastFailedRead]).
func (a *attachment) drain(ctx context.Context, opts *queue.BatchOptions) []delivery {
	g := a.newDrained(queue.NewFilling(opts.EffectiveMaxBatch()), opts.EffectiveMaxBatch())
	// Counted for [Queue.InWindow], and cleared on every way out: what a
	// returned drain holds is no window's.
	g.windowed = &a.windowed
	defer a.windowed.Store(0)
	defer func() { a.putOff(ctx, g.kept) }()
	// THE PRIORITY LANE FIRST, all there is room for, without waiting: a
	// person's message gets into the drain while the topic's head is a
	// backlog nobody waits for, and is dispatched ahead of it
	// ([queue.OrderForDispatch]). The cap is read ahead of the first message
	// because the lane is asked before anything is known to wait; the window
	// is still read once a message is in hand. Then what is kept here, by a
	// Readmit, a hold, an unanswered read or a drain with no room for it,
	// fetched before anything the topic holds; what stays kept is gathered
	// before each turn ([attachment.gatherWaiting]).
	if err := g.readLane(readLane); err != nil {
		a.logLaneFetchErr(ctx, err)
		if g.unanswered(err) {
			return nil
		}
	}
	a.takeReadmitted(nil, g.take)
	// WITH ITS ASIDE LIST FULL a drain is what was handed back, and nothing new.
	if a.stopsFull(g.asideFull()) {
		if len(g.batch) == 0 {
			_ = a.waitOpen(ctx)
		}
		return g.batch
	}
	if len(g.batch) == 0 {
		end, err := pullAnswered, error(nil)
		for _, wait := range a.firstWaits() {
			//nolint:contextcheck // a fetch runs on the attachment's fetch scope, never the loop's: see [attachment.fetching]
			end, err = g.fetch(wait)
			if err != nil || len(g.batch) > 0 || end != pullAnswered || ctx.Err() != nil || !a.asksForNone() {
				break
			}
		}
		if err != nil && len(g.batch) == 0 {
			a.logFetchErr(ctx, err)
			return nil
		}
		if g.unanswered(err) {
			// WITH SOME MAIL IN HAND TOO: more may wait behind it ([puller.standFor]).
			a.logTailFetchErr(ctx, err)
			return nil
		}
		if err != nil {
			// WHAT CAME BEFORE THE FAILURE is this loop's to dispatch or hand
			// back, never to drop; the next cycle's fetch meets the failure.
			a.sendSpaced()
			return g.batch
		}
		if len(g.batch) == 0 {
			if end == pullNone {
				a.sendSpaced()
				a.behindUnlessHead(nil, g.take)
				return g.batch
			}
			a.sendSpacedIfEmptied()
			return nil
		}
	}
	g.limit(opts.EffectiveMaxBatch())
	linger := opts.EffectiveLinger()

	// The linger window is measured from the FIRST message and is fixed,
	// not sliding: a steady trickle must not delay dispatch unboundedly.
	// Its end is read off [lingerClock]. While it is open a fetch waits for
	// arrivals, a poll at most; once it closes, WHAT THE TOPIC HOLDS NOW is
	// read, as the broker answers, into the room that is left. With linger 0
	// (the default) that is the whole tail, at no added latency: what piled up
	// while the last handler ran comes back in it.
	//
	// A REDELIVERY FIRST IN HAND is given a moment ahead of it, for the messages
	// that failed with it to come due too ([gatherReturns]), unless this node knows
	// which those are, and waits for them below.
	returned := !g.batch[0].readmitted && nthDelivery(g.batch[0].msg) > 1 && g.open()
	known := g.batch[0].wait != sharedWait{}
	if returned && !known && linger < gatherReturns && sleep(ctx, gatherReturns) != nil {
		return g.batch
	}
	clock := a.q.windowClock()
	deadline := clock.Now().Add(linger)
	defer a.lingering.Store(false)
	for g.open() {
		if ctx.Err() != nil || a.blocked() {
			break
		}
		remaining := deadline.Sub(clock.Now())
		if remaining <= 0 {
			if err := g.readNow(readTail, a.cons); g.unanswered(err) {
				a.logTailFetchErr(ctx, err)
				return nil
			}
			break
		}
		//nolint:contextcheck // the attachment's fetch scope, as above
		if _, err := g.fetch(min(remaining, a.q.fetchWait())); err != nil {
			// A WAIT IT WAS GIVEN IS NO ANSWER: its pull may have stated none
			// ([puller.standFor]), and what it was for may be older than what is
			// handed out next.
			if g.unanswered(err) {
				a.logTailFetchErr(ctx, err)
				return nil
			}
			break
		}
		// THE WINDOW HAS OUTLIVED A FETCH, so what is collected from here is
		// collected because the window is open. Only a window longer than the
		// poll ([Queue.fetchWait]) gets here; the conformance harness polls
		// every 25 ms.
		if clock.Now().Before(deadline) {
			a.lingering.Store(true)
		}
	}
	if returned && g.open() {
		// AND THE LANE'S SHARE OF THEM, due with the topic's and handed out by a
		// consumer of its own.
		if err := g.readLane(readLane); err != nil {
			a.logLaneFetchErr(ctx, err)
			if g.unanswered(err) {
				return nil
			}
		}
	}
	if err := a.gather(ctx, g); err != nil {
		a.logTailFetchErr(ctx, err)
		if g.unanswered(err) {
			return nil
		}
	}
	a.sendSpaced()
	a.behindUnlessHead(g.batch, g.take)
	return g.batch
}

// putOff keeps items, which a drain was handed and had no room for, for the next one
// ([attachment.keepForNextDrain]), or sets them back where the gate shut meanwhile.
func (a *attachment) putOff(ctx context.Context, items []delivery) {
	if len(items) == 0 {
		return
	}
	if shut := a.gate(); shut != "" {
		a.setBack(ctx, items, shut)
		return
	}
	a.keepForNextDrain(items)
}

// logTailFetchErr reports a drain's read past its first message that the broker
// did not answer within its bound ([Queue.unansweredRead]), which ended the drain.
func (a *attachment) logTailFetchErr(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}
	a.log.Warn("fetch_failed", "error", err.Error(),
		"detail", "the broker did not answer a drain's read of its mail within a third "+
			"of the ack window; the drain ends, and what it held waits, unspent, for the next")
}

// lingerClock is what a drain's linger window ends on: the wall clock, unless
// this package's own tests hand the queue another (Config.clock), so a
// conformance case can land a verb inside an open window and only then end it.
// It decides the window's end and nothing else; each fetch keeps its expiry on
// the wall clock (package doc, "A linger window ends on a clock the
// conformance suite can move").
type lingerClock interface {
	Now() time.Time
}

// wallClock is the wall clock as a [lingerClock].
type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }

// windowClock is the clock q's drains end their linger windows on, and the one
// place an unset Config.clock is read as the wall clock.
func (q *Queue) windowClock() lingerClock {
	if q.cfg.clock != nil {
		return q.cfg.clock
	}
	return wallClock{}
}

// toDelivery is msg decoded, taken by a, whose earlier delivery of the same
// message a holds no longer ([attachment.supersede]).
func (a *attachment) toDelivery(msg mail) (delivery, bool) {
	ev, ok := a.decode(msg)
	if !ok {
		return delivery{}, false
	}
	d := delivery{msg: msg, ev: ev, gateShut: a.blocked()}
	if md, err := msg.Metadata(); err == nil {
		d.seq = md.Sequence.Stream
	}
	d.wait = a.supersede(d)
	return d, true
}

// inHand is held with d, in the place of an earlier delivery of its message
// where held has one.
func inHand(held []delivery, d delivery) []delivery {
	if i := slices.IndexFunc(held, d.sameMessage); i >= 0 {
		held[i] = d
		return held
	}
	return append(held, d)
}

// sameMessage reports whether d and e are deliveries of one message. One whose
// metadata will not parse is no other's.
func (d delivery) sameMessage(e delivery) bool { return d.seq != 0 && d.seq == e.seq }

// dispatchBatch partitions a drain and runs one handler per partition, asking
// before each what waits to run with it or ahead of it
// ([attachment.gatherWaiting]). Which messages share a turn is the contract's to
// decide ([queue.Dispatch]).
func (a *attachment) dispatchBatch(ctx context.Context, batch []delivery, h queue.BatchHandler,
	key queue.BatchKeyFunc, opts *queue.BatchOptions) {

	left := queue.NewDispatch(batch, key, a.mailbag(), opts.TurnHolds(), &a.tried)
	defer a.waitInDrain(nil)
	a.waitInDrain(left.Rest())

	for between := false; len(left.Rest()) > 0; between = true {
		gathered, answered := a.gatherWaiting(ctx, left, opts.EffectiveMaxBatch(), between)
		if !answered {
			a.keepPastFailedRead(left.Rest())
			return
		}
		// A deferral, a detach or a pause taken mid-drain stops the rest: the
		// remaining partitions wait out a hold here ([attachment.setBack]), and
		// otherwise go back unhandled, to the successor.
		//
		// UNHANDLED IS NOT UNCHARGED: a fetch already spent their
		// delivery, so the hand-back only decides whether the last one
		// dead-letters with a copy or is dropped by MaxDeliver in silence.
		// That is the contract's rule ([queue.DeliveriesLeft]).
		if shut := a.gate(); shut != "" {
			a.waitInDrain(nil)
			a.setBack(ctx, left.Rest(), shut)
			return
		}
		// A GATE THAT SHUT AND OPENED AGAIN left the lane unread.
		if !gathered {
			continue
		}
		part, _ := left.Next()
		a.waitInDrain(left.Rest())

		evs := make([]*events.Event, len(part.Items))
		for i, d := range part.Items {
			evs[i] = d.ev
		}

		a.q.beginHandler()
		done := a.runningOn(evs...)
		// EACH MESSAGE'S OWN HEADROOM, and the partition's folded from
		// them: one outcome spends a delivery of every message, so the
		// nearest its budget dead-letters first, while a handler deciding
		// about ONE event asks what that message has left
		// ([queue.DeliveriesLeft], [queue.DeliveriesLeftFor]).
		a.beginDispatch()
		res := runBatchHandler(a.withDelivery(ctx, part.Items...), a.log, evs, h)

		queue.LogBatchResult(ctx, a.log, a.key.topic, a.key.group, part.Key, evs, res)
		// WHAT THE OUTCOME SETTLES, not always what ran: a failure may leave
		// messages to be tried alone, next, or settle ones it leaves untried.
		settled := left.Ran(part, res.Outcome)
		a.waitInDrain(left.Rest())
		a.applyPartition(ctx, part.Key, settled, res)
		if res.Outcome != queue.OutcomeDefer {
			a.settleHeads(settled...)
		}
		// IN FLIGHT UNTIL THE OUTCOME IS SETTLED, a dead letter's keep
		// included ([attachment.dispatchOne]).
		a.q.endHandler()
		// AFTER THE OUTCOME IS APPLIED: only then does an acked message
		// leave the consumer's unfinished count.
		done()
	}
}

// mailbag is how a plan reads a's deliveries.
func (a *attachment) mailbag() queue.Mail[delivery] {
	return queue.Mail[delivery]{EventOf: eventOf, Attempt: a.attemptOf, Size: delivery.size, FailedWith: delivery.failedWith}
}

// gatherWaiting puts into left what waits to run before its next partition or in it:
// the lane's mail, where read says to ask for it, and what a keeps of the
// conversations left holds ([queue.Dispatch.Gather]). It reports whether all of that was
// asked, no gate shutting meanwhile, and whether the broker answered: NO PARTITION RUNS
// PAST A LANE READ IT DID NOT, for one may wait there (lane.go in internal/queue).
//
// Where lane mail had no room and is kept, THE LANE IS READ AGAIN, so that it holds up no
// person of another conversation, up to a drain's worth of it ([drained.readLane]).
func (a *attachment) gatherWaiting(ctx context.Context, left *queue.Dispatch[delivery], maxBatch int,
	read bool) (gathered, answered bool) {

	for !a.blocked() {
		if read {
			g := a.newDrained(left.LaneRoom(maxBatch), maxBatch)
			// ONE STILL WAITING ITS TURN whose window a long handler outlasted is
			// that partition's already.
			g.replace = func(d delivery) bool {
				return left.Replace(d.sameMessage, func(was delivery) delivery {
					d.readmitted = was.readmitted
					return d
				})
			}
			g.holds, g.inHand = left.Holds, keptOf(left.Rest())
			if err := g.readLane(readLaneBetween); err != nil {
				a.logLaneFetchErr(ctx, err)
				if g.unanswered(err) {
					return false, false
				}
			}
			left.Join(append(g.batch, g.kept...))
		}
		joins, later := left.Gather(a.keeps(), maxBatch)
		a.takeReadmitted(func(d delivery) bool { return slices.ContainsFunc(joins, d.sameMessage) },
			func(delivery) bool { return true })
		left.Take(joins)
		a.putOff(ctx, later)
		if read = slices.ContainsFunc(later, func(d delivery) bool { return queue.Prioritized(d.ev) }); !read {
			return true, true
		}
	}
	return false, true
}

// applyPartition applies one outcome to every message it settles
// ([queue.Dispatch.Ran]), alike: the handler saw a partition as a unit, and
// acking some and NAKing others would hand the successor a partial one.
func (a *attachment) applyPartition(ctx context.Context, batchKey string, items []delivery, res queue.Result) {
	items = a.newest(items)

	switch res.Outcome {
	case queue.OutcomeAck:
		for _, d := range items {
			// FORGOTTEN FIRST, for [attachment.apply]'s reason: a
			// later redelivery of the same sequence must not carry
			// these failures, and the map must not grow for the
			// attachment's life.
			var mark uint64
			if md, err := d.msg.Metadata(); err == nil {
				mark = a.settled(md.Sequence.Stream)
			}
			if err := d.msg.Ack(); err != nil {
				a.log.Warn("ack_failed", "error", err.Error())
			}
			a.clearMark(ctx, mark)
		}
	case queue.OutcomeDefer:
		retired := make([]bool, len(items))
		for i, d := range items {
			retired[i] = a.handBack(ctx, d.msg, d.ev, res.Reason)
		}
		a.deferAtHead(items, retired)
	case queue.OutcomeNak:
		a.nakPartition(ctx, batchKey, items, res.FailsMessage())
	case queue.OutcomePass:
		// The attachment goes on taking mail ([attachment.pass]).
		a.passPartition(ctx, items, res.Reason)
	case queue.OutcomeAside:
		a.setAside(ctx, items, res.Key)
	}
}

// nakAll hands a whole batch back — a deferral or a pause that landed mid-drain,
// or teardown — for reason. Nothing is wrong with any of these
// messages.
//
// THROUGH THE BUDGET CHECK ([attachment.handBack]), because a Nak spends a
// delivery whatever it means: a bare msg.Nak() lets a message whose deliveries
// lease moves and sandbox parks spent be discarded by MaxDeliver in silence,
// with no dead-letter copy and no `dead_lettered` line.
func (a *attachment) nakAll(ctx context.Context, items []delivery, reason string) {
	for _, d := range items {
		a.handBack(ctx, d.msg, d.ev, reason)
	}
}

// handBackUndispatched hands back what a drain fetched and this consumer will
// not dispatch — a stop, a pause, a quiesce or a detach met before a handler
// ran — for reason ([attachment.nakAll]).
//
// IN FLIGHT UNTIL IT IS SETTLED, though no handler runs
// ([attachment.dispatchOne]): a hand-back may dead-letter, and that keep
// crosses a link at its bytes' pace under a drain that would otherwise read
// the queue as idle and stop it.
func (a *attachment) handBackUndispatched(ctx context.Context, items []delivery, reason string) {
	a.q.beginHandler()
	defer a.q.endHandler()
	a.nakAll(ctx, items, reason)
}
