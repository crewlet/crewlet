package engine

import (
	"context"
	"errors"

	"golang.org/x/sync/singleflight"

	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/nodelog"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/selfprofile"
)

// WHAT GOES ON INSIDE A NODE is asked of any node for any other (ADR-3876), as its settings are, and the node answers for
// itself: what it logged, by the copy it keeps (internal/nodelog), what runs on its machine (internal/machine), and what
// its engine is busy with (internal/selfprofile). A node whose engine is down says the first two as well: what the engine
// logged before it ended, and what fills the machine that it can't start on, is what whoever puts it right looks for.

const (
	// nodeSaysLog asks a node what it logged, nodeSaysPrograms what runs on its machine, and nodeSaysProfile what its
	// engine is busy with. None is an order ([NodeOps]): the node does nothing.
	nodeSaysLog      NodeOp = "log"
	nodeSaysPrograms NodeOp = "programs"
	nodeSaysProfile  NodeOp = "profile"
	// nodeSaysFleetGrowth asks what a node is to a company that grows onto it (fleetgrow.go).
	nodeSaysFleetGrowth NodeOp = "growth"
)

// ErrNoEngine is a node that is asked what its engine is busy with while that is down.
var ErrNoEngine = errors.New("engine: the node's engine isn't running")

// nodeLooks is how a process of a node answers them. profile and growth are nil for one that runs no engine.
type nodeLooks struct {
	log      func(ctx context.Context, q nodelog.Query) (nodelog.Answer, error)
	programs func(ctx context.Context) (machine.Programs, error)
	profile  func(ctx context.Context) (selfprofile.Profile, error)
	growth   func(ctx context.Context, asked growAsked) (growSays, error)
}

// looks is how this node's engine does.
func (e *Engine) looks() nodeLooks {
	return nodeLooks{log: e.nodeLog.Read, programs: e.ownPrograms, profile: e.ownProfile, growth: e.ownFleetGrowth}
}

// answer is the answer to req, false where it is no such question.
func (l nodeLooks) answer(ctx context.Context, req nodeRequest) (reply nodeReply, asked bool, err error) {
	switch req.Op {
	case nodeSaysLog:
		var q nodelog.Query
		if req.Log != nil {
			q = *req.Log
		}
		says, err := l.log(ctx, q)
		return nodeReply{Log: &says}, true, err
	case nodeSaysPrograms:
		says, err := l.programs(ctx)
		return nodeReply{Programs: &says}, true, err
	case nodeSaysProfile:
		if l.profile == nil {
			return nodeReply{}, true, ErrNoEngine
		}
		says, err := l.profile(ctx)
		return nodeReply{Profile: &says}, true, err
	case nodeSaysFleetGrowth:
		if l.growth == nil {
			return nodeReply{}, true, ErrNoEngine
		}
		var asked growAsked
		if req.Growth != nil {
			asked = *req.Growth
		}
		says, err := l.growth(ctx, asked)
		return nodeReply{Growth: &says}, true, err
	}
	return nodeReply{}, false, nil
}

// Log is what node logged, as q asks for it.
func (f *FleetNodes) Log(ctx context.Context, node string, q nodelog.Query) (nodelog.Answer, error) {
	if err := q.Check(); err != nil {
		return nodelog.Answer{}, err
	}
	return lookInto(ctx, f, node, nodeRequest{Op: nodeSaysLog, Log: &q}, func(r nodeReply) *nodelog.Answer { return r.Log })
}

// Programs is what runs on node's machine, watched for a moment.
func (f *FleetNodes) Programs(ctx context.Context, node string) (machine.Programs, error) {
	return lookInto(ctx, f, node, nodeRequest{Op: nodeSaysPrograms}, func(r nodeReply) *machine.Programs { return r.Programs })
}

// Profile is what node's engine is busy with, watched for a moment.
func (f *FleetNodes) Profile(ctx context.Context, node string) (selfprofile.Profile, error) {
	return lookInto(ctx, f, node, nodeRequest{Op: nodeSaysProfile}, func(r nodeReply) *selfprofile.Profile { return r.Profile })
}

// lookInto is what node says to what, one of [nodeLooks]: this node's own is answered as another's is, in the same time.
func lookInto[A any](ctx context.Context, f *FleetNodes, node string, what nodeRequest, says func(nodeReply) *A) (A, error) {
	return saidBy(ctx, f, node, what, says, func(ctx context.Context) (A, error) {
		ctx, cancel := context.WithTimeout(ctx, nodeJudgeWait)
		defer cancel()
		reply, _, err := f.e.looks().answer(ctx, what)
		if err != nil {
			var none A
			return none, err
		}
		return *says(reply), nil
	})
}

// saidBy is what node says to the question what, which says finds in its reply, and own answers for this node itself.
func saidBy[A any](ctx context.Context, f *FleetNodes, node string, what nodeRequest, says func(nodeReply) *A,
	own func(context.Context) (A, error)) (A, error) {

	if node == f.e.id {
		return own(ctx)
	}
	var none A
	reply, err := f.passOn(ctx, node, what)
	switch {
	case err != nil:
		return none, err
	case reply.Code != "" || says(reply) == nil:
		return none, reply.refusal()
	}
	return *says(reply), nil
}

// ownPrograms is what runs on this node's machine.
func (e *Engine) ownPrograms(ctx context.Context) (machine.Programs, error) {
	return e.runningHere.get(ctx, func(ctx context.Context) (machine.Programs, error) {
		return machine.ReadPrograms(ctx, sandbox.BoxMarkVar, e.machineUses)
	})
}

// ownProfile is what this engine is busy with.
func (e *Engine) ownProfile(ctx context.Context) (selfprofile.Profile, error) {
	return e.profiling.get(ctx, selfprofile.Take)
}

// Log is what the node logged, its engine's lines from before it was down among them.
func (n *DownNode) Log(ctx context.Context, q nodelog.Query) (nodelog.Answer, error) {
	return n.nodeLog.Read(ctx, q)
}

// Programs is what runs on the node's machine. What stands in for its engine knows of no box, but by what the processes
// of a direct one were started with.
func (n *DownNode) Programs(ctx context.Context) (machine.Programs, error) {
	return n.programs.get(ctx, func(ctx context.Context) (machine.Programs, error) {
		return machine.ReadPrograms(ctx, sandbox.BoxMarkVar, nil)
	})
}

// shared is an answer that takes a while to make, and that everybody who asks for it meanwhile gets: a question that a
// page and a model both ask costs a machine in trouble once. The zero value has none yet.
type shared[A any] struct{ asked singleflight.Group }

// get is what do makes, or already makes for somebody else. IT GOES ON where whoever asked first has gone away, since
// others may wait for it, for as long as a node has for its answer at most.
func (s *shared[A]) get(ctx context.Context, do func(context.Context) (A, error)) (A, error) {
	var none A
	made := s.asked.DoChan("", func() (any, error) {
		bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), nodeJudgeWait)
		defer cancel()
		return do(bounded)
	})
	select {
	case <-ctx.Done():
		return none, ctx.Err()
	case got := <-made:
		if got.Err != nil {
			return none, got.Err
		}
		return got.Val.(A), nil //nolint:forcetypeassert // What do makes.
	}
}
