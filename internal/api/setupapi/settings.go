package setupapi

import (
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/plainjson"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/words"
)

// SettingsRoute writes an integration's settings that are not credentials,
// the company's own block only.
const SettingsRoute = "POST /setup/integrations/{kind}/settings"

// settingsRequest is a settings write: no seat, no mint, values only.
type settingsRequest struct {
	IfMatch string            `json:"if_match"`
	Summary string            `json:"summary"`
	Values  map[string]string `json:"values"`
}

// Settable reports whether r is a value the settings route writes: one the
// company's document holds as written, never a credential, a minted value or
// a step taken at the vendor.
func Settable(r setup.Requirement) bool {
	return r.Kind != setup.KindSecret && !r.Mintable && !r.Kind.AtVendor() && r.PrintedBy == "" &&
		r.Group == ""
}

// settings serves the settings route: the inputs route's write, held to values
// [Settable] admits, so its verb (`setup.settings.write`) carries no
// credential and a person's assistant may prepare it for their approval.
func (s *Service) settings(w http.ResponseWriter, r *http.Request) {
	kind := integration.Kind(r.PathValue("kind"))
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
	body, err := httpjson.ReadBody(w, r, MaxBody)
	if err != nil {
		httpjson.Refuse(w, err)
		return
	}
	var req settingsRequest
	if err := decode(body, &req); err != nil {
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalidBody, map[string]string{
			"detail": plainjson.Unreadable("the body", err),
		})
		return
	}
	var settable []string
	for _, q := range state.Requirements {
		if Settable(q) {
			settable = append(settable, q.Field)
		}
	}
	for field := range req.Values {
		if !slices.Contains(settable, field) {
			httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalidInput, map[string]string{
				"detail": strconv.Quote(field) + " is not a setting of " + string(kind) +
					" this route writes; a credential is saved on the integration's own form",
				"hint": "one of " + words.Or(settable),
			})
			return
		}
	}
	// THE REVISION THE CHANGE WAS PREPARED AT, as a body field or If-Match.
	expect := req.IfMatch
	if expect == "" {
		expect = strings.Trim(r.Header.Get("If-Match"), `"`)
	}
	s.writeInputs(w, r, fc, state, inputsRequest{IfMatch: expect, Summary: req.Summary,
		Values: req.Values})
}
