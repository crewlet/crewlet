package api

import (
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
)

// AN OBJECT STORE THAT IS GONE FOR GOOD, given up through whichever node takes the request ([engine.FleetSettings.GiveUp]);
// `crewlet objects give-up` is a client.
//
//   - POST /objects/give-up?store={store}&confirm={store} has the company's files go on without what that one doesn't give
//     back, one that they are on their way out of: `files.also` of GET /fleet/settings names each, and says how far they are.
//     `dry_run=true` says what it comes to and changes nothing, so it asks for no `confirm`.
//
// WHAT WAS LOST WITH IT STAYS LOST, so it destroys, although it deletes nothing itself.

const giveUpStore = "POST /objects/give-up"

func (a *App) giveUpObjectStore(w http.ResponseWriter, r *http.Request) {
	// THE CHECK BEFORE ANYTHING ELSE, as [settingsAskedOf] has it.
	check, ok := httpjson.Flag(w, r, authz.DryRunQuery, "dry_run=true says what giving the store up comes to and changes nothing")
	if !ok {
		return
	}
	store, ok := storeConfirmed(w, r, check)
	if !ok {
		return
	}
	caller, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	by := iam.ActorFor(caller)
	// WithoutCancel: what became of a write that nobody waits for any more is told by the record alone.
	out, err := a.fleetSettings.GiveUp(context.WithoutCancel(r.Context()), store, check)
	refusal := RenderGiveUpRefusal(err)
	if !check && !out.Again {
		a.auditGivenUp(r, by, out.Store, err, refusal)
	}
	fields := []any{"by", by.Name, "operator", by.OperatorID, "store", store, "check", check}
	if err != nil {
		log.WarnContext(r.Context(), "api_object_store_kept", append(fields, "code", refusal.Code, "error", err)...)
		refusal.Write(w)
		return
	}
	status := http.StatusOK
	if !check && !out.Again {
		log.WarnContext(r.Context(), "api_object_store_given_up", append(fields, "files", out.Files)...)
		status = http.StatusAccepted
	}
	writeJSON(w, status, out)
}

// storeConfirmed is the store that r names, twice unless it is a check. False is a request that names none so, and is answered.
func storeConfirmed(w http.ResponseWriter, r *http.Request, check bool) (string, bool) {
	asked := r.URL.Query()
	store := asked.Get("store")
	switch {
	case store == "":
		httpjson.FailWithFields(w, http.StatusBadRequest, httpjson.CodeInvalidQuery, httpjson.Detail{
			"detail": "no store is named",
			"hint":   "name in ?store= one of those that GET /fleet/settings lists in `files.also`"})
	case !check && asked.Get("confirm") != store:
		httpjson.FailWithFields(w, http.StatusBadRequest, httpjson.CodeConfirmRequired, httpjson.Detail{
			"detail": "the store was not repeated, so nothing says that this is the one you mean",
			"hint":   "repeat it in ?confirm="})
	default:
		return store, true
	}
	return "", false
}

// auditGivenUp puts on record what became of by giving up store.
func (a *App) auditGivenUp(r *http.Request, by iam.Actor, store string, err error, refusal FleetRefusal) {
	record := types.ObjectStoreGivenUp{ActorName: by.Name, ActorKind: string(by.Kind), OperatorID: by.OperatorID, Store: store,
		Remote: a.guard.Client(r), Outcome: types.AuditApplied}
	switch {
	case err == nil:
	case errors.Is(err, engine.ErrFleetSettingsUnanswered):
		record.Outcome = types.AuditUnknown
	case refusal.Status == http.StatusInternalServerError:
		record.Outcome = types.AuditFailed
	default:
		record.Outcome, record.Refusal = types.AuditRefused, string(refusal.Code)
	}
	apiOperator.Audit(r.Context(), a.audit, types.NewObjectStoreGivenUp(record))
}

// RenderGiveUpRefusal renders err, for which a store wasn't given up. EXPORTED so that the command's tests are served what a
// node answers.
func RenderGiveUpRefusal(err error) FleetRefusal {
	var kept *engine.StoreNotLeft
	switch {
	case err == nil:
		return FleetRefusal{}
	case errors.As(err, &kept):
		return refusedFor(http.StatusConflict, httpjson.CodeObjectStoreNotLeft, kept.Why, "GET /fleet/settings says where the files are, and "+
			"in `files.also` what they are on their way out of")
	case errors.Is(err, engine.ErrFleetSettingsUnread):
		return refusedFor(http.StatusServiceUnavailable, httpjson.CodeUnavailable, "where the company's files are can't be read now, so "+
			"nothing was changed", "ask again in a moment")
	case errors.Is(err, engine.ErrFleetSettingsMoved):
		return refusedFor(http.StatusServiceUnavailable, httpjson.CodeUnavailable, "where the company's files are changed each time the store "+
			"was to be given up, so nothing was", "ask again in a moment")
	case errors.Is(err, engine.ErrFleetSettingsUnanswered):
		return refusedFor(http.StatusServiceUnavailable, httpjson.CodeUnavailable, "the store that keeps where the files are gave no answer, so "+
			"it may have been given up all the same", "read GET /fleet/settings before you ask again")
	}
	if out, gone := renderAskerGone(err); gone {
		return out
	}
	return refusedFor(http.StatusInternalServerError, httpjson.CodeFleetSettingsFailed, err.Error(), "look at this node's log")
}
