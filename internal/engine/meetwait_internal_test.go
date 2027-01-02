package engine

import (
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tracing"
)

// openMeet stores a meet lead called on chatlet:c1 from its run lead, every
// seat of joins, in name order, joined through the run it names, and nothing said
// in it yet but the call: no message reaches a run, so a wait is ended by what a
// test does alone. The runs need no rows; [meetRig.quietMeet] launches swe's.
func (r *meetRig) openMeet(t *testing.T, lead string, joins map[string]string) meet.Meet {
	t.Helper()
	now := time.Now().UTC()
	var called []meet.Participant
	for _, seat := range slices.Sorted(maps.Keys(joins)) {
		called = append(called, meet.Participant{Seat: seat, State: meet.StateCalled})
	}
	m, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "lead", TurnID: lead},
		Summary: "the release plan", Conversation: "chatlet:c1"}, called, now)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	for seat, turn := range joins {
		if m, _, err = m.Join(seat, meet.HowRun, "job-"+turn, turn, now); err != nil {
			t.Fatalf("Join %s: %v", seat, err)
		}
	}
	if err := r.e.meets.Create(t.Context(), m); err != nil {
		t.Fatalf("Create: %v", err)
	}
	return m
}

// quietMeet is [meetRig.openMeet] from lead-turn with swe joined through its
// run turn, launched on the rig's store in the meet.
func (r *meetRig) quietMeet(t *testing.T, turn string) meet.Meet {
	t.Helper()
	waitHeld(t, r.e, "swe")
	m := r.openMeet(t, "lead-turn", map[string]string{"swe": turn})
	r.launchSwe(t, turn, "chatlet:c1", m.ID)
	return m
}

// meetOf is meet id as the store holds it.
func (r *meetRig) meetOf(t *testing.T, id uuid.UUID) meet.Meet {
	t.Helper()
	m, err := r.e.meets.Get(t.Context(), id)
	if err != nil {
		t.Fatalf("meets.Get %s: %v", id, err)
	}
	return m
}

// closedBy is m closed by the participant key names on an outcome it put, nobody else
// having said they are done with it: the outcome and the closing word numbered, the
// word owed to the rest.
func closedBy(m meet.Meet, key string) (meet.Meet, error) {
	at := time.Now().UTC()
	next, _, err := m.SendSaid(key, nil, false, types.MeetKindOutcome, at)
	if err != nil {
		return meet.Meet{}, err
	}
	return next.CloseNow(key, at)
}

// closeRecord closes meet id on its record as by ([closedBy]), none of it sent yet, and
// answers the closed meet.
func (r *meetRig) closeRecord(t *testing.T, id uuid.UUID, by string) meet.Meet {
	t.Helper()
	closed, err := r.e.meets.Update(t.Context(), id, func(cur meet.Meet) (meet.Meet, error) {
		return closedBy(cur, by)
	})
	if err != nil {
		t.Fatalf("closing the record of %s: %v", id, err)
	}
	return closed
}

// waitEnd is one wait in a meet run in the background, and its answer.
type waitEnd struct {
	got meetWaited
	err error
}

// waitIn starts turn's job waiting in meet id, held for a wait call's bound
// or parked, and answers where its end comes.
func (r *meetRig) waitIn(t *testing.T, turn string, id uuid.UUID, park bool) <-chan waitEnd {
	t.Helper()
	job := r.row(t, turn).LaunchID
	out := make(chan waitEnd, 1)
	go func() {
		got, err := r.e.waitInMeet(t.Context(), turn, job, id, park, waitBound)
		out <- waitEnd{got, err}
	}()
	return out
}

// listening waits until a wait of swe's is held in meet id.
func (r *meetRig) listening(t *testing.T, id uuid.UUID) {
	t.Helper()
	eventually(t, "swe's wait to be held", func() bool {
		r.e.meetListens.mu.Lock()
		defer r.e.meetListens.mu.Unlock()
		return len(r.e.meetListens.held["swe"][id]) > 0
	})
}

// A HELD WAIT HEARS THE MEET'S NEXT MESSAGE ON EITHER PATH, never as a note:
// the inbox as it flows (the dispatcher) and the held inbox (the router) each
// hand it to the wait before rule 4, settle the delivery under the run, and
// the wait's place comes off the record. The closing word heard so takes the
// meet off the run's row.
//
// Mutation: drop the hearing from either call site, keep the wait's place on
// the record, or keep a closed meet on the row, and this goes red.
func TestAHeldWaitHearsTheMeetsNextMessageAtBothCallSites(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.quietMeet(t, "swe-work")
	hear := func(seq int, kind types.MeetMessageKind, deliver func(*events.Event)) {
		t.Helper()
		end := r.waitIn(t, "swe-work", m.ID, false)
		r.listening(t, m.ID)
		from, text := "lead", "and the canary?"
		if kind == types.MeetKindClosing {
			from, text = "", "The meet closed."
		}
		ev := events.New(meetFor("swe", m.Message(seq, from, "", nil, text, from != "", kind)),
			tracing.TraceOf(t.Context()))
		deliver(ev)
		got := <-end
		if got.err != nil || got.got.Ended != meetHeard || len(got.got.Heard) != 1 ||
			got.got.Heard[0].msg.Seq != seq || got.got.Heard[0].msg.Text != text || got.got.Heard[0].msg.Kind != kind {
			t.Fatalf("the wait for message %d answered %+v, %v; want it heard", seq, got.got, got.err)
		}
		if slices.Contains(r.wakesOn(t, "swe-work"), ev.ID.String()) {
			t.Errorf("message %d was heard and filed as a note too", seq)
		}
		if !r.e.meetSettled(t.Context(), "swe", ev) {
			t.Errorf("message %d's delivery is not settled", seq)
		}
		if p := r.participant(t, m.ID, "swe"); p.Waiting != nil {
			t.Errorf("after message %d swe still waits on the record: %+v", seq, p.Waiting)
		}
	}
	hear(2, "", func(ev *events.Event) {
		if res, decided := r.dispatch(t, ev, r.e.conditionsFor(nil)("swe")); !decided ||
			res.Outcome != queue.Ack().Outcome {
			t.Fatalf("the dispatcher answered %+v (decided %v), want it acked", res, decided)
		}
	})
	hear(3, types.MeetKindOutcome, func(ev *events.Event) {
		listed, err := r.rt.pending.ListActiveForSeat(t.Context(), "swe")
		if err != nil {
			t.Fatal(err)
		}
		if rest, _ := r.e.routeMeets(t.Context(), "swe", listed, []*events.Event{ev}, newRouteMemo()); len(rest) != 0 {
			t.Fatalf("the router left %v to routing", rest)
		}
	})
	if got := r.row(t, "swe-work").Meets; !slices.Equal(got, []uuid.UUID{m.ID}) {
		t.Fatalf("before the close swe-work is in %v, want the meet", got)
	}
	hear(4, types.MeetKindClosing, func(ev *events.Event) {
		if _, decided := r.dispatch(t, ev, r.e.conditionsFor(nil)("swe")); !decided {
			t.Fatal("the closing word was left to the dispatch")
		}
	})
	if got := r.row(t, "swe-work").Meets; len(got) != 0 {
		t.Errorf("after the closing word swe-work is in %v, want no meet", got)
	}
}

// A RUN PARKED IN A MEET IS CARRIED ON BY ITS NEXT MESSAGE, written on its row
// rather than filed as a note, and its place on the record is cleared, so its
// seat no longer counts as waiting. The closing word does so here, and takes
// the meet off the run's row in the same write.
//
// Mutation: drop rule 3 at the call site, keep the parked run's place on the
// record once it is carried on, or hear the word as no close, and this goes
// red.
func TestAParkedRunIsCarriedOnByItsMeetsNextMessage(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.quietMeet(t, "swe-work")
	got := <-r.waitIn(t, "swe-work", m.ID, true)
	if got.err != nil || got.got.Ended != meetHoldParked {
		t.Fatalf("the park answered %+v, %v; want parked", got.got, got.err)
	}
	if p := r.participant(t, m.ID, "swe"); p.Waiting == nil || !p.Waiting.Until.IsZero() {
		t.Fatalf("swe's place is %+v, want a wait with no end", p.Waiting)
	}
	if err := r.rt.pending.MarkAwaiting(t.Context(), "swe-work",
		sandbox.Clarification{AskedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("MarkAwaiting: %v", err)
	}
	ev := events.New(meetFor("swe", m.Message(2, "", "", nil, "The meet closed.", false, types.MeetKindClosing)),
		tracing.TraceOf(t.Context()))
	if res, decided := r.dispatch(t, ev, r.e.conditionsFor(nil)("swe")); !decided ||
		res.Outcome != queue.Ack().Outcome {
		t.Fatalf("the dispatcher answered %+v (decided %v), want it acked", res, decided)
	}
	row := r.row(t, "swe-work")
	if row.MeetWait == nil || row.MeetWait.Heard == nil || row.MeetWait.Heard.ID != ev.ID.String() {
		t.Fatalf("swe-work's wait is %+v, want the message written on it", row.MeetWait)
	}
	if slices.Contains(r.wakesOn(t, "swe-work"), ev.ID.String()) {
		t.Error("the message carried the run on and was filed as a note too")
	}
	if len(row.Meets) != 0 {
		t.Errorf("the closing word carried swe-work on and left it in %v", row.Meets)
	}
	if p := r.participant(t, m.ID, "swe"); p.Waiting != nil {
		t.Errorf("the carried-on run still waits on the record: %+v", p.Waiting)
	}
}

// A HELD WAIT HEARS THE CLOSE FROM THE RECORD, which is written before the closing
// word is sent: it answers that word as its seat is told it, and nothing of how the meet
// stands, which is over, though lead closed it with swe's question open. The run is out
// of the meet, so the word, delivered after it, is settled and does not reach the run a
// second time.
//
// Mutation: end the wait on the closed record without the word, or say how a closed meet
// stands, and this goes red.
func TestAHeldWaitHearsTheCloseFromTheRecord(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.quietMeet(t, "swe-work")
	if _, err := r.e.meets.Update(t.Context(), m.ID, func(cur meet.Meet) (meet.Meet, error) {
		next, _, err := cur.Send("swe", nil, true, "", time.Now().UTC())
		return next, err
	}); err != nil {
		t.Fatalf("swe's question: %v", err)
	}
	end := r.waitIn(t, "swe-work", m.ID, false)
	r.listening(t, m.ID)
	word := closingWord(r.closeRecord(t, m.ID, "lead"), "swe")
	got := <-end
	if got.err != nil || got.got.Ended != meetHeard || len(got.got.Heard) != 1 || got.got.Stands.Outcome != 0 ||
		got.got.Stands.Others != nil || got.got.Heard[0].msg.Seq != word.Seq || got.got.Heard[0].msg.Text != word.Text ||
		got.got.Heard[0].msg.Kind != types.MeetKindClosing {
		t.Fatalf("the wait answered %+v, %v; want it to hear %q", got.got, got.err, word.Text)
	}
	if row := r.row(t, "swe-work"); len(row.Meets) != 0 {
		t.Errorf("the run that heard the close is still in %v", row.Meets)
	}
	ev := events.New(meetFor("swe", word), tracing.TraceOf(t.Context()))
	if res, decided := r.dispatch(t, ev, r.e.conditionsFor(nil)("swe")); !decided ||
		res.Outcome != queue.Ack().Outcome || !r.e.meetSettled(t.Context(), "swe", ev) {
		t.Errorf("the word delivered after it was answered %+v (decided %v), want it settled", res, decided)
	}
	if slices.Contains(r.wakesOn(t, "swe-work"), ev.ID.String()) {
		t.Error("the closing word was heard and filed as a note too")
	}
}

// A WAIT IN A CLOSED MEET HEARS ITS CLOSING WORD AT ONCE, held or parked: the word
// may still be on its way, and nothing else comes there. It parks nothing and
// takes the meet off the run's row.
//
// Mutation: refuse the wait, park it, or keep the meet on the row, and this goes
// red.
func TestAWaitInAClosedMeetHearsItsClosingWordAtOnce(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	for turn, park := range map[string]bool{"swe-holds": false, "swe-parks": true} {
		m := r.quietMeet(t, turn)
		word := closingWord(r.closeRecord(t, m.ID, "lead"), "swe").Text
		got, err := r.e.waitInMeet(t.Context(), turn, r.row(t, turn).LaunchID, m.ID, park, waitBound)
		if err != nil || got.Ended != meetHeard || len(got.Heard) != 1 || got.Heard[0].msg.Text != word {
			t.Errorf("park %v: the wait answered %+v, %v; want it to hear %q", park, got, err, word)
		}
		if row := r.row(t, turn); len(row.Meets) != 0 || row.MeetWait != nil {
			t.Errorf("park %v: the run is still in %v, waiting %+v", park, row.Meets, row.MeetWait)
		}
	}
}

// A WAIT IS REFUSED WHERE NOTHING WOULD REACH IT: a meet that does not exist, a
// job that moved on, a run of the seat that is not its run in the meet, a seat
// out of the meet, and a wait that would leave everyone waiting (on the record, or
// because the only other seat's run is gone). Each refusal leaves no wait on the
// record.
//
// Mutation: drop any of the checks, or count a gone run as able to speak, and
// this goes red.
func TestAWaitInAMeetIsRefusedWhereNothingWouldReachIt(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.quietMeet(t, "swe-work")
	refused := func(what, turn, job string, id uuid.UUID, want error) {
		t.Helper()
		if job == "" {
			job = r.row(t, turn).LaunchID
		}
		if _, err := r.e.waitInMeet(t.Context(), turn, job, id, false, waitBound); !errors.Is(err, want) {
			t.Errorf("%s: the wait answered %v, want %v", what, err, want)
		}
	}
	refused("an unknown meet", "swe-work", "", uuid.New(), meet.ErrNoMeet)
	refused("a job that moved on", "swe-work", "job-gone", m.ID, errHoldCut)
	r.launchSwe(t, "swe-other", "chatlet:c9")
	refused("another run of the seat", "swe-other", "", m.ID, meet.ErrNotParticipant)

	now := time.Now().UTC()
	if _, err := r.e.meets.Update(t.Context(), m.ID, func(cur meet.Meet) (meet.Meet, error) {
		return cur.Wait("lead", "job-lead", time.Time{}, now, 0, nil)
	}); err != nil {
		t.Fatalf("lead parks: %v", err)
	}
	refused("everyone else waits", "swe-work", "", m.ID, meet.ErrEveryoneWaits)
	if p := r.participant(t, m.ID, "swe"); p.Waiting != nil {
		t.Errorf("a refused wait left swe waiting: %+v", p.Waiting)
	}

	gone := r.quietMeet(t, "swe-gone")
	r.e.leaveMeet(t.Context(), gone.ID, "swe", meet.ReasonLeft)
	refused("a seat out of the meet", "swe-gone", "", gone.ID, errMeetLeft)

	lone := r.openMeet(t, "lead-ended", map[string]string{"swe": "swe-lone"})
	r.launchSwe(t, "swe-lone", "chatlet:c1", lone.ID)
	refused("the other seat's run is gone", "swe-lone", "", lone.ID, meet.ErrEveryoneWaits)
	if p := r.participant(t, lone.ID, "swe"); p.Waiting != nil {
		t.Errorf("a wait refused beside a gone run left swe waiting: %+v", p.Waiting)
	}
}

// A HELD WAIT ENDS WHEN THE RECORD SAYS ITS SEAT IS OUT OF THE MEET, which nothing said in
// the meet tells it, so the record's watch is what ends it. It is told what every call there is
// told by then ([outOfMeet]): that it declined or left only where it did, and that it is not in
// the meet where the record, put back from an older copy, has it only called.
//
// Mutation: stop watching the record in the hold, and this hangs to the bound; tell every seat
// not joined that it left, in the wait or in a call that finds it so as it writes, and this goes
// red.
func TestAHeldWaitEndsWhenItsSeatIsOutOfTheMeet(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	for turn, out := range map[string]struct {
		change func(meet.Meet) (meet.Meet, error)
		told   builtin.MeetRefusal
	}{
		"swe-left": {func(cur meet.Meet) (meet.Meet, error) {
			next, _, err := cur.Leave("swe", meet.ReasonPaused, time.Now().UTC())
			return next, err
		}, builtin.MeetRefusedLeft},
		"swe-unjoined": {unjoined, builtin.MeetRefusedNotIn},
	} {
		m := r.quietMeet(t, turn)
		end := r.waitIn(t, turn, m.ID, false)
		r.listening(t, m.ID)
		now, err := r.e.meets.Update(t.Context(), m.ID, out.change)
		if err != nil {
			t.Fatalf("%s: changing the record: %v", turn, err)
		}
		held, begun := <-end, <-r.waitIn(t, turn, m.ID, false)
		_, writing := meetPlace{meet: m, key: "swe"}.unread(now, now.Seq, time.Now().UTC())
		for call, err := range map[string]error{"the wait held as it changed": held.err,
			"a wait begun since": begun.err, "a call that finds it as it writes": writing} {
			if told, _ := meetRefusalOf(err); told != out.told {
				t.Errorf("%s: %s is refused %q (%v), want %q", turn, call, told, err, out.told)
			}
		}
		of, job := r.deskTurn(t, turn)
		if _, err := newMeetDesk(r.e).SayDone(t.Context(), of, job, m.ID); meetRefusedFor(err) != out.told {
			t.Errorf("%s: a call made since is refused %v, want %q", turn, err, out.told)
		}
	}
}
