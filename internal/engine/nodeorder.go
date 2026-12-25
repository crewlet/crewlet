package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// WHAT A NODE IS TOLD TO DO WITH ITSELF: take no work, go down and come back, or, where its
// engine can't run, start one now (failednode.go). It judges the order and carries it out
// itself, whichever node took the request (fleetnodes.go), so it does nothing for the
// fleet that its own process wouldn't do for itself (ADR-3395).
//
// A RESTART IS A DRAIN AND THEN THE ONE SHUTDOWN: the engine only says it was told
// ([Engine.RestartAsked]), and `crewlet engine` comes down as it does for a signal, with
// the process above it starting the next one. A drain can take as long as an agent's
// turn, so what was judged at the order is judged again as the node goes
// ([Engine.AwaitSpared]): that the fleet can spare it, and that it would come back
// (startsagain.go).

// NodeOp is what a node is told.
type NodeOp string

const (
	// NodeRestart has the node finish its work, go down and be started again.
	NodeRestart NodeOp = "restart"
	// NodeDrain has it finish its work, take no more and go on serving, until it is
	// restarted.
	NodeDrain NodeOp = "drain"
	// NodeStart has a node whose engine can't run start the next one now. IT DOES NOTHING TO
	// ONE THAT RUNS: whoever gives it read that the node is down, and it may be back by now.
	NodeStart NodeOp = "start"
)

// NodeOps is the closed set.
var NodeOps = []NodeOp{NodeRestart, NodeDrain, NodeStart}

// Valid reports whether o is one of [NodeOps].
func (o NodeOp) Valid() bool { return slices.Contains(NodeOps, o) }

// NodeOrder is one order.
type NodeOrder struct {
	Op NodeOp

	// Mode is what the next start runs as, for that start alone, and empty for one
	// that runs as its command line says. No drain's.
	Mode statelog.MaintenanceMode

	// Now is not to wait: a turn still running is ended where it is, for the next
	// holder of its seat to run again, and a restart doesn't wait for the rest of the
	// fleet. Given to a node that carries out the order already, it ends the waiting.
	Now bool

	// Force is to go although another node is away, although the broker can't spare this
	// one, or although it wouldn't start again; or though any of it couldn't be told.
	Force bool

	// By is who asked.
	By iam.Actor
}

// check refuses what is no order.
func (o NodeOrder) check() error {
	switch {
	case !o.Op.Valid():
		return fmt.Errorf("%w: %q is not one of %s", ErrInvalidNodeOrder, o.Op, words.Or(NodeOps))
	case o.Mode != "" && o.Op == NodeDrain:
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

	// ErrNodeStopping is a node that is being stopped by what runs it.
	ErrNodeStopping = errors.New("engine: the node is being stopped by what runs it")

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
	// taking holds one token while an order is judged and taken, so no two are decided
	// from one moment.
	taking chan struct{}

	// started is this node having started, before which it takes no order. restart is
	// its being told to; hurry its being told not to wait; and stopped its being
	// stopped by what runs it, which makes a restart a stop.
	started, restart, hurry, stopped said

	// forced is a restart that waits for nothing it is judged by.
	forced atomic.Bool
}

func newNodeOrders() *nodeOrders {
	return &nodeOrders{taking: make(chan struct{}, 1),
		started: newSaid(), restart: newSaid(), hurry: newSaid(), stopped: newSaid()}
}

// RestartAsked is closed once this node was told to restart and has judged that it may:
// whoever runs the engine stops it as a signal does and has it started again.
func (e *Engine) RestartAsked() <-chan struct{} { return e.orders.restart.done }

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
	o := e.orders
	select {
	case o.taking <- struct{}{}:
		defer func() { <-o.taking }()
	case <-ctx.Done():
		return coord.NodeAway{}, fmt.Errorf("%w: another order was still being judged: %w",
			ErrNodeUndecided, ctx.Err())
	}
	before, says := e.away.current()
	told := says && before.State != coord.AwayJoining // What that is left of is over.
	switch {
	case o.stopped.is() || told && before.Reason == coord.AwayStop:
		return coord.NodeAway{}, ErrNodeStopping
	case told && before.State == coord.AwayStarting && order.Op == NodeStart && order.Mode == "":
		return before, nil // It does so already.
	case !o.started.is():
		return coord.NodeAway{}, ErrNodeStarting
	case told && before.Reason == coord.AwayRestart && order.Op != NodeRestart:
		return coord.NodeAway{}, ErrNodeRestarting
	case told && order.Op == NodeStart:
		return coord.NodeAway{}, ErrNodeDrained
	case order.Op == NodeStart:
		return coord.NodeAway{}, ErrNodeRunning
	}

	entry := e.awayFor(order)
	again := told && before.Reason == entry.Reason
	switch {
	case again:
		entry = before
		entry.Mode = string(order.Mode)
	case told:
		entry.State = before.State
	}
	if again || order.Force {
		e.away.put(entry)
	} else if err := e.claimAway(ctx, entry); err != nil {
		return coord.NodeAway{}, err
	}
	if order.Op == NodeRestart {
		// BEFORE THE NODE IS TOLD TO GO, or it comes back at work where somebody
		// asked for maintenance.
		if err := e.starts.AskMode(order.Mode); err != nil {
			e.away.set(func(*coord.NodeAway) *coord.NodeAway {
				if !says {
					return nil
				}
				return &before
			})
			return coord.NodeAway{}, fmt.Errorf("engine: %w", err)
		}
	}
	if o.stopped.is() {
		return coord.NodeAway{}, ErrNodeStopping
	}
	log.WarnContext(ctx, "node_ordered", "node", e.id, "op", string(order.Op), "mode", string(order.Mode),
		"now", order.Now, "force", order.Force, "by", order.By.Name, "by_kind", string(order.By.Kind),
		"operator_id", order.By.OperatorID, "asked_by", from)
	if order.Now {
		o.hurry.say()
	}
	if order.Op == NodeRestart {
		o.forced.Store(o.forced.Load() || order.Force)
		o.restart.say()
	} else {
		e.drainOrdered(ctx)
	}
	entry, _ = e.away.current()
	return entry, nil
}

// awayFor is what this node says of itself once it was told order.
func (e *Engine) awayFor(order NodeOrder) coord.NodeAway {
	reason := coord.AwayDrain
	if order.Op == NodeRestart {
		reason = coord.AwayRestart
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

// claimAway puts entry on the record where the fleet can spare this node and, for one that
// goes down, where it would come back.
func (e *Engine) claimAway(ctx context.Context, entry coord.NodeAway) error {
	down, starts := entry.Reason == coord.AwayRestart, make(chan error, 1)
	holds := awayHolds(standsAway)
	if down {
		holds = e.holdsRestart(ctx)
	}
	// AT THE SAME TIME, so that whoever asked waits for the slower alone.
	go func() {
		var err error
		if down {
			err = e.startsAgain(ctx)
		}
		starts <- err
	}()
	lone, held := e.spared(ctx, down, holds)
	err := <-starts
	// WHAT SOMEBODY HAS TO PUT RIGHT is said before what has only to be waited for, and
	// either before what couldn't be told.
	if _, fails := errors.AsType[*WouldNotStart](err); !fails && held != nil {
		err = held
	}
	if err == nil {
		err = e.away.claim(ctx, entry, holds)
	}
	if err == nil && len(lone) > 0 {
		log.WarnContext(ctx, "node_restart_leaves_one_copy", "node", e.id, "streams", lone,
			"detail", "too few other nodes run and write their copies of these streams, so they take no "+
				"writes until this one is back; then see to those")
	}
	return undecided(err)
}

// awayHolds is whether n, as the record has it at now, keeps a node from what it is told to do.
type awayHolds func(n coord.NodeAway, now fleettime.Clock) bool

// standsAway holds a node for as long as the entry stands.
func standsAway(n coord.NodeAway, now fleettime.Clock) bool { return n.Standing(now) }

// holdsRestart is who keeps this node from going down. ONE THAT IS TOLD TO RESTART AND ONLY WAITS
// RUNS STILL, and may be waiting for just this node: where this one no longer writes a copy, only
// its restart ends that, and each would wait for the other for ever. Not the other way round,
// which would leave a stream one written copy. That one goes on waiting while this node is away
// ([Engine.AwaitSpared]), so still one goes at a time.
//
// A NODE WHOSE LIST OF STREAMS STOPPED WAITS ONLY FOR WHAT CAN FINISH WITHOUT ITS RESTART: its broker
// refuses what a start asks for and what a presence is claimed by, whoever asks, so no other node
// gets up before it has restarted. It waits for one that goes on running, and for the broker of
// one that went and comes back ([brokerBack]), so that never both are down.
func (e *Engine) holdsRestart(ctx context.Context) awayHolds {
	own := e.unwritten()
	var heard map[string]string
	if b, ok := e.backends.Queue.(copyComparer); ok && own.metadata {
		// WHO COULDN'T BE ASKED ISN'T HEARD, and holds. Why it couldn't is said where the copies are compared.
		if others, err := b.OthersLack(ctx); err == nil {
			heard = others.Heard
		}
	}
	return func(n coord.NodeAway, now fleettime.Clock) bool {
		stands, waits := n.Standing(now), n.Reason == coord.AwayRestart && n.State == coord.AwayWaiting
		switch {
		case !own.metadata:
			return stands && !(waits && own.any())
		case n.Reason == coord.AwayRestart && n.State != coord.AwayFailed:
			return !(stands && waits) && !brokerBack(n, heard[raftpeer.IDOf(n.Node)], now)
		}
		return stands && n.Runs() && n.State != coord.AwayJoining
	}
}

// brokerBack is whether a node with a stopped list waits no longer for n, which goes and comes back:
// process, the one that n's broker names, is there again, or n's time for that is over. That is
// the ten minutes its last word gives it, or as long from when its entry lapsed: what writes that
// word may be refused, and a process that crashed wrote none.
func brokerBack(n coord.NodeAway, process string, now fleettime.Clock) bool {
	until := n.Until
	if n.State != coord.AwayGone {
		until = until.Plus(returnWithin)
	}
	// One that is up, or only waits, is to be heard itself. Of one that goes, only the next is.
	itself := slices.Contains([]coord.AwayState{coord.AwayStarting, coord.AwayJoining, coord.AwayWaiting}, n.State)
	return process != "" && (itself || process != n.Boot) || until.Passed(now) || n.Trying >= returnWithin
}

// spared is nil where the rest of the fleet goes on without this node: no other node
// that holds is away, and for one that goes down, the broker has what it needs, lone aside
// ([Engine.brokerSpares]).
func (e *Engine) spared(ctx context.Context, down bool, holds awayHolds) (lone []string, err error) {
	others, err := e.away.others(ctx, holds)
	if err != nil {
		return nil, undecided(err)
	}
	if len(others) > 0 {
		return nil, &OthersAway{Nodes: others}
	}
	if !down {
		return nil, nil
	}
	lone, err = e.brokerSpares(ctx)
	return lone, undecided(err)
}

// whyHeld is err, a refusal of [Engine.spared] or [Engine.startsAgain], in a sentence's
// words, and false for one that couldn't tell.
func whyHeld(err error) (string, bool) {
	var away *OthersAway
	var needs *BrokerNeedsNode
	var fails *WouldNotStart
	switch {
	case errors.As(err, &away):
		return away.Why(), true
	case errors.As(err, &needs):
		return needs.Why(), true
	case errors.As(err, &fails):
		return fails.Why(), true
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

// spareAgain is how often a drained node asks whether it can go: what it waits for is
// another node's start, a copy being filled or somebody's edit, which all take many
// seconds, and one asking costs the broker one listing and each member one question, and
// once the fleet can spare the node, this one a process that reads its files.
const spareAgain = 5 * time.Second

// AwaitSpared waits, drained, until the fleet can spare a node that was told to restart,
// and until it would start again. It ends at once for any other stop, for a forced restart
// and for one told not to wait, and for a node whose own broker connection is gone, which
// nothing here can cure.
//
// A DRAINED NODE DOESN'T HOLD IT: it stays drained until somebody restarts it, and what
// it takes from the broker is nothing. ONE THAT HAS WAITED CLAIMS ITS TURN, in one step with
// finding nobody else going: another may have gone past it meanwhile ([Engine.holdsRestart]).
func (e *Engine) AwaitSpared(ctx context.Context) {
	if !e.orders.restart.is() {
		return
	}
	ctx, done := until(ctx, errNotToWait, e.orders.hurry.done, e.orders.stopped.done, e.Fatal())
	defer done()
	for told := ""; !e.orders.forced.Load(); {
		holds := e.holdsRestart(ctx)
		goingToo := func(n coord.NodeAway, now fleettime.Clock) bool { return n.Reason != coord.AwayDrain && holds(n, now) }
		_, err := e.spared(ctx, true, goingToo)
		if err == nil {
			err = e.startsAgain(ctx)
		}
		if entry, on := e.away.current(); err == nil && on && entry.State == coord.AwayWaiting {
			entry.State, entry.Waits = coord.AwayDrained, ""
			err = e.away.claim(ctx, entry, goingToo)
		}
		if err == nil || ctx.Err() != nil {
			return
		}
		if why := waitsFor(err); why != told {
			told = why
			e.away.at(coord.AwayWaiting, why)
			log.WarnContext(ctx, "node_restart_waits", "node", e.id, "detail", why,
				"hint", "it goes once that is over, or at once when it is told not to wait")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(spareAgain):
		}
	}
}

// waitsFor is err, what holds a node, as the record says it.
func waitsFor(err error) string {
	why, told := whyHeld(err)
	if !told {
		why = err.Error()
	}
	return coord.FitText(why, coord.MaxAwayWaitsBytes)
}
