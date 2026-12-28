package config_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/googleauth"
)

// signInDoc is a company with Google Play as play, whose google_cloud block
// names shared as its sign-in client.
func signInDoc(shared, play string) string {
	return strings.Replace(googlePlayDoc(play, ""), "  google_play:\n",
		"    sign_in_client: "+shared+"\n  google_play:\n", 1)
}

const sharedClient = `{client_id: "123456789012-shared.apps.googleusercontent.com", client_secret: "${GOOGLE_SIGN_IN_CLIENT_SECRET}"}`

// THE ADMIN SIGN-IN IS MADE AS THE SHARED CLIENT UNLESS GOOGLE PLAY NAMES ITS
// OWN: with no oauth of its own it signs in as google_cloud's sign_in_client,
// and its own oauth, where written, overrides that.
//
// Mutation: read the shared client before the product's own, and a case goes
// red.
func TestAProductSignsInAsTheSharedClientUnlessItNamesItsOwn(t *testing.T) {
	t.Parallel()
	for own, want := range map[string]string{
		"": "123456789012-shared.apps.googleusercontent.com",
		"\n    oauth: {client_id: \"123456789012-own.apps.googleusercontent.com\", client_secret: \"${OWN}\"}": "123456789012-own.apps.googleusercontent.com",
	} {
		c, err := config.ParseCompany([]byte(signInDoc(sharedClient, "    enabled: true"+own)))
		if err != nil {
			t.Fatalf("Google Play with its own client %q was refused: %v", own, err)
		}
		if got := googleauth.SignInClient(c, c.Integrations.GooglePlay.OAuth).ID; got != want {
			t.Errorf("Google Play signs in as %q, want %q", got, want)
		}
	}
}

// A SIGN-IN CLIENT IS HELD TO GOOGLE'S SHAPES wherever a block names one, and
// each refusal names its field.
//
// Mutation: drop any of the client's checks, and its case is accepted.
func TestASignInClientIsHeldToItsShapes(t *testing.T) {
	t.Parallel()
	const id = `client_id: "1-a.apps.googleusercontent.com"`
	for _, tc := range []struct{ name, client, field string }{
		{"a client ID of another shape", `{client_id: abc, client_secret: "${S}"}`, "client_id"},
		{"no client ID", `{client_secret: "${S}"}`, "client_id"},
		{"a client ID longer than a grant names", `{client_id: "1-` + strings.Repeat("a", 2100) + `.apps.googleusercontent.com", client_secret: "${S}"}`, "client_id"},
		{"no client secret", "{" + id + "}", "client_secret"},
		{"a project that is no ID", "{" + id + `, client_secret: "${S}", project: "Acme Sign-in"}`, "project"},
	} {
		for where, doc := range map[string]string{
			"integrations.google_cloud.sign_in_client.": signInDoc(tc.client, "    enabled: true"),
			"integrations.google_play.oauth.":           googlePlayDoc("    enabled: true\n    oauth: "+tc.client, ""),
		} {
			if _, err := config.ParseCompany([]byte(doc)); err == nil || !strings.Contains(err.Error(), where+tc.field) {
				t.Errorf("%s: refused with %v, want the field %s named", tc.name, err, where+tc.field)
			}
		}
	}
}
