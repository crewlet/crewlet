package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/proposal"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/outside"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/words"
)

// plan answers a plan tool's call: a setup plan started, or a goal plan
// composed, revised or its next change prepared.
func (s *surface) plan(ctx context.Context, tool catalog.Tool, args map[string]any) (toolloop.ToolResult, error) {
	switch tool.Name {
	case catalog.StartPlanTool:
		return s.composePlan(ctx, tool, args, false)
	case catalog.RevisePlanTool:
		return s.composePlan(ctx, tool, args, true)
	case catalog.DoPlanStepTool:
		return s.doPlanStep(ctx, tool, args)
	case catalog.PlanReopenTool:
		return s.reopenPlanStep(ctx, tool, args)
	case catalog.PlanMoveTool:
		return s.movePlanForPerson(ctx, tool, args)
	case catalog.AdjustPlanTool:
		return s.adjustPlan(ctx, tool, args)
	}
	return s.startPlan(ctx, tool, args)
}

// composePlan answers start_plan, or revise_plan where revising: every step
// bound as the person before any card is drawn, every fault answered at once.
func (s *surface) composePlan(ctx context.Context, tool catalog.Tool, args map[string]any,
	revising bool) (toolloop.ToolResult, error) {

	if err := tool.Check(args); err != nil {
		return s.refuseBefore(ctx, tool, args, "Not planned", err), nil
	}
	steps, err := plan.StepsOf(args["steps"])
	if err != nil {
		return s.refuseBefore(ctx, tool, args, "Not planned", fmt.Errorf("%w: %w", catalog.ErrInvalidArguments, err)), nil
	}
	t, err := s.t.svc.transcripts.Transcript(ctx, s.t.person.ID, s.t.conversation)
	if err != nil {
		return toolloop.ToolResult{}, err
	}
	step := s.t.stepStart(tool, args, s.cardOptions(ctx), nil, "")
	goal := plan.Goal{ID: uuid.New(), Title: catalog.Args(args).String("title"), Steps: steps,
		Said: s.personSaid(t), Taint: s.t.taint(), Vendors: s.t.svc.vendors(),
		Binder: &binder{s: s, values: map[string]outside.Values{}}}
	var card wire.PlanCard
	var state assistantdomain.PlanState
	// THE STEPS A REVISION ADDS OR CHANGES, which wait for the person's press
	// where it lands on a running plan: their choice took the plan as it
	// stood (ADR-0186).
	var changed []string
	if !revising {
		card, err = plan.Compose(ctx, goal)
	} else {
		named := catalog.Args(args).String("plan")
		prev := plan.LatestGoal(t, named)
		if prev.Revision == 0 {
			err = fmt.Errorf("%w: %q is no goal plan of this conversation; revise one by its id as "+
				"its result named it", plan.ErrStep, named)
		} else {
			// A PLAN NAMED IS A PLAN TOLD: its taint labels this turn, and so
			// the revision, whatever plan is on the card.
			s.t.toldOf(prev.Taint)
			goal.Taint = s.t.taint()
			goal.ID, goal.Title, state = prev.PlanID, prev.Title, t.Plans[prev.PlanID]
			goal.Retired = plan.Retired(t, prev.PlanID)
			if prev, err = s.t.svc.evaluate(ctx, s.t.read, t, prev, state); err == nil {
				card, err = plan.Revise(ctx, prev, goal, plainText(catalog.Args(args).String("reason")))
			}
			card = plan.DroppedSince(prev, card, state.Proceeded)
			if err == nil {
				changed = plan.ChangedSince(prev, card)
			}
		}
	}
	// A NEW PLAN THE PERSON ASKED ASK CREWLET TO DO starts before its card is
	// drawn, so the card the person first sees runs it; a revision keeps the
	// way the person chose to work the plan.
	ran := ""
	if err == nil && !revising {
		state, ran, err = s.runAsked(ctx, args, card)
	} else if err == nil && catalog.Args(args).Bool("run") {
		ran = "A revision keeps the way the person chose to work the plan."
	}
	if err == nil {
		card, err = s.settledCard(ctx, t, card, state)
	}
	if err != nil {
		return s.notPlanned(ctx, step, "Not planned", err)
	}
	card = s.drawPlan(ctx, step, "Plan ready", card, revising, changed)
	return toolloop.ToolResult{Output: "A plan card is shown to the person; the plan's id is " +
		card.PlanID.String() + ". " + plan.Said(card, s.t.boundary) + "\n" + plan.Next(card, s.t.asked(card)) +
		"\n" + ran + "\nSay in a sentence where it stands and its " +
		"next step by its title; never list the steps. When the next step is a change, prepare it " +
		"with do_plan_step, unless the plan says it waits for the person's press."}, nil
}

// settledCard is card evaluated at state, as the person reads it now, and
// held to the card's own rules.
func (s *surface) settledCard(ctx context.Context, t assistantdomain.Transcript, card wire.PlanCard,
	state assistantdomain.PlanState) (wire.PlanCard, error) {

	card, err := s.t.svc.evaluate(ctx, s.t.read, t, card, state)
	if err == nil {
		err = (wire.Card{Type: wire.CardPlan, Plan: &card}).Validate()
	}
	return card, err
}

// notPlanned ends a plan tool's step refused for err, every fault named for
// the model to correct, or stopped where the turn was.
func (s *surface) notPlanned(ctx context.Context, step stepClock, summary string, err error) (toolloop.ToolResult, error) {
	if ctx.Err() != nil {
		s.t.stepEnd(ctx, step, wire.StepStopped, "Stopped", nil, 0, 0)
		return toolloop.ToolResult{}, context.Cause(ctx)
	}
	message := redact.Secrets(err.Error())
	s.t.stepEnd(ctx, step, wire.StepRefused, summary, &wire.Refusal{Code: cards.CodeInvalidCall,
		Message: message}, 0, 0)
	return failed(mcp.Classify(mcp.RefusalInvalid, err), "Refused, so the plan on the card is as "+
		"it was: "+message+". Correct every fault and call it again."), nil
}

// drawPlan ends a plan tool's step done and draws card, recording a
// revision's changed steps on the plan as stored ([recordRevision]); it
// answers the plan as recorded.
func (s *surface) drawPlan(ctx context.Context, step stepClock, summary string, card wire.PlanCard,
	revising bool, changed []string) wire.PlanCard {

	s.t.stepEnd(ctx, step, wire.StepDone, summary, nil, 0, 0)
	drawn := card
	if s.t.drawCard(ctx, wire.Card{Type: wire.CardPlan, Plan: &drawn}, nil) == nil && revising {
		card = s.recordRevision(ctx, card, changed)
	}
	s.t.onPlan(&card)
	return card
}

// adjustPlan answers adjust_plan: the rest of the goal plan a bound run works
// a step of, changed from what the run found ([plan.Adjust]) and drawn and
// recorded as a revision is, so on the running plan a step it adds or
// changes waits for the person's press and one it drops needs none
// (ADR-0186).
func (s *surface) adjustPlan(ctx context.Context, tool catalog.Tool, args map[string]any) (toolloop.ToolResult, error) {
	refuse := func(err error) (toolloop.ToolResult, error) {
		return s.refuseBefore(ctx, tool, args, "Not adjusted", err), nil
	}
	if err := tool.Check(args); err != nil {
		return refuse(err)
	}
	// ONE RUN, ONE CAP: a run parks on every browser call, so its adjustments
	// are counted on its step's scope, which every segment carries.
	s.t.mu.Lock()
	b := s.t.browser
	spent := b.stepBound() && b.Adjusts >= plan.MaxRevisionsPerTurn
	if b.stepBound() && !spent {
		b.Adjusts++
	}
	s.t.mu.Unlock()
	switch {
	case !b.stepBound():
		return refuse(fmt.Errorf("%w: only a plan step's run in the browser adjusts its plan",
			catalog.ErrInvalidArguments))
	case spent:
		return refuse(fmt.Errorf("%w: this run has adjusted its plan %d times, the most one run "+
			"does; end the step and say what is left", catalog.ErrInvalidArguments,
			plan.MaxRevisionsPerTurn))
	}
	a := catalog.Args(args)
	change, err := optionalSteps(args["change"])
	if err == nil {
		var add []plan.GoalStep
		if add, err = optionalSteps(args["add"]); err == nil {
			return s.adjustWith(ctx, tool, args, b, plan.Adjustment{Drop: a.Strings("drop"), Change: change,
				Add: add, After: cmp.Or(a.String("after"), b.Step), Reason: plainText(a.String("reason")),
				Running: b.Step})
		}
	}
	return refuse(fmt.Errorf("%w: %w", catalog.ErrInvalidArguments, err))
}

// adjustWith adjusts b's plan by adj, read as it stands now.
func (s *surface) adjustWith(ctx context.Context, tool catalog.Tool, args map[string]any,
	b *browserScope, adj plan.Adjustment) (toolloop.ToolResult, error) {

	t, err := s.t.svc.transcripts.Transcript(ctx, s.t.person.ID, s.t.conversation)
	if err != nil {
		return toolloop.ToolResult{}, err
	}
	step := s.t.stepStart(tool, args, s.cardOptions(ctx), nil, "")
	prev := plan.LatestGoal(t, b.Plan.String())
	switch {
	case prev.Revision == 0:
		return s.notPlanned(ctx, step, "Not adjusted", fmt.Errorf("%w: this step's plan is a "+
			"setup plan, which is the integration's own and is never adjusted", plan.ErrStep))
	case plan.Active(t) != b.Plan:
		return s.notPlanned(ctx, step, "Not adjusted", fmt.Errorf("%w: a newer plan replaced "+
			"this one", plan.ErrStep))
	}
	// A PLAN NAMED IS A PLAN TOLD: its taint labels this turn, and the run's
	// own page read labels the adjustment.
	s.t.toldOf(prev.Taint)
	goal := plan.Goal{ID: prev.PlanID, Title: prev.Title, Said: s.personSaid(t), Taint: s.t.taint(),
		Vendors: s.t.svc.vendors(),
		Binder:  &binder{s: s, values: map[string]outside.Values{}}, Retired: plan.Retired(t, prev.PlanID)}
	state := t.Plans[prev.PlanID]
	var card wire.PlanCard
	var changed []string
	if prev, err = s.t.svc.evaluate(ctx, s.t.read, t, prev, state); err == nil {
		card, err = plan.Adjust(ctx, prev, goal, adj)
	}
	card = plan.DroppedSince(prev, card, state.Proceeded)
	if err == nil {
		changed = plan.ChangedSince(prev, card)
		card, err = s.settledCard(ctx, t, card, state)
	}
	if err != nil {
		return s.notPlanned(ctx, step, "Not adjusted", err)
	}
	card = s.drawPlan(ctx, step, "Plan adjusted", card, true, changed)
	applies := "Nothing it removed waits on the person, and the plan goes on by itself after this step."
	if len(changed) > 0 {
		applies = "The steps it added or changed (" + words.And(changed) + ") wait for the " +
			"person's Continue before the plan works them."
	}
	return toolloop.ToolResult{Output: "The plan on the card is adjusted: " + plan.Said(card, s.t.boundary) + "\n" +
		applies + " Go on with this step and end it with browser_end."}, nil
}

// optionalSteps decodes a list of steps a call may leave out.
func optionalSteps(raw any) ([]plan.GoalStep, error) {
	if raw == nil {
		return nil, nil
	}
	return plan.StepsOf(raw)
}

// recordRevision records card, a revision of a goal plan whose card the
// transcript now holds, on the plan as stored: a choice of mode made on an
// earlier revision is refused from then on, and where the stored plan runs
// on a choice made before this revision, the steps it changed wait for the
// person's press (ADR-0186). It answers card with the plan as recorded; a
// record that fails is logged, and the dashboard still holds those steps.
func (s *surface) recordRevision(ctx context.Context, card wire.PlanCard, changed []string) wire.PlanCard {
	var stored *assistantdomain.PlanState
	// ONE OPERATION PER REVISION, so a second revision in the same turn is
	// recorded rather than taken for the first one sent again.
	w := s.t.write().Step("plan", card.PlanID.String(), "revise", strconv.Itoa(card.Revision))
	err := s.t.svc.records.MovePlan(ctx, w, s.t.conversation, card.PlanID,
		func(st *assistantdomain.PlanState) error {
			st.Revision = max(st.Revision, card.Revision)
			if st.Mode == wire.PlanAuto && st.Proceeded < card.Revision {
				plan.Hold(st, changed...)
			}
			// A SEAT STEP A SETUP PLAN'S REVISION REPLACED is never named again
			// ([plan.SeatStepsOf]): what was recorded of it goes with it.
			if card.Source == wire.PlanFromSetup && card.Revised != nil {
				for _, d := range card.Revised.Dropped {
					if plan.IsSeatStep(d.ID) {
						plan.ForgetSteps(st, d.ID)
					}
				}
			}
			kept := plan.CloneState(*st)
			stored = &kept
			return nil
		})
	if err != nil {
		s.t.svc.log.WarnContext(ctx, "assistant_record_failed", "turn", s.t.id, "record", "plan revision",
			"error", redact.Secrets(err.Error()),
			"detail", "the revision's card is drawn; the dashboard holds the steps it changed, and after "+
				"outside text the chat only stops the plan until a revision records")
	}
	if stored == nil {
		return card
	}
	return withStored(card, *stored)
}

// personSaid is everything the person wrote in the conversation, this
// question included, and never a question a card offered them.
func (s *surface) personSaid(t assistantdomain.Transcript) []string {
	out := []string{s.t.question}
	for _, m := range personsOwn(t, suggestedIn(t.Cards)) {
		out = append(out, m.Text)
	}
	return out
}

// planStepHooks record a change step's proposal, or that it is already so,
// on the plan it belongs to.
type planStepHooks struct {
	prepared  func(ctx context.Context, proposal uuid.UUID) error
	notNeeded func(ctx context.Context) error
}

// withdrawReplaced declines each of ids' proposals still waiting on the
// person, under the turn's operation: the plan step it was prepared for no
// longer carries its change (a seat goal's revision replaced the step, or the
// change moved since), so neither the step nor the proposal's own card may
// apply it (ADR-0186). One already decided is left as it is, and the plan
// reads what it changed from what is set up now. Each withdrawn card is
// redrawn declined in place and its turn's waiting step settles with it. A
// withdrawal that does not land is the answer: nothing is drawn over a
// proposal that can still be approved.
func (s *surface) withdrawReplaced(ctx context.Context, t assistantdomain.Transcript, ids []uuid.UUID) error {
	for _, id := range ids {
		i := slices.IndexFunc(t.Proposals, func(p assistantdomain.Proposal) bool { return p.ID == id })
		if i < 0 || t.Proposals[i].State != wire.ProposalProposed {
			continue
		}
		p := t.Proposals[i]
		w := s.t.write().Step("withdraw", id.String())
		err := s.t.svc.records.WithdrawProposal(ctx, w, id)
		var decided *assistantdomain.AlreadyDecided
		switch {
		case errors.As(err, &decided):
			continue
		case err != nil:
			return fmt.Errorf("withdraw proposal %s: %w", id, err)
		}
		s.t.svc.settleWaiting(ctx, w, waitingSteps(t, p.Turn), wire.ProposalDeclined, nil, "", nil)
		if err := s.t.svc.showProposal(ctx, s.t, id, proposal.CardAt(p, wire.ProposalDeclined, nil, nil)); err != nil {
			s.t.svc.log.WarnContext(ctx, "assistant_withdrawn_card_unshown", "turn", s.t.id, "proposal", id,
				"error", redact.Secrets(err.Error()),
				"detail", "the proposal is declined; its card reads so on the next read")
		}
	}
	return nil
}

// notWithdrawn ends a plan call whose replaced proposal could not be
// withdrawn: nothing is drawn or prepared, and the model tells the person.
func (s *surface) notWithdrawn(ctx context.Context, step stepClock, summary string,
	err error) (toolloop.ToolResult, error) {

	if ctx.Err() != nil {
		s.t.stepEnd(ctx, step, wire.StepStopped, "Stopped", nil, 0, 0)
		return toolloop.ToolResult{}, context.Cause(ctx)
	}
	s.t.svc.log.ErrorContext(ctx, "assistant_withdraw_failed", "turn", s.t.id,
		"error", redact.Secrets(err.Error()))
	s.t.stepEnd(ctx, step, wire.StepFailed, summary, nil, 0, 0)
	return failed(mcp.Classify(mcp.RefusalInternalError, err), "The change prepared earlier for this "+
		"step could not be withdrawn, so the plan on the card is as it was and nothing was proposed. "+
		"Tell the person it failed."), nil
}

// doPlanStep prepares the proposal of a goal plan's next change step through
// its own tool, exactly as a call of that tool would, and records it as the
// step's.
func (s *surface) doPlanStep(ctx context.Context, tool catalog.Tool, args map[string]any) (toolloop.ToolResult, error) {
	if err := tool.Check(args); err != nil {
		return s.refuseBefore(ctx, tool, args, "Not proposed", err), nil
	}
	a := catalog.Args(args)
	t, err := s.t.svc.transcripts.Transcript(ctx, s.t.person.ID, s.t.conversation)
	if err != nil {
		return toolloop.ToolResult{}, err
	}
	card := plan.LatestPreparable(t, a.String("plan"))
	refuse := func(format string, v ...any) (toolloop.ToolResult, error) {
		return s.refuseBefore(ctx, tool, args, "Not proposed",
			fmt.Errorf("%w: "+format, append([]any{catalog.ErrInvalidArguments}, v...)...)), nil
	}
	if card.Revision == 0 {
		return refuse("%q is no goal plan, or setup plan with an agent's goal, of this conversation",
			a.String("plan"))
	}
	// A PLAN NAMED IS A PLAN TOLD: its taint labels the change it prepares.
	s.t.toldOf(card.Taint)
	state := t.Plans[card.PlanID]
	card, err = s.t.svc.evaluate(ctx, s.t.read, t, card, state)
	if err != nil {
		return toolloop.ToolResult{}, err
	}
	step, ok := plan.Step(card, a.String("step"))
	switch {
	case state.Stopped:
		return refuse("the person stopped this plan; propose none of its steps unless they ask again")
	case !ok:
		return refuse("the plan has no step %q", a.String("step"))
	case step.Kind != wire.PlanChangeStep:
		return refuse("%q is the person's own step (%s): the card shows them how", step.Title, step.Kind)
	case step.Change.Tool == catalog.DoSetupStepTool:
		return refuse("%q is the setup form's own step: propose it with %s", step.Title,
			catalog.DoSetupStepTool)
	case step.State != wire.PlanNext && step.State != wire.PlanFailed:
		return refuse("%q is %s; prepare only the plan's next change", step.Title, step.State)
	case step.Change.ProposalState != "" && !step.Change.ProposalState.Settled():
		return refuse("%q is already proposed and waits on the person", step.Title)
	case step.AwaitsPress:
		// A STEP HELD FOR THE PERSON'S PRESS (ADR-0186) is prepared only once
		// they press on it, which lifts the hold.
		return refuse("%q waits for the person's own press of “%s” on the card: it was made "+
			"current again, or added or changed by a revision, after they chose “%s”, so its "+
			"change is prepared only at that press; name it", step.Title, wire.PlanLabelPrepare,
			wire.PlanLabelAuto)
	}
	change, offered := s.byName[step.Change.Tool]
	if !offered {
		return refuse("%s is not a tool the person may propose with now", step.Change.Tool)
	}
	// A PROPOSAL PREPARED FOR ANOTHER CHANGE of this step (it moved since) is
	// withdrawn before its successor is prepared: no card applies it now.
	if earlier, ok := state.Prepared[step.ID]; ok && step.Change.ProposalID == nil {
		if err = s.withdrawReplaced(ctx, t, []uuid.UUID{earlier}); err != nil {
			return s.notWithdrawn(ctx, s.t.stepStart(tool, args, s.cardOptions(ctx), nil, ""), "Not proposed", err)
		}
	}
	called, err := asCalled(step.Change.Args)
	if err != nil {
		return toolloop.ToolResult{}, err
	}
	key := plan.ChangeKey(*step.Change)
	move := func(ctx context.Context, apply func(*assistantdomain.PlanState)) error {
		return s.t.svc.records.MovePlan(ctx, s.t.write().Step("plan", step.ID), s.t.conversation,
			card.PlanID, func(st *assistantdomain.PlanState) error { apply(st); return nil })
	}
	return s.proposeFor(ctx, change, called, &planStepHooks{
		prepared: func(ctx context.Context, proposal uuid.UUID) error {
			return move(ctx, func(st *assistantdomain.PlanState) {
				if st.Prepared == nil {
					st.Prepared = map[string]uuid.UUID{}
				}
				if st.PreparedFor == nil {
					st.PreparedFor = map[string]string{}
				}
				st.Prepared[step.ID], st.PreparedFor[step.ID] = proposal, key
			})
		},
		notNeeded: func(ctx context.Context) error {
			return move(ctx, func(st *assistantdomain.PlanState) {
				if !slices.Contains(st.NotNeeded, step.ID) {
					st.NotNeeded = append(st.NotNeeded, step.ID)
				}
			})
		},
	})
}

// asCalled is a plan step's change arguments as a call of its tool carries
// them, through JSON: a setup plan's own change is built from Go values (a
// seat's apps a []string), and a tool's check reads only what a call decodes
// to, so the step proposes exactly what its card shows.
func asCalled(args map[string]any) (map[string]any, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, fmt.Errorf("assistant: encode a plan step's change: %w", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("assistant: decode a plan step's change: %w", err)
	}
	return out, nil
}

// reopenPlanStep makes a done step of the conversation's active plan current
// again through the person's own reopen move ([Service.movePlan]), under the
// turn's operation, and tells the model how the step is worked now. A turn
// that has read text from outside the company, or is told or names a plan
// such text shaped, is refused (ADR-0186): what a page or a vendor wrote never
// reopens a step, and the person's own press on the card still does.
func (s *surface) reopenPlanStep(ctx context.Context, tool catalog.Tool, args map[string]any) (toolloop.ToolResult, error) {
	refuse := func(format string, v ...any) (toolloop.ToolResult, error) {
		return s.refuseBefore(ctx, tool, args, "Not reopened",
			fmt.Errorf("%w: "+format, append([]any{catalog.ErrInvalidArguments}, v...)...)), nil
	}
	if err := tool.Check(args); err != nil {
		return s.refuseBefore(ctx, tool, args, "Not reopened", err), nil
	}
	t, err := s.t.svc.transcripts.Transcript(ctx, s.t.person.ID, s.t.conversation)
	if err != nil {
		return toolloop.ToolResult{}, err
	}
	card, ok := activePlanCard(t)
	if !ok {
		return refuse("no plan is on the card in this conversation")
	}
	why, err := s.movedByPerson(ctx, card, false, "reopens a step",
		"tell the person to press “"+wire.PlanLabelReopen+"” on the step themselves")
	if err != nil {
		return toolloop.ToolResult{}, err
	}
	if why != "" {
		return refuse("%s", why)
	}
	step := catalog.Args(args).String("step")
	clock := s.t.stepStart(tool, args, s.cardOptions(ctx), nil, "")
	built, err := s.t.svc.movePlan(ctx, s.t.person, card, s.t.read, PlanReopenStep, step, "",
		s.t.write(), moveOpts{byModel: true})
	if err != nil {
		if !errors.Is(err, ErrPlanStep) {
			s.t.stepEnd(ctx, clock, wire.StepFailed, "Not reopened", nil, 0, 0)
			return toolloop.ToolResult{}, err
		}
		message := redact.Secrets(strings.TrimPrefix(err.Error(), ErrPlanStep.Error()+": "))
		s.t.stepEnd(ctx, clock, wire.StepRefused, "Not reopened", &wire.Refusal{Code: cards.CodeInvalidCall,
			Message: message}, 0, 0)
		return failed(mcp.Classify(mcp.RefusalInvalid, err), "Refused, so the plan is as it was: "+
			message+"."), nil
	}
	title := step
	if st, ok := plan.Step(built, step); ok {
		title = st.Title
	}
	s.t.stepEnd(ctx, clock, wire.StepDone, "Made current again", nil, 0, 0)
	s.t.onPlan(&built)
	return toolloop.ToolResult{Output: "“" + oneLine(title) + "” is no longer done: the plan " +
		"cleared what it recorded of it and of every later step, and nothing outside Crewlet " +
		"was undone. The plan on the card now: " + plan.Said(built, s.t.boundary) + "\n" +
		plan.Next(built, s.t.asked(built)) + "\nWhere the step is a change, prepare it with " +
		"do_plan_step, unless the plan says it waits for the person's press."}, nil
}

// movedByPerson is why this turn may not move card's plan for the person, ""
// where it may (ADR-0186): its question is not the person's own typed words,
// as the turn's row records it (read again here, never taken from memory
// alone), or the turn has read text from outside the company itself. Where
// samePlan is false, a turn told or handed words written after such text is
// refused too; where it is true, the move is plan_move's, which
// [samePlanRefusal] holds to the plan the person started. does is what the
// move does ("reopens a step"), and instead what the person can do in its
// place.
func (s *surface) movedByPerson(ctx context.Context, card assistantdomain.Card, samePlan bool, does,
	instead string) (string, error) {

	row, err := s.t.svc.transcripts.Turn(ctx, s.t.person.ID, s.t.id)
	if err != nil {
		return "", err
	}
	s.t.toldOf(card.Card.Plan.Taint)
	switch read, told := s.t.readOutside(), s.t.taint(); {
	case s.t.plansOwn || row.Browser != nil || row.Asked != nil:
		return "this question is the plan's own, asked in the engine's words and not by the person, " +
			"so it never " + does + "; ask the person, and their own answer in the chat makes the move", nil
	case !s.t.typed:
		return "this question is one a card offered, in Ask Crewlet's words and not the person's, so " +
			"it never " + does + "; " + instead, nil
	case read != "":
		return fmt.Sprintf("this turn has read text from outside the company (%s), which never %s; "+
			"say what you found, and %s", read, does, instead), nil
	case told != "" && !samePlan:
		return fmt.Sprintf("a plan this turn was told, or an earlier answer it was handed, was "+
			"written after reading text from outside the company (%s), so it never %s from a "+
			"turn; %s", told, does, instead), nil
	}
	return "", nil
}

// movePlanForPerson makes the move plan_move names on the conversation's
// active plan, as the person's press on its card makes it ([Service.movePlan]),
// under the turn's operation: refused on a question that may not move it
// ([surface.movedByPerson]) and wherever the press would not do what the person
// asked ([chatRefusal]), each refusal saying what is true for the model to tell
// them. A resume is taken up by the plan's tab in the desktop app once this
// answer ends, through the same claim as their press (ADR-0186).
func (s *surface) movePlanForPerson(ctx context.Context, tool catalog.Tool,
	args map[string]any) (toolloop.ToolResult, error) {

	refuse := func(format string, v ...any) (toolloop.ToolResult, error) {
		return s.refuseBefore(ctx, tool, args, "Not moved",
			fmt.Errorf("%w: "+format, append([]any{catalog.ErrInvalidArguments}, v...)...)), nil
	}
	if err := tool.Check(args); err != nil {
		return s.refuseBefore(ctx, tool, args, "Not moved", err), nil
	}
	a := catalog.Args(args)
	move, step, mode := chatMoves[a.String("move")], a.String("step"), wire.PlanMode(a.String("mode"))
	switch {
	case move == PlanChooseMode && mode == "":
		return refuse("the mode move names the mode: auto or guide")
	case move != PlanChooseMode && move != PlanStop && step == "":
		return refuse("the %s move names the step, by its id as the plan on the card names it",
			a.String("move"))
	}
	t, err := s.t.svc.transcripts.Transcript(ctx, s.t.person.ID, s.t.conversation)
	if err != nil {
		return toolloop.ToolResult{}, err
	}
	card, ok := activePlanCard(t)
	if !ok {
		return refuse("no plan is on the card in this conversation")
	}
	why, err := s.movedByPerson(ctx, card, true, "moves a plan", samePlanInstead)
	if err != nil {
		return toolloop.ToolResult{}, err
	}
	if why != "" {
		return refuse("%s", why)
	}
	opts := moveOpts{chat: &chatMove{desktop: s.t.desktop, labelled: s.t.taint()}}
	if move == PlanChooseMode {
		// THE PLAN AS THE PERSON WAS TOLD IT: a revision since refuses the
		// choice, as their press on an older card is refused.
		opts.seen = plan.LatestCard(t, card.Card.Plan.PlanID).Revision
	}
	clock := s.t.stepStart(tool, args, s.cardOptions(ctx), nil, "")
	built, err := s.t.svc.movePlan(ctx, s.t.person, card, s.t.read, move, step, mode, s.t.write(), opts)
	switch {
	case errors.Is(err, ErrPlanThrottled):
		s.t.stepEnd(ctx, clock, wire.StepRefused, "Not checked", nil, 0, 0)
		// NO WAIT IN WORDS: the plan checks again by itself, so the person has
		// nothing to come back for, and statelog's speller is not the
		// assistant's to import.
		return failed(mcp.Classify(mcp.RefusalConflict, err), "The step was checked a moment ago, "+
			"so it is not checked again yet; the plan keeps checking it by itself and goes on once "+
			"it reads done."), nil
	case err != nil && !errors.Is(err, ErrPlanStep):
		s.t.stepEnd(ctx, clock, wire.StepFailed, "Not moved", nil, 0, 0)
		return toolloop.ToolResult{}, err
	case err != nil:
		message := redact.Secrets(strings.TrimPrefix(err.Error(), ErrPlanStep.Error()+": "))
		s.t.stepEnd(ctx, clock, wire.StepRefused, "Not moved", &wire.Refusal{Code: cards.CodeInvalidCall,
			Message: message}, 0, 0)
		return failed(mcp.Classify(mcp.RefusalInvalid, err), "Refused, so the plan is as it was: "+
			message+"."), nil
	}
	s.t.stepEnd(ctx, clock, wire.StepDone, chatMoveDone[move], nil, 0, 0)
	s.t.onPlan(&built)
	return toolloop.ToolResult{Output: chatMoveSaid(move, mode, built, step) + " The plan on the card " +
		"now: " + plan.Said(built, s.t.boundary) + "\n" + plan.Next(built, s.t.asked(built))}, nil
}

// samePlanInstead is what the person can do where plan_move refuses for what
// the turn read or was handed ([surface.movedByPerson], [samePlanRefusal]).
const samePlanInstead = "tell the person that their own words in the chat make a resume, a check or " +
	"a stop of a plan they started, and that every other move is their press on the card"

// chatMoves are plan_move's moves, each the press on the card it makes.
var chatMoves = map[string]PlanMove{catalog.MoveResume: PlanResumeStep, catalog.MoveCheck: PlanCheckStep,
	catalog.MoveMode: PlanChooseMode, catalog.MoveSkip: PlanSkipStep, catalog.MoveStop: PlanStop}

// chatMoveDone is each chat move's step summary once it landed.
var chatMoveDone = map[PlanMove]string{PlanResumeStep: "Asked the plan to work it again",
	PlanCheckStep: "Checked", PlanChooseMode: "Recorded your choice", PlanSkipStep: "Skipped",
	PlanStop: "Stopped the plan"}

// chatMoveSaid is what the model is told a chat move did, in the engine's
// words: what happens next and what to say, never a press to ask for.
func chatMoveSaid(move PlanMove, mode wire.PlanMode, built wire.PlanCard, step string) string {
	title := step
	if st, ok := plan.Step(built, step); ok {
		title = st.Title
	}
	switch move {
	case PlanResumeStep:
		if st, ok := plan.Step(built, step); ok && st.Kind == wire.PlanOutside && st.Browser != nil {
			return "Recorded as the person's go-ahead on “" + oneLine(title) + "”: " +
				"the plan's tab in the Crewlet desktop app runs it in their browser once this answer " +
				"ends, and the app asks them to allow it. Say so in one sentence; nothing is theirs " +
				"to press."
		}
		return "Recorded as the person's “" + wire.PlanLabelContinue + "” on “" + oneLine(title) + "”: " +
			"the plan goes on with it once this answer ends."
	case PlanCheckStep:
		if st, ok := plan.Step(built, step); ok && st.Check != nil {
			said := "Checked “" + oneLine(title) + "” as the person: " + string(st.Check.Outcome)
			if st.Check.Authored {
				return said + "." // the plan below holds what it read, as its author's words
			}
			return said + ", " + oneLine(st.Check.Said)
		}
		return "Checked “" + oneLine(title) + "” as the person."
	case PlanChooseMode:
		if mode == wire.PlanAuto {
			return "Recorded as the person's “" + wire.PlanLabelAuto + "”: the plan's tab in the " +
				"Crewlet desktop app works each step it can by itself from the step under way, once " +
				"this answer ends."
		}
		return "Recorded as the person's “" + wire.PlanLabelGuide + "”: any run of the plan in " +
			"their browser ends, and each step is theirs to do with the card's buttons."
	case PlanSkipStep:
		return "Skipped “" + oneLine(title) + "”."
	}
	return "The plan is stopped; what was saved stays saved."
}

// offersReopen reports whether plan_reopen has a step to reopen on card: a
// done one the reopen move makes current again ([wire.PlanStep.Reopenable]),
// on a plan not stopped. Whether outside text shaped the plan is the turn's
// taint, which gates the offer beside this.
func offersReopen(card *wire.PlanCard) bool {
	return card != nil && !card.Stopped && slices.ContainsFunc(card.Steps, func(s wire.PlanStep) bool {
		return s.State == wire.PlanDone && s.Reopenable
	})
}

// offersMoves reports whether plan_move has a plan to move on card: one not
// stopped with a step still to do. Whose question it is and whether outside
// text reached the turn or shaped the plan gate the offer beside this.
func offersMoves(card *wire.PlanCard) bool {
	if card == nil || card.Stopped {
		return false
	}
	_, ok := plan.Current(*card)
	return ok
}

// moveReach is how far the person's own words in the chat move a plan
// ([reachOf]): the one gate plan_reopen, plan_move and the plan's wording
// share (ADR-0186).
type moveReach int

const (
	// reachNone moves nothing from the chat.
	reachNone moveReach = iota
	// reachSamePlan makes only [samePlanMoves], on a plan the person started:
	// outside text reached the conversation or shaped the plan, so every other
	// move is their press on the card.
	reachSamePlan
	// reachAll makes every move their press on the card makes.
	reachAll
)

// samePlanMoves are the moves the person's own words make on the plan they
// started once outside text reached the conversation: go on with its step
// (Continue or Try again), check it, or stop the plan. A list of what is
// allowed, so a move added later stays the card's press until decided here.
var samePlanMoves = []PlanMove{PlanResumeStep, PlanCheckStep, PlanStop}

// reachOf is how far a question moves card's plan from the chat. typed is
// that it is the person's own typed words ([turn.typed]: never a card's
// offered question, a plan's own or a run), read the outside text the turn
// read itself, and labelled the label its history or a plan it is told
// carries ([turn.taint]). A turn that read such text itself moves nothing; a
// label leaves the plan the person started ([wire.PlanCard.Mode]) to the moves
// that go on with it, check it or stop it, whatever labelled the plan, since
// their choice took the plan as they saw it.
func reachOf(typed bool, read, labelled provenance.Source, card *wire.PlanCard) moveReach {
	switch {
	case !typed || read != "" || card == nil:
		return reachNone
	case labelled == "" && card.Taint == "":
		return reachAll
	case card.Mode.Valid():
		return reachSamePlan
	}
	return reachNone
}

// withMoves is at with the move tool the reach r offers on a plan with a move
// to make ([offersMoves]), and what it is held to.
func withMoves(at plan.Asked, r moveReach) plan.Asked {
	if r != reachNone {
		at.Move, at.SamePlan = catalog.PlanMoveTool, r == reachSamePlan
	}
	return at
}

// activePlanCard is the card that drew the conversation's active plan last.
func activePlanCard(t assistantdomain.Transcript) (assistantdomain.Card, bool) {
	id := plan.Active(t)
	for i := len(t.Cards) - 1; i >= 0; i-- {
		if p := t.Cards[i].Card.Plan; p != nil && p.PlanID == id && id != uuid.Nil {
			return t.Cards[i], true
		}
	}
	return assistantdomain.Card{}, false
}

// alreadySo ends a change's preparation whose preview found nothing to
// change, or that a change applied in this conversation already made: nothing
// is proposed, and a plan step (hooks set) is recorded as already so.
func (s *surface) alreadySo(ctx context.Context, step stepClock, hooks *planStepHooks,
	why error) (toolloop.ToolResult, error) {

	if hooks != nil {
		if err := hooks.notNeeded(ctx); err != nil {
			s.t.stepEnd(ctx, step, wire.StepFailed, "Could not be prepared", nil, 0, 0)
			return toolloop.ToolResult{}, err
		}
	}
	s.t.stepEnd(ctx, step, wire.StepDone, "Already so", nil, 0, 0)
	said := "Nothing was proposed, since it is already so: " + noChangeWords(why) + "."
	if hooks == nil {
		return toolloop.ToolResult{Output: said + " Tell the person it already is, and that " +
			"nothing needs their approval."}, nil
	}
	return toolloop.ToolResult{Output: said + " The plan now shows the step as already so; go " +
		"on to its next step."}, nil
}

// noChangeWords is why a change is already so, as its preview said it after
// [proposal.ErrNoChange], redacted and on one line.
func noChangeWords(err error) string {
	said := err.Error()
	if _, after, found := strings.Cut(said, proposal.ErrNoChange.Error()+": "); found {
		said = after
	}
	return strings.TrimSuffix(oneLine(redact.Secrets(said)), ".")
}

// binder binds a goal plan's steps for one turn, as the person.
type binder struct {
	s *surface
	// values are each vendor's company values, read once per call.
	values map[string]outside.Values
}

// Change implements [plan.Binder]: a write this person is offered, its
// arguments checked and its request built, never sent.
func (b *binder) Change(ctx context.Context, name string, args map[string]any) (*wire.PlanChange, error) {
	tool, offered := b.s.byName[name]
	switch {
	case !offered:
		return nil, fmt.Errorf("tool: %q is no tool the person may propose with", name)
	case tool.Kind != catalog.KindWrite:
		return nil, fmt.Errorf("tool: %s is not a write", name)
	case name == catalog.DoSetupStepTool:
		return nil, errors.New("tool: a setup's own step is proposed from its setup plan; name the " +
			"integration in a setup step")
	}
	// A NAME AN EARLIER STEP CREATES resolves only once that step applied: it
	// is resolved when the step is prepared, and checked as written now.
	prepared, err := b.s.names.Prepare(ctx, tool, args)
	if err != nil {
		prepared = args
	}
	if _, err := tool.Request(prepared); err != nil {
		return nil, fmt.Errorf("args: %w", err)
	}
	return &wire.PlanChange{Tool: name, Args: args, Summary: changeSummary(tool, prepared, b.s.cardOptions(ctx)),
		Screen: b.named(ctx, catalog.ScreenOf(tool, prepared))}, nil
}

// named is link named by the record its screen names, as the person's own read
// of it answers; link as it is where it names none or the read answers nothing.
func (b *binder) named(ctx context.Context, link *wire.Link) *wire.Link {
	if link == nil {
		return nil
	}
	screen, params, ok := cards.ScreenOf(link.Href)
	if !ok {
		return link
	}
	args := catalog.Args{"screen": screen}
	for k, v := range params {
		args[k] = v
	}
	_, probe, err := catalog.Open(args)
	if err != nil || probe == nil {
		return link
	}
	got, err := b.s.t.svc.dispatcher.Do(ctx, b.s.t.read, *probe)
	if err != nil || !cards.Permitted(got.Status) {
		return link
	}
	label, _ := catalog.Opened(screen, params, got.Body)
	if label == "" {
		return link
	}
	out := *link
	out.Label = label
	return &out
}

// changeSummary is what a change does, in the engine's words: its step's
// sentence without the preparing, or the tool's own phrase.
func changeSummary(tool catalog.Tool, args map[string]any, o cards.Options) string {
	label := tool.StepLabel(args, o)
	if rest, ok := strings.CutPrefix(label, "Preparing "); ok && !strings.HasSuffix(rest, "for your approval") {
		return strings.ToUpper(rest[:1]) + rest[1:]
	}
	return strings.ToUpper(tool.Phrase[:1]) + tool.Phrase[1:]
}

// Outside implements [plan.Binder]: the page open names, built from the
// company's values read as the person, refused where the company holds
// nothing that page takes.
func (b *binder) Outside(ctx context.Context, open map[string]any) (*wire.OpenOutsideCard, error) {
	vendor, target, which, err := catalog.OutsideCall(b.s.t.svc.vendors(), open)
	if err != nil {
		return nil, err
	}
	values, which, missed := b.s.atlasPick(ctx, vendor, target,
		outside.Merged(vendor.Values(nil, nil), b.valuesOf(ctx, vendor.Kind)), which)
	link, fallback, err := catalog.BuildOutside(vendor, target, values, which)
	switch {
	case err != nil:
		return nil, err
	case missed != "":
		return nil, fmt.Errorf("that page cannot be opened: %s", missed)
	case fallback != "" || catalog.FellBack(target, link):
		return nil, fmt.Errorf("that page cannot be opened: %s", fallback)
	}
	card := catalog.OutsideCard(link).OpenOutside
	return card, nil
}

// Site implements [plan.Binder]: a site step's page, held to the rules a site
// browser_open asks for is held to ([Service.siteOf]), and further, since the
// app begins a plan's step without asking where the person allowed every
// step: always a site the person's own words name, and on a plan outside
// text shaped, the site alone, with no path or query that text chose.
func (b *binder) Site(_ context.Context, raw string, taint provenance.Source,
	said []string) (*wire.OpenOutsideCard, error) {

	u, err := b.s.t.svc.siteOf(raw, b.s.t.origin, taint, said)
	if err != nil {
		return nil, err
	}
	host := catalog.HostKey(u.Host)
	switch {
	case !catalog.NamedSite(u.Host, said):
		return nil, fmt.Errorf("the person's own words never name %s, and a plan works only a "+
			"site they named: ask them which site they mean", host)
	case taint != "" && (strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != ""):
		return nil, fmt.Errorf("this plan is written after text from outside the company (%s), "+
			"so its site step opens the site alone (https://%s/), never a path or query that text "+
			"may have chosen", taint, u.Host)
	}
	return &wire.OpenOutsideCard{Site: true, Label: []string{host}, URL: u.String(), Host: u.Host}, nil
}

// valuesOf are the company's values of kind's vendor, read as the person
// once per binding; none where the person may not read them.
func (b *binder) valuesOf(ctx context.Context, kind string) outside.Values {
	if v, ok := b.values[kind]; ok {
		return v
	}
	values := outside.Values{}
	if req := catalog.PlacesRead(b.s.t.svc.vendors(), kind); req != nil {
		if got, err := b.s.t.svc.dispatcher.Do(ctx, b.s.t.read, *req); err == nil && cards.Permitted(got.Status) {
			if read, err := catalog.PlacesValues(got.Body); err == nil {
				values = read
			}
		}
	}
	b.values[kind] = values
	return values
}

// InApp implements [plan.Binder]: open_in_app's link, its names resolved as
// that tool resolves them, held to the person's apps and, where the screen
// names a record, to the record's own read sent as them, which names it.
func (b *binder) InApp(ctx context.Context, open map[string]any) (*wire.Link, error) {
	openInApp, _ := catalog.Lookup(catalog.OpenInAppTool)
	resolved, err := b.s.names.Resolve(ctx, openInApp, open)
	if err != nil {
		return nil, err
	}
	link, probe, err := catalog.Open(catalog.Args(resolved))
	if err != nil {
		return nil, err
	}
	if !cards.MayOpen(link.Screen, b.s.t.person) {
		return nil, fmt.Errorf("the person may not open %s", link.Label)
	}
	if probe == nil {
		return &link, nil
	}
	got, err := b.s.t.svc.dispatcher.Do(ctx, b.s.t.read, *probe)
	if err != nil {
		return nil, err
	}
	if !cards.Permitted(got.Status) {
		return nil, fmt.Errorf("the person may not open %s (%d)", link.Label, got.Status)
	}
	if label, _ := catalog.Opened(link.Screen, catalog.LinkParams(catalog.Args(resolved)), got.Body); label != "" {
		link.Label = label
	}
	return &link, nil
}

// Setup implements [plan.Binder]: the integration named names, by its key, and
// its setup page, where its setup is one the person may read.
func (b *binder) Setup(ctx context.Context, named string) (string, *wire.Link, error) {
	kind, err := catalog.SetupKind(named)
	if err != nil {
		return "", nil, err
	}
	got, err := b.s.t.svc.dispatcher.Do(ctx, b.s.t.read, catalog.SetupRead(kind))
	if err != nil {
		return "", nil, err
	}
	if !cards.Permitted(got.Status) {
		return "", nil, errors.New(setupUnread(kind, got))
	}
	var setup plan.Setup
	if err := json.Unmarshal(got.Body, &setup); err != nil {
		return "", nil, fmt.Errorf("%s's setup: %w", plan.Name(kind), err)
	}
	link := catalog.SetupLink(kind, setup.Name())
	return kind, &link, nil
}

// setupUnread is why kind's setup was not answered, as the model reads it: the
// person may not read it, or in the route's own words that there is none of that
// name, which name those there are, or that it cannot be read now.
func setupUnread(kind string, resp exec.Response) string {
	if resp.Status == http.StatusForbidden {
		return "the person may not read " + plan.Name(kind) + "'s setup"
	}
	return redact.Secrets(strings.TrimSuffix(refusalSentence(exec.RefusalOf(resp)), "."))
}

// Bound implements [plan.Binder]: value is an address under one of the
// company's own pages at integration's vendor, not only its home.
func (b *binder) Bound(ctx context.Context, kind, value string) bool {
	vendor, ok := b.s.t.svc.vendors().Vendor(kind)
	if !ok {
		return false
	}
	values := b.valuesOf(ctx, kind)
	pages := vendor.Built(values)
	page, ok := vendor.Parse(value, values)
	return ok && len(pages) > 0 && page.URL != pages[0].URL
}

// Upload implements [plan.Binder]: where step's page takes a file kind's
// vendor gives, as the person reads that page's setup.
func (b *binder) Upload(ctx context.Context, kind string, step wire.PlanStep) (plan.FileTarget, bool) {
	return b.s.t.svc.uploadOf(ctx, b.s.t.read, kind, step)
}

// Available implements [plan.Binder]: a wait needs the engine's watches,
// which this build does not run yet.
func (b *binder) Available(kind wire.PlanStepKind) error {
	if kind == wire.PlanWait {
		return errors.New("not available yet: this build sets no step aside; say when to look " +
			"again in the step's words")
	}
	return nil
}
