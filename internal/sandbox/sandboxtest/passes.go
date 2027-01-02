package sandboxtest

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// passBound is the bound a case's box says its passes keep to.
const passBound = 5 * time.Minute

// mustFinishing marks a launched run's job finishing, its memory pass bound to
// passBound.
func mustFinishing(t *testing.T, s sandbox.PendingStore, turnID, launch string) sandbox.PendingRun {
	t.Helper()
	marked, won, err := s.MarkFinishing(t.Context(), turnID, launch,
		[]sandbox.HarnessPass{sandbox.PassMemory}, passBound)
	if err != nil || !won {
		t.Fatalf("MarkFinishing %s = %v, %v, want the passes recorded", turnID, won, err)
	}
	return marked
}

// collector is the claim a case's collections are made under, with no lease.
const collector = "collector-1"

// mustClaimPasses takes collector's claim on job launch's passes.
func mustClaimPasses(t *testing.T, s sandbox.PendingStore, turnID, launch string) {
	t.Helper()
	if _, won, err := s.ClaimPasses(t.Context(), turnID, launch, sandbox.PassCollector{ID: collector}); err != nil || !won {
		t.Fatalf("ClaimPasses %s = %v, %v, want the claim taken", turnID, won, err)
	}
}

// A JOB IS MARKED FINISHING ONCE, its bound counted on the store's clock from
// that write: a second mark (a host that restarted, the seat's next holder)
// keeps the first's times, or a box could run its passes as long as it was
// polled.
func testAJobIsMarkedFinishingOnce(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	launch := mustLaunched(t, s, run("t1"))
	if _, won, err := s.MarkFinishing(ctx, "t1", "another-job", nil, passBound); err != nil || won {
		t.Fatalf("a mark naming another job = %v, %v, want refused", won, err)
	}
	marked := mustFinishing(t, s, "t1", launch)
	p := marked.JobPasses()
	if p == nil || len(p.Passes) != 1 || p.Passes[0] != sandbox.PassMemory || p.Until.Since(p.Since) != passBound {
		t.Fatalf("the mark wrote %+v, want the memory pass bound to %s from the write", p, passBound)
	}
	if _, won, err := s.MarkFinishing(ctx, "t1", launch, nil, time.Hour); err != nil || won {
		t.Fatalf("a second mark = %v, %v, want refused", won, err)
	}
	if again := mustGet(t, s, "t1").JobPasses(); again == nil || !again.Until.Equal(p.Until) || len(again.Passes) != 1 {
		t.Fatalf("a second mark left %+v, want the first's %+v", again, p)
	}
}

// ONLY A RUNNING JOB FINISHES: one still launching has no harness to say so,
// and one whose ending is decided is the ending's to read.
func testOnlyARunningJobIsMarkedFinishing(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	launching := mustBeginLaunch(t, s, run("t1"))
	if _, won, err := s.MarkFinishing(ctx, "t1", launching, nil, passBound); err != nil || won {
		t.Fatalf("a launching job's mark = %v, %v, want refused", won, err)
	}
	launch := mustLaunched(t, s, run("t2"))
	decide(t, s, "t2", everyJob(sandbox.Fence{}, sandbox.Active))
	if _, won, err := s.MarkFinishing(ctx, "t2", launch, nil, passBound); err != nil || won {
		t.Fatalf("an ending run's mark = %v, %v, want refused without an error", won, err)
	}
}

// THE BOX RUNS ONE JOB AT A TIME: a relaunch, and a delete, wait for the
// collection at OVER, which reads what the passes wrote and spent. Ended is not
// enough; collected is.
func testARelaunchAndADeleteWaitForThePassesCollected(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	launch := mustLaunched(t, s, run("t1"))
	mustFinishing(t, s, "t1", launch)
	mustClaim(t, s, "t1")
	if _, err := s.BeginLaunch(ctx, run("t1"), sandbox.Fence{}); !errors.Is(err, sandbox.ErrPassesRunning) {
		t.Fatalf("a relaunch while the passes run = %v, want ErrPassesRunning", err)
	}
	if won, err := s.EndPasses(ctx, "t1", launch, sandbox.PassDone, ""); err != nil || !won {
		t.Fatalf("EndPasses = %v, %v", won, err)
	}
	if _, err := s.BeginLaunch(ctx, run("t1"), sandbox.Fence{}); !errors.Is(err, sandbox.ErrPassesRunning) {
		t.Fatalf("a relaunch before the collection = %v, want ErrPassesRunning", err)
	}
	mustClaimPasses(t, s, "t1", launch)
	if _, won, err := s.CollectPasses(ctx, "t1", sandbox.PassCollection{Launch: launch,
		Collector: collector}); err != nil || !won {
		t.Fatalf("CollectPasses = %v, %v", won, err)
	}
	if p := mustGet(t, s, "t1").JobPasses(); p == nil || !p.Collected || p.CollectedAt.IsZero() {
		t.Fatalf("the collected passes read %+v, want them collected, and when", p)
	}
	relaunched, err := s.BeginLaunch(ctx, run("t1"), sandbox.Fence{})
	if err != nil {
		t.Fatalf("a relaunch after the collection: %v", err)
	}
	if relaunched.Passes != nil || mustGet(t, s, "t1").Passes != nil {
		t.Fatalf("the relaunch kept the last job's passes: %+v", relaunched.Passes)
	}

	launch = mustLaunched(t, s, run("t2"))
	mustFinishing(t, s, "t2", launch)
	ending := decide(t, s, "t2", everyJob(sandbox.Fence{}, sandbox.Active)).Ending.ID
	if _, _, err := s.Finish(ctx, "t2", ending); !errors.Is(err, sandbox.ErrPassesRunning) {
		t.Fatalf("a delete while the passes run = %v, want ErrPassesRunning", err)
	}
	mustClaimPasses(t, s, "t2", launch)
	if _, won, err := s.CollectPasses(ctx, "t2", sandbox.PassCollection{Launch: launch, Ending: ending,
		Collector: collector}); err != nil || !won {
		t.Fatalf("CollectPasses = %v, %v", won, err)
	}
	if _, won, err := s.Finish(ctx, "t2", ending); err != nil || !won {
		t.Fatalf("a delete after the collection = %v, %v", won, err)
	}
}

// PASSES A CLAIM TOOK WHOLE ARE GIVEN BACK BY A RELEASE THAT READ NO BOX, their end
// standing, so their waiter announces the run again; never by one whose claim read
// it, nor by a later release of a job read before, whose passes went with that read.
func testAReleaseGivesBackPassesItsClaimDidNotRead(t *testing.T, s sandbox.PendingStore) {
	for id, tc := range map[string]struct {
		release []sandbox.Release
		kept    bool
	}{
		"unread":            {release: []sandbox.Release{{CollectFailedAt: base}}},
		"read":              {release: []sandbox.Release{{Collected: true}}, kept: true},
		"answered":          {release: []sandbox.Release{{BoxAnswered: true}}, kept: true},
		"read, then unread": {release: []sandbox.Release{{Collected: true}, {CollectFailedAt: base}}, kept: true},
	} {
		launch := mustLaunched(t, s, run(id))
		mustFinishing(t, s, id, launch)
		if won, err := s.EndPasses(t.Context(), id, launch, sandbox.PassDone, ""); err != nil || !won {
			t.Fatalf("EndPasses %s = %v, %v", id, won, err)
		}
		for _, release := range tc.release {
			claimed := mustClaim(t, s, id)
			if p := claimed.JobPasses(); p == nil || !p.Collected {
				t.Fatalf("%s: the claim left the passes %+v, want them taken whole", id, p)
			}
			to := releaseOf(claimed)
			release.Launch, release.To, release.Fence = to.Launch, to.To, to.Fence
			if released, err := s.ReleaseClaim(t.Context(), id, release); err != nil || !released {
				t.Fatalf("%s: ReleaseClaim = %v, %v", id, released, err)
			}
		}
		if p := mustGet(t, s, id).JobPasses(); p == nil || p.Collected != tc.kept || p.Over != sandbox.PassDone {
			t.Errorf("%s: the release left the passes %+v, want them done, collected %v", id, p, tc.kept)
		}
	}
}

// A LAUNCH WAITING FOR ROOM BRINGS FORWARD THE PASSES OF AN ANSWER NOBODY CLAIMED,
// and those alone: never a run's whose answer was claimed or whose ending is
// decided, which hold nothing up, never twice, and never for a reason no build
// names.
func testAWaitingLaunchHastensAnUnclaimedAnswersPasses(t *testing.T, s sandbox.PendingStore) {
	hasten := func(turnID, launch string, why sandbox.PassHaste) (bool, error) {
		return s.HastenPasses(t.Context(), turnID, launch, why, time.Minute)
	}
	launch := mustLaunched(t, s, run("t1"))
	mustFinishing(t, s, "t1", launch)
	before := mustGet(t, s, "t1").JobPasses()
	if won, err := hasten("t1", launch, "whim"); err == nil || won {
		t.Fatalf("a reason no build names hastened the passes: %v, %v", won, err)
	}
	if won, err := hasten("t1", launch, sandbox.HasteForRoom); err != nil || !won {
		t.Fatalf("HastenPasses = %v, %v, want an unclaimed answer's passes brought forward", won, err)
	}
	after := mustGet(t, s, "t1").JobPasses()
	if after.Hastened != sandbox.HasteForRoom || !after.Until.Before(before.Until) || !after.Since.Equal(before.Since) {
		t.Fatalf("the hastened passes read %+v, want their bound alone brought forward from %v, for room", after, before.Until)
	}
	if won, err := hasten("t1", launch, sandbox.HasteForRoom); err != nil || won {
		t.Fatalf("a second launch moved the passes' bound again: %v, %v", won, err)
	}
	claimed := mustLaunched(t, s, run("t2"))
	mustFinishing(t, s, "t2", claimed)
	mustClaim(t, s, "t2")
	ending := mustLaunched(t, s, run("t3"))
	mustFinishing(t, s, "t3", ending)
	decide(t, s, "t3", everyJob(sandbox.Fence{}, sandbox.Active))
	for turnID, launch := range map[string]string{"t2": claimed, "t3": ending} {
		if won, err := hasten(turnID, launch, sandbox.HasteForRoom); err != nil || won {
			t.Errorf("%s: a waiting launch hastened passes that hold up no answer: %v, %v", turnID, won, err)
		}
	}
}

// PASSES ARE HASTENED FOR ONE REASON, the first: a message moves none a launch
// brought forward, nor a launch any a message did, though each asks for sooner, so
// they end when the first reason said and are said as cut for it.
func testTheFirstReasonPassesAreHastenedForStands(t *testing.T, s sandbox.PendingStore) {
	hasten := func(turnID, launch string, why sandbox.PassHaste, within time.Duration) bool {
		t.Helper()
		won, err := s.HastenPasses(t.Context(), turnID, launch, why, within)
		if err != nil {
			t.Fatalf("HastenPasses %s: %v", turnID, err)
		}
		return won
	}
	stands := func(turnID string, first sandbox.RunPasses) {
		t.Helper()
		if p := mustGet(t, s, turnID).JobPasses(); p.Hastened != first.Hastened || !p.Until.Equal(first.Until) {
			t.Errorf("%s: the passes read %+v after a second reason, want the first's kept: %+v", turnID, p, first)
		}
	}
	// ROOM, then a message once the answer is claimed.
	launch := mustLaunched(t, s, run("t1"))
	mustFinishing(t, s, "t1", launch)
	if !hasten("t1", launch, sandbox.HasteForRoom, time.Minute) {
		t.Fatal("a waiting launch did not hasten the passes")
	}
	first := *mustGet(t, s, "t1").JobPasses()
	mustClaim(t, s, "t1")
	if hasten("t1", launch, sandbox.HasteForMail, time.Second) {
		t.Error("a message moved passes hastened for room")
	}
	stands("t1", first)
	// A MESSAGE, then room once the claim is handed back unread.
	launch = mustLaunched(t, s, run("t2"))
	mustFinishing(t, s, "t2", launch)
	claimed := mustClaim(t, s, "t2")
	if !hasten("t2", launch, sandbox.HasteForMail, time.Minute) {
		t.Fatal("a waiting message did not hasten the passes")
	}
	first = *mustGet(t, s, "t2").JobPasses()
	mustRelease(t, s, claimed)
	if row := mustGet(t, s, "t2"); row.Status != sandbox.StatusRunning {
		t.Fatalf("the premise: the run handed back reads %s, want running", row.Status)
	}
	if hasten("t2", launch, sandbox.HasteForRoom, time.Second) {
		t.Error("a waiting launch moved passes hastened for a message")
	}
	stands("t2", first)
}

// A WAITING MESSAGE BRINGS THE PASSES' BOUND FORWARD, ONCE: only for a run whose
// turn is over or resumed, never one whose answer waits, never later than the
// bound it had, and never again for a second message, or a conversation with quick
// writers would put its own mail off.
func testAWaitingMessageHastensPassesOnce(t *testing.T, s sandbox.PendingStore) {
	hasten := func(turnID, launch string, within time.Duration) bool {
		t.Helper()
		won, err := s.HastenPasses(t.Context(), turnID, launch, sandbox.HasteForMail, within)
		if err != nil {
			t.Fatalf("HastenPasses %s: %v", turnID, err)
		}
		return won
	}
	finishing := func(turnID string) string {
		t.Helper()
		launch := mustLaunched(t, s, run(turnID))
		mustFinishing(t, s, turnID, launch)
		if hasten(turnID, launch, time.Second) {
			t.Fatalf("passes were hastened before %s's turn was over", turnID)
		}
		ending := decide(t, s, turnID, everyJob(sandbox.Fence{}, sandbox.Active)).Ending.ID
		if won, err := s.MoveToFinishing(t.Context(), turnID, ending); err != nil || !won {
			t.Fatalf("MoveToFinishing = %v, %v", won, err)
		}
		return launch
	}
	launch := finishing("t1")
	before := mustGet(t, s, "t1").JobPasses()
	if hasten("t1", launch, 2*passBound) || hasten("t1", "another-job", time.Second) {
		t.Fatal("passes were hastened past their bound, or for another job")
	}
	if !hasten("t1", launch, time.Minute) {
		t.Fatal("the first waiting message did not hasten the passes")
	}
	hastened := mustGet(t, s, "t1").JobPasses()
	if hastened.Hastened != sandbox.HasteForMail || !hastened.Until.Before(before.Until) || !hastened.Since.Equal(before.Since) {
		t.Fatalf("the hastened passes read %+v, want their bound alone brought forward from %v", hastened, before.Until)
	}
	if hasten("t1", launch, time.Second) {
		t.Fatal("a second waiting message moved the passes' bound again")
	}
	if again := mustGet(t, s, "t1").JobPasses(); !again.Until.Equal(hastened.Until) {
		t.Fatalf("the bound moved to %v, want %v kept", again.Until, hastened.Until)
	}
	launch = finishing("t2")
	if won, err := s.EndPasses(t.Context(), "t2", launch, sandbox.PassDone, ""); err != nil || !won {
		t.Fatalf("EndPasses = %v, %v", won, err)
	}
	if hasten("t2", launch, time.Second) {
		t.Fatal("passes already over were hastened")
	}
	// A RESUMED RUN'S, which its relaunch waits on.
	launch = mustLaunched(t, s, run("t3"))
	mustFinishing(t, s, "t3", launch)
	mustClaim(t, s, "t3")
	if !hasten("t3", launch, time.Minute) || mustGet(t, s, "t3").JobPasses().Hastened != sandbox.HasteForMail {
		t.Fatal("a waiting message did not hasten a resumed run's passes")
	}
}

// AN ENDING WAITS FOR ITS PASSES IN FINISHING, moved once and only while they
// run; the passes' end stands as the first writer recorded it, and the
// collection that comes after records its own reading only where none did.
func testAnEndingWaitsForItsPassesInFinishing(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	launch := mustLaunched(t, s, run("t1"))
	mustFinishing(t, s, "t1", launch)
	ending := decide(t, s, "t1", everyJob(sandbox.Fence{}, sandbox.Active)).Ending.ID
	if won, err := s.MoveToFinishing(ctx, "t1", "another-ending"); err != nil || won {
		t.Fatalf("a move naming another ending = %v, %v, want refused", won, err)
	}
	if won, err := s.MoveToFinishing(ctx, "t1", ending); err != nil || !won {
		t.Fatalf("MoveToFinishing = %v, %v", won, err)
	}
	if got := mustGet(t, s, "t1"); got.Status != sandbox.StatusFinishing {
		t.Fatalf("the moved run reads %q, want %q", got.Status, sandbox.StatusFinishing)
	}
	if won, err := s.MoveToFinishing(ctx, "t1", ending); err != nil || won {
		t.Fatalf("a second move = %v, %v, want refused", won, err)
	}
	if won, err := s.EndPasses(ctx, "t1", launch, sandbox.PassCut, "past its bound"); err != nil || !won {
		t.Fatalf("EndPasses = %v, %v", won, err)
	}
	if won, err := s.EndPasses(ctx, "t1", launch, sandbox.PassStopped, "stopped"); err != nil || won {
		t.Fatalf("a second end = %v, %v, want refused", won, err)
	}
	if _, won, err := s.CollectPasses(ctx, "t1", sandbox.PassCollection{Launch: launch, Ending: ending,
		Collector: collector}); err != nil || won {
		t.Fatalf("a collection under no claim = %v, %v, want refused", won, err)
	}
	// A FRAME'S COLLECTION UNDER AN ENDING DECIDED SINCE: its charge and record
	// land, its claim is dropped, and the passes stay the ending's to collect.
	mustClaimPasses(t, s, "t1", launch)
	raised, won, err := s.CollectPasses(ctx, "t1", sandbox.PassCollection{Launch: launch,
		Charge: sandbox.ChargedMark{Seat: 200, Company: 200}, Published: true, Collector: collector})
	if err != nil || !won || raised.Charge.Seat != 200 || !raised.Launch.Published ||
		raised.JobPasses() == nil || raised.JobPasses().Collected || raised.JobPasses().Collector != nil {
		t.Fatalf("a charged collection naming no ending of an ending run = %+v, %v, %v; want its charge "+
			"and record landed, its claim dropped and the passes uncollected", raised, won, err)
	}
	mustClaimPasses(t, s, "t1", launch)
	collected, won, err := s.CollectPasses(ctx, "t1", sandbox.PassCollection{
		Launch: launch, Ending: ending, Over: sandbox.PassDone,
		Charge: sandbox.ChargedMark{Seat: 300, Company: 300}, Published: true, Collector: collector,
	})
	if err != nil || !won {
		t.Fatalf("CollectPasses = %v, %v", won, err)
	}
	if p := collected.JobPasses(); p == nil || !p.Collected || p.Over != sandbox.PassCut || p.Why != "past its bound" {
		t.Fatalf("the collection left %+v, want the first end, cut, standing", p)
	}
	if collected.Charge.Seat != 300 || !collected.Launch.Published {
		t.Fatalf("the collection recorded charge %+v published %v, want both", collected.Charge,
			collected.Launch.Published)
	}
	if _, won, err := s.ClaimPasses(ctx, "t1", launch, sandbox.PassCollector{ID: collector}); err != nil || won {
		t.Fatalf("a claim after the collection = %v, %v, want refused", won, err)
	}
	if won, err := s.MoveToFinishing(ctx, "t1", ending); err != nil || won {
		t.Fatalf("a move after the collection = %v, %v, want refused", won, err)
	}
}

// AN ENDING WITH ITS TURN'S END ALONE LEFT WAITS FOR IT IN FINISHING: once that end is owed and its box
// is done with, and not before, since a box still to keep takes the run's slot.
func testAnEndingWaitsForItsEndsRecordInFinishing(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	moves := func(want bool, when string) {
		t.Helper()
		if won, err := s.MoveToFinishing(ctx, "t1", mustGet(t, s, "t1").Ending.ID); err != nil || won != want {
			t.Fatalf("MoveToFinishing %s = %v, %v, want %v", when, won, err, want)
		}
	}
	mustBeginLaunch(t, s, run("t1"))
	if err := s.AttachSandbox(ctx, "t1", sandbox.BoxRef{SandboxID: "box-1"}, sandbox.Fence{}); err != nil {
		t.Fatalf("AttachSandbox: %v", err)
	}
	decided, ok, err := s.DecideEnding(ctx, "t1", sandbox.Decision{
		License: everyJob(sandbox.Fence{}, sandbox.Active), Reclaim: true})
	if err != nil || !ok {
		t.Fatalf("DecideEnding = %v, %v", ok, err)
	}
	moves(false, "with no end owed")
	if _, ok, err := s.OweEnd(ctx, "t1", json.RawMessage(`{"outcome":"completed"}`), sandbox.EndFacts{}); err != nil || !ok {
		t.Fatalf("OweEnd = %v, %v", ok, err)
	}
	if !mustGet(t, s, "t1").KeepingBox() {
		t.Fatal("the premise: the run has no box to keep")
	}
	moves(false, "with its box to keep")
	if ok, err := s.MarkBoxDone(ctx, "t1", decided.Ending.ID, ""); err != nil || !ok {
		t.Fatalf("MarkBoxDone = %v, %v", ok, err)
	}
	moves(true, "with its end alone left")
	if got := mustGet(t, s, "t1"); got.Status != sandbox.StatusFinishing {
		t.Fatalf("the moved run reads %q, want %q", got.Status, sandbox.StatusFinishing)
	}
	moves(false, "a second time")
}

// ONE COLLECTION CLAIMS A JOB'S PASSES AT A TIME, before it reads the box, so
// nothing is charged or published twice: another's claim is refused, its
// collection writes nothing, and its own is taken again. A newer lease takes a
// claim over, as it takes a claimed run; an older one does not.
func testOneCollectionClaimsAJobsPassesAtATime(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	launch := mustLaunched(t, s, run("t1"))
	mustFinishing(t, s, "t1", launch)
	claim := func(c sandbox.PassCollector) bool {
		t.Helper()
		_, won, err := s.ClaimPasses(ctx, "t1", launch, c)
		if err != nil {
			t.Fatalf("ClaimPasses %+v: %v", c, err)
		}
		return won
	}
	if _, won, err := s.ClaimPasses(ctx, "t1", "another-job", sandbox.PassCollector{ID: "a"}); err != nil || won {
		t.Fatalf("a claim on another job's passes = %v, %v, want refused", won, err)
	}
	if !claim(sandbox.PassCollector{ID: "a"}) || claim(sandbox.PassCollector{ID: "b"}) ||
		!claim(sandbox.PassCollector{ID: "a"}) {
		t.Fatal("want the first claim taken, another refused, and the first's own taken again")
	}
	if _, won, err := s.CollectPasses(ctx, "t1", sandbox.PassCollection{Launch: launch, Collector: "b",
		Charge: sandbox.ChargedMark{Seat: 9, Company: 9}}); err != nil || won {
		t.Fatalf("a collection under another's claim = %v, %v, want refused", won, err)
	}
	if won, err := s.ReleasePasses(ctx, "t1", sandbox.PassRelease{Launch: launch, Collector: "b"}); err != nil || won {
		t.Fatalf("a release of another's claim = %v, %v, want refused", won, err)
	}
	if won, err := s.ReleasePasses(ctx, "t1", sandbox.PassRelease{Launch: launch, Collector: "a"}); err != nil || !won {
		t.Fatalf("ReleasePasses = %v, %v", won, err)
	}
	if !claim(sandbox.PassCollector{ID: "b"}) {
		t.Fatal("a claim on released passes was refused")
	}
	if !claim(sandbox.PassCollector{ID: "c", Owner: "node-2", Epoch: 2}) ||
		claim(sandbox.PassCollector{ID: "d", Owner: "node-1", Epoch: 1}) {
		t.Fatal("want a newer lease's claim taken over another's, and an older one's refused")
	}
	if _, won, err := s.CollectPasses(ctx, "t1", sandbox.PassCollection{Launch: launch, Collector: "b",
		Charge: sandbox.ChargedMark{Seat: 9, Company: 9}}); err != nil || won {
		t.Fatalf("a collection whose claim was taken over = %v, %v, want refused", won, err)
	}
	if got := mustGet(t, s, "t1"); got.Charge.Seat != 0 || got.JobPasses().Collector == nil ||
		got.JobPasses().Collector.ID != "c" {
		t.Fatalf("the row reads charge %+v, claim %+v; want nothing charged and the newer lease's claim",
			got.Charge, got.JobPasses().Collector)
	}
}

// A RELEASE KEEPS WHAT ITS COLLECTION CHARGED AND PUBLISHED, whoever holds the
// claim by then: the counters moved, so the next collection charges past the
// mark and publishes nothing again. Its charge is RAISED, NEVER LOWERED, and
// only its own claim is dropped.
func testAReleaseKeepsWhatItsCollectionCharged(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	launch := mustLaunched(t, s, run("t1"))
	mustFinishing(t, s, "t1", launch)
	mustClaimPasses(t, s, "t1", launch)
	if won, err := s.ReleasePasses(ctx, "t1", sandbox.PassRelease{Launch: "another-job", Collector: collector,
		Charge: sandbox.ChargedMark{Seat: 9, Company: 9}}); err != nil || won {
		t.Fatalf("a release naming another job = %v, %v, want refused", won, err)
	}
	if won, err := s.ReleasePasses(ctx, "t1", sandbox.PassRelease{Launch: launch, Collector: collector,
		Charge: sandbox.ChargedMark{Seat: 200, Company: 200}, Published: true}); err != nil || !won {
		t.Fatalf("ReleasePasses = %v, %v", won, err)
	}
	got := mustGet(t, s, "t1")
	if got.Charge.Seat != 200 || !got.Launch.Published || got.JobPasses().Collector != nil {
		t.Fatalf("the release left charge %+v, published %v, claim %+v; want its charge and record kept "+
			"and its claim dropped", got.Charge, got.Launch.Published, got.JobPasses().Collector)
	}
	if _, won, err := s.ClaimPasses(ctx, "t1", launch, sandbox.PassCollector{ID: "b"}); err != nil || !won {
		t.Fatalf("a claim on released passes = %v, %v", won, err)
	}
	if won, err := s.ReleasePasses(ctx, "t1", sandbox.PassRelease{Launch: launch, Collector: collector,
		Charge: sandbox.ChargedMark{Seat: 100, Company: 100}}); err != nil || won {
		t.Fatalf("a release lowering the charge under another's claim = %v, %v, want nothing written", won, err)
	}
	if won, err := s.ReleasePasses(ctx, "t1", sandbox.PassRelease{Launch: launch, Collector: collector,
		Charge: sandbox.ChargedMark{Seat: 300, Company: 300}}); err != nil || !won {
		t.Fatalf("a release raising the charge under another's claim = %v, %v, want it kept", won, err)
	}
	if got := mustGet(t, s, "t1"); got.Charge.Seat != 300 || got.JobPasses().Collector == nil ||
		got.JobPasses().Collector.ID != "b" {
		t.Fatalf("the row reads charge %+v, claim %+v; want the charge raised and the other's claim kept",
			got.Charge, got.JobPasses().Collector)
	}
}

// A MARK LISTS ONLY THE PASSES A BOX'S MARKER GIVES: those this build names,
// each once, at most [sandbox.PassesMax], the passes the row's figure models.
func testAMarkListsOnlyNamedPasses(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	launch := mustLaunched(t, s, run("t1"))
	for _, passes := range [][]sandbox.HarnessPass{
		{"unnamed"},
		{sandbox.PassMemory, sandbox.PassMemory},
		{sandbox.PassSkillReview, "unnamed", sandbox.PassMemory},
	} {
		if _, won, err := s.MarkFinishing(ctx, "t1", launch, passes, passBound); err == nil || won {
			t.Fatalf("a mark of %q = %v, %v, want an error", passes, won, err)
		}
	}
	if p := mustGet(t, s, "t1").JobPasses(); p != nil {
		t.Fatalf("a refused mark left %+v", p)
	}
	mustFinishing(t, s, "t1", launch)
}

// A COMPLETION NEVER CLAIMS A RUN WHOSE ENDING COLLECTS ITS PASSES: a stop
// decided on a running job, its passes ended and claimed by the ending's
// collection, and its completion announced after. The claim refuses a run
// whose ending is decided, so only one read charges the job.
func testACompletionNeverTakesPassesAnEndingCollects(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	launch := mustLaunched(t, s, run("t1"))
	mustFinishing(t, s, "t1", launch)
	decide(t, s, "t1", everyJob(sandbox.Fence{}, sandbox.Active))
	if won, err := s.EndPasses(ctx, "t1", launch, sandbox.PassStopped, "stopped"); err != nil || !won {
		t.Fatalf("EndPasses = %v, %v", won, err)
	}
	mustClaimPasses(t, s, "t1", launch)
	if _, won, err := s.ClaimForResume(ctx, "t1", sandbox.CompletionTail(launch), sandbox.Fence{}); err != nil || won {
		t.Fatalf("a completion's claim of an ending run = %v, %v, want refused", won, err)
	}
	if p := mustGet(t, s, "t1").JobPasses(); p == nil || p.Collected || p.Collector == nil || p.Collector.ID != collector {
		t.Fatalf("the passes read %+v after the completion, want them uncollected under the ending's claim", p)
	}
}

// THE ANSWER READ WHILE THE PASSES RUN IS RECORDED ON THE CLAIMED JOB, its
// charge RAISED, NEVER LOWERED, its spend and its verdict the first read's: a turn that
// resumes while its box runs on has no release to carry them, the collection at
// OVER charges only past the charge, and one that cannot read the box publishes
// the spend as what is known.
func testAnAnswerReadIsRecordedOnTheClaimedJob(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	launch := mustLaunched(t, s, run("t1"))
	mustFinishing(t, s, "t1", launch)
	read := sandbox.AnswerRead{Charge: sandbox.ChargedMark{Seat: 100, Company: 100},
		Spend:   sandbox.ReadSpend{InputTokens: 70, OutputTokens: 30, Turns: 4},
		Verdict: sandbox.AnswerVerdict{Success: true, Report: "the first"}}
	if won, err := s.RecordAnswerRead(ctx, "t1", launch, sandbox.Fence{}, read); err != nil || won {
		t.Fatalf("a record on an unclaimed run = %v, %v, want refused", won, err)
	}
	mustClaim(t, s, "t1")
	if won, err := s.RecordAnswerRead(ctx, "t1", "another-job", sandbox.Fence{}, read); err != nil || won {
		t.Fatalf("a record naming another job = %v, %v, want refused", won, err)
	}
	if won, err := s.RecordAnswerRead(ctx, "t1", launch, sandbox.Fence{}, read); err != nil || !won {
		t.Fatalf("RecordAnswerRead = %v, %v", won, err)
	}
	lower := sandbox.AnswerRead{Charge: sandbox.ChargedMark{Seat: 40, Company: 40},
		Spend: sandbox.ReadSpend{InputTokens: 1}}
	if won, err := s.RecordAnswerRead(ctx, "t1", launch, sandbox.Fence{}, lower); err != nil || won {
		t.Fatalf("a lower record = %v, %v, want refused", won, err)
	}
	got := mustGet(t, s, "t1")
	if got.Charge.Seat != 100 || got.Charge.Company != 100 {
		t.Fatalf("the row's charge reads %+v, want %+v", got.Charge, read.Charge)
	}
	if p := got.JobPasses(); p == nil || p.Answer == nil || *p.Answer != read.Spend {
		t.Fatalf("the row's passes read %+v, want the first read's spend %+v", p, read.Spend)
	} else if p.Verdict == nil || *p.Verdict != read.Verdict {
		t.Fatalf("the row's verdict reads %+v, want the first read's %+v", p.Verdict, read.Verdict)
	}
	// A CLAIMANT WHOSE LEASE MOVED writes nothing over its successor's record.
	if _, err := s.ClaimOwnership(ctx, "t1", "node-b:2", 5); err != nil {
		t.Fatalf("take over: %v", err)
	}
	stale := sandbox.Fence{Owner: "node-a:1", Epoch: 3}
	won, err := s.RecordAnswerRead(ctx, "t1", launch, stale,
		sandbox.AnswerRead{Charge: sandbox.ChargedMark{Seat: 500, Company: 500}})
	if !errors.Is(err, sandbox.ErrSeatNotHeld) || won {
		t.Fatalf("a stale claimant's record = %v, %v, want ErrSeatNotHeld", won, err)
	}
	if got := mustGet(t, s, "t1").Charge; got.Seat != 100 {
		t.Fatalf("a stale claimant's record landed: %+v", got)
	}
}
