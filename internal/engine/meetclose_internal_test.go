package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// AN IDLE MEET IS CLOSED BY THE ENGINE'S WORD, UNLESS A SEAT IN IT WORKS ON: a
// meet nobody spoke in since the cutoff closes, idle, with the engine's closing
// word numbered in the same write; one whose joined run holds its slot and
// waits on nothing is left for its word, unless that one is done with the meet's
// outcome and has none left to say, or waits for a person; one spoken in since is
// left; and a second sweep closes nothing more.
//
// Mutation: close a meet a seat works on, or one spoken in after the cutoff, or close
// without the word, or wait for the word of one that is done or waits for a person, and
// this goes red.
func TestAnIdleMeetIsClosedByTheEnginesWordUnlessASeatWorksOn(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	sweep := meetSweep{e: r.e}
	if idleSaid(time.Hour) != "an hour" || idleSaid(2*time.Hour) != "2 hours" {
		t.Fatalf("an idle meet's hours are said %q and %q", idleSaid(time.Hour), idleSaid(2*time.Hour))
	}
	quiet := r.openMeet(t, "lead-gone", map[string]string{"swe": "swe-gone", "qa": "qa-gone"})
	working := r.quietMeet(t, "swe-work")
	done := r.openMeet(t, "lead-gone", map[string]string{"swe": "swe-work", "qa": "qa-gone"})
	asks := r.openMeet(t, "lead-gone", map[string]string{"swe": "swe-asks", "qa": "qa-gone"})
	r.launchSwe(t, "swe-asks", "chatlet:c5", asks.ID)
	r.waitsForPerson(t, "swe-asks")
	if _, err := r.e.meets.Update(t.Context(), done.ID, func(m meet.Meet) (meet.Meet, error) {
		m, _, err := m.SendSaid("lead", nil, false, types.MeetKindOutcome, m.LastAt)
		if err == nil {
			m, _, err = m.DoneSaid("swe", m.LastAt)
		}
		return m, err
	}); err != nil {
		t.Fatalf("lead's outcome, swe done with it: %v", err)
	}
	if n, err := sweep.Sweep(t.Context(), time.Now().Add(-time.Hour)); err != nil || n != 0 {
		t.Fatalf("a sweep with every meet spoken in since its cutoff closed %d (%v), want none", n, err)
	}
	if n, err := sweep.Sweep(t.Context(), time.Now().Add(time.Minute)); err != nil || n != 3 {
		t.Fatalf("the sweep closed %d meets (%v), want the quiet one, the one swe is done with and the one it "+
			"waits for a person in", n, err)
	}
	got := r.meetOf(t, quiet.ID)
	if got.Open() || got.CloseReason != meet.CloseIdle || got.ClosedBy != "" || got.Seq != quiet.Seq+1 {
		t.Errorf("the quiet meet is open %v, closed %q by %q at seq %d; want closed idle by the engine "+
			"after its word", got.Open(), got.CloseReason, got.ClosedBy, got.Seq)
	}
	if !r.meetOf(t, working.ID).Open() || r.meetOf(t, done.ID).Open() || r.meetOf(t, asks.ID).Open() {
		t.Errorf("the meet swe works in is open %v, the one it is done with %v and the one it waits for a person "+
			"in %v; want the first alone open", r.meetOf(t, working.ID).Open(), r.meetOf(t, done.ID).Open(),
			r.meetOf(t, asks.ID).Open())
	}
	if n, err := sweep.Sweep(t.Context(), time.Now().Add(time.Minute)); err != nil || n != 0 {
		t.Errorf("a second sweep closed %d (%v), want nothing more", n, err)
	}
}

// losingQueue is a queue that refuses the one wake lost names.
type losingQueue struct {
	queue.EventQueue
	lost string
}

func (q losingQueue) Publish(ctx context.Context, topic string, ev *events.Event) error {
	if ev.ID.String() == q.lost {
		return errors.New("the broker refused it")
	}
	return q.EventQueue.Publish(ctx, topic, ev)
}

// A CLOSE IS SAID WHATEVER BECAME OF THE MESSAGE BEFORE IT: one that spends the
// meet's budget closes it though its own delivery failed, and a run parked there is
// carried on by the closing word alone.
//
// Mutation: answer the message's failure before the closing word is said, and this
// goes red.
func TestACloseIsSaidWhateverBecameOfTheMessageBeforeIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := memory.New()
	if err := q.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(ctx)) })
	now := time.Now().UTC()
	m, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "cto", TurnID: "cto-turn"},
		Summary: "the release"}, []meet.Participant{{Seat: "swe", State: meet.StateCalled}}, now)
	if err == nil {
		m, _, err = m.Join("swe", meet.HowRun, "job-swe", "swe-turn", now)
	}
	for err == nil && m.Used < m.Budget-1 {
		m, _, err = m.Send("cto", nil, false, "", now)
	}
	if err != nil {
		t.Fatalf("the meet: %v", err)
	}
	meets := meet.NewStore(coordmem.NewFleet())
	if err := meets.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}
	last := m.Seq + 1
	e := &Engine{id: "n1", meets: meets, runSteers: &runSteers{now: time.Now},
		backends: &Backends{Queue: losingQueue{EventQueue: q, lost: meetWakeID(m, last, "swe")}}}
	e.epoch.current.Store(&Company{Org: audienceChart(t)})

	sent, err := e.sendMeet(ctx, meetWriter{Seat: "cto", TurnID: "cto-turn"}, m,
		m.Message(0, "cto", "cto-turn", nil, "one more thing", false, ""))
	if err == nil || sent.Seq != last || sent.Meet.Open() {
		t.Fatalf("the last message came to %+v, %v; want message %d undelivered and the meet closed", sent, err, last)
	}
	word := meetWakeID(m, last+1, "swe")
	if !slices.ContainsFunc(q.History(), func(ev *events.Event) bool { return ev.ID.String() == word }) {
		t.Error("the meet closed behind a message swe was not handed, and swe was not told it closed")
	}
}

// THE LEAVE THAT LEAVES FEWER THAN TWO SEATS CLOSES THE MEET: the engine tells
// the rest of each leave, and the leave that leaves one seat closes the meet,
// everyone_left, its word the closing word, in the same write. That word names the
// seat whose leave it was, off the record, where qa, named before it, left first.
//
// Mutation: close on a leave that leaves two, leave the last seat in an open
// meet, or name whoever left first, and this goes red.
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
	got := r.meetOf(t, m.ID)
	if got.Open() || got.CloseReason != meet.CloseEveryoneLeft || got.Seq != m.Seq+2 {
		t.Errorf("after swe left the meet is open %v, closed %q at seq %d; want closed everyone_left by "+
			"its closing word", got.Open(), got.CloseReason, got.Seq)
	}
	if word, left := closingWord(got, "lead").Text, meetLeftWord("swe", meet.ReasonEnded); !strings.HasPrefix(word, left) {
		t.Errorf("the closing word is %q, want it to say who closed it by leaving: %q", word, left)
	}
}

// A RUN'S ENDING LEAVES ITS SEAT'S PLACE IN EACH MEET IT IS IN, saying how it
// ended: stopped by a person, lost, or ended. One that did not end, and could not go on
// in the meet, leaves it busy on the work. A run the record no longer names
// as its seat's leaves nothing: the seat is in the meet through another run.
//
// Mutation: read the reason off anything but the row, say that one still waiting ended,
// or leave a place another run of the seat holds, and this goes red.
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
		{"waiting still", sandbox.PendingRun{Status: sandbox.StatusAwaiting}, meet.ReasonBusyOnWork},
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
