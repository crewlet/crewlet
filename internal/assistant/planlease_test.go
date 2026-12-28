package assistant_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/iam"
)

// claimOn makes the claim or release move of act in round from tab on step of
// card's plan, under key.
func claimOn(f *assistanttest.Rig, key string, card uuid.UUID, move assistant.PlanMove, step string,
	act wire.PlanAct, round, tab string) (wire.PlanCard, error) {

	c, err := f.Svc.PlanCardOf(context.Background(), f.Person, card)
	if err != nil {
		return wire.PlanCard{}, err
	}
	return f.Svc.ClaimStep(context.Background(), f.Person, c, f.Grant(key), move, step,
		wire.PlanClaim{Act: act, Round: round, Tab: tabID(tab)}, evals.Key(key))
}

// tabID is the id the tab called name minted for itself.
func tabID(name string) string { return uuid.NewSHA1(uuid.NameSpaceOID, []byte(name)).String() }

// claimOf is step's claim on plan, nil for none.
func claimOf(plan wire.PlanCard, step string) *wire.PlanClaim {
	for _, s := range plan.Steps {
		if s.ID == step {
			return s.Claim
		}
	}
	return nil
}

// storedClaims are the claims the conversation's active plan stores.
func storedClaims(t *testing.T, f *assistanttest.Rig) map[string]wire.PlanClaim {
	t.Helper()
	id, err := f.ActivePlan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	tr, err := f.Store.Transcript(t.Context(), f.Person.ID, f.Conversation)
	if err != nil {
		t.Fatal(err)
	}
	return tr.Plans[id].Claims
}

// TWO TABS NEVER BOTH TAKE ONE STEP'S ACT (ADR-0186): a claim is decided on
// the plan as stored, so another tab's claim of the same act landing between
// this one's read and its record wins alone, this one is refused, and the
// step carries the winner's claim. Mutation: judge a claim on the plan read
// before its record, or record it unjudged, and this fails.
func TestTwoTabsNeverBothTakeAStepsAct(t *testing.T) {
	t.Parallel()
	f, _, card := browserRig(t)
	if err := chooseAuto(t.Context(), f, "choose", card); err != nil {
		t.Fatal(err)
	}
	var other error
	f.Store.BeforeMove(func(w assistant.Write) {
		if w.Key != evals.Key("tab-a") {
			return
		}
		f.Store.BeforeMove(nil)
		_, other = claimOn(f, "tab-b", card, assistant.PlanClaimStep, keyStep, wire.PlanActBrowser, "", "tab-b")
	})
	t.Cleanup(func() { f.Store.BeforeMove(nil) })
	_, mine := claimOn(f, "tab-a", card, assistant.PlanClaimStep, keyStep, wire.PlanActBrowser, "", "tab-a")
	if other != nil {
		t.Fatalf("the first tab's claim answered %v", other)
	}
	if !errors.Is(mine, assistant.ErrPlanStep) {
		t.Errorf("a second tab's claim of the act another took answered %v, want it refused", mine)
	}
	if got := storedClaims(t, f)[keyStep]; got != (wire.PlanClaim{Act: wire.PlanActBrowser, Tab: tabID("tab-b")}) {
		t.Errorf("the step's claim is %+v, want the first tab's alone", got)
	}
}

// A CLAIM STANDS ACROSS A RELOAD UNTIL THE PERSON'S PRESS (ADR-0186): the act
// a step's claim took is refused to the same tab reloaded and to any other; a
// run a check since refuted is a new round, taken once; and only the person's
// Continue, Let Ask Crewlet do it chosen again, or a stop clears it, the
// first two letting the act be taken again. Mutation: let a claim of the act
// already taken pass, keep a claim past the press, the choice or the stop, or
// key a claim on the act alone, and this fails.
func TestAClaimStandsAcrossAReloadUntilThePersonsPress(t *testing.T) {
	t.Parallel()
	f, _, card := browserRig(t)
	if err := chooseAuto(t.Context(), f, "choose", card); err != nil {
		t.Fatal(err)
	}
	claim := func(key, round, tab string) error {
		_, err := claimOn(f, key, card, assistant.PlanClaimStep, keyStep, wire.PlanActBrowser, round, tab)
		return err
	}
	taken, err := claimOn(f, "first", card, assistant.PlanClaimStep, keyStep, wire.PlanActBrowser, "", "tab-a")
	if err != nil {
		t.Fatal(err)
	}
	if got := claimOf(taken, keyStep); got == nil || got.Tab != tabID("tab-a") || got.Act != wire.PlanActBrowser {
		t.Errorf("the plan answered the claim as %+v, want the step to carry it", got)
	}
	for _, tab := range []string{"tab-a", "tab-b"} {
		if err := claim("again-"+tab, "", tab); !errors.Is(err, assistant.ErrPlanStep) ||
			!strings.Contains(err.Error(), "“"+wire.PlanLabelContinue+"”") {
			t.Errorf("%s's claim of the act already taken answered %v, want it refused naming Continue",
				tab, err)
		}
	}
	refuted := uuid.NewString()
	if err := claim("refuted", refuted, "tab-b"); err != nil {
		t.Errorf("a run a check refuted is a new round, and its claim answered %v", err)
	}
	if err := claim("refuted-again", refuted, "tab-a"); !errors.Is(err, assistant.ErrPlanStep) {
		t.Errorf("a refuted run's round taken twice answered %v, want it refused", err)
	}
	if _, err := f.MovePlan(t.Context(), "continue", assistant.PlanResumeStep, keyStep, ""); err != nil {
		t.Fatal(err)
	}
	if err := claim("pressed", refuted, "tab-a"); err != nil {
		t.Errorf("the act after the person's Continue answered %v, want it taken again", err)
	}
	for _, mode := range []wire.PlanMode{wire.PlanGuide, wire.PlanAuto} {
		if _, err := f.MovePlan(t.Context(), "mode-"+string(mode), assistant.PlanChooseMode, "", mode); err != nil {
			t.Fatal(err)
		}
	}
	if got := storedClaims(t, f); len(got) != 0 {
		t.Errorf("Let Ask Crewlet do it chosen again left claims %v", got)
	}
	if err := claim("chosen", refuted, "tab-a"); err != nil {
		t.Errorf("the act after the choice answered %v, want it taken again", err)
	}
	if _, err := f.MovePlan(t.Context(), "stop", assistant.PlanStop, "", ""); err != nil {
		t.Fatal(err)
	}
	if got := storedClaims(t, f); len(got) != 0 {
		t.Errorf("a stopped plan holds claims %v", got)
	}
}

// ONE ROUND OF A STEP IS ONE ACT ACROSS THE PERSON'S VIEWS (ADR-0186): a view
// the browser reaches runs a refuted step again where one it does not asks
// about it, so once a tab claimed the run's round, another tab's claim of any
// act in it is refused and the first claim stands, while the tab that took it
// may move on to another act there, a new round is free to any tab, and the
// person's press frees the round again. Mutation: key the refusal on the act
// alone, as it was, and the second tab's question replaces the run's claim.
func TestOneRoundOfAStepIsOneActAcrossThePersonsViews(t *testing.T) {
	t.Parallel()
	f, _, card := browserRig(t)
	if err := chooseAuto(t.Context(), f, "choose", card); err != nil {
		t.Fatal(err)
	}
	claim := func(key string, act wire.PlanAct, round, tab string) error {
		_, err := claimOn(f, key, card, assistant.PlanClaimStep, keyStep, act, round, tab)
		return err
	}
	run := uuid.NewString()
	if err := claim("desktop", wire.PlanActBrowser, run, "desktop"); err != nil {
		t.Fatal(err)
	}
	if err := claim("web", wire.PlanActMissing, run, "web"); !errors.Is(err, assistant.ErrPlanStep) {
		t.Errorf("another tab's question in the round a run took answered %v, want it refused", err)
	}
	if got := storedClaims(t, f)[keyStep]; got != (wire.PlanClaim{Act: wire.PlanActBrowser, Round: run,
		Tab: tabID("desktop")}) {
		t.Errorf("the step's claim is %+v, want the run's alone", got)
	}
	if err := claim("desktop-ask", wire.PlanActUnconfirmed, run, "desktop"); err != nil {
		t.Errorf("the tab that took the round moving on to another act answered %v", err)
	}
	if err := claim("web-next", wire.PlanActMissing, uuid.NewString(), "web"); err != nil {
		t.Errorf("a new round's claim from another tab answered %v, want it taken", err)
	}
	if _, err := f.MovePlan(t.Context(), "continue", assistant.PlanResumeStep, keyStep, ""); err != nil {
		t.Fatal(err)
	}
	if err := claim("pressed", wire.PlanActMissing, run, "web"); err != nil {
		t.Errorf("the round after the person's press answered %v, want it free", err)
	}
}

// A HELD STEP TAKES NO CLAIM UNTIL THE PERSON'S PRESS (ADR-0186): a step the
// engine holds for their Continue (one a revision changed after their choice,
// or the model's reopen made current) is still held after a reload, since the
// hold is the engine's and a claim never lifts it. Mutation: let a claim pass a
// held step, and this fails.
func TestAHeldStepTakesNoClaimUntilThePersonsPress(t *testing.T) {
	t.Parallel()
	f, _, card := browserRig(t)
	if err := chooseAuto(t.Context(), f, "choose", card); err != nil {
		t.Fatal(err)
	}
	id, err := f.ActivePlan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Store.MovePlan(t.Context(), assistant.Write{Owner: f.Person.ID, Key: "held"},
		f.Conversation, id, func(st *assistantdomain.PlanState) error {
			st.AwaitPress = []string{keyStep}
			return nil
		}); err != nil {
		t.Fatal(err)
	}
	if _, err := claimOn(f, "held", card, assistant.PlanClaimStep, keyStep, wire.PlanActBrowser, "",
		"tab-a"); !errors.Is(err, assistant.ErrPlanStep) ||
		!strings.Contains(err.Error(), "“"+wire.PlanLabelContinue+"”") {
		t.Errorf("a held step's claim answered %v, want it refused naming Continue", err)
	}
	if _, err := f.MovePlan(t.Context(), "continue", assistant.PlanResumeStep, keyStep, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := claimOn(f, "pressed", card, assistant.PlanClaimStep, keyStep, wire.PlanActBrowser, "",
		"tab-a"); err != nil {
		t.Errorf("the held step's claim after the person's Continue answered %v", err)
	}
}

// A CLAIM HANDED BACK IS TAKEN AGAIN WITH NO PRESS (ADR-0186): an act whose
// question the engine turned away because an answer was running never
// started, so its tab hands the claim back and takes it again once that
// answer ends; only the claim as it was taken is handed back, and only by its
// own tab. Mutation: hand back any claim of the step, or keep it once handed
// back, and this fails.
func TestAClaimHandedBackIsTakenAgain(t *testing.T) {
	t.Parallel()
	f, _, card := browserRig(t)
	if err := chooseAuto(t.Context(), f, "choose", card); err != nil {
		t.Fatal(err)
	}
	if _, err := claimOn(f, "taken", card, assistant.PlanClaimStep, keyStep, wire.PlanActBrowser, "",
		"tab-a"); err != nil {
		t.Fatal(err)
	}
	// Each claim names its tab, which claimOn turns into that tab's id.
	for name, c := range map[string]wire.PlanClaim{
		"another tab":   {Act: wire.PlanActBrowser, Tab: "tab-b"},
		"another round": {Act: wire.PlanActBrowser, Round: uuid.NewString(), Tab: "tab-a"},
		"another act":   {Act: wire.PlanActPrepare, Tab: "tab-a"},
	} {
		if _, err := claimOn(f, "back-"+name, card, assistant.PlanReleaseStep, keyStep, c.Act, c.Round,
			c.Tab); !errors.Is(err, assistant.ErrPlanStep) {
			t.Errorf("%s handing the claim back answered %v, want it refused", name, err)
		}
	}
	if _, err := claimOn(f, "back", card, assistant.PlanReleaseStep, keyStep, wire.PlanActBrowser, "",
		"tab-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := claimOn(f, "again", card, assistant.PlanClaimStep, keyStep, wire.PlanActBrowser, "",
		"tab-a"); err != nil {
		t.Errorf("the claim handed back answered %v when taken again, want it taken", err)
	}
}

// opsPlan is a goal plan whose one step, in Crewlet, needs choices and names
// an address in its title, which the model wrote.
var opsPlan = map[string]any{"title": "Bring in the ops account", "steps": []any{
	map[string]any{"id": "invite", "title": "Invite the ops account listed at example.com",
		"kind": "crewlet", "open": map[string]any{"screen": "budgets"}},
}}

// copyPlan is a goal plan that copies an address at the vendor, which only
// opsPlan's step title holds.
var copyPlan = map[string]any{"title": "Invite at example.com", "steps": []any{
	map[string]any{"id": "invite-there", "title": "Invite the account at Google Cloud", "kind": "outside",
		"open": home, "copy": []any{map[string]any{"label": "Site", "value": "example.com"}}},
}}

// opsRig is a person with opsPlan drawn and started with Let Ask Crewlet do
// it, whose next rounds are rounds, and the plan card's id.
func opsRig(t *testing.T, rounds ...evals.Round) (*assistanttest.Rig, uuid.UUID) {
	t.Helper()
	person := evals.Person("ada", "ada", iam.GrantAdmin)
	f := assistanttest.NewRig(t, evals.RigOptions{Person: &person,
		Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool),
			assistanttest.Tool(t, catalog.OpenOutsideTool)},
		Rounds: append([]evals.Round{evals.Call("p1", catalog.StartPlanTool, opsPlan),
			evals.Say("Planned.")}, rounds...)})
	f.Store.Seed(f.Person.ID, f.Conversation, "Bring in the ops account")
	accepted, err := f.Ask("plan", "Bring the ops account into the company", nil)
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
		t.Fatal("no plan was drawn")
	}
	return f, card
}

// askStep starts the plan's own question about step of card with act, as the
// dashboard's runner asks it.
func askStep(f *assistanttest.Rig, name string, card uuid.UUID, step string, act wire.PlanAct) (
	wire.TurnAccepted, error) {

	return f.Svc.Start(context.Background(), assistant.TurnStart{Person: f.Person,
		Conversation: f.Conversation, Key: evals.Key(name), Read: f.Grant(name),
		PlanStep: &wire.PlanStepRequest{CardID: card, Step: step, Act: act}})
}

// A PLAN STEP'S QUESTION IS THE ENGINE'S, AND NEVER THE PERSON'S WORDS
// (ADR-0186): the turn records the engine's question for the act, is told
// the step's title beside it as the plan's own, and nothing that reads the
// person's words reads the title: an address only the step's title holds is
// never the person's to copy, in the turn or after it. Mutation: word the
// question with the step's title, as the dashboard did, and this fails.
func TestAPlanStepsQuestionIsTheEnginesAndNeverThePersonsWords(t *testing.T) {
	t.Parallel()
	f, card := opsRig(t, evals.Call("p2", catalog.StartPlanTool, copyPlan), evals.Say("Refused."))
	if err := chooseAuto(t.Context(), f, "choose", card); err != nil {
		t.Fatal(err)
	}
	accepted, err := askStep(f, "ask", card, "invite", wire.PlanActAsk)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	tr, err := f.Store.Transcript(t.Context(), f.Person.ID, f.Conversation)
	if err != nil {
		t.Fatal(err)
	}
	var asked string
	for _, m := range tr.Messages {
		if m.Turn == accepted.TurnID && m.Role == wire.RoleUser {
			asked = m.Text
		}
	}
	if asked != wire.PlanAskQuestions()[wire.PlanActAsk] {
		t.Errorf("the turn recorded the question %q, want the engine's own", asked)
	}
	if prompts := f.Model.Prompts(); !strings.Contains(prompts,
		"step 1 of 1, “Invite the ops account listed at example.com”") {
		t.Errorf("the turn was not told the step beside its question:\n%s", prompts)
	}
	answer, ok := lastToolAnswer(f, "p2")
	if !ok || !strings.Contains(answer.Content, "an address is copied only where the person gave it") {
		t.Errorf("a plan copying an address only the step's title holds answered %q, want it "+
			"refused as no address of the person's", answer.Content)
	}
}

// A PLAN STEP REQUEST BINDS ONLY A STEP ITS ACT FITS, ON A PLAN THE PERSON
// STARTED (ADR-0186): the runner's own acts need Let Ask Crewlet do it, a held
// step waits for the person's press, and an act the step does not take is
// refused, each before anything is recorded. Mutation: drop any of the
// refusals, and this fails.
func TestAPlanStepRequestBindsOnlyAStepItsActFits(t *testing.T) {
	t.Parallel()
	f, card := opsRig(t, evals.Say("Here is the one question."))
	if _, err := askStep(f, "unchosen", card, "invite", wire.PlanActAsk); !errors.Is(err, assistant.ErrPlanAsk) {
		t.Errorf("the runner's act before the person's choice answered %v, want it refused", err)
	}
	if err := chooseAuto(t.Context(), f, "choose", card); err != nil {
		t.Fatal(err)
	}
	for _, act := range []wire.PlanAct{wire.PlanActPrepare, wire.PlanActFill, wire.PlanActMissing} {
		if _, err := askStep(f, "unfit-"+string(act), card, "invite", act); !errors.Is(err, assistant.ErrPlanAsk) {
			t.Errorf("%s on a step in Crewlet that needs choices answered %v, want it refused", act, err)
		}
	}
	id, err := f.ActivePlan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Store.MovePlan(t.Context(), assistant.Write{Owner: f.Person.ID, Key: "held"},
		f.Conversation, id, func(st *assistantdomain.PlanState) error {
			st.AwaitPress = []string{"invite"}
			return nil
		}); err != nil {
		t.Fatal(err)
	}
	if _, err := askStep(f, "held", card, "invite", wire.PlanActAsk); !errors.Is(err, assistant.ErrPlanAsk) {
		t.Errorf("a held step's question answered %v, want it refused", err)
	}
	if _, err := f.MovePlan(t.Context(), "continue", assistant.PlanResumeStep, "invite", ""); err != nil {
		t.Fatal(err)
	}
	accepted, err := askStep(f, "asked", card, "invite", wire.PlanActAsk)
	if err != nil {
		t.Fatalf("the step's question after the person's Continue answered %v", err)
	}
	f.Follow(accepted.TurnID, 0)
}

// A PLAN STEP'S PREPARE ENDS IN THAT STEP'S PROPOSAL (ADR-0186): the question
// in the engine's words names no step, yet the turn it starts prepares the
// step's change for the person's approval, sends nothing before it, and the
// step reads that proposal. Mutation: start the turn with no tools, or bind
// the request to no step, and this fails.
func TestAPlanStepsPrepareEndsInThatStepsProposal(t *testing.T) {
	t.Parallel()
	rig := &seats{}
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	steps := []any{map[string]any{"id": "pause-qa", "title": "Pause the QA Engineer", "kind": "change",
		"tool": "pause_agent", "args": map[string]any{"handle": "qa", "reason": "Its turns fail."}}}
	f := assistanttest.NewRig(t, evals.RigOptions{
		Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool),
			assistanttest.Tool(t, catalog.DoPlanStepTool), assistanttest.Tool(t, "pause_agent")},
		Acts: []string{"pause_seat"}, Handler: rig.handle, Person: &admin,
		Rounds: []evals.Round{
			evals.Call("c1", catalog.StartPlanTool, map[string]any{"title": "Pause the failing agent", "steps": steps}),
			evals.Say("Planned."),
			evals.Call("c2", catalog.DoPlanStepTool, map[string]any{"step": "pause-qa"}),
			evals.Say("The pause waits for your approval.")}})
	f.Store.Seed(f.Person.ID, f.Conversation, "Pause the failing agent")
	accepted, err := f.Ask("plan", "Pause the QA Engineer", nil)
	if err != nil {
		t.Fatal(err)
	}
	var card uuid.UUID
	for _, fr := range f.Follow(accepted.TurnID, 0) {
		if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardPlan {
			card = fr.Card.CardID
		}
	}
	if err := chooseAuto(t.Context(), f, "choose", card); err != nil {
		t.Fatal(err)
	}
	prepared, err := askStep(f, "prepare", card, "pause-qa", wire.PlanActPrepare)
	if err != nil {
		t.Fatal(err)
	}
	var proposal uuid.UUID
	for _, fr := range f.Follow(prepared.TurnID, 0) {
		if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardProposal {
			proposal = fr.Card.Card.Proposal.ProposalID
		}
	}
	rig.mu.Lock()
	for _, seen := range rig.seen {
		if !strings.HasPrefix(seen, "GET ") {
			t.Errorf("preparing the step sent %s before any approval", seen)
		}
	}
	rig.mu.Unlock()
	step := stepOf(planNow(t, f, card, "read"), "pause-qa")
	if proposal == uuid.Nil || step.Change == nil || step.Change.ProposalID == nil ||
		*step.Change.ProposalID != proposal || step.Change.ProposalState != wire.ProposalProposed {
		t.Errorf("the step reads %+v after its prepare, want its proposal %s waiting on the person",
			step.Change, proposal)
	}
}
