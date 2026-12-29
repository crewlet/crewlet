package coord_test

import (
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// A NODE IS GONE ONCE ITS REMOVAL SAYS THAT IT IS OUT, and only until it writes again: against no row, or one
// that the store took before, nothing waits for it. A row stored after it is a node running under the id.
//
// Mutation: compare the row with Since (the writer's clock), let a later row leave it gone, or call a node gone
// whose removal is under way, and what must be read by every node passes one that runs.
func TestANodeIsGoneOnceItIsOutAndUntilItWritesAgain(t *testing.T) {
	t.Parallel()
	stored := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	for _, step := range coord.RemovalSteps {
		r := coord.NodeRemoval{Node: "node-9", Step: step, StoredAt: coord.StoredOn[coord.InPositions](stored)}
		for row, gone := range map[time.Time]bool{
			{}:                          true,
			stored.Add(-time.Minute):    true,
			stored:                      true,
			stored.Add(time.Nanosecond): false,
		} {
			wrote := coord.Stored[coord.InPositions]{}
			if !row.IsZero() {
				wrote = coord.StoredOn[coord.InPositions](row)
			}
			if want := gone && step == coord.RemovalOut; r.Gone(wrote) != want {
				t.Errorf("%s, stored at %v, against a row stored at %v: gone %t, want %t", step, stored, row,
					r.Gone(wrote), want)
			}
		}
	}
}

// A NODE THAT LEFT IS TO STAY OUT, AND ONE THAT SOMEBODY HAS BACK ISN'T, whatever else its record says. One that has yet to go may be either:
// it starts again after a crash, unless it was out before and something started it all the same.
//
// Mutations: let one that left start again; keep out one that somebody has back, or that has only been told to go; refuse one that goes a second
// time.
func TestANodeThatLeftIsToStayOut(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	either := []bool{false, true}
	may := map[coord.RemovalStep][]bool{coord.RemovalMoves: either, coord.RemovalStops: either, coord.RemovalLeaves: {true},
		coord.RemovalOut: {true}, coord.RemovalReturns: {false}}
	for _, step := range coord.RemovalSteps {
		for _, out := range either {
			is := coord.NodeRemoval{Node: "node-c", By: "ada", ByKind: iam.ActorHuman, OperatorID: "op-1", At: at, OpID: "op-2", Step: step,
				Since: fleettime.New(func() time.Time { return at }, nil).Started(), StaysOut: out}
			if err := is.Validate(); (err == nil) != slices.Contains(may[step], out) {
				t.Errorf("%s, and to stay out: %t: %v", step, out, err)
			}
		}
	}
}

// THE COMPANY DOES WITHOUT EACH ROLE THAT WAS NAMED, and without no other.
//
// Mutation: look for a role's name anywhere in the text.
func TestWhatARemovalGivesUpIsWhatWasNamed(t *testing.T) {
	t.Parallel()
	for roles, up := range map[string][]string{"": nil, "gitlet": {"gitlet"}, "gitlet,mail": {"gitlet", "mail"}} {
		for _, role := range []string{"gitlet", "mail", "git", "workers"} {
			if does := (coord.NodeRemoval{WithoutRoles: roles}).GivesUp(role); does != slices.Contains(up, role) {
				t.Errorf("without %q the company does without %s: %t", roles, role, does)
			}
		}
	}
}
