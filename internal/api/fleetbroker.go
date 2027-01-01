package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE FLEET'S BROKER MEMBERSHIP, over HTTP because a member's broker binds no
// socket outside the fleet; `crewlet fleet broker list` and `remove` are clients.
//
//   - GET /fleet/broker answers what every live node advertises about its
//     broker, the metadata group as a member reports it, and where they
//     disagree. Any node answers ([engine.FleetBroker.List]).
//   - POST /fleet/broker/remove-peer/{peer}?confirm={peer}[&force=true] removes
//     a voter through a live member's system account, by its raft peer id.
//     Refused while its node holds a live presence lease, unless forced: a
//     running member taken out stores and answers nothing until its next start.
//     For a voter that no node can be named for: a node is removed whole, its
//     voter with it (fleetremovals.go).

// FleetBrokerControl is the broker-membership seam — see [engine.FleetBroker].
// Every engine has one, so it is required.
type FleetBrokerControl interface {
	List(ctx context.Context) (engine.BrokerView, error)
	Remove(ctx context.Context, req engine.BrokerRemoval) (engine.BrokerRemoved, error)
}

// FleetRefusal is a removal ([RenderBrokerRefusal]) or an order to a node
// ([RenderNodeRefusal]) refused: the status, the code and the facts the route
// answers with.
//
// IN THE ENGINE'S ENVELOPE, as [GateRefusal] is and for its reason: the code
// is on httpjson's table and carries its sentence as `message`, `detail` says
// what is wrong and `hint` what to do, and a 503 carries the Retry-After its
// cause implies. It was a body of its own — `{error, detail, hint}` with no
// sentence — on the one surface that changes the quorum every node runs on.
type FleetRefusal struct {
	Status int
	Code   httpjson.Code
	Fields httpjson.Detail

	// RetryAfter is the Retry-After in whole seconds, on a 503 whose cause
	// waiting can clear; zero writes none.
	RetryAfter int
}

// refusedFor is a refusal with what is wrong and what to do about it. A 503 WAITS AN ELECTION ([statelog.ElectionRetryHint]):
// what gave no answer is the broker, or behind it.
func refusedFor(status int, code httpjson.Code, detail, hint string) FleetRefusal {
	out := FleetRefusal{Status: status, Code: code, Fields: httpjson.Detail{"detail": detail, "hint": hint}}
	if status == http.StatusServiceUnavailable {
		out.RetryAfter = httpjson.RetrySeconds(statelog.ElectionRetryHint)
	}
	return out
}

// Envelope is the refusal's body as the route sends it — [httpjson.Envelope]'s.
// A server standing in for a node answers with [FleetRefusal.Write] rather
// than encoding this itself, or its 503 goes out with no Retry-After.
func (f FleetRefusal) Envelope() map[string]any { return httpjson.Envelope(f.Code, f.Fields) }

// Write answers the refusal: a 503 through [httpjson.UnavailableWith], which
// sets the header and the envelope together, and anything else through
// [httpjson.FailWithFields].
func (f FleetRefusal) Write(w http.ResponseWriter) {
	if f.Status == http.StatusServiceUnavailable {
		httpjson.UnavailableWith(w, f.Code, f.RetryAfter, f.Fields)
		return
	}
	httpjson.FailWithFields(w, f.Status, f.Code, f.Fields)
}

// RenderBrokerRefusal renders err if it is one of the removal's refusals,
// reporting false for anything else — a failure the route answers
// `500 broker_remove_failed`.
//
// EACH HAS ITS OWN CODE because each sends an operator somewhere different: stop
// a running member first, an uncounted voter is a typo or done already, wait out
// a change in flight, restore a leaderless group's quorum, read about a silent
// carrier, or leave an external cluster to its own operator.
//
// THE TWO 503s WAIT AN ELECTION ([statelog.ElectionRetryHint]): a leaderless
// group answers no sooner than it elects one, and a removal with no member to
// carry it waits for a member's broker to rejoin.
func RenderBrokerRefusal(err error) (FleetRefusal, bool) {
	refuse := func(status int, code httpjson.Code, hint string) (FleetRefusal, bool) {
		return refusedFor(status, code, err.Error(), hint), true
	}
	var live *engine.BrokerMemberLive
	var needed *engine.VoterNeeded
	var unread *engine.PresenceUnread
	switch {
	case err == nil:
		return FleetRefusal{}, false
	case errors.As(err, &live):
		return refuse(http.StatusConflict, httpjson.CodeMemberLive,
			"stop the node first and remove it once its presence lease has lapsed; "+
				"force it only for a member that is wedged but still renewing")
	case errors.As(err, &unread):
		return refusedFor(http.StatusServiceUnavailable, httpjson.CodeUnavailable, unread.Says(), "nothing was done. Ask again in a moment, or "+
			"force it if that node is gone for good"), true
	case errors.As(err, &needed):
		return refusedFor(http.StatusConflict, httpjson.CodeVoterNeeded, needed.Why, "nothing was done, and force doesn't go past this: "+
			"without a majority of its servers the broker could take none of them out or in any more"), true
	case errors.Is(err, engine.ErrRemovalOutcomeUnknown):
		return refuse(http.StatusGatewayTimeout, httpjson.CodeRemovalOutcomeUnknown,
			"read GET /fleet/broker before asking again: the member carrying it may "+
				"have committed the removal before it went silent, answered with nothing "+
				"this node can believe, lost its own view of the group, or found that the others need the member by then")
	case errors.Is(err, engine.ErrExternalBroker):
		return refuse(http.StatusConflict, httpjson.CodeExternalBroker,
			"change the membership with the external cluster's own tools")
	case errors.Is(err, jetstream.ErrNotAMetaPeer):
		return refuse(http.StatusNotFound, httpjson.CodeNotAMember,
			"the metadata group counts no voter by that peer id, so there is nothing "+
				"to remove: it was never a member, or a removal already made it so. "+
				"GET /fleet/broker lists every voter it counts")
	case errors.Is(err, jetstream.ErrMembershipChanging):
		return refuse(http.StatusConflict, httpjson.CodeMembershipChanging,
			"ask again once the change in flight has been committed")
	case errors.Is(err, jetstream.ErrNoMetaLeader):
		return refusedFor(http.StatusServiceUnavailable, httpjson.CodeNoLeader,
			brokerUnled+", and until one does none of them can be taken out or in",
			brokerLedAgain+". Read the group before you ask again, "+
				"since a removal whose answer was lost may already have been committed"), true
	case errors.Is(err, engine.ErrNoBrokerMember):
		return refuse(http.StatusServiceUnavailable, httpjson.CodeNoBrokerMember,
			"a removal is carried by a live member's system account: start one, or "+
				"ask again once one answers")
	}
	return FleetRefusal{}, false
}

// mountFleetBroker registers the removal, through the mount
// [App.mountDeployment] hands it — which is what decides the grant: a removal
// changes the quorum every election runs on, so it is `admin`'s and asks for a
// recent proof. The listing is a named read route over the `fleet_broker`
// question, so the socket's query channel and REST answer it from one
// implementation — see rest.go.
func (a *App) mountFleetBroker(mount func(string, authz.Effect, http.HandlerFunc)) {
	// A VOTER TAKEN OUT OF THE GROUP is gone from its quorum for good.
	mount("POST /fleet/broker/remove-peer/{peer}", authz.EffectDestroys, a.serveBrokerRemove)
}

// serveBrokerRemove answers the removal of the voter whose peer id the path names.
func (a *App) serveBrokerRemove(w http.ResponseWriter, r *http.Request) {
	peer := r.PathValue("peer")
	// THE CONFIRMATION ECHOES THE ID, the shape every destructive gesture
	// here takes: a removed member is no longer counted in any election,
	// which is a change to the quorum every node runs on.
	if peer == "" || r.URL.Query().Get("confirm") != peer {
		httpjson.FailWithFields(w, http.StatusBadRequest, httpjson.CodeConfirmRequired,
			httpjson.Detail{
				"detail": "the peer id was not repeated: removing a member " +
					"changes the quorum every election and every create of the " +
					"fleet's broker runs on",
				"hint": "repeat the peer id in ?confirm=",
			})
		return
	}
	if !raftpeer.Valid(peer) {
		httpjson.FailWithFields(w, http.StatusBadRequest, httpjson.CodeVoterInvalid,
			httpjson.Detail{
				"detail": peer + " is not a peer id",
				"hint": "name the voter by the peer id that GET /fleet/broker lists it " +
					"under, or remove its node through /fleet/remove",
			})
		return
	}
	caller, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	// WHO ASKED, as every record on this surface names a caller: the author
	// and the credential they pressed it through.
	actor := iam.ActorFor(caller)
	force := r.URL.Query().Get("force") == "true"
	done, err := a.fleetBroker.Remove(r.Context(), engine.BrokerRemoval{Peer: peer, Force: force, By: actor})
	if refusal, ok := RenderBrokerRefusal(err); ok {
		log.WarnContext(r.Context(), "api_broker_remove_refused", "by", actor.Name, "operator", actor.OperatorID,
			"peer", peer, "force", force, "code", refusal.Code, "error", err)
		refusal.Write(w)
		return
	}
	if err != nil {
		log.WarnContext(r.Context(), "api_broker_remove_failed", "by", actor.Name, "operator", actor.OperatorID,
			"peer", peer, "error", err)
		httpjson.FailWithFields(w, http.StatusInternalServerError, httpjson.CodeBrokerRemoveFailed,
			httpjson.Detail{
				"detail": err.Error(),
				"hint": "read GET /fleet/broker before asking again: the removal may " +
					"have been committed although its answer was lost",
			})
		return
	}
	log.WarnContext(r.Context(), "fleet_broker_member_removed_by_operator", "by", actor.Name,
		"operator", actor.OperatorID, "node", done.Node, "peer", done.Peer,
		"force", force, "carried_by", done.By)
	writeJSON(w, http.StatusOK, done)
}
