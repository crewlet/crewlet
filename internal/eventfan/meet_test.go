package eventfan_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/store"
)

// onlyMeet is the meet the protocol case reads.
var onlyMeet = uuid.MustParse("0193f3c4-1d2e-7a8b-9c0d-1e2f3a4b5c6d")

// A MEET IS READ WHOLE FROM EVERY NODE HOLDING PART OF IT, ITS MESSAGES IN THE
// ORDER THE MEET NUMBERED THEM.
//
// Each member's rows are written by the node holding its seat, on that node's
// clock. Here node-b's clock runs behind: the second message, said on node-a,
// is stamped before the first, said on node-b. Every member read the first
// one first, so the read says them in that order, in the places messages
// hold; the other rows stay oldest first, and a row of another meet is no row
// of this one.
//
// Mutation: order the messages by time, or read the meet from the asking node
// alone, and this goes red.
func TestAMeetIsReadWholeWithItsMessagesInTheOrderTheMeetNumberedThem(t *testing.T) {
	t.Parallel()
	broker := memory.NewBroker()
	a, b := newNode(t, broker, "node-a"), newNode(t, broker, "node-b")
	id, other := uuid.New(), uuid.New()
	at := time.Now().UTC().Add(-time.Hour)
	said := types.MeetMessageSent{}.EventType()
	row := func(n node, rowID, typ string, meet uuid.UUID, seq int, when time.Time) {
		t.Helper()
		payload, err := json.Marshal(map[string]any{"meet_id": meet.String(), "seq": seq})
		if err != nil {
			t.Fatal(err)
		}
		appendTo(t, n, store.EventRecord{ID: rowID, Type: typ, Category: "task", Time: when,
			Tags: map[string]string{"meet_id": meet.String()}, Payload: payload})
	}
	row(a, "called", "meet_called", id, 0, at)
	row(b, "first", said, id, 1, at.Add(3*time.Second))
	row(a, "second", said, id, 2, at.Add(2*time.Second))
	row(b, "joined", "meet_joined", id, 0, at.Add(time.Second))
	row(b, "elsewhere", said, other, 1, at.Add(time.Second))

	got, coverage, err := fanFrom(a, "node-a", "node-b").Meet(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if !coverage.Complete {
		t.Fatalf("coverage %+v", coverage)
	}
	// By time: called, joined, second, first.
	if ids := idsOf(got.Rows); !slices.Equal(ids, []string{"called", "joined", "first", "second"}) {
		t.Errorf("the meet reads %v, want [called joined first second]: the rows oldest first, "+
			"the messages in the order the meet numbered them, which every member read them in", ids)
	}
	if got.Cut {
		t.Error("a whole meet reads as cut")
	}
	for _, r := range got.Rows {
		if len(r.Payload) == 0 {
			t.Errorf("row %s came without its payload, where a message's words are", r.ID)
		}
	}
}
