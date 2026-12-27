package oidc_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/oidc/oidctest"
)

const (
	clientID = "acme-company"
	redirect = "https://acme.example.com/auth/oidc/callback"
)

var jane = oidctest.Person{Key: "jane", Email: "jane@example.com"}

// clock is the one clock the issuer and the relying party read, moved only
// by the test.
type clock struct {
	mu sync.Mutex
	at time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

// fleet is the fleet's time as a node whose own clock is now measures it: skew ahead
// of the fleet's, within the error stated.
func fleet(now func() time.Time, skew, within time.Duration) fleettime.Clock {
	return fleettime.New(now, func() (time.Duration, time.Duration, bool) { return skew, within, true })
}

type rig struct {
	issuer *oidctest.Issuer
	rp     *oidc.RelyingParty
	clock  *clock
}

// on is r with its relying party on a node of its own clock and measure.
func (r rig) on(t *testing.T, now func() time.Time, measured fleettime.Clock) rig {
	t.Helper()
	rp, err := oidc.New(oidc.Settings{Issuer: r.issuer.URL, ClientID: clientID, RedirectURL: redirect,
		Client: r.issuer.Client(), Now: now, Fleet: measured})
	if err != nil {
		t.Fatal(err)
	}
	r.rp = rp
	return r
}

func newRig(t *testing.T, opts ...oidctest.Option) rig {
	t.Helper()
	clk := &clock{at: time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)}
	issuer := oidctest.New(t, append([]oidctest.Option{oidctest.WithClock(clk.now)}, opts...)...)
	rp, err := oidc.New(oidc.Settings{
		Issuer: issuer.URL, ClientID: clientID, RedirectURL: redirect,
		Client: issuer.Client(), Now: clk.now, Fleet: fleet(clk.now, 0, 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	return rig{issuer: issuer, rp: rp, clock: clk}
}

// begin starts a flight and takes it through the issuer as p.
func (r rig) begin(t *testing.T, p oidctest.Person) (oidc.Flight, oidctest.Callback) {
	t.Helper()
	f, err := oidc.NewFlight(r.clock.now())
	if err != nil {
		t.Fatal(err)
	}
	at, err := r.rp.AuthorizationURL(context.Background(), f, oidc.PromptDefault)
	if err != nil {
		t.Fatalf("AuthorizationURL: %v", err)
	}
	cb, err := r.issuer.Authorize(at, p)
	if err != nil {
		t.Fatal(err)
	}
	if !f.StateMatches(cb.State) {
		t.Fatal("the issuer returned a state that is not the flight's")
	}
	return f, cb
}

func (r rig) signIn(t *testing.T, p oidctest.Person) (oidc.Identity, error) {
	t.Helper()
	f, cb := r.begin(t, p)
	return r.rp.Redeem(context.Background(), f, cb.Code)
}

func reasonOf(err error) oidc.Reason {
	var refused *oidc.Refusal
	if errors.As(err, &refused) {
		return refused.Reason
	}
	return ""
}

func TestASignInVerifiesUnderEveryKeyTypeTheEngineAccepts(t *testing.T) {
	for _, c := range []struct {
		name string
		key  oidctest.Key
		alg  string
	}{
		{"RS256", oidctest.KeyRSA, ""},
		{"PS256", oidctest.KeyRSA, "PS256"},
		{"ES256", oidctest.KeyEC, ""},
		{"EdDSA", oidctest.KeyEd25519, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.issuer.Reshape(func(tok *oidctest.Token) {
				tok.Use(c.key)
				if c.alg != "" {
					tok.Header["alg"] = c.alg
				}
			})
			id, err := r.signIn(t, jane)
			if err != nil {
				t.Fatalf("Redeem: %v", err)
			}
			want := oidc.Identity{Issuer: r.issuer.URL, ClientID: clientID, Subject: r.issuer.Subject(clientID, jane.Key),
				Email: jane.Email, SessionID: "sid-1", Refresh: id.Refresh}
			if id != want || id.Refresh.Token == "" {
				t.Errorf("identity %+v, want %+v", id, want)
			}
		})
	}
}

// TestAnIDTokenIsRefusedForEachReason is ADR-0185's list of refusals, each its
// own reason, and none of them saying anything the token held.
func TestAnIDTokenIsRefusedForEachReason(t *testing.T) {
	skewed := func(d time.Duration) func(r rig) any {
		return func(r rig) any { return r.clock.now().Add(d).Unix() }
	}
	for _, c := range []struct {
		name  string
		doc   func(map[string]any)
		shape func(r rig, tok *oidctest.Token)
		want  oidc.Reason
	}{
		{name: "a five-part token, as an encrypted one is", want: oidc.ReasonMalformed,
			shape: func(_ rig, tok *oidctest.Token) { tok.Mangle = func(s string) string { return s + ".e30.e30" } }},
		{name: "a segment that is not base64url", want: oidc.ReasonMalformed,
			shape: func(_ rig, tok *oidctest.Token) { tok.Mangle = func(s string) string { return "*" + s } }},
		{name: "a token past the length bound", want: oidc.ReasonMalformed,
			shape: func(_ rig, tok *oidctest.Token) { tok.Claims["padding"] = strings.Repeat("a", 17<<10) }},
		{name: "alg none", want: oidc.ReasonAlgorithm,
			shape: func(_ rig, tok *oidctest.Token) { tok.Use(oidctest.KeyNone) }},
		{name: "alg none, though the issuer publishes it", want: oidc.ReasonAlgorithm,
			doc:   publishing("RS256", "none", "HS256"),
			shape: func(_ rig, tok *oidctest.Token) { tok.Use(oidctest.KeyNone) }},
		{name: "HS256 keyed with the issuer's public key", want: oidc.ReasonAlgorithm,
			doc:   publishing("RS256", "HS256"),
			shape: func(_ rig, tok *oidctest.Token) { tok.Use(oidctest.KeyHMAC) }},
		{name: "an algorithm the issuer does not publish", want: oidc.ReasonAlgorithm,
			doc:   publishing("RS256"),
			shape: func(_ rig, tok *oidctest.Token) { tok.Use(oidctest.KeyEC) }},
		{name: "no algorithm at all", want: oidc.ReasonAlgorithm,
			shape: func(_ rig, tok *oidctest.Token) { delete(tok.Header, "alg") }},
		{name: "a critical header", want: oidc.ReasonCritical,
			shape: func(_ rig, tok *oidctest.Token) { tok.Header["crit"] = []string{"exp"} }},
		{name: "a key id the set does not hold", want: oidc.ReasonUnknownKey,
			shape: func(_ rig, tok *oidctest.Token) { tok.Use(oidctest.KeyUnpublished) }},
		{name: "a key published for encryption", want: oidc.ReasonUnknownKey,
			shape: func(_ rig, tok *oidctest.Token) {
				tok.Use(oidctest.KeyUnpublished)
				tok.Header["kid"] = oidctest.EncryptionKeyID
			}},
		{name: "an RSA key under 2048 bits", want: oidc.ReasonKeyType,
			shape: func(_ rig, tok *oidctest.Token) { tok.Use(oidctest.KeyWeakRSA) }},
		{name: "an EC algorithm naming the RSA key", want: oidc.ReasonKeyType,
			shape: func(_ rig, tok *oidctest.Token) {
				tok.Use(oidctest.KeyEC)
				tok.Header["kid"] = oidctest.KeyID(oidctest.KeyRSA)
			}},
		{name: "a signature by another key", want: oidc.ReasonSignature,
			shape: func(_ rig, tok *oidctest.Token) {
				tok.Use(oidctest.KeyUnpublished)
				tok.Header["kid"] = oidctest.KeyID(oidctest.KeyRSA)
			}},
		{name: "claims changed after signing", want: oidc.ReasonSignature,
			shape: func(_ rig, tok *oidctest.Token) {
				tok.Mangle = func(s string) string {
					parts := strings.Split(s, ".")
					raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
					parts[1] = base64.RawURLEncoding.EncodeToString(
						[]byte(strings.Replace(string(raw), "jane@", "mallory@", 1)))
					return strings.Join(parts, ".")
				}
			}},
		{name: "another issuer", want: oidc.ReasonIssuer,
			shape: func(_ rig, tok *oidctest.Token) { tok.Claims["iss"] = "https://issuer.example.com" }},
		{name: "the issuer with a trailing slash", want: oidc.ReasonIssuer,
			shape: func(r rig, tok *oidctest.Token) { tok.Claims["iss"] = r.issuer.URL + "/" }},
		{name: "another audience", want: oidc.ReasonAudience,
			shape: func(_ rig, tok *oidctest.Token) { tok.Claims["aud"] = "other-company" }},
		{name: "two audiences and no azp", want: oidc.ReasonAuthorizedParty,
			shape: func(_ rig, tok *oidctest.Token) { tok.Claims["aud"] = []string{clientID, "other-company"} }},
		{name: "two audiences and another azp", want: oidc.ReasonAuthorizedParty,
			shape: func(_ rig, tok *oidctest.Token) {
				tok.Claims["aud"], tok.Claims["azp"] = []string{clientID, "other-company"}, "other-company"
			}},
		{name: "one audience and another azp", want: oidc.ReasonAuthorizedParty,
			shape: func(_ rig, tok *oidctest.Token) { tok.Claims["azp"] = "other-company" }},
		{name: "no nonce", want: oidc.ReasonNonce,
			shape: func(_ rig, tok *oidctest.Token) { delete(tok.Claims, "nonce") }},
		{name: "another flight's nonce", want: oidc.ReasonNonce,
			shape: func(_ rig, tok *oidctest.Token) { tok.Claims["nonce"] = "bm9uY2Utb2YtYW5vdGhlci1mbGlnaHQ" }},
		{name: "no expiry", want: oidc.ReasonExpired,
			shape: func(_ rig, tok *oidctest.Token) { delete(tok.Claims, "exp") }},
		{name: "expired past the skew", want: oidc.ReasonExpired,
			shape: func(r rig, tok *oidctest.Token) { tok.Claims["exp"] = skewed(-oidc.Skew - time.Second)(r) }},
		{name: "an expiry given as a string", want: oidc.ReasonMalformed,
			shape: func(r rig, tok *oidctest.Token) { tok.Claims["exp"] = "4102444800" }},
		{name: "no issue instant", want: oidc.ReasonIssuedAt,
			shape: func(_ rig, tok *oidctest.Token) { delete(tok.Claims, "iat") }},
		{name: "issued in the future past the skew", want: oidc.ReasonIssuedAt,
			shape: func(r rig, tok *oidctest.Token) { tok.Claims["iat"] = skewed(oidc.Skew + time.Second)(r) }},
		{name: "issued before the flight began", want: oidc.ReasonIssuedAt,
			shape: func(r rig, tok *oidctest.Token) { tok.Claims["iat"] = skewed(-oidc.Skew - time.Second)(r) }},
		{name: "not valid until past the skew", want: oidc.ReasonNotYetValid,
			shape: func(r rig, tok *oidctest.Token) { tok.Claims["nbf"] = skewed(oidc.Skew + time.Second)(r) }},
		{name: "no subject", want: oidc.ReasonSubject,
			shape: func(_ rig, tok *oidctest.Token) { tok.Claims["sub"] = "" }},
		{name: "a subject over 255 characters", want: oidc.ReasonSubject,
			shape: func(_ rig, tok *oidctest.Token) { tok.Claims["sub"] = strings.Repeat("s", 256) }},
		{name: "a subject outside ASCII", want: oidc.ReasonSubject,
			shape: func(_ rig, tok *oidctest.Token) { tok.Claims["sub"] = "jané" }},
		{name: "email_verified false", want: oidc.ReasonEmailUnverified,
			shape: func(_ rig, tok *oidctest.Token) { tok.Claims["email_verified"] = false }},
		{name: "email_verified as a string", want: oidc.ReasonEmailUnverified,
			shape: func(_ rig, tok *oidctest.Token) { tok.Claims["email_verified"] = "true" }},
		{name: "no email_verified", want: oidc.ReasonEmailUnverified,
			shape: func(_ rig, tok *oidctest.Token) { delete(tok.Claims, "email_verified") }},
		{name: "no address", want: oidc.ReasonEmail,
			shape: func(_ rig, tok *oidctest.Token) { delete(tok.Claims, "email") }},
		{name: "an address with a control character", want: oidc.ReasonEmail,
			shape: func(_ rig, tok *oidctest.Token) { tok.Claims["email"] = "jane@example.com\n" }},
		{name: "an address with a bidirectional override", want: oidc.ReasonEmail,
			shape: func(_ rig, tok *oidctest.Token) { tok.Claims["email"] = "jane\u202e@example.com" }},
		{name: "an address over 320 bytes", want: oidc.ReasonEmail,
			shape: func(_ rig, tok *oidctest.Token) { tok.Claims["email"] = strings.Repeat("é", 155) + "@example.com" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			if c.doc != nil {
				r.issuer.Document(c.doc)
			}
			r.issuer.Reshape(func(tok *oidctest.Token) { c.shape(r, tok) })
			id, err := r.signIn(t, jane)
			if got := reasonOf(err); got != c.want {
				t.Fatalf("Redeem answered %+v, %v (reason %q); want reason %q", id, err, got, c.want)
			}
			if id != (oidc.Identity{}) {
				t.Errorf("a refusal answered an identity: %+v", id)
			}
			saysNothingItHeld(t, err, r.issuer.LastIDToken(), jane.Email, r.issuer.Subject(clientID, jane.Key))
		})
	}
}

// saysNothingItHeld fails if an error carries any part of a token or a claim.
func saysNothingItHeld(t *testing.T, err error, token string, values ...string) {
	t.Helper()
	text := err.Error()
	for _, part := range append(strings.Split(token, "."), values...) {
		if len(part) >= 8 && strings.Contains(text, part) {
			t.Errorf("the error %q carries %q", text, part)
		}
	}
}

func publishing(algs ...string) func(map[string]any) {
	return func(doc map[string]any) { doc["id_token_signing_alg_values_supported"] = algs }
}

// TestTheBoundsAdmitWhatLiesWithinTheSkew proves each instant is held to the
// skew and no tighter, so a refusal above is the bound and not an accident.
func TestTheBoundsAdmitWhatLiesWithinTheSkew(t *testing.T) {
	for _, c := range []struct {
		name  string
		claim string
		by    time.Duration
	}{
		{"expired within the skew", "exp", -oidc.Skew + time.Second},
		{"issued ahead within the skew", "iat", oidc.Skew - time.Second},
		{"issued before the flight within the skew", "iat", -oidc.Skew + time.Second},
		{"valid from within the skew", "nbf", oidc.Skew - time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.issuer.Reshape(func(tok *oidctest.Token) { tok.Claims[c.claim] = r.clock.now().Add(c.by).Unix() })
			if _, err := r.signIn(t, jane); err != nil {
				t.Fatalf("Redeem: %v", err)
			}
		})
	}
}

// AN INTERNATIONALIZED ADDRESS IS TAKEN AS THE ISSUER NAMES IT: an issuer
// takes addresses past ASCII (RFC 6532), and an invitation to one is redeemed
// only if its ID token's `email` reaches the comparison.
//
// Mutation: hold `email` to printable ASCII, as `sub` is, and this goes red.
func TestAnInternationalizedAddressIsTakenAsTheIssuerNamesIt(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	id, err := r.signIn(t, oidctest.Person{Key: "zoe", Email: "zo\u00eb@b\u00fccher.example"})
	if err != nil || id.Email != "zo\u00eb@b\u00fccher.example" {
		t.Errorf("signed in %+v (%v), want the address as the issuer named it", id, err)
	}
}

func TestSeveralAudiencesAreAdmittedWhenAzpNamesThisClient(t *testing.T) {
	r := newRig(t)
	r.issuer.Reshape(func(tok *oidctest.Token) {
		tok.Claims["aud"], tok.Claims["azp"] = []string{"other-company", clientID}, clientID
	})
	if _, err := r.signIn(t, jane); err != nil {
		t.Fatalf("Redeem: %v", err)
	}
}

func TestOnePersonIsADifferentSubjectToEachClient(t *testing.T) {
	r := newRig(t)
	other, err := oidc.New(oidc.Settings{Issuer: r.issuer.URL, ClientID: "globex-company",
		RedirectURL: "https://globex.example.com/auth/oidc/callback", Client: r.issuer.Client(), Now: r.clock.now,
		Fleet: fleet(r.clock.now, 0, 0)})
	if err != nil {
		t.Fatal(err)
	}
	mine, err := r.signIn(t, jane)
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := rig{issuer: r.issuer, rp: other, clock: r.clock}.signIn(t, jane)
	if err != nil {
		t.Fatal(err)
	}
	if mine.Subject == theirs.Subject {
		t.Errorf("both clients see subject %q for one person", mine.Subject)
	}
}

func TestDiscoveryRefusesAnIssuerThisEngineCannotSignInWith(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(r rig, doc map[string]any)
	}{
		{"another issuer", func(_ rig, doc map[string]any) { doc["issuer"] = "https://issuer.example.com" }},
		{"the issuer with a trailing slash", func(r rig, doc map[string]any) { doc["issuer"] = r.issuer.URL + "/" }},
		{"an http authorization endpoint", func(_ rig, doc map[string]any) {
			doc["authorization_endpoint"] = "http://issuer.example.com/authorize"
		}},
		{"no token endpoint", func(_ rig, doc map[string]any) { delete(doc, "token_endpoint") }},
		{"an http key set", func(_ rig, doc map[string]any) { doc["jwks_uri"] = "http://issuer.example.com/keys" }},
		{"no code flow", func(_ rig, doc map[string]any) { doc["response_types_supported"] = []string{"id_token"} }},
		{"PKCE without S256", func(_ rig, doc map[string]any) {
			doc["code_challenge_methods_supported"] = []string{"plain"}
		}},
		{"only algorithms the engine refuses", func(_ rig, doc map[string]any) {
			doc["id_token_signing_alg_values_supported"] = []string{"HS256", "none"}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.issuer.Document(func(doc map[string]any) { c.edit(r, doc) })
			f, err := oidc.NewFlight(r.clock.now())
			if err != nil {
				t.Fatal(err)
			}
			at, err := r.rp.AuthorizationURL(context.Background(), f, oidc.PromptDefault)
			if !errors.Is(err, oidc.ErrUnusable) || !errors.Is(err, oidc.ErrUnreachable) {
				t.Errorf("AuthorizationURL answered %q, %v; want ErrUnusable, which is ErrUnreachable", at, err)
			}
		})
	}
}

func TestAnIssuerThatListsNoPKCEMethodsIsSignedInWithS256(t *testing.T) {
	r := newRig(t)
	r.issuer.Document(func(doc map[string]any) { delete(doc, "code_challenge_methods_supported") })
	if _, err := r.signIn(t, jane); err != nil {
		t.Fatalf("Redeem: %v", err)
	}
}

func TestAFailedDiscoveryIsReadAgainOnlyAfterItsFloor(t *testing.T) {
	r := newRig(t)
	r.issuer.Document(func(doc map[string]any) { doc["issuer"] = "https://issuer.example.com" })
	f, err := oidc.NewFlight(r.clock.now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.rp.AuthorizationURL(context.Background(), f, oidc.PromptDefault); !errors.Is(err, oidc.ErrUnusable) {
		t.Fatalf("a wrong document answered %v", err)
	}
	r.issuer.Document(nil)
	if _, err := r.rp.AuthorizationURL(context.Background(), f, oidc.PromptDefault); !errors.Is(err, oidc.ErrUnusable) {
		t.Errorf("within the floor answered %v, want the kept failure", err)
	}
	if n := r.issuer.Served("/.well-known/openid-configuration"); n != 1 {
		t.Errorf("discovery read %d times within the floor, want once", n)
	}
	r.clock.advance(10 * time.Second)
	if _, err := r.rp.AuthorizationURL(context.Background(), f, oidc.PromptDefault); err != nil {
		t.Errorf("past the floor answered %v, want the corrected document", err)
	}
}

func TestADocumentIsKeptAndReadOncePerSignIn(t *testing.T) {
	r := newRig(t)
	for range 3 {
		if _, err := r.signIn(t, jane); err != nil {
			t.Fatal(err)
		}
	}
	if n := r.issuer.Served("/.well-known/openid-configuration"); n != 1 {
		t.Errorf("discovery read %d times for three sign-ins, want once", n)
	}
	if n := r.issuer.Served("/keys"); n != 1 {
		t.Errorf("the key set read %d times for three sign-ins, want once", n)
	}
}

func TestAKeyTheIssuerRotatesInIsFoundByOneReadPastTheFloor(t *testing.T) {
	r := newRig(t)
	if _, err := r.signIn(t, jane); err != nil {
		t.Fatal(err)
	}
	r.issuer.Publish(oidctest.KeyUnpublished)
	r.issuer.Reshape(func(tok *oidctest.Token) { tok.Use(oidctest.KeyUnpublished) })
	if _, err := r.signIn(t, jane); reasonOf(err) != oidc.ReasonUnknownKey {
		t.Errorf("within the floor answered %v, want the key unknown", err)
	}
	if n := r.issuer.Served("/keys"); n != 1 {
		t.Errorf("the key set read %d times within the floor, want once", n)
	}
	r.clock.advance(time.Minute)
	if _, err := r.signIn(t, jane); err != nil {
		t.Errorf("past the floor answered %v, want the rotated key found", err)
	}
	if n := r.issuer.Served("/keys"); n != 2 {
		t.Errorf("the key set read %d times, want twice", n)
	}
}

func TestAWithdrawnKeyStopsVerifyingOnceTheSetIsReadAgain(t *testing.T) {
	r := newRig(t)
	r.issuer.Reshape(func(tok *oidctest.Token) { tok.Use(oidctest.KeyEC) })
	if _, err := r.signIn(t, jane); err != nil {
		t.Fatal(err)
	}
	r.issuer.Withdraw(oidctest.KeyEC)
	r.clock.advance(time.Hour)
	if _, err := r.signIn(t, jane); reasonOf(err) != oidc.ReasonUnknownKey {
		t.Errorf("past the set's lifetime answered %v, want the withdrawn key unknown", err)
	}
}

func TestTheAuthorizationRequestCarriesTheS256ChallengeOfTheFlightsVerifier(t *testing.T) {
	r := newRig(t)
	f, err := oidc.NewFlight(r.clock.now())
	if err != nil {
		t.Fatal(err)
	}
	at, err := r.rp.AuthorizationURL(context.Background(), f, oidc.PromptDefault)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(at)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(f.Verifier))
	want := map[string]string{
		"response_type": "code", "client_id": clientID, "redirect_uri": redirect, "scope": "openid email",
		"state": f.State, "nonce": f.Nonce, "code_challenge_method": "S256",
		"code_challenge": base64.RawURLEncoding.EncodeToString(sum[:]),
	}
	q := u.Query()
	for name, value := range want {
		if got := q.Get(name); got != value {
			t.Errorf("%s = %q, want %q", name, got, value)
		}
	}
	if strings.Contains(at, f.Verifier) || strings.Contains(strings.ToLower(at), "plain") {
		t.Errorf("the authorization request carries the verifier or plain: %s", at)
	}
	if q.Has("prompt") {
		t.Errorf("a request that asks nothing carries prompt=%q", q.Get("prompt"))
	}
}

// A REQUEST THAT ASKS THE PERSON TO SIGN IN AGAIN SAYS SO, as linking an
// account does: prompt=login, so the account linked is the one proved now.
func TestARequestThatAsksASignInAgainCarriesPromptLogin(t *testing.T) {
	r := newRig(t)
	f, err := oidc.NewFlight(r.clock.now())
	if err != nil {
		t.Fatal(err)
	}
	at, err := r.rp.AuthorizationURL(context.Background(), f, oidc.PromptLogin)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(at)
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Query().Get("prompt"); got != "login" {
		t.Errorf("prompt = %q, want login", got)
	}
}

func TestTheTokenRequestCarriesTheVerifierAndNoSecret(t *testing.T) {
	r := newRig(t)
	f, cb := r.begin(t, jane)
	if _, err := r.rp.Redeem(context.Background(), f, cb.Code); err != nil {
		t.Fatal(err)
	}
	form, authorized := r.issuer.LastTokenRequest()
	if form.Get("code_verifier") != f.Verifier || form.Get("client_id") != clientID ||
		form.Get("redirect_uri") != redirect || form.Get("grant_type") != "authorization_code" {
		t.Errorf("the token request is %v", form)
	}
	if form.Has("client_secret") || authorized {
		t.Error("a public client sent a secret")
	}
}

func TestTheIssuerRefusesAVerifierThatIsNotTheFlights(t *testing.T) {
	r := newRig(t)
	f, cb := r.begin(t, jane)
	other, err := oidc.NewFlight(r.clock.now())
	if err != nil {
		t.Fatal(err)
	}
	f.Verifier = other.Verifier
	_, err = r.rp.Redeem(context.Background(), f, cb.Code)
	var refused *oidc.Refusal
	if !errors.As(err, &refused) || refused.Reason != oidc.ReasonIssuerRefused || refused.IssuerError != "invalid_grant" {
		t.Errorf("Redeem answered %v, want the issuer's invalid_grant", err)
	}
}

func TestAPlainChallengeIsRefusedAtTheTokenEndpoint(t *testing.T) {
	r := newRig(t)
	f, err := oidc.NewFlight(r.clock.now())
	if err != nil {
		t.Fatal(err)
	}
	q := url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {redirect},
		"scope": {"openid email"}, "state": {f.State}, "nonce": {f.Nonce},
		"code_challenge": {f.Verifier}, "code_challenge_method": {"plain"}}
	cb, err := r.issuer.Authorize(r.issuer.URL+"/authorize?"+q.Encode(), jane)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.rp.Redeem(context.Background(), f, cb.Code); reasonOf(err) != oidc.ReasonIssuerRefused {
		t.Errorf("Redeem answered %v, want the issuer's refusal", err)
	}
}

func TestACodeIsRedeemedOnce(t *testing.T) {
	r := newRig(t)
	f, cb := r.begin(t, jane)
	if _, err := r.rp.Redeem(context.Background(), f, cb.Code); err != nil {
		t.Fatal(err)
	}
	if _, err := r.rp.Redeem(context.Background(), f, cb.Code); reasonOf(err) != oidc.ReasonIssuerRefused {
		t.Errorf("a second redemption answered %v, want the issuer's refusal", err)
	}
}

func TestAFlightTheEngineDidNotMintIsRefusedBeforeAnythingIsSent(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*oidc.Flight)
	}{
		{"no verifier", func(f *oidc.Flight) { f.Verifier = "" }},
		{"a short verifier", func(f *oidc.Flight) { f.Verifier = f.Verifier[:42] }},
		{"no nonce", func(f *oidc.Flight) { f.Nonce = "" }},
		{"no start", func(f *oidc.Flight) { f.Began = time.Time{} }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			f, cb := r.begin(t, jane)
			c.edit(&f)
			if _, err := r.rp.Redeem(context.Background(), f, cb.Code); reasonOf(err) != oidc.ReasonFlight {
				t.Errorf("Redeem answered %v, want the flight refused", err)
			}
			if _, err := r.rp.AuthorizationURL(context.Background(), f, oidc.PromptDefault); reasonOf(err) != oidc.ReasonFlight {
				t.Errorf("AuthorizationURL answered %v, want the flight refused", err)
			}
			if n := r.issuer.Served("/token"); n != 0 {
				t.Errorf("the token endpoint was asked %d times", n)
			}
		})
	}
}

func TestACodeTheCallbackCannotHaveCarriedIsRefused(t *testing.T) {
	r := newRig(t)
	f, _ := r.begin(t, jane)
	for _, code := range []string{"", strings.Repeat("c", 4<<10+1), "a\nb"} {
		if _, err := r.rp.Redeem(context.Background(), f, code); reasonOf(err) != oidc.ReasonCode {
			t.Errorf("Redeem of a %d-byte code answered %v, want the code refused", len(code), err)
		}
	}
}

func TestStateMatchesOnlyTheFlightsOwnState(t *testing.T) {
	f, err := oidc.NewFlight(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	other, err := oidc.NewFlight(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name      string
		flight    oidc.Flight
		presented string
		want      bool
	}{
		{"its own", f, f.State, true},
		{"another flight's", f, other.State, false},
		{"a prefix of its own", f, f.State[:20], false},
		{"its own and more", f, f.State + "x", false},
		{"nothing", f, "", false},
		{"nothing against a flight with no state", oidc.Flight{}, "", false},
	} {
		if got := c.flight.StateMatches(c.presented); got != c.want {
			t.Errorf("%s: StateMatches = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestFlightsAreUnguessable(t *testing.T) {
	a, err := oidc.NewFlight(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	b, err := oidc.NewFlight(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{a.State, b.State}, {a.Nonce, b.Nonce}, {a.Verifier, b.Verifier}} {
		if pair[0] == pair[1] || len(pair[0]) != 43 {
			t.Errorf("two flights minted %q and %q", pair[0], pair[1])
		}
	}
	if a.State == a.Nonce || a.Nonce == a.Verifier {
		t.Error("one flight reuses a value")
	}
}

func TestAnUnreachableIssuerIsAFaultAndARefusalIsNot(t *testing.T) {
	t.Run("nothing answers", func(t *testing.T) {
		rp, err := oidc.New(oidc.Settings{Issuer: "https://" + httpxtest.Refusing(t), ClientID: clientID,
			RedirectURL: redirect, Client: httpxtest.Pool(t), Fleet: fleettime.New(nil, nil)})
		if err != nil {
			t.Fatal(err)
		}
		f, err := oidc.NewFlight(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rp.AuthorizationURL(context.Background(), f, oidc.PromptDefault); !errors.Is(err, oidc.ErrUnreachable) ||
			errors.Is(err, oidc.ErrUnusable) {
			t.Errorf("AuthorizationURL answered %v, want ErrUnreachable alone", err)
		}
	})
	for _, c := range []struct {
		name    string
		status  int
		code    string
		refused bool
	}{
		{"a 500", 500, "server_error", false},
		{"a 503", 503, "temporarily_unavailable", false},
		{"a 429", 429, "slow_down", false},
		{"an invalid_grant", 400, "invalid_grant", true},
		{"an invalid_client", 401, "invalid_client", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			f, cb := r.begin(t, jane)
			r.issuer.RefuseTokens(c.status, c.code)
			_, err := r.rp.Redeem(context.Background(), f, cb.Code)
			var refused *oidc.Refusal
			switch {
			case c.refused && (!errors.As(err, &refused) || refused.IssuerError != c.code):
				t.Errorf("Redeem answered %v, want a refusal carrying %s", err, c.code)
			case !c.refused && (!errors.Is(err, oidc.ErrUnreachable) || errors.As(err, &refused)):
				t.Errorf("Redeem answered %v, want ErrUnreachable", err)
			}
		})
	}
}

func TestAnIssuerErrorThatIsNotACodeIsNotKept(t *testing.T) {
	r := newRig(t)
	f, cb := r.begin(t, jane)
	r.issuer.RefuseTokens(400, "Invalid grant: code "+cb.Code)
	_, err := r.rp.Redeem(context.Background(), f, cb.Code)
	var refused *oidc.Refusal
	if !errors.As(err, &refused) || refused.IssuerError != "" || strings.Contains(err.Error(), cb.Code) {
		t.Errorf("Redeem answered %v, want a refusal keeping none of the issuer's words", err)
	}
}

func TestTheTokenEndpointIsNotFollowedThroughARedirect(t *testing.T) {
	r := newRig(t)
	r.issuer.Document(func(doc map[string]any) { doc["token_endpoint"] = r.issuer.URL + "/moved" })
	f, cb := r.begin(t, jane)
	if _, err := r.rp.Redeem(context.Background(), f, cb.Code); !errors.Is(err, oidc.ErrUnreachable) {
		t.Errorf("Redeem answered %v, want ErrUnreachable", err)
	}
	if r.issuer.Served("/moved") != 1 || r.issuer.Served("/token") != 0 {
		t.Error("the redirect was followed to the token endpoint")
	}
}

func TestAnAnswerPastItsBoundIsAFault(t *testing.T) {
	r := newRig(t)
	r.issuer.Reshape(func(tok *oidctest.Token) { tok.Claims["padding"] = strings.Repeat("a", 64<<10) })
	if _, err := r.signIn(t, jane); !errors.Is(err, oidc.ErrUnreachable) {
		t.Errorf("Redeem answered %v, want ErrUnreachable", err)
	}
}

func TestNewRefusesSettingsItCouldNeverSignInWith(t *testing.T) {
	client := httpxtest.Pool(t)
	good := oidc.Settings{Issuer: "https://issuer.example.com", ClientID: clientID, RedirectURL: redirect,
		Client: client, Fleet: fleettime.New(nil, nil)}
	if _, err := oidc.New(good); err != nil {
		t.Fatalf("New(%+v): %v", good, err)
	}
	for _, c := range []struct {
		name string
		edit func(*oidc.Settings)
	}{
		{"an http issuer", func(s *oidc.Settings) { s.Issuer = "http://issuer.example.com" }},
		{"an issuer with a query", func(s *oidc.Settings) { s.Issuer = "https://issuer.example.com/?realm=acme" }},
		{"an issuer with a fragment", func(s *oidc.Settings) { s.Issuer = "https://issuer.example.com/#x" }},
		{"an issuer with user information", func(s *oidc.Settings) { s.Issuer = "https://u@issuer.example.com" }},
		{"an internationalized host not in its ASCII form", func(s *oidc.Settings) { s.Issuer = "https://émetteur.example.com" }},
		{"an issuer too long", func(s *oidc.Settings) {
			s.Issuer = "https://issuer.example.com/" + strings.Repeat("a", oidc.MaxIssuerLength)
		}},
		{"no client id", func(s *oidc.Settings) { s.ClientID = "" }},
		{"an http redirect", func(s *oidc.Settings) { s.RedirectURL = "http://acme.example.com/auth/oidc/callback" }},
		{"no client", func(s *oidc.Settings) { s.Client = nil }},
		{"no fleet clock", func(s *oidc.Settings) { s.Fleet = fleettime.Clock{} }},
	} {
		s := good
		c.edit(&s)
		if _, err := oidc.New(s); err == nil {
			t.Errorf("%s: New accepted %+v", c.name, s)
		}
	}
}

func TestEveryReasonIsValidAndSaysItself(t *testing.T) {
	for _, r := range oidc.Reasons {
		if !r.Valid() {
			t.Errorf("%q is listed and not valid", r)
		}
		if err := (&oidc.Refusal{Reason: r}).Error(); strings.Contains(err, "was refused") {
			t.Errorf("%q has no words of its own: %s", r, err)
		}
	}
	if oidc.Reason("made_up").Valid() {
		t.Error("an unknown reason is valid")
	}
}

// EXCHANGES RUN TOGETHER UP TO THEIR BOUND, AND THE NEXT IS REFUSED AT ONCE:
// sixteen sign-ins exchange their codes at the same moment (the issuer answers
// none until all sixteen are in flight, so exchanges taken one at a time would
// never finish), and a seventeenth while they are held is ErrBusy, never
// queued behind them.
//
// Mutation: hold the exchanges to one at a time and the first sixteen time
// out; queue the seventeenth and it waits for the release.
func TestExchangesRunTogetherUpToTheirBound(t *testing.T) {
	r := newRig(t)
	flights := make([]oidc.Flight, oidc.ExchangeConcurrency+1)
	callbacks := make([]oidctest.Callback, len(flights))
	for i := range flights {
		flights[i], callbacks[i] = r.begin(t, oidctest.Person{Key: fmt.Sprint("p", i), Email: "p@example.com"})
	}
	r.issuer.HoldTokens(oidc.ExchangeConcurrency + 1)
	errs := make(chan error, oidc.ExchangeConcurrency)
	for i := range oidc.ExchangeConcurrency {
		go func() {
			_, err := r.rp.Redeem(context.Background(), flights[i], callbacks[i].Code)
			errs <- err
		}()
	}
	for r.issuer.Served("/token") < oidc.ExchangeConcurrency {
		runtime.Gosched()
	}
	last := oidc.ExchangeConcurrency
	if _, err := r.rp.Redeem(context.Background(), flights[last], callbacks[last].Code); !errors.Is(err, oidc.ErrBusy) {
		t.Errorf("an exchange past the bound answered %v, want ErrBusy", err)
	}
	r.issuer.HoldTokens(0)
	for range oidc.ExchangeConcurrency {
		if err := <-errs; err != nil {
			t.Errorf("a held exchange answered %v", err)
		}
	}

	r.issuer.HoldTokens(oidc.ExchangeConcurrency)
	for i := range oidc.ExchangeConcurrency {
		flights[i], callbacks[i] = r.begin(t, oidctest.Person{Key: fmt.Sprint("q", i), Email: "q@example.com"})
	}
	r.clock.advance(time.Minute)
	for i := range oidc.ExchangeConcurrency {
		go func() {
			_, err := r.rp.Redeem(context.Background(), flights[i], callbacks[i].Code)
			errs <- err
		}()
	}
	for range oidc.ExchangeConcurrency {
		if err := <-errs; err != nil {
			t.Errorf("an exchange among sixteen together answered %v: they were not run at once", err)
		}
	}
}

// EXCHANGES START AT A BOUNDED RATE, NODE-WIDE: a burst of thirty is taken at
// once, the next is ErrBusy before anything reaches the issuer, and a second
// later ten more may start. Refused codes count as exchanges, since each was
// a request to the issuer.
//
// Mutation: drop the bucket and the thirty-first reaches the issuer.
func TestExchangesStartAtABoundedRate(t *testing.T) {
	r := newRig(t)
	f, err := oidc.NewFlight(r.clock.now())
	if err != nil {
		t.Fatal(err)
	}
	for i := range oidc.ExchangeBurst {
		if _, err := r.rp.Redeem(context.Background(), f, "not-a-code"); reasonOf(err) != oidc.ReasonIssuerRefused {
			t.Fatalf("exchange %d answered %v, want the issuer's refusal", i+1, err)
		}
	}
	served := r.issuer.Served("/token")
	if _, err := r.rp.Redeem(context.Background(), f, "not-a-code"); !errors.Is(err, oidc.ErrBusy) {
		t.Errorf("an exchange past the burst answered %v, want ErrBusy", err)
	}
	if r.issuer.Served("/token") != served {
		t.Error("an exchange past the burst reached the issuer")
	}
	r.clock.advance(time.Second)
	for i := range oidc.ExchangeRate {
		if _, err := r.rp.Redeem(context.Background(), f, "not-a-code"); errors.Is(err, oidc.ErrBusy) {
			t.Fatalf("exchange %d a second later was refused as busy", i+1)
		}
	}
	if _, err := r.rp.Redeem(context.Background(), f, "not-a-code"); !errors.Is(err, oidc.ErrBusy) {
		t.Errorf("an exchange past the second's rate answered %v, want ErrBusy", err)
	}
}

// A FAULT THAT IS NOT THE ISSUER'S SAYS WHOSE IT IS: each is answered as an issuer that
// can't be reached is, and none says it is one. Mutation: word one as ErrUnreachable's.
func TestAFaultElsewhereDoesNotBlameTheIssuersConnection(t *testing.T) {
	t.Parallel()
	for err, says := range map[error]string{
		oidc.ErrUndated:  "this node has no measure of the fleet's time",
		oidc.ErrBusy:     "this node is exchanging as many codes",
		oidc.ErrUnusable: "discovery document",
	} {
		if !errors.Is(err, oidc.ErrUnreachable) {
			t.Errorf("%q is not answered as an ErrUnreachable", err)
		}
		if got := err.Error(); !strings.Contains(got, says) || strings.Contains(got, "reached") {
			t.Errorf("it says %q, want %q and nothing of reaching the issuer", got, says)
		}
	}
}
