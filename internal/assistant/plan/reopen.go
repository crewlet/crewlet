package plan

import (
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
)

// Reopen is state with what the plan recorded of step, and of every step after
// it on card, cleared: each one's last check, its browser run's end, its
// runner claim, a change's settled proposal and a preview that found it
// already so; each one's round ([assistantdomain.PlanState.Reopened]) moves
// on, and when its check last ran stays. What the person chose (skipped
// steps, the mode) stays, and so does a change still waiting on their
// approval, whose card stays approvable. Nothing outside the plan's own
// record is touched, so a step Crewlet reads from what is set up now stays as
// that read says ([Evaluate], [Build]).
//
// card is the plan as last evaluated, which orders the steps and says which
// proposals are settled. The answer shares no map with state.
func Reopen(card wire.PlanCard, state assistantdomain.PlanState, step string) assistantdomain.PlanState {
	from := slices.IndexFunc(card.Steps, func(s wire.PlanStep) bool { return s.ID == step })
	if from < 0 {
		return CloneState(state)
	}
	out := CloneState(state)
	if out.Reopened == nil {
		out.Reopened = map[string]int{}
	}
	for _, s := range card.Steps[from:] {
		out.Reopened[s.ID]++
		delete(out.Checks, s.ID)
		delete(out.Runs, s.ID)
		delete(out.Claims, s.ID)
		out.NotNeeded = slices.DeleteFunc(out.NotNeeded, func(id string) bool { return id == s.ID })
		if s.Change == nil || s.Change.ProposalState == "" || s.Change.ProposalState.Settled() {
			delete(out.Prepared, s.ID)
			delete(out.PreparedFor, s.ID)
		}
	}
	return out
}

// MarkReopenable sets [wire.PlanStep.Reopenable] on every step of card, the
// plan as evaluated at state: true for a done step a reopen makes no longer
// done, as again derives the plan at a state from what was read for card
// (reading nothing more), and false for every other, whatever an earlier
// revision's card carried. A stopped plan has none.
func MarkReopenable(card wire.PlanCard, state assistantdomain.PlanState,
	again func(assistantdomain.PlanState) wire.PlanCard) wire.PlanCard {

	for i, s := range card.Steps {
		card.Steps[i].Reopenable = false
		if card.Stopped || s.State != wire.PlanDone {
			continue
		}
		if after, ok := Step(again(Reopen(card, state, s.ID)), s.ID); ok && after.State != wire.PlanDone {
			card.Steps[i].Reopenable = true
		}
	}
	return card
}

// PruneMarks drops from st each step's reopen round, check time and claim
// for a step card, a goal plan's latest revision, no longer names: they are
// kept per step, so a plan's record grows with its steps and never with its
// moves, and [Revise] never names a dropped id again, so none comes back as
// unset.
func PruneMarks(card wire.PlanCard, st *assistantdomain.PlanState) {
	on := func(id string) bool {
		return !slices.ContainsFunc(card.Steps, func(s wire.PlanStep) bool { return s.ID == id })
	}
	maps.DeleteFunc(st.Reopened, func(id string, _ int) bool { return on(id) })
	maps.DeleteFunc(st.CheckedAt, func(id string, _ string) bool { return on(id) })
	maps.DeleteFunc(st.Claims, func(id string, _ wire.PlanClaim) bool { return on(id) })
	maps.DeleteFunc(st.Presses, func(id string, _ int) bool { return on(id) })
	st.AwaitPress = slices.DeleteFunc(st.AwaitPress, on)
}

// ForgetSteps drops from st everything recorded of steps: their checks,
// runs, proposals, reopen rounds, check times, claims, skips and holds. A
// seat goal's revision forgets the seat steps it replaces, whose ids no plan
// names again ([SeatStepsOf]).
func ForgetSteps(st *assistantdomain.PlanState, steps ...string) {
	gone := func(id string) bool { return slices.Contains(steps, id) }
	for _, id := range steps {
		delete(st.Checks, id)
		delete(st.Runs, id)
		delete(st.Prepared, id)
		delete(st.PreparedFor, id)
		delete(st.Reopened, id)
		delete(st.CheckedAt, id)
		delete(st.Claims, id)
		delete(st.Presses, id)
	}
	st.Skipped = slices.DeleteFunc(st.Skipped, gone)
	st.NotNeeded = slices.DeleteFunc(st.NotNeeded, gone)
	st.AwaitPress = slices.DeleteFunc(st.AwaitPress, gone)
}

// Hold marks steps as waiting for the person's press
// ([assistantdomain.PlanState.AwaitPress]), each once: what a revision of a
// running plan added or changed.
func Hold(st *assistantdomain.PlanState, steps ...string) {
	for _, id := range steps {
		if !slices.Contains(st.AwaitPress, id) {
			st.AwaitPress = append(st.AwaitPress, id)
		}
	}
}

// HoldFrom marks every step of card from step on as waiting for the person's
// press ([assistantdomain.PlanState.AwaitPress]): the model's reopen makes
// them current again.
func HoldFrom(card wire.PlanCard, st *assistantdomain.PlanState, step string) {
	from := slices.IndexFunc(card.Steps, func(s wire.PlanStep) bool { return s.ID == step })
	if from < 0 {
		return
	}
	for _, s := range card.Steps[from:] {
		Hold(st, s.ID)
	}
}

// Release clears step's mark: the person's own move on that step, and on no
// other, whatever holds a later step.
func Release(st *assistantdomain.PlanState, step string) {
	st.AwaitPress = slices.DeleteFunc(st.AwaitPress, func(id string) bool { return id == step })
}

// Choose records mode as the person's choice of how to work card's plan, made
// on revision seen: Let Ask Crewlet do it takes the plan as it stands, so
// every hold and every claim goes and the step under way runs at once, as a
// press on it ([Press]): every view of the plan follows the count, one that
// held the step for the person's press included, whichever view or the chat
// made the choice.
func Choose(card wire.PlanCard, st *assistantdomain.PlanState, mode wire.PlanMode, seen int) {
	st.Mode = mode
	if mode != wire.PlanAuto {
		return
	}
	st.Proceeded, st.AwaitPress, st.Claims = seen, nil, nil
	if cur, ok := Current(card); ok {
		Press(st, cur.ID)
	}
}

// Press is a press that asks the runner for step again (the person's Continue
// or Try again, from the card or asked of Ask Crewlet in the chat): its mark
// is cleared ([Release]) and so is its claim, so the runner may take its act
// once more, and the press is counted, so every tab of the person's follows
// it ([wire.PlanStep.Presses]).
func Press(st *assistantdomain.PlanState, step string) {
	Release(st, step)
	delete(st.Claims, step)
	if st.Presses == nil {
		st.Presses = map[string]int{}
	}
	st.Presses[step]++
}

// PressedSinceRun reports whether a press asked for s since its latest run in
// the browser ended: one more run of a step a check refuted.
func PressedSinceRun(s wire.PlanStep) bool {
	return s.Run != nil && s.Presses > s.Run.Presses
}

// Claim records c as step's claim on st, and drops the claim of every step
// card, the plan as last evaluated, reads finished or no longer names: a
// claim matters only while its step is still to do, so a plan keeps about
// one, never one per move.
func Claim(card wire.PlanCard, st *assistantdomain.PlanState, step string, c wire.PlanClaim) {
	maps.DeleteFunc(st.Claims, func(id string, _ wire.PlanClaim) bool {
		i := slices.IndexFunc(card.Steps, func(s wire.PlanStep) bool { return s.ID == id })
		return i < 0 || Finished(card.Steps[i].State)
	})
	if st.Claims == nil {
		st.Claims = map[string]wire.PlanClaim{}
	}
	st.Claims[step] = c
}

// Finished reports a step state nothing is left to do in: done, skipped, or
// found not needed.
func Finished(state wire.PlanStepState) bool {
	return state == wire.PlanDone || state == wire.PlanSkipped || state == wire.PlanNotNeeded
}

// CloneState is state with maps and lists of its own.
func CloneState(state assistantdomain.PlanState) assistantdomain.PlanState {
	out := state
	out.Skipped = slices.Clone(state.Skipped)
	out.NotNeeded = slices.Clone(state.NotNeeded)
	out.Checks = maps.Clone(state.Checks)
	out.Runs = maps.Clone(state.Runs)
	out.Prepared = maps.Clone(state.Prepared)
	out.PreparedFor = maps.Clone(state.PreparedFor)
	out.Reopened = maps.Clone(state.Reopened)
	out.CheckedAt = maps.Clone(state.CheckedAt)
	out.AwaitPress = slices.Clone(state.AwaitPress)
	out.Claims = maps.Clone(state.Claims)
	out.Presses = maps.Clone(state.Presses)
	out.Extra = maps.Clone(state.Extra)
	return out
}
