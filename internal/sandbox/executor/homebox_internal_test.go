package executor

import (
	"context"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// homeBox is a box a runner reaches through its HomeFiles, staged writes and
// reach beyond the home included, which a test's wrapper embeds so its
// runner's HomeFiles takes it and reaches through it.
type homeBox interface {
	sandbox.Sandbox
	sandboxtest.StagedWrites
	sandboxtest.BeyondHome
}

// asHomeBox is box as a [homeBox]: every box a test wraps is one.
func asHomeBox(box sandbox.Sandbox) homeBox { return box.(homeBox) }

// settleOf is how the hold of live, a file of p's home, settles it: "" for none that is a settings
// file ([homeSettings]).
func settleOf(p Paths, live string) string {
	for _, s := range []homeSettings{p.codexSettings(), p.copilotSettings(), p.grokSettings(), p.kimiSettings(), p.museSettings()} {
		if s.live == live {
			return s.settle()
		}
	}
	return ""
}

// scriptOf is the script cmd has box's shell source ([sourced]), and any other command itself.
func scriptOf(ctx context.Context, box sandbox.Sandbox, cmd string) string {
	at := PathsFor(box).ClearScript()
	if cmd != ". "+shellword.Quote(at) {
		return cmd
	}
	script, _ := box.ReadFile(ctx, at)
	return string(script)
}

// answersHolds has box, a twin, answer [holdHomeShell] of each live file and
// its held copy as a box's shell does where no other run holds the file: the
// live file's bytes copied to the held copy, nothing where there is none. Its other execs
// go to the ExecFunc it had.
func answersHolds(box *sandbox.FakeSandbox, pairs ...[2]string) {
	next := box.ExecFunc
	box.ExecFunc = func(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
		for _, pair := range pairs {
			if scriptOf(ctx, box, cmd) != holdHomeShell(pair[0], pair[1], box.ID(), settleOf(PathsFor(box), pair[0])) {
				continue
			}
			live, ok := box.PeekInPlace(pair[0])
			if !ok {
				return sandbox.ExecResult{}, nil
			}
			box.PlantInPlace(pair[1], live)
			return sandbox.ExecResult{Stdout: "h"}, nil
		}
		if next == nil {
			return sandbox.ExecResult{}, nil
		}
		return next(ctx, cmd, opts)
	}
}
