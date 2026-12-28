package builtin_test

import (
	"strings"
	"testing"

	_ "github.com/crewlet/crewlet/internal/aws"         // registers a lane that takes grants
	_ "github.com/crewlet/crewlet/internal/googlecloud" // registers a lane that takes grants
	"github.com/crewlet/crewlet/internal/seataccess"
)

// EVERY LANE A PERMISSION CAN BE ASKED ON IS NAMED to a seat that names none of them:
// those that take grants, and a module that gives permissions one by one. Mutation: list the first lane alone and the other goes missing.
func TestRequestAccessNamesEveryGrantLane(t *testing.T) {
	t.Parallel()
	desk := newGrantDesk()
	desk.company = hubCompany(t, "")
	got := requestOf(t, newFakeTracker(), desk, map[string]any{"integration": "no-such-app", "permission": "any"})
	if !got.Failed {
		t.Fatal("a grant was asked on an integration that is none")
	}
	for _, lane := range []seataccess.Lane{seataccess.LaneAWS, seataccess.LaneGoogleCloud, "hub"} {
		if !strings.Contains(got.Output, "`"+string(lane)+"`") {
			t.Errorf("it is told %q, which leaves out %s", got.Output, lane)
		}
	}
}

// A GRANT NAMING NO ENTRY IS ASKED WHERE ITS LANE APPLIES IT: a role on Google
// Cloud with no projects is the agent's own projects, never every project the
// company's agents reach.
func TestAnUnscopedRequestIsAskedInItsLanesReach(t *testing.T) {
	t.Parallel()
	desk := newGrantDesk()
	desk.want = seataccess.Desired{Enabled: true, Level: "viewer", Scope: []string{"web"}}
	desk.opts = seataccess.Options{Lane: seataccess.LaneGoogleCloud,
		Levels: []seataccess.Level{{ID: "viewer"}, {ID: "operator"}, {ID: "administer"}},
		Grants: []seataccess.GrantEntry{{ID: "roles/container.admin", Name: "Kubernetes Engine Admin",
			ScopeKind: "project", Write: true}},
		GrantScope: []string{"web", "data"}}
	trk := newFakeTracker()
	got := requestOf(t, trk, desk, map[string]any{"integration": "google_cloud", "permission": "roles/container.admin"})
	if got.Failed {
		t.Fatalf("the request failed: %s", got.Output)
	}
	q := trk.patched[0].Comment.Decision.Question
	if !strings.Contains(q, "the agent's own projects") || strings.Contains(q, "agents reach") {
		t.Errorf("question %q, want the agent's own projects", q)
	}
}
