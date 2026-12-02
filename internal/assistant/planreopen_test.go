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
