package setupapi

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/plainjson"
	"github.com/crewlet/crewlet/internal/setup"
)

// verify serves POST /setup/integrations/{kind}/verify: a typed value checked
// at its vendor, through its module's own check, and nothing stored (no
// value, pointer, revision or finding: one from a value nobody saved would
// describe a company that does not exist). The value is any field its
// requirement declares Checkable, a credential or a connection a block printed.
//
// The verb is `setup.connect`, not `secrets.write`: it spends a credential at
// a vendor on a person's hand and seals nothing.
//
// Every other field is read as the write would read it: what the person typed
// beside the value, else the document, else the default, so changing one key
// on a working integration tests it against the address already in force.
func (s *Service) verify(w http.ResponseWriter, r *http.Request) {
	kind := integration.Kind(r.PathValue("kind"))
	fc, ok := s.companyFor(w, r, "no company configuration is active")
	if !ok {
		return
	}
	state, ok := s.asked(w, r, fc)
	if !ok {
		return
	}

	body, err := httpjson.ReadBody(w, r, MaxBody)
	if err != nil {
		httpjson.Refuse(w, err)
		return
	}
	var req struct {
		Field  string            `json:"field"`
		Value  string            `json:"value"`
		Seat   string            `json:"seat"`
		Values map[string]string `json:"values"`
	}
	//nolint:govet // shadow: scoped to this block; see .golangci.yml
	if err := decode(body, &req); err != nil {
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalidBody, map[string]string{
			"detail": plainjson.Unreadable("the body", err),
		})
		return
	}

	// THE SAME LIST A SUBMISSION IS MEASURED AGAINST: a seat's own, for a
	// credential that lives on the seat.
	against := state.Requirements
	if req.Seat != "" {
		found := false
		for _, seat := range state.Seats {
			if seat.Handle == req.Seat {
				against, found = seat.Requirements, true
				break
			}
		}
		if !found {
			httpjson.FailWith(w, http.StatusNotFound, httpjson.CodeInvalidInput, map[string]string{
				"detail": "no seat called " + req.Seat + " takes per-seat setup for " + string(kind),
			})
			return
		}
	}

	target, refusal := checkedField(kind, req.Seat, req.Field, req.Value, req.Values, against)
	if refusal != "" {
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalidInput, map[string]string{
			"detail": refusal,
		})
		return
	}

	// EVERY TYPED VALUE IS HELD TO ITS FIELD'S OWN RULE before any vendor is
	// asked, as saving holds it, so a malformed paste is refused at its field
	// and never sent: whitespace or an invisible character in a credential,
	// and a vendor's alphabet where its field declares a shape.
	if refused := typedRefusal(target, req.Value, req.Values, against); refused != nil {
		refuseValue(w, refused)
		return
	}

	typed := with(req.Values, target.Field, req.Value)
	if refused := s.moved(typed, against); refused != nil {
		refuseValue(w, refused)
		return
	}
	if s.takesKeys(typed, against) != nil && !s.mayWriteCredentials(w, r) {
		return
	}

	// A FIELD NOTHING CAN CHECK AHEAD answers its own sentence, and no
	// vendor is asked: see [setup.Requirement.CheckNote].
	if !target.Checkable {
		s.answerVerdict(w, r, kind, req.Seat, target.Field, setup.Unchecked(target.CheckNote))
		return
	}

	// EVERY TYPED REFERENCE IS RESOLVED HERE, and one naming nothing is the
	// request's fault, named: checked as the literal text `${NAME}`, a
	// vendor would refuse it and the person would rotate a key that may
	// be fine, under a name that does not exist.
	for field, value := range typed {
		resolved, missing := s.dereference(value)
		if missing != "" {
			httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalidInput, map[string]string{
				"detail": "There is no secret " + missing + ".",
				"field":  field,
				"hint":   "store it first, or type the value itself",
			})
			return
		}
		typed[field] = resolved
	}

	if state.Module == nil {
		// UNREACHABLE while no integration of the engine's own has a field
		// that is [setup.Requirement.Checkable]: only a module checks one.
		log.ErrorContext(r.Context(), "setup_probe_missing", "kind", kind)
		httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeInternalError)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), setup.VerifyBudget)
	defer cancel()
	verdict, err := state.Module.of.Probe(req.Seat, s.resolve, s.means)(ctx, setup.Check{
		Field: target.Field,
		Value: s.formValues(typed, against),
	})
	switch {
	case errors.Is(err, setup.ErrUnusableInput):
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalidInput, map[string]string{
			"detail": err.Error(),
		})
		return
	case refuseUnready(w, err):
		return
	case err != nil:
		log.ErrorContext(r.Context(), "setup_probe_failed",
			"kind", kind, "field", target.Field, "error", err.Error())
		httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeInternalError)
		return
	case !verdict.Outcome.Valid():
		log.ErrorContext(r.Context(), "setup_probe_failed", "kind", kind,
			"field", target.Field, "error", "the probe answered no outcome this build knows",
			"outcome", string(verdict.Outcome))
		httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeInternalError)
		return
	}
	s.answerVerdict(w, r, kind, req.Seat, target.Field, verdict)
}

// with is values and the one of field.
func with(values map[string]string, field, value string) map[string]string {
	out := map[string]string{}
	maps.Copy(out, values)
	out[field] = value
	return out
}

// moved is [setup.Moved] over what a person typed: the first stored credential
// that it would take to another address. A Test asks it as a save does, so
// neither sends one there.
func (s *Service) moved(typed map[string]string, against []setup.Requirement) *setup.ValueError {
	was, now := s.beforeAndAfter(typed, against)
	return setup.Moved(against, typed, was, now)
}

// takesKeys is [setup.TakesKeys] over the same.
func (s *Service) takesKeys(typed map[string]string, against []setup.Requirement) *setup.Requirement {
	was, now := s.beforeAndAfter(typed, against)
	return setup.TakesKeys(against, was, now)
}

// beforeAndAfter is what each field holds now, and with what was typed.
func (s *Service) beforeAndAfter(typed map[string]string, against []setup.Requirement) (was, now func(string) string) {
	read := make(map[string]string, len(typed))
	for field, value := range typed {
		// A reference to nothing leads nowhere known, so it is another address.
		read[field], _ = s.dereference(value)
		if read[field] == "" {
			read[field] = value
		}
	}
	return s.formValues(nil, against), s.formValues(read, against)
}

// answerVerdict writes a verdict and logs that a check was made.
//
// NAMES, NEVER VALUES, in the log as in every other line this surface
// writes: which field of which integration was checked, by whom, and what
// the vendor said.
func (s *Service) answerVerdict(w http.ResponseWriter, r *http.Request,
	kind integration.Kind, seat, field string, verdict setup.Verdict,
) {
	by := attributionOf(r)
	log.InfoContext(r.Context(), "setup_credential_checked",
		"kind", kind, "field", field, "seat", seat, "outcome", string(verdict.Outcome),
		"by", by.Name, "operator", by.OperatorID)
	httpjson.Write(w, http.StatusOK, verdict)
}

// checkedField is the requirement a check is about, or the sentence refusing
// the request.
func checkedField(kind integration.Kind, seat, field, value string,
	values map[string]string, against []setup.Requirement,
) (setup.Requirement, string) {
	where := string(kind)
	if seat != "" {
		where = seat + "'s " + string(kind) + " setup"
	}
	byField := make(map[string]setup.Requirement, len(against))
	for _, r := range against {
		byField[r.Field] = r
	}
	if strings.TrimSpace(field) == "" {
		return setup.Requirement{}, "Name the field to check."
	}
	target, ok := byField[field]
	if !ok {
		return setup.Requirement{}, field + " is not a field of " + where + "."
	}
	// CHECKABLE IS THE ONE QUESTION, never the kind: a connection a block
	// printed is checked as a key is. A field with neither a check nor a
	// note on when it is proved has nothing a check could say.
	if !target.Checkable && strings.TrimSpace(target.CheckNote) == "" {
		for _, r := range against {
			if r.Checkable && slices.Contains(r.CheckWith, field) {
				return setup.Requirement{}, field + " is checked together with " + r.Field + "; check that field."
			}
		}
		return setup.Requirement{}, field + " is not something a check can be made of."
	}
	// AN OPTIONAL ANSWER MAY BE LEFT OUT OF A CHECK, as it may of a save. A secret that is
	// stored may not: its box is empty on a form that has one, and the check is of the box.
	if strings.TrimSpace(value) == "" && (target.Required || target.Kind == setup.KindSecret && target.Present) {
		return setup.Requirement{}, "Enter the value to check."
	}
	// THE REST OF THE FORM IS HELD TO THE SAME LIST, the way a submission's
	// values are: a key that names no field is a form and this surface
	// disagreeing about what the integration takes, and silently dropping
	// it would check against a document the person did not describe.
	for name := range values {
		if _, ok := byField[name]; !ok {
			return setup.Requirement{}, name + " is not a field of " + where + "."
		}
	}
	return target, ""
}

// typedRefusal is the first typed value its field refuses, the checked field's
// first and then the rest by name, or nil. Every field is one of against, which
// [checkedField] has already held the request to.
func typedRefusal(target setup.Requirement, value string, values map[string]string,
	against []setup.Requirement,
) *setup.ValueError {
	if refused := target.Refusal(strings.TrimSpace(value)); refused != nil {
		return refused
	}
	for _, field := range slices.Sorted(maps.Keys(values)) {
		i := slices.IndexFunc(against, func(r setup.Requirement) bool { return r.Field == field })
		if field == target.Field || i < 0 {
			continue
		}
		if refused := against[i].Refusal(strings.TrimSpace(values[field])); refused != nil {
			return refused
		}
	}
	return nil
}

// dereference resolves a whole `${NAME}` through this node's chain, and
// answers the name when nothing holds it. Anything else is the value as
// typed.
func (s *Service) dereference(value string) (resolved, missing string) {
	trimmed := strings.TrimSpace(value)
	name, whole := envref.Whole(trimmed)
	if !whole {
		return value, ""
	}
	got, ok := s.resolve(name)
	if !ok || strings.TrimSpace(got) == "" {
		return "", name
	}
	return strings.TrimSpace(got), ""
}

// formValues is [setup.Check.Value] over one request: what was typed, else
// what the document holds (a whole `${VAR}` read through this node's
// chain), else the field's default. A field sent empty was emptied, so what
// the document holds is not read for it; a secret's box is empty until
// somebody replaces it.
//
// THROUGH [setup.Deref] FOR THE STORED HALF, the rule the form's own links
// are drawn by, so the address a check is made against is the address the
// form displayed.
func (s *Service) formValues(typed map[string]string, against []setup.Requirement) func(string) string {
	return func(field string) string {
		value, sent := typed[field]
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
		for _, r := range against {
			if r.Field != field {
				continue
			}
			if stored := setup.Deref(r.Stored, s.resolve); stored != "" && (!sent || r.Kind == setup.KindSecret) {
				return stored
			}
			return strings.TrimSpace(r.Default)
		}
		return ""
	}
}
