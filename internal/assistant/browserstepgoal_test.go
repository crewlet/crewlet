package assistant_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/iam"
)

// revokePlan is start_plan's call revoking an agent's old key at Acme Cloud, then
// telling the team: two outside steps, neither bringing a file.
var revokePlan = map[string]any{"title": "Retire the SRE agent's old key", "steps": []any{
	map[string]any{"id": "revoke-old", "title": "Revoke the old key at Acme Cloud", "kind": "outside",
		"open":   map[string]any{"integration": "acme_cloud", "root": "console", "which": "acme-prod", "path": "api-keys"},
		"verify": "Only the new key is active under API Keys."},
	map[string]any{"id": "tell-team", "title": "Tell the team the old key is gone", "kind": "outside",
		"open":   map[string]any{"integration": "acme_cloud", "root": "console", "which": "acme-prod", "path": "api-keys"},
		"verify": "The team says so."},
}}

// goalBrowserRig is a rig whose conversation holds plan, a goal plan drawn by
// its first turn, and whose model then plays rounds; it answers the plan's card.
func goalBrowserRig(t *testing.T, plan map[string]any, rounds ...evals.Round) (*assistanttest.Rig, uuid.UUID) {
	t.Helper()
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	f := assistanttest.NewRig(t, evals.RigOptions{Person: &admin, Handler: (&keyRig{}).handle,
		Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool)},
		Rounds: append([]evals.Round{evals.Call("p1", catalog.StartPlanTool, plan), evals.Say("Planned.")},
			rounds...)})
	f.Store.Seed(f.Person.ID, f.Conversation, "Work on the SRE agent's key")
	accepted, err := f.Ask("plan", "Work on the SRE agent's Acme Cloud key", nil)
	if err != nil {
		t.Fatal(err)
	}
	var card uuid.UUID
	for _, fr := range f.Follow(accepted.TurnID, 0) {
		if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardPlan {
			card = fr.Card.CardID
		}
	}
	if card == uuid.Nil {
		answer, _ := lastToolAnswer(f, "p1")
		t.Fatalf("no plan was drawn: %s", answer.Content)
	}
	return f, card
}

// runStep works step in the browser through reports, one per browser call
// the run parks on, in order.
func runStep(t *testing.T, f *assistanttest.Rig, card uuid.UUID, name, step string,
	reports ...*wire.BrowserReport) {
	t.Helper()
	run, err := inBrowser(f, name, card, step)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(run.TurnID, 0)
	for _, r := range reports {
		resumeBrowser(t, f, run.TurnID, wire.ProposalApplied, r, nil)
	}
}

// A STEP WHOSE GOAL ALREADY HOLDS IS ALREADY SO, AND THE PLAN MOVES ON
// (ADR-0186). A revoke step whose run read API Keys and found every old key
// already revoked ends `already`: the plan records the run's line, counts the
// step done, tells the model so, and makes the next step current. A run that
// read no page cannot say so, and is recorded not done. Mutation: count only
// a done run, record an already as not done, or take one with no read, and
// this fails.
func TestABrowserStepWhoseGoalAlreadyHoldsIsAlreadySoAndThePlanMovesOn(t *testing.T) {
	t.Parallel()
	const said = "Nothing to revoke: every old key is already revoked."
	f, card := goalBrowserRig(t, revokePlan,
		end("e0", wire.PlanRunAlready, "Nothing to revoke."), evals.Say("Nothing to do."),
		evals.Call("r1", catalog.BrowserReadTool, map[string]any{}),
		end("e1", wire.PlanRunAlready, said), evals.Say("Every old key was already revoked."))
	runStep(t, f, card, "unread", "revoke-old", &wire.BrowserReport{})
	if s := stepOf(planNow(t, f, card, "r0"), "revoke-old"); s.State == wire.PlanDone || s.Run == nil ||
		s.Run.Outcome != wire.PlanRunNotDone {
		t.Errorf("an already with no page read left the step %s with %+v, want not done", s.State, s.Run)
	}
	runStep(t, f, card, "revoke", "revoke-old",
		&wire.BrowserReport{URL: apiKeysURL, Title: "API keys", Outline: "- main"}, &wire.BrowserReport{})
	plan := planNow(t, f, card, "r1")
	s := stepOf(plan, "revoke-old")
	if s.State != wire.PlanDone || s.Run == nil || s.Run.Outcome != wire.PlanRunAlready || s.Run.Said != said {
		t.Errorf("a run that found the goal met left the step %s with %+v, want done and already so",
			s.State, s.Run)
	}
	if next := stepOf(plan, "tell-team"); next.State != wire.PlanNext {
		t.Errorf("after the already-so step the next step is %s, want next", next.State)
	}
	if answer, _ := lastToolAnswer(f, "e1"); !strings.Contains(answer.Content, "records the step already so") {
		t.Errorf("the model was not told the step is already so:\n%s", answer.Content)
	}
}

// A STEP THAT BRINGS A FILE IS DECIDED BY WHETHER ONE CAME (ADR-0186), never by
// what the model said, so a run judging the plan rather than its own step
// cannot hold it back. A run that made and downloaded the key but said
// not_done (the next step still waiting) is recorded done in the engine's
// words; one that says already or done with no file is not done, and one
// that says not_done keeps its own line, recorded as one plain line.
// Mutation: trust the model's outcome on a step with an upload, or let it be
// already so, and this fails.
func TestAStepThatBringsAFileIsDecidedByWhetherOneCame(t *testing.T) {
	t.Parallel()
	f, card := goalBrowserRig(t, fileKeyPlan,
		end("e1", wire.PlanRunAlready, "A key already exists for this project."), evals.Say("Already there."),
		end("e2", wire.PlanRunDone, "Key made."), evals.Say("Made."),
		end("e3", wire.PlanRunNotDone, "**Not done:**\n- The sign-in was left."), evals.Say("Sign in first."),
		evals.Call("a1", catalog.BrowserActTool, map[string]any{"snapshot_id": uuid.NewString(),
			"action": "click", "ref": 9}),
		end("e4", wire.PlanRunNotDone, "I made the new key and downloaded it. What's left: hand it in."),
		evals.Say("The key is made."))
	if b := stepOf(planNow(t, f, card, "r0"), "make-key").Browser; b == nil || b.Upload != "hand-in-key" {
		t.Fatalf("the key step uploads to %+v, want the hand-in step", b)
	}
	for i, c := range []struct {
		name    string
		reports []*wire.BrowserReport
		want    wire.PlanRunOutcome
		said    string
	}{
		{"already", []*wire.BrowserReport{{}}, wire.PlanRunNotDone,
			"No file came from the browser, so the step is not done."},
		{"done", []*wire.BrowserReport{{}}, wire.PlanRunNotDone,
			"No file came from the browser, so the step is not done."},
		{"not-done", []*wire.BrowserReport{{}}, wire.PlanRunNotDone, "Not done: The sign-in was left."},
		{"made", []*wire.BrowserReport{{URL: apiKeysURL, Title: "API keys",
			Ready: []string{"AuthKey_ABCDE12345.p8"}}, {}}, wire.PlanRunDone,
			"The file came from the browser, so the step is done."},
	} {
		runStep(t, f, card, c.name, "make-key", c.reports...)
		s := stepOf(planNow(t, f, card, c.name+"-read"), "make-key")
		if s.Run == nil || s.Run.Outcome != c.want || s.Run.Said != c.said {
			t.Errorf("run %d (%s) recorded %+v, want %s saying %q", i, c.name, s.Run, c.want, c.said)
		}
		if done := s.State == wire.PlanDone; done != (c.want == wire.PlanRunDone) {
			t.Errorf("run %d (%s) left the step %s", i, c.name, s.State)
		}
	}
	if answer, _ := lastToolAnswer(f, "e1"); !strings.Contains(answer.Content, "never already so") {
		t.Errorf("the model was not told a step that brings a file is never already so:\n%s", answer.Content)
	}
}
