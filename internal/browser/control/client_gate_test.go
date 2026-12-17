package control_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/clientsource"
)

// THE DASHBOARD KNOWS EVERY PHASE OF A PERSON'S CONTROL, both ways: a
// browser's state naming a phase it does not know is refused whole, so a
// panel keeps its last state while a newer node shows one, and a phase it
// names that the engine never shows is a state nothing reaches: a take the
// dashboard counts as held only once its view says `held`.
//
// Mutation: drop `taking` from contract/browser.ts's BROWSER_CONTROL_PHASES,
// or add a phase to control.Phases, and this names it.
func TestTheDashboardKnowsEveryPhaseOfAPersonsControl(t *testing.T) {
	t.Parallel()
	body, err := clientsource.Literal(clientsource.Tree(t), "BROWSER_CONTROL_PHASES")
	if err != nil {
		t.Fatal(err)
	}
	client := slices.Sorted(slices.Values(clientsource.Strings(body)))
	var engine []string
	for _, p := range control.Phases() {
		engine = append(engine, string(p))
	}
	slices.Sort(engine)
	if !slices.Equal(client, engine) {
		t.Errorf("the dashboard knows the phases %v of a person's control and the engine shows %v: change "+
			"contract/browser.ts's BROWSER_CONTROL_PHASES to the engine's set", client, engine)
	}
}

// THE DASHBOARD ASKS FOR A HOLD'S RECORD ONCE IT IS DUE: a hold's trace waits
// for its box's report HoldReportWait past its end, and an open trace asks for
// its turn again that long and a little more past the end its panel saw. A
// copy below the engine's asks before a hold whose box never reported is
// recorded, and shows it only as the turn next moves.
//
// Mutation: put 5_000 in contract/browser.ts's BROWSER_HOLD_REPORT_WAIT_MS, or
// change control.HoldReportWait, and this names it.
func TestTheDashboardAsksForAHoldsRecordOnceItIsDue(t *testing.T) {
	t.Parallel()
	raw, err := clientsource.Scalar(clientsource.Tree(t), "BROWSER_HOLD_REPORT_WAIT_MS")
	if err != nil {
		t.Fatal(err)
	}
	client, err := strconv.ParseInt(strings.ReplaceAll(raw, "_", ""), 10, 64)
	if err != nil {
		t.Fatalf("contract/browser.ts's BROWSER_HOLD_REPORT_WAIT_MS = %q is not a whole number: %v", raw, err)
	}
	if engine := control.HoldReportWait.Milliseconds(); client != engine {
		t.Errorf("contract/browser.ts's BROWSER_HOLD_REPORT_WAIT_MS is %d and a hold's trace waits %d ms for its "+
			"box's report: change it to the engine's", client, engine)
	}
}
