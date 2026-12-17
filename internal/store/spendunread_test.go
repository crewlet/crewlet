package store_test

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/store"
)

// THE UNREAD LAUNCHES ARE THE WINDOW'S GAPPED ONES: SpendUnread counts the
// launch records in its window whose spend Crewlet could not read whole, of
// either kind, says how many read none, and names the newest one's seat, its
// harness's release and why; a launch read whole, one outside the window and one
// short by its run's own stop, of either kind, are not counted.
//
// Mutation: count unknown launches alone, or expected ones too, drop the window's
// bound, or order the newest last, and this goes red.
func TestTheUnreadLaunchesAreTheWindowsGappedOnes(t *testing.T) {
	t.Parallel()
	const launchType = "executor_collected"
	db := open(t)
	log := db.Events()
	now := time.Now().UTC().Truncate(time.Second)
	for i, c := range []struct {
		role     string
		why      types.SpendGapWhy
		gap      types.SpendGap
		ago      time.Duration
		expected bool
	}{
		{"Lead", types.SpendWhyJobKilled, types.SpendUnknown, 3 * time.Hour, false},
		{"Dev", types.SpendWhyLostUnread, types.SpendUnknown, time.Hour, false},
		{"Ops", types.SpendWhyLostUnread, types.SpendCut, 30 * time.Minute, false},
		{"Old", types.SpendWhyLostUnread, types.SpendUnknown, 30 * time.Hour, false},
		{"Whole", "", "", 10 * time.Minute, false},
		{"Stopped", types.SpendWhyInterrupted, types.SpendUnknown, 8 * time.Minute, true},
		{"Told", types.SpendWhyReplyDropped, types.SpendCut, 5 * time.Minute, true},
	} {
		payload, err := json.Marshal(types.ExecutorCollected{Agent: "a-" + c.role, RoleName: c.role,
			TurnID: "run-" + c.role, LaunchID: "job-" + c.role, Harness: "claude-code",
			HarnessVersion: "2.1." + strconv.Itoa(i), SpendGapWhy: c.why,
			InputTokens: 10, OutputTokens: 2, TotalTokens: 12, SpendGap: c.gap, SpendGapExpected: c.expected})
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
	if got.Launches != 3 || got.Unknown != 2 || got.Seat != "Ops" || got.Harness != "claude-code" ||
		got.Release != "2.1.2" || got.Why != string(types.SpendWhyLostUnread) || !got.Newest.Equal(now.Add(-30*time.Minute)) {
		t.Errorf("the window reads %+v, want its 3 gapped launches, 2 unknown, the newest Ops's half an hour ago",
			got)
	}
	none, err := db.SpendUnread(t.Context(), now.Add(-20*time.Minute), now.Add(time.Second))
	if err != nil || none.Launches != 0 {
		t.Errorf("a window holding only a whole launch and expected gaps reads %+v (%v), want none", none, err)
	}
}
