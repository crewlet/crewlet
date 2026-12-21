package livestate_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/api/livestate"
)

// A ROW'S ANNOUNCED WRITE IS PUSHED AND NEVER A FEED ROW: it is what moves an
// open trace to ask for the row it names, and in the feed it would stand
// beside that row as a second line no reload could reproduce.
//
// Mutations, each red: leave it unpushed; record it in the feed.
func TestARowsAnnouncedWriteIsPushedAndNeverAFeedRow(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	change := s.Apply(env("event_recorded", map[string]any{
		"record_id": "r-1", "record_type": "agent_turn_browser_held", "turn_id": "tn-1",
	}, streamOnly))
	if !change.Recorded || !change.Moved() {
		t.Errorf("change = %+v, want the write pushed", change)
	}
	if change.Events || len(s.RecentEvents(0)) != 0 {
		t.Errorf("the announced write entered the feed: %v", s.RecentEvents(0))
	}
}
