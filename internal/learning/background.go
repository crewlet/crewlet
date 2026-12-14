package learning

import (
	"context"
	"errors"
	"sync"
	"time"
)

// LifecycleInterval is how often the episode retention pass walks the seats
// this node holds.
//
// An hour, because what it bounds is a COUNT as well as two ages: a busy seat
// crosses [Options.MaxEpisodes] in a burst, and every turn past it pays the
// recall scan over rows that should already be gone. An hour bounds that
// overshoot to one hour of one seat's traffic, while a pass with nothing to
// drop costs three indexed deletes per seat.
const LifecycleInterval = time.Hour

// Seats lists the handles of the seats whose memory this node keeps current:
// the seats it holds. A FUNCTION rather than a slice, read on every tick,
// because a seat moves between nodes and an apply adds and removes seats.
type Seats func() []string

// Background runs the episode retention pass on a clock: the half of
// learning no turn drives.
//
// ON EVERY NODE THAT HOLDS SEATS, over the seats it holds, never a fleet
// singleton: episodes are each node's own rows (memsync carries them to a
// seat's next holder and carries no delete), so a pass on one node over every
// seat would prune only that node's copies and leave each holder's to grow.
//
// ONE PER PROCESS, and what it runs follows the applied revision: the loop is
// armed once, at [Background.Start], and every config apply hands it the
// revision's pass through [Background.Reconfigure], so an apply neither
// restarts the clock nor leaves a node pruning on its boot-time knobs.
type Background struct {
	seats Seats
	now   func() time.Time

	// mu guards lifecycle, which a tick reads once.
	mu        sync.Mutex
	lifecycle *Lifecycle

	// cancel and running are the loop's OWNED lifetime. The engine hands
	// Start a detached context (the loop outlives the signal that starts a
	// drain), so Stop is the only exit there is, and without it the pass
	// would keep deleting from a store the engine has closed.
	cancel  context.CancelFunc
	running sync.WaitGroup
}

// BackgroundOptions configures the loop.
type BackgroundOptions struct {
	// Lifecycle is the pass the loop runs until the first
	// [Background.Reconfigure]; nil runs none.
	Lifecycle *Lifecycle

	// Seats lists the seats to walk — see [Seats]. Nil walks none, the
	// shape of a node with no company.
	Seats Seats

	Now func() time.Time
}

// NewBackground builds the loop.
func NewBackground(opts BackgroundOptions) *Background {
	b := &Background{seats: opts.Seats, now: opts.Now, lifecycle: opts.Lifecycle}
	if b.now == nil {
		b.now = func() time.Time { return time.Now().UTC() }
	}
	return b
}

// Reconfigure hands the loop the pass a new revision configures; nil turns it
// off. The clock keeps running, and an in-flight pass finishes on the pass it
// started with.
func (b *Background) Reconfigure(l *Lifecycle) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lifecycle = l
}

// current is the pass this tick runs, or nil.
func (b *Background) current() *Lifecycle {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.lifecycle
}

// Start arms the loop, which runs until [Background.Stop] or ctx is done.
//
// Armed whether or not the revision in force turns the pass on: the next
// apply may, and a loop armed only then would start its clock there.
//
// NO IMMEDIATE FIRST TICK: nodes start within seconds of each other in a
// rolling restart, and a crash-looping node would otherwise run a pass on
// every restart. Retention has an hour to happen in.
func (b *Background) Start(ctx context.Context) {
	loopCtx, cancel := context.WithCancel(ctx)
	b.cancel = cancel
	b.running.Go(func() { b.loop(loopCtx) })
}

// Stop ends the loop and waits for an in-flight pass, since the caller's next
// move is to close the store it deletes from. Idempotent, and safe on a
// [Background] that was never started.
func (b *Background) Stop() {
	if b.cancel == nil {
		return
	}
	b.cancel()
	b.running.Wait()
	b.cancel = nil
}

func (b *Background) loop(ctx context.Context) {
	ticker := time.NewTicker(LifecycleInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if l := b.current(); l != nil {
				b.retain(ctx, l)
			}
		}
	}
}

// retain runs one retention pass per held seat, in sequence: each is a few
// deletes on this node's store, and the roster is read fresh so a seat that
// left is no longer touched and one that arrived is.
func (b *Background) retain(ctx context.Context, l *Lifecycle) {
	if b.seats == nil {
		return
	}
	now := b.now()
	for _, handle := range b.seats() {
		if _, err := l.Pass(ctx, handle, now); err != nil && !errors.Is(err, ErrPassInFlight) {
			log.WarnContext(ctx, "episode_retention_failed", "seat", handle, "error", err.Error())
		}
		if ctx.Err() != nil {
			return
		}
	}
}
