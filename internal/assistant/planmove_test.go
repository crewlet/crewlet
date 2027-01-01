package assistant_test

import (
	"slices"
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
		&wire.BrowserReport{URL: apiKeysURL, Title: "Users", Outline: "- main"}, &wire.BrowserReport{})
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
// step reads failed; then the plan asked its own question about it from the
// desktop app. rest are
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
	// FROM THE DESKTOP APP, as its runner asks there, so no refusal of a
	// question from the web stands in for the plan's own question's.
	plansOwn, err := f.Svc.Start(t.Context(), assistant.TurnStart{Person: f.Person,
		Conversation: f.Conversation, Key: evals.Key("missing"), Read: f.Grant("missing"),
		PlanStep:       &wire.PlanStepRequest{CardID: card, Step: "invite", Act: wire.PlanActMissing},
		DesktopBrowser: true})
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(plansOwn.TurnID, 0)
	return f, card, second, ask
}

// askAt starts the person's own question text, from the desktop app or not, and
// answers the index of the first request it made.
func askAt(t *testing.T, f *assistanttest.Rig, name, text string, desktop bool) int {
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
// missing, so the runs' words (a page's) are in the history; the person then
// asks from the desktop app. Going on with the plan they started is still
// theirs to ask: plan_move is offered, the plan beside the question tells the
// model to make the resume move rather than name a button, and the move
// records the person's press, which asks the plan's tab for one more run.
// Mutation: leave plan_move unoffered after outside text, word the plan
// without the move, or record the move without counting the press, and this
// fails.
func TestAPersonAskingToDoAFailedStepMovesThePlanFromTheChat(t *testing.T) {
	t.Parallel()
	f, card, _, _ := incidentRig(t, []evals.Round{evals.Say("The check still reads it missing.")},
		resumeInvite("m1"), evals.Say("Running it again in your browser."))
	at := askAt(t, f, "ask", "please do it for me", true)
	if !offeredAt(f, at, catalog.PlanMoveTool) {
		t.Fatal("plan_move was not offered on the person's own question about a failed step")
	}
	told := requestsText(f.Model.Requests()[at])
	if !strings.Contains(told, "make the resume move with "+catalog.PlanMoveTool) {
		t.Errorf("the plan beside the question did not name the resume move:\n%s", told)
	}
	// THE RUNS' WORDS LABEL THE QUESTION, so the move it makes is the same
	// plan's, not a clean question's.
	if !strings.Contains(told, outsideReached) {
		t.Errorf("the plan beside the question was not held to the plan the person started:\n%s", told)
	}
	answer, _ := lastToolAnswer(f, "m1")
	if answer.Failed || !strings.Contains(answer.Content, "Recorded as the person's go-ahead") {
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
	at := askAt(t, f, "ask", "what happened?", true)
	if told := requestsText(f.Model.Requests()[at]); !strings.Contains(told,
		"The plan asked this in the engine's words, not the person") {
		t.Errorf("the later turn's history did not mark the plan's question as the plan's:\n%s", told)
	}
}

// A RUN OF THE PLAN'S OWN NEVER MOVES THE PLAN: the turn that works a step in
// the browser is the plan's, not the person's, so it is offered no move, a
// move it calls anyway is refused, and no press is counted that could start
// its own next run. Mutation: offer the move on a browser run, or take its
// call, and this fails.
func TestAPlansOwnBrowserRunNeverMovesThePlan(t *testing.T) {
	t.Parallel()
	row := "needs_you"
	f, card := checkedRig(t, &row, resumeInvite("m0"),
		evals.Call("r0", catalog.BrowserReadTool, map[string]any{}),
		end("e0", wire.PlanRunNotDone, "The invite form did not open."), evals.Say("It did not open."))
	at := len(f.Model.Requests())
	runStep(t, f, card, "run", "invite",
		&wire.BrowserReport{URL: apiKeysURL, Title: "Users", Outline: "- main"}, &wire.BrowserReport{})
	if offeredAt(f, at, catalog.PlanMoveTool) || offeredAt(f, at, catalog.PlanReopenTool) {
		t.Error("the plan's own browser run was offered a move of the plan")
	}
	if answer, _ := lastToolAnswer(f, "m0"); !answer.Failed {
		t.Errorf("plan_move on the plan's own browser run answered %q, want it refused", answer.Content)
	}
	if pressed, answered := pressesOf(t, f, card, "after", "invite"); pressed > answered {
		t.Errorf("the plan's own browser run counted a press: %d against its run's %d", pressed, answered)
	}
}

// EVERY MOVE FROM THE CHAT IS THE PERSON'S PRESS, held to the press's own
// rules: a check reads the step as the person, and one asked within the
// check's gap is refused, the plan checking on by itself; a mode or stop lands
// on the plan, and a needed step is never skipped. A check and a stop are
// asked after the plan's runs, whose words are in the history; a mode and a
// skip in a conversation no outside text reached, since only there are they
// the chat's to make. Mutation: map a move to another press, skip a needed
// step, or take a check inside its gap, and this fails.
func TestEachPlanMoveFromTheChatIsThePersonsPress(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		args  map[string]any
		said  string
		holds func(wire.PlanCard) bool
		soon  bool
		clean bool
	}{
		{name: "check too soon", args: map[string]any{"move": catalog.MoveCheck, "step": "invite"},
			said: "checked a moment ago, so it is not checked again yet", soon: true,
			holds: func(p wire.PlanCard) bool { return stepOf(p, "invite").State == wire.PlanFailed }},
		{name: "check", args: map[string]any{"move": catalog.MoveCheck, "step": "invite"},
			said: `Checked "`, holds: func(p wire.PlanCard) bool {
				s := stepOf(p, "invite")
				return s.Check != nil && s.Check.Outcome != wire.PlanCheckDone
			}},
		{name: "stop", args: map[string]any{"move": catalog.MoveStop}, said: "The plan is stopped",
			holds: func(p wire.PlanCard) bool { return p.Stopped }},
		{name: "mode", args: map[string]any{"move": catalog.MoveMode, "mode": string(wire.PlanGuide)},
			said: "Recorded as the person's “" + wire.PlanLabelGuide + "”", clean: true,
			holds: func(p wire.PlanCard) bool { return p.Mode == wire.PlanGuide }},
		{name: "skip a needed step", args: map[string]any{"move": catalog.MoveSkip, "step": "invite"},
			said: "cannot be skipped", clean: true, holds: func(p wire.PlanCard) bool {
				return !p.Stopped && stepOf(p, "invite").State != wire.PlanSkipped
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			move := []evals.Round{evals.Call("m1", catalog.PlanMoveTool, c.args), evals.Say("Done.")}
			var f *assistanttest.Rig
			var card uuid.UUID
			if c.clean {
				row := "needs_you"
				f, card = checkedRig(t, &row, move...)
				if err := chooseAuto(t.Context(), f, "start", card); err != nil {
					t.Fatal(err)
				}
			} else {
				f, card, _, _ = incidentRig(t, []evals.Round{evals.Say("The check still reads it missing.")},
					move...)
			}
			if !c.soon {
				f.Clock.Advance(wire.PlanCheckGap)
			}
			askAt(t, f, "ask", "please "+c.name, true)
			if answer, _ := lastToolAnswer(f, "m1"); !strings.Contains(answer.Content, c.said) {
				t.Errorf("plan_move %v answered %q, want %q", c.args, answer.Content, c.said)
			}
			if now := planNow(t, f, card, "after"); !c.holds(now) {
				t.Errorf("after plan_move %v the plan reads mode %q, stopped %v, invite %+v", c.args, now.Mode,
					now.Stopped, stepOf(now, "invite"))
			}
		})
	}
}

// outsideReached is the plan's wording once outside text reached the
// conversation: plan_move makes only the same plan's moves ([plan.Asked]).
const outsideReached = "Text from outside the company reached this conversation"

// AFTER OUTSIDE TEXT THE CHAT MOVES ONLY THE PLAN THE PERSON STARTED, AS THEY
// STARTED IT (ADR-0186): with the plan's runs' words in the history, the
// person's own words still go on with it, check it or stop it, but a change of
// how it is worked (either way), a skip, and a step a revision since their
// choice added are their press on the card, which each refusal names; the
// plan is left as it was. Mutation: let any of these moves through after
// outside text, or move a held step from the chat, and its case fails.
func TestAfterOutsideTextTheChatMovesOnlyThePlanThePersonStarted(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		args  map[string]any
		guide bool
		holds func(wire.PlanCard) bool
	}{
		{name: "walk me through it", args: map[string]any{"move": catalog.MoveMode, "mode": string(wire.PlanGuide)},
			holds: func(p wire.PlanCard) bool { return p.Mode == wire.PlanAuto }},
		{name: "let Ask Crewlet do it", args: map[string]any{"move": catalog.MoveMode, "mode": string(wire.PlanAuto)},
			guide: true, holds: func(p wire.PlanCard) bool { return p.Mode == wire.PlanGuide }},
		{name: "skip it", args: map[string]any{"move": catalog.MoveSkip, "step": "invite"},
			holds: func(p wire.PlanCard) bool { return stepOf(p, "invite").State == wire.PlanFailed }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f, card, _, _ := incidentRig(t, []evals.Round{evals.Say("The check still reads it missing.")},
				evals.Call("m1", catalog.PlanMoveTool, c.args), evals.Say("Press it on the card."))
			if c.guide {
				if _, err := f.MovePlan(t.Context(), "guide", assistant.PlanChooseMode, "", wire.PlanGuide); err != nil {
					t.Fatal(err)
				}
			}
			at := askAt(t, f, "ask", "please "+c.name, true)
			if !offeredAt(f, at, catalog.PlanMoveTool) {
				t.Fatal("plan_move was not offered on the plan the person started, so its refusal proves nothing")
			}
			answer, _ := lastToolAnswer(f, "m1")
			if !answer.Failed || !strings.Contains(answer.Content, "outside the company") ||
				!strings.Contains(answer.Content, "their press on the card") {
				t.Errorf("plan_move %v after outside text answered %q (failed %v), want it refused naming the "+
					"card's press", c.args, answer.Content, answer.Failed)
			}
			if now := planNow(t, f, card, "after"); !c.holds(now) || now.Stopped {
				t.Errorf("after plan_move %v the plan reads mode %q, stopped %v, invite %+v", c.args, now.Mode,
					now.Stopped, stepOf(now, "invite"))
			}
		})
	}
}

// A STEP A REVISION ADDED WAITS FOR THE PERSON'S PRESS, NOT THEIR WORDS, ONCE
// OUTSIDE TEXT REACHED THE CONVERSATION (ADR-0186): a run that read the
// vendor's page added a step after its own, which waits for their Continue.
// Asked in the chat to go on, the plan beside the question names that press,
// plan_reopen is not offered beside plan_move although a step is done, and a
// resume of the added step is refused with the step still held. Mutation:
// drop the held-step refusal, word a held step as the chat's move, or offer
// plan_reopen on the same plan's reach, and this fails.
func TestAfterOutsideTextAStepARevisionAddedWaitsForThePersonsPress(t *testing.T) {
	t.Parallel()
	second := map[string]any{"id": "revoke-second", "title": "Revoke the old key in the second project",
		"kind": "outside", "open": map[string]any{"integration": "acme_cloud", "root": "console", "which": "acme-prod", "path": "api-keys"},
		"verify": "Only the new key is active in the second project."}
	f, card := goalBrowserRig(t, revokePlan,
		evals.Call("r1", catalog.BrowserReadTool, map[string]any{}),
		adjust("j1", map[string]any{"add": []any{second}, "reason": "finding the old key in a second project"}),
		end("e1", wire.PlanRunDone, "Old key revoked in the first project."), evals.Say("Revoked."),
		evals.Call("m1", catalog.PlanMoveTool, map[string]any{"move": catalog.MoveResume, "step": "revoke-second"}),
		evals.Say("Press Continue on it."))
	runStep(t, f, card, "revoke", "revoke-old",
		&wire.BrowserReport{URL: apiKeysURL, Title: "API keys", Outline: "- main"}, &wire.BrowserReport{})
	if now := planNow(t, f, card, "held"); !slices.Equal(held(now), []string{"revoke-second"}) {
		t.Fatalf("the plan holds %v, want the added step, so the refusal proves nothing", held(now))
	}
	if done := stepOf(planNow(t, f, card, "done"), "revoke-old"); done.State != wire.PlanDone || !done.Reopenable {
		t.Fatalf("the first step reads %s, reopenable %v, so plan_reopen's absence proves nothing",
			done.State, done.Reopenable)
	}
	at := askAt(t, f, "ask", "please go on with the plan", true)
	if !offeredAt(f, at, catalog.PlanMoveTool) {
		t.Fatal("plan_move was not offered on the plan the person started, so its refusal proves nothing")
	}
	// A REOPEN IS NOT THE SAME PLAN'S MOVE, so it is not even offered.
	if offeredAt(f, at, catalog.PlanReopenTool) {
		t.Error("plan_reopen was offered after outside text, beside the same plan's moves")
	}
	if told := requestsText(f.Model.Requests()[at]); !strings.Contains(told, "press “"+wire.PlanLabelContinue+"” on it") {
		t.Errorf("the plan beside the question did not name the held step's press:\n%s", told)
	}
	answer, _ := lastToolAnswer(f, "m1")
	if !answer.Failed || !strings.Contains(answer.Content, "waits for their own press on the card") {
		t.Errorf("a resume of the added step answered %q (failed %v), want it refused", answer.Content,
			answer.Failed)
	}
	if now := planNow(t, f, card, "after"); !slices.Equal(held(now), []string{"revoke-second"}) {
		t.Errorf("after the refused resume the plan holds %v, want the added step still held", held(now))
	}
}

// A REVISION WHOSE HOLD DID NOT RECORD HOLDS EVERY STEP FROM THE CHAT: the
// run's adjust_plan adds a step, its card is drawn, and the record that would
// hold the step for the person's press fails. After outside text the person's
// "go on" is then refused rather than working the added step, since the store
// cannot say which steps the revision holds. Mutation: drop the recorded
// revision check from [samePlanRefusal], and the added step is worked.
func TestARevisionWhoseHoldDidNotRecordWaitsForThePersonsPress(t *testing.T) {
	t.Parallel()
	second := map[string]any{"id": "revoke-second", "title": "Revoke the old key in the second project",
		"kind": "outside", "open": map[string]any{"integration": "acme_cloud", "root": "console", "which": "acme-prod", "path": "api-keys"},
		"verify": "Only the new key is active in the second project."}
	f, card := goalBrowserRig(t, revokePlan,
		evals.Call("r1", catalog.BrowserReadTool, map[string]any{}),
		adjust("j1", map[string]any{"add": []any{second}, "reason": "finding the old key in a second project"}),
		end("e1", wire.PlanRunDone, "Old key revoked in the first project."), evals.Say("Revoked."),
		evals.Call("m1", catalog.PlanMoveTool, map[string]any{"move": catalog.MoveResume, "step": "revoke-second"}),
		evals.Say("Press Continue on it."))
	f.Store.FailMoves(func(w assistant.Write) bool { return slices.Contains(w.Steps, "revise") })
	runStep(t, f, card, "revoke", "revoke-old",
		&wire.BrowserReport{URL: apiKeysURL, Title: "API keys", Outline: "- main"}, &wire.BrowserReport{})
	f.Store.FailMoves(nil)
	now := planNow(t, f, card, "held")
	if cur, ok := plan.Current(now); !ok || cur.ID != "revoke-second" || len(held(now)) != 0 {
		t.Fatalf("the plan is on %+v holding %v, want the added step current and unheld, so the "+
			"refusal proves something", cur, held(now))
	}
	before, _ := pressesOf(t, f, card, "before", "revoke-second")
	askAt(t, f, "ask", "please go on with the plan", true)
	answer, _ := lastToolAnswer(f, "m1")
	if !answer.Failed || !strings.Contains(answer.Content, "latest revision is not recorded") {
		t.Errorf("a resume of the added step answered %q (failed %v), want it refused", answer.Content,
			answer.Failed)
	}
	if after, _ := pressesOf(t, f, card, "after", "revoke-second"); after != before {
		t.Errorf("the refused resume counted a press: %d, then %d", before, after)
	}
}

// A QUESTION A CARD OFFERED NEVER MOVES THE PLAN: a brief's follow-up sends
// words Ask Crewlet wrote, so even on the plan the person started it is not
// offered plan_move, and nothing is counted. Mutation: count the card's
// question as the person's typed words, and this fails.
func TestAQuestionACardOfferedNeverMovesThePlan(t *testing.T) {
	t.Parallel()
	const ask = "please do it for me"
	f, card, _, _ := incidentRig(t, []evals.Round{evals.Say("The check still reads it missing.")},
		resumeInvite("m1"), evals.Say("The plan works it."))
	seedOffer(t, f, "offer", briefOffering("What is waiting?", ask))
	if at := askAt(t, f, "ask", ask, true); offeredAt(f, at, catalog.PlanMoveTool) {
		t.Error("plan_move was offered on a question a card offered")
	}
	if pressed, answered := pressesOf(t, f, card, "after", "invite"); pressed > answered {
		t.Errorf("a card's question counted a press: %d against its run's %d", pressed, answered)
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
	askAt(t, f, "ask", "please do it for me", false)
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

// A TURN THAT READ TEXT FROM OUTSIDE THE COMPANY ITSELF NEVER MOVES THE PLAN:
// the move offered on the question is refused once the turn read such text,
// even a stop of the plan the person started, and the plan is left as it
// was. Mutation: drop the turn's own read from plan_move's check, and the
// plan is stopped by a turn holding text somebody outside wrote.
func TestATurnHoldingOutsideTextNeverMovesThePlan(t *testing.T) {
	t.Parallel()
	f, _, _ := reopenRig(t,
		evals.Call("x1", catalog.ReadAPITool, map[string]any{"route": "GET /executors"}),
		evals.Call("m1", catalog.PlanMoveTool, map[string]any{"move": catalog.MoveStop}),
		evals.Say("Ask me again to stop it."))
	if _, err := f.MovePlan(t.Context(), "start", assistant.PlanChooseMode, "", wire.PlanAuto); err != nil {
		t.Fatal(err)
	}
	before := len(f.Model.Requests())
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

// A PLAN WRITTEN AFTER OUTSIDE TEXT MOVES FROM THE CHAT ONLY ONCE THE PERSON
// STARTED IT (ADR-0186): its titles may be that text's, so before their
// choice on the card a question of their own is not offered plan_move; after
// it, their words stop the plan they started. Mutation: offer the move before
// their choice, or refuse the same plan's stop after it, and this fails.
func TestAPlanWrittenAfterOutsideTextMovesFromTheChatOnlyOnceStarted(t *testing.T) {
	t.Parallel()
	f := shapedPlanRig(t, evals.Say("The row is next."),
		evals.Call("m1", catalog.PlanMoveTool, map[string]any{"move": catalog.MoveStop}),
		evals.Say("Stopped."))
	now, err := f.MovePlan(t.Context(), "now", assistant.PlanRead, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := plan.Current(now); !ok || now.Taint == "" {
		t.Fatalf("the plan has no current step or no label (%q), so plan_move's absence proves nothing",
			now.Taint)
	}
	if at := askAt(t, f, "ask", "please do it for me", true); offeredAt(f, at, catalog.PlanMoveTool) {
		t.Error("plan_move was offered on a plan written after outside text that the person has not started")
	}
	if _, err := f.MovePlan(t.Context(), "start", assistant.PlanChooseMode, "", wire.PlanGuide); err != nil {
		t.Fatal(err)
	}
	if at := askAt(t, f, "stop", "please stop the plan", true); !offeredAt(f, at, catalog.PlanMoveTool) {
		t.Fatal("plan_move was not offered on the plan the person started")
	}
	answer, _ := lastToolAnswer(f, "m1")
	if now, err := f.MovePlan(t.Context(), "after", assistant.PlanRead, "", ""); err != nil || !now.Stopped {
		t.Errorf("the person's stop of the plan they started answered %q, and the plan reads stopped %v (%v)",
			answer.Content, now.Stopped, err)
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
	if !strings.Contains(told, "find out why before you end it") ||
		!strings.Contains(told, "naming the one thing that blocks it") {
		t.Errorf("the run after a contradicted run was not told to look for why:\n%s", told)
	}
	if first := requestsText(f.Model.Requests()[2]); strings.Contains(first, "find out why before you end it") {
		t.Errorf("the first run was told to look again:\n%s", first)
	}
}
