package engine

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// AN IDLE MEET IS CLOSED BY THE ENGINE'S WORD, UNLESS A SEAT IN IT WORKS ON: a
// meet nobody spoke in since the cutoff closes, idle, with the engine's closing
// word numbered in the same write; one whose joined run holds its slot and
// waits on nothing is left for its word; one spoken in since is left; and a
// second sweep closes nothing more.
//
// Mutation: close a meet a seat works on, or one spoken in after the cutoff,
// or close without the word, and this goes red.
func TestAnIdleMeetIsClosedByTheEnginesWordUnlessASeatWorksOn(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	sweep := meetSweep{e: r.e}
	if meetIdleWord == "" || idleSaid(time.Hour) != "an hour" || idleSaid(2*time.Hour) != "2 hours" {
		t.Fatalf("the idle word says %q", meetIdleWord)
	}
	quiet := r.openMeet(t, "lead-gone", map[string]string{"swe": "swe-gone", "qa": "qa-gone"})
	working := r.quietMeet(t, "swe-work")
	if n, err := sweep.SweepIdle(t.Context(), time.Now().Add(-time.Hour)); err != nil || n != 0 {
		t.Fatalf("a sweep with every meet spoken in since its cutoff closed %d (%v), want none", n, err)
	}
	if n, err := sweep.SweepIdle(t.Context(), time.Now().Add(time.Minute)); err != nil || n != 1 {
		t.Fatalf("the sweep closed %d meets (%v), want the quiet one", n, err)
	}
	got := r.meetOf(t, quiet.ID)
	if got.Open() || got.CloseReason != meet.CloseIdle || got.ClosedBy != "" || got.Seq != quiet.Seq+1 {
		t.Errorf("the quiet meet is open %v, closed %q by %q at seq %d; want closed idle by the engine "+
			"after its word", got.Open(), got.CloseReason, got.ClosedBy, got.Seq)
	}
	if !r.meetOf(t, working.ID).Open() {
		t.Error("the meet swe works in was closed idle")
	}
	if n, err := sweep.SweepIdle(t.Context(), time.Now().Add(time.Minute)); err != nil || n != 0 {
		t.Errorf("a second sweep closed %d (%v), want nothing more", n, err)
	}
}

// THE LEAVE THAT LEAVES FEWER THAN TWO SEATS CLOSES THE MEET: the engine tells
// the rest of each leave, and the leave that leaves one seat closes the meet,
// everyone_left, its word the closing word, in the same write.
//
// Mutation: close on a leave that leaves two, or leave the last seat in an
// open meet, and this goes red.
func TestTheLeaveThatLeavesFewerThanTwoSeatsClosesTheMeet(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.openMeet(t, "lead-turn", map[string]string{"swe": "swe-x", "qa": "qa-x"})
	if !r.e.leaveMeet(t.Context(), m.ID, "qa", meet.ReasonLeft) {
		t.Fatal("qa's leave was not recorded")
	}
	if got := r.meetOf(t, m.ID); !got.Open() || got.Seq != m.Seq+1 {
		t.Fatalf("after qa left the meet is open %v at seq %d, want open with the engine's word", got.Open(),
			got.Seq)
	}
	if !r.e.leaveMeet(t.Context(), m.ID, "swe", meet.ReasonEnded) {
		t.Fatal("swe's leave was not recorded")
	}
	if got := r.meetOf(t, m.ID); got.Open() || got.CloseReason != meet.CloseEveryoneLeft || got.Seq != m.Seq+2 {
		t.Errorf("after swe left the meet is open %v, closed %q at seq %d; want closed everyone_left by "+
			"its closing word", got.Open(), got.CloseReason, got.Seq)
	}
}

// A RUN'S ENDING LEAVES ITS SEAT'S PLACE IN EACH MEET IT IS IN, saying how it
// ended: stopped by a person, lost, or ended. A run the record no longer names
// as its seat's leaves nothing: the seat is in the meet through another run.
//
// Mutation: read the reason off anything but the row, or leave a place another
// run of the seat holds, and this goes red.
func TestARunsEndingLeavesItsPlaceInEachMeetSayingHowItEnded(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	for _, tc := range []struct {
		name string
		run  sandbox.PendingRun
		want meet.Reason
	}{
		{"stopped", sandbox.PendingRun{Stop: &sandbox.RunStop{By: "u-ana"}, Ending: &sandbox.RecordedEnding{}},
			meet.ReasonStopped},
		{"lost", sandbox.PendingRun{Ending: &sandbox.RecordedEnding{Reason: "box_gone"}}, meet.ReasonLost},
		{"ended", sandbox.PendingRun{Ending: &sandbox.RecordedEnding{}}, meet.ReasonEnded},
	} {
		m := r.openMeet(t, "lead-turn", map[string]string{"swe": "swe-" + tc.name, "qa": "qa-x"})
		old := tc.run
		old.TurnID, old.AgentHandle, old.Meets = "swe-before", "swe", []uuid.UUID{m.ID}
		r.e.leaveRunMeets(t.Context(), old)
		if p := r.participant(t, m.ID, "swe"); p.State != meet.StateJoined {
			t.Errorf("%s: a run the record does not name left swe %+v", tc.name, p)
		}
		run := tc.run
		run.TurnID, run.AgentHandle, run.Meets = "swe-"+tc.name, "swe", []uuid.UUID{m.ID}
		r.e.leaveRunMeets(t.Context(), run)
		if p := r.participant(t, m.ID, "swe"); p.State != meet.StateLeft || p.Reason != tc.want {
			t.Errorf("%s: swe is %+v, want left %s", tc.name, p, tc.want)
		}
		if got := r.meetOf(t, m.ID); !got.Open() || got.Seq != m.Seq+1 {
			t.Errorf("%s: the meet is open %v at seq %d, want open with the engine's word to the rest",
				tc.name, got.Open(), got.Seq)
		}
	}
}
