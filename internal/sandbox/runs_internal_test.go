package sandbox

import (
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
)

// A WAIT'S ANSWER IS TAKEN ONLY FOR THE RUN IT WAITS ON. An answer by turn
// saying how a run left its seat is recorded only on a run whose row waits on
// that very run, in words this build knows, its report redacted; any other
// answer carries no such account.
//
// Mutation: take the account whatever the row waits on (wait-any-run), and an
// answer could tell a run a wait ended that it never made.
func TestAWaitsAnswerIsTakenOnlyForTheRunItWaitsOn(t *testing.T) {
	t.Parallel()
	waiting := PendingRun{TurnID: "t1", WaitsFor: &RunWait{Turn: "t2", Seat: "swe"}}
	left := &types.RunWaited{Turn: "t2", Seat: "swe", Left: types.RunLeftEnded, Outcome: "completed",
		Pushed: types.RunPushedNone, Report: "deployed with password=hunter2-staging"}
	got, err := waitedOf(waiting, left)
	if err != nil || got == nil || got.Turn != "t2" || strings.Contains(got.Report, "hunter2") {
		t.Errorf("the wait's own answer is taken as %+v, %v, want it with its report redacted", got, err)
	}
	for name, tc := range map[string]struct {
		run    PendingRun
		waited *types.RunWaited
	}{
		"a run waiting on none": {PendingRun{TurnID: "t1"}, left},
		"another run":           {PendingRun{TurnID: "t1", WaitsFor: &RunWait{Turn: "t3"}}, left},
		"an unknown leaving": {waiting, &types.RunWaited{Turn: "t2", Left: "vanished",
			Pushed: types.RunPushedNone}},
	} {
		if _, err := waitedOf(tc.run, tc.waited); err == nil {
			t.Errorf("%s: the account was taken", name)
		}
	}
	if got, err := waitedOf(waiting, nil); got != nil || err != nil {
		t.Errorf("an answer saying nothing of a run is taken as %+v, %v", got, err)
	}
}

// A REPLY NEVER ANSWERS A RUN WAITING ON ANOTHER RUN. Its requester's message
// in its conversation is put to the run when it waits on a question, and is
// the answer; parked on a run, it is put to nobody, and the message waits aside
// behind it (ADR-0176).
//
// Mutation: put a wait to its requester as a question is, and its requester's
// next message resumes it.
func TestAReplyNeverAnswersARunWaitingOnAnotherRun(t *testing.T) {
	t.Parallel()
	asked := PendingRun{TurnID: "t1", AgentHandle: "swe", Requester: "ana"}
	reply := Reply{Writer: "ana"}
	if put, err := reply.putTo(t.Context(), asked, &labelled{}); err != nil || !put {
		t.Fatal("the premise: a question is put to the run's requester")
	}
	waiting := asked
	waiting.WaitsFor = &RunWait{Turn: "t2", Seat: "swe", Reason: "its branch first"}
	if put, err := reply.putTo(t.Context(), waiting, &labelled{}); err != nil || put {
		t.Error("the requester's reply was taken as the answer to a wait on another run")
	}
}

// A RUN ACTS NO MORE FROM ITS QUESTION ON, waiting for a person or for another run, nor with an answer whose
// resume has not come; nor from its ending on. It may act at every other time: in a job that holds its
// question, as a resume, as its harness works, while a call of its own that it parked on goes on, and once a
// resume made the call that a person approved, though the run waits for its next one.
//
// Mutations, each red: leave out one of the four; or take a run for stopped in one of the others.
func TestARunSaysSinceWhenItActsNoMore(t *testing.T) {
	t.Parallel()
	asked, ended := time.Date(2031, 4, 7, 9, 0, 0, 0, time.UTC), time.Date(2031, 4, 7, 12, 0, 0, 0, time.UTC)
	call := []CallWait{{Tool: "ci__run"}}
	for name, tc := range map[string]struct {
		run  PendingRun
		want time.Time
	}{
		"waiting for a person":                {PendingRun{Status: StatusAwaiting}, asked},
		"waiting without its box":             {PendingRun{Status: StatusReseed}, asked},
		"answered, its resume to come":        {PendingRun{Status: StatusAnswered}, asked},
		"waiting for an approval":             {PendingRun{Status: StatusAwaiting, HeldCall: &HeldCall{}}, asked},
		"ended, whatever it had asked":        {PendingRun{Status: StatusFinishing, Ending: &RecordedEnding{At: ended}}, ended},
		"its box being made":                  {PendingRun{Status: StatusLaunching}, time.Time{}},
		"at work, its question held":          {PendingRun{Status: StatusRunning}, time.Time{}},
		"resumed":                             {PendingRun{Status: StatusResumed}, time.Time{}},
		"parked on a call of its own":         {PendingRun{Status: StatusAwaiting, ParkedCalls: call}, time.Time{}},
		"its approved call made, resume lost": {PendingRun{Status: StatusAnswered, HeldCall: &HeldCall{CallingAt: ended}}, time.Time{}},
	} {
		tc.run.AskedAt = asked
		if got := Stopped(tc.run); !got.Equal(tc.want) {
			t.Errorf("%s: it acts no more from %s on, want %s", name, got, tc.want)
		}
	}
}
