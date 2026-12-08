package oidctest_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/oidc/oidctest"
)

// TestTheTokenEndpointHoldsPKCEToS256 is what lets a relying party's test rest
// on this issuer: a code is redeemed only with the verifier of its S256
// challenge, never with none, never under plain, and only once.
func TestTheTokenEndpointHoldsPKCEToS256(t *testing.T) {
	const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	sum := sha256.Sum256([]byte(verifier))
	s256 := base64.RawURLEncoding.EncodeToString(sum[:])
	for _, c := range []struct {
		name, method, challenge, presented string
		want                               int
	}{
		{"the verifier of its challenge", "S256", s256, verifier, http.StatusOK},
		{"no verifier", "S256", s256, "", http.StatusBadRequest},
		{"another verifier", "S256", s256, verifier[1:] + "x", http.StatusBadRequest},
		{"a plain challenge", "plain", verifier, verifier, http.StatusBadRequest},
		{"no method", "", s256, verifier, http.StatusBadRequest},
	} {
		t.Run(c.name, func(t *testing.T) {
			issuer := oidctest.New(t)
			q := url.Values{"response_type": {"code"}, "client_id": {"acme"},
				"redirect_uri": {"https://acme.example.com/cb"}, "scope": {"openid email"},
				"nonce": {"n"}, "state": {"s"}, "code_challenge": {c.challenge}}
			if c.method != "" {
				q.Set("code_challenge_method", c.method)
			}
			cb, err := issuer.Authorize(issuer.URL+"/authorize?"+q.Encode(), oidctest.Person{
				Key: "jane", Email: "jane@example.com"})
			if err != nil {
				t.Fatal(err)
			}
			form := url.Values{"grant_type": {"authorization_code"}, "code": {cb.Code}, "client_id": {"acme"},
				"redirect_uri": {"https://acme.example.com/cb"}}
			if c.presented != "" {
				form.Set("code_verifier", c.presented)
			}
			if got := post(t, issuer, form); got != c.want {
				t.Fatalf("the token endpoint answered %d, want %d", got, c.want)
			}
			if c.want == http.StatusOK {
				if again := post(t, issuer, form); again != http.StatusBadRequest {
					t.Errorf("a spent code answered %d, want 400", again)
				}
			}
		})
	}
}

func post(t *testing.T, issuer *oidctest.Issuer, form url.Values) int {
	t.Helper()
	resp, err := issuer.Client().Post(issuer.URL+"/token", "application/x-www-form-urlencoded",
		strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var answer map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode
}

func TestSubjectsArePairwiseUnlessTheIssuerIsBuiltOtherwise(t *testing.T) {
	pairwise, public := oidctest.New(t), oidctest.New(t, oidctest.WithPublicSubjects())
	if pairwise.Subject("acme", "jane") == pairwise.Subject("globex", "jane") {
		t.Error("a pairwise issuer gave two clients one subject")
	}
	if public.Subject("acme", "jane") != public.Subject("globex", "jane") {
		t.Error("a public-subject issuer gave two clients two subjects")
	}
}
