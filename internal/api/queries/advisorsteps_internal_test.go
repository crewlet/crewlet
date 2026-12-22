package queries

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/runstep"
	"github.com/crewlet/crewlet/internal/store"
)

// missingGH and denied are steps of two problems, as a review marks one.
func missingGH(cause runstep.Cause, why string) runstep.Mark {
	return runstep.NewMark(runstep.Step{Tool: "Bash", Call: "gh pr create", Made: 1, Failed: 1, At: 4, Of: 9,
		First: "sh: 1: gh: command not found"}, cause, why)
}

func denied(cause runstep.Cause) runstep.Mark {
	return runstep.NewMark(runstep.Step{Tool: "Bash", Call: "git push", Made: 1, Failed: 1, At: 8, Of: 9,
		First: "remote: write access to repository not granted"}, cause, "")
}

// phaseRecord is one finished phase of turn, as the event log keeps it.
func phaseRecord(t *testing.T, id, agent, role, turn string, at time.Time, marks ...runstep.Mark) store.EventRecord {
	t.Helper()
	payload, err := json.Marshal(types.AgentPhaseCompleted{Agent: agent, RoleName: role, TurnID: turn,
		Phase: "review", StepMarks: marks})
	if err != nil {
		t.Fatal(err)
	}
	return store.EventRecord{ID: id, Type: types.AgentPhaseCompleted{}.EventType(), Category: "system", Time: at,
		AgentID: agent, Tags: store.ExtractTags(payload), Payload: payload}
}

// THE ADVISOR COUNTS A WEEK OF MARKS OFF THE REVIEWS' LISTING, one a problem and
// cause of each review, by the marks' own index and never a payload: a seat off
// the chart and a record naming no turn are left out, and a week not every node
// answered for is unread, never read in part.
//
// Mutations, each red: read the payload, which the fake's listing lacks; name
// the type beside the marks; count a seat off the chart, or a record of no turn;
// take a partial week for a whole one.
func TestTheAdvisorCountsMarksOffTheReviewsListing(t *testing.T) {
	t.Parallel()
	s, ceo := acmeSources(t)
	now := time.Date(2030, 1, 9, 12, 0, 0, 0, time.UTC)
	gh, push := missingGH(runstep.CauseSetup, ""), denied(runstep.CauseAgent)
	var asked store.ListQuery
	var reads int
	events := runsEvents{asked: &asked, reads: &reads, complete: true, pages: [][]store.EventRecord{
		{phaseRecord(t, "p3", ceo, "CEO", "t-3", now, gh, push), phaseRecord(t, "p2", "a-gone", "QA", "t-2", now, gh)},
		{phaseRecord(t, "p1", ceo, "CEO", "t-1", now, gh), phaseRecord(t, "p0", ceo, "CEO", "", now, gh)}}}
	s.Events = events
	got, err := s.markedSteps(t.Context(), now)
	if err != nil {
		t.Fatal(err)
	}
	want := []advisor.MarkedStep{
		{Seat: "ceo", Turn: "t-3", Cause: runstep.CauseAgent, Problem: push.Problem},
		{Seat: "ceo", Turn: "t-3", Cause: runstep.CauseSetup, Problem: gh.Problem},
		{Seat: "ceo", Turn: "t-1", Cause: runstep.CauseSetup, Problem: gh.Problem}}
	if !slices.Equal(got, want) {
		t.Errorf("the week's marks are %+v\nwant %+v", got, want)
	}
	if !asked.Marked || asked.Type != "" || !asked.Since.Equal(now.Add(-advisor.Window)) || !asked.Until.Equal(now) {
		t.Errorf("asked %+v, want the week's marked reviews by their own index", asked)
	}
	events.complete = false
	s.Events = events
	if got, err := s.markedSteps(t.Context(), now); err == nil {
		t.Errorf("a week a node did not answer for reads as %+v", got)
	}
}
