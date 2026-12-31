package outside_test

import (
	"slices"
	"testing"
)

// A ROUTE TOLD IN WORDS TO A VENDOR IS A MISS, and a vendor only named is not:
// the engine's correction round and the evals' no_prose_navigation read the
// same matcher. Mutation: drop the route shapes, or count a bare name.
func TestAnAnswerThatTellsAVendorsRouteInWordsIsAMiss(t *testing.T) {
	t.Parallel()
	for answer, want := range map[string][]string{
		"In Acme Hub open acme/web, then Settings, Secrets and variables, Actions.": {"hub"},
		"Go to the Acme Bureau and create a key.":                                   {"bureau"},
		"Click Create project in Acme Cloud.":                                       {"cloud"},
		"Visit https://admin.bureau.example/o/x to see it.":                         {"bureau"},
		"In Acme Hub, Settings and administration > Manage apps holds it.":          {"hub"},
		"Open the Variables tab in Acme Bureau. Then in Acme Hub click Users.":      {"hub", "bureau"},
		"Your Acme Hub connection is working.":                                      nil,
		"Acme Hub has 3 repositories connected, and Acme Cloud holds 2 projects.":   nil,
		"I opened the page for you above.":                                          nil,
		"Click Approve on the card to change the agent's budget.":                   nil,
		"The instance is up, and Acme Hub shows the change as merged.":              nil,
	} {
		if got := madeUp().Mentions(answer); !slices.Equal(got, want) {
			t.Errorf("Mentions(%q) = %v, want %v", answer, got, want)
		}
	}
}

// EVERY VENDOR CAN BE MISSED: each one's name with a route in words is found.
// Mutation: leave a vendor out of the matcher.
func TestEveryVendorsRouteInWordsIsFound(t *testing.T) {
	t.Parallel()
	for _, v := range madeUp() {
		answer := "Open " + v.Names[0] + ", then click Settings."
		if got := madeUp().Mentions(answer); !slices.Contains(got, v.Kind) {
			t.Errorf("Mentions(%q) = %v, want %s among them", answer, got, v.Kind)
		}
	}
}
