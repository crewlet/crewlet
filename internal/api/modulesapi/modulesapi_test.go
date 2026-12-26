package modulesapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	"github.com/crewlet/crewlet/internal/module/modulekeep"
	"github.com/crewlet/crewlet/internal/module/registry"
)

const digest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// packages has one module, published and as a file, or an error in its place.
type packages struct {
	definition *module.Definition
	err        error
	asked      string
}

func (p *packages) Definition(context.Context, string, config.Module) (*module.Definition, error) {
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
	s, err := modulesapi.New(modulesapi.Options{Packages: p, Clock: fleettime.New(nil, nil),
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
	c, err := config.ParseCompanyDocument([]byte("name: Acme\nmodules:\n  tracker: {version: 1.4.0, digest: \"" + digest + "\"}\n"))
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
	for _, route := range []string{"GET /modules", "POST /modules/look", "POST /modules"} {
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
