package setupapi

import (
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/words"
)

// StepOutcome is what one requirement's check came to.
type StepOutcome string

const (
	// StepDone is a requirement the company now meets.
	StepDone StepOutcome = "done"
	// StepMissing is one it does not, Said naming what is still missing.
	StepMissing StepOutcome = "missing"
	// StepUnchecked is one the engine cannot see from here (an address
	// registered at the vendor), Said naming when it is proved.
	StepUnchecked StepOutcome = "unchecked"
	// StepUnread is one the engine reads whose read did not happen this time
	// (the record of a sign-in could not be read): it says nothing either way.
	StepUnread StepOutcome = "unread"
)

// StepOutcomes are the four, which every reader of the route maps.
var StepOutcomes = []StepOutcome{StepDone, StepMissing, StepUnchecked, StepUnread}

// Valid reports whether o is an outcome this build knows.
func (o StepOutcome) Valid() bool { return slices.Contains(StepOutcomes, o) }

// RequirementCheck is one requirement's check, made as the person
// (`GET /setup/integrations/{kind}/requirements/{field}/check`): what it came
// to in a plain sentence, never a value the requirement holds.
type RequirementCheck struct {
	Kind    integration.Kind `json:"kind"`
	Field   string           `json:"field"`
	Outcome StepOutcome      `json:"outcome"`
	Said    string           `json:"said"`
	At      time.Time        `json:"at"`
}

// requirementCheck serves one requirement's check, from the company's setup
// state now. It calls no vendor and writes nothing.
func (s *Service) requirementCheck(w http.ResponseWriter, r *http.Request) {
	kind := integration.Kind(r.PathValue("kind"))
	field := r.PathValue("field")
	fc, ok := s.companyFor(w, r, "no company configuration is active")
	if !ok {
		return
	}
	state, ok := s.stateFor(r.Context(), fc.company, fc.roster, kind)
	if !ok {
		refuseKind(w, fc.company, kind)
		return
	}
	at := slices.IndexFunc(state.Requirements, func(q setup.Requirement) bool { return q.Field == field })
	if at < 0 {
		fields := make([]string, 0, len(state.Requirements))
		for _, q := range state.Requirements {
			fields = append(fields, q.Field)
		}
		httpjson.FailWith(w, http.StatusNotFound, httpjson.CodeNotFound, map[string]string{
			"detail": string(kind) + " has no requirement " + strconv.Quote(field),
			"hint":   "one of " + words.Or(fields),
		})
		return
	}
	out := RequirementCheck{Kind: kind, Field: field, At: s.clock().UTC()}
	out.Outcome, out.Said = judgeRequirement(state.Requirements[at])
	httpjson.Write(w, http.StatusOK, out)
}

// judgeRequirement is what the company has for req, in a person's words.
func judgeRequirement(req setup.Requirement) (StepOutcome, string) {
	switch req.Kind {
	case setup.KindRedirect:
		return StepUnchecked, "Crewlet cannot read what the vendor has registered; the first sign-in through " +
			"it proves it."
	case setup.KindConsent:
		if req.Resolved == nil {
			// THE GRANT COULD NOT BE READ, which says nothing of a sign-in.
			return StepUnread, "Crewlet could not read the sign-in just now; check again in a moment."
		}
		if req.Present {
			return StepDone, "Somebody has signed in for the company."
		}
		return StepMissing, "Nobody has signed in yet: sign in with the button on the integration's page."
	}
	switch {
	case !req.Present:
		return StepMissing, "Nothing is saved for " + req.Label + " yet."
	case req.Resolved != nil && !*req.Resolved:
		return StepMissing, req.Label + " is saved but this engine cannot read it; save it again."
	case req.Kind == setup.KindSecret:
		return StepDone, req.Label + " is saved."
	}
	return StepDone, req.Label + " is set."
}
