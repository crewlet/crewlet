package engine

import (
	"testing"
	"time"
)

// A SEGMENT RUNS FROM ITS START RECORD UNTIL ITS COMPLETION, keyed by its run
// and its start: a resumed run's next segment is a segment of its own, its end
// forgets only itself, and a closing that never began forgets nothing.
// Mutation: key a segment by its run alone, and the resumed one's end forgets
// the other node's view of the first.
func TestASegmentRunsFromItsStartUntilItsCompletion(t *testing.T) {
	t.Parallel()
	var b busySegments
	at := time.Date(2026, 9, 23, 21, 0, 0, 0, time.UTC)
	first := turnTelemetry{runID: "t-1", agentID: "seat-1", handle: "dev", role: "Dev", startedAt: at}
	other := turnTelemetry{runID: "t-2", agentID: "seat-2", handle: "ops", role: "Ops", startedAt: at.Add(time.Minute)}
	resumed := first
	resumed.startedAt = at.Add(2 * time.Hour)
	b.begin(other)
	b.begin(first)
	b.begin(resumed)
	if got := b.running(); len(got) != 3 || got[0].TurnID != "t-1" || !got[0].StartedAt.Equal(at) ||
		got[1].TurnID != "t-2" || got[0].Handle != "dev" || got[1].Role != "Ops" {
		t.Fatalf("running is %+v, want the three segments oldest first, each named", got)
	}
	b.end(first)
	closing := other
	closing.startedAt = at.Add(3 * time.Hour)
	b.end(closing)
	if got := b.running(); len(got) != 2 || got[0].TurnID != "t-2" || got[1].TurnID != "t-1" ||
		!got[1].StartedAt.Equal(resumed.startedAt) {
		t.Fatalf("after one segment ended and a closing that never began, running is %+v, "+
			"want t-2 and t-1's resumed segment", got)
	}
}
