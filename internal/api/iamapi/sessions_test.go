package iamapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/api/iamapi"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
)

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
	r := newRig(t, func(o *iamapi.Options) { o.Fleet = fleettime.New(func() time.Time { return fleet }, nil) })
	r.directory.sessions = []iamdomain.SessionRecord{
		{Lineage: "live", PersonID: bob.String(), Epoch: 1, ExpiresAt: fleettime.StoredDeadline(fleet.Add(10 * time.Minute))},
		{Lineage: "over", PersonID: bob.String(), Epoch: 1, ExpiresAt: fleettime.StoredDeadline(fleet.Add(-time.Second))},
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

// AN END OF EVERYBODY'S WAITS FOR THIS NODE'S CLOCK, and goes ahead without: it is
// made after three beats at the latest, and the answer says that it has to be made again.
//
// Mutations: wait without a bound, and it is never made; say nothing, and an
// administrator takes a restore for finished.
func TestAnEndOfEverybodysGoesAheadWithoutAMeasure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, func(o *iamapi.Options) {
			o.Fleet = fleettime.New(time.Now, func() (time.Duration, time.Duration, bool) { return 0, 0, false }).
				WithMeasured(func() <-chan struct{} { return make(chan struct{}) })
		})
		start := time.Now()
		got := r.as(administrator(), http.MethodPost, "/iam/invalidate-all", nil)
		if waited := time.Since(start); waited != iamapi.MeasureWait {
			t.Errorf("the end was made after %v, want %v", waited, iamapi.MeasureWait)
		}
		detail, _ := got.body["detail"].(string)
		if got.status != http.StatusOK || got.body["clock_unmeasured"] != true || !strings.Contains(detail, "once more") {
			t.Errorf("answered %d %v, want the end made and asked for once more", got.status, got.body)
		}
	})
}

// A CALLER THAT LEAVES COSTS NOBODY THE END: it is made once the wait is over, as for one
// that stayed.
//
// Mutation: wait, or write, under the request's own context, and nothing is ended.
func TestAnEndOfEverybodysIsMadeForACallerThatLeft(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, func(o *iamapi.Options) {
			o.Fleet = fleettime.New(time.Now, func() (time.Duration, time.Duration, bool) { return 0, 0, false }).
				WithMeasured(func() <-chan struct{} { return make(chan struct{}) })
		})
		ctx, leaves := context.WithTimeout(iam.WithPrincipal(t.Context(), administrator()), 2*time.Second)
		defer leaves()
		start := time.Now()
		r.mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/iam/invalidate-all", nil).WithContext(ctx))
		if waited := time.Since(start); waited != iamapi.MeasureWait {
			t.Errorf("the end was made after %v, want %v", waited, iamapi.MeasureWait)
		}
		if ends := r.writer.ops["invalidate"]; len(ends) != 1 {
			t.Errorf("%d ends were made, want the one that was asked for", len(ends))
		}
	})
}
