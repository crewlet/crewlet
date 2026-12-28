package turnctx_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
)

// A TURN KEEPS ITS NEWEST ANSWERS WITHIN ITS BOUND: past the bound the oldest
// answers go first, each counted against its tool so a citation of a dropped
// call is told apart from one of a call never made; an answer larger than the
// whole bound is not kept; and a nil record has seen nothing.
//
// Mutation: drop the newest answer instead of the oldest, and the call a turn
// just made cannot be cited.
func TestATurnKeepsItsNewestAnswersWithinItsBound(t *testing.T) {
	t.Parallel()
	seen := turnctx.NewSeen()
	chunk := strings.Repeat("x", turnctx.MaxSeenBytes/4)
	for _, tool := range []string{"first", "second", "third", "fourth", "fifth"} {
		seen.Note(turnctx.Answer{Tool: tool, Output: chunk})
	}
	if kept, dropped := seen.Of("first"); len(kept) != 0 || dropped != 1 {
		t.Errorf("the oldest answer: %d kept, %d dropped; want it dropped and counted", len(kept), dropped)
	}
	if kept, dropped := seen.Of("fifth"); len(kept) != 1 || dropped != 0 {
		t.Errorf("the newest answer: %d kept, %d dropped; want it kept", len(kept), dropped)
	}
	seen.Note(turnctx.Answer{Tool: "huge", Output: strings.Repeat("x", turnctx.MaxSeenBytes+1)})
	if kept, dropped := seen.Of("huge"); len(kept) != 0 || dropped != 1 {
		t.Errorf("an answer past the whole bound: %d kept, %d dropped; want it counted and not kept", len(kept), dropped)
	}
	if kept, _ := seen.Of("fifth"); len(kept) != 1 {
		t.Error("an answer too large to keep pushed out one the turn held")
	}

	var none *turnctx.Seen
	none.Note(turnctx.Answer{Tool: "first", Output: "kept nowhere"})
	if kept, dropped := none.Of("first"); len(kept) != 0 || dropped != 0 {
		t.Errorf("a nil record holds %d answers (%d dropped)", len(kept), dropped)
	}
	var turn *turnctx.Turn
	if turn.Answers() != nil {
		t.Error("no turn has seen something")
	}
}

// ALL THAT A TURN WAS SHOWN IS READ NEWEST FIRST, whatever tool showed it, with how much the
// bound let go: an email's sources are taken from it, and one that is missing without a word
// would read as something that its agent made up.
//
// Mutation: return the answers as they are held, or forget to add up what went.
func TestATurnTellsAllItWasShown(t *testing.T) {
	t.Parallel()
	seen := turnctx.NewSeen()
	chunk := strings.Repeat("x", turnctx.MaxSeenBytes/2)
	for _, tool := range []string{"first", "second", "third"} {
		seen.Note(turnctx.Answer{Tool: tool, Output: chunk})
	}
	kept, dropped := seen.All()
	if len(kept) != 2 || kept[0].Tool != "third" || kept[1].Tool != "second" || dropped != 1 {
		t.Errorf("%d kept, %d dropped; want the third and the second, and one that went", len(kept), dropped)
	}
	kept[0].Tool = "changed"
	if again, _ := seen.All(); again[0].Tool != "third" {
		t.Error("whoever reads the answers can change them")
	}
	var none *turnctx.Seen
	if kept, dropped := none.All(); len(kept) != 0 || dropped != 0 {
		t.Errorf("a nil record holds %d answers (%d dropped)", len(kept), dropped)
	}
}

// EVERY TEXT THAT A CALL GAVE ITS TOOL IS FOUND, however deep it stands in the arguments: the
// words of whoever called, which a tool may repeat, would else read as something that the tool
// knows. Names of arguments are none of them.
//
// Mutation: look at the arguments themselves alone, or go on after the reader has enough.
func TestEveryTextACallGaveIsFound(t *testing.T) {
	t.Parallel()
	call := turnctx.Answer{Args: map[string]any{"body": "one", "count": 7.0, "asks": true, "none": nil,
		"options": []any{"two", map[string]any{"label": "three", "more": []any{[]any{"four"}}}}}}
	got := slices.Sorted(call.Given())
	if want := []string{"four", "one", "three", "two"}; !slices.Equal(got, want) {
		t.Errorf("the call gave %q, want %q", got, want)
	}
	n := 0
	for range call.Given() {
		n++
		break
	}
	if n != 1 || len(slices.Collect(turnctx.Answer{}.Given())) != 0 {
		t.Errorf("a reader who has enough gets %d texts, and one of a call without arguments some", n)
	}
}
