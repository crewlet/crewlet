package api

import (
	"bytes"
	"context"
	"errors"
	"net/http"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	apiOperator "github.com/crewlet/crewlet/internal/api/operator"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/nodejoin"
)

// A SERVER JOINS THE FLEET WITH A CODE, through whichever node takes each request ([engine.NodeJoins]).
//
//   - POST /fleet/joins makes one for one machine. The answer holds it, and nothing shows it again.
//   - POST /fleet/joins/{id}/approve has the machine that asked with it join as the node that the body names.
//   - DELETE /fleet/joins/{id} ends the join wherever it stands.
//   - POST /fleet/join/{id} is the machine's, which signs it with the code and asks again until it is told what became of it.
//
// GET /fleet's `joins` says how far each is.

// NodeJoinControl is how servers join the fleet ([engine.NodeJoins]). Every engine has one, so it is required like [NodeRemovalControl].
type NodeJoinControl interface {
	All(ctx context.Context) ([]engine.NodeJoinView, error)
	Start(ctx context.Context, by iam.Actor) (engine.NodeJoinStarted, error)
	Approve(ctx context.Context, id, node string, by iam.Actor) (engine.NodeJoinView, error)
	End(ctx context.Context, id string, by iam.Actor) (engine.NodeJoinView, error)
	Hear(ctx context.Context, ask engine.NodeJoinAsk) (engine.NodeJoinReply, error)
}

// The routes of whoever lets servers in.
const (
	joinsPath   = "/fleet/joins"
	startJoin   = "POST " + joinsPath
	approveJoin = "POST " + joinsPath + "/{id}/approve"
	endJoin     = "DELETE " + joinsPath + "/{id}"
)

// maxJoinApprovalBytes is the most that is read of an approval, which names one node.
const maxJoinApprovalBytes = 4 << 10

// mountNodeJoins registers them, through the mount [App.mountDeployment] hands it, which decides the grant.
func (a *App) mountNodeJoins(mount func(string, authz.Effect, http.HandlerFunc)) {
	mount(startJoin, authz.EffectCreates, a.serveJoinStart)
	mount(approveJoin, authz.EffectCreates, a.serveJoinApproval)
	mount(endJoin, "", a.serveJoinEnd)
}

func (a *App) serveJoinStart(w http.ResponseWriter, r *http.Request) {
	caller, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	by := iam.ActorFor(caller)
	made, err := a.nodeJoins.Start(r.Context(), by)
	a.answerJoin(w, r, by, types.NodeJoinActed{Action: types.NodeJoinMake, Join: made.Join.ID}, http.StatusCreated, made, err)
}

func (a *App) serveJoinApproval(w http.ResponseWriter, r *http.Request) {
	caller, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	raw, err := httpjson.ReadBody(w, r, maxJoinApprovalBytes)
	if err != nil {
		httpjson.Refuse(w, err)
		return
	}
	var as struct {
		Node string `json:"node"`
	}
	if err := httpjson.DecodeStrict(raw, &as); err != nil {
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalidBody, map[string]string{"detail": "the body is {\"node\": \"the id " +
			"that the server is to have\"}: " + err.Error()})
		return
	}
	by, id := iam.ActorFor(caller), r.PathValue("id")
	is, err := a.nodeJoins.Approve(r.Context(), id, as.Node, by)
	record := types.NodeJoinActed{Action: types.NodeJoinApprove, Join: nameOfJoin(id), Node: as.Node, Machine: machineOf(is)}
	if errors.Is(err, engine.ErrJoinNodeID) {
		record.Node = "" // It may be anything that somebody pasted.
	}
	a.answerJoin(w, r, by, record, http.StatusOK, is, err)
}

func (a *App) serveJoinEnd(w http.ResponseWriter, r *http.Request) {
	caller, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	by, id := iam.ActorFor(caller), r.PathValue("id")
	was, err := a.nodeJoins.End(r.Context(), id, by)
	a.answerJoin(w, r, by, types.NodeJoinActed{Action: types.NodeJoinEnd, Join: nameOfJoin(id), Was: string(was.Step), Node: was.Node,
		Machine: machineOf(was)}, http.StatusOK, was, err)
}

// nameOfJoin is id where it is that of a code, so that no record holds whatever somebody put there, least of all a whole code.
func nameOfJoin(id string) string {
	if !nodejoin.ValidID(id) {
		return ""
	}
	return id
}

func machineOf(is engine.NodeJoinView) string {
	if is.Machine == nil {
		return ""
	}
	return is.Machine.Name
}

// answerJoin answers r, by which by had record done, with said, or with why nothing came of it, and puts either on record.
func (a *App) answerJoin(w http.ResponseWriter, r *http.Request, by iam.Actor, record types.NodeJoinActed, status int, said any, err error) {
	refusal := RenderJoinRefusal(err)
	record.ActorName, record.ActorKind, record.OperatorID, record.Remote = by.Name, string(by.Kind), by.OperatorID, a.guard.Client(r)
	switch {
	case err == nil:
		record.Outcome = types.AuditApplied
	case errors.Is(err, engine.ErrJoinUnanswered):
		record.Outcome = types.AuditUnknown
	case refusal.Status != http.StatusInternalServerError:
		record.Outcome, record.Refusal = types.AuditRefused, string(refusal.Code)
	default:
		record.Outcome = types.AuditFailed
	}
	apiOperator.Audit(r.Context(), a.audit, types.NewNodeJoinActed(record))
	if err != nil {
		log.WarnContext(r.Context(), "api_node_join_refused", "by", by.Name, "operator", by.OperatorID, "op", string(record.Action), "join",
			record.Join, "node", record.Node, "code", refusal.Code, "error", err)
		refusal.Write(w)
		return
	}
	writeJSON(w, status, said)
}

// mountNodeJoin mounts what a machine asks. EXEMPT FROM THE GUARD, AND NOT PUBLIC, as another node's link is ([mountFleetLink]): it has no token of
// the company's, and the code that signs what it says proves that somebody gave it one.
func (a *App) mountNodeJoin(mux httpjson.Router) {
	mux.Handle("POST "+nodejoin.AskPath+"{id}", http.HandlerFunc(a.serveJoinAsk))
}

func (a *App) serveJoinAsk(w http.ResponseWriter, r *http.Request) {
	body, err := httpjson.ReadBody(w, r, nodejoin.MaxAskBytes)
	if err != nil {
		httpjson.Refuse(w, err)
		return
	}
	from := auth.ClientOf(r)
	reply, err := a.nodeJoins.Hear(r.Context(), engine.NodeJoinAsk{ID: r.PathValue("id"), Signature: r.Header.Get(nodejoin.Header),
		Method: r.Method, Path: r.URL.Path, Body: body, From: from})
	answer := heldAnswer{header: w.Header(), status: http.StatusOK}
	if err != nil {
		RenderJoinRefusal(err).Write(&answer)
	} else {
		writeJSON(&answer, http.StatusOK, reply.Answer)
	}
	signature := reply.Signs(answer.status, answer.body.Bytes())
	switch {
	case signature == "":
		// ANYBODY CAN HAVE THIS SAID, as often as they like.
		log.DebugContext(r.Context(), "api_node_join_unsigned", "from", from, "error", err)
	case err != nil:
		log.WarnContext(r.Context(), "api_node_join_unheard", "join", r.PathValue("id"), "from", from, "error", err)
	}
	if signature != "" {
		answer.header.Set(nodejoin.Header, signature)
	}
	w.WriteHeader(answer.status)
	_, _ = w.Write(answer.body.Bytes())
}

// heldAnswer holds an answer back until it is known whole, which what signs it is made of.
type heldAnswer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (h *heldAnswer) Header() http.Header            { return h.header }
func (h *heldAnswer) WriteHeader(status int)         { h.status = status }
func (h *heldAnswer) Write(said []byte) (int, error) { return h.body.Write(said) }

// RenderJoinRefusal renders err, for which nothing came of a request about a server that joins. EXPORTED so that the command's tests are served
// what a node answers.
func RenderJoinRefusal(err error) FleetRefusal {
	const another = "make another code under Settings › Nodes"
	switch {
	case err == nil:
		return FleetRefusal{}
	case errors.Is(err, engine.ErrNoJoin):
		return refusedFor(http.StatusNotFound, httpjson.CodeJoinUnknown, "nobody made that code, or its time is over", another)
	case errors.Is(err, engine.ErrJoinUsed):
		return refusedFor(http.StatusConflict, httpjson.CodeJoinCodeUsed, "a code is good for one machine, which another was",
			"turn the other machine away if nobody knows it, and "+another)
	case errors.Is(err, nodejoin.ErrNoAsk):
		return refusedFor(http.StatusBadRequest, httpjson.CodeInvalidBody, err.Error(), "ask with `crewlet join`, of the release that the company runs")
	case errors.Is(err, engine.ErrJoinNotWaiting):
		return refusedFor(http.StatusConflict, httpjson.CodeJoinNotWaiting, "either none has asked with that code yet, or somebody has decided",
			"read GET /fleet, whose `joins` say how far each is")
	case errors.Is(err, engine.ErrJoinNodeID):
		return refusedFor(http.StatusBadRequest, httpjson.CodeInvalidNodeID, "a node's id is 1 to 64 letters, digits, dots, underscores and "+
			"hyphens, the first of them a letter or a digit, and not one that the engine uses itself", "name another")
	case errors.Is(err, engine.ErrJoinNodeTaken):
		return refusedFor(http.StatusConflict, httpjson.CodeJoinNodeTaken, "what the fleet keeps of a node goes by its id, so no second one may have it",
			"name another")
	case errors.Is(err, engine.ErrJoinKeysInVault):
		return refusedFor(http.StatusConflict, httpjson.CodeJoinKeysInVault, "a server that joins with a code is given the keys in its settings file, "+
			"and these may be in none", "write that server's file by hand, with secrets.vault as this node's has it")
	case errors.Is(err, engine.ErrJoinNoSettings):
		return refusedFor(http.StatusConflict, httpjson.CodeJoinNoSettings, err.Error(), "put that right in this node's settings file, or write the "+
			"new server's by hand")
	case errors.Is(err, engine.ErrJoinTooMany):
		return refusedFor(http.StatusConflict, httpjson.CodeJoinTooMany, err.Error(), "end those that nobody waits for")
	case errors.Is(err, engine.ErrJoinUnanswered):
		return refusedFor(http.StatusServiceUnavailable, httpjson.CodeUnavailable, "the store gave no answer to it, so it may have been kept all "+
			"the same", "read GET /fleet before you ask again")
	}
	return refusedFor(http.StatusInternalServerError, httpjson.CodeJoinFailed, err.Error(), "look at this node's log")
}
