package plan_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
)

// A REOPEN CLEARS ONLY WHAT THE PLAN RECORDED, FROM THE STEP ON: the steps
// before it keep theirs, the person's skips stay, a change still waiting on
// the person keeps its proposal (its card stays approvable, and no second one
// is drafted), and the state read is never written through. Mutation: clear
// every proposal, clear the steps before, or share the state's maps, and
// this fails.
func TestAReopenClearsOnlyWhatThePlanRecordedFromTheStepOn(t *testing.T) {
	t.Parallel()
	applied, waiting, before := uuid.New(), uuid.New(), uuid.New()
	change := func(id uuid.UUID, state wire.ProposalState) *wire.PlanChange {
		return &wire.PlanChange{ProposalID: &id, ProposalState: state}
	}
	card := wire.PlanCard{Steps: []wire.PlanStep{
		{ID: "first", Kind: wire.PlanChangeStep, Change: change(before, wire.ProposalApplied)},
		{ID: "again", Kind: wire.PlanChangeStep, Change: change(applied, wire.ProposalApplied)},
		{ID: "said", Kind: wire.PlanOutside},
		{ID: "pending", Kind: wire.PlanChangeStep, Change: change(waiting, wire.ProposalProposed)},
		{ID: "so", Kind: wire.PlanChangeStep},
	}}
	state := assistantdomain.PlanState{
		Skipped:   []string{"said"},
		Checks:    map[string]wire.PlanCheck{"first": {Outcome: wire.PlanCheckAttested}, "said": {Outcome: wire.PlanCheckAttested}},
		Runs:      map[string]wire.PlanRun{"said": {Outcome: wire.PlanRunDone}},
		Prepared:  map[string]uuid.UUID{"first": before, "again": applied, "pending": waiting},
		NotNeeded: []string{"so"},
		Mode:      wire.PlanAuto,
	}
	got := plan.Reopen(card, state, "again")
	if _, ok := got.Prepared["again"]; ok {
		t.Error("the reopened change kept its applied proposal, so it reads done")
	}
	if got.Prepared["pending"] != waiting {
		t.Error("a later change waiting on the person lost its proposal")
	}
	if got.Prepared["first"] != before || got.Checks["first"].Outcome != wire.PlanCheckAttested {
		t.Error("a step before the reopened one lost what the plan recorded of it")
	}
	if _, ok := got.Checks["said"]; ok {
		t.Error("a later step kept its check")
	}
	if _, ok := got.Runs["said"]; ok {
		t.Error("a later step kept its browser run's end")
	}
	if len(got.NotNeeded) != 0 {
		t.Errorf("a later change kept its already-so mark: %v", got.NotNeeded)
	}
	if len(got.Skipped) != 1 || got.Mode != wire.PlanAuto {
		t.Errorf("the person's choices = %v, %q, want them kept", got.Skipped, got.Mode)
	}
	if len(state.Checks) != 2 || len(state.Runs) != 1 || len(state.Prepared) != 3 || len(state.NotNeeded) != 1 {
		t.Error("the reopen wrote through to the state it read")
	}
}
