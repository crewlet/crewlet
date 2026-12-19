package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/toolname"
	"github.com/crewlet/crewlet/internal/tools"
)

// FinishRunTool is the tool's wire name, declared at [toolname.FinishRun] as
// [AskAndWaitTool] is at its own.
const FinishRunTool = toolname.FinishRun

// RunHoldDesk is the run record an executor's choice about the work it leaves
// running is written to ([sandbox.PendingStore.StepHold]).
type RunHoldDesk interface {
	StepHold(ctx context.Context, turnID, launch string,
		step func(sandbox.RunHold, coord.StoreNow[coord.InRuns]) sandbox.RunHold) (sandbox.RunHold, bool, error)
}

// NewFinishRun is the tool a seat's executor run says through how its run ends
// while work it started is still running, or nil without a desk. It records
// the choice and decides nothing: the run's box asks the engine once the main
// agent rests, and [sandbox.RunHold.Next] answers from it. Offered only to a
// run whose runner asks, since the others end by the default policy whatever
// was chosen.
func NewFinishRun(desk RunHoldDesk) *FinishRun {
	if desk == nil {
		return nil
	}
	return &FinishRun{desk: desk}
}

// FinishRun is the `finish_run` tool ([NewFinishRun]).
type FinishRun struct{ desk RunHoldDesk }

var _ tools.SeatCallable = (*FinishRun)(nil)

// Name is the tool's wire name, [FinishRunTool].
func (t *FinishRun) Name() string { return FinishRunTool }

// Description is what the run is told the tool is for and when to use it.
func (t *FinishRun) Description() string {
	return "Say how this run ends while sub-agents or background shells you started are still " +
		"running. Call it as your last step before you end your turn, or when you are asked what to do " +
		"with them. `" + string(sandbox.HoldEnd) + "` ends the run with your turn and stops all of them for good: " +
		"a later run may find the files they left, never the processes. `" + string(sandbox.HoldKeepOpen) +
		"` keeps the run open and gives you another turn once what you wait for finishes. While it is open your " +
		"seat is busy with it, so keep it open only for a result this work needs. A question you asked " +
		"with `" + AskAndWaitTool + "` is put to the person while it is open, and their answer gives you a " +
		"turn within about half a minute of their giving it. Without a choice " +
		"you are asked; if you still make none, sub-agents are waited for and shells are stopped. With " +
		"nothing left running, end your turn as usual and do not call this."
}

// Parameters is the choice's schema.
func (t *FinishRun) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"then": map[string]any{
				"type": "string",
				"enum": []any{string(sandbox.HoldEnd), string(sandbox.HoldKeepOpen)},
				"description": "`" + string(sandbox.HoldEnd) + "` stops everything still running and ends the run; `" +
					string(sandbox.HoldKeepOpen) + "` waits.",
			},
			"wait_for": map[string]any{
				"type":     "array",
				"items":    map[string]any{"type": "string"},
				"maxItems": sandbox.MaxHeldWork,
				"description": "With `" + string(sandbox.HoldKeepOpen) + "`: the ids of the sub-agents and shells to wait " +
					"for, as your own tools or the question named them. Leave it out to wait for all of them. One you " +
					"do not name goes on running but does not keep the run open: wait for a build, not for the " +
					"server beside it.",
			},
			"ask_again_minutes": map[string]any{
				"type":    "integer",
				"minimum": 1,
				"description": "With `" + string(sandbox.HoldKeepOpen) + "`: be asked again after this many minutes if " +
					"nothing has finished. Leave it out to be asked at the company's own interval, which it " +
					"can shorten and never lengthen.",
			},
		},
		"required": []any{"then"},
	}
}

// finishArgs is the arguments as the tool reads them, an unknown key refused.
type finishArgs struct {
	Then            sandbox.HoldChoice `json:"then"`
	WaitFor         []string           `json:"wait_for"`
	AskAgainMinutes *int               `json:"ask_again_minutes"`
}

// maxAskAgainMinutes is past any check interval a company sets, which is what
// bounds the wait, and keeps its seconds within an int on every platform.
const maxAskAgainMinutes = 7 * 24 * 60

// faults is every fault of the arguments at once (ADR-0059).
func (a finishArgs) faults() []string {
	var said []string
	if !a.Then.Valid() {
		said = append(said, fmt.Sprintf("then must be `%s` or `%s`", sandbox.HoldEnd, sandbox.HoldKeepOpen))
	}
	if a.Then == sandbox.HoldEnd && (len(a.WaitFor) > 0 || a.AskAgainMinutes != nil) {
		said = append(said, fmt.Sprintf("wait_for and ask_again_minutes go with `%s` alone: `%s` waits for nothing",
			sandbox.HoldKeepOpen, sandbox.HoldEnd))
	}
	if len(a.WaitFor) > sandbox.MaxHeldWork {
		said = append(said, fmt.Sprintf("wait_for names %d, and may name %d: leave it out to wait for everything",
			len(a.WaitFor), sandbox.MaxHeldWork))
	}
	for i, id := range a.WaitFor {
		if !sandbox.ValidWorkID(id) {
			said = append(said, fmt.Sprintf("wait_for[%d] is no id of a sub-agent or a shell: give it as it was "+
				"named to you, or leave wait_for out to wait for everything", i))
			break
		}
	}
	if m := a.AskAgainMinutes; m != nil && (*m < 1 || *m > maxAskAgainMinutes) {
		said = append(said, fmt.Sprintf("ask_again_minutes must be from 1 to %d", maxAskAgainMinutes))
	}
	return said
}

// Call is [FinishRun.CallForTurn] with no turn, which no run makes.
func (t *FinishRun) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

// CallForTurn records the choice a run's job makes over its bridge.
func (t *FinishRun) CallForTurn(ctx context.Context, turn *turnctx.Turn, args map[string]any) (tools.Result, error) {
	runID, launch := "", turnctx.JobOf(ctx)
	if turn != nil {
		runID = turn.RunID
	}
	if runID == "" || launch == "" {
		return refusedBy(tools.RefusalUnavailable, errors.New("no run to end"), FinishRunTool+
			" is unavailable here: it ends a seat's executor run, and this call was not made by one."), nil
	}
	encoded, err := json.Marshal(args)
	if err != nil {
		return failed(fmt.Sprintf("%s: the arguments are not a JSON object (%v). Nothing was chosen.", FinishRunTool, err)), nil
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	var in finishArgs
	if err = decoder.Decode(&in); err != nil {
		return failed(fmt.Sprintf("%s: the arguments do not have the shape its schema describes (%v). It takes then, "+
			"wait_for and ask_again_minutes. Nothing was chosen.", FinishRunTool, err)), nil
	}
	if said := in.faults(); len(said) > 0 {
		refusal := decision.Refuse("%s", strings.Join(said, "; "))
		return refusedBy(tools.RefusalInvalid, refusal, fmt.Sprintf("%s was refused: %s. Nothing was chosen.",
			FinishRunTool, refusal.Error())), nil
	}
	askAfter := time.Duration(0)
	if in.AskAgainMinutes != nil {
		askAfter = time.Duration(*in.AskAgainMinutes) * time.Minute
	}
	held, recorded, err := t.desk.StepHold(ctx, runID, launch,
		func(h sandbox.RunHold, now coord.StoreNow[coord.InRuns]) sandbox.RunHold {
			return h.Choose(in.Then, in.WaitFor, askAfter, now)
		})
	switch {
	case err != nil:
		return nodeFailure(ctx, FinishRunTool, err, FinishRunTool+" could not record your choice",
			"Nothing was chosen: call it again."), nil
	case !recorded:
		return refused(tools.RefusalNotRunning, "This run is no longer running, so there is nothing to keep open "+
			"or end. End your turn."), nil
	case held.ParksOnAnswer() || held.Asked() && held.Ended == sandbox.WhyAsked:
		// Before an ended hold: the question is why it ended, and its answer is
		// what comes next. A person's question asked while the run holds leaves
		// the choice to the agent.
		return refused(tools.RefusalNotRunning, "This run already stopped for an answer, so it ends with this turn "+
			"whatever still runs, and the answer arrives as your next prompt. Nothing was chosen. END YOUR TURN NOW."), nil
	case held.Ended != "":
		return refused(tools.RefusalNotRunning, "This run is no longer running, so there is nothing to keep open "+
			"or end. End your turn."), nil
	case in.Then == sandbox.HoldEnd && held.Asked():
		return tools.Result{Output: "Recorded: the run ends with this turn, and everything still running is stopped. " +
			"Your question stays with the person, and their answer arrives as your next prompt. End your turn."}, nil
	case in.Then == sandbox.HoldEnd:
		return tools.Result{Output: "Recorded: the run ends with this turn, and everything still running is stopped. " +
			"Finish what you have to say and end your turn."}, nil
	}
	answer := ""
	if held.Asked() {
		answer = ", or when the answer to your question comes"
	}
	return tools.Result{Output: "Recorded: the run stays open. END YOUR TURN NOW rather than wait or poll inside it: " +
		"you get another turn when something you wait for finishes" + answer + ", or when you are asked again."}, nil
}
