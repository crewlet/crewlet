package types_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE UNREAD-SPEND SENTENCE IS SAID ALIKE wherever a reader meets it: the
// budgets guide, the `spend_unread` alarm's reference and the dashboard's
// tooltip, each word for word as [types.SpendUnreadWords], so what a seat's cap
// does with spend nobody read is one fact in one wording.
//
// Mutation: reword any copy, and this goes red naming it.
func TestTheUnreadSpendSentenceIsSaidAlike(t *testing.T) {
	t.Parallel()
	root := sourcetree.Root(t)
	file := func(rel string) string {
		body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(body)
	}
	for _, c := range []struct {
		where, text, said string
		times             int
	}{
		{"docs/guides/budgets-and-spend.md", file("docs/guides/budgets-and-spend.md"), types.SpendUnreadWords, 1},
		// To the owner, and in what the alarm means.
		{"the alarm reference", statelog.AlarmReference(), types.SpendUnreadWords, 2},
		{"dashboard/src/lib/spend.ts", file("dashboard/src/lib/spend.ts"), `"` + types.SpendUnreadWords + `"`, 1},
	} {
		if n := strings.Count(c.text, c.said); n != c.times {
			t.Errorf("%s says %q word for word %d times, want %d", c.where, types.SpendUnreadWords, n, c.times)
		}
	}
}
