package queries

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/runstep"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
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

// THE ADVISOR COUNTS A WEEK OF MARKS OFF THE REVIEWS' LISTING, one a problem of
// each review, by the marks' own index and never a payload: a seat off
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

// stepFinding is a finding of class resting on turns, about gh's absence, as
// the advisor log keeps it.
func stepFinding(t *testing.T, class advisor.Class, turns ...string) advisordomain.FindingRow {
	t.Helper()
	f := advisor.Finding{Class: class, Severity: advisor.SeverityCosts, Actor: advisor.ActorOwner,
		Source: advisor.SourceEvidence, Area: advisor.AreaSetup, Subject: advisor.Subject{Kind: advisor.SubjectCompany},
		Focus: missingGH("", "").Problem, Fix: advisor.Fix{Kind: advisor.FixAskCrewlet, Options: []advisor.Option{}}}
	for _, turn := range turns {
		f.Records = append(f.Records, advisor.Record{Kind: advisor.RecordTurn, ID: turn})
	}
	body, err := json.Marshal(advisor.Observe(f, advisor.Span{}, "r1"))
	if err != nil {
		t.Fatal(err)
	}
	return advisordomain.FindingRow{ID: "f-1", Key: advisor.Key(f), Class: string(class),
		State: advisordomain.StateOpen, Revision: 1, Body: body}
}

// THE STEPS A FINDING RESTS ON ARE READ OFF ITS TURNS' OWN RECORDS: one a turn,
// as the mark that was counted has it, the first of the finding's problem in the
// newest review of it that marked one; newest first, each with whose turn it
// was. A seat the company no longer has keeps the name its record gives, a turn
// no longer in the log has none and is still counted, and a finding of another
// class rests on none.
//
// Mutations, each red: take a turn's oldest mark, or its review's last; take a
// mark of another problem; drop the sort; answer the steps of any class; name a
// seat that left by the chart alone; answer an unknown finding with an empty
// list; count the turns that have a step.
func TestTheStepsAFindingRestsOnAreReadOffItsTurns(t *testing.T) {
	t.Parallel()
	s, ceo := acmeSources(t)
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	for _, rec := range []store.EventRecord{
		phaseRecord(t, "a1", ceo, "CEO", "t-a", at, missingGH(runstep.CauseAgent, "It never looked for gh.")),
		phaseRecord(t, "a2", ceo, "CEO", "t-a", at.Add(time.Minute), denied(runstep.CauseSetup),
			missingGH(runstep.CauseSetup, "The box has no gh."), missingGH(runstep.CauseAgent, "It asked for gh again.")),
		phaseRecord(t, "a3", ceo, "CEO", "t-a", at.Add(2*time.Minute), denied(runstep.CauseSetup)),
		phaseRecord(t, "b1", "a-gone", "QA", "t-b", at.Add(3*time.Minute), missingGH(runstep.CauseSetup, "")),
	} {
		if err := db.Events().Append(t.Context(), rec); err != nil {
			t.Fatal(err)
		}
	}
	s.Events = eventfan.Solo("node-a", db.Events(), s.FleetTime)
	s.Advisor = historyLog{row: stepFinding(t, advisor.ClassStepRepeated, "t-a", "t-b", "t-aged-out")}
	got, err := s.advisorFindingSteps(t.Context(), FromMap(map[string]any{"id": "f-1"}))
	if err != nil {
		t.Fatal(err)
	}
	want := []AdvisorStep{
		{At: at.Add(3 * time.Minute), TurnID: "t-b", Name: "QA", Mark: missingGH(runstep.CauseSetup, "")},
		{At: at.Add(time.Minute), TurnID: "t-a", Seat: "ceo", Name: "CEO", Mark: missingGH(runstep.CauseSetup, "The box has no gh.")}}
	steps := got.(AdvisorSteps)
	if !slices.Equal(steps.Steps, want) || steps.Turns != 3 {
		t.Errorf("the finding's steps are %+v of %d turns\nwant %+v of 3", steps.Steps, steps.Turns, want)
	}
	if !steps.Coverage.Complete || len(steps.Coverage.Nodes) != 1 {
		t.Errorf("read over %+v, want this node, whole", steps.Coverage)
	}

	s.Advisor = historyLog{row: stepFinding(t, advisor.ClassRoundCap, "t-a")}
	got, err = s.advisorFindingSteps(t.Context(), FromMap(map[string]any{"id": "f-1"}))
	if err != nil {
		t.Fatal(err)
	}
	if other := got.(AdvisorSteps); other.Steps == nil || len(other.Steps) != 0 || other.Turns != 0 || !other.Coverage.Complete {
		t.Errorf("a finding of another class rests on %+v, want no step", other)
	}

	s.Advisor = noticeLog{}
	var absent *NotFound
	if _, err := s.advisorFindingSteps(t.Context(), FromMap(map[string]any{"id": "f-2"})); !errors.As(err, &absent) {
		t.Errorf("a finding nobody has answers %v, want it named as absent", err)
	}
}

// A STEP OF A TURN THAT HELD EMAILS IS SHOWN WITHOUT WHAT WAS TRIED AND PRINTED to who may not read those emails: which
// problem it was, its cause and its turn stay, for the finding rests on them, and the answer says why the rest is
// missing. A step of any other turn is shown whole beside it, and an administrator reads both.
//
// Mutation: read a phase's marks without asking what its turn held.
func TestTheAdvisorsStepsLeaveOutAnEmailsWords(t *testing.T) {
	t.Parallel()
	s, ceo := acmeSources(t)
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	whole := missingGH(runstep.CauseSetup, "The box has no gh.")
	for turn, held := range map[string]executorkeep.EmailHeld{"t-email": executorkeep.EmailWritten, "t-chat": executorkeep.EmailNone} {
		rec := phaseRecord(t, "p-"+turn, ceo, "CEO", turn, at, whole)
		rec.Emails = held
		if held != executorkeep.EmailNone {
			rec.Tags[store.EmailsTagKey] = string(held)
		}
		if err := db.Events().Append(t.Context(), rec); err != nil {
			t.Fatal(err)
		}
	}
	s.Events = eventfan.Solo("node-a", db.Events(), s.FleetTime)
	s.Advisor = historyLog{row: stepFinding(t, advisor.ClassStepRepeated, "t-email", "t-chat")}
	admin := iam.Principal{ID: uuid.New(), Login: "ana.diaz", Kind: iam.KindPerson, Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantAdmin}}
	assistant := admin
	assistant.Via, assistant.AssistScope = iam.AssistName(uuid.New()), iam.AssistScopeRead
	for name, tc := range map[string]struct {
		reader iam.Principal
		email  runstep.Mark // the step of the turn that held one, as it is shown
	}{
		"an administrator": {admin, whole},
		"the assistant":    {assistant, runstep.Mark{Cause: whole.Cause, Problem: whole.Problem}},
	} {
		got, err := s.advisorFindingSteps(iam.WithPrincipal(t.Context(), tc.reader), FromMap(map[string]any{"id": "f-1"}))
		if err != nil {
			t.Fatal(err)
		}
		answer, shown := got.(AdvisorSteps), map[string]runstep.Mark{}
		for _, step := range answer.Steps {
			shown[step.TurnID] = step.Mark
		}
		if shown["t-email"] != tc.email || shown["t-chat"] != whole || answer.Turns != 2 {
			t.Errorf("%s is shown %+v of %d turns, want %+v of the turn of emails and %+v of the other", name, shown, answer.Turns,
				tc.email, whole)
		}
		if said := answer.EmailsWithheld != ""; said != (tc.email != whole) {
			t.Errorf("%s is told %q", name, answer.EmailsWithheld)
		}
	}
}
