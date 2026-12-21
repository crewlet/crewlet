package store

import (
	"path/filepath"
	"strings"
	"testing"
)

// A MEET'S ROWS ARE READ AND COUNTED BY ITS INDEX: node/0088's is partial, so
// each statement states its predicate, as a listing's filter does
// ([TestEveryPartiallyIndexedFilterSeeksItsIndex]). Without it a meet's read,
// a few dozen rows, walks the whole thirty-day log. Read for the EXACT
// statements [EventSnapshot.Meet] and [EventSnapshot.MeetEventCount] run.
//
// Mutation: drop the index's predicate from either statement, and its plan
// names no meet index.
func TestAMeetsRowsAreReadAndCountedByItsIndex(t *testing.T) {
	t.Parallel()
	db, err := OpenNode(t.Context(), filepath.Join(t.TempDir(), "node.db"), Options{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	floor := EncodeTime(now())
	for name, read := range map[string]struct {
		query string
		args  []any
	}{
		"rows":  {meetRowsSQL, []any{"m-1", floor, MaxMeetEvents}},
		"count": {countEventsSQL("meet_id"), []any{"m-1", floor}},
	} {
		if plan := planOf(t, db, read.query, read.args); !strings.Contains(plan, "crewlet_events_meet_idx") {
			t.Errorf("a meet's %s read plans %q, seeking no crewlet_events_meet_idx", name, plan)
		}
	}
}
