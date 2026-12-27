package setupapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/authz"
)

// A PASTE AND A TRIP ARE CREDENTIAL WRITES, decided before their body is read: a
// caller the guard refuses secrets.write is answered 403 with a body past the
// limit, never the 413 a read of it would give. Every caller this build admits to
// the routes but refuses secrets.write is refused here, so the guard is split by
// hand.
func TestACredentialIsRefusedACallerWithoutSecretsWriteBeforeItsBody(t *testing.T) {
	t.Parallel()
	s := &Service{guard: func(_ *http.Request, p authz.Policy) authz.Decision {
		return authz.Decision{Allowed: p.Action != authz.ActionSecretWrite, Reason: authz.ReasonEverybody}
	}}
	huge := `{"value": "` + strings.Repeat("x", MaxBody+1) + `"}`
	for verb, serve := range map[string]http.HandlerFunc{"credential": s.accessCredential, "trip": s.accessTrip} {
		r := httptest.NewRequest(http.MethodPost, "/setup/integrations/digitalocean/access/seats/qa/digitalocean/"+verb,
			strings.NewReader(huge))
		r.SetPathValue("kind", "digitalocean")
		r.SetPathValue("handle", "qa")
		r.SetPathValue("lane", "digitalocean")
		w := httptest.NewRecorder()
		serve(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("a %s without secrets.write = %d %s, want 403 before the body is read", verb, w.Code, w.Body)
		}
		if strings.Contains(w.Body.String(), "xxxx") {
			t.Errorf("a %s's refusal echoes the body: %s", verb, w.Body)
		}
	}
}
