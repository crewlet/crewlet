package search

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/textindex"
)

// A SNIPPET READS AS TEXT. A mark only means what it means at the start of a
// line, so one that survives the flattening is drawn as words by every reader.
func TestASnippetIsCutFromTextNotFromMarkup(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, title, body, want string }{
		{
			name:  "headings, lists and quotes lose their marks",
			title: "Page",
			body:  "## Why this matters\n\n- Learners trust us\n1. Review it\n> Said once\n",
			want:  "Why this matters Learners trust us Review it Said once",
		},
		{
			name:  "a leading repeat of the title goes, a later one stays",
			title: "Release notes",
			body:  "# Release notes\n\nOpening words about Release notes\nRelease notes",
			want:  "Opening words about Release notes Release notes",
		},
		{
			name:  "rules and fences are no words at all, and a table keeps its cells",
			title: "Page",
			body:  "---\n| Name | Size |\n|---|---:|\n| a | 1 |\n```go\nx := 1\n```\n",
			want:  "Name Size a 1 x := 1",
		},
		{
			name:  "marks inside a line are left to the reader that renders them",
			title: "Page",
			body:  "a #hash and 1. not a list, *still* marked",
			want:  "a #hash and 1. not a list, *still* marked",
		},
	} {
		if got := textindex.Show(c.title, readingText(c.title, c.body), nil, 200).Snippet; got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// EVERY MARK THAT OPENS A LINE IS TAKEN OFF IT, whichever it is and however the
// line is indented. Mutation: leave one of them out of a pattern.
func TestEveryMarkThatOpensALineIsTakenOff(t *testing.T) {
	t.Parallel()
	marks := []string{"#", "######", ">", "-", "*", "+"}
	for digit := '0'; digit <= '9'; digit++ {
		marks = append(marks, string(digit)+".", string(digit)+")")
	}
	for _, mark := range marks {
		for _, indent := range []string{"", "   "} {
			if got := readingText("Page", indent+mark+" words"); got != "words " {
				t.Errorf("%q reads as %q, want its words alone", indent+mark+" words", got)
			}
		}
	}
	for _, rule := range []string{"---", "* * *", " ___", "|---|", "| :-: | --- |", ":--|--:"} {
		if got := readingText("Page", rule); got != "" {
			t.Errorf("%q reads as %q, want nothing: it is a line of marks alone", rule, got)
		}
	}
	if got := readingText("Page", "> | a | b |"); strings.Join(strings.Fields(got), " ") != "a b" {
		t.Errorf("a quoted table's row reads as %q, want its cells", got)
	}
}
