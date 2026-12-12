package oidc_test

import (
	"context"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/oidc/oidctest"
)

// A DISABLE IS READ ONLY FROM A SIGNED, TYPED, RECENT SECURITY EVENT FOR THIS
// CLIENT, naming one subject at this issuer. The control is the issuer's own
// notice, which verifies and names jane's pairwise subject; each case changes
// one thing and must be refused for its own reason. Mutation: drop any one
// check in notice or eventSubject and its case passes.
func TestADisableIsRefusedForEachReason(t *testing.T) {
	const disabled = oidc.EventAccountDisabled
	for _, c := range []struct {
		name  string
		shape func(r rig, tok *oidctest.Token)
		want  oidc.Reason
	}{
		{"control", func(rig, *oidctest.Token) {}, ""},
		{"untyped", func(_ rig, tok *oidctest.Token) { delete(tok.Header, "typ") }, oidc.ReasonType},
		{"an ID token's type", func(_ rig, tok *oidctest.Token) { tok.Header["typ"] = "JWT" }, oidc.ReasonType},
		{"a logout token's type", func(_ rig, tok *oidctest.Token) { tok.Header["typ"] = "logout+jwt" },
			oidc.ReasonType},
		{"unsigned", func(_ rig, tok *oidctest.Token) { tok.Use(oidctest.KeyNone) }, oidc.ReasonAlgorithm},
		{"an HMAC", func(_ rig, tok *oidctest.Token) { tok.Use(oidctest.KeyHMAC) }, oidc.ReasonAlgorithm},
		{"a key the issuer does not publish", func(_ rig, tok *oidctest.Token) { tok.Use(oidctest.KeyUnpublished) },
			oidc.ReasonUnknownKey},
		{"a forged signature", func(_ rig, tok *oidctest.Token) {
			tok.Mangle = func(s string) string { return s[:len(s)-4] + "AAAA" }
		}, oidc.ReasonSignature},
		{"another issuer", func(_ rig, tok *oidctest.Token) { tok.Claims["iss"] = "https://other.example.com" },
			oidc.ReasonIssuer},
		{"another client", func(_ rig, tok *oidctest.Token) { tok.Claims["aud"] = "another-company" },
			oidc.ReasonAudience},
		{"no iat", func(_ rig, tok *oidctest.Token) { delete(tok.Claims, "iat") }, oidc.ReasonIssuedAt},
		{"stale", func(r rig, tok *oidctest.Token) {
			tok.Claims["iat"] = r.clock.now().Add(-oidc.EventLifetime - oidc.Skew - time.Second).Unix()
		}, oidc.ReasonIssuedAt},
		{"from the future", func(r rig, tok *oidctest.Token) {
			tok.Claims["iat"] = r.clock.now().Add(oidc.Skew + time.Minute).Unix()
		}, oidc.ReasonIssuedAt},
		{"expired", func(r rig, tok *oidctest.Token) {
			tok.Claims["exp"] = r.clock.now().Add(-oidc.Skew - time.Second).Unix()
		}, oidc.ReasonExpired},
		{"no jti", func(_ rig, tok *oidctest.Token) { delete(tok.Claims, "jti") }, oidc.ReasonNoticeID},
		{"a nonce", func(_ rig, tok *oidctest.Token) { tok.Claims["nonce"] = "n" }, oidc.ReasonNonce},
		{"a null nonce", func(_ rig, tok *oidctest.Token) { tok.Claims["nonce"] = nil }, oidc.ReasonNonce},
		{"no events", func(_ rig, tok *oidctest.Token) { delete(tok.Claims, "events") }, oidc.ReasonEvent},
		{"another event", func(_ rig, tok *oidctest.Token) {
			tok.Claims["events"] = map[string]any{
				"https://schemas.openid.net/secevent/risc/event-type/account-enabled": map[string]any{}}
		}, oidc.ReasonEvent},
		{"a second event beside it", func(_ rig, tok *oidctest.Token) {
			tok.Claims["events"] = map[string]any{disabled: map[string]any{},
				"https://schemas.openid.net/secevent/risc/event-type/account-purged": map[string]any{}}
		}, oidc.ReasonEvent},
		{"an event that is not an object", func(_ rig, tok *oidctest.Token) {
			tok.Claims["events"] = map[string]any{disabled: "yes"}
		}, oidc.ReasonEvent},
		{"no subject", func(_ rig, tok *oidctest.Token) { delete(tok.Claims, "sub_id") }, oidc.ReasonSubject},
		{"an address for a subject", func(_ rig, tok *oidctest.Token) {
			tok.Claims["sub_id"] = map[string]any{"format": "email", "email": "jane@example.com"}
		}, oidc.ReasonSubject},
		{"a subject at another issuer", func(r rig, tok *oidctest.Token) {
			tok.Claims["sub_id"] = map[string]any{"format": "iss_sub", "iss": "https://other.example.com",
				"sub": r.issuer.Subject(clientID, "jane")}
		}, oidc.ReasonSubject},
		{"two subjects that disagree", func(_ rig, tok *oidctest.Token) { tok.Claims["sub"] = "somebody-else" },
			oidc.ReasonSubject},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			tok := r.issuer.Notice(oidc.TypeSecurityEvent, r.issuer.DisableClaims(clientID, "jane"))
			c.shape(r, tok)
			got, err := r.rp.VerifyDisable(context.Background(), r.issuer.Sign(t, tok))
			if reason := reasonOf(err); reason != c.want || (c.want == "" && err != nil) {
				t.Fatalf("answered %v (reason %q), want reason %q", err, reason, c.want)
			}
			if c.want == "" && got.Subject != r.issuer.Subject(clientID, "jane") {
				t.Errorf("the disable names %q, want jane's subject", got.Subject)
			}
		})
	}
}

// THE RISC PROFILE'S OWN SUBJECT, inside the event, names the same pair as
// RFC 9493's sub_id, in either spelling an issuer sends it. Mutation: read
// only sub_id and both cases are refused for their subject.
func TestADisableReadsTheSubjectTheEventItselfNames(t *testing.T) {
	for _, subject := range []map[string]any{
		{"subject_type": "iss-sub"},
		{"format": "iss_sub"},
	} {
		r := newRig(t)
		claims := r.issuer.DisableClaims(clientID, "jane")
		subject["iss"], subject["sub"] = r.issuer.URL, r.issuer.Subject(clientID, "jane")
		delete(claims, "sub_id")
		claims["events"] = map[string]any{oidc.EventAccountDisabled: map[string]any{"subject": subject}}
		got, err := r.rp.VerifyDisable(context.Background(),
			r.issuer.Sign(t, r.issuer.Notice("application/secevent+jwt", claims)))
		if err != nil || got.Subject != subject["sub"] {
			t.Errorf("%v: answered %+v, %v; want jane's subject", subject, got, err)
		}
	}
}

// A LOGOUT IS READ ONLY FROM A SIGNED, RECENT, UNEXPIRED LOGOUT TOKEN FOR THIS
// CLIENT, typed as one or untyped, carrying the logout event and a sub or a
// sid, and no nonce. The control carries both and verifies. Mutation: drop any
// one check in VerifyLogout or notice and its case passes.
func TestALogoutIsRefusedForEachReason(t *testing.T) {
	for _, c := range []struct {
		name  string
		shape func(r rig, tok *oidctest.Token)
		want  oidc.Reason
	}{
		{"control", func(rig, *oidctest.Token) {}, ""},
		{"a sub alone", func(_ rig, tok *oidctest.Token) { delete(tok.Claims, "sid") }, ""},
		{"a sid alone", func(_ rig, tok *oidctest.Token) { delete(tok.Claims, "sub") }, ""},
		{"untyped", func(_ rig, tok *oidctest.Token) { delete(tok.Header, "typ") }, ""},
		{"an ID token's type", func(_ rig, tok *oidctest.Token) { tok.Header["typ"] = "JWT" }, oidc.ReasonType},
		{"a security event's type", func(_ rig, tok *oidctest.Token) { tok.Header["typ"] = "secevent+jwt" },
			oidc.ReasonType},
		{"unsigned", func(_ rig, tok *oidctest.Token) { tok.Use(oidctest.KeyNone) }, oidc.ReasonAlgorithm},
		{"a forged signature", func(_ rig, tok *oidctest.Token) {
			tok.Mangle = func(s string) string { return s[:len(s)-4] + "AAAA" }
		}, oidc.ReasonSignature},
		{"another issuer", func(_ rig, tok *oidctest.Token) { tok.Claims["iss"] = "https://other.example.com" },
			oidc.ReasonIssuer},
		{"another client", func(_ rig, tok *oidctest.Token) { tok.Claims["aud"] = "another-company" },
			oidc.ReasonAudience},
		{"stale", func(r rig, tok *oidctest.Token) {
			tok.Claims["iat"] = r.clock.now().Add(-oidc.LogoutLifetime - oidc.Skew - time.Second).Unix()
		}, oidc.ReasonIssuedAt},
		{"no exp", func(_ rig, tok *oidctest.Token) { delete(tok.Claims, "exp") }, oidc.ReasonExpired},
		{"expired", func(r rig, tok *oidctest.Token) {
			tok.Claims["exp"] = r.clock.now().Add(-oidc.Skew - time.Second).Unix()
		}, oidc.ReasonExpired},
		{"no jti", func(_ rig, tok *oidctest.Token) { delete(tok.Claims, "jti") }, oidc.ReasonNoticeID},
		{"a nonce", func(_ rig, tok *oidctest.Token) { tok.Claims["nonce"] = "n" }, oidc.ReasonNonce},
		{"no logout event", func(_ rig, tok *oidctest.Token) {
			tok.Claims["events"] = map[string]any{oidc.EventAccountDisabled: map[string]any{}}
		}, oidc.ReasonEvent},
		{"a logout event that is not an object", func(_ rig, tok *oidctest.Token) {
			tok.Claims["events"] = map[string]any{oidc.EventLogout: true}
		}, oidc.ReasonEvent},
		{"neither sub nor sid", func(_ rig, tok *oidctest.Token) {
			delete(tok.Claims, "sub")
			delete(tok.Claims, "sid")
		}, oidc.ReasonSubject},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			tok := r.issuer.Notice(oidc.TypeLogout, r.issuer.LogoutClaims(clientID, "jane", "sid-7"))
			c.shape(r, tok)
			got, err := r.rp.VerifyLogout(context.Background(), r.issuer.Sign(t, tok))
			if reason := reasonOf(err); reason != c.want || (c.want == "" && err != nil) {
				t.Fatalf("answered %v (reason %q), want reason %q", err, reason, c.want)
			}
			if c.want == "" && got.ID == "" {
				t.Errorf("a verified logout names no jti: %+v", got)
			}
		})
	}
}
