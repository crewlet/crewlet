package setupapi_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// planOf is the plan Ask Crewlet draws from the route's own answer about an
// integration, for the agent a goal names or for none.
func (s *surface) planOf(t *testing.T, name string, agent *wire.PlanSeat, read plan.SeatRead) wire.PlanCard {
	t.Helper()
	res := s.do(t, http.MethodGet, "/setup/integrations/"+name, "", nil)
	var answer plan.Setup
	if err := json.Unmarshal(res.Body.Bytes(), &answer); err != nil || res.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, %v: %s", name, res.Code, err, res.Body)
	}
	in := catalog.PlanInput(answer)
	in.ID, in.Seat, in.SeatRead = uuid.New(), agent, read
	card := plan.Build(in)
	if err := (wire.Card{Type: wire.CardPlan, Plan: &card}).Validate(); err != nil {
		t.Fatal(err)
	}
	return card
}

// asRead is a plan as a person reads it: where each step is taken, what it says
// and how it stands.
func asRead(card wire.PlanCard) string {
	var out []string
	for _, step := range card.Steps {
		title := strings.Join(append([]string{step.Title}, step.Says...), " | ")
		out = append(out, fmt.Sprintf("%s: %s = %s", step.Where, title, step.State))
	}
	return strings.Join(out, "\n")
}

// planStep is the step of card a person reads as title.
func planStep(t *testing.T, card wire.PlanCard, title string) wire.PlanStep {
	t.Helper()
	for _, step := range card.Steps {
		if step.Title == title {
			return step
		}
	}
	t.Fatalf("no step says %q:\n%s", title, asRead(card))
	return wire.PlanStep{}
}

// A MODULE'S SETUP IS A PLAN LIKE ANY INTEGRATION'S, from its file alone: what is
// done at the vendor first, then the boxes somebody has to fill, then what the
// vendor needs of Crewlet, which there is once the connection is made, and the
// agents last. A box with a default, or one a person may leave, is no step.
func TestAModulesSetupIsAPlan(t *testing.T) {
	t.Parallel()
	s := installed(t, "")
	before := s.planOf(t, "desk", nil, plan.SeatRead{})
	if got, want := asRead(before), `Acme Desk: Prepare the connection | Open Settings > API in Acme Desk and create a key. = next
Crewlet: Address = waiting
Crewlet: API key = waiting
Acme Desk: Let its events reach Crewlet | Under Webhooks, add the address with the signing secret. = waiting
Crewlet: Turn agents on = waiting`; got != want {
		t.Errorf("before anybody connected it, the plan is\n%s\nwant\n%s", got, want)
	}
	if before.Title != "Set up Acme Desk" || before.Kind != "desk" || before.Goal == nil || before.Goal.Met {
		t.Errorf("the plan is %q for %q, its goal %+v", before.Title, before.Kind, before.Goal)
	}
	if key := planStep(t, before, "API key"); key.Kind != wire.PlanHandOff || key.Field != "key" || key.Text != "Shown once." ||
		key.Open == nil || *key.Open != catalog.SetupLink("desk", "Acme Desk") {
		t.Errorf("the key's step is %+v", key)
	}

	s.connect(t, "desk", `{"values": {"connection.module": "desk", "url": "https://desk.example.com", "key": "sk-1"}}`)
	after := s.planOf(t, "desk", nil, plan.SeatRead{})
	if got, want := asRead(after), `Acme Desk: Prepare the connection | Open Settings > API in Acme Desk and create a key. = done
Crewlet: Address = done
Crewlet: API key = done
Acme Desk: Let its events reach Crewlet | Under Webhooks, add the address with the signing secret. = next
Crewlet: Turn agents on = waiting`; got != want {
		t.Errorf("once it is connected, the plan is\n%s\nwant\n%s", got, want)
	}
	announce := planStep(t, after, "Let its events reach Crewlet")
	if len(announce.Copy) != 1 || announce.Copy[0].Value != fixtureWebhookBase+"/webhooks/desk" ||
		announce.Open == nil || *announce.Open != catalog.SettingsLink("desk", "Acme Desk") {
		t.Errorf("the vendor is told where its events go with %+v, opening %+v", announce.Copy, announce.Open)
	}
}

// AN ANSWER THAT OPENS A FURTHER QUESTION MAKES IT A STEP, and one that asks
// nothing further leaves it out: by what the settings hold, not by the choice a
// new form opens with.
func TestAModulesPlanAsksWhatItsAnswersAsk(t *testing.T) {
	t.Parallel()
	for chosen, asks := range map[string]bool{"pro": true, "team": false} {
		s := installed(t, `"integrations": {"desk": {"settings": {"url": "https://desk.example.com", "plan": "`+chosen+`"}}},`)
		if got := asRead(s.planOf(t, "desk", nil, plan.SeatRead{})); strings.Contains(got, "Crewlet: Audit key = waiting") != asks {
			t.Errorf("on the %s plan its audit key is a step: want %v of\n%s", chosen, asks, got)
		}
	}
}

// AN AGENT THAT IS ON AND WAITS FOR ITS OWN FORM IS A STEP OF ITS OWN, which
// opens that agent's form and not the company's.
func TestAModulesPlanNamesAnAgentThatWaits(t *testing.T) {
	t.Parallel()
	card := staffed(t, "true").planOf(t, "desk", nil, plan.SeatRead{})
	step := planStep(t, card, "Finish SRE Lead's setup on Acme Desk")
	if step.Text != `Fill in its "Personal token"` || step.Open == nil ||
		*step.Open != catalog.AgentFormLink("desk", "Acme Desk", "sre-lead", "SRE Lead") {
		t.Errorf("the agent's step is %+v", step)
	}
	if strings.Contains(asRead(card), "Turn agents on") {
		t.Errorf("with one waiting, every agent is still to turn on:\n%s", asRead(card))
	}
}

// A GOAL FOR ONE AGENT CARRIES WHAT THE AGENT NEEDS OF ITS OWN: its account at
// the vendor and its box before it is on, and after it the address its own events
// arrive at. Its box is saved on its own form, whatever the company's holds.
func TestAModulesPlanForOneAgent(t *testing.T) {
	t.Parallel()
	s := staffedBy(t, postedDigest, "false")
	s.answersAt(t, func(string) string { return `{"id": "U1"}` })
	lead := &wire.PlanSeat{Handle: "sre-lead", Name: "SRE Lead", Lane: "desk", LaneName: "Acme Desk"}
	before := s.planOf(t, "desk", lead, plan.SeatRead{Status: seataccess.StatusOff, StatusLabel: "Off"})
	if got, want := asRead(before), `Acme Desk: Prepare the connection | Open Settings > API in Acme Desk and create a key. = done
Crewlet: Address = done
Crewlet: API key = done
Acme Desk: Prepare SRE Lead | Create an account for SRE Lead. = next
Crewlet: Personal token for SRE Lead = waiting
Crewlet: Turn SRE Lead on = waiting
Acme Desk: Let SRE Lead's events reach Crewlet | Under Webhooks, add the address of SRE Lead. = waiting
Crewlet: Check SRE Lead's Acme Desk row is In sync = waiting`; got != want {
		t.Errorf("before it is on, the plan is\n%s\nwant\n%s", got, want)
	}
	if token := planStep(t, before, "Personal token for SRE Lead"); token.Kind != wire.PlanHandOff || token.Field != "token" ||
		token.Open == nil || *token.Open != catalog.AgentFormLink("desk", "Acme Desk", "sre-lead", "SRE Lead") {
		t.Errorf("its token's step is %+v", token)
	}
	if on := planStep(t, before, "Turn SRE Lead on"); on.Change == nil || on.Change.Tool != plan.SeatTool ||
		fmt.Sprint(on.Change.Args) != "map[enabled:true handle:sre-lead integration:desk]" {
		t.Errorf("it is turned on by %+v", on.Change)
	}

	res := s.do(t, http.MethodPost, "/setup/integrations/desk/inputs", `{"seat": "sre-lead", "values": {"token": "pat-1"}}`, nil)
	if res.Code != http.StatusCreated {
		t.Fatalf("the save answered %d: %s", res.Code, res.Body)
	}
	after := s.planOf(t, "desk", lead, plan.SeatRead{Enabled: true, Status: seataccess.StatusInSync, StatusLabel: "In sync"})
	if got, want := asRead(after), `Acme Desk: Prepare the connection | Open Settings > API in Acme Desk and create a key. = done
Crewlet: Address = done
Crewlet: API key = done
Acme Desk: Prepare SRE Lead | Create an account for SRE Lead. = done
Crewlet: Personal token for SRE Lead = done
Crewlet: Turn SRE Lead on = done
Acme Desk: Let SRE Lead's events reach Crewlet | Under Webhooks, add the address of SRE Lead. = next
Crewlet: Check SRE Lead's Acme Desk row is In sync = done`; got != want {
		t.Errorf("once it is on, the plan is\n%s\nwant\n%s", got, want)
	}
	announce := planStep(t, after, "Let SRE Lead's events reach Crewlet")
	if len(announce.Copy) != 1 || announce.Copy[0].Value != fixtureWebhookBase+"/webhooks/desk/sre-lead" ||
		announce.Open == nil || *announce.Open != catalog.AgentLink("desk", "Acme Desk", "sre-lead", "SRE Lead") {
		t.Errorf("the vendor is told where the agent's events go with %+v, opening %+v", announce.Copy, announce.Open)
	}
}

// A SECOND CONNECTION'S PLAN SAYS WHICH ONE IT IS OF, by the name a person tells
// the two apart by, and sets up that one.
func TestASecondConnectionsPlanNamesIt(t *testing.T) {
	t.Parallel()
	s := installed(t, `"integrations": {"desk_eu": {"module": "desk", "settings": {"url": "https://eu.example.com"}}},`)
	card := s.planOf(t, "desk_eu", nil, plan.SeatRead{})
	if card.Title != "Set up Acme Desk (desk_eu)" || card.Kind != "desk_eu" ||
		card.Open == nil || *card.Open != catalog.SetupLink("desk_eu", "Acme Desk (desk_eu)") {
		t.Errorf("the plan is %q for %q, opening %+v", card.Title, card.Kind, card.Open)
	}
	if got := planStep(t, card, "Address").State; got != wire.PlanDone {
		t.Errorf("its address is %s", got)
	}
}
