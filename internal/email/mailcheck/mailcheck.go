package mailcheck

import (
	"context"
	"errors"
	"slices"

	"github.com/crewlet/crewlet/internal/email"
)

// ErrNoWord is a model that answered, and with none of the words it was offered. An [Ask]
// whose model gave no answer at all returns it too. Any other error of an Ask is a model
// that nobody could ask now.
var ErrNoWord = errors.New("the check gave no word")

// Tool is the one call a model answers a [Question] by, so the prompts name it. It takes
// `word`, one of [Question.Words], and `quote`, the sentence that the model objects to.
const Tool = "submit_check"

// Question is one question to one model. System and User are all that it is told.
type Question struct {
	System, User string
	// Words are the answers it is offered. Any other one is no answer.
	Words []email.Word
	// Second is whether the company's second model is asked, and not its first.
	Second bool
	// New is whether it is about a writer no agent has answered yet, whose question never
	// takes the last free slot.
	New bool
}

// Answer is what a model said to a [Question].
type Answer struct {
	// Look is who answered, and the word. Its Prompt is set here and not by the [Ask].
	Look email.Look
	// Quote is the sentence that the model objects to, in the model's own spelling.
	Quote string `untrusted:"fence"`
}

// Ask puts a question to the model it is meant for. It hands over what the model said as it
// is: whether that is an answer is judged here.
type Ask func(ctx context.Context, q Question) (Answer, error)

// put asks one question of the prompt called version. THE ONE PLACE WHERE AN ANSWER BECOMES
// A WORD: with an error, or with anything the question did not offer, the look has none.
func put(ctx context.Context, ask Ask, q Question, version string) (Answer, error) {
	a, err := ask(ctx, q)
	a.Look.Prompt = version
	if err == nil && !slices.Contains(q.Words, a.Look.Word) {
		err = ErrNoWord
	}
	if err != nil {
		a.Look.Word = ""
		return a, err
	}
	return a, nil
}
