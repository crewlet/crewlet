package builtin_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/tools"
)

// finishing is a run's job on a real run store, and its finish_run called as
// that job.
func finishing(t *testing.T) (call func(job string, args map[string]any) tools.Result, hold func() sandbox.RunHold, job string) {
	t.Helper()
	store := sandbox.NewCoordStore(memory.NewFleet(), unmeasuredFleet)
	run, err := store.BeginLaunch(t.Context(), sandbox.PendingRun{TurnID: "run-1", AgentHandle: "swe",
		Status: sandbox.StatusLaunching}, sandbox.Fence{})
	if err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	tool := builtin.NewFinishRun(store)
	call = func(job string, args map[string]any) tools.Result {
		t.Helper()
		got, err := tool.CallForTurn(turnctx.WithJob(t.Context(), job), &turnctx.Turn{RunID: "run-1"}, args)
		if err != nil {
			t.Fatalf("finish_run: %v", err)
		}
		return got
	}
	hold = func() sandbox.RunHold {
		t.Helper()
		row, found, err := store.Get(t.Context(), "run-1")
		if err != nil || !found {
			t.Fatalf("Get = %v, %v", found, err)
		}
		return row.JobHold()
	}
	return call, hold, run.LaunchID
}

// A CHOICE IS WRITTEN ON THE JOB THAT MADE IT, whole, where whichever node the
// box asks reads it; the later of two stands.
func TestARunsChoiceIsRecordedOnItsJob(t *testing.T) {
	t.Parallel()
	call, hold, job := finishing(t)
	got := call(job, map[string]any{"then": "keep_open", "wait_for": []any{"a1"}, "ask_again_minutes": 30})
	if got.Failed || !strings.Contains(got.Output, "END YOUR TURN NOW") {
		t.Errorf("keep_open answered %+v, want it recorded and the turn ended", got)
	}
	if h := hold(); h.Choice != sandbox.HoldKeepOpen || !slices.Equal(h.WaitFor, []string{"a1"}) || h.AskAfter != 1800 ||
		h.Since.IsZero() {
		t.Errorf("the row holds %+v, want the choice, its one wait and its half hour", h)
	}
	if got = call(job, map[string]any{"then": "end"}); got.Failed || !strings.Contains(got.Output, "is stopped") {
		t.Errorf("end answered %+v, want it recorded", got)
	}
	if h := hold(); h.Choice != sandbox.HoldEnd || len(h.WaitFor) != 0 || h.AskAfter != 0 {
		t.Errorf("the row holds %+v, want the later choice alone", h)
	}
}

// A JOB THAT IS OVER ENDS NOTHING, and is told to stop rather than to retry.
func TestAChoiceOfAnotherJobIsRefused(t *testing.T) {
	t.Parallel()
	call, hold, _ := finishing(t)
	got := call("another-job", map[string]any{"then": "end"})
	if !got.Failed || tools.RefusalOf(got) != tools.RefusalNotRunning || !strings.Contains(got.Output, "End your turn") {
		t.Errorf("another job's choice answered %+v, want a not-running refusal", got)
	}
	if h := hold(); h.Choice != "" {
		t.Errorf("a refused choice wrote %+v", h)
	}
}

// A CHOICE MADE AFTER THE RUN WAS TOLD TO END IS NOT RECORDED: said to be, the
// agent would count on work that is being stopped. The run was held open, so its
// end is recorded (one nothing held is answered from its row and keeps none).
func TestAChoiceAfterTheEndIsRefused(t *testing.T) {
	t.Parallel()
	store := sandbox.NewCoordStore(memory.NewFleet(), unmeasuredFleet)
	run, err := store.BeginLaunch(t.Context(), sandbox.PendingRun{TurnID: "run-1", AgentHandle: "swe",
		Status: sandbox.StatusLaunching}, sandbox.Fence{})
	if err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	ended, ok, err := store.StepHold(t.Context(), "run-1", run.LaunchID,
		func(h sandbox.RunHold, now coord.StoreNow[coord.InRuns]) sandbox.RunHold {
			h, _ = h.Choose(sandbox.HoldKeepOpen, nil, 0, now).Next(sandbox.HoldReport{RequestsLeft: -1}, time.Hour, now)
			return h
		})
	if err != nil || !ok || ended.Ended == "" {
		t.Fatalf("StepHold = %+v, %v, %v; want the run told to end", ended, ok, err)
	}
	got, err := builtin.NewFinishRun(store).CallForTurn(turnctx.WithJob(t.Context(), run.LaunchID),
		&turnctx.Turn{RunID: "run-1"}, map[string]any{"then": "keep_open"})
	if err != nil || !got.Failed || tools.RefusalOf(got) != tools.RefusalNotRunning {
		t.Errorf("finish_run answered %+v (%v), want it refused", got, err)
	}
}

// A RUN THAT STOPPED FOR AN ANSWER CHOOSES NOTHING MORE: parked on its own call,
// or told to end for a person's question with nothing running; told its run
// stays open, the agent would count on work being stopped. It is told so, and
// what comes next. A person's question asked while work runs leaves the choice
// to the agent, either one telling it the answer still comes (ADR-0213).
//
// Mutations: refuse a choice after a person's question; take one on a parked
// call or an ended hold; drop the answer from what either choice says.
func TestAChoiceAfterAQuestionIsTakenOnlyWhileTheRunHolds(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		ask   sandbox.Ask
		ended bool
		then  string
		want  string
	}{
		"its call":            {ask: sandbox.Ask{Call: &sandbox.CallWait{Tool: "run_report", Seq: 2}}, then: "keep_open"},
		"a person, ended":     {ask: sandboxtest.Question("Which branch?", sandbox.AskToRequester), ended: true, then: "keep_open"},
		"a person, kept open": {ask: sandboxtest.Question("Which branch?", sandbox.AskToRequester), then: "keep_open", want: "when the answer to your question comes"},
		"a person, ended now": {ask: sandboxtest.Question("Which branch?", sandbox.AskToRequester), then: "end", want: "their answer arrives as your next prompt"},
	} {
		store := sandbox.NewCoordStore(memory.NewFleet(), unmeasuredFleet)
		run, err := store.BeginLaunch(t.Context(), sandbox.PendingRun{TurnID: "run-1", AgentHandle: "swe",
			Status: sandbox.StatusLaunching}, sandbox.Fence{})
		if err != nil {
			t.Fatalf("BeginLaunch: %v", err)
		}
		if err = sandboxtest.RecordAsk(t.Context(), store, "run-1", c.ask); err != nil {
			t.Fatal(err)
		}
		if c.ended {
			if _, ok, err := store.StepHold(t.Context(), "run-1", run.LaunchID,
				func(h sandbox.RunHold, _ coord.StoreNow[coord.InRuns]) sandbox.RunHold {
					h.Ended = sandbox.WhyAsked
					return h
				}); err != nil || !ok {
				t.Fatalf("StepHold = %v, %v", ok, err)
			}
		}
		got, err := builtin.NewFinishRun(store).CallForTurn(turnctx.WithJob(t.Context(), run.LaunchID),
			&turnctx.Turn{RunID: "run-1"}, map[string]any{"then": c.then})
		switch {
		case c.want == "" && (err != nil || !got.Failed || tools.RefusalOf(got) != tools.RefusalNotRunning ||
			!strings.Contains(got.Output, "stopped for an answer") || !strings.Contains(got.Output, "next prompt")):
			t.Errorf("%s: finish_run answered %+v (%v), want it refused, why and what comes next", name, got, err)
		case c.want != "" && (err != nil || got.Failed || !strings.Contains(got.Output, c.want)):
			t.Errorf("%s: finish_run answered %+v (%v), want the choice recorded, saying %q", name, got, err, c.want)
		}
	}
}

// EVERY FAULT IS NAMED AT ONCE, by the argument the model wrote, and a refused
// call leaves the standing choice as it was.
func TestEveryFaultOfAChoiceIsNamedAtOnce(t *testing.T) {
	t.Parallel()
	call, hold, job := finishing(t)
	for name, c := range map[string]struct {
		args map[string]any
		want []string
	}{
		"no choice":            {map[string]any{}, []string{"then must be"}},
		"a third choice":       {map[string]any{"then": "later"}, []string{"then must be", "`end`", "`keep_open`"}},
		"an end that waits":    {map[string]any{"then": "end", "wait_for": []any{"a1"}}, []string{"go with `keep_open` alone"}},
		"an end asked again":   {map[string]any{"then": "end", "ask_again_minutes": 5}, []string{"go with `keep_open` alone"}},
		"no id and no minutes": {map[string]any{"then": "keep_open", "wait_for": []any{"the build"}, "ask_again_minutes": 0}, []string{"wait_for[0]", "ask_again_minutes must be"}},
		"an endless wait":      {map[string]any{"then": "keep_open", "ask_again_minutes": 1 << 40}, []string{"ask_again_minutes must be"}},
		"an unknown key":       {map[string]any{"then": "end", "why": "done"}, []string{"why"}},
	} {
		t.Run(name, func(t *testing.T) {
			got := call(job, c.args)
			if !got.Failed || !strings.Contains(got.Output, "Nothing was chosen") {
				t.Fatalf("answered %+v, want a refusal that chose nothing", got)
			}
			for _, want := range c.want {
				if !strings.Contains(got.Output, want) {
					t.Errorf("the refusal does not say %q: %s", want, got.Output)
				}
			}
		})
	}
	if h := hold(); h.Choice != "" {
		t.Errorf("a refused choice wrote %+v", h)
	}
}

// deadDesk is a run record that cannot be written.
type deadDesk struct{}

func (deadDesk) StepHold(context.Context, string, string,
	func(sandbox.RunHold, coord.StoreNow[coord.InRuns]) sandbox.RunHold) (sandbox.RunHold, bool, error) {

	return sandbox.RunHold{}, false, errors.New("the store is away")
}

// A CHOICE THE STORE DID NOT TAKE IS SAID SO, and to be made again: told it was
// kept open, the agent would end its turn on a run about to end under it.
func TestAChoiceThatDidNotLandIsToBeMadeAgain(t *testing.T) {
	t.Parallel()
	got, err := builtin.NewFinishRun(deadDesk{}).CallForTurn(turnctx.WithJob(t.Context(), "job-1"),
		&turnctx.Turn{RunID: "run-1"}, map[string]any{"then": "keep_open"})
	if err != nil || !got.Failed || !strings.Contains(got.Output, "call it again") {
		t.Errorf("answered %+v, %v; want a failure to be retried", got, err)
	}
	if builtin.NewFinishRun(nil) != nil {
		t.Error("a tool was built with nowhere to record a choice")
	}
}
