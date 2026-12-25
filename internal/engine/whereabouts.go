package engine

import (
	"context"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/coord"
)

// WHERE A NODE IS TAKES TWO RECORDS TO SAY (ADR-3395). Its presence lease says that it takes
// work. One that takes none holds no lease, and its engine may run on for days: it stands on
// the record of the nodes away ([coord.NodesAway]) instead. So what is decided from a node
// being gone, or asked of the process that runs it, asks both here.

// whereabouts is what the two say of one node.
type whereabouts struct {
	// held is its presence lease, nil where it holds none.
	held *coord.Lease
	// away is its entry among the nodes away, nil where none stands.
	away *coord.NodeAway
}

// entry is the node's entry where that has the last word, and nil where its lease has.
//
// OF TWO PROCESSES THE RECORD NAMES THE LATER ONE: a process is on it from its start on,
// before it claims the presence, and the lease of one that was killed stands until it lapses.
func (w whereabouts) entry() *coord.NodeAway {
	if w.held != nil && w.away != nil && w.held.Owner == w.away.Boot {
		return nil
	}
	return w.away
}

// engine is the process that runs the node's engine, taking work or not, and false where
// none does.
func (w whereabouts) engine() (process string, runs bool) {
	switch n := w.entry(); {
	case n != nil && n.Runs():
		return n.Boot, true
	case n == nil && w.held != nil:
		return w.held.Owner, true
	}
	return "", false
}

// returns reports whether the node's next process has begun, or is owed: what the node keeps
// comes back with it, or its entry lapses. One whose engine failed is back when somebody has
// mended it, which nothing here says.
func (w whereabouts) returns() bool {
	n := w.entry()
	return n != nil && (n.State == coord.AwayGone || n.State == coord.AwayStarting)
}

// whereIs reads both for node. One that can't be read is an error, never a node that is gone.
//
// THE RECORD IS READ FIRST: a node comes off it once it holds its lease, so one that does both
// meanwhile isn't found under the lease of the process before it. And it is read AGAIN where
// neither says anything, since a node that goes is on it before it gives its lease up.
func (e *Engine) whereIs(ctx context.Context, node string) (whereabouts, error) {
	away, err := e.entryOf(ctx, node)
	if err != nil {
		return whereabouts{}, err
	}
	held, err := e.presenceOf(ctx, node)
	if err == nil && held == nil && away == nil {
		away, err = e.entryOf(ctx, node)
	}
	return whereabouts{held: held, away: away}, err
}

// entryOf is node's entry among the nodes away, nil where none stands.
func (e *Engine) entryOf(ctx context.Context, node string) (*coord.NodeAway, error) {
	if e.backends.Fleet == nil {
		return nil, nil
	}
	away, err := e.nodesAway(ctx)
	if err != nil {
		return nil, err
	}
	if n, on := away.Of(node); on && n.Standing(e.FleetTime()) {
		return &n, nil
	}
	return nil, nil
}

// fleetWhere is where every node of the fleet is.
type fleetWhere struct {
	// nodes is each that holds its presence or stands among the nodes away, by id.
	nodes map[string]whereabouts
	// away is that record as it was read last.
	away coord.NodesAway
}

// whereAll reads both for every node. One that can't be read is an error, never an empty one.
//
// THE RECORD IS READ ON BOTH SIDES OF THE LEASES, as [Engine.whereIs] does for one that neither
// names.
func (e *Engine) whereAll(ctx context.Context) (fleetWhere, error) {
	before, err := e.nodesAway(ctx)
	if err != nil {
		return fleetWhere{}, err
	}
	held, err := e.backends.Coord.ListLive(ctx, coord.ClassNode)
	if err != nil {
		return fleetWhere{}, fmt.Errorf("engine: list the live nodes: %w", err)
	}
	after, err := e.nodesAway(ctx)
	if err != nil {
		return fleetWhere{}, err
	}
	all := fleetWhere{nodes: map[string]whereabouts{}, away: after}
	for _, lease := range held {
		if node, ok := coord.NodeID(lease.Resource); ok {
			all.nodes[node] = whereabouts{held: &lease}
		}
	}
	now := e.FleetTime()
	for _, n := range slices.Concat(before.Others("", now), after.Others("", now)) {
		at := all.nodes[n.Node]
		at.away = &n
		all.nodes[n.Node] = at
	}
	return all, nil
}

// presenceOf is node's presence lease, nil where it holds none.
func (e *Engine) presenceOf(ctx context.Context, node string) (*coord.Lease, error) {
	lease, err := e.backends.Coord.Get(ctx, coord.NodeResource(node))
	if err != nil {
		return nil, fmt.Errorf("engine: read node %s's presence: %w", node, err)
	}
	return lease, nil
}

// nodeRoster is the fleet's roster as the sandbox's waiter and box meter ask it.
type nodeRoster struct{ e *Engine }

// Present reports whether node's engine runs, so that it drives the boxes it launched: one
// that drains or was drained takes no work and does. One that is down, starts or can't run
// its engine drives none, and is waited for as an absent one is.
func (r nodeRoster) Present(ctx context.Context, node string) (bool, error) {
	at, err := r.e.whereIs(ctx, node)
	_, runs := at.engine()
	return runs, err
}
