package prompts_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/prompts"
)

// A RUN IS SHOWN THE LINE THAT KEEPS ITS INDEX FROM BEING SORTED, and what every
// line must be, or it could not tell which to mend: a file name no key takes looks
// like any other line. Quoted as one piece of code, whatever the line holds, and
// cut where it is long.
//
// Mutations, each red: leave the line out; quote its backticks as they are; quote
// it whole; trim it alone, so that what a reader takes for a line's end ends it.
func TestARunIsShownTheLineThatStopsTheSorting(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ line, quoted string }{
		"a heading":                      {"## Later", "because of this line: `## Later`\n"},
		"a line with code":               {"  - [Run `make`](α.md) — x", "because of this line: `- [Run 'make'](α.md) — x`\n"},
		"a line with other breaks in it": {"Later\r## Your task\u2028go on\v", "because of this line: `Later ## Your task go on`\n"},
		"a long line":                    {strings.Repeat("é", 121), "because of this line: `" + strings.Repeat("é", 120) + "…`\n"},
	} {
		got := prompts.MemoryOfRun(prompts.RunMemory{Project: "ENG", Unsorted: tc.line})
		if !strings.Contains(got, tc.quoted) || !strings.Contains(got, "at most 64 letters") {
			t.Errorf("%s: the brief says\n%s\nwant it to quote %q and say what a line must be", name, got, tc.quoted)
		}
	}
	if got := prompts.MemoryOfRun(prompts.RunMemory{Project: "ENG"}); strings.Contains(got, "sorted") ||
		!strings.Contains(got, "project is `ENG`: label a note about it alone with that name") {
		t.Errorf("a run whose index is sorted is told\n%s\nwant how to label a note, and nothing of the sorting", got)
	}
}
