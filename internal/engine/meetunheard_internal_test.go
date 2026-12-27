package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/tracing"
)

// swelessQueue answers an error to each member's message for swe while refusing, after
// taking it where lands, and keeps each one's id that it took.
type swelessQueue struct {
	*jetstream.Queue
	mu              sync.Mutex
	refusing, lands bool
	took            []string
	joins           int
}

func (q *swelessQueue) Publish(ctx context.Context, topic string, ev *events.Event) error {
	msg, wake := meetWake(ev)
	mine := wake && msg.From != "" && msg.For == "swe"
	q.mu.Lock()
	refused, lands := mine && q.refusing, q.lands
	if mine && (!refused || lands) {
		q.took = append(q.took, ev.ID.String())
	}
	if ev.Type == (types.MeetJoined{}).EventType() {
		q.joins++
	}
	q.mu.Unlock()
	if refused && !lands {
		return errors.New("the broker refused it")
	}
	if err := q.Queue.Publish(ctx, topic, ev); err != nil {
		return err
	}
	if refused {
		return errors.New("the broker's answer was lost")
	}
	return nil
}

func (q *swelessQueue) refuse(refusing bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.refusing = refusing
}

// seen is the ids of the messages for swe the broker took, each once, and how often a
// participant was recorded joined.
func (q *swelessQueue) seen() ([]string, int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	took := slices.Clone(q.took)
	slices.Sort(took)
	return slices.Compact(took), q.joins
}

// newSwelessRig is a [newMeetRig] whose broker answers an error to each message for swe.
func newSwelessRig(t *testing.T, lands bool) (*meetRig, *swelessQueue) {
	t.Helper()
	d, q := newDrainRig(t), &swelessQueue{refusing: true, lands: lands}
	d.broker = func(under *jetstream.Queue) queue.EventQueue {
		q.Queue = under
		return q
	}
	r := meetRigOn(t, d, meetCompanyDoc, func(*Engine) int { return 0 })
	waitHeld(t, r.e, "swe")
	r.launchSwe(t, "swe-work", "chatlet:c1")
	return r, q
}

// startOnWork is a meet of lead's with swe called on the work of its run swe-work, and
// the delivery of its start, given how many more the broker would make of it. The start's
// claim is gone, so the seat is decided again and joins in swe-work.
func (r *meetRig) startOnWork(t *testing.T) (meet.Meet, func(left int) queue.Result) {
	t.Helper()
	m, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "lead", TurnID: "lead-turn"},
		Summary: "the release plan", Conversation: "chatlet:c1"},
		[]meet.Participant{{Seat: "swe", State: meet.StateCalled}}, time.Now())
	if err == nil {
		m, _, err = m.Send("lead", []string{"swe"}, true, "", time.Now()) // As a call numbers its first message.
	}
	if err == nil {
		err = r.e.meets.Create(t.Context(), m)
	}
	if err != nil {
		t.Fatalf("the meet: %v", err)
	}
	start := m.Start(uuid.New(), "swe", m.Message(m.Seq, "lead", "lead-turn", []string{"swe"},
		"Can we ship on Friday?", true, ""))
	ev := events.New(start, tracing.TraceOf(t.Context()))
	return m, func(left int) queue.Result {
		ctx := queue.WithHeadroom(t.Context(), []queue.Headroom{{ID: ev.ID, Left: left}})
		return r.e.takeMeetStart(ctx, r.rt, "swe", ev, start)
	}
}

// A START WHOSE FIRST MESSAGE THE BROKER DID NOT TAKE IS GIVEN BACK, AND NOTHING IS DONE
// TWICE: swe joins in its run on the work, once, the next delivery hands that run the
// message, once, whether the first publish was refused or landed with its answer lost, and
// a copy after it changes nothing. No turn is started, and nobody is told it was lost.
//
// Mutation: settle the start whatever the publish answered, or a copy of a start whose
// seat joined in its run, and this goes red.
func TestAStartGivenBackHandsItsMessageToTheRunOnce(t *testing.T) {
	t.Parallel()
	for name, lands := range map[string]bool{"refused": false, "its answer lost": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, q := newSwelessRig(t, lands)
			m, deliver := r.startOnWork(t)
			if res := deliver(3); res.Outcome != queue.OutcomeNak {
				t.Fatalf("the start whose message did not go out was answered %+v, want given back", res)
			}
			joined := r.participant(t, m.ID, "swe")
			if joined.State != meet.StateJoined || joined.How != meet.HowRun || joined.TurnID != "swe-work" {
				t.Fatalf("swe is %+v, want joined in swe-work", joined)
			}
			q.refuse(false)
			for range 2 {
				if res := deliver(2); res.Outcome != queue.OutcomeAck {
					t.Fatalf("the start delivered again was answered %+v, want acked", res)
				}
			}
			wake := meetWakeID(m, 1, "swe")
			eventually(t, "the first message to reach swe-work", func() bool {
				return slices.Contains(r.wakesOn(t, "swe-work"), wake)
			})
			if got := r.wakesOn(t, "swe-work"); !slices.Equal(got, []string{wake}) {
				t.Errorf("swe-work holds %v, want the first message once", got)
			}
			if took, joins := q.seen(); !slices.Equal(took, []string{wake}) || joins != 1 {
				t.Errorf("the broker took %v and %d joins, want one message and one join", took, joins)
			}
			again, now := r.participant(t, m.ID, "swe"), r.meetOf(t, m.ID)
			if again.TurnID != joined.TurnID || !again.At.Equal(joined.At) || now.Seq != 1 || now.Used != 1 {
				t.Errorf("the meet is at message %d, %d used, swe %+v, was %+v; want nothing changed", now.Seq, now.Used,
					again, joined)
			}
			runs, err := r.rt.pending.ListActiveForSeat(t.Context(), "swe")
			if err != nil || len(runs) != 1 {
				t.Errorf("swe has %d runs (%v), want swe-work alone", len(runs), err)
			}
		})
	}
}

// COPIES OF A MEET'S MESSAGE HANDED OVER TOGETHER ARE ONE MESSAGE: a start delivered
// twice publishes its message twice under one id, both wait while swe's inbox is held,
// and one drain hands both over. The run on the work takes it once, and no turn starts.
//
// Mutation: hand the dispatch a delivery's copies as two messages, and this goes red.
func TestCopiesOfAMeetsMessageInOneDeliveryReachTheRunOnce(t *testing.T) {
	t.Parallel()
	r, q := newSwelessRig(t, false)
	m, deliver := r.startOnWork(t)
	deliver(3)
	joined := r.participant(t, m.ID, "swe")
	q.refuse(false)
	swe, err := r.e.seatID("swe")
	if err != nil {
		t.Fatal(err)
	}
	inboxTopic, group, at := topics.AgentInbox(swe), topics.AgentInboxGroup(swe), r.e.inboxOf(swe)
	if err := q.PauseTopic(t.Context(), inboxTopic, group, at, "a case's hold"); err != nil {
		t.Fatalf("PauseTopic: %v", err)
	}
	for range 2 {
		if res := deliver(2); res.Outcome != queue.OutcomeAck {
			t.Fatalf("the start delivered again was answered %+v, want acked", res)
		}
	}
	if err := q.ResumeTopic(t.Context(), inboxTopic, group, at, "a case's hold"); err != nil {
		t.Fatalf("ResumeTopic: %v", err)
	}
	wake := meetWakeID(m, 1, "swe")
	eventually(t, "the first message to reach swe-work, or a turn of its own", func() bool {
		return slices.Contains(r.wakesOn(t, "swe-work"), wake) || r.participant(t, m.ID, "swe").TurnID != "swe-work"
	})
	if got := r.wakesOn(t, "swe-work"); !slices.Equal(got, []string{wake}) {
		t.Errorf("swe-work holds %v, want the first message once", got)
	}
	if now := r.participant(t, m.ID, "swe"); now.How != meet.HowRun || now.TurnID != "swe-work" || !now.At.Equal(joined.At) {
		t.Errorf("swe is %+v, was %+v: want it left in swe-work", now, joined)
	}
}

// A START GIVEN BACK GOES BY THE MEET AS IT IS WHEN IT COMES AGAIN: a meet closed or left
// since is said nothing more, and where swe's run ended the message is decided as any
// other for swe is, so a turn of its own takes it, never the ended run.
//
// Mutation: hand the message to the run the start joined whatever the record says, and
// this goes red.
func TestAStartGivenBackGoesByTheMeetAsItIsNow(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		moves func(*testing.T, *meetRig, meet.Meet)
		sent  bool
	}{
		"closed": {moves: func(t *testing.T, r *meetRig, m meet.Meet) { r.closeRecord(t, m.ID, "lead") }},
		"left": {moves: func(t *testing.T, r *meetRig, m meet.Meet) {
			r.e.leaveMeet(t.Context(), m.ID, "swe", meet.ReasonEnded)
		}},
		"its run ended": {sent: true, moves: func(t *testing.T, r *meetRig, _ meet.Meet) { r.ends(t, "swe-work") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, q := newSwelessRig(t, false)
			m, deliver := r.startOnWork(t)
			if res := deliver(3); res.Outcome != queue.OutcomeNak {
				t.Fatalf("the start was answered %+v, want given back", res)
			}
			tc.moves(t, r, m)
			q.refuse(false)
			if res := deliver(2); res.Outcome != queue.OutcomeAck {
				t.Fatalf("the start delivered again was answered %+v, want acked", res)
			}
			took, _ := q.seen()
			if sent := slices.Contains(took, meetWakeID(m, 1, "swe")); sent != tc.sent {
				t.Fatalf("the message was sent again: %v, want %v", sent, tc.sent)
			}
			if !tc.sent {
				if got := r.wakesOn(t, "swe-work"); slices.Contains(got, meetWakeID(m, 1, "swe")) {
					t.Errorf("swe-work was handed the message of a meet it is not in: %v", got)
				}
				return
			}
			eventually(t, "a turn of swe's own to take the message", func() bool {
				return r.participant(t, m.ID, "swe").TurnID != "swe-work"
			})
		})
	}
}

// A START AT ITS LAST DELIVERY TELLS THE WRITER, in the meet, that swe did not get its
// message, rather than be dead-lettered with nobody told; one with a delivery left tells
// nobody and is given back.
//
// Mutation: give the last delivery back too, or tell the writer at the first, and this
// goes red.
func TestAStartsLastDeliveryTellsTheWriterItsMessageWasLost(t *testing.T) {
	t.Parallel()
	r, _ := newSwelessRig(t, false)
	m, deliver := r.startOnWork(t)
	if res := deliver(1); res.Outcome != queue.OutcomeNak || r.meetOf(t, m.ID).Seq != 1 {
		t.Fatalf("with a delivery left the start was answered %+v at message %d, want given back and nothing said",
			res, r.meetOf(t, m.ID).Seq)
	}
	if res := deliver(0); res.Outcome != queue.OutcomeAck {
		t.Errorf("the last delivery was answered %+v, want acked: its writer is told", res)
	}
	eventually(t, "lead told that swe did not get its message", func() bool {
		return slices.ContainsFunc(r.wakesOf(t, "lead-turn"), func(w steer.Wake) bool {
			return strings.Contains(w.Text, "swe may not have got message 1: it could not be handed to its run")
		})
	})
}

// A MEMBER'S OWN WORDS THAT DID NOT GO OUT ARE NAMED TO IT BY ITS CALL, whom they did not
// reach by key: the first message by `call_meet`, whose meet stands, and the reason by
// `leave_meet`, whose seat is out of the meet all the same. Where they went out nobody is
// named.
//
// Mutation: drop who was not reached from either answer, or refuse the leave, and this
// goes red.
func TestACallAndALeaveNameWhoDidNotGetTheirWords(t *testing.T) {
	t.Parallel()
	for name, refused := range map[string]bool{"refused": true, "taken": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, q := newSwelessRig(t, false)
			q.refuse(refused)
			var want []string
			if refused {
				want = []string{"swe"}
			}
			desk := newMeetDesk(r.e)
			lead, job := r.deskTurn(t, "lead-turn")
			called, err := desk.Call(t.Context(), lead, job, builtin.MeetCall{Summary: "the release plan",
				Message: "Can we ship on Friday?", Colleagues: []builtin.MeetColleague{{Seat: "swe", Needed: true}}})
			if err != nil || called.Closed || !slices.Equal(called.Unheard, want) {
				t.Fatalf("the call answered %+v (%v), want an open meet and %v not reached", called, err, want)
			}
			gone, err := desk.Leave(t.Context(), lead, job, called.Meet, "the release moved")
			if err != nil || !slices.Equal(gone.Unheard, want) || gone.Closing != nil {
				t.Errorf("the leave answered %+v (%v), want %v not reached", gone, err, want)
			}
			if p := r.participant(t, called.Meet, "lead"); p.State != meet.StateLeft {
				t.Errorf("lead is %s after its leave, want left", p.State)
			}
		})
	}
}

// A JOIN WRITTEN WHOSE ANSWER WAS LOST IS A JOIN: the start's turn runs, since a copy of
// the start finds the seat no longer called and would start nothing.
//
// Mutation: take the store's error for a join that did not land, and this goes red.
func TestAJoinWhoseAnswerWasLostStillStartsItsTurn(t *testing.T) {
	t.Parallel()
	r := newOwedRig(t)
	r.call(t, "qa")
	r.meets.mu.Lock()
	r.meets.unsure = true
	r.meets.mu.Unlock()
	got, joined, err := r.e.joinMeetSeat(t.Context(), r.m.ID, "qa", meet.HowStarted, "", "qa-started")
	if place, _ := got.Participant("qa"); err != nil || !joined || place.TurnID != "qa-started" {
		t.Errorf("the join was answered %+v, %v, %v, want joined in its started turn", got, joined, err)
	}
	if p, _ := r.stored(t).Participant("qa"); p.State != meet.StateJoined || p.TurnID != "qa-started" {
		t.Errorf("qa is %+v, want joined in its started turn", p)
	}
}
