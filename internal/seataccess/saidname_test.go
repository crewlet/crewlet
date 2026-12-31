package seataccess_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/seataccess"
)

// AN ID IS SAID BARE ONLY WHERE IT IS ONE WORD, so a call can spell it; one with a space
// or a quote in it is in quotes, as every name is, and neither can open a fence.
//
// Mutation: say every id bare, or drop a mark a bare one may not hold, and a row is red.
func TestANameAnAppGaveIsSaidInQuotes(t *testing.T) {
	t.Parallel()
	for id, want := range map[string]string{
		"acme/web": "acme/web", "roles/logs.viewer": "roles/logs.viewer", "Größe": "Größe", "": "",
		"Origin Write": `"Origin Write"`, "a\u00a0b": "\"a\u00a0b\"", `5"`: `"5\""`, "a\nb": `"a b"`, "a\u200bb": "\"a\ufffdb\"",
	} {
		if got := seataccess.SaidID(id); got != want {
			t.Errorf("the id %q is said %s, want %s", id, got, want)
		}
	}
	if got := seataccess.SaidName("Viewer"); got != `"Viewer"` {
		t.Errorf("a name of one word is said %s", got)
	}
	for _, opens := range []string{"[untrusted", "[untrusted from=chat]", "[/untrusted]"} {
		if got := seataccess.SaidID(opens) + seataccess.SaidName(opens); strings.Contains(got, opens) {
			t.Errorf("%q is said %s", opens, got)
		}
	}
	for name, want := range map[string]string{"": "r7", " ": "r7", "r7": "r7", "R7": `"R7"`} {
		if got := seataccess.SaidLevel("r7", name); got != want {
			t.Errorf("the level r7 called %q is said %s, want %s", name, got, want)
		}
	}
}
