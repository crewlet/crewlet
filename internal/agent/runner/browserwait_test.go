package runner_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
)

// noBrowserWaits answers that nobody can take the browser: the cases read
// where the wait is offered, never what it answers.
type noBrowserWaits struct{}

func (noBrowserWaits) Wait(context.Context, *turnctx.Turn, string, time.Duration) (control.Ends, error) {
	return control.Untakable(), nil
}

// A BROWSER SEAT'S WAIT FOR A HAND-BACK IS ON ITS EXECUTOR'S SURFACE ALONE:
// handed to the runner ([runner.Config.Browser]), it is offered to the
// executor's run, and to the surface a collection rebuilds for that run, both
// built in the one funnel every executor surface takes; the reviewer, which
// runs no job whose browser a person can take, is offered none. A runner
// handed none offers none.
//
// Mutations, each red: offer it on every phase's surface; offer it on the
// launch's surface alone, outside the funnel; offer it whatever is handed.
func TestABrowserSeatsWaitIsOnItsExecutorsSurfaceAlone(t *testing.T) {
	t.Parallel()
	for name, handed := range map[string]bool{"a browser seat": true, "a seat with no browser": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := buildOpts{}
			if handed {
				opts.browser = builtin.NewWaitForBrowser(noBrowserWaits{})
			}
			entries := []phase.Entry{{Key: "default", Provider: &scriptedProvider{}}}
			round := executeRound(t, entries, opts, 1, "", nil, run{calls: []llm.ToolCall{submitWork(t)}},
				runner.RunRecord{})
			offered := toolNames(round.launch.Surface.ToolDefs())
			if got := slices.Contains(offered, builtin.WaitForBrowserTool); got != handed {
				t.Errorf("handed the wait %v, the executor's run is offered it: %v", handed, got)
			}
			if got := slices.Contains(round.surface.Catalogue, builtin.WaitForBrowserTool); got != handed {
				t.Errorf("handed the wait %v, the surface the collection rebuilt holds it: %v", handed, got)
			}

			prov := &scriptedProvider{review: []llmtest.Response{
				submitCall(t, runner.SubmitReviewTool, `{"decision":"done","final_artifact":"a"}`),
			}}
			reviewer, _ := buildWith(t, []phase.Entry{{Key: "default", Provider: prov}}, opts)
			if _, err := reviewer.Review(t.Context(), 1, workFor("posted"), nil); err != nil {
				t.Fatalf("Review: %v", err)
			}
			reviewed := prov.offeredFor("review")
			if len(reviewed) == 0 || !slices.Contains(reviewed[0], runner.SubmitReviewTool) {
				t.Fatalf("the reviewer was offered %v: its surface was never read", reviewed)
			}
			if slices.Contains(reviewed[0], builtin.WaitForBrowserTool) {
				t.Errorf("the reviewer is offered %s: %v", builtin.WaitForBrowserTool, reviewed[0])
			}
		})
	}
}
