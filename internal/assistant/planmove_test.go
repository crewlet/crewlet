package assistant_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
)

// resumeInvite is plan_move's call working the invite step again.
func resumeInvite(id string) evals.Round {
	return evals.Call(id, catalog.PlanMoveTool, map[string]any{"move": catalog.MoveResume, "step": "invite"})
}

// refutedRun is the invite step run in the browser, ending already so, and
// then read missing by Crewlet's check after it: the run the plan's check
// contradicts. Its rounds are refutedRounds'.
func refutedRun(t *testing.T, f *assistanttest.Rig, card uuid.UUID, name string) {
	t.Helper()
	runStep(t, f, card, name, "invite",
		&wire.BrowserReport{URL: ascKeysURL, Title: "Users", Outline: "- main"}, &wire.BrowserReport{})
	f.Clock.Advance(wire.PlanCheckGap)
	if _, err := f.MovePlan(t.Context(), name+"-check", assistant.PlanCheckStep, "invite", ""); err != nil {
		t.Fatal(err)
	}
}

// refutedRounds are the model's rounds of one refutedRun.
func refutedRounds(id string) []evals.Round {
	return []evals.Round{evals.Call(id+"-read", catalog.BrowserReadTool, map[string]any{}),
		end(id+"-end", wire.PlanRunAlready, "The account is already invited and active."),
		evals.Say("It is already there.")}
}

// incidentRig is a plan the person started with Let Ask Crewlet do it whose
// outside step ran in the browser by itself as often as the plan runs it,
// each run ending already so while Crewlet's check reads it missing, so the
// step reads failed; then the plan asked its own question about it. rest are
// the model's rounds after the plan's question, which answers with asked.
// It answers the rig, the plan's card, and the index of the first request the
// second run made and the plan's question made.
func incidentRig(t *testing.T, asked []evals.Round, rest ...evals.Round) (*assistanttest.Rig, uuid.UUID,
	int, int) {
	t.Helper()
	rounds := append(refutedRounds("one"), refutedRounds("two")...)
	rounds = append(append(rounds, asked...), rest...)
	row := "needs_you"
	f, card := checkedRig(t, &row, rounds...)
	if err := chooseAuto(t.Context(), f, "start", card); err != nil {
		t.Fatal(err)
	}
	refutedRun(t, f, card, "one")
	second := len(f.Model.Requests())
	refutedRun(t, f, card, "two")
	s := stepOf(planNow(t, f, card, "failed"), "invite")
	if s.State != wire.PlanFailed || !plan.Refuted(s) || s.Run.Attempt != wire.PlanRunsByItself {
		t.Fatalf("the invite step reads %s with run %+v and check %+v, want failed after the plan's "+
			"own runs", s.State, s.Run, s.Check)
	}
	ask := len(f.Model.Requests())
	plansOwn, err := askStep(f, "missing", card, "invite", wire.PlanActMissing)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(plansOwn.TurnID, 0)
	return f, card, second, ask
}

// askFrom starts the person's own question text, from the desktop app or not.
func askFrom(t *testing.T, f *assistanttest.Rig, name, text string, desktop bool) int {
	t.Helper()
	before := len(f.Model.Requests())
	accepted, err := f.Svc.Start(t.Context(), assistant.TurnStart{Person: f.Person,
		Conversation: f.Conversation, Key: evals.Key(name), Read: f.Grant(name), Input: text,
		DesktopBrowser: desktop})
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	return before
}

// pressesOf is how many presses the plan counts on step since card's plan
// named it, and how many its last run answered.
func pressesOf(t *testing.T, f *assistanttest.Rig, card uuid.UUID, name, step string) (int, int) {
	t.Helper()
	s := stepOf(planNow(t, f, card, name), step)
	if s.Run == nil {
		return s.Presses, 0
	}
	return s.Presses, s.Run.Presses
}

// ASKED "PLEASE DO IT FOR ME" ON A FAILED STEP OF A RUNNING PLAN, THE CHAT
// MAKES THE MOVE ITSELF (ADR-0186). The plan ran its outside step by itself as
// often as it does, each run ending already so while Crewlet's check reads it
// missing; the person then asks from the desktop app. plan_move is offered,
// the plan beside the question tells the model to make the resume move rather
// than name a button, and the move records the person's press, which asks the
// plan's tab for one more run. Mutation: leave plan_move unoffered, word the
// plan without the move, or record the move without counting the press, and
// this fails.
func TestAPersonAskingToDoAFailedStepMovesThePlanFromTheChat(t *testing.T) {
	t.Parallel()
	f, card, _, _ := incidentRig(t, []evals.Round{evals.Say("The check still reads it missing.")},
		resumeInvite("m1"), evals.Say("Running it again in your browser."))
	at := askFrom(t, f, "ask", "please do it for me", true)
	if !offeredAt(f, at, catalog.PlanMoveTool) {
		t.Fatal("plan_move was not offered on the person's own question about a failed step")
	}
	told := requestsText(f.Model.Requests()[at])
	if !strings.Contains(told, "make the resume move with "+catalog.PlanMoveTool) {
		t.Errorf("the plan beside the question did not name the resume move:\n%s", told)
	}
	answer, _ := lastToolAnswer(f, "m1")
	if answer.Failed || !strings.Contains(answer.Content, "Recorded as the person's “"+wire.PlanLabelRetry+"”") {
		t.Fatalf("plan_move answered %q (failed %v), want the person's press recorded", answer.Content,
			answer.Failed)
	}
	if strings.Contains(answer.Content, "press “"+wire.PlanLabelRetry) {
		t.Errorf("plan_move's answer sends the person to a button: %q", answer.Content)
	}
	if pressed, answered := pressesOf(t, f, card, "after", "invite"); pressed <= answered {
		t.Errorf("the step counts %d presses against its run's %d, want a press since the run", pressed,
			answered)
	}
}

// THE PLAN'S OWN QUESTION NEVER MOVES THE PLAN, so a runner's message cannot
// approve its own next run (ADR-0186). The turn the plan asked is offered no
// move, a move it calls anyway is refused, and nothing is counted; the later
// turn's history marks that question as the plan's, not the person's.
// Mutation: offer the move on the plan's own question, take its call, or tell
// the plan's question as the person's in history, and this fails.
func TestThePlansOwnQuestionNeverMovesThePlan(t *testing.T) {
	t.Parallel()
	f, card, _, asked := incidentRig(t, []evals.Round{resumeInvite("m0"), evals.Say("Shall I try again?")},
		evals.Say("The plan works it."))
	if offeredAt(f, asked, catalog.PlanMoveTool) || offeredAt(f, asked, catalog.PlanReopenTool) {
		t.Error("the plan's own question was offered a move of the plan")
	}
	if answer, _ := lastToolAnswer(f, "m0"); !answer.Failed {
		t.Errorf("plan_move on the plan's own question answered %q, want it refused", answer.Content)
	}
	if pressed, answered := pressesOf(t, f, card, "after", "invite"); pressed > answered {
		t.Errorf("the plan's own question counted a press: %d against its run's %d", pressed, answered)
	}
	at := askFrom(t, f, "ask", "what happened?", true)
	if told := requestsText(f.Model.Requests()[at]); !strings.Contains(told,
		"The plan asked this in the engine's words, not the person") {
		t.Errorf("the later turn's history did not mark the plan's question as the plan's:\n%s", told)
	}
}

// FROM THE WEB DASHBOARD THE CHAT SAYS THE HONEST CAN'T: a browser step runs
// only in the desktop app's browser, so a resume asked from the web is
// refused with what the person can do there, never a button, and nothing is
// counted. Mutation: take the move from the web, or word its refusal as a
// press, and this fails.
func TestAMoveFromTheWebDashboardSaysWhatThePersonCanDo(t *testing.T) {
	t.Parallel()
	f, card, _, _ := incidentRig(t, []evals.Round{evals.Say("The check still reads it missing.")},
		resumeInvite("m1"), evals.Say("Open the desktop app."))
	askFrom(t, f, "ask", "please do it for me", false)
	answer, _ := lastToolAnswer(f, "m1")
	if !answer.Failed || !strings.Contains(answer.Content, "Crewlet desktop app") ||
		strings.Contains(answer.Content, "press “") {
		t.Errorf("plan_move from the web answered %q (failed %v), want refused naming the desktop app",
			answer.Content, answer.Failed)
	}
	if pressed, answered := pressesOf(t, f, card, "after", "invite"); pressed > answered {
		t.Errorf("a refused move counted a press: %d against its run's %d", pressed, answered)
	}
}

// A TURN THAT READ TEXT FROM OUTSIDE THE COMPANY NEVER MOVES THE PLAN: the
// move offered on the question is refused once the turn read such text, and
// the plan is left as it was. Mutation: drop the taint check from plan_move,
// and the plan is stopped by a turn holding text somebody outside wrote.
func TestATurnHoldingOutsideTextNeverMovesThePlan(t *testing.T) {
	t.Parallel()
	f, _, before := reopenRig(t,
		evals.Call("x1", catalog.ReadAPITool, map[string]any{"route": "GET /executors"}),
		evals.Call("m1", catalog.PlanMoveTool, map[string]any{"move": catalog.MoveStop}),
		evals.Say("Ask me again to stop it."))
	accepted, err := f.Ask("stop", "please stop the plan", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	if !offeredAt(f, before, catalog.PlanMoveTool) {
		t.Fatal("plan_move was not offered on the person's own question, so its refusal proves nothing")
	}
	answer, _ := lastToolAnswer(f, "m1")
	if !answer.Failed || !strings.Contains(answer.Content, "outside the company") {
		t.Errorf("plan_move after outside text answered %q (failed %v), want it refused", answer.Content,
			answer.Failed)
	}
	got, err := f.MovePlan(t.Context(), "read", assistant.PlanRead, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Stopped {
		t.Error("a turn holding outside text stopped the plan")
	}
}

// A PLAN WRITTEN AFTER OUTSIDE TEXT IS NEVER MOVED FROM THE CHAT: its
// titles may be that text's, so a later question of the person's own is not
// offered plan_move while the plan has a step to move. Mutation: offer the
// move whatever shaped the plan, and this fails.
func TestAPlanWrittenAfterOutsideTextIsNeverMovedFromTheChat(t *testing.T) {
	t.Parallel()
	f := shapedPlanRig(t, evals.Say("The row is next."))
	now, err := f.MovePlan(t.Context(), "now", assistant.PlanRead, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := plan.Current(now); !ok {
		t.Fatal("the plan has no current step, so plan_move's absence proves nothing")
	}
	if at := askFrom(t, f, "ask", "please do it for me", true); offeredAt(f, at, catalog.PlanMoveTool) {
		t.Error("plan_move was offered on a plan written after outside text")
	}
}

// A RUN THE CHECK CONTRADICTED IS FOLLOWED BY ONE THAT LOOKS FOR WHY: the
// second run of a step whose first ended already so, while Crewlet's check
// since reads it missing, is told to read where the step's record and the
// check's entries are listed and end naming the one thing that blocks it.
// Mutation: brief the second run as the first, and this fails.
func TestARunAfterAContradictedRunLooksForWhy(t *testing.T) {
	t.Parallel()
	f, _, second, _ := incidentRig(t, []evals.Round{evals.Say("The check still reads it missing.")})
	told := requestsText(f.Model.Requests()[second])
	if !strings.Contains(told, "looks again to find out why") ||
		!strings.Contains(told, "naming the one thing that blocks it") {
		t.Errorf("the run after a contradicted run was not told to look for why:\n%s", told)
	}
	if first := requestsText(f.Model.Requests()[2]); strings.Contains(first, "looks again to find out why") {
		t.Errorf("the first run was told to look again:\n%s", first)
	}
}
