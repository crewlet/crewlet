package engine

import (
	"context"
	"fmt"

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

// engine is the process that runs the node's engine, taking work or not, and false where
// none does.
func (w whereabouts) engine() (process string, runs bool) {
	switch {
	case w.held != nil:
		return w.held.Owner, true
	case w.away != nil && w.away.Runs():
		return w.away.Boot, true
	}
	return "", false
}

// whereIs reads both for node. One that can't be read is an error, never a node that is gone.
//
// THE LEASE IS READ AGAIN where neither has said anything: a node comes off the record once
// it holds its lease, so one that came back between the two reads is on neither.
func (e *Engine) whereIs(ctx context.Context, node string) (whereabouts, error) {
	held, err := e.presenceOf(ctx, node)
	if err != nil || held != nil || e.backends.Fleet == nil {
		return whereabouts{held: held}, err
	}
	away, err := e.nodesAway(ctx)
	if err != nil {
		return whereabouts{}, err
	}
	if n, on := away.Of(node); on && n.Standing(e.FleetTime()) {
		return whereabouts{away: &n}, nil
	}
	held, err = e.presenceOf(ctx, node)
	return whereabouts{held: held}, err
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
