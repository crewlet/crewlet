package ask

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/host"
)

// A PAGE IS WRITTEN WITH THE COMPANY'S ACCOUNT, and where it stands is said of a new one
// alone: a program that were told it of a page that is there would move it.
func TestAPageIsWrittenAsTheCompany(t *testing.T) {
	const pages = "https://acme.shelf.example.com/pages"
	for name, c := range map[string]struct {
		page PageDraft
		ends string
	}{
		"a new one": {PageDraft{Space: "ENG", Under: "3", Title: "Deploy", Text: "Run it.", Labels: []string{"crewlet-skill"}},
			`,"space":"ENG","under":"3","title":"Deploy","text":"Run it.","labels":["crewlet-skill"]}`},
		"one that is there": {PageDraft{ID: "7", Version: "12", Space: "ENG", Under: "3", Title: "Deploy", Text: "Run it."},
			`,"id":"7","version":"12","title":"Deploy","text":"Run it."}`},
	} {
		t.Run(name, func(t *testing.T) {
			b, asked := shelf(t, "", ""), ""
			var signed error
			b.program["knowledge_write"] = func(ctx context.Context, q asktest.Question) (any, error) {
				asked = string(q.Raw)
				_, signed = q.Post(ctx, pages, "company", map[string]any{}, nil)
				return map[string]any{"id": "7", "version": "13", "url": "https://acme.shelf.example.com/ENG/7", "labels": []string{"Crewlet-Skill"}[:len(c.page.Labels)]}, nil
			}
			got, err := b.WritePage(t.Context(), c.page)
			want := WrittenPage{ID: "7", Version: "13", URL: "https://acme.shelf.example.com/ENG/7", Labels: c.page.Labels}
			if err != nil || got.ID != want.ID || got.Version != want.Version || got.URL != want.URL || !slices.Equal(got.Labels, want.Labels) {
				t.Errorf("wrote %+v, %v; want %+v", got, err, want)
			}
			if !strings.HasSuffix(asked, c.ends) || strings.Contains(asked, `"agent"`) {
				t.Errorf("the question is\n%s\nand should end with\n%s", asked, c.ends)
			}
			if signed != nil || b.requests() != "POST "+pages+" Bearer the-key-of-the-company" {
				t.Errorf("the wiki got %q, %v", b.requests(), signed)
			}
		})
	}
}

// TestAPageThatWasNotWrittenSaysWhy tells somebody's edit from a refusal, and both from a
// page that is there now.
func TestAPageThatWasNotWrittenSaysWhy(t *testing.T) {
	b := shelf(t, "", "")
	b.answering(DoWritePage, `{"not_made":"moved"}`, nil)
	if _, err := b.WritePage(t.Context(), PageDraft{ID: "7", Version: "1", Title: "Deploy"}); !errors.Is(err, ErrPageMoved) {
		t.Errorf("a page that somebody saved says %v", err)
	}
	b.answering(DoWritePage, `{"refused":{"said":"The page is locked."}}`, nil)
	_, err := b.WritePage(t.Context(), PageDraft{ID: "7", Version: "1", Title: "Deploy"})
	if no, ok := errors.AsType[*Refused](err); !ok || no.Said != "The page is locked." {
		t.Errorf("a page that is locked says %v", err)
	}
	b.answering(DoDeletePage, `{"refused":{"said":"Only an administrator may."}}`, nil)
	if no, ok := errors.AsType[*Refused](b.DeletePage(t.Context(), "7")); !ok || no.Said != "Only an administrator may." {
		t.Error("a page that may not be deleted was said to be gone")
	}
	asked := ""
	b.answering(DoDeletePage, `{}`, func(q string) { asked = q })
	if err := b.DeletePage(t.Context(), "7"); err != nil || !strings.HasSuffix(asked, `,"id":"7"}`) {
		t.Errorf("deleted with %v: %s", err, asked)
	}
}

// TestAWrongAnswerAboutAWrittenPageIsRefused names one answer for each rule. THE PAGE'S OWN ID
// COMES BACK: another one is a second page of the same title, which no later run could tell
// from the first.
func TestAWrongAnswerAboutAWrittenPageIsRefused(t *testing.T) {
	made, there := PageDraft{Space: "ENG", Title: "Deploy", Labels: []string{"runbook"}}, PageDraft{ID: "7", Version: "1", Title: "Deploy"}
	for name, c := range map[string]struct {
		page       PageDraft
		said, want string
	}{
		"nothing":                     {made, `{}`, "the id of the page"},
		"another page":                {there, `{"id":"8"}`, "has written the page 8, and was asked for 7"},
		"a new one that was saved":    {made, `{"not_made":"moved"}`, "which nobody can have saved"},
		"another reason":              {there, `{"not_made":"tired"}`, "say moved, or refuse it"},
		"a version of two lines":      {there, `{"id":"7","version":"1\n2"}`, "that is no word"},
		"a label of its own":          {made, `{"id":"7","labels":["urgent"]}`, "which was not asked for"},
		"a word of nothing asked for": {there, `{"id":"7","moved":true}`, "not in the shape of one"},
	} {
		t.Run(name, func(t *testing.T) {
			b := shelf(t, "", "")
			b.answering(DoWritePage, c.said, nil)
			_, err := b.WritePage(t.Context(), c.page)
			if run := failed(t, err); run.Reason != host.Broke || !strings.Contains(run.Why, c.want) {
				t.Errorf("says %v, want %q", run, c.want)
			}
		})
	}
}

// What is over the bounds is refused before a program is asked: it could write a part of it.
func TestAPageOverABoundIsNotAskedFor(t *testing.T) {
	b := shelf(t, "", "")
	b.answering(DoWritePage, `{"id":"7"}`, func(string) { t.Error("the program was asked") })
	for name, page := range map[string]PageDraft{
		"text":   {Space: "ENG", Title: "Deploy", Text: strings.Repeat("a", MostWritten+1)},
		"labels": {Space: "ENG", Title: "Deploy", Labels: make([]string, MostLabels+1)},
	} {
		if _, err := b.WritePage(t.Context(), page); err == nil {
			t.Errorf("%s: it was written", name)
		}
	}
}

// NO AGENT'S ACCOUNT WRITES FOR THE COMPANY: a module that has only theirs is not asked.
func TestAModuleWithTheAgentsAccountsAloneWritesNothing(t *testing.T) {
	b := shelf(t, "  protocol: 1\n", "  protocol: 1\n  looks_as: agents\n")
	b.agents = func() ([]string, bool, error) { return []string{"ada"}, true, nil }
	for do, ask := range map[Do]func() error{
		DoWritePage:  func() error { _, err := b.WritePage(t.Context(), PageDraft{Space: "ENG", Title: "Deploy"}); return err },
		DoDeletePage: func() error { return b.DeletePage(t.Context(), "7") },
	} {
		b.answering(do, `{"id":"7"}`, func(string) { t.Errorf("%s was asked", do) })
		if err := ask(); !errors.Is(err, ErrAgentsAlone) {
			t.Errorf("%s says %v", do, err)
		}
	}
}

// PAGES ARE FOUND BY THEIR TITLES IN ANY CASE, or by a label, and never by both. A page whose
// title nobody asked for is refused: it would be written over.
func TestPagesAreFoundByTitleOrLabel(t *testing.T) {
	b, asked := shelf(t, "", ""), ""
	b.answering(DoListPages, `{"pages":[{"id":"7","title":" DEPLOY "},{"id":"8","title":"Runbooks"}]}`, func(q string) { asked = q })
	got, err := b.PagesTitled(t.Context(), "ENG", "Deploy", "runbooks")
	if want := []ListedPage{{ID: "7", Title: "DEPLOY"}, {ID: "8", Title: "Runbooks"}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("found %+v, %v; want %+v", got, err, want)
	}
	if !strings.HasSuffix(asked, `,"space":"ENG","titles":["Deploy","runbooks"]}`) {
		t.Errorf("the question is %s", asked)
	}
	_, err = b.PagesTitled(t.Context(), "ENG", "Deploy")
	if run := failed(t, err); !strings.Contains(run.Why, "the page 8, which has none of the titles") {
		t.Errorf("a page nobody asked for says %v", run)
	}
	b.answering(DoListPages, `{"pages":[{"id":"9","title":"Anything"}]}`, func(q string) { asked = q })
	if got, err := b.PagesLabelled(t.Context(), "TS", "crewlet-skill"); err != nil || len(got) != 1 || !strings.HasSuffix(asked, `,"space":"TS","label":"crewlet-skill"}`) {
		t.Errorf("found %+v, %v by %s", got, err, asked)
	}
}

// TestNoTitleAndTooManyAreNotAskedFor: a question for none would be one for every page.
func TestNoTitleAndTooManyAreNotAskedFor(t *testing.T) {
	b := shelf(t, "", "")
	b.answering(DoListPages, `{"pages":[]}`, func(q string) { t.Errorf("it was asked %s", q) })
	for _, titles := range [][]string{nil, make([]string, titlesAtOnce+1)} {
		if _, err := b.PagesTitled(t.Context(), "ENG", titles...); err == nil {
			t.Errorf("%d titles were looked for", len(titles))
		}
	}
}
