package plan_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/provenance"
)

// LET ASK CREWLET DO IT PRESSES THE STEP UNDER WAY (ADR-0186): the choice
// lifts every hold and claim and counts a press on the current step, so a
// view that held it for the person's press takes it up whoever chose,
// while Walk me through it presses nothing. Mutation: drop the press from
// [plan.Choose], or press on the guided choice, and this fails.
func TestLetAskCrewletDoItPressesTheStepUnderWay(t *testing.T) {
	t.Parallel()
	card := wire.PlanCard{Steps: []wire.PlanStep{{ID: "done", State: wire.PlanDone},
		{ID: "held", State: wire.PlanNext, AwaitsPress: true}, {ID: "later", State: wire.PlanWaiting}}}
	held := func() assistantdomain.PlanState {
		return assistantdomain.PlanState{AwaitPress: []string{"held", "later"},
			Claims:  map[string]wire.PlanClaim{"held": {Act: wire.PlanActBrowser, Tab: "t"}},
			Presses: map[string]int{"held": 2}}
	}
	st := held()
	plan.Choose(card, &st, wire.PlanAuto, 3)
	if st.Mode != wire.PlanAuto || st.Proceeded != 3 || len(st.AwaitPress) != 0 || len(st.Claims) != 0 {
		t.Errorf("Let Ask Crewlet do it left %+v, want every hold and claim lifted on revision 3", st)
	}
	if st.Presses["held"] != 3 || st.Presses["later"] != 0 {
		t.Errorf("Let Ask Crewlet do it counted presses %v, want one more on the step under way alone",
			st.Presses)
	}
	guided := held()
	plan.Choose(card, &guided, wire.PlanGuide, 3)
	if guided.Presses["held"] != 2 || len(guided.AwaitPress) != 2 {
		t.Errorf("Walk me through it left presses %v and holds %v, want both as they were", guided.Presses,
			guided.AwaitPress)
	}
}

// A REOPEN CLEARS ONLY WHAT THE PLAN RECORDED, FROM THE STEP ON: the steps
// before it keep theirs, the person's skips stay, a change still waiting on
// the person keeps its proposal (its card stays approvable, and no second one
// is drafted), and the state read is never written through. Mutation: clear
// every proposal, clear the steps before, or share the state's maps, and
// this fails.
func TestAReopenClearsOnlyWhatThePlanRecordedFromTheStepOn(t *testing.T) {
	t.Parallel()
	applied, waiting, before := uuid.New(), uuid.New(), uuid.New()
	change := func(id uuid.UUID, state wire.ProposalState) *wire.PlanChange {
		return &wire.PlanChange{ProposalID: &id, ProposalState: state}
	}
	card := wire.PlanCard{Steps: []wire.PlanStep{
		{ID: "first", Kind: wire.PlanChangeStep, Change: change(before, wire.ProposalApplied)},
		{ID: "again", Kind: wire.PlanChangeStep, Change: change(applied, wire.ProposalApplied)},
		{ID: "said", Kind: wire.PlanOutside},
		{ID: "pending", Kind: wire.PlanChangeStep, Change: change(waiting, wire.ProposalProposed)},
		{ID: "so", Kind: wire.PlanChangeStep},
	}}
	state := assistantdomain.PlanState{
		Skipped:   []string{"said"},
		Checks:    map[string]wire.PlanCheck{"first": {Outcome: wire.PlanCheckAttested}, "said": {Outcome: wire.PlanCheckAttested}},
		Runs:      map[string]wire.PlanRun{"said": {Outcome: wire.PlanRunDone}},
		Prepared:  map[string]uuid.UUID{"first": before, "again": applied, "pending": waiting},
		NotNeeded: []string{"so"},
		Mode:      wire.PlanAuto,
	}
	got := plan.Reopen(card, state, "again")
	if _, ok := got.Prepared["again"]; ok {
		t.Error("the reopened change kept its applied proposal, so it reads done")
	}
	if got.Prepared["pending"] != waiting {
		t.Error("a later change waiting on the person lost its proposal")
	}
	if got.Prepared["first"] != before || got.Checks["first"].Outcome != wire.PlanCheckAttested {
		t.Error("a step before the reopened one lost what the plan recorded of it")
	}
	if _, ok := got.Checks["said"]; ok {
		t.Error("a later step kept its check")
	}
	if _, ok := got.Runs["said"]; ok {
		t.Error("a later step kept its browser run's end")
	}
	if len(got.NotNeeded) != 0 {
		t.Errorf("a later change kept its already-so mark: %v", got.NotNeeded)
	}
	if len(got.Skipped) != 1 || got.Mode != wire.PlanAuto {
		t.Errorf("the person's choices = %v, %q, want them kept", got.Skipped, got.Mode)
	}
	if len(state.Checks) != 2 || len(state.Runs) != 1 || len(state.Prepared) != 3 || len(state.NotNeeded) != 1 {
		t.Error("the reopen wrote through to the state it read")
	}
	// EACH STEP FROM IT ON MOVES TO A NEW ROUND, which a run started before
	// can no longer record its end in; the steps before keep theirs.
	if got.Reopened["again"] != 1 || got.Reopened["pending"] != 1 || got.Reopened["first"] != 0 {
		t.Errorf("the rounds after a reopen = %v, want the step and those after it moved on", got.Reopened)
	}
	if state.Reopened != nil {
		t.Error("the reopen wrote its rounds through to the state it read")
	}
}

// A CARD'S REOPENABLE MARKS ARE ITS OWN, NEVER AN EARLIER REVISION'S: every
// step is marked again, true only for a done step a reopen changes, so (A) a
// carried step no longer done and (B) every step of a stopped plan read false,
// whatever the card they came from said. Mutation: mark only the steps that
// qualify, leaving the rest as they came, and this fails.
func TestACardsReopenableMarksAreItsOwn(t *testing.T) {
	t.Parallel()
	card := wire.PlanCard{Steps: []wire.PlanStep{
		{ID: "done", State: wire.PlanDone, Reopenable: false},
		{ID: "declined", State: wire.PlanNext, Reopenable: true},
		{ID: "live", State: wire.PlanDone, Reopenable: true},
	}}
	again := func(st assistantdomain.PlanState) wire.PlanCard {
		out := wire.PlanCard{Steps: slices.Clone(card.Steps)}
		for i := range out.Steps {
			if out.Steps[i].ID == "done" && st.Reopened["done"] > 0 {
				out.Steps[i].State = wire.PlanNext
			}
		}
		return out
	}
	got := plan.MarkReopenable(card, assistantdomain.PlanState{}, again)
	for id, want := range map[string]bool{"done": true, "declined": false, "live": false} {
		if s, _ := plan.Step(got, id); s.Reopenable != want {
			t.Errorf("step %s reopenable %v, want %v", id, s.Reopenable, want)
		}
	}
	card.Stopped = true
	for _, s := range plan.MarkReopenable(card, assistantdomain.PlanState{}, again).Steps {
		if s.Reopenable {
			t.Errorf("a stopped plan's step %s reads reopenable", s.ID)
		}
	}
}

// A STEP'S MARKS LAST AS LONG AS THE PLAN NAMES IT: its reopen round and check
// time are dropped once the latest revision no longer has the step, so the
// plan's record grows with its steps and never with its moves. Mutation: keep
// every mark, and this fails.
func TestAStepsMarksLastAsLongAsThePlanNamesIt(t *testing.T) {
	t.Parallel()
	st := assistantdomain.PlanState{
		Reopened:  map[string]int{"kept": 2, "dropped": 1},
		CheckedAt: map[string]string{"kept": "2026-10-24T09:41:00Z", "dropped": "2026-10-24T09:40:00Z"},
	}
	plan.PruneMarks(wire.PlanCard{Steps: []wire.PlanStep{{ID: "kept"}}}, &st)
	if len(st.Reopened) != 1 || st.Reopened["kept"] != 2 || len(st.CheckedAt) != 1 || st.CheckedAt["kept"] == "" {
		t.Errorf("the marks after a revision dropped a step = %v, %v, want only the kept step's",
			st.Reopened, st.CheckedAt)
	}
}

// A PLAN KEEPS A CLAIM ONLY FOR A STEP STILL TO DO (ADR-0186): recording one
// drops the claims of steps the plan reads finished or no longer names, so a
// conversation's plans hold about one claim each, never one per move; and a
// reopen, a revision dropping the step, and the person's press clear it.
// Mutation: keep every claim, or leave one past any of the three, and this
// fails.
func TestAPlanKeepsAClaimOnlyForAStepStillToDo(t *testing.T) {
	t.Parallel()
	card := wire.PlanCard{Steps: []wire.PlanStep{
		{ID: "done", State: wire.PlanDone}, {ID: "skipped", State: wire.PlanSkipped},
		{ID: "so", State: wire.PlanNotNeeded}, {ID: "now", State: wire.PlanNext},
		{ID: "later", State: wire.PlanNext},
	}}
	browser := wire.PlanClaim{Act: wire.PlanActBrowser, Tab: "tab-a"}
	st := assistantdomain.PlanState{Claims: map[string]wire.PlanClaim{"done": browser,
		"skipped": browser, "so": browser, "gone": browser, "later": browser}}
	plan.Claim(card, &st, "now", browser)
	if len(st.Claims) != 2 || st.Claims["now"] != browser || st.Claims["later"] != browser {
		t.Errorf("the claims after one was recorded = %v, want the steps still to do alone", st.Claims)
	}
	if got := plan.Reopen(card, st, "later").Claims; len(got) != 1 || got["now"] != browser {
		t.Errorf("a reopen left claims %v, want those before the step alone", got)
	}
	pruned := plan.CloneState(st)
	plan.PruneMarks(wire.PlanCard{Steps: card.Steps[:4]}, &pruned)
	if _, ok := pruned.Claims["later"]; ok || len(pruned.Claims) != 1 {
		t.Errorf("a revision dropping a step left claims %v", pruned.Claims)
	}
	plan.Press(&st, "now")
	if _, ok := st.Claims["now"]; ok {
		t.Error("the person's press left the step's claim")
	}
}

// THE PLAN THE MODEL READS CARRIES EACH STEP'S VERIFY, AND WHO SAVES A KEY.
// On a plan started with Let Ask Crewlet do it, a key the app holds is saved
// by the dashboard, the model naming no press, a tainted plan's the same way
// (the choice took the plan as seen); with no key held the card offers the
// identity's Open alone, never the person's word; a step held for a press
// (the model's reopen, a later revision) saves only at Continue; walked
// through, the press is the person's. Mutation: drop the verify, name a press
// for the plan's own save or I've done it with no key, hold a tainted plan's
// key, or let a held step save by itself, and this fails.
func TestThePlanTheModelReadsCarriesEachVerifyAndWhoSavesTheKey(t *testing.T) {
	t.Parallel()
	card := wire.PlanCard{Title: "Fix the key", Mode: wire.PlanAuto, Steps: []wire.PlanStep{
		{ID: "make-key", Title: "Generate a team key at Apple", Where: "App Store Connect",
			Kind: wire.PlanOutside, State: wire.PlanDone, Verify: "The row no longer reads Refused.",
			Browser: &wire.PlanBrowser{Sites: []string{"appstoreconnect.apple.com"}, Upload: "hand-in",
				Identity: &wire.PlanBrowserIdentity{Seat: "sre", Agent: "Site Reliability Engineer",
					Lane: "app_store_connect", LaneName: "App Store Connect"}}},
		{ID: "hand-in", Title: "Set up its identity", Where: "Crewlet", Kind: wire.PlanCrewlet,
			State: wire.PlanNext, Watch: wire.PlanWatchRead},
	}}
	if said := plan.Said(card, provenance.NewBoundary()); !strings.Contains(said, "verified when: The row no longer reads Refused.") {
		t.Errorf("the plan reads %q, want the step's recorded verify", said)
	}
	held := plan.Asked{Desktop: true, Held: map[string]wire.HeldFileWhere{"hand-in": wire.HeldInApp}}
	next := plan.Next(card, held)
	for _, want := range []string{"The plan is running", "saves the key the browser step downloaded " +
		"as Site Reliability Engineer's App Store Connect identity by itself", "nothing to press",
		"you never see or handle the key", "still help with the rest of the request"} {
		if !strings.Contains(next, want) {
			t.Errorf("the key's step reads %q, want %q", next, want)
		}
	}
	if strings.Contains(next, "press “"+wire.PlanLabelOpen) || strings.Contains(next, "“"+wire.PlanLabelDone+"”") {
		t.Errorf("the key's step names a press the running plan does not show: %q", next)
	}
	// NO KEY HELD (its hold over, the app restarted): the running card offers
	// the identity's Open alone, and the step is done once the identity works.
	none := card
	none.Steps = slices.Clone(card.Steps)
	none.Steps[1].Open = &wire.Link{Label: "the agent's App Store Connect identity",
		Screen: "integration-agent-action",
		Href:   "#/company/integrations/app_store_connect?do=identity&seat=sre&tab=agents"}
	if next := plan.Next(none, plan.Asked{Desktop: true}); !strings.Contains(next, "The plan is running") ||
		!strings.Contains(next, "offers “"+wire.PlanLabelOpen+" the agent's App Store Connect identity” alone") ||
		!strings.Contains(next, "done once that identity works") ||
		!strings.Contains(next, "You never see or handle the key") ||
		strings.Contains(next, "“"+wire.PlanLabelDone+"”") {
		t.Errorf("a running plan's key step with no key held reads %q, want its Open alone", next)
	}
	reopened := card
	reopened.Steps = slices.Clone(card.Steps)
	reopened.Steps[1].AwaitsPress = true
	if next := plan.Next(reopened, held); !strings.Contains(next, "press “"+wire.PlanLabelContinue+"” on it") ||
		strings.Contains(next, "by itself, asking") {
		t.Errorf("a key step the model made current again reads %q, want the person's Continue", next)
	}
	tainted := card
	tainted.Taint = provenance.SourceWebPage
	if next := plan.Next(tainted, held); !strings.Contains(next, "identity by itself") ||
		!strings.Contains(next, "nothing to press") || !strings.Contains(next, "you never see or handle the key") ||
		strings.Contains(next, "press “"+wire.PlanLabelContinue+"” on it") {
		t.Errorf("a tainted plan's key step the choice took reads %q, want the plan's own save", next)
	}
	revised := tainted
	revised.Steps = slices.Clone(tainted.Steps)
	revised.Steps[1].AwaitsPress = true
	if next := plan.Next(revised, held); !strings.Contains(next, "press “"+wire.PlanLabelContinue+"” on it") ||
		!strings.Contains(next, "You never see or handle the key") || strings.Contains(next, "by itself, asking") {
		t.Errorf("a tainted plan's key step a later revision changed reads %q, want the person's Continue", next)
	}
	guided := card
	guided.Mode = wire.PlanGuide
	if next := plan.Next(guided, held); !strings.Contains(next, "which only the person's own press "+
		"saves") || strings.Contains(next, "The plan is running") {
		t.Errorf("a walked-through plan's key step reads %q, want the person's own press", next)
	}
}

// A CHANGE STEP HELD FOR THE PERSON'S PRESS IS THEIRS TO PREPARE: on a running
// plan the model is told the dashboard prepares a change by itself, except
// one the model made current again or a revision changed, which waits for
// the person's Prepare. Mutation: say the plan prepares a held change by
// itself, and this fails.
func TestAHeldChangeStepWaitsForThePersonsPrepare(t *testing.T) {
	t.Parallel()
	card := wire.PlanCard{Title: "Cap it", Source: wire.PlanFromGoal, Mode: wire.PlanAuto, Steps: []wire.PlanStep{
		{ID: "make", Title: "Make it", Where: "GitHub", Kind: wire.PlanOutside, State: wire.PlanDone,
			Browser: &wire.PlanBrowser{Sites: []string{"github.com"}}},
		{ID: "cap", Title: "Cap the release agent", Where: "Crewlet", Kind: wire.PlanChangeStep,
			State: wire.PlanNext, Change: &wire.PlanChange{Tool: "set_token_budget", Summary: "Cap"}},
	}}
	at := plan.Asked{Desktop: true}
	if next := plan.Next(card, at); !strings.Contains(next, "Ask Crewlet prepares its change by itself") {
		t.Errorf("a change step reads %q, want the plan to prepare it", next)
	}
	card.Steps[1].AwaitsPress = true
	if next := plan.Next(card, at); !strings.Contains(next, "press “"+wire.PlanLabelPrepare+"” on it") ||
		strings.Contains(next, "prepares its change by itself") || !strings.Contains(next, "do_plan_step refuses it") {
		t.Errorf("a held change step reads %q, want the person's Prepare", next)
	}
	// A SETUP FORM'S HELD CHANGE waits for its own press, Do it; a seat
	// goal's change on a setup plan is prepared as a goal plan's is.
	card.Source, card.Kind = wire.PlanFromSetup, "app_store_connect"
	if next := plan.Next(card, at); !strings.Contains(next, "press “"+wire.PlanLabelPrepare+"” on it") {
		t.Errorf("a held seat change on a setup plan reads %q, want the person's Prepare", next)
	}
	card.Steps[1].Change.Tool = plan.SetupStepTool
	if next := plan.Next(card, at); !strings.Contains(next, "press “"+wire.PlanLabelDoIt+"” on it") ||
		strings.Contains(next, "prepares its change by itself") || strings.Contains(next, "do_plan_step") {
		t.Errorf("a held setup change step reads %q, want the person's Do it", next)
	}
}

// WHERE THE CHAT MAKES THE PERSON'S MOVES, THE PLAN'S WORDS NAME THE MOVE, NEVER
// A PRESS FOR IT (ADR-0186): an unstarted plan, a step the plan works by
// itself, one held for the person's word and one the check still refutes are
// each told with the move, and none with the Continue or Try again a move
// makes. A key's save stays the person's own press. Without the move, the
// press is named as before. Mutation: drop the move from any of these, or
// offer a key's save as a move, and this fails.
func TestWhereTheChatMovesThePlanItsWordsNameTheMove(t *testing.T) {
	t.Parallel()
	const move = "plan_move"
	step := wire.PlanStep{ID: "invite", Title: "Invite the company reader", Where: "Play Console",
		Kind: wire.PlanOutside, State: wire.PlanNext,
		Browser: &wire.PlanBrowser{Sites: []string{"play.google.com"}}}
	with := func(mode wire.PlanMode, edit func(*wire.PlanStep)) wire.PlanCard {
		s := step
		edit(&s)
		return wire.PlanCard{Title: "Connect Google Play", Mode: mode, Steps: []wire.PlanStep{s}}
	}
	refuted := func(s *wire.PlanStep) {
		s.State = wire.PlanFailed
		s.Run = &wire.PlanRun{Outcome: wire.PlanRunAlready, At: "2026-12-01T10:00:00Z",
			Attempt: wire.PlanRunsByItself}
		s.Check = &wire.PlanCheck{Outcome: wire.PlanCheckMissing, At: "2026-12-01T10:01:00Z"}
	}
	presses := []string{"press “" + wire.PlanLabelContinue, "that one press picks it up"}
	for _, c := range []struct {
		name  string
		card  wire.PlanCard
		moved string
	}{
		{"unstarted", with("", func(*wire.PlanStep) {}), "call " + move + " first"},
		{"worked by itself", with(wire.PlanAuto, func(*wire.PlanStep) {}), "make the resume move with " + move},
		{"held for the person's word", with(wire.PlanAuto, func(s *wire.PlanStep) { s.AwaitsPress = true }),
			"asked to go on, make the resume move with " + move},
		{"refuted again", with(wire.PlanAuto, refuted), "make the resume move with " + move},
	} {
		t.Run(c.name, func(t *testing.T) {
			next := plan.Next(c.card, plan.Asked{Desktop: true, Move: move})
			if !strings.Contains(next, c.moved) {
				t.Errorf("with the move offered the plan reads %q, want %q", next, c.moved)
			}
			for _, press := range presses {
				if strings.Contains(next, press) {
					t.Errorf("with the move offered the plan names a press (%q): %q", press, next)
				}
			}
			if bare := plan.Next(c.card, plan.Asked{Desktop: true}); strings.Contains(bare, move) {
				t.Errorf("with no move offered the plan names it: %q", bare)
			}
		})
	}
	held := with(wire.PlanAuto, func(s *wire.PlanStep) { s.AwaitsPress = true })
	if next := plan.Next(held, plan.Asked{Desktop: true}); !strings.Contains(next,
		"press “"+wire.PlanLabelContinue+"” on it") {
		t.Errorf("with no move offered a held step reads %q, want the person's Continue", next)
	}
	key := wire.PlanCard{Title: "Fix the key", Mode: wire.PlanAuto, Steps: []wire.PlanStep{
		{ID: "make-key", Title: "Generate a key", Where: "App Store Connect", Kind: wire.PlanOutside,
			State: wire.PlanDone, Browser: &wire.PlanBrowser{Sites: []string{"appstoreconnect.apple.com"},
				Upload: "hand-in", Identity: &wire.PlanBrowserIdentity{Seat: "sre", Agent: "SRE",
					Lane: "app_store_connect", LaneName: "App Store Connect"}}},
		{ID: "hand-in", Title: "Set up its identity", Where: "Crewlet", Kind: wire.PlanCrewlet,
			State: wire.PlanNext, Watch: wire.PlanWatchRead, AwaitsPress: true},
	}}
	at := plan.Asked{Desktop: true, Move: move, Held: map[string]wire.HeldFileWhere{"hand-in": wire.HeldInApp}}
	if next := plan.Next(key, at); !strings.Contains(next, "press “"+wire.PlanLabelContinue+"” on it") ||
		strings.Contains(next, "resume move") {
		t.Errorf("a held key's save reads %q, want the person's own Continue", next)
	}
}
