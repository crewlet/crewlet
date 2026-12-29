package engine_test

import (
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
        sandbox:
          max_turns: 12
          setup:
            - name: fetch
              commands: ["make deps"]
`) + "\n"
