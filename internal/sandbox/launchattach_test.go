package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// THE ROW NAMES A BOX ONCE ALL BEFORE ITS JOB IS DONE: until the attach right
// before the start a first launch's row names none, and a relaunch's still
// names the job before's box.
//
// Mutations, each red: attach the box as it is made, and each row names it too
// early; keep the pause of the job before's box, and the relaunch reads as held.
func TestTheRowNamesTheBoxRightBeforeItsJobStarts(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	launch := func() (before string, after PendingRun) {
		req := launchReq("t1")
		req.Decided = func(LaunchDecision) {
			run := rig.get("t1")
			if run.Status != StatusLaunching {
				t.Errorf("the row reads %q while its box is readied, want launching", run.Status)
			}
			if !run.PausedAt.IsZero() {
				t.Errorf("a launching row reads paused since %s", run.PausedAt)
			}
			before = run.SandboxID
		}
		if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); err != nil {
			t.Fatalf("launch: %v", err)
		}
		return before, rig.get("t1")
	}
	before, first := launch()
	if before != "" || first.SandboxID == "" {
		t.Errorf("a first launch's row names %q while its box is readied and %q once its job runs, want "+
			"none, then its box", before, first.SandboxID)
	}
	rig.suspend("t1")
	if err := rig.pending.MarkBoxPaused(t.Context(), "t1", first.LaunchID, time.Now()); err != nil {
		t.Fatalf("MarkBoxPaused: %v", err)
	}
	before, second := launch()
	if before != first.SandboxID || second.SandboxID == first.SandboxID || second.SandboxID == "" {
		t.Errorf("a relaunch's row names %q while its box is readied and %q once its job runs, want the job "+
			"before's %q, then its own", before, second.SandboxID, first.SandboxID)
	}
}

// A BOX A LAUNCH MADE AND NEVER ATTACHED IS ITS HOST'S, by the turn it
// records: kept while the run is launching, reclaimed once the run is ended,
// as the seat's next holder ends it where the launching node died.
//
// Mutation: reclaim no box a row never named, and it outlives its run; reclaim
// one while the run launches, and it goes from under its launch.
func TestABoxNeverAttachedIsReclaimedByItsHostOnceTheRunIsOver(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	req := launchReq("t1")
	req.Spec.Placement = Direct
	req.Decided = func(LaunchDecision) {
		boxes, err := rig.provider.RunBoxes(t.Context())
		if err != nil || len(boxes) != 1 || boxes[0].TurnID != "t1" {
			t.Fatalf("the host lists %+v, %v; want the one box, recording its turn", boxes, err)
		}
		rig.waiter.sweep(t.Context(), rig.manager, nil, "")
		if killed := rig.provider.KilledIDs(); len(killed) != 0 {
			t.Fatalf("the host killed %v while its run was launching", killed)
		}
		decided, ok, err := rig.pending.DecideEnding(t.Context(), "t1", Decision{
			License: License{WhileIn: Active, Launch: EveryLaunch}, Reason: "x", Detail: "x"})
		if err != nil || !ok {
			t.Fatalf("DecideEnding = %v, %v", ok, err)
		}
		if _, _, err := rig.pending.Finish(t.Context(), "t1", decided.Ending.ID); err != nil {
			t.Fatalf("Finish: %v", err)
		}
		rig.waiter.sweep(t.Context(), rig.manager, nil, "")
		if killed := rig.provider.KilledIDs(); !slices.Contains(killed, boxes[0].SandboxID) {
			t.Errorf("the host killed %v once the run was over, want the unnamed box %q", killed, boxes[0].SandboxID)
		}
	}
	if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); err == nil {
		t.Error("a launch whose run ended before its job started went ahead")
	}
	if started := rig.runner.Started(); len(started) != 0 {
		t.Errorf("%d jobs were started for a run that was over", len(started))
	}
}

// A LAUNCH READS WAITING FOR ROOM ONLY WHILE IT WAITS: once admitted, while
// its box is still made and readied, its row says so no more.
//
// Mutation: leave the mark to the attach, and a launch readying its box still
// reads as waiting.
func TestALaunchReadsWaitingForRoomOnlyUntilItIsAdmitted(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		budget := NewBoxBudget(memoryRoom(4), nil)
		rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.BoxBudget = budget })
		held, err := budget.Admit(t.Context(), memoryRoom(4), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		held.Bind("box-1", "job-1")
		budget.Recount(budget.Mark(), map[string]BoxHold{"box-1": {Launch: "job-1", Room: memoryRoom(4)}})
		req := launchReq("t1")
		req.BoxRoom = memoryRoom(4)
		admitted := false
		req.Decided = func(LaunchDecision) {
			admitted = true
			if since := rig.get("t1").RoomWaitSince; !since.IsZero() {
				t.Errorf("an admitted launch still reads as waiting since %s", since)
			}
		}
		done := make(chan error, 1)
		go func() {
			_, err := rig.coordinator.Launch(t.Context(), rig.manager, req)
			done <- err
		}()
		synctest.Wait()
		if since := rig.get("t1").RoomWaitSince; since.IsZero() || admitted {
			t.Errorf("a launch behind a full node reads waiting since %s, admitted %v; want it waiting", since, admitted)
		}
		budget.Release("box-1")
		if err := <-done; err != nil || !admitted {
			t.Fatalf("the launch = %v, admitted %v", err, admitted)
		}
	})
}

// WHAT A RELAUNCH LETS GO OF THE BOX BEFORE IT, IT LETS GO ONCE THE ROW NAMES
// ITS OWN: the other host is told where the row already names the new box, or it
// finds its box still named and leaves it to its next pass.
//
// Mutation: tell the host before the attach.
func TestTheBoxBeforesHostIsToldOnceTheRowNamesTheNewBox(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.onNode(t, "node-b", &boxAsks{}, nil)
	prior := rig.launchedBy("t1", "node-a")
	if _, won, err := rig.pending.ClaimForResume(t.Context(), "t1",
		CompletionTail(prior.LaunchID), rigLease); err != nil || !won {
		t.Fatalf("ClaimForResume = %v, %v", won, err)
	}
	named := ""
	rig.coordinator.nudge = func(ctx context.Context, _ Nudge) {
		if named == "" {
			named = rig.getIn(ctx, "t1").SandboxID
		}
	}
	res, err := rig.coordinator.Launch(t.Context(), rig.manager, launchReq("t1"))
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if named != res.SandboxID || named == prior.SandboxID {
		t.Errorf("the old host was told while the row named %q, want the new box %q", named, res.SandboxID)
	}
}

// A SEALED BOX IS LET GO ONCE THE ROW NAMES THE ONE RESTORED FROM IT: a launch
// whose attach is refused leaves the archive for the turn's next.
//
// Mutation: release the archive before the attach.
func TestARefusedAttachKeepsTheSealedBoxItRestored(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, _, _, m, sealed := sealingNode(t, 32<<30)
		_, ended := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
		evict(t, rig)
		row, _ := sealed.row("t2")
		rig.coordinator.pending = refusedAttach{PendingStore: rig.pending}
		req := restoringRequest(t, rig, logbook, "t3", ended, &row)
		if _, err := rig.coordinator.Launch(t.Context(), m, req); !errors.Is(err, errRefusedCall) {
			t.Fatalf("Launch = %v, want its attach refused", err)
		}
		if got := sealed.releases(); len(got) != 0 {
			t.Errorf("the sealed box was released %v, though no row names the box restored from it", got)
		}
	})
}

// refusedAttach is a [PendingStore] that refuses every attach.
type refusedAttach struct{ PendingStore }

func (refusedAttach) AttachSandbox(context.Context, string, BoxRef, Fence) error {
	return errRefusedCall
}

// A BOX NO ROW NAMES GOES WHILE ITS RUN'S ROW STILL STANDS, once that run is no
// longer launching: only a launch under way may yet attach it.
//
// Mutation: keep it for as long as its run has a row.
func TestABoxNeverAttachedGoesThoughItsRunsRowStands(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		run  PendingRun
		free bool
	}{
		"launching":          {run: PendingRun{Status: StatusLaunching}},
		"parked with none":   {run: PendingRun{Status: StatusReseed}, free: true},
		"running in another": {run: PendingRun{Status: StatusRunning, SandboxID: "box-2"}, free: true},
	} {
		if got := hostBoxFree(tc.run, HostBox{SandboxID: "box-1", TurnID: "t1"}); got != tc.free {
			t.Errorf("%s: an unnamed box is its host's to reclaim: %v, want %v", name, got, tc.free)
		}
	}
}

// NO BOX IS MADE WITHOUT ITS RECORD OF WHAT IT IS FOR: until its job starts
// nothing else says whose it is.
//
// Mutation: make the box all the same.
func TestABoxWhoseRunCannotBeRecordedIsNotMade(t *testing.T) {
	t.Parallel()
	local := newDirect(t)
	var root string
	_, err := local.create(t.Context(), Spec{TurnID: "t1", Placement: Direct}, createOptions{
		fill: func(layout boxLayout) error {
			root = layout.root
			return os.MkdirAll(filepath.Join(layout.runFile(), "in-the-way"), 0o700)
		}})
	if err == nil {
		t.Fatal("a box that records no run was made")
	}
	if _, statErr := os.Stat(root); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("the refused box was left at %s: %v", root, statErr)
	}
}
