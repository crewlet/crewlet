package assistant_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/iam"
)

// A DONE STEP CAN BE DONE AGAIN: reopening it clears what the plan recorded
// of it and of every later step (a check, a step said done), keeps what the
// person chose, and makes it no longer done. A step Crewlet reads from what
// is set up now stays as that read says, a step not done is refused, and a
// stopped plan refuses it. Mutation: clear only the step itself, clear a
// live step's state, or reopen a stopped plan, and this fails.
func TestReopeningAStepClearsWhatThePlanRecordedOfItAndEveryLaterStep(t *testing.T) {
	t.Parallel()
	rig := &planRig{check: "done"}
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	f := assistanttest.NewRig(t, evals.RigOptions{
		Tools:   []catalog.Tool{assistanttest.Tool(t, catalog.StartSetupPlanTool)},
		Handler: rig.handle, Person: &admin,
		Rounds: []evals.Round{evals.Call("c1", catalog.StartSetupPlanTool,
			map[string]any{"integration": "google_play"}), evals.Say("Next is Turn Google Play on.")}})
	accepted, err := f.Ask("plan", "Help me finish the Google Play setup", nil)
	if err != nil {
		t.Fatal(err)
	}
	var cardID uuid.UUID
	for _, fr := range f.Follow(accepted.TurnID, 0) {
		if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardPlan {
			cardID = fr.Card.CardID
		}
	}
	ctx, grant := t.Context(), f.Grant("plan")
	card, err := f.Svc.PlanCardOf(ctx, admin, cardID)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	move := func(m assistant.PlanMove, step string) (wire.PlanCard, error) {
		n++
		return f.Svc.Plan(ctx, admin, card, grant, m, step, "", "key-"+string(m)+step+string(rune('a'+n)))
	}
	const later = "guide-invite-each-agents-account"
	if _, err := move(assistant.PlanCheckStep, "reader"); err != nil {
		t.Fatal(err)
	}
	plan, err := move(assistant.PlanCheckStep, later)
	if err != nil || stepOf(plan, "reader").State != wire.PlanDone || stepOf(plan, later).State != wire.PlanDone {
		t.Fatalf("the plan before = %+v, %v, want the reader and the later step done", plan.Steps, err)
	}

	plan, err = move(assistant.PlanReopenStep, "reader")
	if err != nil {
		t.Fatal(err)
	}
	if got := stepOf(plan, "reader"); got.State == wire.PlanDone || got.Check != nil {
		t.Errorf("the reopened step = %+v, want it no longer done and its check cleared", got)
	}
	if got := stepOf(plan, later); got.State == wire.PlanDone || got.Check != nil {
		t.Errorf("the step after it = %+v, want what the plan recorded of it cleared too", got)
	}
	if got := stepOf(plan, "guide-connect-google-cloud-first"); got.State != wire.PlanDone {
		t.Errorf("the step before it = %+v, want it left done", got)
	}

	_, err = move(assistant.PlanReopenStep, "guide-connect-google-cloud-first")
	if !errors.Is(err, assistant.ErrPlanStep) || !strings.Contains(err.Error(), "stays done") {
		t.Errorf("reopening a step read from the setup now answered %v, want it refused as staying done", err)
	}
	if _, err = move(assistant.PlanReopenStep, "enabled"); !errors.Is(err, assistant.ErrPlanStep) ||
		!strings.Contains(err.Error(), "not done") {
		t.Errorf("reopening a step that is not done answered %v, want it refused", err)
	}
	if _, err := move(assistant.PlanCheckStep, "reader"); err != nil {
		t.Fatal(err)
	}
	if _, err := move(assistant.PlanStop, ""); err != nil {
		t.Fatal(err)
	}
	if _, err = move(assistant.PlanReopenStep, "reader"); !errors.Is(err, assistant.ErrPlanStep) ||
		!strings.Contains(err.Error(), "stopped") {
		t.Errorf("reopening a step of a stopped plan answered %v, want it refused", err)
	}
}

// REOPENING A STEP ENDS A RUN OF THE PLAN IN PROGRESS FIRST, as Stop does, so
// no end the run reports later lands on the step reopened. Mutation: record
// the reopen and leave the run, and its report resumes it.
func TestReopeningAStepEndsARunOfThePlanInProgress(t *testing.T) {
	t.Parallel()
	f, _, card := browserRig(t, evals.Call("b1", catalog.BrowserReadTool, map[string]any{}),
		evals.Say("Read."))
	accepted, _ := browse(t, f, card, "read")
	asked := len(f.Model.Requests())
	ctx := t.Context()
	if _, err := f.MovePlan(ctx, "said", assistant.PlanCheckStep, keyStep, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.MovePlan(ctx, "again", assistant.PlanReopenStep, keyStep, ""); err != nil {
		t.Fatal(err)
	}
	row, err := f.Store.Turn(ctx, f.Person.ID, accepted.TurnID)
	if err != nil {
		t.Fatal(err)
	}
	if row.State != wire.TurnStopped {
		t.Errorf("the run's turn is %s after the reopen, want stopped", row.State)
	}
	if _, err := f.ReportBrowser(ctx, accepted.TurnID, wire.ProposalApplied,
		&wire.BrowserReport{URL: ascKeysURL, Title: "Keys"}, nil); err == nil {
		t.Error("the read's report resumed a run the reopen ended")
	}
	if got := len(f.Model.Requests()); got != asked {
		t.Errorf("the model was asked %d more times after the reopen", got-asked)
	}
}

// reopenRig is a Google Play plan whose reader step the person checked done,
// on a company whose executors' answer is text from outside it, and the
// requests the model was sent before the question asked next.
func reopenRig(t *testing.T, rounds ...evals.Round) (*assistanttest.Rig, *planRig, int) {
	t.Helper()
	rig := &planRig{check: "done"}
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	handle := func(r exec.Request) exec.Response {
		if r.Path == "/executors" {
			return evals.JSON(map[string]any{"runs": []any{}})
		}
		return rig.handle(r)
	}
	f := assistanttest.NewRig(t, evals.RigOptions{
		Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartSetupPlanTool),
			assistanttest.ReadAPI(t, "GET /executors")},
		Handler: handle, Person: &admin,
		Rounds: append([]evals.Round{evals.Call("c1", catalog.StartSetupPlanTool,
			map[string]any{"integration": "google_play"}), evals.Say("Next is Turn Google Play on.")},
			rounds...)})
	f.Store.Seed(f.Person.ID, f.Conversation, "Finish the Google Play setup")
	accepted, err := f.Ask("plan", "Help me finish the Google Play setup", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	if _, err := f.MovePlan(t.Context(), "said", assistant.PlanCheckStep, "reader", ""); err != nil {
		t.Fatal(err)
	}
	return f, rig, len(f.Model.Requests())
}

// readerState is the reader step's state as the plan reads now.
func readerState(t *testing.T, f *assistanttest.Rig) wire.PlanStepState {
	t.Helper()
	got, err := f.MovePlan(t.Context(), "read", assistant.PlanRead, "", "")
	if err != nil {
		t.Fatal(err)
	}
	return stepOf(got, "reader").State
}

// ASKED TO DO A DONE STEP AGAIN, ASK CREWLET REOPENS IT THROUGH THE PERSON'S
// OWN MOVE (ADR-0186): plan_reopen is offered on the question, makes the step
// no longer done, and tells the model how the plan works it now. Mutation:
// leave the tool unoffered, or answer it without the move, and this fails.
func TestAQuestionToDoAStepAgainReopensItThroughThePersonsOwnMove(t *testing.T) {
	t.Parallel()
	f, _, before := reopenRig(t, evals.Call("r1", catalog.PlanReopenTool,
		map[string]any{"step": "reader"}), evals.Say("The reader step is current again."))
	accepted, err := f.Ask("again", "please do the reader step again for me", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	if !offeredAt(f, before, catalog.PlanReopenTool) {
		t.Fatal("plan_reopen was not offered on a question with a done step")
	}
	answer, _ := lastToolAnswer(f, "r1")
	if answer.Failed || !strings.Contains(answer.Content, "is no longer done") ||
		!strings.Contains(answer.Content, "The person is on step") {
		t.Errorf("plan_reopen answered %q, want the step reopened and how it is worked now", answer.Content)
	}
	if got := readerState(t, f); got == wire.PlanDone {
		t.Errorf("the reader step reads %s after plan_reopen, want it no longer done", got)
	}
}

// A TURN THAT READ TEXT FROM OUTSIDE THE COMPANY NEVER REOPENS A STEP: a call
// after such a read is refused with the step left done, and the person is
// pointed at the step's own press. Mutation: drop the taint check, and the
// step is reopened by a turn holding text somebody outside wrote.
func TestATurnHoldingOutsideTextNeverReopensAStep(t *testing.T) {
	t.Parallel()
	f, _, _ := reopenRig(t,
		evals.Call("x1", catalog.ReadAPITool, map[string]any{"route": "GET /executors"}),
		evals.Call("r1", catalog.PlanReopenTool, map[string]any{"step": "reader"}),
		evals.Say("Press Do it again on the step."))
	accepted, err := f.Ask("again", "please do the reader step again for me", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	answer, _ := lastToolAnswer(f, "r1")
	if !answer.Failed || !strings.Contains(answer.Content, "outside the company") ||
		!strings.Contains(answer.Content, wire.PlanLabelReopen) {
		t.Errorf("plan_reopen after outside text answered %q (failed %v), want it refused", answer.Content,
			answer.Failed)
	}
	if got := readerState(t, f); got != wire.PlanDone {
		t.Errorf("the reader step reads %s, want it left done", got)
	}
}

// PLAN_REOPEN IS OFFERED ONLY WHERE IT HAS A STEP: never on a plan with no
// done step. Mutation: offer it on every question, and this fails.
func TestPlanReopenIsOfferedOnlyOnAQuestionWithADoneStep(t *testing.T) {
	t.Parallel()
	f, _, _ := browserRig(t, evals.Say("The key comes first."))
	before := len(f.Model.Requests())
	accepted, err := f.Ask("words", "what do I do now?", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	if offeredAt(f, before, catalog.PlanReopenTool) {
		t.Error("plan_reopen was offered on a plan with no done step")
	}
}
