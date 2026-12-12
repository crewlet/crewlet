package engine

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// A NODE COUNTS THE PARKS OF THE RUNS IT HOLDS, AND NO OTHER: a run parked on
// its executor or a person, owned under this process's lease, counts to the
// listing; one still launching counts itself as a segment, one another process
// owns is that process's, and one with no park instant has none. Mutation:
// drop the owner check, and two nodes count one park.
func TestANodeCountsTheParksOfTheRunsItHoldsAndNoOther(t *testing.T) {
	t.Parallel()
	at := func(h int) time.Time { return time.Date(2026, 9, 23, h, 0, 0, 0, time.UTC) }
	ours := sandbox.Fence{Owner: "node-a:1", Epoch: 3}
	lease := func(handle string) (sandbox.Fence, bool) { return ours, handle != "away" }
	run := func(turn, handle, owner, status string) sandbox.PendingRun {
		return sandbox.PendingRun{TurnID: turn, AgentHandle: handle, AgentID: "seat-" + handle, Role: "Dev",
			Owner: owner, Status: status, ParkedAt: at(9)}
	}
	undated := run("t-undated", "dev", ours.Owner, sandbox.StatusRunning)
	undated.ParkedAt = time.Time{}
	got := parkedOf([]sandbox.PendingRun{
		run("t-box", "dev", ours.Owner, sandbox.StatusRunning),
		run("t-asked", "ops", ours.Owner, sandbox.StatusAwaiting),
		run("t-launching", "dev", ours.Owner, sandbox.StatusLaunching),
		run("t-theirs", "dev", "node-b:1", sandbox.StatusRunning),
		run("t-away", "away", ours.Owner, sandbox.StatusRunning),
		undated,
	}, at(11), lease, nil)
	if len(got) != 2 || got[0].TurnID != "t-box" || got[1].TurnID != "t-asked" ||
		!got[0].Until.Equal(at(11)) || !got[0].Park.Since.Equal(at(9)) || got[0].AgentID != "seat-dev" {
		t.Fatalf("the parks counted are %+v, want t-box and t-asked, each from 09:00 to the 11:00 listing", got)
	}
}
