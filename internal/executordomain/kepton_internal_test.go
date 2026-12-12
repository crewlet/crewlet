package executordomain

import (
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// A ROW SAYS WHICH NODE KEPT ITS TURN'S BOX, as its end named it, so the next
// turn launched on another node is told its box is there; a row whose end names
// none, or that has no end, says none. Mutation: leave KeptOn out of the row's
// conversion, and this goes red.
func TestARowSaysWhichNodeKeptItsTurnsBox(t *testing.T) {
	t.Parallel()
	kept := Session{Handle: "swe", Turn: "t1",
		Ending: &executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted, KeptOn: "node-a"}}
	if got := kept.Kept().KeptOn; got != "node-a" {
		t.Errorf("the row says node %q kept its box, want node-a", got)
	}
	for name, s := range map[string]Session{
		"an end naming none": {Ending: &executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted}},
		"a live turn":        {},
	} {
		if got := s.Kept().KeptOn; got != "" {
			t.Errorf("%s: the row says node %q kept its box", name, got)
		}
	}
}
