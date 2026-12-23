package sandbox

import (
	"context"
	"fmt"
	"sync"
)

// boxClaims is which boxes something of this node writes in now, one at a time:
// a launch in the box its job continues in, from before it takes it until the
// launch has returned, and a poll's refresh of its job's expiring files. A poll
// of the last job may still be writing when the next launch clears what a cut
// write left, and a launch whose seat left and came back may still be working
// when the turn is launched again. Another node writes in none of these boxes:
// a host's box is its own ([PriorBox.ReachableFrom]), and a kubernetes home's
// last pods are ended before its new one is used ([KubeBoxes.endOthersOn]).
type boxClaims struct {
	mu   sync.Mutex
	held map[string]chan struct{}
}

// try holds box, false where something holds it already.
func (b *boxClaims) try(box string) (release func(), ok bool) {
	release, _ = b.take(box)
	return release, release != nil
}

// wait holds box once nothing else does, within ctx: a poll's refresh ends in
// [pollBound], and an earlier launch of the turn in that launch's whole length,
// which nothing here bounds, so only the waiting turn's own end stops the wait.
func (b *boxClaims) wait(ctx context.Context, box string) (release func(), err error) {
	for {
		release, held := b.take(box)
		if release != nil {
			return release, nil
		}
		select {
		case <-held:
		case <-ctx.Done():
			return nil, fmt.Errorf("sandbox: box %s is still being written by its last poll or launch: %w",
				box, context.Cause(ctx))
		}
	}
}

// take holds box, or answers what closes once its holder lets it go.
func (b *boxClaims) take(box string) (release func(), held <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if holder, ok := b.held[box]; ok {
		return nil, holder
	}
	if b.held == nil {
		b.held = map[string]chan struct{}{}
	}
	done := make(chan struct{})
	b.held[box] = done
	return sync.OnceFunc(func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.held, box)
		close(done)
	}), nil
}

// HoldBox holds box for a poll's refresh of what it holds
// ([WaiterOptions.Hold]), false while a launch writes in it.
func (c *Coordinator) HoldBox(box string) (release func(), ok bool) { return c.boxClaims.try(box) }

// launchHolds are the boxes one launch holds until it returns.
type launchHolds struct {
	of *boxClaims
	// turn is the launch's, for the log.
	turn string
	// over is why the launch goes no further ([Coordinator.launchOver]).
	over    func(context.Context) error
	release map[string]func()
}

// holdsOf are the boxes the launch of req holds, none yet.
func (c *Coordinator) holdsOf(req LaunchRequest) *launchHolds {
	return &launchHolds{of: &c.boxClaims, turn: req.Turn.TurnID,
		over: func(ctx context.Context) error { return c.launchOver(ctx, req) }}
}

// wait holds box for the launch once nothing else does; one it holds already
// stays its own. WHETHER THE LAUNCH IS OVER IS ASKED WITH THE BOX HELD, since none
// can take it from here on: a person may have stopped its run, what held the box
// may have been the turn's launch under the seat's next lease, whose job runs in
// it now, and a launch at its end would take the box only to let it go.
func (h *launchHolds) wait(ctx context.Context, box string) error {
	if h.release[box] != nil {
		return nil
	}
	release, free := h.of.try(box)
	if !free {
		log.InfoContext(ctx, "sandbox_launch_waits_for_box", "turn_id", h.turn, "sandbox_id", box, "detail",
			"the box's last poll or an earlier launch of the turn still writes in it; the launch goes on once it returns")
		var err error
		if release, err = h.of.wait(ctx, box); err != nil {
			return err
		}
	}
	if h.release == nil {
		h.release = map[string]func(){}
	}
	h.release[box] = release
	if h.over == nil {
		return nil
	}
	return h.over(ctx)
}

func (h *launchHolds) end() {
	for _, release := range h.release {
		release()
	}
}
