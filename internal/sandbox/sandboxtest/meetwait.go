package sandboxtest

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// askMeetWait parks turnID's job in meet, as the engine's wait does:
// [sandbox.MeetWaitQuestion] put to nobody. It returns the job.
func askMeetWait(t *testing.T, s sandbox.PendingStore, turnID string, meet uuid.UUID) string {
	t.Helper()
	Ask(t, s, turnID, sandbox.Ask{Question: sandbox.MeetWaitQuestion, Meet: &sandbox.MeetWait{Meet: meet}})
	return mustGet(t, s, turnID).LaunchID
}

// heardWake is the message id names, as the engine seals it for the row.
func heardWake(id string) *sandbox.SealedWake {
	return &sandbox.SealedWake{ID: id, Sealed: []byte("sealed:" + id)}
}

// A WAIT IN A MEET IS CARRIED ON ONCE, BY ITS OWN MEET'S NEXT MESSAGE. The park
// names its own job whatever the ask carried, and is the engine's to carry on,
// never a person's; a message for another meet or another job writes
// nothing; the first message is kept on the row
// with its own clock; the same message again is heard before; a second one
// waits for the next job, as mail beside a message changes nothing; the
// carrying on is claimed as the engine's, a second message waiting then too; and
// the next job opens with no wait.
//
// Mutation: drop the meet or job check in HearInMeet, keep the first
// message under a second, hear nothing once the carrying on is claimed, or leave
// MeetWait on a new launch, and this goes red.
func testAWaitInAMeetIsCarriedOnOnceByItsMeetsNextMessage(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	launch := mustLaunched(t, s, run("t1"))
	meet := uuid.New()
	Ask(t, s, "t1", sandbox.Ask{Question: sandbox.MeetWaitQuestion,
		Meet: &sandbox.MeetWait{Meet: meet, Job: "another-job"}})
	if err := s.MarkAwaiting(ctx, "t1", sandbox.Clarification{AskedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("MarkAwaiting: %v", err)
	}
	parked := mustGet(t, s, "t1")
	if parked.MeetWait == nil || parked.MeetWait.Job != launch || !parked.EngineAnswers() ||
		parked.WaitsOnPerson() || !parked.WaitsOnRuns() {
		t.Fatalf("the park is %+v (engine answers %v, on a person %v); want the job's own, put to nobody",
			parked.MeetWait, parked.EngineAnswers(), parked.WaitsOnPerson())
	}

	hear := func(h sandbox.Hearing) (sandbox.HeardOutcome, error) { return s.HearInMeet(ctx, "t1", h) }
	for name, h := range map[string]sandbox.Hearing{
		"another meet": {Launch: launch, Meet: uuid.New(), Wake: heardWake("m-4")},
		"another job":  {Launch: uuid.NewString(), Meet: meet, Wake: heardWake("m-4")},
	} {
		if got, err := hear(h); err != nil || got != sandbox.HeardNotParked {
			t.Errorf("%s: HearInMeet = %q, %v; want not parked", name, got, err)
		}
	}
	if mustGet(t, s, "t1").MeetWait.Over() {
		t.Fatal("a message for another meet or job carried the wait on")
	}

	first := sandbox.Hearing{Launch: launch, Meet: meet, Wake: heardWake("m-4")}
	if got, err := hear(first); err != nil || got != sandbox.HeardNow {
		t.Fatalf("the next message = %q, %v; want heard now", got, err)
	}
	heard := mustGet(t, s, "t1").MeetWait
	if heard.Heard == nil || heard.Heard.ID != "m-4" || heard.Heard.At.IsZero() || heard.Mail {
		t.Fatalf("the row keeps %+v; want message m-4, dated, and no mail", heard)
	}
	if got, err := hear(first); err != nil || got != sandbox.HeardBefore {
		t.Errorf("the same message again = %q, %v; want heard before", got, err)
	}
	if got, err := hear(sandbox.Hearing{Launch: launch, Meet: meet}); err != nil || got != sandbox.HeardBefore {
		t.Errorf("mail beside the message = %q, %v; want heard before", got, err)
	}
	second := sandbox.Hearing{Launch: launch, Meet: meet, Wake: heardWake("m-5")}
	if got, err := hear(second); !errors.Is(err, sandbox.ErrHeardPending) {
		t.Errorf("a second message = %q, %v; want ErrHeardPending", got, err)
	}
	if got := mustGet(t, s, "t1").MeetWait.Heard.ID; got != "m-4" {
		t.Fatalf("the row holds message %s; want the first, m-4", got)
	}

	claimed, ok, err := s.ClaimWaitOver(ctx, "t1", launch, sandbox.Fence{})
	if err != nil || !ok || claimed.Answer != nil || claimed.MeetWait.Heard == nil {
		t.Fatalf("ClaimWaitOver = %+v, %v, %v; want the engine's claim, the message still on the row",
			claimed.MeetWait, ok, err)
	}
	if got, err := hear(second); !errors.Is(err, sandbox.ErrHeardPending) {
		t.Errorf("a second message as the first carries the run on = %q, %v; want ErrHeardPending", got, err)
	}
	if _, err := s.BeginLaunch(ctx, run("t1"), sandbox.Fence{}); err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	if next := mustGet(t, s, "t1"); next.MeetWait != nil || next.EngineAnswers() {
		t.Fatalf("the next job opened with %+v; want no wait", next.MeetWait)
	}
}

// A WAIT IN A MEET HEARS WHAT COMES BEFORE ITS JOB PARKS. Between the ask and
// the park the job still runs, then is collected, and a message in either is kept
// for the park, where filed as a note it would be an item of a job that ends
// unread; mail alone carries the job on too, once.
//
// Mutation: hear only an awaiting row, or none being collected, or let mail write
// twice, and this goes red.
func testAWaitInAMeetHearsWhatComesBeforeItsJobParks(t *testing.T, s sandbox.PendingStore) {
	for turn, collected := range map[string]bool{"t1": false, "t2": true} {
		hearsBeforeItsPark(t, s, turn, collected)
	}
}

// hearsBeforeItsPark is [testAWaitInAMeetHearsWhatComesBeforeItsJobParks] for one
// run, its job still running or being collected.
func hearsBeforeItsPark(t *testing.T, s sandbox.PendingStore, turn string, collected bool) {
	t.Helper()
	ctx := t.Context()
	mustLaunched(t, s, run(turn))
	meet := uuid.New()
	launch := askMeetWait(t, s, turn, meet)
	if got := mustGet(t, s, turn); got.Status != sandbox.StatusRunning || got.EndedToWait() {
		t.Fatalf("the asking job is %s (ended to wait %v); want still running until it is collected", got.Status,
			got.EndedToWait())
	}
	if collected {
		claimed, ok, err := s.ClaimForResume(ctx, turn, sandbox.CompletionTail(launch), sandbox.Fence{})
		if err != nil || !ok || !claimed.EndedToWait() {
			t.Fatalf("collecting %s's job = %v, %v (ended to wait %v)", turn, ok, err, claimed.EndedToWait())
		}
	}
	if got, err := s.HearInMeet(ctx, turn, sandbox.Hearing{Launch: launch, Meet: meet}); err != nil ||
		got != sandbox.HeardNow {
		t.Fatalf("mail for the asking job = %q, %v; want heard now", got, err)
	}
	if got, err := s.HearInMeet(ctx, turn, sandbox.Hearing{Launch: launch, Meet: meet}); err != nil ||
		got != sandbox.HeardBefore {
		t.Errorf("mail again = %q, %v; want heard before", got, err)
	}
	if err := s.MarkAwaiting(ctx, turn, sandbox.Clarification{AskedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("MarkAwaiting: %v", err)
	}
	if got := mustGet(t, s, turn).MeetWait; !got.Over() || !got.Mail || got.Heard != nil {
		t.Fatalf("the parked job holds %+v; want carried on by mail", got)
	}
}

// A MEET'S CLOSING WORD TAKES THE RUN IT CARRIES ON OUT OF THE MEET, and a run
// leaves a meet by itself once: the closing message heard drops that meet
// from the run's meets and keeps the rest, and a leave the run made already,
// or of a run with no row, writes nothing. A meet the run is out of no longer
// keeps its seat's router reading every few seconds.
//
// Mutation: drop the closing message's leave, or leave every meet, and this
// goes red.
func testAMeetsClosingWordTakesTheRunItCarriesOnOutOfTheMeet(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	meet, other := uuid.New(), uuid.New()
	r := run("t1")
	r.Meets = []uuid.UUID{meet, other}
	mustLaunched(t, s, r)
	launch := askMeetWait(t, s, "t1", meet)
	if err := s.MarkAwaiting(ctx, "t1", sandbox.Clarification{AskedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("MarkAwaiting: %v", err)
	}
	closing := sandbox.Hearing{Launch: launch, Meet: meet, Wake: heardWake("m-9"), Closing: true}
	if got, err := s.HearInMeet(ctx, "t1", closing); err != nil || got != sandbox.HeardNow {
		t.Fatalf("the closing word = %q, %v; want heard now", got, err)
	}
	if got := mustGet(t, s, "t1").Meets; len(got) != 1 || got[0] != other {
		t.Fatalf("after the closing word the run is in %v; want only the other meet", got)
	}

	if left, err := s.LeaveMeet(ctx, "t1", other); err != nil || !left {
		t.Fatalf("LeaveMeet = %v, %v; want the meet dropped", left, err)
	}
	if got := mustGet(t, s, "t1").Meets; got != nil {
		t.Fatalf("after its last leave the run is in %v; want none", got)
	}
	if left, err := s.LeaveMeet(ctx, "t1", other); err != nil || left {
		t.Errorf("a second leave = %v, %v; want nothing written", left, err)
	}
	if left, err := s.LeaveMeet(ctx, "no-such-run", other); err != nil || left {
		t.Errorf("a leave of a run with no row = %v, %v; want nothing written", left, err)
	}
}
