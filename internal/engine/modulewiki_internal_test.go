package engine

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/skills"
	"github.com/crewlet/crewlet/internal/agent/skillsync"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/modulekeep"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/org"
)

// shelf is a company's wiki as its module's program has it, which a test changes.
type shelf struct {
	mu    sync.Mutex
	pages map[string]ask.WikiPage
}

func (s *shelf) put(p ask.WikiPage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pages[p.ID] = p
}

func (s *shelf) program() asktest.Program {
	return asktest.Program{
		"knowledge_pages": func(_ context.Context, q asktest.Question) (any, error) {
			var question ask.KnowledgePagesQuestion
			if err := q.Into(&question); err != nil {
				return nil, err
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			listed := []ask.ListedPage{}
			for id, p := range s.pages {
				if p.Space == question.Space {
					listed = append(listed, ask.ListedPage{ID: id, Title: p.Title, Version: p.Version})
				}
			}
			return ask.KnowledgePagesAnswer{Pages: listed}, nil
		},
		"knowledge_read": func(_ context.Context, q asktest.Question) (any, error) {
			var question ask.KnowledgeReadQuestion
			if err := q.Into(&question); err != nil {
				return nil, err
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			pages := []ask.WikiPage{}
			for _, id := range question.IDs {
				p, there := s.pages[id]
				if !there {
					p = ask.WikiPage{ID: id, Gone: true}
				}
				pages = append(pages, p)
			}
			return ask.KnowledgeReadAnswer{Pages: pages}, nil
		},
	}
}

const (
	onShelf   = "integrations: {desk: {settings: {site: acme, key: k}}}\n"
	itsWiki   = onShelf + "knowledge: {backend: desk}\n"
	skillPage = "```yaml\nkey: deploy\ntitle: Deploying\nsummary: how this company deploys\ntrigger:\n  tool: deploy\n```\n"
)

// THE WIKI THAT THE COMPANY NAMES IS SEARCHED, from the revision that names it until the one
// that names another. One that is connected for its tools alone is searched by nobody.
//
// Mutations: search every wiki that is connected; keep the last one.
func TestTheWikiTheCompanyNamesIsTheOneSearched(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	(&standInHost{}).on(e)
	for _, c := range []struct{ when, document, searched string }{
		{"with none", "", ""},
		{"connected beside Doclet", onShelf, ""},
		{"named", itsWiki, "desk"},
		{"with no knowledge base at all", onShelf + "knowledge: {backend: none}\n", ""},
	} {
		company := revisedWith(t, e, moduletest.Installed, c.document, moduletest.Shelf)
		e.epoch.current.Store(company)
		e.wireModuleWiki(t.Context(), company)
		searcher, got := e.Knowledge(), ""
		if searcher != nil {
			got = searcher.Backend()
		}
		if got != c.searched {
			t.Errorf("%s the pages are searched in %q, want %q", c.when, got, c.searched)
		}
	}
}

// A WIKI'S SKILLS REACH THE AGENTS, and an edit that a webhook tells of does as it arrives:
// by the page it names and nothing else, since what became of it is read back.
//
// Mutations: read the head only where it stands bare; leave a page that moved away.
func TestTheSkillsOfAModulesWikiFollowItsWebhook(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	at := &shelf{pages: map[string]ask.WikiPage{
		"7": {ID: "7", Space: "TS", Title: "Deploying", Version: "1", Text: skillPage + "Tag the release."},
		"8": {ID: "8", Space: "TS", Title: "Welcome", Version: "1", Text: "These are our skills."},
	}}
	(&standInHost{Program: at.program()}).on(e)
	e.skills = skills.NewRegistry()
	if err := e.newSkillSync("n-1"); err != nil {
		t.Fatal(err)
	}
	e.startSkillSync(t.Context())
	t.Cleanup(func() { e.stopSkillSync(context.Background()) })
	run := func(document string) {
		company := revisedWith(t, e, moduletest.Installed, document, moduletest.Shelf)
		e.epoch.current.Store(company)
		e.wireModuleWiki(t.Context(), company)
		e.reconcileSkills(company)
	}
	says := func(when, want string) {
		t.Helper()
		waitUntil(t, 10*time.Second, "the skill to say "+want+" "+when, func() bool {
			skill, there := e.skills.Get("deploy")
			return !there && want == "" || there && skill.Body == want
		})
	}
	told := func(kind, page string) {
		e.observeInbound(t.Context(), "desk", types.RawWebhook{BodyRaw: []byte(`{"id": "1", "type": "` + kind + `", "page": ` + page + `}`)})
	}
	run(itsWiki)
	says("once it is connected", "Tag the release.")
	if from, _ := e.skills.Get("deploy"); from.SourcePageID != "7" || from.SourcePageVersion != "1" {
		t.Errorf("it was read from %+v", from)
	}
	at.put(ask.WikiPage{ID: "7", Space: "TS", Title: "Deploying", Version: "2", Text: skillPage + "Tag it, then wait."})
	told("page_changed", `{"id": 7, "space": "TS"}`)
	says("after an edit", "Tag it, then wait.")
	at.put(ask.WikiPage{ID: "7", Space: "OLD", Title: "Deploying", Version: "3", Text: skillPage + "Tag it, then wait."})
	told("page_moved", `{"id": 7}`)
	says("after it was moved away", "")
	at.put(ask.WikiPage{ID: "7", Space: "TS", Title: "Deploying", Version: "4", Text: skillPage + "Back again."})
	told("page_changed", `{"id": 7, "space": "TS"}`)
	says("after it came back", "Back again.")
	run(onShelf + "knowledge: {backend: none}\n")
	says("with no knowledge base", "")
}

// THE SPACE OF THE TOOL SKILLS IS LACKING ONLY WHERE THE COMPANY NAMED IT. Every company has the
// engine's own word for it, and one without tool skills never made such a space: that is no
// fault, and a wiki that can't be read still is one.
//
// Mutations: ask nothing after a failed walk; take a named space that is lacking for no fault;
// take a wiki that doesn't answer for one without the space.
func TestAWikiWithNoSpaceForSkillsNobodyNamedIsNoFault(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		document string
		has      []string
		down     bool
		none     bool
	}{
		"nobody named it":         {document: itsWiki, none: true},
		"the company named it":    {document: onShelf + "knowledge: {backend: desk, skills_container: TS}\n"},
		"it is there":             {document: itsWiki, has: []string{"TS"}},
		"the wiki doesn't say so": {document: itsWiki, down: true},
	} {
		e := connectedEngine(t, "")
		(&standInHost{Program: asktest.Program{
			"knowledge_pages": func(context.Context, asktest.Question) (any, error) { return nil, errors.New("404: no space TS") },
			"knowledge_spaces": func(context.Context, asktest.Question) (any, error) {
				if c.down {
					return nil, errors.New("503")
				}
				return ask.SpacesAnswer{Spaces: append([]string{}, c.has...)}, nil
			},
		}}).on(e)
		company := revisedWith(t, e, moduletest.Installed, c.document, moduletest.Shelf)
		e.epoch.current.Store(company)
		e.wireModuleWiki(t.Context(), company)
		_, err := e.skillSource(company).Walk(t.Context(), "TS")
		if err == nil || !strings.Contains(err.Error(), "no space TS") || errors.Is(err, skillsync.ErrNoContainer) != c.none {
			t.Errorf("%s: the walk says %v; want no container: %v", name, err, c.none)
		}
	}
}

// WHERE THE WIKI IS NOT WIRED ITS SKILLS ARE NOT READABLE, which says why and takes none
// away: no pages would be every skill gone. Nor does the wiki of the revision before stand in
// for it, for the skills or for an import.
func TestAWikiThatIsNotWiredHasNoSkillsToTakeAway(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	(&standInHost{Program: (&shelf{}).program()}).on(e)
	company := revisedWith(t, e, moduletest.Installed, itsWiki, moduletest.Shelf)
	if src := e.skillSource(company); src.Walk != nil || !strings.Contains(src.Unreadable, "the connection desk is not wired") {
		t.Errorf("the source is %+v", src)
	}
	e.epoch.current.Store(company)
	e.wireModuleWiki(t.Context(), company)
	src := e.skillSource(company)
	if src.Walk == nil || src.Page == nil || src.Backend != "desk" || src.Container != "TS" || src.Location == "" || src.Unreadable != "" {
		t.Fatalf("once it is wired the source is %+v", src)
	}
	if read, err := src.Page(t.Context(), "9"); err != nil || read.Exists {
		t.Errorf("a page that is no more is read as %+v, %v", read, err)
	}
	const eu = "integrations: {desk: {settings: {site: acme, key: k}}, desk_eu: {module: desk, settings: {site: eu, key: k}}}\n" +
		"knowledge: {backend: desk_eu}\n"
	next := revisedWith(t, e, moduletest.Installed, eu, moduletest.Shelf)
	if src := e.skillSource(next); src.Walk != nil || !strings.Contains(src.Unreadable, "the connection desk_eu is not wired") {
		t.Errorf("before the next revision's is wired the source is %+v", src)
	}
	e.epoch.current.Store(next)
	if base := e.KnowledgeBase(); base.Wiki != nil || !strings.Contains(base.Closed, "The connection desk_eu isn't ready") {
		t.Errorf("before it is wired pages are published to %+v", base)
	}
}

// THE COMPANY'S TOOL SKILLS ARE NO SEARCH'S RESULT: an agent is handed those that fit what
// it does, whole, and never finds one as a page.
func TestASearchLeavesTheSkillsSpaceOut(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	(&standInHost{Program: asktest.Program{"knowledge_search": func(context.Context, asktest.Question) (any, error) {
		return ask.KnowledgeSearchAnswer{Pages: []ask.FoundPage{
			{ID: "7", Space: "TS", Title: "Deploying", URL: "https://acme.shelf.example.com/TS/7"},
			{ID: "8", Space: "ENG", Title: "Deploys", URL: "https://acme.shelf.example.com/ENG/8"},
		}}, nil
	}}}).on(e)
	company := revisedWith(t, e, moduletest.Installed, onShelf+"knowledge: {backend: desk, scope: [ENG, TS]}\n", moduletest.Shelf)
	e.epoch.current.Store(company)
	e.wireModuleWiki(t.Context(), company)
	got := e.Knowledge().Search(t.Context(), knowledge.Query{Text: "deploy", Org: company.Org})
	if len(got.Hits) != 1 || got.Hits[0].PageID != "8" {
		t.Errorf("it found %+v", got.Hits)
	}
}

// EVERY SPACE THE COMPANY NAMES IS ASKED ABOUT, with the places it stands in, and none that
// it left as the engine has it.
//
// Mutations: ask about the default space of the skills; name a space twice.
func TestTheSpacesOfTheCompanyAreThoseItNames(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	const chart = "units: [{name: Engineering, space: ENG}]\n"
	for name, c := range map[string]struct {
		document string
		want     []org.Declared
	}{
		"the chart's": {itsWiki + chart, []org.Declared{{Scope: "ENG", By: []string{"Engineering"}}}},
		"the settings' too": {onShelf + "knowledge: {backend: desk, root_space: HOME, skills_container: TS, scope: [ENG, WIKI]}\n" + chart, []org.Declared{
			{Scope: "ENG", By: []string{"Engineering", "knowledge.scope"}}, {Scope: "HOME", By: []string{"knowledge.root_space"}},
			{Scope: "TS", By: []string{"knowledge.skills_container"}}, {Scope: "WIKI", By: []string{"knowledge.scope"}}}},
		"with its skills off": {onShelf + "knowledge: {backend: desk, skills_container: \"\"}\n", nil},
	} {
		got := namedSpaces(revisedWith(t, e, moduletest.Installed, c.document, moduletest.Shelf))
		if len(got)+len(c.want) > 0 && !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: they are %+v, want %+v", name, got, c.want)
		}
	}
}

// LINKS TO PAGES ARE DRAWN FOR EVERY WIKI, the company's knowledge base or not.
func TestLinksToPagesAreDrawnForEveryWiki(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	e.modules = &modulekeep.Packages{Dir: t.TempDir(), Log: slog.New(slog.DiscardHandler)}
	e.epoch.current.Store(revisedWith(t, e, moduletest.Installed, onShelf, moduletest.Shelf))
	want := []ModuleLinks{{Title: "Acme Shelf", Base: "https://acme.shelf.example.com",
		Forms: []module.Form{{Address: "https://acme.shelf.example.com/{space}/{id}", Shown: "{space} page {id}"}}}}
	if got := e.ModuleLinks(t.Context()); !reflect.DeepEqual(got, want) {
		t.Errorf("links are drawn as\n%+v\nwant\n%+v", got, want)
	}
}
