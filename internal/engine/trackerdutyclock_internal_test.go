package engine

import (
	"testing"

	"github.com/crewlet/crewlet/internal/worklet"
)

// THE TRACKER'S DUTY AGES AN EDGE ON THE TRACKER LOG'S CLOCK, the running log
// whose leader stamped the edge's broker instant (ADR-0210). Without it the
// one-sided repair reads no clock and repairs nothing, on every node, for
// ever; with another log's, it ages a stamp on a clock that never took it.
// Mutation: drop the clock from the duty's deps, or from the native runtime,
// and this goes red.
func TestTheTrackerDutyAgesEdgesOnTheTrackerLogsClock(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNodeOf(t, nativeCleanupCompany)
	n := e.native.Load()
	if n == nil || n.writer == nil {
		t.Fatal("the node runs no tracker write side, so it runs no tracker duty")
	}
	running := e.core.Load().log.Domain(worklet.Domain{}.Name())
	if running == nil || running.log == nil {
		t.Fatal("the node runs no tracker log")
	}
	deps := e.trackerDuty(n, e.backends.Store.Replicated(), "node-a")
	if deps.LogClock != worklet.LogClock(running.log) {
		t.Fatalf("the tracker duty's log clock is %v, want the tracker log %q's own",
			deps.LogClock, worklet.Domain{}.Name())
	}
	if _, err := deps.LogClock.Clock(t.Context()); err != nil {
		t.Fatalf("the tracker log's clock did not read: %v", err)
	}
}
