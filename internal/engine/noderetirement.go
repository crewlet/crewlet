package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// RetireNode records an operator's assertion that node is gone for good: no
// process will run under its id again, so nothing waits for what its build
// reads ([coord.NodeRetirement]), nor for what its last one may still publish
// ([Engine.publishing]). NOTHING OF THE NODE'S IS TAKEN AWAY: asserted in error,
// all of it counts again as soon as the node is heard of.
//
// JUDGED BEFORE IT IS WRITTEN, as an eviction is: a node that runs or comes back
// ([Engine.runningNow]) is refused, this one included; a fleet nobody could
// read retires nothing. Its author is on the record and the log.
func (e *Engine) RetireNode(ctx context.Context, node string, by iam.Actor) (coord.NodeRetirement, error) {
	switch {
	case !config.ValidNodeID(node):
		return coord.NodeRetirement{}, refused("%q is no id a node could run under (`node.id`: a letter "+
			"or digit, then letters, digits, `.`, `_` or `-`, at most 64 characters), so nothing was "+
			"retired", node)
	case node == e.id:
		return coord.NodeRetirement{}, refused("%s is this node, which is running, so it was not retired",
			node)
	}
	switch now, err := e.runningNow(ctx); {
	case err != nil:
		return coord.NodeRetirement{}, stopped(err, "couldn't read which nodes are running, so %s "+
			"was not retired: ask again in a moment", node)
	case now.away(node) != nil:
		return coord.NodeRetirement{}, refused("%s %s, and a node that is only away still runs or "+
			"comes back, so it was not retired. Retire a node once it has stopped for good", node,
			awayAs(*now.away(node)))
	case now.heardOnly(node):
		return coord.NodeRetirement{}, refused("%s was not retired: it holds no presence, but the fleet's "+
			"broker still hears its broker as a member, so it may be starting. A member that died without "+
			"stopping is marked offline within %d minutes: ask again then, or read `crewlet fleet broker "+
			"list`", node, int(brokerOfflineWithin.Minutes()))
	case now.seen(node):
		return coord.NodeRetirement{}, refused("%s is running (it holds a live presence lease), so it was "+
			"not retired. Retire a node once it has stopped for good", node)
	}
	r := coord.NodeRetirement{NodeID: node, By: by.Name, ByKind: by.Kind, OperatorID: by.OperatorID,
		At: time.Now().UTC()}
	if err := e.backends.Fleet.RetireNode(ctx, r); err != nil {
		return coord.NodeRetirement{}, err
	}
	log.WarnContext(ctx, "node_retired", "node", node, "by", by.Name, "operator", by.OperatorID,
		"detail", "an operator asserted no process will run under this node id again; nothing waits "+
			"for it until one does")
	return r, nil
}

// runningFleet is who runs, read afresh: where each node is, and whose broker the
// metadata group hears, by raft peer id.
type runningFleet struct {
	// self is the node that read it, which runs whether or not its presence
	// has landed.
	self   string
	where  fleetWhere
	voters map[string]bool
}

// runningNow reads it. What a retirement asserts is false of each node that runs.
func (e *Engine) runningNow(ctx context.Context) (runningFleet, error) {
	now := runningFleet{self: e.id, voters: map[string]bool{}}
	var err error
	if now.where, err = e.whereAll(ctx); err != nil {
		return now, err
	}
	return now, e.brokerVoters(ctx, &now)
}

// brokerOfflineWithin is how long the fleet's broker may go on hearing a member
// whose process died without stopping: nats-server marks a server offline on
// its shutdown event, and one that sent none only once its orphan sweep finds
// it silent 150 s, a sweep that runs every 90 s (server/events.go orphMax and
// chkOrph, five and three of its 30 s heartbeats), so at most four minutes.
const brokerOfflineWithin = 4 * time.Minute

// away is id's entry among the nodes away where that has the last word on it, and nil
// where none does. This node knows of itself that it runs.
func (f runningFleet) away(id string) *coord.NodeAway {
	if id == f.self {
		return nil
	}
	return f.where.nodes[id].entry()
}

// seen reports whether id is live or away: one that runs, or comes back.
func (f runningFleet) seen(id string) bool {
	_, on := f.where.nodes[id]
	return on || id == f.self
}

// heardOnly reports whether id is running only because the fleet's broker
// hears it: neither live nor away, its voter not offline.
func (f runningFleet) heardOnly(id string) bool {
	return !f.seen(id) && f.voters[raftpeer.IDOf(id)]
}

// brokerVoters reads into now every voter of the fleet's metadata group that is
// not offline: a node's embedded broker joins it as the node boots, before the
// node claims presence. Read in process on a member, else from a member that
// reports it ([FleetBroker.readGroup]); a lone member has no peers to read.
//
// UNREAD IS AN ERROR, never "nobody runs": a judgement that missed a member
// would retire a node that runs. A node with no embedded broker (one on an
// external stream) has none of the fleet's processes to read.
func (e *Engine) brokerVoters(ctx context.Context, now *runningFleet) error {
	if e.backends.broker == nil || e.profile.Broker == placement.BrokerClient {
		return nil
	}
	group, _, why, solo := (&FleetBroker{e: e}).readGroup(ctx, e.presentNodes(now.where))
	switch {
	case solo:
		return nil
	case group == nil:
		return fmt.Errorf("engine: read which nodes' brokers are members of the fleet's: %s", why)
	}
	for _, peer := range group.Peers {
		if !peer.Offline {
			now.voters[peer.Peer] = true
		}
	}
	return nil
}
