package jetstream

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/queue"
)

// A FAILED PARTITION HAS ONE WAIT, drawn once, so its messages come back in one
// fetch and are one turn again. Each drawing its own ([nakJitter]) came back
// alone: thirteen messages failing together were some seventy turns a minute in
// place of six. The broker holds the wait, on each message, so it outlives this
// node; what is kept here is only WHEN a key's failed messages are due, for mail
// of the key that fails meanwhile to come back with them rather than on a
// schedule of its own. A PERSON'S MESSAGE KEEPS ITS OWN, somebody is waiting on
// it, until that has grown to the partition's.

// gatherReturns is how long a drain whose first message is a redelivery this node knows
// nothing of goes on collecting, on a seat's next holder or after a node died: messages
// returned for one instant are handed out some milliseconds apart, and a dead node's as
// far apart as it was handed them. ONLY AS FAR AS THEY COME WITHIN IT are they one turn:
// a broker slower than that makes two of them, one turn more and nothing lost. A longer
// wait would be every such redelivery's. What this node handed back itself it waits for
// by name instead ([attachment.gather]).
const gatherReturns = 50 * time.Millisecond

// sharedWait names one wait a partition key's failed messages were sent back on, by the
// instant it ends too: a key's next wait is another. Zero is none.
type sharedWait struct {
	key string
	due time.Time
}

// keyWait is the wait a partition key's failed messages share.
type keyWait struct {
	// failures is how often the one that had failed most had: what the wait
	// doubled by.
	failures uint64
	delay    time.Duration
	// due is when it ends, zero until the returns that wait it are sent
	// ([attachment.sendSpaced]).
	due time.Time
}

// left is what remains of the wait at now.
func (w keyWait) left(now time.Time) time.Duration {
	if w.due.IsZero() {
		return w.delay
	}
	return w.due.Sub(now)
}

// nakPartition returns the failed messages of one partition key, each counted as
// failed and dead-lettered on its own budget ([attachment.returnMsg]); itself is
// [attachment.nakOrDeadLetter]'s.
func (a *attachment) nakPartition(ctx context.Context, key string, items []delivery, itself bool) {
	failures := make([]uint64, len(items))
	var most uint64
	for i, d := range items {
		failures[i] = a.countFailure(ctx, d.msg, itself)
		most = max(most, failures[i])
	}
	// ONE DRAW FOR EACH COUNT, or a person's two messages that failed together
	// would part.
	drawn := map[uint64]time.Duration{}
	draw := func(n uint64) time.Duration {
		if _, ok := drawn[n]; !ok {
			drawn[n] = a.q.nakBackoff(n)
		}
		return drawn[n]
	}
	wait := a.waitOf(key, most, draw)
	for i, d := range items {
		back := spacedReturn{key: key}
		if queue.Prioritized(d.ev) && failures[i] < wait.failures {
			if own := draw(failures[i]); own < wait.left(time.Now()) {
				back = spacedReturn{delay: own}
			}
		}
		a.giveBack(ctx, d.msg, d.ev, back, queue.OutcomeNak, "", itself)
	}
}

// waitOf is the wait of key's messages that failed now, the most failed of them
// for the nth time: the one its other failed messages are on, or a new one where
// there is none, or where these failed more often than those. A new one is waited
// by every return of the key still owed too.
func (a *attachment) waitOf(key string, n uint64, draw func(uint64) time.Duration) keyWait {
	a.spacedMu.Lock()
	defer a.spacedMu.Unlock()
	now := time.Now()
	// ONE NO RETURN STARTED IS OVER TOO once none is owed on it: its messages
	// were dead-lettered, or newer deliveries took their place.
	maps.DeleteFunc(a.waits, func(key string, w keyWait) bool {
		if w.due.IsZero() {
			return !slices.ContainsFunc(a.spaced, func(r spacedReturn) bool { return r.key == key })
		}
		return w.left(now) <= 0
	})
	if w, ok := a.waits[key]; ok && n <= w.failures {
		return w
	}
	if a.waits == nil {
		a.waits = map[string]keyWait{}
	}
	w := keyWait{failures: n, delay: draw(n)}
	a.waits[key] = w
	return w
}

// gather reads on while g, what a drain has in hand, holds a message of a failed
// batch this node handed back and another of the same wait has not come yet: the broker
// may hand them out further apart than any fixed wait, 64 ms past due on two busy cores
// (#3577). UNTIL [returnLate] PAST THE WAIT'S END, whenever the drain began and whatever
// comes meanwhile, so one that can't come, purged or its hand-back lost
// ([attachment.repeatLost]), costs its batch that once. One retired is never waited for:
// only what goes back to the broker is remembered, and only on a seat's inbox and lane,
// whose one reader this is ([attachment.awaitLocked]).
//
// EACH READ STANDS FOR gatherReturns AT MOST, then the gate is read again: ended early it
// would stay at the broker and take mail for nobody.
func (a *attachment) gather(ctx context.Context, g *drained) error {
	if a.lane == nil {
		return nil
	}
	boxes := []mailbox{a.cons, a.lane}
	shut := func() bool { return ctx.Err() != nil || a.blocked() }
	// ONE MESSAGE A READ, though the drain is full by its bytes: a batch's room is kept
	// ([queue.Filling.Returns]), and what else comes is put off, until that is a drain's
	// worth too ([drained.overrun]).
	missing := func(box mailbox) (n, late int, left time.Duration) {
		if len(g.batch) >= g.maxBatch || g.overrun() {
			return 0, 0, 0
		}
		return a.missing(g.batch, box.consumer(), time.Now())
	}
	for reading := true; reading; {
		reading = false
		for _, box := range boxes {
			if shut() {
				return nil
			}
			n, _, left := missing(box)
			if n <= 0 {
				continue
			}
			reading = true
			wait := min(left, gatherReturns)
			//nolint:contextcheck // a fetch runs on the attachment's fetch scope, never the loop's: see [attachment.fetching]
			if _, err := a.readFrom(box, 1, 0, wait, g.collect); errors.Is(err, errUnanswered) {
				return err // its pull stated no wait ([puller.standFor])
			} else if err != nil {
				_ = sleep(ctx, wait) // ended early or not, the gate is read next
			}
		}
	}
	// AND WHAT IS THERE BY NOW, where one is still missing: a process that stalled in a
	// read wakes past the bound with the message long out. Until the broker has no more,
	// not for the number missing, which newer mail ahead of it would use up.
	for _, box := range boxes {
		for came := true; came; {
			if shut() {
				return nil
			}
			if _, late, _ := missing(box); late == 0 {
				break
			}
			came = false
			if _, err := a.readNow(readLate, box, 1, 0, func(msg mail) {
				came = true
				g.collect(msg)
			}); errors.Is(err, errUnanswered) {
				return err
			}
		}
	}
	return nil
}

// owed is what the messages handed back with one of batch, or with d, and not come yet
// encode to: the room a drain keeps for them ([queue.Filling.Takes]). NOT D'S OWN where d
// was put off already: a batch too large for what a drain's first mail leaves would be
// put off for ever.
func (a *attachment) owed(batch []delivery, d delivery) int {
	a.spacedMu.Lock()
	defer a.spacedMu.Unlock()
	total := 0
	for _, r := range a.returned {
		if r.wait == (sharedWait{}) {
			continue
		}
		if !d.readmitted && r.wait == d.wait ||
			slices.ContainsFunc(batch, func(held delivery) bool { return held.wait == r.wait }) {
			total += len(r.msg.Data())
		}
	}
	return total
}

// missing is how many messages handed back on a wait one of batch was on have not come
// from consumer again: n that are still waited for, left at the longest, and late past it.
func (a *attachment) missing(batch []delivery, consumer string, now time.Time) (n, late int, left time.Duration) {
	a.spacedMu.Lock()
	defer a.spacedMu.Unlock()
	for _, r := range a.returned {
		if r.wait == (sharedWait{}) || r.consumer != consumer ||
			!slices.ContainsFunc(batch, func(d delivery) bool { return d.wait == r.wait }) {
			continue
		}
		if until := r.wait.due.Add(returnLate).Sub(now); until > 0 {
			n, left = n+1, max(left, until)
		} else {
			late++
		}
	}
	return n, late, left
}

// delayOf is how long r waits from now, as it is sent; under spacedMu. A wait
// shared by its key starts with the first return of it that is sent.
func (a *attachment) delayOf(r spacedReturn, now time.Time) time.Duration {
	if r.key == "" {
		return r.delay
	}
	w := a.waits[r.key]
	if w.due.IsZero() {
		w.due = now.Add(w.delay)
		a.waits[r.key] = w
	}
	// NEVER NOTHING, which the client would send as a return with no delay.
	return max(w.left(now), time.Millisecond)
}

// passPartition returns a partition for a peer ([attachment.pass]), spaced once
// by the delivery count of the message that has most: apart, the peer that can
// handle it would run it as one turn per message.
func (a *attachment) passPartition(ctx context.Context, items []delivery, reason string) {
	var most uint64 = 1
	for _, d := range items {
		most = max(most, nthDelivery(d.msg))
	}
	delay := a.q.nakBackoff(most)
	for _, d := range items {
		a.returnMsg(ctx, d.msg, d.ev, delay, queue.OutcomePass, reason, false)
	}
}

// nthDelivery is which of its deliveries msg is, the first where its metadata
// will not parse.
func nthDelivery(msg mail) uint64 {
	if md, err := msg.Metadata(); err == nil {
		return max(md.NumDelivered, 1)
	}
	return 1
}

// attemptOf is d's place in its budget, as the contract's rule on which messages
// share a turn reads it ([queue.Dispatch]).
func (a *attachment) attemptOf(d delivery) queue.Attempt {
	//nolint:gosec // a delivery count is bounded by the consumer's MaxDeliver
	return queue.Attempt{Nth: int(nthDelivery(d.msg)), Budget: budgetFor(a.q.cfg)}
}
