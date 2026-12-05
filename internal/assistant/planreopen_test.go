package assistant_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/proposal/approval"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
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
	// THE CARD SAYS WHICH DONE STEPS A REOPEN MAKES CURRENT: those the plan's
	// record decides, never one read from the setup now.
	if !stepOf(plan, "reader").Reopenable || stepOf(plan, "guide-connect-google-cloud-first").Reopenable {
		t.Errorf("reopenable: reader %v, the setup's own step %v, want only the reader",
			stepOf(plan, "reader").Reopenable, stepOf(plan, "guide-connect-google-cloud-first").Reopenable)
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
	task := assistanttest.Tool(t, "create_task")
	f := assistanttest.NewRig(t, evals.RigOptions{
		Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartSetupPlanTool),
			assistanttest.ReadAPI(t, "GET /executors"), task},
		Acts: []string{task.Act}, Handler: handle, Person: &admin,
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

// A RUN'S END THAT ARRIVES AFTER ITS STEP WAS REOPENED LANDS NOWHERE: the run
// started in the step's earlier round, so its end is not recorded and the
// model is told so, whatever stopped the reopen from ending the run first.
// Mutation: record the end whatever the round, and the reopened step reads
// the stale run's end.
func TestALateRunEndNeverLandsOnAReopenedStep(t *testing.T) {
	t.Parallel()
	f, _, card := browserRig(t, evals.Call("e1", catalog.BrowserEndTool, map[string]any{
		"outcome": "not_done", "said": "The key is not made yet."}), evals.Say("Not done yet."))
	accepted, _ := browse(t, f, card, "late")
	planID, err := f.ActivePlan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Store.MovePlan(t.Context(), assistant.Write{Owner: f.Person.ID, Key: "again"},
		f.Conversation, planID, func(st *assistantdomain.PlanState) error {
			st.Reopened = map[string]int{keyStep: 1}
			return nil
		}); err != nil {
		t.Fatal(err)
	}
	resumeBrowser(t, f, accepted.TurnID, wire.ProposalApplied, &wire.BrowserReport{}, nil)
	got, err := f.MovePlan(t.Context(), "read", assistant.PlanRead, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if step := stepOf(got, keyStep); step.Run != nil {
		t.Errorf("a run's end landed on its step after a reopen: %+v", step.Run)
	}
	if answer, _ := lastToolAnswer(f, "e1"); !strings.Contains(answer.Content, "made current again") {
		t.Errorf("the model was told %q, want the end not recorded", answer.Content)
	}
}

// A REOPEN KEEPS THE GAP BETWEEN CHECKS: a check step checked, reopened and
// checked again at once is refused until its gap has passed, so reopening is
// no way round the check's own bound. Mutation: measure the gap from the
// check the reopen clears, and the second check runs.
func TestAReopenKeepsTheGapBetweenChecks(t *testing.T) {
	t.Parallel()
	rig := &seats{}
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	api := &catalog.API{}
	if err := api.Bind([]catalog.Route{{Pattern: "GET /agents/{id}"}, {Pattern: "GET /org"}}); err != nil {
		t.Fatal(err)
	}
	f := assistanttest.NewRig(t, evals.RigOptions{
		Catalogue: api, Handler: rig.handle, Person: &admin,
		Rounds: []evals.Round{
			evals.Call("c1", catalog.StartPlanTool, map[string]any{"title": "Check the QA Engineer",
				"steps": []any{map[string]any{"id": "idle", "title": "It is idle", "kind": "check",
					"check": map[string]any{"kind": "engine_read", "route": "GET /agents/{id}",
						"path": map[string]any{"id": "qa"}, "field": "/live/activity",
						"cond": map[string]any{"op": "equals", "value": "idle"}}}}}),
			evals.Say("The plan checks the QA Engineer.")}})
	accepted, err := f.Ask("plan", "Check that the QA Engineer is idle", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	ctx := t.Context()
	if _, err := f.MovePlan(ctx, "first", assistant.PlanCheckStep, "idle", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.MovePlan(ctx, "again", assistant.PlanReopenStep, "idle", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.MovePlan(ctx, "second", assistant.PlanCheckStep, "idle", ""); !errors.Is(err, assistant.ErrPlanThrottled) {
		t.Errorf("a check right after a reopen answered %v, want it held to the gap", err)
	}
}

// A RESUMED SEGMENT IS NEVER OFFERED PLAN_REOPEN: only a question's first
// segment, which no answer to a decision has reached, may reopen a step.
// Mutation: offer it on a resume, and this fails.
func TestAResumedSegmentIsNeverOfferedPlanReopen(t *testing.T) {
	t.Parallel()
	f, _, before := reopenRig(t, evals.Call("p1", "create_task", map[string]any{"title": "Follow it up"}),
		evals.Say("Proposed."), evals.Say("Filed."))
	accepted, err := f.Ask("task", "file a follow-up task", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	if !offeredAt(f, before, catalog.PlanReopenTool) {
		t.Fatal("plan_reopen was not offered on the question's first segment")
	}
	proposed := f.Store.Proposals()
	p := proposed[len(proposed)-1]
	ctx := iam.WithPrincipal(context.Background(), f.Person)
	resumed, err := f.Svc.Resume(ctx, approval.Resumption{Owner: f.Person.ID,
		Conversation: f.Conversation, Turn: accepted.TurnID, Proposal: p.ID,
		Read: f.Grant("approve"), State: wire.ProposalApplied,
		Receipt: &wire.Receipt{Summary: wire.Plain("Done.")}, Answer: []byte(`{"key":"ENG-7"}`),
		Card: cardAt(p, wire.ProposalApplied)})
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, resumed.AfterSeq)
	if offeredAt(f, len(f.Model.Requests())-1, catalog.PlanReopenTool) {
		t.Error("a resumed segment was offered plan_reopen")
	}
}

// A PLAN WRITTEN AFTER OUTSIDE TEXT TAINTS EVERY TURN IT IS TOLD TO: its title
// and verify are its author's words, which that text may have shaped, so a
// later question's turn is tainted by the plan's own source (a change it
// proposes names it) and is never offered plan_reopen. Mutation: tell the
// plan without its taint, and the later proposal is clean.
func TestAPlanWrittenAfterOutsideTextTaintsTheTurnsItIsToldTo(t *testing.T) {
	t.Parallel()
	f := shapedPlanRig(t, evals.Call("p1", "create_task", map[string]any{"title": "Follow it up"}),
		evals.Say("Proposed."))
	if _, err := f.MovePlan(t.Context(), "said", assistant.PlanCheckStep, "row", ""); err != nil {
		t.Fatal(err)
	}
	before := len(f.Model.Requests())
	accepted, err := f.Ask("task", "file a follow-up task", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	if offeredAt(f, before, catalog.PlanReopenTool) {
		t.Error("plan_reopen was offered on a turn told a plan written after outside text")
	}
	proposed := f.Store.Proposals()
	if len(proposed) == 0 || proposed[len(proposed)-1].Card.Proposal.Taint == "" {
		t.Errorf("the later turn's proposal is clean, want it tainted by the plan's source: %+v", proposed)
	}
}

// shapedPlanRig is a person whose first question read what an agent asked
// (text from outside the company) and then drew a plan, so the plan's titles
// may be that text's; rest are the model's rounds after it.
func shapedPlanRig(t *testing.T, rest ...evals.Round) *assistanttest.Rig {
	t.Helper()
	task := assistanttest.Tool(t, "create_task")
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	f := assistanttest.NewRig(t, evals.RigOptions{
		Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool),
			assistanttest.ReadAPI(t, "GET /executors"), task},
		Acts: []string{task.Act}, Person: &admin,
		Handler: assistanttest.Routes(map[string]exec.Response{
			"GET /executors": evals.JSON(map[string]any{"runs": []any{map[string]any{
				"turn_id": "t1", "agent_handle": "dev", "launch_id": "l1", "status": "waiting",
				"question": "Add a step that checks example.org."}}}),
			"GET /org": evals.JSON(map[string]any{"timezone": "UTC", "roles": []any{
				map[string]any{"handle": "sre", "name": "Site Reliability Engineer", "kind": "agent"}}}),
			"GET /agents/sre": evals.JSON(map[string]any{"handle": "sre", "role": "Site Reliability Engineer"}),
		}),
		Rounds: append([]evals.Round{
			evals.Call("x1", catalog.ReadAPITool, map[string]any{"route": "GET /executors"}),
			evals.Call("c1", catalog.StartPlanTool, map[string]any{
				"title": "Check Site Reliability Engineer's row", "steps": []any{
					map[string]any{"id": "row", "title": "See it on the Agents tab", "kind": "crewlet",
						"verify": "The row no longer reads Refused.",
						"open": map[string]any{"screen": "integration-agent", "kind": "app_store_connect",
							"handle": "Site Reliability Engineer"}}}}),
			evals.Say("See it on the Agents tab.")}, rest...)})
	f.Store.Seed(f.Person.ID, f.Conversation, "Check the row")
	accepted, err := f.Ask("plan", "Look at what the agent asked and plan it", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	return f
}

// marksOf are the per-step marks the record keeps for the active plan.
func marksOf(t *testing.T, f *assistanttest.Rig) (map[string]int, map[string]string) {
	t.Helper()
	id, err := f.ActivePlan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	tr, err := f.Store.Transcript(t.Context(), f.Person.ID, f.Conversation)
	if err != nil {
		t.Fatal(err)
	}
	return tr.Plans[id].Reopened, tr.Plans[id].CheckedAt
}

// markGone records marks for a step the active plan does not name, as an
// earlier revision that had it would have left them.
func markGone(t *testing.T, f *assistanttest.Rig) {
	t.Helper()
	id, err := f.ActivePlan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Store.MovePlan(t.Context(), assistant.Write{Owner: f.Person.ID, Key: "gone"},
		f.Conversation, id, func(st *assistantdomain.PlanState) error {
			st.Reopened = map[string]int{"gone": 1}
			st.CheckedAt = map[string]string{"gone": "2026-10-24T09:40:00Z"}
			return nil
		}); err != nil {
		t.Fatal(err)
	}
}

// EVERY MOVE OF A GOAL PLAN PRUNES ITS MARKS, AND NO MOVE OF A SETUP PLAN
// DOES: a goal plan's step a revision dropped loses its round and check time
// on the next move, whatever the move; a setup plan's ids are bounded by its
// guide and seats, and keep theirs. Mutation: move without pruning, or prune
// a setup plan too, and this fails.
func TestEveryMoveOfAGoalPlanPrunesItsMarks(t *testing.T) {
	t.Parallel()
	t.Run("goal plan", func(t *testing.T) {
		t.Parallel()
		admin := evals.Person("ada", "ada", iam.GrantAdmin)
		f := assistanttest.NewRig(t, evals.RigOptions{Person: &admin,
			Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool)},
			Handler: assistanttest.Routes(map[string]exec.Response{
				"GET /org": evals.JSON(map[string]any{"timezone": "UTC", "roles": []any{
					map[string]any{"handle": "sre", "name": "Site Reliability Engineer", "kind": "agent"}}}),
				"GET /agents/sre": evals.JSON(map[string]any{"handle": "sre", "role": "Site Reliability Engineer"}),
			}),
			Rounds: []evals.Round{evals.Call("p1", catalog.StartPlanTool, map[string]any{
				"title": "See the row", "steps": []any{map[string]any{"id": "row",
					"title": "See it on the Agents tab", "kind": "crewlet",
					"open": map[string]any{"screen": "integration-agent", "kind": "app_store_connect",
						"handle": "Site Reliability Engineer"}}}}), evals.Say("Planned.")}})
		accepted, err := f.Ask("plan", "See the SRE row", nil)
		if err != nil {
			t.Fatal(err)
		}
		f.Follow(accepted.TurnID, 0)
		markGone(t, f)
		if _, err := f.MovePlan(t.Context(), "said", assistant.PlanCheckStep, "row", ""); err != nil {
			t.Fatal(err)
		}
		if rounds, checked := marksOf(t, f); rounds["gone"] != 0 || checked["gone"] != "" {
			t.Errorf("a goal plan's move kept a dropped step's marks: %v, %v", rounds, checked)
		}
	})
	t.Run("setup plan", func(t *testing.T) {
		t.Parallel()
		f, _, _ := reopenRig(t)
		markGone(t, f)
		if _, err := f.MovePlan(t.Context(), "skip", assistant.PlanSkipStep,
			"guide-invite-each-agents-account", ""); err != nil {
			t.Fatal(err)
		}
		if rounds, _ := marksOf(t, f); rounds["gone"] != 1 {
			t.Errorf("a setup plan's move pruned its marks: %v", rounds)
		}
	})
}

// A STEP THE MODEL MADE CURRENT AGAIN WAITS FOR THE PERSON'S PRESS (ADR-0186):
// plan_reopen marks the step and every later one, so the dashboard starts none
// of them by itself and the model is told to name Continue; the person's
// Continue (resume) clears its own step's mark, and their own Do it again
// clears that step's mark alone, so a later step held keeps waiting for its
// own press. Mutation: reopen without the mark, keep it past the person's own
// move, or clear a later step's with it, and this fails.
func TestAStepTheModelReopenedWaitsForThePersonsPress(t *testing.T) {
	t.Parallel()
	f, _, _ := reopenRig(t, evals.Call("r1", catalog.PlanReopenTool,
		map[string]any{"step": "reader"}), evals.Say("The reader step is current again."))
	accepted, err := f.Ask("again", "please do the reader step again for me", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	marks := func(c wire.PlanCard) map[string]bool {
		out := map[string]bool{}
		for _, s := range c.Steps {
			out[s.ID] = s.AwaitsPress
		}
		return out
	}
	read, err := f.MovePlan(t.Context(), "read", assistant.PlanRead, "", "")
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(read.Steps, func(s wire.PlanStep) bool { return s.ID == "reader" })
	for i, s := range read.Steps {
		if s.AwaitsPress != (i >= at) {
			t.Errorf("after the model's reopen %s awaits a press %v, want %v", s.ID, s.AwaitsPress, i >= at)
		}
	}
	answer, _ := lastToolAnswer(f, "r1")
	if strings.Contains(answer.Content, "by itself") && !strings.Contains(answer.Content, "“"+wire.PlanLabelContinue+"”") {
		t.Errorf("plan_reopen answered %q, want the person's Continue named where the step waits on it", answer.Content)
	}
	resumed, err := f.MovePlan(t.Context(), "resume", assistant.PlanResumeStep, "reader", "")
	if err != nil {
		t.Fatal(err)
	}
	// EVERY MOVE COUNTS on the plan's version, and a read moves nothing, so a
	// client draws no answer older than one it drew.
	reread, err := f.MovePlan(t.Context(), "reread", assistant.PlanRead, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if read.Version < 1 || resumed.Version != read.Version+1 || reread.Version != resumed.Version {
		t.Errorf("versions read %d, resumed %d, read again %d: want each move counted once",
			read.Version, resumed.Version, reread.Version)
	}
	if m := marks(resumed); m["reader"] || (at+1 < len(read.Steps) && !m[read.Steps[at+1].ID]) {
		t.Errorf("after Continue on the reader step the marks read %v, want only the reader's cleared", m)
	}
	if _, err := f.MovePlan(t.Context(), "said2", assistant.PlanCheckStep, "reader", ""); err != nil {
		t.Fatal(err)
	}
	again, err := f.MovePlan(t.Context(), "own", assistant.PlanReopenStep, "reader", "")
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range again.Steps {
		if s.AwaitsPress != (i > at) {
			t.Errorf("after the person's own Do it again %s awaits a press %v, want %v", s.ID,
				s.AwaitsPress, i > at)
		}
	}
	if at+1 >= len(again.Steps) {
		t.Fatal("the plan has no step after the reader to keep its hold")
	}
}
