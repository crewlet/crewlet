package executor_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword/shellwordtest"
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

// NO READ OF A BOX TAKES WHAT ITS LOGIN PROFILE PRINTS FOR THE ANSWER: each answers with a
// profile that prints ([shellwordtest.PrintingProfiles]) what it answers with a silent one, and
// the silent one's is a whole answer. The other reads are the internal table's.
//
// Mutation, red a row each: read an answer from the output's start.
func TestNoReadTakesWhatTheLoginProfilePrintsForItsAnswer(t *testing.T) {
	t.Parallel()
	type read struct {
		box sandbox.Sandbox
		ask func() (any, error)
	}
	point := func(runner *executor.Runner, box sandbox.Sandbox, ask sandbox.PointAsk) read {
		return read{box, func() (any, error) { return runner.ReadBoxPoint(t.Context(), box, ask) }}
	}
	reads := map[string]struct {
		of   func(t *testing.T) read
		want func(any) bool
	}{
		"Claude Code's point": {func(t *testing.T) read {
			runner, box := claudePointBox(t, `{"autoCompactThreshold":967000,"isAutoCompactEnabled":true}`, `{"effective":{}}`)
			return point(runner, box, sandbox.PointAsk{Model: "m"})
		}, func(got any) bool { return got.(sandbox.BoxPoint).Tokens == 967_000 }},
		"Claude Code's point, a variable moving it": {func(t *testing.T) read {
			runner, box := claudePointBox(t, `{"autoCompactThreshold":967000,"isAutoCompactEnabled":true}`, `{"effective":{}}`)
			return point(runner, box, sandbox.PointAsk{Model: "m", Env: map[string]string{executor.ClaudePointMoves[0]: "5"}})
		}, func(got any) bool { return got.(sandbox.BoxPoint).Mark == sandbox.PointSettings }},
		"Qwen Code's point": {func(t *testing.T) read {
			runner, box := qwenPointBox(t, "0.28.4", qwenUsage("850000"))
			return point(runner, box, sandbox.PointAsk{Model: "m", Writer: "0.28.4",
				Env: map[string]string{"OPENAI_API_KEY": "key-placeholder"}})
		}, func(got any) bool { return got.(sandbox.BoxPoint).Tokens == 850_000 }},
		"OpenCode's point": {func(t *testing.T) read {
			runner, box := pointBox(t)
			return point(runner, box, sandbox.PointAsk{Model: "stub/m", Writer: "2.3.2"})
		}, func(got any) bool { return got.(sandbox.BoxPoint).Tokens == 210_000 }},
		"a harness's release": {func(t *testing.T) read {
			runner, box := releaseReadBox(t, executor.Codex{}, "codex", "codex-cli 1.0.0")
			return read{box, func() (any, error) { return runner.CheckCarry(t.Context(), box, sandbox.SessionArchive{}) }}
		}, func(got any) bool { return got.(sandbox.CarryCheck).Version == "1.0.0" }},
	}
	for name, r := range reads {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			asked := r.of(t)
			answer := func() any {
				t.Helper()
				got, err := asked.ask()
				if err != nil {
					t.Fatal(err)
				}
				return got
			}
			silent := answer()
			if !r.want(silent) {
				t.Fatalf("the premise: under a silent profile the answer is %+v", silent)
			}
			own := boxFile(t, asked.box, asked.box.Home()+"/.profile")
			for prints, profile := range shellwordtest.PrintingProfiles {
				plant(t, asked.box, map[string]string{".profile": own + profile})
				if got := answer(); !reflect.DeepEqual(got, silent) {
					t.Errorf("a profile printing %s: the answer is %+v, want %+v", prints, got, silent)
				}
			}
		})
	}
}
