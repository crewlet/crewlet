package builtin_test

import (
	"strings"
	"testing"

	_ "github.com/crewlet/crewlet/internal/aws"         // registers a lane that takes grants
	_ "github.com/crewlet/crewlet/internal/googlecloud" // registers a lane that takes grants
	_ "github.com/crewlet/crewlet/internal/scaleway"    // registers a lane that takes grants
	"github.com/crewlet/crewlet/internal/seataccess"
)

// EVERY LANE THAT TAKES GRANTS CAN BE ASKED FOR: a seat that names none of them is
// told each. Mutation: list the first lane alone and the other three go missing.
func TestRequestAccessNamesEveryGrantLane(t *testing.T) {
	t.Parallel()
	got := requestOf(t, newFakeTracker(), newGrantDesk(), map[string]any{"integration": "no-such-app", "permission": "any"})
	if !got.Failed {
		t.Fatal("a grant was asked on an integration that is none")
	}
	for _, lane := range []seataccess.Lane{seataccess.LaneCloudflare, seataccess.LaneScaleway,
		seataccess.LaneAWS, seataccess.LaneGoogleCloud} {
		if !strings.Contains(got.Output, "`"+string(lane)+"`") {
			t.Errorf("it is told %q, which leaves out %s", got.Output, lane)
		}
	}
}

// A GRANT NAMING NO ENTRY IS ASKED WHERE ITS LANE APPLIES IT: a Scaleway set
// with no projects is the agent's own projects, never every project the
// company's agents reach.
func TestAnUnscopedRequestIsAskedInItsLanesReach(t *testing.T) {
	t.Parallel()
	desk := newGrantDesk()
	desk.want = seataccess.Desired{Enabled: true, Level: "read", Scope: []string{"web"}}
	desk.opts = seataccess.Options{Lane: seataccess.LaneScaleway,
		Levels: []seataccess.Level{{ID: "read"}, {ID: "operate"}, {ID: "administer"}},
		Grants: []seataccess.GrantEntry{{ID: "KubernetesFullAccess", Name: "KubernetesFullAccess",
			ScopeKind: "project", Write: true}},
		GrantScope: []string{"web", "data"}}
	trk := newFakeTracker()
	got := requestOf(t, trk, desk, map[string]any{"integration": "scaleway", "permission": "KubernetesFullAccess"})
	if got.Failed {
		t.Fatalf("the request failed: %s", got.Output)
	}
	q := trk.patched[0].Comment.Decision.Question
	if !strings.Contains(q, "the agent's own projects") || strings.Contains(q, "agents reach") {
		t.Errorf("question %q, want the agent's own projects", q)
	}
}
