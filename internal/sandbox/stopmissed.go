package sandbox

import "context"

// A stop leaves a claimed completion alone, since the turn it resumes hears the
// stop from the seat's fence ([Coordinator.StopSeat]). A job given up with its
// box out of reach ([PendingRun.ClaimedUnreached]) may have no such turn: its
// collection fails or finds it at work, its claim goes back and it works on. So
// that hand-back makes the stop the claim hid the run from: ONE ASKED SINCE THE
// CLAIM BEGAN, OR STILL BEING MADE THEN, a stop being counted before it lists the
// seat's runs and out until it has decided them all, so the hand-back finds it
// whichever of its reads or writes the claim got ahead of. IN THIS NODE'S MEMORY:
// a claim whose node goes is reaped by the seat's next holder, which ends its run
// ([Coordinator.reapTail]).

// seatStops is who asked for the last stop of a seat this node made, and how
// many it is making now. How many were asked is [Coordinator.signals]'s.
type seatStops struct {
	by  RunStop
	out uint64
}

// stopBegins counts a stop of handle's seat that by asked for, and as being
// made until the returned function is called.
func (c *Coordinator) stopBegins(handle string, by RunStop) (made func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.signals[signal{cond: stopLanded, handle: handle}]++
	c.stops[handle] = seatStops{by: by, out: c.stops[handle].out + 1}
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		s := c.stops[handle]
		s.out--
		c.stops[handle] = s
	}
}

// stopsMadeLocked is how many stops of handle's seat this node has made whole.
// The caller holds c.mu.
func (c *Coordinator) stopsMadeLocked(handle string) uint64 {
	return c.signals[signal{cond: stopLanded, handle: handle}] - c.stops[handle].out
}

// stopMissedLocked is the stop that cr's claim hid its run from, for the caller
// to make once cr's release is answered and c.mu is let go, or nil for none. Of
// a job given up unreached, every other claim's being over; of that job alone;
// and only as the store then finds it, so a run that moved on is left to what
// moved it. THE ATTEMPT IS HELD UNTIL THEN, so a claim of the job that wins first
// counts its stops from this one's and hands them on. The caller holds c.mu, in
// the step that takes the release's answer.
func (c *Coordinator) stopMissedLocked(ctx context.Context, cr *claimRelease) func() {
	run := cr.run
	handle := run.AgentHandle
	if !run.ClaimedUnreached || c.signals[signal{cond: stopLanded, handle: handle}] == cr.stops {
		return nil
	}
	by := c.stops[handle].by
	done := c.attemptLocked(handle, run.TurnID, cr.stops)
	return func() {
		defer done()
		fence, held := c.leaseOf(handle)
		if !held {
			log.WarnContext(ctx, "sandbox_stop_left_to_holder", "turn_id", run.TurnID, "seat", handle,
				"launch_id", run.LaunchID, "by", by.By,
				"detail", "the stop landed while this node was collecting the run's job, and the seat has "+
					"left this node since; the seat's next holder stops the run where its pause asks for it")
			return
		}
		run.Status = cr.release.To
		if c.stopRun(ctx, handle, fence, by, run) {
			recountCtx, cancel := detached(ctx)
			defer cancel()
			c.syncSeat(recountCtx, handle)
		}
	}
}
