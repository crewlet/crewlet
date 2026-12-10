package prompts

import (
	"strings"
	"testing"
)

// A RUN IN THE BOX ITS LAST TURN LEFT IS TOLD ITS WORK IS THERE, and never that
// its box is new or its checkout fresh; it is told each file the keep removed
// for holding a credential, and how many more. A run in a new box whose last
// box went on with another turn, or is kept on another node, is told that, then
// everything a new box is. Mutation: tell the kept box the new-box section,
// drop the removed paths, or tell a moved box nothing of it, and this goes red.
func TestARunInTheKeptBoxIsToldItsWorkIsThere(t *testing.T) {
	t.Parallel()
	kept := BuildNextTurn(NextTurn{BaseTurn: "t-1", Home: "/boxes/t-1/home", Box: NextBoxKept,
		Removed: []string{"repo/.env", ".config/tool/(a name in it)"}, RemovedMore: 3})
	for _, want := range []string{"in the box your last turn left", "uncommitted changes are as it left them",
		"written again", "`repo/.env`", "`.config/tool/(a name in it)`", "and 3 more"} {
		if !strings.Contains(kept, want) {
			t.Errorf("the kept box's lead lacks %q:\n%s", want, kept)
		}
	}
	for _, never := range []string{"new box", "FRESH checkout", "/boxes/t-1/home"} {
		if strings.Contains(kept, never) {
			t.Errorf("the kept box's lead says %q:\n%s", never, kept)
		}
	}
	if clean := BuildNextTurn(NextTurn{BaseTurn: "t-1", Box: NextBoxKept}); strings.Contains(clean, "removed") {
		t.Errorf("a kept box the keep removed nothing from is told of removals:\n%s", clean)
	}

	taken := BuildNextTurn(NextTurn{BaseTurn: "t-1", Box: NextBoxTaken})
	for _, want := range []string{"went on with another conversation's turn", "You are in a new box",
		"FRESH checkout"} {
		if !strings.Contains(taken, want) {
			t.Errorf("the taken box's lead lacks %q:\n%s", want, taken)
		}
	}
	elsewhere := BuildNextTurn(NextTurn{BaseTurn: "t-1", Box: NextBoxElsewhere})
	for _, want := range []string{"kept on the node your seat ran on then", "You are in a new box"} {
		if !strings.Contains(elsewhere, want) {
			t.Errorf("the lead of a run on another node than its box lacks %q:\n%s", want, elsewhere)
		}
	}
	if fresh := BuildNextTurn(NextTurn{BaseTurn: "t-1"}); strings.Contains(fresh, "went on with") ||
		strings.Contains(fresh, "kept on the node") {
		t.Errorf("a new box nobody took is told its box went on:\n%s", fresh)
	}
	if fire := BuildNextTurn(NextTurn{BaseTurn: "f-1", Fire: true, Box: NextBoxKept}); !strings.Contains(fire,
		"in the box your last fire left") {
		t.Errorf("a fire in its kept box is told in a turn's words:\n%s", fire)
	}
}
