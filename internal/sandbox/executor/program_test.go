package executor_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// EVERY RUN STARTS THE PROGRAM ITS BUILT-IN PROFILE NAMES, which the engine looks for on a node before
// it gives that node an agent whose runs are in direct boxes: under another name, an agent would be kept
// from every node that can run it.
//
// Mutation: name another program in a profile, and its runner's row is red.
func TestEveryRunStartsTheProgramItsProfileNames(t *testing.T) {
	t.Parallel()
	for _, h := range executor.Registered() {
		profile, known := harnessprofile.Builtin(h.Name())
		asked, ok := h.(releaseTeller)
		if !known || !ok {
			t.Errorf("%s: a built-in profile %v, a release to ask for %v, want both", h.Name(), known, ok)
			continue
		}
		if started, _, _ := strings.Cut(asked.VersionCommand(), " "); started != string(profile.Binary) {
			t.Errorf("%s: a run starts %q, its profile names %q", h.Name(), started, profile.Binary)
		}
	}
}
