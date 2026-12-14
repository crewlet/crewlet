package executordomain

import "testing"

// A RESET IS RETAINED BY AN OLDER READER: a person's reset of a conversation's
// plans is stamped at planResetVersion, so a build reading less retains it
// rather than apply around it and restore the plans the person reset.
//
// Mutation: drop the op's row from versionedFields, and it is stamped at the
// base version every build applies.
func TestAResetIsRetainedByAnOlderReader(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	turn := newTurn()
	env, err := DecodeEnvelope(e.encode(ConversationSubject(servedSeat, servedChat, turn), OpPlansReset,
		seatScope(servedSeat), PlansReset{V: 1, Handle: servedSeat, ConversationKey: servedChat, Turn: turn}))
	if err != nil {
		t.Fatalf("decode the reset: %v", err)
	}
	if env.V != planResetVersion || RecordVersion < planResetVersion {
		t.Errorf("a plan reset is stamped %d and this build reads %d, want both at %d: a build reading %d "+
			"retains it", env.V, RecordVersion, planResetVersion, planResetVersion-1)
	}
}
