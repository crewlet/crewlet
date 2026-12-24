package builtin_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	_ "github.com/crewlet/crewlet/internal/aws"         // registers a lane that takes grants
	_ "github.com/crewlet/crewlet/internal/googlecloud" // registers a lane that takes grants
	_ "github.com/crewlet/crewlet/internal/scaleway"    // registers a lane that takes grants
	"github.com/crewlet/crewlet/internal/seataccess"
)

// EVERY LANE THAT TAKES GRANTS CAN BE ASKED FOR: a seat refused at one the
// schema leaves out has no way to name it. Mutation: offer the first lane
// alone and the other three go missing.
func TestRequestAccessOffersEveryGrantLane(t *testing.T) {
	t.Parallel()
	entry, ok := workRegistry(t, grantDeps(newFakeTracker(), newGrantDesk())).Lookup(builtin.RequestAccessTool)
	if !ok {
		t.Fatal("request_access is not registered")
	}
	offered, _ := entry.Tool.Parameters()["properties"].(map[string]any)["integration"].(map[string]any)["enum"].([]string)
	for _, lane := range []seataccess.Lane{seataccess.LaneCloudflare, seataccess.LaneScaleway,
		seataccess.LaneAWS, seataccess.LaneGoogleCloud} {
		if !slices.Contains(offered, string(lane)) {
			t.Errorf("`integration` offers %v, not %s", offered, lane)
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
