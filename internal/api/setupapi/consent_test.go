package setupapi_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/setupapi"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/connection"
)

// fakeConsents signs in the kind "club" alone, recording who asked, and
// comes back to callback.
type fakeConsents struct {
	mu       sync.Mutex
	by       []iam.Actor
	id       uuid.UUID
	callback string
	// held are the kinds whose grant is held; unread answers every read an error.
	held   map[integration.Kind]bool
	unread bool
	// asked, where a case sets it, is run by a read before it answers.
	asked func()
}

func (f *fakeConsents) ConsentHeld(_ context.Context, kind integration.Kind) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.asked != nil {
		f.asked()
	}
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
	case "club":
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
	return setupapi.ConsentSignIn{ID: id, Kind: "club", Status: "approved", StartedAt: pinned,
		ExpiresAt: pinned.Add(15 * time.Minute)}, nil
}

func (f *fakeConsents) SignOutConsent(_ context.Context, kind integration.Kind, _ iam.Actor) (setupapi.ConsentSignOut, error) {
	if kind != "club" {
		return setupapi.ConsentSignOut{}, setupapi.ErrConsentNotSignedIn
	}
	return setupapi.ConsentSignOut{Kind: string(kind), Revocation: "shared", Said: "Crewlet deleted its copy."}, nil
}

// A CONSENT SIGN-IN IS STARTED, READ AND GIVEN UP THROUGH THE SETUP SURFACE: a
// start answers the address the browser goes to and records who asked; each
// engine refusal answers its own status and code; a sign-out says what the
// vendor was asked; and a surface wired with no consents answers 501.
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

	res := s.do(t, http.MethodPost, "/setup/integrations/club/consent", "{}", nil)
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
		{"nobodys", "unknown_kind", http.StatusNotFound},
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
	res = s.do(t, http.MethodDelete, "/setup/integrations/club/consent", "", nil)
	if got := decode(t, res); res.Code != http.StatusOK || got["revocation"] != "shared" {
		t.Errorf("a sign-out = %d %v", res.Code, got)
	}
	if res := s.do(t, http.MethodDelete, "/setup/integrations/nobodys/consent", "", nil); res.Code != http.StatusNotFound {
		t.Errorf("a sign-out nobody signed in to = %d", res.Code)
	}

	unwired := newSurface(t)
	if res := unwired.do(t, http.MethodPost, "/setup/integrations/club/consent", "{}", nil); res.Code != http.StatusNotImplemented ||
		!strings.Contains(res.Body.String(), "consent") {
		t.Errorf("an unwired start = %d %s", res.Code, res.Body)
	}
}

// clubSurface is a company connected to a club whose requests go out as whoever
// signed in there, on an engine whose sign-ins are consents.
func clubSurface(t *testing.T, consents *fakeConsents) *surface {
	t.Helper()
	s := newSurface(t)
	s.setup = newService(t, setupapi.Options{Config: s.config, Secrets: s.vault, Status: s.status,
		WebhookBase: fixtureWebhookBase, WebhookBaseKey: oneListener, Consents: consents,
		Now: func() time.Time { return pinned }})
	s.mux = http.NewServeMux()
	mount(t, s.mux, s.setup, s.config)
	s.seedDocument(t, strings.Replace(companyDoc, `"name": "Acme",`, `"name": "Acme",
	"modules": {"club": {"source": "ghcr.io/acme/crewlet-club", "version": "1.0.0", "digest": "`+clubDigest+`"}},
	"integrations": {"club": {"settings": {"client_id": "crewlet", "client_secret": "${CLUB_SECRET}"}}},`, 1))
	return s
}

// A CONSENT SIGN-IN READS AS THE GRANT THE ENGINE HOLDS: the requirement is
// present once the grant is held, and its check answers done, so a plan whose
// required sign-in is held moves on. Mutation: leave Present unset for a
// consent requirement, and the club's sign-in reads missing for ever.
func TestAConsentSignInReadsAsTheGrantTheEngineHolds(t *testing.T) {
	t.Parallel()
	fake := &fakeConsents{id: uuid.New(), held: map[integration.Kind]bool{}}
	s := clubSurface(t, fake)
	if r := requirementOf(t, s, "club", "token"); r["kind"] != "consent" || r["present"] != false {
		t.Fatalf("an unheld grant reads %v, want a sign-in not present", r)
	}
	fake.mu.Lock()
	fake.held["club"] = true
	fake.mu.Unlock()
	if r := requirementOf(t, s, "club", "token"); r["present"] != true {
		t.Fatalf("a held grant reads %v, want present", r)
	}
	res := s.do(t, http.MethodGet, "/setup/integrations/club/requirements/token/check", "", nil)
	if body := decode(t, res); res.Code != http.StatusOK || body["outcome"] != "done" {
		t.Errorf("the sign-in's check = %d %v, want done", res.Code, body)
	}
}

// rowIn is the club's sign-in row in a list of setup states.
func rowIn(t *testing.T, state map[string]any) map[string]any {
	t.Helper()
	rows, _ := state["requirements"].([]any)
	for _, r := range rows {
		if row, _ := r.(map[string]any); row["field"] == "token" {
			return row
		}
	}
	t.Fatalf("the state has no sign-in row: %v", state["requirements"])
	return nil
}

// EVERY ANSWER WITH A STATE SAYS THE SAME ABOUT WHO IS SIGNED IN: the list, which the
// dashboard's form is drawn from, the single read, and the answer to a save. A grant that is
// over is not held, and one nobody can read is null in all of them.
// Mutation: fill the consents in one of the reads alone, and the others say that nobody is.
func TestEveryAnswerSaysTheSameOfASignIn(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		consents *fakeConsents
		present  bool
		resolved any
	}{
		{"somebody is", &fakeConsents{held: map[integration.Kind]bool{"club": true}}, true, true},
		{"nobody is, or it ended", &fakeConsents{}, false, false},
		{"it cannot be read", &fakeConsents{unread: true}, false, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := clubSurface(t, c.consents)
			answers := map[string]map[string]any{"the single read": s.state(t, "club")}
			listed := decode(t, s.do(t, http.MethodGet, "/setup/integrations", "", nil))
			tools, _ := listed["tools"].([]any)
			for _, tool := range tools {
				if one, _ := tool.(map[string]any); one["key"] == "club" {
					answers["the list"] = one
				}
			}
			saved := s.do(t, http.MethodPost, "/setup/integrations/club/inputs",
				`{"values":{"client_id":"crewlet-2"}}`, nil)
			if saved.Code != http.StatusCreated {
				t.Fatalf("the save = %d %s", saved.Code, saved.Body)
			}
			answers["the answer to a save"], _ = decode(t, saved)["state"].(map[string]any)
			for _, by := range []string{"the single read", "the list", "the answer to a save"} {
				if row := rowIn(t, answers[by]); row["present"] != c.present || row["resolved"] != c.resolved {
					t.Errorf("%s has present %v, resolved %v, want %v, %v", by, row["present"], row["resolved"],
						c.present, c.resolved)
				}
			}
		})
	}
}

// A SIGN-IN THAT CANNOT BE READ IS NEVER "NOBODY SIGNED IN": the check answers
// unread, so the plan neither calls a held grant missing nor takes a run's
// word for it. Mutation: judge an unread grant as not present, and this
// answers missing; as unchecked, and this answers unchecked.
func TestASignInThatCannotBeReadIsUnread(t *testing.T) {
	t.Parallel()
	s := clubSurface(t, &fakeConsents{id: uuid.New(), unread: true})
	res := s.do(t, http.MethodGet, "/setup/integrations/club/requirements/token/check", "", nil)
	if body := decode(t, res); res.Code != http.StatusOK || body["outcome"] != "unread" {
		t.Errorf("an unread sign-in's check = %d %v, want unread", res.Code, body)
	}
}

// A SAVED VALUE THE ENGINE CANNOT READ IS STILL MISSING: the document names a
// variable that nothing holds, and the check says that it cannot be read.
// Mutation: judge a value by its being named alone, and this answers done.
func TestASavedValueTheEngineCannotReadIsMissing(t *testing.T) {
	t.Parallel()
	s := clubSurface(t, &fakeConsents{id: uuid.New()})
	res := s.do(t, http.MethodGet, "/setup/integrations/club/requirements/client_secret/check", "", nil)
	body := decode(t, res)
	if said, _ := body["said"].(string); body["outcome"] != "missing" || !strings.Contains(said, "cannot read it") {
		t.Errorf("an unreadable secret's check = %d %v, want missing, saying it cannot be read", res.Code, body)
	}
}

// AN APP OF THE COMPANY'S OWN IS SHOWN THE ENGINE'S REDIRECT ADDRESS: the
// callback a sign-in comes back to and the setting it is built on, and an
// engine nobody can reach answers it empty with the setting still named.
// Crewlet cannot read what the vendor has registered, so its check says so.
// Mutation: drop FillRedirects, and the address is never shown; answer the
// check done, and a plan takes an address nobody registered for registered.
func TestTheRedirectAddressIsTheEnginesCallback(t *testing.T) {
	t.Parallel()
	for _, callback := range []string{"https://hooks.example.com/webhooks/mcp-oauth", ""} {
		s := clubSurface(t, &fakeConsents{id: uuid.New(), callback: callback})
		at, _ := requirementOf(t, s, "club", connection.RedirectField)["redirect"].(map[string]any)
		if url, _ := at["url"].(string); url != callback || at["key"] != string(oneListener) {
			t.Errorf("the redirect address is %v, want %q on %s", at, callback, oneListener)
		}
		res := s.do(t, http.MethodGet, "/setup/integrations/club/requirements/"+connection.RedirectField+"/check", "", nil)
		if body := decode(t, res); body["outcome"] != "unchecked" {
			t.Errorf("the address's check = %d %v, want unchecked", res.Code, body)
		}
	}
}
