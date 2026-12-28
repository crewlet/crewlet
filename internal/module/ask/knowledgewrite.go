package ask

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/module"
)

const (
	// writeWithin bounds a page that is written or taken away: a look at it, the change,
	// and a request for its labels.
	writeWithin = time.Minute

	// MostWritten is how many bytes a page may say that is written, as Doclet has it.
	MostWritten = 512 << 10

	// MostLabels is how many labels it is given.
	MostLabels = 20
)

// KnowledgeWriteQuestion has a page written with the company's account: a new one, or the
// one with this id as it was at Version.
type KnowledgeWriteQuestion struct {
	Question
	ID      string `json:"id,omitempty"`
	Version string `json:"version,omitempty"`

	// Space is the key of the space that a new page is made in, and Under the id of the one
	// it goes under, empty for none. NEITHER IS SAID OF A PAGE THAT IS THERE: where it
	// stands is up to whoever moved it.
	Space string `json:"space,omitempty"`
	Under string `json:"under,omitempty"`

	Title string `json:"title"`

	// Text is what it says from now on, as Markdown.
	Text string `json:"text"`

	// Labels are added to those it has, and none is taken away.
	Labels []string `json:"labels,omitempty"`
}

// KnowledgeWriteAnswer is the page as it is now.
type KnowledgeWriteAnswer struct {
	ID      string `json:"id,omitempty"`
	Version string `json:"version,omitempty"`
	URL     string `json:"url,omitempty"`

	// Labels are those of the question's that the page has now, and none at an app without
	// labels.
	Labels []string `json:"labels,omitempty"`

	// NotMade is [NotMadeMoved] where somebody saved the page since Version, and nothing was
	// written.
	NotMade NotMade  `json:"not_made,omitempty"`
	Refused *Refused `json:"refused,omitempty"`

	of KnowledgeWriteQuestion
}

// KnowledgeDeleteQuestion has a page taken away with the company's account, to the app's
// trash where it has one.
type KnowledgeDeleteQuestion struct {
	Question
	ID string `json:"id"`
}

// KnowledgeDeleteAnswer says nothing where the page is there no more, whoever took it away.
type KnowledgeDeleteAnswer struct {
	Refused *Refused `json:"refused,omitempty"`
}

// PageDraft is a page to be written: the one with ID, as it was at Version, or without them
// a new one in Space.
type PageDraft struct {
	ID, Version  string
	Space, Under string
	Title, Text  string
	Labels       []string
}

// WrittenPage is it as it was written.
type WrittenPage struct {
	ID, Version, URL string

	// Labels are those of the draft's that it has.
	Labels []string
}

var (
	// ErrPageMoved is a page that somebody saved since it was read: nothing was written.
	ErrPageMoved = errors.New("somebody saved the page since it was read")

	// ErrAgentsAlone is a module that has no account of the company's to write with.
	ErrAgentsAlone = errors.New("the module signs in as the agents alone, so nothing can be written for the company")
)

// Writes is nil where the company's own account can write pages, and [ErrAgentsAlone] where
// there is none.
func (a *Asker) Writes() error {
	if a.Definition.Program.AsAgents {
		return ErrAgentsAlone
	}
	return nil
}

// WritePage has the program write a page. An [Unfinished] may have written it.
func (a *Asker) WritePage(ctx context.Context, page PageDraft) (WrittenPage, error) {
	switch {
	case len(page.Text) > MostWritten:
		return WrittenPage{}, fmt.Errorf("the page has %d bytes, and %d is the most", len(page.Text), MostWritten)
	case len(page.Labels) > MostLabels:
		return WrittenPage{}, fmt.Errorf("the page has %d labels, and %d is the most", len(page.Labels), MostLabels)
	}
	question := KnowledgeWriteQuestion{ID: page.ID, Version: page.Version, Title: page.Title, Text: page.Text, Labels: page.Labels}
	if page.ID == "" {
		question.Space, question.Under = page.Space, page.Under
	}
	answer := &KnowledgeWriteAnswer{of: question}
	if err := a.writes(ctx, DoWritePage, func(asked Question) asks { question.Question = asked; return question }, answer); err != nil {
		return WrittenPage{}, err
	}
	switch {
	case answer.Refused != nil:
		return WrittenPage{}, answer.Refused
	case answer.NotMade != "":
		return WrittenPage{}, ErrPageMoved
	}
	return WrittenPage{ID: answer.ID, Version: answer.Version, URL: answer.URL, Labels: answer.Labels}, nil
}

// DeletePage has the program take a page away. One that is gone already is no error.
func (a *Asker) DeletePage(ctx context.Context, id string) error {
	answer := &KnowledgeDeleteAnswer{}
	err := a.writes(ctx, DoDeletePage, func(asked Question) asks { return KnowledgeDeleteQuestion{asked, id} }, answer)
	if err == nil && answer.Refused != nil {
		return answer.Refused
	}
	return err
}

// writes asks a question that changes the wiki, which nothing but the company's account
// signs for.
func (a *Asker) writes(ctx context.Context, do Do, whole func(Question) asks, answer answers) error {
	if err := a.Writes(); err != nil {
		return err
	}
	asked, err := a.question(ctx, do, writeWithin)
	if err != nil {
		return err
	}
	return a.ask(ctx, do, allowed{writes: true, within: writeWithin}, whole(asked), answer)
}

func (k *KnowledgeWriteAnswer) judge(*module.Definition) error {
	k.URL = link(k.URL)
	switch {
	case k.Refused != nil:
		return k.Refused.judge()
	case k.NotMade == NotMadeMoved && k.of.ID == "":
		return errors.New("has a new page moved, which nobody can have saved")
	case k.NotMade == NotMadeMoved:
		return nil
	case k.NotMade != "":
		return fmt.Errorf("has a page not made that is %q: say moved, or refuse it", Said(string(k.NotMade)))
	case !isWord(k.ID):
		return errors.New("does not say the id of the page")
	case k.of.ID != "" && k.ID != k.of.ID:
		// A SECOND PAGE OF THE SAME TITLE, which every later run would refuse.
		return fmt.Errorf("has written the page %s, and was asked for %s", k.ID, k.of.ID)
	case k.Version != "" && !isWord(k.Version):
		return errors.New("has a version of the page that is no word")
	}
	for i, label := range k.Labels {
		at := slices.IndexFunc(k.of.Labels, func(asked string) bool { return strings.EqualFold(asked, label) })
		if at < 0 {
			return fmt.Errorf("has the label %q, which was not asked for", Said(label))
		}
		k.Labels[i] = k.of.Labels[at]
	}
	return nil
}

func (k *KnowledgeDeleteAnswer) judge(*module.Definition) error {
	if k.Refused != nil {
		return k.Refused.judge()
	}
	return nil
}
