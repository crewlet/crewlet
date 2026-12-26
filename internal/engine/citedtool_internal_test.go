package engine

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/notify"
)

// A RUN CITES A TOOL AS ITS HARNESS SHOWS IT, and its record holds the tool's own name:
// the driver of the harness the run was launched on says which names are its own, for the
// session the launch opened and for the one its node opens again after a restart alike.
//
// Mutations: open either session without what the run's harness calls a tool, or leave
// submit_work's deliveries undeclared, and the record holds a name no tool has.
func TestARunCitesAToolAsItsHarnessShowsIt(t *testing.T) {
	t.Parallel()
	const turnID = "run-cites"
	e, _ := indicating(t, notify.StatusAlways)
	e.Company().Config.TurnEngine.DelegationDepthLimit = 3
	rig := rigRuns(t, e, nil)
	for _, double := range rig.runners {
		double.Names = func(name, server, tool string) bool { return name == server+"'s "+tool }
	}
	shown := config.ToolServerName + "'s " + runner.SubmitWorkTool
	submits := func(endpoint string) {
		t.Helper()
		session, err := connect(t, endpoint)
		if err != nil {
			t.Fatalf("connecting to the run's bridge: %v", err)
		}
		res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: runner.SubmitWorkTool,
			Arguments: map[string]any{"outcome": "blocked", "summary": "it needs a login", "evidence": "the page asks for one",
				"deliveries": []any{shown}}})
		if err != nil || res.IsError {
			t.Fatalf("submit_work = %+v, %v, want it taken", res, err)
		}
	}
	endpoint := parkOnARun(t, e, rig, turnID)
	submits(endpoint)
	dialed := restartBridge(t, e, endpoint)
	e.reopenAgentRun(t.Context(), rig.row(t, turnID))
	submits(dialed)

	calls := rig.calls(t, turnID).Calls
	if len(calls) != 2 {
		t.Fatalf("the run's record holds %d calls, want its two submissions", len(calls))
	}
	for i, when := range []string{"launched", "served again after a restart"} {
		var sent struct {
			Deliveries []string `json:"deliveries"`
		}
		if err := json.Unmarshal([]byte(calls[i].Args), &sent); err != nil {
			t.Fatalf("the submission's arguments %q: %v", calls[i].Args, err)
		}
		if !slices.Equal(sent.Deliveries, []string{runner.SubmitWorkTool}) {
			t.Errorf("as %s, the run's record says it cited %q, want %s by its own name", when, sent.Deliveries,
				runner.SubmitWorkTool)
		}
	}
}
