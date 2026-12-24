package sandboxtest

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A JOB'S BOX SAYS ONCE WHICH SESSION IT STARTED, AND ONLY FOR ITS OWN JOB.
// The first record stands — a job's box starts one session, and a second word,
// either way, is no truer than the first — a record naming a job the row has
// moved on from is nothing, as is one for a run with no record, a start that is
// no session is refused, and the next launch's job starts with nothing said:
// what one job's box started is not the next's.
//
// Mutation: let a second record write over the first, record it on another
// job's row, or carry it across a relaunch, and a check goes red.
func testABoxsSessionStartIsRecordedOnceForItsOwnJob(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	launch := mustLaunched(t, s, run("t-start"))
	if ok, err := s.MarkSessionStart(ctx, "t-start", "another-job", sandbox.SessionStartFresh); err != nil || ok {
		t.Errorf("a start for a job the record does not hold = %v, %v", ok, err)
	}
	if _, err := s.MarkSessionStart(ctx, "t-start", launch, "resumed"); err == nil {
		t.Error("a start that is no session was taken")
	}
	if ok, err := s.MarkSessionStart(ctx, "t-start", launch, sandbox.SessionStartFresh); err != nil || !ok {
		t.Fatalf("MarkSessionStart = %v, %v", ok, err)
	}
	if ok, err := s.MarkSessionStart(ctx, "t-start", launch, sandbox.SessionStartContinued); err != nil || ok {
		t.Errorf("a second start wrote over the first: %v, %v", ok, err)
	}
	if got := mustGet(t, s, "t-start").Launch.SessionStart; got != sandbox.SessionStartFresh {
		t.Errorf("the record says %q, want the first word, %q", got, sandbox.SessionStartFresh)
	}
	mustBeginLaunch(t, s, run("t-start"))
	if got := mustGet(t, s, "t-start").Launch.SessionStart; got != "" {
		t.Errorf("the next job's record says %q, want nothing said", got)
	}
	if ok, err := s.MarkSessionStart(ctx, "t-none", "job-1", sandbox.SessionStartContinued); err != nil || ok {
		t.Errorf("a start for a run with no record = %v, %v", ok, err)
	}
}

// A JOB'S HARNESS CONNECTING ITS BRIDGE IS RECORDED ONCE, AND ONLY FOR ITS OWN
// JOB: a record naming a job the row has moved on from is nothing, as is one for
// a run with no record, and the next launch's job starts with nothing said, so a
// relaunch whose harness never connects is not read as one that did.
//
// Mutation: record it on another job's row, answer a second record as taken, or
// carry it across a relaunch, and a check goes red.
func testAHarnessConnectingItsBridgeIsRecordedOnceForItsOwnJob(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	launch := mustLaunched(t, s, run("t-bridge"))
	if mustGet(t, s, "t-bridge").Launch.BridgeConnected {
		t.Fatal("a job's record says its harness connected its bridge before anything said so")
	}
	if ok, err := s.MarkBridgeConnected(ctx, "t-bridge", "another-job"); err != nil || ok {
		t.Errorf("a connect for a job the record does not hold = %v, %v", ok, err)
	}
	if mustGet(t, s, "t-bridge").Launch.BridgeConnected {
		t.Error("another job's connect was recorded on this one")
	}
	if ok, err := s.MarkBridgeConnected(ctx, "t-bridge", launch); err != nil || !ok {
		t.Fatalf("MarkBridgeConnected = %v, %v", ok, err)
	}
	if ok, err := s.MarkBridgeConnected(ctx, "t-bridge", launch); err != nil || ok {
		t.Errorf("a second connect was recorded again: %v, %v", ok, err)
	}
	got := mustGet(t, s, "t-bridge")
	if !got.Launch.BridgeConnected || got.Handle().BridgeUnconnected {
		t.Errorf("the record says connected %v, its handle unconnected %v; want connected",
			got.Launch.BridgeConnected, got.Handle().BridgeUnconnected)
	}
	mustBeginLaunch(t, s, run("t-bridge"))
	if next := mustGet(t, s, "t-bridge"); next.Launch.BridgeConnected || !next.Handle().BridgeUnconnected {
		t.Error("the next job's record says its harness connected its bridge, which only the job before did")
	}
	if ok, err := s.MarkBridgeConnected(ctx, "t-none", "job-1"); err != nil || ok {
		t.Errorf("a connect for a run with no record = %v, %v", ok, err)
	}
}

// A MINTED SESSION IS BOUND ONCE, TO ITS OWN JOB, and only as its box could
// have started it: a fresh job binds any id but the one its launch asked it to
// continue, a job that continued binds that one alone, and once bound the same
// id answers as bound while any other is refused. Another job's record, a gone
// one and no id a harness names are refused, and the next launch's job starts
// with nothing bound. The bound id is the session the job ran.
//
// Mutation: let a second id write over the first, bind on another job's row,
// take a resume's other id or a fall back's continued one, or carry the bind
// across a relaunch, and a check goes red.
func testAMintedSessionIsBoundOnceToItsOwnJob(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	const (
		first  = "session_0b9c1d3e-5f70-4a8b-9c1d-2e3f4a5b6c7d"
		second = "session_7d6c5b4a-3f2e-4d1c-8b9a-07f5e3d1c9b0"
		// Each turn below continues a session of its own: an id one run binds,
		// no other run binds while it lives (testAMintedSessionIsOneLiveRuns).
		resumed = "session_2c4e6a8b-1d3f-4b5c-9e7a-0b1c2d3e4f5a"
		fellOff = "session_3d5f7b9c-2e4a-4c6d-8f0b-1c2d3e4f5a6b"
	)
	refused := func(name, turn string, bind sandbox.SessionBind) {
		t.Helper()
		if _, err := s.BindSession(ctx, turn, bind); !errors.Is(err, sandbox.ErrSessionBindRefused) {
			t.Errorf("%s: %v, want it refused", name, err)
		}
	}
	launch := mustLaunched(t, s, run("t-mint"))
	refused("another job", "t-mint", sandbox.SessionBind{Launch: "another-job", ID: first})
	refused("no id a harness names", "t-mint", sandbox.SessionBind{Launch: launch, ID: "../x"})
	refused("a run with no record", "t-none", sandbox.SessionBind{Launch: launch, ID: first})
	for range 2 {
		bound, err := s.BindSession(ctx, "t-mint", sandbox.SessionBind{Launch: launch, ID: first})
		if err != nil || bound.Launch.Minted != first {
			t.Fatalf("BindSession = %q, %v, want %s bound", bound.Launch.Minted, err, first)
		}
	}
	refused("a second id", "t-mint", sandbox.SessionBind{Launch: launch, ID: second})
	if got := mustGet(t, s, "t-mint"); got.Launch.Minted != first || got.SessionRan() != first {
		t.Errorf("the record binds %q and ran %q, want %s for both", got.Launch.Minted, got.SessionRan(), first)
	}
	mustBeginLaunch(t, s, run("t-mint"))
	if got := mustGet(t, s, "t-mint").Launch.Minted; got != "" {
		t.Errorf("the next job's record binds %q, want nothing bound", got)
	}

	// continuing is turn's job, its attach naming the session its launch continues.
	continuing := func(turn, session string) string {
		t.Helper()
		job := mustLaunched(t, s, run(turn))
		if err := s.AttachSandbox(t.Context(), turn, sandbox.BoxRef{SandboxID: "box-" + turn, CommandID: "cmd-1",
			SessionID: session}, sandbox.Fence{}); err != nil {
			t.Fatalf("the attach naming the continued session: %v", err)
		}
		return job
	}
	job := continuing("t-resume", resumed)
	refused("a resume reporting another", "t-resume", sandbox.SessionBind{Launch: job, ID: second, Continued: true})
	refused("a fall back reporting the continued", "t-resume", sandbox.SessionBind{Launch: job, ID: resumed})
	if bound, err := s.BindSession(ctx, "t-resume", sandbox.SessionBind{Launch: job, ID: resumed,
		Continued: true}); err != nil || bound.Launch.Minted != resumed {
		t.Errorf("a resume binding the session it continued = %q, %v", bound.Launch.Minted, err)
	}
	job = continuing("t-fell-back", fellOff)
	if bound, err := s.BindSession(ctx, "t-fell-back", sandbox.SessionBind{Launch: job, ID: second}); err != nil ||
		bound.Launch.Minted != second {
		t.Errorf("a fall back binding a session of its own = %q, %v", bound.Launch.Minted, err)
	}
}

// A JOB ITS TURN'S CAP ENDED IS RECORDED SO ONCE, AND ONLY FOR ITS OWN JOB. The
// collection that saw the job still working past its cap records it on the
// claimed row before it ends the job, and every later collection of that job
// reads it there: a record naming a job the row has moved on from is nothing,
// as is one for a run with no record; a second record changes nothing; and the
// next launch's job starts with nothing said, since what one job's cap ended is
// not the next's.
//
// Mutation: record it on another job's row, or carry it across a relaunch, and
// a check goes red.
func testAJobItsCapEndedIsRecordedOnceForItsOwnJob(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	launch := mustLaunched(t, s, run("t-capped"))
	mustClaim(t, s, "t-capped")
	if ok, err := s.MarkEndedAtDeadline(ctx, "t-capped", "another-job"); err != nil || ok {
		t.Errorf("the cap's end of a job the record does not hold = %v, %v", ok, err)
	}
	if ok, err := s.MarkEndedAtDeadline(ctx, "t-capped", launch); err != nil || !ok {
		t.Fatalf("MarkEndedAtDeadline = %v, %v", ok, err)
	}
	if ok, err := s.MarkEndedAtDeadline(ctx, "t-capped", launch); err != nil || ok {
		t.Errorf("a second record of the cap's end = %v, %v, want nothing written", ok, err)
	}
	if !mustGet(t, s, "t-capped").Launch.EndedAtDeadline {
		t.Fatal("the job's record does not say its turn's cap ended it")
	}
	mustBeginLaunch(t, s, run("t-capped"))
	if mustGet(t, s, "t-capped").Launch.EndedAtDeadline {
		t.Error("the next job's record says its turn's cap ended it, want nothing said")
	}
	if ok, err := s.MarkEndedAtDeadline(ctx, "t-none", "job-1"); err != nil || ok {
		t.Errorf("the cap's end of a run with no record = %v, %v", ok, err)
	}
}

// A RUNNING JOB THE LAUNCHING NODE ENDED IS RECORDED SO ONCE, AND ONLY FOR ITS
// OWN JOB, whether its turn cap's watch ended it or its poll did, its script
// having outlived its harness; each record is its own. The node records it on
// the running row before the job's completion is announced, and the job's
// collection reads it there: a record naming a job the row has moved on from is
// nothing, as is one for a job not running (still launching, or claimed) and
// one for a run with no record; a second record, of either end, changes nothing,
// so a job is ended for one reason; and the next launch's job starts with
// nothing said.
//
// Mutation: record it on another job's row or on a row not running, record one
// as the other or beside it, or carry it across a relaunch, and a check goes red.
func testARunningJobItsNodeEndedIsRecordedOnceForItsOwnJob(t *testing.T, s sandbox.PendingStore) {
	held := func(ctx context.Context, turnID, launch string) (bool, error) {
		return s.MarkEndedHeld(ctx, turnID, launch, sandbox.HeldUnchecked, 500)
	}
	for _, end := range []struct {
		name string
		mark func(ctx context.Context, turnID, launch string) (bool, error)
		says sandbox.LaunchRecord
	}{
		{"turn-cap", s.MarkEndedAtTurnCap, sandbox.LaunchRecord{EndedAtTurnCap: true}},
		{"past-harness", s.MarkEndedPastHarness, sandbox.LaunchRecord{EndedPastHarness: true}},
		{"held", held, sandbox.LaunchRecord{EndedHeld: sandbox.HeldUnchecked, EndedHeldAnswer: 500}},
	} {
		t.Run(end.name, func(t *testing.T) {
			ctx := t.Context()
			id := func(state string) string { return "t-" + end.name + "-" + state }
			said := func(turnID string) sandbox.LaunchRecord {
				l := mustGet(t, s, turnID).Launch
				return sandbox.LaunchRecord{EndedAtTurnCap: l.EndedAtTurnCap, EndedPastHarness: l.EndedPastHarness,
					EndedHeld: l.EndedHeld, EndedHeldAnswer: l.EndedHeldAnswer}
			}
			launching := mustBeginLaunch(t, s, run(id("launching")))
			if ok, err := end.mark(ctx, id("launching"), launching); err != nil || ok {
				t.Errorf("the end of a job still launching = %v, %v", ok, err)
			}
			launch := mustLaunched(t, s, run(id("ended")))
			if ok, err := end.mark(ctx, id("ended"), "another-job"); err != nil || ok {
				t.Errorf("the end of a job the record does not hold = %v, %v", ok, err)
			}
			if ok, err := end.mark(ctx, id("ended"), launch); err != nil || !ok {
				t.Fatalf("recording the end = %v, %v", ok, err)
			}
			if ok, err := end.mark(ctx, id("ended"), launch); err != nil || ok {
				t.Errorf("a second record of the end = %v, %v, want nothing written", ok, err)
			}
			for _, mark := range []func(context.Context, string, string) (bool, error){
				s.MarkEndedAtTurnCap, s.MarkEndedPastHarness, held} {
				if ok, err := mark(ctx, id("ended"), launch); err != nil || ok {
					t.Errorf("recording an end beside the one recorded = %v, %v, want nothing written", ok, err)
				}
			}
			if got := said(id("ended")); !reflect.DeepEqual(got, end.says) {
				t.Fatalf("the job's record says %+v, want %+v", got, end.says)
			}
			claimed := mustLaunched(t, s, run(id("claimed")))
			mustClaim(t, s, id("claimed"))
			if ok, err := end.mark(ctx, id("claimed"), claimed); err != nil || ok {
				t.Errorf("the end of a claimed job = %v, %v", ok, err)
			}
			mustClaim(t, s, id("ended"))
			mustBeginLaunch(t, s, run(id("ended")))
			if got := said(id("ended")); !reflect.DeepEqual(got, sandbox.LaunchRecord{}) {
				t.Errorf("the next job's record says %+v, want nothing said", got)
			}
			if ok, err := end.mark(ctx, id("none"), "job-1"); err != nil || ok {
				t.Errorf("the end of a run with no record = %v, %v", ok, err)
			}
		})
	}
}

// A RUN THAT ASKED A PERSON IS ENDED FOR IT ONLY ONCE ITS BOX RESTED SINCE.
// The question's recording dates it on the store's clock, and the launching node
// may end the job for it ([sandbox.HeldAsked]) once its box tried to report at
// rest after that: never for a job that asked nothing, a try from before the
// question or a box told to end already, whose own end decides; once; and only
// through this write, which judges the order. The question's date is the runs
// bucket's and the wait since the read this node's own, neither a clock a case
// moves, so the question is staged as one recorded a minute ago ([heldAgo]).
//
// Mutation: date no question, end the job whenever the box rested, or beside the
// box's own end, and a check goes red.
func testARunThatAskedAPersonIsEndedOnlyOnceItRestedSince(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	launch := mustLaunched(t, s, run("t-asked"))
	end := func(rested time.Duration) bool {
		t.Helper()
		ok, err := s.MarkEndedAsked(ctx, "t-asked", launch, rested, time.Now())
		if err != nil {
			t.Fatalf("MarkEndedAsked: %v", err)
		}
		return ok
	}
	if end(0) {
		t.Fatal("a job that asked nothing was ended for its question")
	}
	if got, err := s.RecordAsk(ctx, "t-asked", launch, branchAsk()); err != nil || got != sandbox.AskRecorded {
		t.Fatalf("RecordAsk = %q, %v", got, err)
	}
	heldAgo(t, s, "t-asked", launch, time.Minute)
	if end(2 * time.Minute) {
		t.Error("a job was ended for a rest before its question")
	}
	if !end(time.Second) {
		t.Fatal("a job that rested after its question was not ended for it")
	}
	if end(0) {
		t.Error("a second end was written")
	}
	if got := mustGet(t, s, "t-asked").Launch.EndedHeld; got != sandbox.HeldAsked {
		t.Errorf("the job's record says it ended for %q, want %q", got, sandbox.HeldAsked)
	}
	if _, err := s.MarkEndedHeld(ctx, "t-asked", launch, sandbox.HeldAsked, 0); err == nil {
		t.Error("an end for a question was written without its order judged")
	}
	told := mustLaunched(t, s, run("t-told"))
	if got, err := s.RecordAsk(ctx, "t-told", told, branchAsk()); err != nil || got != sandbox.AskRecorded {
		t.Fatalf("RecordAsk = %q, %v", got, err)
	}
	if _, ok, err := s.StepHold(ctx, "t-told", told,
		func(h sandbox.RunHold, _ coord.StoreNow[coord.InRuns]) sandbox.RunHold {
			h.Ended = sandbox.WhyAsked
			return h
		}); err != nil || !ok {
		t.Fatalf("StepHold = %v, %v", ok, err)
	}
	heldAgo(t, s, "t-told", told, time.Minute)
	if ok, err := s.MarkEndedAsked(ctx, "t-told", told, time.Second, time.Now()); err != nil || ok {
		t.Errorf("a box told to end for its question was ended for it again = %v, %v", ok, err)
	}
}

// heldAgo stages d having passed since a held job's question was recorded, and
// since an engine claimed its put where one did: both dates, the runs bucket's,
// moved back by d. The question must have one.
func heldAgo(t *testing.T, s sandbox.PendingStore, turnID, launch string, d time.Duration) {
	t.Helper()
	ago := func(at coord.Stored[coord.InRuns]) coord.Stored[coord.InRuns] {
		if at.IsZero() {
			return at
		}
		return coord.StoredOn[coord.InRuns](at.Shown().Add(-d))
	}
	dated := false
	if _, ok, err := s.StepHold(t.Context(), turnID, launch,
		func(h sandbox.RunHold, _ coord.StoreNow[coord.InRuns]) sandbox.RunHold {
			dated = !h.AskedAt.IsZero()
			h.AskedAt, h.PutAt = ago(h.AskedAt), ago(h.PutAt)
			return h
		}); err != nil || !ok || !dated {
		t.Fatalf("date run %s's question back: %v, %v, dated %v", turnID, ok, err, dated)
	}
}

// HOW A JOB'S HARNESS ENDED IS RECORDED FOR ITS OWN JOB, AND CUT OFF STANDS. The
// read that collects a job records on the claimed row whether its harness ended
// its own run, and a relaunch that carries the round on in the job's box reads
// it there: a record naming a job the row has moved on from is nothing, as is
// one for a run with no record; the same end again changes nothing; a cut-off
// end is recorded over an own run, and an own run never over a cut-off end,
// since a later read must never call whole a copy an earlier one found cut off;
// an end this build does not know is refused; and the next launch's job starts
// with nothing said, since how one job's harness ended is not the next's.
//
// Mutation: record an own run over a cut-off end, record it on another job's
// row, or carry it across a relaunch, and a check goes red.
func testAJobsHarnessEndIsRecordedForItsOwnJobAndCutOffStands(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	launch := mustLaunched(t, s, run("t-ended"))
	mustClaim(t, s, "t-ended")
	mark := func(job string, end sandbox.HarnessEnd) bool {
		t.Helper()
		ok, err := s.MarkHarnessEnd(ctx, "t-ended", job, sandbox.EndRead{End: end})
		if err != nil {
			t.Fatalf("MarkHarnessEnd(%s, %q): %v", job, end, err)
		}
		return ok
	}
	recorded := func() sandbox.HarnessEnd {
		t.Helper()
		return mustGet(t, s, "t-ended").Launch.HarnessEnd
	}
	if mark("another-job", sandbox.HarnessEndOwnRun) || recorded() != "" {
		t.Errorf("an end of a job the record does not hold was written: %q", recorded())
	}
	if !mark(launch, sandbox.HarnessEndOwnRun) || recorded() != sandbox.HarnessEndOwnRun {
		t.Fatalf("the job's record says %q, want its harness's own run", recorded())
	}
	if mark(launch, sandbox.HarnessEndOwnRun) {
		t.Error("the same end recorded again changed the record")
	}
	if !mark(launch, sandbox.HarnessEndCutOff) || recorded() != sandbox.HarnessEndCutOff {
		t.Fatalf("the job's record says %q after a read found its harness cut off, want cut off", recorded())
	}
	if mark(launch, sandbox.HarnessEndOwnRun) || recorded() != sandbox.HarnessEndCutOff {
		t.Errorf("an own run was recorded over a cut-off end: the record says %q", recorded())
	}
	if _, err := s.MarkHarnessEnd(ctx, "t-ended", launch, sandbox.EndRead{End: "saved"}); err == nil {
		t.Error("an end this build does not know was taken")
	}
	mustBeginLaunch(t, s, run("t-ended"))
	if got := recorded(); got != "" {
		t.Errorf("the next job's record says %q, want nothing said", got)
	}
	if ok, err := s.MarkHarnessEnd(ctx, "t-none", "job-1", sandbox.EndRead{End: sandbox.HarnessEndCutOff}); err != nil ||
		ok {
		t.Errorf("an end of a run with no record = %v, %v", ok, err)
	}
}

// HOW A JOB'S HARNESS ENDED RIDES EVERY WRITE OF THE JOB'S RECORD UNTIL THE NEXT
// LAUNCH. A person's answer can come days after the collection that recorded
// it, and the record is rewritten whole by every write in between — a status, a
// lease, a bridged call, a claim and its release, a park — each of which must
// write the end back as it read it, on the wire under its own key, so the
// relaunch the answer drives reads what the collection found; only the next
// launch, which replaces the job's record whole, says nothing again.
//
// Mutation: leave the field off the wire (`json:"-"`), or rebuild the job's
// record in a write that is not a relaunch's, and a check goes red.
func testAJobsHarnessEndRidesEveryWriteOfItsRecord(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	const turn = "t-ended-writes"
	launch := mustLaunched(t, s, run(turn))
	if ok, err := s.MarkHarnessEnd(ctx, turn, launch, sandbox.EndRead{End: sandbox.HarnessEndCutOff}); err != nil ||
		!ok {
		t.Fatalf("MarkHarnessEnd = %v, %v", ok, err)
	}
	check := func(step string) {
		t.Helper()
		if got := mustGet(t, s, turn).Launch.HarnessEnd; got != sandbox.HarnessEndCutOff {
			t.Errorf("after %s the job's record says %q, want the cut-off end the collection recorded",
				step, got)
		}
	}
	check("the record")
	if err := s.SetStatus(ctx, turn, sandbox.StatusRunning, sandbox.Fence{}); err != nil {
		t.Fatal(err)
	}
	check("a status write")
	if _, err := s.ClaimOwnership(ctx, turn, "node-b", 2); err != nil {
		t.Fatal(err)
	}
	check("a lease")
	if _, err := s.AppendBridgeCall(ctx, turn, sandbox.BridgeAppend{Launch: launch,
		Call: sandbox.BridgeCall{Name: "read_page"}}); err != nil {
		t.Fatal(err)
	}
	check("a bridged call")
	claimed := mustClaim(t, s, turn)
	check("the claim")
	mustRelease(t, s, claimed)
	check("its release")
	park(t, s, turn)
	check("a park")
	mustBeginLaunch(t, s, run(turn))
	if got := mustGet(t, s, turn).Launch.HarnessEnd; got != "" {
		t.Errorf("the next launch's job reads %q, the job before's end, want nothing said", got)
	}
}

// A RELEASE RECORDS HOW THE JOB'S HARNESS ENDED BY THE RECORD'S OWN RULE, in the
// write that returns the row to running ([sandbox.Release.HarnessEnd]): an end
// over nothing is recorded, a cut-off end over an own run too, and an own run
// over a recorded cut-off leaves the cut-off standing.
//
// Mutation: write the release's end over the record's whenever it carries one,
// and the cut-off is lost.
func testAReleaseRecordsTheHarnessEndByTheRecordsRule(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	const turn = "t-released-end"
	mustLaunched(t, s, run(turn))
	for _, step := range []struct{ carries, want sandbox.HarnessEnd }{
		{sandbox.HarnessEndOwnRun, sandbox.HarnessEndOwnRun},
		{sandbox.HarnessEndCutOff, sandbox.HarnessEndCutOff},
		{sandbox.HarnessEndOwnRun, sandbox.HarnessEndCutOff},
	} {
		release := releaseOf(mustClaim(t, s, turn))
		release.HarnessEnd = step.carries
		if released, err := s.ReleaseClaim(ctx, turn, release); err != nil || !released {
			t.Fatalf("a release carrying %q = %v, %v", step.carries, released, err)
		}
		if got := mustGet(t, s, turn).Launch.HarnessEnd; got != step.want {
			t.Fatalf("a release carrying %q left the record saying %q, want %q", step.carries, got, step.want)
		}
	}
}

func testCollectPublishesThePhase(t *testing.T, b timed) {
	// THE DURABLE HALF OF PUBLISHING A COLLECTED RUN'S PHASE ONCE, and of
	// what that record states. The launch dates the job on the store's own
	// clock and names its model; the suspension files it under the
	// executor's iteration; the release that reopens the run to a retry
	// carries whether its record went out, and a later release that says
	// nothing never takes that back. A second launch is a second job with a
	// record of its own.
	//
	// Each job is dated exactly the instant it launched, the second a second
	// after the first ([timed]).
	s, clock := b.store, b.clock
	launched := clock.Now()
	r := run("t1")
	r.Launch = sandbox.LaunchRecord{Model: "claude-sonnet-5",
		// Not the caller's to choose: the store dates the job.
		StartedAt: base, Published: true, Iteration: 9}
	mustLaunched(t, s, r)
	got := mustGet(t, s, "t1")
	facts := got.Launch
	if !facts.StartedAt.Equal(launched) {
		t.Errorf("the job is dated %s, not the instant it launched, %s", facts.StartedAt, launched)
	}
	if facts.Model != "claude-sonnet-5" || facts.Iteration != suspension().Iteration || facts.Published {
		t.Errorf("the launch record = %+v, want the model, iteration %d and nothing published",
			facts, suspension().Iteration)
	}

	claimed := mustClaim(t, s, "t1")
	release := releaseOf(claimed)
	release.Published = true
	if released, err := s.ReleaseClaim(t.Context(), "t1", release); err != nil || !released {
		t.Fatalf("release: released=%v err=%v", released, err)
	}
	retry := mustClaim(t, s, "t1")
	if !retry.Launch.Published {
		t.Fatal("the retry's claim came back without the publish the first attempt made")
	}
	mustRelease(t, s, retry)
	if !mustGet(t, s, "t1").Launch.Published {
		t.Error("a release that carried no publish erased the record of one")
	}

	// THE SECOND JOB A SECOND LATER, on the store's clock.
	clock.Advance(time.Second)
	relaunched := launched.Add(time.Second)
	mustBeginLaunch(t, s, run("t1"))
	next := mustGet(t, s, "t1")
	if f := next.Launch; f.Published || f.Iteration != 0 || !f.StartedAt.Equal(relaunched) {
		t.Errorf("the second job, launched %s, carries %+v: want a record of its own, dated then",
			relaunched, f)
	}
}
