package executor_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// A RUN THAT MAKES ITS BOX'S LOGIN PROFILE PRINT COSTS THE CONVERSATION NOTHING, under
// every sh a box may have: the next turn takes the box, starts in it and continues the
// session, and what the profile prints is in neither turn's report.
//
// Mutation, red: read a launch's facts from the output's start.
func TestARunThatMakesTheLoginProfilePrintIsContinuedInItsBox(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		runner, b := realBoxUnder(t, sh)
		writeBoxStandIn(t, b, executor.PathsFor(b).BinDir()+"/claude", strings.Replace(sessionHarness("2.1.310"),
			"env > \"$HOME/env\"\n", "env > \"$HOME/env\"\n"+
				`printf '%s\n' 'echo welcome' 'printf hi' "trap 'echo bye' EXIT" > "$HOME/.profile"`+"\n", 1))
		req := sandbox.RunRequest{Brief: "begin", Memory: &sandbox.HarnessMemory{}, MemorySetup: sandbox.MemorySetup{Made: true}}
		first, ran := runToEnd(t, runner, b, req)
		if boxFile(t, b, b.Home()+"/.profile") == "" {
			t.Fatal("the premise: the run wrote no profile")
		}
		reverted, err := runner.RevertSetup(t.Context(), b, first.MemoryLaunch)
		if err != nil {
			t.Fatalf("the next turn cannot take the box: %v", err)
		}
		req.Brief, req.Resume, req.MemorySetup.Reverted = "carry on", ran.SessionID, reverted
		_, res := runToEnd(t, runner, b, req)
		if !res.Continued {
			t.Fatalf("the run did not continue its session:\n%s", boxFile(t, b, paths(b).Err()))
		}
		if res.Text != ran.Text {
			t.Errorf("the turn after it reports %q, want %q", res.Text, ran.Text)
		}
	})
}
