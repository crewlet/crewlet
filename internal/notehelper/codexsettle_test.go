package main

import "testing"

// A RUN'S SUB-AGENT IS A THREAD WHOSE PARENT CHAIN REACHES THE RUN'S: a
// sub-agent's own sub-agent is one, a thread of another root, one whose chain
// leaves the threads held or loops, never.
//
// Mutation: take the parent alone, or follow a loop, and a row goes red or the
// case never ends.
func TestARunsSubAgentIsAThreadWhoseParentChainReachesTheRuns(t *testing.T) {
	t.Parallel()
	threads := map[string]loadedThread{
		"run": {}, "child": {Parent: "run"}, "grandchild": {Parent: "child"},
		"other": {}, "stranger": {Parent: "other"}, "orphan": {Parent: "gone"},
		"loop-a": {Parent: "loop-b"}, "loop-b": {Parent: "loop-a"},
	}
	for id, want := range map[string]bool{"child": true, "grandchild": true, "run": false, "stranger": false,
		"orphan": false, "loop-a": false} {
		if got := descends(id, "run", threads); got != want {
			t.Errorf("%s descends from the run's thread: %v, want %v", id, got, want)
		}
	}
}
