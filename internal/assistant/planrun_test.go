package assistant_test

import (
	"context"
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
	"github.com/crewlet/crewlet/internal/iam"
)

// cloudPlan is a goal plan of one step at Google Cloud, worked in the desktop
// browser, which the person's words asked Ask Crewlet to do.
func cloudPlan(run bool) map[string]any {
	return map[string]any{"title": "Invite the account at Google Cloud", "run": run, "steps": []any{
		map[string]any{"id": "invite", "title": "Invite the account at Google Cloud", "kind": "outside",
			"open": home, "verify": "The account shows as invited at Google Cloud."},
	}}
}

// runRig is a person whose next rounds are rounds, offered start_plan,
// start_setup_plan and a read whose answer is text from outside the company.
func runRig(t *testing.T, rounds ...evals.Round) *assistanttest.Rig {
	t.Helper()
	cloud := &cloudRig{}
	handle := func(r exec.Request) exec.Response {
		if r.Path == "/executors" {
			return evals.JSON(map[string]any{"runs": []any{}})
		}
		return cloud.handle(r)
	}
	person := evals.Person("ada", "ada", iam.GrantAdmin)
	task := assistanttest.Tool(t, catalog.CreateTaskTool)
	f := assistanttest.NewRig(t, evals.RigOptions{Person: &person, Handler: handle,
		Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool),
			assistanttest.Tool(t, catalog.StartSetupPlanTool),
			assistanttest.Tool(t, catalog.OpenOutsideTool), assistanttest.ReadAPI(t, "GET /executors"),
			task},
		Acts: []string{task.Act}, Rounds: rounds})
	f.Store.Seed(f.Person.ID, f.Conversation, "Invite the account")
	return f
}

// askFrom starts the person's own typed question under key name, from the
// desktop app whose browser works a plan's steps where desktop says so.
func askFrom(f *assistanttest.Rig, name, text string, desktop bool) (wire.TurnAccepted, error) {
	return f.Svc.Start(context.Background(), assistant.TurnStart{Person: f.Person,
		Conversation: f.Conversation, Key: evals.Key(name), Input: text, Read: f.Grant(name),
		DesktopBrowser: desktop})
}

// drawnPlan is the newest plan card a turn's frames drew, and its card id.
func drawnPlan(t *testing.T, frames []wire.Frame) (wire.PlanCard, uuid.UUID) {
	t.Helper()
	var plan *wire.PlanCard
	var card uuid.UUID
	for _, fr := range frames {
		if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardPlan {
			plan, card = fr.Card.Card.Plan, fr.Card.CardID
		}
	}
	if plan == nil {
		t.Fatal("no plan was drawn")
	}
	return *plan, card
}

// storedMode is card's plan's mode and the revision it was chosen on, as
// the engine reads the plan now.
func storedMode(t *testing.T, f *assistanttest.Rig, card uuid.UUID) (wire.PlanMode, int) {
	t.Helper()
	c, err := f.Svc.PlanCardOf(t.Context(), f.Person, card)
	if err != nil {
		t.Fatal(err)
	}
	now, err := f.Svc.Plan(t.Context(), f.Person, c, f.Grant("mode-read"), assistant.PlanRead, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	return now.Mode, now.Proceeded
}

// A PLAN THE PERSON'S OWN WORDS ASKED ASK CREWLET TO DO STARTS AT ONCE
// (ADR-0186): asked from the desktop app on a clean turn, start_plan and
// start_setup_plan with run record the person's Let Ask Crewlet do it on the
// new plan before its card is drawn, so the card the person first sees, and
// every view of it after, runs it with no press. Mutation: draw the card
// before the choice is recorded, or drop the record, and this fails.
func TestAPlanThePersonAskedToBeDoneStartsAtOnce(t *testing.T) {
	t.Parallel()
	for name, call := range map[string]evals.Round{
		"goal plan": evals.Call("p1", catalog.StartPlanTool, cloudPlan(true)),
		"setup plan": evals.Call("p1", catalog.StartSetupPlanTool,
			map[string]any{"integration": "google_cloud", "run": true}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := runRig(t, call, evals.Say("Starting with the first step."))
			accepted, err := askFrom(f, "do", "Please do it for me in my browser", true)
			if err != nil {
				t.Fatal(err)
			}
			drawn, card := drawnPlan(t, f.Follow(accepted.TurnID, 0))
			if drawn.Mode != wire.PlanAuto || drawn.Proceeded != drawn.Revision {
				t.Errorf("the card was first drawn in mode %q on revision %d, want %q on %d",
					drawn.Mode, drawn.Proceeded, wire.PlanAuto, drawn.Revision)
			}
			if mode, proceeded := storedMode(t, f, card); mode != wire.PlanAuto || proceeded != 1 {
				t.Errorf("the plan reads mode %q proceeded %d, want %q on revision 1", mode, proceeded,
					wire.PlanAuto)
			}
			answer, _ := lastToolAnswer(f, "p1")
			if answer.Failed || !strings.Contains(answer.Content, "It runs now") {
				t.Errorf("the plan tool answered %q, want it to say the plan runs now", answer.Content)
			}
		})
	}
}

// ONLY THE PERSON'S OWN TYPED QUESTION, IN THE DESKTOP APP, ON A CLEAN TURN
// STARTS A PLAN (ADR-0186): run asked from the web dashboard, after a read of
// text from outside the company, or on a plan with nothing the browser works
// draws the card waiting for the person's choice, and says why. Mutation:
// drop any one gate, and its case starts the plan.
func TestARunNotThePersonsOwnInTheDesktopAppWaitsForTheirChoice(t *testing.T) {
	t.Parallel()
	crewletOnly := map[string]any{"title": "Raise the budget", "run": true, "steps": []any{
		map[string]any{"id": "budget", "title": "Raise the budget", "kind": "crewlet",
			"open": map[string]any{"screen": "budgets"}},
	}}
	for name, c := range map[string]struct {
		rounds  []evals.Round
		desktop bool
		why     string
	}{
		"web dashboard": {rounds: []evals.Round{evals.Call("p1", catalog.StartPlanTool,
			cloudPlan(true))}, why: "needs the desktop app"},
		"outside text": {rounds: []evals.Round{
			evals.Call("x1", catalog.ReadAPITool, map[string]any{"route": "GET /executors"}),
			evals.Call("p1", catalog.StartPlanTool, cloudPlan(true))}, desktop: true,
			why: "outside the company"},
		"nothing in the browser": {rounds: []evals.Round{evals.Call("p1", catalog.StartPlanTool,
			crewletOnly)}, desktop: true, why: "no step of this plan is worked in the browser"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := runRig(t, append(c.rounds, evals.Say("The card shows the steps."))...)
			accepted, err := askFrom(f, "do", "Please do it for me", c.desktop)
			if err != nil {
				t.Fatal(err)
			}
			drawn, card := drawnPlan(t, f.Follow(accepted.TurnID, 0))
			if mode, _ := storedMode(t, f, card); drawn.Mode != "" || mode != "" {
				t.Errorf("the plan was drawn in mode %q and reads %q, want no choice made", drawn.Mode, mode)
			}
			answer, _ := lastToolAnswer(f, "p1")
			if !strings.Contains(answer.Content, "did not start by itself") ||
				!strings.Contains(answer.Content, c.why) {
				t.Errorf("the plan tool answered %q, want it to say it waits because %q", answer.Content,
					c.why)
			}
		})
	}
}

// A PLAN'S OWN QUESTION NEVER STARTS A PLAN (ADR-0186): the runner's question
// about a step, which the engine words, is not the person's typed request, so
// a plan it starts waits for their choice. Mutation: take the turn's input as
// the person's whatever asked it, and the new plan starts by itself.
func TestAPlansOwnQuestionNeverStartsAPlan(t *testing.T) {
	t.Parallel()
	f := runRig(t, evals.Call("p1", catalog.StartPlanTool, opsPlan), evals.Say("Planned."),
		evals.Call("p2", catalog.StartPlanTool, cloudPlan(true)), evals.Say("Planned again."))
	first, err := askFrom(f, "plan", "Bring the ops account into the company", true)
	if err != nil {
		t.Fatal(err)
	}
	_, card := drawnPlan(t, f.Follow(first.TurnID, 0))
	if err := chooseAuto(t.Context(), f, "choose", card); err != nil {
		t.Fatal(err)
	}
	// ASKED FROM THE DESKTOP APP, as its runner asks: only the question's
	// origin keeps the plan from starting.
	asked, err := f.Svc.Start(context.Background(), assistant.TurnStart{Person: f.Person,
		Conversation: f.Conversation, Key: evals.Key("asked"), Read: f.Grant("asked"),
		PlanStep:       &wire.PlanStepRequest{CardID: card, Step: "invite", Act: wire.PlanActAsk},
		DesktopBrowser: true})
	if err != nil {
		t.Fatal(err)
	}
	next, _ := drawnPlan(t, f.Follow(asked.TurnID, 0))
	if next.Mode != "" {
		t.Errorf("a plan started on the plan's own question was drawn in mode %q, want none", next.Mode)
	}
	answer, _ := lastToolAnswer(f, "p2")
	if !strings.Contains(answer.Content, "not to the person's own typed question") {
		t.Errorf("the plan tool answered %q, want it to say the question is not the person's", answer.Content)
	}
}

// A RESUMED SEGMENT NEVER STARTS A PLAN (ADR-0186): only a question's first
// segment, which no answer to a decision has reached, is the person's typed
// request. Mutation: keep the question's origin across the park, and the plan
// a resumed segment draws starts by itself.
func TestAResumedSegmentNeverStartsAPlan(t *testing.T) {
	t.Parallel()
	f := runRig(t, evals.Call("t1", catalog.CreateTaskTool, map[string]any{"title": "Follow it up"}),
		evals.Call("p1", catalog.StartPlanTool, cloudPlan(true)), evals.Say("Planned."))
	accepted, err := askFrom(f, "task", "File a follow-up, then invite the account at Google Cloud for me", true)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	proposed := f.Store.Proposals()
	if len(proposed) == 0 {
		t.Fatal("no task was proposed")
	}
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
	drawn, _ := drawnPlan(t, f.Follow(accepted.TurnID, resumed.AfterSeq))
	if drawn.Mode != "" {
		t.Errorf("a resumed segment's plan was drawn in mode %q, want none", drawn.Mode)
	}
	answer, _ := lastToolAnswer(f, "p1")
	if !strings.Contains(answer.Content, "not to the person's own typed question") {
		t.Errorf("the plan tool answered %q, want it to say the plan waits", answer.Content)
	}
}

// ONE QUESTION STARTS ONE PLAN (ADR-0186): an answer that asks to run a
// second plan after it started one draws the second waiting for the person's
// press, and tells the model why. Mutation: drop the turn's claim, and the
// second plan starts too.
func TestOneQuestionStartsOnePlan(t *testing.T) {
	t.Parallel()
	f := runRig(t, evals.Call("p1", catalog.StartPlanTool, cloudPlan(true)),
		evals.Call("p2", catalog.StartSetupPlanTool,
			map[string]any{"integration": "google_cloud", "run": true}),
		evals.Say("Starting with Google Cloud."))
	accepted, err := askFrom(f, "do", "Please do both for me in my browser", true)
	if err != nil {
		t.Fatal(err)
	}
	var cards []uuid.UUID
	for _, fr := range f.Follow(accepted.TurnID, 0) {
		if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardPlan &&
			!slices.Contains(cards, fr.Card.CardID) {
			cards = append(cards, fr.Card.CardID)
		}
	}
	if len(cards) != 2 {
		t.Fatalf("the answer drew %d plan cards, want 2", len(cards))
	}
	first, _ := storedMode(t, f, cards[0])
	second, _ := storedMode(t, f, cards[1])
	answer, _ := lastToolAnswer(f, "p2")
	if first != wire.PlanAuto || second != "" ||
		!strings.Contains(answer.Content, "started a plan already") {
		t.Errorf("the plans read modes %q and %q and the second answered %q, want the first "+
			"alone running", first, second, answer.Content)
	}
}
