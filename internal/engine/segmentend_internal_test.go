package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
)

// swapModel puts one provider behind every chain the spending engine's seat
// resolves (phases and auxiliary model), ahead of the executor's entry, which
// it keeps.
func swapModel(t *testing.T, e *Engine, p llm.Provider) {
	t.Helper()
	c := *e.Company()
	models, err := phase.NewRegistry([]phase.Entry{{Key: "only", Provider: p}, runnerEntry(t)})
	if err != nil {
		t.Fatalf("phase registry: %v", err)
	}
	c.Models = models
	e.epoch.current.Store(&c)
}

// longAccountModel answers each phase as billingModel does, with a reviewer's
// account past what a task's card holds, and a call offering no tools with a
// short answer.
func longAccountModel() phasedHarness {
	return phasedHarness{
		model: "billing",
		pick: func(offered []string) llmtest.Run {
			if offers(offered, runner.SubmitReviewTool) {
				return calling(runner.SubmitReviewTool, map[string]any{
					"decision":       "done",
					"completed_work": strings.Repeat("The seat read the task and found nothing to do. ", 20),
				}, llm.Usage{Input: billedInput, Output: billedOutput})
			}
			return billingRun(offered)
		},
		text: func(context.Context, llm.Request) (*llm.Completion, error) {
			return &llm.Completion{Model: "billing", Content: "Looked; nothing to do.",
				InputTokens: 400, OutputTokens: 8}, nil
		},
	}
}
