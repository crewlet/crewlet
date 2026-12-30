package sandbox

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/redact"
)

// twoQuestions is what a harness's own tool asks at once: which database, one of its
// options, and which checks, any of them.
func twoQuestions() []decision.Question {
	return []decision.Question{
		{ID: "1", Header: "Database", Question: "Which database should the service use?",
			Options: []decision.Option{{ID: "1", Label: "Postgres", Detail: "What the other services use"},
				{ID: "2", Label: "SQLite"}}, Recommended: []string{"1"}},
		{ID: "2", Header: "Checks", Question: "Which checks should run on each push?", Multiple: true,
			Options: []decision.Option{{ID: "1", Label: "Lint"}, {ID: "2", Label: "Tests"}, {ID: "3", Label: "Scan"}}},
	}
}

// questionsAsk is questions as a run's harness puts them.
func questionsAsk(questions ...decision.Question) Ask {
	return Ask{Question: "2 questions: Database, Checks", Questions: questions, To: AskToRequester,
		Prompt: &HarnessPrompt{Kind: PromptQuestions, Step: StepID("AskUserQuestion", nil)}}
}

// parksOnQuestions finishes the run's job on what its harness asked at once.
func parksOnQuestions(t *testing.T, rig *coordRig, turnID string) {
	t.Helper()
	rig.ask(turnID, questionsAsk(twoQuestions()...))
	rig.runner.Finish(Result{})
	payload, ev := rig.completion(turnID)
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if got := rig.get(turnID); got.Status != StatusAwaiting || len(got.Questions) != 2 {
		t.Fatalf("the run is %q with the questions %+v after asking, want it parked on both", got.Status, got.Questions)
	}
}

// A RUN IS TOLD WHICH OF ITS QUESTIONS WERE ANSWERED, and how: by each one's number, the
// options by the labels it wrote, the person's words beside them, and one left out as not
// answered. Words alone stand as they are, for they answer the lot; and one question of
// several options is answered in a line, with no number.
//
// Mutation: drop an unanswered question, number the answers and not the questions, tell an
// option by its id, or say of words alone that nothing was answered, and this is red.
func TestARunIsToldWhichOfItsQuestionsWereAnswered(t *testing.T) {
	t.Parallel()
	several := PendingRun{Questions: twoQuestions()}
	any := PendingRun{Questions: twoQuestions()[1:]}
	own := PendingRun{Decision: &decision.Decision{Options: twoQuestions()[0].Options},
		HarnessPrompt: &HarnessPrompt{Kind: PromptQuestions}}
	for name, c := range map[string]struct {
		run     PendingRun
		choice  string
		answers []decision.Answer
		words   string
		want    string
	}{
		"both": {several, "", []decision.Answer{{Question: "2", Options: []string{"1", "3"}},
			{Question: "1", Options: []string{"1"}}}, "",
			"2 of 2 questions.\n\n1. Chosen option: Postgres\n2. Chosen options: Lint; Scan"},
		"one left out": {several, "", []decision.Answer{{Question: "2", Options: []string{"2"}}}, "",
			"1 of 2 questions.\n\n1. Not answered\n2. Chosen option: Tests"},
		"in words, and beside an option": {several, "", []decision.Answer{{Question: "1", Words: "whatever ops runs"},
			{Question: "2", Options: []string{"2"}, Words: "the slow ones too"}}, " and ship it ",
			"2 of 2 questions.\n\n1. whatever ops runs\n2. Chosen option: Tests\n   \n   the slow ones too\n\nand ship it"},
		"words alone":           {several, "", nil, " ask ops ", "ask ops"},
		"one, several of it":    {any, "", []decision.Answer{{Question: "2", Options: []string{"1", "2"}}}, "at night", "Chosen options: Lint; Tests\n\nat night"},
		"one, in words":         {any, "", []decision.Answer{{Question: "2", Words: "none"}}, "", "none"},
		"one that takes one":    {own, "1", nil, "", "Chosen option: Postgres"},
		"one that takes, words": {own, "1", nil, "on 17", "Chosen option: Postgres\n\non 17"},
	} {
		got, err := c.run.AnswerText(c.choice, c.answers, c.words)
		if err != nil || got != c.want {
			t.Errorf("%s: the run is told\n%q (%v)\nwant\n%q", name, got, err, c.want)
		}
	}
}

// WHAT A QUESTION DOES NOT OFFER ANSWERS IT WITH NOTHING, whichever way it is said: an
// option of another's, a choice where each of several takes its own, or several answers to
// a run that asked one.
//
// Mutation: read a choice on several questions as the first's, or drop the check of either
// kind, and this is red.
func TestAnAnswerOfTheWrongShapeIsRefused(t *testing.T) {
	t.Parallel()
	several := PendingRun{Questions: twoQuestions()}
	one := PendingRun{Decision: &decision.Decision{Options: twoQuestions()[0].Options}}
	for name, c := range map[string]struct {
		run     PendingRun
		choice  string
		answers []decision.Answer
		says    string
	}{
		"an option not offered": {several, "", []decision.Answer{{Question: "1", Options: []string{"3"}}}, `names "3"`},
		"a choice of several":   {several, "1", nil, "answered in `answers`"},
		"answers to one":        {one, "", []decision.Answer{{Question: "1", Options: []string{"1"}}}, "asked one alone"},
	} {
		if got, err := c.run.AnswerText(c.choice, c.answers, "x"); !errors.Is(err, decision.ErrInvalid) ||
			!strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: AnswerText = %q, %v; want a refusal saying %q", name, got, err, c.says)
		}
	}
}

// SEVERAL QUESTIONS ARE READ BACK TO THEIR RUN WHOLE, by the numbers its answers are told
// by: the line that names them would leave it to remember what each asked. So are they
// where what it is told is that a reply was refused.
//
// Mutation: read back the row's question alone, with an answer or a refusal, and this is
// red.
func TestSeveralQuestionsAreReadBackByTheirNumbers(t *testing.T) {
	t.Parallel()
	run := PendingRun{Question: "2 questions: Database, Checks", Questions: twoQuestions()}
	const want = "2 questions: Database, Checks\n\n1. Which database should the service use?\n" +
		"2. Which checks should run on each push?"
	for told, words := range map[string]AnswerWords{"an answer": {Text: "ask ops"},
		"a refused reply": {Refusal: &AnswerRefusal{}}} {
		if got := askedRun(run, words).Question; got != want {
			t.Errorf("told %s, the run reads its questions back as\n%s\nwant\n%s", told, got, want)
		}
	}
	for _, run := range []PendingRun{{Question: "Which branch?"}, {Question: "Which checks?", Questions: twoQuestions()[1:]}} {
		if got := run.AskedText(); got != run.Question {
			t.Errorf("one question is read back as %q, want %q", got, run.Question)
		}
	}
}

// SEVERAL QUESTIONS ARE ONE ASK OF THE RUN'S HARNESS, each valid, never beside a question of
// another shape.
//
// Mutation: take them on any ask, beside a decision or unchecked, and this is red.
func TestSeveralQuestionsAreAHarnesssAlone(t *testing.T) {
	t.Parallel()
	if err := questionsAsk(twoQuestions()...).Validate(); err != nil {
		t.Fatalf("a harness's questions were refused: %v", err)
	}
	for want, change := range map[string]func(*Ask){
		"only a run's harness puts several": func(a *Ask) { a.Prompt = nil },
		"is set on a prompt that asks one":  func(a *Ask) { a.Prompt.Kind = PromptPlan },
		"beside one question's own options": func(a *Ask) {
			a.Decision = &decision.Decision{Question: a.Question, Options: twoQuestions()[0].Options}
		},
		"questions[1].options holds 1": func(a *Ask) { a.Questions[1].Options = a.Questions[1].Options[:1] },
		"names no step":                func(a *Ask) { a.Prompt.Step = "" },
	} {
		ask := questionsAsk(twoQuestions()...)
		change(&ask)
		if err := ask.Validate(); !errors.Is(err, decision.ErrInvalid) || !strings.Contains(err.Error(), want) {
			t.Errorf("Validate = %v, want a refusal saying %q", err, want)
		}
	}
	parked := Ask{Call: &CallWait{Tool: "sleep", Seq: 1}, Questions: twoQuestions()}
	if err := parked.Validate(); err == nil || !strings.Contains(err.Error(), "asks nothing else") {
		t.Errorf("a park on the job's own call took questions beside it: %v", err)
	}
}

// EVERY TEXT OF SEVERAL QUESTIONS IS REDACTED BEFORE IT IS KEPT, on a copy: the caller's
// own questions are untouched.
//
// Mutation: skip a field, or redact the options in place, and this is red.
func TestSeveralQuestionsAreRedactedInEveryText(t *testing.T) {
	t.Parallel()
	secret := "ghp_" + strings.Repeat("e", 36)
	asked := twoQuestions()
	asked[1].Header, asked[1].Question = "H "+secret, "Q "+secret
	asked[1].Options[2].Label, asked[1].Options[2].Detail = "L "+secret, "D "+secret
	before, err := json.Marshal(asked)
	if err != nil {
		t.Fatal(err)
	}
	kept := questionsAsk(asked...).Redacted().Questions
	q := kept[1]
	for where, text := range map[string]string{"header": q.Header, "question": q.Question,
		"label": q.Options[2].Label, "detail": q.Options[2].Detail} {
		if strings.Contains(text, secret) || !strings.Contains(text, redact.Marker) {
			t.Errorf("the %s reads %q; want the credential replaced by its marker", where, text)
		}
	}
	if !reflect.DeepEqual(kept[0], twoQuestions()[0]) || !q.Multiple || q.ID != "2" {
		t.Errorf("redacting changed what holds no secret: %+v", kept)
	}
	if after, err := json.Marshal(asked); err != nil || string(after) != string(before) {
		t.Errorf("redacting rewrote the caller's questions in place: %s (%v)", after, err)
	}
	if got := (Ask{Question: "x"}).Redacted().Questions; got != nil {
		t.Errorf("an ask of one question has %+v once redacted, want none", got)
	}
}

// ANSWERS BY TURN TO SEVERAL QUESTIONS REACH THE RUN AND THE RECORD THAT OUTLIVES IT: the
// park announces the questions, the run is carried on with each answer by its question's
// number, as an answer to a question of its own and no approval, and the record holds the
// questions with what each was given. A secret in the words is replaced before either.
//
// Mutation: announce the park or the answer without the questions, seal the answer without
// what each was given, or keep a question's words unredacted, and this is red.
func TestAnswersByTurnToSeveralQuestionsReachTheRun(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	launchWithNoConversation(t, rig, "t1")
	parksOnQuestions(t, rig, "t1")
	if said := rig.questions(); len(said) != 1 || !reflect.DeepEqual(said[0].Questions, twoQuestions()) {
		t.Fatalf("the park announced %+v, want both questions, once", said)
	}

	secret := "ghp_" + strings.Repeat("e", 36)
	hidden := redact.Secrets(secret)
	given, _ := givenAgainst(t, rig, "t1")
	given.Answer = ""
	given.Answers = []decision.Answer{{Question: "2", Options: []string{"1", "2"}, Words: " with " + secret + " "}}
	ev := events.New(given, events.TraceContext{})
	if d, err := rig.coordinator.AnswerByTurn(t.Context(), given, ev); err != nil || d != AnswerConsumed {
		t.Fatalf("AnswerByTurn = %q, %v, want consumed", d, err)
	}
	if rig.fireRetries() != 1 {
		t.Fatal("the recorded answer's resume was not queued")
	}
	calls := rig.resumer.calls()
	if len(calls) != 1 {
		t.Fatalf("the run was resumed %d times, want once", len(calls))
	}
	asked := askedOf(calls[0])
	want := "1 of 2 questions.\n\n1. Not answered\n2. Chosen options: Lint; Tests\n   \n   with " + hidden
	if asked.Answer != want || asked.By != "founder" || asked.Prompt != nil ||
		!strings.Contains(asked.Question, "2. Which checks should run on each push?") {
		t.Errorf("the run is carried on with\n%+v\nwant the answer\n%s", asked, want)
	}
	rig.finished("t1")
	records := rig.answeredRecords()
	if len(records) != 1 {
		t.Fatalf("published %d executor_answered, want one", len(records))
	}
	got := records[0]
	if got.Outcome != types.AnswerResumed || !reflect.DeepEqual(got.Questions, twoQuestions()) || got.Decision != nil ||
		!reflect.DeepEqual(got.Answers, []decision.Answer{{Question: "2", Options: []string{"1", "2"},
			Words: "with " + hidden}}) {
		t.Errorf("executor_answered = %+v, want both questions and what the second was given", got)
	}
}

// ANSWERS THAT CARRIED NOTHING ON ARE ON RECORD AS GIVEN, a secret in them replaced: these
// found their run working again. A record read from the delivery alone, its seal not
// opening, says what was chosen and none of the words.
//
// Mutation: leave the answers off either, or take the delivery's words as they are, and
// this is red.
func TestAnswersThatCarriedNothingOnAreOnRecord(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	launchWithNoConversation(t, rig, "t1")
	secret := "ghp_" + strings.Repeat("e", 36)
	given, _ := givenAgainst(t, rig, "t1")
	given.Answer, given.Answers = "", []decision.Answer{{Question: "1", Options: []string{"2"}, Words: " " + secret}}
	ev := events.New(given, events.TraceContext{})
	if d, err := rig.coordinator.AnswerByTurn(t.Context(), given, ev); err != nil || d != AnswerNotMine {
		t.Fatalf("answering a running job = %q, %v, want the answer spent", d, err)
	}
	want := []decision.Answer{{Question: "1", Options: []string{"2"}, Words: redact.Secrets(secret)}}
	if got := rig.answeredRecords(); len(got) != 1 || got[0].Outcome != types.AnswerNotAwaiting ||
		!reflect.DeepEqual(got[0].Answers, want) {
		t.Errorf("recorded %+v, want one not_awaiting with the answers %+v", got, want)
	}

	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	want[0].Words = ""
	if by := (RecordedAnswer{Via: types.AnswerViaOperator, Events: []json.RawMessage{raw}}).answerer(); by.by != "founder" ||
		!reflect.DeepEqual(by.answers, want) {
		t.Errorf("the delivery alone says %+v by %q, want what was chosen, %+v, and no words", by.answers, by.by, want)
	}
}

// THE WORDS OF SEVERAL ANSWERS ARE ONE ANSWER'S PAGE, together: past it nothing is
// recorded, the run waits on, and the record of the refusal says what was chosen and none
// of what was said.
//
// Mutation: measure the answer's own words alone, or announce the refused words, and this
// is red.
func TestTheWordsOfSeveralAnswersAreOnePage(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	launchWithNoConversation(t, rig, "t1")
	parksOnQuestions(t, rig, "t1")

	half := strings.Repeat("a", MaxAnswerTextBytes/2)
	given, _ := givenAgainst(t, rig, "t1")
	given.Answer = "b"
	given.Answers = []decision.Answer{{Question: "1", Words: half}, {Question: "2", Options: []string{"1"}, Words: half}}
	ev := events.New(given, events.TraceContext{})
	if d, err := rig.coordinator.AnswerByTurn(t.Context(), given, ev); err != nil || d != AnswerNotMine {
		t.Fatalf("AnswerByTurn = %q, %v, want the answer spent", d, err)
	}
	if got := rig.get("t1"); got.Status != StatusAwaiting || got.Answer != nil {
		t.Fatalf("the run is %q with answer %+v, want it still waiting", got.Status, got.Answer)
	}
	records := rig.answeredRecords()
	if len(records) != 1 || records[0].Outcome != types.AnswerTooLarge ||
		records[0].AnswerBytes != 2*len(half)+1 || records[0].Answer != "" ||
		!reflect.DeepEqual(records[0].Answers, []decision.Answer{{Question: "1"}, {Question: "2", Options: []string{"1"}}}) {
		t.Fatalf("recorded %+v, want one too_large, with what was chosen and none of the words", records)
	}

	// AND A PAGE OF THEM IS TAKEN, sealed whole.
	given, _ = givenAgainst(t, rig, "t1")
	given.Answer, given.Answers = "", []decision.Answer{{Question: "1", Words: half}, {Question: "2", Words: half}}
	ev = events.New(given, events.TraceContext{})
	if d, err := rig.coordinator.AnswerByTurn(t.Context(), given, ev); err != nil || d != AnswerConsumed {
		t.Fatalf("a page across two answers = %q, %v, want it recorded", d, err)
	}
}

// ONLY WHAT WAITS ON A PERSON'S YES IS AN APPROVAL: a call the engine holds, a step or a
// plan. What the run's agent asks, with our tool or its harness's own, is a question.
//
// Mutation: count every prompt of the harness an approval, and this is red.
func TestAQuestionIsNoApproval(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		run  PendingRun
		want bool
	}{
		"a held call":            {PendingRun{HeldCall: &HeldCall{}}, true},
		"a step":                 {PendingRun{HarnessPrompt: &HarnessPrompt{Kind: PromptStep}}, true},
		"a plan":                 {PendingRun{HarnessPrompt: &HarnessPrompt{Kind: PromptPlan}}, true},
		"the harness's question": {PendingRun{HarnessPrompt: &HarnessPrompt{Kind: PromptQuestions}}, false},
		"the run's own":          {PendingRun{Question: "Which branch?"}, false},
	} {
		if got := c.run.AsksApproval(); got != c.want {
			t.Errorf("%s is an approval: %v, want %v", name, got, c.want)
		}
	}
}

// SEVERAL QUESTIONS AT THEIR CAPS, AND WHAT CAME FOR THE RUN IN A MEET BESIDE THEM, WEIGH
// LESS THAN WHAT THE WORST ROW HOLDS IN THEIR PLACE, a held call and the decision it is
// asked as, so the row's budget holds for them.
//
// Mutation: raise what a question may hold until four outweigh a held call, and this is
// red.
func TestSeveralQuestionsWeighLessThanAHeldCall(t *testing.T) {
	t.Parallel()
	markup := func(n int) string { return strings.Repeat("<", n) }
	option := func(i int) decision.Option {
		return decision.Option{ID: strings.Repeat("o", 31) + string(rune('a'+i)), Label: markup(decision.MaxOptionLabel),
			Detail: markup(decision.MaxOptionDetail)}
	}
	var questions []decision.Question
	for i := range decision.MaxQuestions {
		q := decision.Question{ID: strings.Repeat("q", 31) + string(rune('a'+i)), Header: markup(decision.MaxHeader),
			Question: markup(decision.MaxQuestion), Multiple: true}
		for n := range decision.MaxOptions {
			q.Options = append(q.Options, option(n))
			q.Recommended = append(q.Recommended, option(n).ID)
		}
		questions = append(questions, q)
	}
	if err := decision.ValidateQuestionsAt("", questions); err != nil {
		t.Fatalf("the premise: questions at their caps are valid: %v", err)
	}
	worst := worstRow(t)
	asked := worst
	asked.HeldCall, asked.Decision, asked.Questions = nil, nil, questions
	asked.HarnessPrompt = &HarnessPrompt{Kind: PromptQuestions, Step: StepID("AskUserQuestion", nil), Job: worst.LaunchID}
	asked.MeetBeside = &MeetWait{Meet: uuid.New(), Job: worst.LaunchID, Mail: true,
		Heard: &SealedWake{ID: strings.Repeat("w", MaxWakeIDBytes), Sealed: make([]byte, MaxWakeItemBytes), At: worstAt}}
	raw, err := json.Marshal(questions)
	if err != nil {
		t.Fatal(err)
	}
	was, now := encoded(t, worst), encoded(t, asked)
	t.Logf("the questions at their caps weigh %d; the row holding them %d, the worst row %d", len(raw), now, was)
	if now > was {
		t.Errorf("a row holding %d questions weighs %d, past the worst row's %d", len(questions), now, was)
	}
}
