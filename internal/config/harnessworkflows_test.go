package config

import (
	"errors"
	"strings"
	"testing"
)

// A HARNESS'S WORKFLOWS ARE REFUSED, NEVER DROPPED, on every harness: one whose
// workflows this build does not turn on, and one with none. The refusal names the
// field and the harness, as an admission rule, since a newer peer may hold them.
//
// Mutation: admit a harness, or judge the field while a revision is applied, and
// its row goes red.
func TestAHarnesssWorkflowsAreRefusedNamingIt(t *testing.T) {
	t.Parallel()
	for _, harness := range Harnesses {
		says := "has no multi-agent workflows of its own"
		switch harness {
		case HarnessClaudeCode, HarnessAntigravityCLI, HarnessCopilot, HarnessGrok, HarnessMuseCode, HarnessKimiCode:
			says = "does not support turning on"
		}
		lines := []string{"workflows: true"}
		if harness == HarnessCustom {
			lines = append(lines, "overrides: {binary: x, complete_args: [x], model_args: [--model, '{model}'], output: text}")
		}
		doc := effortEntry(string(harness), "anthropic/claude-sonnet-5", "", lines...)
		err := rejects(t, doc, "providers.llm.m.workflows")
		if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "the "+string(harness)+" harness") ||
			!strings.Contains(err.Error(), says) {
			t.Errorf("%s: got %v, want %v naming it and saying it %s", harness, err, ErrConflict, says)
		}
		assertAdmissionOnly(t, doc, "providers.llm.m.workflows")
		mustCompany(t, strings.Replace(doc, "workflows: true", "workflows: false", 1))
	}
}
