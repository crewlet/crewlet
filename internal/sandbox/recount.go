package sandbox

import "context"

// owedRecount is a recount of a seat that the store has not answered, made again
// every [answerRetryCeiling] until one is ([Coordinator.syncSeat]).
//
// A RECOUNT IS OFTEN ITS SEAT'S LAST: a run's ending asks for it, and a seat whose
// cap is full of runs that are gone starts none that would bring another. So
// whoever asks owes nothing: what the store left unanswered is this node's to ask
// again, for every caller, until it lets the seat go ([Coordinator.ReleaseSeat])
// or stops.
type owedRecount struct{ stop func() bool }

// oweRecountLocked arms handle's next recount, in place of one armed before, and
// reports whether it did: a coordinator that stopped owes none. The caller holds c.mu.
func (c *Coordinator) oweRecountLocked(handle string) bool {
	c.dropRecountLocked(handle)
	if c.closed {
		return false
	}
	owed := &owedRecount{}
	c.recounts[handle] = owed
	c.inflight.Add(1)
	owed.stop = c.after(answerRetryCeiling, func() {
		defer c.inflight.Done()
		c.recountOwed(handle, owed)
	})
	return true
}

// recountOwed is the try that owed armed. A seat this node no longer has is not
// counted: its next holder's recovery counts it afresh.
func (c *Coordinator) recountOwed(handle string, owed *owedRecount) {
	_, held := c.leaseOf(handle)
	c.mu.Lock()
	due := c.recounts[handle] == owed
	if due {
		owed.stop = nil
		if !held {
			delete(c.recounts, handle)
		}
	}
	c.mu.Unlock()
	if due && held {
		c.syncSeat(c.life, handle)
	}
}

// recountedLocked settles what handle owed as a recount of it began: one owed since
// is for what that recount may have read too early. The caller holds c.mu.
func (c *Coordinator) recountedLocked(handle string, owed *owedRecount) {
	if owed != nil && c.recounts[handle] == owed {
		c.dropRecountLocked(handle)
	}
}

// dropRecountLocked forgets handle's owed recount, its armed try cancelled. The
// caller holds c.mu.
func (c *Coordinator) dropRecountLocked(handle string) {
	if owed := c.recounts[handle]; owed != nil {
		if owed.stop != nil && owed.stop() {
			c.inflight.Done()
		}
		delete(c.recounts, handle)
	}
}

// oweRecount is [Coordinator.oweRecountLocked], saying why.
func (c *Coordinator) oweRecount(ctx context.Context, handle, event string, args ...any) {
	c.mu.Lock()
	armed := c.oweRecountLocked(handle)
	c.mu.Unlock()
	if !armed {
		return
	}
	log.WarnContext(ctx, event, append([]any{"agent", handle, "retry_in_s", answerRetryCeiling.Seconds(),
		"detail", "the counts this node already kept stand until the seat's runs are counted again"}, args...)...)
}
