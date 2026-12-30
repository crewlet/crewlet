package setupapi

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/words"
)

// ModuleState is what a screen has to be told of a connection to an installed
// module, where it knows a built-in integration by its key.
type ModuleState struct {
	// Name is the module's under `modules`, which more connections than one
	// may be to.
	Name string `json:"name"`

	// Product is the one of its products the connection is to, and Base the connection
	// that one rests on. Both are empty for a connection to the module itself.
	Product string `json:"product,omitempty"`
	Base    string `json:"base,omitempty"`

	Version  string          `json:"version"`
	Title    string          `json:"title"`
	Category module.Category `json:"category"`

	// Announce is what a person does at the vendor once the connection is
	// made, with the address its events arrive at.
	Announce []setup.Step `json:"announce,omitempty"`

	// Kept are the values the engine keeps for the connection that nobody
	// typed, the secret a person pastes at the vendor among them.
	Kept []connection.Kept `json:"kept,omitempty"`

	// CanBe is what its app could also be for the company: its chat, its work tracker or its
	// knowledge base, where the company has not made it that already.
	CanBe []config.Use `json:"can_be,omitempty"`

	of *connection.Connection
}

// AgentState is what a screen has to be told of an agent at a connected module,
// beside what its form asks.
type AgentState struct {
	// Steps is what a person does at the vendor before the agent's form.
	Steps []setup.Step `json:"steps,omitempty"`

	// Announce is what they do there once the agent is on, with the address its
	// own events arrive at.
	Announce []setup.Step `json:"announce,omitempty"`

	// Kept are the values the engine keeps for the agent that nobody typed.
	Kept []connection.Kept `json:"kept,omitempty"`

	// TurnsOn is what a save of the agent's form turns it on with, of one that is off.
	TurnsOn *connection.TurnsOn `json:"turns_on,omitempty"`
}

// keysOf gives each address of reqs, the company's form of c, the agents whose own keys go
// there: c's, and those of the products that rest on it.
func (s *Service) keysOf(company *config.Company, roster *org.Organization, c *connection.Connection, reqs []setup.Requirement) {
	for i := range reqs {
		if reqs[i].Kind != setup.KindURL {
			continue
		}
		holders := c.KeysAt(c, reqs[i].Field, s.resolve)
		for _, name := range company.RestOn(c.Name) {
			if product, err := connection.Of(company, name); err == nil {
				holders = append(holders, product.KeysAt(c, reqs[i].Field, s.resolve)...)
			}
		}
		for role := range roster.AllRoles() {
			if role.IsAgent() && slices.Contains(holders, role.Handle()) {
				reqs[i].KeysOf = append(reqs[i].KeysOf, role.Name)
			}
		}
	}
}

// moduleSeats is every agent's own part of a connection, one that is off among
// them: its form is what turns it on. A module that has nothing for each agent
// has none.
func (s *Service) moduleSeats(roster *org.Organization, c *connection.Connection) []SeatState {
	if !c.EachAgent() {
		return nil
	}
	out := []SeatState{}
	for role := range roster.AllRoles() {
		if !role.IsAgent() {
			continue
		}
		handle := role.Handle()
		reqs := c.Requirements(handle, s.resolve)
		setup.FillEffective(reqs, s.resolve)
		state := SeatState{
			Handle: handle, Name: role.Name, Requirements: reqs, Enrolled: c.On(handle),
			Present:     slices.ContainsFunc(reqs, func(r setup.Requirement) bool { return r.Present }),
			Satisfied:   len(setup.Outstanding(reqs)) == 0,
			Detail:      c.ToFillIn(handle, s.resolve),
			InboundPath: c.Pasted(handle),
			Module: &AgentState{
				Steps: c.Steps(handle, s.resolve), Announce: c.Announce(handle, s.resolve), Kept: c.Kept(handle, s.resolve),
				TurnsOn: c.TurnsOn(handle),
			},
		}
		if !c.Made {
			// Nothing reads what an agent holds for an app the company is not
			// connected to.
			state.Satisfied, state.Detail = false, "Waiting for "+c.Module.Title+" to be connected"
		}
		if s.webhookBase != "" && state.InboundPath != "" {
			state.PublicURL = s.webhookBase + state.InboundPath
		}
		out = append(out, state)
	}
	return out
}

// vetted reports whether values may be saved for an agent of a module's: of what it signs
// in with, only what its vendor takes for it. It answers w where they may not.
//
// NOTHING IS SAVED THAT NOBODY COULD JUDGE, a vendor that is silent included. The next
// sync would find out what is wrong with it, and until a person saw to that the agent
// would work with it.
func (s *Service) vetted(w http.ResponseWriter, r *http.Request, state ToolState, seat string,
	values map[string]string, against []setup.Requirement) bool {

	if state.Module == nil || seat == "" || values[connection.OnField] == "false" {
		return true
	}
	typed := make(map[string]string, len(values))
	for field, value := range values {
		if i := slices.IndexFunc(against, func(r setup.Requirement) bool { return r.Field == field }); i >= 0 {
			if refused := against[i].Refusal(strings.TrimSpace(value)); refused != nil {
				refuseValue(w, refused)
				return false
			}
		}
		if resolved, missing := s.dereference(value); missing == "" {
			value = resolved
		}
		typed[field] = strings.TrimSpace(value)
	}
	ctx, cancel := context.WithTimeout(r.Context(), setup.VerifyBudget)
	defer cancel()
	field, verdict, err := state.Module.of.Vet(ctx, seat, typed, s.formValues(typed, against), s.resolve, s.means)
	status := http.StatusBadRequest
	switch {
	case errors.Is(err, setup.ErrUnusableInput):
		verdict = setup.Verdict{Summary: err.Error()}
	case refuseUnready(w, err):
		return false
	case err != nil:
		log.ErrorContext(r.Context(), "setup_probe_failed", "kind", state.Kind, "field", field, "seat", seat, "error", err.Error())
		httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeInternalError)
		return false
	case verdict.Outcome == setup.VerifyUnreachable:
		status = http.StatusBadGateway
	case verdict.Outcome != setup.VerifyRefused:
		return true
	}
	log.InfoContext(r.Context(), "setup_credential_refused", "kind", state.Kind, "field", field, "seat", seat,
		"outcome", string(verdict.Outcome), "said", verdict.Said, "by", attributionOf(r).Name, "operator", attributionOf(r).OperatorID)
	detail := map[string]string{"detail": inWords(verdict), "field": field}
	if link := linkOf(verdict); link != "" {
		detail["action_url"] = link
	}
	httpjson.FailWith(w, status, httpjson.CodeInvalidInput, detail)
	return false
}

// refuseUnready answers w for err where a module's program had not begun as whoever asked it
// stopped waiting: a 503 to ask again after, since nothing typed is at fault.
func refuseUnready(w http.ResponseWriter, err error) bool {
	run, _ := errors.AsType[*host.RunError](err)
	if !host.Unready(err) {
		return false
	}
	httpjson.UnavailableWith(w, httpjson.CodeModuleNotReady, 1, httpjson.Detail{"reason": run.Why})
	return true
}

// setAside keeps what an agent of a module's signs in with until its vendor has ended it,
// where values has another in its place. IT IS KEPT BEFORE THE OTHER IS SEALED
// ([setup.Submission.Before]): a save that fails after it leaves the agent with what it
// had, and nothing ends that.
func (s *Service) setAside(r *http.Request, state ToolState, seat string, values map[string]string) error {
	if state.Module == nil || seat == "" {
		return nil
	}
	pasted := make(map[string]string, len(values))
	for field, value := range values {
		pasted[field] = strings.TrimSpace(value)
	}
	name, value, err := state.Module.of.SetAside(seat, pasted, s.resolve)
	if err != nil {
		return &keepError{err}
	}
	if name == "" {
		return nil
	}
	if err := s.secrets.Set(r.Context(), name, value, authorOf(attributionOf(r)), secrets.SourceSetup, s.now()); err != nil {
		return &keepError{fmt.Errorf("nothing was saved, since what the agent signs in with now could not be kept until it is ended: %w", err)}
	}
	return nil
}

// keepError is why what an agent signs in with could not be set aside, so that nothing took
// its place.
type keepError struct{ error }

func (e *keepError) Unwrap() error { return e.error }

// inWords is a verdict as one text, for an answer that holds no more.
func inWords(v setup.Verdict) string {
	said := []string{v.Summary}
	for _, f := range v.Facts {
		said = append(said, f.Label+": "+strings.TrimRight(f.Value, ".")+".")
	}
	for _, w := range v.Warnings {
		said = append(said, w.Title, w.Action)
	}
	return strings.Join(slices.DeleteFunc(said, func(s string) bool { return s == "" }), " ")
}

// linkOf is where a verdict is put right, for an answer that holds one address beside its
// text. THE FIRST WARNING THAT NAMES ONE COUNTS: the text begins with that warning, and an
// answer with one button has one place to send a person to.
func linkOf(v setup.Verdict) string {
	for _, w := range v.Warnings {
		if w.ActionURL != "" {
			return w.ActionURL
		}
	}
	return ""
}

// left is what a teardown would have deleted with the connection, by name: what
// the engine kept for it, and all that is its agents'. named is the secrets among
// them, which work at the app until somebody revokes them there. The rest is in
// plain: what a check found, an ID say, which nobody needs to clean up by.
func (s ToolState) left() (named, plain []string) {
	if s.Module == nil {
		return nil, nil
	}
	add := func(kept []connection.Kept) {
		for _, k := range kept {
			switch {
			case !k.Present:
			// ONLY A VALUE THAT IS NEITHER SECRET NOR MADE IS ANSWERED ([connection.Kept]).
			case k.Value != "":
				plain = append(plain, k.SecretName)
			default:
				named = append(named, k.SecretName)
			}
		}
	}
	add(s.Module.Kept)
	for _, seat := range s.Seats {
		add(seat.Module.Kept)
		for _, r := range seat.Requirements {
			if r.SealedOnly && r.Present {
				named = append(named, r.SecretName)
			}
		}
	}
	return named, plain
}

// installed is the module the state is of a connection to, "" for a surface this
// build has itself: what every row about it carries ([integration.State.Module]).
//
// READ FROM THE SETTINGS A REQUEST WORKS ON, never asked of the engine: a node
// runs what was just saved a moment later, and a row that names no module is
// taken for a newer build's and never cleared.
func (s ToolState) installed() string {
	if s.Module == nil {
		return ""
	}
	return s.Module.Name
}

// ingress says who keeps the address the integration's events arrive at.
func (s ToolState) ingress() integration.Ingress {
	if s.Module != nil {
		return s.Module.of.Ingress()
	}
	return integration.IngressNone
}

// refuseUnread answers for a module this node has not read yet, which works
// again shortly.
func refuseUnread(w http.ResponseWriter, installed string) {
	httpjson.UnavailableWith(w, httpjson.CodeUnavailable, authz.RetryUndecidedSeconds, httpjson.Detail{
		"reason": "this node has not read the package of the module " + installed})
}

// refuseKind answers a name setup has nothing for: one the company neither
// connected nor installed, or a module this node has not read yet, which is no
// fault of the name.
func refuseKind(w http.ResponseWriter, company *config.Company, kind integration.Kind) {
	detail := "there is no integration called " + string(kind) + " to set up"
	if why := unoffered(company, string(kind)); why != "" {
		detail = why
	}
	var known []string
	for _, k := range integration.Kinds {
		known = append(known, string(k))
	}
	for _, name := range connection.Names(company) {
		if name == string(kind) {
			refuseUnread(w, company.ConnectionOf(name).Installed)
			return
		}
		known = append(known, name)
	}
	httpjson.FailWith(w, http.StatusNotFound, httpjson.CodeUnknownKind, map[string]string{
		"detail": detail,
		"hint":   "one of " + words.Or(known),
	})
}

// unoffered is why a product of an installed module can't be connected by its name, or ""
// for a name that is no product's ([config.Company.Connection]).
func unoffered(company *config.Company, name string) string {
	for _, installed := range slices.Sorted(maps.Keys(company.Modules)) {
		d, read := company.Module(installed)
		if !read || d.Product(name) == nil {
			continue
		}
		product := d.Product(name).Title
		switch at := company.Offering(name); {
		case len(at) > 0:
			return product + " can be connected at each of " + words.And(at) + ": connect it on the Products tab of the one it is for"
		case slices.ContainsFunc(company.Connections(), func(base string) bool {
			return company.ConnectionOf(base) == module.Ref{Installed: installed}
		}):
			return product + " is connected already, under another name"
		}
		return product + " works with a connection to " + d.Title + ", and there is none yet: set up " + installed + " first"
	}
	return ""
}
