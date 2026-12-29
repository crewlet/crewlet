package assistantdomain_test

import (
	"slices"

	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
)

// lostRows is what each record of this log does where something before it was lost, read off its apply.
func lostRows() []statelogtest.Lost {
	conversation, turn := []string{"conversation/conversation_created"}, []string{"conversation/turn_opened"}
	proposal := []string{"proposal/proposal_created"}
	return slices.Concat(statelogtest.LostFramework(),
		statelogtest.NothingLost("conversation/conversation_created"),
		statelogtest.LostRead(statelogtest.Applies, "nothing is written where the row is missing",
			conversation,
			"conversation/conversation_titled", "conversation/conversation_summarized",
			"conversation/conversation_planned", "conversation/conversation_audit_read", "conversation/turn_opened"),
		statelogtest.LostRead(statelogtest.Applies, "the marker is written all the same, and it keeps the conversation out",
			conversation,
			"conversation/conversation_purged"),
		statelogtest.LostRead(statelogtest.WritesHalf, "a file of a turn that is not there",
			turn,
			"conversation/file_stored"),
		statelogtest.LostRead(statelogtest.Applies, "nothing is written where the row is missing",
			turn,
			"turn/turn_parked", "turn/turn_resumed", "turn/turn_closed"),
		statelogtest.LostRead(statelogtest.WritesHalf, "what a turn that is not there said, did or showed",
			turn,
			"turn/message_recorded", "turn/step_recorded", "turn/card_recorded"),
		statelogtest.LostRead(statelogtest.WritesHalf, "a proposal of a turn that is not there",
			turn,
			"proposal/proposal_created"),
		statelogtest.LostRead(statelogtest.Applies, "nothing is written where the row is missing",
			proposal,
			"proposal/proposal_approved", "proposal/proposal_executing", "proposal/proposal_declined",
			"proposal/proposal_expired", "proposal/proposal_stale", "proposal/proposal_applying",
			"proposal/proposal_settled", "proposal/proposal_unknown", "proposal/proposal_retried"),
		statelogtest.LostRead(statelogtest.Applies, "the erasure is written all the same, and it keeps later ones out",
			conversation,
			"owner/owner_erased"),
	)
}
