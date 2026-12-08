package assistant_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/iam"
)

const keyStep = "guide-generate-a-team-api-key"

// planNow is the rig's plan card as the person reads it now.
func planNow(t *testing.T, f *assistanttest.Rig, card uuid.UUID, grant string) wire.PlanCard {
	t.Helper()
	ctx := t.Context()
	c, err := f.Svc.PlanCardOf(ctx, f.Person, card)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := f.Svc.Plan(ctx, f.Person, c, f.Grant(grant), assistant.PlanRead, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

// end is browser_end's call with its outcome and line.
func end(id string, outcome wire.PlanRunOutcome, said string) evals.Round {
	return evals.Call(id, catalog.BrowserEndTool, map[string]any{"outcome": string(outcome), "said": said})
}

// A BROWSER STEP ADVANCES ONLY ON AN END THE ENGINE VALIDATED (ADR-0186). Of
// three runs of one step: a hand-off the person never finished ends the turn
// with nothing recorded; a run that ends claiming done though no file came
// from the browser (a key that already existed) is recorded not done; only a
// run whose key file reached the tab and then ended done moves the plan on,
// with the run's line. Every run is drawn in its step: the turn names it.
// Mutation: record browser_end's outcome as asked, or leave the run out of
// the plan's state, and this fails.
func TestABrowserStepIsDoneOnlyOnAnEndTheEngineValidated(t *testing.T) {
	t.Parallel()
	f, _, card := browserRig(t,
		evals.Call("h1", catalog.BrowserHandoffTool, map[string]any{"kind": "sign-in",
			"message": "Sign in to Apple, then press Continue."}),
		evals.Say("You did not finish signing in; press the step's button again when ready."),
		end("e1", wire.PlanRunDone, "A key already exists for this team."),
		evals.Say("A key already exists, so nothing was made."),
		evals.Call("a1", catalog.BrowserActTool, map[string]any{"snapshot_id": uuid.NewString(),
			"action": "click", "ref": 9}),
		end("e2", wire.PlanRunDone, "Key ABCDE12345 made and downloaded."),
		evals.Say("The key is made; save it on the next step."))

	left, _ := browse(t, f, card, "left")
	after := resumeBrowser(t, f, left.TurnID, wire.ProposalFailed,
		&wire.BrowserReport{Code: wire.BrowserCancelled}, nil)
	if done := evals.Last(after, wire.EventDone); done == nil || done.Done.State != wire.TurnCompleted {
		t.Fatalf("the run whose hand-off was left ended %+v, want completed", done)
	}
	if s := stepOf(planNow(t, f, card, "r1"), keyStep); s.State != wire.PlanNext || s.Run != nil {
		t.Errorf("after a hand-off left the step is %s with run %+v, want next and none", s.State, s.Run)
	}

	exists, _ := browse(t, f, card, "exists")
	resumeBrowser(t, f, exists.TurnID, wire.ProposalApplied, &wire.BrowserReport{}, nil)
	s := stepOf(planNow(t, f, card, "r2"), keyStep)
	if s.State != wire.PlanNext || s.Run == nil || s.Run.Outcome != wire.PlanRunNotDone ||
		s.Run.TurnID != exists.TurnID {
		t.Errorf("a done with no file left the step %s with run %+v, want next and not done", s.State, s.Run)
	}
	if answer, _ := lastToolAnswer(f, "e1"); !strings.Contains(answer.Content, "none came from the browser") {
		t.Errorf("the model was not told the done was refused:\n%s", answer.Content)
	}

	made, _ := browse(t, f, card, "made")
	resumeBrowser(t, f, made.TurnID, wire.ProposalApplied, &wire.BrowserReport{URL: ascKeysURL,
		Title: "Integrations", Ready: []string{"AuthKey_ABCDE12345.p8"}}, nil)
	resumeBrowser(t, f, made.TurnID, wire.ProposalApplied, &wire.BrowserReport{}, nil)
	plan := planNow(t, f, card, "r3")
	s = stepOf(plan, keyStep)
	if s.State != wire.PlanDone || s.Run == nil || s.Run.Outcome != wire.PlanRunDone ||
		s.Run.Said != "Key ABCDE12345 made and downloaded." {
		t.Errorf("a done whose file arrived left the step %s with run %+v, want done with its line", s.State, s.Run)
	}
	if next := stepOf(plan, "issuer_id"); next.State != wire.PlanNext {
		t.Errorf("after the key step the plan's next step is %s, want the issuer ID next", next.State)
	}
	if answer, _ := lastToolAnswer(f, "a1"); !strings.Contains(answer.Content, "is ready for the plan's step") {
		t.Errorf("the model was not told the file is held for the next step:\n%s", answer.Content)
	}

	transcript, err := f.Svc.Transcript(context.Background(), f.Person, f.Conversation)
	if err != nil {
		t.Fatal(err)
	}
	bound := 0
	for _, turn := range transcript.Turns {
		if b := turn.Browser; b != nil {
			bound++
			if b.Step != keyStep || b.PlanID != plan.PlanID {
				t.Errorf("turn %s names %+v, want the key step of plan %s", turn.TurnID, b, plan.PlanID)
			}
		}
	}
	if bound != 3 {
		t.Errorf("%d turns name the step they worked, want the three runs", bound)
	}
}

// AN ANSWER THAT LEAVES ITS BROWSER STEP OPEN IS SENT BACK. A model that
// reads a sign-in page and answers "I'll hand it to you" without calling the
// hand-off would end the turn with the step open and nothing waiting on the
// person; the loop's review hands it back once, and the hand-off it then calls
// parks the turn on the person. Mutation: drop the review's browser note and
// the turn completes in prose.
func TestAnAnswerLeavingItsBrowserStepOpenIsSentBack(t *testing.T) {
	t.Parallel()
	f, _, card := browserRig(t,
		evals.Say("The page is asking you to sign in to Apple, so I'll hand it to you."),
		evals.Call("h1", catalog.BrowserHandoffTool, map[string]any{"kind": "sign-in",
			"message": "Sign in to Apple, then press Continue."}))
	_, frames := browse(t, f, card, "signin")
	if done := evals.Last(frames, wire.EventDone); done == nil || done.Done.State != wire.TurnWaitingForApproval {
		t.Fatalf("the turn ended %+v, want it waiting on the person's sign-in", done)
	}
	if !strings.Contains(f.Model.Prompts(), "is still open, and answering now ends it") {
		t.Error("the model was not told its answer leaves the step open")
	}
	var label string
	for _, fr := range frames {
		if fr.Kind == wire.EventStep && fr.Step.Tool == catalog.BrowserHandoffTool {
			label = fr.Step.Label
		}
	}
	if label != "Your turn in your browser: Sign in to Apple, then press Continue." {
		t.Errorf("the hand-off's step reads %q, want the person's cue", label)
	}
}

// THE DESKTOP HINT CHANGES WORDS, NEVER TOOLS (ADR-0186). A question asked
// from the desktop app about a plan whose current step works in the browser
// is told first that the person starts the plan by pressing one of the ways
// to work it, naming no other press, then, once they chose Let Ask Crewlet do
// it, that the plan works that step by itself with nothing to press, and is offered no
// browser tool: only a structured request from the plan binds a turn to a
// scope. Asked from a browser, the same question is told to do the step at the
// vendor. Mutation: offer browser tools on the hint, drop the hint's words, or
// name a press for a step the plan works itself, and this fails.
func TestTheDesktopHintChangesTheWordsAndNeverOffersABrowserTool(t *testing.T) {
	t.Parallel()
	f, _, card := browserRig(t, evals.Say("Choose how to work the plan first."),
		evals.Say("The plan is working that step in your browser."),
		evals.Say("Do it at App Store Connect."))
	ask := func(name string, desktop bool) string {
		before := len(f.Model.Requests())
		accepted, err := f.Svc.Start(context.Background(), assistant.TurnStart{Person: f.Person,
			Conversation: f.Conversation, Key: evals.Key(name), Read: f.Grant(name),
			Input: "please do it in my browser", DesktopBrowser: desktop})
		if err != nil {
			t.Fatal(err)
		}
		f.Follow(accepted.TurnID, 0)
		for _, name := range []string{catalog.BrowserReadTool, catalog.BrowserActTool,
			catalog.BrowserHandoffTool, catalog.BrowserEndTool} {
			if offeredAt(f, before, name) {
				t.Errorf("a question with the desktop hint %v was offered %s", desktop, name)
			}
		}
		msgs := f.Model.Requests()[before].Messages
		return msgs[len(msgs)-1].Content
	}
	unchosen := ask("unchosen", true)
	if !strings.Contains(unchosen, "has not started the plan yet") ||
		!strings.Contains(unchosen, "“"+wire.PlanLabelAuto+"”") ||
		!strings.Contains(unchosen, "their choice of one starts it") ||
		!strings.Contains(unchosen, "make that move with "+catalog.PlanMoveTool) ||
		strings.Contains(unchosen, "Proceed") {
		t.Errorf("a desktop question before the plan was started was told:\n%s", unchosen)
	}
	c, err := f.Svc.PlanCardOf(t.Context(), f.Person, card)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Svc.ChooseMode(t.Context(), f.Person, c, f.Grant("fast"), "fast", 1,
		"key-fast"); !errors.Is(err, assistant.ErrPlanStep) {
		t.Errorf("a mode the plan has no word for answers %v, want ErrPlanStep", err)
	}
	chosen, err := f.Svc.ChooseMode(t.Context(), f.Person, c, f.Grant("mode"), wire.PlanAuto, 1,
		"key-mode")
	if err != nil || chosen.Mode != wire.PlanAuto {
		t.Fatalf("choose Let Ask Crewlet do it: %+v, %v", chosen.Mode, err)
	}
	if again := planNow(t, f, card, "reread"); again.Mode != wire.PlanAuto {
		t.Errorf("the plan read again is in mode %q, want the one chosen", again.Mode)
	}
	desktop := ask("desktop", true)
	if !strings.Contains(desktop, "The plan is running") || !strings.Contains(desktop,
		"Now on step “Generate a team API key” (App Store Connect): the dashboard works it in the "+
			"person's desktop browser by itself, with nothing to press") ||
		!strings.Contains(desktop, "desktop app") {
		t.Errorf("the desktop question was not told the plan works the step itself:\n%s", desktop)
	}
	browser := ask("browser", false)
	if strings.Contains(browser, "The plan is running") ||
		!strings.Contains(browser, "do it at App Store Connect from the page the step links") {
		t.Errorf("a question from a browser was told the desktop plan's words:\n%s", browser)
	}
}

// A LINK THE PLAN'S CURRENT STEP CARRIES IS NEVER SHOWN AGAIN. The model asked
// for the key page the step already links is answered without a card, told to
// name the step, and is not then asked to add the vendor's link. Mutation:
// draw the card whatever the plan carries, and this fails.
func TestALinkThePlansCurrentStepCarriesIsNotShownAgain(t *testing.T) {
	t.Parallel()
	f, _, _ := browserRigWith(t, []string{catalog.OpenOutsideTool},
		evals.Call("o1", catalog.OpenOutsideTool, map[string]any{"integration": "app_store_connect",
			"place": "api_keys"}),
		evals.Say("Next is Generate a team API key: the plan works it in your browser."))
	accepted, err := f.Ask("again", "where do I make the key?", nil)
	if err != nil {
		t.Fatal(err)
	}
	frames := f.Follow(accepted.TurnID, 0)
	for _, fr := range frames {
		if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardOpenOutside {
			t.Errorf("the step's own page was linked again: %+v", fr.Card.Card.OpenOutside)
		}
	}
	answer, _ := lastToolAnswer(f, "o1")
	// THE MODEL IS TOLD NOTHING NEW IS ON SCREEN and which button of the step
	// to name, in the card's own words: never a card to point at.
	for _, want := range []string{"none is on screen", "“I've done it”", "never point at a link"} {
		if !strings.Contains(answer.Content, want) {
			t.Errorf("the model was told %q, want %q in it", answer.Content, want)
		}
	}
	if done := evals.Last(frames, wire.EventDone); done == nil || done.Done.State != wire.TurnCompleted {
		t.Errorf("the turn ended %+v, want completed without a review round", done)
	}
}

// A REPLACED PLAN IS NOT WORKED IN THE BROWSER. Once a newer plan is drawn in
// the conversation, the older card's step is refused before anything is
// recorded: the newer plan is the one the person acts on. Mutation: bind any
// plan card of the conversation, and this fails.
func TestAReplacedPlanIsNotWorkedInTheBrowser(t *testing.T) {
	t.Parallel()
	f, _, card := browserRig(t,
		evals.Call("p2", catalog.StartSetupPlanTool, map[string]any{"integration": "app_store_connect"}),
		evals.Say("Here is the plan again."))
	accepted, err := f.Ask("again", "start over", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	if _, err := inBrowser(f, "old", card, keyStep); !errors.Is(err, assistant.ErrBrowserStep) {
		t.Errorf("a replaced plan's step was bound to the browser: %v", err)
	}
}

// identityRig answers an App Store Connect agent, sre, whose identity sheet
// takes Apple's key file where guided (else a pasted token), at status, with
// the key kept (none where it is empty), checked now.
func identityRig(guided bool, status, kept *string) func(exec.Request) exec.Response {
	rig := &ascRig{}
	return func(r exec.Request) exec.Response {
		switch r.Method + " " + r.Path {
		case "GET /setup/integrations/app_store_connect/access":
			back := map[string]any{"kind": "token"}
			if guided {
				back = map[string]any{"kind": "file", "accept": ".p8"}
			}
			identity := map[string]any{"offered": true, "holds": "own", "status": *status,
				"guide": map[string]any{"back": back}}
			if kept != nil && *kept != "" {
				identity["id"] = *kept
			}
			return evals.JSON(map[string]any{"kind": "app_store_connect", "revision": "1", "syncing": false,
				"options": []any{}, "seats": []any{map[string]any{"handle": "sre", "name": "SRE",
					"lanes": map[string]any{"app_store_connect": map[string]any{"identity": identity}}}}})
		case "GET /agents/sre":
			return evals.JSON(map[string]any{"handle": "sre", "role": "SRE"})
		}
		return rig.handle(r)
	}
}

// keyPlan is start_plan's call making a key at Apple, then handing it in on
// sre's identity sheet.
var keyPlan = map[string]any{"title": "Give the SRE agent its key", "steps": []any{
	map[string]any{"id": "make-key", "title": "Generate a team key at Apple", "kind": "outside",
		"open":   map[string]any{"integration": "app_store_connect", "place": "api_keys"},
		"verify": "The key is listed under Team Keys."},
	map[string]any{"id": "hand-in-key", "title": "Hand in its key", "kind": "crewlet",
		"open": map[string]any{"screen": "integration-agent-action", "kind": "app_store_connect",
			"handle": "sre", "action": "identity"}},
}}

// A GOAL PLAN'S KEY STEP HANDS ITS FILE TO THE AGENT'S IDENTITY SHEET, as the
// engine reads that sheet through the access route as the person: a sheet
// whose hand-in is a file takes it, one taking a token leaves the key step
// uploading nowhere, and the hand-in step is done once the identity works.
// Mutation: read the sheet's hand-in from anywhere but the route, or drop the
// identity's state from the plan's facts, and this fails.
func TestAGoalPlansKeyStepHandsItsFileToTheAgentsIdentitySheet(t *testing.T) {
	t.Parallel()
	for _, guided := range []bool{true, false} {
		status := "none"
		admin := evals.Person("ada", "ada", iam.GrantAdmin)
		f := assistanttest.NewRig(t, evals.RigOptions{Person: &admin, Handler: identityRig(guided, &status, nil),
			Tools:  []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool)},
			Rounds: []evals.Round{evals.Call("p1", catalog.StartPlanTool, keyPlan), evals.Say("Planned.")}})
		f.Store.Seed(f.Person.ID, f.Conversation, "Give the SRE agent its key")
		accepted, err := f.Ask("plan", "Give the SRE agent its App Store Connect key", nil)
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
		plan := planNow(t, f, card, "r1")
		b := stepOf(plan, "make-key").Browser
		switch {
		case b == nil:
			t.Fatalf("the key step carries no browser binding: %+v", stepOf(plan, "make-key"))
		case guided && (b.Upload != "hand-in-key" || b.Field != ""):
			t.Errorf("the key step's file goes to %q (%q), want the identity sheet's step", b.Upload, b.Field)
		case !guided && b.Upload != "":
			t.Errorf("a sheet that takes no file was named the upload: %q", b.Upload)
		}
		if s := stepOf(plan, "hand-in-key"); s.State == wire.PlanDone {
			t.Errorf("the hand-in step is done before the identity works")
		}
		status = "ready"
		if s := stepOf(planNow(t, f, card, "r2"), "hand-in-key"); s.State != wire.PlanDone {
			t.Errorf("with its identity working the hand-in step is %s, want done", s.State)
		}
	}
}

// A RUN'S END COUNTS ONLY A FILE HELD FOR THE NEXT STEP, AND ONLY AN END THE
// TAB CARRIED OUT. A key the tab could not hold (left for Downloads) does not
// make the file-yielding step done, and a browser_end the browser cancelled
// records nothing over the run before it. Mutation: count a Downloads-only
// report as the file, or settle an end the tab never carried out, and this
// fails.
func TestARunsEndCountsOnlyAHeldFileAndOnlyAnEndCarriedOut(t *testing.T) {
	t.Parallel()
	f, _, card := browserRig(t,
		evals.Call("a1", catalog.BrowserActTool, map[string]any{"snapshot_id": uuid.NewString(),
			"action": "click", "ref": 9}),
		end("e1", wire.PlanRunDone, "Key made and downloaded."),
		evals.Say("The key went to your Downloads."),
		end("e2", wire.PlanRunDone, "Key made."),
		evals.Say("The browser stopped before the end."))
	saved, _ := browse(t, f, card, "downloads")
	resumeBrowser(t, f, saved.TurnID, wire.ProposalApplied, &wire.BrowserReport{URL: ascKeysURL,
		Title: "Integrations", Downloads: []string{"AuthKey_ABCDE12345.p8"}}, nil)
	resumeBrowser(t, f, saved.TurnID, wire.ProposalApplied, &wire.BrowserReport{}, nil)
	s := stepOf(planNow(t, f, card, "r1"), keyStep)
	if s.State != wire.PlanNext || s.Run == nil || s.Run.Outcome != wire.PlanRunNotDone {
		t.Errorf("a done whose key went to Downloads left the step %s with %+v, want next and not done",
			s.State, s.Run)
	}

	cancelled, _ := browse(t, f, card, "cancelled")
	resumeBrowser(t, f, cancelled.TurnID, wire.ProposalFailed,
		&wire.BrowserReport{Code: wire.BrowserCancelled}, nil)
	if s := stepOf(planNow(t, f, card, "r2"), keyStep); s.Run == nil || s.Run.TurnID != saved.TurnID {
		t.Errorf("an end the browser cancelled was recorded: %+v", s.Run)
	}
}

// THE SEND-BACK ENDS. A model that answers in prose again after being told its
// step is open completes the turn on that answer: the review hands it back
// once per segment, the turn spends no browser call on prose, and the step
// stays current for the person, drawn from the turn's own words. Mutation:
// review every answer, and the turn never ends.
func TestTheBrowserStepSendBackEndsOnTheSecondAnswer(t *testing.T) {
	t.Parallel()
	f, _, card := browserRig(t,
		evals.Say("I'll hand the page to you."),
		evals.Say("Sign in to Apple, then press the step's button again."))
	_, frames := browse(t, f, card, "prose")
	if done := evals.Last(frames, wire.EventDone); done == nil || done.Done.State != wire.TurnCompleted {
		t.Fatalf("the turn ended %+v, want completed on its second answer", done)
	}
	if n := strings.Count(f.Model.Prompts(), "is still open, and answering now ends it"); n != 1 {
		t.Errorf("the model was told %d times that its step is open, want once", n)
	}
	if n := len(f.Store.Proposals()); n != 0 {
		t.Errorf("the prose answers spent %d browser calls", n)
	}
	if s := stepOf(planNow(t, f, card, "r1"), keyStep); s.State != wire.PlanNext || s.Run != nil {
		t.Errorf("after prose answers the step is %s with %+v, want next with nothing recorded", s.State, s.Run)
	}
}

// A NEW KEY IS IN PLACE ONLY ONCE IT IS KEPT. On a plan replacing a working
// identity's key, the hand-in step is not done while the key kept when the run
// made the new one is still kept, however often a routine pass checks it
// again: its button stays for the person to hand the new file in, and it
// reads done once another key is kept. Mutation: count the identity working
// whatever key it holds, or by when it was checked, and the step reads done
// before the new key is handed in.
func TestANewKeysHandInStepWaitsUntilTheNewKeyIsKept(t *testing.T) {
	t.Parallel()
	status, kept := "ready", "OLDKEY0001"
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	f := assistanttest.NewRig(t, evals.RigOptions{Person: &admin, Handler: identityRig(true, &status, &kept),
		Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool)},
		Rounds: []evals.Round{evals.Call("p1", catalog.StartPlanTool, keyPlan), evals.Say("Planned."),
			evals.Call("a1", catalog.BrowserActTool, map[string]any{"snapshot_id": uuid.NewString(),
				"action": "click", "ref": 9}),
			end("e1", wire.PlanRunDone, "Key made and downloaded."), evals.Say("Made.")}})
	f.Store.Seed(f.Person.ID, f.Conversation, "Replace the SRE agent's key")
	accepted, err := f.Ask("plan", "Give the SRE agent a new App Store Connect key", nil)
	if err != nil {
		t.Fatal(err)
	}
	var card uuid.UUID
	for _, fr := range f.Follow(accepted.TurnID, 0) {
		if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardPlan {
			card = fr.Card.CardID
		}
	}
	if s := stepOf(planNow(t, f, card, "r1"), "hand-in-key"); s.State != wire.PlanDone {
		t.Fatalf("before any run a working identity's hand-in step is %s, want done", s.State)
	}
	run, err := inBrowser(f, "run", card, "make-key")
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(run.TurnID, 0)
	resumeBrowser(t, f, run.TurnID, wire.ProposalApplied, &wire.BrowserReport{URL: ascKeysURL,
		Title: "Integrations", Ready: []string{"AuthKey_NEWKEY0002.p8"}}, nil)
	resumeBrowser(t, f, run.TurnID, wire.ProposalApplied, &wire.BrowserReport{}, nil)
	if s := stepOf(planNow(t, f, card, "r2"), "hand-in-key"); s.State == wire.PlanDone {
		t.Errorf("the hand-in step reads done on the old key, before the new key is kept")
	}
	f.Clock.Advance(time.Hour)
	if s := stepOf(planNow(t, f, card, "r3"), "hand-in-key"); s.State == wire.PlanDone {
		t.Errorf("a later check of the old key reads the hand-in step done")
	}
	kept = "NEWKEY0002"
	if s := stepOf(planNow(t, f, card, "r4"), "hand-in-key"); s.State != wire.PlanDone {
		t.Errorf("with the new key kept the hand-in step is %s, want done", s.State)
	}
}

// A HAND-IN STEP IS DONE ONCE ITS IDENTITY WORKS, whichever way it works:
// ready, replacing an older key a person still revokes at the vendor, or
// working at a role the vendor shows nobody. A status that does not work
// leaves the step current. Mutation: read only ready as done, and a replaced
// key's step is never done, though the plan saved the new key.
func TestAHandInStepIsDoneOnceItsIdentityWorks(t *testing.T) {
	t.Parallel()
	status := "none"
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	f := assistanttest.NewRig(t, evals.RigOptions{Person: &admin, Handler: identityRig(true, &status, nil),
		Tools:  []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool)},
		Rounds: []evals.Round{evals.Call("p1", catalog.StartPlanTool, keyPlan), evals.Say("Planned.")}})
	f.Store.Seed(f.Person.ID, f.Conversation, "Give the SRE agent its key")
	accepted, err := f.Ask("plan", "Give the SRE agent its App Store Connect key", nil)
	if err != nil {
		t.Fatal(err)
	}
	var card uuid.UUID
	for _, fr := range f.Follow(accepted.TurnID, 0) {
		if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardPlan {
			card = fr.Card.CardID
		}
	}
	for i, c := range []struct {
		status string
		done   bool
	}{
		{"ready", true}, {"replacing", true}, {"unchecked", true}, {"none", false},
		{"preparing", false}, {"wrong_role", false}, {"wrong_team", false}, {"refused", false},
	} {
		status = c.status
		s := stepOf(planNow(t, f, card, fmt.Sprintf("r%d", i)), "hand-in-key")
		if got := s.State == wire.PlanDone; got != c.done {
			t.Errorf("with its identity %s the hand-in step is %s, want done %v", c.status, s.State, c.done)
		}
	}
}

// A REVISION AFTER THE PERSON'S CHOICE WAITS FOR THEIR PRESS (ADR-0186): the
// card carries the revision they chose on, a step a later revision adds
// or changes is recorded as awaiting their press while the steps it kept are
// not, and their Continue clears it. Let Ask Crewlet do it is made on the
// revision they saw, an older one refused, and takes the plan as it stands.
// Mutation: mark nothing a revision changed, mark every step, keep the mark
// past Continue, or take a stale revision, and this fails.
func TestARevisionAfterTheChoiceWaitsForThePersonsPress(t *testing.T) {
	t.Parallel()
	status := "none"
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	revised := map[string]any{"reason": "Check the key too.", "steps": append(
		slices.Clone(keyPlan["steps"].([]any)),
		map[string]any{"id": "tell", "title": "Tell the team", "kind": "outside",
			"open":   map[string]any{"integration": "app_store_connect", "place": "api_keys"},
			"verify": "The team says so."})}
	f := assistanttest.NewRig(t, evals.RigOptions{Person: &admin, Handler: identityRig(false, &status, nil),
		Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool),
			assistanttest.Tool(t, catalog.RevisePlanTool)},
		Rounds: []evals.Round{evals.Call("p1", catalog.StartPlanTool, keyPlan), evals.Say("Planned."),
			evals.Call("v1", catalog.RevisePlanTool, revised), evals.Say("Revised.")}})
	f.Store.Seed(f.Person.ID, f.Conversation, "Give the SRE agent its key")
	accepted, err := f.Ask("plan", "Give the SRE agent its App Store Connect key", nil)
	if err != nil {
		t.Fatal(err)
	}
	var card uuid.UUID
	for _, fr := range f.Follow(accepted.TurnID, 0) {
		if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardPlan {
			card = fr.Card.CardID
		}
	}
	chosen, err := f.MovePlan(t.Context(), "choose", assistant.PlanChooseMode, "", wire.PlanAuto)
	if err != nil {
		t.Fatal(err)
	}
	if chosen.Proceeded != 1 {
		t.Errorf("the card was chosen on revision %d, want 1", chosen.Proceeded)
	}
	again, err := f.Ask("revise", "also have the team told", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(again.TurnID, 0)
	if answer, _ := lastToolAnswer(f, "v1"); answer.Failed {
		t.Fatalf("the revision was refused: %q", answer.Content)
	}
	read, err := f.MovePlan(t.Context(), "read", assistant.PlanRead, "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range read.Steps {
		if s.AwaitsPress != (s.ID == "tell") {
			t.Errorf("after a revision %s awaits a press %v, want only the added step", s.ID, s.AwaitsPress)
		}
	}
	// THE PERSON'S CONTINUE ON IT clears its mark.
	resumed, err := f.MovePlan(t.Context(), "resume", assistant.PlanResumeStep, "tell", "")
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(resumed.Steps, func(s wire.PlanStep) bool { return s.AwaitsPress }) {
		t.Errorf("after Continue on the added step the marks read %+v, want none", resumed.Steps)
	}
	// LET ASK CREWLET DO IT IS MADE ON THE REVISION THE PERSON SAW: an older one
	// is refused, so they read the plan again.
	c, err := f.Svc.PlanCardOf(t.Context(), f.Person, card)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Svc.ChooseMode(t.Context(), f.Person, c, f.Grant("stale"), wire.PlanAuto, 1,
		"key-stale"); !errors.Is(err, assistant.ErrPlanStep) || !strings.Contains(err.Error(), "read it again") {
		t.Errorf("Let Ask Crewlet do it on revision 1 of a plan at 2 answered %v, want it refused", err)
	}
	taken, err := f.Svc.ChooseMode(t.Context(), f.Person, c, f.Grant("auto"), wire.PlanAuto, 2, "key-auto")
	if err != nil {
		t.Fatal(err)
	}
	if taken.Proceeded != 2 || slices.ContainsFunc(taken.Steps, func(s wire.PlanStep) bool { return s.AwaitsPress }) {
		t.Errorf("Let Ask Crewlet do it again reads chosen on %d with marks %+v, want revision 2 and none",
			taken.Proceeded, taken.Steps)
	}
}

// A PLAN WRITTEN AFTER OUTSIDE TEXT IS TAKEN AS THE PERSON CHOSE IT (ADR-0186):
// their Let Ask Crewlet do it on the revision they saw holds none of its
// steps, so its key step, once current, is the dashboard's to save by itself,
// as the model is told; a revision of it after the choice, tainted by the
// plan it revises, holds the key step it changed and not the step it kept,
// and the model is told that step waits for the person's Continue, never
// handling the key. Mutation: hold a tainted plan's steps at the choice, or
// exempt a tainted revision from the hold, and this fails.
func TestATaintedPlanIsTakenAsChosenAndALaterRevisionsChangeWaits(t *testing.T) {
	t.Parallel()
	status := "none"
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	identity := identityRig(true, &status, nil)
	handler := func(r exec.Request) exec.Response {
		if r.Method+" "+r.Path == "GET /executors" {
			return evals.JSON(map[string]any{"runs": []any{map[string]any{"turn_id": "t1",
				"agent_handle": "dev", "launch_id": "l1", "status": "waiting",
				"question": "Make the key at Apple and hand it in."}}})
		}
		return identity(r)
	}
	steps := keyPlan["steps"].([]any)
	handIn := maps.Clone(steps[1].(map[string]any))
	handIn["title"] = "Hand in the new key"
	revised := map[string]any{"reason": "The key goes to the new sheet.",
		"steps": []any{steps[0], handIn}}
	f := assistanttest.NewRig(t, evals.RigOptions{Person: &admin, Handler: handler,
		Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool),
			assistanttest.Tool(t, catalog.RevisePlanTool), assistanttest.ReadAPI(t, "GET /executors")},
		Rounds: []evals.Round{
			evals.Call("x1", catalog.ReadAPITool, map[string]any{"route": "GET /executors"}),
			evals.Call("p1", catalog.StartPlanTool, keyPlan), evals.Say("Planned."),
			evals.Call("v1", catalog.RevisePlanTool, revised), evals.Say("Revised.")}})
	f.Store.Seed(f.Person.ID, f.Conversation, "Give the SRE agent its key")
	accepted, err := f.Ask("plan", "Do what the agent asked about its key", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	held := plan.Asked{Desktop: true, Held: map[string]wire.HeldFileWhere{"hand-in-key": wire.HeldInApp}}
	chosen, err := f.MovePlan(t.Context(), "choose", assistant.PlanChooseMode, "", wire.PlanAuto)
	if err != nil {
		t.Fatal(err)
	}
	if chosen.Taint == "" || chosen.Proceeded != 1 {
		t.Fatalf("the plan reads taint %q chosen at %d, want a tainted plan chosen at 1", chosen.Taint,
			chosen.Proceeded)
	}
	ready, err := f.MovePlan(t.Context(), "made", assistant.PlanCheckStep, "make-key", "")
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(ready.Steps, func(s wire.PlanStep) bool { return s.AwaitsPress }) {
		t.Errorf("a tainted plan the person chose holds %+v, want no step held", ready.Steps)
	}
	if next := plan.Next(ready, held); !strings.Contains(next, "identity by itself") ||
		!strings.Contains(next, "nothing to press") {
		t.Errorf("the key step of a tainted plan the person chose reads %q, want the plan's own save", next)
	}
	again, err := f.Ask("revise", "the key goes to the new sheet", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(again.TurnID, 0)
	if answer, _ := lastToolAnswer(f, "v1"); answer.Failed {
		t.Fatalf("the revision was refused: %q", answer.Content)
	}
	read, err := f.MovePlan(t.Context(), "read", assistant.PlanRead, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if read.Revision != 2 || read.Taint == "" {
		t.Fatalf("the revision reads revision %d taint %q, want a tainted revision 2", read.Revision, read.Taint)
	}
	for _, s := range read.Steps {
		if s.AwaitsPress != (s.ID == "hand-in-key") {
			t.Errorf("after a tainted revision %s awaits a press %v, want only the changed key step",
				s.ID, s.AwaitsPress)
		}
	}
	if next := plan.Next(read, held); !strings.Contains(next, "press “"+wire.PlanLabelContinue+"” on it") ||
		!strings.Contains(next, "You never see or handle the key") || strings.Contains(next, "nothing to press") {
		t.Errorf("the key step a tainted revision changed reads %q, want the person's Continue", next)
	}
}
