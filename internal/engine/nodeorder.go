package engine

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/brokerleave"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// WHAT A NODE IS TOLD TO DO WITH ITSELF: take no work, go down and come back, go down and stay
// so, or, where its engine is down, start one now (downnode.go). It judges the order and
// carries it out itself, whichever node took the request (fleetnodes.go), so it does nothing
// for the fleet that its own process wouldn't do for itself (ADR-3395, ADR-3625).
//
// A RESTART IS A DRAIN AND THEN THE ONE SHUTDOWN, AND SO IS A STOP: the engine only says it was
// told ([Engine.DownAsked]), and `crewlet engine` comes down as it does for a signal, with the
// process above it starting the next one, or standing one in for it until somebody has it
// started. A drain can take as long as an agent's turn, so what was judged at the order is
// judged again as the node goes ([Engine.AwaitSpared]): that the fleet can spare it, that one
// that restarts would come back (startsagain.go), and that one that stops leaves nothing at
// work in its boxes (nodestop.go).

// NodeOp is what a node is told.
type NodeOp string

const (
	// NodeRestart has the node finish its work, go down and be started again.
	NodeRestart NodeOp = "restart"
	// NodeDrain has it finish its work, take no more and go on serving, until it is
	// restarted or stopped.
	NodeDrain NodeOp = "drain"
	// NodeStop has it finish its work, go down and stay so until somebody has it started.
	NodeStop NodeOp = "stop"
	// NodeStart has a node whose engine is down start the next one now. IT DOES NOTHING TO
	// ONE THAT RUNS: whoever gives it read that the node is down, and it may be back by now.
	NodeStart NodeOp = "start"
)

// NodeOps is the closed set.
var NodeOps = []NodeOp{NodeRestart, NodeDrain, NodeStop, NodeStart}

// Valid reports whether o is one of [NodeOps].
func (o NodeOp) Valid() bool { return slices.Contains(NodeOps, o) }

// goesDown reports whether a node that is told o ends its engine.
func (o NodeOp) goesDown() bool { return o == NodeRestart || o == NodeStop }

// NodeOrder is one order.
type NodeOrder struct {
	Op NodeOp

	// Mode is what the next start runs as, for that start alone, and empty for one
	// that runs as its command line says. No drain's and no stop's.
	Mode statelog.MaintenanceMode

	// Now is not to wait: a turn still running is ended where it is, for the next
	// holder of its seat to run again, a stop ends what agents run in boxes there, and
	// neither it nor a restart waits for the rest of the fleet, but a restart does for copies of
	// the node's own that may be the last whole ones ([LastCopies]). Given to a node that
	// carries out the order already, it ends the waiting.
	Now bool

	// Force is to go although another node is away, although the fleet's broker or its
	// company can't do without this one, or although it wouldn't start again; or though any
	// of it couldn't be told. What the node runs is waited for all the same. Of its own copies
	// that may be the last whole ones it is a word on those that the answer to it warns of.
	Force bool

	// Removes is a stop that the node isn't to come back from ([NodeRemovals]). IT GOES ONCE THE OTHERS CAN DO WITHOUT
	// IT, WHATEVER IT IS TOLD: Now ends the work it runs and nothing else, no such stop is forced, and what the company
	// does without from then on is on its record ([coord.NodeRemoval.WithoutRoles]).
	Removes bool

	// By is who asked.
	By iam.Actor
}

// check refuses what is no order.
func (o NodeOrder) check() error {
	switch {
	case !o.Op.Valid():
		return fmt.Errorf("%w: %q is not one of %s", ErrInvalidNodeOrder, o.Op, words.Or(NodeOps))
	case o.Mode != "" && (o.Op == NodeDrain || o.Op == NodeStop):
		return fmt.Errorf("%w: a mode is what a node starts in, and this is a %s", ErrInvalidNodeOrder, o.Op)
	case o.Removes && (o.Op != NodeStop || o.Force):
		return fmt.Errorf("%w: a node goes for good by a stop that isn't forced", ErrInvalidNodeOrder)
	case o.Op == NodeStart && (o.Now || o.Force):
		return fmt.Errorf("%w: nothing holds a %s up, so none is hurried or forced", ErrInvalidNodeOrder, o.Op)
	case o.Mode != "" && !o.Mode.Valid():
		return fmt.Errorf("%w: %q is no mode a node runs in: %s", ErrInvalidNodeOrder, o.Mode,
			words.Or(statelog.MaintenanceModes))
	}
	return nil
}

var (
	// ErrInvalidNodeOrder is an order this build can't carry out.
	ErrInvalidNodeOrder = errors.New("engine: not something a node can be told")

	// ErrNodeStarting is a node that hasn't started yet.
	ErrNodeStarting = errors.New("engine: the node is still starting")

	// ErrNodeRestarting is a drain or a start ordered of a node that is restarting.
	ErrNodeRestarting = errors.New("engine: the node is restarting already")

	// ErrNodeRunning is a start ordered of a node whose engine runs.
	ErrNodeRunning = errors.New("engine: the node's engine runs already")

	// ErrNodeDrained is a start ordered of a node whose engine runs and was told to drain:
	// only a restart has it take work again.
	ErrNodeDrained = errors.New("engine: the node's engine runs, and was told to drain")

	// ErrNodeStopping is a node that is being stopped, by what runs it or since somebody
	// said so.
	ErrNodeStopping = errors.New("engine: the node is stopping")

	// ErrNodeStopped is a drain ordered of a node that was stopped.
	ErrNodeStopped = errors.New("engine: the node is stopped already")

	// ErrNodeKeptRunning is a stop ordered of a node whose engine nothing would leave down:
	// what runs it starts the next one whenever one ends. Not of one that is removed, whose
	// next one ends as it starts.
	ErrNodeKeptRunning = errors.New("engine: what runs the node starts its engine again whenever it ends")

	// ErrNodeUndecided is an order nobody could judge: whether the rest of the fleet goes
	// on without the node, or whether it would start again, couldn't be told.
	ErrNodeUndecided = errors.New("engine: whether the node can go couldn't be told")
)

// OthersAway is an order refused because other nodes are away: one goes at a time.
type OthersAway struct{ Nodes []coord.NodeAway }

func (o *OthersAway) Error() string { return "engine: one node goes at a time, and " + o.Why() }

// Why is who is away, in a sentence's words.
func (o *OthersAway) Why() string {
	why := make([]words.Said, 0, len(o.Nodes))
	for _, n := range o.Nodes {
		why = append(why, words.Said(n.Node+" "+awayAs(n)))
	}
	return words.AndMore(why, namesSaid)
}

// awayAs is what a node that is away is doing.
func awayAs(n coord.NodeAway) string {
	switch {
	case n.State == coord.AwayStopped:
		return "is stopped"
	case n.State == coord.AwayJoining:
		return "is about to take work again"
	case n.State == coord.AwayStarting || n.Reason == coord.AwayStart:
		return "is starting"
	case n.Failed != nil:
		return "can't run its engine"
	case n.Reason == coord.AwayRestart:
		return "is restarting"
	case n.Reason == coord.AwayStop:
		return "is stopping"
	case n.State == coord.AwayDraining:
		return "is draining"
	}
	return "is drained"
}

// said is something that is said once and holds from then on.
type said struct {
	done chan struct{}
	say  func()
}

func newSaid() said {
	done := make(chan struct{})
	return said{done: done, say: sync.OnceFunc(func() { close(done) })}
}

func (s said) is() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

// nodeOrders is what this node was told.
type nodeOrders struct {
	// taking is had while an order is judged and taken.
	taking orderTurn

	// started is this node having started, before which it takes no order. down is its
	// being told to go down; hurry its being told not to wait for the work it runs; and
	// stopped its being stopped by what runs it, which owes no return whatever it was told.
	started, down, hurry, stopped said

	// atWork is its being at work ([Engine.AtWork]).
	atWork said

	// goes is what it does now, by the last order it took, nil before the first.
	goes atomic.Pointer[goesFor]

	// going is its having waited for everything, from where no order turns it. Under
	// taking.
	going bool

	// pause is the time until a drained node asks again whether it can go: what it waits for is
	// another node's start, a copy being filled, an agent's work or somebody's edit, which all
	// take many seconds. One asking costs the broker one listing and each member one question,
	// and once the fleet can spare the node, one that restarts a process that reads its files.
	pause func() time.Duration
}

// goesFor is an order as its node carries it out. IT NEVER CHANGES: an order that adds to it
// takes its place, as one for something else does, so nothing that was judged under the one
// is done under the other.
type goesFor struct {
	reason coord.AwayReason
	// unjudged is to wait for nothing it is judged by, and endsWork for no work.
	unjudged, endsWork bool
	// removes is that it goes for good.
	removes bool
	// past is what it goes past, by whoever forced it.
	past pastLast
	// replaced is closed once another took its place.
	replaced chan struct{}
}

func newNodeOrders() *nodeOrders {
	return &nodeOrders{taking: newOrderTurn(),
		started: newSaid(), down: newSaid(), hurry: newSaid(), stopped: newSaid(), atWork: newSaid(),
		pause: func() time.Duration { return brokerleave.Pause(rand.N[time.Duration]) }}
}

// carriesOut has the node do what next says from here on: beside what it was told before where it is
// told that again.
func (o *nodeOrders) carriesOut(next goesFor, again bool) {
	next.replaced = make(chan struct{})
	last := o.goes.Load()
	if again && last != nil {
		next.unjudged, next.endsWork = next.unjudged || last.unjudged, next.endsWork || last.endsWork
		next.removes = next.removes || last.removes
		next.past = next.past.and(last.past)
	}
	o.goes.Store(&next)
	if last != nil {
		close(last.replaced)
	}
}

// DownAsked is closed once this node was told to restart or to stop and has judged that it
// may: whoever runs the engine stops it as a signal does. What is to become of it then was
// said as the order was taken ([Options.GoesDown]).
func (e *Engine) DownAsked() <-chan struct{} { return e.orders.down.done }

// StopInstead has whatever this node was told end as the stop it was given by what runs
// it, which owes no return and waits for nobody else in the fleet.
func (e *Engine) StopInstead() {
	e.orders.stopped.say()
	e.away.stop()
}

// errNotToWait ends a wait for work this node was told not to wait for.
var errNotToWait = errors.New("this node was told not to wait for the work it still runs")

// UntilHurried is ctx, ended as well once this node was told not to wait for the work
// it still runs ([NodeOrder.Now]).
func (e *Engine) UntilHurried(ctx context.Context) (context.Context, context.CancelFunc) {
	return until(ctx, errNotToWait, e.orders.hurry.done)
}

// until is ctx, ended with cause as well once any of ends is closed.
func until(ctx context.Context, cause error, ends ...<-chan struct{}) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	for _, end := range ends {
		go func() {
			select {
			case <-end:
				cancel(cause)
			case <-ctx.Done():
			}
		}()
	}
	return ctx, func() { cancel(nil) }
}

// orderSelf judges order and has this node carry it out, and answers what the node says
// of itself from then on. from is the node that took the request.
func (e *Engine) orderSelf(ctx context.Context, order NodeOrder, from string) (coord.NodeAway, error) {
	if err := order.check(); err != nil {
		return coord.NodeAway{}, err
	}
	done, err := e.orders.taking.take(ctx)
	if err != nil {
		if order.Op.goesDown() { // No copy was compared for it either, and forcing it is offered.
			err = e.besideItsCopies(ctx, e.awayFor(order).Reason, err)
		}
		return coord.NodeAway{}, err
	}
	defer done()
	t, err := e.takes(order)
	if err != nil || t.does {
		return t.entry, err
	}
	if !t.again && !order.Force {
		starts := func(context.Context) error { return nil }
		if order.Op == NodeRestart {
			starts = e.startsAgain
		}
		if err = e.mayGo(ctx, &t, starts); err != nil {
			if order.Op.goesDown() {
				err = e.besideItsCopies(ctx, t.entry.Reason, err)
			}
			return coord.NodeAway{}, err
		}
	}
	switch {
	case order.Op == NodeStop:
		t.entry.LastCopies = e.stopLeaves(ctx, t.entry.LastCopies)
	case order.Op == NodeRestart && order.Force:
		e.forcesLast(ctx, &t)
	}
	return e.carryOut(ctx, t, from, func() error { return nil })
}

// orderTurn is one order's at a time to be judged and taken in, so that no two are decided from one moment.
type orderTurn chan struct{}

func newOrderTurn() orderTurn { return make(orderTurn, 1) }

// take waits for the turn, which is the caller's until done is called.
func (t orderTurn) take(ctx context.Context) (done func(), err error) {
	select {
	case t <- struct{}{}:
		return func() { <-t }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: another order was still being judged: %w", ErrNodeUndecided, ctx.Err())
	}
}

// taken is an order that this node is in a state to take.
type taken struct {
	order NodeOrder
	// before is what the node said of itself as it was told, nil for nothing, and entry what it says from then on.
	before *coord.NodeAway
	entry  coord.NodeAway
	// again is an order for what the node carries out already, and does one that leaves nothing to do.
	again, does bool
	// holds is who keeps the node from it among the nodes away, and lone the streams that take no writes
	// until it is back ([Engine.mayGo]). An order that is again, or forced, has neither.
	holds awayHolds
	lone  []string
	// past is what an order that is forced goes past ([Engine.forcesLast]).
	past pastLast
	// settings are those that a change moves which is what the node goes down for, by path.
	settings []string
}

// takes is order as this node turns to it from what it does now, or why it can't. Under taking.
func (e *Engine) takes(order NodeOrder) (taken, error) {
	o := e.orders
	before, says := e.away.current()
	told := says && before.State != coord.AwayJoining // What that is left of is over.
	t := taken{order: order, entry: e.awayFor(order)}
	if says {
		t.before = &before
	}
	t.again = told && before.Reason == t.entry.Reason
	// ON ITS WAY DOWN A NODE CAN BE TOLD OTHERWISE, to come back or to stay down, until it has
	// waited for everything. Nothing has it stay up.
	holds := told && !t.again && (!order.Op.goesDown() || o.going)
	switch {
	case o.stopped.is() || told && before.Reason == coord.AwayStop && !before.Ordered():
		return taken{}, ErrNodeStopping
	case told && before.State == coord.AwayStarting && order.Op == NodeStart && order.Mode == "":
		return taken{entry: before, does: true}, nil
	case !o.started.is():
		return taken{}, ErrNodeStarting
	case order.Op == NodeStop && !e.hasParent && !order.Removes:
		return taken{}, ErrNodeKeptRunning
	case holds && before.Reason == coord.AwayStop:
		return taken{}, ErrNodeStopping
	case holds && before.Reason == coord.AwayRestart:
		return taken{}, ErrNodeRestarting
	case told && order.Op == NodeStart:
		return taken{}, ErrNodeDrained
	case order.Op == NodeStart:
		return taken{}, ErrNodeRunning
	}
	switch {
	case t.again:
		t.entry = before
		t.entry.Mode = string(order.Mode)
	case told && before.State == coord.AwayWaiting:
		t.entry.State = coord.AwayDrained // What held it as it was told before needn't hold it now.
	case told:
		t.entry.State = before.State
	}
	return t, nil
}

// carryOut puts what this node says of itself with t on the record and has it do that. last is what
// only then can fail, and where it does nothing was ordered. Under taking.
func (e *Engine) carryOut(ctx context.Context, t taken, from string, last func() error) (coord.NodeAway, error) {
	o, order, entry := e.orders, t.order, t.entry
	if t.again || order.Force {
		e.away.put(entry)
	} else if err := undecided(e.away.claim(ctx, entry, t.holds)); err != nil {
		if order.Op.goesDown() {
			err = e.besideItsCopies(ctx, entry.Reason, err)
		}
		return coord.NodeAway{}, err
	}
	if order.Op.goesDown() {
		// BEFORE THE NODE IS TOLD TO GO, or it comes back at work where somebody asked for
		// maintenance, or in maintenance, once it is started, where a stop took a restart's place.
		if err := e.starts.AskMode(order.Mode); err != nil {
			e.away.takeBack(entry, t.before)
			return coord.NodeAway{}, fmt.Errorf("engine: %w", err)
		}
	}
	if o.stopped.is() {
		return coord.NodeAway{}, ErrNodeStopping
	}
	if err := last(); err != nil {
		e.away.takeBack(entry, t.before)
		e.asksModeOf(ctx, t.before)
		return coord.NodeAway{}, err
	}
	op := order.Op
	if len(t.settings) > 0 {
		op = nodeChangesSettings
	}
	log.WarnContext(ctx, "node_ordered", "node", e.id, "op", string(op), "mode", string(order.Mode),
		"now", order.Now, "force", order.Force, "removes", order.Removes, "settings", t.settings, "by", order.By.Name,
		"by_kind", string(order.By.Kind), "operator_id", order.By.OperatorID, "asked_by", from)
	if len(t.lone) > 0 {
		log.WarnContext(ctx, "node_restart_leaves_one_copy", "node", e.id, "streams", t.lone,
			"detail", "too few other nodes run and write their copies of these streams, so they take no "+
				"writes until this one is back; then see to those")
	}
	if order.Now {
		o.hurry.say()
	}
	o.carriesOut(goesFor{reason: entry.Reason, unjudged: order.Force || order.Now && !order.Removes, endsWork: order.Now,
		removes: order.Removes, past: t.past}, t.again)
	if order.Op.goesDown() {
		e.goDown(entry)
	} else {
		e.drainOrdered(ctx)
	}
	entry, _ = e.away.current()
	return entry, nil
}

// asksModeOf has the next start run as before says, what this node said of itself before an order that
// wasn't taken after all.
func (e *Engine) asksModeOf(ctx context.Context, before *coord.NodeAway) {
	mode := statelog.MaintenanceMode("")
	if before != nil && before.Reason == coord.AwayRestart {
		mode = statelog.MaintenanceMode(before.Mode)
	}
	if err := e.starts.AskMode(mode); err != nil {
		log.WarnContext(ctx, "start_mode_not_put_back", "node", e.id, "mode", string(mode), "error", err.Error(),
			"detail", "the next start of this node runs in the mode of a restart that it didn't take")
	}
}

// goDown has whoever runs this engine end it, once they know what is to become of the node: it
// comes back, or stays down as entry says.
func (e *Engine) goDown(entry coord.NodeAway) {
	if e.goesDown != nil {
		var stays *engineparent.Stopped
		if entry.Reason == coord.AwayStop {
			stays = whoStopped(entry)
		}
		e.goesDown(stays)
	}
	e.orders.down.say()
}

// awayFor is what this node says of itself once it was told order.
func (e *Engine) awayFor(order NodeOrder) coord.NodeAway {
	reason := coord.AwayDrain
	switch order.Op {
	case NodeRestart:
		reason = coord.AwayRestart
	case NodeStop:
		reason = coord.AwayStop
	}
	return coord.NodeAway{Node: e.id, Boot: e.incarnation, Reason: reason, State: coord.AwayDraining,
		Mode: string(order.Mode), By: order.By.Name, ByKind: order.By.Kind, OperatorID: order.By.OperatorID,
		Since: e.now().UTC()}
}

// drainOrdered drains this node beside what goes on, as [Engine.Stop] waits for.
func (e *Engine) drainOrdered(ctx context.Context) { go e.Drain(context.WithoutCancel(ctx)) }

// DrainAtOnce drains this node for by, who runs it, and is never refused: what runs a
// node drains it to stop it, whatever the rest of the fleet is doing.
func (e *Engine) DrainAtOnce(ctx context.Context, by iam.Actor) {
	entry := e.awayFor(NodeOrder{Op: NodeDrain, By: by})
	e.away.set(func(says *coord.NodeAway) *coord.NodeAway {
		if says == nil || says.State == coord.AwayStarting || says.State == coord.AwayJoining {
			return &entry
		}
		return says
	})
	e.drainOrdered(ctx)
}

// mayGo is nil where the fleet can spare this node as t has it go, and starts says that it would come
// back. t is then claimed by the same.
func (e *Engine) mayGo(ctx context.Context, t *taken, starts func(context.Context) error) error {
	t.holds = e.holdsGoing(ctx, t.entry.Reason, false)
	would := make(chan error, 1)
	// AT THE SAME TIME, so that whoever asked waits for the slower alone.
	go func() { would <- starts(ctx) }()
	goes, held := e.spared(ctx, t.entry.Reason, t.holds, t.order.Removes)
	t.lone = goes.lone
	err := <-would
	// WHAT SOMEBODY HAS TO PUT RIGHT is said before what has only to be waited for, and
	// either before what couldn't be told.
	if _, fails := errors.AsType[*WouldNotStart](err); !fails && held != nil {
		err = held
	}
	return undecided(err)
}

// awayHolds is whether n, as the record has it at now, keeps a node from what it is told to do.
type awayHolds func(n coord.NodeAway, now fleettime.Clock) bool

// standsAway holds a node for as long as n is on its way down or back.
func standsAway(n coord.NodeAway, now fleettime.Clock) bool { return n.Underway(now) }

// holdsGoing is who keeps this node from what it is told to do, for reason. ONE THAT ONLY WAITS RUNS
// STILL, and may be waiting for just this node, whose restart alone ends that: a copy it no longer writes,
// or a short one that another's stopped list leaves to its own start ([shortcopy.Others.Fuller]). Nor does
// one that somebody drained hold it then. A stop ends nothing, and goes past neither. BUT ONCE THIS NODE
// HAS waited ITSELF, no other that only waits holds it, for a stop either: what each waited for may be over,
// and they'd wait for each other. Still one goes at a time ([Engine.AwaitSpared]).
//
// WHAT IS HELD UP BY THIS NODE DOESN'T HOLD IT. No engine starts while a list of streams is stopped. So a
// node with one waits for whoever goes on running, and for the broker of one that comes back
// ([brokerBack]), so that never both are down; and so does one that switched its streams off, which the
// one with the stopped list waits for. One whose short copy waits for its own start goes past one that
// doesn't get up, once its broker does ([brokerUp]).
func (e *Engine) holdsGoing(ctx context.Context, reason coord.AwayReason, waited bool) awayHolds {
	if reason != coord.AwayRestart {
		return func(n coord.NodeAway, now fleettime.Clock) bool {
			return standsAway(n, now) && (!waited || n.State != coord.AwayWaiting)
		}
	}
	own := e.unwritten()
	says, told := e.away.current()
	drains := told && says.Reason == coord.AwayDrain
	// ASKED ONLY WHERE SOMEBODY IS AWAY. Who couldn't be asked isn't heard, and holds. Why it couldn't is
	// said where the copies are compared.
	copies := sync.OnceValue(func() shortcopy.Others {
		if b, ok := e.backends.Queue.(copyComparer); ok {
			if others, err := b.OthersLack(ctx); err == nil {
				return others
			}
		}
		return shortcopy.Others{}
	})
	broker := func(n coord.NodeAway) string { return copies().Heard[raftpeer.IDOf(n.Node)] }
	short := func() bool { return len(copies().Fuller) > 0 }
	// blocks is whether no engine gets up before this node was restarted.
	blocks := func() bool { return own.metadata || own.all && len(copies().Unlisted) > 0 }
	return func(n coord.NodeAway, now fleettime.Clock) bool {
		waits, drained := n.State == coord.AwayWaiting, n.Reason == coord.AwayDrain && n.State == coord.AwayDrained
		switch {
		case own.all && (waits || drained):
			return false // What its broker keeps it has given up already.
		case n.Reason == coord.AwayRestart && n.State != coord.AwayFailed && blocks():
			return !brokerBack(n, broker(n), now)
		case !n.Underway(now):
			return false
		case own.metadata && waits:
			// NOTHING ELSE HOLDS IT FOR ONE UNHEARD, which the majority counts as up ([Engine.brokerNeeds]).
			return broker(n) == ""
		case waits && waited:
			return false
		case waits || drained: // Of two that somebody drained neither holds the other.
			return (!drained || !drains) && !own.any() && !short()
		case blocks():
			return n.Runs() && n.State != coord.AwayJoining
		}
		return !short() || !brokerUp(n, broker(n))
	}
}

// brokerUp is whether process, which n's broker names, is the one that n comes back as: its broker
// is up, and its engine may not be yet.
func brokerUp(n coord.NodeAway, process string) bool {
	// One that is up, or only waits, is to be heard itself. Of one that goes, only the next is.
	itself := slices.Contains([]coord.AwayState{coord.AwayStarting, coord.AwayJoining, coord.AwayWaiting}, n.State)
	return process != "" && (itself || process != n.Boot)
}

// brokerBack is whether a node with a stopped list waits no longer for n, which goes and comes back:
// its broker is up again, which process says, or n's time for that is over. That is the ten minutes
// its last word gives it, or as long from when its entry lapsed: what writes that word may be
// refused, and a process that crashed wrote none.
func brokerBack(n coord.NodeAway, process string, now fleettime.Clock) bool {
	until := n.Until
	if n.State != coord.AwayGone {
		until = until.Plus(returnWithin)
	}
	return brokerUp(n, process) || until.Passed(now) || n.Trying >= returnWithin
}

// spared is how the rest of the fleet goes on without this node, which goes for reason, and an error
// where it doesn't: no other node that holds is away; for one that goes down, the broker has what it
// needs ([Engine.brokerSpares]); and for one that stays down, so has the company, but for what it does without where
// the node goes for good.
func (e *Engine) spared(ctx context.Context, reason coord.AwayReason, holds awayHolds, removes bool) (spare, error) {
	stays := reason == coord.AwayStop
	// BEFORE ANYTHING IS READ THAT ITS OWN BROKER REFUSES: who else is away, and who does what it does.
	if stays && e.unwritten().metadata {
		return spare{}, &ListUnwritten{Node: e.id, Last: e.askLastCopies(ctx)}
	}
	others, err := e.away.others(ctx, holds)
	if err != nil {
		return spare{}, undecided(err)
	}
	if len(others) > 0 {
		return spare{}, &OthersAway{Nodes: others}
	}
	if stays {
		err = e.rolesSpare(ctx, removes)
	}
	if _, needed := whyHeld(err); needed || reason == coord.AwayDrain {
		return spare{}, undecided(err)
	}
	// WHAT KEEPS THE COMPANY FROM BEING READ may be what the broker names: a list of streams that stopped.
	goes, needs := e.brokerSpares(ctx, stays)
	if _, needed := whyHeld(needs); needed || err == nil {
		err = needs
	}
	return goes, undecided(err)
}

// ListUnwritten is a stop refused because the node's own broker no longer writes its list of streams, so
// that it refuses whatever a stop is judged by, for the whole fleet. Its next start alone mends that.
type ListUnwritten struct {
	Node string
	// Last is what keeps it from being restarted first, nil for nothing.
	Last *LastCopies
}

func (l *ListUnwritten) Error() string { return "engine: " + l.Why() }

// Why is what keeps the node, in a sentence's words.
func (l *ListUnwritten) Why() string {
	if l.Last != nil {
		return l.Node + " no longer writes its list of streams, so whether the others can do without it can't be told"
	}
	return l.Node + " no longer writes its list of streams and has to be restarted before it is stopped"
}

// whyHeld is err, what keeps a node from going, in a sentence's words, and false for one that
// couldn't tell.
func whyHeld(err error) (string, bool) {
	var away *OthersAway
	var roles *RolesNeedNode
	var needs *BrokerNeedsNode
	var fails *WouldNotStart
	var boxes *boxesHold
	var kept *brokerleave.NotSpared
	var unwritten *ListUnwritten
	var last *LastCopies
	var keeps *stillKeeps
	switch {
	case errors.As(err, &last):
		return last.Why(), true
	case errors.As(err, &keeps):
		return keeps.what, true
	case errors.As(err, &unwritten):
		return unwritten.Why(), true
	case errors.As(err, &away):
		return away.Why(), true
	case errors.As(err, &roles):
		return roles.Why(), true
	case errors.As(err, &needs):
		return needs.Why(), true
	case errors.As(err, &fails):
		return fails.Why(), true
	case errors.As(err, &boxes):
		return boxes.Why(), true
	case errors.As(err, &kept):
		return kept.Why(), true
	}
	return "", false
}

// undecided is err as an order's answer: who or what holds the node, as it is, and
// [ErrNodeUndecided], once, for anything that kept that from being told.
func undecided(err error) error {
	if _, holds := whyHeld(err); err == nil || holds || errors.Is(err, ErrNodeUndecided) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrNodeUndecided, err)
}

// AwaitSpared waits, drained, until a node that was told to go down may: a restart or a stop
// that isn't forced until the fleet can spare it, a restart until it would start again, and a
// stop, even a forced one, until nothing is left at work in its boxes. One that goes for good waits for all of
// that whatever it was told, and until it keeps nothing that the others lack. It ends at once for any other stop,
// and for a node whose own broker connection is gone, which nothing here can cure.
//
// EACH ROUND IS JUDGED BY THE ORDER THAT HOLDS THEN: the node may be told not to wait, or to
// come back instead of staying down, and goes by the order its last round was judged by.
//
// A DRAINED NODE DOESN'T HOLD IT: it stays drained until somebody restarts it, and what
// it takes from the broker is nothing. ONE THAT HAS WAITED CLAIMS ITS TURN, in one step with
// finding nobody else going: another may have gone past it meanwhile ([Engine.holdsGoing]).
func (e *Engine) AwaitSpared(ctx context.Context) {
	o := e.orders
	// WHATEVER TURNS THE WAITING, the node goes: a signal, an order not to wait, a broker that died.
	// The others count its member as gone from here on, before anything of it ends.
	defer func() { _, _ = e.leavesBroker(context.WithoutCancel(ctx), brokerleave.Unasked) }()
	if !o.down.is() {
		return
	}
	ctx, done := until(ctx, errNotToWait, o.stopped.done, e.Fatal())
	defer done()
	defer e.away.waitsNoMore(ctx)
	boxes := e.boxWait() //nolint:contextcheck // what a nudge starts runs on the waiter's own lifetime
	for ctx.Err() == nil {
		goes := o.goes.Load()
		by, held := e.held(ctx, goes, boxes)
		if held == nil {
			held = e.goesNow(ctx, goes, by)
		}
		if held == nil {
			return
		}
		if ctx.Err() != nil || o.goes.Load() != goes {
			continue
		}
		e.saysItWaits(ctx, goes, held)
		select {
		case <-ctx.Done():
		case <-goes.replaced:
		case <-time.After(o.pause()):
		}
	}
}

// judgement is what a node was let go by.
type judgement struct {
	// holds is who holds it among the nodes away, nil for a node that waits for none.
	holds awayHolds
	// terms is on what it leaves the broker's other members.
	terms brokerleave.Terms
}

// held is what holds this node where it may not go as goes says, and by what it may where nothing does.
func (e *Engine) held(ctx context.Context, goes *goesFor, boxes *boxWait) (judgement, error) {
	if goes.reason == coord.AwayStop {
		// WHOLE, whatever the node is told meanwhile: a job half ended is nobody's.
		if err := boxes.hold(ctx, goes.endsWork); err != nil {
			return judgement{}, err
		}
	}
	by := judgement{terms: brokerleave.Unasked}
	if goes.unjudged {
		// NEITHER FORCE NOR NOT TO WAIT IS A WORD ON A COPY that stopped since, or that nobody was told of.
		if goes.reason == coord.AwayRestart {
			return by, e.staysForLast(ctx, goes.past)
		}
		return by, nil
	}
	ctx, done := until(ctx, errNotToWait, goes.replaced)
	defer done()
	holding := e.holdsGoing(ctx, goes.reason, true)
	by.holds = func(n coord.NodeAway, now fleettime.Clock) bool {
		return n.Reason != coord.AwayDrain && holding(n, now)
	}
	fleet, err := e.spared(ctx, goes.reason, by.holds, goes.removes)
	if by.terms = brokerleave.Spared; fleet.mends {
		by.terms = brokerleave.Alone
	}
	switch {
	case err != nil:
	case goes.reason == coord.AwayRestart:
		err = e.startsAgain(ctx)
	case goes.removes:
		err = e.keepsNothing(ctx)
	}
	return by, err
}

// leavesBroker has the other members of the broker's cluster count this node's as gone, where they
// let it go on terms: LAST OF ALL THAT IS JUDGED, since two nodes that go at once each found the
// other one up until then (internal/brokerleave). back is for a node that doesn't go after all.
func (e *Engine) leavesBroker(ctx context.Context, terms brokerleave.Terms) (back func(), err error) {
	b, ok := e.backends.Queue.(brokerLeaver)
	if !ok {
		return func() {}, nil
	}
	return b.LeaveCluster(ctx, terms)
}

// errToldOtherwise is a node that was told something else since it was judged whether it may go.
var errToldOtherwise = errors.New("engine: the node was told otherwise meanwhile")

// goesNow has this node go as goes says, from where nothing turns it. Any error is a node that
// doesn't, which the broker's other members count on again: they keep it, it was told otherwise
// since it was judged by by, or another went past it as it waited.
//
// THEY ARE ASKED BEFORE taking IS HELD, for which an order waits: they have seconds to answer. One
// not to wait ends the question.
func (e *Engine) goesNow(ctx context.Context, goes *goesFor, by judgement) error {
	var leaves coord.LastCopies
	if says, _ := e.away.current(); goes.reason == coord.AwayStop {
		leaves = e.stopLeaves(ctx, says.LastCopies)
	}
	asking, asked := until(ctx, errNotToWait, goes.replaced)
	back, err := e.leavesBroker(asking, by.terms)
	asked()
	if err != nil {
		return err
	}
	if err = e.takesTurn(ctx, goes, by.holds, leaves); err != nil {
		back()
	}
	return err
}

// takesTurn is [Engine.goesNow] once the broker's other members count this node as gone. leaves is what
// whoever starts it after a stop has to know, which may have come to be so since it was told to stop.
func (e *Engine) takesTurn(ctx context.Context, goes *goesFor, holds awayHolds, leaves coord.LastCopies) error {
	o := e.orders
	done, err := o.taking.take(ctx)
	if err != nil {
		return err
	}
	defer done()
	if o.goes.Load() != goes {
		return errToldOtherwise
	}
	changed := goes.reason == coord.AwayStop && e.away.leaves(leaves)
	entry, on := e.away.current()
	if on && holds != nil && entry.State == coord.AwayWaiting {
		entry.State, entry.Waits = coord.AwayDrained, ""
		if err := e.away.claim(ctx, entry, holds); err != nil {
			return err
		}
	}
	// ONE THAT GOES UNJUDGED ISN'T KEPT OUT BY IT: whether anything is lost with it is told once it is down.
	if goes.removes && !goes.unjudged {
		if err := e.staysOutFromNow(ctx); err != nil {
			return err
		}
	}
	if o.going = true; on && changed {
		e.goDown(entry)
	}
	return nil
}

// saysItWaits has the record say what holds this node, which goes as goes says, where it doesn't yet.
func (e *Engine) saysItWaits(ctx context.Context, goes *goesFor, held error) {
	why := waitsFor(held)
	if says, on := e.away.current(); on && says.State == coord.AwayWaiting && says.Waits == why {
		return
	}
	e.away.at(coord.AwayWaiting, why)
	reason := coord.AwayRestart
	if says, on := e.away.current(); on {
		reason = says.Reason
	}
	hint := "it goes once that is over" // Not to wait is no way past it for one that is removed.
	if !goes.removes {
		hint = waitsHint(e.besideItsCopies(ctx, reason, held))
	}
	log.WarnContext(ctx, "node_waits_to_go", "node", e.id, "detail", why, "hint", hint)
}

// waitsHint is what a node that waits says of not waiting, held as [Engine.besideItsCopies] has it.
// THAT IS NO WAY OUT WHERE A COPY IS KNOWN TO LACK WHAT ITS OWN HOLD ([HoldsMore.Sure]), or may turn out to within a
// minute ([HoldsMore.Early]), though it is taken as a person's word.
func waitsHint(held error) string {
	more, is := errors.AsType[*HoldsMore](held)
	last, isLast := errors.AsType[*LastCopies](held)
	switch {
	case isLast:
		return more.Way(last.Hint())
	case is && more.Last != nil && !more.Early():
		return "it goes once that is over. If that takes too long, " + more.Way(more.Last.Hint()) + ": " + more.Last.Risk()
	case more.Sure():
		return "it goes once that is over. Until no copy lacks what its own hold, it is not to be told to go without " +
			"waiting: messages that only its copies hold may be lost then"
	case more.Early():
		return "it goes once that is over"
	case is:
		return "it goes once that is over, or at once when it is told not to wait, " + MayLose
	}
	return "it goes once that is over, or at once when it is told not to wait"
}

// waitsFor is err, what holds a node, as the record says it: not how long ago somebody started, which
// would be news at each asking.
func waitsFor(err error) string {
	if needs, is := errors.AsType[*BrokerNeedsNode](err); is && len(needs.Settling) > 0 {
		ageless := *needs
		ageless.Settling = slices.Clone(needs.Settling)
		for i := range ageless.Settling {
			ageless.Settling[i].Up = 0
		}
		err = &ageless
	}
	why, told := whyHeld(err)
	if !told {
		why = err.Error()
	}
	return coord.FitText(why, coord.MaxAwayWaitsBytes)
}
