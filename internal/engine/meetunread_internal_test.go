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
	"github.com/crewlet/crewlet/internal/events/types"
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
	readAll(t, r.store, "run-1")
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
	return r.saysAs(t, from, text, "")
}

// saysAs is [unreadRig.says] of a message of kind.
func (r *unreadRig) saysAs(t *testing.T, from, text string, kind types.MeetMessageKind) *events.Event {
	t.Helper()
	m := r.changes(t, func(cur meet.Meet) (meet.Meet, error) {
		next, _, err := cur.Send(from, nil, false, kind, time.Now().UTC())
		return next, err
	})
	ev := events.New(meetFor("swe", m.Message(m.Seq, from, from+"-turn", nil, text, false, kind)),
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

// opsParks parks ops's run in meet in on its row alone, its record not waiting there.
func (r *unreadRig) opsParks(t *testing.T, in uuid.UUID) {
	t.Helper()
	r.opsAsks(t, sandbox.Ask{Question: sandbox.MeetWaitQuestion, Meet: &sandbox.MeetWait{Meet: in}})
}

// opsAsks records what ops's run waits for on its row.
func (r *unreadRig) opsAsks(t *testing.T, ask sandbox.Ask) {
	t.Helper()
	ops := mustRow(t, r.store, "ops-turn")
	if got, err := r.store.RecordAsk(t.Context(), "ops-turn", ops.LaunchID, ask); err != nil ||
		got != sandbox.AskRecorded {
		t.Fatalf("parking ops: %q, %v", got, err)
	}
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
			r.opsParks(t, r.m.ID)
			return nil
		}, meetHeard, false},
		"ops is parked in another meet": {func(t *testing.T, r *unreadRig) *events.Event {
			r.opsParks(t, uuid.New())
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
			got.got.Heard[0].msg.Text != "and the canary?" {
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
		placed, hold, err := r.e.placeMeetWait(t.Context(), r.m, "swe", r.job, 0, true, waitBound)
		if err != nil || hold != 0 {
			t.Fatalf("placing the park: held for %s, %v", hold, err)
		}
		r.decide(t, r.says(t, "ops", "and the canary?"))
		got, err := r.e.parkInMeet(t.Context(), mustRow(t, r.store, "run-1"), placed, "swe", waitBound)
		if err != nil || got.Ended != meetOtherMail {
			t.Fatalf("the park answered %+v, %v; want it ended by the note", got, err)
		}
		r.stoodDown(t)
	})
}

// meetEnd is one call toward a meet's end, and its answer.
type meetEnd struct {
	got builtin.MeetEnding
	err error
}

// sweEnds has run-1's job make call in the meet, and answers where its end comes.
func (r *unreadRig) sweEnds(t *testing.T, call meetEnds) <-chan meetEnd {
	t.Helper()
	end := make(chan meetEnd, 1)
	go func() {
		got, err := call(t.Context(), newMeetDesk(r.e), &turnctx.Turn{RunID: "run-1"}, r.job, r.m.ID)
		end <- meetEnd{got, err}
	}()
	return end
}

// stored is the meet as its record holds it.
func (r *unreadRig) stored(t *testing.T) meet.Meet {
	t.Helper()
	m, err := r.e.meets.Get(t.Context(), r.m.ID)
	if err != nil {
		t.Fatalf("meets.Get: %v", err)
	}
	return m
}

// sweDone reports whether the record says swe is done with an outcome standing in m.
func sweDone(m meet.Meet) bool {
	p, in := m.Participant("swe")
	return in && m.IsDone(p)
}

// NO CALL BRINGS A MEET NEARER ITS END OVER A MESSAGE ITS CALLER HAS NOT BEEN HANDED: an
// outcome, a done or a close decided without what a colleague had just said changes
// nothing, hands that over, and the caller decides again. Made again it goes on, as the
// first does for a run handed everything. The answer says the last message the run had
// been handed, the oldest unread one's before it.
//
// Mutations, each red: put the outcome, take the done or close over the message; hold the
// second call too; hold a call by a run handed everything.
func TestNoCallEndsAMeetOverAMessageItsCallerHasNotBeenHanded(t *testing.T) {
	t.Parallel()
	opsPuts := func(t *testing.T, r *unreadRig) {
		t.Helper()
		r.decide(t, r.saysAs(t, "ops", "ship on Friday", types.MeetKindOutcome))
		r.reads(t)
	}
	for call, does := range map[string]struct {
		ends   meetEnds
		before func(*testing.T, *unreadRig)
		done   func(meet.Meet) bool
	}{
		"an outcome": {ends: putsOutcome, before: func(*testing.T, *unreadRig) {}, done: func(m meet.Meet) bool {
			return m.Open() && m.Outcome != nil && m.Outcome.By == "swe" && sweDone(m)
		}},
		"a done": {ends: saysDone, before: opsPuts, done: func(m meet.Meet) bool {
			return !m.Open() && m.ClosedBy == "" && sweDone(m)
		}},
		"a close": {ends: closesNow, before: opsPuts, done: func(m meet.Meet) bool {
			return !m.Open() && m.CloseReason == meet.CloseOutcome && sweDone(m)
		}},
	} {
		for name, c := range map[string]struct {
			arrange arranged
			ends    builtin.MeetWaitEnd // "" for a call that is not held
			heard   []int               // Past what the call's own case said before.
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
			t.Run(call+", the message "+name, func(t *testing.T) {
				t.Parallel()
				r := newUnreadRig(t)
				does.before(t, r)
				from := r.stored(t).Seq
				coming := c.arrange(t, r)
				end := r.sweEnds(t, does.ends)
				if coming != nil {
					listens(t, r, end)
					r.decide(t, coming)
				}
				got, held := <-end, c.ends != ""
				if got.err != nil || got.got.Held != held || does.done(r.stored(t)) == held {
					t.Fatalf("the call answered %+v, %v, the meet now %+v; want it held %v", got.got, got.err,
						r.stored(t), held)
				}
				if !held {
					return
				}
				var heard []int
				for _, msg := range got.got.Heard.Messages {
					heard = append(heard, msg.Seq-from)
				}
				if got.got.Heard.Ended != c.ends || !slices.Equal(heard, c.heard) || got.got.After-from != c.after {
					t.Errorf("the held call heard %v (%s) after message %d; want %v (%s) after %d", heard,
						got.got.Heard.Ended, got.got.After-from, c.heard, c.ends, c.after)
				}
				if !slices.Contains(mustRow(t, r.store, "run-1").Meets, r.m.ID) {
					t.Error("a held call took the open meet off its caller's row")
				}
				if again := <-r.sweEnds(t, does.ends); again.err != nil || again.got.Held || !does.done(r.stored(t)) {
					t.Errorf("the call made again answered %+v, %v, the meet now %+v; want it done", again.got,
						again.err, r.stored(t))
				}
			})
		}
	}
}

// WHAT IS MISSING IS SAID OVER ANYTHING UNREAD, as any message is: it takes the meet no
// nearer its end, so there is nothing to decide again.
//
// Mutation: hold it as a done is held, and this goes red.
func TestWhatIsMissingIsSaidOverAnythingUnread(t *testing.T) {
	t.Parallel()
	r := newUnreadRig(t)
	r.says(t, "ops", "Friday is fine")
	r.saysAs(t, "ops", "ship on Friday", types.MeetKindOutcome)
	if got := <-r.sweEnds(t, saysMissing); got.err != nil || got.got.Held || got.got.Seq != 3 {
		t.Errorf("what is missing answered %+v, %v; want it said as message 3", got.got, got.err)
	}
}

// A CALL HELD UP WHILE SOMEBODY ELSE CLOSES THE MEET HEARS THAT CLOSE, as a wait
// does, and its run is out of the meet: there is nothing left to decide again.
//
// Mutation: answer the held call with the message alone, and this goes red.
func TestAHeldCallHearsThatSomebodyElseClosedTheMeet(t *testing.T) {
	t.Parallel()
	r := newUnreadRig(t)
	r.says(t, "ops", "not on a Friday")
	end := r.sweEnds(t, putsOutcome)
	listens(t, r, end)
	closes(t, r.routerRig, r.m)
	got := <-end
	if got.err != nil || !got.got.Held || !slices.ContainsFunc(got.got.Heard.Messages,
		func(m builtin.MeetMessage) bool { return m.Kind == types.MeetKindClosing }) {
		t.Fatalf("the held call answered %+v, %v; want it to hear the close", got.got, got.err)
	}
	if row := mustRow(t, r.store, "run-1"); len(row.Meets) != 0 {
		t.Errorf("the run that heard the close is still in %v", row.Meets)
	}
}

// A HELD CALL WHOSE WRITE LANDED IS ANSWERED AS HELD THOUGH THE STORE'S ANSWER WAS
// LOST: the message is marked as told, so a call answered as failed would go over
// it when made again.
//
// Mutation: go by the change the call asked for alone where the write's answer was lost,
// and this goes red.
func TestAHeldCallWhoseAnswerWasLostIsAnsweredAsHeld(t *testing.T) {
	t.Parallel()
	for name, call := range map[string]meetEnds{"an outcome": putsOutcome, "a done": saysDone, "a close": closesNow} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newUnreadRig(t)
			if name != "an outcome" {
				r.decide(t, r.saysAs(t, "ops", "ship on Friday", types.MeetKindOutcome))
				r.reads(t)
			}
			r.decide(t, r.says(t, "ops", "not on a Friday"))
			r.e.meets = meet.NewStore(&unsureMeets{Meets: r.e.backends.Fleet, unsure: true})
			if got := <-r.sweEnds(t, call); got.err != nil || !got.got.Held || sweDone(r.stored(t)) {
				t.Fatalf("the call answered %+v, %v, swe done %v; want it held", got.got, got.err, sweDone(r.stored(t)))
			}
		})
	}
}
