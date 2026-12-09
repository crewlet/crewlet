package sandbox

import (
	"slices"
	"testing"
	"time"
)

// A LAUNCH HOLDS ITS WEIGHT ON THE BOX IT GETS, from its admission until the
// box is gone: the row names the weight beside the box, the node's budget
// holds it, and the box's teardown gives it back.
//
// Mutations, each red: bind no weight at the attach, write none on the row, or
// give none back at the reclaim.
func TestALaunchHoldsItsWeightOnItsBoxUntilTheBoxIsGone(t *testing.T) {
	t.Parallel()
	budget := NewBoxBudget(1<<30, nil)
	rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.BoxBudget = budget })
	req := launchReq("t1")
	req.BoxWeight = 300 << 20
	if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); err != nil {
		t.Fatalf("launch: %v", err)
	}
	run := rig.get("t1")
	if run.BoxWeight != 300<<20 || budget.Holds(run.SandboxID) != 300<<20 || budget.Held() != 300<<20 {
		t.Fatalf("the launched box's row weighs %d and the budget holds %d of %d for it; want 300 MiB each",
			run.BoxWeight, budget.Holds(run.SandboxID), budget.Held())
	}
	if err := rig.coordinator.reclaimBox(t.Context(), t.Context(), run); err != nil {
		t.Fatalf("reclaim: %v", err)
	}
	if budget.Held() != 0 {
		t.Errorf("the budget holds %d once the box is gone, want nothing", budget.Held())
	}
}

// A WAITING LAUNCH RECLAIMS ONLY PAUSED BOXES WHOSE SESSION IS KEPT, the
// longest paused first and no more than it needs (D1091): each through the
// pause reaper's own flip, so the run is reseeded and its answer continues the
// kept session in a fresh box. A paused box whose take was refused holds the
// only copy of its job's work and keeps its weight, however long it has been
// paused.
//
// Mutations, each red: reclaim a box whose capture did not land, reclaim the
// newest paused first, or reclaim past what the head of the queue needs.
func TestAWaitingLaunchReclaimsOnlyPausedBoxesWhoseSessionIsKept(t *testing.T) {
	t.Parallel()
	budget := NewBoxBudget(12, nil)
	rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.BoxBudget = budget })
	start := rig.now
	var runs []PendingRun
	for i, turn := range []string{"t-refused", "t-kept-old", "t-kept-new"} {
		rig.now = start.Add(time.Duration(i) * time.Minute)
		rig.launch(turn)
		rig.park(turn)
		run := rig.get(turn)
		run.BoxWeight = 4
		state := CaptureLanded
		if turn == "t-refused" {
			state = CaptureRefused
		}
		run.Capture = &SessionCapture{LaunchSeq: run.LaunchSeq, Final: true, State: state}
		a, err := budget.Admit(t.Context(), "", 4, nil)
		if err != nil {
			t.Fatal(err)
		}
		a.Bind(run.SandboxID)
		runs = append(runs, run)
	}
	queued, admitted := make(chan struct{}), make(chan *BoxAdmission, 1)
	go func() {
		a, _ := budget.Admit(t.Context(), "", 4, func() { close(queued) })
		admitted <- a
	}()
	<-queued
	rig.coordinator.makeRoom(t.Context(), runs)
	if a := <-admitted; a == nil || a.Weight() != 4 {
		t.Fatalf("the waiting launch was handed %v, want its 4", a)
	}
	killed := rig.provider.KilledIDs()
	if !slices.Equal(killed, []string{runs[1].SandboxID}) {
		t.Errorf("killed %v, want only the longest-paused kept box %s", killed, runs[1].SandboxID)
	}
	if got := rig.get("t-kept-old"); got.Status != StatusReseed || got.SandboxID != "" {
		t.Errorf("the reclaimed run reads %q naming %q, want reseed naming no box", got.Status, got.SandboxID)
	}
	for _, turn := range []string{"t-refused", "t-kept-new"} {
		if got := rig.get(turn); got.Status != StatusAwaiting || got.SandboxID == "" {
			t.Errorf("%s reads %q naming %q, want its paused box kept", turn, got.Status, got.SandboxID)
		}
	}
}

// A PASS HEALS A BOX TORN DOWN WITHOUT ITS RELEASE (D1091): the budget is
// recounted from the runs the pass listed, so a weight no row names is given
// back and a waiting launch let in, rather than the line held for good.
//
// Mutation: recount nothing in the pass, and it goes red.
func TestAPassHealsABoxTornDownWithoutItsRelease(t *testing.T) {
	t.Parallel()
	budget := NewBoxBudget(10, nil)
	rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.BoxBudget = budget })
	run := rig.launch("t1")
	if err := rig.pending.AttachSandbox(t.Context(), "t1", BoxRef{SandboxID: run.SandboxID, BoxWeight: 3},
		rigLease); err != nil {
		t.Fatalf("attach the weight: %v", err)
	}
	gone, err := budget.Admit(t.Context(), "", 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	gone.Bind("box-gone")
	queued, admitted := make(chan struct{}), make(chan *BoxAdmission, 1)
	go func() {
		a, _ := budget.Admit(t.Context(), "", 7, func() { close(queued) })
		admitted <- a
	}()
	<-queued
	mark := budget.Mark()
	runs, err := rig.pending.ListActive(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rig.coordinator.BoxPass(t.Context(), mark, runs)
	if a := <-admitted; a == nil {
		t.Fatal("the launch waiting on a box nothing names was not let in")
	}
	if budget.Holds("box-gone") != 0 || budget.Holds(run.SandboxID) != 3 {
		t.Errorf("after the pass the budget holds %d for the gone box and %d for the run's, want 0 and 3",
			budget.Holds("box-gone"), budget.Holds(run.SandboxID))
	}
}

// reclaimableForMemory is a parked run holding its box whose job's newest
// capture is final and landed with no save still able to land, and nothing
// else: every other paused box holds work no kept session has.
func TestOnlyAPausedBoxWhoseSessionIsKeptIsReclaimableForMemory(t *testing.T) {
	t.Parallel()
	parked := func(edit func(*PendingRun)) PendingRun {
		run := PendingRun{Status: StatusAwaiting, SandboxID: "box", LaunchSeq: 2,
			PausedAt: time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC),
			Capture:  &SessionCapture{LaunchSeq: 2, Final: true, State: CaptureLanded}}
		edit(&run)
		return run
	}
	for name, tc := range map[string]struct {
		edit func(*PendingRun)
		want bool
	}{
		"kept":             {func(*PendingRun) {}, true},
		"answered":         {func(r *PendingRun) { r.Status = StatusAnswered }, true},
		"running":          {func(r *PendingRun) { r.Status = StatusRunning }, false},
		"no box":           {func(r *PendingRun) { r.SandboxID, r.PausedAt = "", time.Time{} }, false},
		"refused":          {func(r *PendingRun) { r.Capture.State = CaptureRefused }, false},
		"still begun":      {func(r *PendingRun) { r.Capture.State = CaptureBegun }, false},
		"taken as it ran":  {func(r *PendingRun) { r.Capture.Final = false }, false},
		"an earlier job's": {func(r *PendingRun) { r.Capture.LaunchSeq = 1 }, false},
		"none":             {func(r *PendingRun) { r.Capture = nil }, false},
		"ending":           {func(r *PendingRun) { r.Ending = &RecordedEnding{} }, false},
		"a save under way": {func(r *PendingRun) {
			r.Saving = &SessionCapture{LaunchSeq: 2, CaptureSeq: 9, State: CaptureBegun}
		}, false},
	} {
		if got := reclaimableForMemory(parked(tc.edit)); got != tc.want {
			t.Errorf("%s: reclaimable %v, want %v", name, got, tc.want)
		}
	}
}
