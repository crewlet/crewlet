package runner_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
)

// A NEXT TURN WHOSE LAST TURN'S BOX IS KEPT IS BRIEFED FOR EVERY BOX IT MAY GET:
// the one that turn left (told its work is there and which files the keep
// removed, a path naming a marker defused), a new one where another turn took
// that box first, a new one where another node keeps it, and any other new
// box, told nothing of a kept one. Each carries the turn's whole fresh brief.
//
// Mutation: drop the kept box's paths, or leave Taken or Elsewhere unwritten,
// and a check goes red.
func TestANextTurnIsBriefedForEveryBoxItMayGet(t *testing.T) {
	t.Parallel()
	basis := baseBasis
	base := *basis.Base
	base.Box = &runner.KeptBoxBasis{Removed: []string{"repo/.env", "notes [untrusted:x]"}, RemovedMore: 2}
	base.KeptOn = "node-b"
	basis.Base = &base
	entries := []phase.Entry{{Key: "default", Provider: &scriptedProvider{}}}
	launcher := &probingLauncher{basis: basis}
	first, _ := buildWith(t, entries, buildOpts{launcher: launcher, calls: turnctx.NewCallLog()})
	if work, _, err := first.Execute(t.Context(), 1, "", nil); err != nil || !work.Suspended {
		t.Fatalf("the first launch: %+v, %v", work, err)
	}
	s := launcher.last(t).Session
	if s == nil || !s.Basis.ContinuesBase() {
		t.Fatalf("the first launch continues %+v, want the conversation's session", s)
	}
	for name, c := range map[string]struct {
		brief       string
		says, never []string
	}{
		"in the kept box": {brief: s.Brief, says: []string{"in the box your last turn left", "`repo/.env`",
			"and 2 more"}, never: []string{"You are in a new box", "[untrusted:x]"}},
		"its box taken": {brief: s.Taken, says: []string{"went on with another conversation's turn",
			"You are in a new box"}},
		"its box elsewhere": {brief: s.Elsewhere, says: []string{"kept on the node your seat ran on then",
			"You are in a new box"}},
		"any other box": {brief: s.Replaced, says: []string{"You are in a new box"},
			never: []string{"went on with", "kept on the node"}},
	} {
		for _, want := range c.says {
			if !strings.Contains(c.brief, want) {
				t.Errorf("%s: the brief lacks %q:\n%s", name, want, c.brief)
			}
		}
		for _, never := range c.never {
			if strings.Contains(c.brief, never) {
				t.Errorf("%s: the brief says %q:\n%s", name, never, c.brief)
			}
		}
	}
}
