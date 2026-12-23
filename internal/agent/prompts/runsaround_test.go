package prompts

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/toolname"
)

// THE RUNS AROUND A RUN ARE LISTED ONLY WHERE THERE ARE SOME, another
// requester's by stage, item and whether it is in this conversation alone, and the
// same requester's with its title in its fence.
//
// Mutation: list another requester's title or leave out that its run is in this
// conversation, or write the section for none, and
// this goes red.
func TestTheRunsAroundARunAreListedByWhomEachWorksFor(t *testing.T) {
	t.Parallel()
	token := provenance.NewBoundary()
	if got := RunsAround(nil, token, RunsMeet{Offered: true, Colleagues: true}); got != "" {
		t.Errorf("a run alone is told %q", got)
	}
	runs := []RunAround{
		{Turn: "run-b", Seat: "swe", OwnSeat: true, Stage: "running", Item: "ENG-1", SameRequester: true,
			Conversation: "chatlet", SameConversation: true, Branch: "logout", Title: "add the logout button",
			Label: provenance.ExecutorSession("swe"), TakesMessages: true},
		{Turn: "run-c", Seat: "swe", OwnSeat: true, Stage: "parked_on_question", Item: "ENG-2", Title: "bob's plan"},
		{Turn: "run-d", Seat: "swe", OwnSeat: true, Stage: "parked_on_question", Conversation: "chatlet",
			SameConversation: true, Title: "bob's plan"},
	}
	got := RunsAround(runs, token, RunsMeet{})
	if !strings.HasPrefix(got, runsAroundHeader) || strings.Contains(got, "bob's plan") ||
		!strings.Contains(got, "turn `run-c` (this seat), a run for another requester, parked on question, on work item ENG-2\n") ||
		!strings.HasSuffix(got, "turn `run-d` (this seat), a run for another requester, parked on question, in this conversation") ||
		!strings.Contains(got, "in this conversation, branch `logout`") {
		t.Errorf("the runs are listed as:\n%s", got)
	}
	if fences := provenance.Fences(got, token); len(fences) != 1 || !strings.Contains(fences[0], "add the logout button") {
		t.Errorf("the same requester's title is not one fence: %q", fences)
	}
}

// A RUN AROUND IS MET WHERE `CALL_MEET` REACHES IT, NOT ONLY WAITED FOR: the
// section offers a meet with the caller's own seat's runs by turn id in `runs`
// wherever the launch is offered `call_meet`, and with another seat's run by its
// seat's handle only where its turn may call colleagues, which one at the depth
// limit may not; a launch not offered the call is told of no meet at all.
//
// Mutation: offer the meet with another seat's run whatever the turn may call,
// drop it, or offer any meet without the call, and this goes red.
func TestTheRunsAroundOfferAMeetWhereCallMeetReachesThem(t *testing.T) {
	t.Parallel()
	token := provenance.NewBoundary()
	byTurn, byHandle := "with its turn id in `runs`", "`"+toolname.CallMeet+"` with its seat's handle"
	own := RunAround{Turn: "run-b", Seat: "swe", OwnSeat: true, Stage: "running"}
	other := RunAround{Turn: "run-q", Seat: "qa", Stage: "running", Relation: RelationSameItem}
	for name, tc := range map[string]struct {
		runs             []RunAround
		meet             RunsMeet
		turnID, ofHandle bool
	}{
		"not offered the call": {runs: []RunAround{own, other}, meet: RunsMeet{Colleagues: true}},
		"its own seat's run":   {runs: []RunAround{own}, meet: RunsMeet{Offered: true}, turnID: true},
		"another seat's, free to call": {runs: []RunAround{other},
			meet: RunsMeet{Offered: true, Colleagues: true}, ofHandle: true},
		"another seat's, at the cap": {runs: []RunAround{other}, meet: RunsMeet{Offered: true}},
		"both, free to call": {runs: []RunAround{own, other},
			meet: RunsMeet{Offered: true, Colleagues: true}, turnID: true, ofHandle: true},
		"both, at the cap": {runs: []RunAround{own, other}, meet: RunsMeet{Offered: true}, turnID: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := RunsAround(tc.runs, token, tc.meet)
			if strings.Contains(got, byTurn) != tc.turnID || strings.Contains(got, byHandle) != tc.ofHandle {
				t.Errorf("the section offers a meet by turn id %v and by handle %v, want %v and %v:\n%s",
					strings.Contains(got, byTurn), strings.Contains(got, byHandle), tc.turnID, tc.ofHandle, got)
			}
		})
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
