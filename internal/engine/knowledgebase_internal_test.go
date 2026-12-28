package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/confluence"
	"github.com/crewlet/crewlet/internal/knowledge/publish"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// WHERE PAGES ARE PUBLISHED FOLLOWS WHAT RUNS HERE, and where none can be it is said why: a
// command that wrote into the last wiki, or into none, would report pages that nobody reads.
//
// Mutations: take the wiki by the settings alone; keep the one of the last revision.
func TestPagesArePublishedWhereTheCompanysAre(t *testing.T) {
	t.Parallel()
	const conf = "integrations: {confluence: {url: \"https://wiki.example.com\", token: t, webhook_secret: \"${S}\"}}\nknowledge: {backend: confluence}\n"
	agents := strings.Replace(moduletest.Shelf, "  protocol: 1\n", "  protocol: 1\n  looks_as: agents\n", 1)
	for name, c := range map[string]struct {
		document, file, backend, title, closed string
		wired                                  bool
	}{
		"in Doclet":                      {"", moduletest.Shelf, "native", "Doclet", "write each file with write_page", true},
		"nowhere":                        {"knowledge: {backend: none}\n", moduletest.Shelf, "none", "", "has no knowledge base", true},
		"in a module's app":              {itsWiki, moduletest.Shelf, "desk", "Acme Shelf", "", true},
		"in one that isn't ready":        {itsWiki, moduletest.Shelf, "desk", "Acme Shelf", "The connection desk isn't ready", false},
		"in one with the agents' alone":  {itsWiki, agents, "desk", "Acme Shelf", "signs in as the agents alone", true},
		"in a Confluence that isn't yet": {conf, moduletest.Shelf, "confluence", "Confluence", "Confluence isn't ready", false},
		"in Confluence":                  {conf, moduletest.Shelf, "confluence", "Confluence", "", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := connectedEngine(t, "")
			(&standInHost{}).on(e)
			company := revisedWith(t, e, moduletest.Installed, c.document, c.file)
			e.epoch.current.Store(company)
			if c.wired {
				e.wireModuleWiki(t.Context(), company)
				if c.document == conf {
					e.notify.confluence = confluenceParts{pages: &confluence.Client{}, skillsSpace: "TS"}
				}
			}
			got := e.KnowledgeBase()
			if got.Backend != c.backend || got.Title != c.title || (got.Wiki != nil) != (c.closed == "") {
				t.Errorf("they go to %+v", got)
			}
			if got.Closed == "" != (c.closed == "") || !strings.Contains(got.Closed, c.closed) {
				t.Errorf("it is closed by %q, want %q", got.Closed, c.closed)
			}
			if c.closed == "" && got.Skills != "TS" {
				t.Errorf("the tool skills go to %q", got.Skills)
			}
		})
	}
	if got := (&Engine{}).KnowledgeBase(); got.Wiki != nil || got.Closed == "" {
		t.Errorf("a node without a company publishes to %+v", got)
	}
}

// A PAGE GOES THROUGH A MODULE WHOLE, and comes back as the import reads it: found by its
// title, written over the version it was found at, and its tool skill read from the block
// that a wiki keeps its head in.
func TestAnImportGoesThroughAModule(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	at := &shelf{pages: map[string]ask.WikiPage{"7": {ID: "7", Space: "TS", Title: "Deploying", Version: "4", Text: skillPage + "Tag it."}}}
	program, moved := at.program(), false
	program["knowledge_write"] = func(_ context.Context, q asktest.Question) (any, error) {
		var question ask.KnowledgeWriteQuestion
		if err := q.Into(&question); err != nil {
			return nil, err
		}
		if moved || question.ID != "7" || question.Version != "4" {
			return ask.KnowledgeWriteAnswer{NotMade: ask.NotMadeMoved}, nil
		}
		at.put(ask.WikiPage{ID: "7", Space: "TS", Title: question.Title, Version: "5", Text: question.Text})
		return ask.KnowledgeWriteAnswer{ID: "7", Version: "5", URL: "https://acme.shelf.example.com/TS/7", Labels: question.Labels}, nil
	}
	program["knowledge_delete"] = func(_ context.Context, q asktest.Question) (any, error) {
		at.mu.Lock()
		defer at.mu.Unlock()
		delete(at.pages, "7")
		return map[string]any{}, nil
	}
	(&standInHost{Program: program}).on(e)
	company := revisedWith(t, e, moduletest.Installed, itsWiki, moduletest.Shelf)
	e.epoch.current.Store(company)
	e.wireModuleWiki(t.Context(), company)
	wiki := e.KnowledgeBase().Wiki
	if wiki == nil {
		t.Fatal(e.KnowledgeBase().Closed)
	}
	page := publish.Page{Space: "TS", Title: "deploying", Text: skillPage + "Tag it, then wait.", Labels: []string{publish.SkillLabel}}
	done, err := publish.Put(t.Context(), wiki, page)
	if err != nil || done.Created || done.ID != "7" || done.URL != "https://acme.shelf.example.com/TS/7" || len(done.Unlabelled) != 0 {
		t.Fatalf("published as %+v, %v", done, err)
	}
	moved = true
	if _, err := publish.Put(t.Context(), wiki, page); !errors.Is(err, publish.ErrMoved) {
		t.Errorf("a page that somebody saved meanwhile says %v", err)
	}
	all, err := publish.Skills(t.Context(), wiki, "TS")
	if err != nil || len(all) != 1 || all[0].Key != "deploy" {
		t.Fatalf("the tool skills there are %+v, %v", all, err)
	}
	if err := publish.Remove(t.Context(), wiki, "TS", all[0].ID); err != nil || len(at.pages) != 0 {
		t.Errorf("it was taken away with %v: %+v", err, at.pages)
	}
}
