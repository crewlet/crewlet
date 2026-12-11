package oidc_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/es256"
	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/oidc/oidctest"
)

// THE REQUEST OBJECT AN INVITATION IS HANDED TO THE ISSUER IN (ADR-0208),
// proved against the issuer's contract for engines as the test issuer reads
// it, and against its own bytes.

// dana is invited; she signs in at the issuer as herself.
var dana = oidctest.Person{Key: "dana", Email: "dana@example.com"}

// requestKey is a fresh request key named by its thumbprint, and the key set
// publishing it.
func requestKey(t *testing.T) (oidc.RequestKey, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	jwk, err := es256.PublicJWK(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	set, err := es256.KeySet(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	kid, err := jwk.Thumbprint()
	if err != nil {
		t.Fatal(err)
	}
	return oidc.RequestKey{ID: kid, Key: key}, set
}

// invitation is a live invitation for dana, a week out from the rig's clock.
func (r rig) invitation() oidc.Invitation {
	return oidc.Invitation{InviterName: "Jane Founder", InviterEmail: "jane@example.com",
		Role: oidc.RoleMember, Email: "dana@example.com", ExpiresAt: r.clock.now().Add(7 * 24 * time.Hour)}
}

// invite builds the request for inv under key, registering set at the issuer.
func (r rig) invite(t *testing.T, inv oidc.Invitation) (oidc.Flight, string, oidc.RequestKey) {
	t.Helper()
	key, set := requestKey(t)
	r.issuer.RegisterKeys(clientID, func() ([]byte, error) { return set, nil })
	f, err := oidc.NewFlight(r.clock.now())
	if err != nil {
		t.Fatal(err)
	}
	at, err := r.rp.InvitationURL(context.Background(), f, inv, key)
	if err != nil {
		t.Fatalf("InvitationURL: %v", err)
	}
	return f, at, key
}

// segment decodes one segment of a compact JWS into a map.
func segment(t *testing.T, raw string) map[string]any {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// AN INVITATION'S REQUEST CARRIES THE CONTRACT'S CLAIMS AND NO OTHER, in the
// query beside the client id alone: the issuer refuses any other member and
// ignores any other parameter, so a parameter sent beside the object would
// never apply. The header names the key and the request object's own type;
// the signature verifies under the key; the issuer takes it and signs dana in.
//
// Mutation: put the state in the query, drop `typ`, add a `company` member, or
// send the challenge's verifier, and a case below goes red.
func TestAnInvitationsRequestCarriesTheContractsClaimsAndNoOther(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	inv := r.invitation()
	f, at, key := r.invite(t, inv)
	u, err := url.Parse(at)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if got := slices.Sorted(func(yield func(string) bool) {
		for name := range q {
			if !yield(name) {
				return
			}
		}
	}); !slices.Equal(got, []string{"client_id", "request"}) || q.Get("client_id") != clientID {
		t.Fatalf("the query is %v, want the client id and the request alone", q)
	}
	parts := strings.Split(q.Get("request"), ".")
	if len(parts) != 3 {
		t.Fatalf("the request is no compact JWS: %s", q.Get("request"))
	}
	header := segment(t, parts[0])
	if len(header) != 3 || header["alg"] != "ES256" || header["kid"] != key.ID ||
		header["typ"] != "oauth-authz-req+jwt" {
		t.Errorf("the header is %v", header)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	if len(sig) != 64 || !ecdsa.Verify(&key.Key.PublicKey, digest[:], new(big.Int).SetBytes(sig[:32]),
		new(big.Int).SetBytes(sig[32:])) {
		t.Error("the signature does not verify under the request key")
	}
	claims := segment(t, parts[1])
	signed := r.clock.now().Unix()
	sum := sha256.Sum256([]byte(f.Verifier))
	want := map[string]any{
		"iss": clientID, "aud": r.issuer.URL, "iat": float64(signed),
		"exp":           float64(signed + int64(oidc.RequestLifetime/time.Second)),
		"response_type": "code", "client_id": clientID, "redirect_uri": redirect,
		"scope": oidc.Scope, "state": f.State, "nonce": f.Nonce,
		"code_challenge":        base64.RawURLEncoding.EncodeToString(sum[:]),
		"code_challenge_method": "S256",
		"invitation": map[string]any{
			"inviter": map[string]any{"name": "Jane Founder", "email": "jane@example.com"},
			"role":    "member", "email": "dana@example.com", "expires_at": float64(inv.ExpiresAt.Unix()),
		},
	}
	jti, _ := claims["jti"].(string)
	if raw, err := base64.RawURLEncoding.DecodeString(jti); err != nil || len(raw) < 16 {
		t.Errorf("the jti is %q, want 128 random bits", jti)
	}
	delete(claims, "jti")
	gotJSON, _ := json.Marshal(claims)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Errorf("the claims are\n%s\nwant\n%s", gotJSON, wantJSON)
	}
	back, err := r.issuer.Authorize(at, dana)
	if err != nil || back.Code == "" || !f.StateMatches(back.State) {
		t.Fatalf("the issuer answered %+v (%v), want a code for the flight", back, err)
	}
	identity, err := r.rp.Redeem(context.Background(), f, back.Code)
	if err != nil || identity.Email != "dana@example.com" {
		t.Errorf("redeemed %+v (%v)", identity, err)
	}
}

// TWO REQUESTS ARE TWO OBJECTS: each carries its own `jti`, and a request lives
// no longer than [oidc.RequestLifetime], within the 10 minutes the issuer takes.
//
// Mutation: derive the jti from the flight, or sign for an hour, and this goes red.
func TestARequestLivesWithinTheIssuersBoundAndIsNeverRepeated(t *testing.T) {
	t.Parallel()
	if oidc.RequestLifetime > 10*time.Minute || oidc.RequestLifetime < oidc.Skew {
		t.Fatalf("a request lives %v: past the issuer's 10 minutes, or inside its skew", oidc.RequestLifetime)
	}
	r := newRig(t)
	jtis := map[string]bool{}
	for range 2 {
		_, at, _ := r.invite(t, r.invitation())
		u, _ := url.Parse(at)
		claims := segment(t, strings.Split(u.Query().Get("request"), ".")[1])
		iat, exp := claims["iat"].(float64), claims["exp"].(float64)
		if exp-iat != oidc.RequestLifetime.Seconds() {
			t.Errorf("exp is %v after iat", exp-iat)
		}
		jtis[claims["jti"].(string)] = true
	}
	if len(jtis) != 2 {
		t.Error("two requests carried one jti")
	}
	_, at, _ := r.invite(t, r.invitation())
	r.clock.advance(oidc.RequestLifetime)
	if back, err := r.issuer.Authorize(at, dana); err != nil || back.Error != "invalid_request_object" {
		t.Errorf("a request past its lifetime was answered %+v (%v)", back, err)
	}
}

// AN ENDED INVITATION IS SIGNED TOO, so the issuer shows its expired page and
// the person can ask the inviter for a new one; nobody signs in through it.
//
// Mutation: refuse an ended invitation in InvitationURL, and this goes red.
func TestAnEndedInvitationIsSignedForTheIssuersExpiredPage(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	inv := r.invitation()
	inv.ExpiresAt = r.clock.now().Add(-time.Hour)
	_, at, _ := r.invite(t, inv)
	if _, err := r.issuer.Authorize(at, dana); !errors.Is(err, oidctest.ErrInvitationEnded) {
		t.Errorf("the issuer answered %v, want its expired page", err)
	}
}

// ONLY THE INVITED ADDRESS SIGNS IN, as the issuer limits a request object's
// sign-in: the test issuer holds to the contract the engine relies on.
func TestAnInvitationsRequestSignsInOnlyItsAddress(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	_, at, _ := r.invite(t, r.invitation())
	if _, err := r.issuer.Authorize(at, jane); !errors.Is(err, oidctest.ErrNotInvited) {
		t.Errorf("another address was answered %v", err)
	}
}

// AN INVITATION THE ISSUER WOULD REFUSE IS NEVER SIGNED: a name the issuer
// does not show, a missing or malformed address, a role it does not know, or
// no end. The engine finds out at its own refusal, not at the person's.
//
// Mutation: drop a rule from the invitation's check, and its case goes red.
func TestAnInvitationTheIssuerWouldRefuseIsNeverSigned(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	key, _ := requestKey(t)
	f, err := oidc.NewFlight(r.clock.now())
	if err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*oidc.Invitation){
		"no inviter's name":             func(i *oidc.Invitation) { i.InviterName = "" },
		"an inviter's name of 201":      func(i *oidc.Invitation) { i.InviterName = strings.Repeat("é", 201) },
		"a name with outer spaces":      func(i *oidc.Invitation) { i.InviterName = " Jane" },
		"a name with a control":         func(i *oidc.Invitation) { i.InviterName = "Jane\nFounder" },
		"a name with a bidi override":   func(i *oidc.Invitation) { i.InviterName = "Jane\u202eFounder" },
		"no inviter's address":          func(i *oidc.Invitation) { i.InviterEmail = "" },
		"an inviter's address in words": func(i *oidc.Invitation) { i.InviterEmail = "Jane <jane@example.com>" },
		"no invited address":            func(i *oidc.Invitation) { i.Email = "" },
		"an unknown role":               func(i *oidc.Invitation) { i.Role = "owner" },
		"an inviter's address past 254 bytes": func(i *oidc.Invitation) {
			i.InviterEmail = strings.Repeat("j", 243) + "@example.com"
		},
		"an invited address past 254 bytes": func(i *oidc.Invitation) {
			i.Email = strings.Repeat("d", 243) + "@example.com"
		},
		"no end": func(i *oidc.Invitation) { i.ExpiresAt = time.Time{} },
	} {
		inv := r.invitation()
		edit(&inv)
		if at, err := r.rp.InvitationURL(context.Background(), f, inv, key); err == nil {
			t.Errorf("%s: signed %s", name, at)
		}
	}
	if _, err := r.rp.InvitationURL(context.Background(), f, r.invitation(), oidc.RequestKey{}); err == nil {
		t.Error("a request was signed with no key")
	}
	if !oidc.ValidInviterName(strings.Repeat("é", 200)) {
		t.Error("a name of 200 characters, the bound, was refused")
	}
	if !oidc.ValidAddress(strings.Repeat("d", 242) + "@example.com") {
		t.Error("an address of 254 bytes, the bound, was refused")
	}
}

// THE ADDRESS IS FOLDED AS THE ISSUER FOLDS IT: Unicode NFC, then full case
// folding, so the invited address and the ID token's name one account however
// either was typed; a sub-address stays a different address.
//
// Mutation: fold with strings.ToLower, or skip NFC, and a case goes red.
func TestAnAddressIsFoldedAsTheIssuerFoldsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a, b string
		same bool
	}{
		{"Dana@Example.COM", "dana@example.com", true},
		{"Zoë@example.com", "ZOË@EXAMPLE.COM", true},
		{"STRASSE@example.com", "straße@example.com", true},
		{" dana@example.com ", "dana@example.com", true},
		{"dana+crewlet@example.com", "dana@example.com", false},
		{"dana@example.com", "dane@example.com", false},
	} {
		if got := oidc.FoldEmail(tc.a) == oidc.FoldEmail(tc.b); got != tc.same {
			t.Errorf("%q and %q fold alike: %v, want %v", tc.a, tc.b, got, tc.same)
		}
	}
}

// AN ISSUER THAT ADVERTISES NO ES256 REQUEST OBJECT IS SENT NONE: the
// parameter defaults to false (Discovery 1.0 section 3), and a list of
// algorithms without ES256 refuses this engine's. A document that lists no
// algorithms but reads request objects takes one.
//
// Mutation: sign for every issuer, or ignore the algorithms, and a case goes red.
func TestAnIssuerThatAdvertisesNoRequestObjectsIsSentNone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		edit  func(map[string]any)
		reads bool
	}{
		{"none advertised", func(doc map[string]any) {
			delete(doc, "request_parameter_supported")
			delete(doc, "request_object_signing_alg_values_supported")
		}, false},
		{"no ES256", func(doc map[string]any) {
			doc["request_object_signing_alg_values_supported"] = []string{"RS256"}
		}, false},
		{"no algorithms listed", func(doc map[string]any) {
			delete(doc, "request_object_signing_alg_values_supported")
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			key, set := requestKey(t)
			r.issuer.RegisterKeys(clientID, func() ([]byte, error) { return set, nil })
			r.issuer.Document(tc.edit)
			reads, err := r.rp.ReadsRequestObjects(context.Background())
			if err != nil || reads != tc.reads {
				t.Fatalf("reads request objects: %v (%v), want %v", reads, err, tc.reads)
			}
			f, err := oidc.NewFlight(r.clock.now())
			if err != nil {
				t.Fatal(err)
			}
			_, err = r.rp.InvitationURL(context.Background(), f, r.invitation(), key)
			if tc.reads != (err == nil) || (!tc.reads && !errors.Is(err, oidc.ErrNoRequestObjects)) {
				t.Errorf("signed: %v, want ErrNoRequestObjects unless the issuer reads them", err)
			}
		})
	}
}
