package textcut_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/textcut"
)

// A TEXT IS HELD TO WHAT THE CALLER COUNTS, its note among it: signs that a record writes in
// six bytes are cut to a sixth of what plain words are, and neither loses more than it must.
// A text that fits is as it was.
//
// Mutations, each red: hold the text to its own bytes; leave the note out of the count; stop
// at half the budget.
func TestAMiddleIsHeldToWhatItsCallerCounts(t *testing.T) {
	t.Parallel()
	const most = 6000
	six := func(s string) int { return len(s) + 5*strings.Count(s, "<") }
	for name, text := range map[string]string{
		"words": strings.Repeat("word ", 4000),
		"signs": strings.Repeat("<", 4000),
		"both":  strings.Repeat("word ", 1000) + strings.Repeat("<", 2000),
	} {
		got := textcut.MiddleBy(text, most, "open the turn", six)
		if n := six(got); n > most || n < most*9/10 {
			t.Errorf("%s: the cut text counts %d, want at most %d and little less", name, n, most)
		}
		if !strings.Contains(got, "left out here: open the turn") {
			t.Errorf("%s: the cut is not said", name)
		}
	}
	if whole := strings.Repeat("<", most/6); textcut.MiddleBy(whole, most, "", six) != whole {
		t.Error("a text that fits was cut")
	}
}
