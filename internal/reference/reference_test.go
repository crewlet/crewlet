package reference_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/reference"
)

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
		{"above a line holding a byte order mark", marker + "\n\ufeff\nAfter.\n", text + "\n\ufeff\nAfter.\n"},
		{"at the top", marker + "\n\nAfter.\n", text + "\n\nAfter.\n"},
		{"none", "# A\n\nProse quoting `" + marker + "`.\n", "# A\n\nProse quoting `" + marker + "`.\n"},
		{"after an example closed by a bare fence", "```\n``` text\n```\n\n" + marker + "\n",
			"```\n``` text\n```\n\n" + text + "\n"},
		{"after a fence closed with spaces and tabs", "```\nx\n``` \t\n\n" + marker + "\n",
			"```\nx\n``` \t\n\n" + text + "\n"},
		{"in a fence a no-break space keeps open", "```\nx\n```\u00a0\n\n" + marker + "\n",
			"```\nx\n```\u00a0\n\n" + marker + "\n"},
		{"after a line of code that looks like a fence", "```a`b```\n\n" + marker + "\n",
			"```a`b```\n\n" + text + "\n"},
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
		{"a byte order mark before it", "\ufeff" + marker, "resembles"},
		{"a carriage return", marker + "\r", "resembles"},
		{"words after it", marker + " The table.", "resembles"},
		{"two", marker + "\n\n" + marker, "second"},
		{"inside a paragraph", "Prose.\n" + marker, "does not start its paragraph"},
		{"a heading in it", marker + "\nA sentence.\n## Next", "line 3 starts a block"},
		{"an underline in it", marker + "\nA sentence.\n---", "starts a block"},
		{"a break in it", marker + "\n***", "line 2 starts a block"},
		{"a list in it", marker + "\nA sentence.\n- one", "line 3 starts a block"},
		{"a numbered list in it", marker + "\nA sentence.\n1. one", "line 3 starts a block"},
		{"a quote in it", marker + "\nA sentence.\n> said", "line 3 starts a block"},
		{"a table in it", marker + "\nA sentence.\n| a |\n|---|", "line 3 starts a block"},
		{"a fence in it", marker + "\nA sentence.\n```\ncode\n```", "line 3 starts a block"},
		{"HTML in it", marker + "\nA sentence.\n<div>", "line 3 starts a block"},
		{"a definition in it", marker + "\n[a]: b.md", "line 2 starts a block"},
		{"a footnote in it", marker + "\nA sentence.\n[^1]: two words", "line 3 starts a block"},
		{"a directive in it", marker + "\nA sentence.\n::name", "line 3 starts a block"},
	} {
		if _, _, err := reference.Find(tc.body); err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: Find = %v, want an error saying %q", tc.name, err, tc.says)
		}
		if _, err := reference.Expand(tc.body); err == nil {
			t.Errorf("%s: Expand took it", tc.name)
		}
	}
	_, err := reference.Expand(reference.Marker("no-such-page"))
	if !errors.Is(err, reference.ErrUnknownPage) || !strings.Contains(err.Error(), "alarms, memory, metrics") {
		t.Errorf("a marker naming no page: %v, want a refusal naming the pages", err)
	}
}
