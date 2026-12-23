package sandbox

import (
	"context"
	"strings"
	"testing"
)

// WHAT A RUN'S BRIEF SAYS OF ITS MEMORY ENDS THE BRIEF THE RUN READS, read once
// the launch has read the memory, and nothing else of the launch: with no memory,
// or nothing to say of it, the brief is the turn's ask alone. A brief the launch
// does not hand stays empty, which its runner reads as none.
//
// Mutations, each red: leave the note out; put it in the standing instructions;
// add it to a brief that is empty.
func TestARunsBriefEndsOnWhatItsMemoryIsLaidFor(t *testing.T) {
	t.Parallel()
	const note = "## Your memory in this run\nThis run's project is `ENG`."
	for name, tc := range map[string]struct {
		memory *HarnessMemory
		adds   string
	}{
		"a note":          {&HarnessMemory{Note: note}, "\n\n" + note},
		"nothing to say":  {&HarnessMemory{}, ""},
		"no memory read":  {nil, ""},
		"memory not kept": {nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newWaiterRig(t)
			req := launchReq("t1")
			if name != "memory not kept" {
				req.Memory = func(context.Context) *HarnessMemory { return tc.memory }
			}
			if _, err := rig.launchVia(t.Context(), rig.manager, req); err != nil {
				t.Fatalf("Launch: %v", err)
			}
			got := rig.runner.Started()[0]
			if got.Brief != req.Brief+tc.adds || got.FreshBrief != "" || got.RefusedBrief != "" ||
				strings.Contains(got.System, "Your memory in this run") {
				t.Errorf("the run reads the brief\n%q (fresh %q, refused %q)\nwant\n%q", got.Brief, got.FreshBrief,
					got.RefusedBrief, req.Brief+tc.adds)
			}
		})
	}
}
