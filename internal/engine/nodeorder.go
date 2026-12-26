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
	"github.com/crewlet/crewlet/internal/iam"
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
	// neither it nor a restart waits for the rest of the fleet. Given to a node that carries
	// out the order already, it ends the waiting.
	Now bool

	// Force is to go although another node is away, although the fleet's broker or its
	// company can't do without this one, or although it wouldn't start again; or though any
	// of it couldn't be told. What the node runs is waited for all the same.
	Force bool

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
	// what runs it starts the next one whenever one ends.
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
	// forced is to wait for nothing it is judged by, and hurried for no work either.
	forced, hurried bool
	// replaced is closed once another took its place.
	replaced chan struct{}
}

func newNodeOrders() *nodeOrders {
	return &nodeOrders{taking: newOrderTurn(),
		started: newSaid(), down: newSaid(), hurry: newSaid(), stopped: newSaid(), atWork: newSaid(),
		pause: func() time.Duration { return brokerleave.Pause(rand.N[time.Duration]) }}
}

// carriesOut has the node do what order says from here on, for reason: beside what it was told
// before where it is told that again.
func (o *nodeOrders) carriesOut(order NodeOrder, reason coord.AwayReason, again bool) {
	next := &goesFor{reason: reason, forced: order.Force, hurried: order.Now, replaced: make(chan struct{})}
	last := o.goes.Load()
	if again && last != nil {
		next.forced, next.hurried = next.forced || last.forced, next.hurried || last.hurried
	}
	o.goes.Store(next)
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
		if err = e.mayGo(ctx, t.entry.Reason, starts); err != nil {
			return coord.NodeAway{}, err
		}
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
	case order.Op == NodeStop && !e.hasParent:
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
	} else if err := undecided(e.away.claim(ctx, entry)); err != nil {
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
		"now", order.Now, "force", order.Force, "settings", t.settings, "by", order.By.Name,
		"by_kind", string(order.By.Kind), "operator_id", order.By.OperatorID, "asked_by", from)
	if order.Now {
		o.hurry.say()
	}
	o.carriesOut(order, entry.Reason, t.again)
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

// mayGo is nil where the fleet can spare this node, which goes for reason, and starts says that it
// would come back.
func (e *Engine) mayGo(ctx context.Context, reason coord.AwayReason, starts func(context.Context) error) error {
	everybody := func(coord.NodeAway) bool { return true }
	would := make(chan error, 1)
	// AT THE SAME TIME, so that whoever asked waits for the slower alone.
	go func() { would <- starts(ctx) }()
	spared, err := e.spared(ctx, reason, everybody), <-would
	// WHAT SOMEBODY HAS TO PUT RIGHT is said before what has only to be waited for, and
	// either before what couldn't be told.
	if _, fails := errors.AsType[*WouldNotStart](err); !fails && spared != nil {
		err = spared
	}
	return undecided(err)
}

// spared is nil where the rest of the fleet goes on without this node, which goes for reason:
// no other node that holds is away; for one that goes down, the broker has what it needs; and
// for one that stays down, so has the company.
func (e *Engine) spared(ctx context.Context, reason coord.AwayReason, holds func(coord.NodeAway) bool) error {
	others, err := e.away.others(ctx)
	if err != nil {
		return undecided(err)
	}
	others = slices.DeleteFunc(others, func(n coord.NodeAway) bool { return !holds(n) })
	if len(others) > 0 {
		return &OthersAway{Nodes: others}
	}
	if reason == coord.AwayStop {
		if err = e.rolesSpare(ctx); err != nil {
			return undecided(err)
		}
	}
	if reason == coord.AwayDrain {
		return nil
	}
	return undecided(e.brokerSpares(ctx, reason == coord.AwayStop))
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
	switch {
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
// [ErrNodeUndecided] for anything that kept that from being told.
func undecided(err error) error {
	if _, holds := whyHeld(err); err == nil || holds {
		return err
	}
	return fmt.Errorf("%w: %w", ErrNodeUndecided, err)
}

// AwaitSpared waits, drained, until a node that was told to go down may: a restart or a stop
// that isn't forced until the fleet can spare it, a restart until it would start again, and a
// stop, even a forced one, until nothing is left at work in its boxes. It ends at once for any
// other stop, and for a node whose own broker connection is gone, which nothing here can cure.
//
// EACH ROUND IS JUDGED BY THE ORDER THAT HOLDS THEN: the node may be told not to wait, or to
// come back instead of staying down, and goes by the order its last round was judged by.
//
// A DRAINED NODE DOESN'T HOLD IT: it stays drained until somebody restarts it, and what
// it takes from the broker is nothing.
func (e *Engine) AwaitSpared(ctx context.Context) {
	o := e.orders
	// WHATEVER TURNS THE WAITING, the node goes: a signal, an order not to wait, a broker that died.
	// The others count its member as gone from here on, before anything of it ends.
	defer func() { _, _ = e.leavesBroker(context.WithoutCancel(ctx), true) }()
	if !o.down.is() {
		return
	}
	ctx, done := until(ctx, errNotToWait, o.stopped.done, e.Fatal())
	defer done()
	boxes := e.boxWait() //nolint:contextcheck // what a nudge starts runs on the waiter's own lifetime
	for ctx.Err() == nil {
		goes := o.goes.Load()
		held := e.held(ctx, goes, boxes)
		if held == nil {
			var back func()
			if back, held = e.leavesBroker(ctx, goes.forced || goes.hurried); held == nil {
				if e.goesNow(ctx, goes) {
					return
				}
				back()
			}
		}
		if ctx.Err() != nil || o.goes.Load() != goes {
			continue
		}
		e.saysItWaits(ctx, held)
		select {
		case <-ctx.Done():
		case <-goes.replaced:
		case <-time.After(o.pause()):
		}
	}
}

// held is nil where this node may go as goes says, and what holds it where it may not.
func (e *Engine) held(ctx context.Context, goes *goesFor, boxes *boxWait) error {
	if goes.reason == coord.AwayStop {
		// WHOLE, whatever the node is told meanwhile: a job half ended is nobody's.
		if err := boxes.hold(ctx, goes.hurried); err != nil {
			return err
		}
	}
	if goes.forced || goes.hurried {
		return nil
	}
	ctx, done := until(ctx, errNotToWait, goes.replaced)
	defer done()
	goingToo := func(n coord.NodeAway) bool { return n.Reason != coord.AwayDrain }
	if err := e.spared(ctx, goes.reason, goingToo); err != nil || goes.reason != coord.AwayRestart {
		return err
	}
	return e.startsAgain(ctx)
}

// leavesBroker has the other members of the broker's cluster count this node's as gone, where they
// go on without it: LAST OF ALL THAT IS JUDGED, since two nodes that go at once each found the
// other one up until then (internal/brokerleave). A forced one asks nobody. back is for a node
// that doesn't go after all.
func (e *Engine) leavesBroker(ctx context.Context, forced bool) (back func(), err error) {
	b, ok := e.backends.Queue.(brokerLeaver)
	if !ok {
		return func() {}, nil
	}
	return b.LeaveCluster(ctx, forced)
}

// goesNow has this node go as goes says, from where nothing turns it, unless it was told
// otherwise since that was judged.
func (e *Engine) goesNow(ctx context.Context, goes *goesFor) bool {
	o := e.orders
	done, err := o.taking.take(ctx)
	if err != nil {
		return false
	}
	defer done()
	o.going = o.goes.Load() == goes
	return o.going
}

// saysItWaits has the record say what holds this node, where it doesn't yet.
func (e *Engine) saysItWaits(ctx context.Context, held error) {
	why := waitsFor(held)
	if says, on := e.away.current(); on && says.State == coord.AwayWaiting && says.Waits == why {
		return
	}
	e.away.at(coord.AwayWaiting, why)
	log.WarnContext(ctx, "node_waits_to_go", "node", e.id, "detail", why,
		"hint", "it goes once that is over, or at once when it is told not to wait")
}

// waitsFor is err, what holds a node, as the record says it.
func waitsFor(err error) string {
	why, told := whyHeld(err)
	if !told {
		why = err.Error()
	}
	return coord.FitText(why, coord.MaxAwayWaitsBytes)
}
