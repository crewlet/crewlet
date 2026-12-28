package config

import (
	"errors"
	"strings"
	"testing"
)

// AN ENTRY'S AUTO MODE IS TURNED ON WHERE THIS BUILD HOLDS IT, AND REFUSED, NEVER
// DROPPED, on every other harness: an entry that asks for the review and runs with none
// would take steps nobody allowed. The refusal names the field and the harness, as an
// admission rule, since a newer peer may hold it.
//
// Mutation: admit another harness, refuse claude-code, or judge the field while a
// revision is applied, and its row goes red.
func TestAHarnesssAutoModeIsRefusedNamingIt(t *testing.T) {
	t.Parallel()
	for _, harness := range Harnesses {
		lines := []string{"auto_mode: true"}
		if harness == HarnessCustom {
			lines = append(lines, "overrides: {binary: x, complete_args: [x], model_args: [--model, '{model}'], output: text}")
		}
		doc := effortEntry(string(harness), "anthropic/claude-sonnet-5", "", lines...)
		if harness == HarnessClaudeCode {
			mustCompany(t, doc)
			continue
		}
		err := rejects(t, doc, "providers.llm.m.auto_mode")
		if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "the "+string(harness)+" harness has no auto mode") {
			t.Errorf("%s: got %v, want %v naming it and saying it has no auto mode", harness, err, ErrConflict)
		}
		assertAdmissionOnly(t, doc, "providers.llm.m.auto_mode")
		mustCompany(t, strings.Replace(doc, "auto_mode: true", "auto_mode: false", 1))
	}
}
