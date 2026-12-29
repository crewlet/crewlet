package assistantdomain_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A QUESTION WHOSE OPENING LOST ITS ANSWER IS STILL ITS OPENER'S TO RUN, and an approval its approver's to carry
// out. Told that an earlier try wrote the record ([statelog.Result.Collapsed]), either leaves the rest to that try,
// and there is none: the question is accepted and never answered, the proposal approved and never applied. The same
// call again is told so, since the first has it.
//
// ANOTHER TRY'S QUESTION ISN'T RUN AGAIN: one of the same request that got there first wrote another record, so what a lost
// answer left is that one's.
//
// Mutations: call every record that a lost answer left an earlier try's; call every one the call's own.
func TestARecordWhoseAnswerIsLostIsStillItsWriters(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	c := person(uuid.New(), "ada")
	conversation, turn := n.conversation(c, ""), uuid.New()
	open := func(call assistantdomain.Call) (statelog.Result, error) {
		_, res, err := n.writer.OpenTurn(t.Context(), call, assistantdomain.NewTurn{
			Conversation: conversation, Turn: turn, Node: n.id, Incarnation: n.boot(), Model: "claude"})
		return res, err
	}
	var proposed uuid.UUID
	approve := func(call assistantdomain.Call) (statelog.Result, error) {
		return n.writer.MoveProposal(t.Context(), call, proposed, assistantdomain.ProposalMove{
			From: wire.ProposalProposed, To: wire.ProposalApproved})
	}
	for _, step := range []struct {
		what  string
		write func(assistantdomain.Call) (statelog.Result, error)
	}{{"the question's opening", open}, {"the approval", approve}} {
		call := fresh(c)
		n.answers.Lose.Store(true)
		res, err := step.write(call)
		n.answers.Lose.Store(false)
		if err != nil || res.Outcome != statelog.OutcomeApplied || res.Collapsed {
			t.Errorf("%s, its answer lost = %+v, %v, want it applied and this call's own", step.what, res, err)
		}
		if res, err = step.write(call); err != nil || !res.Collapsed {
			t.Errorf("%s again = %+v, %v, want it answered as an earlier try's", step.what, res, err)
		}
		if proposed == uuid.Nil {
			proposed = n.shaped(c, turn, wire.ScopeServer, "/tasks", wire.ProposalProposed).ID
		}
	}

	call, asked := fresh(c), assistantdomain.NewTurn{Conversation: n.conversation(c, ""), Turn: uuid.New(), Node: n.id,
		Incarnation: n.boot(), Model: "claude"}
	n.answers.Replicated.Store(true)
	n.answers.Before(func() {
		other := asked
		other.Model = "another"
		if _, res, err := n.writer.OpenTurn(t.Context(), call, other); err != nil || res.Collapsed {
			t.Errorf("the try that got there first = %+v, %v, want the question its own", res, err)
		}
		n.answers.Lose.Store(true)
	})
	_, res, err := n.writer.OpenTurn(t.Context(), call, asked)
	if n.answers.Lose.Swap(false); err != nil || res.Outcome != statelog.OutcomeApplied || !res.Collapsed {
		t.Errorf("the question another try had opened, its answer lost = %+v, %v, want it that try's", res, err)
	}
}
