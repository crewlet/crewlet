package runner_test

import (
	"context"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/subagent"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/tools"
)

// AN EXECUTOR RUN'S BRIDGED CALLS ARE COUNTED ON THEIR OWN METER.
//
// The harness calls the seat's tools over the bridge after the launching
// segment has parked and charged its spend, so anything counted on that
// segment's spend is never read and the work item never pays it. A delegated
// worker lands on the request's own meter instead, which the engine writes to
// the run's row for the resuming segment to pay.
//
// Mutations: build the bridged surface on the runner's own meter, or close its
// workers on the segment's spend, and the meter comes up short while the
// segment's figures move.
func TestAnAgentRunsBridgedCallsAreCountedOnTheirOwnMeter(t *testing.T) {
	t.Parallel()
	launcher := &playLauncher{}
	reg := tools.NewRegistry()
	models, err := phase.NewRegistry([]phase.Entry{{Key: "default", Provider: workerProvider{}}})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	role := &org.Role{Name: "CTO", DeclaredHandle: "cto"}
	r, err := runner.New(runner.Config{
		Seat:     prompts.Seat{Org: &org.Organization{Name: "Acme", Roles: []*org.Role{role}}, Role: role},
		Registry: reg, Models: models,
		Task:     "fan this out",
		Launcher: launcher,
		Subagent: &runner.SubagentConfig{Limits: shipped()},
		Turn: runner.Turn{RunID: "t-bridge", AgentID: "agent-1",
			Context: &turnctx.Turn{RunID: "t-bridge", WorkKey: "wk-bridge"}},
		Sessions: sessions,
	})
	if err != nil {
		t.Fatalf("runner.New: %v", err)
	}
	w, _, err := r.Execute(context.Background(), 1, "", nil)
	if err != nil || !w.Suspended {
		t.Fatalf("Execute = %+v, %v; want a parked run", w, err)
	}
	req := launcher.last(t)
	if req.Spend == nil {
		t.Fatal("the run was launched with no meter for its bridged calls")
	}

	// THE BRIDGE'S CALL, made after the segment parked.
	res, err := req.Surface.Execute(context.Background(), llm.ToolCall{Name: subagent.ToolName,
		Arguments: map[string]any{"tasks": []any{map[string]any{
			"id": "research", "prompt": "look", "system_prompt": "you research things"}}}})
	if err != nil || res.Failed {
		t.Fatalf("bridged %s = %+v, %v", subagent.ToolName, res, err)
	}

	want := runner.Bridged{Workers: 1, WorkerInput: 30, WorkerOutput: 5}
	if got := req.Spend.Total(); got != want {
		t.Fatalf("the run's meter holds %+v, want the bridged worker %+v", got, want)
	}
	if got := r.Spend(); got.Workers != 0 || got.WorkerTokens() != 0 {
		t.Errorf("the launching segment's spend counts %d workers / %d tokens it never paid for",
			got.Workers, got.WorkerTokens())
	}
	// STILL THIS TURN'S CALLS: only the meter they are counted on differs.
	if turn := req.Surface.Turn(); turn == nil || turn.RunID != "t-bridge" || turn.WorkKey != "wk-bridge" {
		t.Errorf("the bridged surface acts as %+v, want the launching turn", turn)
	}
}
