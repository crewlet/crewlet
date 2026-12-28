package harnessprompt

import (
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/words"
)

// wordQuestions is what an agent asks through its harness as a person is asked it: one
// question that takes one option as the decision it is, and any other call as its
// questions, named in a line. refusal names every text too long to show them.
func wordQuestions(asked sandbox.PromptAsked, evidence []decision.Evidence) (ask sandbox.Ask, refusal string) {
	ask.Context = previews(asked)
	if found := tooLong(asked.Questions, len(ask.Context)); len(found) > 0 {
		return sandbox.Ask{}, "Nobody was asked, since a person is shown what you ask whole and it is too long: " +
			strings.Join(found, "; ") + ". Shorten that and ask again."
	}
	if err := decision.ValidateQuestionsAt("", asked.Questions); err != nil {
		return sandbox.Ask{}, "Nobody was asked, since nobody could answer it: " + err.Error() + ". Ask it again " +
			"with that put right."
	}
	if first := asked.Questions[0]; len(asked.Questions) == 1 && !first.Multiple {
		ask.Question = first.Question
		ask.Decision = &decision.Decision{Question: first.Question, Options: first.Options, Evidence: evidence,
			Role: decision.RoleApprover}
		if len(first.Recommended) == 1 {
			ask.Decision.Recommended = first.Recommended[0]
		}
		return ask, ""
	}
	ask.Question, ask.Questions = naming(asked.Questions), asked.Questions
	return ask, ""
}

// naming is questions in the one line a person reads first: the only one itself, or
// how many there are and what each is about.
func naming(questions []decision.Question) string {
	if len(questions) == 1 {
		return questions[0].Question
	}
	count := words.Count(len(questions), "question", "questions")
	headers := make([]string, len(questions))
	for i, q := range questions {
		if headers[i] = strings.TrimSpace(q.Header); headers[i] == "" {
			return decision.FittingQuestion(count+", the first: "+questions[0].Question, count)
		}
	}
	return decision.FittingQuestion(count+": "+strings.Join(headers, ", "), count)
}

// tooLong is every text of questions past what a person is shown of it, and their
// previews, of beside bytes together, each named as the agent wrote it.
func tooLong(questions []decision.Question, beside int) []string {
	var found []string
	check := func(what string, n, limit int) {
		if n > limit {
			found = append(found, fmt.Sprintf("%s: %d bytes, of at most %d", what, n, limit))
		}
	}
	for i, q := range questions {
		check(fmt.Sprintf("question %d", i+1), len(q.Question), decision.MaxQuestion)
		check(fmt.Sprintf("the header of question %d", i+1), len(q.Header), decision.MaxHeader)
		for n, option := range q.Options {
			of := fmt.Sprintf(" of option %d of question %d", n+1, i+1)
			check("the label"+of, len(option.Label), decision.MaxOptionLabel)
			check("the description"+of, len(option.Detail), decision.MaxOptionDetail)
		}
	}
	check("the previews together", beside, besideBytes)
	return found
}

// previews is what an agent shows beside its options, each under the label of the
// option it shows, and its question's number where there are several; "" for none.
func previews(asked sandbox.PromptAsked) string {
	shown := make([]string, len(asked.Previews))
	for i, p := range asked.Previews {
		label := words.Inert(asked.Questions[p.Question].Options[p.Option].Label)
		if len(asked.Questions) > 1 {
			label = fmt.Sprintf("Question %d, %s", p.Question+1, label)
		}
		shown[i] = "**" + label + "**\n\n" + words.CodeBlock(p.Shows)
	}
	return strings.Join(shown, "\n\n")
}
