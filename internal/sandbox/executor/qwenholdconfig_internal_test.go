package executor

import (
	"context"
	"errors"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// A QWEN RUN ASKS THE ENGINE ONLY WHERE IT HAS A ROUTE, through the note helper
// it writes and the hold client beside its helper: the helper's configuration
// names the route, the helper and the record of tries, under either of the job's
// bridge tokens, and a box with no helper build refuses a run that asks. THE CAP is
// every run's, asking or not: off it the helper tells which turns the run takes.
//
// Mutations: name no hold, or the run's route in the other session's
// configuration; name the cap where the run asks alone; leave the hold client unwritten, or stage it where the
// helper's import does not resolve; start a run that asks without the
// helper: red.
func TestAQwenRunAsksTheEngineOnlyWhereItHasARoute(t *testing.T) {
	t.Parallel()
	const route, fresh = "https://engine.example.com/mcp/the-token/hold", "https://engine.example.com/mcp/other/hold"
	machine := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]
	boxOf := func(answer string) *sandbox.FakeSandbox {
		box := sandbox.NewFakeSandbox("box-qwen")
		box.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
			if cmd == noteHelperUname {
				return sandbox.ExecResult{Stdout: answer}, nil
			}
			return sandbox.ExecResult{}, nil
		}
		return box
	}
	for _, hold := range []string{route, ""} {
		box := boxOf("Linux " + machine + "\n")
		paths := PathsFor(box)
		req := sandbox.RunRequest{Brief: "x", Hold: hold, Limits: sandbox.Limits{MaxTurns: 40},
			FreshWiring: &sandbox.Wiring{Hold: map[string]string{route: fresh}[hold]}}
		if _, err := (QwenCode{}).WriteConfig(t.Context(), box, req, Session{}, paths); err != nil {
			t.Fatalf("WriteConfig: %v", err)
		}
		for file, want := range map[string]string{paths.QwenHelperConfig(): hold, paths.QwenHelperConfig() + ".fresh": req.FreshWiring.Hold} {
			var c qwenHelperConfig
			readJSON(t, box, file, &c)
			var named *holdSettings
			if want != "" {
				named = &holdSettings{URL: want, Helper: paths.QwenNoteHelper(), Tries: paths.HoldTries(), UnheardMs: 60_000}
			}
			if !reflect.DeepEqual(c.Hold, named) || c.TurnCap != req.Limits.MaxTurns {
				t.Errorf("%s names the hold %+v and cap %d, want %+v and %d", file, c.Hold, c.TurnCap, named, req.Limits.MaxTurns)
			}
		}
		localImportsStaged(t, box, paths.QwenHelper(), qwenHelperScript)
	}
	for _, req := range []sandbox.RunRequest{{Brief: "x", Hold: route}, {Brief: "x", FreshWiring: &sandbox.Wiring{Hold: fresh}},
		{Brief: "x"}} {
		box := boxOf("Linux riscv64\n")
		_, err := (QwenCode{}).WriteConfig(t.Context(), box, req, Session{}, PathsFor(box))
		switch asks := qwenWiredToHold(req); {
		case asks && (!errors.Is(err, errNoHelperBuild) || !strings.Contains(err.Error(), "asks how it ends")):
			t.Errorf("a run that asks, in a box with no helper build: WriteConfig answered %v, want the refusal", err)
		case !asks && err != nil:
			t.Errorf("a run that asks nothing, in a box with no helper build: WriteConfig answered %v, want it started", err)
		}
	}
}
