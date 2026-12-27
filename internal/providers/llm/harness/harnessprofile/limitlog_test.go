package harnessprofile

import (
	"slices"
	"strings"
	"testing"
)

// A LIMIT LOG THAT COULD END NO RUN, OR END ONE ON A QUOTED LINE, IS REFUSED where
// the profile loads: it would otherwise show only as a call that waits out its
// timeout, or as an entry benched on somebody's words.
//
// Mutation: drop any one check of validateLimitLog.
func TestALimitLogThatCannotBeHeldToTheHarnesssWordIsRefused(t *testing.T) {
	t.Parallel()
	args := []any{"--log-file", "{log_file}"}
	for name, tc := range map[string]struct {
		overrides map[string]any
		says      string
	}{
		"no file named": {map[string]any{"limit_log": map[string]any{"args": []any{"--log"}, "refusal": "^x"}},
			"limit_log.args carries no {log_file} placeholder"},
		"no expression": {map[string]any{"limit_log": map[string]any{"args": args, "refusal": "^("}},
			"limit_log.refusal is no regular expression"},
		"unanchored": {map[string]any{"limit_log": map[string]any{"args": args, "refusal": "failed"}},
			"does not start with ^"},
		"no marker": {map[string]any{"limit_markers": []any{}}, "no limit_markers are looked for"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := Load("antigravity-cli", tc.overrides); err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Errorf("err = %v, want one saying %q", err, tc.says)
			}
		})
	}
}

// A LOADED PROFILE'S LOG IS ITS OWN: changing one entry's reaches no other's.
//
// Mutation: share the pointer, or the arguments, in the clone.
func TestALimitLogIsNotSharedBetweenEntries(t *testing.T) {
	t.Parallel()
	one, _ := Builtin("antigravity-cli")
	want := slices.Clone(one.LimitLog.Args)
	one.LimitLog.Args[0], one.LimitLog.Refusal = "changed", "changed"
	two, _ := Builtin("antigravity-cli")
	if !slices.Equal(two.LimitLog.Args, want) || two.LimitLog.Refusal == "changed" {
		t.Errorf("another entry's log is %+v", *two.LimitLog)
	}
}
