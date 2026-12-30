package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/recordseal"
)

// inMeetRig is a coordinator's rig, and what it hands [CoordinatorOptions.MeetsLeft].
func inMeetRig(t *testing.T, with ...func(*CoordinatorOptions)) (*coordRig, *meetsSpy) {
	t.Helper()
	left := &meetsSpy{}
	rig := newCoordRigWith(t, func(o *CoordinatorOptions) {
		o.MeetsLeft = left.left
		for _, edit := range with {
			edit(o)
		}
	})
	left.pending = rig.pending
	return rig, left
}

// A RUN HEARS A MEET BESIDE THE WORDS A PERSON OWES IT, parked on them or ended and being
// collected to park, while nothing else is to carry it on: not one the engine answers, one
// whose next job waits for a yes, one answered, at work, or ending.
//
// Mutation: drop any one of the conditions of [PendingRun.HearsBesideQuestion].
func TestARunHearsAMeetBesideTheWordsAPersonOwesIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		edit func(*PendingRun)
		want bool
	}{
		"parked":                {func(*PendingRun) {}, true},
		"to start afresh":       {func(r *PendingRun) { r.Status = StatusReseed }, true},
		"being collected":       {func(r *PendingRun) { r.Status = StatusResumed }, true},
		"several questions":     {func(r *PendingRun) { r.HarnessPrompt = &HarnessPrompt{Kind: PromptQuestions} }, true},
		"asked nothing":         {func(r *PendingRun) { r.Question = "" }, false},
		"asks to make a call":   {func(r *PendingRun) { r.HeldCall = &HeldCall{Tool: "tr_close_issue"} }, false},
		"asks to take a step":   {func(r *PendingRun) { r.HarnessPrompt = &HarnessPrompt{Kind: PromptStep} }, false},
		"waits for another run": {func(r *PendingRun) { r.WaitsFor = &RunWait{Turn: "t2"} }, false},
		"waits in a meet":       {func(r *PendingRun) { r.MeetWait = &MeetWait{Meet: uuid.New()} }, false},
		"waits on its calls":    {func(r *PendingRun) { r.ParkedCalls = []CallWait{{Tool: "delegate", Ask: true}} }, false},
		"at work":               {func(r *PendingRun) { r.Status = StatusRunning }, false},
		"ending":                {func(r *PendingRun) { r.Ending = &RecordedEnding{} }, false},
		"answered": {func(r *PendingRun) {
			r.Status, r.Answer = StatusAnswered, &RecordedAnswer{From: StatusAwaiting}
		}, false},
		"going on with its answer": {func(r *PendingRun) {
			r.Status, r.Answer = StatusResumed, &RecordedAnswer{From: StatusAwaiting}
		}, false},
	} {
		run := PendingRun{TurnID: "t1", Status: StatusAwaiting, Question: "Which branch?"}
		tc.edit(&run)
		if got := run.HearsBesideQuestion(); got != tc.want {
			t.Errorf("%s: hears a meet beside its question = %v, want %v", name, got, tc.want)
		}
	}
}

// asksItsPerson parks the rig's run t1, which is in meet, on a question to a person.
func asksItsPerson(t *testing.T, rig *coordRig, meet uuid.UUID) PendingRun {
	t.Helper()
	rig.launchWith("t1", func(run *PendingRun) { run.Meets = []uuid.UUID{meet} })
	parksOnAQuestion(t, rig, "t1")
	return rig.get("t1")
}

// hears puts a message to t1 in meet on its row, as its delivery does, and is the
// delivery's id.
func hears(t *testing.T, rig *coordRig, meet uuid.UUID) string {
	t.Helper()
	id := uuid.NewString()
	got, err := rig.pending.HearInMeet(t.Context(), "t1", Hearing{Launch: rig.get("t1").LaunchID, Meet: meet,
		Wake: &SealedWake{ID: id, Sealed: []byte("sealed")}})
	if err != nil || got != HeardNow {
		t.Fatalf("HearInMeet = %q, %v; want the message on the row", got, err)
	}
	return id
}

// opensNextJob has the rig's next resumed turn open its next job, which runs.
func opensNextJob(t *testing.T, rig *coordRig) {
	t.Helper()
	rig.resumer.during = func(ctx context.Context, _ PendingRun) {
		rig.resumer.during = nil
		if _, err := rig.launchVia(ctx, rig.manager, relaunchReq()); err != nil {
			t.Errorf("the resumed turn's next job: %v", err)
			return
		}
		if parked, err := rig.pending.MarkSuspended(ctx, "t1", Suspension{
			Launch: heldJob(ctx, t, rig.pending, "t1"), State: json.RawMessage(`{"version":4,"iteration":1}`),
			Iteration: rigIteration, At: rig.now}); err != nil || !parked {
			t.Errorf("the resumed turn parked on its next job = %v, %v; want it parked", parked, err)
		}
	}
}

// goesOnInItsMeet carries t1 on with a message heard in meet, and is the row its next
// job runs on.
func goesOnInItsMeet(t *testing.T, rig *coordRig, meet uuid.UUID) PendingRun {
	t.Helper()
	before := rig.get("t1").LaunchID
	hears(t, rig, meet)
	opensNextJob(t, rig)
	if err := rig.coordinator.OnEvent(t.Context(), wakeOf(t, rig)); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	run := rig.get("t1")
	if run.Status != StatusRunning || run.LaunchID == before || !run.QuestionWaits() {
		t.Fatalf("the run is %q on job %q, its question waiting %v; want its next job running with the "+
			"question standing", run.Status, run.LaunchID, run.QuestionWaits())
	}
	return run
}

// jobEnds has t1's job end with result and be collected.
func jobEnds(t *testing.T, rig *coordRig, result Result) {
	t.Helper()
	rig.runner.Finish(result)
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
}

// waitsAsBefore holds t1 to waiting for its person on the question first put, asked of
// them once, and nothing said lost.
func waitsAsBefore(t *testing.T, rig *coordRig, first PendingRun) PendingRun {
	t.Helper()
	got := rig.get("t1")
	if !slices.Contains(Awaiting, got.Status) || got.Question != first.Question || !got.AskedAt.Equal(first.AskedAt) ||
		!slices.Equal(got.AudienceHandles, first.AudienceHandles) || !got.NamesQuestion(first.LaunchID) {
		t.Errorf("the run is %q asking %q since %v of %v as job %q; want it waiting for its person as it "+
			"was: %q since %v of %v as job %q", got.Status, got.Question, got.AskedAt, got.AudienceHandles,
			got.QuestionJob(), first.Question, first.AskedAt, first.AudienceHandles, first.LaunchID)
	}
	if asked, gone := len(rig.questions()), len(rig.withdrawals()); asked != 1 || gone != 0 {
		t.Errorf("the question was announced %d times and withdrawn %d, want it asked once and standing",
			asked, gone)
	}
	if lost := rig.failures(); len(lost) != 0 {
		t.Errorf("announced %+v for a run that waits for its person", lost)
	}
	return got
}

// answersFirstQuestion gives a person's answer naming the job t1 was first shown to
// them as asking.
func answersFirstQuestion(t *testing.T, rig *coordRig, first PendingRun) (AnswerDisposition, error) {
	t.Helper()
	given, ev := givenAgainst(t, rig, "t1")
	given.LaunchID = first.LaunchID
	return rig.coordinator.AnswerByTurn(t.Context(), given, ev)
}

// A RUN WAITING FOR A PERSON GOES ON IN ITS MEET, AND THEN WAITS FOR THEM AGAIN. What it
// heard there carries it on once, in its own session, told that its question still
// stands and given no answer to it; the delivery is spent as the turn takes it. Its next
// job, announced as beside that question, ends in the same wait: the person was asked once,
// is told nothing more, and the run is still in the meet. Their answer, to the question as
// they were first shown it, carries it on once, and its record names the job that asked.
//
// Mutations: close the question as the job opens, or announce the job without it; announce
// the question again at the second park; leave the meet at an end that worked; take an
// answer only under the job at work, or record it as asked by that one.
func TestARunWaitingForAPersonGoesOnInItsMeetAndThenWaitsAgain(t *testing.T) {
	t.Parallel()
	rig, left := inMeetRig(t)
	meet := uuid.New()
	first := asksItsPerson(t, rig, meet)
	goesOnInItsMeet(t, rig, meet)
	calls := rig.resumer.calls()
	if len(calls) != 1 {
		t.Fatalf("resumed %d times, want once", len(calls))
	}
	asked := askedOf(calls[0])
	if asked.Meet == nil || asked.Meet.Meet != meet || asked.Meet.Heard == nil || asked.Stands != "t1" ||
		asked.Question != first.Question || asked.Answer != "" || asked.By != "" ||
		asked.SessionID != first.SessionRan() || !asked.BoxKept {
		t.Fatalf("resumed with %+v (meet %+v); want what was heard in meet %s, its question said to stand, "+
			"no answer, in its own session", asked, asked.Meet, meet)
	}
	if spent := rig.spentDeliveries(); len(spent) != 1 || spent[0].id != asked.Meet.Heard.ID {
		t.Errorf("recorded worked: %+v; want the message heard, once", spent)
	}
	var besides []string
	rig.queue.mu.Lock()
	for _, p := range rig.queue.published {
		if launched, ok := p.event.Data.(*types.ExecutorLaunched); ok && p.topic == topics.Event(launched.EventType()) {
			besides = append(besides, launched.AskedIn)
		}
	}
	rig.queue.mu.Unlock()
	if !slices.Equal(besides, []string{first.LaunchID}) {
		t.Errorf("announced launches beside the questions of jobs %q; want its next job's alone, of job %q", besides,
			first.LaunchID)
	}

	jobEnds(t, rig, Result{Success: true, Text: "told them"})
	if again := waitsAsBefore(t, rig, first); !slices.Contains(again.Meets, meet) || len(left.seen()) != 0 {
		t.Errorf("the run is in meets %v and left %+v; want it in the meet still", again.Meets, left.seen())
	}
	if got := len(rig.resumer.calls()); got != 1 {
		t.Fatalf("resumed %d times, want no resume as it went back to waiting", got)
	}

	if d, err := answersFirstQuestion(t, rig, first); err != nil || d != AnswerConsumed {
		t.Fatalf("the person's answer = %q, %v; want it taken", d, err)
	}
	rig.fireRetries()
	calls = rig.resumer.calls()
	if len(calls) != 2 || askedOf(calls[1]).Answer != "use the release branch" || askedOf(calls[1]).Stands != "" {
		t.Fatalf("resumed %+v; want it carried on once more, with the answer", calls)
	}
	records := rig.answeredRecords()
	if len(records) != 1 || records[0].Outcome != types.AnswerResumed || records[0].LaunchID != first.LaunchID ||
		records[0].Question != first.Question {
		t.Errorf("the answer is recorded as %+v; want it once, to the question job %q asked", records, first.LaunchID)
	}
}

// A JOB A MEET CARRIED ON THAT FAILS LEAVES THE MEET, AND THE RUN WAITS FOR ITS PERSON
// AGAIN: failed, lost with its host, or lost and unread. What the person was asked is no
// meet's to lose, so neither the run ends nor its round goes on without them; the rest of
// the meet is told once the run waits, so nobody waits there for it. The job's own record
// says how it ended, never that it stopped to ask.
//
// Mutations: carry a lost job's round on; keep a failed job's run in the meet; tell the
// meet before the run waits; record the job as one that stopped to ask.
func TestAJobAMeetCarriedOnThatFailsWaitsForItsPersonAgain(t *testing.T) {
	t.Parallel()
	lose := func(t *testing.T, rig *coordRig) {
		t.Helper()
		rig.runner.Lose(Result{Text: "half way through"})
		if fired := rig.tick(); fired != 1 {
			t.Fatalf("announced %d completions for the lost job, want 1", fired)
		}
		payload, ev := rig.completion("t1")
		if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
			t.Fatalf("OnCompleted: %v", err)
		}
	}
	for name, tc := range map[string]struct {
		end    func(*testing.T, *coordRig)
		failed bool
	}{
		"failed": {end: func(t *testing.T, rig *coordRig) {
			t.Helper()
			jobEnds(t, rig, Result{Error: "the model refused the request"})
		}, failed: true},
		"lost with its host": {end: lose},
		"lost, its box gone": {end: func(t *testing.T, rig *coordRig) {
			t.Helper()
			rig.runner.CollectErr = errBoxGoneMidRead
			lose(t, rig)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, left := inMeetRig(t)
			meet := uuid.New()
			first := asksItsPerson(t, rig, meet)
			went := goesOnInItsMeet(t, rig, meet)
			tc.end(t, rig)
			if again := waitsAsBefore(t, rig, first); len(again.Meets) != 0 {
				t.Errorf("the run is in meets %v still; want it out of the one it failed in", again.Meets)
			}
			if calls := left.seen(); len(calls) != 1 || !slices.Contains(Awaiting, calls[0].status) ||
				!slices.Equal(calls[0].meets, []uuid.UUID{meet}) {
				t.Errorf("handed over as left: %+v; want meet %s once, the run waiting by then", calls, meet)
			}
			if got := len(rig.resumer.calls()); got != 1 {
				t.Errorf("resumed %d times, want no round carried on without its person", got)
			}
			var said bool
			for _, record := range rig.collected() {
				if record.LaunchID != went.LaunchID {
					continue
				}
				said = true
				if record.Failed != tc.failed || strings.Contains(record.Notes, "stopped to ask") {
					t.Errorf("its record says failed %v, %q; want failed %v and no question of its own",
						record.Failed, record.Notes, tc.failed)
				}
			}
			if !said {
				t.Error("the job has no record of its own")
			}
			if d, err := answersFirstQuestion(t, rig, first); err != nil || d != AnswerConsumed {
				t.Errorf("the person's answer = %q, %v; want it taken", d, err)
			}
		})
	}
}

// A PERSON'S ANSWER REACHES ITS RUN WHATEVER A MEET IS DOING WITH IT. With a message
// waiting to carry the run on, the resume is given both and the message is spent; between
// two jobs, claimed to go on or being collected, the row takes no answer and the delivery
// is handed back for the run's next state; while the job works, the answer is recorded, said
// to its agent once its box rests, which nothing else held open, and resumes the run where
// the job ends before it was told.
//
// Mutations: tell the resume the answer alone, or leave the message unspent; spend an
// answer given between two jobs as one to no question; end a box at rest with the answer
// unsaid.
func TestAnAnswerReachesItsRunWhateverAMeetIsDoingWithIt(t *testing.T) {
	t.Parallel()
	taken := func(t *testing.T, rig *coordRig, first PendingRun) {
		t.Helper()
		if d, err := answersFirstQuestion(t, rig, first); err != nil || d != AnswerConsumed {
			t.Fatalf("the person's answer = %q, %v; want it taken", d, err)
		}
	}
	handedBack := func(t *testing.T, rig *coordRig, first PendingRun) {
		t.Helper()
		if d, err := answersFirstQuestion(t, rig, first); d != AnswerDeferred || !errors.Is(err, ErrRunBetweenJobs) {
			t.Fatalf("an answer between two jobs = %q, %v; want it handed back until the next is open", d, err)
		}
		if got := rig.answeredRecords(); len(got) != 0 {
			t.Fatalf("an answer handed back is recorded: %+v", got)
		}
	}
	answered := func(t *testing.T, rig *coordRig, resumes int) AskedRun {
		t.Helper()
		rig.fireRetries()
		calls := rig.resumer.calls()
		if len(calls) != resumes {
			t.Fatalf("resumed %d times, want %d", len(calls), resumes)
		}
		last := askedOf(calls[len(calls)-1])
		if last.Answer != "use the release branch" || last.Stands != "" {
			t.Fatalf("resumed with %+v; want the answer, the question over", last)
		}
		return last
	}
	t.Run("a message waiting to carry it on", func(t *testing.T) {
		t.Parallel()
		rig, _ := inMeetRig(t)
		meet := uuid.New()
		first := asksItsPerson(t, rig, meet)
		heard := hears(t, rig, meet)
		taken(t, rig, first)
		if got := answered(t, rig, 1); got.Meet == nil || got.Meet.Heard == nil || got.Meet.Heard.ID != heard {
			t.Errorf("resumed with the answer and meet %+v; want the message %s beside it", got.Meet, heard)
		}
		if spent := rig.spentDeliveries(); !slices.ContainsFunc(spent, func(s spentAt) bool { return s.id == heard }) {
			t.Errorf("recorded worked: %+v; want the message among them", spent)
		}
	})
	t.Run("claimed to go on with one", func(t *testing.T) {
		t.Parallel()
		rig, _ := inMeetRig(t)
		meet := uuid.New()
		first := asksItsPerson(t, rig, meet)
		hears(t, rig, meet)
		rig.resumer.during = func(ctx context.Context, _ PendingRun) {
			rig.resumer.during = nil
			handedBack(t, rig, first)
			if _, err := rig.launchVia(ctx, rig.manager, relaunchReq()); err != nil {
				t.Errorf("the next job: %v", err)
			}
			rig.suspendIn(ctx, "t1")
		}
		if err := rig.coordinator.OnEvent(t.Context(), wakeOf(t, rig)); err != nil {
			t.Fatalf("OnEvent: %v", err)
		}
		taken(t, rig, first)
		if got := rig.get("t1"); got.Status != StatusRunning || !got.JobHold().Answered {
			t.Errorf("the run is %q, answered %v; want the answer kept for its job at work", got.Status,
				got.JobHold().Answered)
		}
	})
	t.Run("its job at work", func(t *testing.T) {
		t.Parallel()
		rig, _ := inMeetRig(t)
		meet := uuid.New()
		first := asksItsPerson(t, rig, meet)
		goesOnInItsMeet(t, rig, meet)
		taken(t, rig, first)
		jobEnds(t, rig, Result{Success: true, Text: "told them"})
		answered(t, rig, 2)
	})
	t.Run("its box at rest", func(t *testing.T) {
		t.Parallel()
		rig, _ := inMeetRig(t)
		meet := uuid.New()
		first := asksItsPerson(t, rig, meet)
		goesOnInItsMeet(t, rig, meet)
		taken(t, rig, first)
		said := rig.stepped(atRest(0))
		if said.Do != HoldSay || said.Why != WhyAnswered {
			t.Fatalf("at rest its box was told %+v; want the answer said to its agent", said)
		}
		rig.stepped(atRest(said.Said))
		if got := rig.get("t1"); got.Question != "" || !got.Answer.Taken() || got.QuestionWaits() {
			t.Errorf("the answer said left question %q, answer %+v; want the question closed", got.Question, got.Answer)
		}
	})
	t.Run("its job being collected", func(t *testing.T) {
		t.Parallel()
		rig, _ := inMeetRig(t)
		meet := uuid.New()
		first := asksItsPerson(t, rig, meet)
		went := goesOnInItsMeet(t, rig, meet)
		if _, won, err := rig.pending.ClaimForResume(t.Context(), "t1",
			Tail{Launch: went.LaunchID, From: []string{StatusRunning}}, rigLease); err != nil || !won {
			t.Fatalf("the collection's claim = %v, %v", won, err)
		}
		handedBack(t, rig, first)
	})
}

// A MEET THAT CANNOT CARRY A RUN ON IS GIVEN UP, NEVER THE RUN. Its resume failing on its
// own for the time a run's is given up after, the run leaves the meet and waits for its
// person, whose answer still carries it on; a failure before that leaves the message on
// the row for the next attempt.
//
// Mutations: give the run up as a completion's failing resume is; leave the meet at the
// first failure.
func TestAMeetThatCannotCarryARunOnIsGivenUpNotTheRun(t *testing.T) {
	t.Parallel()
	rig, left := inMeetRig(t)
	meet := uuid.New()
	first := asksItsPerson(t, rig, meet)
	hears(t, rig, meet)
	broken := errors.New("the harness did not start")
	rig.resumer.failWith(broken)
	for i := range MinResumeFailures - 1 {
		if err := rig.coordinator.OnEvent(t.Context(), wakeOf(t, rig)); !errors.Is(err, broken) {
			t.Fatalf("failure %d = %v, want its wake handed back", i+1, err)
		}
		if got := rig.get("t1"); !got.EngineCarriesOn() || got.Launch.ResumeFailures != i+1 || len(left.seen()) != 0 {
			t.Fatalf("after failure %d the run carries on %v with %d counted, left %+v; want it in the meet, "+
				"the failure counted", i+1, got.EngineCarriesOn(), got.Launch.ResumeFailures, left.seen())
		}
		rig.now = rig.now.Add(ResumeGiveUp)
	}
	if err := rig.coordinator.OnEvent(t.Context(), wakeOf(t, rig)); err != nil {
		t.Fatalf("the failure past the give-up window = %v, want the wake spent", err)
	}
	if again := waitsAsBefore(t, rig, first); again.EngineCarriesOn() || len(again.Meets) != 0 ||
		again.Launch.ResumeFailures != 0 {
		t.Errorf("the run carries on %v in meets %v with %d failures counted; want it out of the meet, "+
			"waiting for its person alone", again.EngineCarriesOn(), again.Meets, again.Launch.ResumeFailures)
	}
	if calls := left.seen(); len(calls) != 1 || !slices.Equal(calls[0].meets, []uuid.UUID{meet}) {
		t.Errorf("handed over as left: %+v; want meet %s once", calls, meet)
	}
	rig.resumer.failWith(nil)
	if d, err := answersFirstQuestion(t, rig, first); err != nil || d != AnswerConsumed {
		t.Fatalf("the person's answer = %q, %v; want it taken", d, err)
	}
	rig.fireRetries()
	if calls := rig.resumer.calls(); len(calls) != 1 || askedOf(calls[0]).Meet != nil {
		t.Errorf("resumed %+v; want the run carried on once, with the answer alone", calls)
	}
}

// A HOLDER KILLED AS IT CARRIES A RUN ON IN A MEET LEAVES IT WAITING FOR ITS PERSON.
// Before its turn took the claim, the next holder has the message still and carries the run
// on once; after, no job was opened or the row would name it, so the run leaves the meet and
// waits, where one with no question standing is reaped as abandoned.
//
// Mutation: reap a taken claim whose question stands; keep its message and carry the run
// on a second time.
func TestAHolderKilledCarryingARunOnInAMeetLeavesItWaiting(t *testing.T) {
	t.Parallel()
	for name, took := range map[string]bool{"before its turn took it": false, "after its turn took it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, _ := inMeetRig(t)
			meet := uuid.New()
			first := asksItsPerson(t, rig, meet)
			hears(t, rig, meet)
			claimedThenStopped(t, rig, took)
			left := &meetsSpy{pending: rig.pending}
			next := reaper(t.Context(), t, rig, rig.pending, 2, func(next *coordRig) {
				next.coordinator.meetsLeft = left.left
			})
			again := waitsAsBefore(t, rig, first)
			if again.OwnerEpoch != 2 || again.EngineCarriesOn() == took {
				t.Fatalf("the run is under epoch %d, to be carried on %v; want epoch 2 and %v", again.OwnerEpoch,
					again.EngineCarriesOn(), !took)
			}
			if out := len(left.seen()) == 1; out != took || slices.Contains(again.Meets, meet) == took {
				t.Errorf("out of the meet %v, the row in %v; want it to have left: %v", out, again.Meets, took)
			}
			if took {
				return
			}
			if err := next.coordinator.OnEvent(t.Context(), wakeOf(t, rig)); err != nil {
				t.Fatalf("OnEvent: %v", err)
			}
			if calls := next.resumer.calls(); len(calls) != 1 || askedOf(calls[0]).Meet == nil {
				t.Errorf("the next holder resumed %+v; want the run carried on once with what it heard", calls)
			}
		})
	}
}

// A QUESTION WITHDRAWN BY THE JOB A MEET CARRIED ON IS THE ONE FIRST ASKED: the turn's cap
// ends the job and the question with it, which the person is told once, under the name they
// were asked it by.
//
// Mutation: key the withdrawal by the job at work, and the question they hold is never
// called off.
func TestAQuestionWithdrawnInAMeetsJobIsTheOneFirstAsked(t *testing.T) {
	t.Parallel()
	rig, _ := inMeetRig(t)
	meet := uuid.New()
	first := asksItsPerson(t, rig, meet)
	went := goesOnInItsMeet(t, rig, meet)
	if ok, err := rig.pending.MarkEndedAtTurnCap(t.Context(), "t1", went.LaunchID); err != nil || !ok {
		t.Fatalf("MarkEndedAtTurnCap = %v, %v", ok, err)
	}
	jobEnds(t, rig, Result{Text: "half way through"})
	rig.fireRetries()
	put := heldPutEventID("t1", first.LaunchID, first.JobHold().AskedAt)
	gone := rig.withdrawals()
	if len(gone) != 1 || gone[0].ID != uuid.NewSHA1(withdrawnNamespace, put[:]) {
		t.Fatalf("announced %d withdrawals (%v); want the question withdrawn once, as job %q asked it", len(gone),
			gone, first.LaunchID)
	}
	if said := gone[0].Data.(*types.ExecutorAnswered); said.LaunchID != first.LaunchID || said.Question != first.Question {
		t.Errorf("withdrew %q of job %q; want %q of job %q", said.Question, said.LaunchID, first.Question,
			first.LaunchID)
	}
	if calls := rig.resumer.calls(); len(calls) != 2 {
		t.Errorf("resumed %d times; want the turn back once more, its question over", len(calls))
	}
}

// AN ANSWER LET GO OF LEAVES THE RUN'S MEET TO CARRY IT ON. A run whose resume with the
// answer never held, or whose answer's words do not open, goes back to waiting; what it
// heard in its meet meanwhile is on its row still, so its watch is told, which nothing else
// would. One that heard nothing is not.
//
// Mutations, each red: drop the watch's re-arm from either way of letting go, and the
// message waits for the person's next answer.
func TestAnAnswerLetGoOfLeavesTheRunsMeetToCarryItOn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ heard, unopened bool }{
		"a message waiting":              {heard: true},
		"nothing heard":                  {},
		"a message, the answer unopened": {heard: true, unopened: true},
	} {
		heard := tc.heard
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var (
				mu   sync.Mutex
				told []PendingRun
			)
			rig, _ := inMeetRig(t, func(o *CoordinatorOptions) {
				o.Parked = func(_ context.Context, run PendingRun) {
					mu.Lock()
					defer mu.Unlock()
					told = append(told, run)
				}
			})
			meet := uuid.New()
			first := asksItsPerson(t, rig, meet)
			if heard {
				hears(t, rig, meet)
			}
			mu.Lock()
			told = nil // the park told it, before anything was heard
			mu.Unlock()
			rig.resumer.failWith(errors.New("this build cannot read the suspended conversation"))
			if d, err := answersFirstQuestion(t, rig, first); err != nil || d != AnswerConsumed {
				t.Fatalf("the person's answer = %q, %v; want it recorded", d, err)
			}
			if tc.unopened {
				elsewhere, err := NewAnswerSeal(recordseal.OneKey(rigAnswerKey, "another fleet's key material"))
				if err != nil {
					t.Fatal(err)
				}
				rig.coordinator.answers = elsewhere
				rig.resumer.failWith(nil)
			}
			for range MaxAnswerAttempts {
				rig.fireRetries()
			}
			got := rig.get("t1")
			if got.Status != StatusAwaiting || got.Answer != nil || got.EngineCarriesOn() != heard {
				t.Fatalf("the run is %q, answer %+v, to be carried on %v; want it waiting again, the answer let go of",
					got.Status, got.Answer, got.EngineCarriesOn())
			}
			mu.Lock()
			defer mu.Unlock()
			if again := slices.ContainsFunc(told, func(run PendingRun) bool { return run.EngineCarriesOn() }); again != heard {
				t.Errorf("the watch was told %+v; want it told to carry the run on: %v", told, heard)
			}
		})
	}
}

// AN OLDER PEER READS A RUN TO BE CARRIED ON IN A MEET AS WAITING FOR ITS PERSON: what came
// there is a section of its own beside the question, so a holder on the build before it, in a
// rolling upgrade, leaves the run to its person, and a holder on this build carries it on.
//
// Mutation: write the message where a job's own wait in a meet is, and the older peer reads
// the person's question as one put to nobody.
func TestAnOlderPeerReadsARunToBeCarriedOnInAMeetAsWaitingForItsPerson(t *testing.T) {
	t.Parallel()
	rig, _ := inMeetRig(t)
	meet := uuid.New()
	asksItsPerson(t, rig, meet)
	hears(t, rig, meet)
	row := rig.get("t1")
	if row.MeetWait != nil || row.WaitsFor != nil || row.EngineAnswers() || !row.WaitsOnPerson() {
		t.Fatalf("the row reads as waiting for the engine: %+v, %+v; want its person's question beside the "+
			"message", row.MeetWait, row.WaitsFor)
	}
	older := olderReads(t, row)
	if older.waitsNow() || !older.parks() || older.putTo() != "people" {
		t.Errorf("the older peer watches it %v, parks it %v, put to %s; want it left to its person",
			older.waitsNow(), older.parks(), older.putTo())
	}
}

// A PARK'S WAIT AFTER A MEET'S JOB IS COUNTED FROM THAT JOB'S END, the store's own word for
// it: the job worked while the question stood, so its time is the turn's.
//
// Mutation: leave the instant off the park's write, and the whole stretch since the question
// reads as the person's.
func TestAParkAfterAMeetsJobWaitsFromThatJobsEnd(t *testing.T) {
	t.Parallel()
	rig, _ := inMeetRig(t)
	meet := uuid.New()
	first := asksItsPerson(t, rig, meet)
	rig.now = rig.now.Add(time.Hour)
	goesOnInItsMeet(t, rig, meet)
	rig.now = rig.now.Add(20 * time.Minute)
	jobEnds(t, rig, Result{Success: true, Text: "told them"})
	ended := rig.now
	again := waitsAsBefore(t, rig, first)
	rig.now = rig.now.Add(time.Hour)
	park, ok := again.CountedPark(rig.now)
	if !ok || !park.PersonFrom.Equal(ended) || !park.PersonTo.Equal(rig.now) {
		t.Errorf("the park waits on its person from %v to %v (%v); want from the job's end, %v, to %v",
			park.PersonFrom, park.PersonTo, ok, ended, rig.now)
	}
}

// A JOB A MEET CARRIED ON BESIDE A QUESTION FAILS AS ANY OTHER JOB DOES. Out of its model's
// context, refused by its provider or by its harness, or never started, it says as much of
// its session, which the next launch is not to run into again; a job that asked the question
// itself stopped for that, and failed at nothing.
//
// Mutation: read the question that stands as the job's own in any of the four, and its case
// goes red.
func TestAJobAMeetCarriedOnFailsAsAnyOtherDoes(t *testing.T) {
	t.Parallel()
	asked := PendingRun{LaunchID: "job-2", Question: "which branch?", Hold: &RunHold{Launch: "job-2", Put: true}}
	beside := asked
	beside.Hold = &RunHold{Launch: "job-2", AskedIn: "job-1", Put: true}
	for name, tc := range map[string]struct {
		failed func(PendingRun, Result) bool
		result Result
	}{
		"out of its model's context": {ranOutOfContext, Result{ContextExhausted: true}},
		"refused by its provider":    {requestRefused, Result{RequestRefused: true}},
		"refused by its harness":     {resumeRefused, Result{ResumeRefused: true, Continued: true}},
		"never started":              {didNotStart, neverStarted(true)},
	} {
		if !tc.failed(beside, tc.result) {
			t.Errorf("a job %s beside a question another asked reads as one that did not fail", name)
		}
		if tc.failed(asked, tc.result) {
			t.Errorf("a job %s reads as failed, though it stopped to ask", name)
		}
	}
}
