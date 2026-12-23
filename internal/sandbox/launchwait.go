package sandbox

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// A LAUNCH'S WAIT IS OVER ONCE ITS LAUNCH IS. What it waits for (room on its node,
// boxadmit.go, or a cluster that does not answer, kept_unread.go) may take long, and
// the turn's context ends for neither a person's stop, a seat that moved nor a drain.
// So the wait asks after them itself.

// waitAsksEvery is how often a launch's wait asks whether it is over: a person's
// stop reaches the turn within a second, and each ask reads this node's memory.
const waitAsksEvery = time.Second

// waitOver is why the wait of req's launch is over, nil while it is not: the
// launch's own end ([Coordinator.launchOver]), or its node draining where its
// turn can start elsewhere ([LaunchRequest.Draining]). A DRAIN ENDS IT though no
// fence closes on one, since it waits for every running turn and has no limit of
// its own, so the host's cutoff would meet a turn that did nothing but wait; its
// trigger goes to the seat's next node.
func (c *Coordinator) waitOver(ctx context.Context, req LaunchRequest) error {
	if err := c.launchOver(ctx, req); err != nil {
		return err
	}
	if req.Draining != nil {
		return req.Draining()
	}
	return nil
}

// whileWaiting is ctx, ended with [Coordinator.waitOver]'s answer as its cause
// once the wait of req's launch is over. The func it answers ends the asking,
// and the context with it, which nothing past the wait may run under.
func (c *Coordinator) whileWaiting(ctx context.Context, req LaunchRequest) (context.Context, func()) {
	ctx, end := context.WithCancelCause(ctx)
	go c.endOnceOver(ctx, req, end)
	return ctx, func() { end(context.Canceled) }
}

// endOnceOver ends ctx, a wait of req's launch, with why it is over once it is,
// asking until ctx is done.
func (c *Coordinator) endOnceOver(ctx context.Context, req LaunchRequest, end context.CancelCauseFunc) {
	tick := time.NewTicker(waitAsksEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if why := c.waitOver(ctx, req); why != nil {
				end(why)
				return
			}
		}
	}
}

// waitedUntil is err, what a launch's wait under ctx came to
// ([Coordinator.whileWaiting]). A WAIT SOMETHING ENDED IS THAT END, a call its
// caller gave up on ([context.Canceled]), and never a failure of what it waited
// for: marked as one, a person's stop or a drain would be told as an outage. So
// err is told in words and never wrapped.
func waitedUntil(ctx context.Context, err error) error {
	why := context.Cause(ctx)
	if err == nil || errors.Is(ctx.Err(), why) {
		return err // nothing ended it, or its caller's own end
	}
	if err.Error() == ctx.Err().Error() { // the wait's own end, with nothing more to say
		return fmt.Errorf("the wait for it was ended: %w (%w)", why, ctx.Err())
	}
	return fmt.Errorf("the wait for it was ended: %w (%w: %s)", why, ctx.Err(), err.Error())
}
