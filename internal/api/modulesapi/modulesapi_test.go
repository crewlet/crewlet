package modulesapi_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/modulesapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/asks"
	"github.com/crewlet/crewlet/internal/module/modulecatalog"
	"github.com/crewlet/crewlet/internal/module/modulekeep"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/module/registry"
)

const digest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// packages has one module, published and as a file, or an error in its place.
type packages struct {
	definition *module.Definition
	err        error
	asked      string

	listing    modulecatalog.Listing
	catalogErr error
	details    modulecatalog.Details
	filesErr   error
	pinned     config.Module
	pageErr    error
}

func (p *packages) Page(context.Context, config.Module) (modulekeep.Page, error) {
	if p.pageErr != nil {
		return modulekeep.Page{}, p.pageErr
	}
	return modulekeep.Page{Logo: "<svg/>", Readme: "# Tracker", Licence: "MIT"}, nil
}

// Read answers as the reader does, which has a list or a reason why not.
func (p *packages) Read(context.Context) (modulecatalog.Listing, error) {
	if p.listing.List == nil {
		return modulecatalog.Listing{}, cmp.Or(p.catalogErr, modulecatalog.ErrNone)
	}
	return p.listing, p.catalogErr
}

func (p *packages) Details(context.Context, modulecatalog.Item) (*modulecatalog.Details, error) {
	return &p.details, p.filesErr
}

func (p *packages) Logo(_ context.Context, of modulecatalog.Item) (string, error) {
	return "<svg>" + of.Logo.Digest + "</svg>", p.filesErr
}

func (p *packages) Definition(_ context.Context, _ string, m config.Module) (*module.Definition, error) {
	p.pinned = m
	return p.definition, p.err
}

func (p *packages) Look(_ context.Context, address string) (config.Module, *module.Definition, error) {
	p.asked = address
	return config.Module{Source: "ghcr.io/acme/tracker", Version: p.definition.Version, Digest: digest}, p.definition, p.err
}

func (p *packages) Take(_ context.Context, archive []byte) (config.Module, *module.Definition, error) {
	p.asked = string(archive)
	return config.Module{Version: p.definition.Version, Digest: digest}, p.definition, p.err
}

// ask sends one request as a caller with every grant, or as one with none.
func ask(t *testing.T, p *packages, company *config.Company, grants []iam.Grant, route, body string, into any) *httptest.ResponseRecorder {
	t.Helper()
	return askSignedIn(t, p, company, grants, time.Hour, route, body, into)
}

// askSignedIn is [ask] by a caller whose sign-in is fresh for that much longer.
func askSignedIn(t *testing.T, p *packages, company *config.Company, grants []iam.Grant, fresh time.Duration, route, body string, into any) *httptest.ResponseRecorder {
	t.Helper()
	s, err := modulesapi.New(modulesapi.Options{Packages: p, Catalog: p, Clock: fleettime.New(nil, nil),
		Company: func() *config.Company { return company }})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	if err := s.Routes(mux); err != nil {
		t.Fatal(err)
	}
	method, path, _ := strings.Cut(route, " ")
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	caller := iam.Principal{ID: uuid.NewSHA1(auth.TokenNamespace, []byte("ops")), Login: iam.TokenLogin("ops"),
		Kind: iam.KindMachine, Stage: iam.StageActive, Grants: grants,
		ReauthAt: fleettime.New(nil, nil).LapseIn(fresh)}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r.WithContext(iam.WithPrincipal(r.Context(), caller)))
	if into != nil {
		if err := json.NewDecoder(bytes.NewReader(w.Body.Bytes())).Decode(into); err != nil {
			t.Fatalf("%s answers %d %s: %v", route, w.Code, w.Body, err)
		}
	}
	return w
}

func tracker(t *testing.T, edits ...string) *module.Definition {
	t.Helper()
	file, err := os.ReadFile("../../module/testdata/tracker.yaml")
	if err != nil {
		t.Fatal(err)
	}
	d, err := module.Parse([]byte(strings.NewReplacer(edits...).Replace(string(file))))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func running(t *testing.T, p *packages) *config.Company {
	t.Helper()
	c, err := config.ParseCompanyDocument([]byte("name: Acme\nmodules:\n  tracker: {version: 1.4.0, digest: \"" + digest + "\"}\n" +
		"integrations: {tracker: {settings: {workspace: acme}}}\n" +
		"roles: [{name: Ana, handle: ana, integrations: {tracker: {settings: {nickname: A}}}}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.AttachModules(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	return c
}

// WHAT IS NEW IS MEASURED AGAINST WHAT RUNS: everything where nothing does.
func TestAnOfferSaysWhatIsNew(t *testing.T) {
	t.Parallel()
	was := &packages{definition: tracker(t)}
	next := &packages{definition: tracker(t, "version: 1.4.0", "version: 1.5.0", "files-eu", "files-de")}
	var offer modulesapi.Offer
	if w := ask(t, next, nil, iam.AllGrants, "POST /modules/look", `{"address":"ghcr.io/acme/tracker"}`, &offer); w.Code != http.StatusOK ||
		next.asked != "ghcr.io/acme/tracker" || offer.Installed != nil || offer.Module.Version != "1.5.0" ||
		len(offer.New.Hosts) != len(offer.Module.Asks.Hosts) || len(offer.New.Tools) != 3 {
		t.Errorf("with none installed it answers %d %s", w.Code, w.Body)
	}
	if w := ask(t, next, running(t, was), iam.AllGrants, "POST /modules", "the archive", &offer); w.Code != http.StatusOK ||
		next.asked != "the archive" || offer.Module.Source != "" || offer.Installed == nil || offer.Installed.Version != "1.4.0" ||
		len(offer.New.Hosts) != 1 || offer.New.Hosts[0] != "files-de.example.com" || len(offer.New.Tools) != 0 {
		t.Errorf("over 1.4.0 it answers %d %s", w.Code, w.Body)
	}
	var installed modulesapi.Installed
	if w := ask(t, next, running(t, was), iam.AllGrants, "GET /modules", "", &installed); len(installed.Modules) != 1 ||
		installed.Modules[0].Name != "tracker" || installed.Modules[0].Digest != digest {
		t.Errorf("the list answers %d %s", w.Code, w.Body)
	}
	if w := ask(t, next, nil, iam.AllGrants, "GET /modules", "", nil); strings.TrimSpace(w.Body.String()) != `{"modules":[]}` {
		t.Errorf("a node with no company lists %s", w.Body)
	}
}

// A MODULE IS CONNECTED WHERE A PRODUCT OF IT IS, so nobody is offered to remove it.
func TestAModuleIsListedWithItsProductsConnections(t *testing.T) {
	t.Parallel()
	d, err := module.ParseAll(moduletest.Unbundled(moduletest.Suite()))
	if err != nil {
		t.Fatal(err)
	}
	p := &packages{definition: d}
	company, err := config.ParseCompanyDocument([]byte("name: Acme\nmodules:\n  suite: {version: 1.0.0, digest: \"" + digest + "\"}\n" +
		"integrations: {suite: {}, ads_eu: {base: suite, product: suite_ads}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := company.AttachModules(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	var installed modulesapi.Installed
	if w := ask(t, p, company, iam.AllGrants, "GET /modules", "", &installed); len(installed.Modules) != 1 ||
		!slices.Equal(installed.Modules[0].Connections, []string{"ads_eu", "suite"}) {
		t.Errorf("the list answers %d %s", w.Code, w.Body)
	}
}

// WHAT BECOMES OF THE ANSWERS is said before the change, for whichever name the
// module is installed under.
func TestAnOfferSaysWhichAnswersItDropsAndNeeds(t *testing.T) {
	t.Parallel()
	company, err := config.ParseCompanyDocument([]byte("name: Acme\nmodules:\n  second: {version: 1.4.0, digest: \"" + digest + "\"}\n" +
		"integrations: {second: {settings: {workspace: acme}}, other: {module: second}}\n" +
		"roles: [{name: Ana, handle: ana, integrations: {second: {settings: {nickname: A}}}}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := company.AttachModules(t.Context(), &packages{definition: tracker(t)}); err != nil {
		t.Fatal(err)
	}
	next := &packages{definition: tracker(t, "version: 1.4.0", "version: 2.0.0", "nickname", "alias", "api_key", "api_token")}
	stale := modulesapi.Answer{Connection: "second", Agent: "ana", Setting: "nickname", Label: "Name in the tracker"}
	needed := modulesapi.Answer{Connection: "second", Setting: "api_token", Label: "API key"}
	others := needed
	others.Connection = "other"
	for route, body := range map[string]string{
		"POST /modules/look":      `{"address":"ghcr.io/acme/tracker","as":"second"}`,
		"POST /modules?as=second": "the archive",
	} {
		var offer modulesapi.Offer
		w := ask(t, next, company, iam.AllGrants, route, body, &offer)
		if w.Code != http.StatusOK || offer.Module.Name != "second" || offer.Installed == nil ||
			!slices.Equal(offer.Stale, []modulesapi.Answer{stale}) || !slices.Equal(offer.Needed, []modulesapi.Answer{others, needed}) {
			t.Errorf("%s answers %d %s", route, w.Code, w.Body)
		}
	}
	var installed modulesapi.Installed
	if w := ask(t, next, company, iam.AllGrants, "GET /modules", "", &installed); len(installed.Modules) != 1 ||
		!slices.Equal(installed.Modules[0].Connections, []string{"other", "second"}) {
		t.Errorf("the list answers %d %s", w.Code, w.Body)
	}
	if w := ask(t, next, company, iam.AllGrants, "POST /modules", "the archive", nil); !strings.Contains(w.Body.String(), `"stale":[],"needed":[]`) {
		t.Errorf("under its own name it answers %s", w.Body)
	}
}

// A MODULE THAT CAN'T BE HAD is the request's to change, and a store that did
// not take one is worth sending again.
func TestARefusalSaysWhoseItIs(t *testing.T) {
	t.Parallel()
	d := tracker(t)
	for name, tc := range map[string]struct {
		err    error
		status int
		says   string
	}{
		"nobody published it": {registry.ErrNotFound, http.StatusUnprocessableEntity, "no such public package"},
		"the store is away":   {errors.Join(modulekeep.ErrNotKept, errors.New("dial 10.0.0.7")), http.StatusServiceUnavailable, "did not take"},
	} {
		w := ask(t, &packages{definition: d, err: tc.err}, nil, iam.AllGrants, "POST /modules", "x", nil)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.says) || strings.Contains(w.Body.String(), "10.0.0.7") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
}

func TestOnlyWhoChangesTheSettingsLooksAModuleUp(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"GET /modules", "GET /modules/catalog", "GET /modules/catalog/tracker", "GET /modules/catalog/tracker/logo",
		"POST /modules/look", "POST /modules"} {
		p := &packages{definition: tracker(t)}
		if w := ask(t, p, nil, nil, route, `{"address":"ghcr.io/acme/tracker"}`, nil); w.Code != http.StatusForbidden || p.asked != "" {
			t.Errorf("%s answers a caller with no grant %d %s", route, w.Code, w.Body)
		}
	}

	// LOOKING IS THE FIRST HALF OF A CHANGE, so it asks for the sign-in a
	// change asks for, and reading what is installed doesn't.
	p := &packages{definition: tracker(t)}
	if w := askSignedIn(t, p, nil, iam.AllGrants, -time.Hour, "POST /modules/look",
		`{"address":"ghcr.io/acme/tracker"}`, nil); w.Code < 400 || p.asked != "" {
		t.Errorf("a look on an old sign-in answers %d %s", w.Code, w.Body)
	}
	if w := askSignedIn(t, p, nil, iam.AllGrants, -time.Hour, "GET /modules", "", nil); w.Code != http.StatusOK {
		t.Errorf("the list on an old sign-in answers %d %s", w.Code, w.Body)
	}
}

// A PACKAGE THAT CAN'T BE READ takes the picture off the list, never the module.
func TestAnInstalledModuleIsListedWithoutItsPackage(t *testing.T) {
	t.Parallel()
	p := &packages{definition: tracker(t)}
	c := running(t, p)
	var installed modulesapi.Installed
	ask(t, p, c, iam.AllGrants, "GET /modules", "", &installed)
	if got := installed.Modules[0]; got.Logo != "<svg/>" || got.Readme != "# Tracker" || got.Licence != "MIT" {
		t.Errorf("its page is %+v", got.Page)
	}
	p.pageErr = errors.New("the object store is away")
	if w := ask(t, p, c, iam.AllGrants, "GET /modules", "", &installed); w.Code != http.StatusOK ||
		len(installed.Modules) != 1 || installed.Modules[0].Title == "" || installed.Modules[0].Logo != "" {
		t.Errorf("without its package the list answers %d %s", w.Code, w.Body)
	}
}

// WHAT THE LIST NAMES IS INSTALLED BY ITS DIGEST, never by asking the registry
// what has that version now.
func TestAModuleOfTheCatalogIsTakenAtItsDigest(t *testing.T) {
	t.Parallel()
	read := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	item := modulecatalog.Item{Name: "tracker", Title: "Acme Tracker", Publisher: "Acme", Releases: []modulecatalog.Offer{
		{Release: modulecatalog.Release{Version: "2.0.0", Source: "ghcr.io/acme/tracker", Digest: "sha256:newer", Format: module.Format + 1}},
		{Release: modulecatalog.Release{Version: "1.4.0", Source: "ghcr.io/acme/tracker", Digest: digest, Format: module.Format}}}}
	p := &packages{definition: tracker(t), listing: modulecatalog.Listing{ReadAt: read, Late: errors.New("the registry is away"),
		List: &modulecatalog.List{Modules: []modulecatalog.Item{item}}}}

	var shelf modulesapi.Shelf
	w := ask(t, p, nil, iam.AllGrants, "GET /modules/catalog", "", &shelf)
	if len(shelf.Modules) != 1 || shelf.Modules[0].Newest == nil || shelf.Modules[0].Newest.Version != "1.4.0" ||
		shelf.Off || shelf.Problem != "the registry is away" || !shelf.ReadAt.Equal(read) {
		t.Errorf("the catalog answers %d %s", w.Code, w.Body)
	}
	var offer modulesapi.Offer
	want := config.Module{Source: "ghcr.io/acme/tracker", Version: "1.4.0", Digest: digest}
	if w = ask(t, p, nil, iam.AllGrants, "POST /modules/look", `{"name":"tracker"}`, &offer); p.pinned != want ||
		p.asked != "" || offer.Module.Digest != digest || offer.Module.Source != want.Source {
		t.Errorf("a look by name answers %d %s, having read %+v", w.Code, w.Body, p.pinned)
	}
	for body, status := range map[string]int{`{"name":"other"}`: http.StatusUnprocessableEntity, `{}`: http.StatusBadRequest,
		`{"name":"tracker","address":"ghcr.io/acme/tracker"}`: http.StatusBadRequest} {
		if w = ask(t, p, nil, iam.AllGrants, "POST /modules/look", body, nil); w.Code != status {
			t.Errorf("%s answers %d %s, want %d", body, w.Code, w.Body, status)
		}
	}
}

// WHO MADE A PACKAGE is the list's word on its digest, whichever listed version it is and
// however it was asked for. Mutation: ask after the newest version alone and this is red.
func TestAnOfferSaysWhoMadeIt(t *testing.T) {
	t.Parallel()
	listing := func(digests ...string) modulecatalog.Listing {
		item := modulecatalog.Item{Name: "tracker", Publisher: "Acme"}
		for i, d := range digests {
			item.Releases = append(item.Releases, modulecatalog.Offer{Release: modulecatalog.Release{Version: fmt.Sprintf("%d.0.0", 9-i), Digest: d, Format: module.Format}})
		}
		return modulecatalog.Listing{List: &modulecatalog.List{Modules: []modulecatalog.Item{item}}}
	}
	older := modulecatalog.Details{Versions: []modulecatalog.Version{{Release: modulecatalog.Release{Version: "1.0.0", Digest: digest}}}}
	for name, tc := range map[string]struct {
		packages packages
		want     string
	}{
		"the newest listed":       {packages{listing: listing(digest)}, `"publisher":"Acme"`},
		"another that is offered": {packages{listing: listing("sha256:newer", digest), filesErr: errors.New("away")}, `"publisher":"Acme"`},
		"an older one":            {packages{listing: listing("sha256:newer"), details: older}, `"publisher":"Acme"`},
		"one that isn't listed":   {packages{listing: listing("sha256:newer")}, `"publisher":""`},
		"a module nobody listed":  {packages{listing: modulecatalog.Listing{List: &modulecatalog.List{}}, filesErr: errors.New("away")}, `"publisher":""`},
		"no details to ask":       {packages{listing: listing("sha256:newer"), filesErr: errors.New("away")}, `"publisher":null`},
		"no list to ask":          {packages{catalogErr: modulecatalog.ErrSignature}, `"publisher":null`},
	} {
		tc.packages.definition = tracker(t)
		for route, body := range map[string]string{"POST /modules/look": `{"address":"ghcr.io/acme/tracker"}`, "POST /modules": "the archive"} {
			if w := ask(t, &tc.packages, nil, iam.AllGrants, route, body, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), tc.want) {
				t.Errorf("%s, by %s: want %s in %d %s", name, route, tc.want, w.Code, w.Body)
			}
		}
	}
}

// A MODULE'S OWN PAGE IS ONE ANSWER, with all that its tile had, and asks for the version
// this engine is offered.
func TestTheCatalogsPageOfAModule(t *testing.T) {
	t.Parallel()
	wants := asks.Of(tracker(t))
	release := modulecatalog.Release{Version: "1.4.0", Digest: digest, Format: module.Format}
	newer := modulecatalog.Release{Version: "2.0.0", Digest: "sha256:newer", Format: module.Format + 1}
	p := &packages{details: modulecatalog.Details{Readme: "# Tracker", Licence: "MIT", Versions: []modulecatalog.Version{
		{Release: newer, Asks: &asks.Asks{Hosts: []string{"newer.example.com"}}}, {Release: release, Asks: &wants}}}}
	item := modulecatalog.Item{Name: "tracker", Title: "Acme Tracker", Publisher: "Acme", Logo: modulecatalog.File{Digest: "sha256:logo"},
		Releases: []modulecatalog.Offer{{Release: newer, Products: []modulecatalog.Product{{Title: "Newer"}}}, {Release: release, Products: []modulecatalog.Product{{Title: "Forms"}}}}}
	p.listing = modulecatalog.Listing{List: &modulecatalog.List{Modules: []modulecatalog.Item{item, {Name: "ahead", Releases: item.Releases[:1]}}}}

	var page modulesapi.OfferedPage
	if w := ask(t, p, nil, iam.AllGrants, "GET /modules/catalog/tracker", "", &page); page.Title != "Acme Tracker" || page.Publisher != "Acme" ||
		page.Newest == nil || *page.Newest != release || page.Readme != "# Tracker" || page.Licence != "MIT" || page.Asks == nil ||
		!slices.Equal(page.Asks.Hosts, wants.Hosts) || len(page.Products) != 1 || page.Products[0].Title != "Forms" {
		t.Errorf("its page answers %d %s", w.Code, w.Body)
	}
	if w := ask(t, p, nil, iam.AllGrants, "GET /modules/catalog/ahead", "", nil); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `"newest":null`) || !strings.Contains(w.Body.String(), `"asks":null`) || !strings.Contains(w.Body.String(), `"products":[]`) {
		t.Errorf("one that needs a newer engine answers %d %s", w.Code, w.Body)
	}
	var logo modulesapi.Logo
	if w := ask(t, p, nil, iam.AllGrants, "GET /modules/catalog/tracker/logo", "", &logo); logo.Logo != "<svg>sha256:logo</svg>" || logo.Digest != "sha256:logo" ||
		w.Header().Get("Content-Type") != "application/json" {
		t.Errorf("its logo answers %d %s as %s", w.Code, w.Body, w.Header().Get("Content-Type"))
	}
	for _, path := range []string{"", "/logo"} {
		for name, tc := range map[string]struct {
			of     *packages
			named  string
			status int
			says   string
		}{
			"nobody lists":           {p, "notes", http.StatusNotFound, "not_found"},
			"of a node with no list": {&packages{}, "tracker", http.StatusNotFound, "not_found"},
			"of a list unread":       {&packages{catalogErr: modulecatalog.ErrSignature}, "tracker", http.StatusServiceUnavailable, "isn't signed by a key"},
			"whose files are gone":   {&packages{listing: p.listing, filesErr: registry.ErrNotFound}, "tracker", http.StatusNotFound, "no such public package"},
			"whose files are unread": {&packages{listing: p.listing, filesErr: errors.New("the registry is away")}, "tracker", http.StatusServiceUnavailable, "registry is away"},
		} {
			if w := ask(t, tc.of, nil, iam.AllGrants, "GET /modules/catalog/"+tc.named+path, "", nil); w.Code != tc.status || !strings.Contains(w.Body.String(), tc.says) {
				t.Errorf("one %s at %q answers %d %s", name, path, w.Code, w.Body)
			}
		}
	}
}

// NO LIST IS AN ANSWER, saying whether one was asked for.
func TestANodeWithoutAListStillAnswers(t *testing.T) {
	t.Parallel()
	for want, err := range map[string]error{
		`{"off":true,"problem":"","read_at":null,"modules":[]}`:                                            modulecatalog.ErrNone,
		`{"off":false,"problem":"` + modulecatalog.ErrSignature.Error() + `","read_at":null,"modules":[]}`: modulecatalog.ErrSignature,
	} {
		w := ask(t, &packages{catalogErr: err}, nil, iam.AllGrants, "GET /modules/catalog", "", nil)
		if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != want {
			t.Errorf("%v answers %d %s, want %s", err, w.Code, w.Body, want)
		}
	}
}
