package engine

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tracing"
)

// launchSwe opens swe's run turnID on conversation, in meets, on the rig's store.
func (r *meetRig) launchSwe(t *testing.T, turnID, conversation string, meets ...uuid.UUID) {
	t.Helper()
	run := sandbox.PendingRun{TurnID: turnID, AgentHandle: "swe", Role: "SWE", Harness: "claude-code",
		ConversationKey: conversation, Meets: meets, CreatedAt: time.Now().UTC()}
	if _, err := r.rt.pending.BeginLaunch(t.Context(), run, sandbox.Fence{}); err != nil {
		t.Fatalf("BeginLaunch %s: %v", turnID, err)
	}
}

// row is turnID's row as the store holds it.
func (r *meetRig) row(t *testing.T, turnID string) sandbox.PendingRun {
	t.Helper()
	return storedRun(t, r.rt.pending, turnID)
}

// wakesOn is the ids of the wakes filed on turnID's row.
func (r *meetRig) wakesOn(t *testing.T, turnID string) []string {
	t.Helper()
	var ids []string
	for _, n := range r.row(t, turnID).Steer.Notes {
		if n.IsWake() {
			for _, w := range n.Wake.Wakes {
				ids = append(ids, w.ID)
			}
		}
	}
	return ids
}

// meetWithSwe is lead's meet with swe joined in its run swe-work on lead's
// conversation, as the call joins a run on the caller's work.
func (r *meetRig) meetWithSwe(t *testing.T) meet.Meet {
	t.Helper()
	waitHeld(t, r.e, "swe")
	r.launchSwe(t, "swe-work", "chatlet:c1")
	got := r.call(t, meetInvite{Seat: "swe", Needed: true})
	if got.Meet == nil {
		t.Fatalf("the call opened nothing: %+v", got.Seats)
	}
	if p := r.participant(t, got.Meet.ID, "swe"); p.State != meet.StateJoined || p.TurnID != "swe-work" {
		t.Fatalf("swe is %+v, want joined in swe-work", p)
	}
	return *got.Meet
}

// A MEET'S MESSAGE A CUT WAIT WAS HANDED AND ITS RUN HAS NO ROOM FOR IS SAID TO BE
// NOT DELIVERED, to its writer: its delivery was acknowledged as heard, so no
// turn of its own carries it.
//
// Mutation: log it as lost and tell nobody, and this goes red.
func TestAMessageACutWaitHasNoRoomForIsToldToItsWriter(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithSwe(t)
	row := r.row(t, "swe-work")
	eventually(t, "the call's own message to reach swe-work", func() bool {
		return slices.Contains(r.wakesOn(t, "swe-work"), meetWakeID(m, 1, "swe"))
	})
	for i := 0; ; i++ {
		_, err := r.rt.pending.FileWake(t.Context(), "swe-work", sandbox.WakeFiling{Launch: row.LaunchID,
			Room: sandbox.RoomKept, Wake: sandbox.SealedWake{ID: "full-" + strconv.Itoa(i),
				Sealed: []byte("sealed"), Units: sandbox.MaxWakeItemUnits}})
		if errors.Is(err, sandbox.ErrWakesSpent) {
			break
		}
		if err != nil || i > sandbox.MaxTurnWakes {
			t.Fatalf("filling the run's record: %v after %d", err, i)
		}
	}
	// ALL OF IT READ, or the mail waiting would end the wait before the cut.
	var held []string
	for _, n := range r.row(t, "swe-work").Steer.Notes {
		held = append(held, n.ID)
	}
	taken, err := r.rt.pending.TakeNotes(t.Context(), "swe-work", sandbox.NoteTake{IDs: held, Launch: row.LaunchID,
		Statuses: sandbox.ItemStatuses, Confirms: true,
		Read: sandbox.NoteRead{Phase: "execute", Boundary: "step", Launch: row.LaunchID, Take: "take-1"}})
	if err != nil || len(taken) != len(held) {
		t.Fatalf("TakeNotes = %d of %d, %v", len(taken), len(held), err)
	}
	ctx, cut := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() {
		_, _, err := r.e.holdInMeet(ctx, "swe", "swe", "swe-work", row.LaunchID, m.ID, time.Minute, nil)
		ended <- err
	}()
	r.listening(t, m.ID)
	r.e.meetListens.mu.Lock()
	cut()
	r.e.meetListens.held["swe"][m.ID][0].heard <- meetHeardMsg{
		msg:  m.Message(2, "lead", "lead-turn", nil, "and the canary?", true, false),
		wake: steer.Wake{ID: "mw-2", By: "lead", Meet: m.ID.String(), Text: "and the canary?"}}
	r.e.meetListens.mu.Unlock()
	if err := <-ended; err == nil {
		t.Fatal("the cut wait ended with no error")
	}
	eventually(t, "lead told its message was not delivered", func() bool {
		return slices.ContainsFunc(r.wakesOf(t, "lead-turn"), func(w steer.Wake) bool {
			return strings.Contains(w.Text, "did not get message 2")
		})
	})
}

// dispatch hands ev to swe's dispatch-side meet step under c.
func (r *meetRig) dispatch(t *testing.T, ev *events.Event, c inbox.Conditions) (queue.Result, bool) {
	t.Helper()
	evs := []*events.Event{ev}
	room, result, decided := r.e.dispatchMeet(t.Context(), "swe", evs, c, inbox.Screen(c, evs))
	room.Release()
	return result, decided
}

// THE CALL PUTS EVERY RUN IT JOINS IN THE MEET ON ITS ROW: the caller's and the
// run of a seat on the caller's work, so the seat's holder hands the meet's
// messages to that run and no other, the first message included: it reaches
// the joined run through the seat's inbox as it flows.
//
// Mutation: skip joinMeetRuns in callMeet, and this goes red.
func TestACallsJoinedRunsNameTheMeetOnTheirRows(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithSwe(t)
	for _, turn := range []string{"lead-turn", "swe-work"} {
		if got := r.row(t, turn).Meets; !slices.Equal(got, []uuid.UUID{m.ID}) {
			t.Errorf("%s's row is in %v, want the meet", turn, got)
		}
	}
	eventually(t, "the first message to reach swe-work", func() bool {
		return slices.Contains(r.wakesOn(t, "swe-work"), meetWakeID(m, 1, "swe"))
	})
}

// A MEET'S MESSAGE REACHES THE SEAT'S RUN IN THAT MEET AND NO OTHER, as a note
// naming the meet and the message, and the delivery is settled: it never runs
// a turn of its own once the inbox flows.
//
// Mutation: leave the delivery unsettled once the note is filed, and this
// goes red. (Which run takes it is the delivery order's table.)
func TestAMeetMessageReachesOnlyTheRunInThatMeet(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithSwe(t)
	r.launchSwe(t, "swe-other", "chatlet:c9")
	ev := events.New(meetFor("swe", m.Message(2, "lead", "lead-turn", nil, "and the canary?", true, false)),
		tracing.TraceOf(t.Context()))
	res, decided := r.dispatch(t, ev, r.e.conditionsFor(nil)("swe"))
	if !decided || res.Outcome != queue.Ack().Outcome {
		t.Fatalf("the message was answered %+v (decided %v), want acked here", res, decided)
	}
	if got := r.wakesOn(t, "swe-work"); !slices.Contains(got, ev.ID.String()) {
		t.Errorf("swe-work holds %v, want the meet's message", got)
	}
	if got := r.wakesOn(t, "swe-other"); len(got) != 0 {
		t.Errorf("swe-other, on other work, was handed %v", got)
	}
	if !r.e.meetSettled(t.Context(), "swe", ev) {
		t.Error("the delivery is not settled, so it would run a turn when the inbox flows")
	}
}

// THE MEET'S CLOSING WORD TAKES THE MEET OFF THE RUN IN THE WRITE THAT TELLS IT:
// the run hears the close, and its row names the meet no longer.
//
// Mutation: file the note without its MeetMove's leave, and this goes red.
func TestAClosingWordTakesTheMeetOffTheRun(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithSwe(t)
	// The closing word is the meet's last: the call's first message is filed
	// before it, as the meet sends them. Handed after it on a record this case
	// leaves open, it would join swe-work again by the meet's work.
	eventually(t, "the call's first message to reach swe-work", func() bool {
		return slices.Contains(r.wakesOn(t, "swe-work"), meetWakeID(m, 1, "swe"))
	})
	ev := events.New(meetFor("swe", m.Message(2, "", "", nil, "The meet closed.", false, true)),
		tracing.TraceOf(t.Context()))
	if _, decided := r.dispatch(t, ev, r.e.conditionsFor(nil)("swe")); !decided {
		t.Fatal("the closing word was left to the dispatch")
	}
	run := r.row(t, "swe-work")
	if !slices.Contains(r.wakesOn(t, "swe-work"), ev.ID.String()) || len(run.Meets) != 0 {
		t.Errorf("after the closing word swe-work holds %v and is in %v, want the word and no meet",
			r.wakesOn(t, "swe-work"), run.Meets)
	}
}

// A PAUSED SEAT IS NEVER HANDED A MEET'S MESSAGE: it leaves the meet, paused,
// the rest are told in the meet, and the delivery is settled rather than
// parked on the held inbox.
//
// Mutation: drop rule 1 (meetHeld's paused case), and this goes red.
func TestAMeetMessageToAPausedSeatIsNeverDelivered(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithSwe(t)
	ev := events.New(meetFor("swe", m.Message(2, "lead", "lead-turn", nil, "still there?", true, false)),
		tracing.TraceOf(t.Context()))
	c := r.e.conditionsFor(nil)("swe")
	c.Paused = true
	res, decided := r.dispatch(t, ev, c)
	if !decided || res.Outcome != queue.Ack().Outcome {
		t.Fatalf("answered %+v (decided %v), want acked: nothing parks", res, decided)
	}
	if got := r.wakesOn(t, "swe-work"); slices.Contains(got, ev.ID.String()) {
		t.Errorf("the paused seat's run was handed the message: %v", got)
	}
	if p := r.participant(t, m.ID, "swe"); p.State != meet.StateLeft || p.Reason != meet.ReasonPaused {
		t.Errorf("swe is %+v, want left, paused", p)
	}
	told, err := r.e.meets.Get(t.Context(), m.ID)
	if err != nil || told.Seq != m.Seq+1 || told.Used != m.Used {
		t.Errorf("the meet is at seq %d, used %d (%v), want the engine's word on the leave, uncounted",
			told.Seq, told.Used, err)
	}
}

// A MEET'S MESSAGE NEVER WAITS ON A HELD INBOX: the router decides it on a seat
// held at its cap, and a seat with no run there to take it leaves at capacity.
// The rest of the mail is left to routing.
//
// Mutation: leave meet wakes in the mail routeMeets returns, and this goes red.
func TestAMeetMessageNeverWaitsOnAHeldInbox(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithSwe(t)
	ev := events.New(meetFor("swe", m.Message(2, "lead", "lead-turn", nil, "ping", false, false)),
		tracing.TraceOf(t.Context()))
	mail := events.New(types.TaskAssigned{TaskID: "t-1", Agent: "swe"}, tracing.TraceOf(t.Context()))
	rest := r.e.routeMeets(t.Context(), "swe", nil, []*events.Event{ev, mail})
	if len(rest) != 1 || rest[0] != mail {
		t.Errorf("routing was left %v, want the other mail alone", rest)
	}
	if p := r.participant(t, m.ID, "swe"); p.State != meet.StateLeft || p.Reason != meet.ReasonAtCapacity {
		t.Errorf("swe is %+v, want left at capacity", p)
	}
}

// THE BUDGET CLOSES THE MEET BEHIND ITS LAST MESSAGE, in the write that numbers
// it: that message is sent, then the engine's closing word, uncounted, and the
// meet is closed for its budget. The word's number follows the message's, never
// the budget: one that swe's run had no room for is told to its writer meanwhile,
// under a number of its own.
//
// Mutation: close before numbering the last message, and this goes red.
func TestAMeetsLastMessageClosesItBehindIt(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithSwe(t)
	msg := types.MeetMessage{From: "lead", FromTurn: "lead-turn", Text: "one more thing"}
	var sent meetSent
	for range m.Budget - m.Used {
		var err error
		if sent, err = r.e.sendMeet(t.Context(), meetWriter{Seat: "lead", TurnID: "lead-turn"}, m, msg); err != nil {
			t.Fatalf("sendMeet: %v", err)
		}
	}
	if !sent.Closed || !slices.Equal(sent.To, []string{"swe"}) {
		t.Errorf("the last send was %+v, want a message to swe, the meet closed behind it", sent)
	}
	got, err := r.e.meets.Get(t.Context(), m.ID)
	if err != nil || got.Open() || got.CloseReason != meet.CloseBudget || got.Seq != sent.Seq+1 ||
		got.Used != m.Budget {
		t.Errorf("the meet is open %v, closed for %q at seq %d, used %d (%v), want closed for its budget "+
			"by the engine's word behind message %d", got.Open(), got.CloseReason, got.Seq, got.Used, err, sent.Seq)
	}
}

// A RUN IN AS MANY MEETS AS IT MAY BE IS NOT JOINED TO ANOTHER: the seat leaves
// the new meet busy on its work, and its run's row is left whole.
//
// Mutation: ignore JoinMeet's refusal in joinMeetRuns, and this goes red.
func TestARunInAsManyMeetsAsItMayBeLeavesTheSeatBusy(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	var full []uuid.UUID
	for range sandbox.MaxRunMeets {
		full = append(full, uuid.New())
	}
	r.launchSwe(t, "swe-work", "chatlet:c1", full...)
	got := r.call(t, meetInvite{Seat: "swe"})
	if got.Meet == nil {
		t.Fatalf("the call opened nothing: %+v", got.Seats)
	}
	if p := r.participant(t, got.Meet.ID, "swe"); p.State != meet.StateLeft || p.Reason != meet.ReasonBusyOnWork {
		t.Errorf("swe is %+v, want left busy on its work", p)
	}
	if row := r.row(t, "swe-work"); !slices.Equal(row.Meets, full) {
		t.Errorf("swe-work is in %v, want its own meets alone", row.Meets)
	}
}

// A HOLD TAKES THE SEAT OUT OF ITS OPEN MEETS: once it lands, the seat is left
// with the hold's reason, so a message that slipped onto the held inbox is
// stale at the lift rather than run days later.
//
// Mutation: drop meetHoldLanded's call from takeInboxHold, or the worker's
// leave, and this goes red.
func TestAHoldTakesTheSeatOutOfItsMeets(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithSwe(t)
	seat, err := r.e.seatID("swe")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.e.takeInboxHold(t.Context(), seat, r.e.inboxOf(seat), pauseReasonBudget); err != nil {
		t.Fatalf("hold swe's inbox on its budget: %v", err)
	}
	eventually(t, "swe to leave the meet out of budget", func() bool {
		p := r.participant(t, m.ID, "swe")
		return p.State == meet.StateLeft && p.Reason == meet.ReasonOutOfBudget
	})
}

// A TURN A MESSAGE STARTS IS THE SEAT'S IN THE MEET: rule 5's turn is handed
// to the dispatch where the seat is joined, has no run there and has room,
// and its turn is then recorded as the seat's, a seat that left staying out.
//
// Mutation: decide rule 5's turn as a leave (at capacity), or rejoin a seat
// that left, and this goes red.
func TestATurnAMeetMessageStartsIsTheSeatsInTheMeet(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithSwe(t)
	ending, decided, err := r.rt.pending.DecideEnding(t.Context(), "swe-work", sandbox.Decision{
		License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}})
	if err != nil || !decided || ending.Ending == nil {
		t.Fatalf("decide swe-work's ending: %v, %v", decided, err)
	}
	if _, finished, err := r.rt.pending.Finish(t.Context(), "swe-work", ending.Ending.ID); err != nil || !finished {
		t.Fatalf("finish swe-work: %v, %v", finished, err)
	}
	ev := events.New(meetFor("swe", m.Message(2, "lead", "lead-turn", nil, "one more", true, false)),
		tracing.TraceOf(t.Context()))
	if res, decided := r.dispatch(t, ev, r.e.conditionsFor(nil)("swe")); decided {
		t.Fatalf("a joined seat with room and no run in the meet was answered %+v, want a turn; swe is %+v",
			res, r.participant(t, m.ID, "swe"))
	}
	r.e.joinMeetTurn(t.Context(), "swe", "swe-next", []*events.Event{ev})
	if p := r.participant(t, m.ID, "swe"); p.How != meet.HowStarted || p.TurnID != "swe-next" {
		t.Errorf("swe is %+v, want in its new turn", p)
	}
	r.e.leaveMeet(t.Context(), m.ID, "swe", meet.ReasonLeft)
	r.e.joinMeetTurn(t.Context(), "swe", "swe-later", []*events.Event{ev})
	if p := r.participant(t, m.ID, "swe"); p.State != meet.StateLeft {
		t.Errorf("a seat that left is %+v after a turn of it, want still left", p)
	}
}

// A RELAUNCH NEVER HOLDS A MEET'S NOTE PAST ONE READ: a note decided for the
// run's old job, refused there, is filed into the job the same run now runs,
// at once, so neither the run nor the seat's queue behind it waits on a read
// again.
//
// Mutation: leave a note refused for a moved job undecided, and this goes
// red.
func TestARelaunchedRunTakesAMeetsNoteInItsNewJob(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithSwe(t)
	first := uuid.NewSHA1(meetWakeNamespace, []byte(m.ID.String()+"/1/swe")).String()
	eventually(t, "the first message to reach swe-work", func() bool {
		return slices.Contains(r.wakesOn(t, "swe-work"), first)
	})
	stale := r.row(t, "swe-work")
	r.launchSwe(t, "swe-work", "chatlet:c1")
	if r.row(t, "swe-work").LaunchID == stale.LaunchID {
		t.Fatal("the relaunch kept swe-work's job")
	}
	cur, err := r.e.meets.Get(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	msg := cur.Message(cur.Seq+1, "lead", "lead-turn", []string{"swe"}, "is the canary green?", false, false)
	ev := events.New(msg, events.TraceContext{})
	got := r.e.noteMeet(t.Context(), meetSeat{handle: "swe", key: "swe"}, ev, &msg, cur,
		meetVerdict{act: meetNote, run: stale})
	if filed := slices.Contains(r.wakesOn(t, "swe-work"), ev.ID.String()); got != meetNote || !filed {
		t.Errorf("a note decided for swe-work's old job came to %v, filed: %v; want it in the new job", got,
			filed)
	}
}
