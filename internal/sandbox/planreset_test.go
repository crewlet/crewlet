package sandbox

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
)

// A RESET CONVERSATION'S SESSION IS CONTINUED WITHOUT ITS PLANS, by every
// continuation alike. A relaunch hands its run the word of the turn's row as
// the launch read it (executorkeep.TurnRow.PlansReset): set where a person
// reset the conversation's plans since the turn read it, so the run's gate
// drops them; unset otherwise, so the session keeps them. The turn's kept
// session carried into a new box, and the copy its own box still holds, which
// reads the turn's row for nothing else.
//
// Mutation: leave the row's word off the kept continuation or the in-place
// one, and the reset run keeps its plans.
func TestAResetConversationsSessionIsContinuedWithoutItsPlans(t *testing.T) {
	t.Parallel()
	for _, reset := range []bool{false, true} {
		inBubble(t, func(t *testing.T) {
			rig, restore, kept := keptTurn(t)
			restore.mu.Lock()
			row := restore.rows["t1"]
			row.PlansReset = reset
			restore.rows["t1"] = row
			restore.mu.Unlock()
			if _, err := launchRestoring(t, rig, restore, continuingKept(kept)); err != nil {
				t.Fatalf("relaunch: %v", err)
			}
			started := rig.runner.Started()
			last := started[len(started)-1]
			if last.Resume != "s-1" {
				t.Fatalf("the relaunch started session %q, want the kept s-1", last.Resume)
			}
			if last.PlansReset != reset {
				t.Errorf("a kept session whose plans were reset (%v) started its run reset %v", reset,
					last.PlansReset)
			}
		})

		rig := newCoordRig(t)
		rig.coordinator.spoolDir = t.TempDir()
		key := objstore.KeyAt(time.Now())
		kept := SessionCapture{LaunchSeq: 1, CaptureSeq: 1, State: CaptureLanded, Interrupted: true,
			Through: new(0), Object: key.String(), ObjectHash: strings.Repeat("a", 64), ObjectSize: 14,
			SessionID: "s-1"}
		row := keptRow(t, kept)
		row.PlansReset = reset
		rig.coordinator.restore = &keptRestore{rows: map[string]executorkeep.TurnRow{"t1": row},
			archives: map[string][]byte{key.String(): []byte("the transcript")}}
		opened := PendingRun{TurnID: "t1", AgentHandle: "swe", LaunchSeq: 2, Capture: &kept, Kept: &kept}
		req := continuingKept(kept)
		req.Continue = &Continuation{SessionID: "s-1", Brief: "carry the box's copy on"}
		got := rig.coordinator.continueSession(t.Context(), req, opened, NewFakeSandbox("box-1"),
			rig.runner, true, false)
		t.Cleanup(got.release)
		if got.kind != BriefContinued || got.carried != nil {
			t.Fatalf("the launch hands %s carrying %+v, want the box's own copy", got.kind, got.carried)
		}
		if got.plansReset != reset {
			t.Errorf("the box's copy of a session whose plans were reset (%v) is continued reset %v", reset,
				got.plansReset)
		}
	}
}

// A COPY WHOSE ROW CANNOT BE READ CONTINUES WITH ITS PLANS, as main's in-place
// continuation, which needs no read, does: a read the estate does not answer
// (no data node serves the log) never costs the box's copy of the session. The
// node says so once, and the reset is not lost: the row's read stays before
// it, so the next launch that reads the row drops the plans.
//
// Mutation: refuse the copy on the failed read, continue without the line, or
// drop the plans on it, and a check goes red.
func TestACopyWhoseRowCannotBeReadContinuesWithItsPlans(t *testing.T) {
	logs := captureLogs(t)
	rig := newCoordRig(t)
	rig.coordinator.spoolDir = t.TempDir()
	key := objstore.KeyAt(time.Now())
	kept := SessionCapture{LaunchSeq: 1, CaptureSeq: 1, State: CaptureLanded, Interrupted: true,
		Through: new(0), Object: key.String(), ObjectHash: strings.Repeat("a", 64), ObjectSize: 14,
		SessionID: "s-1"}
	row := keptRow(t, kept)
	row.PlansReset = true
	restore := &keptRestore{rows: map[string]executorkeep.TurnRow{"t1": row},
		archives:   map[string][]byte{key.String(): []byte("the transcript")},
		unreadRows: errors.New("estate: no data node serves the executor log")}
	rig.coordinator.restore = restore
	opened := PendingRun{TurnID: "t1", AgentHandle: "swe", LaunchSeq: 2, Capture: &kept, Kept: &kept}
	req := continuingKept(kept)
	req.Continue = &Continuation{SessionID: "s-1", Brief: "carry the box's copy on"}
	continueInPlace := func() continuedLaunch {
		got := rig.coordinator.continueSession(t.Context(), req, opened, NewFakeSandbox("box-1"),
			rig.runner, true, false)
		t.Cleanup(got.release)
		return got
	}

	got := continueInPlace()
	if got.kind != BriefContinued || got.carried != nil || got.session != "s-1" {
		t.Fatalf("a copy whose row the estate did not answer is handed %s carrying %+v, want the "+
			"box's own copy of s-1", got.kind, got.carried)
	}
	if got.plansReset {
		t.Errorf("a copy whose row was not read drops its plans on no reset it read")
	}
	if said := strings.Count(logs.String(), "executor_session_plans_reset_unread"); said != 1 ||
		!strings.Contains(logs.String(), "turn_id=t1") {
		t.Errorf("the unread row is said %d times, want once naming the turn:\n%s", said, logs)
	}

	restore.mu.Lock()
	restore.unreadRows = nil
	restore.mu.Unlock()
	if got := continueInPlace(); got.kind != BriefContinued || !got.plansReset {
		t.Errorf("the next launch reading the reset row continues %s reset %v, want the copy without "+
			"its plans", got.kind, got.plansReset)
	}
}
