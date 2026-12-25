package prompts

import (
	"strings"
	"testing"
)

// A RUN IN THE BOX ITS LAST TURN LEFT IS TOLD ITS WORK IS THERE, and never that
// its box is new or its checkout fresh; that nothing it left running runs; each
// file the keep removed for holding a credential, and how many more; and, where
// its container was made again or its home restored into a new box of the same
// setup, that what it wrote outside its home is gone. A run in a new box whose
// last box another turn took, is kept on another node, is gone from
// this one or was sealed and cannot be read back is told that, then everything
// a new box is.
// Mutation: tell the kept box the new-box section, drop the removed paths, say
// a recreated or restored box keeps its tools, or tell a moved box nothing of
// it, and this goes red.
func TestARunInTheKeptBoxIsToldItsWorkIsThere(t *testing.T) {
	t.Parallel()
	kept := BuildNextTurn(NextTurn{BaseTurn: "t-1", Home: "/boxes/t-1/home", Box: NextBoxKept,
		Removed: []string{"repo/.env", ".config/tool/(a name in it)"}, RemovedMore: 3})
	for _, want := range []string{"in the box your last turn left", "uncommitted changes are as you left them",
		"written again", "`repo/.env`", "`.config/tool/(a name in it)`", "and 3 more",
		"Nothing you left running still runs", "tools and uncommitted changes"} {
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

	recreated := BuildNextTurn(NextTurn{BaseTurn: "t-1", Box: NextBoxRecreated, Removed: []string{"repo/.env"}})
	for _, want := range []string{"in the box your last turn left", "uncommitted changes are as you left them",
		"made again from its image", "outside `$HOME`", "Nothing you left running still runs", "`repo/.env`"} {
		if !strings.Contains(recreated, want) {
			t.Errorf("the recreated box's lead lacks %q:\n%s", want, recreated)
		}
	}
	// "container" is false of a kubernetes home's new pod, which this lead serves too.
	for _, never := range []string{"new box", "tools and uncommitted", "container"} {
		if strings.Contains(recreated, never) {
			t.Errorf("the recreated box's lead says %q:\n%s", never, recreated)
		}
	}
	restored := BuildNextTurn(NextTurn{BaseTurn: "t-1", Box: NextBoxRestored, Removed: []string{"repo/.env"},
		RemovedMore: 1})
	for _, want := range []string{"in the box your last turn left", "moved into a new box of the same setup",
		"uncommitted changes", "outside `$HOME`", "Nothing you left running still runs", "`repo/.env`",
		"and 1 more"} {
		if !strings.Contains(restored, want) {
			t.Errorf("the restored box's lead lacks %q:\n%s", want, restored)
		}
	}
	for _, never := range []string{"is in a new box", "FRESH checkout", "tools and uncommitted"} {
		if strings.Contains(restored, never) {
			t.Errorf("the restored box's lead says %q:\n%s", never, restored)
		}
	}
	gone := BuildNextTurn(NextTurn{BaseTurn: "t-1", Box: NextBoxGone})
	for _, want := range []string{"was kept, but its files are gone", "is in a new box"} {
		if !strings.Contains(gone, want) {
			t.Errorf("the gone box's lead lacks %q:\n%s", want, gone)
		}
	}

	mismatch := BuildNextTurn(NextTurn{BaseTurn: "t-1", Box: NextBoxMismatch})
	for _, want := range []string{"no longer fits", "where it runs", "its setup changed", "is in a new box"} {
		if !strings.Contains(mismatch, want) {
			t.Errorf("the lead of a run whose box no longer fits lacks %q:\n%s", want, mismatch)
		}
	}

	unreachable := BuildNextTurn(NextTurn{BaseTurn: "t-1", Box: NextBoxUnreachable})
	for _, want := range []string{"is on storage no node could reach", "went with its box", "is in a new box"} {
		if !strings.Contains(unreachable, want) {
			t.Errorf("the lead of a run whose box no node reached lacks %q:\n%s", want, unreachable)
		}
	}
	if strings.Contains(unreachable, "node's disk") {
		t.Errorf("the lead of a run whose box no node reached names a node's disk:\n%s", unreachable)
	}

	unsealed := BuildNextTurn(NextTurn{BaseTurn: "t-1", Box: NextBoxUnsealed})
	for _, want := range []string{"sealed to move", "could not be read back", "is in a new box"} {
		if !strings.Contains(unsealed, want) {
			t.Errorf("the lead of a run whose sealed box is unreadable lacks %q:\n%s", want, unsealed)
		}
	}
	unrestored := BuildNextTurn(NextTurn{BaseTurn: "t-1", Box: NextBoxUnrestored})
	for _, want := range []string{"sealed to move", "too busy to restore it", "is in a new box"} {
		if !strings.Contains(unrestored, want) {
			t.Errorf("the lead of a run whose node's restores stayed busy lacks %q:\n%s", want, unrestored)
		}
	}

	setupUnknown := BuildNextTurn(NextTurn{BaseTurn: "t-1", Box: NextBoxSetupUnknown})
	for _, want := range []string{"could not be brought back to its setup", "is in a new box"} {
		if !strings.Contains(setupUnknown, want) {
			t.Errorf("the lead of a run whose last box's setup is unknown lacks %q:\n%s", want, setupUnknown)
		}
	}

	unstartable := BuildNextTurn(NextTurn{BaseTurn: "t-1", Box: NextBoxUnstartable})
	for _, want := range []string{"was given up", "could start no job in it", "went with its box", "is in a new box"} {
		if !strings.Contains(unstartable, want) {
			t.Errorf("the lead of a run whose last box was given up lacks %q:\n%s", want, unstartable)
		}
	}

	taken := BuildNextTurn(NextTurn{BaseTurn: "t-1", Box: NextBoxTaken})
	for _, want := range []string{"The box your last turn left was taken by another run", "is in a new box",
		"FRESH checkout"} {
		if !strings.Contains(taken, want) {
			t.Errorf("the taken box's lead lacks %q:\n%s", want, taken)
		}
	}
	elsewhere := BuildNextTurn(NextTurn{BaseTurn: "t-1", Box: NextBoxElsewhere})
	for _, want := range []string{"is kept on another node", "is in a new box"} {
		if !strings.Contains(elsewhere, want) {
			t.Errorf("the lead of a run on another node than its box lacks %q:\n%s", want, elsewhere)
		}
	}
	if strings.Contains(elsewhere, "could not be moved") {
		t.Errorf("the lead of a run whose box nobody tried to move says it could not be:\n%s", elsewhere)
	}
	told := map[string]NextUnmoved{}
	for _, u := range NextUnmovedAll {
		lead := BuildNextTurn(NextTurn{BaseTurn: "t-1", Box: NextBoxElsewhere, Unmoved: u})
		if !strings.Contains(lead, "and could not be moved here: ") || !strings.Contains(lead, "is in a new box") {
			t.Errorf("the lead of a run whose box was not moved (%s) does not say so:\n%s", u, lead)
		}
		if was, said := told[lead]; said {
			t.Errorf("the box not moved for %s and for %s are told alike", was, u)
		}
		told[lead] = u
	}
	if fresh := BuildNextTurn(NextTurn{BaseTurn: "t-1"}); strings.Contains(fresh, "The box your last turn left") {
		t.Errorf("a new box nobody took is told another turn took its box:\n%s", fresh)
	}
	if fire := BuildNextTurn(NextTurn{BaseTurn: "f-1", Fire: true, Box: NextBoxKept}); !strings.Contains(fire,
		"in the box your last fire left") {
		t.Errorf("a fire in its kept box is told in a turn's words:\n%s", fire)
	}
}
