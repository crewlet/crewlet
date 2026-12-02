package plan

import (
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
)

// Reopen is state with what the plan recorded of step, and of every step after
// it on card, cleared: each one's last check, its browser run's end, a
// change's settled proposal and a preview that found it already so; each one's
// round ([assistantdomain.PlanState.Reopened]) moves on, and when its check
// last ran stays. What the person chose (skipped steps, the mode) stays, and
// so does a change still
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
	if out.Reopened == nil {
		out.Reopened = map[string]int{}
	}
	for _, s := range card.Steps[from:] {
		out.Reopened[s.ID]++
		delete(out.Checks, s.ID)
		delete(out.Runs, s.ID)
		out.NotNeeded = slices.DeleteFunc(out.NotNeeded, func(id string) bool { return id == s.ID })
		if s.Change == nil || s.Change.ProposalState == "" || s.Change.ProposalState.Settled() {
			delete(out.Prepared, s.ID)
		}
	}
	return out
}

// MarkReopenable sets [wire.PlanStep.Reopenable] on each done step of card,
// the plan as evaluated at state, that a reopen makes no longer done, as again
// derives the plan at a state from what was read for card, reading nothing
// more. A stopped plan has none.
func MarkReopenable(card wire.PlanCard, state assistantdomain.PlanState,
	again func(assistantdomain.PlanState) wire.PlanCard) wire.PlanCard {

	if card.Stopped {
		return card
	}
	for i, s := range card.Steps {
		if s.State != wire.PlanDone {
			continue
		}
		if after, ok := Step(again(Reopen(card, state, s.ID)), s.ID); ok && after.State != wire.PlanDone {
			card.Steps[i].Reopenable = true
		}
	}
	return card
}

// clonePlanState is state with maps and lists of its own.
func clonePlanState(state assistantdomain.PlanState) assistantdomain.PlanState {
	out := state
	out.Skipped = slices.Clone(state.Skipped)
	out.NotNeeded = slices.Clone(state.NotNeeded)
	out.Checks = maps.Clone(state.Checks)
	out.Runs = maps.Clone(state.Runs)
	out.Prepared = maps.Clone(state.Prepared)
	out.Reopened = maps.Clone(state.Reopened)
	out.CheckedAt = maps.Clone(state.CheckedAt)
	out.Extra = maps.Clone(state.Extra)
	return out
}
