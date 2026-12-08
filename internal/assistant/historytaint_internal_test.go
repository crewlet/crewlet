package assistant

import (
	"fmt"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/provenance"
)

// exchanges is n clean exchanges of the person's and Ask Crewlet's, each
// answer at index 2k+1.
func exchanges(n int) []historyEntry {
	var out []historyEntry
	for i := range n {
		out = append(out,
			historyEntry{Turn: uuid.New(), Role: wire.RoleUser, Text: fmt.Sprintf("Question %d.", i)},
			historyEntry{Turn: uuid.New(), Role: wire.RoleAssistant, Text: fmt.Sprintf("Answer %d.", i)})
	}
	return out
}

// marked is entries with entry i's answer recorded as written after src.
func marked(entries []historyEntry, i int, src provenance.Source) []historyEntry {
	entries[i].Outside = src
	return entries
}

// A TURN IS TOLD OF OUTSIDE TEXT ITS HISTORY CARRIES (ADR-0186): an answer
// written after such text, in the window the prompt shows or folded into the
// summary it shows, and a run's words, which are a page's, label the turn;
// the person's words, an answer the prompt never shows and a run the summary
// never folds in do not. Mutation: drop the window's, the summary's or the
// run's case from historyTaint, and its case fails.
func TestATurnIsToldOfOutsideTextItsHistoryCarries(t *testing.T) {
	t.Parallel()
	through := func(n int) *historySummary { return &historySummary{Text: "Earlier.", Through: n} }
	run := historyEntry{Turn: uuid.New(), Role: wire.RoleAssistant, Text: "Clicked Invite.", Run: true}
	for name, c := range map[string]struct {
		entries []historyEntry
		summary *historySummary
		want    provenance.Source
	}{
		"clean": {entries: exchanges(3)},
		"an answer in the window": {entries: marked(exchanges(3), 3, provenance.SourceAPIAnswer),
			want: provenance.SourceAPIAnswer},
		"a run's words in the window": {entries: append(exchanges(2), run),
			want: provenance.SourceBrowserPage},
		"a run that said nothing": {entries: append(exchanges(2),
			historyEntry{Turn: run.Turn, Role: wire.RoleAssistant, Run: true})},
		"an answer the summary folded in": {entries: marked(exchanges(10), 1, provenance.SourceWebPage),
			summary: through(4), want: provenance.SourceWebPage},
		"a run the summary never folds in": {entries: append([]historyEntry{run}, exchanges(10)...),
			summary: through(5)},
		"an answer before the window that nothing shows": {
			entries: marked(exchanges(10), 1, provenance.SourceWebPage)},
		"a summary the prompt does not show": {entries: marked(exchanges(2), 1, provenance.SourceAPIAnswer),
			summary: through(9), want: provenance.SourceAPIAnswer},
		"the person's message": {entries: []historyEntry{{Role: wire.RoleUser, Text: "Hi.",
			Outside: provenance.SourceWebPage}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := historyTaint(c.entries, c.summary); got != c.want {
				t.Errorf("historyTaint = %q, want %q", got, c.want)
			}
		})
	}
}
