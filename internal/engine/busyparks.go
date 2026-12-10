package engine

import (
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/store"
)

// parkedTurns is the turns parked on runs whose seats this process holds, off
// the waiter's newest listing of the fleet's runs, each counted as working to
// that listing's instant (ADR-0204).
func (e *Engine) parkedTurns() []store.RunningPark {
	w := e.sandboxWaiter.Load()
	if w == nil {
		return nil
	}
	runs, listed := w.Listed()
	return parkedOf(runs, listed, e.launchFence, e.Company())
}

// parkedOf is the runs of a listing taken at listed whose turns are parked
// and whose seats this process holds under the lease they carry. The holder
// counts a park because it is the node that resumes or closes the turn and so
// states the park on its record; a run another process owns is that one's.
func parkedOf(runs []sandbox.PendingRun, listed time.Time, lease func(string) (sandbox.Fence, bool),
	company *Company) []store.RunningPark {

	var out []store.RunningPark
	for _, run := range runs {
		if !slices.Contains(sandbox.Parked, run.Status) {
			continue
		}
		if fence, held := lease(run.AgentHandle); !held || run.Owner != fence.Owner {
			continue
		}
		park, ok := run.CountedPark(listed)
		if !ok {
			continue
		}
		// NAMED AS ITS RESUMED SEGMENT WILL BE, by the running company
		// ([Engine.describeResume]), so its record counts on the same seat.
		role, agentID := seatIdentity(company, run.AgentHandle)
		if role == "" {
			role = run.Role
		}
		if agentID == "" {
			agentID = run.AgentID
		}
		out = append(out, store.RunningPark{TurnID: run.TurnID, AgentID: agentID, Handle: run.AgentHandle,
			Role: role, Park: park, Until: listed})
	}
	return out
}
