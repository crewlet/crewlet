package sandboxtest

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A PERSON'S QUESTION ASKED WHILE THE RUN IS HELD IS PUT ONCE, by whichever
// engine hears the box (ADR-0213): every claim of a question still to put is
// the claimer's, its first claim's instant kept, so one that stopped between
// its claim and its put is finished by the next; one mark records it put with
// its audience; then every claim finds it put. Nothing is put for a job that
// asked nothing or another job's question, nor marked unclaimed; and a
// question put is never a reason to end the job, which runs on for its answer.
//
// Mutations: let one of two racing claims find nothing; restamp the claim;
// mark unclaimed or twice; park the row on its put; end the job for a put
// question; claim another job's question.
func testAHeldQuestionIsPutOnceByWhicheverEngineHearsItsBox(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	launch := mustLaunched(t, s, run("t1"))
	claim := func(job string) sandbox.HeldPut {
		t.Helper()
		got, err := s.ClaimPut(ctx, "t1", job)
		if err != nil {
			t.Fatalf("ClaimPut: %v", err)
		}
		return got
	}
	if got := claim(launch); got != sandbox.HeldPutNone {
		t.Fatalf("a job that asked nothing had %q to put", got)
	}
	if got, err := s.RecordAsk(ctx, "t1", launch, branchAsk()); err != nil || got != sandbox.AskRecorded {
		t.Fatalf("RecordAsk = %q, %v", got, err)
	}
	asked := time.Now().UTC()
	answerers := sandbox.Audience{Handles: []string{"cto"}, Fallback: true}
	if ok, err := s.MarkPut(ctx, "t1", launch, answerers, asked); err != nil || ok {
		t.Fatalf("a question nobody claimed was marked put = %v, %v", ok, err)
	}
	if got := claim("job-other"); got != sandbox.HeldPutNone {
		t.Errorf("another job's question was claimed: %q", got)
	}
	var wg sync.WaitGroup
	found := make([]sandbox.HeldPut, 2)
	for i := range found {
		wg.Go(func() { found[i] = claim(launch) })
	}
	wg.Wait()
	first := mustGet(t, s, "t1").JobHold().PutAt
	if found[0] != sandbox.HeldPutClaimed || found[1] != sandbox.HeldPutClaimed || first.IsZero() {
		t.Fatalf("two engines claiming found %v, the claim stamped at %v; want both the put theirs", found, first)
	}
	// A MINUTE ON, a claim that stamped it again is told apart from the first.
	heldAgo(t, s, "t1", launch, time.Minute)
	first = mustGet(t, s, "t1").JobHold().PutAt
	if got := claim(launch); got != sandbox.HeldPutClaimed || mustGet(t, s, "t1").JobHold().PutAt != first {
		t.Errorf("a claim after one never put found %q, stamped %v; want it the claimer's, stamped %v",
			got, mustGet(t, s, "t1").JobHold().PutAt, first)
	}
	if ok, err := s.MarkPut(ctx, "t1", launch, answerers, asked); err != nil || !ok {
		t.Fatalf("MarkPut = %v, %v", ok, err)
	}
	row := mustGet(t, s, "t1")
	if !row.JobHold().Put || !row.AskedAt.Equal(asked) || !slices.Equal(row.AudienceHandles, answerers.Handles) ||
		!row.AudienceFallback || row.Status == sandbox.StatusAwaiting || !row.AwaitsHeldAnswer(launch) {
		t.Fatalf("the put left the row %q, put %v, asked at %v, to %v (fallback %v); want it running with "+
			"its question put to its audience", row.Status, row.JobHold().Put, row.AskedAt, row.AudienceHandles,
			row.AudienceFallback)
	}
	if ok, err := s.MarkPut(ctx, "t1", launch, answerers, asked); err != nil || ok {
		t.Errorf("a question put was marked again = %v, %v", ok, err)
	}
	if got := claim(launch); got != sandbox.HeldPutDone {
		t.Errorf("a claim after the put found %q, want it put", got)
	}
	if ok, err := s.MarkEndedAsked(ctx, "t1", launch, time.Second, time.Now()); err != nil || ok {
		t.Errorf("a job whose question was put was ended for it = %v, %v", ok, err)
	}
}

// AN ANSWER TO A HELD JOB'S PUT QUESTION IS THE JOB'S, AND THE RUN GOES ON: the
// one write that records it keeps the run running, marks the hold answered and
// seals the words as a parked run's are, so a second reply finds it answered;
// the question stays on the row until the job's box takes the answer, since a
// run that ends first parks on it answered and a decline then reopens it; once
// taken, the question is gone and the answer taken.
//
// Mutations: park the run on the answer; record a second; clear the question
// at the record; keep it once taken.
func testAHeldJobsAnswerIsItsOwnAndTheRunGoesOn(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	launch := mustLaunched(t, s, run("t1"))
	if got, err := s.RecordAsk(ctx, "t1", launch, branchAsk()); err != nil || got != sandbox.AskRecorded {
		t.Fatalf("RecordAsk = %q, %v", got, err)
	}
	if got, err := s.ClaimPut(ctx, "t1", launch); err != nil || got != sandbox.HeldPutClaimed {
		t.Fatalf("ClaimPut = %q, %v", got, err)
	}
	if ok, err := s.MarkPut(ctx, "t1", launch, sandbox.Audience{Handles: []string{"cto"}}, base); err != nil || !ok {
		t.Fatalf("MarkPut = %v, %v", ok, err)
	}
	running := mustGet(t, s, "t1").Status
	if _, ok, err := s.RecordAnswer(ctx, "t1", launch, answerOf("r1", "use main"), sandbox.Fence{}); err != nil || !ok {
		t.Fatalf("RecordAnswer = %v, %v", ok, err)
	}
	row := mustGet(t, s, "t1")
	if row.Status != running || !row.JobHold().Answered || row.Answer == nil ||
		string(row.Answer.Sealed) != string(sealOf("use main")) || row.Question != branchAsk().Question ||
		!row.HeldAnswerUntaken() {
		t.Fatalf("the answer left the run %q, answered %v, answer %+v, question %q; want it running, answered "+
			"and sealed, the question kept until taken", row.Status, row.JobHold().Answered, row.Answer, row.Question)
	}
	if _, ok, err := s.RecordAnswer(ctx, "t1", launch, answerOf("r2", "use dev"), sandbox.Fence{}); err != nil || ok {
		t.Errorf("a second reply to a held job's answered question = %v, %v, want refused", ok, err)
	}
	if _, ok, err := s.StepHold(ctx, "t1", launch,
		func(h sandbox.RunHold, _ coord.StoreNow[coord.InRuns]) sandbox.RunHold {
			h.AnswerTaken = true
			return h
		}); err != nil || !ok {
		t.Fatalf("StepHold = %v, %v", ok, err)
	}
	row = mustGet(t, s, "t1")
	if row.Status != running || row.Question != "" || row.Decision != nil || row.Answer == nil ||
		!row.Answer.Taken() || row.HeldAnswerUntaken() || row.QuestionWaits() {
		t.Errorf("the answer taken left the run %q, question %q, answer %+v; want it running with the question "+
			"gone and its answer taken", row.Status, row.Question, row.Answer)
	}
}

// AN ANSWER A HELD JOB'S AGENT WAS GIVEN IS TAKEN UNDER THE CLAIM THAT COLLECTS
// IT, and nowhere else: the collection that finds it given closes the question,
// so the run finishes instead of resuming with it again. Never one not yet said,
// never on a row no claim collects, never twice.
//
// Mutations: take one never said; take it on the running row; take it again;
// hand it back with a released collection.
func testAHeldAnswerGivenIsTakenUnderItsCollectionsClaim(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	launch := mustLaunched(t, s, run("t1"))
	if got, err := s.RecordAsk(ctx, "t1", launch, branchAsk()); err != nil || got != sandbox.AskRecorded {
		t.Fatalf("RecordAsk = %q, %v", got, err)
	}
	if got, err := s.ClaimPut(ctx, "t1", launch); err != nil || got != sandbox.HeldPutClaimed {
		t.Fatalf("ClaimPut = %q, %v", got, err)
	}
	if ok, err := s.MarkPut(ctx, "t1", launch, sandbox.Audience{Handles: []string{"cto"}}, base); err != nil || !ok {
		t.Fatalf("MarkPut = %v, %v", ok, err)
	}
	if _, ok, err := s.RecordAnswer(ctx, "t1", launch, answerOf("r1", "use main"), sandbox.Fence{}); err != nil || !ok {
		t.Fatalf("RecordAnswer = %v, %v", ok, err)
	}
	take := func() bool {
		t.Helper()
		row := mustGetIn(ctx, t, s, "t1")
		ok, err := s.TakeHeldAnswer(ctx, "t1", launch, sandbox.Fence{Owner: row.Owner, Epoch: row.OwnerEpoch})
		if err != nil {
			t.Fatalf("TakeHeldAnswer: %v", err)
		}
		return ok
	}
	claimed := mustClaim(t, s, "t1")
	if take() {
		t.Error("an answer never said was taken")
	}
	if ok, err := s.ReleaseClaim(ctx, "t1", sandbox.Release{Launch: launch, To: claimed.ClaimedFrom,
		Fence: sandbox.Fence{Owner: claimed.Owner, Epoch: claimed.OwnerEpoch}}); err != nil || !ok {
		t.Fatalf("ReleaseClaim = %v, %v", ok, err)
	}
	if _, ok, err := s.StepHold(ctx, "t1", launch,
		func(h sandbox.RunHold, _ coord.StoreNow[coord.InRuns]) sandbox.RunHold {
			h.Said, h.AnswerSaid = 1, 1
			return h
		}); err != nil || !ok {
		t.Fatalf("StepHold = %v, %v", ok, err)
	}
	if take() {
		t.Error("an answer was taken on a row no claim collects")
	}
	collecting := mustClaim(t, s, "t1")
	if !take() {
		t.Fatal("the answer said was not taken under the claim that collects it")
	}
	row := mustGet(t, s, "t1")
	if row.Question != "" || row.Answer == nil || !row.Answer.Taken() || !row.JobHold().AnswerTaken {
		t.Errorf("the take left question %q, answer %+v, hold %+v; want the question closed and the answer taken",
			row.Question, row.Answer, row.JobHold())
	}
	if take() {
		t.Error("the answer was taken twice")
	}
	// A RETRIED COLLECTION never hands it back: its agent took it in the box,
	// which no claim gave it.
	if ok, err := s.ReleaseClaim(ctx, "t1", sandbox.Release{Launch: launch, To: collecting.ClaimedFrom,
		Fence: sandbox.Fence{Owner: collecting.Owner, Epoch: collecting.OwnerEpoch}}); err != nil || !ok {
		t.Fatalf("ReleaseClaim = %v, %v", ok, err)
	}
	if row := mustGet(t, s, "t1"); row.Answer == nil || !row.Answer.Taken() {
		t.Errorf("a released collection left the answer %+v; want it still taken", row.Answer)
	}
}

// A QUESTION ASKED IN THE TURN A HELD ANSWER GAVE IS PUT AND ANSWERED AFRESH:
// the answer it follows is spent, and the new question waits on a person as
// the first did. Asked before that answer was said, it is refused: the agent
// has not seen the answer yet (ADR-0213).
//
// Mutations: keep the first question's put or answer on the job; let a
// question in before its answer was said; leave a later call joined to it.
func testAQuestionInAHeldAnswersTurnIsPutAndAnsweredAfresh(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	launch := mustLaunched(t, s, run("t1"))
	putAndAnswer := func(question, reply string) {
		t.Helper()
		if got, err := s.RecordAsk(ctx, "t1", launch, Question(question, sandbox.AskToRequester)); err != nil ||
			got != sandbox.AskRecorded {
			t.Fatalf("RecordAsk(%q) = %q, %v", question, got, err)
		}
		if got, err := s.ClaimPut(ctx, "t1", launch); err != nil || got != sandbox.HeldPutClaimed {
			t.Fatalf("ClaimPut for %q = %q, %v", question, got, err)
		}
		if ok, err := s.MarkPut(ctx, "t1", launch, sandbox.Audience{Handles: []string{"cto"}}, base); err != nil || !ok {
			t.Fatalf("MarkPut for %q = %v, %v", question, ok, err)
		}
		if _, ok, err := s.RecordAnswer(ctx, "t1", launch, answerOf(reply, reply), sandbox.Fence{}); err != nil || !ok {
			t.Fatalf("RecordAnswer %q = %v, %v", reply, ok, err)
		}
	}
	putAndAnswer("which branch?", "main")
	if got, err := s.RecordAsk(ctx, "t1", launch, Question("and the tag?", sandbox.AskToRequester)); err != nil ||
		got != sandbox.AskAlreadyAsked {
		t.Errorf("a question before the answer was said = %q, %v; want it refused as asked", got, err)
	}
	if _, ok, err := s.StepHold(ctx, "t1", launch,
		func(h sandbox.RunHold, _ coord.StoreNow[coord.InRuns]) sandbox.RunHold {
			h.Said, h.AnswerSaid, h.Why, h.Open = 1, 1, sandbox.WhyAnswered, true
			return h
		}); err != nil || !ok {
		t.Fatalf("StepHold = %v, %v", ok, err)
	}
	if !mustGetIn(ctx, t, s, "t1").AnswerSaidWhileHeld(launch) {
		t.Fatal("the said answer does not read as said")
	}
	putAndAnswer("and the tag?", "v2")
	row := mustGetIn(ctx, t, s, "t1")
	if h := row.JobHold(); !h.Put || !h.Answered || h.AnswerSaid != 0 || h.AnswerTaken || h.Open ||
		row.Question != "and the tag?" || row.Answer == nil || row.Answer.EventIDs[0] != "v2" {
		t.Errorf("the second question left question %q, answer %+v, hold %+v; want it put and answered on its own "+
			"with the first answer's note closed", row.Question, row.Answer, h)
	}
	// A CALL PARKED IN THE SECOND ANSWER'S TURN is the job's own ask, not one
	// joined to a question already answered.
	if _, ok, err := s.StepHold(ctx, "t1", launch,
		func(h sandbox.RunHold, _ coord.StoreNow[coord.InRuns]) sandbox.RunHold {
			h.Said, h.AnswerSaid = 2, 2
			return h
		}); err != nil || !ok {
		t.Fatalf("StepHold = %v, %v", ok, err)
	}
	call := sandbox.Ask{Call: &sandbox.CallWait{Tool: "delegate", Seq: 1}}
	if got, err := s.RecordAsk(ctx, "t1", launch, call); err != nil || got != sandbox.AskRecorded {
		t.Fatalf("RecordAsk of a call = %q, %v", got, err)
	}
	if row := mustGetIn(ctx, t, s, "t1"); len(row.ParkedCalls) != 1 || !row.ParkedCalls[0].Ask ||
		row.JobHold().Answered || row.Answer != nil {
		t.Errorf("a call after the said answer parked %+v with hold %+v; want it the job's ask, the answer spent",
			row.ParkedCalls, row.JobHold())
	}
}

// WHAT A JOB ASKED THAT ITS ENDING WITHDREW IS CLEARED UNDER THE CLAIM THAT
// COLLECTS IT, and nowhere else: the question and every wait a park would read,
// so the turn's next job is never taken for one whose question was answered
// ([sandbox.PendingRun.AnsweredJob]), in the write that marks it withdrawn with
// the put's instants kept and records a deadline's end. Never on a row no claim
// collects, never another job's, never twice.
//
// Mutations: clear it on the running row; clear another job's; leave the mark,
// the put's instant or the deadline's end out; answer true with nothing to clear.
func testAWithdrawnQuestionIsClearedUnderItsCollectionsClaim(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	launch := mustLaunched(t, s, run("t1"))
	if got, err := s.RecordAsk(ctx, "t1", launch, branchAsk()); err != nil || got != sandbox.AskRecorded {
		t.Fatalf("RecordAsk = %q, %v", got, err)
	}
	if got, err := s.ClaimPut(ctx, "t1", launch); err != nil || got != sandbox.HeldPutClaimed {
		t.Fatalf("ClaimPut = %q, %v", got, err)
	}
	if ok, err := s.MarkPut(ctx, "t1", launch, sandbox.Audience{Handles: []string{"cto"}}, base); err != nil || !ok {
		t.Fatalf("MarkPut = %v, %v", ok, err)
	}
	withdraw := func(job string) bool {
		t.Helper()
		row := mustGetIn(ctx, t, s, "t1")
		ok, err := s.WithdrawQuestion(ctx, "t1", job, sandbox.Fence{Owner: row.Owner, Epoch: row.OwnerEpoch}, true)
		if err != nil {
			t.Fatalf("WithdrawQuestion: %v", err)
		}
		return ok
	}
	if withdraw(launch) {
		t.Error("a question was withdrawn on a row no claim collects")
	}
	mustClaim(t, s, "t1")
	if withdraw("another-job") {
		t.Error("another job's question was withdrawn")
	}
	if !withdraw(launch) {
		t.Fatal("the question was not withdrawn under the claim that collects it")
	}
	row := mustGet(t, s, "t1")
	if h := row.JobHold(); row.Question != "" || row.Decision != nil || row.QuestionWaits() ||
		h.Withdrawn != branchAsk().Question || h.PutAt.IsZero() || h.AskedAt.IsZero() || !row.Launch.EndedAtDeadline {
		t.Errorf("the withdrawal left question %q, decision %v, hold %+v, deadline end %v; want nothing asked, "+
			"the question marked withdrawn with the put's instants, and the deadline's end recorded",
			row.Question, row.Decision, h, row.Launch.EndedAtDeadline)
	}
	if withdraw(launch) {
		t.Error("a question was withdrawn twice")
	}
}
