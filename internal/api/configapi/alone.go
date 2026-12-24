package configapi

import (
	"context"
	"net/http"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
)

// WHETHER THE ADVISOR MAY ACT UNASKED IS A PERSON'S TO CHANGE, ON EVERY PATH
// THAT WRITES IT (ADR-3361).
//
// `advisor.acts_alone` is one line of the company document, so any authored
// write (a setting's save, `PATCH`/`PUT /config`, a revert) can change it, and a
// write that does is also asked [authz.ActionAdvisorAlone]: no machine token, no
// request of Ask Crewlet's, approved or not, and a person at a fresh step-up.
// JUDGED FROM THE TWO DOCUMENTS by what each means, so resending the setting, or
// spelling the default out, changes nothing. NOT ASKED of the engine's own
// writes, which name nobody; a document an operator writes comes through a Tier
// A token, which the verb admits as the credential of whoever runs the engine.

// actsAloneField is the setting a refusal names.
const actsAloneField = "advisor.acts_alone"

// AloneError reports an authored write that changes whether the Advisor may act
// with nobody asked, which its caller may not make as they asked it.
type AloneError struct{ Decision authz.Decision }

func (e *AloneError) Error() string {
	return "configapi: this change sets " + actsAloneField + ", which only an administrator signed in as " +
		"themselves may: " + string(e.Decision.Reason)
}

// admitAlone refuses next when it changes what the Advisor may do unasked and p
// may not.
//
// A FIRST DOCUMENT CHANGES NOTHING: whoever may write the company into being
// decides everything about it. ONE NOBODY CAN READ is changed, since what it
// said is unknown and the default says yes.
func (s *Service) admitAlone(ctx context.Context, p iam.Principal, b base, next *config.Company) error {
	if !b.found || b.prior != nil && b.prior.Advisor.MayActAlone() == next.Advisor.MayActAlone() {
		return nil
	}
	d := authz.Decide(ctx, p, authz.ActionAdvisorAlone,
		authz.Object{Kind: authz.KindCompany}, authz.NoChart{}, s.clock)
	if d.Allowed {
		return nil
	}
	return &AloneError{Decision: d}
}

// refuseAlone answers a write refused for the setting: the authority table's own
// refusal for its verb, naming the setting, with the sentence Ask Crewlet's
// model tells its person where the request was the assistant's.
func refuseAlone(w http.ResponseWriter, err *AloneError) {
	d := err.Decision
	if d.Unknown() {
		httpjson.Unavailable(w, httpjson.CodeUnavailable, authz.RetryUndecidedSeconds)
		return
	}
	status, code, detail := authz.RefusalFields(d)
	if detail == nil {
		detail = httpjson.Detail{}
	}
	detail["path"] = actsAloneField
	if d.Reason == authz.ReasonAssistRefused {
		detail["detail"] = authz.AssistNeverSentence(authz.ActionAdvisorAlone)
	}
	detail["hint"] = "this change sets what the Advisor may do without asking, which an administrator decides " +
		"signed in as themselves; confirm who you are and send it again, or leave " + actsAloneField + " as it is"
	httpjson.FailWithFields(w, status, code, detail)
}
