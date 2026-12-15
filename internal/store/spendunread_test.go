package store_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/store"
)

// THE UNREAD LAUNCHES ARE THE WINDOW'S UNKNOWN ONES: SpendUnread counts the
// launch records in its window whose spend Crewlet could not read at all, and
// names the newest one's seat; a cut launch, still charged what was read, and
// one outside the window are not counted.
//
// Mutation: count every gapped launch, drop the window's bound, or order the
// newest last, and this goes red.
func TestTheUnreadLaunchesAreTheWindowsUnknownOnes(t *testing.T) {
	t.Parallel()
	const launchType = "executor_collected"
	db := open(t)
	log := db.Events()
	now := time.Now().UTC().Truncate(time.Second)
	for i, c := range []struct {
		role string
		gap  types.SpendGap
		ago  time.Duration
	}{
		{"Lead", types.SpendUnknown, 3 * time.Hour},
		{"Dev", types.SpendUnknown, time.Hour},
		{"Ops", types.SpendCut, 30 * time.Minute},
		{"Old", types.SpendUnknown, 30 * time.Hour},
		{"Whole", "", 10 * time.Minute},
	} {
		payload, err := json.Marshal(types.ExecutorCollected{Agent: "a-" + c.role, RoleName: c.role,
			TurnID: "run-" + c.role, LaunchID: "job-" + c.role, Harness: "claude-code",
			InputTokens: 10, OutputTokens: 2, TotalTokens: 12, SpendGap: c.gap})
		if err != nil {
			t.Fatal(err)
		}
		appendSpend(t, log, launchType, "l"+string(rune('a'+i)), now.Add(-c.ago), payload,
			store.SpendFor(launchType, payload))
	}
	got, err := db.SpendUnread(t.Context(), now.Add(-24*time.Hour), now.Add(time.Second))
	if err != nil {
		t.Fatalf("SpendUnread: %v", err)
	}
	if got.Launches != 2 || got.Seat != "Dev" || !got.Newest.Equal(now.Add(-time.Hour)) {
		t.Errorf("the window reads %+v, want the 2 unknown launches inside it, the newest Dev's an hour ago", got)
	}
	none, err := db.SpendUnread(t.Context(), now.Add(-20*time.Minute), now.Add(time.Second))
	if err != nil || none.Launches != 0 {
		t.Errorf("a window holding only a whole launch reads %+v (%v), want none", none, err)
	}
}
