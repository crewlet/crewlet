package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/redact"
)

// PlanMove is what the person does to a plan from its card.
type PlanMove string

const (
	// PlanRead redraws the plan where it stands, moving nothing.
	PlanRead PlanMove = ""
	// PlanCheckStep checks one step as the person: a field's requirement
	// through the setup's own check, a step with nothing to check as said done.
	PlanCheckStep PlanMove = "check"
	// PlanSkipStep skips an optional step.
	PlanSkipStep PlanMove = "skip"
	// PlanStop stops the plan; what was saved stays saved.
	PlanStop PlanMove = "stop"
	// PlanChooseMode records how the person works the plan ([wire.PlanMode]):
	// the first starts the plan (ADR-0186), and they may change it at any
	// time after.
	PlanChooseMode PlanMove = "mode"
	// PlanReopenStep makes a done step current again: what the plan recorded
	// of it and of every later step is cleared ([plan.Reopen]), and nothing
	// outside Crewlet is undone.
	PlanReopenStep PlanMove = "reopen"
	// PlanResumeStep is the person's Continue or Try again on a step the
	// dashboard's runner works: it clears the step's mark
	// ([wire.PlanStep.AwaitsPress]) and its claim, so the runner may take the
	// step's act once more.
	PlanResumeStep PlanMove = "resume"
	// PlanClaimStep is a tab of the person's taking the runner's one-shot act
	// on a step of a running plan ([wire.PlanClaim]): refused where that
	// act was taken in its round and no press of the person's asked for it
	// again since, so two tabs, or a tab reloaded, never take one act twice.
	PlanClaimStep PlanMove = "claim"
	// PlanReleaseStep hands a claim back unstarted: the engine turned its
	// question away because an answer was still running in the conversation.
	PlanReleaseStep PlanMove = "release"
)

// PlanMoves are the moves a card's route takes.
var PlanMoves = []PlanMove{PlanCheckStep, PlanSkipStep, PlanStop, PlanChooseMode, PlanReopenStep,
	PlanResumeStep, PlanClaimStep, PlanReleaseStep}

// ErrPlanStep is a move the plan refuses: a step it does not have, or a skip
// of a step the setup needs.
var ErrPlanStep = errors.New("assistant: the plan takes no such move")

// ErrPlanThrottled is a check the setup surface's budget refused; RetryAfter
// on [PlanThrottled] is how long to wait.
var ErrPlanThrottled = errors.New("assistant: the step was checked a moment ago")

// PlanThrottled is a refused check and when it may be asked again.
type PlanThrottled struct{ RetryAfter time.Duration }

func (e *PlanThrottled) Error() string { return ErrPlanThrottled.Error() }
func (e *PlanThrottled) Unwrap() error { return ErrPlanThrottled }

// PlanCardOf is the plan card of p's conversation with id, for its route to
// mint a read grant on: its conversation and turn.
func (s *Service) PlanCardOf(ctx context.Context, p iam.Principal, id uuid.UUID) (assistantdomain.Card, error) {
	if err := s.eligible(p); err != nil {
		return assistantdomain.Card{}, err
	}
	c, err := s.transcripts.Card(ctx, p.ID, id)
	if err != nil {
		return assistantdomain.Card{}, s.readFailure(err)
	}
	if c.Card.Type != wire.CardPlan || c.Card.Plan == nil {
		return assistantdomain.Card{}, ErrNotFound
	}
	return c, nil
}

// Plan makes move on step of the plan card belongs to and answers the plan's
// latest revision as it then stands, its state computed now as the person
// through read: a setup plan rebuilt from the setup, a goal plan's steps
// as last drawn with each one's state read again.
func (s *Service) Plan(ctx context.Context, p iam.Principal, card assistantdomain.Card, read exec.Grant,
	move PlanMove, step string, mode wire.PlanMode, key string) (wire.PlanCard, error) {

	return s.movePlan(ctx, p, card, read, move, step, mode,
		Write{Owner: p.ID, By: iam.ActorFor(p), Key: key}, moveOpts{})
}

// ClaimStep is [Service.Plan]'s claim or release move of act c on step
// (ADR-0186).
func (s *Service) ClaimStep(ctx context.Context, p iam.Principal, card assistantdomain.Card,
	read exec.Grant, move PlanMove, step string, c wire.PlanClaim, key string) (wire.PlanCard, error) {

	if move != PlanClaimStep && move != PlanReleaseStep {
		return wire.PlanCard{}, fmt.Errorf("%w: %q is no claim move", ErrPlanStep, move)
	}
	if err := c.Validate(); err != nil {
		return wire.PlanCard{}, fmt.Errorf("%w: %w", ErrPlanStep, err)
	}
	return s.movePlan(ctx, p, card, read, move, step, "",
		Write{Owner: p.ID, By: iam.ActorFor(p), Key: key}, moveOpts{claim: c})
}

// ChooseMode is [Service.Plan]'s mode move made on revision seen of the
// plan, the one the person pressed on: an older revision is refused, so they
// read the plan again, and Let Ask Crewlet do it takes the plan as they saw
// it (ADR-0186).
func (s *Service) ChooseMode(ctx context.Context, p iam.Principal, card assistantdomain.Card,
	read exec.Grant, mode wire.PlanMode, seen int, key string) (wire.PlanCard, error) {

	return s.movePlan(ctx, p, card, read, PlanChooseMode, "", mode,
		Write{Owner: p.ID, By: iam.ActorFor(p), Key: key}, moveOpts{seen: seen})
}

// moveOpts are what some moves carry beside their step: byModel is
// plan_reopen's, whose steps wait for the person's press (ADR-0186); seen is
// the revision a mode move was made on, which it must name; claim is a claim
// or release move's act; chat is a move Ask Crewlet makes in the chat at the
// person's own words (plan_move), judged by [chatRefusal] first.
type moveOpts struct {
	byModel bool
	seen    int
	claim   wire.PlanClaim
	chat    *chatMove
}

// chatMove is what a chat move is judged on beside the plan: whether the
// question came from the desktop app, whose tab runs the plan's browser steps,
// and the label of outside text its turn was handed ([samePlanRefusal]).
type chatMove struct {
	desktop  bool
	labelled provenance.Source
}

// movePlan is [Service.Plan] with its records published as base: a request's
// key on a card's route, or a turn's own operation for plan_reopen, which
// makes the person's move through this same path.
func (s *Service) movePlan(ctx context.Context, p iam.Principal, card assistantdomain.Card,
	read exec.Grant, move PlanMove, step string, mode wire.PlanMode, base Write,
	opts moveOpts) (wire.PlanCard, error) {

	byModel, seen := opts.byModel, opts.seen

	t, err := s.transcripts.Transcript(ctx, p.ID, card.Conversation)
	if err != nil {
		return wire.PlanCard{}, s.readFailure(err)
	}
	latest := plan.LatestCard(t, card.Card.Plan.PlanID)
	state := t.Plans[latest.PlanID]
	built, err := s.evaluate(ctx, read, t, latest, state)
	if err != nil || move == PlanRead {
		return built, err
	}
	at := built.Steps
	i := slices.IndexFunc(at, func(x wire.PlanStep) bool { return x.ID == step })
	if state.Stopped {
		return wire.PlanCard{}, errPlanStopped
	}
	if move != PlanStop && move != PlanChooseMode && i < 0 {
		return wire.PlanCard{}, fmt.Errorf("%w: the plan has no step %q", ErrPlanStep, step)
	}
	if opts.chat != nil {
		if err := chatRefusal(move, built, t, step, mode, *opts.chat); err != nil {
			return wire.PlanCard{}, err
		}
	}
	w := base.Step("plan", string(move), step)
	// A MOVE IS JUDGED, THEN APPLIED, ON THE PLAN AS STORED: refuse answers
	// whether it may be recorded there, and apply records it. A step move
	// read on a revision older than the one recorded is refused, so it is
	// never judged on a card that no longer stands.
	var apply func(*assistantdomain.PlanState)
	var refuse func(assistantdomain.PlanState) error
	stale := func(st assistantdomain.PlanState) error {
		return staleRevision(latest.Revision, max(st.Revision, latest.Revision))
	}
	switch move {
	case PlanStop:
		// A STOPPED PLAN RUNS NOTHING, so it holds no claim.
		apply = func(st *assistantdomain.PlanState) { st.Stopped, st.Claims = true, nil }
	case PlanChooseMode:
		switch {
		case !mode.Valid():
			return wire.PlanCard{}, fmt.Errorf("%w: mode is %q or %q, not %q", ErrPlanStep,
				wire.PlanAuto, wire.PlanGuide, mode)
		case seen < 1:
			return wire.PlanCard{}, fmt.Errorf("%w: name the plan's revision the choice was made on",
				ErrPlanStep)
		}
		if err := staleRevision(seen, latest.Revision); err != nil {
			return wire.PlanCard{}, err
		}
		// LET ASK CREWLET DO IT TAKES THE PLAN AS IT STANDS: every step waits
		// on nothing more, and a later revision's steps wait for a press. The
		// revision is judged again on the plan as stored, in the one decision
		// a revision records itself in.
		refuse = func(st assistantdomain.PlanState) error {
			return staleRevision(seen, max(st.Revision, latest.Revision))
		}
		apply = func(st *assistantdomain.PlanState) { plan.Choose(built, st, mode, seen) }
	case PlanResumeStep:
		refuse = stale
		apply = func(st *assistantdomain.PlanState) { plan.Press(st, step) }
	case PlanClaimStep:
		c := opts.claim
		refuse = func(st assistantdomain.PlanState) error {
			if err := stale(st); err != nil {
				return err
			}
			return claimRefusal(built, at[i], st, c)
		}
		apply = func(st *assistantdomain.PlanState) { plan.Claim(built, st, step, c) }
	case PlanReleaseStep:
		c := opts.claim
		refuse = func(st assistantdomain.PlanState) error {
			if held, ok := st.Claims[step]; !ok || held != c {
				return fmt.Errorf("%w: %s holds no such claim to hand back", ErrPlanStep, plan.Quoted(built, at[i]))
			}
			return nil
		}
		apply = func(st *assistantdomain.PlanState) { delete(st.Claims, step) }
	case PlanSkipStep:
		if at[i].State != wire.PlanOptional {
			return wire.PlanCard{}, fmt.Errorf("%w: %s is needed, so it cannot be skipped",
				ErrPlanStep, plan.Quoted(built, at[i]))
		}
		refuse = stale
		apply = func(st *assistantdomain.PlanState) {
			if !st.Skips(step) {
				st.Skipped = append(st.Skipped, step)
			}
			plan.Release(st, step)
		}
	case PlanCheckStep:
		check, err := s.checkStep(ctx, read, latest, at[i], state)
		if err != nil {
			return wire.PlanCard{}, err
		}
		ran := at[i].CheckSpec != nil
		refuse = stale
		apply = func(st *assistantdomain.PlanState) {
			recordCheck(st, step, check, ran)
			plan.Release(st, step)
		}
	case PlanReopenStep:
		if err := reopenRefusal(built, at[i]); err != nil {
			return wire.PlanCard{}, err
		}
		// A RUN OF THE PLAN IN PROGRESS ENDS FIRST, as Stop ends it, so no
		// late end it reports lands on the step reopened.
		s.endRuns(ctx, p, t, latest.PlanID, w)
		refuse = stale
		apply = func(st *assistantdomain.PlanState) {
			*st = plan.Reopen(built, *st, step)
			// THE MODEL'S REOPEN HOLDS the step and those after it; the
			// person's own lifts the hold on that step alone.
			if byModel {
				plan.HoldFrom(built, st, step)
			} else {
				plan.Release(st, step)
			}
		}
	default:
		return wire.PlanCard{}, fmt.Errorf("%w: %q is no move", ErrPlanStep, move)
	}
	// THE PLAN AS STORED DECIDES: a plan a Stop landed on first takes no
	// later move. A goal plan step's marks last as long as the plan names it
	// ([plan.PruneMarks]), pruned only against the card the plan stores as
	// its latest; a setup plan's step ids are bounded by its guide and its
	// seats, and need none. The state the move records is the one answered,
	// its version counted, so no answer ties a later move's.
	var stored *assistantdomain.PlanState
	record := func(st *assistantdomain.PlanState) error {
		if st.Stopped {
			return errPlanStopped
		}
		if refuse != nil {
			if err := refuse(*st); err != nil {
				return err
			}
		}
		apply(st)
		if built.Source == wire.PlanFromGoal && st.Revision <= latest.Revision {
			plan.PruneMarks(built, st)
		}
		kept := plan.CloneState(*st)
		stored = &kept
		return nil
	}
	if err := s.records.MovePlan(ctx, w, card.Conversation, latest.PlanID, record); err != nil {
		if errors.Is(err, ErrPlanStep) {
			return wire.PlanCard{}, err
		}
		return wire.PlanCard{}, s.writeFailure(err)
	}
	// A MOVE ANSWERED FROM ITS FIRST COPY (the same operation sent again) was
	// not decided here, so the plan is read as it is stored now.
	if stored == nil {
		again, err := s.transcripts.Transcript(ctx, p.ID, card.Conversation)
		if err != nil {
			return wire.PlanCard{}, s.readFailure(err)
		}
		now := again.Plans[latest.PlanID]
		stored = &now
	}
	// THE MOVE THAT TAKES THE PLAN BACK ends its runs, once: any later move
	// of a plan already guided or stopped stops nothing.
	if takesBrowser(state) && !takesBrowser(*stored) {
		s.endRuns(ctx, p, t, latest.PlanID, w)
	}
	return s.evaluate(ctx, read, t, latest, *stored)
}

// recordCheck keeps check as step's latest, and when it ran where ran says
// the step's own check ran (a reopen keeps that, so its gap holds).
func recordCheck(st *assistantdomain.PlanState, step string, check wire.PlanCheck, ran bool) {
	if st.Checks == nil {
		st.Checks = map[string]wire.PlanCheck{}
	}
	st.Checks[step] = check
	if ran {
		if st.CheckedAt == nil {
			st.CheckedAt = map[string]string{}
		}
		st.CheckedAt[step] = check.At
	}
}

// chatRefusal is why a move Ask Crewlet would make in the chat at the person's
// words would not do what their press on the card does, nil where it would
// (ADR-0186). Each refusal says what is true and what the person can do: a
// step at a vendor runs in the desktop app's tab, so a question from the web
// dashboard is the one honest "cannot", and a key is a credential saved only
// at their own press.
func chatRefusal(move PlanMove, built wire.PlanCard, t assistantdomain.Transcript, step string,
	mode wire.PlanMode, c chatMove) error {

	const fromWeb = "this question came from the web dashboard, and the plan's steps at a vendor run " +
		"in the Crewlet desktop app's browser: say plainly that you cannot start it from here, and " +
		"that it starts once they open this conversation in the Crewlet desktop app and ask you there"
	if c.labelled != "" {
		if err := samePlanRefusal(move, built, t.Plans[built.PlanID].Revision, step, c.labelled); err != nil {
			return err
		}
	}
	browsable := slices.ContainsFunc(built.Steps, func(s wire.PlanStep) bool { return s.Browser != nil })
	switch move {
	case PlanChooseMode:
		cur, current := plan.Current(built)
		switch {
		case mode == wire.PlanAuto && built.Mode == wire.PlanAuto:
			return fmt.Errorf("%w: the person already chose “%s”; to work the current step again, "+
				"make the resume move on it", ErrPlanStep, wire.PlanLabelAuto)
		case mode == wire.PlanAuto && browsable && !c.desktop:
			return fmt.Errorf("%w: %s", ErrPlanStep, fromWeb)
		case mode == wire.PlanAuto && current && plan.KeyIdentity(built, cur.ID) != nil:
			// THE CHOICE PRESSES THE STEP UNDER WAY ([plan.Choose]), and a key's
			// save is the person's own press in the view, as a resume's is.
			return fmt.Errorf("%w: %s saves a key, a credential that only the person's own press on "+
				"the card saves, so “%s” is theirs to press there; name that press and why in one "+
				"sentence", ErrPlanStep, plan.Quoted(built, cur), wire.PlanLabelAuto)
		}
	case PlanResumeStep:
		cur, ok := plan.Current(built)
		st, _ := plan.Step(built, step)
		live := slices.ContainsFunc(t.Turns, func(seen assistantdomain.Turn) bool {
			return seen.Browser != nil && seen.Browser.PlanID == built.PlanID &&
				seen.Browser.Step == step && !seen.State.Final()
		})
		switch {
		case built.Mode != wire.PlanAuto:
			return fmt.Errorf("%w: the person has not chosen “%s”, so nothing works the plan's steps "+
				"for them; asked to do it for them, make the mode move to auto", ErrPlanStep,
				wire.PlanLabelAuto)
		case !ok || cur.ID != step:
			return fmt.Errorf("%w: %s is not the plan's current step; only the current one is worked",
				ErrPlanStep, plan.Quoted(built, st))
		case live:
			return fmt.Errorf("%w: %s is being worked in the browser now; say so, and that the plan "+
				"records how it ends", ErrPlanStep, plan.Quoted(built, st))
		case plan.KeyIdentity(built, step) != nil:
			return fmt.Errorf("%w: %s saves a key, a credential that only the person's own press on "+
				"the card saves; name that press and why in one sentence", ErrPlanStep, plan.Quoted(built, st))
		case !st.AwaitsPress && (st.Kind != wire.PlanOutside || st.Browser == nil):
			return fmt.Errorf("%w: %s is not a step the plan runs by itself, so there is nothing to "+
				"start; say what it waits on, as the plan beside the question says", ErrPlanStep, plan.Quoted(built, st))
		case st.Kind == wire.PlanOutside && st.Browser != nil && !c.desktop:
			return fmt.Errorf("%w: %s", ErrPlanStep, fromWeb)
		}
	}
	return nil
}

// samePlanRefusal is why the person's words may not make move once outside
// text (labelled) reached the conversation, nil where they may (ADR-0186):
// only [samePlanMoves], on the plan they started, and never on a step that
// waits for their press, which a revision since their choice or the model's
// reopen holds; judged on built, the plan as stored, whose revisions are
// recorded up to recorded. A revision and its hold are one record, so a
// revision drawn and never recorded ([surface.recordRevision]) may hold steps
// the store never learned of: until it is, only a stop is the chat's.
func samePlanRefusal(move PlanMove, built wire.PlanCard, recorded int, step string,
	labelled provenance.Source) error {
	reached := fmt.Sprintf("text from outside the company reached this conversation (%s), so "+
		"their words in the chat make only a resume, a check or a stop of the plan they started", labelled)
	st, _ := plan.Step(built, step)
	switch {
	case !slices.Contains(samePlanMoves, move):
		return fmt.Errorf("%w: %s; this move is their press on the card: name it", ErrPlanStep, reached)
	case !built.Mode.Valid():
		return fmt.Errorf("%w: %s, and they have not started this plan: their choice on the card "+
			"starts it", ErrPlanStep, reached)
	case move != PlanStop && built.Revision > 1 && recorded < built.Revision:
		return fmt.Errorf("%w: %s, and the plan's latest revision is not recorded with the steps it "+
			"holds for their press, so each step waits for their own press on the card: name that "+
			"press", ErrPlanStep, reached)
	case move != PlanStop && st.AwaitsPress:
		return fmt.Errorf("%w: %s, and %s waits for their own press on the card, since it changed "+
			"or was made current again after they started the plan: name that press", ErrPlanStep,
			reached, plan.Quoted(built, st))
	}
	return nil
}

// errPlanStopped refuses a move on a stopped plan.
var errPlanStopped = fmt.Errorf("%w: the plan is stopped; ask again to start it anew", ErrPlanStep)

// staleRevision refuses a move made on revision seen of a plan at revision
// now.
func staleRevision(seen, now int) error {
	if seen == now {
		return nil
	}
	return fmt.Errorf("%w: the plan changed since revision %d (it is at revision %d now); "+
		"read it again and move on it", ErrPlanStep, seen, now)
}

// reopenRefusal is why a reopen of step would change nothing, nil where it
// would not: a step not done, or one that stays done once the plan's own
// record of it is cleared, since Crewlet reads it from what is set up now.
func reopenRefusal(built wire.PlanCard, step wire.PlanStep) error {
	switch {
	case step.State != wire.PlanDone:
		return fmt.Errorf("%w: %s is %s, not done, so there is nothing to do again", ErrPlanStep,
			plan.Quoted(built, step), step.State)
	case !step.Reopenable:
		return fmt.Errorf("%w: %s stays done: Crewlet reads it from what is set up now, not "+
			"from the plan, so doing it again starts from its own page", ErrPlanStep, plan.Quoted(built, step))
	}
	return nil
}

// claimRefusal is why the plan at st, as stored, refuses claim c on step, nil
// where it takes it: the person has not let Ask Crewlet do the plan, the step
// is finished, it waits for their press, or its round was taken (the act, or
// another tab's act of any kind) and no press of theirs asked for it again
// (ADR-0186). A round is one act across the person's views: a view the
// browser reaches and one it does not may pick different acts for one run
// (run it again, or ask about it), and the first claim decides. The tab that
// took the round may move on to another act in it, as its own state moves.
func claimRefusal(built wire.PlanCard, step wire.PlanStep, st assistantdomain.PlanState,
	c wire.PlanClaim) error {
	held, taken := st.Claims[step.ID]
	switch {
	case st.Mode != wire.PlanAuto:
		return fmt.Errorf("%w: the person has not chosen “%s” for this plan", ErrPlanStep,
			wire.PlanLabelAuto)
	case plan.Finished(step.State):
		return fmt.Errorf("%w: %s is already %s", ErrPlanStep, plan.Quoted(built, step), step.State)
	case slices.Contains(st.AwaitPress, step.ID):
		return fmt.Errorf("%w: %s waits for the person's “%s” on the card", ErrPlanStep, plan.Quoted(built, step),
			wire.PlanLabelContinue)
	case taken && held.Round == c.Round && (held.Act == c.Act || held.Tab != c.Tab):
		return fmt.Errorf("%w: %s was already started from one of the person's tabs; it starts "+
			"again only at their “%s” or “%s” on it", ErrPlanStep, plan.Quoted(built, step), wire.PlanLabelContinue,
			wire.PlanLabelRetry)
	}
	return nil
}

// takesBrowser reports whether a plan at state may be worked in the person's
// desktop browser: started with [wire.PlanAuto] and not stopped; one they
// chose to be guided through is their own hands (ADR-0186).
func takesBrowser(state assistantdomain.PlanState) bool { return runOver(state) == "" }

// runOver is what a run's next segment is told once its plan at state takes
// no browser, "" while it does.
func runOver(state assistantdomain.PlanState) string {
	const over = " so its browser run is over and this turn makes no more browser calls. "
	switch {
	case state.Stopped:
		return "The person stopped this plan," + over + "Tell them where the step was left."
	case state.Mode != wire.PlanAuto:
		return "The person chose to be guided through this plan," + over +
			"Tell them what is left to do on the page themselves."
	}
	return ""
}

// endRuns stops every run of planID in t still in progress, as the person's own
// Stop would, once the plan takes no browser: its tab ends the step there. A
// run that cannot be stopped now is logged, and its next segment is offered
// no browser ([Service.Resume]).
func (s *Service) endRuns(ctx context.Context, p iam.Principal, t assistantdomain.Transcript,
	planID uuid.UUID, w Write) {

	for _, seen := range t.Turns {
		if seen.Browser == nil || seen.Browser.PlanID != planID || seen.State.Final() {
			continue
		}
		row, err := s.transcripts.Turn(ctx, p.ID, seen.ID)
		if err == nil {
			_, err = s.stopRow(ctx, p, row, w.Step("end", row.ID.String()))
		}
		if err != nil {
			s.log.WarnContext(ctx, "assistant_plan_run_unstopped", "turn", seen.ID,
				"error", redact.Secrets(err.Error()))
		}
	}
}

// evaluate is card's plan at state, each step's state computed now as the
// person through read.
func (s *Service) evaluate(ctx context.Context, read exec.Grant, t assistantdomain.Transcript,
	card wire.PlanCard, state assistantdomain.PlanState) (wire.PlanCard, error) {

	built, _, err := s.evaluateSeat(ctx, read, t, card, state)
	return built, err
}

// evaluateSeat is [Service.evaluate] with the seat read the plan was built
// on: a setup plan's agent goal's, zero for any other plan.
func (s *Service) evaluateSeat(ctx context.Context, read exec.Grant, t assistantdomain.Transcript,
	card wire.PlanCard, state assistantdomain.PlanState) (wire.PlanCard, plan.SeatRead, error) {

	if card.Source == wire.PlanFromSetup {
		in, err := s.planInput(ctx, read, card.PlanID, card.Kind, state)
		if err != nil {
			return wire.PlanCard{}, plan.SeatRead{}, err
		}
		// THE CARD'S OWN GOAL AND REVISION, the seat read as it stands now.
		in.Revision, in.Revised, in.Proposals = card.Revision, card.Revised, proposalStates(t)
		if card.Seat != nil {
			in.Seat, in.SeatRead = card.Seat, s.readSeat(ctx, read, in.Setup, *card.Seat)
		}
		built := plan.MarkReopenable(plan.Build(in), state, func(st assistantdomain.PlanState) wire.PlanCard {
			again := in
			again.State = st
			return plan.Build(again)
		})
		// A GOAL THE MODEL NAMED AFTER OUTSIDE TEXT keeps saying so.
		built.Taint = card.Taint
		return withStored(built, state), in.SeatRead, nil
	}
	facts := plan.Facts{Proposals: proposalStates(t), Setups: map[string]bool{},
		Ready: s.readyFacts(ctx, read, card, state)}
	for _, step := range card.Steps {
		if step.Kind != wire.PlanSetup || step.Integration == "" {
			continue
		}
		setup, err := s.buildPlan(ctx, read, uuid.Nil, step.Integration, assistantdomain.PlanState{})
		if err != nil {
			var refused *PlanRefused
			if errors.As(err, &refused) {
				continue
			}
			return wire.PlanCard{}, plan.SeatRead{}, err
		}
		facts.Setups[step.Integration] = plan.SetupDone(setup)
	}
	out := plan.MarkReopenable(plan.Evaluate(card, state, facts), state,
		func(st assistantdomain.PlanState) wire.PlanCard { return plan.Evaluate(card, st, facts) })
	return withStored(out, state), plan.SeatRead{}, nil
}

// withStored is built, a plan evaluated at state, with the state's mode, its
// version, the revision the person last chose Let Ask Crewlet do it on, each
// step that waits for their press, as state records it (one the model's
// reopen made current, or one a revision of the running plan added or
// changed), and each step's runner claim (ADR-0186).
func withStored(built wire.PlanCard, state assistantdomain.PlanState) wire.PlanCard {
	built.Mode, built.Version, built.Proceeded = state.Mode, state.Version, state.Proceeded
	// STEPS OF ITS OWN: a card already drawn may share built's.
	built.Steps = slices.Clone(built.Steps)
	for i := range built.Steps {
		built.Steps[i].AwaitsPress = slices.Contains(state.AwaitPress, built.Steps[i].ID)
		built.Steps[i].Claim = nil
		if c, ok := state.Claims[built.Steps[i].ID]; ok {
			built.Steps[i].Claim = &c
		}
		built.Steps[i].Presses = state.Presses[built.Steps[i].ID]
	}
	return built
}

// buildPlan reads kind's setup and vendor pages through read and builds its
// plan id at state.
func (s *Service) buildPlan(ctx context.Context, read exec.Grant, id uuid.UUID, kind string,
	state assistantdomain.PlanState) (wire.PlanCard, error) {

	in, err := s.planInput(ctx, read, id, kind, state)
	if err != nil {
		return wire.PlanCard{}, err
	}
	return plan.Build(in), nil
}

// planInput is what kind's setup plan id at state is built from: its setup
// and vendor pages read through read.
func (s *Service) planInput(ctx context.Context, read exec.Grant, id uuid.UUID, kind string,
	state assistantdomain.PlanState) (plan.Input, error) {

	resp, err := s.dispatcher.Do(ctx, read, catalog.SetupRead(kind))
	if err != nil {
		return plan.Input{}, err
	}
	if !cards.Permitted(resp.Status) {
		return plan.Input{}, &PlanRefused{Status: resp.Status, Body: resp.Body}
	}
	var setup plan.Setup
	if err := json.Unmarshal(resp.Body, &setup); err != nil {
		return plan.Input{}, fmt.Errorf("assistant: %s's setup: %w", kind, err)
	}
	in := catalog.PlanInput(setup)
	in.ID, in.State = id, state
	in.Vendors = s.vendors()
	if places := catalog.PlacesRead(in.Vendors, kind); places != nil {
		if got, err := s.dispatcher.Do(ctx, read, *places); err == nil && cards.Permitted(got.Status) {
			in.Values, _ = catalog.PlacesValues(got.Body)
		}
	}
	return in, nil
}

// checkStep checks step as the person: its requirement through the setup's
// own check, or, for a step with nothing to check, the person's word.
func (s *Service) checkStep(ctx context.Context, read exec.Grant, card wire.PlanCard,
	step wire.PlanStep, state assistantdomain.PlanState) (wire.PlanCheck, error) {

	now := s.now().UTC().Format(time.RFC3339)
	kind := card.Kind
	if step.CheckSpec != nil {
		// THE GAP IS FROM THE LAST CHECK THAT RAN, which a reopen keeps.
		if at, err := time.Parse(time.RFC3339, state.CheckedAt[step.ID]); err == nil &&
			s.now().Sub(at) < wire.PlanCheckGap {
			return wire.PlanCheck{}, &PlanThrottled{RetryAfter: wire.PlanCheckGap - s.now().Sub(at)}
		}
		return s.runCheck(ctx, read, step)
	}
	if step.Field == "" && step.Kind != wire.PlanCrewlet && step.Kind != wire.PlanOutside {
		return wire.PlanCheck{}, fmt.Errorf("%w: %s is read from what it changes, never said done",
			ErrPlanStep, plan.Quoted(card, step))
	}
	if step.Field == "" {
		return wire.PlanCheck{Outcome: wire.PlanCheckAttested, Said: "You said this is done.", At: now}, nil
	}
	if plan.IsSeatStep(step.ID) {
		// AN AGENT'S OWN BOX: the route's check reads the company's form, which
		// may hold a box of the same name. The plan was read just now, the
		// agent's form with it.
		if step.State == wire.PlanDone {
			return wire.PlanCheck{Outcome: wire.PlanCheckDone, Said: step.Title + " is saved.", At: now}, nil
		}
		return wire.PlanCheck{Outcome: wire.PlanCheckMissing,
			Said: "Nothing is saved for " + step.Title + " yet.", At: now}, nil
	}
	req := exec.Request{Method: http.MethodGet,
		Path: "/setup/integrations/" + kind + "/requirements/" + url.PathEscape(step.Field) + "/check"}
	resp, err := s.dispatcher.Do(ctx, read, req)
	switch {
	case err != nil:
		return wire.PlanCheck{}, err
	case resp.Status == http.StatusTooManyRequests:
		return wire.PlanCheck{}, &PlanThrottled{RetryAfter: retryAfter(resp)}
	case !cards.Permitted(resp.Status):
		return wire.PlanCheck{}, &PlanRefused{Status: resp.Status, Body: resp.Body}
	}
	var answer struct {
		Outcome wire.PlanCheckOutcome `json:"outcome"`
		Said    string                `json:"said"`
	}
	if err := json.Unmarshal(resp.Body, &answer); err != nil || !answer.Outcome.Valid() {
		return wire.PlanCheck{}, fmt.Errorf("assistant: the check of %s answered no outcome", step.Field)
	}
	return wire.PlanCheck{Outcome: answer.Outcome, Said: answer.Said, At: now}, nil
}

// retryAfter is the wait a 429 names, a second where it names none.
func retryAfter(resp exec.Response) time.Duration {
	if n, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	return time.Second
}

// PlanRefused is a setup read or check the route refused the person, with
// its answer, which the plan route passes on as it stands.
type PlanRefused struct {
	Status int
	Body   []byte
}

func (e *PlanRefused) Error() string {
	return fmt.Sprintf("assistant: the setup answered %d", e.Status)
}
