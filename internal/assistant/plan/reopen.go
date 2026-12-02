package plan

import (
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
)

// Reopen is state with what the plan recorded of step, and of every step after
// it on card, cleared: each one's last check, its browser run's end, a
// change's settled proposal and a preview that found it already so. What the
// person chose (skipped steps, the mode) stays, and so does a change still
// waiting on their approval, whose card stays approvable. Nothing outside the
// plan's own record is touched, so a step Crewlet reads from what is set up
// now stays as that read says ([Evaluate], [Build]).
//
// card is the plan as last evaluated, which orders the steps and says which
// proposals are settled. The answer shares no map with state.
func Reopen(card wire.PlanCard, state assistantdomain.PlanState, step string) assistantdomain.PlanState {
	from := slices.IndexFunc(card.Steps, func(s wire.PlanStep) bool { return s.ID == step })
	if from < 0 {
		return clonePlanState(state)
	}
	out := clonePlanState(state)
	for _, s := range card.Steps[from:] {
		delete(out.Checks, s.ID)
		delete(out.Runs, s.ID)
		out.NotNeeded = slices.DeleteFunc(out.NotNeeded, func(id string) bool { return id == s.ID })
		if s.Change == nil || s.Change.ProposalState == "" || s.Change.ProposalState.Settled() {
			delete(out.Prepared, s.ID)
		}
	}
	return out
}

// clonePlanState is state with maps and lists of its own.
func clonePlanState(state assistantdomain.PlanState) assistantdomain.PlanState {
	out := state
	out.Skipped = slices.Clone(state.Skipped)
	out.NotNeeded = slices.Clone(state.NotNeeded)
	out.Checks = maps.Clone(state.Checks)
	out.Runs = maps.Clone(state.Runs)
	out.Prepared = maps.Clone(state.Prepared)
	out.Extra = maps.Clone(state.Extra)
	return out
}
