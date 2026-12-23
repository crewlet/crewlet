package engine

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
)

// A MERGE OF TIED INSTANTS IS ONE CONSTITUENT'S, ENVELOPE AND BODY ALIKE: the
// event mint holds a node's instants across a measure that steps back, so a
// burst can carry equal timestamps, and the envelope's reply pointers must be
// read off the message the merged body's flat fields mirror, the last.
//
// Mutation: take the first of a tie for the envelope, and its source is the
// first message's while its sender is the second's.
func TestAMergeOfTiedInstantsTakesItsLastConstituentWhole(t *testing.T) {
	t.Parallel()
	first := notification("chat", "Ana", nil)
	second := notification("chat", "Bo", nil)
	first.Source, second.Source = "notify.first", "notify.second"
	at := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	first.Timestamp, second.Timestamp = at, at
	for _, ev := range []*events.Event{first, second} {
		said, _ := events.DataAs[*types.ExternalNotification](ev)
		said.Comment = &types.NotificationComment{}
		said.Happened = notify.Happening("An issue was closed.")
	}

	merged, ok := mergeNotifications(notify.NewPrompts(), []*events.Event{first, second})
	if !ok {
		t.Fatal("two notifications did not merge")
	}
	n, _ := events.DataAs[*types.ExternalNotification](merged)
	if n != nil && n.Comment != nil {
		t.Error("two writers' messages are declared one comment, so a run is handed both as the last one's")
	}
	if n != nil && n.Happened != nil {
		t.Error("two events are stated as one, so a run is told of the last alone")
	}
	if n == nil || n.Sender != "Bo" {
		t.Fatalf("the merged body mirrors %+v, want the last message's sender Bo", n)
	}
	if merged.Source != second.Source {
		t.Errorf("the merged envelope is %q's, want the last constituent's %q",
			merged.Source, second.Source)
	}
}
