package ask

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/unseen"
)

const (
	// drawWithin bounds writing a text, which a person watches as they type.
	drawWithin = 10 * time.Second

	// maxDrawn is the most bytes of one. A CloudFormation template that is given with the
	// command, as AWS's setup is, may have 51,200.
	maxDrawn = 64 << 10
)

// DrawQuestion asks for the text that a person runs at the vendor ([module.Run]). Its
// [Question.Company] has only what the definition says the text is written from.
type DrawQuestion struct {
	Question

	// Setting is the one that the text's last line answers.
	Setting string `json:"setting"`
}

// DrawAnswer is the text, or why there is none yet.
type DrawAnswer struct {
	Text string `json:"text,omitempty" untrusted:"fence"`

	// Refused says what a person has to do first, as to answer something else in the form.
	Refused *Refused `json:"refused,omitempty"`
}

func (d *DrawAnswer) judge(*module.Definition) error {
	switch {
	case (d.Text == "") == (d.Refused == nil):
		return errors.New("has neither a text nor why there is none, or both")
	case d.Refused != nil:
		return d.Refused.judge()
	case len(d.Text) > maxDrawn:
		return fmt.Errorf("has a text of %d bytes, and %d is the most", len(d.Text), maxDrawn)
	case unseen.ConcealsInCode(d.Text):
		// A PERSON RUNS IT ON SIGHT, so nothing in it may be out of sight: the rule of a command that one approves.
		return errors.New("has a text with a character nobody can see, or a blank that is no space")
	}
	return nil
}

// Draw has the program write the text of s, from what the form holds now. It may send no
// request: the text follows what is typed, and none of that is saved or agreed to yet.
func (a *Asker) Draw(ctx context.Context, s *module.Setting) (*DrawAnswer, error) {
	asked, err := a.question(ctx, DoDraw, drawWithin)
	if err != nil {
		return nil, err
	}
	maps.DeleteFunc(asked.Company, func(place string, _ any) bool {
		name, _, _ := strings.Cut(place, ".")
		return name != s.Run.Key && !slices.Contains(s.Run.From, name)
	})
	answer := &DrawAnswer{}
	return answer, a.ask(ctx, DoDraw, allowed{within: drawWithin, silent: true}, DrawQuestion{Question: asked, Setting: s.Name}, answer)
}
