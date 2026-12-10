package sandbox

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// refusedResumeWords is how a run whose harness refused its resume is said.
const refusedResumeWords = "refused to resume"

// finishedResumeRefused is the result of a job that continued a session its
// harness refused to resume, as Hermes's decoder reads it.
func finishedResumeRefused(session *FakeSession, id string) Result {
	return Result{Error: "Gateway disconnected; turn outcome is unknown.", ResumeRefused: true, Continued: true,
		SessionID: id, Captured: &session.Archive}
}

// A job whose harness refused to resume the session it continued is recorded
// as that, and its session is retired, not kept: every later launch of it would
// be refused the same way.
//
// Mutation: drop resumeRefused from sessionSpent or the record's kind, and it
// goes red.
func TestAJobWhoseHarnessRefusedItsResumeIsRecordedAndRetiresItsSession(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, writes, keep := keepingRig(t)
		rig.launchKept(t, "t1")
		rig.runner.Finish(finishedResumeRefused(rig.runner.Session, "s-1"))
		collectHeld(t, rig, "t1")

		run := rig.get("t1")
		if want := spentAs(run.SessionRan(), executorkeep.LossResumeRefused); want[0].Session == "" ||
			!slices.Equal(run.SpentSessions, want) {
			t.Fatalf("the row retired %+v, want the session the job ran, its resume refused, %+v",
				run.SpentSessions, want)
		}
		if run.Capture == nil || run.Capture.State != CaptureRefused || run.Kept != nil ||
			len(keep.uploads()) != 0 || len(writes.captured()) != 0 {
			t.Fatalf("the row holds capture %+v, kept %+v, with %d uploads and %d records: want nothing "+
				"kept of a session its harness will not resume", run.Capture, run.Kept, len(keep.uploads()),
				len(writes.captured()))
		}
		recs := rig.collected()
		if len(recs) != 1 || !recs[0].Failed || recs[0].ErrorKind != types.ExecutorErrorResumeRefused ||
			!strings.Contains(recs[0].SessionNotKept, refusedResumeWords) {
			t.Fatalf("the launch's record is %+v, want resume_refused and why its session was not kept", recs)
		}
	})
}

// Only a job that FAILED resuming a session it CONTINUED had its resume refused:
// a fresh session has nothing to resume, whether the box's record or the
// bridge token says so; a success or a job stopped, lost or parked on a
// question did not fail; and a job out of context, refused by its provider,
// killed for memory or ended on request failed for that, not its resume.
//
// Mutation: drop a guard from resumeRefused, and its case goes red.
func TestOnlyAFailedJobThatContinuedASessionHadItsResumeRefused(t *testing.T) {
	t.Parallel()
	refused := Result{ResumeRefused: true, Continued: true}
	if got := sessionSpent(PendingRun{}, refused); got != executorkeep.LossResumeRefused {
		t.Fatalf("a failed job that continued a session its harness refused is spent as %q", got)
	}
	freshToken := PendingRun{Launch: LaunchRecord{SessionStart: SessionStartFresh}}
	for name, tc := range map[string]struct {
		run    PendingRun
		result Result
	}{
		"a job that started its session":       {PendingRun{}, Result{ResumeRefused: true}},
		"a job its token says started its own": {freshToken, refused},
		"a job that succeeded":                 {PendingRun{}, Result{Success: true, ResumeRefused: true, Continued: true}},
		"a job a person stopped":               {PendingRun{Stop: &RunStop{By: "ana"}}, refused},
		"a job lost with its host":             {PendingRun{Lost: &JobLoss{}}, refused},
		"a job parked on a question":           {PendingRun{Question: "which branch?"}, refused},
		"a job continued with no refusal":      {PendingRun{}, Result{Continued: true}},
		"a job out of context": {PendingRun{}, Result{ResumeRefused: true, Continued: true,
			ContextExhausted: true}},
		"a job its provider refused": {PendingRun{}, Result{ResumeRefused: true, Continued: true,
			RequestRefused: true}},
		"a job killed for memory": {PendingRun{}, Result{ResumeRefused: true, Continued: true,
			OutOfMemory: true}},
		"a job ended on request": {PendingRun{}, Result{ResumeRefused: true, Continued: true,
			JobEnd: JobEndAsked}},
	} {
		if resumeRefused(tc.run, tc.result) {
			t.Errorf("%s had its resume refused", name)
		}
	}
}

// The conversation's next launch after a refused resume starts a session of its
// own, told the loss: the collection retired the base the job could not resume,
// so no relaunch continues it.
//
// Mutation: drop resumeRefused from sessionSpent, and the relaunch continues
// the base.
func TestTheLaunchAfterARefusedResumeStartsFreshSayingSo(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _ := conversingRig(t)
		read := frozenReadOf(logbook, logbook.endedTurn(t, "b1", "s-base", "the base's transcript"))
		ctx := t.Context()
		if _, err := rig.coordinator.Launch(ctx, rig.manager, continuingBase("t2", read)); err != nil {
			t.Fatalf("the first launch: %v", err)
		}
		rig.suspend("t2")
		rig.runner.Finish(finishedResumeRefused(rig.runner.Session, "s-base"))
		collectHeld(t, rig, "t2")

		continued, why := rig.coordinator.ContinuedCapture(ctx, "t2", RestorerUnder(rig.runner, ""))
		if continued.Base != nil || !strings.Contains(why, executorkeep.LossResumeRefused.Words()) ||
			!strings.Contains(why, "s-base") {
			t.Fatalf("the relaunch continues base %+v (%q), want none, saying its resume was refused",
				continued.Base, why)
		}
		got := rig.coordinator.continueSession(ctx, continuingBaseRequest("t2"), rig.get("t2"),
			NewFakeSandbox("box-1"), rig.runner, false, false)
		t.Cleanup(got.release)
		if got.kind != BriefFresh || got.session != "" || got.carried != nil {
			t.Fatalf("the launch hands %s on session %q, want a session of its own", got.kind, got.session)
		}
	})
}
