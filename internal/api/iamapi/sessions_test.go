package iamapi_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/iamapi"
	"github.com/crewlet/crewlet/internal/iamdomain"
)

// earliest is a node's fleet time read at its earliest.
type earliest time.Time

func (e earliest) Earliest() time.Time { return time.Time(e) }

// A SESSION LISTED LIVE IS THE ONE ITS STANDING ANSWERS LIVE: both are judged
// at the fleet's earliest, so a node whose own clock runs 50 minutes ahead of
// the fleet's lists a session another node stamped to end in 10 minutes of
// the fleet's time as live, and one whose end has passed as ended (ADR-0203).
//
// Mutation: judge the listing on the node's own clock, and the live session
// is listed ended.
func TestASessionIsListedLiveOnTheFleetsTime(t *testing.T) {
	t.Parallel()
	fleet := at.Add(-50 * time.Minute)
	r := newRig(t, func(o *iamapi.Options) { o.Fleet = earliest(fleet) })
	r.directory.sessions = []iamdomain.SessionRecord{
		{Lineage: "live", PersonID: bob.String(), Epoch: 1, ExpiresAt: fleet.Add(10 * time.Minute)},
		{Lineage: "over", PersonID: bob.String(), Epoch: 1, ExpiresAt: fleet.Add(-time.Second)},
	}
	got := r.as(administrator(), http.MethodGet, "/iam/people/"+bob.String()+"/sessions", nil)
	if got.status != http.StatusOK {
		t.Fatalf("the listing answered %d: %v", got.status, got.body)
	}
	listed, _ := got.body["sessions"].([]any)
	live := map[string]bool{}
	for _, row := range listed {
		view, _ := row.(map[string]any)
		lineage, _ := view["lineage"].(string)
		live[lineage], _ = view["live"].(bool)
	}
	if len(live) != 2 || !live["live"] || live["over"] {
		t.Errorf("the listing judged the sessions live %v, want live alone the one ending in 10 minutes", live)
	}
}
