package engine

import (
	"context"

	"github.com/crewlet/crewlet/internal/nodelog"
)

// WHAT A NODE LOGGED, by the copy it keeps itself (internal/nodelog), asked of any node for any other as
// its settings are. A node whose engine is down says it too: what the engine logged before it ended is
// what whoever puts it right looks for.

// nodeSaysLog asks a node what it logged. It is no order ([NodeOps]): the node does nothing.
const nodeSaysLog NodeOp = "log"

// Log is what node logged, as q asks for it.
func (f *FleetNodes) Log(ctx context.Context, node string, q nodelog.Query) (nodelog.Answer, error) {
	if err := q.Check(); err != nil {
		return nodelog.Answer{}, err
	}
	if node == f.e.id {
		read, cancel := context.WithTimeout(ctx, nodeJudgeWait)
		defer cancel()
		return f.e.nodeLog.Read(read, q)
	}
	reply, err := f.passOn(ctx, node, nodeRequest{Op: nodeSaysLog, Log: &q})
	switch {
	case err != nil:
		return nodelog.Answer{}, err
	case reply.Code != "" || reply.Log == nil:
		return nodelog.Answer{}, reply.refusal()
	}
	return *reply.Log, nil
}

// Log is what the node logged, its engine's lines from before it was down among them.
func (n *DownNode) Log(ctx context.Context, q nodelog.Query) (nodelog.Answer, error) {
	return n.nodeLog.Read(ctx, q)
}
