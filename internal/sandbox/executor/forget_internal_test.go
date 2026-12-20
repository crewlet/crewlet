package executor

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A BOX KEPT FOR ITS CONVERSATION'S NEXT TURN HOLDS NO RECORD OF A SESSION OF
// ITS OWN: everything a reused box is cleared of, then the session digests a
// reused box keeps, so the next turn continues the session kept on the log, not
// the box's copy. Mutation: skip the clear, or keep the digests, and this goes
// red.
func TestAKeptBoxForgetsItsSessions(t *testing.T) {
	t.Parallel()
	box := sandbox.NewFakeSandbox("box-1")
	if err := NewClaudeCode().ForgetSessions(t.Context(), box); err != nil {
		t.Fatalf("ForgetSessions: %v", err)
	}
	execs := box.Execs()
	if len(execs) < 2 {
		t.Fatalf("the keep ran %d commands, want the clear and the digests' removal", len(execs))
	}
	cleared := reusedBoxClear(t)
	if got := ClearOf(t, box); execs[len(execs)-2].Command != ". "+shellword.Quote(PathsFor(box).ClearScript()) ||
		got != cleared {
		t.Errorf("the keep's first command is %q, sourcing %q; want the reused box's clear %q",
			execs[len(execs)-2].Command, got, cleared)
	}
	if gone, ok := ClearedPaths(execs[len(execs)-1].Command); !ok || len(gone) != 1 ||
		gone[0] != shellword.Quote(PathsFor(box).SessionDigests()) {
		t.Errorf("the keep's last command is %q, want the clear of the digests alone", execs[len(execs)-1].Command)
	}
	removed, ok := ClearedPaths(cleared)
	for _, path := range []string{PathsFor(box).SessionRecord(), PathsFor(box).SessionCapture()} {
		if !ok || !slices.Contains(removed, shellword.Quote(path)) {
			t.Errorf("the clear %q leaves the session's %s", cleared, path)
		}
	}
}

// reusedBoxClear is the command a reused box is cleared with.
func reusedBoxClear(t *testing.T) string {
	t.Helper()
	box := sandbox.NewFakeSandbox("box-1")
	if _, err := NewClaudeCode().ClearArtifacts(t.Context(), box); err != nil {
		t.Fatalf("ClearArtifacts: %v", err)
	}
	return ClearOf(t, box)
}
