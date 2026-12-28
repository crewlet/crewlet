package decision

import (
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/words"
)

// SEVERAL QUESTIONS AT ONCE (the package doc): each one's options are a decision's,
// held to the same caps, and its answer names them by id.

// The caps of several questions. Each is refused, never cut, as a decision's are.
const (
	// MaxQuestions is what a person answers in one sitting, and what the harnesses
	// that ask several at once put in one call.
	MaxQuestions = 4

	// MaxHeader is a word or two in front of a question.
	MaxHeader = 40
)

// Question is one of several questions put to a person at once.
type Question struct {
	// ID is what its answer names it by ([Answer.Question]), written as an
	// option's id is.
	ID string `json:"id"`

	// Header names it in a word or two, "" for none.
	Header string `json:"header,omitempty" untrusted:"name"`

	// Question is what is asked, in one sentence.
	Question string `json:"question" untrusted:"name"`

	// Options are the choices, in the order the asker put them, and Multiple lets
	// several of them be chosen.
	Options  []Option `json:"options"`
	Multiple bool     `json:"multiple"`

	// Recommended is the options the asker would choose, by id, empty where it has
	// no view: one at most, unless several may be chosen.
	Recommended []string `json:"recommended,omitempty"`
}

// Answer is what a person gave one of several questions: the options they chose,
// by id, and their own words. Either may be empty, never both.
type Answer struct {
	Question string   `json:"question"`
	Options  []string `json:"options,omitempty"`
	Words    string   `json:"words,omitempty" untrusted:"fence"`
}

// Option is the option of q with this id, or false.
func (q Question) Option(id string) (Option, bool) { return Decision{Options: q.Options}.Option(id) }

// Gist is answers to questions in a line, for a list that shows one answer beside
// another: what was chosen of each by its label, or said, in the order they were asked.
func Gist(questions []Question, answers []Answer) string {
	var gist []string
	for _, q := range questions {
		for _, a := range answers {
			if a.Question != q.ID {
				continue
			}
			labels := make([]string, len(a.Options))
			for i, id := range a.Options {
				option, _ := q.Option(id)
				labels[i] = option.Label
			}
			said := []string{strings.Join(labels, ", "), a.Words}
			gist = append(gist, strings.Join(slices.DeleteFunc(said, func(s string) bool { return s == "" }), ": "))
		}
	}
	return strings.Join(gist, "; ")
}

// ValidateQuestionsAt is the whole structural contract of several questions, every
// fault at once, each named under prefix ([Decision.ValidateAt]).
func ValidateQuestionsAt(prefix string, questions []Question) error {
	var found []error
	note := func(err error) {
		if err != nil {
			found = append(found, err)
		}
	}
	switch n := len(questions); {
	case n == 0:
		note(invalid("%squestions is empty", prefix))
	case n > MaxQuestions:
		note(invalid("%squestions holds %d and the maximum is %d: ask what the rest depends on first",
			prefix, n, MaxQuestions))
	}
	seen := make(map[string]bool, len(questions))
	for i, q := range questions {
		field := fmt.Sprintf("%squestions[%d]", prefix, i)
		switch {
		case !optionIDPattern().MatchString(q.ID):
			note(invalid("%s.id is %q and must be 1 to 32 of a-z, 0-9, `_` and `-`: its answer names it by it",
				field, q.ID))
		case seen[q.ID]:
			note(invalid("%s.id %q names two questions: an answer naming it would answer both", field, q.ID))
		}
		seen[q.ID] = true
		note(CheckText(field+".header", q.Header, MaxHeader, false))
		note(CheckText(field+".question", q.Question, MaxQuestion, true))
		found = append(found, optionFaults(field+".", q.Options)...)
		for _, id := range q.Recommended {
			if _, ok := q.Option(id); !ok {
				note(invalid("%s.recommended names %q, which is not one of its options (%s)", field, id,
					words.Or(Decision{Options: q.Options}.OptionIDs())))
			}
		}
		if len(q.Recommended) > 1 && !q.Multiple {
			note(invalid("%s.recommended names %d options, and one alone may be chosen", field, len(q.Recommended)))
		}
	}
	return Join(found)
}

// CheckAnswers is the check that answers answer questions: each names one of them,
// once, by options it offers and by as many as it takes, or in words. A QUESTION MAY
// GO UNANSWERED, since a person answers what they can; the asker is told which.
func CheckAnswers(questions []Question, answers []Answer) error {
	var found []error
	ids := make([]string, len(questions))
	for i, q := range questions {
		ids[i] = q.ID
	}
	seen := make(map[string]bool, len(answers))
	for i, a := range answers {
		field := fmt.Sprintf("answers[%d]", i)
		at := slices.IndexFunc(questions, func(q Question) bool { return q.ID == a.Question })
		if at < 0 {
			found = append(found, invalid("%s.question is %q, which was not asked: the questions are %s", field,
				a.Question, words.Or(ids)))
			continue
		}
		q := questions[at]
		if seen[q.ID] {
			found = append(found, invalid("%s answers question %q again: answer each once", field, q.ID))
		}
		seen[q.ID] = true
		for n, id := range a.Options {
			if _, ok := q.Option(id); !ok {
				found = append(found, invalid("%s.options names %q, which question %q does not offer: it offers %s",
					field, id, q.ID, words.Or(Decision{Options: q.Options}.OptionIDs())))
			} else if slices.Contains(a.Options[:n], id) {
				found = append(found, invalid("%s.options names %q twice", field, id))
			}
		}
		switch {
		case len(a.Options) > 1 && !q.Multiple:
			found = append(found, invalid("%s.options names %d options, and question %q takes one", field,
				len(a.Options), q.ID))
		case len(a.Options) == 0 && strings.TrimSpace(a.Words) == "":
			found = append(found, invalid("%s chooses no option of question %q and says nothing: leave out a "+
				"question you have no answer to", field, q.ID))
		}
	}
	return Join(found)
}
