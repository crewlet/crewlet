// Package modulesapi serves `/modules`: the integrations a company installed
// beside the engine's own, and what one would ask for before it is.
//
// # Installing is a change of the settings
//
// Nothing here installs, updates or removes a module. A person looks one up
// (`POST /modules/look`), from the catalog or by its address, or hands a file over (`POST /modules`), reads what it
// asks for, and then changes `modules` in the company's settings through
// `/config`, under every rule a settings change is under.
//
// # Who decides
//
// What is read is `config.read`, as the settings it is read from are. The other two
// are `config.write`: a look has the node dial an address the caller names, and
// a file is kept in the company's object store.
package modulesapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/operator"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/asks"
	"github.com/crewlet/crewlet/internal/module/modulecatalog"
	"github.com/crewlet/crewlet/internal/module/modulekeep"
	"github.com/crewlet/crewlet/internal/module/pack"
	"github.com/crewlet/crewlet/internal/module/registry"
)

var log = logging.Get("api.modules")

// Packages reads packages and takes one in ([modulekeep.Packages]).
type Packages interface {
	config.ModuleReader
	Look(ctx context.Context, address string) (config.Module, *module.Definition, error)
	Take(ctx context.Context, archive []byte) (config.Module, *module.Definition, error)
	Page(ctx context.Context, m config.Module) (modulekeep.Page, error)
}

// Catalog lists what there is to install, and has what the page of one module shows
// beside that ([modulecatalog.Reader]).
type Catalog interface {
	Read(ctx context.Context) (modulecatalog.Listing, error)
	Details(ctx context.Context, of modulecatalog.Item) (*modulecatalog.Details, error)
	Logo(ctx context.Context, of modulecatalog.Item) (string, error)
}

// Options wire the surface.
type Options struct {
	Packages Packages
	Catalog  Catalog

	// Company is the company this node runs, nil while it runs none.
	Company func() *config.Company

	// Clock is the fleet's time every route is decided on.
	Clock fleettime.Clock
}

// Service is the surface.
type Service struct{ Options }

// New builds the surface, refusing a missing dependency by name.
func New(opts Options) (*Service, error) {
	if opts.Packages == nil || opts.Catalog == nil || opts.Company == nil || opts.Clock.IsZero() {
		return nil, errors.New("modulesapi: Options.Packages, Options.Catalog, Options.Company and Options.Clock are required")
	}
	return &Service{opts}, nil
}

// Routes registers the surface.
func (s *Service) Routes(mux authz.Mux) error {
	router := authz.NewRouter(mux, authz.ContextGuard(authz.NoChart{}, s.Clock), s.Clock)
	read, write := authz.Policy{Action: authz.ActionConfigRead}, authz.Policy{Action: authz.ActionConfigWrite}
	return errors.Join(
		router.Handle("GET /modules", read, http.HandlerFunc(s.list)),
		router.Handle("GET /modules/catalog", read, http.HandlerFunc(s.catalog)),
		router.Handle("GET /modules/catalog/{name}", read, http.HandlerFunc(s.details)),
		router.Handle("GET /modules/catalog/{name}/logo", read, http.HandlerFunc(s.logo)),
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

	Page
}

// Page is what a person is shown of a module beside what it asks for.
type Page struct {
	// Logo is an SVG file, somebody else's: shown as an image, never put
	// into a page.
	Logo string `json:"logo"`

	// Readme is Markdown, and Licence its licence's name.
	Readme  string `json:"readme"`
	Licence string `json:"licence"`
}

func (s *Service) moduleOf(ctx context.Context, name string, m config.Module, d *module.Definition) Module {
	out := Module{Name: name, Title: d.Title, Summary: d.Summary, Category: d.Category,
		Source: m.Source, Version: m.Version, Digest: m.Digest, Asks: asks.Of(d), Connections: []string{}}
	page, err := s.Packages.Page(ctx, m)
	if err != nil {
		// THE LIST STANDS WITHOUT ITS PICTURES: what is installed is what the
		// settings say, whether or not its package can be read just now.
		log.WarnContext(ctx, "module_page_unread", "module", name, "error", err)
		return out
	}
	out.Page = Page(page)
	return out
}

// Installed is what the list answers, by name.
type Installed struct {
	Modules []Module `json:"modules"`
}

// Offer is a module that was looked up or handed over.
type Offer struct {
	Module Module `json:"module"`

	// Publisher is who made it, by the catalog, whichever of the listed
	// versions it is. It is empty where the catalog doesn't have this package, and
	// null where this node can't ask it.
	Publisher *string `json:"publisher"`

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

	// Setting is the setting it answers, and empty for the connection's spending caps, which
	// stand under its `spend`.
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

func (s *Service) list(w http.ResponseWriter, r *http.Request) {
	httpjson.Write(w, http.StatusOK, Installed{Modules: s.installed(r.Context())})
}

func (s *Service) installed(ctx context.Context) []Module {
	out := []Module{}
	company := s.Company()
	if company == nil {
		return out
	}
	for _, name := range slices.Sorted(maps.Keys(company.Modules)) {
		// A COMPANY THAT RUNS HAS EVERY DEFINITION, so none is missing.
		if d, ok := company.Module(name); ok {
			m := s.moduleOf(ctx, name, company.Modules[name], d)
			for _, connection := range company.Connections() {
				if company.ConnectionOf(connection).Installed == name {
					m.Connections = append(m.Connections, connection)
				}
			}
			out = append(out, m)
		}
	}
	return out
}

// Shelf is what the catalog offers.
type Shelf struct {
	// Off is a node set to read no list.
	Off bool `json:"off"`

	// Problem is why there is no list, or why the one shown is not the
	// newest, and empty while neither is so.
	Problem string `json:"problem"`

	// ReadAt is when the list was read, null where none was.
	ReadAt *time.Time `json:"read_at"`

	Modules []Offered `json:"modules"`
}

// Offered is one module of the list.
type Offered struct {
	Name      string          `json:"name"`
	Title     string          `json:"title"`
	Summary   string          `json:"summary"`
	Category  module.Category `json:"category"`
	Publisher string          `json:"publisher"`

	// Products are what come with Newest.
	Products []modulecatalog.Product `json:"products"`

	// Logo is the digest of its logo, which has a route of its own.
	Logo string `json:"logo"`

	// Newest is the newest version this engine can run, and null where every
	// one needs a newer engine.
	Newest *modulecatalog.Release `json:"newest"`
}

func offeredOf(i modulecatalog.Item) Offered {
	o := Offered{Name: i.Name, Title: i.Title, Summary: i.Summary, Category: i.Category, Publisher: i.Publisher,
		Products: []modulecatalog.Product{}, Logo: i.Logo.Digest}
	if newest, ok := i.Newest(); ok {
		o.Newest, o.Products = &newest.Release, append(o.Products, newest.Products...)
	}
	return o
}

// OfferedPage is what the page of one module of the list shows: the whole of it, so that
// nobody puts two answers together that two nodes gave from two lists.
type OfferedPage struct {
	Offered

	// Readme is Markdown, and Licence its licence's name.
	Readme  string `json:"readme"`
	Licence string `json:"licence"`

	// Asks is what Newest asks for, and null where there is none.
	Asks *asks.Asks `json:"asks"`
}

// Logo is a module's logo.
type Logo struct {
	// Digest says which it is: the node that answers may have a newer list than the one
	// whose page asks.
	Digest string `json:"digest"`

	// Logo is an SVG file, somebody else's: shown as an image, never put into a page.
	Logo string `json:"logo"`
}

func (s *Service) catalog(w http.ResponseWriter, r *http.Request) {
	shelf := Shelf{Modules: []Offered{}}
	listing, err := s.Catalog.Read(r.Context())
	switch {
	case errors.Is(err, modulecatalog.ErrNone):
		shelf.Off = true
	case err != nil:
		shelf.Problem = err.Error()
	default:
		shelf.ReadAt = &listing.ReadAt
		if listing.Late != nil {
			shelf.Problem = listing.Late.Error()
		}
		for _, i := range listing.Modules {
			shelf.Modules = append(shelf.Modules, offeredOf(i))
		}
	}
	// A CATALOG THAT CAN'T BE READ is an answer: the page still adds a module
	// from an address or a file.
	httpjson.Write(w, http.StatusOK, shelf)
}

// item is the module of the list that the path names, and false where the answer was given.
func (s *Service) item(w http.ResponseWriter, r *http.Request) (modulecatalog.Item, bool) {
	listing, err := s.Catalog.Read(r.Context())
	if err != nil && !errors.Is(err, modulecatalog.ErrNone) {
		unread(w, err)
		return modulecatalog.Item{}, false
	}
	if listing.List != nil {
		if item, ok := listing.Module(r.PathValue("name")); ok {
			return item, true
		}
	}
	httpjson.Fail(w, http.StatusNotFound, httpjson.CodeNotFound)
	return modulecatalog.Item{}, false
}

// unread answers for a list, or a file of it, that can't be read just now. One the registry
// says it doesn't have is not there in ten seconds either, so nobody is told to wait for it.
func unread(w http.ResponseWriter, err error) {
	if errors.Is(err, registry.ErrNotFound) {
		httpjson.FailWith(w, http.StatusNotFound, httpjson.CodeNotFound, map[string]string{"detail": err.Error()})
		return
	}
	httpjson.UnavailableWith(w, httpjson.CodeUnavailable, retryAfter, httpjson.Detail{"detail": err.Error()})
}

func (s *Service) details(w http.ResponseWriter, r *http.Request) {
	item, ok := s.item(w, r)
	if !ok {
		return
	}
	d, err := s.Catalog.Details(r.Context(), item)
	if err != nil {
		unread(w, err)
		return
	}
	page := OfferedPage{Offered: offeredOf(item), Readme: d.Readme, Licence: d.Licence}
	if page.Newest != nil {
		page.Asks = d.Asks(page.Newest.Digest)
	}
	httpjson.Write(w, http.StatusOK, page)
}

func (s *Service) logo(w http.ResponseWriter, r *http.Request) {
	item, ok := s.item(w, r)
	if !ok {
		return
	}
	logo, err := s.Catalog.Logo(r.Context(), item)
	if err != nil {
		unread(w, err)
		return
	}
	httpjson.Write(w, http.StatusOK, Logo{Digest: item.Logo.Digest, Logo: logo})
}

// listed reads the package the catalog names by name, at its digest: what
// a registry has under the version since is not asked.
func (s *Service) listed(ctx context.Context, name string) (config.Module, *module.Definition, error) {
	listing, err := s.Catalog.Read(ctx)
	if err != nil {
		return config.Module{}, nil, err
	}
	item, ok := listing.Module(name)
	if !ok {
		return config.Module{}, nil, fmt.Errorf("the catalog has no module named %q", name)
	}
	v, ok := item.Newest()
	if !ok {
		return config.Module{}, nil, fmt.Errorf("every version of %s needs a newer engine", item.Title)
	}
	m := config.Module{Source: v.Source, Version: v.Version, Digest: v.Digest}
	d, err := s.Packages.Definition(ctx, name, m)
	return m, d, err
}

// publisher is [Offer.Publisher] of the package with that digest, which says of itself that
// it is the module named name.
func (s *Service) publisher(ctx context.Context, name, digest string) *string {
	listing, err := s.Catalog.Read(ctx)
	if err != nil {
		return nil // The Hub's page says why.
	}
	var nobody string
	item, ok := listing.Module(name)
	if !ok {
		return &nobody
	}
	if slices.ContainsFunc(item.Releases, func(o modulecatalog.Offer) bool { return o.Digest == digest }) {
		return &item.Publisher
	}
	// The list has only what it offers; an older version is in the details.
	details, err := s.Catalog.Details(ctx, item)
	switch {
	case err != nil:
		log.WarnContext(ctx, "module_details_unread", "module", name, "error", err)
		return nil
	case slices.ContainsFunc(details.Versions, func(v modulecatalog.Version) bool { return v.Digest == digest }):
		return &item.Publisher
	}
	return &nobody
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
		Name    string `json:"name"`

		// As is the name it would be installed under, instead of its own.
		As string `json:"as"`
	}
	if err = httpjson.DecodeStrict(raw, &body); err != nil {
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalidBody, map[string]string{"detail": err.Error()})
		return
	}
	if (body.Address == "") == (body.Name == "") {
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalidBody,
			map[string]string{"detail": "give a package's address, or the name of a module in the catalog"})
		return
	}
	from, what := s.Packages.Look, body.Address
	if body.Name != "" {
		from, what = s.listed, body.Name
	}
	m, d, err := from(r.Context(), what)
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
	offer := Offer{Module: s.moduleOf(r.Context(), name, m, d), Publisher: s.publisher(r.Context(), d.Name, m.Digest)}
	var stale, needed []config.Answer
	if company := s.Company(); company != nil {
		stale, needed = company.Refit(name, d)
	}
	offer.Stale, offer.Needed = answersOf(stale), answersOf(needed)
	var held asks.Asks
	for _, one := range s.installed(r.Context()) {
		if one.Name == name {
			offer.Installed, held = &one, one.Asks
		}
	}
	offer.New, offer.Reworded = offer.Module.Asks.Beyond(held), offer.Module.Asks.Reworded(held)
	httpjson.Write(w, http.StatusOK, offer)
}

// retryAfter is when to hand a file over again, or ask for one of the catalog's, in seconds:
// a bucket or a registry that is away is rarely back sooner.
const retryAfter = 10
