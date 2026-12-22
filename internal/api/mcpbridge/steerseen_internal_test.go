package mcpbridge

import (
	"maps"
	"testing"
	"time"
)

// A READ'S ELAPSED TIMES ARE COUNTED BACK FROM THE NODE'S CLOCK, and one no run can
// have waited (ahead of the read, or past [maxSeenAgo]) dates nothing.
//
// Mutation: take each as it comes, and a note is seen after its own read, or, past
// what a duration holds, at any time at all.
func TestAReadsElapsedTimesDateItsNotesByTheNodesClock(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	got := steerRead{SeenAgoMS: map[string]int64{"now": 0, "dated": 60_000, "oldest": maxSeenAgo.Milliseconds(),
		"ahead": -1, "ages": maxSeenAgo.Milliseconds() + 1, "past": 1<<63 - 1}}.seen(now)
	want := map[string]time.Time{"now": now, "dated": now.Add(-time.Minute), "oldest": now.Add(-maxSeenAgo)}
	if !maps.EqualFunc(got, want, time.Time.Equal) {
		t.Errorf("the notes were seen at %v, want %v", got, want)
	}
}
