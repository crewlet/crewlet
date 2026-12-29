package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/seat"
)

// THIS NODE'S ENTRY AMONG THE NODES AWAY ([coord.NodesAway], ADR-3395), which the node
// keeps itself for as long as it takes no work: from the order that sends it away, the
// stop nobody ordered or the start after a crash, until it has started and holds its
// presence again. It is written beside what it tells of and never in its way, but for one
// write that decides something: the claim of an order, or of a node that waited to go
// ([awayKept.claim]), which in one step finds nobody else away and goes on the record.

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
	// atWork is how much work the node still runs, asked at each write of a drain, and
	// present whether it holds its presence.
	atWork  func() int
	present func() bool
	// began is when this process began to answer for the node.
	began time.Time

	// writing is held from a read of the record to the write decided from it, so no
	// write here undoes another.
	writing sync.Mutex

	mu sync.Mutex
	// says is what the record is to say of this node, nil for nothing.
	says *coord.NodeAway
	// up is when this node's start was over, zero while it isn't.
	up time.Time
	// left is whether the record may hold an entry of this node: one is taken off it
	// where says is nil.
	left bool
	// stopped is a node that was stopped by what runs it, which owes no return
	// whatever it was ordered.
	stopped bool
	// roles is what the node does, as each of its entries says it.
	roles string
	// files is how far the node is with where the company's files are, asked at each write of an
	// entry that says so too: while its engine runs. Nil where nobody can say.
	files func() *coord.FilesStatus
	// owed is until when the process before this one was to be back.
	owed fleettime.Deadline

	moved chan struct{} // says has changed since it was last written
	end   context.CancelFunc
	ended chan struct{}
}

func newAwayKept(node, boot string, records coord.NodesAwayRecords, clock func() fleettime.Clock,
	ttl time.Duration, atWork func() int, present func() bool) *awayKept {
	return &awayKept{node: node, boot: boot, records: records, clock: clock, ttl: ttl, atWork: atWork,
		present: present, began: time.Now(), moved: make(chan struct{}, 1)}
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
				a.joined()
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
// a restart is a stop, which nobody asked for, and one that was coming back is nothing until
// it drains. One that somebody stopped is that still.
func asStopped(n *coord.NodeAway) *coord.NodeAway {
	switch {
	case n == nil || n.State == coord.AwayStarting || n.State == coord.AwayJoining:
		return nil
	case n.Reason == coord.AwayRestart:
		n.Reason, n.Mode, n.Waits = coord.AwayStop, "", ""
		n.By, n.ByKind, n.OperatorID = "", "", ""
	}
	return n
}

// stoppedEntry is what node says of itself while process stands in for its engine, which by had
// stopped, and whoStopped that by again, with the process that says so.
func stoppedEntry(node, process string, by engineparent.Stopped) coord.NodeAway {
	return coord.NodeAway{Node: node, Boot: process, Reason: coord.AwayStop, State: coord.AwayStopped,
		By: by.By, ByKind: by.ByKind, OperatorID: by.OperatorID, Since: by.Since.UTC(),
		LastCopies: coord.LastCopies{Streams: by.LastCopies, Known: by.LastKnown}}
}

func whoStopped(entry coord.NodeAway) *engineparent.Stopped {
	return &engineparent.Stopped{By: entry.By, ByKind: entry.ByKind, OperatorID: entry.OperatorID, Since: entry.Since,
		Process: entry.Boot, LastCopies: entry.LastCopies.Streams, LastKnown: entry.LastCopies.Known}
}

// isDown is entry, a node's that somebody stopped, once its engine has ended: nobody answers for
// it until what stands in for the engine says so in its place, as it does by until.
func isDown(entry coord.NodeAway, until fleettime.Deadline) coord.NodeAway {
	return coord.NodeAway{Node: entry.Node, Reason: coord.AwayStop, State: coord.AwayStopped, By: entry.By,
		ByKind: entry.ByKind, OperatorID: entry.OperatorID, Since: entry.Since, Until: until, LastCopies: entry.LastCopies, Extra: entry.Extra}
}

// put has the record say entry of this node.
func (a *awayKept) put(entry coord.NodeAway) {
	a.set(func(*coord.NodeAway) *coord.NodeAway { return &entry })
}

// takeBack has the record say before again, nil for nothing, where it says entry still, which an order put
// there that wasn't taken after all. HOW FAR THE NODE HAS GOT SINCE stays as it is, and so does what took
// that entry's place: it may be stopping by now.
func (a *awayKept) takeBack(entry coord.NodeAway, before *coord.NodeAway) {
	a.set(func(says *coord.NodeAway) *coord.NodeAway {
		if says == nil || says.Reason != entry.Reason || !says.Since.Equal(entry.Since) {
			return says
		}
		if before == nil {
			return nil
		}
		back := *before
		if says.State != entry.State {
			back.State, back.InFlight, back.Waits = says.State, says.InFlight, says.Waits
		}
		return &back
	})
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

// leaves has the record say what whoever starts the node after its stop has to know, and reports whether
// that is news.
func (a *awayKept) leaves(copies coord.LastCopies) (changed bool) {
	if says, on := a.current(); !on || says.Reason != coord.AwayStop || says.LastCopies == copies {
		return false
	}
	a.set(func(says *coord.NodeAway) *coord.NodeAway {
		if changed = says != nil && says.Reason == coord.AwayStop; changed {
			says.LastCopies = copies
		}
		return says
	})
	return changed
}

// waitsNoMore has the record say of a node that waited to go that it goes, before anything of it ends:
// another may go past one that waits ([Engine.holdsGoing]), and both would be down. One whose turn was
// claimed says so already. One that was told not to wait claims none, so this is the first that the
// others hear of it.
func (a *awayKept) waitsNoMore(ctx context.Context) {
	if says, on := a.current(); on && says.State == coord.AwayWaiting {
		a.at(coord.AwayDrained, "")
		a.tell(context.WithoutCancel(ctx))
	}
}

// drains has a node that drains be on the record, for reason where nobody told it
// anything: what runs it stopped it, or it can't go on and is to be started again.
func (a *awayKept) drains(reason coord.AwayReason, since time.Time) {
	a.set(func(says *coord.NodeAway) *coord.NodeAway {
		if says == nil || says.State == coord.AwayJoining {
			says = &coord.NodeAway{Node: a.node, Boot: a.boot, Reason: reason,
				State: coord.AwayDraining, Since: since}
		}
		return says
	})
}

// started has a node whose start is over be off the record where it holds its presence, under
// which it takes work, and join the others until it does.
func (a *awayKept) started() {
	a.mu.Lock()
	a.up = time.Now()
	a.mu.Unlock()
	present := a.present()
	a.set(func(says *coord.NodeAway) *coord.NodeAway {
		switch {
		case says == nil || says.State != coord.AwayStarting:
			return says
		case present:
			return nil
		}
		says.State, says.Failed, says.Trying = coord.AwayJoining, nil, 0
		return says
	})
	a.joined() // Where it got its presence in between.
}

// joined takes a node that joins the others off the record once it holds its presence. THE LEASE
// OF A PROCESS THAT WAS KILLED keeps the next one from it until that lapses, so a node that is
// started again at once joins for as long. Not for longer than two terms, in which it has lapsed
// and been claimed: what holds the presence then is a second process under this node's name.
func (a *awayKept) joined() {
	a.mu.Lock()
	joins, up := a.says != nil && a.says.State == coord.AwayJoining, a.up
	a.mu.Unlock()
	if !joins || !a.present() && time.Since(up) < 2*a.ttl {
		return
	}
	a.set(func(says *coord.NodeAway) *coord.NodeAway {
		if says != nil && says.State == coord.AwayJoining {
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

// others is every other node on the record that holds this one.
func (a *awayKept) others(ctx context.Context, holds awayHolds) ([]coord.NodeAway, error) {
	away, err := a.records.NodesAway(ctx)
	if err != nil {
		return nil, fmt.Errorf("engine: read the nodes away: %w", err)
	}
	return a.holding(away, a.clock(), holds), nil
}

// holding is who of away's other nodes holds this one at now.
func (a *awayKept) holding(away coord.NodesAway, now fleettime.Clock, holds awayHolds) []coord.NodeAway {
	return slices.DeleteFunc(slices.Clone(away.Nodes), func(n coord.NodeAway) bool { return n.Node == a.node || !holds(n, now) })
}

// claim puts entry on the record as one step with finding nobody else away who holds this
// node, and is refused with an [*OthersAway] where somebody is. Nothing is claimed where the
// record can't be read or written. A write whose answer was lost may be on it all the same, so
// what the node doesn't say of itself is taken off at the next beat.
func (a *awayKept) claim(ctx context.Context, entry coord.NodeAway, holds awayHolds) error {
	a.writing.Lock()
	defer a.writing.Unlock()
	written := false
	err := a.write(ctx, func(away coord.NodesAway, now fleettime.Clock) (coord.NodesAway, error) {
		if others := a.holding(away, now, holds); len(others) > 0 {
			return away, &OthersAway{Nodes: others}
		}
		if entry.Reason == coord.AwayStop {
			// THE ROOM IT NEEDS ONCE IT IS DOWN IS ANOTHER, and to find that full then is too late.
			if _, err := away.With(isDown(entry, now.DeadlineIn(a.ttl)), now); err != nil {
				return away, err
			}
		}
		away, err := away.With(a.renewed(entry, now), now)
		written = err == nil
		return away, err
	})
	switch {
	case err == nil:
		a.put(entry)
	case written:
		a.mu.Lock()
		a.left = true
		a.mu.Unlock()
	}
	return err
}

// renewed is entry as it is written now: standing for another ttl, and naming what the node
// does, how far its engine is with the company's files, and the work a drain still waits for,
// or how long its engine has been starting.
func (a *awayKept) renewed(entry coord.NodeAway, now fleettime.Clock) coord.NodeAway {
	entry.Until, entry.Roles, entry.Files, entry.InFlight = now.DeadlineIn(a.ttl), a.roles, nil, 0
	if a.files != nil && entry.Runs() && entry.Failed == nil {
		entry.Files = a.files()
	}
	switch entry.State {
	case coord.AwayDraining:
		entry.InFlight = a.atWork()
	case coord.AwayStarting:
		entry.Trying += time.Since(a.began)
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
// A node that goes down to be started again is gone and owes its return; one whose start
// failed owes it still, by when it did; one that somebody stopped is stopped; and any other's
// entry goes with it.
func (a *awayKept) leave(ctx context.Context) error {
	a.writing.Lock()
	defer a.writing.Unlock()
	a.mu.Lock()
	says, left, owed, stopped := a.says, a.left, a.owed, a.stopped
	a.mu.Unlock()
	if says == nil && !left {
		return nil
	}
	return a.write(ctx, func(away coord.NodesAway, now fleettime.Clock) (coord.NodesAway, error) {
		switch {
		case says != nil && says.Reason == coord.AwayStop && says.Ordered():
			until := now.DeadlineIn(a.ttl)
			if stopped {
				until = now.DeadlineIn(0) // What stands in for it ends as well, so nobody answers for it.
			}
			return away.With(isDown(*says, until), now)
		case says == nil || says.Reason != coord.AwayRestart:
			return away.Without(a.node, now), nil
		}
		until := now.DeadlineIn(returnWithin)
		if says.State == coord.AwayStarting {
			until = owed
		}
		entry := a.renewed(*says, now)
		entry.State, entry.Until, entry.InFlight, entry.Files, entry.Waits = coord.AwayGone, until, 0, nil, ""
		return away.With(entry, now)
	})
}

// takeOver has this process answer for its node's start, which begins now: for the return
// that the one before it owed, or for a start that nobody was told of. Any other entry the
// one before it left ended with it, as did one that can't be read.
//
// EITHER IS ON THE RECORD: until it has started, a node that crashed is as far from working
// as one that was told to restart. One that has run before (ran) owes its return as well,
// told or not: the company counts on it (internal/nodestart).
//
// EACH START COUNTS THE ONE BEFORE IT, as a boot loader counts its tries: a process that was
// killed as it started could say nothing of that, and left an entry that says it still does.
func (a *awayKept) takeOver(ctx context.Context, begins time.Time, ran bool) error {
	ctx, cancel := context.WithTimeout(ctx, a.ttl/3)
	defer cancel()
	away, err := a.records.NodesAway(ctx)
	entry, _ := away.Of(a.node)
	failed := failedBefore(entry, a.ttl)
	if entry.Reason != coord.AwayRestart {
		entry = coord.NodeAway{Node: a.node, Reason: coord.AwayStart, Since: begins}
		if ran {
			entry.Reason = coord.AwayRestart
		}
	}
	entry.Failed = failed
	owed := entry.Until
	if entry.State != coord.AwayGone {
		// Its process was killed before it could say by when, so it has all of it from here.
		owed = a.clock().DeadlineIn(returnWithin)
	}
	a.mu.Lock()
	a.owed = owed
	a.mu.Unlock()
	entry.Boot, entry.State, entry.Waits = a.boot, coord.AwayStarting, ""
	a.put(entry)
	return err
}

// failedBefore is what a node's start failed at last, by what an earlier process of it left on the
// record, each word of which stood for ttl: nil for nothing, as for a node that owes no return. One
// that still says that it is starting was killed there, within a beat of saying so.
func failedBefore(left coord.NodeAway, ttl time.Duration) *coord.NodeFailure {
	switch {
	case left.Reason != coord.AwayRestart:
		return nil
	case left.State != coord.AwayStarting:
		return left.Failed
	}
	failed := coord.NodeFailure{Tries: 1, Since: left.Until.Shown().Add(-ttl),
		Error: "its process ended while it was starting, and nothing says why: it was killed, for want of " +
			"memory say, or it crashed"}
	if left.Failed != nil {
		failed = failed.Following(*left.Failed)
	}
	return &failed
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

// answerForNode has this process answer for its node from here on: for the start that has
// begun, and for the orders the fleet passes it.
func (e *Engine) answerForNode(ctx context.Context) error {
	e.away = newAwayKept(e.id, e.incarnation, e.backends.Fleet, e.FleetTime, e.leaseTTL,
		func() int { return e.node.Unfinished() }, e.HoldsPresence)
	e.away.roles, e.away.files = e.profile.Roles.String(), e.filesStatus
	ran, err := e.starts.HasRun()
	if err != nil {
		log.WarnContext(ctx, "start_history_unread", "error", err.Error(),
			"detail", "whether this node has run before couldn't be read, so unless it was told to restart "+
				"it is taken for one that is being added, whose return nobody waits for")
	}
	if err = e.away.takeOver(ctx, e.now().UTC(), ran); err != nil {
		log.WarnContext(ctx, "node_away_not_read", "node", e.id, "error", err.Error(),
			"detail", "whether this node was told to restart couldn't be read, so the fleet's record of "+
				"the nodes away says that it is starting and not who told it to")
	}
	e.away.start(ctx)
	return e.serveNodeOrders(ctx)
}

// presenceClaimed is the seat host's word that this node's presence was claimed at a new
// epoch ([seat.Config].PresenceClaimed). Called on the beat, so it never blocks.
func (e *Engine) presenceClaimed(epoch int64) {
	e.statusRecordClaimed(epoch)
	e.away.joined()
	e.isAtWork()
}

// AtWork is closed once this node is at work: its start is over, and it holds its presence, by which the
// others count on it. NOT AS IT COMES OFF THE RECORD of the nodes away, which in the end one does as well
// that never got its presence ([awayKept.joined]).
func (e *Engine) AtWork() <-chan struct{} { return e.orders.atWork.done }

// isAtWork says so once it is. Asked where either of the two comes to hold, so whichever is the later.
func (e *Engine) isAtWork() {
	if e.orders.started.is() && e.HoldsPresence() {
		e.orders.atWork.say()
	}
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
	e.startOver()
	e.isAtWork()
}

// starting reports whether this engine's start isn't over, and may yet fail.
func (e *Engine) starting() bool { return e.orders != nil && !e.orders.started.is() }

// startOver has it be over, which this node's row says at once: one killed before the next
// heartbeat ran all the same.
func (e *Engine) startOver() {
	e.orders.started.say()
	if c := e.core.Load(); c != nil && c.log != nil {
		c.log.nudgeHeartbeat()
	}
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
