package sandbox

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// A KEPT SESSION SAYS WHAT IT HOLDS OF ITS AGENT'S EMAILS, by the run's row as it stands once the
// session is packed: a tool says it there before it hands any over, and that can be while the read that
// takes the session is under way. The turn's begin says what it began with, and its end all of it.
//
// Mutation: record what the copy of the row says that the read began with.
func TestAKeptSessionSaysWhatItHoldsOfEmail(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, writes, keep := keepingRig(t)
		rig.launchKept(t, "t1")
		session := rig.runner.Session
		rig.runner.Finish(Result{Success: true, SessionID: "s-1", Captured: &session.Archive})
		keep.mintGate = make(chan struct{})
		collectLeaving(t, rig, "t1")
		one := executorkeep.EmailOf("email:" + uuid.NewString())
		if _, err := rig.pending.HoldEmails(t.Context(), "t1", one); err != nil {
			t.Fatal(err)
		}
		close(keep.mintGate)
		rig.awaitKeeps()
		captures := writes.captured()
		if len(captures) != 1 || captures[0].Emails != one {
			t.Fatalf("the log was handed %+v, want one capture that holds %q", captures, one)
		}
		if owed, err := rig.coordinator.OweEnd(t.Context(), "t1", executorkeep.Ending{
			Outcome: executorkeep.OutcomeCompleted}, EndFacts{}); err != nil || !owed {
			t.Fatalf("OweEnd = %v, %v", owed, err)
		}
		if _, err := rig.coordinator.publishEnd(t.Context(), rig.get("t1")); err != nil {
			t.Fatalf("publishEnd: %v", err)
		}
		if ends := writes.endedRecords(); len(ends) != 1 || ends[0].Emails != one {
			t.Errorf("the log was handed the ends %+v, want one that holds %q", ends, one)
		}
	})
}

// A SESSION THAT CAN'T SAY WHAT IT HOLDS IS NOT KEPT. Recorded without a word, it would show the
// emails in it to everybody.
//
// Mutation: record it with what the copy of the row says.
func TestASessionThatCannotSayWhatItHoldsIsNotKept(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, writes, keep := keepingRig(t)
		rig.launchKept(t, "t1")
		session := rig.runner.Session
		rig.runner.Finish(Result{Success: true, SessionID: "s-1", Captured: &session.Archive})
		keep.mintGate = make(chan struct{})
		collectLeaving(t, rig, "t1")
		store := &refusingStore{inner: rig.coordinator.pending}
		rig.coordinator.pending = store
		store.mu.Lock()
		store.refuse = []string{"Get"}
		store.mu.Unlock()
		close(keep.mintGate)
		rig.awaitKeeps()
		if captures := writes.captured(); len(captures) != 0 {
			t.Errorf("the log was handed %+v, want no capture that doesn't say what it holds", captures)
		}
		if run := rig.get("t1"); run.Kept != nil && run.Kept.State == CaptureLanded {
			t.Errorf("the row keeps %+v, want a capture refused", run.Kept)
		}
	})
}

// A CAPTURE ASKED AGAIN SAYS WHAT IT HOLDS BY THE ROW THAT SHOWS IT UNANSWERED, which was read after its
// pack. It asks for no other read: an end settles the capture where the row can't be read back too, or it
// would name a session lost that the log holds.
//
// Mutation: leave the row's word off the record that is sent again.
func TestACaptureAskedAgainSaysWhatItHoldsOfEmail(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, writes, _ := keepingRig(t)
		rig.launchKept(t, "t1")
		one := executorkeep.EmailOf("email:" + uuid.NewString())
		if _, err := rig.pending.HoldEmails(t.Context(), "t1", one); err != nil {
			t.Fatal(err)
		}
		session := rig.runner.Session
		writes.answer(errors.New("estate: the write was sent to a data node that did not answer"))
		rig.runner.Finish(Result{Success: true, SessionID: "s-1", Captured: &session.Archive})
		collectHeld(t, rig, "t1")
		sent := len(writes.captured())
		writes.answer(nil)
		if owed, err := rig.coordinator.OweEnd(t.Context(), "t1", executorkeep.Ending{
			Outcome: executorkeep.OutcomeCompleted}, EndFacts{}); err != nil || !owed {
			t.Fatalf("OweEnd = %v, %v", owed, err)
		}
		owing := rig.get("t1")
		rig.coordinator.pending = &refusingStore{inner: rig.pending, refuse: []string{"Get"}}
		if _, err := rig.coordinator.publishEnd(t.Context(), owing); err != nil {
			t.Fatalf("publishEnd: %v", err)
		}
		again := writes.captured()[sent:]
		if len(again) != 1 || again[0].err != nil || again[0].Emails != one {
			t.Errorf("the log was asked again for %+v, want one capture that landed and holds %q", again, one)
		}
	})
}

// A TURN BEGINS WITH WHAT ITS LAUNCH SAYS that it holds: the emails in the session it goes on with, and
// in what its brief tells of earlier turns.
//
// Mutation: leave them off the row that a launch opens, or off the turn's begin.
func TestATurnBeginsWithTheEmailsItsLaunchNames(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _ := conversingRig(t)
		req := continuingBase("t2", frozenReadOf(logbook, logbook.endedTurn(t, "b1", "s-base", "the base's transcript")))
		req.Turn.Emails = executorkeep.EmailOfMany
		if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); err != nil {
			t.Fatalf("the turn's first launch: %v", err)
		}
		if got := rig.get("t2").Emails; got != executorkeep.EmailOfMany {
			t.Errorf("the row says that the run holds %q, want what its launch names", got)
		}
		if begins := logbook.begun(); len(begins) != 1 || begins[0].Emails != executorkeep.EmailOfMany {
			t.Errorf("the log was handed the begins %+v, want one that holds what its launch names", begins)
		}
	})
}
