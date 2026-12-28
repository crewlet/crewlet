package sandbox

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// heldBound is how long a turn waits in all for boxes something else holds. What holds one
// is a poll ([pollBound]), a box given back ([returnBound], and [returnRest] past it) or an
// earlier launch, which its lost fence ends at its next step: one that is still there by
// then is stuck, and a turn that waited on would never answer.
const heldBound = returnBound + returnRest

// heldSaid is when a wait for a held box is logged as a long one, naming what holds it.
const heldSaid = time.Minute

// HeldWait is how long one turn has waited for boxes something else holds, its opening and
// its launch together, whose waits can follow each other: at most [heldBound]. THE TIME IT
// WAITED, never a deadline from its first wait: a launch that then queued long for room
// would give up a box that a poll holds for a second. Nil is a wait of its own.
type HeldWait struct{ spent atomic.Int64 }

// Left is what the turn may wait yet.
func (w *HeldWait) Left() time.Duration {
	if w == nil {
		return heldBound
	}
	return heldBound - time.Duration(w.spent.Load())
}

// Waited adds a wait that began at since.
func (w *HeldWait) Waited(since time.Time) {
	if w != nil {
		w.spent.Add(int64(time.Since(since)))
	}
}

// askedAgainEvery is how long a turn that must start leaves what did not answer alone before
// it asks again: as long as a waiting message is first set aside.
const askedAgainEvery = 30 * time.Second

// Until runs ask until it was answered, which it says, for as long as the turn may still wait,
// and says whether it was. What ask counts of its own time is counted once.
func (w *HeldWait) Until(ctx context.Context, ask func() (answered bool)) bool {
	if w == nil {
		w = &HeldWait{}
	}
	for {
		began, spent := time.Now(), w.spent.Load()
		if ask() {
			return true
		}
		if w.Left() > 0 {
			pause := time.NewTimer(min(askedAgainEvery, w.Left()))
			select {
			case <-pause.C:
			case <-ctx.Done():
				pause.Stop()
			}
		}
		w.Waited(began.Add(time.Duration(w.spent.Load() - spent)))
		if w.Left() <= 0 || ctx.Err() != nil {
			return false
		}
	}
}

// errStillHeld is a box not let go within [heldBound].
var errStillHeld = errors.New("sandbox: the box was not let go in time")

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
	held map[string]*boxClaim
}

// boxClaim is one hold of a box: whose it is, for the log, and what closes as it ends.
type boxClaim struct {
	by   string
	done chan struct{}
}

// try holds box for by, false where something holds it already.
func (b *boxClaims) try(box, by string) (release func(), ok bool) {
	release, _ = b.take(box, by)
	return release, release != nil
}

// wait holds box for by once nothing else does, within ctx and what turn may wait yet.
func (b *boxClaims) wait(ctx context.Context, box, by string, turn *HeldWait) (release func(), err error) {
	defer turn.Waited(time.Now())
	limit, long := time.NewTimer(turn.Left()), time.NewTimer(heldSaid)
	defer limit.Stop()
	defer long.Stop()
	for {
		release, held := b.take(box, by)
		if release != nil {
			return release, nil
		}
		select {
		case <-held:
		case <-long.C:
			log.WarnContext(ctx, "sandbox_box_still_held", "sandbox_id", box, "waits", by, "held_by", b.holder(box),
				"waited", heldSaid.String(), "limit", heldBound.String())
		case <-ctx.Done():
			return nil, fmt.Errorf("sandbox: box %s is still being written by its last poll or launch: %w",
				box, context.Cause(ctx))
		case <-limit.C:
			return nil, fmt.Errorf("%w: box %s, held by %s; a turn waits %s in all", errStillHeld, box, b.holder(box),
				heldBound)
		}
	}
}

// holder is whose hold of box there is, "" for none.
func (b *boxClaims) holder(box string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if holder := b.held[box]; holder != nil {
		return holder.by
	}
	return ""
}

// passes names by as the holder of box, which goes on holding it for something else.
func (b *boxClaims) passes(box, by string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if holder := b.held[box]; holder != nil {
		holder.by = by
	}
}

// take holds box for by, or answers what closes once its holder lets it go.
func (b *boxClaims) take(box, by string) (release func(), held <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if holder := b.held[box]; holder != nil {
		return nil, holder.done
	}
	if b.held == nil {
		b.held = map[string]*boxClaim{}
	}
	done := make(chan struct{})
	b.held[box] = &boxClaim{by: by, done: done}
	return sync.OnceFunc(func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.held, box)
		close(done)
	}), nil
}

// HoldBox holds box for a poll's refresh of what it holds
// ([WaiterOptions.Hold]), false while a launch writes in it.
func (c *Coordinator) HoldBox(box string) (release func(), ok bool) {
	return c.boxClaims.try(box, "a poll of its last job")
}

// launchHolds are the boxes one launch holds until it returns.
type launchHolds struct {
	of *boxClaims
	// turn is the launch's, for the log.
	turn string
	// over is why the launch goes no further ([Coordinator.launchOver]).
	over func(context.Context) error
	// waiting is the context a wait of the launch runs under, ended once the launch is over
	// ([Coordinator.whileWaiting]).
	waiting func(context.Context) (context.Context, func())
	// waited is the turn's waits so far ([LaunchRequest.Held]).
	waited  *HeldWait
	release map[string]func()
}

// holdsOf are the boxes the launch of req holds, none yet.
func (c *Coordinator) holdsOf(req LaunchRequest) *launchHolds {
	return &launchHolds{of: &c.boxClaims, turn: req.Turn.TurnID, waited: req.Held,
		over:    func(ctx context.Context) error { return c.launchOver(ctx, req) },
		waiting: func(ctx context.Context) (context.Context, func()) { return c.whileWaiting(ctx, req) }}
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
	by := "the launch of turn " + h.turn
	release, free := h.of.try(box, by)
	if !free {
		log.InfoContext(ctx, "sandbox_launch_waits_for_box", "turn_id", h.turn, "sandbox_id", box, "detail",
			"the box's last poll or an earlier launch of the turn still writes in it; the launch goes on once it returns")
		asking, end := ctx, func() {}
		if h.waiting != nil {
			asking, end = h.waiting(ctx)
		}
		defer end()
		var err error
		if release, err = h.of.wait(asking, box, by, h.waited); err != nil {
			return waitedUntil(asking, err)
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

// handOver is the launch's hold of box, which its end no longer lets go.
func (h *launchHolds) handOver(box string) (release func()) {
	release = h.release[box]
	delete(h.release, box)
	if release == nil {
		return func() {}
	}
	return release
}

func (h *launchHolds) end() {
	for _, release := range h.release {
		release()
	}
}
