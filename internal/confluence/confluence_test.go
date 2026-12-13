package confluence_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/skills"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/confluence"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
)

const (
	acctLead   = "712020:aaaa-lead"
	acctWriter = "712020:bbbb-writer"
	acctSWE    = "712020:cccc-swe"
	acctOther  = "712020:dddd-outsider"
)

// THE REST BASE IS THE SINGLE MOST LIKELY WAY TO HAVE A CORRECT CREDENTIAL
// FAIL EVERYTHING.
//
// A Cloud site serves Confluence under /wiki and a gateway does not; getting
// it wrong lands every call on the Jira side of the same host, or 404s.
func TestTheRESTBaseIsDerivedPerDeployment(t *testing.T) {
	t.Parallel()
	for address, want := range map[string]string{
		"https://acme.atlassian.net":                  "https://acme.atlassian.net/wiki",
		"https://acme.atlassian.net/":                 "https://acme.atlassian.net/wiki",
		"https://acme.atlassian.net/wiki":             "https://acme.atlassian.net/wiki",
		"https://api.atlassian.com/ex/confluence/abc": "https://api.atlassian.com/ex/confluence/abc",
		"https://wiki.example.com":                    "https://wiki.example.com",
		"https://confluence.internal:8443/confluence": "https://confluence.internal:8443/confluence",
	} {
		if got := confluence.RESTBase(address); got != want {
			t.Errorf("RESTBase(%q) = %q, want %q", address, got, want)
		}
	}
}

// instance is a Confluence that records what it was asked.
type instance struct {
	*httptest.Server

	mu      sync.Mutex
	paths   []string
	queries []string
	auth    []string
	bodies  []map[string]any
	reply   func(path string) (int, string)
}

func newInstance(t *testing.T, reply func(path string) (int, string)) *instance {
	t.Helper()
	inst := &instance{reply: reply}
	inst.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(req.Body).Decode(&body)
		inst.mu.Lock()
		inst.paths = append(inst.paths, req.URL.Path)
		inst.queries = append(inst.queries, req.URL.RawQuery)
		inst.auth = append(inst.auth, req.Header.Get("Authorization"))
		inst.bodies = append(inst.bodies, body)
		inst.mu.Unlock()

		status, payload := inst.reply(req.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(payload))
	}))
	t.Cleanup(inst.Close)
	return inst
}

func (i *instance) lastQuery() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	if len(i.queries) == 0 {
		return ""
	}
	return i.queries[len(i.queries)-1]
}

func client(t *testing.T, inst *instance) *confluence.Client {
	t.Helper()
	c, err := confluence.NewClient(confluence.ClientOptions{URL: inst.URL, Token: "t"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A SEARCH SCOPED TO NOTHING, ON THE ORG CREDENTIAL, IS REFUSED.
//
// An empty scope plus a seat riding the shared org account means searching
// the whole instance — which is how one seat reads a page its own account
// never could.
func TestAnUnscopedSearchOnTheOrgCredentialIsRefused(t *testing.T) {
	t.Parallel()
	inst := newInstance(t, func(string) (int, string) {
		t.Error("a request was made for a search that should have been refused")
		return 200, `{"results":[]}`
	})
	searcher := confluence.NewSearcher(confluence.SearcherOptions{Org: client(t, inst)})

	o := &org.Organization{Name: "nimbus"}
	o.Normalize()
	if searcher.CanSearch(&org.Role{Name: "SWE"}, o) {
		t.Fatal("the pre-gate allowed a search that cannot be permitted")
	}
	if hits := searcher.Search(context.Background(), knowledge.Query{
		Text: "how do we deploy", Org: o, Seat: &org.Role{Name: "SWE"},
	}).Hits; len(hits) != 0 {
		t.Fatalf("hits = %+v", hits)
	}
}

// CONFLUENCE RANKS BY KEYWORD AND NOTHING ELSE, AND SAYS SO.
//
// The site's CQL search is the whole of this backend's ranking — the engine
// embeds nothing here — so `modes` offers keyword alone, a hybrid search is
// served as keyword and says it was, and a semantic one answers nothing
// without asking the site at all: a keyword answer presented as one ranked by
// meaning is the ranking guaranteed not to find what was asked for.
func TestConfluenceIsKeywordOnlyAndSaysSo(t *testing.T) {
	t.Parallel()
	var asked atomic.Int64
	inst := newInstance(t, func(string) (int, string) {
		asked.Add(1)
		return 200, `{"results":[{"id":"1","title":"Deploy runbook",
			"space":{"key":"ENG"},"body":{"storage":{"value":"<p>Run it.</p>"}}}]}`
	})
	seat := &org.Role{Name: "SWE", DeclaredHandle: "swe"}
	searcher := confluence.NewSearcher(confluence.SearcherOptions{
		Org: client(t, inst),
		ForSeat: func(*org.Role) (*confluence.Client, bool) {
			return client(t, inst), true
		},
	})
	o := &org.Organization{Name: "nimbus"}
	o.Normalize()
	query := func(mode knowledge.Mode) knowledge.Result {
		return searcher.Search(context.Background(), knowledge.Query{
			Text: "how do we deploy", Org: o, Seat: seat, Mode: mode,
		})
	}

	for _, mode := range []knowledge.Mode{"", knowledge.ModeKeyword} {
		got := query(mode)
		if len(got.Hits) != 1 || got.ServedMode != knowledge.ModeKeyword ||
			!got.Coverage.Complete {
			t.Errorf("mode %q: %d hits served %q complete %v", mode, len(got.Hits),
				got.ServedMode, got.Coverage.Complete)
		}
		if len(got.Modes) != 1 || got.Modes[0] != knowledge.ModeKeyword {
			t.Errorf("mode %q: modes = %v, want keyword alone", mode, got.Modes)
		}
	}
	if got := query(knowledge.ModeHybrid); got.Degraded != knowledge.DegradedUnsupported {
		t.Errorf("hybrid degraded %q, want unsupported", got.Degraded)
	}
	if got := query(knowledge.ModeKeyword); got.Degraded != knowledge.NotDegraded {
		t.Errorf("keyword degraded %q", got.Degraded)
	}

	before := asked.Load()
	semantic := query(knowledge.ModeSemantic)
	if len(semantic.Hits) != 0 || semantic.ServedMode != "" ||
		semantic.Degraded != knowledge.DegradedUnsupported {
		t.Errorf("semantic served %q with %d hits degraded %q", semantic.ServedMode,
			len(semantic.Hits), semantic.Degraded)
	}
	if asked.Load() != before {
		t.Error("a semantic search asked the site, which has no such ranking")
	}
}

// A SITE THAT FAILS IS A SEARCH THAT DID NOT RUN, never one that found nothing.
//
// Search is best effort and reports no error, so the outcome is the only thing
// that can say the site never answered: no mode served and the coverage not
// complete — which the turn-start block and search_knowledge render as "the
// knowledge base could not be searched". Set the served mode before the call,
// or call a failure complete, and every seat on a company whose wiki is down
// is told the company has written nothing down — and writes a duplicate of a
// page that exists.
func TestASiteThatFailsTheSearchServesNoMode(t *testing.T) {
	t.Parallel()
	var asked atomic.Int64
	inst := newInstance(t, func(string) (int, string) {
		asked.Add(1)
		return 503, `{"message":"service unavailable"}`
	})
	seat := &org.Role{Name: "SWE", DeclaredHandle: "swe"}
	searcher := confluence.NewSearcher(confluence.SearcherOptions{
		Org: client(t, inst),
		ForSeat: func(*org.Role) (*confluence.Client, bool) {
			return client(t, inst), true
		},
	})
	o := &org.Organization{Name: "nimbus"}
	o.Normalize()

	got := searcher.Search(context.Background(), knowledge.Query{
		Text: "how do we deploy", Org: o, Seat: seat, Mode: knowledge.ModeKeyword,
	})
	if asked.Load() == 0 {
		t.Fatal("the site was never asked, so this certified a gate, not a failure")
	}
	if len(got.Hits) != 0 || got.ServedMode != "" || got.Coverage.Complete {
		t.Errorf("a failed search answered %d hits, served %q, complete %v — "+
			"want none, nothing served, not complete", len(got.Hits), got.ServedMode,
			got.Coverage.Complete)
	}
}

// A SITE THAT REFUSES THE SEAT'S CREDENTIAL SAYS SO: a 401 or 403 is the
// credential's to fix, so the answer marks the vendor's refusal rather than a
// site that could not be searched, and a 503 still is the latter.
func TestASiteThatRefusesTheCredentialMarksTheVendorsRefusal(t *testing.T) {
	t.Parallel()
	for status, refused := range map[int]int{403: 403, 401: 401, 503: 0} {
		for _, own := range []bool{true, false} {
			inst := newInstance(t, func(string) (int, string) {
				return status, `{"message":"no"}`
			})
			seat := &org.Role{Name: "SWE", DeclaredHandle: "swe"}
			opts := confluence.SearcherOptions{Org: client(t, inst)}
			if own {
				opts.ForSeat = func(*org.Role) (*confluence.Client, bool) { return client(t, inst), true }
			}
			searcher := confluence.NewSearcher(opts)
			// THE COMPANY'S CONNECTION searches only a scoped company.
			o := &org.Organization{Name: "nimbus", KnowledgeScope: []string{"ENG"}}
			o.Normalize()
			got := searcher.Search(context.Background(), knowledge.Query{
				Text: "how do we deploy", Org: o, Seat: seat, Mode: knowledge.ModeKeyword,
			})
			if got.VendorStatus != refused || (refused != 0 && got.VendorSelf != own) || len(got.Hits) != 0 ||
				got.Coverage.Complete {
				t.Errorf("a %d on its own credential %v answered status %d, own %v, %d hits, complete %v; want %d",
					status, own, got.VendorStatus, got.VendorSelf, len(got.Hits), got.Coverage.Complete, refused)
			}
		}
	}
}

// A SEAT WITH ITS OWN CREDENTIAL SEARCHES UNSCOPED, because Confluence's own
// ACLs bound what comes back.
func TestASeatWithItsOwnCredentialSearchesUnscoped(t *testing.T) {
	t.Parallel()
	inst := newInstance(t, func(string) (int, string) {
		return 200, `{"results":[{"id":"1","title":"Deploy runbook",
			"space":{"key":"ENG"},"body":{"storage":{"value":"<p>Run the pipeline.</p>"}}}]}`
	})
	seat := &org.Role{Name: "SWE", DeclaredHandle: "swe"}
	searcher := confluence.NewSearcher(confluence.SearcherOptions{
		Org: client(t, inst),
		ForSeat: func(*org.Role) (*confluence.Client, bool) {
			return client(t, inst), true
		},
	})
	o := &org.Organization{Name: "nimbus"}
	o.Normalize()

	if !searcher.CanSearch(seat, o) {
		t.Fatal("a seat with its own credential was refused the pre-gate")
	}
	hits := searcher.Search(context.Background(), knowledge.Query{
		Text: "how do we deploy", Org: o, Seat: seat,
	}).Hits
	if len(hits) != 1 || hits[0].Title != "Deploy runbook" {
		t.Fatalf("hits = %+v", hits)
	}
	if hits[0].Snippet != "Run the pipeline." {
		t.Errorf("snippet = %q", hits[0].Snippet)
	}
	// A SITE PAGE NAMES NOBODY AND IS EXTERNAL (ADR-0040): a search result
	// never says one person wrote every word, and the site is not the
	// company's alone.
	if got, want := hits[0].Provenance, (provenance.Label{Source: provenance.SourcePageBody,
		Trust: provenance.TrustExternal}); !reflect.DeepEqual(got, want) {
		t.Errorf("the hit is labelled %+v, want %+v", got, want)
	}
	if q := inst.lastQuery(); !strings.Contains(q, "type+%3D+page") {
		t.Errorf("query = %q", q)
	}
	if strings.Contains(inst.lastQuery(), "space+IN") {
		t.Error("an unscoped search sent a space filter")
	}
}

// A CONFIGURED SCOPE NARROWS THE QUERY, and it is the ORG-WIDE scope: a
// unit's own space is its identity, and letting an identity double as a read
// scope is how an agent ends up unable to read the page it was told to
// follow.
func TestAConfiguredScopeNarrowsTheQuery(t *testing.T) {
	t.Parallel()
	inst := newInstance(t, func(string) (int, string) { return 200, `{"results":[]}` })
	searcher := confluence.NewSearcher(confluence.SearcherOptions{Org: client(t, inst)})

	o := &org.Organization{Name: "nimbus"}
	o.KnowledgeScope = []string{"handbook", "ENG"}
	o.Units = []*org.Unit{{Name: "Ops", Space: "OPS"}}
	o.Normalize()

	searcher.Search(context.Background(), knowledge.Query{
		Text: "deploy", Org: o, Seat: &org.Role{Name: "SWE"},
	})
	q := inst.lastQuery()
	for _, want := range []string{"HANDBOOK", "ENG"} {
		if !strings.Contains(q, want) {
			t.Errorf("the scope is missing %s: %s", want, q)
		}
	}
	if strings.Contains(q, "OPS") {
		t.Error("a unit's own space narrowed the org-wide read scope")
	}
}

// AN AUTO-DRAFTED SKILL MUST NOT REACH A SEAT'S SEARCH during its review
// window, and the exclusion has TWO tests because the first can silently stop
// matching.
func TestAutoDraftsAreHiddenByAncestorAndByTitle(t *testing.T) {
	t.Parallel()
	inst := newInstance(t, func(string) (int, string) {
		return 200, `{"results":[
			{"id":"1","title":"Draft by ancestor","space":{"key":"ENG"},
			 "ancestors":[{"title":"Auto-Drafted Skills"}],
			 "body":{"storage":{"value":"<p>unreviewed</p>"}}},
			{"id":"2","title":"[Auto-draft] Draft by title","space":{"key":"ENG"},
			 "body":{"storage":{"value":"<p>unreviewed</p>"}}},
			{"id":"3","title":"Real page","space":{"key":"ENG"},
			 "body":{"storage":{"value":"<p>reviewed</p>"}}}]}`
	})
	searcher := confluence.NewSearcher(confluence.SearcherOptions{
		Org: client(t, inst),
		ForSeat: func(*org.Role) (*confluence.Client, bool) {
			return client(t, inst), true
		},
	})
	o := &org.Organization{Name: "nimbus"}
	o.Normalize()

	hits := searcher.Search(context.Background(), knowledge.Query{
		Text: "deploy", Org: o, Seat: &org.Role{Name: "SWE"},
	}).Hits
	if len(hits) != 1 || hits[0].Title != "Real page" {
		t.Fatalf("an unreviewed draft reached a seat's search: %+v", hits)
	}
}

// THE SKILLS SPACE IS MACHINERY, not knowledge: a tool skill is injected into
// a phase by the engine, and a seat handed one as a search hit would follow it
// as an instruction.
func TestTheSkillsSpaceIsNotKnowledge(t *testing.T) {
	t.Parallel()
	inst := newInstance(t, func(string) (int, string) {
		return 200, `{"results":[
			{"id":"1","title":"A skill","space":{"key":"TS"},
			 "body":{"storage":{"value":"<p>x</p>"}}},
			{"id":"2","title":"A page","space":{"key":"ENG"},
			 "body":{"storage":{"value":"<p>y</p>"}}}]}`
	})
	searcher := confluence.NewSearcher(confluence.SearcherOptions{
		Org: client(t, inst), SkillsSpace: "ts",
		ForSeat: func(*org.Role) (*confluence.Client, bool) {
			return client(t, inst), true
		},
	})
	o := &org.Organization{Name: "nimbus"}
	o.Normalize()

	hits := searcher.Search(context.Background(), knowledge.Query{
		Text: "x", Org: o, Seat: &org.Role{Name: "SWE"},
	}).Hits
	if len(hits) != 1 || hits[0].Container != "ENG" {
		t.Fatalf("a tool-skill page was returned as knowledge: %+v", hits)
	}
}

// A SEARCH NEVER FAILS THE CALLER: a turn must not die because a wiki was
// slow, so every failure path is an empty result.
func TestASearchFailureIsAnEmptyBlock(t *testing.T) {
	t.Parallel()
	inst := newInstance(t, func(string) (int, string) {
		return 500, `{"message":"the instance is unwell"}`
	})
	searcher := confluence.NewSearcher(confluence.SearcherOptions{
		Org: client(t, inst),
		ForSeat: func(*org.Role) (*confluence.Client, bool) {
			return client(t, inst), true
		},
	})
	o := &org.Organization{Name: "nimbus"}
	o.Normalize()
	if hits := searcher.Search(context.Background(), knowledge.Query{
		Text: "deploy", Org: o, Seat: &org.Role{Name: "SWE"},
	}).Hits; hits != nil {
		t.Fatalf("hits = %+v", hits)
	}
}

// THE CQL IS ESCAPED, or a page title with a quote in it would end the
// literal early and the query would mean something nobody wrote.
func TestTheQueryIsEscapedAndCapped(t *testing.T) {
	t.Parallel()
	got := confluence.BuildCQL(`say "hello" \ now`, []string{`EN"G`}, false)
	if !strings.Contains(got, `\"hello\"`) || !strings.Contains(got, `\\`) {
		t.Fatalf("cql = %s", got)
	}
	if !strings.Contains(got, `"EN\"G"`) {
		t.Errorf("the space key was not escaped: %s", got)
	}
	// THE QUERY REACHES THE SERVER WHOLE. A cap here does not make a long
	// query safe, it makes it a DIFFERENT query — one that returns
	// plausible pages for terms the seat never asked about, with nothing
	// saying so. The terms only: "text ~" itself contains an x, which is
	// exactly the kind of thing an assertion over the whole string gets
	// wrong.
	whole := strings.Repeat("x", 250)
	long := confluence.BuildCQL(whole, nil, true)
	_, terms, _ := strings.Cut(long, `text ~ "`)
	terms = strings.TrimSuffix(terms, `"`)
	if terms != whole {
		t.Errorf("a long query was cut to %d of %d characters", len(terms), len(whole))
	}
	// And never mid-rune: a cut inside a multi-byte character would put
	// invalid UTF-8 inside a quoted CQL literal.
	cjk := strings.Repeat("日本語", 100)
	_, cjkTerms, _ := strings.Cut(confluence.BuildCQL(cjk, nil, true), `text ~ "`)
	if strings.TrimSuffix(cjkTerms, `"`) != cjk {
		t.Error("a non-ASCII query did not reach the server whole")
	}
	// AN EMPTY RESULT IS A REFUSAL, and the caller skips the request.
	if confluence.BuildCQL("deploy", nil, false) != "" {
		t.Error("an unscoped search on the org credential built a query")
	}
	if confluence.BuildCQL("   ", []string{"ENG"}, true) != "" {
		t.Error("an empty query built a search")
	}
}

// STORAGE FORMAT BECOMES PROSE, and the block boundaries survive — a page
// whose bulleted list collapses into one sentence reads to a model as a
// different document.
func TestFlatteningKeepsBlockBoundaries(t *testing.T) {
	t.Parallel()
	got := confluence.Flatten(
		`<p>Steps:</p><ul><li>open the app</li><li>log in</li></ul>` +
			`<p>Then &amp; only then<br/>call support.</p>`)
	for _, want := range []string{"Steps:", "open the app", "log in", "Then & only then"} {
		if !strings.Contains(got, want) {
			t.Errorf("flattened text is missing %q:\n%s", want, got)
		}
	}
	// THE NEWLINES ARE THE POINT, not merely that the words are apart: a
	// page whose bulleted list collapses onto one line reads to a model as
	// a paragraph rather than as a list of steps.
	lines := strings.Split(got, "\n")
	var onItsOwnLine int
	for _, line := range lines {
		if strings.TrimSpace(line) == "open the app" || strings.TrimSpace(line) == "log in" {
			onItsOwnLine++
		}
	}
	if onItsOwnLine != 2 {
		t.Errorf("the list items did not survive as lines:\n%q", got)
	}
	if strings.Contains(got, "<") {
		t.Errorf("markup survived:\n%s", got)
	}
}

// A SKILL PAGE DECODES FROM BOTH CODE-BLOCK SHAPES, because which one a page
// carries depends on how it was authored — and an undecodable skill page is
// indistinguishable from an ordinary page.
func TestASkillPageDecodesFromEitherShape(t *testing.T) {
	t.Parallel()
	frontmatter := "key: deploy\ntrigger:\n  tool: run_pipeline"
	macro := `<ac:structured-macro ac:name="code"><ac:parameter ac:name="language">yaml` +
		`</ac:parameter><ac:plain-text-body><![CDATA[` + frontmatter +
		`]]></ac:plain-text-body></ac:structured-macro><p>Always tag the release.</p>`
	plain := `<pre><code>` + frontmatter + `</code></pre><p>Always tag the release.</p>`

	for name, storage := range map[string]string{"macro": macro, "pre/code": plain} {
		got := confluence.DecodeSkillPage(storage)
		if !strings.Contains(got, "key: deploy") || !strings.Contains(got, "Always tag the release") {
			t.Errorf("%s decoded to:\n%s", name, got)
		}
	}
	// AN ORDINARY PAGE IS NOT A BROKEN SKILL. Reporting one as such would
	// fill the log with findings nobody can act on.
	if got := confluence.DecodeSkillPage(`<p>Just some notes.</p>`); got != "" {
		t.Errorf("an ordinary page decoded as a skill: %q", got)
	}
}

// THE ENCODE IS THE INVERSE OF THE DECODE. A skill promoted from a draft is
// re-written, and a round trip that changed what the page means would change
// what every seat is told.
//
// THE ASSERTION THAT MATTERS IS THE PARSER'S, not a substring: a decode that
// kept every character but dropped the `---` delimiters round-trips
// perfectly by eye and is admitted as an ordinary page by the only consumer
// there is, which is exactly how a Confluence-backed company ran with a
// permanently empty tool-skill catalogue and no error anywhere.
func TestASkillPageRoundTripsIntoSomethingTheParserAccepts(t *testing.T) {
	t.Parallel()
	frontmatter := "key: deploy\ntitle: Deploying\nsummary: How we deploy.\n" +
		"phases: [execute]\ntrigger:\n  tool: run_pipeline"
	storage := confluence.EncodeSkillPage(frontmatter, "Always tag the release.")
	got := confluence.DecodeSkillPage(storage)
	if !skills.IsSkill(got) {
		t.Fatalf("the parser does not see a skill in:\n%s", got)
	}
	skill, err := skills.Parse(got, skills.Source{})
	if err != nil {
		t.Fatalf("Parse: %v\n%s", err, got)
	}
	if skill.Key != "deploy" {
		t.Errorf("key = %q", skill.Key)
	}
	if !strings.Contains(skill.Body, "Always tag the release.") {
		t.Errorf("the body did not survive: %q", skill.Body)
	}
}

// AN ORDINARY PAGE STAYS ORDINARY through the same path. The decode is what
// separates a space's home page from a broken skill, and a version that
// fenced everything would report a finding on every page in the space.
func TestAnOrdinaryPageIsNotAdmittedAsASkill(t *testing.T) {
	t.Parallel()
	if got := confluence.DecodeSkillPage("<p>Just some notes.</p>"); got != "" {
		t.Fatalf("an ordinary page decoded to %q", got)
	}
	// A leading code block that is NOT frontmatter is still not a skill:
	// the parser decides, and it wants a trigger.
	storage := confluence.EncodeSkillPage("just: some yaml", "Notes.")
	if skills.IsSkill(confluence.DecodeSkillPage(storage)) {
		t.Error("a triggerless page was admitted as a skill")
	}
}

// --- routing ---------------------------------------------------------- //

func registry(t *testing.T) *notify.Registry {
	t.Helper()
	o := &org.Organization{Name: "nimbus", Roles: []*org.Role{
		{Name: "Eng Lead", DeclaredHandle: "lead"},
		{Name: "SWE", DeclaredHandle: "swe"},
		{Name: "Writer", DeclaredHandle: "writer"},
	}}
	o.Normalize()
	reg := notify.NewRegistry(o, nil)
	for id, handle := range map[string]string{
		acctLead: "lead", acctSWE: "swe", acctWriter: "writer",
	} {
		if err := reg.Register(confluence.Backend, id, handle); err != nil {
			t.Fatal(err)
		}
	}
	return reg
}

func parser(t *testing.T, mutate func(*confluence.ParserOptions)) *confluence.Parser {
	t.Helper()
	opts := confluence.ParserOptions{
		SiteURL:     "https://wiki.example.com",
		Leads:       map[string]string{"ENG": "lead"},
		SkillsSpace: "TS",
	}
	if mutate != nil {
		mutate(&opts)
	}
	return confluence.NewParser(opts)
}

// A notification carries an EXCERPT of a changed page, and it has to say so.
// The bound is one of the few here that earns its place — the page is
// re-readable through the seat's own tools and most recipients read this and
// drop it — but it used to be applied by a helper that also cut at the first
// newline or ". " BEFORE any limit, so a page arrived decapitated to its
// opening sentence, silently, whatever the budget.
func TestAPageExcerptSaysItIsAnExcerpt(t *testing.T) {
	t.Parallel()
	long := "<p>" + strings.Repeat("the deploy runbook step four is wrong. ", 60) + "</p>"
	got := route(t, parser(t, nil), pageEvent("page_updated", "ENG", long, acctWriter))
	if len(got) == 0 {
		t.Fatal("the page change routed to nobody")
	}
	if !strings.Contains(got[0].Body, "Excerpt") {
		t.Errorf("a cut page excerpt does not say it was cut:\n%s", got[0].Body)
	}

	// A SHORT page is carried whole and says nothing — and, critically, more
	// than its first sentence: the old helper stopped at the first ". "
	// regardless of length.
	short := "<p>First sentence. Second sentence. Third.</p>"
	got = route(t, parser(t, nil), pageEvent("page_updated", "ENG", short, acctWriter))
	if len(got) == 0 {
		t.Fatal("the short page change routed to nobody")
	}
	if !strings.Contains(got[0].Body, "Third.") {
		t.Errorf("a short page was decapitated at its first sentence: %q", got[0].Body)
	}
	if strings.Contains(got[0].Body, "Excerpt") {
		t.Errorf("a whole page claimed to be an excerpt: %q", got[0].Body)
	}
}

func pageEvent(event, space, storage, actor string) types.RawWebhook {
	return types.RawWebhook{Body: map[string]any{
		"event": event,
		"user":  map[string]any{"accountId": actor, "displayName": "Ana"},
		"page": map[string]any{
			"id": "1001", "title": "Deploy runbook",
			"space": map[string]any{"key": space},
			"body":  map[string]any{"storage": map[string]any{"value": storage}},
		},
	}}
}

func route(t *testing.T, p *confluence.Parser, w types.RawWebhook) []notify.Routed {
	t.Helper()
	out, err := p.Parse(context.Background(), w, registry(t))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return out
}

// BEING MENTIONED IS THE ONE DIRECTED ASK a wiki produces, and it outranks
// the space fallback.
func TestAMentionReachesTheColleagueNamed(t *testing.T) {
	t.Parallel()
	storage := `<p>Can <ri:user ri:account-id="` + acctSWE + `"/> confirm this?</p>`
	got := route(t, parser(t, nil), pageEvent("page_updated", "ENG", storage, acctWriter))
	if len(got) != 1 {
		t.Fatalf("want one copy, got %d", len(got))
	}
	if got[0].To.ExternalIDs[0] != acctSWE {
		t.Errorf("addressed to %+v", got[0].To)
	}
	if got[0].Metadata[confluence.RoutedViaField] != confluence.ViaMention {
		t.Errorf("routed via %q", got[0].Metadata[confluence.RoutedViaField])
	}
}

// A DATA CENTER MENTION IS SPELLED DIFFERENTLY, and a parser that knew one
// spelling would route nothing on the other — silently, because "nobody was
// mentioned" is an ordinary answer.
func TestADataCentreMentionAlsoRoutes(t *testing.T) {
	t.Parallel()
	storage := `<p>Ping <ri:user ri:userkey="` + acctSWE + `"/></p>`
	got := route(t, parser(t, nil), pageEvent("page_updated", "ENG", storage, acctWriter))
	if len(got) != 1 || got[0].To.ExternalIDs[0] != acctSWE {
		t.Fatalf("copies = %+v", got)
	}
}

// A PAGE NOBODY WAS NAMED IN REACHES THE SPACE'S LEAD — not as a request,
// which the prompt is careful about, but because a space's documentation
// changing under a team is something its lead is the only one positioned to
// notice.
func TestAnUnattributedPageChangeReachesTheSpaceLead(t *testing.T) {
	t.Parallel()
	got := route(t, parser(t, nil), pageEvent("page_updated", "ENG", "<p>edited</p>", acctOther))
	if len(got) != 1 || got[0].To.Handle != "lead" {
		t.Fatalf("copies = %+v", got)
	}
	if got[0].Metadata[confluence.RoutedViaField] != confluence.ViaSpaceLead {
		t.Errorf("routed via %q", got[0].Metadata[confluence.RoutedViaField])
	}
}

// THE LEAD'S OWN EDIT MUST NOT RE-TRIGGER THE LEAD, or a lead writing in
// their own team's space wakes themselves for as long as nobody looks.
func TestTheLeadIsNotWokenByTheirOwnEdit(t *testing.T) {
	t.Parallel()
	if got := route(t, parser(t, nil),
		pageEvent("page_updated", "ENG", "<p>edited</p>", acctLead)); len(got) != 0 {
		t.Fatalf("the lead woke themselves: %+v", got)
	}
}

// THE SKILLS SPACE IS INDEXED AND NEVER ROUTED: a seat woken because its own
// company's prompt fragment changed has nothing to do about it — but the
// registry has to hear about every change, including that one.
func TestTheSkillsSpaceIsIndexedAndNotRouted(t *testing.T) {
	t.Parallel()
	var indexed []confluence.PageChange
	p := parser(t, func(o *confluence.ParserOptions) {
		// THE SKILLS SPACE HAS A LEAD in this fixture, deliberately:
		// without one the space fallback would find nobody and the test
		// would pass with the exclusion removed.
		o.Leads = map[string]string{"ENG": "lead", "TS": "lead"}
		o.OnPage = func(_ context.Context, change confluence.PageChange) error {
			indexed = append(indexed, change)
			return nil
		}
	})
	if got := route(t, p, pageEvent("page_updated", "TS", "<p>a skill</p>", acctWriter)); len(got) != 0 {
		t.Fatalf("a skills-space page woke somebody: %+v", got)
	}
	want := confluence.PageChange{PageID: "1001", Space: "TS"}
	if len(indexed) != 1 || indexed[0] != want {
		t.Fatalf("the indexer saw %+v, want %+v", indexed, want)
	}
}

// THE INDEXER HEARS EVERY PAGE CHANGE IN EVERY SPACE, AND NOTHING ELSE.
//
// Every space, because a page moved out of the skills space is announced from
// the space it moved to, and only the index knows it used to hold a skill.
// Page changes only, because a comment or a blog post never changes what a
// page says, and reading the page again for one would spend a request per
// comment across the whole wiki. A trash or a delete is a page change like any
// other: the index reads the page back and the wiki's answer drops it.
func TestTheIndexerHearsPageChangesOnly(t *testing.T) {
	t.Parallel()
	var indexed []confluence.PageChange
	p := parser(t, func(o *confluence.ParserOptions) {
		o.OnPage = func(_ context.Context, change confluence.PageChange) error {
			indexed = append(indexed, change)
			return nil
		}
	})
	for _, event := range []string{
		"page_created", "page_updated", "page_trashed", "page_removed",
		"blog_created", "blog_updated", "comment_created", "comment_updated",
		"label_added",
	} {
		route(t, p, pageEvent(event, "ENG", "<p>x</p>", acctWriter))
	}
	want := slices.Repeat([]confluence.PageChange{{PageID: "1001", Space: "ENG"}}, 4)
	if !slices.Equal(indexed, want) {
		t.Fatalf("the indexer saw %+v, want %+v", indexed, want)
	}
}

// SPACE BOOKKEEPING NAMES NOBODY. Routing a label or a permission change
// spends a turn on "somebody added a label".
func TestEventsThatConcernNobodyRouteNothing(t *testing.T) {
	t.Parallel()
	p := parser(t, nil)
	for _, event := range []string{
		"label_added", "space_permissions_updated", "attachment_created", "",
	} {
		if got := route(t, p, pageEvent(event, "ENG", "<p>x</p>", acctWriter)); len(got) != 0 {
			t.Errorf("%q produced %d notification(s)", event, len(got))
		}
	}
}

// A SPACE NOBODY LEADS ROUTES TO NOBODY rather than to a guess.
func TestAnUnmappedSpaceRoutesToNobody(t *testing.T) {
	t.Parallel()
	if got := route(t, parser(t, nil),
		pageEvent("page_updated", "OPS", "<p>x</p>", acctWriter)); len(got) != 0 {
		t.Fatalf("copies = %+v", got)
	}
}

// THE TRIGGER CARRIES AN EXTRACT AND A POINTER, never the whole page: a wiki
// page can be tens of kilobytes, and most recipients read the trigger and
// drop it.
func TestTheTriggerIsAnExtractAndAPointer(t *testing.T) {
	t.Parallel()
	long := "<p>" + strings.Repeat("word ", 500) + "</p>"
	got := route(t, parser(t, nil), pageEvent("page_updated", "ENG", long, acctWriter))
	if len(got) != 1 {
		t.Fatalf("copies = %+v", got)
	}
	if len(got[0].Body) > 700 {
		t.Errorf("the whole page travelled: %d bytes", len(got[0].Body))
	}
	if got[0].Metadata["url"] != "https://wiki.example.com/wiki/spaces/ENG/pages/1001" {
		t.Errorf("url = %q", got[0].Metadata["url"])
	}
	if !(confluence.Prompt{}).RequiresRecon(got[0].Inbound) {
		t.Error("an extract was not marked as a pointer")
	}
	rendered := (confluence.Prompt{}).Build(got[0].Inbound, nil)
	if !strings.Contains(rendered, "## Get full context") {
		t.Errorf("the prompt does not send the seat to the page:\n%s", rendered)
	}
}

// A WIKI CHANGE IS NOT A REQUEST, and the prompt has to say so — a wiki
// whose comments are acknowledgements is a wiki whose comments nobody reads.
func TestTheSpacePromptTellsTheLeadSilenceIsOrdinary(t *testing.T) {
	t.Parallel()
	got := route(t, parser(t, nil), pageEvent("page_updated", "ENG", "<p>x</p>", acctWriter))
	rendered := (confluence.Prompt{}).Build(got[0].Inbound, nil)
	if !strings.Contains(rendered, "Staying silent is the ordinary outcome") {
		t.Fatalf("the prompt frames a page edit as a request:\n%s", rendered)
	}
	// A MENTION IS the exception, and gets the evaluation framing.
	mention := route(t, parser(t, nil), pageEvent("page_updated", "ENG",
		`<p><ri:user ri:account-id="`+acctSWE+`"/> thoughts?</p>`, acctWriter))
	if got := (confluence.Prompt{}).Build(mention[0].Inbound, nil); !strings.Contains(got, "mentioned") {
		t.Errorf("a mention was framed as space activity:\n%s", got)
	}
}

// A SUBSCRIBER IS NOT TOLD IT LEADS THE SPACE.
//
// The lead's prompt says it was reached because nobody had worked on the page,
// and that mentioning a teammate sends the next change to them instead. A
// subscriber worked on the page — that is why it is subscribed — and a mention
// subscribes the teammate without unsubscribing anybody, so a subscriber's
// copy that rendered the lead's prompt was three false sentences. Both still
// hear that silence is the ordinary outcome: neither was asked anything.
func TestASubscriberIsNotGivenTheLeadsPrompt(t *testing.T) {
	t.Parallel()
	got := route(t, parser(t, withWatchers(newWatchList("swe"))),
		pageEvent("page_updated", "ENG", "<p>Words.</p>", acctWriter))
	if len(got) != 1 || got[0].Metadata[confluence.RoutedViaField] != confluence.ViaWatcher {
		t.Fatalf("want one subscriber copy, got %v", viaOf(got))
	}
	subscriber := (confluence.Prompt{}).Build(got[0].Inbound, nil)
	lead := route(t, parser(t, nil), pageEvent("page_updated", "ENG", "<p>Words.</p>", acctWriter))
	if len(lead) != 1 || lead[0].Metadata[confluence.RoutedViaField] != confluence.ViaSpaceLead {
		t.Fatalf("want one space-lead copy, got %v", viaOf(lead))
	}
	leadText := (confluence.Prompt{}).Build(lead[0].Inbound, nil)
	for _, leadOnly := range []string{"lead of the team that owns the space", "@mention them"} {
		if strings.Contains(subscriber, leadOnly) {
			t.Errorf("the subscriber was told %q:\n%s", leadOnly, subscriber)
		}
		if !strings.Contains(leadText, leadOnly) {
			t.Errorf("the lead was not told %q:\n%s", leadOnly, leadText)
		}
	}
	const ordinary = "Staying silent is the ordinary outcome"
	if !strings.Contains(subscriber, ordinary) || !strings.Contains(leadText, ordinary) {
		t.Errorf("one of the two was not told %q:\nsubscriber:\n%s\nlead:\n%s",
			ordinary, subscriber, leadText)
	}
	if !strings.Contains(subscriber, "page you follow") {
		t.Errorf("the subscriber is not told why it is reading this:\n%s", subscriber)
	}
}

// THE PAGE IS THE CONVERSATION, so a burst of edits coalesces into one
// trigger rather than one turn each.
func TestThePageIsTheConversation(t *testing.T) {
	t.Parallel()
	meta := map[string]string{"page_id": "1001", "space": "ENG"}
	if got := (confluence.Prompt{}).PartitionKey(meta, ""); got != "1001" {
		t.Fatalf("partition key = %q", got)
	}
	// AND THE TWO KEYS COINCIDE: a page is one object that is both the
	// merge unit and the durable thread, so an identity that diverged from
	// the key would file the page's history where the next edit on it never
	// looks.
	if got := (confluence.Prompt{}).ConversationIdentity(meta, ""); got != "1001" {
		t.Fatalf("conversation identity = %q, want the page id the key uses", got)
	}
}

// AND A COMMENT NAMES ITS PAGE THROUGH ITS CONTAINER.
//
// Both inbound shapes tolerate a comment payload with no top-level `page` —
// the Forge relay only lifts a container it was given, and Parse itself
// accepts comment-without-page. The page id is the whole conversation key
// here, so reading it from the top-level object alone left such a comment
// with no key: it fell back to its own event id and coalesced with nothing,
// and three comments on one page while the seat was busy ran three turns.
func TestACommentWithNoTopLevelPageStillNamesItsPage(t *testing.T) {
	t.Parallel()
	body := map[string]any{
		"event": "comment_created",
		"user":  map[string]any{"accountId": acctWriter, "displayName": "Ana"},
		"comment": map[string]any{
			"id":    "5001",
			"title": "Re: Deploy runbook",
			"space": map[string]any{"key": "ENG"},
			"body":  map[string]any{"storage": map[string]any{"value": "<p>looks right</p>"}},
			"container": map[string]any{
				"id": "1001", "title": "Deploy runbook",
			},
		},
	}
	got := route(t, parser(t, nil), types.RawWebhook{Body: body})
	if len(got) == 0 {
		t.Fatal("a comment with no top-level page routed nowhere")
	}
	if id := got[0].Metadata["page_id"]; id != "1001" {
		t.Fatalf("page_id = %q, want the container's — an empty one keys the "+
			"comment on its own event id and coalesces with nothing", id)
	}
	if key := (confluence.Prompt{}).PartitionKey(got[0].Metadata, ""); key != "1001" {
		t.Fatalf("partition key = %q", key)
	}
}

// A PAGE SNAPSHOT COLLAPSES IN A DIGEST and a comment does not: five saves
// is the same page five times, where five comments are five things somebody
// said.
func TestADigestCollapsesPageSnapshots(t *testing.T) {
	t.Parallel()
	if got := (confluence.Prompt{}).DigestBody("page_updated", "the whole page"); got != "" {
		t.Errorf("a page snapshot survived a digest: %q", got)
	}
	if got := (confluence.Prompt{}).DigestBody("comment_created", "what somebody said"); got == "" {
		t.Error("a comment was collapsed")
	}
}

// --- page subscriptions ------------------------------------------------ //

// watchList is the engine's page-subscription list, as the parser sees it.
type watchList struct {
	mu    sync.Mutex
	pages map[string]map[string]bool
	err   error
	// reads counts membership tests, so a test can assert the read is one
	// call whatever the page's history — the reason the seam is a
	// membership test rather than an enumeration.
	reads int
}

func newWatchList(subscribed ...string) *watchList {
	w := &watchList{pages: map[string]map[string]bool{}}
	for _, handle := range subscribed {
		w.set("1001", handle)
	}
	return w
}

func (w *watchList) set(page, handle string) {
	if w.pages[page] == nil {
		w.pages[page] = map[string]bool{}
	}
	w.pages[page][handle] = true
}

func (w *watchList) Watching(_ context.Context, page string, handles []string) (map[string]bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.reads++
	if w.err != nil {
		return nil, w.err
	}
	out := map[string]bool{}
	for _, handle := range handles {
		if w.pages[page][handle] {
			out[handle] = true
		}
	}
	return out, nil
}

func (w *watchList) Watch(_ context.Context, page, handle string, _ time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return w.err
	}
	w.set(page, handle)
	return nil
}

func (w *watchList) watching(page, handle string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.pages[page][handle]
}

func withWatchers(w *watchList) func(*confluence.ParserOptions) {
	return func(o *confluence.ParserOptions) { o.Watchers = w }
}

func viaOf(copies []notify.Routed) []string {
	out := make([]string, 0, len(copies))
	for _, c := range copies {
		out = append(out, c.Metadata[confluence.RoutedViaField])
	}
	return out
}

// A SEAT THAT TOUCHED A PAGE HEARS WHAT HAPPENS NEXT ON IT. Without this every
// change that is not an explicit mention falls through to the space lead —
// including the follow-up to a page the seat edited five minutes ago.
func TestASubscribedSeatIsWokenByLaterActivity(t *testing.T) {
	t.Parallel()
	w := newWatchList("swe")
	got := route(t, parser(t, withWatchers(w)),
		pageEvent("comment_created", "ENG", "<p>Anything else?</p>", acctWriter))
	if len(got) != 1 {
		t.Fatalf("want one copy, got %d: %v", len(got), viaOf(got))
	}
	if got[0].To.Handle != "swe" {
		t.Errorf("addressed to %+v", got[0].To)
	}
	if got[0].Metadata[confluence.RoutedViaField] != confluence.ViaWatcher {
		t.Errorf("routed via %q", got[0].Metadata[confluence.RoutedViaField])
	}
}

// A MENTION SUBSCRIBES THE SEAT NAMED, which is what closes the delegation
// loop the lead-fallback prompt tells a lead to use: mention the right
// teammate and the NEXT change reaches them instead of you.
func TestAMentionSubscribesTheSeatItNames(t *testing.T) {
	t.Parallel()
	w := newWatchList()
	p := parser(t, withWatchers(w))
	// The lead DELEGATES BY COMMENTING, which is exactly what the
	// lead-fallback prompt tells it to do.
	storage := `<p>Can <ri:user ri:account-id="` + acctSWE + `"/> take this?</p>`
	route(t, p, pageEvent("comment_created", "ENG", storage, acctLead))
	if !w.watching("1001", "swe") {
		t.Fatal("the mentioned seat was not subscribed")
	}
	// AND THE LEAD IS NOT SUBSCRIBED BY COMMENTING, or the delegation
	// achieved nothing: every later event would come straight back to it.
	if w.watching("1001", "lead") {
		t.Fatal("commenting subscribed the lead, so the delegation loop never closes")
	}
	// SO THE NEXT EVENT REACHES THE DELEGATE, and only them. This is the
	// whole loop.
	got := route(t, p, pageEvent("comment_created", "ENG", "<p>Bumping.</p>", acctWriter))
	if len(got) != 1 || got[0].To.Handle != "swe" {
		t.Fatalf("the follow-up went to %v (%v)", got, viaOf(got))
	}
}

// AN EDIT IS A CLAIM ON A PAGE; A COMMENT IS OFTEN THE OPPOSITE — handing it
// over. Only the first subscribes its author, which is also the rule
// Confluence applies to people.
func TestOnlyAnEditSubscribesItsAuthor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		event string
		want  bool
	}{
		{"page_updated", true},
		{"page_created", true},
		{"blog_updated", true},
		{"comment_created", false},
		{"comment_updated", false},
	} {
		t.Run(tc.event, func(t *testing.T) {
			t.Parallel()
			w := newWatchList()
			route(t, parser(t, withWatchers(w)),
				pageEvent(tc.event, "ENG", "<p>Words.</p>", acctSWE))
			if got := w.watching("1001", "swe"); got != tc.want {
				t.Errorf("%s subscribed its author = %v, want %v", tc.event, got, tc.want)
			}
		})
	}
}

// AN EDIT SUBSCRIBES THE EDITOR, which is the rule Confluence applies to
// people and the reason a lead who answers a page by hand keeps receiving it.
func TestTouchingAPageSubscribesTheSeatThatTouchedIt(t *testing.T) {
	t.Parallel()
	w := newWatchList()
	p := parser(t, withWatchers(w))
	route(t, p, pageEvent("page_updated", "ENG", "<p>Fixed a typo.</p>", acctSWE))
	if !w.watching("1001", "swe") {
		t.Error("the editing seat was not subscribed")
	}
}

// THE ACTOR IS NEVER NOTIFIED ABOUT ITS OWN ACTION, subscribed or not — that
// is the self-notification loop the whole routing layer is built to avoid.
func TestASubscribedSeatIsNotWokenByItsOwnEdit(t *testing.T) {
	t.Parallel()
	w := newWatchList("swe")
	got := route(t, parser(t, withWatchers(w)),
		pageEvent("page_updated", "ENG", "<p>Fixed a typo.</p>", acctSWE))
	for _, copy := range got {
		if copy.To.Handle == "swe" {
			t.Errorf("the actor was woken by its own edit: %v", viaOf(got))
		}
	}
}

// SUBSCRIBERS AND MENTIONS ARE ONE TIER. Ordering them against each other is
// the wrong question — a mention is a directed ask and a subscription is a
// declared interest, and suppressing either loses a recipient who wanted the
// event.
func TestAMentionAndASubscriptionBothReceiveTheEvent(t *testing.T) {
	t.Parallel()
	w := newWatchList("swe")
	storage := `<p>Can <ri:user ri:account-id="` + acctWriter + `"/> review?</p>`
	got := route(t, parser(t, withWatchers(w)),
		pageEvent("page_updated", "ENG", storage, acctLead))
	if len(got) != 2 {
		t.Fatalf("want two copies, got %d: %v", len(got), viaOf(got))
	}
	reasons := map[string]bool{}
	for _, c := range got {
		reasons[c.Metadata[confluence.RoutedViaField]] = true
	}
	if !reasons[confluence.ViaMention] || !reasons[confluence.ViaWatcher] {
		t.Errorf("reasons = %v", viaOf(got))
	}
}

// ONE SEAT, ONE NOTIFICATION. A seat both mentioned and subscribed must not
// get two copies — that is two turns for one page change.
func TestASeatBothMentionedAndSubscribedIsNotifiedOnce(t *testing.T) {
	t.Parallel()
	w := newWatchList("swe")
	storage := `<p>Can <ri:user ri:account-id="` + acctSWE + `"/> confirm?</p>`
	got := route(t, parser(t, withWatchers(w)),
		pageEvent("page_updated", "ENG", storage, acctLead))
	if len(got) != 1 {
		t.Fatalf("want one copy, got %d: %v", len(got), viaOf(got))
	}
	// UNDER THE STRONGER REASON: being named is a directed ask, and the
	// prompt suppresses the lead-fallback hint on both anyway.
	if got[0].Metadata[confluence.RoutedViaField] != confluence.ViaMention {
		t.Errorf("routed via %q, want the stronger reason",
			got[0].Metadata[confluence.RoutedViaField])
	}
}

// SUBSCRIBERS SUPPRESS THE LEAD FALLBACK, which is the point: a lead who
// delegated stops receiving the page.
func TestASubscriberSuppressesTheSpaceLead(t *testing.T) {
	t.Parallel()
	w := newWatchList("swe")
	got := route(t, parser(t, withWatchers(w)),
		pageEvent("page_updated", "ENG", "<p>Changed.</p>", acctWriter))
	for _, c := range got {
		if c.Metadata[confluence.RoutedViaField] == confluence.ViaSpaceLead {
			t.Errorf("the lead was notified anyway: %v", viaOf(got))
		}
	}
}

// AN UNREADABLE LIST FALLS THROUGH TO THE LEAD — where the event went before
// subscriptions existed. Waking every seat instead would turn a store blip
// into a company-wide interrupt.
func TestAnUnreadableSubscriptionListFallsBackToTheLead(t *testing.T) {
	t.Parallel()
	w := newWatchList("swe")
	w.err = errors.New("the coordination store is unwell")
	got := route(t, parser(t, withWatchers(w)),
		pageEvent("page_updated", "ENG", "<p>Changed.</p>", acctWriter))
	if len(got) != 1 || got[0].Metadata[confluence.RoutedViaField] != confluence.ViaSpaceLead {
		t.Fatalf("got %v (%v)", got, viaOf(got))
	}
}

// A PARSER WITH NO SUBSCRIPTION LIST STILL ROUTES, by mention and space lead
// alone, exactly as it did before the list existed: the list only ever adds
// recipients, so its absence must never cost one.
func TestAParserWithNoSubscriptionListStillRoutes(t *testing.T) {
	t.Parallel()
	got := route(t, parser(t, nil),
		pageEvent("page_updated", "ENG", "<p>Changed.</p>", acctWriter))
	if len(got) != 1 || got[0].Metadata[confluence.RoutedViaField] != confluence.ViaSpaceLead {
		t.Fatalf("got %v (%v)", got, viaOf(got))
	}
}

// THE READ IS ONE CALL whatever the page's history, which is why the seam is
// a membership test rather than an enumeration.
func TestTheSubscriptionReadIsOneCallPerEvent(t *testing.T) {
	t.Parallel()
	w := newWatchList("swe", "writer", "lead")
	route(t, parser(t, withWatchers(w)),
		pageEvent("page_updated", "ENG", "<p>Changed.</p>", acctLead))
	if w.reads != 1 {
		t.Errorf("%d membership reads for one event, want 1", w.reads)
	}
}

// A SKILLS-SPACE PAGE SUBSCRIBES NOBODY. Its events are machinery — excluded
// from routing entirely — and subscribing seats to them would build a list
// that can only ever produce notifications the parser then drops.
func TestASkillsSpacePageSubscribesNobody(t *testing.T) {
	t.Parallel()
	w := newWatchList()
	route(t, parser(t, withWatchers(w)),
		pageEvent("page_updated", "TS", "<p>Changed.</p>", acctSWE))
	if w.watching("1001", "swe") {
		t.Error("a tool-skill page subscribed the seat that edited it")
	}
}

// A PERSON IS NEVER SUBSCRIBED, and never tested. Confluence already watches
// for them and has already notified them natively — and worse, a human found
// "subscribed" would suppress the space-lead fallback in favour of a
// notification the service then skips.
func TestAHumanSeatIsNeitherSubscribedNorWoken(t *testing.T) {
	t.Parallel()
	const acctHuman = "712020:dddd-human"
	humans := func(t *testing.T) *notify.Registry {
		t.Helper()
		o := &org.Organization{Name: "nimbus", Roles: []*org.Role{
			{Name: "Eng Lead", DeclaredHandle: "lead"},
			{Name: "SWE", DeclaredHandle: "swe"},
			{Name: "Dana", Kind: org.KindHuman, Contact: &org.HumanContact{}},
		}}
		o.Normalize()
		reg := notify.NewRegistry(o, nil)
		for id, handle := range map[string]string{
			acctLead: "lead", acctSWE: "swe", acctHuman: "dana",
		} {
			if err := reg.Register(confluence.Backend, id, handle); err != nil {
				t.Fatal(err)
			}
		}
		return reg
	}

	// A PERSON ALREADY IN THE LIST DOES NOT ROUTE, and — the part with
	// teeth — does not suppress the fallback either. Somebody else acts,
	// so the self-ignore cannot mask the rule.
	t.Run("a subscribed person does not route and does not suppress the lead", func(t *testing.T) {
		t.Parallel()
		w := newWatchList()
		w.set("1001", "dana")
		out, err := parser(t, withWatchers(w)).Parse(context.Background(),
			pageEvent("page_updated", "ENG", "<p>Words.</p>", acctSWE), humans(t))
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		if len(out) != 1 || out[0].Metadata[confluence.RoutedViaField] != confluence.ViaSpaceLead {
			t.Fatalf("got %v (%v)", out, viaOf(out))
		}
	})

	// AND EDITING DOES NOT ADD ONE, so the list never grows a party the
	// engine cannot wake.
	t.Run("a person editing a page is not subscribed", func(t *testing.T) {
		t.Parallel()
		w := newWatchList()
		if _, err := parser(t, withWatchers(w)).Parse(context.Background(),
			pageEvent("page_updated", "ENG", "<p>Words.</p>", acctHuman), humans(t)); err != nil {
			t.Fatalf("Parse: %v", err)
		}
		if w.watching("1001", "dana") {
			t.Error("a person was subscribed by editing")
		}
	})

	// NOR DOES BEING MENTIONED, for the same reason: Confluence's own
	// mention notification already reached them.
	t.Run("a person mentioned is not subscribed", func(t *testing.T) {
		t.Parallel()
		w := newWatchList()
		storage := `<p>Hey <ri:user ri:account-id="` + acctHuman + `"/>.</p>`
		if _, err := parser(t, withWatchers(w)).Parse(context.Background(),
			pageEvent("comment_created", "ENG", storage, acctSWE), humans(t)); err != nil {
			t.Fatalf("Parse: %v", err)
		}
		if w.watching("1001", "dana") {
			t.Error("a person was subscribed by being mentioned")
		}
	})
}

// A MENTION IS THE ONE ROUTING THAT IS AN ASK. A watcher is subscribed to a
// page it once touched and a space lead is being told its team's
// documentation moved; a seat obliged to answer either would comment on every
// edit in every space its unit owns.
func TestOnlyAMentionAddressesTheSeat(t *testing.T) {
	t.Parallel()
	addressed := func(via string) bool {
		return (confluence.Prompt{}).Addressed(notify.Inbound{
			Source:   confluence.Backend,
			Metadata: map[string]string{confluence.RoutedViaField: via},
		})
	}
	if !addressed(confluence.ViaMention) {
		t.Error("a mention does not address the seat")
	}
	for _, via := range []string{confluence.ViaWatcher, confluence.ViaSpaceLead, ""} {
		if addressed(via) {
			t.Errorf("%q addresses the seat and is a subscription, not an ask", via)
		}
	}
}

// EACH DEPLOYMENT IS OFFERED ITS OWN WEBHOOK CREDENTIAL, and only its own.
//
// Confluence Cloud signs nothing, so a token in the registered URL is the
// whole check; Data Center signs every delivery and the engine verifies an
// HMAC. A field that cannot apply is not an optional field.
//
// This is now decided by the DECLARED deployment. Derived from the address it
// was wrong on a fresh connect: nothing is typed yet, an empty string reads
// as Data Center, and the Cloud-only token was dropped from the list before
// the address proving the site Cloud had been submitted. A mintable field
// that is not on the list is never minted, so every pass then refused with
// the token empty.
func TestEachDeploymentIsOfferedItsOwnWebhookCredential(t *testing.T) {
	nothing := func(string) (string, bool) { return "", false }
	// SHOWN, not merely declared. A hidden requirement stays on the list so
	// a value the document holds round-trips through a save; what it does
	// not do is ask anybody for one.
	fields := func(cloud bool, in *config.Confluence) map[string]bool {
		out := map[string]bool{}
		for _, r := range confluence.Requirements(in, cloud, nothing) {
			if !r.Hidden {
				out[r.Field] = true
			}
		}
		return out
	}

	// A Cloud company that has connected nothing yet: the token is offered,
	// which is what lets it be minted.
	got := fields(true, &config.Confluence{})
	if !got["webhook_token"] {
		t.Error("a Cloud company is not offered the token its deliveries carry")
	}
	if got["webhook_secret"] {
		t.Error("a Cloud company is offered a signing secret its site never sends")
	}
	// AND ITS SITE IS NOT ASKED FOR AT ALL: the organization key reads it.
	if got["url"] {
		t.Error("a Cloud company is asked for a site its organization already knows")
	}

	got = fields(false, &config.Confluence{URL: "https://wiki.acme.example"})
	if !got["webhook_secret"] {
		t.Error("a Data Center instance is not offered the secret it signs with")
	}
	if got["webhook_token"] {
		t.Error("a Data Center instance is offered a Cloud webhook token")
	}
	if !got["url"] {
		t.Error("a Data Center instance is not asked for its address")
	}
}

// EVERY COPY IS SEQUENCED ON CONFLUENCE'S CLOCK, the delivery's `timestamp`,
// within its delivery window: a mention's copy and the space lead's alike. A
// delivery with no timestamp falls back to its receipt.
//
// Mutation: stamp only one route's copies, or read the page's creationDate,
// and a case goes red.
func TestEveryConfluenceCopyIsSequencedOnConfluencesClock(t *testing.T) {
	t.Parallel()
	stamped := func(w types.RawWebhook, ms any) types.RawWebhook {
		w.Body["timestamp"] = ms
		w.Body["page"].(map[string]any)["creationDate"] = float64(1_000)
		return w
	}
	mention := `<p>Can <ri:user ri:account-id="` + acctSWE + `"/> confirm this?</p>`
	want := time.UnixMilli(1_471_926_091_468).UTC()
	for _, tc := range []struct {
		name string
		w    types.RawWebhook
		at   time.Time
	}{
		{"a mention", stamped(pageEvent("page_updated", "ENG", mention, acctWriter), float64(1_471_926_091_468)), want},
		{"the space lead", stamped(pageEvent("page_updated", "ENG", "<p>edited</p>", acctOther), float64(1_471_926_091_468)), want},
		{"no timestamp", stamped(pageEvent("page_updated", "ENG", "<p>edited</p>", acctOther), nil), time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := route(t, parser(t, nil), tc.w)
			if len(got) == 0 {
				t.Fatal("the page change routed to nobody")
			}
			for _, c := range got {
				if !c.Sequenced.At.Equal(tc.at) || c.Sequenced.Late != confluence.DeliveryWindow {
					t.Errorf("copy to %+v: Sequenced = %+v, want At %v within %v",
						c.To, c.Sequenced, tc.at, confluence.DeliveryWindow)
				}
			}
		})
	}
}
