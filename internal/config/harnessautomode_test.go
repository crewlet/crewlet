package config

import (
	"errors"
	"strings"
	"testing"
)

// AUTO MODE IS ON UNLESS ITS ENTRY TURNS IT OFF, on the one harness this build holds it on, as
// that one's vendor starts a person's own session. No other harness has it, whatever its entry
// says, one admitted by a newer peer included.
//
// Mutation: read an entry that says nothing as off, `false` as on, or the field without the
// harness, and its row goes red.
func TestAutoModeIsOnUnlessItsEntryTurnsItOff(t *testing.T) {
	t.Parallel()
	for _, harness := range append([]Harness{""}, Harnesses...) {
		held := harness == "" || harness == HarnessClaudeCode // an entry that names none drives Claude Code
		for says, field := range map[string]*bool{"nothing": nil, "true": new(true), "false": new(false)} {
			entry := LLMProvider{Harness: harness, AutoMode: field}
			if got, want := entry.AutoModeOn(), held && says != "false"; got != want {
				t.Errorf("the harness %q, its entry saying %s, has auto mode on: %v, want %v", harness, says, got, want)
			}
		}
	}
}

// AN AUTO MODE THIS BUILD DOES NOT HOLD IS REFUSED, NEVER DROPPED, on every harness but its
// one: an entry that asks for the review and runs with none would take steps nobody allowed.
// The refusal names the field and the harness, as an admission rule, since a newer peer may
// hold it. An entry that turns it off is admitted on any: its runs take every step already.
//
// Mutation: admit another harness, refuse claude-code or a `false`, or judge the field while
// a revision is applied, and its row goes red.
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
