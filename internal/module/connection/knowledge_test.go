package connection_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/deliver"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
)

// shelved is a company whose pages are in the made-up wiki, where Ada is on and Bo is not.
type shelved struct {
	*connection.Wiki
	org  *org.Organization
	read variables
}

func (s *shelved) seat(handle string) *org.Role {
	for _, r := range s.org.Roles {
		if r.Handle() == handle {
			return r
		}
	}
	return nil
}

func shelfAt(t *testing.T, scope string, p asktest.Program, agents func() ([]deliver.Agent, bool)) *shelved {
	t.Helper()
	return shelfOf(t, moduletest.Shelf, scope, p, agents)
}

func shelfOf(t *testing.T, definition, scope string, p asktest.Program, agents func() ([]deliver.Agent, bool)) *shelved {
	t.Helper()
	company, err := config.ParseCompanyDocument([]byte("name: Acme\n" + strings.ReplaceAll(moduletest.Installed, "desk", "shelf") +
		"integrations: {shelf: {settings: {site: \"${SITE}\", key: \"${KEY}\"}}}\nknowledge: {backend: shelf" + scope + "}\n" +
		"roles:\n  - {name: Ada, integrations: {shelf: {enabled: true}}}\n  - {name: Bo}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := company.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: definition}); err != nil {
		t.Fatal(err)
	}
	c, err := connection.Of(company, "shelf")
	if err != nil {
		t.Fatal(err)
	}
	s := &shelved{read: variables{"KEY": "sk-1", "SITE": "acme", "MODULE_SHELF__TOKEN__ADA": "ada"}}
	stored := c.Stored(s.read.read)
	sender, err := call.New(call.Options{Definition: c.Module, Connection: c.Name, Stored: stored,
		HTTP: httpxtest.InProcess(t, http.NotFoundHandler())})
	if err != nil {
		t.Fatal(err)
	}
	asker, err := ask.New(ask.Options{Definition: c.Module, Connection: c.Name, Sender: sender, Stored: stored,
		Program: host.Program{Module: "shelf"}, Runner: p})
	if err != nil {
		t.Fatal(err)
	}
	if s.org, err = company.Organization(); err != nil {
		t.Fatal(err)
	}
	s.Wiki = connection.NewWiki(c, connection.WikiOptions{Asker: asker, Agents: agents, Skills: company.SkillsContainerKey()})
	return s
}

func adaOn() ([]deliver.Agent, bool) {
	return []deliver.Agent{{Handle: "ada", IDs: []string{"u-ada"}}}, true
}

// finds is a program that finds pages, and notes how it was asked.
func finds(asked *[]ask.KnowledgeSearchQuestion, pages ...ask.FoundPage) asktest.Program {
	return asktest.Program{"knowledge_search": func(_ context.Context, q asktest.Question) (any, error) {
		var question ask.KnowledgeSearchQuestion
		if err := q.Into(&question); err != nil {
			return nil, err
		}
		*asked = append(*asked, question)
		return ask.KnowledgeSearchAnswer{Pages: append([]ask.FoundPage{}, pages...)}, nil
	}}
}

// AN AGENT SEARCHES AS ITSELF, and one without an account there only in the company's own
// spaces: a search that anybody's could answer would show it what it may not read.
func TestWhoMaySearchAWikiAndWhere(t *testing.T) {
	nobodyRead := func() ([]deliver.Agent, bool) { return nil, false }
	noAccount := func() ([]deliver.Agent, bool) { return []deliver.Agent{{Handle: "ada"}}, true }
	boToo := func() ([]deliver.Agent, bool) { return []deliver.Agent{{Handle: "bo", IDs: []string{"u-bo"}}}, true }
	for name, c := range map[string]struct {
		scope, seat string
		agents      func() ([]deliver.Agent, bool)
		as          string
		within      []string
		may         bool
	}{
		"itself":                      {"", "ada", adaOn, "ada", nil, true},
		"itself in the spaces":        {", scope: [eng]", "ada", adaOn, "ada", []string{"ENG"}, true},
		"not on, in the spaces":       {", scope: [eng]", "bo", adaOn, "", []string{"ENG"}, true},
		"nobody, in the spaces":       {", scope: [eng]", "", adaOn, "", []string{"ENG"}, true},
		"not on":                      {"", "bo", adaOn, "", nil, false},
		"nobody":                      {"", "", adaOn, "", nil, false},
		"on, and not read yet":        {"", "ada", nobodyRead, "", nil, false},
		"on, with no account to find": {"", "ada", noAccount, "", nil, false},
		"off, with its account there": {"", "bo", boToo, "", nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			var asked []ask.KnowledgeSearchQuestion
			s := shelfAt(t, c.scope, finds(&asked), c.agents)
			if got := s.CanSearch(s.seat(c.seat), s.org); got != c.may {
				t.Errorf("it may search: %v", got)
			}
			got := s.Search(t.Context(), knowledge.Query{Text: "deploy", Seat: s.seat(c.seat), Org: s.org, Limit: 3})
			if got.Coverage.Complete != c.may || len(asked) != map[bool]int{true: 1}[c.may] {
				t.Fatalf("it was asked %+v and answers %+v", asked, got)
			}
			if !c.may {
				return
			}
			as := ""
			if asked[0].Agent != nil {
				as = asked[0].Agent.Handle
			}
			if as != c.as || !slices.Equal(asked[0].Within, c.within) || asked[0].Text != "deploy" || asked[0].Most <= 3 {
				t.Errorf("it is asked %+v as %q", asked[0], as)
			}
		})
	}
}

// ONE THAT WORKS AS THE COMPANY SEARCHES AS IT, with an account of its own still on record.
func TestWhoWorksAsTheCompanySearchesAsIt(t *testing.T) {
	for use, own := range map[string]bool{"allowed": true, "default": false} {
		definition := strings.Replace(moduletest.Shelf, `  settings:
    token: {kind: secret, label: Token}
  check: {by: program}
`, `  keeps:
    token: {label: Token, secret: true, by: program}
  access: {by: program, company: `+use+`}
`, 1)
		var asked []ask.KnowledgeSearchQuestion
		s := shelfOf(t, definition, ", scope: [eng]", finds(&asked), adaOn)
		s.Search(t.Context(), knowledge.Query{Text: "deploy", Seat: s.seat("ada"), Org: s.org, Limit: 3})
		if len(asked) != 1 || (asked[0].Agent != nil) != own {
			t.Errorf("%s: it is asked %+v", use, asked)
		}
	}
}

// An app whose agents have no key of their own is searched with the company's, which is in
// the company's own spaces alone: nothing would sign as the agent.
func TestAWikiThatNoAgentSignsAtIsSearchedAsTheCompany(t *testing.T) {
	const signs, party = "  agent:\n    headers: {Authorization: \"Bearer {agent.token}\"}\n", "\nagent:\n"
	if !strings.Contains(moduletest.Shelf, signs) {
		t.Fatal("the shelf's agents sign in another way now")
	}
	definition := strings.NewReplacer(signs, "", party, party+"  box: {env: {SHELF_TOKEN: \"{agent.token}\"}}\n").Replace(moduletest.Shelf)
	for scope, may := range map[string]bool{"": false, ", scope: [ENG]": true} {
		var asked []ask.KnowledgeSearchQuestion
		s := shelfOf(t, definition, scope, finds(&asked), adaOn)
		s.Search(t.Context(), knowledge.Query{Text: "deploy", Seat: s.seat("ada"), Org: s.org})
		if s.CanSearch(s.seat("ada"), s.org) != may || len(asked) != map[bool]int{true: 1}[may] || may && asked[0].Agent != nil {
			t.Errorf("with%q it is asked %+v", scope, asked)
		}
	}
}

// TestASearchShowsNoSkillAndNothingOutsideTheScope holds what is shown to the company's
// spaces whatever a program answers, and to pages that are not an agent's own directions.
func TestASearchShowsNoSkillAndNothingOutsideTheScope(t *testing.T) {
	var asked []ask.KnowledgeSearchQuestion
	page := func(id, space string) ask.FoundPage {
		return ask.FoundPage{ID: id, Space: space, Title: "Deploy " + id, URL: "https://acme.shelf.example.com/" + id, Text: "How to deploy.", Above: []string{"Runbooks"}}
	}
	s := shelfAt(t, ", scope: [ENG, TS], skills_container: ts", finds(&asked, page("1", "TS"), page("2", "HR"), page("3", "eng"), page("4", ""), page("5", "ENG"), page("6", "ENG")), adaOn)
	got := s.Search(t.Context(), knowledge.Query{Text: "deploy", Seat: s.seat("ada"), Org: s.org, Limit: 2})
	var ids []string
	for _, h := range got.Hits {
		ids = append(ids, h.PageID)
	}
	if !slices.Equal(ids, []string{"3", "5"}) {
		t.Fatalf("it shows %q", ids)
	}
	h := got.Hits[0]
	if h.Backend != "shelf" || h.Container != "eng" || h.Title != "Deploy 3" || !slices.Equal(h.Ancestors, []string{"Runbooks"}) ||
		h.Snippet == "" || h.Provenance.Trust != provenance.TrustExternal {
		t.Errorf("a page is shown as %+v", h)
	}
}

// TestASearchThatWasRefusedIsNoEmptyOne tells an account that may not search from a wiki
// that has nothing, and both from a search that failed.
func TestASearchThatWasRefusedIsNoEmptyOne(t *testing.T) {
	refused := asktest.Program{"knowledge_search": func(context.Context, asktest.Question) (any, error) {
		return map[string]any{"refused": map[string]string{"said": "The token has ended.", "remedy": "Make another."}}, nil
	}}
	s := shelfAt(t, "", refused, adaOn)
	got := s.Search(t.Context(), knowledge.Query{Text: "deploy", Seat: s.seat("ada"), Org: s.org})
	if want := (knowledge.Refusal{Own: true, App: "Acme Shelf", Said: "The token has ended.", Remedy: "Make another."}); got.Refused == nil || *got.Refused != want || got.Coverage.Complete {
		t.Errorf("a refusal is %+v, %+v", got.Refused, got.Coverage)
	}
	s = shelfAt(t, "", asktest.Program{}, adaOn)
	if got := s.Search(t.Context(), knowledge.Query{Text: "deploy", Seat: s.seat("ada"), Org: s.org}); got.Refused != nil || got.Coverage.Complete {
		t.Errorf("a failure is %+v", got)
	}
}

// space is a wiki's one space that a test changes, and which of its pages were read.
type space struct {
	pages []ask.WikiPage
	read  []string
	fails bool
}

func (s *space) program() asktest.Program {
	return asktest.Program{
		"knowledge_pages": func(context.Context, asktest.Question) (any, error) {
			listed := []ask.ListedPage{}
			for _, p := range s.pages {
				listed = append(listed, ask.ListedPage{ID: p.ID, Title: p.Title, Version: p.Version})
			}
			return ask.KnowledgePagesAnswer{Pages: listed}, nil
		},
		"knowledge_read": func(_ context.Context, q asktest.Question) (any, error) {
			var question ask.KnowledgeReadQuestion
			if err := q.Into(&question); err != nil {
				return nil, err
			}
			if s.fails {
				return nil, errors.New("it stops here")
			}
			pages := []ask.WikiPage{}
			for _, id := range question.IDs {
				s.read = append(s.read, id)
				at := slices.IndexFunc(s.pages, func(p ask.WikiPage) bool { return p.ID == id })
				if at < 0 {
					pages = append(pages, ask.WikiPage{ID: id, Gone: true})
					continue
				}
				pages = append(pages, s.pages[at])
			}
			return ask.KnowledgeReadAnswer{Pages: pages}, nil
		},
	}
}

// ONLY A PAGE THAT IS ANOTHER THAN IT WAS IS READ AGAIN, and a space that was not read whole
// is not one with fewer pages: a skill that is missing is taken from every agent.
func TestTheSkillsSpaceIsReadWholeAndOnce(t *testing.T) {
	at := &space{pages: []ask.WikiPage{
		{ID: "1", Space: "TS", Title: "Deploy", Version: "1", Text: "one"}, {ID: "2", Space: "ts", Title: "Roll back", Version: "1", Text: "two"},
		{ID: "3", Space: "TS", Title: "No version", Text: "three"}, {ID: "4", Space: "OLD", Title: "Moved", Version: "1", Text: "four"},
		{ID: "5", Space: "TS", Title: "Went meanwhile", Version: "1", Gone: true},
	}}
	s := shelfAt(t, ", skills_container: TS", at.program(), adaOn)
	look := func(want, read string) {
		t.Helper()
		at.read = nil
		pages, err := s.SkillPages(t.Context(), "TS")
		var got []string
		for _, p := range pages {
			got = append(got, p.ID+"="+p.Text)
		}
		if err != nil || strings.Join(got, " ") != want || strings.Join(at.read, " ") != read {
			t.Errorf("the space is %q, %v after reading %q; want %q after %q", got, err, at.read, want, read)
		}
	}
	look("1=one 2=two 3=three", "1 2 3 4 5")
	look("1=one 2=two 3=three", "3")
	at.pages[0].Version, at.pages[0].Text = "2", "one again"
	look("1=one again 2=two 3=three", "1 3")
	at.pages = at.pages[1:]
	look("2=two 3=three", "3")
	at.pages[0].Title = "Roll back a release" // Some wikis count no version for a new title.
	look("2=two 3=three", "2 3")

	at.fails = true
	if pages, err := s.SkillPages(t.Context(), "TS"); err == nil {
		t.Errorf("a space that was not read whole is %+v", pages)
	}
	at.fails = false
	look("2=two 3=three", "3")
	if got, err := s.SkillPage(t.Context(), "9"); err != nil || !got.Gone {
		t.Errorf("a page nobody has is %+v, %v", got, err)
	}
}

// A PAGE THAT WENT, OR WAS MOVED AWAY, since the label was looked for is none of them: what is
// listed there may be deleted.
func TestThePagesWithALabelAreReadAsTheyAreNow(t *testing.T) {
	at := &space{pages: []ask.WikiPage{
		{ID: "1", Space: "ts", Title: "Deploy", Text: "one"}, {ID: "2", Space: "OLD", Title: "Moved", Text: "two"}, {ID: "3", Title: "Went", Gone: true},
	}}
	s := shelfAt(t, "", at.program(), adaOn)
	pages, err := s.Labelled(t.Context(), "TS", "crewlet-skill")
	if err != nil || len(pages) != 1 || pages[0].ID != "1" || pages[0].Text != "one" {
		t.Errorf("they are %+v, %v", pages, err)
	}
	at.fails = true
	if pages, err := s.Labelled(t.Context(), "TS", "crewlet-skill"); err == nil {
		t.Errorf("pages that were not read are %+v", pages)
	}
}

// TestASiteIsToldFromAnotherByWhatIsNoSecret holds the pages of one site to being taken for
// no other's, and a new key to being the same site.
func TestASiteIsToldFromAnotherByWhatIsNoSecret(t *testing.T) {
	s := shelfAt(t, "", nil, adaOn)
	before := s.Site(s.read.read)
	s.read["KEY"] = "sk-2"
	if s.Site(s.read.read) != before {
		t.Error("a new key is another site")
	}
	s.read["SITE"] = "other"
	if s.Site(s.read.read) == before {
		t.Error("another site is the same one")
	}
	// A product's site is its module's, which its own answers say nothing of.
	mail := connection.NewWiki(theSuites(t, moduletest.Suite(), bothProducts, "suite_mail"), connection.WikiOptions{})
	before = mail.Site(suitesKey.read)
	if mail.Site(variables{"ACCOUNT": "other", "MODULE_SUITE__KEY": "sk-1"}.read) == before {
		t.Error("a product of another account is of the same site")
	}
	if mail.Site(variables{"ACCOUNT": "acme", "MODULE_SUITE__KEY": "sk-2"}.read) != before {
		t.Error("a new key of its module is another site")
	}
}

// TestLinksToPagesAreReadOffTheCompanysAnswers holds links to where the company's own are.
func TestLinksToPagesAreReadOffTheCompanysAnswers(t *testing.T) {
	s := shelfAt(t, "", nil, adaOn)
	if _, forms := s.Of().Pages(s.read.read); len(forms) != 1 || forms[0].Address != "https://acme.shelf.example.com/{space}/{id}" ||
		forms[0].Shown != "{space} page {id}" {
		t.Errorf("they are %+v", forms)
	}
	other := newLook(t, ready, variables{"KEY": "sk-1"}, answers(http.StatusOK, "{}"))
	if base, forms := other.Pages(other.kept.read); base != "" || forms != nil {
		t.Errorf("a desk that keeps no pages has %q %+v", base, forms)
	}
}

// TestASpaceTheWikiLacksIsSaid is the projects' rule for the spaces the company names.
func TestASpaceTheWikiLacksIsSaid(t *testing.T) {
	var asked []string
	l := lookAsking(t, programmed(t)+"\njobs:\n  knowledge: {by: program}\n", ready, variables{"KEY": "sk-1", signer: "made"}, fine, asktest.Program{
		"company": func(context.Context, asktest.Question) (any, error) { return map[string]any{}, nil },
		"knowledge_spaces": func(_ context.Context, q asktest.Question) (any, error) {
			var question ask.SpacesQuestion
			if err := q.Into(&question); err != nil {
				return nil, err
			}
			asked = append(asked, question.Keys...)
			return map[string]any{"spaces": []string{"ENG"}}, nil
		},
	})
	if got := l.found(t); len(got) > 0 || len(asked) > 0 {
		t.Errorf("a wiki that is not the company's is asked about %q and finds %q", asked, got)
	}
	l.pass.Spaces = []org.Declared{{Scope: "ENG", By: []string{"knowledge.root_space"}}, {Scope: "TS", By: []string{"knowledge.skills_container"}}}
	if got := l.found(t); !slices.Equal(got, []string{"ingress_blocked TS"}) || !slices.Equal(asked, []string{"ENG", "TS"}) {
		t.Errorf("it is asked about %q and finds %q", asked, got)
	}
}
