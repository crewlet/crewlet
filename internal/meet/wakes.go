package meet

import (
	"slices"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
)

// Message is the wake of message seq of m, by from (empty for the engine) in
// the turn fromTurn, to to (empty for everyone in it), its words as written:
// one is published per addressee. It carries the conversation, item, basis
// and requester m holds, so a turn it starts continues the caller's work, is
// charged to it and works for whom it does, whichever node sends it. Its row
// is [MessageSent], which carries the words redacted.
func (m Meet) Message(seq int, from, fromTurn string, to []string, text string, asksAnswer bool,
	kind types.MeetMessageKind) types.MeetMessage {

	msg := types.MeetMessage{MeetID: m.ID, Seq: seq, From: from, FromTurn: fromTurn, To: slices.Clone(to),
		Text: text, AsksAnswer: asksAnswer, Kind: kind, Conversation: m.Conversation,
		WorkItemBasis: m.Basis, WorkingFor: m.WorkingFor.Clone()}
	if m.WorkItem != nil {
		// A copy: the wake is published and outlives the record it was read off.
		item := *m.WorkItem
		msg.WorkItem = &item
	}
	return msg
}

// Start is the command that starts seat's turn in m on the holder whose claim
// claimID names, with the meet's first message (seq 1, built by
// [Meet.Message]) and the caller and title it was called with.
func (m Meet) Start(claimID uuid.UUID, seat string, first types.MeetMessage) types.MeetStart {
	return types.MeetStart{MeetID: m.ID, ClaimID: claimID, Seat: seat, Caller: m.Caller.Seat, Summary: m.Summary,
		Message: first}
}
