package builtin_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/seataccess"
)

// EVERY LANE A PERMISSION CAN BE ASKED ON IS NAMED to a seat that names none of them:
// those that take grants, and a module that gives permissions one by one. Mutation: list the first lane alone and the other goes missing.
func TestRequestAccessNamesEveryGrantLane(t *testing.T) {
	t.Parallel()
	desk := newGrantDesk(t)
	got := requestOf(t, newFakeTracker(), desk, map[string]any{"integration": "no-such-app", "permission": "any"})
	if !got.Failed {
		t.Fatal("a grant was asked on an integration that is none")
	}
	for _, lane := range []seataccess.Lane{"robots", "hub"} {
		if !strings.Contains(got.Output, "`"+string(lane)+"`") {
			t.Errorf("it is told %q, which leaves out %s", got.Output, lane)
		}
	}
}

// A GRANT NAMING NO ENTRY IS ASKED WHERE ITS LANE APPLIES IT, in the words the
// lane has for that and never another's.
func TestAnUnscopedRequestIsAskedInItsLanesReach(t *testing.T) {
	t.Parallel()
	trk := newFakeTracker()
	got := requestOf(t, trk, newGrantDesk(t), map[string]any{"permission": "Origin Write"})
	if got.Failed {
		t.Fatalf("the request failed: %s", got.Output)
	}
	if q := trk.patched[0].Comment.Decision.Question; !strings.Contains(q, "every project it reaches") {
		t.Errorf("question %q, want the reach the robots' definition names", q)
	}
}
