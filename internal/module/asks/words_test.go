package asks

import (
	"maps"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/clientsource"
)

// ONE QUESTION, whoever asks it: a person who reads it on the screen and at the
// command line agrees to the same words. Mutation: change one of either's.
func TestTheDashboardAsksInTheSameWords(t *testing.T) {
	t.Parallel()
	body, err := clientsource.Literal(clientsource.Tree(t), "ASK_LINES")
	if err != nil {
		t.Fatal(err)
	}
	keys, err := clientsource.Keys(body)
	if err != nil {
		t.Fatal(err)
	}
	said := clientsource.Strings(body)
	if len(keys) != len(said) {
		t.Fatalf("ASK_LINES holds %d lines and %d sentences, want one each", len(keys), len(said))
	}
	theirs := map[Line]string{}
	for i, key := range keys {
		theirs[Line(key)] = said[i]
	}
	if !maps.Equal(theirs, lines) {
		for _, line := range slices.Sorted(maps.Keys(lines)) {
			if theirs[line] != lines[line] {
				t.Errorf("the dashboard says %q for %s, want %q", theirs[line], line, lines[line])
			}
		}
		t.Errorf("ASK_LINES has %d lines, want %d", len(theirs), len(lines))
	}
}

// WHAT ENDS IS NAMED AS THE MODULE NAMES IT, since a person has pasted it under that name.
func TestWhatAnAgentSignsInWithIsCalledByItsLabel(t *testing.T) {
	t.Parallel()
	own := func(labels ...string) Asks {
		a := Asks{Secrets: []Secret{{Label: "Admin key"}}}
		for _, l := range labels {
			a.Secrets = append(a.Secrets, Secret{Label: l, Agents: true})
		}
		return a
	}
	for _, c := range []struct {
		asks Asks
		want string
	}{
		{own(), "token"},
		{own("Access token"), "access token"},
		{own("API key"), "API key"},
		{own("Access key", "Secret key"), "token"},
	} {
		want := "Cancels an agent's " + c.want + " at Acme once you turn the agent off or paste another"
		if got := c.asks.Says(LineEnds, "Acme"); got != want {
			t.Errorf("it says %q, want %q", got, want)
		}
	}
}
