package sandboxtest

import (
	"reflect"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A harness's prompt on its run's record: the cases [Run] drives for it. What is
// certified is that a person's answer lets the run take exactly the step it was asked
// about, as often as the answer says, in the turn it was given in, and that nothing else
// does. What a harness asks and is told is internal/harnessprompt's.

// promptCases are the cases, in the shape [Run] drives.
var promptCases = []struct {
	name string
	fn   func(*testing.T, sandbox.PendingStore)
}{
	{"APromptIsRecordedWithItsQuestionAndPinnedToItsJob", testAPromptIsRecordedWithItsQuestionAndPinnedToItsJob},
	{"AStepAllowedOnceIsTakenOnce", testAStepAllowedOnceIsTakenOnce},
	{"AStepAllowedInTheRunIsTakenEachTime", testAStepAllowedInTheRunIsTakenEachTime},
	{"AStepIsTakenByTheRunningJobAlone", testAStepIsTakenByTheRunningJobAlone},
	{"AStepNobodyAllowedIsNotTaken", testAStepNobodyAllowedIsNotTaken},
	{"ADeclinedAnswerTakesItsLeaveBack", testADeclinedAnswerTakesItsLeaveBack},
	{"ALaterAnswerDecidesTheStepAnew", testALaterAnswerDecidesTheStepAnew},
	{"SeveralQuestionsLeaveTheRowAsOneDoes", testSeveralQuestionsLeaveTheRowAsOneDoes},
}

// promptStep and otherStep are two steps a harness asks about.
var (
	promptStep = sandbox.StepID("Bash", []byte(`{"command":"npm publish"}`))
	otherStep  = sandbox.StepID("Bash", []byte(`{"command":"npm publish --tag next"}`))
)

// promptAsk is the question step is put to a person as. Its job is another's, which a
// store never keeps.
func promptAsk(step string) sandbox.Ask {
	const question = "May swe run `npm publish`?"
	return sandbox.Ask{Question: question, Context: "This step is one a person allows first.",
		Decision: sandbox.PromptDecision(sandbox.PromptStep, question, nil), To: sandbox.AskToRequester,
		Prompt: &sandbox.HarnessPrompt{Kind: sandbox.PromptStep, Step: step, Job: "another-job"}}
}

// questionsAsk is the two questions a harness puts at once, with its own tool.
func questionsAsk() sandbox.Ask {
	return sandbox.Ask{Question: "2 questions: Database, Checks", To: sandbox.AskToRequester,
		Questions: []decision.Question{
			{ID: "1", Header: "Database", Question: "Which database?", Recommended: []string{"1"},
				Options: []decision.Option{{ID: "1", Label: "Postgres"}, {ID: "2", Label: "SQLite"}}},
			{ID: "2", Header: "Checks", Question: "Which checks?", Multiple: true,
				Options: []decision.Option{{ID: "1", Label: "Lint"}, {ID: "2", Label: "Tests"}}},
		},
		Prompt: &sandbox.HarnessPrompt{Kind: sandbox.PromptQuestions, Step: promptStep}}
}

// promptParked parks the job t1 runs on its harness's prompt about step, and answers the
// job.
func promptParked(t *testing.T, s sandbox.PendingStore, step string) string {
	t.Helper()
	launch := JobOf(t, s, "t1")
	if got, err := s.RecordAsk(t.Context(), "t1", launch, promptAsk(step)); err != nil || got != sandbox.AskRecorded {
		t.Fatalf("RecordAsk of a prompt = %q, %v; want it recorded", got, err)
	}
	if err := s.MarkAwaiting(t.Context(), "t1", sandbox.Clarification{AskedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("MarkAwaiting: %v", err)
	}
	return launch
}

// promptAnswered records answer id, leaving the run what leave says of the step its
// parked job was asked about.
func promptAnswered(t *testing.T, s sandbox.PendingStore, launch, id string, leave sandbox.StepLeave) {
	t.Helper()
	answer := answerOf(id, "answered")
	answer.Leave = leave
	if _, ok, err := s.RecordAnswer(t.Context(), "t1", launch, answer, sandbox.Fence{}); err != nil || !ok {
		t.Fatalf("RecordAnswer = %v, %v", ok, err)
	}
}

// carriedOn carries the answered run t1 on in its next job, and answers the job.
func carriedOn(t *testing.T, s sandbox.PendingStore, asked string) string {
	t.Helper()
	if _, ok, err := s.ClaimForResume(t.Context(), "t1", sandbox.RecordedAnswerTail(asked), sandbox.Fence{}); err != nil || !ok {
		t.Fatalf("ClaimForResume = %v, %v", ok, err)
	}
	next := run("t1")
	next.Continues = true
	return mustLaunched(t, s, next)
}

// takes is whether job launch of t1 may take step, asked under the call id call.
func takes(t *testing.T, s sandbox.PendingStore, launch, step, call string) bool {
	t.Helper()
	may, err := s.TakeStep(t.Context(), "t1", launch, step, call)
	if err != nil {
		t.Fatalf("TakeStep: %v", err)
	}
	return may
}

// A PROMPT IS RECORDED WITH ITS QUESTION, PINNED TO ITS JOB, and leaves the branch an
// earlier question named for the job that carries the work on, since the run did not
// choose to stop. The next job opens with none.
//
// Mutation: keep the ask's own job, clear the branch, or read a prompt pinned to another
// job, and this is red.
func testAPromptIsRecordedWithItsQuestionAndPinnedToItsJob(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	first := mustLaunched(t, s, run("t1"))
	if got, err := s.RecordAsk(ctx, "t1", first, branchAsk()); err != nil || got != sandbox.AskRecorded {
		t.Fatalf("RecordAsk = %q, %v; want it recorded", got, err)
	}
	next := run("t1")
	next.Continues = true
	launch := mustLaunched(t, s, next)
	before := mustGet(t, s, "t1")
	if before.Branch == "" {
		t.Fatal("the premise: the job carries on from the branch the first question named")
	}
	ask := promptAsk(promptStep)
	if got, err := s.RecordAsk(ctx, "t1", launch, ask); err != nil || got != sandbox.AskRecorded {
		t.Fatalf("RecordAsk of a prompt = %q, %v; want it recorded", got, err)
	}
	row := mustGet(t, s, "t1")
	if p := row.HarnessPrompt; p == nil || p.Job != launch || p.Step != promptStep || p.Kind != sandbox.PromptStep {
		t.Fatalf("the row holds the prompt %+v, want the step's, pinned to %s", row.HarnessPrompt, launch)
	}
	if row.Question != ask.Question || row.QuestionContext != ask.Context || row.Decision == nil || !row.AskedBy(launch) {
		t.Errorf("the row asks %q (context %q, decision %+v), want the prompt's question", row.Question,
			row.QuestionContext, row.Decision)
	}
	if row.Branch != before.Branch {
		t.Errorf("a prompt moved the branch from %q to %q", before.Branch, row.Branch)
	}
	mustBeginLaunch(t, s, next)
	if row = mustGet(t, s, "t1"); row.HarnessPrompt != nil || row.Question != "" {
		t.Errorf("the next job opened on the prompt %+v, %q", row.HarnessPrompt, row.Question)
	}
}

// A STEP ALLOWED ONCE IS TAKEN ONCE, by the job that carries the run on, and let through
// again only to the call that took it, whose first answer may have been lost.
//
// Mutation: leave Taken unwritten, compare no call id, or let two calls with no id read as
// one, and this is red.
func testAStepAllowedOnceIsTakenOnce(t *testing.T, s sandbox.PendingStore) {
	mustLaunched(t, s, run("t1"))
	asked := promptParked(t, s, promptStep)
	promptAnswered(t, s, asked, "r1", sandbox.StepLeaveOnce)
	job := carriedOn(t, s, asked)
	if takes(t, s, job, otherStep, "toolu_0") {
		t.Fatal("a step nobody was asked about was let through")
	}
	if !takes(t, s, job, promptStep, "toolu_1") {
		t.Fatal("the step a person allowed once was refused")
	}
	if !takes(t, s, job, promptStep, "toolu_1") {
		t.Error("the call that took it, asked about again, was refused: its first answer may have been lost")
	}
	if takes(t, s, job, promptStep, "toolu_2") {
		t.Error("a second call took a step allowed once")
	}
	asked = promptParked(t, s, promptStep)
	promptAnswered(t, s, asked, "r2", sandbox.StepLeaveOnce)
	job = carriedOn(t, s, asked)
	if !takes(t, s, job, promptStep, "") || takes(t, s, job, promptStep, "") {
		t.Error("of two calls with no id, a step allowed once was not the first's alone")
	}
}

// A STEP ALLOWED IN THE RUN IS TAKEN EACH TIME, by every later job of the turn, with no
// write: nothing of the leave is used up.
//
// Mutation: mark it taken, or drop the steps as a job opens, and this is red.
func testAStepAllowedInTheRunIsTakenEachTime(t *testing.T, s sandbox.PendingStore) {
	mustLaunched(t, s, run("t1"))
	asked := promptParked(t, s, promptStep)
	promptAnswered(t, s, asked, "r1", sandbox.StepLeaveEach)
	job := carriedOn(t, s, asked)
	for _, call := range []string{"toolu_1", "toolu_2", ""} {
		if !takes(t, s, job, promptStep, call) {
			t.Fatalf("call %q was refused a step allowed each time", call)
		}
	}
	if steps := mustGet(t, s, "t1").AllowedSteps; len(steps) != 1 || steps[0].Taken || steps[0].Call != "" {
		t.Errorf("a step allowed each time is kept as %+v once it was taken, want none of its leave used up", steps)
	}
	next := run("t1")
	next.Continues = true
	if later := mustLaunched(t, s, next); !takes(t, s, later, promptStep, "toolu_3") {
		t.Error("a later job of the turn was refused the step a person allowed in this run")
	}
}

// A LEAVE IS THE RUNNING JOB'S TO USE: the job that asked, over once the run is carried
// on, takes nothing with it, and neither does a run that is parked, or one that names no
// job.
//
// Mutation: ask neither the launch nor the status, and this is red.
func testAStepIsTakenByTheRunningJobAlone(t *testing.T, s sandbox.PendingStore) {
	mustLaunched(t, s, run("t1"))
	asked := promptParked(t, s, promptStep)
	promptAnswered(t, s, asked, "r1", sandbox.StepLeaveEach)
	if takes(t, s, asked, promptStep, "toolu_1") {
		t.Fatal("a run parked on its answer took the step")
	}
	job := carriedOn(t, s, asked)
	for name, launch := range map[string]string{"the job before it": asked, "no job": ""} {
		if takes(t, s, launch, promptStep, "toolu_1") {
			t.Errorf("%s took a step of the running job's", name)
		}
	}
	if !takes(t, s, job, promptStep, "toolu_1") {
		t.Error("the running job was refused the step a person allowed")
	}
	if may, err := s.TakeStep(t.Context(), "t-gone", job, promptStep, "toolu_1"); err != nil || may {
		t.Errorf("a run with no record took a step: %v, %v", may, err)
	}
}

// A STEP NOBODY ALLOWED IS NOT TAKEN: neither one whose answer leaves nothing, nor one of
// a run whose question was its own.
//
// Mutation: allow the step at every recorded answer, and this is red.
func testAStepNobodyAllowedIsNotTaken(t *testing.T, s sandbox.PendingStore) {
	mustLaunched(t, s, run("t1"))
	asked := promptParked(t, s, promptStep)
	promptAnswered(t, s, asked, "r1", "")
	job := carriedOn(t, s, asked)
	if takes(t, s, job, promptStep, "toolu_1") {
		t.Fatal("a step whose answer left nothing was taken")
	}
	Ask(t, s, "t1", branchAsk())
	if err := s.MarkAwaiting(t.Context(), "t1", sandbox.Clarification{AskedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("MarkAwaiting: %v", err)
	}
	promptAnswered(t, s, job, "r2", sandbox.StepLeaveEach)
	if steps := mustGet(t, s, "t1").AllowedSteps; len(steps) != 0 {
		t.Errorf("the answer to the run's own question allowed %+v", steps)
	}
}

// A DECLINED ANSWER TAKES ITS LEAVE BACK, since the question then waits again,
// unanswered, and another answer decides it.
//
// Mutation: leave the step allowed as its answer is let go of, and this is red.
func testADeclinedAnswerTakesItsLeaveBack(t *testing.T, s sandbox.PendingStore) {
	mustLaunched(t, s, run("t1"))
	asked := promptParked(t, s, promptStep)
	promptAnswered(t, s, asked, "r1", sandbox.StepLeaveEach)
	if steps := mustGet(t, s, "t1").AllowedSteps; len(steps) != 1 || steps[0].Step != promptStep {
		t.Fatalf("the row allows %+v, want the step answered for", steps)
	}
	if ok, err := decline(t, s, asked, "r1"); err != nil || !ok {
		t.Fatalf("DeclineAnswer = %v, %v", ok, err)
	}
	row := mustGet(t, s, "t1")
	if len(row.AllowedSteps) != 0 {
		t.Errorf("the step is still allowed once its answer was let go of: %+v", row.AllowedSteps)
	}
	if row.HarnessPrompt == nil || row.HarnessPrompt.Step != promptStep {
		t.Errorf("the question open again holds the prompt %+v, want the step's", row.HarnessPrompt)
	}
}

// A LATER ANSWER DECIDES THE STEP ANEW: asked about again once it was taken, it is
// allowed as the newest answer says, and by that alone.
//
// Mutation: keep the older entry beside the newer, and the step reads as taken.
func testALaterAnswerDecidesTheStepAnew(t *testing.T, s sandbox.PendingStore) {
	mustLaunched(t, s, run("t1"))
	asked := promptParked(t, s, promptStep)
	promptAnswered(t, s, asked, "r1", sandbox.StepLeaveOnce)
	job := carriedOn(t, s, asked)
	if !takes(t, s, job, promptStep, "toolu_1") {
		t.Fatal("the step a person allowed once was refused")
	}
	asked = promptParked(t, s, promptStep)
	promptAnswered(t, s, asked, "r2", sandbox.StepLeaveOnce)
	job = carriedOn(t, s, asked)
	if !takes(t, s, job, promptStep, "toolu_2") {
		t.Error("the step a person allowed again was refused")
	}
	if steps := mustGet(t, s, "t1").AllowedSteps; len(steps) != 1 {
		t.Errorf("the row holds %+v, want the step once", steps)
	}
}

// SEVERAL QUESTIONS ARE THE ROW'S AS ONE QUESTION IS, in a decision's place, and leave it
// wherever one does: when the run's next job opens, when a held job's box takes the answer,
// and when the turn that answer gave asks again. One left behind would be put to a person
// beside the next question, and an answer to that one refused for not naming it.
//
// Mutation: leave the questions out of any of the three, and this is red.
func testSeveralQuestionsLeaveTheRowAsOneDoes(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	asked := func(ask sandbox.Ask) string {
		t.Helper()
		launch := mustGetIn(ctx, t, s, "t1").LaunchID
		if got, err := s.RecordAsk(ctx, "t1", launch, ask); err != nil || got != sandbox.AskRecorded {
			t.Fatalf("RecordAsk = %q, %v; want it recorded", got, err)
		}
		row := mustGetIn(ctx, t, s, "t1")
		if !reflect.DeepEqual(row.Questions, ask.Questions) || !reflect.DeepEqual(row.Decision, ask.Decision) {
			t.Fatalf("the row asks %+v (decision %+v), want the ask's %+v (%+v)", row.Questions, row.Decision,
				ask.Questions, ask.Decision)
		}
		return launch
	}
	mustLaunched(t, s, run("t1"))
	asked(questionsAsk())
	next := run("t1")
	next.Continues = true
	mustLaunched(t, s, next)
	if row := mustGet(t, s, "t1"); row.Questions != nil {
		t.Fatalf("the next job opened on the questions %+v", row.Questions)
	}

	// THE HELD JOB'S: put, answered, and the answer given its agent.
	answered := func(id string, taken bool) {
		t.Helper()
		launch := asked(questionsAsk())
		if got, err := s.ClaimPut(ctx, "t1", launch); err != nil || got != sandbox.HeldPutClaimed {
			t.Fatalf("ClaimPut = %q, %v", got, err)
		}
		if ok, err := s.MarkPut(ctx, "t1", launch, sandbox.Audience{Handles: []string{"cto"}}, base); err != nil || !ok {
			t.Fatalf("MarkPut = %v, %v", ok, err)
		}
		if _, ok, err := s.RecordAnswer(ctx, "t1", launch, answerOf(id, "Postgres"), sandbox.Fence{}); err != nil || !ok {
			t.Fatalf("RecordAnswer = %v, %v", ok, err)
		}
		if row := mustGetIn(ctx, t, s, "t1"); len(row.Questions) != 2 {
			t.Fatalf("the questions left the row before their answer was given: %+v", row.Questions)
		}
		if _, ok, err := s.StepHold(ctx, "t1", launch,
			func(h sandbox.RunHold, _ coord.StoreNow[coord.InRuns]) sandbox.RunHold {
				h.AnswerSaid, h.AnswerTaken = 1, taken
				return h
			}); err != nil || !ok {
			t.Fatalf("StepHold = %v, %v", ok, err)
		}
	}
	answered("r1", true)
	if row := mustGet(t, s, "t1"); row.Questions != nil || row.HarnessPrompt != nil || row.Question != "" {
		t.Errorf("the answer taken left the questions %+v (prompt %+v, %q)", row.Questions, row.HarnessPrompt, row.Question)
	}
	answered("r2", false)
	// A PARK ON THE JOB'S OWN CALL writes the row's question and no other part of an ask.
	own := sandbox.Ask{Call: &sandbox.CallWait{Tool: "sleep", Seq: 1}}
	if got, err := s.RecordAsk(ctx, "t1", JobOf(t, s, "t1"), own); err != nil || got != sandbox.AskRecorded {
		t.Fatalf("RecordAsk of a park on the job's own call = %q, %v", got, err)
	}
	if row := mustGet(t, s, "t1"); row.Questions != nil || row.HarnessPrompt != nil {
		t.Errorf("the turn the answer gave asks again beside %+v (prompt %+v)", row.Questions, row.HarnessPrompt)
	}
}
