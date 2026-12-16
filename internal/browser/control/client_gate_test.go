package control_test

import (
	"slices"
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
