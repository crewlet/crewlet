package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	apiOperator "github.com/crewlet/crewlet/internal/api/operator"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/nodelog"
	"github.com/crewlet/crewlet/internal/selfprofile"
	"github.com/crewlet/crewlet/internal/settingsfile"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// A NODE TOLD WHAT TO DO WITH ITSELF, through whichever node takes the request
// ([engine.FleetNodes]); `crewlet fleet restart`, `drain`, `stop` and `start` are clients.
// After POST /fleet/{op}/{node}?confirm={node} the node
//
//   - restart: finishes its work, goes down and is started again, in `mode=` that once;
//   - drain: finishes its work, takes no more and goes on serving, until it is restarted;
//   - stop: finishes its work, goes down and stays so, until somebody has it started;
//   - start: starts its next engine now, in `mode=` as well, and none beside one that runs.
//
// `now=true` has it not wait for its work, and `force=true` has it go although another node is away,
// the fleet needs it or it wouldn't start again. Each answers 202 with what the node says of itself
// as soon as it has judged the order; GET /fleet's `away` says how far it is.

// FleetNodeControl tells the fleet's nodes what to do, and says which take no work, what each one's settings
// file holds and what it logged — see [engine.FleetNodes]. Every engine has one, so it is required like the
// broker's seam.
type FleetNodeControl interface {
	Order(ctx context.Context, node string, order engine.NodeOrder) (engine.AwayNode, error)
	Away(ctx context.Context) ([]engine.AwayNode, error)
	// Settings is what node says of its own settings file, Change has it change that and restart with it, and
	// KeepSettings has it keep the change that it is at work with.
	Settings(ctx context.Context, node string) (engine.NodeSettings, error)
	Change(ctx context.Context, node string, c engine.SettingsChange) (engine.SettingsChanged, error)
	KeepSettings(ctx context.Context, node string, keep engine.SettingsKeep) (*settingsfile.Change, error)
	// Log is what node logged, by the copy it keeps itself.
	Log(ctx context.Context, node string, q nodelog.Query) (nodelog.Answer, error)
	Programs(ctx context.Context, node string) (machine.Programs, error)
	Profile(ctx context.Context, node string) (selfprofile.Profile, error)
}

// mountFleetNodes registers the orders, and the settings of a node and of the whole fleet, through the mount
// [App.mountDeployment] hands it, which decides the grant. ONE POST A VERB: a drain is taken back by
// a restart, a stop by a start, and a restart by the start that follows it.
func (a *App) mountFleetNodes(mount func(string, authz.Effect, http.HandlerFunc)) {
	mount("GET "+settingsPath, "", a.serveSettingsThereAre)
	mount("PATCH "+settingsPath, "", a.changeFleetSettings)
	mount("GET "+nodeSettingsPath, "", a.serveNodeSettings)
	mount("PATCH "+nodeSettingsPath, "", a.changeNodeSettings)
	mount("POST "+nodeSettingsPath+"/keep", authz.EffectRewrites, a.keepNodeSettings)
	for _, op := range engine.NodeOps {
		mount("POST "+fleetNodePath(op)+"{node}", authz.EffectRewrites,
			func(w http.ResponseWriter, r *http.Request) { a.serveNodeOrder(w, r, op) })
	}
}

// fleetNodePath is what precedes the node id in the route of op.
func fleetNodePath(op engine.NodeOp) string { return "/fleet/" + string(op) + "/" }

// ordersANode reports whether path is one of the orders', of a node's settings, a change of
// which restarts it as an order does, or of a removal, which many a drain is for and which
// starts nothing here: the drain gate serves them. The whole fleet's settings any other node
// changes as well.
func ordersANode(path string) bool {
	return strings.HasPrefix(path, settingsPath+"/") || strings.HasPrefix(path, removePath) || strings.HasPrefix(path, readmitPath) ||
		slices.ContainsFunc(engine.NodeOps, func(op engine.NodeOp) bool {
			return strings.HasPrefix(path, fleetNodePath(op))
		})
}

// serveNodeOrder answers each of their routes.
func (a *App) serveNodeOrder(w http.ResponseWriter, r *http.Request, op engine.NodeOp) {
	node, order, ok := nodeOrdered(w, r, op)
	if !ok {
		return
	}
	caller, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	order.By = iam.ActorFor(caller)
	// WithoutCancel: an order half given is one nobody was told of, and it is bounded
	// ([engine.NodeOrderWait]).
	says, err := a.fleetNodes.Order(context.WithoutCancel(r.Context()), node, order)
	refusal, _ := RenderNodeRefusal(node, err)
	a.auditNodeOrder(r, order.By, types.NodeOrdered{Ordered: node, Action: string(order.Op), Mode: string(order.Mode),
		Now: order.Now, Force: order.Force}, err, refusal)
	answerNodeOrder(w, r, node, order, says, err)
}

// nodeOrdered is what r orders of which node, less who asks. False is a request that orders
// nothing, and is answered.
func nodeOrdered(w http.ResponseWriter, r *http.Request, op engine.NodeOp) (string, engine.NodeOrder, bool) {
	node, ok := nodeConfirmed(w, r)
	if !ok {
		return "", engine.NodeOrder{}, false
	}
	asked := r.URL.Query()
	return node, engine.NodeOrder{Op: op, Mode: statelog.MaintenanceMode(asked.Get("mode")),
		Now: asked.Get("now") == "true", Force: asked.Get("force") == "true"}, true
}

// nodeNamed is the node that r's path names. False is one that names none, and is answered.
func nodeNamed(w http.ResponseWriter, r *http.Request) (string, bool) {
	node := r.PathValue("node")
	if !config.ValidNodeID(node) {
		httpjson.FailWithFields(w, http.StatusBadRequest, httpjson.CodeNodeOrderInvalid, httpjson.Detail{
			"detail": node + " is not a node id",
			"hint":   "name the node by the id GET /fleet lists it under"})
		return "", false
	}
	return node, true
}

// nodeConfirmed is the node that r names, twice. False is a request that names none so, and is
// answered.
func nodeConfirmed(w http.ResponseWriter, r *http.Request) (string, bool) {
	node, ok := nodeNamed(w, r)
	if !ok {
		return "", false
	}
	if r.URL.Query().Get("confirm") != node {
		httpjson.FailWithFields(w, http.StatusBadRequest, httpjson.CodeConfirmRequired, httpjson.Detail{
			"detail": "the node id was not repeated, so nothing says that this is the node you mean",
			"hint":   "repeat the node id in ?confirm="})
		return "", false
	}
	return node, true
}

// answerNodeOrder answers r with what came of order: what node says of itself, or err.
func answerNodeOrder(w http.ResponseWriter, r *http.Request, node string, order engine.NodeOrder,
	says engine.AwayNode, err error) {

	refusal, known := RenderNodeRefusal(node, err)
	switch {
	case err == nil:
		log.WarnContext(r.Context(), "api_node_ordered", "by", order.By.Name, "operator", order.By.OperatorID,
			"node", node, "op", order.Op, "mode", order.Mode, "now", order.Now, "force", order.Force)
		writeJSON(w, http.StatusAccepted, says)
		return
	case !known:
		refusal = FleetRefusal{Status: http.StatusInternalServerError, Code: httpjson.CodeNodeOrderFailed,
			Fields: httpjson.Detail{"detail": err.Error(), "hint": "look at how the node is before asking again"}}
	}
	log.WarnContext(r.Context(), "api_node_order_refused", "by", order.By.Name, "operator", order.By.OperatorID,
		"node", node, "op", order.Op, "mode", order.Mode, "now", order.Now, "force", order.Force,
		"code", refusal.Code, "error", err)
	refusal.Write(w)
}

// auditNodeOrder publishes record, the runtime audit's of what by told a node to do, by what
// came of it: a node that gave no answer may be doing it.
func (a *App) auditNodeOrder(r *http.Request, by iam.Actor, record types.NodeOrdered, err error, refusal FleetRefusal) {
	record.ActorName, record.ActorKind, record.OperatorID = by.Name, string(by.Kind), by.OperatorID
	record.Remote = a.guard.Client(r)
	switch {
	case err == nil:
		record.Outcome = types.AuditApplied
	case errors.Is(err, engine.ErrNodeUnanswered), errors.Is(err, engine.ErrRemovalUnanswered):
		record.Outcome = types.AuditUnknown
	case refusal.Code != "" && refusal.Status != http.StatusInternalServerError: // Which is a failure, however it is worded.
		record.Outcome, record.Refusal = types.AuditRefused, string(refusal.Code)
	default:
		record.Outcome = types.AuditFailed
	}
	apiOperator.Audit(r.Context(), a.audit, types.NewNodeOrdered(record))
}

// beforeThat names the nodes that somebody has to start or restart before waiting for the copies of
// another is any use.
func beforeThat(needs *engine.BrokerNeedsNode) string {
	var first []words.Said
	if len(needs.Off) > 0 {
		first = append(first, words.Said("start "+words.And(needs.Off)))
	}
	if again := slices.Concat(needs.Stopped, needs.Unlisted, needs.Aside); len(again) > 0 {
		first = append(first, words.Said("restart "+words.And(again)))
	}
	if len(first) == 0 {
		return ""
	}
	return words.And(first) + " first, then "
}

// RenderNodeRefusal renders err if it is one of the refusals of an order for node, reporting false for
// anything else, which the route answers `500 node_order_failed`.
//
// EACH HAS ITS OWN CODE because each asks something else of the person: a name to put
// right, a node to wait for, one to force past, or an answer to read before asking
// again. The two 503s wait an election ([statelog.ElectionRetryHint]): what couldn't be
// read or reached is the broker's, or behind it, and a person is told that rather than the
// chain of errors it came as ([builtin.ConditionSentence]), which the log has.
func RenderNodeRefusal(node string, err error) (FleetRefusal, bool) {
	return renderNodeRefusal(node, err, false)
}

// renderNodeRefusal is [RenderNodeRefusal], or where changes the same of a change of node's settings, which
// restarts it.
func renderNodeRefusal(node string, err error, changes bool) (FleetRefusal, bool) {
	refuse := func(status int, code httpjson.Code, detail, hint string) (FleetRefusal, bool) {
		return refusedFor(status, code, detail, hint), true
	}
	// WHAT FORCING GETS PAST says so in `actions`, as a gate's refusal does
	// ([statelog.GateAction]): each surface offers it in its own way. The hint names the node that is
	// forced, which may not be the one to see to. NEVER WHERE OTHER COPIES ARE KNOWN TO LACK WHAT THE NODE'S
	// OWN HOLD ([engine.HoldsMore.Sure]), nor where that may turn out in a minute ([engine.HoldsMore.Early]), though it is
	// taken. Where a restart starts such copies again, `actions` leaves it out and the hint names it, behind the copying.
	more, unsure := errors.AsType[*engine.HoldsMore](err)
	hintFor := func(last *engine.LastCopies) string {
		if changes {
			return last.HintForChange()
		}
		return last.Hint()
	}
	forceable := func(status int, code httpjson.Code, detail, first, force string) (FleetRefusal, bool) {
		switch {
		case unsure && more.Last != nil && !more.Early():
			return refuse(status, code, detail, first+". If that doesn't help, "+more.Way(hintFor(more.Last))+": "+more.Last.Risk())
		case more.Sure():
			return refuse(status, code, detail, first+", and don't force "+node+": copies on "+words.And(more.Lacking)+
				" lack messages that its own hold")
		case more.Early():
			return refuse(status, code, detail, first+", and don't force "+node+" yet: the copies on "+
				words.And(more.FirstStart)+" may turn out within a minute or two to lack messages that its own hold")
		case unsure:
			force += ", " + engine.MayLose
		}
		out, known := refuse(status, code, detail, first+", or force "+node+" "+force)
		out.Fields["actions"] = []statelog.GateAction{statelog.GateWait, statelog.GateForce}
		return out, known
	}
	const allTheSame, doWithout = "to go all the same", "to go, and do without it until it is started"
	var away *engine.OthersAway
	var needs *engine.BrokerNeedsNode
	var roles *engine.RolesNeedNode
	var fails *engine.WouldNotStart
	var unwritten *engine.ListUnwritten
	var last *engine.LastCopies
	var removed *engine.NodeRemoved
	switch {
	case err == nil:
		return FleetRefusal{}, false
	case errors.As(err, &removed):
		return refuse(http.StatusConflict, httpjson.CodeNodeRemoved, removed.Why(), "have it back first, if the fleet is to count it again")
	case errors.As(err, &last) && changes:
		return refuse(http.StatusConflict, httpjson.CodeNodeLastCopies, "nothing was changed: "+last.Why()+". "+last.Restarts("This change restarts the node, which"),
			more.Way(hintFor(last)))
	case errors.As(err, &last):
		return refuse(http.StatusConflict, httpjson.CodeNodeLastCopies, last.Why()+". "+last.Restarts("A restart"), more.Way(hintFor(last)))
	case errors.As(err, &unwritten) && unwritten.Last != nil && more.Early():
		return refuse(http.StatusConflict, httpjson.CodeNodeNeeded, unwritten.Why(), more.Way(""))
	case errors.As(err, &unwritten) && unwritten.Last != nil && more.Sure():
		return refuse(http.StatusConflict, httpjson.CodeNodeNeeded, unwritten.Why(), more.Way(unwritten.Last.Hint())+", and then stop it")
	case errors.As(err, &unwritten) && unwritten.Last != nil:
		return forceable(http.StatusConflict, httpjson.CodeNodeNeeded, unwritten.Why(), unwritten.Last.Hint()+", and then stop it", doWithout)
	case errors.As(err, &unwritten):
		return forceable(http.StatusConflict, httpjson.CodeNodeNeeded, unwritten.Why(),
			"restart it first, then stop it", doWithout)
	case errors.As(err, &away):
		return forceable(http.StatusConflict, httpjson.CodeNodesAway, away.Why(), endsAway(away.Nodes), allTheSame)
	case errors.As(err, &needs) && len(needs.Short) > 0:
		const filled = "wait until no copy lacks any: one is filled by itself, or by restarting its node where that one's " +
			"stream_copy_short alarm says so"
		if unsure && more.Likely {
			return forceable(http.StatusConflict, httpjson.CodeNodeNeeded, needs.Why(), filled, allTheSame)
		}
		return refuse(http.StatusConflict, httpjson.CodeNodeNeeded, needs.Why(), filled)
	case errors.As(err, &needs) && len(needs.Settling) > 0:
		first := beforeThat(needs) + "wait until that can be told"
		if keep := needs.KeepStarting(); len(keep) > 0 {
			first += ", look at why " + words.And(keep) + " didn't stay up"
		}
		return forceable(http.StatusConflict, httpjson.CodeNodeNeeded, needs.Why(), first, allTheSame)
	case errors.As(err, &needs) && needs.TooFew(): // for a stop, which waiting brings no nearer
		return forceable(http.StatusConflict, httpjson.CodeNodeNeeded, needs.Why(),
			"have the broker keep three copies on three members", doWithout)
	case errors.As(err, &needs) && len(needs.Off)+len(needs.Stopped)+len(needs.Unlisted) > 0:
		return forceable(http.StatusConflict, httpjson.CodeNodeNeeded, needs.Why(), "do that first", allTheSame)
	case errors.As(err, &needs) && len(needs.Aside) > 0:
		return forceable(http.StatusConflict, httpjson.CodeNodeNeeded, needs.Why(), "restart "+words.And(needs.Aside)+" first", allTheSame)
	case errors.As(err, &needs):
		return forceable(http.StatusConflict, httpjson.CodeNodeNeeded, needs.Why(), "wait for it", allTheSame)
	case errors.As(err, &roles) && changes:
		return forceable(http.StatusConflict, httpjson.CodeNodeNeeded, roles.Why(),
			"have another node do that first", "to change all the same, and come back without that")
	case errors.As(err, &roles):
		return forceable(http.StatusConflict, httpjson.CodeNodeNeeded, roles.Why(),
			"have another node do that first", doWithout)
	case errors.As(err, &fails):
		return forceable(http.StatusConflict, httpjson.CodeNodeWouldNotStart, fails.Why(),
			"put that right and ask again", allTheSame)
	case errors.Is(err, engine.ErrInvalidNodeOrder):
		return refuse(http.StatusBadRequest, httpjson.CodeNodeOrderInvalid, err.Error(),
			"a restart and a start take a mode the node runs in, a drain and a stop take none, and a "+
				"start is neither hurried nor forced")
	case errors.Is(err, engine.ErrNodeNotRunning):
		return refuse(http.StatusNotFound, httpjson.CodeNodeNotRunning, err.Error(),
			"name a node that runs, or ask again once this one is back")
	case errors.Is(err, engine.ErrNodeStarting):
		return refuse(http.StatusConflict, httpjson.CodeNodeStarting, err.Error(),
			"ask again once it has started, or once this start has failed")
	case errors.Is(err, engine.ErrNodeRestarting):
		return refuse(http.StatusConflict, httpjson.CodeNodeRestarting, err.Error(), "ask again once it is back")
	case errors.Is(err, engine.ErrNodeRunning):
		return refuse(http.StatusConflict, httpjson.CodeNodeRunning, err.Error(),
			"restart the node if its engine is to start again all the same")
	case errors.Is(err, engine.ErrNodeDrained):
		return refuse(http.StatusConflict, httpjson.CodeNodeDrained, err.Error(),
			"restart the node to have it take work again")
	case errors.Is(err, engine.ErrNodeStopping):
		return refuse(http.StatusConflict, httpjson.CodeNodeStopping, err.Error(),
			"start it once it has stopped, or, where what runs the node is stopping it, there")
	case errors.Is(err, engine.ErrNodeStopped):
		return refuse(http.StatusConflict, httpjson.CodeNodeStopped, err.Error(),
			"start the node to have it take work again")
	case errors.Is(err, engine.ErrNodeKeptRunning):
		return refuse(http.StatusConflict, httpjson.CodeNodeKeptRunning, err.Error(),
			"stop it there: its service, or on Kubernetes the pod's own controller")
	case errors.Is(err, engine.ErrNodeRestarted):
		return refuse(http.StatusConflict, httpjson.CodeNodeRestarted, err.Error(),
			"look at how it is now, and ask again if you still want it")
	case errors.Is(err, engine.ErrNodeUndecided):
		return forceable(http.StatusServiceUnavailable, httpjson.CodeNodeUndecided, unreached(err),
			"ask again", "to go without knowing")
	case errors.Is(err, engine.ErrNodeNotAsked):
		return refuse(http.StatusServiceUnavailable, httpjson.CodeNodeNotAsked, unreached(err),
			"ask again, or ask the node itself at its own address")
	case errors.Is(err, engine.ErrNodeUnanswered):
		return refuse(http.StatusGatewayTimeout, httpjson.CodeNodeUnanswered, err.Error(),
			"look at how it is before asking again: it may be doing it")
	}
	return FleetRefusal{}, false
}

// unreached is what a person is told of err, by which something couldn't be read or reached.
func unreached(err error) string {
	if said, passes := builtin.ConditionSentence(err); passes {
		return said
	}
	return err.Error()
}

// endsAway is what has nodes, which are away, be back. Nobody waits for one that was drained, which stays
// so until it is restarted, nor for what an engine fails at to be put right.
func endsAway(nodes []coord.NodeAway) string {
	i := slices.IndexFunc(nodes, func(n coord.NodeAway) bool { return n.Reason == coord.AwayDrain || n.State == coord.AwayFailed })
	switch {
	case i < 0 && len(nodes) == 1:
		return "wait for it"
	case i < 0:
		return "wait for them"
	case nodes[i].State == coord.AwayFailed:
		return "put right what " + nodes[i].Node + "'s engine fails at"
	}
	return "restart " + nodes[i].Node + " first"
}
