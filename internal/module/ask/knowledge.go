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
	// searchWithin bounds a search, which the agent that asked waits for in its turn.
	searchWithin = 30 * time.Second

	// pagesWithin bounds a list of pages, and a read of some.
	pagesWithin = time.Minute
)

const (
	// MostFound is how many pages a search is asked for at most: what an agent is shown,
	// and some more for those that the engine leaves out.
	MostFound = 15

	// MostPages is how many a space of tool skills may have, which is some ten times the
	// largest catalogue anybody has written. A list of more is not taken: a skill that is
	// missing from it would be taken from every agent.
	MostPages = 1000

	// pagesAtOnce is how many pages one question reads. What an answer may be holds as many
	// of [MostText].
	pagesAtOnce = 20

	// MostText is how many bytes of a page are read: twice a skill's own bound
	// ([skills.MaxBytes]).
	MostText = 64 << 10

	// titlesAtOnce is how many titles one question looks for: a page and the one it goes
	// under are two.
	titlesAtOnce = 50
)

// KnowledgeSearchQuestion asks for the pages that a text is best found in.
type KnowledgeSearchQuestion struct {
	Question

	// Agent is whose account searches, and absent for the company's. Agents are those to
	// look as then, for a program that does ([module.Program.AsAgents]).
	Agent  *Agent  `json:"agent,omitempty"`
	Agents []Agent `json:"agents,omitempty"`

	Text string `json:"text"`

	// Within are the keys of the spaces to search, in capital letters. Absent is every one
	// that the agent's account can read, which is asked of nobody else's.
	Within []string `json:"within,omitempty"`

	// Most is how many pages are handed over.
	Most int `json:"most"`
}

// KnowledgeSearchAnswer is them, the best first.
type KnowledgeSearchAnswer struct {
	Pages []FoundPage `json:"pages"`

	// Refused is that the account that searched may not.
	Refused *Refused `json:"refused,omitempty"`

	most int
}

// FoundPage is one page that a search found.
type FoundPage struct {
	ID string `json:"id"`

	// Space is the key of the space it is in, or the app's own word for one that the company
	// has no key for.
	Space string `json:"space,omitempty" untrusted:"name"`

	Title string `json:"title" untrusted:"name"`
	URL   string `json:"url,omitempty" untrusted:"name"`

	// Text is what it says, or the part that the app shows. Left out where that costs a
	// request for each page.
	Text string `json:"text,omitempty" untrusted:"fence"`

	// Above are the titles of the pages it is under, the outermost first.
	Above []string `json:"above,omitempty" untrusted:"name"`
}

// KnowledgePagesQuestion asks for every page of a space, without their texts: an answer has
// no room for those of a large one.
type KnowledgePagesQuestion struct {
	Question
	Agents []Agent `json:"agents,omitempty"`

	// Space is its key, in capital letters.
	Space string `json:"space"`

	// Titles asks for those alone that have one of these, in any case, and Label for those
	// that carry it. Never both.
	Titles []string `json:"titles,omitempty"`
	Label  string   `json:"label,omitempty"`
}

// KnowledgePagesAnswer is all of them, or that they are more than [MostPages].
type KnowledgePagesAnswer struct {
	Pages   []ListedPage `json:"pages"`
	Over    bool         `json:"over,omitempty"`
	Refused *Refused     `json:"refused,omitempty"`

	titles []string
}

// ListedPage is one page of a space.
type ListedPage struct {
	ID    string `json:"id"`
	Title string `json:"title,omitempty" untrusted:"name"`

	// Version is any text that is another one after every edit of the page's title or text.
	// Left out where the app can't promise that, and the page is then read each time.
	Version string `json:"version,omitempty"`
}

// KnowledgeReadQuestion asks for what these pages say, each up to Most bytes.
type KnowledgeReadQuestion struct {
	Question
	Agents []Agent  `json:"agents,omitempty"`
	IDs    []string `json:"ids"`
	Most   int      `json:"most"`
}

// KnowledgeReadAnswer is every one of them.
type KnowledgeReadAnswer struct {
	Pages   []WikiPage `json:"pages"`
	Refused *Refused   `json:"refused,omitempty"`

	of []string
}

// WikiPage is a page as it is now.
type WikiPage struct {
	ID      string `json:"id"`
	Space   string `json:"space,omitempty" untrusted:"name"`
	Title   string `json:"title,omitempty" untrusted:"name"`
	Version string `json:"version,omitempty"`

	// Text is what it says, as Markdown.
	Text string `json:"text,omitempty" untrusted:"fence"`

	// Gone is that it is there no more, or in the trash, and Over that it says more than
	// was asked for, so that its text is left out.
	Gone bool `json:"gone,omitempty"`
	Over bool `json:"over,omitempty"`
}

// PageSearch is what to look for, as whom, and where.
type PageSearch struct {
	// Agent is whose account searches, empty for the company's.
	Agent  string
	Text   string
	Within []string
	Most   int
}

// SearchPages has the program search the company's wiki. An account that may not is a
// [*Refused].
func (a *Asker) SearchPages(ctx context.Context, s PageSearch) ([]FoundPage, error) {
	may, as, _, err := a.searches(ctx, s.Agent)
	if err != nil {
		return nil, err
	}
	asked, err := a.question(ctx, DoSearchPages, searchWithin)
	if err != nil {
		return nil, err
	}
	question := KnowledgeSearchQuestion{Question: asked, Text: s.Text, Within: s.Within, Most: min(s.Most, MostFound)}
	if s.Agent != "" {
		question.Agent = &as[0]
	} else {
		question.Agents = as
	}
	answer := &KnowledgeSearchAnswer{most: question.Most}
	if err := a.ask(ctx, DoSearchPages, may, question, answer); err != nil {
		return nil, err
	}
	if answer.Refused != nil {
		return nil, answer.Refused
	}
	return answer.Pages, nil
}

// searches is as whom a search is made: AS ONE AGENT ALONE, or what the company's account
// reads would be told to an agent that may not, and where none is named as the program looks
// at anything.
func (a *Asker) searches(ctx context.Context, agent string) (may allowed, as []Agent, all bool, err error) {
	if agent == "" {
		return a.looks(ctx, searchWithin)
	}
	who, err := a.agent(ctx, agent)
	return allowed{agents: []string{agent}, alone: true, within: searchWithin}, []Agent{who}, true, err
}

// ErrManyPages is a space with more pages than [MostPages].
var ErrManyPages = fmt.Errorf("it has more than %d pages", MostPages)

// Pages has the program list every page of a space.
func (a *Asker) Pages(ctx context.Context, space string) ([]ListedPage, error) {
	return a.pages(ctx, KnowledgePagesQuestion{Space: space})
}

// PagesTitled has it list those of a space with one of these titles, in any case. A wiki may
// have more than one of the same.
func (a *Asker) PagesTitled(ctx context.Context, space string, titles ...string) ([]ListedPage, error) {
	if len(titles) == 0 || len(titles) > titlesAtOnce {
		return nil, fmt.Errorf("ask: %d titles to look for, and one question takes 1 to %d", len(titles), titlesAtOnce)
	}
	return a.pages(ctx, KnowledgePagesQuestion{Space: space, Titles: titles})
}

// PagesLabelled has it list those of a space that carry a label.
func (a *Asker) PagesLabelled(ctx context.Context, space, label string) ([]ListedPage, error) {
	return a.pages(ctx, KnowledgePagesQuestion{Space: space, Label: label})
}

func (a *Asker) pages(ctx context.Context, question KnowledgePagesQuestion) ([]ListedPage, error) {
	may, as, _, err := a.looks(ctx, pagesWithin)
	if err != nil {
		return nil, err
	}
	asked, err := a.question(ctx, DoListPages, pagesWithin)
	if err != nil {
		return nil, err
	}
	question.Question, question.Agents = asked, as
	answer := &KnowledgePagesAnswer{titles: question.Titles}
	if err := a.ask(ctx, DoListPages, may, question, answer); err != nil {
		return nil, err
	}
	switch {
	case answer.Refused != nil:
		return nil, answer.Refused
	case answer.Over:
		return nil, ErrManyPages
	}
	return answer.Pages, nil
}

// ReadPages has the program read these pages, and answers them in the order of their ids.
func (a *Asker) ReadPages(ctx context.Context, ids []string) ([]WikiPage, error) {
	out := make([]WikiPage, 0, len(ids))
	for some := range slices.Chunk(ids, pagesAtOnce) {
		may, as, _, err := a.looks(ctx, pagesWithin)
		if err != nil {
			return nil, err
		}
		asked, err := a.question(ctx, DoReadPages, pagesWithin)
		if err != nil {
			return nil, err
		}
		answer := &KnowledgeReadAnswer{of: some}
		question := KnowledgeReadQuestion{Question: asked, Agents: as, IDs: some, Most: MostText}
		if err := a.ask(ctx, DoReadPages, may, question, answer); err != nil {
			return nil, err
		}
		if answer.Refused != nil {
			return nil, answer.Refused
		}
		for _, id := range some {
			out = append(out, answer.Pages[slices.IndexFunc(answer.Pages, func(p WikiPage) bool { return p.ID == id })])
		}
	}
	return out, nil
}

func (k *KnowledgeSearchAnswer) judge(*module.Definition) error {
	switch {
	case k.Refused != nil:
		return k.Refused.judge()
	case k.Pages == nil:
		// ONE THAT SAYS NOTHING would tell an agent that nobody wrote anything down.
		return errors.New("has no pages: hand over those that were found, or none in an empty list")
	case len(k.Pages) > k.most:
		return fmt.Errorf("has more than the %d pages it was asked for", k.most)
	}
	for i := range k.Pages {
		p := &k.Pages[i]
		p.Title, p.Space, p.URL = said(p.Title, maxFact), said(p.Space, maxFact), link(p.URL)
		switch {
		case !isWord(p.ID):
			return errors.New("has a page without its id")
		case p.Title == "":
			return fmt.Errorf("has the page %s without a title", p.ID)
		case len(p.Text) > MostText:
			return fmt.Errorf("has the page %s with more than %d bytes of text: hand over its beginning", p.ID, MostText)
		case len(p.Above) > maxAbove:
			return fmt.Errorf("has the page %s under more than %d others", p.ID, maxAbove)
		}
		for i := range p.Above {
			p.Above[i] = said(p.Above[i], maxFact)
		}
	}
	return nil
}

// maxAbove is how deep a page may be, past what any wiki's people can find their way in.
const maxAbove = 50

func (k *KnowledgePagesAnswer) judge(*module.Definition) error {
	switch {
	case k.Refused != nil:
		return k.Refused.judge()
	case k.Over:
		return nil
	case k.Pages == nil:
		// ONE THAT SAYS NOTHING would take every tool skill from every agent.
		return errors.New("has no pages: list all that the space has, or none in an empty list")
	case len(k.Pages) > MostPages:
		return fmt.Errorf("lists more than %d pages: answer over", MostPages)
	}
	seen := make(map[string]bool, len(k.Pages))
	for i := range k.Pages {
		p := &k.Pages[i]
		p.Title = said(p.Title, maxFact)
		switch {
		case !isWord(p.ID):
			return errors.New("lists a page without its id")
		case seen[p.ID]:
			return fmt.Errorf("lists the page %s twice", p.ID)
		case p.Version != "" && !isWord(p.Version):
			return fmt.Errorf("has a version of the page %s that is no word", p.ID)
		case len(k.titles) > 0 && !slices.ContainsFunc(k.titles, func(t string) bool { return SameTitle(t, p.Title) }):
			// AN APP'S SEARCH FINDS WHAT IS LIKE IT TOO, and that one would be written over.
			return fmt.Errorf("lists the page %s, which has none of the titles it was asked for", p.ID)
		}
		seen[p.ID] = true
	}
	return nil
}

// SameTitle reports two titles that name one page: a wiki takes no two in a space that
// differ in nothing but case and the blanks around them.
func SameTitle(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

func (k *KnowledgeReadAnswer) judge(*module.Definition) error {
	if k.Refused != nil {
		return k.Refused.judge()
	}
	seen := make(map[string]bool, len(k.Pages))
	for i := range k.Pages {
		p := &k.Pages[i]
		p.Title = said(p.Title, maxFact)
		switch {
		case !slices.Contains(k.of, p.ID) || seen[p.ID]:
			return fmt.Errorf("has the page %q, which was not asked for, or is there twice", Said(p.ID))
		case p.Gone:
		case p.Space == "" || said(p.Space, maxFact) != p.Space:
			return fmt.Errorf("does not say in which space the page %s is", p.ID)
		case p.Version != "" && !isWord(p.Version):
			return fmt.Errorf("has a version of the page %s that is no word", p.ID)
		case len(p.Text) > MostText:
			return fmt.Errorf("has more than %d bytes of the page %s: answer over for it", MostText, p.ID)
		}
		seen[p.ID] = true
	}
	for _, id := range k.of {
		if !seen[id] {
			return fmt.Errorf("leaves out the page %s: say gone where it is there no more", id)
		}
	}
	return nil
}

// SpacesQuestion asks which of these spaces the wiki has, each by the key that the company
// wrote, in capital letters.
type SpacesQuestion struct {
	Question
	Keys   []string `json:"keys"`
	Agents []Agent  `json:"agents,omitempty"`
}

// SpacesAnswer is which of them it has.
type SpacesAnswer struct {
	// Spaces are their keys, in any case. One that is left out is not there, or not for
	// whoever the program looked as.
	Spaces  []string `json:"spaces"`
	Refused *Refused `json:"refused,omitempty"`

	of []string
}

func (s *SpacesAnswer) judge(*module.Definition) error {
	return judgeKeys("space", s.Spaces, s.of, s.Refused)
}

// LackingSpaces has the program say which of these spaces the wiki does not have, as
// [Asker.Lacking] does of a tracker's projects.
func (a *Asker) LackingSpaces(ctx context.Context, spaces []string) ([]string, error) {
	return a.lacking(ctx, spaces, func(may allowed, as []Agent, keys []string) ([]string, error) {
		asked, err := a.question(ctx, DoSpaces, keysWithin)
		if err != nil {
			return nil, err
		}
		answer := &SpacesAnswer{of: keys}
		if err := a.ask(ctx, DoSpaces, may, SpacesQuestion{Question: asked, Keys: keys, Agents: as}, answer); err != nil {
			return nil, err
		}
		if answer.Refused != nil {
			return nil, answer.Refused
		}
		return answer.Spaces, nil
	})
}
