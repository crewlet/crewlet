package sandbox

import "testing"

// A RUN IS OFFERED ITS HARNESS'S WORKFLOWS ONLY WITH A TURN CAP: its entry
// turning them on is not enough, since the cap is the one bound on a workflow's
// agents, so an uncapped run is offered none whatever its entry says.
//
// Mutation: read the entry alone, or the cap alone, and a case goes red.
func TestARunIsOfferedWorkflowsOnlyWithATurnCap(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		workflows bool
		maxTurns  int
		on        bool
	}{
		{workflows: true, maxTurns: 5, on: true},
		{workflows: true, maxTurns: 0},
		{workflows: false, maxTurns: 5},
		{workflows: false, maxTurns: 0},
	} {
		req := RunRequest{Workflows: tc.workflows, Limits: Limits{MaxTurns: tc.maxTurns}}
		if got := req.WorkflowsOn(); got != tc.on {
			t.Errorf("workflows %v at a turn cap of %d: offered %v, want %v", tc.workflows, tc.maxTurns, got, tc.on)
		}
	}
}
