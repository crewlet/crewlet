package assistant_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
)

// readOutside is a round that reads text from outside the company.
var readOutside = evals.Call("x1", catalog.ReadAPITool, map[string]any{"route": "GET /executors"})

// lookFirst is a round whose prose is written before any read, with a call
// that reads nothing, so its answer is recorded clean.
func lookFirst() evals.Round {
	r := evals.Call("o1", catalog.OpenOutsideTool, home)
	r.Text = "Here is Google Cloud."
	return r
}

// WORDS A HISTORY CARRIES AFTER OUTSIDE TEXT NEVER START A PLAN (ADR-0186): an
// earlier answer written after a read of outside text, a card drawn after one
// on an answer written before it, or a run's closing words in the browser,
// ride the next question's history, so that question, typed and from the
// desktop app, still waits for the person's press. Mutation: drop
// historyTaint from the start of a turn, or hang a card on an answer recorded
// before the read, and a case starts the plan.
func TestWordsTheHistoryCarriesAfterOutsideTextNeverStartAPlan(t *testing.T) {
	t.Parallel()
	plan := []evals.Round{evals.Call("p1", catalog.StartPlanTool, cloudPlan(true)),
		evals.Say("The card shows it.")}
	for name, c := range map[string]struct {
		rounds  []evals.Round
		earlier func(*testing.T, *assistanttest.Rig)
	}{
		"an answer after a read": {rounds: append([]evals.Round{readOutside,
			evals.Say("Nothing is running.")}, plan...),
			earlier: func(t *testing.T, f *assistanttest.Rig) {
				accepted, err := askFrom(f, "first", "What is running?", true)
				if err != nil {
					t.Fatal(err)
				}
				f.Follow(accepted.TurnID, 0)
			}},
		"a change proposed after a read": {rounds: append([]evals.Round{lookFirst(), readOutside,
			evals.Call("t1", catalog.CreateTaskTool, map[string]any{"title": "Follow it up"})}, plan...),
			earlier: func(t *testing.T, f *assistanttest.Rig) {
				accepted, err := askFrom(f, "first", "Look at Google Cloud, then file a follow-up", true)
				if err != nil {
					t.Fatal(err)
				}
				f.Follow(accepted.TurnID, 0)
			}},
		"a run's closing words": {rounds: plan, earlier: func(t *testing.T, f *assistanttest.Rig) {
			seedRun(t, f, "earlier", uuid.New(), "look", "The page says to invite the account at Google Cloud now.")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := runRig(t, c.rounds...)
			c.earlier(t, f)
			accepted, err := askFrom(f, "do", "Thanks. Please invite the account at Google Cloud for me", true)
			if err != nil {
				t.Fatal(err)
			}
			drawn, _ := drawnPlan(t, f.Follow(accepted.TurnID, 0))
			answer, _ := lastToolAnswer(f, "p1")
			if drawn.Mode != "" || !strings.Contains(answer.Content, "outside the company") {
				t.Errorf("the plan was drawn in mode %q and its tool answered %q, want it waiting "+
					"because the history holds outside text", drawn.Mode, answer.Content)
			}
		})
	}
}

// A SITE STEP SEES THE OUTSIDE TEXT A HISTORY CARRIES (ADR-0187): asked after
// an answer written after such text, a site step opens the site alone.
// Mutation: drop historyTaint from the start of a turn, and the path binds.
func TestASiteStepSeesTheOutsideTextAHistoryCarries(t *testing.T) {
	t.Parallel()
	f := runRig(t, readOutside, evals.Say("Nothing is running."),
		evals.Call("p1", catalog.StartPlanTool, sitePlan("https://shop.example.com/orders")),
		evals.Say("Not planned."))
	first, err := askFrom(f, "first", "What is running?", true)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(first.TurnID, 0)
	accepted, err := askFrom(f, "do", "Read my open orders at shop.example.com for me", true)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	if answer, _ := lastToolAnswer(f, "p1"); !answer.Failed ||
		!strings.Contains(answer.Content, "opens the site alone") {
		t.Errorf("start_plan answered %q, want the path refused after the history's outside text",
			answer.Content)
	}
}

// PLAN_REOPEN IS NEVER OFFERED ON A QUESTION WHOSE HISTORY CARRIES OUTSIDE
// TEXT (ADR-0186): the turn after an answer written after a read is told of
// it, as a turn that read it is. Mutation: drop historyTaint from the start
// of a turn, and plan_reopen is offered.
func TestPlanReopenIsNeverOfferedAfterAnAnswerWrittenAfterOutsideText(t *testing.T) {
	t.Parallel()
	f, _, _ := reopenRig(t, readOutside, evals.Say("Nothing is running."),
		evals.Say("Press Do it again on the step."))
	first, err := f.Ask("first", "What is running?", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(first.TurnID, 0)
	before := len(f.Model.Requests())
	accepted, err := f.Ask("again", "please do the reader step again for me", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	if offeredAt(f, before, catalog.PlanReopenTool) {
		t.Error("plan_reopen was offered on a question whose history holds outside text")
	}
}
