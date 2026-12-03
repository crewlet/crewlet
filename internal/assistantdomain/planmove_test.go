package assistantdomain_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
)

// A PLAN MOVE THAT REFUSES RECORDS NOTHING (ADR-0186): a move is decided on
// the plan as stored, and its refusal is the write's answer, still itself
// through the state log, with the plan left as it was; a move that decides is
// recorded and counted on the plan's version. Mutation: record a move
// whatever it answers, or lose its refusal, and this fails.
func TestAPlanMoveThatRefusesRecordsNothing(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	ada := uuid.New()
	c := person(ada, "ada")
	conversation := n.conversation(c, "Plan")
	plan := uuid.New()
	if _, err := n.writer.MovePlan(t.Context(), fresh(c), conversation, plan,
		func(st *assistantdomain.PlanState) error {
			st.Mode = wire.PlanAuto
			return nil
		}); err != nil {
		t.Fatalf("record a move: %v", err)
	}
	refusal := errors.New("the plan changed since it was read")
	if _, err := n.writer.MovePlan(t.Context(), fresh(c), conversation, plan,
		func(st *assistantdomain.PlanState) error {
			st.Stopped = true
			return refusal
		}); !errors.Is(err, refusal) {
		t.Errorf("a refusing move answered %v, want its own refusal", err)
	}
	got, err := n.reader.Transcript(t.Context(), ada, conversation)
	if err != nil {
		t.Fatalf("read the transcript: %v", err)
	}
	if st := got.Plans[plan]; st.Version != 1 || st.Stopped || st.Mode != wire.PlanAuto {
		t.Errorf("after the refused move the plan reads %+v, want the first move alone at version 1", st)
	}
}
