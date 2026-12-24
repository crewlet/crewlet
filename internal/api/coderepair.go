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
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/gitlet/host"
	"github.com/crewlet/crewlet/internal/words"
)

// THE REPAIR OF EVERY DAMAGED REPOSITORY COPY (`POST /gitlet/repair`), for a
// person who sees one stand damaged and for the Advisor, which may ask it by
// itself (ADR-3361). Every Gitlet server sets about the copies it knows are
// damaged (engine.Engine.RepairCode) and the answer is which those are, never
// what became of them: a repair can read and download a whole repository, and a
// copy it did not make whole stays on the alarm code_copy_damaged.
//
// NO COPY IS NAMED, so there is none to name wrong: one that is sound, or that
// is gone, is not touched, and asking twice repairs nothing twice.

// CodeRepairer has every Gitlet server repair the copies it knows are damaged;
// [engine.Engine] is one.
type CodeRepairer interface {
	RepairCode(ctx context.Context) (engine.CodeRepairs, error)
}

// mountCodeRepair mounts the route on EVERY node serving the API, Gitlet among
// its roles or not: the fleet's Gitlet servers carry it out, whichever is asked.
func (a *App) mountCodeRepair(mux authz.Mux) error {
	return authz.NewRouter(mux, authz.ContextGuard(authz.NoChart{}, a.fleet), a.fleet).
		Refusing(func(w http.ResponseWriter, r *http.Request, p authz.Policy, d authz.Decision) {
			a.auditedCodeRepair(w, r, func(w http.ResponseWriter) int {
				authz.EnvelopeRefusal(w, r, p, d)
				return 0
			})
		}).
		Handle("POST /gitlet/repair", authz.Policy{Action: authz.ActionCodeRepair}.Rewriting(),
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				a.auditedCodeRepair(w, r, func(w http.ResponseWriter) int { return a.repairCode(w, r) })
			}))
}

// auditedCodeRepair serves one asking with its `code_repair_requested` record:
// how many copies answer says are being repaired, and the outcome read off what
// it wrote, so a refusal anywhere is recorded.
func (a *App) auditedCodeRepair(w http.ResponseWriter, r *http.Request, answer func(http.ResponseWriter) int) {
	watched := apiOperator.RecordAnswer(w)
	copies := answer(watched)
	by := auth.AttributionOf(r.Context())
	record := types.CodeRepairRequested{ActorName: by.Name, ActorKind: string(by.Kind), OperatorID: by.OperatorID,
		Copies: copies}
	record.Outcome, record.Refusal = watched.Outcome()
	apiOperator.Audit(r.Context(), a.audit, types.NewCodeRepairRequested(record))
}

// codeRepairView is the answer of a repair that has begun: how many copies are
// being repaired, the first of them, and which servers were asked.
type codeRepairView struct {
	Repairing int               `json:"repairing"`
	Copies    []engine.CodeCopy `json:"copies"`
	Coverage  eventfan.Coverage `json:"coverage"`
}

// repairCode answers one asking, and how many copies are being repaired from it.
//
// `202 Accepted` where any copy is, whichever servers did not answer: the
// coverage names those. `409 nothing_damaged` only where every server answered
// and none knows of a damaged copy, and 503 where one that did not answer may.
func (a *App) repairCode(w http.ResponseWriter, r *http.Request) int {
	body, err := httpjson.ReadBody(w, r, maxCodeRepairBody)
	if err != nil {
		httpjson.Refuse(w, err)
		return 0
	}
	if len(bytes.TrimSpace(body)) > 0 {
		if err := httpjson.DecodeStrict(body, &struct{}{}); err != nil {
			httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalidBody, map[string]string{
				"detail": "a repair takes no fields, since every damaged copy is repaired: " + err.Error()})
			return 0
		}
	}
	repairer, why := a.code.CodeRepairer()
	if why != nil {
		codeNotServed(w, r, "code_repair", why)
		return 0
	}
	repairs, err := repairer.RepairCode(r.Context())
	unavailable := func(retry int, detail string) int {
		httpjson.UnavailableWith(w, httpjson.CodeUnavailable, retry, httpjson.Detail{"detail": detail})
		return 0
	}
	switch missing := repairs.Coverage.Missing(); {
	case errors.Is(err, host.ErrStopping):
		return unavailable(httpjson.RetrySeconds(host.StoppingRetryAfter),
			"this node's Gitlet is stopping: ask again once it has restarted")
	case err != nil:
		log.ErrorContext(r.Context(), "code_repair_not_asked", "error", err)
		return unavailable(httpjson.RetrySeconds(host.UnavailableRetryAfter),
			"this node could not ask the Gitlet servers, so none is known to have begun a repair: ask again")
	case repairs.Copies > 0:
		httpjson.Write(w, http.StatusAccepted, codeRepairView{Repairing: repairs.Copies, Copies: repairs.Named,
			Coverage: repairs.Coverage})
		return repairs.Copies
	case len(repairs.Coverage.Nodes) == 0:
		return unavailable(httpjson.RetrySeconds(host.UnavailableRetryAfter), "no Gitlet server is running to repair its copies")
	case len(missing) > 0:
		return unavailable(httpjson.RetrySeconds(host.UnavailableRetryAfter),
			"no Gitlet server that answered knows of a damaged copy, and "+words.And(missing)+" did not answer")
	}
	httpjson.Fail(w, http.StatusConflict, httpjson.CodeNothingDamaged)
	return 0
}

// maxCodeRepairBody bounds the body of a repair, which is empty or an empty
// object.
const maxCodeRepairBody = 1 << 10
