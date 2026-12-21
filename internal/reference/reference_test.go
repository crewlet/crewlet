package reference_test

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/enginedocs"
	"github.com/crewlet/crewlet/internal/reference"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// maxPageBytes is the largest generated text the docs site's build takes.
const maxPageBytes = 1 << 20

var headingRE = regexp.MustCompile(`^#{1,6} +(.+)$`)

// headings is the anchor of every heading of a page that holds no code fence.
func headings(text string) []string {
	var out []string
	for line := range strings.SplitSeq(text, "\n") {
		if m := headingRE.FindStringSubmatch(line); m != nil {
			out = append(out, enginedocs.Anchor(m[1]))
		}
	}
	return out
}

// EVERY GENERATED PAGE IS ONE THE SITE'S BUILD TAKES: text within its rules, no
// marker or fence of its own, and each heading once across the generated and
// the committed parts, since a repeated one renumbers the anchors after it.
//
// Mutation: put a carriage return in a catalogue entry, or title a generated
// section as the committed page titles one, and this goes red.
func TestEveryGeneratedPageIsOneTheSiteTakes(t *testing.T) {
	t.Parallel()
	pages := reference.Pages()
	if len(pages) == 0 {
		t.Fatal("no page is registered, so this gate is asserting nothing")
	}
	for _, page := range pages {
		text, err := reference.Render(page)
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case strings.TrimSpace(text) == "":
			t.Errorf("%s renders nothing", page)
		case len(text) > maxPageBytes:
			t.Errorf("%s renders %d bytes, more than the %d the site takes", page, len(text), maxPageBytes)
		case !utf8.ValidString(text):
			t.Errorf("%s does not render UTF-8", page)
		}
		if at := strings.IndexFunc(text, func(r rune) bool {
			return r != '\t' && r != '\n' && (r < ' ' || r == 0x7f)
		}); at >= 0 {
			t.Errorf("%s renders the control character %q at byte %d", page, text[at], at)
		}
		if _, marked, err := reference.Find(text); marked || err != nil {
			t.Errorf("%s renders a reference marker of its own (%v)", page, err)
		}
		if strings.Contains(text, "\n```") || strings.Contains(text, "\n~~~") {
			t.Errorf("%s renders a code fence, which this gate's heading scan does not read", page)
		}
		body, err := os.ReadFile(filepath.Join(sourcetree.Root(t), "docs", "reference", page+".md"))
		if err != nil {
			t.Fatalf("%s has no committed page: %v", page, err)
		}
		seen := map[string]string{}
		for _, anchor := range headings(string(body)) {
			seen[anchor] = "the committed page"
		}
		for _, anchor := range headings(text) {
			if where := seen[anchor]; where != "" {
				t.Errorf("%s's generated heading #%s is already in %s", page, anchor, where)
			}
			seen[anchor] = "the generated part"
		}
	}
}

// THE MARKER'S PARAGRAPH IS REPLACED WHOLE and nothing else is: the lines around
// it stand as they were, and a page with no marker, or one inside a fence, is
// returned as it is.
func TestOnlyTheMarkersParagraphIsReplaced(t *testing.T) {
	t.Parallel()
	text, err := reference.Render("alarms")
	if err != nil {
		t.Fatal(err)
	}
	text = strings.TrimRight(text, "\n")
	marker := reference.Marker("alarms")
	for _, tc := range []struct{ name, body, want string }{
		{"between paragraphs", "# A\n\n" + marker + "\nA sentence\nof two lines.\n\nAfter.\n",
			"# A\n\n" + text + "\n\nAfter.\n"},
		{"at the end", "# A\n\n" + marker + "\nA sentence.\n", "# A\n\n" + text + "\n"},
		{"at the top", marker + "\n\nAfter.\n", text + "\n\nAfter.\n"},
		{"none", "# A\n\nProse quoting `" + marker + "`.\n", "# A\n\nProse quoting `" + marker + "`.\n"},
		{"fenced", "````\n```\n" + marker + "\n```\n````\n", "````\n```\n" + marker + "\n```\n````\n"},
	} {
		got, err := reference.Expand(tc.body)
		if err != nil || got != tc.want {
			t.Errorf("%s: Expand = %.200q, %v; want %.200q", tc.name, got, err, tc.want)
		}
	}
}

// A LINE THAT IS NEARLY A MARKER IS AN ERROR, never a comment left standing, and
// so are a second marker, one inside a paragraph and one naming no page.
func TestAMarkerTheSiteWouldRefuseIsRefused(t *testing.T) {
	t.Parallel()
	marker := reference.Marker("alarms")
	for _, tc := range []struct{ name, body, says string }{
		{"a capital", "<!-- crewlet reference Alarms -->", "resembles"},
		{"no page", "<!-- crewlet reference -->", "resembles"},
		{"no space", "<!--crewlet reference alarms-->", "resembles"},
		{"two spaces", "<!-- crewlet  reference alarms -->", "resembles"},
		{"indented", "  " + marker, "resembles"},
		{"a trailing space", marker + " ", "resembles"},
		{"a carriage return", marker + "\r", "resembles"},
		{"words after it", marker + " The table.", "resembles"},
		{"two", marker + "\n\n" + marker, "second"},
		{"inside a paragraph", "Prose.\n" + marker, "blank line"},
	} {
		if _, _, err := reference.Find(tc.body); err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: Find = %v, want an error saying %q", tc.name, err, tc.says)
		}
		if _, err := reference.Expand(tc.body); err == nil {
			t.Errorf("%s: Expand took it", tc.name)
		}
	}
	_, err := reference.Expand(reference.Marker("no-such-page"))
	if !errors.Is(err, reference.ErrUnknownPage) || !strings.Contains(err.Error(), "alarms, metrics") {
		t.Errorf("a marker naming no page: %v, want a refusal naming the pages", err)
	}
}
