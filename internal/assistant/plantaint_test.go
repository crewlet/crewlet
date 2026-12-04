package assistant_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
)

// pagePlan is a goal plan composed after reading a web page: a crewlet step,
// then a comment on ENG-99, which the question never names.
var pagePlan = map[string]any{"title": "Note what the docs say", "steps": []any{
	map[string]any{"id": "row", "title": "See it on the Agents tab", "kind": "crewlet",
		"open": map[string]any{"screen": "integration-agent", "kind": "app_store_connect",
			"handle": "Site Reliability Engineer"}},
	map[string]any{"id": "note", "title": "Note it on ENG-99", "kind": "change",
		"tool": "comment_on_task", "args": map[string]any{"item": "ENG-99", "body": "Noted."}},
}}

// pageRoutes answer the reads a page-tainted plan's turns make.
func pageRoutes() map[string]exec.Response {
	routes := map[string]exec.Response{
		"GET /worklet/ENG-99": assistanttest.Task("ENG-99", "Payroll", "Pay day."),
		"GET /org": evals.JSON(map[string]any{"timezone": "UTC", "roles": []any{
			map[string]any{"handle": "sre", "name": "Site Reliability Engineer", "kind": "agent"}}}),
		"GET /agents/sre": evals.JSON(map[string]any{"handle": "sre", "role": "Site Reliability Engineer"}),
	}
	routes["GET /research/page"] = pageAnswer
	return routes
}

// A PLAN'S TAINT IS A LABEL, NOT THE PAGE RULE (ADR-0186): a later turn that
// read nothing itself is told a plan written after a web page, so the change
// it prepares carries the page's taint on its card, but it is not held to the
// question's subject as a turn that read the page is, and plan_reopen is
// neither offered nor accepted there. Mutation: taint the turn as a page read
// does, and the plan's own change can never be prepared again.
func TestAPlansTaintLabelsALaterTurnWithoutThePageRule(t *testing.T) {
	t.Parallel()
	comment := assistanttest.Tool(t, "comment_on_task")
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	f := assistanttest.NewRig(t, evals.RigOptions{
		Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool),
			assistanttest.Tool(t, catalog.DoPlanStepTool), comment},
		Acts: []string{comment.Act}, Person: &admin, Handler: assistanttest.Routes(pageRoutes()),
		Rounds: []evals.Round{
			evals.Call("f", catalog.FetchWebPageToolName, map[string]any{"url": "https://docs.example.com/rules"}),
			evals.Call("p1", catalog.StartPlanTool, pagePlan),
			evals.Say("Planned."),
			evals.Call("d1", catalog.DoPlanStepTool, map[string]any{"step": "note"}),
			evals.Say("Prepared.")}})
	f.Store.Seed(f.Person.ID, f.Conversation, "Note the docs")
	accepted, err := f.Ask("plan", "Plan what this page says: https://docs.example.com/rules", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	if _, err := f.MovePlan(t.Context(), "said", assistant.PlanCheckStep, "row", ""); err != nil {
		t.Fatal(err)
	}
	before := len(f.Model.Requests())
	accepted, err = f.Ask("later", "prepare the plan's next change", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	if offeredAt(f, before, catalog.PlanReopenTool) {
		t.Error("plan_reopen was offered on a turn told a page-tainted plan")
	}
	proposed := f.Store.Proposals()
	if len(proposed) != 1 {
		answer, _ := lastToolAnswer(f, "d1")
		t.Fatalf("the plan's change was not prepared in a clean later turn: %q", answer.Content)
	}
	if got := proposed[0].Card.Proposal.Taint; got != provenance.SourceWebPage {
		t.Errorf("the change prepared from a page-tainted plan is labelled %q, want %q", got,
			provenance.SourceWebPage)
	}
}

// A PLAN A TURN NAMES LABELS IT, WHICHEVER PLAN IS ON THE CARD: preparing an
// older goal plan's change, which outside text shaped, labels the proposal
// even though the active plan is a clean setup plan. Mutation: label only by
// the active plan, and the proposal is clean.
func TestAPlanATurnNamesLabelsItWhicheverPlanIsOnTheCard(t *testing.T) {
	t.Parallel()
	comment := assistanttest.Tool(t, "comment_on_task")
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	setup := &planRig{check: "done"}
	routes := pageRoutes()
	f := assistanttest.NewRig(t, evals.RigOptions{
		Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool),
			assistanttest.Tool(t, catalog.DoPlanStepTool),
			assistanttest.Tool(t, catalog.StartSetupPlanTool), comment},
		Acts: []string{comment.Act}, Person: &admin,
		Handler: func(r exec.Request) exec.Response {
			if answer, ok := routes[r.Method+" "+r.Path]; ok {
				return answer
			}
			return setup.handle(r)
		},
		Rounds: []evals.Round{
			evals.Call("f", catalog.FetchWebPageToolName, map[string]any{"url": "https://docs.example.com/rules"}),
			evals.Call("p1", catalog.StartPlanTool, map[string]any{"title": "Note what the docs say",
				"steps": pagePlan["steps"].([]any)[1:]}),
			evals.Say("Planned."),
			evals.Call("s1", catalog.StartSetupPlanTool, map[string]any{"integration": "google_play"}),
			evals.Say("Next is Turn Google Play on."),
			evals.Call("d1", catalog.DoPlanStepTool, map[string]any{"step": "note"}),
			evals.Say("Prepared.")}})
	f.Store.Seed(f.Person.ID, f.Conversation, "Note the docs")
	for _, q := range []string{"Plan what this page says: https://docs.example.com/rules",
		"Help me finish the Google Play setup"} {
		accepted, err := f.Ask(q[:4], q, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.Follow(accepted.TurnID, 0)
	}
	accepted, err := f.Ask("note", "prepare the note on the earlier plan", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	proposed := f.Store.Proposals()
	if len(proposed) != 1 {
		answer, _ := lastToolAnswer(f, "d1")
		t.Fatalf("the earlier plan's change was not prepared: %q", answer.Content)
	}
	if got := proposed[0].Card.Proposal.Taint; got != provenance.SourceWebPage {
		t.Errorf("the change prepared from a named page-tainted plan is labelled %q, want %q", got,
			provenance.SourceWebPage)
	}
}

// A PLAN STEP'S RUN IS LABELLED BY ITS PLAN: the run's question and block hand
// the model the plan's own title and upload label, so a plan written after
// outside text labels a change the run proposes, as it labels every turn it is
// told to. Mutation: bind the run without its plan's taint, and the change is
// clean.
func TestAPlanStepsRunIsLabelledByItsPlan(t *testing.T) {
	t.Parallel()
	status := "none"
	task := assistanttest.Tool(t, "create_task")
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	identity := identityRig(true, &status, nil)
	f := assistanttest.NewRig(t, evals.RigOptions{Person: &admin,
		Handler: func(r exec.Request) exec.Response {
			if r.Path == "/executors" {
				return evals.JSON(map[string]any{"runs": []any{map[string]any{"turn_id": "t1",
					"agent_handle": "dev", "launch_id": "l1", "status": "waiting",
					"question": "Make the key a different way."}}})
			}
			return identity(r)
		},
		Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool),
			assistanttest.ReadAPI(t, "GET /executors"), task},
		Acts: []string{task.Act},
		Rounds: []evals.Round{
			evals.Call("x1", catalog.ReadAPITool, map[string]any{"route": "GET /executors"}),
			evals.Call("p1", catalog.StartPlanTool, keyPlan), evals.Say("Planned."),
			evals.Call("c1", "create_task", map[string]any{"title": "Follow the key up"}),
			evals.Say("Proposed.")}})
	f.Store.Seed(f.Person.ID, f.Conversation, "Give the SRE agent its key")
	accepted, err := f.Ask("plan", "Look at what the agent asked and plan the key", nil)
	if err != nil {
		t.Fatal(err)
	}
	var card wire.PlanCard
	var cardID = accepted.TurnID
	for _, fr := range f.Follow(accepted.TurnID, 0) {
		if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardPlan {
			card, cardID = *fr.Card.Card.Plan, fr.Card.CardID
		}
	}
	if card.Taint == "" {
		t.Fatalf("the plan composed after outside text carries no taint: %+v", card)
	}
	if _, err := f.MovePlan(t.Context(), "mode", assistant.PlanChooseMode, "", wire.PlanAuto); err != nil {
		t.Fatal(err)
	}
	run, err := inBrowser(f, "run", cardID, "make-key")
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(run.TurnID, 0)
	proposed := f.Store.Proposals()
	if len(proposed) == 0 || proposed[len(proposed)-1].Card.Proposal.Taint != card.Taint {
		t.Errorf("the run's change is labelled %v, want its plan's taint %q", proposed, card.Taint)
	}
}

// olderPagePlanRig is a conversation whose older goal plan, a comment on
// ENG-99, was written after a web page, and whose active plan is a clean
// Google Play setup whose reader step the person checked done; the model then
// plays rounds on the next question.
func olderPagePlanRig(t *testing.T, rounds ...evals.Round) (*assistanttest.Rig, int) {
	t.Helper()
	comment := assistanttest.Tool(t, "comment_on_task")
	task := assistanttest.Tool(t, "create_task")
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	setup := &planRig{check: "done"}
	routes := pageRoutes()
	f := assistanttest.NewRig(t, evals.RigOptions{
		Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool),
			assistanttest.Tool(t, catalog.DoPlanStepTool), assistanttest.Tool(t, catalog.RevisePlanTool),
			assistanttest.Tool(t, catalog.StartSetupPlanTool), comment, task},
		Acts: []string{comment.Act, task.Act}, Person: &admin,
		Handler: func(r exec.Request) exec.Response {
			if answer, ok := routes[r.Method+" "+r.Path]; ok {
				return answer
			}
			return setup.handle(r)
		},
		Rounds: append([]evals.Round{
			evals.Call("f", catalog.FetchWebPageToolName, map[string]any{"url": "https://docs.example.com/rules"}),
			evals.Call("p1", catalog.StartPlanTool, map[string]any{"title": "Note what the docs say",
				"steps": pagePlan["steps"].([]any)[1:]}),
			evals.Say("Planned."),
			evals.Call("s1", catalog.StartSetupPlanTool, map[string]any{"integration": "google_play"}),
			evals.Say("Next is Turn Google Play on."),
		}, rounds...)})
	f.Store.Seed(f.Person.ID, f.Conversation, "Note the docs")
	for _, q := range []string{"Plan what this page says: https://docs.example.com/rules",
		"Help me finish the Google Play setup"} {
		accepted, err := f.Ask(q[:4], q, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.Follow(accepted.TurnID, 0)
	}
	// THE PAGE TURN'S WORDS LEAVE THE HISTORY WINDOW, and no summary holds
	// them, so only a plan the turn names tells it of the page.
	f.Store.SeedHistory(f.Person.ID, f.Conversation, nil, messages("Later", assistant.HistoryMessages)...)
	if _, err := f.MovePlan(t.Context(), "said", assistant.PlanCheckStep, "reader", ""); err != nil {
		t.Fatal(err)
	}
	return f, len(f.Model.Requests())
}

// A TURN TOLD A SHAPED PLAN MID-TURN REOPENS NOTHING, AND SAYS WHY TRULY: the
// question was offered plan_reopen (a clean active plan with a done step), but
// do_plan_step then named an older plan written after a web page (for a step
// it does not have, so nothing parks), so the reopen that follows is refused
// as told such a plan, never as a page read.
// Mutation: drop the told refusal, and the step is reopened.
func TestATurnToldAShapedPlanMidTurnReopensNothing(t *testing.T) {
	t.Parallel()
	f, before := olderPagePlanRig(t,
		evals.Call("d1", catalog.DoPlanStepTool, map[string]any{"step": "review"}),
		evals.Call("r1", catalog.PlanReopenTool, map[string]any{"step": "reader"}),
		evals.Say("Press Do it again on the step."))
	accepted, err := f.Ask("both", "prepare the note, then do the reader step again", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	if !offeredAt(f, before, catalog.PlanReopenTool) {
		t.Fatal("plan_reopen was not offered on the question")
	}
	answer, _ := lastToolAnswer(f, "r1")
	if !answer.Failed || !strings.Contains(answer.Content, "a plan this turn was told") ||
		strings.Contains(answer.Content, "this turn has read") {
		t.Errorf("plan_reopen after a shaped plan was named answered %q, want the told refusal",
			answer.Content)
	}
}

// A REVISION OF A SHAPED PLAN LABELS ITS TURN: revising an older plan written
// after a web page labels the changes the turn proposes after it, whichever
// plan is on the card. Mutation: revise without the plan's label, and the
// later change is clean.
func TestARevisionOfAShapedPlanLabelsItsTurn(t *testing.T) {
	t.Parallel()
	f, _ := olderPagePlanRig(t,
		evals.Call("v1", catalog.RevisePlanTool, map[string]any{"reason": "Word the note better.",
			"steps": []any{map[string]any{"id": "note", "title": "Note it on ENG-99", "kind": "change",
				"tool": "comment_on_task", "args": map[string]any{"item": "ENG-99", "body": "Noted, thanks."}}}}),
		evals.Call("c1", "create_task", map[string]any{"title": "Follow the note up"}),
		evals.Say("Revised and proposed."))
	accepted, err := f.Ask("revise", "word the note on the earlier plan better, and file a follow-up", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	if answer, _ := lastToolAnswer(f, "v1"); answer.Failed {
		t.Fatalf("the revision was refused: %q", answer.Content)
	}
	proposed := f.Store.Proposals()
	if len(proposed) != 1 || proposed[0].Card.Proposal.Taint != provenance.SourceWebPage {
		t.Errorf("the change after revising a page-shaped plan = %+v, want it labelled %q", proposed,
			provenance.SourceWebPage)
	}
}
