package assistant

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
)

// A PLAN THE PERSON'S OWN WORDS ASKED ASK CREWLET TO DO starts at once
// (ADR-0186): start_plan or start_setup_plan with run records their Let Ask
// Crewlet do it on the new plan before its card is drawn, so every view of it
// runs it as their press on the card would. Only their own typed question
// asks it, from the desktop app whose browser works a plan's steps, on a turn
// no outside text reached: the app's question before each browser step and
// each risky act in it, and every change's approval, stay as they are.

// runRefusal is why a plan card this call draws for the first time does not
// start at once although run asked it, in words for the model; "" where it
// does.
func (s *surface) runRefusal(card wire.PlanCard) string {
	switch {
	case !s.t.typed:
		return "this answer is not to the person's own typed question, so only their press " +
			"on the card starts it"
	case !s.t.desktop:
		return "the person is not asking from the Crewlet desktop app, whose browser works " +
			"the plan's steps: say plainly that doing it for them needs the desktop app, and " +
			"that the card shows the steps meanwhile"
	case s.t.taint() != "":
		return fmt.Sprintf("this turn has read text from outside the company, or words written "+
			"after it (%s), which never starts a plan; the person starts it with their own press "+
			"on the card", s.t.taint())
	case !slices.ContainsFunc(card.Steps, func(st wire.PlanStep) bool { return st.Browser != nil }):
		return "no step of this plan is worked in the browser; prepare its changes as usual"
	}
	return ""
}

// startRun records the person's Let Ask Crewlet do it on card, a plan this
// turn draws for the first time, under the turn's operation, and answers the
// plan's state as stored: a plan already moved (a choice made, a stop) is
// left as it is.
func (s *surface) startRun(ctx context.Context, card wire.PlanCard) (assistantdomain.PlanState, error) {
	var stored *assistantdomain.PlanState
	w := s.t.write().Step("plan", "started", card.PlanID.String())
	err := s.t.svc.records.MovePlan(ctx, w, s.t.conversation, card.PlanID,
		func(st *assistantdomain.PlanState) error {
			if st.Mode != "" || st.Stopped {
				return fmt.Errorf("%w: the plan was moved already", ErrPlanStep)
			}
			plan.Choose(card, st, wire.PlanAuto, card.Revision)
			kept := plan.CloneState(*st)
			stored = &kept
			return nil
		})
	switch {
	case err != nil && !errors.Is(err, ErrPlanStep):
		return assistantdomain.PlanState{}, err
	case stored != nil:
		return *stored, nil
	}
	// MOVED ALREADY, or answered from its first copy: the plan as stored now.
	t, err := s.t.svc.transcripts.Transcript(ctx, s.t.person.ID, s.t.conversation)
	if err != nil {
		return assistantdomain.PlanState{}, err
	}
	return t.Plans[card.PlanID], nil
}

// runAsked starts card at once where args ask it and the turn may
// ([surface.runRefusal]), answering the plan's state and what the model is
// told of it: nothing where run was not asked.
func (s *surface) runAsked(ctx context.Context, args map[string]any,
	card wire.PlanCard) (assistantdomain.PlanState, string, error) {

	if !catalog.Args(args).Bool("run") {
		return assistantdomain.PlanState{}, "", nil
	}
	if why := s.runRefusal(card); why != "" {
		return assistantdomain.PlanState{}, "It did not start by itself: " + why + ".", nil
	}
	if !s.t.claimStart(card.PlanID) {
		return assistantdomain.PlanState{}, "It did not start by itself: this answer started a " +
			"plan already, and one question starts one; the person starts this one with their " +
			"own press on the card.", nil
	}
	state, err := s.startRun(ctx, card)
	if err != nil || state.Mode != wire.PlanAuto {
		s.t.releaseStart(card.PlanID)
	}
	if err != nil {
		return assistantdomain.PlanState{}, "", err
	}
	if state.Mode != wire.PlanAuto {
		return state, "It did not start by itself: the plan was moved already.", nil
	}
	return state, "It runs now, as the person asked, as though they chose “" + wire.PlanLabelAuto +
		"”: the desktop app asks them before each browser step and every risky action in it, " +
		"and every change waits for their approval. Say in a sentence what it does first, by " +
		"the step's title; never ask them to press anything to start it.", nil
}

// claimStart takes the turn's one start at once for the plan id, false where
// another plan took it: one question starts one plan, so a second plan the
// same answer asks to run waits for the person's press (ADR-0186).
func (t *turn) claimStart(id uuid.UUID) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.runs != uuid.Nil && t.runs != id {
		return false
	}
	t.runs = id
	return true
}

// releaseStart gives back the start the plan id took and did not use.
func (t *turn) releaseStart(id uuid.UUID) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.runs == id {
		t.runs = uuid.Nil
	}
}
