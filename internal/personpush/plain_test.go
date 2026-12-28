package personpush

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/clientsource"
)

// A MARKDOWN TEXT IS THE WORDS THE DASHBOARD'S OWN ROWS DRAW IT BY, held to the
// cases that hold them: every `plainText` of a literal in the dashboard's suite
// says here what it says there.
//
// Mutation: say a callout's mark, or a rule's dashes, and its case fails.
func TestAMarkdownTextIsSaidAsTheDashboardDrawsIt(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join(clientsource.Tree(t).Dir(), "lib", "markdown.test.tsx"))
	if err != nil {
		t.Fatal(err)
	}
	const literal = `("(?:[^"\\]|\\.)*")`
	cases := regexp.MustCompile(`expect\(plainText\(`+literal+`\)\)\.toBe\(\s*`+literal+`,?\s*\)`).
		FindAllStringSubmatch(string(raw), -1)
	if len(cases) < 10 {
		t.Fatalf("found %d of the dashboard's cases, so this certified nothing", len(cases))
	}
	for _, c := range cases {
		var source, want string
		if err := json.Unmarshal([]byte(c[1]), &source); err != nil {
			t.Fatalf("read the case %s: %v", c[1], err)
		}
		if err := json.Unmarshal([]byte(c[2]), &want); err != nil {
			t.Fatalf("read the answer %s: %v", c[2], err)
		}
		if got := plain(source); got != want {
			t.Errorf("%q is said %q, and the dashboard draws %q", source, got, want)
		}
	}
}

// WHAT A PERSON OR A MODEL WRITES IS SAID IN ONE LINE WITHOUT ITS MARKS, and what
// only looks like one is said as written: code, HTML and a character reference.
func TestAMarkdownTextIsSaidInOneLine(t *testing.T) {
	t.Parallel()
	for source, want := range map[string]string{
		"one\ntwo\\\nthree":              "one two three",
		"> quoted\n>\n> twice":           "quoted twice",
		"~~old~~ __new__ \\*today\\*":    "old new *today*",
		"run `a \\* &amp; b` &amp; go":   `run a \* &amp; b &amp; go`,
		"a <b>bold</b> line<br>break":    "a <b>bold</b> line<br>break",
		"<!-- a note -->\n\nthen":        "<!-- a note --> then",
		"<div>\nin it\n</div>":           "<div> in it </div>",
		"```go\nfmt.Println(1)\n```\nok": "fmt.Println(1) ok",
		"see https://example.com/a_b_c!": "see https://example.com/a_b_c!",
		"> [!warning]\n> Take **care**":  "Take care",
		"> [!NOTE] beside words":         "[!NOTE] beside words",
		"> > [!TIP]\n> > in a quote":     "in a quote",
	} {
		if got := plain(source); got != want {
			t.Errorf("%q is said %q, want %q", source, got, want)
		}
	}
}

// A QUESTION OPENS WITH ITS FIRST BLOCK THAT SAYS ANYTHING, so its options and
// what it is about are left to the dashboard.
func TestAQuestionIsItsOpening(t *testing.T) {
	t.Parallel()
	for source, want := range map[string]string{
		"Which region?\n\n- one\n- two":        "Which region?",
		"---\n\n**Which** region?\n\nAsk ops.": "Which region?",
		"":                                     "",
		"![](x.png)\n\nWhich?":                 "Which?",
	} {
		if got := opening(source); got != want {
			t.Errorf("%q opens %q, want %q", source, got, want)
		}
	}
}

// ONLY SO MUCH OF A TEXT IS READ, cut where a character ends, so a body of
// megabytes costs a notification what a paragraph does.
func TestALongTextIsReadToItsBound(t *testing.T) {
	t.Parallel()
	got := plain(strings.Repeat("é ", maxSourceBytes))
	if len(got) > maxSourceBytes || len(got) < maxSourceBytes/2 || strings.ContainsRune(got, '�') {
		t.Errorf("a long text is said in %d bytes, want at most the %d read of it and whole characters",
			len(got), maxSourceBytes)
	}
}
