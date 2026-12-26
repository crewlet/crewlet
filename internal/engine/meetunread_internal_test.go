package engine

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// unreadRig is swe's run-1 and ops's ops-turn at work in the meet ops called, swe
// handed everything filed for it so far.
type unreadRig struct {
	*routerRig
	m meet.Meet
}

func newUnreadRig(t *testing.T) *unreadRig {
	t.Helper()
	r, m, _ := fullMeetRig(t, false)
	if _, err := r.store.BeginLaunch(t.Context(), sandbox.PendingRun{TurnID: "ops-turn", AgentHandle: "ops",
		Role: "Ops", Harness: "claude-code", ConversationKey: "chat:C1", Meets: []uuid.UUID{m.ID},
		CreatedAt: time.Now().UTC()}, sandbox.Fence{}); err != nil {
		t.Fatalf("BeginLaunch ops-turn: %v", err)
	}
	u := &unreadRig{routerRig: r, m: m}
	u.reads(t)
	return u
}

// reads has run-1's job handed all that waits on its row.
func (r *unreadRig) reads(t *testing.T) {
	t.Helper()
	readAll(t, r.routerRig, mustRow(t, r.store, "run-1"))
}

// changes applies change to the meet's record and answers it.
func (r *unreadRig) changes(t *testing.T, change func(meet.Meet) (meet.Meet, error)) meet.Meet {
	t.Helper()
	m, err := r.e.meets.Update(t.Context(), r.m.ID, change)
	if err != nil {
		t.Fatalf("changing the meet's record: %v", err)
	}
	return m
}

// arranged puts the meet where a case's call finds it, and is ops's message to swe
// where one is still on its way.
type arranged = func(*testing.T, *unreadRig) *events.Event

// says numbers text on the meet's record from from, and is the wake that hands it to
// swe, delivered nowhere yet.
func (r *unreadRig) says(t *testing.T, from, text string) *events.Event {
	t.Helper()
	m := r.changes(t, func(cur meet.Meet) (meet.Meet, error) {
		next, _, err := cur.Send(from, nil, false, false, time.Now().UTC())
		return next, err
	})
	ev := events.New(meetFor("swe", m.Message(m.Seq, from, from+"-turn", nil, text, false, false)),
		events.TraceContext{})
	ev.ID = meetDeliveryID(m, m.Seq, "swe")
	return ev
}

// opsWaits marks ops waiting on the record: parked, or in a call not returned yet.
func (r *unreadRig) opsWaits(t *testing.T, park bool) {
	t.Helper()
	now := time.Now().UTC()
	until := now.Add(waitBound)
	if park {
		until = time.Time{}
	}
	r.changes(t, func(cur meet.Meet) (meet.Meet, error) { return cur.Wait("ops", "job-ops", until, now, cur.Seq, nil) })
}

// held reports whether a call of swe's is held in the meet.
func (r *unreadRig) held() bool {
	r.e.meetListens.mu.Lock()
	defer r.e.meetListens.mu.Unlock()
	return len(r.e.meetListens.held["swe"][r.m.ID]) > 0
}

// listens waits until the call of swe's that end answers is held in the meet, and
// fails where it answers instead.
func listens[T any](t *testing.T, r *unreadRig, end <-chan T) {
	t.Helper()
	eventually(t, "the call to be held in the meet", func() bool {
		select {
		case got := <-end:
			t.Fatalf("the call answered %+v; want it held", got)
		default:
		}
		return r.held()
	})
}

// unheld is the wait that end answers, and fails where it is held in the meet
// instead, which nothing would end before its bound.
func (r *unreadRig) unheld(t *testing.T, end <-chan waitEnd) (got waitEnd) {
	t.Helper()
	eventually(t, "the wait to be answered", func() bool {
		select {
		case got = <-end:
			return true
		default:
		}
		if r.held() {
			t.Fatal("the wait is held in the meet; want it answered without")
		}
		return false
	})
	return got
}

// waits starts run-1's job waiting in the meet, held or parked, and answers where its
// end comes.
func (r *unreadRig) waits(t *testing.T, park bool) <-chan waitEnd {
	t.Helper()
	end := make(chan waitEnd, 1)
	go func() {
		got, err := r.e.waitInMeet(t.Context(), "run-1", r.job, r.m.ID, park, waitBound)
		end <- waitEnd{got, err}
	}()
	return end
}

// stoodDown holds the rig to a wait that is over and parked nothing.
func (r *unreadRig) stoodDown(t *testing.T) {
	t.Helper()
	m, err := r.e.meets.Get(t.Context(), r.m.ID)
	if err != nil {
		t.Fatalf("meets.Get: %v", err)
	}
	row := mustRow(t, r.store, "run-1")
	if p, _ := m.Participant("swe"); p.Waiting != nil || row.MeetWait != nil || row.Question != "" {
		t.Errorf("swe waits %+v on the record and %+v on its row, asking %q; want none of them", p.Waiting,
			row.MeetWait, row.Question)
	}
}

// A WAIT IS REFUSED AS EVERYONE'S ONLY WHERE NOTHING IS LEFT TO END IT, whatever wait
// is still marked for the others: one they were just said something to is over, one
// carried on speaks next, and what was said to the waiter and has not reached it ends
// its own wait. Refused in any of these, a run is told to say what the others need
// while they are about to answer it.
//
// Mutation: go by the others' marks, count a run parked in this meet as mute, ask
// neither the ledger nor the row what the run was handed, or refuse no wait at all, and
// a case goes red.
func TestAWaitIsRefusedOnlyWhereNothingIsLeftToEndIt(t *testing.T) {
	t.Parallel()
	parksOps := func(t *testing.T, r *unreadRig, in uuid.UUID) {
		t.Helper()
		ops := mustRow(t, r.store, "ops-turn")
		if got, err := r.store.RecordAsk(t.Context(), "ops-turn", ops.LaunchID, sandbox.Ask{
			Question: sandbox.MeetWaitQuestion, Meet: &sandbox.MeetWait{Meet: in}}); err != nil ||
			got != sandbox.AskRecorded {
			t.Fatalf("parking ops: %q, %v", got, err)
		}
	}
	for name, c := range map[string]struct {
		arrange arranged
		ends    meetHold
		refused bool
	}{
		"ops waits, and swe has just spoken": {func(t *testing.T, r *unreadRig) *events.Event {
			r.opsWaits(t, false)
			r.says(t, "swe", "here is the diff")
			return nil
		}, meetHeard, false},
		"ops waits, its message to swe on its way": {func(t *testing.T, r *unreadRig) *events.Event {
			ev := r.says(t, "ops", "and the canary?")
			r.opsWaits(t, true)
			return ev
		}, meetHeard, false},
		"ops waits, its message to swe on swe's row": {func(t *testing.T, r *unreadRig) *events.Event {
			r.decide(t, r.says(t, "ops", "and the canary?"))
			r.opsWaits(t, true)
			return nil
		}, meetOtherMail, false},
		"ops is parked here, being carried on": {func(t *testing.T, r *unreadRig) *events.Event {
			parksOps(t, r, r.m.ID)
			return nil
		}, meetHeard, false},
		"ops is parked in another meet": {func(t *testing.T, r *unreadRig) *events.Event {
			parksOps(t, r, uuid.New())
			return nil
		}, "", true},
		"ops waits, and swe read its message": {func(t *testing.T, r *unreadRig) *events.Event {
			r.decide(t, r.says(t, "ops", "and the canary?"))
			r.reads(t)
			r.opsWaits(t, true)
			return nil
		}, "", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newUnreadRig(t)
			coming := c.arrange(t, r)
			end := r.waits(t, false)
			if c.refused {
				if got := r.unheld(t, end); !errors.Is(got.err, meet.ErrEveryoneWaits) {
					t.Fatalf("the wait answered %+v, %v; want ErrEveryoneWaits", got.got, got.err)
				}
				return
			}
			if c.ends == meetHeard {
				listens(t, r, end)
				if coming == nil {
					coming = r.says(t, "ops", "it looks right")
				}
				r.decide(t, coming)
			}
			if got := <-end; got.err != nil || got.got.Ended != c.ends {
				t.Fatalf("the wait answered %+v, %v; want %s", got.got, got.err, c.ends)
			}
			r.stoodDown(t)
		})
	}
}

// NO RUN IS PARKED OVER A MESSAGE OF THE MEET IT HAS NOT BEEN HANDED: nothing carries
// a parked run on for a message filed before the park, so its colleagues would wait
// for an answer it was told to stop before. It waits in the call instead, which that
// message ends, wherever the message was as the run asked: on its way, on the run's
// row, or filed while the park was being written.
//
// Mutation: park whatever was said, or let the row take a park its mail refuses, and a
// case goes red.
func TestNoRunIsParkedOverAMessageOfTheMeetItHasNotBeenHanded(t *testing.T) {
	t.Parallel()
	t.Run("on its way", func(t *testing.T) {
		t.Parallel()
		r := newUnreadRig(t)
		coming := r.says(t, "ops", "and the canary?")
		end := r.waits(t, true)
		listens(t, r, end)
		r.decide(t, coming)
		if got := <-end; got.err != nil || got.got.Ended != meetHeard || len(got.got.Heard) != 1 ||
			got.got.Heard[0].Text != "and the canary?" {
			t.Fatalf("the park answered %+v, %v; want ops's message heard", got.got, got.err)
		}
		r.stoodDown(t)
	})
	t.Run("on its row", func(t *testing.T) {
		t.Parallel()
		r := newUnreadRig(t)
		r.decide(t, r.says(t, "ops", "and the canary?"))
		if got := <-r.waits(t, true); got.err != nil || got.got.Ended != meetOtherMail {
			t.Fatalf("the park answered %+v, %v; want it ended by the note", got.got, got.err)
		}
		r.stoodDown(t)
	})
	t.Run("filed as it parks", func(t *testing.T) {
		t.Parallel()
		r := newUnreadRig(t)
		placed, parks, err := r.e.placeMeetWait(t.Context(), r.m, "swe", r.job, 0, true, waitBound)
		if err != nil || !parks {
			t.Fatalf("placing the park: parks %v, %v", parks, err)
		}
		r.decide(t, r.says(t, "ops", "and the canary?"))
		got, err := r.e.parkInMeet(t.Context(), mustRow(t, r.store, "run-1"), placed, "swe", waitBound)
		if err != nil || got.Ended != meetOtherMail {
			t.Fatalf("the park answered %+v, %v; want it ended by the note", got, err)
		}
		r.stoodDown(t)
	})
}

// closeEnd is one close_meet call's answer.
type closeEnd struct {
	got builtin.MeetAnswered
	err error
}

// sweCloses has run-1's job close the meet with an outcome, waiting for no answer to it.
func (r *unreadRig) sweCloses(t *testing.T) <-chan closeEnd {
	t.Helper()
	end := make(chan closeEnd, 1)
	go func() {
		got, err := newMeetDesk(r.e).Close(t.Context(), &turnctx.Turn{RunID: "run-1"}, r.job, r.m.ID,
			"ship on Friday", 0)
		end <- closeEnd{got, err}
	}()
	return end
}

// closedBySwe reports whether the record says swe closed the meet with its outcome.
func (r *unreadRig) closedBySwe(t *testing.T) bool {
	t.Helper()
	m, err := r.e.meets.Get(t.Context(), r.m.ID)
	if err != nil {
		t.Fatalf("meets.Get: %v", err)
	}
	return !m.Open() && m.ClosedBy == "swe" && m.CloseReason == meet.CloseOutcome
}

// A CLOSE OVER A MESSAGE ITS CLOSER HAS NOT BEEN HANDED LEAVES THE MEET OPEN AND
// HANDS IT OVER, ONCE: its outcome was written without what a colleague had just
// said, and the closer decides whether that changes it. The close made again closes
// the meet, as the first does for a run handed everything. Its answer says the last
// message the run had been handed, the oldest unread one's before it.
//
// Mutation: close over the message, hold the second close too, or hold a close by a run
// handed everything, and a case goes red.
func TestACloseOverAnUnreadMessageLeavesTheMeetOpenOnce(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		arrange arranged
		ends    builtin.MeetWaitEnd // "" for a close that closes the meet
		heard   []int
		after   int
	}{
		"on its way": {func(t *testing.T, r *unreadRig) *events.Event {
			return r.says(t, "ops", "not on a Friday")
		}, builtin.MeetHeardMessages, []int{1}, 0},
		"on its way, an earlier one read": {func(t *testing.T, r *unreadRig) *events.Event {
			r.decide(t, r.says(t, "ops", "and the canary?"))
			r.reads(t)
			return r.says(t, "ops", "not on a Friday")
		}, builtin.MeetHeardMessages, []int{2}, 1},
		"two on the run's row": {func(t *testing.T, r *unreadRig) *events.Event {
			r.decide(t, r.says(t, "ops", "and the canary?"))
			r.decide(t, r.says(t, "ops", "not on a Friday"))
			return nil
		}, builtin.MeetHeardOtherMail, nil, 0},
		"read": {func(t *testing.T, r *unreadRig) *events.Event {
			r.decide(t, r.says(t, "ops", "Friday is fine"))
			r.reads(t)
			return nil
		}, "", nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newUnreadRig(t)
			coming := c.arrange(t, r)
			end := r.sweCloses(t)
			if coming != nil {
				listens(t, r, end)
				r.decide(t, coming)
			}
			got, closed := <-end, c.ends == ""
			if got.err != nil || r.closedBySwe(t) != closed || (got.got.Unread == nil) != closed {
				t.Fatalf("the close answered %+v (unread %+v), %v, the meet closed %v; want it closed %v", got.got,
					got.got.Unread, got.err, r.closedBySwe(t), closed)
			}
			if closed {
				return
			}
			var heard []int
			for _, msg := range got.got.Unread.Heard.Messages {
				heard = append(heard, msg.Seq)
			}
			if u := got.got.Unread; u.Heard.Ended != c.ends || !slices.Equal(heard, c.heard) || u.After != c.after {
				t.Errorf("the close heard %v (%s) after message %d; want %v (%s) after %d", heard, u.Heard.Ended,
					u.After, c.heard, c.ends, c.after)
			}
			if !slices.Contains(mustRow(t, r.store, "run-1").Meets, r.m.ID) {
				t.Error("a close that left the meet open took it off the closer's row")
			}
			if again := <-r.sweCloses(t); again.err != nil || again.got.Unread != nil || !r.closedBySwe(t) {
				t.Errorf("the close made again answered %+v, %v, the meet closed %v; want it closed", again.got,
					again.err, r.closedBySwe(t))
			}
		})
	}
}

// A CLOSE HELD UP WHILE SOMEBODY ELSE CLOSES THE MEET HEARS THAT CLOSE, as a wait
// does, and its run is out of the meet: there is nothing left to close again.
//
// Mutation: answer the held close with the message alone, and this goes red.
func TestACloseHeldUpHearsThatSomebodyElseClosedTheMeet(t *testing.T) {
	t.Parallel()
	r := newUnreadRig(t)
	r.says(t, "ops", "not on a Friday")
	end := r.sweCloses(t)
	listens(t, r, end)
	closes(t, r.routerRig, r.m)
	got := <-end
	if got.err != nil || got.got.Unread == nil || !slices.ContainsFunc(got.got.Unread.Heard.Messages,
		func(m builtin.MeetMessage) bool { return m.Closing }) {
		t.Fatalf("the held close answered %+v (unread %+v), %v; want it to hear ops's close", got.got,
			got.got.Unread, got.err)
	}
	if row := mustRow(t, r.store, "run-1"); len(row.Meets) != 0 {
		t.Errorf("the run that heard the close is still in %v", row.Meets)
	}
}

// A HELD CLOSE WHOSE WRITE LANDED IS ANSWERED AS HELD THOUGH THE STORE'S ANSWER WAS
// LOST: the message is marked as told, so a call answered as failed would close over
// it when made again.
//
// Mutation: go by the closed record alone where the write's answer was lost, and this
// goes red.
func TestAHeldCloseWhoseAnswerWasLostIsAnsweredAsHeld(t *testing.T) {
	t.Parallel()
	r := newUnreadRig(t)
	r.decide(t, r.says(t, "ops", "not on a Friday"))
	r.e.meets = meet.NewStore(&unsureMeets{Meets: r.e.backends.Fleet, unsure: true})
	if got := <-r.sweCloses(t); got.err != nil || got.got.Unread == nil || r.closedBySwe(t) {
		t.Fatalf("the close answered %+v, %v, the meet closed %v; want it held", got.got, got.err, r.closedBySwe(t))
	}
}
