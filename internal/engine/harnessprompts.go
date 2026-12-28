package engine

import (
	"context"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/harnessprompt"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// harnessPrompts is [mcpbridge.Session.Prompt] for job of run turnID in seat: what its
// harness would ask the person at its terminal, answered over the run's record
// (internal/harnessprompt). The run store is read at each prompt, as [Engine.runHold]
// reads it, and a question recorded has the run's waiter look at once, as one of the
// run's own does ([bridgeLedger.Record]).
func (e *Engine) harnessPrompts(turnID, seat string, job sandbox.OpenedJob,
) func(context.Context, mcpbridge.Prompted) string {

	return func(ctx context.Context, asked mcpbridge.Prompted) string {
		asker := harnessprompt.Asker{Prompts: job.Prompts, TurnID: turnID, Launch: job.LaunchID, Seat: seat,
			Decides: asked.Decides,
			Recorded: func(ctx context.Context) {
				e.nudgeRun(ctx, sandbox.Nudge{TurnID: turnID, LaunchID: job.LaunchID, Why: sandbox.NudgeSubmitted})
			}}
		if rt := e.sandbox.Load(); rt != nil && rt.pending != nil {
			asker.Runs = rt.pending
		}
		if asked.Before {
			return asker.Before(ctx, asked.Args, asked.Closed)
		}
		return asker.Answer(ctx, asked.Args, asked.Closed)
	}
}
