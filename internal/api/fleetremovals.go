package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
)

// A NODE REMOVED FOR GOOD, AND ONE HAD BACK, through whichever node takes the request ([engine.NodeRemovals]); `crewlet fleet
// remove` and `readmit` are clients.
//
//   - POST /fleet/remove/{node}?confirm={node} has the others given the copies that the node keeps, has it finish its work and go
//     down, and has the fleet's broker and the state logs count it no more. `now=true` waits for none of its work.
//     `without_roles=true` has it go although it alone has a role that the company needs, and `without_copies=true` one that is
//     down although it alone may have a copy of something. Each is added to a removal that is under way.
//     `dry_run=true` says what it comes to and removes nothing, so it asks for no `confirm`.
//   - POST /fleet/readmit/{node}?confirm={node} has it back, so that it may start again.
//
// Each answers 202 once the fleet has it to see to, which takes minutes, and GET /fleet's `removals` says how far each is.

// NodeRemovalControl removes nodes, has them back and says how far each removal is ([engine.NodeRemovals]). Every engine has one,
// so it is required like [FleetNodeControl].
type NodeRemovalControl interface {
	All(ctx context.Context) ([]engine.NodeRemovalView, error)
	Remove(ctx context.Context, ask engine.NodeRemovalAsk) (engine.NodeRemovalSaid, error)
	Readmit(ctx context.Context, node string, by iam.Actor) (engine.NodeRemovalView, error)
}

// removeNode and readmitNode are their routes, each by what precedes the node id in its path.
const (
	removePath  = "/fleet/remove/"
	readmitPath = "/fleet/readmit/"
	removeNode  = "POST " + removePath + "{node}"
	readmitNode = "POST " + readmitPath + "{node}"
)

// mountNodeRemovals registers them, through the mount [App.mountDeployment] hands it, which decides the grant.
func (a *App) mountNodeRemovals(mount func(string, authz.Effect, http.HandlerFunc)) {
	// WHAT THE NODE ALONE HOLDS GOES WITH IT, its agents' turns step by step at least, whether it comes back or not.
	mount(removeNode, authz.EffectDestroys, a.serveNodeRemoval)
	mount(readmitNode, authz.EffectRewrites, a.serveNodeReadmission)
}

func (a *App) serveNodeRemoval(w http.ResponseWriter, r *http.Request) {
	// THE CHECK BEFORE ANYTHING ELSE, as [settingsAskedOf] has it.
	check, ok := httpjson.Flag(w, r, authz.DryRunQuery, "dry_run=true says what removing the node comes to and removes nothing")
	if !ok {
		return
	}
	named := nodeConfirmed
	if check {
		named = nodeNamed
	}
	node, ok := named(w, r)
	if !ok {
		return
	}
	caller, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	asked := r.URL.Query()
	may := func(loss coord.RemovalLoss) bool { return asked.Get(string(loss)) == "true" }
	ask := engine.NodeRemovalAsk{Node: node, Now: asked.Get("now") == "true", WithoutRoles: may(coord.LosesRoles),
		WithoutCopies: may(coord.LosesCopies), Check: check, By: iam.ActorFor(caller)}
	// WithoutCancel: what became of a write that nobody waits for any more is told by the record alone.
	said, err := a.nodeRemovals.Remove(context.WithoutCancel(r.Context()), ask)
	refusal := RenderRemovalRefusal(node, err)
	order := types.NodeOrdered{Ordered: node, Action: types.NodeRemove, Now: ask.Now, WithoutRoles: ask.WithoutRoles,
		WithoutCopies: ask.WithoutCopies}
	if !check {
		a.auditNodeOrder(r, ask.By, order, err, refusal)
	}
	status := http.StatusAccepted
	if check {
		status = http.StatusOK
	}
	answerRemoval(w, r, ask.By, order, check, status, said, err, refusal)
}

func (a *App) serveNodeReadmission(w http.ResponseWriter, r *http.Request) {
	node, ok := nodeConfirmed(w, r)
	if !ok {
		return
	}
	caller, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	by := iam.ActorFor(caller)
	back, err := a.nodeRemovals.Readmit(context.WithoutCancel(r.Context()), node, by)
	refusal := RenderRemovalRefusal(node, err)
	order := types.NodeOrdered{Ordered: node, Action: types.NodeReadmit}
	a.auditNodeOrder(r, by, order, err, refusal)
	answerRemoval(w, r, by, order, false, http.StatusAccepted, back, err, refusal)
}

// answerRemoval answers r, by which by gave order, with said, or with refusal where err is why nothing came of it.
func answerRemoval(w http.ResponseWriter, r *http.Request, by iam.Actor, order types.NodeOrdered, check bool, status int, said any,
	err error, refusal FleetRefusal) {

	fields := []any{"by", by.Name, "operator", by.OperatorID, "node", order.Ordered, "op", order.Action, "now", order.Now,
		"without_roles", order.WithoutRoles, "without_copies", order.WithoutCopies, "check", check}
	if err != nil {
		log.WarnContext(r.Context(), "api_node_order_refused", append(fields, "code", refusal.Code, "error", err)...)
		refusal.Write(w)
		return
	}
	if !check {
		log.WarnContext(r.Context(), "api_node_ordered", fields...)
	}
	writeJSON(w, status, said)
}

// brokerUnled is [jetstream.ErrNoMetaLeader] for a person, and brokerLedAgain what helps. NO BACKUP CAN BE TAKEN IN THAT STATE, which asks
// the leader for the streams there are: it has to be one from before, and one server that is left holds more.
const (
	brokerUnled    = "none of the broker's servers that answered leads the others right now"
	brokerLedAgain = "start those of the broker's servers that are down: one leads the others again once more than half of them run. Then ask " +
		"again. If half of them or more are gone for good, the guide on running a fleet says how to go on with a " +
		"single one of the others, or from a backup"
)

// RenderRemovalRefusal renders err, for which node was neither removed nor had back. EXPORTED so that the command's tests are served
// what a node answers.
func RenderRemovalRefusal(node string, err error) FleetRefusal {
	var needed *engine.RemovalRefused
	switch {
	case err == nil:
		return FleetRefusal{}
	case errors.As(err, &needed):
		out := refusedFor(http.StatusConflict, httpjson.CodeNodeNeeded, strings.Join(needed.Whys, " "), "put that right first")
		if needed.Unless != "" {
			// THE LOSS IS NAMED BY THE PARAMETER THAT IT IS ASKED FOR BY, and each surface offers it in its own way.
			out.Fields["hint"] = "put that right first, or remove the node without it for good"
			out.Fields["unless"] = needed.Unless
		}
		return out
	case errors.Is(err, engine.ErrNodeUnknown):
		return refusedFor(http.StatusNotFound, httpjson.CodeNodeUnknown, "the fleet has no node called "+node+" and knows of none that it had",
			"name the node by the id GET /fleet lists it under")
	case errors.Is(err, engine.ErrNodeNotRemoved):
		return refusedFor(http.StatusNotFound, httpjson.CodeNodeNotRemoved, "nobody removed "+node,
			"start a node that is only stopped or down")
	case errors.Is(err, engine.ErrRemovalUnanswered):
		return refusedFor(http.StatusServiceUnavailable, httpjson.CodeUnavailable, "the store gave no answer to it, so it may have been "+
			"kept all the same", "read GET /fleet before you ask again")
	case errors.Is(err, engine.ErrRemovalMoved):
		return refusedFor(http.StatusServiceUnavailable, httpjson.CodeUnavailable, "how far the removal of "+node+" is changed each time "+
			"it was to be kept, so nothing was done", "ask again in a moment")
	case errors.Is(err, engine.ErrRemovalUnread):
		return refusedFor(http.StatusServiceUnavailable, httpjson.CodeUnavailable, "couldn't read whether "+node+" was removed, so nothing was "+
			"done: "+unreached(err), "ask again in a moment")
	case errors.Is(err, engine.ErrRemovalUnjudged) && errors.Is(err, jetstream.ErrNoMetaLeader):
		return refusedFor(http.StatusServiceUnavailable, httpjson.CodeNoLeader, "couldn't tell whether the others can do without "+node+
			", so nothing was done: "+brokerUnled, brokerLedAgain)
	case errors.Is(err, engine.ErrRemovalUnjudged):
		hint := "ask again in a moment"
		if errors.Is(err, engine.ErrStillVotes) {
			// THE REMOVAL'S OWN RECORD IS IN THAT STORE, which may have no leader for want of a member that is gone: its vote can go without.
			peer := raftpeer.IDOf(node)
			hint += ". If it stays so and " + node + " is gone for good, take it out of the broker first: `crewlet fleet broker remove -peer " +
				peer + " -confirm " + peer + " -force`"
		}
		return refusedFor(http.StatusServiceUnavailable, httpjson.CodeUnavailable, "couldn't tell whether the others can do without "+node+
			", so nothing was done: "+unreached(err), hint)
	}
	return refusedFor(http.StatusInternalServerError, httpjson.CodeNodeOrderFailed, err.Error(), "look at this node's log")
}
