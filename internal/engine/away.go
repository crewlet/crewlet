package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/seat"
)

// THIS NODE'S ENTRY AMONG THE NODES AWAY ([coord.NodesAway], ADR-3395), which the node
// keeps itself for as long as it takes no work: from the order that sends it away, or
// the stop nobody ordered, to the end of the start that brings it back. It is written
// beside what it tells of and never in its way, but for one write that decides
// something: the claim of an order, or of a node that waited to go ([awayKept.claim]),
// which in one step finds nobody else away and goes on the record.

// returnWithin is how long a node that was told to restart may be gone before it holds
// the others up no longer and reads as overdue: Kubernetes' own default for a rollout
// that makes no progress (progressDeadlineSeconds), after which a person should look.
const returnWithin = 10 * time.Minute

// NodeReturnWait is that time, for a surface that waits for a node to be back.
func NodeReturnWait() time.Duration { return returnWithin }

// awayKept is this node's entry, and what keeps the record saying it.
type awayKept struct {
	node, boot string
	records    coord.NodesAwayRecords
	clock      func() fleettime.Clock
	// ttl is how long an entry stands that nobody renews, a presence's: renewed at
	// each third of it.
	ttl time.Duration
	// atWork is how much work the node still runs, asked at each write of a drain.
	atWork func() int

	// writing is held from a read of the record to the write decided from it, so no
	// write here undoes another.
	writing sync.Mutex

	mu sync.Mutex
	// says is what the record is to say of this node, nil for nothing.
	says *coord.NodeAway
	// left is whether the record may hold an entry of this node: one is taken off it
	// where says is nil.
	left bool
	// stopped is a node that was stopped by what runs it, which owes no return
	// whatever it was ordered.
	stopped bool
	// owed is until when the process before this one was to be back.
	owed fleettime.Deadline

	moved chan struct{} // says has changed since it was last written
	end   context.CancelFunc
	ended chan struct{}
}

func newAwayKept(node, boot string, records coord.NodesAwayRecords, clock func() fleettime.Clock,
	ttl time.Duration, atWork func() int) *awayKept {
	return &awayKept{node: node, boot: boot, records: records, clock: clock, ttl: ttl, atWork: atWork,
		moved: make(chan struct{}, 1)}
}

// start keeps the record saying what this node says, until halt.
func (a *awayKept) start(ctx context.Context) {
	ctx, a.end = context.WithCancel(context.WithoutCancel(ctx))
	a.ended = make(chan struct{})
	go func() {
		defer close(a.ended)
		beat := time.NewTicker(a.ttl / 3)
		defer beat.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-a.moved:
			case <-beat.C:
			}
			a.tell(ctx)
		}
	}()
}

// halt ends what start began, and waits for it.
func (a *awayKept) halt() {
	if a.end != nil {
		a.end()
		<-a.ended
	}
}

// current is what the record is to say of this node, false where that is nothing.
func (a *awayKept) current() (coord.NodeAway, bool) {
	a.mu.Lock()
	says := a.says
	a.mu.Unlock()
	if says == nil {
		return coord.NodeAway{}, false
	}
	return a.renewed(*says, a.clock()), true
}

// set changes what the record is to say of this node, from its next write on: change
// is given what it says now, nil for nothing, and answers what it is to say.
func (a *awayKept) set(change func(says *coord.NodeAway) *coord.NodeAway) {
	a.mu.Lock()
	var now *coord.NodeAway
	if a.says != nil {
		copied := *a.says
		now = &copied
	}
	now = change(now)
	if a.stopped {
		now = asStopped(now)
	}
	a.left = a.left || a.says != nil || now != nil
	a.says = now
	a.mu.Unlock()
	a.wake()
}

// asStopped is what a node says that was stopped by what runs it. It owes no return, so
// a restart is a stop, and one that was coming back is nothing until it drains.
func asStopped(n *coord.NodeAway) *coord.NodeAway {
	if n == nil || n.Reason != coord.AwayRestart {
		return n
	}
	if n.State == coord.AwayStarting {
		return nil
	}
	n.Reason, n.Mode, n.Waits = coord.AwayStop, "", ""
	return n
}

// put has the record say entry of this node.
func (a *awayKept) put(entry coord.NodeAway) {
	a.set(func(*coord.NodeAway) *coord.NodeAway { return &entry })
}

// drop has the record say nothing of this node.
func (a *awayKept) drop() {
	a.mu.Lock()
	a.left = true
	a.mu.Unlock()
	a.set(func(*coord.NodeAway) *coord.NodeAway { return nil })
}

// at has the record say how far this node has got on its way down, and what it waits
// for. One that never started isn't on its way down: what it owes is its return.
func (a *awayKept) at(state coord.AwayState, waits string) {
	a.set(func(says *coord.NodeAway) *coord.NodeAway {
		if says != nil && says.State != coord.AwayStarting {
			says.State, says.Waits = state, waits
		}
		return says
	})
}

// drains has a node that drains be on the record: one that nobody told anything was
// stopped by what runs it.
func (a *awayKept) drains(since time.Time) {
	a.set(func(says *coord.NodeAway) *coord.NodeAway {
		if says == nil {
			says = &coord.NodeAway{Node: a.node, Boot: a.boot, Reason: coord.AwayStop,
				State: coord.AwayDraining, Since: since}
		}
		return says
	})
}

// started has a node that came back be off the record.
func (a *awayKept) started() {
	a.set(func(says *coord.NodeAway) *coord.NodeAway {
		if says != nil && says.State == coord.AwayStarting {
			return nil
		}
		return says
	})
}

// stop has this node be one that was stopped by what runs it, whatever it was told
// before or is while it stops.
func (a *awayKept) stop() {
	a.mu.Lock()
	a.stopped = true
	a.mu.Unlock()
	a.set(func(says *coord.NodeAway) *coord.NodeAway { return says })
}

func (a *awayKept) wake() {
	select {
	case a.moved <- struct{}{}:
	default:
	}
}

// others is every other node that is away.
func (a *awayKept) others(ctx context.Context) ([]coord.NodeAway, error) {
	away, err := a.records.NodesAway(ctx)
	if err != nil {
		return nil, fmt.Errorf("engine: read the nodes away: %w", err)
	}
	return away.Others(a.node, a.clock()), nil
}

// claim puts entry on the record as one step with finding nobody else away who holds this
// node, and is refused with an [*OthersAway] where somebody is. Nothing is claimed where the
// record can't be read or written.
func (a *awayKept) claim(ctx context.Context, entry coord.NodeAway, holds func(coord.NodeAway) bool) error {
	a.writing.Lock()
	defer a.writing.Unlock()
	err := a.write(ctx, func(away coord.NodesAway, now fleettime.Clock) (coord.NodesAway, error) {
		others := slices.DeleteFunc(away.Others(a.node, now), func(n coord.NodeAway) bool { return !holds(n) })
		if len(others) > 0 {
			return away, &OthersAway{Nodes: others}
		}
		return away.With(a.renewed(entry, now), now)
	})
	if err == nil {
		a.put(entry)
	}
	return err
}

// renewed is entry as it is written now: standing for another ttl, and naming the work
// a drain still waits for.
func (a *awayKept) renewed(entry coord.NodeAway, now fleettime.Clock) coord.NodeAway {
	entry.Until, entry.InFlight = now.DeadlineIn(a.ttl), 0
	if entry.State == coord.AwayDraining {
		entry.InFlight = a.atWork()
	}
	return entry
}

// tell writes what the record is to say of this node: its entry, renewed, or none.
// What couldn't be written is written at the next beat.
func (a *awayKept) tell(ctx context.Context) {
	a.writing.Lock()
	defer a.writing.Unlock()
	a.mu.Lock()
	says, left := a.says, a.left
	a.mu.Unlock()
	if says == nil && !left {
		return
	}
	writeCtx, cancel := context.WithTimeout(ctx, a.ttl/3)
	defer cancel()
	err := a.write(writeCtx, func(away coord.NodesAway, now fleettime.Clock) (coord.NodesAway, error) {
		if says == nil {
			return away.Without(a.node, now), nil
		}
		return away.With(a.renewed(*says, now), now)
	})
	switch {
	case err != nil && ctx.Err() == nil:
		log.WarnContext(ctx, "node_away_not_written", "node", a.node, "error", err.Error(),
			"detail", "the fleet's record of the nodes away doesn't say what this node says of itself; "+
				"it is written again at the next beat")
	case err == nil && says == nil:
		a.mu.Lock()
		a.left = a.says != nil
		a.mu.Unlock()
	}
}

// leave is the last write, as this process ends, once halt has ended what start began.
// A node that was told to restart is gone and owes its return; one whose start failed
// owes it still, by when it did; any other's entry goes with it.
func (a *awayKept) leave(ctx context.Context) error {
	a.writing.Lock()
	defer a.writing.Unlock()
	a.mu.Lock()
	says, left, owed := a.says, a.left, a.owed
	a.mu.Unlock()
	if says == nil && !left {
		return nil
	}
	return a.write(ctx, func(away coord.NodesAway, now fleettime.Clock) (coord.NodesAway, error) {
		if says == nil || says.Reason != coord.AwayRestart {
			return away.Without(a.node, now), nil
		}
		entry := *says
		entry.Until = now.DeadlineIn(returnWithin)
		if entry.State == coord.AwayStarting {
			entry.Until = owed
		}
		entry.State, entry.InFlight, entry.Waits = coord.AwayGone, 0, ""
		return away.With(entry, now)
	})
}

// takeOver has this process answer for the return the one before it owed. Any other
// entry it left ended with it, as did one that can't be read.
func (a *awayKept) takeOver(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, a.ttl/3)
	defer cancel()
	away, err := a.records.NodesAway(ctx)
	entry, on := away.Of(a.node)
	switch {
	case err == nil && !on:
		return nil
	case err != nil || entry.Reason != coord.AwayRestart:
		a.drop()
		return err
	}
	a.mu.Lock()
	a.owed = entry.Until
	a.mu.Unlock()
	entry.Boot, entry.State, entry.Waits = a.boot, coord.AwayStarting, ""
	a.put(entry)
	return nil
}

// write is [writeAway] on this node's record and clock. Under writing.
func (a *awayKept) write(ctx context.Context,
	change func(coord.NodesAway, fleettime.Clock) (coord.NodesAway, error)) error {
	return writeAway(ctx, a.records, a.clock, change)
}

// writeAway puts what change makes of the record on it, again from what is there now for as
// long as another node's write comes first.
//
// A WRITE WHOSE ANSWER IS LOST may stand all the same, so the record is read back and written
// once more: what change makes of its own work is that again.
func writeAway(ctx context.Context, records coord.NodesAwayRecords, clock func() fleettime.Clock,
	change func(coord.NodesAway, fleettime.Clock) (coord.NodesAway, error)) error {
	for lost := false; ; {
		away, err := records.NodesAway(ctx)
		if err != nil {
			return fmt.Errorf("engine: read the nodes away: %w", err)
		}
		next, err := change(away, clock())
		if err != nil {
			return err
		}
		if len(away.Nodes) == 0 && len(next.Nodes) == 0 {
			return nil
		}
		_, landed, err := records.SetNodesAway(ctx, next)
		if err != nil {
			if !lost && errors.Is(err, coord.ErrUnavailable) {
				lost = true
				continue
			}
			return fmt.Errorf("engine: write the nodes away: %w", err)
		}
		if landed {
			return nil
		}
	}
}

// answerForNode has this process answer for its node from here on: for the return the
// process before it owed, and for the orders the fleet passes it.
func (e *Engine) answerForNode(ctx context.Context) error {
	e.away = newAwayKept(e.id, e.incarnation, e.backends.Fleet, e.FleetTime, e.leaseTTL,
		func() int { return e.node.Unfinished() })
	if err := e.away.takeOver(ctx); err != nil {
		log.WarnContext(ctx, "node_away_not_read", "node", e.id, "error", err.Error(),
			"detail", "whether this node was told to restart couldn't be read, so its start isn't "+
				"on the fleet's record of the nodes away")
	}
	e.away.start(ctx)
	return e.serveNodeOrders(ctx)
}

// takeOrders has a node that has started take orders of its own. In this order, or an
// order taken here would lose its mode or its entry to the start it followed.
func (e *Engine) takeOrders(ctx context.Context) {
	if err := e.starts.AskMode(""); err != nil {
		log.WarnContext(ctx, "start_mode_not_forgotten", "error", err.Error(),
			"detail", "the mode this start was asked to run in is kept, so the next start runs in it too")
	}
	if err := e.starts.Started(); err != nil {
		log.WarnContext(ctx, "start_not_recorded", "error", err.Error(),
			"detail", "that this node has run isn't kept, so it ends where its engine can't start again, "+
				"instead of trying")
	}
	e.away.started()
	e.orders.started.say()
}

// leaveAway is this node's last word on the fleet's record of the nodes away, a step of
// the stop's allowance.
func (e *Engine) leaveAway(ctx context.Context) {
	if e.away == nil {
		return
	}
	e.away.halt()
	leaveCtx, done := seat.StopStep(context.WithoutCancel(ctx))
	defer done()
	if err := e.away.leave(leaveCtx); err != nil {
		log.WarnContext(ctx, "node_away_not_written", "node", e.id, "error", err.Error(),
			"detail", "the fleet's record of the nodes away doesn't say how this node ended; what it "+
				"said last lapses")
	}
}
