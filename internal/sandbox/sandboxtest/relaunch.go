package sandboxtest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// relaunchCases are a relaunch's job reserved on the claim it is made under
// ([sandbox.PendingStore.ReserveLaunch]).
var relaunchCases = []struct {
	name string
	fn   func(*testing.T, sandbox.PendingStore)
}{
	{"AReservedJobLeavesItsClaimAsItIs", testAReservedJobLeavesItsClaimAsItIs},
	{"AReservedJobIsWithdrawnUnderItsSeatsLease", testAReservedJobIsWithdrawnUnderItsSeatsLease},
	{"AReservedJobOpensOnTheRowAsItStands", testAReservedJobOpensOnTheRowAsItStands},
	{"AReservedJobOpensOnItsOwnClaimAlone", testAReservedJobOpensOnItsOwnClaimAlone},
	{"AnOpeningAskedAgainGoesOnFromTheOneThatLanded", testAnOpeningAskedAgainGoesOnFromTheOneThatLanded},
	{"AKeptOutcomeIsItsOwnJobs", testAKeptOutcomeIsItsOwnJobs},
	{"AnEarlierJobsLateOutcomeIsNotKept", testAnEarlierJobsLateOutcomeIsNotKept},
	{"AClaimReleasedNamesNoReclaimedBox", testAClaimReleasedNamesNoReclaimedBox},
}

// reserve claims turnID and reserves its next job on the claim.
func reserve(t *testing.T, s sandbox.PendingStore, turnID string) (claim, held sandbox.PendingRun) {
	t.Helper()
	mustClaim(t, s, turnID)
	claim = mustGet(t, s, turnID)
	held, reserved, err := s.ReserveLaunch(t.Context(), run(turnID), sandbox.Fence{})
	if err != nil || !reserved {
		t.Fatalf("ReserveLaunch = %v, %v", reserved, err)
	}
	return claim, held
}

// launchedInABox is turnID's run with its job at work in a box its row names.
func launchedInABox(t *testing.T, s sandbox.PendingStore, turnID string) {
	t.Helper()
	mustBeginLaunch(t, s, run(turnID))
	if err := s.AttachSandbox(t.Context(), turnID, sandbox.BoxRef{SandboxID: "box-1"}, sandbox.Fence{}); err != nil {
		t.Fatalf("AttachSandbox: %v", err)
	}
	if ok, err := s.MarkSuspended(t.Context(), turnID, suspension(t, s, turnID)); err != nil || !ok {
		t.Fatalf("MarkSuspended = %v, %v", ok, err)
	}
}

// opening is turnID's row as its launch opens the job held names, in box.
func opening(turnID string, held sandbox.PendingRun, box string) sandbox.PendingRun {
	row := run(turnID)
	row.Reserved = held.LaunchID
	row.Box = &sandbox.BoxRef{SandboxID: box, Placement: "direct", Node: "node-a", Harness: "claude-code",
		Since: held.LaunchOpened}
	return row
}

// THE CLAIM IS LEFT AS IT WAS: its job, its parked state and its log's calls,
// with the reserved job named beside them, and the answer is the row as the
// opening would leave it. Withdrawn, or released, nothing of the job is left.
func testAReservedJobLeavesItsClaimAsItIs(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	if _, reserved, err := s.ReserveLaunch(ctx, run("t-none"), sandbox.Fence{}); err != nil || reserved {
		t.Errorf("a job was reserved on a run with no row: %v, %v", reserved, err)
	}
	launchedInABox(t, s, "t1")
	if _, reserved, err := s.ReserveLaunch(ctx, run("t1"), sandbox.Fence{}); err != nil || reserved {
		t.Errorf("a job was reserved on a run nothing claimed: %v, %v", reserved, err)
	}
	claim, held := reserve(t, s, "t1")
	if held.LaunchID == claim.LaunchID || held.LaunchSeq != claim.LaunchSeq+1 || held.LaunchOpened.IsZero() ||
		held.Status != sandbox.StatusLaunching || len(held.ExecuteState) != 0 {
		t.Errorf("the reservation answers job %q, launch %d, dated %v, %q; want a new job's opened row", held.LaunchID,
			held.LaunchSeq, held.LaunchOpened, held.Status)
	}
	now := mustGet(t, s, "t1")
	if now.Status != sandbox.StatusResumed || now.LaunchID != claim.LaunchID || len(now.ExecuteState) == 0 ||
		now.Relaunch == nil || now.Relaunch.Launch != held.LaunchID {
		t.Fatalf("the row = %q of %q, state %d bytes, relaunching %+v; want the claim, %q reserved", now.Status,
			now.LaunchID, len(now.ExecuteState), now.Relaunch, held.LaunchID)
	}
	if log, err := s.BridgeLog(ctx, now); err != nil || log.Launch != claim.LaunchID {
		t.Errorf("the log is open to %q (%v), want the claim's job", log.Launch, err)
	}
	if err := s.MarkRoomWait(ctx, "t1", base); err != nil || mustGet(t, s, "t1").RoomWaitSince.IsZero() {
		t.Errorf("a reserved job's wait for room is not on its row: %v", err)
	}
	if off, err := s.WithdrawLaunch(ctx, "t1", sandbox.Withdrawal{Launch: "another"}); err != nil || off {
		t.Errorf("another job's withdrawal = %v, %v", off, err)
	}
	if off, err := s.WithdrawLaunch(ctx, "t1", sandbox.Withdrawal{Launch: held.LaunchID}); err != nil || !off {
		t.Fatalf("WithdrawLaunch = %v, %v", off, err)
	}
	if now = mustGet(t, s, "t1"); now.Relaunch != nil || !now.RoomWaitSince.IsZero() || !now.HasBox() {
		t.Errorf("withdrawn, the row still says %+v, waiting since %v, box %q; want the claim's box alone",
			now.Relaunch, now.RoomWaitSince, now.SandboxID)
	}
	for range 2 { // THE SECOND IN PLACE OF THE FIRST, given up under the same claim with its wait.
		if _, reserved, err := s.ReserveLaunch(ctx, run("t1"), sandbox.Fence{}); err != nil || !reserved {
			t.Fatalf("reserved again = %v, %v", reserved, err)
		}
		if now = mustGet(t, s, "t1"); !now.RoomWaitSince.IsZero() {
			t.Errorf("reserved again, the row waits for room since %v, which the job given up did", now.RoomWaitSince)
		}
		if err := s.MarkRoomWait(ctx, "t1", base); err != nil {
			t.Fatalf("MarkRoomWait: %v", err)
		}
	}
	if back, err := s.ReleaseClaim(ctx, "t1", sandbox.Release{Launch: claim.LaunchID,
		To: sandbox.StatusRunning, BoxGone: true}); err != nil || !back {
		t.Fatalf("ReleaseClaim = %v, %v", back, err)
	}
	if now = mustGet(t, s, "t1"); now.Relaunch != nil || now.Status != sandbox.StatusRunning ||
		!now.RoomWaitSince.IsZero() || now.BoxRoom != (sandbox.BoxRoom{}) || now.HasBox() || now.Paused() ||
		now.CommandID != "" {
		t.Errorf("released, its box gone, the row is %q, relaunching %+v, waiting since %v, box %q holding %+v",
			now.Status, now.Relaunch, now.RoomWaitSince, now.SandboxID, now.BoxRoom)
	}
}

// A SEAT'S FORMER HOLDER TAKES NO JOB OFF ITS NEXT HOLDER'S CLAIM: that holder
// reads by the job whether the answer the claim took was heard.
func testAReservedJobIsWithdrawnUnderItsSeatsLease(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	launchedInABox(t, s, "t1")
	_, held := reserve(t, s, "t1")
	if won, err := s.ClaimOwnership(ctx, "t1", "node-b:1", 7); err != nil || !won {
		t.Fatalf("ClaimOwnership = %v, %v", won, err)
	}
	if off, err := s.WithdrawLaunch(ctx, "t1", sandbox.Withdrawal{Launch: held.LaunchID,
		Fence: sandbox.Fence{Owner: "node-a:1", Epoch: 6}}); off ||
		!errors.Is(err, sandbox.ErrSeatNotHeld) {
		t.Errorf("the former holder's withdrawal = %v, %v; want ErrSeatNotHeld", off, err)
	}
	if now := mustGet(t, s, "t1"); now.Relaunch == nil {
		t.Error("the former holder took the job off its next holder's claim")
	}
	if off, err := s.WithdrawLaunch(ctx, "t1", sandbox.Withdrawal{Launch: held.LaunchID,
		Fence: sandbox.Fence{Owner: "node-b:1", Epoch: 7}, BoxGone: true}); err != nil || !off {
		t.Errorf("the holder's withdrawal = %v, %v", off, err)
	}
	if now := mustGet(t, s, "t1"); now.Relaunch != nil || now.HasBox() {
		t.Errorf("withdrawn, its box gone, the row relaunches %+v in box %q", now.Relaunch, now.SandboxID)
	}
}

// A RESERVED JOB IS DATED ON THE STORE'S CLOCK, as it is reserved in the row the
// reservation answers, and as it opens in the row the opening writes: a job runs
// from its launch, not from the wait for its box.
//
// Mutations: date either by the machine's clock; keep the reservation's date.
func testAReservedJobIsDatedAsItIsReservedAndAsItOpens(t *testing.T, b timed) {
	s, clock := b.store, b.clock
	mustLaunched(t, s, run("t1"))
	clock.Advance(time.Second)
	_, held := reserve(t, s, "t1")
	if reserved := clock.Now(); !held.Launch.StartedAt.Equal(reserved) {
		t.Errorf("the reserved job is dated %v, want %v, as it was reserved", held.Launch.StartedAt, reserved)
	}
	clock.Advance(time.Second)
	opened, err := s.BeginLaunch(t.Context(), opening("t1", held, "box-new"), sandbox.Fence{})
	if err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	now := clock.Now()
	if row := mustGet(t, s, "t1"); !opened.Launch.StartedAt.Equal(now) || !row.Launch.StartedAt.Equal(now) {
		t.Errorf("the opened job is dated %v, and %v on its row; want both %v, as it opened",
			opened.Launch.StartedAt, row.Launch.StartedAt, now)
	}
}

// WHAT REACHED THE RUN SINCE THE RESERVATION IS THE NEW JOB'S, once: a person's
// note waits for it, and the write names its box.
func testAReservedJobOpensOnTheRowAsItStands(t *testing.T, s sandbox.PendingStore) {
	mustLaunched(t, s, run("t1"))
	_, held := reserve(t, s, "t1")
	mustFile(t, s, "t1", "n-late")
	opened, err := s.BeginLaunch(t.Context(), opening("t1", held, "box-new"), sandbox.Fence{})
	if err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	now := mustGet(t, s, "t1")
	if opened.LaunchID != held.LaunchID || now.LaunchID != held.LaunchID || now.Status != sandbox.StatusLaunching ||
		now.SandboxID != "box-new" || !now.BoxSince.Equal(held.LaunchOpened) || now.Relaunch != nil {
		t.Errorf("the opened row = job %q %q in %q dated %v, relaunching %+v; want job %q in box-new, dated at its "+
			"reservation", now.LaunchID, now.Status, now.SandboxID, now.BoxSince, now.Relaunch, held.LaunchID)
	}
	if notes := now.Steer.Notes; len(notes) != 1 || notes[0].ID != "n-late" || !notes[0].Waiting() {
		t.Errorf("the job's notes = %+v, want the one filed in the wait, once, waiting for it", notes)
	}
}

// A CLAIM GIVEN BACK, TAKEN AGAIN OR GONE OPENS NO JOB RESERVED ON IT BEFORE,
// nor one a newer lease took over.
func testAReservedJobOpensOnItsOwnClaimAlone(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	mustLaunched(t, s, run("t1"))
	claim, held := reserve(t, s, "t1")
	if _, err := s.ReleaseClaim(ctx, "t1", sandbox.Release{Launch: claim.LaunchID,
		To: sandbox.StatusRunning}); err != nil {
		t.Fatal(err)
	}
	row := opening("t1", held, "box-new")
	if _, err := s.BeginLaunch(ctx, row, sandbox.Fence{}); !errors.Is(err, sandbox.ErrLaunchWithdrawn) {
		t.Errorf("opened on a claim given back: %v, want ErrLaunchWithdrawn", err)
	}
	_, again := reserve(t, s, "t1")
	if _, err := s.BeginLaunch(ctx, row, sandbox.Fence{}); !errors.Is(err, sandbox.ErrLaunchWithdrawn) {
		t.Errorf("opened on another attempt's claim: %v, want ErrLaunchWithdrawn", err)
	}
	if now := mustGet(t, s, "t1"); now.LaunchID != claim.LaunchID || now.Relaunch.Launch != again.LaunchID {
		t.Errorf("a refused opening moved the row to %q, relaunching %+v", now.LaunchID, now.Relaunch)
	}
	if ok, err := s.ClaimOwnership(ctx, "t1", "node-b:1", 7); err != nil || !ok {
		t.Fatalf("ClaimOwnership = %v, %v", ok, err)
	}
	if _, err := s.BeginLaunch(ctx, opening("t1", again, "box-new"),
		sandbox.Fence{Owner: "node-a:1", Epoch: 3}); !errors.Is(err, sandbox.ErrSeatNotHeld) {
		t.Errorf("opened under a lease a newer one outranks: %v, want ErrSeatNotHeld", err)
	}
	if _, err := s.BeginLaunch(ctx, opening("t-gone", again, "box-new"),
		sandbox.Fence{}); !errors.Is(err, sandbox.ErrRunEnding) {
		t.Errorf("opened on a run with no row: %v, want ErrRunEnding", err)
	}
	if _, found, err := s.Get(ctx, "t-gone"); err != nil || found {
		t.Errorf("a reserved job's opening created a row: %v, %v", found, err)
	}
}

// AN OPENING ASKED AGAIN AFTER ITS ANSWER WAS LOST names the same job and
// resets nothing twice.
func testAnOpeningAskedAgainGoesOnFromTheOneThatLanded(t *testing.T, s sandbox.PendingStore) {
	mustLaunched(t, s, run("t1"))
	_, held := reserve(t, s, "t1")
	for ask := range 2 {
		opened, err := s.BeginLaunch(t.Context(), opening("t1", held, "box-new"), sandbox.Fence{})
		if err != nil {
			t.Fatalf("ask %d: %v", ask+1, err)
		}
		if opened.LaunchID != held.LaunchID || opened.LaunchSeq != held.LaunchSeq || opened.SandboxID != "box-new" {
			t.Errorf("ask %d opened %q, launch %d, in %q; want %q, launch %d, in box-new", ask+1, opened.LaunchID,
				opened.LaunchSeq, opened.SandboxID, held.LaunchID, held.LaunchSeq)
		}
	}
	if log, err := s.BridgeLog(t.Context(), mustGet(t, s, "t1")); err != nil || log.Launch != held.LaunchID {
		t.Errorf("the log is open to %q (%v), want the job", log.Launch, err)
	}
}

// A BOX RECLAIMED UNDER THE CLAIM GOES OFF THE ROW WITH ITS RELEASE, where the
// relaunch that reclaimed it could not say so itself; any other release leaves
// the row its box.
func testAClaimReleasedNamesNoReclaimedBox(t *testing.T, s sandbox.PendingStore) {
	for turnID, gone := range map[string]bool{"t1": true, "t2": false} {
		mustLaunched(t, s, run(turnID))
		if err := s.AttachSandbox(t.Context(), turnID, sandbox.BoxRef{SandboxID: "box-" + turnID,
			BoxRoom: sandbox.BoxRoom{Memory: 512 << 20, CPU: 750}}, sandbox.Fence{}); err != nil {
			t.Fatalf("AttachSandbox: %v", err)
		}
		claim, _ := reserve(t, s, turnID)
		if back, err := s.ReleaseClaim(t.Context(), turnID, sandbox.Release{Launch: claim.LaunchID,
			To: sandbox.StatusRunning, BoxGone: gone}); err != nil || !back {
			t.Fatalf("ReleaseClaim = %v, %v", back, err)
		}
		if now := mustGet(t, s, turnID); !claim.HasBox() || now.HasBox() == gone ||
			(now.BoxRoom == sandbox.BoxRoom{}) != gone {
			t.Errorf("released with its box gone %v, the row names %q holding %+v, want %q and its room kept only "+
				"where it is not", gone, now.SandboxID, now.BoxRoom, claim.SandboxID)
		}
	}
}

// A KEPT OUTCOME IS THE JOB'S IT WAS READ OF, and goes with its run.
func testAKeptOutcomeIsItsOwnJobs(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	launch := mustLaunched(t, s, run("t1"))
	outcome := func(ctx context.Context, job string) (sandbox.KeptOutcome, bool) {
		t.Helper()
		kept, found, err := s.Outcome(ctx, sandbox.PendingRun{TurnID: "t1", LaunchID: job})
		if err != nil {
			t.Fatalf("Outcome: %v", err)
		}
		return kept, found
	}
	if _, found := outcome(ctx, launch); found {
		t.Error("an outcome was found before any was kept")
	}
	kept := sandbox.KeptOutcome{Launch: launch, Ended: true, Result: sandbox.Result{Text: "done", Success: true}}
	if ok, err := s.KeepOutcome(ctx, mustGet(t, s, "t1"), kept); err != nil || !ok {
		t.Fatalf("KeepOutcome = %v, %v", ok, err)
	}
	if got, found := outcome(ctx, launch); !found || !got.Ended || got.Result.Text != "done" || !got.Result.Success {
		t.Errorf("the kept outcome reads %+v, %v", got, found)
	}
	if _, found := outcome(ctx, "another"); found {
		t.Error("another job was answered this one's outcome")
	}
	if _, ok, err := end(ctx, s, "t1", everyJob(sandbox.Fence{}, sandbox.Active)); err != nil || !ok {
		t.Fatalf("end = %v, %v", ok, err)
	}
	if _, found := outcome(ctx, launch); found {
		t.Error("the outcome outlived its run")
	}
}

// AN EARLIER JOB'S LATE OUTCOME IS NOT KEPT: the host of its box can answer long after the run went on
// without it, in a job whose own outcome is kept by then. Nor is one of a run that is over.
//
// Mutation: keep whatever outcome is given, and what the later job came to is lost with its box.
func testAnEarlierJobsLateOutcomeIsNotKept(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	keep := func(row sandbox.PendingRun, text string) bool {
		t.Helper()
		ok, err := s.KeepOutcome(ctx, row, sandbox.KeptOutcome{Launch: row.LaunchID,
			Result: sandbox.Result{Text: text}})
		if err != nil {
			t.Fatalf("KeepOutcome: %v", err)
		}
		return ok
	}
	mustLaunched(t, s, run("t1"))
	earlier := mustGet(t, s, "t1")
	mustLaunched(t, s, run("t1"))
	later := mustGet(t, s, "t1")
	if !keep(later, "the later job's") {
		t.Fatal("the outcome of the job the row names was not kept")
	}
	if keep(earlier, "the earlier job's") {
		t.Error("an earlier job's outcome was kept once the run had gone on in another")
	}
	if got, found, err := s.Outcome(ctx, later); err != nil || !found || got.Result.Text != "the later job's" {
		t.Errorf("the later job's outcome reads %q, %v, %v, want its own", got.Result.Text, found, err)
	}
	if _, ok, err := end(ctx, s, "t1", everyJob(sandbox.Fence{}, sandbox.Active)); err != nil || !ok {
		t.Fatalf("end = %v, %v", ok, err)
	}
	if keep(later, "the later job's, again") {
		t.Error("an outcome was kept of a run that is over")
	}
}
