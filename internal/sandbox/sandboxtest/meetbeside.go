package sandboxtest

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A run that waits for a person and goes on in a meet beside its question
// ([sandbox.PendingRun.MeetBeside]): the cases [Run] drives for it.
//
// EVERY ONE IS A PROPERTY OF A WRITE OF THE ROW: what is heard in a meet is kept
// beside the question, never in its place; the job it opens holds the question as its
// person was given it, under one name and one set of instants; and whatever becomes of
// that job or of its claim, the run is left waiting for the same answer.

// besideCases are the cases, in the shape [Run] drives.
var besideCases = []struct {
	name string
	fn   func(*testing.T, sandbox.PendingStore)
}{
	{"OnlyAQuestionInWordsUnansweredIsGoneOnBeside", testOnlyAQuestionInWordsUnansweredIsGoneOnBeside},
	{"AMeetThatIsOverLeavesARunWaitingForItsPerson", testAMeetThatIsOverLeavesARunWaitingForItsPerson},
	{"AClosingWordGoesOnWithTheRunItIsFor", testAClosingWordGoesOnWithTheRunItIsFor},
	{"ARunWaitingForAPersonJoinsAMeetAsItHearsIt", testARunWaitingForAPersonJoinsAMeetAsItHearsIt},
	{"AMeetThatCannotCarryARunOnLeavesItWaitingForItsPerson", testAMeetThatCannotCarryARunOnLeavesItWaitingForItsPerson},
	{"AnAnswerIsTheQuestionsWhateverAMeetIsDoingWithItsRun", testAnAnswerIsTheQuestionsWhateverAMeetIsDoingWithItsRun},
	{"AStandingQuestionEndsWithItsRoundAndItsAnswer", testAStandingQuestionEndsWithItsRoundAndItsAnswer},
}

// besideTimedCases are those that hold the store to an instant.
var besideTimedCases = []timedCase{
	{"ARunWaitingForAPersonGoesOnInItsMeetItsQuestionStanding",
		testARunWaitingForAPersonGoesOnInItsMeetItsQuestionStanding},
}

// besideAnswerers is whom the cases' question is put to.
var besideAnswerers = sandbox.Audience{Handles: []string{"cto"}, Fallback: true}

// waitsInMeets parks turnID, in meets, on ask put to a person at [base], and answers its
// job.
func waitsInMeets(t *testing.T, s sandbox.PendingStore, turnID string, ask sandbox.Ask, meets ...uuid.UUID) string {
	t.Helper()
	r := run(turnID)
	r.Meets = meets
	launch := mustLaunched(t, s, r)
	Ask(t, s, turnID, ask)
	parkOn(t, s, turnID)
	return launch
}

// parkOn parks turnID's job on what it asked, as asked at [base].
func parkOn(t *testing.T, s sandbox.PendingStore, turnID string) {
	t.Helper()
	if err := s.MarkAwaiting(t.Context(), turnID,
		sandbox.Clarification{AskedAt: base, Answerers: besideAnswerers}); err != nil {
		t.Fatalf("MarkAwaiting: %v", err)
	}
}

// goesOnBeside carries turnID, parked in meet, on with message id, as its seat's watch
// does: heard, claimed out of waiting, taken, and the next job of the round running. It
// answers that job.
func goesOnBeside(t *testing.T, s sandbox.PendingStore, turnID string, meet uuid.UUID, id string) string {
	t.Helper()
	launch := JobOf(t, s, turnID)
	if got, err := s.HearInMeet(t.Context(), turnID,
		sandbox.Hearing{Launch: launch, Meet: meet, Wake: heardWake(id)}); err != nil || got != sandbox.HeardNow {
		t.Fatalf("HearInMeet = %q, %v; want heard now", got, err)
	}
	if _, ok, err := s.ClaimWaitOver(t.Context(), turnID, launch, sandbox.Fence{}); err != nil || !ok {
		t.Fatalf("ClaimWaitOver = %v, %v; want the run claimed out of waiting", ok, err)
	}
	if ok, err := s.TakeWaitOver(t.Context(), turnID, launch, sandbox.Fence{}); err != nil || !ok {
		t.Fatalf("TakeWaitOver = %v, %v; want it taken", ok, err)
	}
	next := run(turnID)
	next.Continues = true
	return mustLaunched(t, s, next)
}

// stillAsks fails unless turnID waits for its person on the question asked put, as it was
// put, out of every meet but meets and with nothing to carry it on.
func stillAsks(t *testing.T, s sandbox.PendingStore, turnID string, ask sandbox.Ask, meets ...uuid.UUID) {
	t.Helper()
	row := mustGet(t, s, turnID)
	if row.Status != sandbox.StatusAwaiting || !row.WaitsOnPerson() || row.EngineCarriesOn() ||
		!reflect.DeepEqual(questionOf(row), ask) || !row.AskedAt.Equal(base) ||
		!slices.Equal(row.AudienceHandles, besideAnswerers.Handles) || !slices.Equal(row.Meets, meets) {
		t.Errorf("run %s is %s in meets %v, carried on by %+v, asking %+v of %v at %v; want it waiting for its "+
			"person on the question it put at %v, in %v", turnID, row.Status, row.Meets, row.MeetBeside,
			questionOf(row), row.AudienceHandles, row.AskedAt, base, meets)
	}
}

// A RUN WAITING FOR A PERSON GOES ON IN ITS MEET, ITS QUESTION STANDING. What it hears is
// kept beside the question, so every reader of the wait still finds the person's; the
// first message carries it on, a second waiting for the job that opens; that job holds
// the question put, however often it is opened, under the name and at the instants the
// person was given it; and as the job ends the run waits again, from then, to be carried
// on again.
//
// Mutation: hear in the wait's own section; answer the question or name it by the new job
// at the relaunch; put it unput, or at the relaunch; lose it at a second opening; take the
// park's instant from the first wait; leave what was heard on the next job.
func testARunWaitingForAPersonGoesOnInItsMeetItsQuestionStanding(t *testing.T, b timed) {
	s, ctx, meet := b.store, t.Context(), uuid.New()
	first := waitsInMeets(t, s, "t1", branchAsk(), meet)
	put := mustGet(t, s, "t1").JobHold()
	hear := func(launch, id string) (sandbox.HeardOutcome, error) {
		h := sandbox.Hearing{Launch: launch, Meet: meet}
		if id != "" {
			h.Wake = heardWake(id)
		}
		return s.HearInMeet(ctx, "t1", h)
	}
	if got, err := hear(first, "m-4"); err != nil || got != sandbox.HeardNow {
		t.Fatalf("a message in the meet = %q, %v; want heard now", got, err)
	}
	row := mustGet(t, s, "t1")
	if w := row.MeetBeside; w == nil || w.Meet != meet || w.Job != first || w.Heard == nil || w.Heard.ID != "m-4" ||
		row.MeetWait != nil {
		t.Fatalf("the row holds %+v beside the question and %+v in its place; want message m-4 beside it", w,
			row.MeetWait)
	}
	if row.Status != sandbox.StatusAwaiting || !reflect.DeepEqual(questionOf(row), branchAsk()) ||
		!row.WaitsOnPerson() || row.EngineAnswers() || !row.EngineCarriesOn() || !row.QuestionWaits() {
		t.Fatalf("with a message heard the run is %s, on its person %v, put to nobody %v, carried on %v; want its "+
			"person's question untouched and the engine to carry it on", row.Status, row.WaitsOnPerson(),
			row.EngineAnswers(), row.EngineCarriesOn())
	}
	for what, id := range map[string]string{"the same message again": "m-4", "mail beside the message": ""} {
		if got, err := hear(first, id); err != nil || got != sandbox.HeardBefore {
			t.Errorf("%s = %q, %v; want heard before", what, got, err)
		}
	}
	if got, err := hear(first, "m-5"); !errors.Is(err, sandbox.ErrHeardPending) {
		t.Errorf("a second message = %q, %v; want ErrHeardPending", got, err)
	}
	claimed, ok, err := s.ClaimWaitOver(ctx, "t1", first, sandbox.Fence{})
	if err != nil || !ok || claimed.ClaimedFrom != sandbox.StatusAwaiting || claimed.Answer != nil ||
		!claimed.QuestionWaits() {
		t.Fatalf("ClaimWaitOver = %+v, %v, %v; want the engine's claim out of awaiting, no answer on it and its "+
			"question still offered", claimed.WaitOver, ok, err)
	}
	if got, err := hear(first, "m-5"); !errors.Is(err, sandbox.ErrHeardPending) {
		t.Errorf("a second message as the first carries the run on = %q, %v; want ErrHeardPending", got, err)
	}

	b.clock.Advance(time.Minute)
	next := run("t1")
	next.Continues = true
	mustBeginLaunch(t, s, next)
	second := mustLaunched(t, s, next)
	row = mustGet(t, s, "t1")
	h := row.JobHold()
	if !reflect.DeepEqual(questionOf(row), branchAsk()) || !row.AskedAt.Equal(base) || !row.AudienceFallback ||
		!slices.Equal(row.AudienceHandles, besideAnswerers.Handles) || row.MeetBeside != nil || row.WaitOver != nil {
		t.Fatalf("the job the message opened holds %+v, asked at %v of %v, beside %+v; want the question as it was "+
			"put and nothing heard", questionOf(row), row.AskedAt, row.AudienceHandles, row.MeetBeside)
	}
	if h.AskedIn != first || !h.Put || h.AskedAt != put.AskedAt || h.PutAt != put.AskedAt || h.Answered {
		t.Fatalf("its hold is %+v; want the question put, asked by %s at %v", h, first, put.AskedAt)
	}
	if row.QuestionJob() != first || !row.NamesQuestion(first) || !row.NamesQuestion(second) ||
		row.NamesQuestion("another-job") || row.NamesQuestion("") || !row.QuestionWaits() {
		t.Fatalf("the question is named by %s (its asker %v, the job now %v), offered %v; want its asker's name, "+
			"either taken, and offered still", row.QuestionJob(), row.NamesQuestion(first),
			row.NamesQuestion(second), row.QuestionWaits())
	}

	mustClaim(t, s, "t1")
	if !mustGet(t, s, "t1").QuestionWaits() {
		t.Error("the question is not offered while its run's job is collected")
	}
	ended := b.clock.Now()
	parkOn(t, s, "t1")
	stillAsks(t, s, "t1", branchAsk(), meet)
	if h = mustGet(t, s, "t1").JobHold(); !h.WaitsFrom.Equal(ended) || h.AskedIn != first {
		t.Errorf("the run waits again from %v, its question asked by %s; want from %v, by %s", h.WaitsFrom,
			h.AskedIn, ended, first)
	}
	if got, err := hear(second, "m-6"); err != nil || got != sandbox.HeardNow {
		t.Errorf("the next message = %q, %v; want heard now", got, err)
	}
}

// ONLY A QUESTION IN WORDS, UNANSWERED, IS GONE ON BESIDE. A run asking whether something
// of its own may go on could do nothing before the yes, and one waiting for another run
// goes on once that leaves; one whose job still works takes the message as a note; one that
// is not in the meet, was answered, goes on with its answer or is over hears nothing there.
// Several questions at once are words like one, and a job that asked and is being collected
// is as good as parked.
//
// Mutation: drop any one of those conditions from hearsBeside.
func testOnlyAQuestionInWordsUnansweredIsGoneOnBeside(t *testing.T, s sandbox.PendingStore) {
	ctx, meet := t.Context(), uuid.New()
	asks := func(turnID string, ask sandbox.Ask) {
		t.Helper()
		r := run(turnID)
		r.Meets = []uuid.UUID{meet}
		mustLaunched(t, s, r)
		Ask(t, s, turnID, ask)
	}
	waitsInMeets(t, s, "words", branchAsk(), meet)
	waitsInMeets(t, s, "questions", questionsAsk(), meet)
	asks("collected", branchAsk())
	mustClaim(t, s, "collected")
	asks("at-work", branchAsk())
	waitsInMeets(t, s, "step", promptAsk(promptStep), meet)
	waitsInMeets(t, s, "on-a-run", sandbox.Ask{Question: sandbox.RunWaitQuestion("its branch goes first"),
		Wait: &sandbox.RunWait{Turn: "run-2", Seat: "swe", Reason: "its branch goes first"}}, meet)
	waitsInMeets(t, s, "elsewhere", branchAsk(), uuid.New())
	for _, turnID := range []string{"answered", "resuming"} {
		if _, ok, err := s.RecordAnswer(ctx, turnID, waitsInMeets(t, s, turnID, branchAsk(), meet),
			answerOf("r1", "main"), sandbox.Fence{}); err != nil || !ok {
			t.Fatalf("RecordAnswer(%s) = %v, %v", turnID, ok, err)
		}
	}
	if _, ok, err := s.ClaimForResume(ctx, "resuming", sandbox.RecordedAnswerTail(JobOf(t, s, "resuming")),
		sandbox.Fence{}); err != nil || !ok {
		t.Fatalf("ClaimForResume = %v, %v", ok, err)
	}
	waitsInMeets(t, s, "over", branchAsk(), meet)
	if _, ok, err := s.DecideEnding(ctx, "over",
		sandbox.Decision{License: everyJob(sandbox.Fence{}, sandbox.Active)}); err != nil || !ok {
		t.Fatalf("DecideEnding = %v, %v", ok, err)
	}
	for turnID, want := range map[string]sandbox.HeardOutcome{
		"words": sandbox.HeardNow, "questions": sandbox.HeardNow, "collected": sandbox.HeardNow,
		"at-work": sandbox.HeardNotParked, "step": sandbox.HeardNotParked, "elsewhere": sandbox.HeardNotParked,
		"on-a-run": sandbox.HeardNotParked, "answered": sandbox.HeardNotParked, "resuming": sandbox.HeardNotParked,
		"over": sandbox.HeardNotParked,
	} {
		before := mustGet(t, s, turnID)
		got, err := s.HearInMeet(ctx, turnID, sandbox.Hearing{Launch: before.LaunchID, Meet: meet,
			Wake: heardWake("m-4")})
		if row := mustGet(t, s, turnID); err != nil || got != want || row.MeetBeside.Over() != (want == sandbox.HeardNow) {
			t.Errorf("%s: a message in the meet = %q, %v, the run holding %+v; want %q", turnID, got, err,
				row.MeetBeside, want)
		}
	}
	if got, err := s.HearInMeet(ctx, "words", sandbox.Hearing{Launch: "another-job", Meet: meet,
		Wake: heardWake("m-5")}); err != nil || got != sandbox.HeardNotParked {
		t.Errorf("a message for another job = %q, %v; want not parked", got, err)
	}
}

// A MEET THAT IS OVER LEAVES A RUN WAITING FOR ITS PERSON: out of the meet, with nothing
// to carry it on, what it had heard there and not gone on with let go too, since what the
// meet agreed is on the work. A run on its way with a message keeps the message.
//
// Mutation: carry the run on; keep the run in the meet, or what it heard, once the meet is
// over; take the message from a run claimed with it.
func testAMeetThatIsOverLeavesARunWaitingForItsPerson(t *testing.T, s sandbox.PendingStore) {
	ctx, meet, other := t.Context(), uuid.New(), uuid.New()
	for turnID, heard := range map[string]bool{"quiet": false, "heard": true, "claimed": true} {
		launch := waitsInMeets(t, s, turnID, branchAsk(), meet, other)
		if heard {
			if got, err := s.HearInMeet(ctx, turnID, sandbox.Hearing{Launch: launch, Meet: meet,
				Wake: heardWake("m-4")}); err != nil || got != sandbox.HeardNow {
				t.Fatalf("a message for %s = %q, %v; want heard now", turnID, got, err)
			}
		}
	}
	if _, ok, err := s.ClaimWaitOver(ctx, "claimed", JobOf(t, s, "claimed"), sandbox.Fence{}); err != nil || !ok {
		t.Fatalf("ClaimWaitOver = %v, %v", ok, err)
	}
	for _, turnID := range []string{"quiet", "heard", "claimed"} {
		if got, err := s.HearInMeet(ctx, turnID, sandbox.Hearing{Launch: JobOf(t, s, turnID), Meet: meet,
			Closing: true}); err != nil || got != sandbox.HeardNow {
			t.Fatalf("the meet over for %s = %q, %v; want heard now", turnID, got, err)
		}
	}
	stillAsks(t, s, "quiet", branchAsk(), other)
	stillAsks(t, s, "heard", branchAsk(), other)
	if row := mustGet(t, s, "claimed"); row.MeetBeside == nil || row.MeetBeside.Heard.ID != "m-4" ||
		!slices.Equal(row.Meets, []uuid.UUID{other}) {
		t.Errorf("the run on its way with message m-4 holds %+v in meets %v; want the message kept, out of the "+
			"meet that closed", row.MeetBeside, row.Meets)
	}
}

// A CLOSING WORD GOES ON WITH THE RUN IT IS FOR: handed to one that waits for a person, it
// carries it on beside its question and takes it out of the meet, as any run a closing word
// reaches; one on its way with another message hears it in the job that opens.
//
// Mutation: drop the word of a run beside its question; keep the run in the meet the word
// closes; write it over the message already heard.
func testAClosingWordGoesOnWithTheRunItIsFor(t *testing.T, s sandbox.PendingStore) {
	ctx, meet, other := t.Context(), uuid.New(), uuid.New()
	launch := waitsInMeets(t, s, "poster", branchAsk(), meet, other)
	word := sandbox.Hearing{Launch: launch, Meet: meet, Wake: heardWake("m-9"), Closing: true}
	if got, err := s.HearInMeet(ctx, "poster", word); err != nil || got != sandbox.HeardNow {
		t.Fatalf("the closing word = %q, %v; want heard now", got, err)
	}
	row := mustGet(t, s, "poster")
	if row.MeetBeside == nil || row.MeetBeside.Heard == nil || row.MeetBeside.Heard.ID != "m-9" ||
		!row.EngineCarriesOn() || !slices.Equal(row.Meets, []uuid.UUID{other}) ||
		row.Question != branchAsk().Question {
		t.Errorf("the run holds %+v in meets %v, asking %q; want carried on with the closing word, out of the meet, "+
			"its question standing", row.MeetBeside, row.Meets, row.Question)
	}

	word.Launch = waitsInMeets(t, s, "heard", branchAsk(), meet)
	if got, err := s.HearInMeet(ctx, "heard", sandbox.Hearing{Launch: word.Launch, Meet: meet,
		Wake: heardWake("m-8")}); err != nil || got != sandbox.HeardNow {
		t.Fatalf("a message = %q, %v; want heard now", got, err)
	}
	if got, err := s.HearInMeet(ctx, "heard", word); !errors.Is(err, sandbox.ErrHeardPending) {
		t.Errorf("the closing word behind message m-8 = %q, %v; want it pending", got, err)
	}
	if row := mustGet(t, s, "heard"); row.MeetBeside.Heard.ID != "m-8" || !slices.Equal(row.Meets, []uuid.UUID{meet}) {
		t.Errorf("the run holds %+v in meets %v; want message m-8 and the meet kept", row.MeetBeside, row.Meets)
	}
}

// A RUN WAITING FOR A PERSON JOINS A MEET AS IT HEARS IT, in one write: in the meet and on
// its way with the message, or, in as many meets as it may be, neither. No other run is
// joined to a meet by a message it does not hear.
//
// Mutation: hear a message of a meet the run is not in, or join a run past its bound of
// meets.
func testARunWaitingForAPersonJoinsAMeetAsItHearsIt(t *testing.T, s sandbox.PendingStore) {
	meet, other := uuid.New(), uuid.New()
	hears := func(turnID string, join bool) (sandbox.HeardOutcome, error) {
		return s.HearInMeet(t.Context(), turnID, sandbox.Hearing{Launch: JobOf(t, s, turnID), Meet: meet,
			Wake: heardWake("m-4"), Join: join})
	}
	waitsInMeets(t, s, "joins", branchAsk(), other)
	if got, err := hears("joins", false); err != nil || got != sandbox.HeardNotParked {
		t.Errorf("a message of a meet the run is not in = %q, %v; want not parked", got, err)
	}
	if got, err := hears("joins", true); err != nil || got != sandbox.HeardNow {
		t.Errorf("a message the run joins its meet with = %q, %v; want heard now", got, err)
	}
	if row := mustGet(t, s, "joins"); !row.EngineCarriesOn() || !slices.Equal(row.Meets, []uuid.UUID{other, meet}) {
		t.Errorf("the run holds %+v in meets %v; want it carried on, in both", row.MeetBeside, row.Meets)
	}

	full := make([]uuid.UUID, sandbox.MaxRunMeets)
	for i := range full {
		full[i] = uuid.New()
	}
	waitsInMeets(t, s, "full", branchAsk(), full...)
	if got, err := hears("full", true); !errors.Is(err, sandbox.ErrRunMeetsFull) {
		t.Errorf("a run in %d meets joining another = %q, %v; want it refused as full", len(full), got, err)
	}
	stillAsks(t, s, "full", branchAsk(), full...)

	mustLaunched(t, s, run("at-work"))
	if got, err := hears("at-work", true); err != nil || got != sandbox.HeardNotParked {
		t.Errorf("a message for a run at work = %q, %v; want not parked", got, err)
	}
	if row := mustGet(t, s, "at-work"); len(row.Meets) != 0 || row.MeetBeside != nil {
		t.Errorf("a run at work holds %+v in meets %v; want neither", row.MeetBeside, row.Meets)
	}
}

// A MEET THAT CANNOT CARRY A RUN ON LEAVES IT WAITING FOR ITS PERSON, whichever way it
// failed: its resume given up, its claim's node gone too often or once its turn took it,
// or the job it opened failed. The meet is left, its failures counted no more, and the
// question is the one the person has.
//
// Mutation: keep the meet or the count of failures at the release; revive nothing a turn
// took; keep the meets a failed job leaves.
func testAMeetThatCannotCarryARunOnLeavesItWaitingForItsPerson(t *testing.T, s sandbox.PendingStore) {
	ctx, meet, other := t.Context(), uuid.New(), uuid.New()
	claim := func(turnID string) string {
		t.Helper()
		launch := waitsInMeets(t, s, turnID, branchAsk(), meet, other)
		if got, err := s.HearInMeet(t.Context(), turnID, sandbox.Hearing{Launch: launch, Meet: meet,
			Wake: heardWake("m-4")}); err != nil || got != sandbox.HeardNow {
			t.Fatalf("HearInMeet = %q, %v", got, err)
		}
		if _, ok, err := s.ClaimWaitOver(t.Context(), turnID, launch, sandbox.Fence{}); err != nil || !ok {
			t.Fatalf("ClaimWaitOver = %v, %v", ok, err)
		}
		return launch
	}
	given := claim("given-up")
	if ok, err := s.ReleaseClaim(ctx, "given-up", sandbox.Release{Launch: given, To: sandbox.StatusAwaiting,
		ResumeFailedAt: base, Clock: "node-1", MeetLetGo: true}); err != nil || !ok {
		t.Fatalf("ReleaseClaim = %v, %v", ok, err)
	}
	stillAsks(t, s, "given-up", branchAsk(), other)
	if l := mustGet(t, s, "given-up").Launch; l.ResumeFailures != 0 || !l.ResumeFailingSince.IsZero() ||
		l.ResumeFailingOn != nil {
		t.Errorf("the run waits with %d failed resumes since %v; want none counted against its answer's",
			l.ResumeFailures, l.ResumeFailingSince)
	}

	lost := claim("lost")
	if ok, err := s.TakeWaitOver(ctx, "lost", lost, sandbox.Fence{}); err != nil || !ok {
		t.Fatalf("TakeWaitOver = %v, %v", ok, err)
	}
	if _, ok, err := s.ReviveWaitOver(ctx, "lost", sandbox.Revival{Launch: lost, Lost: true}); ok ||
		!errors.Is(err, sandbox.ErrWaitOverTaken) {
		t.Fatalf("a revival of a taken claim that lets nothing go = %v, %v; want ErrWaitOverTaken", ok, err)
	}
	next := sandbox.Fence{Owner: "next", Epoch: 2}
	revived, ok, err := s.ReviveWaitOver(ctx, "lost", sandbox.Revival{Launch: lost, Lost: true, Fence: next,
		MeetLetGo: true})
	if err != nil || !ok || revived.WaitOver != nil || revived.OwnerEpoch != next.Epoch {
		t.Fatalf("the revival that lets the meet go = claim %+v under epoch %d, %v, %v; want no claim left, the "+
			"row under epoch 2", revived.WaitOver, revived.OwnerEpoch, ok, err)
	}
	stillAsks(t, s, "lost", branchAsk(), other)

	waitsInMeets(t, s, "failed", branchAsk(), meet, other)
	goesOnBeside(t, s, "failed", meet, "m-4")
	mustClaim(t, s, "failed")
	if err := s.MarkAwaiting(ctx, "failed", sandbox.Clarification{AskedAt: base, Answerers: besideAnswerers,
		LeftMeets: []uuid.UUID{meet, other}}); err != nil {
		t.Fatalf("MarkAwaiting: %v", err)
	}
	stillAsks(t, s, "failed", branchAsk())
}

// AN ANSWER IS THE QUESTION'S, WHATEVER A MEET IS DOING WITH ITS RUN: given with a message
// waiting to carry the run on, it is what the run goes on with, the message told beside
// it; given while the job the message opened works, it is that job's, as one that asked
// while held; and while a claim holds the row nothing is written, the question offered
// still.
//
// Mutation: refuse an answer while something was heard; clear what was heard as the
// answer is recorded; park the row on an answer its job is to be given; record one on a
// claimed row.
func testAnAnswerIsTheQuestionsWhateverAMeetIsDoingWithItsRun(t *testing.T, s sandbox.PendingStore) {
	ctx, meet := t.Context(), uuid.New()
	answer := func(turnID, id string) (sandbox.PendingRun, bool) {
		t.Helper()
		row, ok, err := s.RecordAnswer(t.Context(), turnID, JobOf(t, s, turnID), answerOf(id, "main"),
			sandbox.Fence{})
		if err != nil {
			t.Fatalf("RecordAnswer on %s: %v", turnID, err)
		}
		return row, ok
	}
	launch := waitsInMeets(t, s, "first", branchAsk(), meet)
	if got, err := s.HearInMeet(ctx, "first", sandbox.Hearing{Launch: launch, Meet: meet,
		Wake: heardWake("m-4")}); err != nil || got != sandbox.HeardNow {
		t.Fatalf("HearInMeet = %q, %v", got, err)
	}
	row, ok := answer("first", "r1")
	if !ok || row.Status != sandbox.StatusAnswered || !row.MeetBeside.Over() {
		t.Fatalf("an answer beside a message heard = %v, the row %s holding %+v; want it answered, the message "+
			"kept for the job the answer opens", ok, row.Status, row.MeetBeside)
	}
	if _, claimed, err := s.ClaimWaitOver(ctx, "first", launch, sandbox.Fence{}); err != nil || claimed {
		t.Errorf("an answered run was carried on by the message = %v, %v; want its answer to", claimed, err)
	}

	waitsInMeets(t, s, "at-work", branchAsk(), meet)
	goesOnBeside(t, s, "at-work", meet, "m-4")
	row, ok = answer("at-work", "r1")
	if !ok || row.Status != sandbox.StatusRunning || !row.JobHold().Answered || !row.HeldAnswerUntaken() ||
		row.QuestionWaits() {
		t.Errorf("an answer while the meet's job works = %v, the row %s, its hold %+v; want it that job's, "+
			"which works on", ok, row.Status, row.JobHold())
	}

	launch = waitsInMeets(t, s, "claimed", branchAsk(), meet)
	if got, err := s.HearInMeet(ctx, "claimed", sandbox.Hearing{Launch: launch, Meet: meet}); err != nil ||
		got != sandbox.HeardNow {
		t.Fatalf("mail for the run = %q, %v; want heard now", got, err)
	}
	if _, claimed, err := s.ClaimWaitOver(ctx, "claimed", launch, sandbox.Fence{}); err != nil || !claimed {
		t.Fatalf("ClaimWaitOver = %v, %v", claimed, err)
	}
	if row, ok = answer("claimed", "r1"); ok || !mustGet(t, s, "claimed").QuestionWaits() {
		t.Errorf("an answer was recorded on a row a claim holds = %v (%s); want it refused, the question "+
			"offered still", ok, row.Status)
	}
}

// A STANDING QUESTION ENDS WITH ITS ROUND AND WITH ITS ANSWER: a new round of the turn, or
// a job an answer opened, asks nothing; and what a job asks once its agent was told the
// answer is that job's own, under its name.
//
// Mutation: carry the question into a new round, or past its answer; keep the first
// asker's name on the job's own question.
func testAStandingQuestionEndsWithItsRoundAndItsAnswer(t *testing.T, s sandbox.PendingStore) {
	ctx, meet := t.Context(), uuid.New()
	asksNothing := func(turnID string) {
		t.Helper()
		if row := mustGet(t, s, turnID); row.Question != "" || row.Decision != nil || row.JobHold().AskedIn != "" ||
			row.JobHold().Put || !row.AskedAt.IsZero() || row.QuestionWaits() {
			t.Errorf("run %s's next job opened asking %+v, held as %+v; want nothing asked", turnID, questionOf(row),
				row.JobHold())
		}
	}
	waitsInMeets(t, s, "round", branchAsk(), meet)
	goesOnBeside(t, s, "round", meet, "m-4")
	mustClaim(t, s, "round")
	mustBeginLaunch(t, s, run("round"))
	asksNothing("round")

	launch := waitsInMeets(t, s, "answered", branchAsk(), meet)
	if got, err := s.HearInMeet(ctx, "answered", sandbox.Hearing{Launch: launch, Meet: meet,
		Wake: heardWake("m-4")}); err != nil || got != sandbox.HeardNow {
		t.Fatalf("HearInMeet = %q, %v", got, err)
	}
	if _, ok, err := s.RecordAnswer(ctx, "answered", launch, answerOf("r1", "main"),
		sandbox.Fence{}); err != nil || !ok {
		t.Fatalf("RecordAnswer = %v, %v", ok, err)
	}
	if _, ok, err := s.ClaimForResume(ctx, "answered", sandbox.RecordedAnswerTail(launch),
		sandbox.Fence{}); err != nil || !ok {
		t.Fatalf("ClaimForResume = %v, %v", ok, err)
	}
	next := run("answered")
	next.Continues = true
	mustBeginLaunch(t, s, next)
	asksNothing("answered")
	if row := mustGet(t, s, "answered"); row.MeetBeside != nil {
		t.Errorf("the job the answer opened holds %+v; want what was heard told with the answer", row.MeetBeside)
	}

	waitsInMeets(t, s, "asks-again", branchAsk(), meet)
	second := goesOnBeside(t, s, "asks-again", meet, "m-4")
	if got, err := s.RecordAsk(ctx, "asks-again", second,
		Question("and which tag?", sandbox.AskToManager)); err != nil || got != sandbox.AskAlreadyAsked {
		t.Fatalf("a question beside the one standing = %q, %v; want it refused as already asked", got, err)
	}
	if _, ok, err := s.RecordAnswer(ctx, "asks-again", second, answerOf("r1", "main"),
		sandbox.Fence{}); err != nil || !ok {
		t.Fatalf("RecordAnswer = %v, %v", ok, err)
	}
	if _, ok, err := s.StepHold(ctx, "asks-again", second,
		func(h sandbox.RunHold, _ coord.StoreNow[coord.InRuns]) sandbox.RunHold {
			h.Said, h.AnswerSaid = 1, 1
			return h
		}); err != nil || !ok {
		t.Fatalf("StepHold = %v, %v", ok, err)
	}
	Ask(t, s, "asks-again", Question("and which tag?", sandbox.AskToManager))
	if row := mustGet(t, s, "asks-again"); row.QuestionJob() != second || row.JobHold().Put || row.NamesQuestion("") {
		t.Errorf("the job's own question is %s's, put %v; want %s's, still to be put", row.QuestionJob(),
			row.JobHold().Put, second)
	}
}
