package authapi_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/authapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/oidc/oidctest"
)

// AN ISSUER'S WORD IS NOT REFUSED FOR ITS TIME BY A NODE WITH NO MEASURE of the
// fleet's: both notices are a 503 to be sent again, counted against nobody and
// claimed by nobody, and a sign-in lands on the outcome that says to try again. The
// same words are taken once they are in their time.
//
// Mutations: answer a token out of its time as refused there; claim a notice before
// it is judged.
func TestANodeWithNoMeasureAsksForTheIssuersWordAgain(t *testing.T) {
	t.Parallel()
	var r *issuerRig
	issuer := oidctest.New(t, oidctest.WithClock(func() time.Time { return r.clock() }))
	off := 0 * time.Hour
	r = newIssuerRigFor(t, issuer, issuerClient, func(o *authapi.Options) {
		rp, err := oidc.New(oidc.Settings{Issuer: issuer.URL, ClientID: issuerClient,
			RedirectURL: "https://crewlet.example.com" + config.OIDCCallbackPath,
			Client:      issuer.Client(), Now: func() time.Time { return r.clock() },
			// ITS WALL CLOCK ALONE IS OFF: what paces its exchanges runs on.
			Fleet: fleettime.New(func() time.Time { return r.clock().Add(off) }, nil)})
		if err != nil {
			t.Fatal(err)
		}
		o.Issuer = rp
	})
	r.link(t, dana)
	disable, logout := r.disableFor(t, dana, nil), r.logoutFor(t, dana, "", nil)

	off = 48 * time.Hour // this node's own clock, two days ahead
	for path, token := range map[string]string{auth.PathAuthOIDCEvents: disable, auth.PathAuthOIDCLogout: logout} {
		rec := r.push(t, issuerSource, path, token)
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
			t.Errorf("%s answered %d (%s), want 503 and when to send it again", path, rec.Code, rec.Body)
		}
	}
	if screen, outcome := landedOn(t, r.signIn(t, dana)); screen != "/dashboard#/login" ||
		outcome != "issuer_unavailable" {
		t.Errorf("a sign-in landed on %q naming %q, want the sign-in asking to try again", screen, outcome)
	}
	if _, failures := r.audit.snapshot(); len(failures) != 0 {
		t.Errorf("counted %+v against the issuer", failures)
	}

	off = 0
	r.deliver(t, auth.PathAuthOIDCEvents, disable, http.StatusAccepted)
	r.deliver(t, auth.PathAuthOIDCLogout, logout, http.StatusOK)
	r.advance(oidc.Skew + sinceNotice)
	if rec := r.signIn(t, dana); !held(rec) {
		t.Errorf("a sign-in in its time landed on %q with no session", rec.Header().Get("Location"))
	}
}
