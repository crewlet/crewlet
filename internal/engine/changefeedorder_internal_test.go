package engine

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
)

// A DOMAIN'S WAKES ARE READ AS ITS LOG STORED THEIR CHANGES, on each of the
// engine's own surfaces: ada's change was stored a second before bo's, and
// bo's is handled first, as two nodes relaying the log may. Each delivery
// carries its record's broker instant (the change feed stamps it), each wake
// takes it, and the seat's inbox dispatches ada's first, where the records'
// own instants (their writers' clocks, the same here) decided nothing.
//
// Mutation: stamp a wake with its record's CreatedAt again, and the tie falls
// back to the order they were handled in, bo's first.
func TestADomainsWakesAreReadAsItsLogStoredThem(t *testing.T) {
	t.Parallel()
	o := firstPartyChart(t)
	reg := partyRegistry(o, nil)
	stored := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	for name, wake := range map[string]func(t *testing.T, author string) *events.Event{
		"worklet": trackerCommentWake,
		"doclet":  pageCommentWake,
		"chatlet": chatMessageWake,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first, second := wake(t, "ada"), wake(t, "bo")
			first.Timestamp, second.Timestamp = stored, stored.Add(time.Second)
			woken := []*events.Event{
				deliveredTo(t, o, reg, "swe", second), deliveredTo(t, o, reg, "swe", first),
			}
			got := queue.OrderForDispatch([]queue.Partition[*events.Event]{{Key: "one", Items: woken}},
				func(ev *events.Event) *events.Event { return ev })[0].Items
			if !got[0].Timestamp.Equal(stored) || !got[1].Timestamp.Equal(stored.Add(time.Second)) {
				t.Errorf("the wakes dispatch stamped %v then %v, want ada's change's broker instant %v "+
					"first, then bo's", got[0].Timestamp, got[1].Timestamp, stored)
			}
		})
	}
}
