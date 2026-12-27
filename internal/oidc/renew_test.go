package oidc_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/oidc/oidctest"
)

// renewing is a rig jane signed in on, with what asks again.
func renewing(t *testing.T, how oidctest.Refreshing) (rig, oidc.Identity) {
	t.Helper()
	r := newRig(t)
	r.issuer.Refresh(how)
	id, err := r.signIn(t, jane)
	if err != nil {
		t.Fatalf("Redeem: %v", err)
	}
	return r, id
}

func (r rig) renew(id oidc.Identity) (oidc.Refresh, error) {
	return r.rp.Renew(context.Background(), id.Refresh.Token, id.Subject)
}

// A SESSION THAT STANDS IS ASKED ABOUT AGAIN AND AGAIN, with the token each answer
// leaves: the new one where the issuer rotates, the same where it sends none.
// Mutation: answer the token that was asked with, and a rotating issuer refuses the
// second time.
func TestAStandingSessionIsRenewedAsOftenAsAsked(t *testing.T) {
	t.Parallel()
	for name, how := range map[string]oidctest.Refreshing{
		"rotating":                         {},
		"the same token again":             {Same: true},
		"no ID token beside it":            {NoIDToken: true},
		"the same token, without ID token": {Same: true, NoIDToken: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, id := renewing(t, how)
			first := id.Refresh
			for i := range 3 {
				next, err := r.renew(id)
				if err != nil {
					t.Fatalf("renewal %d: %v", i+1, err)
				}
				id.Refresh = next
				r.clock.advance(time.Hour)
			}
			if same := id.Refresh == first; same != how.Same {
				t.Errorf("after three renewals the first token is kept: %v, want %v", same, how.Same)
			}
			form, authorized := r.issuer.LastTokenRequest()
			if authorized || form.Has("client_secret") || form.Get("client_id") != clientID || form.Has("scope") {
				t.Errorf("the renewal sent %v (Authorization: %v), want the client id alone beside the token", form, authorized)
			}
		})
	}
}

// ONLY THE ISSUER'S WORD ABOUT THIS PERSON ENDS A SESSION. What may be about the
// client, isn't an answer or doesn't verify ends nothing.
func TestOnlyTheIssuersWordAboutThePersonEndsASession(t *testing.T) {
	t.Parallel()
	reshape := func(shape func(*oidctest.Token)) func(rig, oidc.Identity) {
		return func(r rig, _ oidc.Identity) { r.issuer.Reshape(shape) }
	}
	refuse := func(status int, code string) func(rig, oidc.Identity) {
		return func(r rig, _ oidc.Identity) { r.issuer.RefuseTokens(status, code) }
	}
	for name, c := range map[string]struct {
		before func(rig, oidc.Identity)
		ended  bool
		reason oidc.Reason
	}{
		"signed out at the issuer": {before: func(r rig, id oidc.Identity) { r.issuer.SignOut(id.SessionID) }, ended: true},
		"the account closed":       {before: func(r rig, _ oidc.Identity) { r.issuer.Close(jane.Key) }, ended: true},
		"interaction required":     {before: refuse(http.StatusBadRequest, "interaction_required"), ended: true},
		"login required":           {before: refuse(http.StatusBadRequest, "login_required"), ended: true},
		"another account's answer": {before: reshape(func(tok *oidctest.Token) { tok.Claims["sub"] = "sub-mallory" }), ended: true},

		"consent required":     {before: refuse(http.StatusBadRequest, "consent_required"), reason: oidc.ReasonIssuerRefused},
		"the client refused":   {before: refuse(http.StatusUnauthorized, "invalid_client"), reason: oidc.ReasonIssuerRefused},
		"the grant type":       {before: refuse(http.StatusBadRequest, "unauthorized_client"), reason: oidc.ReasonIssuerRefused},
		"a code not known":     {before: refuse(http.StatusForbidden, "account_blocked"), reason: oidc.ReasonIssuerRefused},
		"no code":              {before: refuse(http.StatusForbidden, ""), reason: oidc.ReasonIssuerRefused},
		"the issuer is down":   {before: refuse(http.StatusBadGateway, "invalid_grant")},
		"too many requests":    {before: refuse(http.StatusTooManyRequests, "invalid_grant")},
		"another issuer":       {before: reshape(func(tok *oidctest.Token) { tok.Claims["iss"] = "https://other.example.com" }), reason: oidc.ReasonIssuer},
		"another client":       {before: reshape(func(tok *oidctest.Token) { tok.Claims["aud"] = "other-company" }), reason: oidc.ReasonAudience},
		"no subject":           {before: reshape(func(tok *oidctest.Token) { tok.Claims["sub"] = "" }), reason: oidc.ReasonSubject},
		"a key not published":  {before: reshape(func(tok *oidctest.Token) { tok.Use(oidctest.KeyUnpublished) }), reason: oidc.ReasonUnknownKey},
		"an unsigned stranger": {before: reshape(func(tok *oidctest.Token) { tok.Use(oidctest.KeyNone); tok.Claims["sub"] = "sub-mallory" }), reason: oidc.ReasonAlgorithm},
		"an expired ID token":  {before: reshape(func(tok *oidctest.Token) { tok.Claims["exp"] = 1 }), reason: oidc.ReasonExpired},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, id := renewing(t, oidctest.Refreshing{})
			c.before(r, id)
			_, err := r.renew(id)
			if err == nil {
				t.Fatal("the renewal answered no error")
			}
			if ended := errors.Is(err, oidc.ErrEnded); ended != c.ended {
				t.Errorf("the session is over: %v (%v), want %v", ended, err, c.ended)
			}
			if got := reasonOf(err); got != c.reason {
				t.Errorf("the reason is %q (%v), want %q", got, err, c.reason)
			}
			if silent := errors.Is(err, oidc.ErrUnreachable); silent != (!c.ended && c.reason == "") {
				t.Errorf("answered as a silent issuer: %v (%v)", silent, err)
			}
			saysNothingItHeld(t, err, r.issuer.LastIDToken(), id.Subject, string(id.Refresh.Token), "sub-mallory")
		})
	}
}

// THE NEW TOKEN IS KEPT ALSO WHERE THE ANSWER BESIDE IT FAILS: the issuer has spent
// the old one by then. Mutation: answer the old token beside an error, and the next
// renewal ends the session.
func TestARotatedTokenIsAnsweredBesideAnIDTokenThatFails(t *testing.T) {
	t.Parallel()
	r, id := renewing(t, oidctest.Refreshing{})
	r.issuer.Reshape(func(tok *oidctest.Token) { tok.Claims["aud"] = "other-company" })
	next, err := r.renew(id)
	if reasonOf(err) != oidc.ReasonAudience || next.Token == id.Refresh.Token || next.Token == "" {
		t.Fatalf("the renewal answered (new token: %v), %v, want the new token and the audience refused",
			next != id.Refresh, err)
	}
	r.issuer.Reshape(nil)
	id.Refresh = next
	if _, err := r.renew(id); err != nil {
		t.Fatalf("the renewal after it: %v", err)
	}
}

// A TOKEN NOBODY ANSWERED FOR IS THE ONE TO ASK WITH AGAIN.
func TestAnUnansweredRenewalKeepsItsToken(t *testing.T) {
	t.Parallel()
	r, id := renewing(t, oidctest.Refreshing{})
	r.issuer.RefuseTokens(http.StatusServiceUnavailable, "")
	if next, err := r.renew(id); next != id.Refresh || !errors.Is(err, oidc.ErrUnreachable) {
		t.Fatalf("the renewal kept its token: %v, %v", next == id.Refresh, err)
	}
	r.issuer.RefuseTokens(0, "")
	if _, err := r.renew(id); err != nil {
		t.Fatalf("once the issuer answers: %v", err)
	}
}

// OFFLINE ACCESS IS ASKED FOR ONLY WHERE THE OPERATOR SAYS SO, in both forms a sign-in
// takes, and it is what outlives a sign-out at the issuer.
func TestOfflineAccessIsAskedForOnlyAsConfigured(t *testing.T) {
	t.Parallel()
	for _, offline := range []bool{false, true} {
		t.Run(fmt.Sprintf("offline=%v", offline), func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.issuer.Refresh(oidctest.Refreshing{OnlyOffline: true})
			rp, err := oidc.New(oidc.Settings{Issuer: r.issuer.URL, ClientID: clientID, RedirectURL: redirect,
				OfflineAccess: offline, Client: r.issuer.Client(), Now: r.clock.now, Fleet: fleet(r.clock.now, 0, 0)})
			if err != nil {
				t.Fatal(err)
			}
			r.rp = rp
			id, err := r.signIn(t, jane)
			if err != nil {
				t.Fatalf("Redeem: %v", err)
			}
			if got := id.Refresh.Token != ""; got != offline {
				t.Fatalf("the sign-in was given a refresh token: %v, want %v", got, offline)
			}
			if !offline {
				return
			}
			r.issuer.SignOut(id.SessionID)
			if id.Refresh, err = r.renew(id); err != nil {
				t.Errorf("after a sign-out at the issuer: %v, want the token still good", err)
			}
			r.issuer.Close(jane.Key)
			if _, err = r.renew(id); !errors.Is(err, oidc.ErrEnded) {
				t.Errorf("after the account is closed: %v, want ErrEnded", err)
			}
		})
	}
}

// A REFRESH TOKEN PRINTS AS NOTHING, whatever prints it.
func TestARefreshTokenIsNeverPrinted(t *testing.T) {
	t.Parallel()
	_, id := renewing(t, oidctest.Refreshing{})
	var logged strings.Builder
	slog.New(slog.NewTextHandler(&logged, nil)).Info("x", "token", id.Refresh.Token, "identity", id)
	for _, said := range []string{fmt.Sprint(id), fmt.Sprintf("%+v|%#v|%s|%q", id, id, id.Refresh.Token, id.Refresh.Token), logged.String()} {
		if strings.Contains(said, string(id.Refresh.Token)) {
			t.Errorf("a refresh token is printed: %s", strings.ReplaceAll(said, string(id.Refresh.Token), "<it>"))
		}
	}
}

func TestARenewalNeedsItsTokenAndSubject(t *testing.T) {
	t.Parallel()
	r, id := renewing(t, oidctest.Refreshing{})
	served := r.issuer.Served("/token")
	for _, asked := range []oidc.Identity{{Subject: id.Subject}, {Refresh: id.Refresh}} {
		if _, err := r.renew(asked); err == nil || errors.Is(err, oidc.ErrEnded) {
			t.Errorf("a renewal of %+v: %v, want it refused and nothing ended", asked, err)
		}
	}
	if got := r.issuer.Served("/token"); got != served {
		t.Errorf("the issuer was asked %d times", got-served)
	}
}

// WHAT THE ISSUER SAYS A TOKEN LIVES IS ANSWERED WITH IT, at the sign-in and at each
// renewal, and a token left past it is over. An issuer that says nothing, or nothing
// that makes sense, is never refused for it. Mutations: read it off one answer alone;
// fail the answer on a value that is no number.
func TestATokensLifeIsAnsweredWithIt(t *testing.T) {
	t.Parallel()
	const idle = 30 * time.Minute
	r, id := renewing(t, oidctest.Refreshing{Idle: idle})
	if id.Refresh.Lasts != idle {
		t.Errorf("the sign-in's token lasts %v, want %v", id.Refresh.Lasts, idle)
	}
	for i := range 3 {
		r.clock.advance(idle - time.Minute)
		next, err := r.renew(id)
		if err != nil || next.Lasts != idle {
			t.Fatalf("renewal %d: %v, lasts %v, want %v", i+1, err, next.Lasts, idle)
		}
		id.Refresh = next
	}
	r.issuer.Refresh(oidctest.Refreshing{Idle: idle, Unstated: true})
	next, err := r.renew(id)
	if err != nil || next.Lasts != 0 {
		t.Fatalf("a renewal that states nothing: %v, lasts %v, want none", err, next.Lasts)
	}
	id.Refresh = next
	r.clock.advance(idle)
	if _, err := r.renew(id); !errors.Is(err, oidc.ErrEnded) {
		t.Errorf("a token left past its life: %v, want ErrEnded", err)
	}
}

// A NEW TOKEN THAT CAN'T BE KEPT LEAVES NONE TO ASK WITH: the issuer has spent the one it
// replaces, which asked with again would end the sign-in. Mutation: answer the old one.
func TestANewTokenThatCantBeKeptLeavesNone(t *testing.T) {
	t.Parallel()
	r, id := renewing(t, oidctest.Refreshing{})
	r.issuer.Refresh(oidctest.Refreshing{Long: true})
	if next, err := r.renew(id); err != nil || next.Token != "" {
		t.Errorf("the renewal answered %d bytes to ask with, %v, want a good answer and none", len(next.Token), err)
	}
}
