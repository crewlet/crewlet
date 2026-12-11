package config

import (
	"encoding/base64"
	"strconv"
	"strings"
	"testing"
	"time"
)

// withIssuer is a served node signing people in through an issuer.
func withIssuer() Bootstrap {
	b := serving()
	b.API.Auth.OIDC = APIOIDC{Issuer: "https://id.example.com", ClientID: "acme-crewlet"}
	return b
}

// A NODE WITH AN ISSUER VALIDATES, and the block round-trips through the file
// an operator writes: the refusal that stood in its place is gone.
//
// Mutation: put `api.auth.oidc` back in the removed-key table and the parse
// refuses it.
func TestAnIssuerBlockIsAcceptedAndRead(t *testing.T) {
	t.Parallel()
	sound := withIssuer()
	if err := sound.Validate(); err != nil {
		t.Fatalf("a sound issuer block was refused: %v", err)
	}
	doc := "api:\n  auth:\n    oidc:\n      issuer: https://id.example.com/realms/acme/\n" +
		"      client_id: acme-crewlet\n"
	b, err := ParseRunnableBootstrap([]byte(doc), EnvOnly())
	if err != nil {
		t.Fatalf("the block was refused at parse: %v", err)
	}
	if got := b.API.Auth.OIDC; got.Issuer != "https://id.example.com/realms/acme/" ||
		got.ClientID != "acme-crewlet" {
		t.Errorf("read %+v, want the issuer exactly as written, trailing slash kept", got)
	}
}

// EVERY ISSUER BLOCK THAT CANNOT SIGN ANYBODY IN SAFELY IS REFUSED, at its own
// field: an issuer that is not an https URL OpenID Connect admits, a block
// missing either half, a client id no issuer mints, an external address whose
// cookies could not take the `__Host-` prefix, and a session ceiling past the
// week an issuer sign-in may last.
//
// Mutation: drop any arm of [APIOIDC.validate] and its row validates.
func TestAnIssuerBlockThatCannotBeTrustedIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, says string
		edit             func(*Bootstrap)
	}{
		{"plain http issuer", "api.auth.oidc.issuer", "https URL",
			func(b *Bootstrap) { b.API.Auth.OIDC.Issuer = "http://id.example.com" }},
		{"issuer with a query", "api.auth.oidc.issuer", "query or fragment",
			func(b *Bootstrap) { b.API.Auth.OIDC.Issuer = "https://id.example.com/?realm=acme" }},
		{"issuer with a fragment", "api.auth.oidc.issuer", "query or fragment",
			func(b *Bootstrap) { b.API.Auth.OIDC.Issuer = "https://id.example.com/#x" }},
		{"issuer with user information", "api.auth.oidc.issuer", "user information",
			func(b *Bootstrap) { b.API.Auth.OIDC.Issuer = "https://ops@id.example.com" }},
		{"issuer with no host", "api.auth.oidc.issuer", "https URL",
			func(b *Bootstrap) { b.API.Auth.OIDC.Issuer = "https:///acme" }},
		{"issuer too long", "api.auth.oidc.issuer", "characters",
			func(b *Bootstrap) {
				b.API.Auth.OIDC.Issuer = "https://id.example.com/" + strings.Repeat("a", MaxExternalURLLength)
			}},
		{"an internationalized host not in its ASCII form", "api.auth.oidc.issuer", "ASCII form",
			func(b *Bootstrap) { b.API.Auth.OIDC.Issuer = "https://émetteur.example.com" }},
		{"client id alone", "api.auth.oidc.issuer", "required",
			func(b *Bootstrap) { b.API.Auth.OIDC.Issuer = "" }},
		{"issuer alone", "api.auth.oidc.client_id", "required",
			func(b *Bootstrap) { b.API.Auth.OIDC.ClientID = "" }},
		{"client id with a space", "api.auth.oidc.client_id", "printable ASCII",
			func(b *Bootstrap) { b.API.Auth.OIDC.ClientID = "acme crewlet" }},
		{"client id too long", "api.auth.oidc.client_id", "255",
			func(b *Bootstrap) { b.API.Auth.OIDC.ClientID = strings.Repeat("c", 256) }},
		{"plain http deployment", "api.external_url", "__Host-",
			func(b *Bootstrap) { b.API.ExternalURL = "http://localhost:8000" }},
		{"a session ceiling past a week", "api.auth.limits.max_session_lifetime", "week",
			func(b *Bootstrap) { b.API.Auth.Limits.MaxSessionLifetimeRaw = "169h" }},
		{"a keyring of more keys than the issuer reads", "secrets.keys", "at most 4",
			func(b *Bootstrap) { b.Secrets.Keys = keysOf(5) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := withIssuer()
			tc.edit(&b)
			err := b.Validate()
			if err == nil {
				t.Fatalf("validated, want a refusal at %s", tc.path)
			}
			if !strings.Contains(err.Error(), tc.path) || !strings.Contains(err.Error(), tc.says) {
				t.Errorf("the refusal does not name %s and say %q: %v", tc.path, tc.says, err)
			}
		})
	}
}

// keysOf is a keyring of n keys, the first the active one's id.
func keysOf(n int) []SecretKey {
	keys := make([]SecretKey, 0, n)
	for i := range n {
		keys = append(keys, SecretKey{ID: "k" + strconv.Itoa(i+1),
			Material: base64.StdEncoding.EncodeToString([]byte(strings.Repeat(strconv.Itoa(i), 32)))})
	}
	return keys
}

// A NODE WITH AN ISSUER PUBLISHES A KEY PER KEYRING ENTRY (ADR-0208), so its
// keyring holds at most the four keys the issuer reads of a client's set; a
// node with no issuer publishes none and keeps any keyring.
//
// Mutation: drop the bound, or hold a node with no issuer to it, and a half
// goes red.
func TestAnIssuersKeyringHoldsAtMostTheKeysTheIssuerReads(t *testing.T) {
	t.Parallel()
	b := withIssuer()
	b.Secrets.Keys = keysOf(4)
	if err := b.Validate(); err != nil {
		t.Errorf("a keyring of four was refused beside an issuer: %v", err)
	}
	plain := serving()
	plain.Secrets.Keys = keysOf(5)
	if err := plain.Validate(); err != nil {
		t.Errorf("a keyring of five was refused on a node with no issuer: %v", err)
	}
}

// AN ISSUER HOLDS EVERY SESSION TO A WEEK, with nothing written: the default
// ceiling a node applies drops from a month to seven days, a ceiling written
// at or under it stands, and a node with no issuer keeps the month.
//
// Mutation: read `a.Limits` instead of [APIAuth.SignInLimits] in
// [APIAuth.SignInPolicy] and a company's thirty days survive the issuer.
func TestAnIssuerHoldsEverySessionToAWeek(t *testing.T) {
	t.Parallel()
	month := float64(30 * 24 * 3600)
	company := &Company{SignIn: SignIn{SessionLifetimeSeconds: &month}}

	b := withIssuer()
	if got := b.API.Auth.SignInPolicy(company).SessionLifetime; got != IssuerSessionLifetimeCeiling {
		t.Errorf("a company's month became %s on a node with an issuer, want %s",
			got, IssuerSessionLifetimeCeiling)
	}
	if got := b.API.Auth.SignInLimits().MaxSessionLifetime(); got != IssuerSessionLifetimeCeiling {
		t.Errorf("the ceiling a node with an issuer reports is %s, want %s", got,
			IssuerSessionLifetimeCeiling)
	}

	b.API.Auth.Limits.MaxSessionLifetimeRaw = "48h"
	if err := b.Validate(); err != nil {
		t.Fatalf("a ceiling under a week was refused: %v", err)
	}
	if got := b.API.Auth.SignInPolicy(company).SessionLifetime; got != 48*time.Hour {
		t.Errorf("an operator's 48h became %s", got)
	}

	plain := serving()
	if got := plain.API.Auth.SignInPolicy(company).SessionLifetime; got != 30*24*time.Hour {
		t.Errorf("a node with no issuer held the company's month to %s", got)
	}
}
