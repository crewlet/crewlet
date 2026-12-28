package ask

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// shelf is a bench of the made-up wiki, which the company has a key to and Ada a token.
func shelf(t *testing.T, was, is string) *bench {
	t.Helper()
	if !strings.Contains(moduletest.Shelf, was) {
		t.Fatalf("the shelf has no %q", was)
	}
	b := benchOf(t, []byte(strings.Replace(moduletest.Shelf, was, is, 1)))
	b.stored["company.site"], b.stored["company.key"] = "acme", "the-key-of-the-company"
	return b
}

// TestASearchAsksForAFewPages holds one search to what an answer may be.
func TestASearchAsksForAFewPages(t *testing.T) {
	b := shelf(t, "", "")
	for most, want := range map[int]int{3: 3, MostFound + 1: MostFound} {
		var question KnowledgeSearchQuestion
		b.program["knowledge_search"] = func(_ context.Context, q asktest.Question) (any, error) {
			return map[string]any{"pages": []any{}}, q.Into(&question)
		}
		if _, err := b.SearchPages(t.Context(), PageSearch{Agent: "ada", Text: "deploy", Most: most}); err != nil || question.Most != want {
			t.Errorf("asked for %d, a program is asked for %d: %v", most, question.Most, err)
		}
	}
}

// A SEARCH IS SOMEBODY'S: an agent's own account decides what it finds, so nothing of the
// company's signs then, and one without an account is searched for with the company's.
func TestASearchSignsAsWhoeverItIsFor(t *testing.T) {
	const pages = "https://acme.shelf.example.com/search"
	for name, c := range map[string]struct {
		agent, ends, sent string
	}{
		"as an agent": {"ada", `"agent":{"handle":"ada","name":"Ada","short":"ada-fdee43","settings":{"token":true}},"text":"deploy","within":["ENG"],"most":3}`,
			"GET " + pages + " Bearer the-token-of-ada"},
		"as the company": {"", `"text":"deploy","within":["ENG"],"most":3}`, "GET " + pages + " Bearer the-key-of-the-company"},
	} {
		t.Run(name, func(t *testing.T) {
			b, asked := shelf(t, "", ""), ""
			var company, agent error
			b.program["knowledge_search"] = func(ctx context.Context, q asktest.Question) (any, error) {
				asked = string(q.Raw)
				_, company = q.Get(ctx, pages, "company")
				if c.agent != "" {
					_, agent = q.Get(ctx, pages, "agent")
				}
				return map[string]any{"pages": []any{}}, nil
			}
			if _, err := b.SearchPages(t.Context(), PageSearch{Agent: c.agent, Text: "deploy", Within: []string{"ENG"}, Most: 3}); err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(asked, c.ends) {
				t.Errorf("the question is\n%s\nand should end with\n%s", asked, c.ends)
			}
			if b.requests() != c.sent {
				t.Errorf("the wiki got %q, want %q", b.requests(), c.sent)
			}
			if c.agent == "" && company != nil || c.agent != "" && (agent != nil || company == nil ||
				!strings.Contains(company.Error(), "is about what this agent may see")) {
				t.Errorf("as the company it says %v, and as the agent %v", company, agent)
			}
		})
	}
}

// TestWhatASearchFinds holds what is shown of a page to one line where it is a name.
func TestWhatASearchFinds(t *testing.T) {
	b := shelf(t, "", "")
	b.answering(DoSearchPages, `{"pages":[
		{"id":"7","space":"ENG","title":" Deploy\nto staging ","url":"https://acme.shelf.example.com/ENG/7","text":"Run it.\nThen wait.","above":["Run\nbooks"]},
		{"id":"8","title":"Notes","url":"http://elsewhere.example.com"}]}`, nil)
	got, err := b.SearchPages(t.Context(), PageSearch{Agent: "ada", Text: "deploy", Most: 2})
	want := []FoundPage{
		{ID: "7", Space: "ENG", Title: "Deploy to staging", URL: "https://acme.shelf.example.com/ENG/7", Text: "Run it.\nThen wait.", Above: []string{"Run books"}},
		{ID: "8", Title: "Notes"},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("found\n%+v, %v\nwant\n%+v", got, err, want)
	}
	b.answering(DoSearchPages, `{"refused":{"said":"The token has ended."}}`, nil)
	_, err = b.SearchPages(t.Context(), PageSearch{Agent: "ada", Text: "deploy", Most: 2})
	if no, ok := errors.AsType[*Refused](err); !ok || no.Said != "The token has ended." {
		t.Errorf("an account that may not search is told apart by %v", err)
	}
}

// TestAWrongAnswerAboutPagesIsRefused names one answer for each rule. ONE THAT SAYS NOTHING
// IS NONE: an agent would be told that nobody wrote anything down, or lose its skills.
func TestAWrongAnswerAboutPagesIsRefused(t *testing.T) {
	const page = `{"id":"7","title":"Deploy"}`
	many := func(n int, one func(int) string) string {
		out := make([]string, n)
		for i := range out {
			out[i] = one(i)
		}
		return strings.Join(out, ",")
	}
	long := strings.Repeat("a", MostText+1)
	search := func(b *bench) error {
		_, err := b.SearchPages(t.Context(), PageSearch{Agent: "ada", Text: "deploy", Most: 2})
		return err
	}
	list := func(b *bench) error { _, err := b.Pages(t.Context(), "TS"); return err }
	read := func(b *bench) error { _, err := b.ReadPages(t.Context(), []string{"7", "8"}); return err }
	for name, c := range map[string]struct {
		do         Do
		ask        func(*bench) error
		said, want string
	}{
		"a search that says nothing":  {DoSearchPages, search, `{}`, "has no pages"},
		"more than was asked for":     {DoSearchPages, search, `{"pages":[` + page + `,` + page + `,` + page + `]}`, "more than the 2 pages"},
		"found without an id":         {DoSearchPages, search, `{"pages":[{"title":"Deploy"}]}`, "a page without its id"},
		"found without a title":       {DoSearchPages, search, `{"pages":[{"id":"7","title":" \n"}]}`, "the page 7 without a title"},
		"a whole book":                {DoSearchPages, search, `{"pages":[{"id":"7","title":"Deploy","text":"` + long + `"}]}`, "more than 65536 bytes"},
		"too deep":                    {DoSearchPages, search, `{"pages":[{"id":"7","title":"Deploy","above":[` + many(maxAbove+1, func(int) string { return `"a"` }) + `]}]}`, "under more than 50"},
		"a list that says nothing":    {DoListPages, list, `{}`, "has no pages"},
		"a list without an id":        {DoListPages, list, `{"pages":[{"title":"Deploy"}]}`, "lists a page without its id"},
		"a page twice":                {DoListPages, list, `{"pages":[` + page + `,` + page + `]}`, "lists the page 7 twice"},
		"a version of two lines":      {DoListPages, list, `{"pages":[{"id":"7","version":"1\n2"}]}`, "a version of the page 7 that is no word"},
		"more than a space may have":  {DoListPages, list, `{"pages":[` + many(MostPages+1, func(i int) string { return `{"id":"` + strconv.Itoa(i) + `"}` }) + `]}`, "answer over"},
		"one of two":                  {DoReadPages, read, `{"pages":[{"id":"7","space":"TS"}]}`, "leaves out the page 8"},
		"another page":                {DoReadPages, read, `{"pages":[{"id":"7","space":"TS"},{"id":"8","gone":true},{"id":"9","space":"TS"}]}`, `has the page "9"`},
		"one of them twice":           {DoReadPages, read, `{"pages":[{"id":"7","space":"TS"},{"id":"7","space":"TS"}]}`, `has the page "7"`},
		"a page that is nowhere":      {DoReadPages, read, `{"pages":[{"id":"7","title":"Deploy"},{"id":"8","gone":true}]}`, "in which space the page 7 is"},
		"read with a version of two":  {DoReadPages, read, `{"pages":[{"id":"7","space":"TS","version":"1\n2"},{"id":"8","gone":true}]}`, "a version of the page 7 that is no word"},
		"more of one than is asked":   {DoReadPages, read, `{"pages":[{"id":"7","space":"TS","text":"` + long + `"},{"id":"8","gone":true}]}`, "answer over for it"},
		"a word of nothing asked for": {DoReadPages, read, `{"pages":[],"sorry":true}`, "not in the shape of one"},
	} {
		t.Run(name, func(t *testing.T) {
			b := shelf(t, "", "")
			b.answering(c.do, c.said, nil)
			if run := failed(t, c.ask(b)); run.Reason != host.Broke || !strings.Contains(run.Why, c.want) {
				t.Errorf("says %v, want %q", run, c.want)
			}
		})
	}
}

// TestASpaceIsListedWholeOrNotAtAll holds the list that skills are taken away by to being
// all of it, and tells a space with too many pages from a program that failed.
func TestASpaceIsListedWholeOrNotAtAll(t *testing.T) {
	b, asked := shelf(t, "", ""), ""
	b.answering(DoListPages, `{"pages":[{"id":"7","title":"Deploy","version":"12"},{"id":"8"}]}`, func(q string) { asked = q })
	got, err := b.Pages(t.Context(), "TS")
	if want := []ListedPage{{ID: "7", Title: "Deploy", Version: "12"}, {ID: "8"}}; err != nil || !slices.Equal(got, want) {
		t.Errorf("lists %+v, %v; want %+v", got, err, want)
	}
	if !strings.HasSuffix(asked, `,"space":"TS"}`) {
		t.Errorf("the question is %s", asked)
	}
	b.answering(DoListPages, `{"pages":[],"over":true}`, nil)
	if _, err := b.Pages(t.Context(), "TS"); !errors.Is(err, ErrManyPages) {
		t.Errorf("a space with too many says %v", err)
	}
	b.answering(DoListPages, `{"refused":{"said":"There is no such space."}}`, nil)
	_, err = b.Pages(t.Context(), "TS")
	if no, ok := errors.AsType[*Refused](err); !ok || no.Said != "There is no such space." {
		t.Errorf("a space that is not there says %v", err)
	}
}

// TestPagesAreReadSomeAtATime holds a long list to questions that an answer has room for,
// and to the order it was asked in.
func TestPagesAreReadSomeAtATime(t *testing.T) {
	b := shelf(t, "", "")
	var asked []int
	b.program["knowledge_read"] = func(_ context.Context, q asktest.Question) (any, error) {
		var question KnowledgeReadQuestion
		if err := q.Into(&question); err != nil {
			return nil, err
		}
		if question.Most != MostText {
			return nil, fmt.Errorf("asks for %d bytes", question.Most)
		}
		asked = append(asked, len(question.IDs))
		var pages []WikiPage
		for _, id := range slices.Backward(question.IDs) {
			pages = append(pages, WikiPage{ID: id, Space: "TS", Text: "page " + id})
		}
		return KnowledgeReadAnswer{Pages: pages}, nil
	}
	ids := make([]string, pagesAtOnce+1)
	for i := range ids {
		ids[i] = strconv.Itoa(i)
	}
	got, err := b.ReadPages(t.Context(), ids)
	if err != nil || !slices.Equal(asked, []int{pagesAtOnce, 1}) || len(got) != len(ids) {
		t.Fatalf("it asked for %v and read %d pages, %v", asked, len(got), err)
	}
	for i, p := range got {
		if p.ID != ids[i] || p.Text != "page "+ids[i] {
			t.Errorf("page %d is %+v", i, p)
		}
	}
	if got, err := b.ReadPages(t.Context(), nil); err != nil || len(got) != 0 || len(asked) != 2 {
		t.Errorf("nothing to read is %v, %v after %d questions", got, err, len(asked))
	}
}

// TestAWikiIsLookedAtAsTheAgents holds a program that looks as the agents to being told who
// they are wherever no one of them asks.
func TestAWikiIsLookedAtAsTheAgents(t *testing.T) {
	b := shelf(t, "  protocol: 1\n", "  protocol: 1\n  looks_as: agents\n")
	b.agents = func() ([]string, bool, error) { return []string{"bo", "ada"}, true, nil }
	b.stored["agent.token of bo"] = "the-token-of-bo"
	const both = `"agents":[{"handle":"bo","name":"","short":"`
	for do, ask := range map[Do]func() error{
		DoSearchPages: func() error {
			_, err := b.SearchPages(t.Context(), PageSearch{Text: "deploy", Within: []string{"ENG"}, Most: 3})
			return err
		},
		DoListPages: func() error { _, err := b.Pages(t.Context(), "TS"); return err },
		DoReadPages: func() error { _, err := b.ReadPages(t.Context(), []string{"7"}); return err },
		DoSpaces:    func() error { _, err := b.LackingSpaces(t.Context(), []string{"ENG"}); return err },
	} {
		asked, said := "", map[Do]string{DoReadPages: `{"pages":[{"id":"7","gone":true}]}`, DoSpaces: `{"spaces":["eng"]}`}[do]
		if said == "" {
			said = `{"pages":[]}`
		}
		b.answering(do, said, func(q string) { asked = q })
		if err := ask(); err != nil {
			t.Errorf("%s: %v", do, err)
		}
		if !strings.Contains(asked, both) || !strings.Contains(asked, `{"handle":"ada","name":"Ada"`) {
			t.Errorf("%s is asked as nobody: %s", do, asked)
		}
	}
	b.agents = func() ([]string, bool, error) { return nil, true, nil }
	if _, err := b.Pages(t.Context(), "TS"); !errors.Is(err, ErrNobody) {
		t.Errorf("with nobody on there it says %v", err)
	}
}

// TestASpaceIsMissingOnlyWhereTheProgramSaysSo is the projects' rule for a wiki's spaces.
func TestASpaceIsMissingOnlyWhereTheProgramSaysSo(t *testing.T) {
	b := shelf(t, "", "")
	b.answering(DoSpaces, `{"spaces":["eng"]}`, nil)
	if lacking, err := b.LackingSpaces(t.Context(), []string{"ENG", "OPS"}); err != nil || !slices.Equal(lacking, []string{"OPS"}) {
		t.Errorf("lacks %q, %v", lacking, err)
	}
	b.answering(DoSpaces, `{}`, nil)
	_, err := b.LackingSpaces(t.Context(), []string{"ENG"})
	if run := failed(t, err); !strings.Contains(run.Why, "has no spaces") {
		t.Errorf("a program that says nothing says %v", run)
	}
}
