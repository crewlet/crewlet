package outside_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/outside"
)

// A ROUTE TOLD IN WORDS TO A VENDOR IS A MISS, and a vendor only named is not:
// the engine's correction round and the evals' no_prose_navigation read the
// same matcher. Mutation: drop the route shapes, or count a bare name.
func TestAnAnswerThatTellsAVendorsRouteInWordsIsAMiss(t *testing.T) {
	t.Parallel()
	for answer, want := range map[string][]string{
		"In GitHub open acme/web, then Settings, Secrets and variables, Actions.":        {"github"},
		"Open Play Console › Users and permissions and press Invite new users.":          {"google_play"},
		"Go to the Google Cloud console and enable the API.":                             {"google_cloud"},
		"Click Add record in DigitalOcean.":                                              {"digitalocean"},
		"Visit https://cloud.digitalocean.com/account to see it.":                        {"digitalocean"},
		"In Scaleway, Organization Settings > API Keys holds it.":                        {"scaleway"},
		"Under Settings, Users and permissions in Search Console, add the reader.":       {"search_console"},
		"Open the Variables tab in GitHub. Then in Play Console click Internal testing.": {"github", "google_play"},
		"Your GitHub connection is working.":                                             nil,
		"Google Play has 3 apps connected, and DigitalOcean holds 2 domains.":            nil,
		"I opened the page for you above.":                                               nil,
		"Click Approve on the card to change the agent's budget.":                        nil,
		"The Scaleway instance is up, and GitHub shows the pull request as merged.":      nil,
	} {
		if got := outside.BuiltIn().Mentions(answer); !slices.Equal(got, want) {
			t.Errorf("Mentions(%q) = %v, want %v", answer, got, want)
		}
	}
}

// EVERY VENDOR CAN BE MISSED: each one's console name with a route in words is
// found. Mutation: leave a vendor out of the matcher.
func TestEveryVendorsRouteInWordsIsFound(t *testing.T) {
	t.Parallel()
	for _, v := range outside.BuiltIn() {
		answer := "Open " + v.Home().Label[0] + ", then click Settings."
		if got := outside.BuiltIn().Mentions(answer); !slices.Contains(got, v.Kind) {
			t.Errorf("Mentions(%q) = %v, want %s among them", answer, got, v.Kind)
		}
	}
}
