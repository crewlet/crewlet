package sandbox

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/backoff"
)

// A SEAT WHOSE RUNS CANNOT BE READ starts nothing beside them, as a delivery may be work one
// of them is on: until the store says, the deliveries in hand wait aside under [UnreadKey],
// spending nothing, and the inbox is held. One wait a seat, which asks for the seat's runs
// itself, so a silent store is asked once a wait whatever the seat has waiting, and a list
// with no room left costs one delivery in all while the listing is silent. Deferred instead,
// each renewal of the seat would spend a delivery of its mail, and a few minutes of silence
// retire it.

// UnreadKey is the key a delivery waits aside under until its seat's runs can be read
// ([Coordinator.AwaitRuns]). It is no run's and no conversation's, as [EmailKey] is.
const UnreadKey = "node/runs-unread"

// unreadRuns is one seat's wait. It is kept once the store answered until a delivery was
// decided ([Coordinator.RunsRead]): what that reads besides the listing, or has to write, may
// go unanswered still, and the next wait is then longer than the last.
type unreadRuns struct {
	since time.Time
	tries int
	// waiting says the seat's mail waits, and its inbox is held.
	waiting bool
	stop    func() bool
}

// AwaitRuns begins handle's wait for its runs to be read, why saying what was not, or joins
// the one under way. False is a node that hands nothing back, as it stops or no longer has
// the seat: the caller defers.
func (c *Coordinator) AwaitRuns(ctx context.Context, handle string, why error) bool {
	if _, held := c.leaseOf(handle); !held || c.hold == nil {
		return false
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return false
	}
	u := c.unread[handle]
	first := u == nil
	if first {
		u = &unreadRuns{since: c.now()}
		c.unread[handle] = u
	}
	if !u.waiting {
		u.waiting = true
		c.askRunsLaterLocked(handle, u)
	}
	c.mu.Unlock()
	if first {
		log.WarnContext(ctx, "sandbox_seat_runs_unread", "agent", handle, "error", why.Error(),
			"detail", "its mail waits, spending no delivery, until what its runs work on can be read")
	}
	c.reconcileHold(ctx, handle)
	return true
}

// AwaitsRuns reports whether handle's mail waits so: a delivery that reaches the seat all the
// same waits with it and asks nothing. It asks again for a hold the queue refused.
func (c *Coordinator) AwaitsRuns(ctx context.Context, handle string) bool {
	c.mu.Lock()
	waits := c.awaitsRunsLocked(handle)
	c.mu.Unlock()
	if waits {
		c.reconcileHold(ctx, handle)
	}
	return waits
}

// awaitsRunsLocked is [Coordinator.AwaitsRuns] under mu.
func (c *Coordinator) awaitsRunsLocked(handle string) bool {
	u := c.unread[handle]
	return u != nil && u.waiting
}

// RunsRead says a delivery of handle's was decided, whatever on: a later wait begins anew.
func (c *Coordinator) RunsRead(ctx context.Context, handle string) {
	c.mu.Lock()
	u := c.unread[handle]
	over := u != nil && !u.waiting
	if over {
		delete(c.unread, handle)
	}
	c.mu.Unlock()
	if over {
		log.InfoContext(ctx, "sandbox_seat_runs_read", "agent", handle,
			"waited_s", c.now().Sub(u.since).Seconds())
	}
}

// unreadJitter spreads a seat's looks by a fifth, as the engine's router does its reads
// (routeRetryJitter): evenly spaced, a store that answers for a few seconds in every thirty is
// missed each time.
const unreadJitter = 0.2

// unreadDelay is how long a wait's look comes after tries of them: as far apart as a recorded
// answer's tries ([answerRetryDelay]), spread. A store back after a moment costs the seat a
// second, one silent for long is asked as often as it is for an owed recount.
func unreadDelay(tries int) time.Duration {
	return min(answerRetryCeiling, backoff.Jitter(answerRetryDelay(tries), unreadJitter))
}

// askRunsLaterLocked arms u's next look ([unreadDelay]). The caller holds c.mu.
func (c *Coordinator) askRunsLaterLocked(handle string, u *unreadRuns) {
	u.tries++
	c.inflight.Add(1)
	u.stop = c.after(unreadDelay(u.tries), func() {
		defer c.inflight.Done()
		c.askRuns(handle, u)
	})
}

// askRuns is u's look: it hands back what waits once the store lists handle's runs, or the
// seat has none left to ask about, and else waits on.
func (c *Coordinator) askRuns(handle string, u *unreadRuns) {
	c.mu.Lock()
	due := c.unread[handle] == u
	if due {
		u.stop = nil
	}
	c.mu.Unlock()
	if !due {
		return
	}
	if _, held := c.leaseOf(handle); !held {
		c.mu.Lock()
		if c.unread[handle] == u {
			delete(c.unread, handle)
		}
		c.mu.Unlock()
		return
	}
	ctx := c.life
	_, silent := c.pending.ListActiveForSeat(ctx, handle)
	count := c.SeatCount(handle)
	if silent != nil && (count.Holding > 0 || count.Waiting > 0) {
		c.waitOn(handle, u)
		return
	}
	// OVER BEFORE THE MAIL IS HANDED BACK: a delivery that arrives meanwhile asks for itself,
	// where one that still joined this wait would be left aside by it.
	c.mu.Lock()
	over := c.unread[handle] == u
	u.waiting = u.waiting && !over
	c.mu.Unlock()
	if !over {
		return
	}
	if _, err := c.HandBack(ctx, handle, UnreadKey); err != nil {
		log.WarnContext(ctx, "sandbox_unread_wait_kept", "agent", handle, "error", err.Error(),
			"detail", "the mail stays aside and is handed back at the next try")
		// A WAIT OF ITS OWN where a delivery decided meanwhile ended this one ([Coordinator.RunsRead]).
		c.AwaitRuns(ctx, handle, err)
	}
}

// waitOn arms the next look of u, whose mail waits still, unless the seat was let go or the
// node stops.
func (c *Coordinator) waitOn(handle string, u *unreadRuns) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed && c.unread[handle] == u {
		c.askRunsLaterLocked(handle, u)
	}
}

// dropUnreadLocked ends handle's wait, its armed look cancelled: the seat's release, or the
// node's stop, hands its aside mail back. The caller holds c.mu.
func (c *Coordinator) dropUnreadLocked(handle string) {
	if u := c.unread[handle]; u != nil {
		if u.stop != nil && u.stop() {
			c.inflight.Done()
		}
		delete(c.unread, handle)
	}
}
