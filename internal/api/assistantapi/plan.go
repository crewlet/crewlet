package assistantapi

import (
	"net/http"
	"slices"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/opkey"
	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/wire"
)

// planBody is a move on a plan's step, the mode the person chose for it on
// the revision they saw, or a runner act a tab claims or hands back.
type planBody struct {
	ProtocolVersion int           `json:"protocol_version"`
	Step            string        `json:"step"`
	Mode            wire.PlanMode `json:"mode,omitempty"`
	Revision        int           `json:"revision,omitempty"`
	Act             wire.PlanAct  `json:"act,omitempty"`
	Round           string        `json:"round,omitempty"`
	Tab             string        `json:"tab,omitempty"`
}

// planRead serves `GET /assistant/cards/{id}/plan`: the plan where it stands,
// rebuilt from the setup read as the caller.
func (s *Surface) planRead(w http.ResponseWriter, r *http.Request) {
	s.plan(w, r, assistant.PlanRead, planBody{}, "")
}

// planMove serves `POST /assistant/cards/{id}/plan/{move}`: a step checked as
// the caller, an optional step skipped, the plan stopped, how the person
// works it chosen (`mode`), or a runner act claimed or handed back.
func (s *Surface) planMove(w http.ResponseWriter, r *http.Request) {
	move := assistant.PlanMove(r.PathValue("move"))
	if !slices.Contains(assistant.PlanMoves, move) {
		httpjson.Fail(w, http.StatusNotFound, httpjson.CodeNotFound)
		return
	}
	var body planBody
	if !decode(w, r, &body, func() int { return body.ProtocolVersion }) {
		return
	}
	key, ok := opkey.Require(w, r)
	if !ok {
		return
	}
	s.plan(w, r, move, body, key)
}

// plan answers a plan card's route, the setup read through a grant derived
// from this request and ended with it.
func (s *Surface) plan(w http.ResponseWriter, r *http.Request, move assistant.PlanMove, body planBody, key string) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	p, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	card, err := s.svc.PlanCardOf(r.Context(), p, id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	grant, err := s.grants.Read(r.Context(), card.Conversation, card.Turn)
	if err != nil {
		s.fail(w, r, &assistant.NotAvailable{Reason: wire.ViewerNotAPerson, Detail: err.Error()})
		return
	}
	defer s.grants.Revoke(grant.ID())
	var plan wire.PlanCard
	switch move {
	case assistant.PlanChooseMode:
		plan, err = s.svc.ChooseMode(r.Context(), p, card, grant, body.Mode, body.Revision, key)
	case assistant.PlanClaimStep, assistant.PlanReleaseStep:
		plan, err = s.svc.ClaimStep(r.Context(), p, card, grant, move, body.Step,
			wire.PlanClaim{Act: body.Act, Round: body.Round, Tab: body.Tab}, key)
	default:
		plan, err = s.svc.Plan(r.Context(), p, card, grant, move, body.Step, body.Mode, key)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	httpjson.Write(w, http.StatusOK, plan)
}
