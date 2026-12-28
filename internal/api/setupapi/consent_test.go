package setupapi_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/setupapi"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
)

// fakeConsents signs in the kind "google_play" alone, recording who asked, and
// comes back to callback.
type fakeConsents struct {
	mu       sync.Mutex
	by       []iam.Actor
	id       uuid.UUID
	callback string
	// held are the kinds whose grant is held; unread answers every read an error.
	held   map[integration.Kind]bool
	unread bool
}

func (f *fakeConsents) ConsentHeld(_ context.Context, kind integration.Kind) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unread {
		return false, errors.New("the fleet store is away")
	}
	return f.held[kind], nil
}

func (f *fakeConsents) SignInCallback() string { return f.callback }

func (f *fakeConsents) StartConsent(_ context.Context, kind integration.Kind, by iam.Actor) (setupapi.ConsentSignIn, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.by = append(f.by, by)
	switch kind {
	case "google_play":
		return setupapi.ConsentSignIn{ID: f.id, Kind: string(kind), Status: "pending", StartedAt: pinned,
			ExpiresAt: pinned.Add(15 * time.Minute), AuthorizeURL: "https://accounts.example.com/auth?state=s"}, nil
	case "no_address":
		return setupapi.ConsentSignIn{}, fmt.Errorf("%w: set api.external_url", setupapi.ErrNoConsentAddress)
	case "turned_off":
		return setupapi.ConsentSignIn{}, &setupapi.ConsentRefusal{Status: http.StatusConflict,
			Detail: "the integration is turned off. Turn it on, then sign in"}
	}
	return setupapi.ConsentSignIn{}, setupapi.ErrNoConsent
}

func (f *fakeConsents) ConsentSignIn(_ context.Context, id uuid.UUID) (setupapi.ConsentSignIn, error) {
	if id != f.id {
		return setupapi.ConsentSignIn{}, setupapi.ErrNoConsentSignIn
	}
	return setupapi.ConsentSignIn{ID: id, Kind: "google_play", Status: "approved", StartedAt: pinned,
		ExpiresAt: pinned.Add(15 * time.Minute)}, nil
}

func (f *fakeConsents) SignOutConsent(_ context.Context, kind integration.Kind, _ iam.Actor) (setupapi.ConsentSignOut, error) {
	if kind != "google_play" {
		return setupapi.ConsentSignOut{}, setupapi.ErrConsentNotSignedIn
	}
	return setupapi.ConsentSignOut{Kind: string(kind), Revocation: "shared", Said: "Crewlet deleted its copy."}, nil
}

// A CONSENT SIGN-IN IS STARTED, READ AND GIVEN UP THROUGH THE SETUP SURFACE: a
// start answers the address the browser goes to and records who asked; each
// engine refusal answers its own status and code; a sign-out says what Google
// was asked; and a surface wired with no consents answers 501.
//
// Mutation: map the missing-address refusal to 503, or answer the start 200,
// and a case goes red.
func TestAConsentSignInIsStartedReadAndGivenUpThroughSetup(t *testing.T) {
	t.Parallel()
	fake := &fakeConsents{id: uuid.New()}
	s := newSurface(t)
	s.setup = newService(t, setupapi.Options{Config: s.config, Secrets: s.vault, Status: s.status,
		WebhookBase: fixtureWebhookBase, WebhookBaseKey: oneListener, Consents: fake,
		Now: func() time.Time { return pinned }})
	s.mux = http.NewServeMux()
	mount(t, s.mux, s.setup, s.config)

	res := s.do(t, http.MethodPost, "/setup/integrations/google_play/consent", "{}", nil)
	body := decode(t, res)
	if res.Code != http.StatusCreated || body["authorize_url"] != "https://accounts.example.com/auth?state=s" ||
		body["status"] != "pending" {
		t.Fatalf("a start = %d %v", res.Code, body)
	}
	if len(fake.by) != 1 || fake.by[0].Name == "" {
		t.Fatalf("the engine was told the start was by %+v", fake.by)
	}
	for _, c := range []struct {
		kind, code string
		status     int
	}{
		{"no_address", "no_external_url", http.StatusConflict},
		{"turned_off", "vendor_refused", http.StatusConflict},
		{"jira", "unknown_kind", http.StatusNotFound},
	} {
		res := s.do(t, http.MethodPost, "/setup/integrations/"+c.kind+"/consent", "{}", nil)
		if got := decode(t, res); res.Code != c.status || got["error"] != c.code {
			t.Errorf("a start of %s = %d %v, want %d %s", c.kind, res.Code, got, c.status, c.code)
		}
	}
	if res := s.do(t, http.MethodGet, "/setup/consent-sign-ins/"+fake.id.String(), "", nil); res.Code != http.StatusOK ||
		decode(t, res)["status"] != "approved" {
		t.Errorf("the poll = %d %s", res.Code, res.Body)
	}
	if res := s.do(t, http.MethodGet, "/setup/consent-sign-ins/"+uuid.NewString(), "", nil); res.Code != http.StatusNotFound {
		t.Errorf("a poll of an unknown sign-in = %d", res.Code)
	}
	res = s.do(t, http.MethodDelete, "/setup/integrations/google_play/consent", "", nil)
	if got := decode(t, res); res.Code != http.StatusOK || got["revocation"] != "shared" {
		t.Errorf("a sign-out = %d %v", res.Code, got)
	}
	if res := s.do(t, http.MethodDelete, "/setup/integrations/jira/consent", "", nil); res.Code != http.StatusNotFound {
		t.Errorf("a sign-out nobody signed in to = %d", res.Code)
	}

	unwired := newSurface(t)
	if res := unwired.do(t, http.MethodPost, "/setup/integrations/google_play/consent", "{}", nil); res.Code != http.StatusNotImplemented ||
		!strings.Contains(res.Body.String(), "consent") {
		t.Errorf("an unwired start = %d %s", res.Code, res.Body)
	}
}

// A CONSENT SIGN-IN READS AS THE GRANT THE ENGINE HOLDS: the requirement is
// present once the grant is held, and its check answers done, so a plan whose
// required sign-in is held moves on. Mutation: leave Present unset for a
// consent requirement, and Google Play's sign-in reads missing for ever.
func TestAConsentSignInReadsAsTheGrantTheEngineHolds(t *testing.T) {
	t.Parallel()
	fake := &fakeConsents{id: uuid.New(), held: map[integration.Kind]bool{}}
	s := newSurface(t)
	s.setup = newService(t, setupapi.Options{Config: s.config, Secrets: s.vault, Status: s.status,
		WebhookBase: fixtureWebhookBase, WebhookBaseKey: oneListener, Consents: fake,
		Now: func() time.Time { return pinned }})
	s.mux = http.NewServeMux()
	mount(t, s.mux, s.setup, s.config)
	s.seed(t)
	if r := requirementOf(t, s, "google_play", "google_sign_in"); r["present"] != false {
		t.Fatalf("an unheld grant reads %v, want not present", r)
	}
	fake.mu.Lock()
	fake.held[integration.KindGooglePlay] = true
	fake.mu.Unlock()
	if r := requirementOf(t, s, "google_play", "google_sign_in"); r["present"] != true {
		t.Fatalf("a held grant reads %v, want present", r)
	}
	res := s.do(t, http.MethodGet, "/setup/integrations/google_play/requirements/google_sign_in/check", "", nil)
	if body := decode(t, res); res.Code != http.StatusOK || body["outcome"] != "done" {
		t.Errorf("the sign-in's check = %d %v, want done", res.Code, body)
	}
}

// A SIGN-IN THAT CANNOT BE READ IS NEVER "NOBODY SIGNED IN": the check answers
// unread, so the plan neither calls a held grant missing nor takes a run's
// word for it. Mutation: judge an unread grant as not present, and this
// answers missing; as unchecked, and this answers unchecked.
func TestASignInThatCannotBeReadIsUnread(t *testing.T) {
	t.Parallel()
	fake := &fakeConsents{id: uuid.New(), unread: true}
	s := newSurface(t)
	s.setup = newService(t, setupapi.Options{Config: s.config, Secrets: s.vault, Status: s.status,
		WebhookBase: fixtureWebhookBase, WebhookBaseKey: oneListener, Consents: fake,
		Now: func() time.Time { return pinned }})
	s.mux = http.NewServeMux()
	mount(t, s.mux, s.setup, s.config)
	s.seed(t)
	res := s.do(t, http.MethodGet, "/setup/integrations/google_play/requirements/google_sign_in/check", "", nil)
	if body := decode(t, res); res.Code != http.StatusOK || body["outcome"] != "unread" {
		t.Errorf("an unread sign-in's check = %d %v, want unread", res.Code, body)
	}
}

// A CHECK'S CALLER IS THE GUARD'S ANSWER: one nobody vouched for is 401
// invalid_token and one this node could not read 503 identity_unavailable,
// each before the budget. Mutation: read the principal by hand again, and
// the anonymous caller is answered 403.
func TestACheckAnswersItsCallerAsTheGuardDoes(t *testing.T) {
	t.Parallel()
	s := newSurfaceSeeded(t)
	for _, c := range []struct {
		ctx    func(*http.Request) *http.Request
		status int
		code   string
	}{
		{func(r *http.Request) *http.Request { return r.WithContext(iam.WithAnonymous(r.Context())) },
			http.StatusUnauthorized, string(httpjson.CodeInvalidToken)},
		{func(r *http.Request) *http.Request {
			return r.WithContext(iam.WithUnresolved(r.Context(), errors.New("the store timed out")))
		}, http.StatusServiceUnavailable, string(httpjson.CodeIdentityUnavailable)},
	} {
		req := httptest.NewRequest(http.MethodGet, "/setup/integrations/jira/requirements/token/check", nil)
		req.SetPathValue("kind", "jira")
		req.SetPathValue("field", "token")
		rec := httptest.NewRecorder()
		s.setup.RequirementCheck(rec, c.ctx(req))
		if got := decode(t, rec); rec.Code != c.status || got["error"] != c.code {
			t.Errorf("the check answered %d %v, want %d %s", rec.Code, got, c.status, c.code)
		}
	}
}
