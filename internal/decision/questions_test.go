package decision_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/decision"
)

// asked is two questions a person can be put at once, the second taking several
// options.
func asked() []decision.Question {
	return []decision.Question{
		{ID: "1", Header: "Sign-in", Question: "How do people sign in?", Recommended: []string{"1"},
			Options: []decision.Option{{ID: "1", Label: "OAuth"}, {ID: "2", Label: "Passwords", Detail: "Kept by us."}}},
		{ID: "2", Question: "Which clients come first?", Multiple: true, Recommended: []string{"1", "3"},
			Options: []decision.Option{{ID: "1", Label: "Web"}, {ID: "2", Label: "CLI"}, {ID: "3", Label: "Mobile"}}},
	}
}

// EVERY FAULT OF SEVERAL QUESTIONS IS NAMED BY ITS FIELD, as a decision's is, and each
// question's options are held to a decision's caps.
//
// Mutation: check the first question alone, or let one that takes one option recommend
// two, and this is red.
func TestSeveralQuestionsAreValidatedField(t *testing.T) {
	t.Parallel()
	if err := decision.ValidateQuestionsAt("", asked()); err != nil {
		t.Fatalf("questions a person can be put: %v", err)
	}
	type questions = []decision.Question
	for name, tc := range map[string]struct {
		change func(q *questions)
		want   string
	}{
		"none":                  {func(q *questions) { *q = nil }, "questions is empty"},
		"too many":              {func(q *questions) { *q = append(append(*q, asked()...), asked()...) }, "questions holds 6"},
		"no id":                 {func(q *questions) { (*q)[1].ID = "Two words" }, "questions[1].id is"},
		"one id twice":          {func(q *questions) { (*q)[1].ID = "1" }, `questions[1].id "1" names two`},
		"a long header":         {func(q *questions) { (*q)[1].Header = strings.Repeat("h", 41) }, "questions[1].header is 41 bytes"},
		"asking nothing":        {func(q *questions) { (*q)[1].Question = " " }, "questions[1].question is empty"},
		"one option":            {func(q *questions) { (*q)[1].Options = (*q)[1].Options[:1] }, "questions[1].options holds 1"},
		"a long label":          {func(q *questions) { (*q)[1].Options[2].Label = strings.Repeat("l", 81) }, "questions[1].options[2].label is 81"},
		"recommends another":    {func(q *questions) { (*q)[1].Recommended = []string{"9"} }, `questions[1].recommended names "9"`},
		"recommends two of one": {func(q *questions) { (*q)[0].Recommended = []string{"1", "2"} }, "one alone may be chosen"},
	} {
		q := asked()
		tc.change(&q)
		err := decision.ValidateQuestionsAt("", q)
		if !errors.Is(err, decision.ErrInvalid) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s is refused as %v, want %q", name, err, tc.want)
		}
	}
}

// AN ANSWER NAMES ONLY WHAT WAS ASKED AND OFFERED, once each, by one option where a
// question takes one. A QUESTION LEFT OUT IS NO FAULT: a person answers what they can.
//
// Mutation: skip the question's own options, or its Multiple, or refuse a question left
// out, and this is red.
func TestAnAnswerNamesWhatItsQuestionsOffer(t *testing.T) {
	t.Parallel()
	for name, answers := range map[string][]decision.Answer{
		"both":                 {{Question: "1", Options: []string{"2"}}, {Question: "2", Options: []string{"3", "1"}}},
		"one left out":         {{Question: "2", Options: []string{"1"}}},
		"in words":             {{Question: "1", Words: "Ask the security team."}},
		"an option with words": {{Question: "1", Options: []string{"1"}, Words: "for the public API"}},
		"nothing":              nil,
	} {
		if err := decision.CheckAnswers(asked(), answers); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, tc := range map[string]struct {
		answers []decision.Answer
		want    string
	}{
		"a question nobody asked": {[]decision.Answer{{Question: "3", Options: []string{"1"}}}, `answers[0].question is "3"`},
		"another's option":        {[]decision.Answer{{Question: "1", Options: []string{"3"}}}, `question "1" does not offer`},
		"two of one":              {[]decision.Answer{{Question: "1", Options: []string{"1", "2"}}}, `question "1" takes one`},
		"one option twice":        {[]decision.Answer{{Question: "2", Options: []string{"1", "1"}}}, `names "1" twice`},
		"answered twice":          {[]decision.Answer{{Question: "2", Options: []string{"1"}}, {Question: "2", Words: "x"}}, "answer each once"},
		"saying nothing":          {[]decision.Answer{{Question: "2", Words: " "}}, "says nothing"},
	} {
		err := decision.CheckAnswers(asked(), tc.answers)
		if !errors.Is(err, decision.ErrInvalid) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s is refused as %v, want %q", name, err, tc.want)
		}
	}
}

// SEVERAL ANSWERS READ IN A LINE, in the order they were asked and by the labels a person
// chose from, never by an id.
//
// Mutation: follow the answers' order, or give an option by its id, or drop the words said
// beside one, and this is red.
func TestSeveralAnswersReadInALine(t *testing.T) {
	t.Parallel()
	for want, answers := range map[string][]decision.Answer{
		"Passwords; Web, Mobile: the web one alone": {
			{Question: "2", Options: []string{"1", "3"}, Words: "the web one alone"}, {Question: "1", Options: []string{"2"}}},
		"Ask the security team.": {{Question: "1", Words: "Ask the security team."}},
		"":                       nil,
	} {
		if got := decision.Gist(asked(), answers); got != want {
			t.Errorf("%+v reads %q, want %q", answers, got, want)
		}
	}
}
