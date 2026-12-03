package assistant_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	_ "github.com/crewlet/crewlet/internal/googleplay" // registers Google Play's seat access
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/vendortext"
)

const sreEmail = "sre@acme-id.iam.gserviceaccount.com"

// seatRig is a company whose Google Play setup is at the company reader and
// whose Agents tab lists SRE, off, with its own Google identity not added:
// what an agent's goal reads.
type seatRig struct {
	mu   sync.Mutex
	seen []string
}

// playAccess is Google Play's Agents tab: its levels, the apps its company
// reader lists, and SRE's lane.
func playAccess() seataccess.Answer {
	lane := seataccess.LaneGooglePlay
	return seataccess.Answer{Kind: integration.KindGooglePlay, Revision: "r1",
		Options: []seataccess.Options{{Lane: lane, Scoped: true, ScopeRequired: true, ScopeLive: true,
			Scope: []string{"com.example.app"}, ScopeNames: map[string]string{"com.example.app": "Example"},
			Levels: []seataccess.Level{{ID: "read", Name: "Read"}, {ID: "operate", Name: "Operate"},
				{ID: "administer", Name: "Administer"}}}},
		Seats: []seataccess.SeatAnswer{{Handle: "sre", Name: "SRE", Lanes: map[seataccess.Lane]seataccess.LaneAnswer{
			lane: {Plan: []seataccess.Step{}, Identity: &seataccess.IdentityAnswer{Offered: true,
				Status: seataccess.IdentityNone, Said: "Needs you: add SRE's own Google identity in Google Play.",
				Guide: &seataccess.IdentityGuide{Vendor: "Google Play", Name: sreEmail,
					Role: "View app information (read-only), Reply to reviews",
					Steps: []seataccess.GuideStep{{Text: vendortext.Of(
						vendortext.UI("Users and permissions").At(usersURL))}}}}}}}}}
}

func (r *seatRig) handle(req exec.Request) exec.Response {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, req.Method+" "+req.Path)
	switch req.Method + " " + req.Path {
	case "GET /setup/integrations/google_play":
		return playSetup()
	case "GET /setup/integrations/google_play/places":
		return evals.JSON(map[string]any{"kind": "google_play", "values": map[string]any{}, "places": []any{}})
	case "GET /setup/integrations/google_play/access":
		return evals.JSON(playAccess())
	}
	return assistanttest.Routes(nil)(req)
}

// seatPlanRig is a conversation that asks for Google Play's setup with
// rounds, as an administrator.
func seatPlanRig(t *testing.T, rounds ...evals.Round) *assistanttest.Rig {
	t.Helper()
	rig := &seatRig{}
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	f := assistanttest.NewRig(t, evals.RigOptions{
		Tools:   []catalog.Tool{assistanttest.Tool(t, catalog.StartSetupPlanTool)},
		Handler: rig.handle, Person: &admin, Rounds: rounds})
	f.Store.Seed(f.Person.ID, f.Conversation, "Google Play for SRE")
	return f
}

// activePlan is the conversation's active plan as the person reads it now.
func activePlan(t *testing.T, f *assistanttest.Rig) wire.PlanCard {
	t.Helper()
	card, err := f.MovePlan(context.Background(), "read", assistant.PlanRead, "", "")
	if err != nil {
		t.Fatal(err)
	}
	return card
}

// AN AGENT'S GOAL IS BOUND BY THE ENGINE, NEVER WRITTEN BY THE MODEL: named
// by its name and the level its words settle, SRE's goal draws a setup plan
// that carries SRE's own steps, every value read from the Agents tab, and
// tells the model the goal and the two identities apart; an agent or a level
// the tab does not hold is refused with what it does hold. Mutation: take the
// level as written, or draw the seat's steps from the call, and this fails.
func TestAnAgentsGoalIsBoundByTheEngine(t *testing.T) {
	t.Parallel()
	f := seatPlanRig(t,
		evals.Call("bad", catalog.StartSetupPlanTool, map[string]any{"integration": "google_play",
			"agent": "SRE", "access": "Superuser"}),
		evals.Call("ok", catalog.StartSetupPlanTool, map[string]any{"integration": "google_play",
			"agent": "SRE", "access": "Operate"}),
		evals.Say("Google Play is set up for SRE step by step."))
	asked, err := f.Ask("goal", "Prepare the SRE seat for Google Play, like its App Store Connect access", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(asked.TurnID, 0)
	if answer, _ := lastToolAnswer(f, "bad"); !answer.Failed ||
		!strings.Contains(answer.Content, `"Read", "Operate" or "Administer"`) {
		t.Errorf("an unknown level was answered %q, want refused naming the levels", answer.Content)
	}
	answer, _ := lastToolAnswer(f, "ok")
	for _, want := range []string{"Set up Google Play for SRE", "[seat-on] Turn SRE on at Operate",
		"[seat-invite] Invite SRE's own account", "SRE works on Google Play at Operate, which does not hold yet",
		"The company reader (Crewlet's read-only account) and SRE's own account are two identities"} {
		if !strings.Contains(answer.Content, want) {
			t.Errorf("the model read %q, want %q", answer.Content, want)
		}
	}
	card := activePlan(t, f)
	if card.Seat == nil || card.Seat.Level != "operate" || card.Seat.Handle != "sre" {
		t.Fatalf("the plan's seat = %+v, want SRE at operate", card.Seat)
	}
	on := stepOf(card, plan.SeatOnStep)
	if on.Change == nil || on.Change.Args["access"] != "operate" || on.Change.Args["handle"] != "sre" {
		t.Errorf("the turn-on step = %+v, want the Agents tab's save for SRE at operate", on)
	}
	invite := stepOf(card, plan.SeatInviteStep)
	if len(invite.Copy) == 0 || invite.Copy[0].Value != sreEmail || invite.Browser == nil {
		t.Errorf("the invite step = %+v, want SRE's identity from the Agents tab, in the browser", invite)
	}
}

// AN AGENT'S GOAL NAMED ON THE INTEGRATION'S RUNNING PLAN REVISES IT: the
// same plan, its next revision, saying what it was updated after, and the
// steps it added after the person chose Let Ask Crewlet do it wait for their
// press, as any revision's do (ADR-0186). Mutation: start a new plan for the
// goal, and the person loses the plan they chose to run.
func TestAnAgentsGoalRevisesTheIntegrationsRunningPlan(t *testing.T) {
	t.Parallel()
	f := seatPlanRig(t,
		evals.Call("p1", catalog.StartSetupPlanTool, map[string]any{"integration": "google_play"}),
		evals.Say("Here is the plan."),
		evals.Call("p2", catalog.StartSetupPlanTool, map[string]any{"integration": "google_play",
			"agent": "sre", "access": "operate"}),
		evals.Say("The plan now carries SRE's own steps."))
	asked, err := f.Ask("setup", "Help me set up Google Play", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(asked.TurnID, 0)
	first := activePlan(t, f)
	if _, err := f.MovePlan(context.Background(), "auto", assistant.PlanChooseMode, "", wire.PlanAuto); err != nil {
		t.Fatal(err)
	}
	asked, err = f.Ask("goal", "Now give SRE access like it has on App Store Connect", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(asked.TurnID, 0)
	card := activePlan(t, f)
	if card.PlanID != first.PlanID || card.Revision != 2 || card.Revised == nil ||
		card.Revised.Reason != "your goal for SRE on Google Play" {
		t.Fatalf("the plan = %s revision %d revised %+v, want the same plan's second revision",
			card.PlanID, card.Revision, card.Revised)
	}
	if on := stepOf(card, plan.SeatOnStep); !on.AwaitsPress {
		t.Errorf("a seat step added after the choice = %+v, want it held for the person's press", on)
	}
	if card.Mode != wire.PlanAuto {
		t.Errorf("the revision's mode = %q, want the person's choice kept", card.Mode)
	}
}
