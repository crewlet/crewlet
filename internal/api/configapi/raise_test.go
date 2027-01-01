package configapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth/authtest"
	"github.com/crewlet/crewlet/internal/api/configapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// raiseDoc is a company with SSH connected and the SRE on it at Read.
const raiseDoc = `{
  "name": "Acme",
  "providers": {"sandbox": {"fake": true}, "llm": {"zulu": {"model": "claude-sonnet-5"}}},
  "integrations": {"ssh": {"enabled": true,
    "provisioning": {"certificate_authority": "${SSH_CERTIFICATE_AUTHORITY}"},
    "hosts": [{"id": "web-1", "address": "web-1.example.com",
      "host_keys": ["ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDtqJ7zOtqQtYqOo0CpvDXNlMhV3HeJDpjrASKGLWdop"],
      "users": {"read": "crewlet-read", "operate": "crewlet-ops"}}]}},
  "roles": [
    {"name": "SRE", "handle": "sre", "llm": "zulu",
     "integrations": {"ssh": {"enabled": true, "level": "read", "hosts": ["web-1"]}}},
    {"name": "Owner", "handle": "owner", "kind": "human"}
  ]
}`

// adminToken is an administrator's machine token, fresh: everything a person
// at a keyboard is, but present.
func adminToken() iam.Principal {
	return iam.Principal{ID: uuid.New(), Login: iam.TokenLogin("ci"), Kind: iam.KindPerson,
		Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantAdmin},
		ReauthAt: fleettime.New(nil, nil).LapseIn(time.Hour), Via: iam.MachineTokenPrefix + "ci"}
}

// adminPerson is an administrator at a keyboard, inside the step-up window.
func adminPerson() iam.Principal {
	return iam.Principal{ID: uuid.New(), Login: "ana.admin", Kind: iam.KindPerson,
		Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantAdmin},
		ReauthAt: fleettime.New(nil, nil).LapseIn(time.Hour)}
}

// toLevel sets the SRE's SSH level on a seat entity.
func toLevel(level string) func(map[string]any) {
	return func(entity map[string]any) {
		in, _ := entity["integrations"].(map[string]any)
		at, _ := in["ssh"].(map[string]any)
		at["level"] = level
	}
}

// A RAISE WRITTEN THROUGH THE DOCUMENT IS A PERSON'S, AS IT IS ON THE TAB (D10).
//
// The SRE moved to another SSH level through its seat's own write: with no
// vendor to say the role does not administer, the write is judged a raise, so
// an administrator's machine token is refused it (naming the seat's lane) and
// nothing is written, while the same write from a person at a keyboard lands.
// The token's check is answered, since it writes nothing, and a write that
// leaves the seat's access as it was is the token's to make. Mutation: drop the
// raise check from the document's writes, or ask it of a check, and a case
// here fails.
func TestARaiseThroughTheDocumentNeedsAPerson(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	base := s.seed(t, raiseDoc)

	res := putEntityAs(t, s, adminToken(), "roles", "sre", toLevel("operate"), "")
	body := decode(t, res)
	if res.Code != http.StatusForbidden || body["error"] != string(httpjson.CodeTokenRefused) {
		t.Fatalf("a token's raise = %d %v, want 403 token_refused", res.Code, body)
	}
	if raises, _ := body["raises"].([]any); len(raises) != 1 {
		t.Errorf("the refusal names %v, want the SRE's SSH", body["raises"])
	}
	if rev, _, _ := s.active(t.Context()); rev.ID != base {
		t.Fatal("a refused raise wrote a revision")
	}
	if res := putEntityAs(t, s, adminToken(), "roles", "sre", toLevel("operate"),
		"?dry_run=true"); res.Code/100 != 2 {
		t.Errorf("a token's check of a raise = %d %s, want it answered", res.Code, res.Body)
	}
	if res := putEntityAs(t, s, adminToken(), "roles", "sre", func(e map[string]any) {
		e["name"] = "Site Reliability"
	}, ""); res.Code/100 != 2 {
		t.Errorf("a token's write that raises nobody = %d %s", res.Code, res.Body)
	}
	if res := putEntityAs(t, s, adminPerson(), "roles", "sre", toLevel("operate"),
		""); res.Code/100 != 2 {
		t.Errorf("a person's raise = %d %s, want it written", res.Code, res.Body)
	}
}

// A WRITE THAT WAITED FOR A VENDOR IS MADE ONLY FOR WHOEVER IS STILL SIGNED IN once that has said
// what it offers. Anybody else is answered as their next request would be, and no revision is
// written. The CONTROL is one who stays.
//
// Mutations: ask nothing; ask before the vendor has answered; read it as this node's fault.
func TestAWriteThatWaitedIsMadeOnlyForWhoeverIsStillSignedIn(t *testing.T) {
	t.Parallel()
	var meanwhile func()
	s := newSurfaceWith(t, func(o *configapi.Options) {
		o.Raises = func(context.Context, *config.Company, string, *config.Company) []seataccess.Raise {
			meanwhile()
			return nil
		}
	})
	for state, now := range map[string]struct {
		is      func(*authtest.Person)
		answers int
		code    httpjson.Code
	}{
		"signed out":      {(*authtest.Person).SignOut, http.StatusUnauthorized, httpjson.CodeInvalidToken},
		"nobody can tell": {(*authtest.Person).LoseSight, http.StatusServiceUnavailable, httpjson.CodeIdentityUnavailable},
		"still signed in": {func(*authtest.Person) {}, http.StatusCreated, ""},
	} {
		for name, asks := range map[string]struct{ method, path string }{
			"a seat's own write": {http.MethodPut, "/config/roles/sre"},
			"a patch":            {http.MethodPatch, "/config"},
		} {
			person := authtest.SignIn(t)
			meanwhile = func() { now.is(person) }
			base, body := s.seed(t, raiseDoc), []byte(`{"name": "Acme Two"}`)
			if asks.method == http.MethodPut {
				seat := entityOf(t, s, "roles", "sre")
				toLevel("operate")(seat)
				var err error
				if body, err = json.Marshal(seat); err != nil {
					t.Fatal(err)
				}
			}
			res, req := httptest.NewRecorder(), httptest.NewRequest(asks.method, asks.path, bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Summary", "what the agent may do")
			person.Through(s.mux).ServeHTTP(res, req)
			rev, _, err := s.active(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if res.Code != now.answers || !strings.Contains(res.Body.String(), string(now.code)) || (rev.ID != base) != (now.answers == http.StatusCreated) {
				t.Errorf("%s, %s by then: answered %d %s, want %d %s, and written = %t", name, state, res.Code, res.Body,
					now.answers, now.code, rev.ID != base)
			}
		}
	}
}

// THE ENGINE'S OWN DECIDER JUDGES A WRITE WHERE IT IS GIVEN ONE.
//
// A decider that reads the vendor and finds the role ordinary admits the
// token's move, and one that finds it administering refuses it: what the
// surface decides by is the decider it was built with, and it is handed both
// documents. Mutation: ignore Options.Raises, and a case here fails.
func TestTheSurfaceAsksTheDeciderItIsGiven(t *testing.T) {
	t.Parallel()
	var seen [2]*config.Company
	ordinary := func(_ context.Context, prior *config.Company, _ string,
		next *config.Company) []seataccess.Raise {
		seen = [2]*config.Company{prior, next}
		return nil
	}
	s := newSurfaceWith(t, func(o *configapi.Options) { o.Raises = ordinary })
	s.seed(t, raiseDoc)
	if res := putEntityAs(t, s, adminToken(), "roles", "sre", toLevel("operate"),
		""); res.Code/100 != 2 {
		t.Fatalf("a move the decider finds ordinary = %d %s", res.Code, res.Body)
	}
	if seen[0] == nil || seen[1] == nil {
		t.Fatal("the decider was not handed both documents")
	}
}
