package docsgate

import (
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/enginedocs"
	"github.com/crewlet/crewlet/internal/reference"
	"github.com/crewlet/crewlet/internal/regexlit"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// TestEveryRelativeLinkResolves holds every relative link in the tree's
// markdown to a file that exists. A page renamed or deleted leaves every link
// to it behind, and markdown has no compiler to notice.
func TestEveryRelativeLinkResolves(t *testing.T) {
	t.Parallel()
	c := load(t)
	links := 0
	for _, page := range c.pages {
		for _, l := range page.links {
			if l.path == "" {
				continue
			}
			links++
			target := filepath.Join(filepath.Dir(page.abs), filepath.FromSlash(l.path))
			if _, err := os.Stat(target); err != nil {
				t.Errorf("%s:%d links %q, and there is no such file.\n"+
					"\tA link renders live whether or not its target exists — point it at "+
					"the page that holds the subject now, or drop the link.",
					page.rel, l.line, l.raw)
			}
		}
	}
	// A FLOOR: a walk that found nothing, or a link matcher that stopped
	// matching, would pass this test by checking nothing.
	if links < 100 {
		t.Fatalf("checked only %d relative links — this gate is asserting nothing", links)
	}
}

// TestEveryAnchorNamesAHeading holds every `#fragment` — on another page or on
// the same one — to a heading the target renders under that slug. A heading
// renamed in one commit breaks every anchor to it with no symptom but a reader
// landing at the top of a long page.
func TestEveryAnchorNamesAHeading(t *testing.T) {
	t.Parallel()
	c := load(t)
	anchors := 0
	for _, page := range c.pages {
		for _, l := range page.links {
			if l.fragment == "" {
				continue
			}
			target := page
			if l.path != "" {
				if !strings.HasSuffix(l.path, ".md") {
					continue
				}
				abs := filepath.Clean(filepath.Join(filepath.Dir(page.abs), filepath.FromSlash(l.path)))
				found, ok := c.byAbs[abs]
				if !ok {
					// Reported by TestEveryRelativeLinkResolves.
					continue
				}
				target = found
			}
			anchors++
			if target.generatedAnchors[l.fragment] {
				t.Errorf("%s:%d links %q, and %s's heading #%s is in its generated part.\n"+
					"\tThe page as committed holds a marker there, so the anchor is dead for a "+
					"reader on GitHub — link the page, or a heading it commits.",
					page.rel, l.line, l.raw, target.rel, l.fragment)
				continue
			}
			if !target.anchors[l.fragment] {
				t.Errorf("%s:%d links %q, and %s has no heading with the slug %q.\n"+
					"\tThe anchor is GitHub's slug of the heading's text (see the package "+
					"doc) — rename the anchor to the heading's current slug, or link the "+
					"page that holds the subject now.",
					page.rel, l.line, l.raw, target.rel, l.fragment)
			}
		}
	}
	if anchors < 50 {
		t.Fatalf("checked only %d anchors — this gate is asserting nothing", anchors)
	}
}

// TestEveryGeneratedPageIsPlacedOnce holds docs/ to the pages this build
// generates (internal/reference), both ways: each has exactly one marker, each
// marker names one of them and is one the docs site's build takes, and the
// sentence sharing its paragraph tells a reader on GitHub, who sees no table,
// which command prints it.
func TestEveryGeneratedPageIsPlacedOnce(t *testing.T) {
	t.Parallel()
	placed := map[string][]string{}
	for _, page := range load(t).pages {
		if page.markerErr != nil {
			t.Errorf("%s: %v", page.rel, page.markerErr)
			continue
		}
		if page.marker == "" {
			continue
		}
		placed[page.marker] = append(placed[page.marker], page.rel)
		if !strings.HasPrefix(page.rel, "docs/") {
			t.Errorf("%s holds the marker for %q, and only pages under docs/ are served whole",
				page.rel, page.marker)
		}
		if !strings.Contains(page.markerSays, "`crewlet reference "+page.marker+"`") {
			t.Errorf("%s's marker for %q is not followed, in its own paragraph, by a sentence "+
				"naming `crewlet reference %s`: a reader on GitHub sees an empty section",
				page.rel, page.marker, page.marker)
		}
	}
	for _, name := range reference.Pages() {
		if at := placed[name]; len(at) != 1 {
			t.Errorf("the generated page %q has its marker in %v, want exactly one page: put "+
				"%q where its text goes", name, at, reference.Marker(name))
		}
		delete(placed, name)
	}
	for name, at := range placed {
		t.Errorf("%v places %q, which this build does not generate; the pages are %v",
			at, name, reference.Pages())
	}
}

// TestALinkInAGeneratedPartIsHeld pins what a page with a marker is checked for:
// the links its generated part renders are the page's own, and its generated
// headings are known apart from the committed ones.
func TestALinkInAGeneratedPartIsHeld(t *testing.T) {
	t.Parallel()
	p := newPage("docs/reference/x.md", "/x.md", "# X\n\n[a](a.md)\n")
	p.addGenerated("## Rows\n\n[b](b.md#c)\n")
	if len(p.links) != 2 || p.links[1].path != "b.md" || p.links[1].fragment != "c" {
		t.Errorf("the links are %+v, want the committed one and the generated one", p.links)
	}
	if p.anchors["rows"] || !p.generatedAnchors["rows"] {
		t.Errorf("anchors %v, generated %v: want #rows in the generated ones alone",
			keys(p.anchors), keys(p.generatedAnchors))
	}
}

// TestEveryDocsPageIsInTheIndex holds docs/index.md to the pages under docs/.
// The index is the docs site's navigation, so a page it does not list is a
// page the site does not build a way to — and one it lists that is gone is a
// dead entry on the site's front page.
func TestEveryDocsPageIsInTheIndex(t *testing.T) {
	t.Parallel()
	c := load(t)
	index, ok := c.byRel["docs/index.md"]
	if !ok {
		t.Fatal("docs/index.md is not in the walk — this gate is asserting nothing")
	}
	listed := map[string]bool{}
	for _, l := range index.links {
		if l.path == "" {
			continue
		}
		abs := filepath.Clean(filepath.Join(filepath.Dir(index.abs), filepath.FromSlash(l.path)))
		listed[abs] = true
	}
	pages := 0
	for _, page := range c.pages {
		if !strings.HasPrefix(page.rel, "docs/") || page.rel == "docs/index.md" {
			continue
		}
		// docs/assets/ is the site's image directory; its README describes the
		// files for somebody editing them and is not a page of the product.
		if strings.HasPrefix(page.rel, "docs/assets/") {
			continue
		}
		pages++
		if !listed[page.abs] {
			t.Errorf("%s is not linked from docs/index.md.\n"+
				"\tThe index is the docs site's navigation: add the page under the "+
				"section that holds its subject, with a one-line summary of what it "+
				"answers.", page.rel)
		}
	}
	if pages < 50 {
		t.Fatalf("found only %d pages under docs/ — this gate is asserting nothing", pages)
	}
}

// TestTheSlugIsGitHubs pins the slug rule to headings whose GitHub anchors are
// known, including the shapes a private approximation gets wrong: an em dash
// between two spaces leaves TWO hyphens, a symbol vanishes without a trace,
// an underscore survives, and a repeated heading is numbered.
func TestTheSlugIsGitHubs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ heading, want string }{
		{"Information architecture", "information-architecture"},
		{"`window=` — one vocabulary for every time range", "window--one-vocabulary-for-every-time-range"},
		{"⌘K: search, answer, act", "k-search-answer-act"},
		{"Spend › Budgets, raised in place", "spend--budgets-raised-in-place"},
		{"The `budget_meters` push", "the-budget_meters-push"},
		{"Step 4. Open the dashboard", "step-4-open-the-dashboard"},
		{"[Linked](other.md) heading", "linked-heading"},
		{"**Bold** and *italic*", "bold-and-italic"},
		{"Café à la carte", "café-à-la-carte"},
	} {
		if got := enginedocs.Anchor(tc.heading); got != tc.want {
			t.Errorf("Anchor(%q) = %q, want %q", tc.heading, got, tc.want)
		}
	}
	got := anchorsOf([]string{"# A", "## Setup", "```", "## Not a heading", "```", "## Setup", "### Setup"})
	for _, want := range []string{"a", "setup", "setup-1", "setup-2"} {
		if !got[want] {
			t.Errorf("anchors %v lack %q", keys(got), want)
		}
	}
	if got["not-a-heading"] {
		t.Error("a heading inside a fenced block produced an anchor")
	}
}

// TestALinkInCodeIsNotALink pins the extractor's two exclusions: a link written
// inside a fenced block or an inline code span is an EXAMPLE, and following it
// would fail the gate on documentation about writing links.
func TestALinkInCodeIsNotALink(t *testing.T) {
	t.Parallel()
	lines := []string{
		"See [the guide](guide.md#setup) and [here](#local).",
		"Write `[x](nowhere.md)` to link.",
		"```",
		"[y](also-nowhere.md)",
		"```",
		"[ref]: reference.md",
		"[^note]: A footnote, not a link.",
		"[spaced](A%20Page.md)",
		"An [absolute](https://example.com/x.md) link.",
	}
	var got []string
	for _, l := range linksOf(lines) {
		got = append(got, fmt.Sprintf("%d:%s#%s", l.line, l.path, l.fragment))
	}
	want := []string{"1:guide.md#setup", "1:#local", "6:reference.md#", "8:A Page.md#"}
	if !slices.Equal(got, want) {
		t.Errorf("links = %v, want %v", got, want)
	}
}

// ---------------------------------------------------------------------------

type link struct {
	raw      string
	path     string // relative file path, "" for a same-page anchor
	fragment string // "" when the link names no anchor
	line     int
}

type page struct {
	rel, abs string
	links    []link
	anchors  map[string]bool

	// marker is the generated page this one places, "" for none; markerSays
	// its paragraph after the marker's own line; and markerErr why its marker
	// is one the docs site's build would refuse.
	marker, markerSays string
	markerErr          error
	// generatedAnchors are the headings of the generated part, which a reader
	// on GitHub does not have.
	generatedAnchors map[string]bool
}

// newPage is the page at rel whose committed text is body.
func newPage(rel, abs, body string) *page {
	lines := strings.Split(body, "\n")
	p := &page{rel: rel, abs: abs, links: linksOf(lines), anchors: anchorsOf(lines)}
	at, ok, err := reference.Find(body)
	if err != nil || !ok {
		p.markerErr = err
		return p
	}
	p.marker, p.markerSays = at.Page, strings.Join(lines[at.Start+1:at.End], " ")
	return p
}

// addGenerated adds what p's generated part renders: its links are held as the
// page's own, counted by the generated part's lines.
func (p *page) addGenerated(text string) {
	lines := strings.Split(text, "\n")
	p.links = append(p.links, linksOf(lines)...)
	p.generatedAnchors = anchorsOf(lines)
}

type corpus struct {
	pages []*page
	byAbs map[string]*page
	byRel map[string]*page
}

// load is the tree's markdown, read ONCE per test binary and shared by every
// test here: the three gates each read and parsed the same four megabytes for
// themselves, at the same moment. The pages are the build's, so no test can
// see them change, and every test only reads the corpus.
func load(t *testing.T) *corpus {
	t.Helper()
	c, err := loaded()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

var loaded = sync.OnceValues(func() (*corpus, error) {
	root, err := sourcetree.ModuleRoot()
	if err != nil {
		return nil, err
	}
	return read(root)
})

// read is every markdown page under root, with its links and anchors.
func read(root string) (*corpus, error) {
	c := &corpus{byAbs: map[string]*page{}, byRel: map[string]*page{}}
	// sourcetree.Walk rather than a walk of this gate's own: VCS metadata, a
	// nested checkout (.claude/worktrees/ holds full copies of this tree at
	// other commits) and node_modules are not this tree's pages, and a gate
	// that read them would report a copy's dead link as this tree's, or pass
	// an anchor on a copy's heading. What stays here is this gate's own
	// decision: the committed bundle, build output and the rendering fixtures.
	err := sourcetree.Walk(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(strings.TrimPrefix(path, root+string(filepath.Separator)))
		if d.IsDir() {
			switch {
			case d.Name() == "dist", rel == "static", rel == "dashboard/src/test/markdown":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".md") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		p := newPage(rel, filepath.Clean(path), string(raw))
		// A marker naming no page is TestEveryGeneratedPageIsPlacedOnce's to report.
		if text, err := reference.Render(p.marker); err == nil {
			p.addGenerated(text)
		}
		c.pages = append(c.pages, p)
		c.byAbs[p.abs] = p
		c.byRel[p.rel] = p
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", root, err)
	}
	return c, nil
}

var (
	inlineLinkRE = regexp.MustCompile(`\]\(\s*<?([^()\s>]+)>?(?:\s+"[^"]*")?\s*\)`)
	refDefRE     = regexp.MustCompile(`^\s{0,3}\[[^\]^][^\]]*\]:\s+<?([^\s>]+)>?`)
	codeSpanRE   = regexp.MustCompile("`+[^`]*`+")
	fenceRE      = regexp.MustCompile("^\\s{0,3}(```|~~~)")
	headingRE    = regexp.MustCompile(`^\s{0,3}(#{1,6})\s+(.*?)\s*#*\s*$`)
	explicitRE   = regexp.MustCompile(`<a\s+(?:id|name)="([^"]+)"`)
	schemeRE     = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)
)

// What each line-level pattern cannot match without (regexlit.Required).
// Every line of the tree's markdown passes through all of them, and under
// the race detector a match attempt is an allocation the detector shadows,
// so a line holding nothing a pattern needs is not handed to it — which
// cannot change what it finds.
var (
	inlineLinkNeeds = regexlit.Required(inlineLinkRE)
	refDefNeeds     = regexlit.Required(refDefRE)
	codeSpanNeeds   = regexlit.Required(codeSpanRE)
	fenceNeeds      = regexlit.Required(fenceRE)
	headingNeeds    = regexlit.Required(headingRE)
	explicitNeeds   = regexlit.Required(explicitRE)
)

// fence reports whether a line opens or closes a fenced block.
func fence(line string) bool {
	return fenceNeeds.AdmitsString(line) && fenceRE.MatchString(line)
}

// linksOf is every link a page renders, outside fenced blocks and code spans,
// that names a file in this tree or an anchor.
func linksOf(lines []string) []link {
	var out []link
	fenced := false
	for i, line := range lines {
		if fence(line) {
			fenced = !fenced
			continue
		}
		if fenced {
			continue
		}
		prose := line
		if codeSpanNeeds.AdmitsString(prose) {
			prose = codeSpanRE.ReplaceAllString(prose, "")
		}
		var targets []string
		if inlineLinkNeeds.AdmitsString(prose) {
			for _, m := range inlineLinkRE.FindAllStringSubmatch(prose, -1) {
				targets = append(targets, m[1])
			}
		}
		if refDefNeeds.AdmitsString(prose) {
			if m := refDefRE.FindStringSubmatch(prose); m != nil {
				targets = append(targets, m[1])
			}
		}
		for _, target := range targets {
			if schemeRE.MatchString(target) || strings.HasPrefix(target, "//") {
				continue
			}
			path, fragment, _ := strings.Cut(target, "#")
			path, _, _ = strings.Cut(path, "?")
			if unescaped, err := url.PathUnescape(path); err == nil {
				path = unescaped
			}
			out = append(out, link{raw: target, path: path, fragment: fragment, line: i + 1})
		}
	}
	return out
}

// anchorsOf is every anchor a page renders: each heading's slug, numbered on
// repetition, plus any explicit `<a id>`/`<a name>`.
func anchorsOf(lines []string) map[string]bool {
	out := map[string]bool{}
	seen := map[string]int{}
	fenced := false
	for _, line := range lines {
		if fence(line) {
			fenced = !fenced
			continue
		}
		if fenced {
			continue
		}
		if explicitNeeds.AdmitsString(line) {
			for _, m := range explicitRE.FindAllStringSubmatch(line, -1) {
				out[m[1]] = true
			}
		}
		if !headingNeeds.AdmitsString(line) {
			continue
		}
		m := headingRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		s := enginedocs.Anchor(m[2])
		if n := seen[s]; n > 0 {
			out[fmt.Sprintf("%s-%d", s, n)] = true
		} else {
			out[s] = true
		}
		seen[s]++
	}
	return out
}

func keys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
