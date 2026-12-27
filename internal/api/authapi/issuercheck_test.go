package authapi_test

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/oidc/oidctest"
)

// filedCheck is one refresh token kept, with how many sessions had been opened by then.
type filedCheck struct {
	id       string
	who      oidc.Identity
	asked    fleettime.Proved
	sessions int
}

// filedChecks records what the surface keeps, refusing each where told to.
type filedChecks struct {
	mu       sync.Mutex
	kept     []filedCheck
	refuse   error
	sessions func() int
}

func (f *filedChecks) File(_ context.Context, id uuid.UUID, who oidc.Identity, asked fleettime.Proved) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	one := filedCheck{id: id.String(), who: who, asked: asked}
	if f.sessions != nil {
		one.sessions = f.sessions()
	}
	f.kept = append(f.kept, one)
	return f.refuse
}

func (f *filedChecks) all() []filedCheck {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]filedCheck(nil), f.kept...)
}

// started is the sessions opened.
func (r *issuerRig) started() []iamdomain.SessionStart {
	r.estate.mu.Lock()
	defer r.estate.mu.Unlock()
	return append([]iamdomain.SessionStart(nil), r.estate.starts...)
}

// askedAboutBy fails unless the one session opened names the one refresh token kept,
// which was kept first and is the issuer's answer about dana.
func (r *issuerRig) askedAboutBy(t *testing.T) {
	t.Helper()
	kept, starts := r.filed.all(), r.started()
	if len(kept) != 1 || len(starts) != 1 {
		t.Fatalf("%d refresh tokens kept for %d sessions, want one for one", len(kept), len(starts))
	}
	one, check := kept[0], starts[0].IssuerCheck
	if check.ID != one.id || check.Since != one.asked || check.Since.IsZero() {
		t.Errorf("the session is asked about by %+v, want what was kept as %s since %v", check, one.id, one.asked)
	}
	if one.who.Refresh.Token == "" || one.who.Subject != r.issuer.Subject(issuerClient, dana.Key) {
		t.Errorf("kept for the subject %q (a token: %v), want dana's with the issuer's token",
			one.who.Subject, one.who.Refresh.Token != "")
	}
	if one.sessions != 0 {
		t.Error("the refresh token was kept after the session opened, which names it before it is there")
	}
}

// A SESSION OPENED THROUGH THE ISSUER NAMES WHAT THE ISSUER IS ASKED AGAIN WITH, kept
// before it opens: at a sign-in, at an invitation's redemption, and at a sign-in that
// asks the engine's own factor, whose token is kept as the issuer answers and never
// rides in the browser.
//
// Mutation: leave the check off any of the three sessions, or keep the token again at
// the code, and its case fails.
func TestAnIssuersSessionNamesWhatTheIssuerIsAskedAgainWith(t *testing.T) {
	t.Parallel()
	t.Run("a sign-in", func(t *testing.T) {
		t.Parallel()
		r := newIssuerRig(t, nil)
		r.issuer.Refresh(oidctest.Refreshing{})
		r.filed.sessions = r.startCount
		r.link(t, dana)
		if _, outcome := landedOn(t, r.signIn(t, dana)); outcome != "" {
			t.Fatalf("the sign-in landed naming %q", outcome)
		}
		r.askedAboutBy(t)
	})
	t.Run("an invitation", func(t *testing.T) {
		t.Parallel()
		r := newIssuerRig(t, invited)
		r.issuer.Refresh(oidctest.Refreshing{})
		r.filed.sessions = r.startCount
		if _, outcome := landedOn(t, r.redeemThroughIssuer(t)); outcome != "" {
			t.Fatalf("the redemption landed naming %q", outcome)
		}
		r.askedAboutBy(t)
	})
	t.Run("a sign-in that asks a code", func(t *testing.T) {
		t.Parallel()
		r := factorRig(t, config.IssuerFactorEveryone, false)
		r.issuer.Refresh(oidctest.Refreshing{})
		r.filed.sessions = r.startCount
		back := r.signIn(t, dana)
		if len(r.filed.all()) != 1 || r.startCount() != 0 {
			t.Fatalf("%d refresh tokens kept and %d sessions opened before the code, want one and none",
				len(r.filed.all()), r.startCount())
		}
		if rec := r.presentFactor(t, factorFlightOf(back), appCode(t, clock)); rec.Code != http.StatusOK {
			t.Fatalf("the code answered %d (%s)", rec.Code, rec.Body)
		}
		r.askedAboutBy(t)
	})
}

// A REFRESH TOKEN THAT CAN'T BE KEPT KEEPS NOBODY OUT, and the session still names a
// check, so it ends once the grace is over instead of never being asked about.
//
// Mutation: refuse the sign-in on the failed write, or open the session with no check.
func TestARefreshTokenThatCantBeKeptStillSignsIn(t *testing.T) {
	t.Parallel()
	r := newIssuerRig(t, nil)
	r.filed.refuse = errors.New("the store does not answer")
	r.link(t, dana)
	if _, outcome := landedOn(t, r.signIn(t, dana)); outcome != "" {
		t.Fatalf("the sign-in landed naming %q", outcome)
	}
	starts := r.started()
	if len(starts) != 1 || starts[0].IssuerCheck.ID == "" || starts[0].IssuerCheck.Since.IsZero() {
		t.Errorf("opened %+v, want one session with a check that holds nothing", starts)
	}
}

// A SIGN-IN THAT IS NOT THE ISSUER'S, AND A LINK MADE THROUGH IT, KEEP NOTHING: a
// password's session is never the issuer's to end.
//
// Mutation: keep the token at every return, or name a check on every session.
func TestOnlyAnIssuersSignInIsAskedAbout(t *testing.T) {
	t.Parallel()
	r := newIssuerRig(t, nil)
	r.issuer.Refresh(oidctest.Refreshing{})
	cookie := r.issuerSession(t, false, false, clock)
	if _, outcome := r.linked(t, cookie, func() {}); outcome != "" {
		t.Fatalf("the link landed naming %q", outcome)
	}
	if kept := r.filed.all(); len(kept) != 0 {
		t.Errorf("a link kept %d refresh tokens, want none", len(kept))
	}
	if rec := r.post(t, "/auth/password", codedChange(password, newPassword, appCode(t, clock)), cookie); rec.Code != http.StatusOK {
		t.Fatalf("the password change answered %d (%s)", rec.Code, rec.Body)
	}
	for _, start := range r.started() {
		if !start.IssuerCheck.IsZero() {
			t.Errorf("a password's session names the check %+v, want none", start.IssuerCheck)
		}
	}
}
