package sandbox

import (
	"testing"

	"github.com/google/uuid"
)

// parkInAMeet has the rig's run t1 ask to wait in meet and its job parked,
// as the engine's wait does and its collection follows.
func parkInAMeet(t *testing.T, rig *coordRig, meet uuid.UUID) {
	t.Helper()
	rig.launch("t1")
	rig.ask("t1", Ask{Question: MeetWaitQuestion, Meet: &MeetWait{Meet: meet}})
	rig.runner.Finish(Result{})
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if got := rig.get("t1"); got.Status != StatusAwaiting || got.MeetWait == nil || !got.EngineAnswers() {
		t.Fatalf("status = %q, wait %+v; want the run parked in the meet, put to nobody", got.Status,
			got.MeetWait)
	}
}

// A WAIT IN A MEET IS PUT TO NOBODY AND ASKS NOTHING ELSE: it names its meet,
// takes the engine's question, offers no choice and names no audience, sits
// beside no other ask, and is never written already carried on, which only a
// delivery decides.
//
// Mutation: drop a check from Ask's meet case or MeetWait.validate, and a case
// here is taken.
func TestAWaitInAMeetIsPutToNobodyAndAsksNothingElse(t *testing.T) {
	t.Parallel()
	meet := &MeetWait{Meet: uuid.New()}
	if err := (Ask{Question: MeetWaitQuestion, Meet: meet}).Validate(); err != nil {
		t.Fatalf("a wait in a meet is refused: %v", err)
	}
	for name, ask := range map[string]Ask{
		"no meet": {Question: MeetWaitQuestion, Meet: &MeetWait{}},
		"heard already": {Question: MeetWaitQuestion, Meet: &MeetWait{Meet: uuid.New(),
			Heard: &SealedWake{ID: "m-1"}}},
		"mail already":       {Question: MeetWaitQuestion, Meet: &MeetWait{Meet: uuid.New(), Mail: true}},
		"its own question":   {Question: "Which branch?", Meet: meet},
		"an audience":        {Question: MeetWaitQuestion, Meet: meet, To: AskToRequester},
		"a wait on a run":    {Question: MeetWaitQuestion, Meet: meet, Wait: &RunWait{Turn: "t2", Seat: "swe"}},
		"a call park":        {Call: &CallWait{Tool: "delegate", Seq: 1}, Meet: meet},
		"a call held for ok": {Question: MeetWaitQuestion, Meet: meet, Held: &HeldCall{}},
	} {
		if err := ask.Validate(); err == nil {
			t.Errorf("%s: the ask is taken", name)
		}
	}
}

// AN OLDER PEER NEVER READS A WAIT IN A MEET AS A WAIT ON NO RUN. The wait is a
// key of its own, never WaitsFor, so a holder on the build before it, in a
// rolling upgrade, does not answer it as a wait on the run "" gone: it parks it
// as the question its row names, put to the seat's people, whose answer is a
// person's, until a holder on this build carries it on.
//
// Mutation: write the wait into WaitsFor, and the older peer's watch answers
// it as a run gone, put to nobody.
func TestAnOlderPeerNeverReadsAWaitInAMeetAsAWaitOnNoRun(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	parkInAMeet(t, rig, uuid.New())
	row := rig.get("t1")
	for _, status := range olderAwaiting {
		row.Status = status
		older := olderReads(t, row)
		if older.waitsNow() {
			t.Errorf("%s: the older peer's watch reads the wait in a meet as a wait on run %q", status,
				older.WaitsFor.Turn)
		}
		if !older.parks() || older.putTo() != "people" {
			t.Errorf("%s: the older peer parks it %v, put to %s; want parked, put to people", status,
				older.parks(), older.putTo())
		}
	}
}

// A WAIT IN A MEET IS CARRIED ON BY WHAT ITS DELIVERY WROTE, ONCE, NEVER AS AN
// ANSWER. Woken before anything came, the holder leaves it waiting; once a
// message is heard, the run is resumed once, told the meet and the message
// still sealed for the engine to open, with no person's answer, and the message's
// delivery is recorded worked, so a copy still being tried again says it no second
// time; mail alone carries it on told as mail, and spends nothing.
//
// Mutation: carry the wait on before it is over, drop the message from the
// resume, or leave its delivery unspent, and this goes red.
func TestAWaitInAMeetIsCarriedOnByWhatItsDeliveryWrote(t *testing.T) {
	t.Parallel()
	for name, wake := range map[string]*SealedWake{"a message": {ID: uuid.NewString(), Sealed: []byte("sealed")},
		"mail": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			meet := uuid.New()
			parkInAMeet(t, rig, meet)
			if err := rig.coordinator.OnEvent(t.Context(), wakeOf(t, rig)); err != nil {
				t.Fatalf("OnEvent before anything came: %v", err)
			}
			if calls := rig.resumer.calls(); len(calls) != 0 {
				t.Fatalf("the run was resumed %+v before anything came in its meet", calls)
			}
			parked := rig.get("t1") // the resumed turn ends the run
			got, err := rig.pending.HearInMeet(t.Context(), "t1", Hearing{Launch: parked.LaunchID, Meet: meet,
				Wake: wake})
			if err != nil || got != HeardNow {
				t.Fatalf("HearInMeet = %q, %v", got, err)
			}
			// THE SAME CARRYING ON DELIVERED TWICE, as a watch's backstop does
			// before the claim lands.
			first, again := wakeOf(t, rig), wakeOf(t, rig)
			if err := rig.coordinator.OnEvent(t.Context(), first); err != nil {
				t.Fatalf("OnEvent: %v", err)
			}
			if err := rig.coordinator.OnEvent(t.Context(), again); err != nil {
				t.Fatalf("OnEvent, the same wake again: %v", err)
			}
			calls := rig.resumer.calls()
			if len(calls) != 1 {
				t.Fatalf("resumed %d times, want once", len(calls))
			}
			asked := askedOf(calls[0])
			if asked.Answer != "" || asked.By != "" || asked.Meet == nil || asked.Meet.Meet != meet ||
				asked.Meet.Mail != (wake == nil) || (wake != nil && (asked.Meet.Heard == nil ||
				asked.Meet.Heard.ID != wake.ID)) {
				t.Fatalf("resumed with %+v (meet %+v); want what was heard in meet %s, no answer", asked,
					asked.Meet, meet)
			}
			spent := rig.spentDeliveries()
			if wake == nil && len(spent) != 0 || wake != nil && (len(spent) != 1 || spent[0].id != wake.ID ||
				spent[0].handle != parked.AgentHandle) {
				t.Fatalf("recorded worked: %+v; want the message heard, once, and nothing for mail", spent)
			}
		})
	}
}
