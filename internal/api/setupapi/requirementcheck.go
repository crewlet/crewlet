package setupapi

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/costlimit"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/seataccess"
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
	// (it failed, or the vendor did not answer): it says nothing either way,
	// so a plan keeps checking the step rather than taking a run's word.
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

// Each check may call the vendor once (the company reader's listing), and a
// person presses it after doing a step elsewhere: one every ten seconds a
// person, a burst of three, and twice that a requirement for everybody.
const (
	stepChecksPerPersonPerSecond = 0.1
	stepChecksPersonBurst        = 3
	stepChecksPerStepPerSecond   = 0.2
	stepChecksStepBurst          = 6
)

// newStepCheckLimiter builds the node's step check buckets on a clock.
func newStepCheckLimiter(now func() time.Time) *costlimit.Limiter {
	return costlimit.New(costlimit.Rates{
		PrincipalRate: stepChecksPerPersonPerSecond, PrincipalBurst: stepChecksPersonBurst,
		ScopeRate: stepChecksPerStepPerSecond, ScopeBurst: stepChecksStepBurst,
	}, now)
}

// requirementCheck serves one requirement's check: a value field from the
// company's setup state, the company's identity at the vendor from what that
// identity lists there now. It writes nothing.
func (s *Service) requirementCheck(w http.ResponseWriter, r *http.Request) {
	kind := integration.Kind(r.PathValue("kind"))
	field := r.PathValue("field")
	fc, ok := s.companyFor(w, r, "no company configuration is active")
	if !ok {
		return
	}
	state, ok := s.stateFor(r.Context(), fc.company, fc.roster, kind)
	if !ok {
		httpjson.FailWith(w, http.StatusNotFound, httpjson.CodeUnknownKind, map[string]string{
			"hint": "one of " + words.Or(integration.Kinds),
		})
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
	p, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	if refused := s.stepChecks.Take(string(kind)+"/"+field, iam.RecordOwner(p), 1); refused != nil {
		scope := "person"
		if refused.Scope == costlimit.ScopeShared {
			scope = "step"
		}
		httpjson.ThrottledWith(w, httpjson.CodeStepCheckBudget, refused.RetryAfter,
			httpjson.Detail{"scope": scope})
		return
	}
	out := RequirementCheck{Kind: kind, Field: field, At: s.clock().UTC()}
	out.Outcome, out.Said = s.judgeRequirement(r.Context(), AccessQuery{Kind: kind, Company: fc.company,
		Roster: fc.roster, Revision: fc.revision}, state.Requirements[at])
	httpjson.Write(w, http.StatusOK, out)
}

// judgeRequirement is what q's company has for req, in a person's words.
func (s *Service) judgeRequirement(ctx context.Context, q AccessQuery, req setup.Requirement) (StepOutcome, string) {
	switch req.Kind {
	case setup.KindAddIdentity:
		return s.judgeIdentity(ctx, q, req)
	case setup.KindRedirect:
		return StepUnchecked, "Crewlet cannot read what the vendor has registered; the first sign-in through " +
			"it proves it."
	case setup.KindConsent:
		if req.Resolved == nil {
			// THE GRANT COULD NOT BE READ, which says nothing of a sign-in.
			return StepUnread, "Crewlet could not read the sign-in just now; check again in a moment."
		}
		if req.Present {
			return StepDone, req.Label + " is signed in."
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

// judgeIdentity reads what the company's identity lists at the vendor now,
// the listing the Agents tab's pickers read, as its check.
func (s *Service) judgeIdentity(ctx context.Context, q AccessQuery, req setup.Requirement) (StepOutcome, string) {
	id := req.Identity
	if id == nil || id.Level != "company" || !slices.Contains(seataccess.Kinds(), q.Kind) {
		return StepUnchecked, "Crewlet checks this on the integration's next pass."
	}
	// A READ THAT DID NOT HAPPEN SAYS NOTHING OF THE IDENTITY: it is unread,
	// never missing, so no step is done again on a failed read, and never
	// unchecked, so no run is taken at its word on one.
	const unread = "Crewlet could not read what the company reader reaches just now; it checks again shortly."
	answer, err := s.access.Answer(ctx, q)
	if err != nil {
		return StepUnread, unread
	}
	// THE READER'S OWN LISTING DECIDES, never the document's list: a reader
	// invited to an account that holds none of the company's entries (or to
	// another account) lists nothing, whatever the document names.
	live := false
	var named []string
	for _, o := range answer.Options {
		listed := o.Listing()
		missing := slices.DeleteFunc(slices.Clone(o.Scope), func(e string) bool { return slices.Contains(listed, e) })
		switch {
		case o.ScopeUnanswered:
			return StepUnread, o.ScopeUnlisted
		case o.ScopeUnlisted != "":
			return StepMissing, o.ScopeUnlisted
		case len(listed) > 0 && o.ScopeDocument && len(missing) > 0:
			return StepMissing, id.Email + " reaches " + words.Count(len(listed), "entry", "entries") +
				", but not " + words.And(missing) + ", which the company document names."
		case len(listed) > 0:
			return StepDone, id.Email + " reaches " + words.Count(len(listed), "entry", "entries") + "."
		}
		live = live || o.ScopeLive
		if o.ScopeDocument {
			named = append(named, o.Scope...)
		}
	}
	// THE LISTING ANSWERED EMPTY: a reader without the role and an account
	// without the entries both list nothing, so the sentence names both, and
	// the entries to look for, and a run at the vendor's pages tells them apart.
	switch {
	case !live:
		return StepUnread, unread
	case len(named) > 0:
		return StepMissing, id.Email + " reaches none of " + words.And(slices.Compact(slices.Sorted(
			slices.Values(named)))) + " yet, though the listing answered: either it does not hold " +
			id.Role.Name + ", or the account it was invited to does not hold them."
	}
	return StepMissing, id.Email + " reaches nothing yet, though the listing answered: either it does not hold " +
		id.Role.Name + ", or the account it was invited to holds none of the company's entries."
}
