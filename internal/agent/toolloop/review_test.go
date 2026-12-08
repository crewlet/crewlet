package toolloop_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/toolloop"
)

// A REVIEWED ANSWER IS ANSWERED PAST THE BUDGET, a call and its answer, reading
// the review's note; the second answer is never reviewed. Mutation: review every
// answer, or keep its rounds inside the budget, and the one-round loop never reads it.
func TestAReviewIsAnsweredPastTheBudget(t *testing.T) {
	t.Parallel()
	const note = "Add the link."
	prov := script(runOf(says("open it in words")), runOf(calling("", "search"), says("linked")))
	reviews := 0
	res, err := run(t, toolloop.Config{Provider: prov, Surface: newSurface("search"), MaxRounds: 1,
		Review: func(string) string { reviews++; return note }})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	seen := prov.Seen()
	if len(seen) != 2 || indexOf(seen[1].Messages, note) == -1 || reviews != 1 {
		t.Fatalf("%d runs, %d reviews, want two runs, the second reading the note, and one review", len(seen),
			reviews)
	}
	if res.ExhaustedRounds || !strings.HasSuffix(res.Text, "linked") {
		t.Errorf("exhausted %v, text %q, want the reviewed answer to finish", res.ExhaustedRounds, res.Text)
	}
}

// A REVIEW THAT SAYS NOTHING ADDS NOTHING. Mutation: send an empty note.
func TestAnEmptyReviewEndsTheLoop(t *testing.T) {
	t.Parallel()
	prov := script(runOf(says("all good")))
	if _, err := run(t, toolloop.Config{Provider: prov, Surface: newSurface("search"), MaxRounds: 2,
		Review: func(string) string { return "" }}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if n := len(prov.Seen()); n != 1 {
		t.Errorf("%d runs, want one", n)
	}
}
