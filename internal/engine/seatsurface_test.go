package engine_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/engine"
)

// WHAT A SEAT CARRIES IS ON THE SEAT, AND THE ENGINE READS IT THERE: every
// per-seat reader asks the running organisation, never the document beside
// it, so no two readers disagree about which seats exist. The cases check the
// values the conversion must carry.

// ITS SANDBOX CAP AND ITS OWN PROVISIONING RIDE THE SEAT: dropped, the round cap
// silently becomes the provider default and the setup steps never run, leaving
// a harness promised an environment its box lacks.
func TestASeatsSandboxCapAndSetupAreOnTheRuntimeSeat(t *testing.T) {
	t.Parallel()
	e := newEngine(t, engine.Options{Company: parsedCompany(t, seatSurfaceDoc)})

	seat := e.Company().Org.Role("dev")
	if seat == nil || seat.Sandbox == nil {
		t.Fatal("the seat carries no sandbox block")
	}
	if seat.Sandbox.MaxTurns == nil || *seat.Sandbox.MaxTurns != 12 {
		t.Errorf("the seat's max_turns = %v, want the 12 its file declares — "+
			"unset silently takes the provider default", seat.Sandbox.MaxTurns)
	}
	if len(seat.Sandbox.Setup) != 1 || seat.Sandbox.Setup[0].Name != "fetch" {
		t.Fatalf("the seat's setup steps = %+v, want the one its file declares",
			seat.Sandbox.Setup)
	}
	if got := seat.Sandbox.Setup[0].Commands; !slices.Equal(got, []string{"make deps"}) {
		t.Errorf("the step's commands = %v, want what the file wrote", got)
	}
}

// THE WEBHOOK SECRET INDEX HOLDS EACH SEAT'S OWN APP. A seat this node has not
// applied answers EMPTY: the route answers "cannot verify" with a 503, where
// another app's secret would refuse every delivery while Slack showed the app healthy.
func TestTheWebhookSecretIndexCarriesEachSeatsOwnApp(t *testing.T) {
	// NOT PARALLEL: it sets the environment variable the seat's ${VAR}
	// resolves through.
	t.Setenv("DEV_HOOK", "whsec_dev")
	e := newEngine(t, engine.Options{Company: parsedCompany(t, seatSurfaceDoc)})

	secrets := e.WebhookSecrets()
	if got := secrets.Slack["dev"]; got != "whsec_dev" {
		t.Errorf("the index holds %q for the seat, want its own app's resolved "+
			"secret", got)
	}
	if _, held := secrets.Slack["nobody"]; held {
		t.Error("the index holds a secret for a seat nobody has hired")
	}
	// THE SAME INDEX FOR THE SAME COMPANY: assembling it walks every seat
	// and resolves every reference, on every inbound delivery's path.
	again := e.WebhookSecrets()
	if mapOf(secrets.Slack) != mapOf(again.Slack) {
		t.Error("two reads of one published company built two indexes, so " +
			"every inbound delivery pays for a roster walk and a secret " +
			"lookup per credential")
	}
}

// mapOf identifies a map by the table it points at, telling the same value
// from two equal ones.
func mapOf(m map[string]string) uintptr { return reflect.ValueOf(m).Pointer() }

// seatSurfaceDoc is a company whose one agent carries every per-seat fact
// these cases check.
var seatSurfaceDoc = strings.TrimSpace(`
name: Acme
providers:
  llm:
    zulu:
      model: claude-sonnet-5
  sandbox:
    fake: true
integrations:
  slack: {}
roles:
  - name: CEO
    handle: ceo
    llm: zulu
units:
  - name: Engineering
    id: eng
    roles:
      - name: Dev
        handle: dev
        llm: zulu
        code:
          access: review
        integrations:
          slack:
            enabled: true
            bot_token: "${DEV_BOT}"
            signing_secret: "${DEV_HOOK}"
        sandbox:
          max_turns: 12
          setup:
            - name: fetch
              commands: ["make deps"]
`) + "\n"
