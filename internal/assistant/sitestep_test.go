package assistant_test

import (
	"cmp"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/wire"
)

// sitePlan is a goal plan of one step on a site the person named, worked in
// the desktop browser.
func sitePlan(site string) map[string]any {
	return map[string]any{"title": "Read the open orders", "run": true, "steps": []any{
		map[string]any{"id": "orders", "title": "Read the open orders", "kind": "outside",
			"site": site, "verify": "The orders are read in the browser."},
	}}
}

// A GOAL PLAN WORKS A SITE THE PERSON NAMED (ADR-0187): asked to do something
// on a site no integration covers, start_plan binds a site step to that one
// host, the person's own request starts it, and its run is the plan's own:
// bound from the plan, offered the browser tools, told the site and its rules.
// Mutation: refuse a site step, or bind a run's sites from anywhere but the
// plan, and this fails.
func TestAGoalPlanWorksASiteThePersonNamed(t *testing.T) {
	t.Parallel()
	f := runRig(t, evals.Call("p1", catalog.StartPlanTool, sitePlan("https://shop.example.com/orders")),
		evals.Say("Reading your orders first."), evals.Say("Reading the page."))
	accepted, err := askFrom(f, "do", "Read my open orders at shop.example.com for me", true)
	if err != nil {
		t.Fatal(err)
	}
	drawn, card := drawnPlan(t, f.Follow(accepted.TurnID, 0))
	st := stepOf(drawn, "orders")
	if drawn.Mode != wire.PlanAuto || st.Outside == nil || !st.Outside.Site || st.Browser == nil ||
		strings.Join(st.Browser.Sites, ",") != "shop.example.com" {
		t.Fatalf("the plan was drawn in mode %q with step %+v, want it running on the one site",
			drawn.Mode, st)
	}
	before := len(f.Model.Requests())
	bound, err := inBrowser(f, "run", card, "orders")
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(bound.TurnID, 0)
	if !offeredAt(f, before, catalog.BrowserReadTool) || offeredAt(f, before, catalog.BrowserOpenTool) {
		t.Error("the site step's run was not offered the browser tools alone")
	}
	if prompts := f.Model.Prompts(); !strings.Contains(prompts,
		"open at https://shop.example.com/orders on the sites shop.example.com only") {
		t.Error("the site step's run was not told its page and its one site")
	}
}

// A SITE STEP IS HELD TO THE RULES OF ANY SITE ASK CREWLET ASKS FOR, AND MORE
// (ADR-0187): the engine's own host is never a site step, a site step is
// always a site the person's own words name, since the app may begin it
// without asking, and a plan composed after outside text opens the site alone.
// Mutation: bind a site step without browser_open's rules, drop the named
// check on a clean turn, or take a path after outside text, and a case draws.
func TestASiteStepIsHeldToTheRulesOfASiteAskCrewletAsksFor(t *testing.T) {
	t.Parallel()
	outside := evals.Call("x1", catalog.ReadAPITool, map[string]any{"route": "GET /executors"})
	for name, c := range map[string]struct {
		rounds []evals.Round
		input  string
		why    string
	}{
		"own host": {rounds: []evals.Round{evals.Call("p1", catalog.StartPlanTool,
			sitePlan("https://"+openHost+"/settings"))}, why: "Crewlet's own address"},
		"named by outside text": {rounds: []evals.Round{outside,
			evals.Call("p1", catalog.StartPlanTool, sitePlan("https://other.example.org/"))},
			why: "never name other.example.org"},
		"never named": {rounds: []evals.Round{evals.Call("p1", catalog.StartPlanTool,
			sitePlan("https://shop.example.com/"))}, why: "never name shop.example.com"},
		"a path after outside text": {rounds: []evals.Round{outside,
			evals.Call("p1", catalog.StartPlanTool, sitePlan("https://shop.example.com/orders?status=open"))},
			input: "Read my open orders at shop.example.com for me", why: "opens the site alone"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := runRig(t, append(c.rounds, evals.Say("Not planned."))...)
			accepted, err := f.Svc.Start(t.Context(), assistant.TurnStart{Person: f.Person,
				Conversation: f.Conversation, Key: evals.Key("do"), Read: f.Grant("do"),
				Input: cmp.Or(c.input, "Read my open orders for me"), DesktopBrowser: true,
				Origin: openHost})
			if err != nil {
				t.Fatal(err)
			}
			for _, fr := range f.Follow(accepted.TurnID, 0) {
				if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardPlan {
					t.Fatal("a plan with a site step the rules refuse was drawn")
				}
			}
			answer, _ := lastToolAnswer(f, "p1")
			if !answer.Failed || !strings.Contains(answer.Content, "site:") ||
				!strings.Contains(answer.Content, c.why) {
				t.Errorf("start_plan answered %q, want the site refused because %q", answer.Content, c.why)
			}
		})
	}
}

// AFTER OUTSIDE TEXT, A SITE THE PERSON NAMED IS STILL A SITE STEP (ADR-0187):
// its address is the site alone, and the plan waits for the person's press.
// Mutation: refuse every site step on a plan outside text shaped, and this
// draws nothing.
func TestASiteStepAfterOutsideTextOpensTheSiteAlone(t *testing.T) {
	t.Parallel()
	f := runRig(t, evals.Call("x1", catalog.ReadAPITool, map[string]any{"route": "GET /executors"}),
		evals.Call("p1", catalog.StartPlanTool, sitePlan("https://shop.example.com/")),
		evals.Say("The card shows the step."))
	accepted, err := askFrom(f, "do", "Read my open orders at shop.example.com for me", true)
	if err != nil {
		t.Fatal(err)
	}
	drawn, _ := drawnPlan(t, f.Follow(accepted.TurnID, 0))
	st := stepOf(drawn, "orders")
	if st.Browser == nil || st.Browser.URL != "https://shop.example.com/" || drawn.Mode != "" {
		t.Errorf("the plan was drawn in mode %q with step %+v, want the site alone, waiting for "+
			"the person", drawn.Mode, st)
	}
}
