package sandbox

import (
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/redact"
)

// A RUN MAY ASK SEVERAL QUESTIONS AT ONCE through its harness ([PromptQuestions]),
// each with options of its own. They ride the row as [PendingRun.Questions], where a
// decision would, never beside one. Their answers travel with a person's words: sealed
// onto the row ([AnswerWords.Answers]), announced ([types.ExecutorAnswered]), and told
// the run by each question's number.

// AskedText is what run asked, as it is read back to it: its question, and beneath one
// that stands for several, each of them by its number.
func (r PendingRun) AskedText() string {
	if len(r.Questions) < 2 {
		return r.Question
	}
	var b strings.Builder
	b.WriteString(r.Question + "\n")
	for i, q := range r.Questions {
		fmt.Fprintf(&b, "\n%d. %s", i+1, q.Question)
	}
	return b.String()
}

// AnswerText is the answer the run reads, from what a person gave its question: the
// option chosen, or the answers to its several, and their own words. What the question
// does not offer is an error, because the run would be told it was chosen something
// nobody offered.
func (r PendingRun) AnswerText(choice string, answers []decision.Answer, words string) (string, error) {
	words = strings.TrimSpace(words)
	if len(r.Questions) == 0 {
		return r.choiceText(choice, answers, words)
	}
	if choice != "" {
		return "", decision.Refuse("choice is %q, and this run's questions are answered in `answers`, each by its id",
			choice)
	}
	if err := decision.CheckAnswers(r.Questions, answers); err != nil {
		return "", err
	}
	// WORDS ALONE STAND AS THEY ARE: they answer the lot, and may be a chat reply's,
	// which its reader is told are its sender's.
	if len(answers) == 0 {
		return words, nil
	}
	if len(r.Questions) == 1 {
		return paragraphs(chosenText(r.Questions[0], answers[0]), answers[0].Words, words), nil
	}
	list := make([]string, len(r.Questions))
	for i, q := range r.Questions {
		list[i] = fmt.Sprintf("%d. Not answered", i+1)
		at := slices.IndexFunc(answers, func(a decision.Answer) bool { return a.Question == q.ID })
		if at < 0 {
			continue
		}
		said := paragraphs(chosenText(q, answers[at]), answers[at].Words)
		list[i] = fmt.Sprintf("%d. %s", i+1, strings.ReplaceAll(said, "\n", "\n   "))
	}
	return paragraphs(fmt.Sprintf("%d of %d questions.", len(answers), len(r.Questions)),
		strings.Join(list, "\n"), words), nil
}

// answered is [PendingRun.AnswerText] in two where r asks for an approval ([PendingRun.AsksApproval]): what a
// person chose of it, in the engine's words, and the words that are their own. THE CHOICE DECIDES WHAT WAS PUT
// TO THEM AND SAYS NOTHING ELSE TO THE RUN, so nobody may read it as a word of theirs. Of what the run asked
// itself it says the choice among them.
func (r PendingRun) answered(choice string, answers []decision.Answer, words string) (chosen, own string, err error) {
	if !r.AsksApproval() {
		own, err = r.AnswerText(choice, answers, words)
		return "", own, err
	}
	chosen, err = r.AnswerText(choice, answers, "")
	return chosen, strings.TrimSpace(words), err
}

// choiceText is [PendingRun.AnswerText] for the one question a run asked.
func (r PendingRun) choiceText(choice string, answers []decision.Answer, words string) (string, error) {
	switch {
	case len(answers) > 0:
		return "", decision.Refuse("answers names a question, and this run asked one alone: answer it with " +
			"`choice`, `answer` or both")
	case choice == "":
		return words, nil
	case r.Decision == nil:
		return "", decision.Refuse("choice is %q, and the question offered no options to choose from; answer it "+
			"in words", choice)
	}
	if err := r.Decision.CheckChoice(choice); err != nil {
		return "", err
	}
	option, _ := r.Decision.Option(choice)
	// THE LABEL THE RUN WROTE, and the id it reasoned with, where it wrote that too: a
	// harness's own question names its options by their words alone.
	chosen := fmt.Sprintf("Chosen option: %s (`%s`).", option.Label, option.ID)
	if r.HarnessPrompt != nil && r.HarnessPrompt.Kind == PromptQuestions {
		chosen = "Chosen option: " + option.Label
	}
	return paragraphs(chosen, words), nil
}

// chosenText is the options a chose of q, by their labels, "" for none.
func chosenText(q decision.Question, a decision.Answer) string {
	labels := make([]string, len(a.Options))
	for i, id := range a.Options {
		option, _ := q.Option(id)
		labels[i] = option.Label
	}
	switch len(labels) {
	case 0:
		return ""
	case 1:
		return "Chosen option: " + labels[0]
	}
	return "Chosen options: " + strings.Join(labels, "; ")
}

// paragraphs is each of texts that says something, a blank line between them.
func paragraphs(texts ...string) string {
	said := texts[:0:0]
	for _, text := range texts {
		if text = strings.TrimSpace(text); text != "" {
			said = append(said, text)
		}
	}
	return strings.Join(said, "\n\n")
}

// SaidBytes is what an answer says in its giver's own words, trimmed: what
// [MaxAnswerTextBytes] bounds.
func SaidBytes(words string, answers []decision.Answer) int {
	n := len(strings.TrimSpace(words))
	for _, a := range answers {
		n += len(strings.TrimSpace(a.Words))
	}
	return n
}

// redactedAnswers is answers with every secret in their words replaced by its marker,
// trimmed, a copy: redacted where they are recorded, as a chat reply is.
func redactedAnswers(answers []decision.Answer) []decision.Answer {
	out := slices.Clone(answers)
	for i := range out {
		out[i].Words = redact.Secrets(strings.TrimSpace(out[i].Words))
	}
	return out
}

// chosenAlone is answers without their words, for a record that must not carry them.
func chosenAlone(answers []decision.Answer) []decision.Answer {
	out := slices.Clone(answers)
	for i := range out {
		out[i].Words = ""
	}
	return out
}

// redactedOptions is options with every secret in their texts replaced by its marker,
// a copy.
func redactedOptions(options []decision.Option) []decision.Option {
	out := make([]decision.Option, len(options))
	for i, option := range options {
		option.Label, option.Detail = redact.Secrets(option.Label), redact.Secrets(option.Detail)
		out[i] = option
	}
	return out
}

// redactedQuestions is questions with every secret in their texts replaced by its
// marker, a copy, nil for none.
func redactedQuestions(questions []decision.Question) []decision.Question {
	out := slices.Clone(questions)
	for i, q := range out {
		q.Header, q.Question = redact.Secrets(q.Header), redact.Secrets(q.Question)
		q.Options = redactedOptions(q.Options)
		out[i] = q
	}
	return out
}
