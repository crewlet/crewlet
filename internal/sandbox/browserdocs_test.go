package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/toolname"
)

// THE DOCS QUOTE WHAT A RUN IS TOLD OF ITS BROWSER: docs/concepts/
// code-sandbox.md quotes the paragraph a ready browser's run is told, as one
// led by the example company's founder is, what a run whose box relays its
// screen is told beside it, as one that holds the comment tool and
// withdraw_ask is, and the line a withheld one's is, each as the run's standing
// instructions carry it, the reason's words standing as "*the reason*", so a
// change to any text changes the page in the same commit.
//
// Mutations, each red: change a word of browserReadyBrief or of
// browserControlBrief; change the withheld line's frame in Brief.
func TestTheDocsQuoteWhatARunIsToldOfItsBrowser(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join(sourcetree.Root(t), "docs", "concepts", "code-sandbox.md"))
	if err != nil {
		t.Fatal(err)
	}
	page := string(raw)
	ask := AskBrief{Leads: []string{"jane-founder"}}
	for _, told := range []string{browserReadyBrief(ask),
		browserControlBrief([]string{toolname.CommentOnWorkItem, toolname.WithdrawAsk}, ask)} {
		if !strings.Contains(page, "\n> "+told+"\n") {
			t.Errorf("code-sandbox.md quotes no paragraph that is the one a ready browser's run is told:\n%s", told)
		}
	}
	withheld := BrowserOutcome{Record: types.ExecutorBrowser{State: browser.EnsureWithheld,
		Reason: browser.ReasonCellNotContainer}}
	line := strings.Replace(withheld.Brief(nil, ask), browserWithheldWords(browser.ReasonCellNotContainer),
		"*the reason*", 1)
	if !strings.Contains(page, "\n> "+line+"\n") {
		t.Errorf("code-sandbox.md quotes no line that is the one a withheld browser's run is told:\n%s", line)
	}
}
