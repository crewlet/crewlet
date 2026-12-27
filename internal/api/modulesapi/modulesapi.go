// Package modulesapi serves `/modules`: the integrations a company installed
// beside the engine's own, and what one would ask for before it is.
//
// # Installing is a change of the settings
//
// Nothing here installs, updates or removes a module. A person looks one up
// (`POST /modules/look`) or hands a file over (`POST /modules`), reads what it
// asks for, and then changes `modules` in the company's settings through
// `/config`, under every rule a settings change is under.
//
// # Who decides
//
// The list is `config.read`, as the settings it is read from are. The other two
// are `config.write`: a look has the node dial an address the caller names, and
// a file is kept in the company's object store.
package modulesapi

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/operator"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/asks"
	"github.com/crewlet/crewlet/internal/module/modulekeep"
	"github.com/crewlet/crewlet/internal/module/pack"
)

var log = logging.Get("api.modules")

// Packages reads packages and takes one in ([modulekeep.Packages]).
type Packages interface {
	config.ModuleReader
	Look(ctx context.Context, address string) (config.Module, *module.Definition, error)
	Take(ctx context.Context, archive []byte) (config.Module, *module.Definition, error)
}

// Options wire the surface.
type Options struct {
	Packages Packages

	// Company is the company this node runs, nil while it runs none.
	Company func() *config.Company

	// Clock is the fleet's time every route is decided on.
	Clock fleettime.Clock
}

// Service is the surface.
type Service struct{ Options }

// New builds the surface, refusing a missing dependency by name.
func New(opts Options) (*Service, error) {
	if opts.Packages == nil || opts.Company == nil || opts.Clock.IsZero() {
		return nil, errors.New("modulesapi: Options.Packages, Options.Company and Options.Clock are required")
	}
	return &Service{opts}, nil
}

// Routes registers the surface.
func (s *Service) Routes(mux authz.Mux) error {
	router := authz.NewRouter(mux, authz.ContextGuard(authz.NoChart{}, s.Clock), s.Clock)
	write := authz.Policy{Action: authz.ActionConfigWrite}
	return errors.Join(
		router.Handle("GET /modules", authz.Policy{Action: authz.ActionConfigRead}, http.HandlerFunc(s.list)),
		router.Handle("POST /modules/look", write.Reading(), http.HandlerFunc(s.look)),
		router.Handle("POST /modules", write.Creating(), http.HandlerFunc(s.take)))
}

// Module is one version of a module, and how the settings name it.
type Module struct {
	// Name is what the company connects it by, and for one that is not
	// installed the name its author gave it.
	Name string `json:"name"`

	Title    string          `json:"title"`
	Summary  string          `json:"summary"`
	Category module.Category `json:"category"`

	// Source is empty for one added as a file.
	Source  string `json:"source"`
	Version string `json:"version"`
	Digest  string `json:"digest"`

	Asks asks.Asks `json:"asks"`

	// Connections is the name of every connection to it. It can't be removed
	// while it has one.
	Connections []string `json:"connections"`
}

func moduleOf(name string, m config.Module, d *module.Definition) Module {
	return Module{Name: name, Title: d.Title, Summary: d.Summary, Category: d.Category,
		Source: m.Source, Version: m.Version, Digest: m.Digest, Asks: asks.Of(d), Connections: []string{}}
}

// Installed is what the list answers, by name.
type Installed struct {
	Modules []Module `json:"modules"`
}

// Offer is a module that was looked up or handed over.
type Offer struct {
	Module Module `json:"module"`

	// Installed is the version installed under the same name, and null for
	// none.
	Installed *Module `json:"installed"`

	// New is what installing it asks for that Installed does not: everything,
	// where none is installed.
	New asks.Asks `json:"new"`

	// Reworded is what it tells agents in other words than Installed does,
	// which is shown and not asked about.
	Reworded []asks.Rewording `json:"reworded"`

	// Stale is every answer to Installed's form that this version doesn't
	// take. Each has to leave the settings in the change that installs it.
	Stale []Answer `json:"stale"`

	// Needed is what this version is the first to need, and nobody answered:
	// the module does not work until somebody has.
	Needed []Answer `json:"needed"`
}

// Answer is one answer to the form of a module, given for a connection to it.
type Answer struct {
	Connection string `json:"connection"`

	// Agent is the handle of the agent whose answer it is, and empty for the
	// company's own.
	Agent string `json:"agent"`

	Setting string `json:"setting"`
	Label   string `json:"label"`
}

func answersOf(all []config.Answer) []Answer {
	out := make([]Answer, 0, len(all))
	for _, a := range all {
		out = append(out, Answer{Connection: a.Connection, Agent: a.Agent, Setting: a.Setting, Label: a.Label})
	}
	return out
}

func (s *Service) list(w http.ResponseWriter, _ *http.Request) {
	httpjson.Write(w, http.StatusOK, Installed{Modules: s.installed()})
}

func (s *Service) installed() []Module {
	out := []Module{}
	company := s.Company()
	if company == nil {
		return out
	}
	for _, name := range slices.Sorted(maps.Keys(company.Modules)) {
		// A COMPANY THAT RUNS HAS EVERY DEFINITION, so none is missing.
		if d, ok := company.Module(name); ok {
			m := moduleOf(name, company.Modules[name], d)
			for _, connection := range company.Connections() {
				if cmp.Or(company.Integrations.Connections[connection].Module, connection) == name {
					m.Connections = append(m.Connections, connection)
				}
			}
			out = append(out, m)
		}
	}
	return out
}

// maxLook bounds the look's body, one address.
const maxLook = 4 << 10

func (s *Service) look(w http.ResponseWriter, r *http.Request) {
	raw, err := httpjson.ReadBody(w, r, maxLook)
	if err != nil {
		httpjson.Refuse(w, err)
		return
	}
	var body struct {
		Address string `json:"address"`

		// As is the name it would be installed under, instead of its own.
		As string `json:"as"`
	}
	if err = httpjson.DecodeStrict(raw, &body); err != nil {
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalidBody, map[string]string{"detail": err.Error()})
		return
	}
	m, d, err := s.Packages.Look(r.Context(), body.Address)
	s.answer(w, r, body.As, m, d, err)
}

func (s *Service) take(w http.ResponseWriter, r *http.Request) {
	archive, err := httpjson.ReadBody(w, r, pack.MaxArchive)
	if err != nil {
		httpjson.Refuse(w, err)
		return
	}
	m, d, err := s.Packages.Take(r.Context(), archive)
	s.answer(w, r, r.URL.Query().Get("as"), m, d, err)
}

// answer offers the module, measured against what is installed under the name
// as, or under its own.
func (s *Service) answer(w http.ResponseWriter, r *http.Request, as string, m config.Module, d *module.Definition, err error) {
	switch {
	case err == nil:
	case errors.Is(err, modulekeep.ErrNotKept):
		// THIS SIDE'S FAULT, not the package's: the file is sound, and the
		// same request does once the object store answers.
		if !operator.AnswerCondition(r.Context(), w, log, "module_not_kept", err, nil) {
			log.ErrorContext(r.Context(), "module_not_kept", "error", err)
			httpjson.UnavailableWith(w, httpjson.CodeUnavailable, retryAfter,
				httpjson.Detail{"reason": modulekeep.ErrNotKept.Error()})
		}
		return
	default:
		httpjson.FailWith(w, http.StatusUnprocessableEntity, httpjson.CodeModuleUnusable,
			map[string]string{"detail": err.Error()})
		return
	}
	name := cmp.Or(as, d.Name)
	offer := Offer{Module: moduleOf(name, m, d)}
	var stale, needed []config.Answer
	if company := s.Company(); company != nil {
		stale, needed = company.Refit(name, d)
	}
	offer.Stale, offer.Needed = answersOf(stale), answersOf(needed)
	var held asks.Asks
	for _, one := range s.installed() {
		if one.Name == name {
			offer.Installed, held = &one, one.Asks
		}
	}
	offer.New, offer.Reworded = offer.Module.Asks.Beyond(held), offer.Module.Asks.Reworded(held)
	httpjson.Write(w, http.StatusOK, offer)
}

// retryAfter is when to hand a file over again, in seconds: a bucket that
// refused a write is rarely back sooner.
const retryAfter = 10
