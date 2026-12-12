package engine

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/store"
)

// A SEGMENT RUNS FROM ITS START UNTIL ITS RECORD IS COUNTED, keyed by its run
// and its start: a resumed run's next segment is its own, a frame that panics
// after its start leaves nothing running, a segment frozen at its measured end
// survives its frame until the store holds its record, and an unarmed node
// keeps none. Mutation: forget a frozen segment as its frame returns, or keep
// one whose frame panicked, and a check fails.
func TestASegmentRunsFromItsStartUntilItsRecordIsCounted(t *testing.T) {
	t.Parallel()
	var b busySegments
	at := time.Date(2026, 9, 23, 21, 0, 0, 0, time.UTC)
	first := turnTelemetry{runID: "t-1", agentID: "seat-1", handle: "dev", role: "Dev", startedAt: at}
	if b.begin(first)(); len(b.Running()) != 0 {
		t.Fatal("an unarmed node kept a running segment")
	}
	b.arm()

	// A FRAME THAT PANICS after its start.
	func() {
		defer func() { _ = recover() }()
		abandon := b.begin(first)
		defer abandon()
		panic("the turn's frame broke")
	}()
	if got := b.Running(); len(got) != 0 {
		t.Fatalf("after a frame panicked past its start, running is %+v, want none", got)
	}

	// A SEGMENT THAT PARKED, and the run's resumed segment still running.
	resumed := first
	resumed.startedAt = at.Add(2 * time.Hour)
	parked := at.Add(time.Hour)
	abandon := b.begin(first)
	b.end(first, parked)
	abandon()
	defer b.begin(resumed)()
	got := b.Running()
	if len(got) != 2 || !got[0].EndedAt.Equal(parked) || !got[1].EndedAt.IsZero() || got[1].Handle != "dev" {
		t.Fatalf("running is %+v, want the parked segment frozen at its end and the resumed one running", got)
	}

	b.Counted([]store.RunningSegment{got[0]}, at)
	if got := b.Running(); len(got) != 1 || !got[0].StartedAt.Equal(resumed.startedAt) {
		t.Fatalf("after the parked segment's record was counted, running is %+v, want the resumed one", got)
	}
	b.end(resumed, at.Add(3*time.Hour))
	b.Counted(nil, at.Add(4*time.Hour))
	if got := b.Running(); len(got) != 0 {
		t.Fatalf("a segment that ended before every day a tick derives is still kept: %+v", got)
	}
}
