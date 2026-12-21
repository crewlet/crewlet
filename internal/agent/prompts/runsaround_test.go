package prompts

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/provenance"
)

// THE RUNS AROUND A RUN ARE LISTED ONLY WHERE THERE ARE SOME, another
// requester's by stage and item alone and the same requester's with its title
// in its fence.
//
// Mutation: list another requester's title, or write the section for none, and
// this goes red.
func TestTheRunsAroundARunAreListedByWhomEachWorksFor(t *testing.T) {
	t.Parallel()
	token := provenance.NewBoundary()
	if got := RunsAround(nil, token); got != "" {
		t.Errorf("a run alone is told %q", got)
	}
	runs := []RunAround{
		{Turn: "run-b", Seat: "swe", OwnSeat: true, Stage: "running", Item: "ENG-1", SameRequester: true,
			Conversation: "chatlet", SameConversation: true, Branch: "logout", Title: "add the logout button",
			Label: provenance.ExecutorSession("swe"), TakesMessages: true},
		{Turn: "run-c", Seat: "swe", OwnSeat: true, Stage: "parked_on_question", Item: "ENG-2", Title: "bob's plan"},
	}
	got := RunsAround(runs, token)
	if !strings.HasPrefix(got, runsAroundHeader) || strings.Contains(got, "bob's plan") ||
		!strings.Contains(got, "turn `run-c` (this seat), a run for another requester, parked on question, on work item ENG-2") ||
		!strings.Contains(got, "in this conversation, branch `logout`") {
		t.Errorf("the runs are listed as:\n%s", got)
	}
	if fences := provenance.Fences(got, token); len(fences) != 1 || !strings.Contains(fences[0], "add the logout button") {
		t.Errorf("the same requester's title is not one fence: %q", fences)
	}
}

// EVERY RUN RELATION IS SAID, each in words of its own. A line names how
// another seat's run bears on the caller's work, so a relation without words
// would list the run as bearing on nothing, and two relations said alike (the
// two ways a written record relates two runs) could not be told apart.
//
// Mutation: drop a relation's words, or say both written ways alike, and this
// goes red.
func TestEveryRunRelationIsSaid(t *testing.T) {
	t.Parallel()
	seen := map[string]RunRelation{}
	for _, r := range RunRelations {
		said := relationSaid[r]
		if said == "" {
			t.Errorf("relation %s has no words", r)
			continue
		}
		if other, ok := seen[said]; ok {
			t.Errorf("relations %s and %s are both said %q", other, r, said)
		}
		seen[said] = r
	}
}
