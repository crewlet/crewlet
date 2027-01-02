package maintenance_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/maintenance"
	"github.com/crewlet/crewlet/internal/nodejoin"
)

// A JOIN THAT IS OVER LEAVES THE FLEET'S RECORD, once per fleet and by the fleet's clock, and none that isn't: the next machine to ask with its
// code would be told that there never was one.
//
// Mutations, each red: judge it by the tick's instant; take one that is still open; don't register the job.
func TestAJoinThatIsOverLeavesTheRecord(t *testing.T) {
	t.Parallel()
	if jobs := maintenance.NodeJoinJobs(nil, fleettime.New(nil, nil)); len(jobs) != 0 {
		t.Fatalf("with no record there are %d jobs", len(jobs))
	}
	fleet, now := coordmem.NewFleet(), base
	clock := fleettime.New(func() time.Time { return now }, nil)
	for id, lasts := range map[string]time.Duration{"00000001": time.Hour - time.Second, "00000002": time.Hour + time.Second} {
		if _, ok, err := fleet.SetNodeJoin(t.Context(), coord.NodeJoin{ID: id, By: "ada", ByKind: iam.ActorHuman, At: coord.CutAt(clock),
			Step: nodejoin.Open, Until: clock.DeadlineIn(lasts)}); err != nil || !ok {
			t.Fatalf("keep %s: %v, %v", id, ok, err)
		}
	}
	jobs := maintenance.NodeJoinJobs(fleet, clock)
	if len(jobs) != 1 || jobs[0].Name != "node_joins" || jobs[0].Scope != maintenance.Fleet {
		t.Fatalf("jobs = %+v, want node_joins under the duty", jobs)
	}
	// THIS NODE'S OWN CLOCK RUNS A DAY AHEAD, and judges nothing.
	w := newWorker(t, maintenance.Options{Jobs: jobs, Now: func() time.Time { return base.Add(24 * time.Hour) }})
	now = now.Add(time.Hour)
	if swept, err := w.Tick(t.Context()); err != nil || swept["node_joins"] != 1 {
		t.Fatalf("a tick = (%v, %v), want the one that is over", swept, err)
	}
	if left, err := fleet.NodeJoins(t.Context()); err != nil || len(left) != 1 || left[0].ID != "00000002" {
		t.Errorf("after the sweep there are %+v, %v; want the one that is still open", left, err)
	}
}
