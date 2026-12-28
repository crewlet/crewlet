package builtin_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
)

// questioning is a parked run whose harness asked two questions at once: one takes one of
// its options, the other any.
func questioning(t *testing.T, turnID, status string) sandbox.PendingRun {
	t.Helper()
	run := parked(t, turnID, status)
	run.Question = "2 questions: Database, Checks"
	run.Questions = []decision.Question{
		{ID: "1", Header: "Database", Question: "Which database?",
			Options: []decision.Option{{ID: "1", Label: "Postgres"}, {ID: "2", Label: "SQLite"}}},
		{ID: "2", Header: "Checks", Question: "Which checks?", Multiple: true,
			Options: []decision.Option{{ID: "1", Label: "Lint"}, {ID: "2", Label: "Tests"}}},
	}
	return run
}

// answering is a call of answer_executor that gives run t1's questions answers.
func answering(answers ...any) map[string]any {
	return map[string]any{"turn_id": "t1", "launch_id": "launch-t1", "answers": answers}
}

// EACH OF A RUN'S QUESTIONS TAKES AN ANSWER OF ITS OWN, delivered by its id with the options
// chosen and the words said, and the receipt names the ones answered. What its question does
// not take is refused before anything is delivered, naming it, and so is an answer whose
// shape is not the schema's: a key misspelled would read as a question left out.
//
// Mutation: deliver what the question does not offer, take an unknown key, or leave the
// answers off what is delivered, and this is red.
func TestAnswerExecutorAnswersEachOfSeveralQuestions(t *testing.T) {
	t.Parallel()
	desk := &deskFake{runs: map[string]sandbox.PendingRun{"t1": questioning(t, "t1", sandbox.StatusAwaiting),
		"t2": decided(t, "t2")}}
	tool := answerExecutorTool(t, desk)
	args := answering(map[string]any{"question": "2", "options": []any{"1", "2"}},
		map[string]any{"question": "1", "words": "  whatever ops runs "})
	args["answer"] = "ask me again if it fails"
	result, err := tool.Call(t.Context(), args)
	if err != nil || result.Failed || len(desk.delivered) != 1 {
		t.Fatalf("answer_executor with an answer to each = %+v, %v", result, err)
	}
	want := []decision.Answer{{Question: "2", Options: []string{"1", "2"}},
		{Question: "1", Words: "whatever ops runs"}}
	if got := desk.delivered[0]; !reflect.DeepEqual(got.Answers, want) || got.Answer != "ask me again if it fails" ||
		got.Choice != "" {
		t.Fatalf("delivered %+v, want %+v and the words beside them", got, want)
	}
	var receipt struct {
		Answered []string `json:"answered"`
	}
	if err := json.Unmarshal([]byte(result.Output), &receipt); err != nil ||
		!reflect.DeepEqual(receipt.Answered, []string{"2", "1"}) {
		t.Errorf("the receipt %s does not name the questions answered", result.Output)
	}

	other := answering(map[string]any{"question": "1", "options": []any{"keep"}})
	other["turn_id"], other["launch_id"] = "t2", "launch-t2"
	chosen := answering()
	chosen["choice"] = "1"
	for name, c := range map[string]struct {
		args map[string]any
		want string
	}{
		"an option not offered":     {answering(map[string]any{"question": "1", "options": []any{"3"}}), `it offers "1" or "2"`},
		"two of a question of one":  {answering(map[string]any{"question": "1", "options": []any{"1", "2"}}), "takes one"},
		"a question nobody asked":   {answering(map[string]any{"question": "3", "words": "yes"}), "was not asked"},
		"a question and no answer":  {answering(map[string]any{"question": "1"}), "says nothing"},
		"a key it does not know":    {answering(map[string]any{"question": "1", "option": "1"}), "the shape its schema describes"},
		"no list":                   {map[string]any{"turn_id": "t1", "launch_id": "launch-t1", "answers": "Postgres"}, "the shape its schema describes"},
		"none at all":               {answering(), "needs a `choice`"},
		"a choice for several":      {chosen, "answered in `answers`"},
		"answers to one question's": {other, "asked one alone"},
	} {
		got, err := tool.Call(t.Context(), c.args)
		if err != nil || !got.Failed || !strings.Contains(got.Output, c.want) {
			t.Errorf("%s: answer_executor = %+v, %v; want refused saying %q", name, got, err, c.want)
		}
	}
	if len(desk.delivered) != 1 {
		t.Fatalf("%d answers delivered, want only the one its questions take", len(desk.delivered))
	}
}

// THE WORDS OF AN ANSWER ARE HELD TO ONE PAGE TOGETHER, as the record holds them: two halves
// and a letter are past it, refused with the size of them all.
//
// Mutation: measure `answer` alone, and an answer the record will refuse is told as taken.
func TestTheWordsOfAnAnswerAreHeldToOnePageTogether(t *testing.T) {
	t.Parallel()
	desk := &deskFake{runs: map[string]sandbox.PendingRun{"t1": questioning(t, "t1", sandbox.StatusAwaiting)}}
	tool := answerExecutorTool(t, desk)
	half := strings.Repeat("a", sandbox.MaxAnswerTextBytes/2)
	args := answering(map[string]any{"question": "1", "words": half}, map[string]any{"question": "2", "words": half})
	args["answer"] = "b"
	if got, err := tool.Call(t.Context(), args); err != nil || tools.RefusalOf(got) != tools.RefusalInvalid ||
		len(desk.delivered) != 0 {
		t.Fatalf("a page and a letter came to %+v, %v, delivering %d; want it refused", got, err, len(desk.delivered))
	}
	delete(args, "answer")
	if got, err := tool.Call(t.Context(), args); err != nil || got.Failed || len(desk.delivered) != 1 {
		t.Fatalf("a page of two answers came to %+v, %v; want it delivered", got, err)
	}
}

// THE SAME ANSWERS SENT AGAIN ARE `applied`, and delivered once; others are refused as what
// came after the first.
//
// Mutation: match a retry on the words beside the answers alone, or on their words
// unredacted, and this is red.
func TestSeveralAnswersSentAgainAreAppliedNotRefused(t *testing.T) {
	t.Parallel()
	seal := answerSeal(t, "the fleet's key material")
	desk := &deskFake{runs: map[string]sandbox.PendingRun{"t1": questioning(t, "t1", sandbox.StatusAwaiting)}, seal: seal}
	tool := answerExecutorTool(t, desk)
	words := "token ghp_" + strings.Repeat("a1B2", 9)
	args := answering(map[string]any{"question": "1", "options": []any{"2"}, "words": words})
	if result, err := tool.Call(t.Context(), args); err != nil || result.Failed || len(desk.delivered) != 1 {
		t.Fatalf("the answer came to %+v, %v, delivering %d", result, err, len(desk.delivered))
	}
	// THE SEAT RECORDS IT as its coordinator does, its words redacted.
	given := desk.delivered[0]
	run := questioning(t, "t1", sandbox.StatusAnswered)
	answer, err := seal.Seal(run, sandbox.AnswerWords{Via: types.AnswerViaOperator, By: given.AnsweredBy,
		ByKind: given.AnsweredByKind, OperatorID: given.OperatorID,
		Answers: []decision.Answer{{Question: "1", Options: []string{"2"}, Words: redact.Secrets(words)}}},
		sandbox.RecordedAnswer{EventIDs: []string{"answer-1"}})
	if err != nil {
		t.Fatal(err)
	}
	run.Answer = &answer
	desk.runs["t1"] = run

	if retry, err := tool.Call(t.Context(), args); err != nil || retry.Failed ||
		receiptOutcome(t, retry) != statelog.OutcomeApplied {
		t.Errorf("the same answers sent again came to %+v, %v; want them applied", retry, err)
	}
	for name, others := range map[string]map[string]any{
		"another option": answering(map[string]any{"question": "1", "options": []any{"1"}, "words": words}),
		"other words":    answering(map[string]any{"question": "1", "options": []any{"2"}, "words": "SQLite"}),
		"one more":       answering(args["answers"].([]any)[0], map[string]any{"question": "2", "options": []any{"1"}}),
	} {
		if got, err := tool.Call(t.Context(), others); err != nil || tools.RefusalOf(got) != tools.RefusalAlreadyAnswered {
			t.Errorf("%s after the first came to %+v, %v; want already_answered", name, got, err)
		}
	}
	if len(desk.delivered) != 1 {
		t.Fatalf("%d answers delivered, want the first alone", len(desk.delivered))
	}
}
