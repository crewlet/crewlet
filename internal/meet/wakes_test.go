package meet_test

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
)

// A MEET'S WAKE CARRIES THE WORK ITS RECORD HOLDS: the conversation, item,
// basis and requester a turn it starts continues, is charged to and works
// for, whichever node sends it, and its words as written, since the row is
// the redacted copy. The start carries the caller and title of the call.
//
// Mutation: leave the record's conversation, item or requester off the wake,
// and the case goes red.
func TestAMeetsWakeCarriesTheWorkItsRecordHolds(t *testing.T) {
	t.Parallel()
	m, _ := called(t)
	m.Basis = types.BasisCalledBy
	m.WorkItem = &types.WorkItem{Backend: types.WorkWorklet, ID: "t-1", Key: "ENG-1"}
	m.WorkingFor = &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ceo"}
	msg := m.Message(1, "lead", "turn-1", []string{"eng"}, "the key is "+token, true, types.MeetKindOutcome)
	if msg.MeetID != m.ID || msg.Seq != 1 || msg.From != "lead" || msg.FromTurn != "turn-1" ||
		!slices.Equal(msg.To, []string{"eng"}) || msg.Text != "the key is "+token || !msg.AsksAnswer ||
		msg.Kind != types.MeetKindOutcome {
		t.Errorf("the wake is %+v, want lead's first message to eng as written", msg)
	}
	if msg.Conversation != m.Conversation || msg.WorkItem == nil || msg.WorkItem.Key != "ENG-1" ||
		msg.WorkItem == m.WorkItem || msg.WorkItemBasis != types.BasisCalledBy || msg.WorkingFor == nil ||
		msg.WorkingFor.Seat != "ceo" {
		t.Errorf("the wake carries %q, %+v (%s) for %+v; want the record's own, the item a copy",
			msg.Conversation, msg.WorkItem, msg.WorkItemBasis, msg.WorkingFor)
	}
	claim := uuid.New()
	start := m.Start(claim, "eng", msg)
	if start.MeetID != m.ID || start.ClaimID != claim || start.Seat != "eng" || start.Caller != "lead" ||
		start.Summary != m.Summary || start.Message.Seq != 1 {
		t.Errorf("the start is %+v", start)
	}
}
