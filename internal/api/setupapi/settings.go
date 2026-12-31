package setupapi

import (
	"net/http"
	"slices"
	"strconv"

	"github.com/crewlet/crewlet/internal/api/httpjson"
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
	return r.Kind != setup.KindSecret && !r.Mintable && !r.Kind.AtVendor() && r.PrintedBy == ""
}

// settings serves the settings route: the inputs route's write, held to values
// [Settable] admits, so its verb (`setup.settings.write`) carries no
// credential and a person's assistant may prepare it for their approval.
func (s *Service) settings(w http.ResponseWriter, r *http.Request) {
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
				"detail": strconv.Quote(field) + " is not a setting of " + string(state.Kind) +
					" this route writes; a credential is saved on the integration's own form",
				"hint": "one of " + words.Or(settable),
			})
			return
		}
	}
	// THE AGENTS' KEYS FOLLOW THE ADDRESS, so another one is no plain setting while they have any.
	if at := s.takesKeys(req.Values, state.Requirements); at != nil {
		refuseValue(w, &setup.ValueError{Field: at.Field, ConfigPath: at.ConfigPath,
			Problem: "This address is where the agents' keys are sent. Change it on " + state.Module.Title + "'s page."})
		return
	}
	s.writeInputs(w, r, fc, state, inputsRequest{IfMatch: req.IfMatch, Summary: req.Summary,
		Values: req.Values})
}
