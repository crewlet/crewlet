package authapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/authapi"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/oidc/oidctest"
)

// THE ISSUER'S PUSHED account-disabled EVENT (ADR-0185), over HTTP through the
// request guard with no credential but the token.

// issuerNoticeRig is an issuer rig whose notices are claimed in a memory
// twin of the fleet's claims, or in claims a case replaces.
func issuerNoticeRig(t *testing.T, claims authapi.NoticeClaims,
	replace func(*authapi.Options)) *issuerRig {

	t.Helper()
	return newIssuerRig(t, func(o *authapi.Options) {
		if claims != nil {
			o.Claims = claims
		}
		if replace != nil {
			replace(o)
		}
	})
}

// disableFor is the issuer's account-disabled event for p, signed.
func (r *issuerRig) disableFor(t *testing.T, p oidctest.Person, shape func(*oidctest.Token)) string {
	t.Helper()
	tok := r.issuer.Notice(oidc.TypeSecurityEvent, r.issuer.DisableClaims(issuerClient, p.Key))
	if shape != nil {
		shape(tok)
	}
	return r.issuer.Sign(t, tok)
}

// push delivers a notice from source to path as the issuer does: no cookie,
// no Origin.
func (r *issuerRig) push(t *testing.T, source, path, token string) *httptest.ResponseRecorder {
	t.Helper()
	rec, _ := sendFrom(t, r.handler, source, http.MethodPost, path, token, "")
	return rec
}

// sessionsEnded is the IAMSessionEnded events the surface emitted.
func (r *issuerRig) sessionsEnded() []types.IAMSessionEnded {
	emitted, _ := r.audit.snapshot()
	var out []types.IAMSessionEnded
	for _, e := range emitted {
		if ended, ok := e.(types.IAMSessionEnded); ok {
			out = append(out, ended)
		}
	}
	return out
}

func (r *issuerRig) revoked() []string {
	r.estate.mu.Lock()
	defer r.estate.mu.Unlock()
	return slices.Clone(r.estate.revokes)
}

const issuerSource = "198.51.100.7"

// A DISABLE MOVES THE EPOCH OF THE PERSON WHO HOLDS THE SUBJECT, which ends
// every session and machine token they hold (iamdomain's
// TestARevocationEndsEverySessionAndTokenAndAReactivationRevivesNone), and is
// announced as the issuer's doing. Taken through the guard with no credential
// but the token. Mutation: answer 202 before the Revoke, or revoke nobody,
// and the revocation is missing.
func TestAnIssuersDisableEndsWhatItsPersonHolds(t *testing.T) {
	r := issuerNoticeRig(t, nil, nil)
	r.link(t, dana)
	rec := r.push(t, issuerSource, auth.PathAuthOIDCEvents, r.disableFor(t, dana, nil))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("the disable answered %d (%s), want 202", rec.Code, rec.Body)
	}
	if got := r.revoked(); !slices.Equal(got, []string{r.estate.person.ID}) {
		t.Errorf("revoked %v, want the linked person's epoch moved once", got)
	}
	ended := r.sessionsEnded()
	if len(ended) != 1 || ended[0].Person != r.estate.person.ID || ended[0].Reason != types.EndIssuerDisabled {
		t.Errorf("announced %+v, want one session ending of the person, the issuer's disable", ended)
	}
}

// A NOTICE IS TAKEN ONCE: the same token again, while it would still verify,
// is refused and moves nothing, whichever node it reaches (the claims are
// the fleet's). Mutation: skip the claim and the replay revokes again.
func TestAReplayedDisableIsRefused(t *testing.T) {
	r := issuerNoticeRig(t, nil, nil)
	r.link(t, dana)
	token := r.disableFor(t, dana, nil)
	if rec := r.push(t, issuerSource, auth.PathAuthOIDCEvents, token); rec.Code != http.StatusAccepted {
		t.Fatalf("the first delivery answered %d (%s)", rec.Code, rec.Body)
	}
	r.advance(oidc.ReplayWindow - oidc.Skew)
	rec := r.push(t, issuerSource, auth.PathAuthOIDCEvents, token)
	if rec.Code != http.StatusBadRequest || errorOf(rec) != "invalid_request" {
		t.Errorf("the replay answered %d (%s), want 400 invalid_request", rec.Code, rec.Body)
	}
	if got := r.revoked(); len(got) != 1 {
		t.Errorf("revoked %v, want the first delivery's one revocation", got)
	}
}

// A REPLAYED NOTICE CLEARS NOTHING: it still verifies, so a success counted
// before its claim let a forger reset its source's curve by replaying one
// genuine notice. A replay is counted as a refusal, and only a claimed notice
// clears the curve. Mutation: succeed the ticket once verified and the forged
// notice after the replay is admitted without a wait.
func TestAReplayedNoticeClearsNoRefusals(t *testing.T) {
	var mu sync.Mutex
	var slept []time.Duration
	r := issuerNoticeRig(t, nil, func(o *authapi.Options) {
		o.Throttle = credential.NewThrottle(credential.ThrottleDeps{
			Now: func() time.Time { return clock },
			Sleep: func(_ context.Context, d time.Duration) {
				mu.Lock()
				defer mu.Unlock()
				slept = append(slept, d)
			},
		})
	})
	r.link(t, dana)
	token := r.disableFor(t, dana, nil)
	if rec := r.push(t, issuerSource, auth.PathAuthOIDCEvents, token); rec.Code != http.StatusAccepted {
		t.Fatalf("the notice answered %d (%s)", rec.Code, rec.Body)
	}
	forged := r.disableFor(t, dana, func(tok *oidctest.Token) { tok.Use(oidctest.KeyUnpublished) })
	for range 2 {
		r.push(t, issuerSource, auth.PathAuthOIDCEvents, forged)
	}
	if rec := r.push(t, issuerSource, auth.PathAuthOIDCEvents, token); rec.Code != http.StatusBadRequest {
		t.Fatalf("the replay answered %d (%s), want 400", rec.Code, rec.Body)
	}
	mu.Lock()
	before := len(slept)
	mu.Unlock()
	rec := r.push(t, issuerSource, auth.PathAuthOIDCEvents, forged)
	mu.Lock()
	defer mu.Unlock()
	if len(slept) == before && rec.Code != http.StatusTooManyRequests {
		t.Error("the forged notice after a replay was admitted at once: the replay cleared its source's refusals")
	}
}

// A LATE DELIVERY OF A NOTICE IS TAKEN, AND TAKEN ONCE. A transmitter sends
// the SET it first signed again until it is taken, same `iat` and `jti`, so a
// retry hours after a 503 still revokes; and a delivery after its claim
// lapsed is written under the first's operation, which the identity log's
// ledger collapses onto it. Mutation: hold the `iat` to minutes and the late
// retry is refused; mint the operation afresh and the two differ.
func TestALateDeliveryOfADisableIsTakenOnce(t *testing.T) {
	t.Run("a retry hours after a 503", func(t *testing.T) {
		r := issuerNoticeRig(t, nil, nil)
		r.link(t, dana)
		r.estate.mu.Lock()
		r.estate.unresolved = map[string]bool{"Revoke": true}
		r.estate.mu.Unlock()
		token := r.disableFor(t, dana, nil)
		if rec := r.push(t, issuerSource, auth.PathAuthOIDCEvents, token); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("answered %d (%s), want 503", rec.Code, rec.Body)
		}
		r.estate.mu.Lock()
		r.estate.unresolved = nil
		r.estate.mu.Unlock()
		r.advance(6 * time.Hour)
		if rec := r.push(t, issuerSource, auth.PathAuthOIDCEvents, token); rec.Code != http.StatusAccepted {
			t.Errorf("the retry six hours later answered %d (%s), want 202", rec.Code, rec.Body)
		}
	})
	t.Run("a delivery after its claim lapsed", func(t *testing.T) {
		r := issuerNoticeRig(t, nil, nil)
		r.link(t, dana)
		token := r.disableFor(t, dana, nil)
		if rec := r.push(t, issuerSource, auth.PathAuthOIDCEvents, token); rec.Code != http.StatusAccepted {
			t.Fatalf("the first delivery answered %d (%s)", rec.Code, rec.Body)
		}
		r.advance(oidc.ReplayWindow + time.Hour)
		r.estate.mu.Lock()
		r.estate.collapsed = map[string]bool{"Revoke": true} // as the ledger answers it
		r.estate.mu.Unlock()
		if rec := r.push(t, issuerSource, auth.PathAuthOIDCEvents, token); rec.Code != http.StatusAccepted {
			t.Fatalf("the late delivery answered %d (%s)", rec.Code, rec.Body)
		}
		if ended := r.sessionsEnded(); len(ended) != 1 {
			t.Errorf("announced %+v, want the first delivery's ending alone", ended)
		}
		r.estate.mu.Lock()
		r.estate.collapsed = nil
		r.estate.mu.Unlock()
		r.estate.mu.Lock()
		ops := slices.Clone(r.estate.revokeOps)
		r.estate.mu.Unlock()
		if len(ops) != 2 || ops[0] != ops[1] {
			t.Errorf("revoked under %v, want both deliveries under one operation", ops)
		}
		other := r.disableFor(t, dana, nil)
		if rec := r.push(t, issuerSource, auth.PathAuthOIDCEvents, other); rec.Code != http.StatusAccepted {
			t.Fatalf("another notice answered %d (%s)", rec.Code, rec.Body)
		}
		r.estate.mu.Lock()
		defer r.estate.mu.Unlock()
		if got := r.estate.revokeOps; len(got) != 3 || got[2] == got[0] {
			t.Errorf("revoked under %v, want another notice under an operation of its own", got)
		}
	})
}

// gatheringClaims holds every claim until want notices have arrived or been
// answered without one, so those that claim are all in flight together.
type gatheringClaims struct {
	*memory.Fleet
	want    int
	mu      sync.Mutex
	arrived int
	all     chan struct{}
}

// arrive counts one notice in, releasing every claim held once all are.
func (c *gatheringClaims) arrive() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.arrived++
	if c.arrived == c.want {
		close(c.all)
	}
}

func (c *gatheringClaims) Claim(ctx context.Context, key string, ttl time.Duration, now time.Time) (bool, error) {
	c.arrive()
	<-c.all
	return c.Fleet.Claim(ctx, key, ttl, now)
}

// A BURST OF THE ISSUER'S NOTICES IS TAKEN WHOLE. Notices in flight together
// from the issuer's address count nothing against it; only a refused one
// climbs its curve. Mutation: count a notice in flight as a failure and the
// fourth of the burst is answered 429.
func TestABurstOfTheIssuersNoticesIsTakenWhole(t *testing.T) {
	const burst = 6
	claims := &gatheringClaims{Fleet: memory.NewFleet(), want: burst, all: make(chan struct{})}
	r := issuerNoticeRig(t, claims, func(o *authapi.Options) {
		o.Throttle = credential.NewThrottle(credential.ThrottleDeps{
			Now: func() time.Time { return clock }, Sleep: func(context.Context, time.Duration) {},
		})
	})
	r.link(t, dana)
	tokens := make([]string, burst)
	for i := range tokens {
		tokens[i] = r.disableFor(t, dana, nil)
	}
	codes := make([]int, burst)
	var wg sync.WaitGroup
	for i, token := range tokens {
		wg.Go(func() {
			codes[i] = r.push(t, issuerSource, auth.PathAuthOIDCEvents, token).Code
			if codes[i] != http.StatusAccepted {
				claims.arrive() // answered before its claim
			}
		})
	}
	wg.Wait()
	for i, code := range codes {
		if code != http.StatusAccepted {
			t.Errorf("notice %d of a burst answered %d, want 202", i, code)
		}
	}
	if got := r.revoked(); len(got) != burst {
		t.Errorf("revoked %d times, want each of the burst's %d taken", len(got), burst)
	}
}

// A FORGED OR MISADDRESSED NOTICE moves nothing, is counted as a failed
// attempt from its source, and is answered in RFC 8935's terms. Mutation:
// revoke before verifying and every case revokes.
func TestAForgedOrMisaddressedDisableMovesNothing(t *testing.T) {
	for _, c := range []struct {
		name  string
		shape func(*oidctest.Token)
		want  string
	}{
		{"unsigned", func(tok *oidctest.Token) { tok.Use(oidctest.KeyNone) }, "invalid_key"},
		{"signed by a key the issuer does not publish", func(tok *oidctest.Token) {
			tok.Use(oidctest.KeyUnpublished)
		}, "invalid_key"},
		{"for another company", func(tok *oidctest.Token) { tok.Claims["aud"] = "another-company" },
			"invalid_audience"},
		{"from another issuer", func(tok *oidctest.Token) { tok.Claims["iss"] = "https://other.example.com" },
			"invalid_issuer"},
		{"an ID token", func(tok *oidctest.Token) { tok.Header["typ"] = "JWT" }, "invalid_request"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := issuerNoticeRig(t, nil, nil)
			r.link(t, dana)
			rec := r.push(t, issuerSource, auth.PathAuthOIDCEvents, r.disableFor(t, dana, c.shape))
			if rec.Code != http.StatusBadRequest || errorOf(rec) != c.want {
				t.Errorf("answered %d (%s), want 400 %s", rec.Code, rec.Body, c.want)
			}
			if got := r.revoked(); len(got) != 0 {
				t.Errorf("revoked %v on a notice that did not verify", got)
			}
			if _, failures := r.audit.snapshot(); len(failures) != 1 ||
				failures[0].Method != types.FailIssuer || failures[0].Source != issuerSource {
				t.Errorf("counted %+v, want one failed attempt from its source", failures)
			}
		})
	}
}

// A SUBJECT NOBODY HERE HOLDS is accepted like a member's, so the answer is
// no roster, and moves nothing. Mutation: answer 404 for nobody and the
// status differs.
func TestADisableOfNobodyHereIsAcceptedAndMovesNothing(t *testing.T) {
	r := issuerNoticeRig(t, nil, nil)
	rec := r.push(t, issuerSource, auth.PathAuthOIDCEvents, r.disableFor(t, dana, nil))
	if rec.Code != http.StatusAccepted || len(r.revoked()) != 0 {
		t.Errorf("answered %d and revoked %v, want 202 and nothing", rec.Code, r.revoked())
	}
}

// failingClaims is a claims store that cannot be reached, or that lets a case
// count releases.
type failingClaims struct {
	*memory.Fleet
	down     bool
	released []string
}

func (c *failingClaims) Claim(ctx context.Context, key string, ttl time.Duration, now time.Time) (bool, error) {
	if c.down {
		return false, errors.New("the claims bucket is unreachable")
	}
	return c.Fleet.Claim(ctx, key, ttl, now)
}

func (c *failingClaims) Release(ctx context.Context, key string) error {
	c.released = append(c.released, key)
	return c.Fleet.Release(ctx, key)
}

// THE REPLAY CHECK FAILS CLOSED: a claims store this node cannot reach is a
// 503 the issuer delivers again on, never a notice taken unremembered. And a
// revocation that does not land releases the claim, so the issuer's next
// delivery of the same token is taken. Mutation: proceed on a claim error, or
// keep the claim on a failed write, and a case goes red.
func TestADisableThisNodeCannotRecordIsDeliveredAgain(t *testing.T) {
	t.Run("claims unreachable", func(t *testing.T) {
		claims := &failingClaims{Fleet: memory.NewFleet(), down: true}
		r := issuerNoticeRig(t, claims, nil)
		r.link(t, dana)
		rec := r.push(t, issuerSource, auth.PathAuthOIDCEvents, r.disableFor(t, dana, nil))
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" ||
			len(r.revoked()) != 0 {
			t.Errorf("answered %d, revoked %v; want a 503 with a Retry-After and nothing moved",
				rec.Code, r.revoked())
		}
	})
	t.Run("revocation unresolved", func(t *testing.T) {
		claims := &failingClaims{Fleet: memory.NewFleet()}
		r := issuerNoticeRig(t, claims, nil)
		r.link(t, dana)
		r.estate.mu.Lock()
		r.estate.unresolved = map[string]bool{"Revoke": true}
		r.estate.mu.Unlock()
		token := r.disableFor(t, dana, nil)
		if rec := r.push(t, issuerSource, auth.PathAuthOIDCEvents, token); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("answered %d (%s), want 503", rec.Code, rec.Body)
		}
		if len(claims.released) != 1 {
			t.Fatalf("released %v, want the notice's claim released", claims.released)
		}
		r.estate.mu.Lock()
		r.estate.unresolved = nil
		r.estate.mu.Unlock()
		if rec := r.push(t, issuerSource, auth.PathAuthOIDCEvents, token); rec.Code != http.StatusAccepted {
			t.Errorf("the issuer's next delivery answered %d (%s), want 202", rec.Code, rec.Body)
		}
	})
}

// FORGERIES SLOW THEIR OWN SOURCE, NOT THE ISSUER'S: a stream of notices that
// fail to verify climbs its source's curve to a 429, while the issuer's own
// notice from its address is taken. Mutation: key the curve on nothing but
// the subject and the issuer's notice is refused too.
func TestForgedNoticesSlowTheirSourceAndNotTheIssuers(t *testing.T) {
	r := issuerNoticeRig(t, nil, func(o *authapi.Options) {
		o.Throttle = credential.NewThrottle(credential.ThrottleDeps{
			Now: func() time.Time { return clock }, Sleep: func(context.Context, time.Duration) {},
		})
	})
	r.link(t, dana)
	forged := r.disableFor(t, dana, func(tok *oidctest.Token) { tok.Use(oidctest.KeyUnpublished) })
	throttled := false
	for range 20 {
		if rec := r.push(t, "203.0.113.66", auth.PathAuthOIDCEvents, forged); rec.Code == http.StatusTooManyRequests {
			throttled = true
			break
		}
	}
	if !throttled {
		t.Fatal("twenty forged notices from one source were never slowed to a 429")
	}
	if rec := r.push(t, issuerSource, auth.PathAuthOIDCEvents, r.disableFor(t, dana, nil)); rec.Code != http.StatusAccepted {
		t.Errorf("the issuer's notice answered %d (%s), want 202", rec.Code, rec.Body)
	}
}

// A NODE WITH NO ISSUER serves no notice route. Mutation: drop the nil check
// and the handler panics on the nil relying party.
func TestANodeWithNoIssuerTakesNoNotice(t *testing.T) {
	r := newSignInRig(t)
	rec, _ := send(t, guarded(t, r), http.MethodPost, auth.PathAuthOIDCEvents, "x.y.z", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("answered %d (%s), want 404", rec.Code, rec.Body)
	}
}

// errorOf is the `err` an RFC 8935 refusal carries.
func errorOf(rec *httptest.ResponseRecorder) string {
	var body struct {
		Err string `json:"err"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return body.Err
}

// SessionsToSignOut answers the sessions this estate opened and has not
// closed, of person and under the issuer's session blind where each is named,
// vouched unless the case says this node is behind. Each start is one record
// of the log ([estate.IdentityLogEnd]), so a person's sessions are those
// started by end.
func (e *estate) SessionsToSignOut(_ context.Context, person, under string, _ fleettime.Clock,
	end uint64) ([]iamdomain.SessionRecord, bool, error) {

	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case e.unlisted:
		return nil, false, errors.New("the identity log's end is unreadable")
	case e.behind:
		return nil, false, nil
	}
	var out []iamdomain.SessionRecord
	for i, start := range e.starts {
		closed := !e.listsClosed &&
			slices.ContainsFunc(e.closes, func(c closedSession) bool { return c.lineage == start.Lineage })
		if closed || (person != "" && start.Person != person) ||
			(under != "" && start.IssuerSession != under) || (under == "" && uint64(i) >= end) {
			continue
		}
		out = append(out, iamdomain.SessionRecord{Lineage: start.Lineage, PersonID: start.Person})
	}
	return out, true, nil
}

// IdentityLogEnd is how many sessions this estate has opened.
func (e *estate) IdentityLogEnd(context.Context) (uint64, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return uint64(len(e.starts)), nil
}

// logoutFor is the issuer's logout token for p's subject and the issuer's
// session sid (each left out where empty), signed and posted as its form.
func (r *issuerRig) logoutFor(t *testing.T, p oidctest.Person, sid string, shape func(*oidctest.Token)) string {
	t.Helper()
	tok := r.issuer.Notice(oidc.TypeLogout, r.issuer.LogoutClaims(issuerClient, p.Key, sid))
	if shape != nil {
		shape(tok)
	}
	return url.Values{"logout_token": {r.issuer.Sign(t, tok)}}.Encode()
}

// issuerSignIns signs dana in through the issuer n times, answering each
// sign-in's lineage and the issuer's sid it was opened under.
func (r *issuerRig) issuerSignIns(t *testing.T, n int) (lineages, sids []string) {
	t.Helper()
	r.link(t, dana)
	for range n {
		if screen, _ := landedOn(t, r.signIn(t, dana)); screen != "/dashboard#/" {
			t.Fatalf("a sign-in landed on %q", screen)
		}
		r.estate.mu.Lock()
		lineages = append(lineages, r.estate.starts[len(r.estate.starts)-1].Lineage)
		r.estate.mu.Unlock()
		sids = append(sids, r.issuer.LastSessionID())
	}
	return lineages, sids
}

func (r *issuerRig) closedLineages() []string {
	r.estate.mu.Lock()
	defer r.estate.mu.Unlock()
	var out []string
	for _, c := range r.estate.closes {
		out = append(out, c.lineage)
	}
	return out
}

// A SESSION REMEMBERS THE ISSUER'S SESSION IT WAS OPENED UNDER, as a blind and
// never the sid, and a logout naming that sid ends it alone, with or without
// the subject beside it; the subject's other session stays. Mutation: open
// the session without the blind, or end every session of the subject, and a
// case goes red.
func TestABackChannelLogoutEndsTheSessionsItsSidNames(t *testing.T) {
	for _, withSubject := range []bool{true, false} {
		r := issuerNoticeRig(t, nil, nil)
		lineages, sids := r.issuerSignIns(t, 2)
		r.estate.mu.Lock()
		under := r.estate.starts[0].IssuerSession
		r.estate.mu.Unlock()
		if under == "" || under == sids[0] {
			t.Fatalf("the session holds %q under the issuer's sid %q, want its blind", under, sids[0])
		}
		person := dana
		if !withSubject {
			person = oidctest.Person{}
		}
		rec := r.push(t, issuerSource, auth.PathAuthOIDCLogout, r.logoutFor(t, person, sids[0], nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("subject %v: the logout answered %d (%s), want 200", withSubject, rec.Code, rec.Body)
		}
		if got := r.closedLineages(); !slices.Equal(got, lineages[:1]) {
			t.Errorf("subject %v: closed %v, want the first session alone (%s)", withSubject, got, lineages[0])
		}
		ended := r.sessionsEnded()
		if len(ended) != 1 || ended[0].Lineage != lineages[0] || ended[0].Reason != types.EndIssuerLogout {
			t.Errorf("subject %v: announced %+v, want the one session ended by the issuer's logout",
				withSubject, ended)
		}
	}
}

// A LOGOUT NAMING ONLY THE SUBJECT ENDS EVERY SESSION ITS PERSON HOLDS HERE,
// and moves no epoch: machine tokens are not sessions and keep working.
// Mutation: revoke instead of closing, and the tokens end too.
func TestABackChannelLogoutOfASubjectEndsEverySessionAndNoToken(t *testing.T) {
	r := issuerNoticeRig(t, nil, nil)
	lineages, _ := r.issuerSignIns(t, 2)
	rec := r.push(t, issuerSource, auth.PathAuthOIDCLogout, r.logoutFor(t, dana, "", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("the logout answered %d (%s), want 200", rec.Code, rec.Body)
	}
	got := r.closedLineages()
	slices.Sort(got)
	slices.Sort(lineages)
	if !slices.Equal(got, lineages) || len(r.revoked()) != 0 {
		t.Errorf("closed %v and revoked %v, want both sessions closed and no epoch moved", got, r.revoked())
	}
}

// A LOGOUT IS TAKEN ONCE, refused when forged or misaddressed, and answered
// 200 for a subject nobody holds. Mutation: skip the claim, or close before
// verifying, and a case closes a session.
func TestABackChannelLogoutIsRefusedWhenReplayedForgedOrMisaddressed(t *testing.T) {
	t.Run("replayed", func(t *testing.T) {
		r := issuerNoticeRig(t, nil, nil)
		_, sids := r.issuerSignIns(t, 1)
		token := r.logoutFor(t, dana, sids[0], nil)
		if rec := r.push(t, issuerSource, auth.PathAuthOIDCLogout, token); rec.Code != http.StatusOK {
			t.Fatalf("the first delivery answered %d (%s)", rec.Code, rec.Body)
		}
		r.issuerSignIns(t, 1)
		rec := r.push(t, issuerSource, auth.PathAuthOIDCLogout, token)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_request"`) {
			t.Errorf("the replay answered %d (%s), want 400 invalid_request", rec.Code, rec.Body)
		}
		if got := r.closedLineages(); len(got) != 1 {
			t.Errorf("closed %v, want the first delivery's one session", got)
		}
	})
	for _, c := range []struct {
		name  string
		shape func(*oidctest.Token)
	}{
		{"unsigned", func(tok *oidctest.Token) { tok.Use(oidctest.KeyNone) }},
		{"forged", func(tok *oidctest.Token) { tok.Use(oidctest.KeyUnpublished) }},
		{"for another company", func(tok *oidctest.Token) { tok.Claims["aud"] = "another-company" }},
		{"an account-disabled event", func(tok *oidctest.Token) { tok.Header["typ"] = "secevent+jwt" }},
		{"carrying a nonce", func(tok *oidctest.Token) { tok.Claims["nonce"] = "n" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := issuerNoticeRig(t, nil, nil)
			_, sids := r.issuerSignIns(t, 1)
			rec := r.push(t, issuerSource, auth.PathAuthOIDCLogout, r.logoutFor(t, dana, sids[0], c.shape))
			if rec.Code != http.StatusBadRequest || len(r.closedLineages()) != 0 {
				t.Errorf("answered %d (%s) and closed %v, want 400 and nothing", rec.Code, rec.Body,
					r.closedLineages())
			}
		})
	}
	t.Run("not a form", func(t *testing.T) {
		r := issuerNoticeRig(t, nil, nil)
		r.issuerSignIns(t, 1)
		if rec := r.push(t, issuerSource, auth.PathAuthOIDCLogout, "x.y.z"); rec.Code != http.StatusBadRequest {
			t.Errorf("answered %d (%s), want 400", rec.Code, rec.Body)
		}
	})
	t.Run("nobody here", func(t *testing.T) {
		r := issuerNoticeRig(t, nil, nil)
		rec := r.push(t, issuerSource, auth.PathAuthOIDCLogout, r.logoutFor(t, dana, "", nil))
		if rec.Code != http.StatusOK || len(r.closedLineages()) != 0 {
			t.Errorf("answered %d and closed %v, want 200 and nothing", rec.Code, r.closedLineages())
		}
	})
}

// A LOGOUT TAKEN BY A NODE BEHIND THE IDENTITY LOG IS NOT LOST: a session
// whose start it has not applied would outlive the logout, and the issuer does
// not deliver again, so the node answers 200, keeps the claim, and ends the
// session once its rows catch up. Mutation: answer 503 on a node behind, or
// list the sessions without the vouch, and the session is never closed.
func TestABackChannelLogoutOnANodeBehindIsFinishedOnceItCatchesUp(t *testing.T) {
	r := issuerNoticeRig(t, nil, nil)
	lineages, sids := r.issuerSignIns(t, 1)
	token := r.logoutFor(t, dana, sids[0], nil)
	r.estate.mu.Lock()
	r.estate.behind = true
	r.estate.mu.Unlock()
	if rec := r.push(t, issuerSource, auth.PathAuthOIDCLogout, token); rec.Code != http.StatusOK {
		t.Fatalf("answered %d (%s), want 200", rec.Code, rec.Body)
	}
	if got := r.closedLineages(); len(got) != 0 {
		t.Fatalf("closed %v while behind, want nothing yet", got)
	}
	r.estate.mu.Lock()
	r.estate.behind = false
	r.estate.mu.Unlock()
	r.awaitFollowUps(t)
	if got := r.closedLineages(); !slices.Equal(got, lineages) {
		t.Errorf("closed %v once caught up, want %v", got, lineages)
	}
	ended := r.sessionsEnded()
	if len(ended) != 1 || ended[0].Lineage != lineages[0] || ended[0].Reason != types.EndIssuerLogout {
		t.Errorf("announced %+v, want the session's ending by the issuer's logout", ended)
	}
	if rec := r.push(t, issuerSource, auth.PathAuthOIDCLogout, token); rec.Code != http.StatusBadRequest {
		t.Errorf("a replay answered %d (%s), want 400: the claim was kept", rec.Code, rec.Body)
	}
}

// A LOGOUT THAT FINDS ITS SESSION ENDED SINCE IT WAS LISTED IS DONE: a second
// logout naming a session, read on rows that still list it, has its close
// refused as ended ([iamdomain.ErrSessionEnded]), announces nothing, and is
// finished in its request, as the first logout announced the ending. Mutation:
// take the refusal for a failed close, and the logout is followed up and asked
// again; announce it, and the session is announced ended twice.
func TestALogoutWhoseSessionEndedSinceItWasListedIsDone(t *testing.T) {
	r := issuerNoticeRig(t, nil, nil)
	lineages, sids := r.issuerSignIns(t, 1)
	if rec := r.push(t, issuerSource, auth.PathAuthOIDCLogout, r.logoutFor(t, dana, sids[0], nil)); rec.Code != http.StatusOK {
		t.Fatalf("the first logout answered %d (%s), want 200", rec.Code, rec.Body)
	}
	r.estate.mu.Lock()
	r.estate.listsClosed = true
	r.estate.mu.Unlock()
	if rec := r.push(t, issuerSource, auth.PathAuthOIDCLogout, r.logoutFor(t, dana, sids[0], nil)); rec.Code != http.StatusOK {
		t.Fatalf("the second logout answered %d (%s), want 200", rec.Code, rec.Body)
	}
	r.awaitFollowUps(t)
	r.estate.mu.Lock()
	calls := r.estate.closeCalls
	r.estate.mu.Unlock()
	if got := r.closedLineages(); !slices.Equal(got, lineages) || calls != 2 {
		t.Errorf("closed %v in %d asks, want %v once and one ask a logout", got, calls, lineages)
	}
	if ended := r.sessionsEnded(); len(ended) != 1 {
		t.Errorf("announced %+v, want the session's ending once", ended)
	}
}

// awaitFollowUps stops the surface, which waits for its logout follow-ups:
// within a deadline, past which Stop cancels them and the case's own
// assertions fail rather than hang.
func (r *issuerRig) awaitFollowUps(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	r.svc.Stop(ctx)
}

// A LOGOUT THE NODE CANNOT FINISH IN THE REQUEST IS FINISHED AFTER ITS 200,
// whatever stopped it: the sessions it names unreadable, or a close failing
// partway through. The issuer never delivers a logout again, so a 503 lost
// it. Mutation: answer 503 on either failure and the session is never closed.
func TestABackChannelLogoutThatFailsInTheRequestIsFinishedAfter(t *testing.T) {
	for _, c := range []struct {
		name       string
		fail, mend func(e *estate)
	}{
		{"the sessions unreadable", func(e *estate) { e.unlisted = true }, func(e *estate) { e.unlisted = false }},
		{"a close failing", func(e *estate) { e.closeErr = errors.New("the broker is unreachable") },
			func(e *estate) { e.closeErr = nil }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := issuerNoticeRig(t, nil, nil)
			lineages, sids := r.issuerSignIns(t, 1)
			r.estate.mu.Lock()
			c.fail(r.estate)
			r.estate.mu.Unlock()
			if rec := r.push(t, issuerSource, auth.PathAuthOIDCLogout, r.logoutFor(t, dana, sids[0], nil)); rec.Code != http.StatusOK {
				t.Fatalf("answered %d (%s), want 200", rec.Code, rec.Body)
			}
			r.estate.mu.Lock()
			c.mend(r.estate)
			r.estate.mu.Unlock()
			r.awaitFollowUps(t)
			if got := r.closedLineages(); !slices.Equal(got, lineages) {
				t.Errorf("closed %v once mended, want %v", got, lineages)
			}
		})
	}
}

// A SUBJECT'S LOGOUT ENDS WHAT THEY HELD WHEN IT ARRIVED, NOT A SIGN-IN SINCE:
// a node behind takes it, the person signs straight back in, and once the
// node catches up it ends the first session alone. Mutation: read the log's
// end again on the retry and the fresh session ends too.
func TestABackChannelLogoutOfASubjectSparesASignInSince(t *testing.T) {
	r := issuerNoticeRig(t, nil, nil)
	before, _ := r.issuerSignIns(t, 1)
	r.estate.mu.Lock()
	r.estate.behind = true
	r.estate.mu.Unlock()
	if rec := r.push(t, issuerSource, auth.PathAuthOIDCLogout, r.logoutFor(t, dana, "", nil)); rec.Code != http.StatusOK {
		t.Fatalf("answered %d (%s), want 200", rec.Code, rec.Body)
	}
	if screen, _ := landedOn(t, r.signIn(t, dana)); screen != "/dashboard#/" {
		t.Fatalf("the sign-in since landed on %q", screen)
	}
	r.estate.mu.Lock()
	r.estate.behind = false
	r.estate.mu.Unlock()
	r.awaitFollowUps(t)
	if got := r.closedLineages(); !slices.Equal(got, before) {
		t.Errorf("closed %v, want the session held when the logout arrived alone, %v", got, before)
	}
}

// lockedBuffer is a log destination a case reads while the surface writes.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// FOLLOW-UPS ARE CAPPED: past the cap a logout is answered 503, its claim
// released, and logged as an error, since the issuer will not deliver it
// again; the ones within the cap are still finished. Not parallel: it installs
// the process's log destination. Mutation: drop the cap and the logout past it
// is answered 200.
func TestLogoutFollowUpsAreCapped(t *testing.T) {
	logs := &lockedBuffer{}
	logging.Configure(slog.LevelInfo, logging.FormatJSON, logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })

	r := issuerNoticeRig(t, nil, nil)
	_, sids := r.issuerSignIns(t, 1)
	r.estate.mu.Lock()
	r.estate.behind = true
	r.estate.mu.Unlock()
	for i := range authapi.MaxLogoutFollowUps {
		if rec := r.push(t, issuerSource, auth.PathAuthOIDCLogout, r.logoutFor(t, dana, sids[0], nil)); rec.Code != http.StatusOK {
			t.Fatalf("logout %d within the cap answered %d (%s), want 200", i, rec.Code, rec.Body)
		}
	}
	past := r.logoutFor(t, dana, sids[0], nil)
	if rec := r.push(t, issuerSource, auth.PathAuthOIDCLogout, past); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("the logout past the cap answered %d (%s), want 503", rec.Code, rec.Body)
	}
	if !strings.Contains(logs.String(), `"level":"ERROR"`) ||
		!strings.Contains(logs.String(), `"msg":"api_issuer_logout_not_followed"`) {
		t.Error("the logout past the cap was not logged as an error")
	}
	r.estate.mu.Lock()
	r.estate.behind = false
	r.estate.mu.Unlock()
	r.awaitFollowUps(t)
	if got := r.closedLineages(); len(got) != 1 {
		t.Errorf("closed %v once caught up, want the one session the logouts name", got)
	}
	if ended := r.sessionsEnded(); len(ended) != 1 {
		t.Errorf("announced %+v once caught up, want the one session's ending once", ended)
	}
	if rec := r.push(t, issuerSource, auth.PathAuthOIDCLogout, past); rec.Code != http.StatusOK {
		t.Errorf("the logout past the cap delivered again answered %d (%s), want 200: its claim was kept", rec.Code, rec.Body)
	}
}
