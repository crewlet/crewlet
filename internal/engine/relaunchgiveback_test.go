package engine_test

import (
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// A RELAUNCH THAT CANNOT MAKE ITS BOX KEEPS THE PERSON'S ANSWER on its run, and
// the retry that gets a box is told it: the box it waited in was reclaimed for
// the new one, and the run is neither ended nor asked again.
//
// Mutation: open the new job on the row before its box is made, and the answer
// goes with the run.
func TestARelaunchWithNoBoxKeepsThePersonsAnswer(t *testing.T) {
	t.Parallel()
	w := newSpentWorld(t)
	resumer := &relaunchingResumer{manager: w.manager, store: w.store}
	h := w.holder(t, sandbox.Fence{Owner: "node-x", Epoch: 1}, resumer)
	resumer.coordinator = h.coordinator
	run := w.parked(t, h)
	provider := fakeBoxes(t, w.manager)
	provider.CreateErr = errors.New("the cell is out of room")
	provider.Vanish(run.SandboxID, true)
	h.deliver(t, answerAgainst(run, "use main"))
	h.retries.fire()
	if resumer.count() == 0 {
		t.Fatal("the premise: the run was resumed with the answer")
	}
	kept := mustRun(t, w.store, "t1")
	if kept.Status != sandbox.StatusAnswered || kept.Ending != nil || kept.Answer == nil || kept.Answer.Taken() ||
		kept.LaunchID != run.LaunchID {
		t.Fatalf("with no box the run is %q of job %q, ending %+v, answer %+v; want it answered as it was",
			kept.Status, kept.LaunchID, kept.Ending, kept.Answer)
	}
	if n := len(w.board.handedBack()); n != 0 {
		t.Errorf("%d copies of an answer the run still holds went back to the seat", n)
	}

	provider.CreateErr = nil
	h.retries.fire()
	now := mustRun(t, w.store, "t1")
	if now.Status != sandbox.StatusRunning || now.LaunchID == run.LaunchID || now.SandboxID == run.SandboxID ||
		now.Answer != nil {
		t.Errorf("once a box can be made the run is %q of job %q in %q, answer %+v; want the next job running, "+
			"the answer told", now.Status, now.LaunchID, now.SandboxID, now.Answer)
	}
}

// A ROUND ITS REVIEWER SENT BACK SURVIVES A RELAUNCH THAT GETS NO BOX: the run is
// its finished job's again, and the retry collects the same result though that
// job's box was reclaimed for the new one.
//
// Mutation: keep no outcome as the box goes, and the retry reads the job lost;
// open the new job before its box is made, and the run is ended.
func TestARelaunchWithNoBoxKeepsTheRoundSentBack(t *testing.T) {
	t.Parallel()
	w := newSpentWorld(t)
	resumer := &relaunchingResumer{manager: w.manager, store: w.store}
	h := w.holder(t, sandbox.Fence{Owner: "node-x", Epoch: 1}, resumer)
	resumer.coordinator = h.coordinator
	if _, err := h.coordinator.Launch(t.Context(), w.manager, resumer.launch("t1")); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if _, err := w.store.MarkSuspended(t.Context(), "t1",
		sandbox.Suspension{Launch: sandboxtest.JobOf(t, w.store, "t1"), State: []byte(`{"messages":[]}`)}); err != nil {
		t.Fatalf("MarkSuspended: %v", err)
	}
	provider := fakeBoxes(t, w.manager)
	w.runner.Finish(sandbox.Result{Text: "the round's report", Success: true})
	first := mustRun(t, w.store, "t1")
	provider.CreateErr = errors.New("the cell is out of room")
	resumer.before = func() { provider.Vanish(first.SandboxID, true) }
	done := types.ExecutorFinished{Agent: first.AgentID, AgentHandle: first.AgentHandle, RoleName: first.Role,
		TurnID: "t1", LaunchID: first.LaunchID, SandboxID: first.SandboxID, Harness: first.Harness}
	if err := h.coordinator.OnCompleted(t.Context(), done, events.New(done, events.TraceContext{})); err != nil {
		t.Fatalf("a completion whose relaunch got no box = %v, want its run held for the next attempt", err)
	}
	kept := mustRun(t, w.store, "t1")
	if kept.Status != sandbox.StatusRunning || kept.LaunchID != first.LaunchID || kept.Ending != nil ||
		len(kept.ExecuteState) == 0 {
		t.Fatalf("with no box the run is %q of job %q, ending %+v, state %d bytes; want its finished job's",
			kept.Status, kept.LaunchID, kept.Ending, len(kept.ExecuteState))
	}
	if kept.HasBox() {
		t.Errorf("the run still names box %q, reclaimed for the job that got none", kept.SandboxID)
	}

	provider.CreateErr, resumer.before = nil, nil
	w.ahead.Store(int64(time.Hour))
	complete(t, h.coordinator, w.store, "t1")
	if now := mustRun(t, w.store, "t1"); now.LaunchID == first.LaunchID || now.Status != sandbox.StatusRunning {
		t.Errorf("once a box can be made the run is %q of job %q, want the next job running", now.Status, now.LaunchID)
	}
	if got := resumer.answers(); len(got) != 2 || got[0] == "" || got[0] != got[1] {
		t.Errorf("the round was resumed on %q, want the same report twice", got)
	}
}

// fakeBoxes is the manager's stand-in host.
func fakeBoxes(t *testing.T, m *sandbox.Manager) *sandbox.FakeProvider {
	t.Helper()
	p, err := m.Provider(sandbox.Direct)
	if err != nil {
		t.Fatalf("Provider: %v", err)
	}
	return p.(*sandbox.FakeProvider)
}
