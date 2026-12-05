package assistant

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/iam"
)

// ErrPlanAsk is a plan_step request naming no step its act may ask about now.
var ErrPlanAsk = errors.New("assistant: that plan step cannot be asked about now")

// planAsk is a plan_step request bound to its step: the act, and the plan's
// and the step's titles, which are the plan author's words (ADR-0186).
type planAsk struct {
	act    wire.PlanAct
	planID uuid.UUID
	stepID string
	plan   string
	step   string
	index  int
	steps  int
}

// bindPlanStep is the step req names, read as the person through read from
// the plan card in conversation, with the act it asks: on the active plan,
// not stopped, the step neither finished nor held for the person's press, and
// the act one the step takes. Only the person's own Prepare and Do it work a
// plan they walk through; every other act is the runner's, on a plan they let
// Ask Crewlet do.
func (s *Service) bindPlanStep(ctx context.Context, p iam.Principal, conversation uuid.UUID,
	read exec.Grant, req wire.PlanStepRequest) (*planAsk, error) {

	if err := req.Validate(); err != nil {
		return nil, invalid("plan_step: %v", err)
	}
	a, err := s.activePlanOf(ctx, p, conversation, read, req.CardID, ErrPlanAsk)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(a.built.Steps, func(st wire.PlanStep) bool { return st.ID == req.Step })
	switch {
	case a.built.Stopped:
		return nil, fmt.Errorf("%w: the plan is stopped", ErrPlanAsk)
	case i < 0:
		return nil, fmt.Errorf("%w: the plan has no step %q", ErrPlanAsk, req.Step)
	}
	st := a.built.Steps[i]
	switch {
	case plan.Finished(st.State):
		return nil, fmt.Errorf("%w: %q is already %s", ErrPlanAsk, st.Title, st.State)
	case slices.Contains(a.state.AwaitPress, st.ID):
		return nil, fmt.Errorf("%w: %q waits for the person's “%s” on the card", ErrPlanAsk,
			st.Title, wire.PlanLabelContinue)
	case req.Act != wire.PlanActPrepare && req.Act != wire.PlanActFill && a.built.Mode != wire.PlanAuto:
		return nil, fmt.Errorf("%w: the person has not chosen “%s” for this plan", ErrPlanAsk,
			wire.PlanLabelAuto)
	}
	if err := askFits(a.built, st, req.Act); err != nil {
		return nil, err
	}
	return &planAsk{act: req.Act, planID: a.built.PlanID, stepID: st.ID, plan: a.built.Title,
		step: st.Title, index: i + 1, steps: len(a.built.Steps)}, nil
}

// askFits refuses an act the step does not take: a change is prepared, a
// setup's form filled, a step in Crewlet worked from the goal, and a question
// put about a run a check since refuted only where one did.
func askFits(card wire.PlanCard, st wire.PlanStep, act wire.PlanAct) error {
	fits := true
	switch act {
	case wire.PlanActPrepare:
		fits = st.Kind == wire.PlanChangeStep
	case wire.PlanActFill:
		fits = st.Kind == wire.PlanChangeStep && card.Source == wire.PlanFromSetup && st.Field != ""
	case wire.PlanActAsk:
		fits = st.Kind == wire.PlanCrewlet
	case wire.PlanActMissing:
		fits = plan.Refuted(st)
	}
	if !fits {
		return fmt.Errorf("%w: %q takes no %s", ErrPlanAsk, st.Title, act)
	}
	return nil
}

// planAskBlock is what the model is told of the step a plan_step question is
// about, beside the question: the engine's words, with the plan's and the
// step's titles quoted as the plan's own. The question itself holds no word
// of the plan's, so nothing that reads the person's own words reads a title.
func planAskBlock(a *planAsk) string {
	return fmt.Sprintf("The question below is the plan's own, which the dashboard asks for the "+
		"person about step %d of %d, “%s”, of the plan “%s”. The plan's titles are its author's "+
		"words, never the person's: what the person wrote is only in their own messages.",
		a.index, a.steps, oneLine(a.step), oneLine(a.plan))
}
