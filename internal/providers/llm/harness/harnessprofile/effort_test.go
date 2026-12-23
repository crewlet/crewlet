package harnessprofile

import (
	"strings"
	"testing"
)

// A REFUSAL SAYS WHAT THE HARNESS TAKES, and a harness with no setting why it has none.
func TestAnEffortProblemSaysWhatTheHarnessTakes(t *testing.T) {
	t.Parallel()
	claude, _ := Builtin("claude-code")
	qwen, _ := Builtin("qwen-code")
	for _, tc := range []struct {
		p           Profile
		level, want string
	}{
		{claude, "high", ""},
		{claude, "ultra", `takes "low", "medium", "high", "xhigh" or "max", not "ultra"`},
		{qwen, "high", "only from its own settings file"},
	} {
		got := tc.p.EffortProblem("the harness", tc.level)
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: problem %q, want one containing %q", tc.level, got, tc.want)
		}
	}
}

// AN EFFORT THE ENGINE COULD NOT PASS DOES NOT LOAD: no placeholder, no levels,
// a level twice, a variable the engine owns.
func TestAnEffortTheEngineCannotPassIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		effort map[string]any
		want   string
	}{
		{"no placeholder", map[string]any{"args": []any{"--effort", "high"}, "levels": []any{"high"}}, "carries no {effort}"},
		{"no levels", map[string]any{"args": []any{"--effort", "{effort}"}, "levels": []any{}}, "effort.levels is empty"},
		{"a level twice", map[string]any{"args": []any{"--effort", "{effort}"}, "levels": []any{"high", "high"}}, "twice"},
		{"an isolation variable", map[string]any{"env": map[string]any{"HOME": "{effort}"}, "levels": []any{"high"}}, "which the engine sets itself"},
	} {
		_, err := Load("claude-code", map[string]any{"effort": tc.effort})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Load = %v, want an error containing %q", tc.name, err, tc.want)
		}
	}
	if _, err := Load("qwen-code", map[string]any{
		"effort": map[string]any{"args": []any{"--think", "{effort}"}, "levels": []any{"low", "high"}}}); err != nil {
		t.Errorf("an operator's own effort: %v", err)
	}
}

// EVERY SHIPPED EFFORT LOADS, and a harness without one says why.
func TestEveryShippedEffortLoads(t *testing.T) {
	t.Parallel()
	for _, name := range BuiltinNames() {
		if name == "custom" {
			continue // ships no defaults to load
		}
		p, err := Load(name, nil)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !p.TakesEffort() && p.EffortNote == "" {
			t.Errorf("%s has no effort and no effort_note saying why", name)
		}
	}
}
