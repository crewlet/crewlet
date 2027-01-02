package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
)

// A COMPANY THAT GROWS FROM ONE SERVER TO THREE ([engine.FleetGrowing]); `crewlet fleet grow` is a client.
//
//   - GET /fleet/growth says what that comes to, and what speaks against it. It is a question like any other (rest.go).
//   - POST /fleet/growth?with={node},{node}&confirm={this node} begins it, with the same parameters. `now=true` waits for none of the
//     three's work, and is added to a growth that is under way.
//   - DELETE /fleet/growth calls it off, until this node goes down for the data to move.
//
// The two that write answer 202, and GET /fleet's `growth` says how far it is.

// FleetGrowthControl has the company's data kept on three nodes in place of one ([engine.FleetGrowing]). Every engine has one, so it is
// required like [FleetNodeControl].
type FleetGrowthControl interface {
	queries.FleetGrowthLook
	Start(ctx context.Context, order engine.FleetGrowthOrder) (engine.FleetGrowthStarted, error)
	Stop(ctx context.Context, by iam.Actor) (engine.FleetGrowthView, error)
}

const (
	growthPath       = "/fleet/growth"
	startFleetGrowth = "POST " + growthPath
	endFleetGrowth   = "DELETE " + growthPath
)

// mountFleetGrowth registers them, through the mount [App.mountDeployment] hands it, which decides the grant.
func (a *App) mountFleetGrowth(mount func(string, authz.Effect, http.HandlerFunc)) {
	// WHAT THE THREE WERE SET TO IS REPLACED, and the company stands still meanwhile.
	mount(startFleetGrowth, authz.EffectRewrites, a.serveFleetGrowthStart)
	mount(endFleetGrowth, "", a.serveFleetGrowthEnd)
}

func (a *App) serveFleetGrowthStart(w http.ResponseWriter, r *http.Request) {
	ask, err := queries.FleetGrowthAskOf(queries.FromQuery(r.URL.Query()))
	if err != nil {
		writeQueryError(w, r, "fleet_growth", err)
		return
	}
	if r.URL.Query().Get("confirm") != a.nodeID {
		httpjson.FailWithFields(w, http.StatusBadRequest, httpjson.CodeConfirmRequired, httpjson.Detail{
			"detail": "nothing says that the company may stand still while its data moves from " + a.nodeID,
			"hint":   "name that node in ?confirm="})
		return
	}
	caller, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	order := engine.FleetGrowthOrder{FleetGrowthAsk: ask, Now: r.URL.Query().Get("now") == "true", By: iam.ActorFor(caller)}
	// WithoutCancel: what became of a write that nobody waits for any more is told by the record alone.
	said, err := a.fleetGrowth.Start(context.WithoutCancel(r.Context()), order)
	a.answerFleetGrowth(w, r, order.By, types.NodeOrdered{Action: types.NodeGrow, With: ask.With, Now: order.Now}, said, err)
}

func (a *App) serveFleetGrowthEnd(w http.ResponseWriter, r *http.Request) {
	caller, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	by := iam.ActorFor(caller)
	said, err := a.fleetGrowth.Stop(context.WithoutCancel(r.Context()), by)
	a.answerFleetGrowth(w, r, by, types.NodeOrdered{Action: types.NodeStaysAlone}, said, err)
}

// answerFleetGrowth answers r, by which by gave order, with said, or with a refusal where err is why nothing came of it.
func (a *App) answerFleetGrowth(w http.ResponseWriter, r *http.Request, by iam.Actor, order types.NodeOrdered, said any, err error) {
	order.Ordered = a.nodeID
	refusal := RenderFleetGrowthRefusal(err)
	a.auditNodeOrder(r, by, order, err, refusal)
	fields := []any{"by", by.Name, "operator", by.OperatorID, "node", order.Ordered, "op", order.Action, "with", order.With, "now", order.Now}
	if err != nil {
		log.WarnContext(r.Context(), "api_node_order_refused", append(fields, "code", refusal.Code, "error", err)...)
		refusal.Write(w)
		return
	}
	log.WarnContext(r.Context(), "api_node_ordered", fields...)
	writeJSON(w, http.StatusAccepted, said)
}

// RenderFleetGrowthRefusal renders err, for which no growth began or none was called off. EXPORTED for [RenderRemovalRefusal]'s reason.
func RenderFleetGrowthRefusal(err error) FleetRefusal {
	var refused *engine.FleetGrowthRefused
	switch {
	case err == nil:
		return FleetRefusal{}
	case errors.As(err, &refused):
		out := refusedFor(http.StatusConflict, httpjson.CodeFleetGrowthRefused, strings.Join(refused.Whys, " "), "put that right first")
		out.Fields["whys"] = refused.Whys
		return out
	case errors.Is(err, engine.ErrInvalidFleetGrowing):
		return refusedFor(http.StatusBadRequest, httpjson.CodeBadParams, err.Error(), "name two nodes that only run agents in ?with=")
	case errors.Is(err, engine.ErrFleetGrows):
		return refusedFor(http.StatusConflict, httpjson.CodeFleetGrowthUnderWay, err.Error(), "let that end first, or call it off")
	case errors.Is(err, engine.ErrFleetNotGrowing):
		return refusedFor(http.StatusNotFound, httpjson.CodeFleetGrowthUnknown, "no growth of the company is under way",
			"read in GET /fleet what became of the last one")
	case errors.Is(err, engine.ErrFleetGrowthUnanswered):
		return refusedFor(http.StatusServiceUnavailable, httpjson.CodeUnavailable, "the store gave no answer to it, so it may have been kept "+
			"all the same", "read GET /fleet before you ask again")
	case errors.Is(err, engine.ErrFleetGrowthMoved):
		return refusedFor(http.StatusServiceUnavailable, httpjson.CodeUnavailable, "how far the company's growth is changed each time it was "+
			"to be kept, so nothing was done", "ask again in a moment")
	case errors.Is(err, engine.ErrFleetGrowthUnread):
		return refusedFor(http.StatusServiceUnavailable, httpjson.CodeUnavailable, "couldn't read whether the company is growing, so nothing "+
			"was done: "+unreached(err), "ask again in a moment")
	}
	return refusedFor(http.StatusInternalServerError, httpjson.CodeNodeOrderFailed, err.Error(), "look at this node's log")
}
