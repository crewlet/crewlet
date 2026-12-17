package coord_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/coord"
)

// THE DASHBOARD KNOWS EVERY END OF A PERSON'S CONTROL, both ways: a renewal or
// hand-back refused control_not_held names how the hold ended, and the
// dashboard words it as the end it names, an end it does not know as one it
// cannot tell. A copy short of the engine's says nothing of an end the engine
// told, and one naming more words an end nothing reaches.
//
// Mutation: drop `idle` from contract/browser.ts's BROWSER_CONTROL_ENDS, or add
// an end to coord.BrowserControlEnds, and this names it.
func TestTheDashboardKnowsEveryEndOfAPersonsControl(t *testing.T) {
	t.Parallel()
	body, err := clientsource.Literal(clientsource.Tree(t), "BROWSER_CONTROL_ENDS")
	if err != nil {
		t.Fatal(err)
	}
	client := slices.Sorted(slices.Values(clientsource.Strings(body)))
	var engine []string
	for _, e := range coord.BrowserControlEnds {
		engine = append(engine, string(e))
	}
	slices.Sort(engine)
	if !slices.Equal(client, engine) {
		t.Errorf("the dashboard knows the ends %v of a person's control and the engine ends it %v: change "+
			"contract/browser.ts's BROWSER_CONTROL_ENDS to the engine's set", client, engine)
	}
}

// THE DASHBOARD ASKS A STALLED TAKE AGAIN WITHIN ITS HOLD: a take's hold is
// marked answered just before its 202 and lasts BrowserControlTTL from that
// mark, and the take asked again once it has ended is refused
// control_not_held, so the dashboard waits a third of its copy for a take's
// answer before asking again. A copy above the engine's asks a stalled take
// again past its hold, which ends it, and one below gives up on a take sooner
// than that reason asks.
//
// Mutation: put 90_000 in contract/browser.ts's BROWSER_CONTROL_TTL_MS, or
// change coord.BrowserControlTTL, and this names it.
func TestTheDashboardAsksAStalledTakeAgainWithinItsHold(t *testing.T) {
	t.Parallel()
	raw, err := clientsource.Scalar(clientsource.Tree(t), "BROWSER_CONTROL_TTL_MS")
	if err != nil {
		t.Fatal(err)
	}
	client, err := strconv.ParseInt(strings.ReplaceAll(raw, "_", ""), 10, 64)
	if err != nil {
		t.Fatalf("contract/browser.ts's BROWSER_CONTROL_TTL_MS = %q is not a whole number: %v", raw, err)
	}
	if engine := coord.BrowserControlTTL.Milliseconds(); client != engine {
		t.Errorf("contract/browser.ts's BROWSER_CONTROL_TTL_MS is %d and a person's hold lasts %d ms: change "+
			"it to the engine's", client, engine)
	}
}
