package engine

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// besideAsked is what the runs of these tests ask a person.
const besideAsked = "staging or production?"

// personAnswers records a person's answer to what turn's run asked.
func personAnswers(t *testing.T, store sandbox.PendingStore, turn string) {
	t.Helper()
	if _, ok, err := store.RecordAnswer(t.Context(), turn, mustRow(t, store, turn).LaunchID,
		sandbox.RecordedAnswer{Sealed: []byte("sealed: production"), Via: types.AnswerViaOperator,
			EventIDs: []string{"r1"}}, sandbox.Fence{}); err != nil || !ok {
		t.Fatalf("RecordAnswer on %s = %v, %v; want it recorded", turn, ok, err)
	}
}

// asksPermission is the ask of a run whose harness puts a step a person allows first.
func asksPermission() sandbox.Ask {
	const may = "May swe run `npm publish`?"
	return sandbox.Ask{Question: may, Decision: sandbox.PromptDecision(sandbox.PromptStep, may, nil),
		To: sandbox.AskToRequester, Prompt: &sandbox.HarnessPrompt{Kind: sandbox.PromptStep,
			Step: sandbox.StepID("Bash", []byte("npm publish"))}}
}

// newBesideRig is [newUnreadRig] with swe's run-1 waiting for a person's answer.
func newBesideRig(t *testing.T) *unreadRig {
	t.Helper()
	r := newUnreadRig(t)
	r.asksPerson(t)
	return r
}

// asksPerson parks run-1 on a question a person answers in words.
func (r *unreadRig) asksPerson(t *testing.T) {
	t.Helper()
	r.park(t, "run-1", sandboxtest.Question(besideAsked, sandbox.AskToRequester), "lead")
	r.recount(t, "run-1")
}

// stillAsks is run-1's row, its question standing for the person who has it.
func (r *unreadRig) stillAsks(t *testing.T) sandbox.PendingRun {
	t.Helper()
	row := mustRow(t, r.store, "run-1")
	if row.Question != besideAsked || row.Answer != nil || !row.WaitsOnPerson() {
		t.Errorf("run-1 is %s, asking %q, its answer %+v; want it waiting for its person as it was", row.Status,
			row.Question, row.Answer)
	}
	return row
}

// lent is how many of swe's slots are held for a job still to open.
func (r *unreadRig) lent() int { return r.e.sandbox.Load().coordinator.SeatCount("swe").Reserved }

// fills has swe work two other runs, all its seat may.
func (r *unreadRig) fills(t *testing.T) {
	t.Helper()
	for turn, conversation := range map[string]string{"run-2": "chat:C2", "run-3": "chat:C3"} {
		r.startRun(t, turn, conversation)
		r.recount(t, turn)
	}
}

// leavesUnread has run-1 leave another meet of ops's with a message of ops's there unread.
func (r *unreadRig) leavesUnread(t *testing.T) {
	t.Helper()
	other, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "ops", TurnID: "ops-turn"},
		Summary: "the runbook"}, []meet.Participant{{Seat: "swe", State: meet.StateCalled}}, time.Now())
	if err == nil {
		other, _, err = other.Join("swe", meet.HowRun, r.job, "run-1", time.Now())
	}
	if err == nil {
		err = r.e.meets.Create(t.Context(), other)
	}
	if err == nil {
		_, err = r.store.JoinMeet(t.Context(), "run-1", other.ID)
	}
	if err != nil {
		t.Fatalf("opening another meet: %v", err)
	}
	in := r.m
	r.m = other
	r.decide(t, r.says(t, "ops", "who holds the runbook?"))
	r.m = in
	if left, err := r.store.LeaveMeet(t.Context(), "run-1", other.ID); err != nil || !left {
		t.Fatalf("LeaveMeet = %v, %v; want run-1 out of a meet it was in", left, err)
	}
}

// sweLeft fails unless swe left the meet for why, on its record.
func (r *unreadRig) sweLeft(t *testing.T, why meet.Reason) {
	t.Helper()
	if p, _ := r.stored(t).Participant("swe"); p.State != meet.StateLeft || p.Reason != why {
		t.Errorf("swe is %s %s in the meet, want it left: %s", p.State, p.Reason, why)
	}
}

// A RUN WAITING FOR A PERSON GOES ON WITH WHAT A COLLEAGUE SAYS IN ITS MEET, its question
// standing: the message is written on its row to go on with, never filed for the job its
// person's answer opens, days away perhaps, and a slot is held for the job that takes it. A
// later message waits for that job.
//
// Mutations, each red: have the seat leave, busy on the work; file the message as a note;
// hold no slot for it; or settle the later message unheard.
func TestARunWaitingForAPersonGoesOnWithItsMeetsNextMessage(t *testing.T) {
	t.Parallel()
	r := newBesideRig(t)
	ev := r.says(t, "ops", "and the canary?")
	if got := r.decide(t, ev); got.Outcome != queue.OutcomeAck || !r.e.meetSettled(t.Context(), "swe", ev) {
		t.Fatalf("ops's message came to %+v, want it heard and settled", got)
	}
	if b := r.stillAsks(t).MeetBeside; b == nil || b.Meet != r.m.ID || b.Heard == nil || b.Heard.ID != ev.ID.String() {
		t.Fatalf("beside its question run-1 goes on with %+v, want ops's message", b)
	}
	if slices.Contains(r.idsOn(t, "run-1"), ev.ID.String()) {
		t.Error("the message carries the run on and was filed as a note too")
	}
	if n := r.lent(); n != 1 {
		t.Errorf("%d slots are held for the job that takes the message, want one", n)
	}
	later := r.says(t, "ops", "well?")
	if got := r.decide(t, later); got.Outcome != queue.OutcomeNak || !got.NodeFault ||
		r.e.meetSettled(t.Context(), "swe", later) {
		t.Errorf("the later message came to %+v, want it offered again, for the job the first opens", got)
	}
}

// ONLY THE RUN THAT POSTS WHAT A MEET CAME TO GOES ON WITH ITS CLOSE. The one whose outcome
// stands is told, and is out of the meet by it. Any other waits for its person alone again,
// out of the meet, with nothing left of it to go on with; and what Crewlet says of a meet
// still open moves no run that waits for a person.
//
// Mutations, each red: carry on whoever hears the close, or nobody; keep the closed meet, or
// what was heard in it, on the row; go on with Crewlet's word in an open meet.
func TestOnlyTheRunThatPostsWhatAMeetCameToGoesOnWithItsClose(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		word    func(*testing.T, *unreadRig) *events.Event
		goesOn  bool
		staysIn bool
	}{
		"its own outcome": {func(t *testing.T, r *unreadRig) *events.Event {
			r.puts(t, "swe")
			return r.closed(t)
		}, true, false},
		"another's outcome": {func(t *testing.T, r *unreadRig) *events.Event {
			r.puts(t, "ops")
			return r.closed(t)
		}, false, false},
		"another's outcome, which it had heard": {func(t *testing.T, r *unreadRig) *events.Event {
			r.decide(t, r.puts(t, "ops"))
			return r.closed(t)
		}, false, false},
		"a word of an open meet": {func(t *testing.T, r *unreadRig) *events.Event {
			return r.saysAs(t, "", "qa left: it ended.", "")
		}, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newBesideRig(t)
			ev := c.word(t, r)
			if got := r.decide(t, ev); got.Outcome != queue.OutcomeAck || !r.e.meetSettled(t.Context(), "swe", ev) {
				t.Fatalf("the word came to %+v, want it settled", got)
			}
			row := r.stillAsks(t)
			if goesOn := row.MeetBeside != nil && row.MeetBeside.Heard != nil &&
				row.MeetBeside.Heard.ID == ev.ID.String(); goesOn != c.goesOn || !goesOn && row.MeetBeside != nil {
				t.Errorf("beside its question run-1 goes on with %+v, want it to go on with the word: %v",
					row.MeetBeside, c.goesOn)
			}
			if in := slices.Contains(row.Meets, r.m.ID); in != c.staysIn {
				t.Errorf("run-1 is in the meet on its row: %v, want %v", in, c.staysIn)
			}
		})
	}
}

// puts is who's message putting the outcome of the meet.
func (r *unreadRig) puts(t *testing.T, who string) *events.Event {
	t.Helper()
	return r.saysAs(t, who, "ship on Friday", types.MeetKindOutcome)
}

// closed has ops close the meet, and answers the word that tells swe.
func (r *unreadRig) closed(t *testing.T) *events.Event {
	t.Helper()
	m := r.changes(t, func(cur meet.Meet) (meet.Meet, error) { return cur.CloseNow("ops", time.Now().UTC()) })
	return events.New(meetFor("swe", closingWord(m, "swe")), events.TraceContext{})
}

// THE CLOSE REACHES A RUN ITS PERSON JUST ANSWERED IN THE JOB THAT OPENS, where it posts
// what the meet came to: offered again until then. Any other run answered is out of the meet.
//
// Mutations, each red: settle the word of the one that posts unheard; or leave the meet on the
// other's row.
func TestTheCloseWaitsForTheJobAnAnswerOpens(t *testing.T) {
	t.Parallel()
	for name, posts := range map[string]bool{"its own outcome": true, "another's outcome": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newBesideRig(t)
			r.puts(t, map[bool]string{true: "swe", false: "ops"}[posts])
			word := r.closed(t)
			personAnswers(t, r.store, "run-1")
			got, in := r.decide(t, word), slices.Contains(mustRow(t, r.store, "run-1").Meets, r.m.ID)
			if settled := r.e.meetSettled(t.Context(), "swe", word); settled == posts || in != posts {
				t.Errorf("the close came to %+v, settled %v, the run in the meet %v; want it offered again: %v", got,
					settled, in, posts)
			}
			if n := r.lent(); n != 0 {
				t.Errorf("%d slots are held for the run, want its answer's claim to take its own", n)
			}
		})
	}
}

// A RUN WAITING FOR A PERSON THAT CANNOT GO ON LEAVES ITS MEET, which is told why, rather
// than have it wait for a slot the seat has not got. Its question stands, and it is out of
// the meet on its own row too.
//
// Mutations, each red: keep it in the meet; say it is busy on the work; or leave the meet on
// its row.
func TestARunWaitingForAPersonWithNoSlotLeavesItsMeet(t *testing.T) {
	t.Parallel()
	r := newBesideRig(t)
	r.fills(t)
	if got := r.decide(t, r.says(t, "ops", "and the canary?")); got.Outcome != queue.OutcomeAck {
		t.Fatalf("ops's message came to %+v, want it settled", got)
	}
	r.sweLeft(t, meet.ReasonAtCapacity)
	if row := r.stillAsks(t); len(row.Meets) != 0 || row.MeetBeside != nil {
		t.Errorf("run-1 is in %v, going on with %+v; want it out of the meet", row.Meets, row.MeetBeside)
	}
}

// A RUN ON THE MEET'S WORK THAT WAITS FOR A PERSON JOINS THE MEET WITH ITS MESSAGE, and goes
// on with it: no turn of its seat's own starts beside it.
//
// Mutation: start a turn for the message, or go on with it out of the meet.
func TestARunOnTheMeetsWorkThatWaitsForAPersonJoinsItWithTheMessage(t *testing.T) {
	t.Parallel()
	r := newBesideRig(t)
	if _, err := r.store.LeaveMeet(t.Context(), "run-1", r.m.ID); err != nil {
		t.Fatalf("LeaveMeet: %v", err)
	}
	ev := r.says(t, "ops", "and the canary?")
	about, _ := events.DataAs[*types.MeetMessage](ev)
	said := *about
	said.Conversation = "chat:C1"
	onWork := events.New(said, events.TraceContext{})
	onWork.ID = ev.ID
	if got := r.decide(t, onWork); got.Outcome != queue.OutcomeAck {
		t.Fatalf("ops's message came to %+v, want it heard", got)
	}
	if row := r.stillAsks(t); !slices.Contains(row.Meets, r.m.ID) || row.MeetBeside == nil || row.MeetBeside.Heard == nil {
		t.Errorf("run-1 is in %v, going on with %+v; want it in the meet with ops's message", row.Meets, row.MeetBeside)
	}
}

// A RUN THAT PARKS ON A PERSON WITH A COLLEAGUE'S MESSAGE UNREAD GOES ON WITH IT: the answer
// alone would open the job whose brief tells it, days away perhaps, while the meet waits. So
// it does where the node that parked it is gone and another takes its seat over. With no slot
// to go on in it leaves the meet; with nothing of a colleague's unread in a meet it is in, it
// waits for its person, and what is unread of one it left holds up no other.
//
// Mutations, each red: leave it for the answer; go on with what was read, with Crewlet's own
// word, or with a message of a meet it is out of; or stay in the meet with no slot.
func TestARunThatParksOnAPersonWithAMeetsMessageUnreadGoesOnWithIt(t *testing.T) {
	t.Parallel()
	unread := func(t *testing.T, r *unreadRig) { r.decide(t, r.says(t, "ops", "and the canary?")) }
	parked := func(ctx context.Context, e *Engine, run sandbox.PendingRun) { e.runParked(ctx, run) }
	takenOver := func(ctx context.Context, e *Engine, run sandbox.PendingRun) { _, _ = e.parkedRunRecovered(ctx, run) }
	for name, c := range map[string]struct {
		before func(*testing.T, *unreadRig)
		parks  func(context.Context, *Engine, sandbox.PendingRun)
		goesOn bool
		left   meet.Reason
	}{
		"unread":                      {unread, parked, true, ""},
		"unread, its seat taken over": {unread, takenOver, true, ""},
		"read": {func(t *testing.T, r *unreadRig) {
			unread(t, r)
			r.reads(t)
		}, parked, false, ""},
		"Crewlet's own word unread": {func(t *testing.T, r *unreadRig) {
			r.decide(t, r.saysAs(t, "", "qa left: it ended.", ""))
		}, parked, false, ""},
		"unread, of a meet it is out of": {func(t *testing.T, r *unreadRig) {
			unread(t, r)
			if _, err := r.store.LeaveMeet(t.Context(), "run-1", r.m.ID); err != nil {
				t.Fatalf("LeaveMeet: %v", err)
			}
		}, parked, false, ""},
		"unread, and in one it left before": {func(t *testing.T, r *unreadRig) {
			r.leavesUnread(t)
			unread(t, r)
		}, parked, true, ""},
		"unread, with no slot to go on in": {func(t *testing.T, r *unreadRig) {
			unread(t, r)
			r.fills(t)
		}, parked, false, meet.ReasonAtCapacity},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newUnreadRig(t)
			c.before(t, r)
			r.asksPerson(t)
			c.parks(t.Context(), r.e, mustRow(t, r.store, "run-1"))
			row := r.stillAsks(t)
			if b := row.MeetBeside; b.Over() != c.goesOn || c.goesOn && (b.Meet != r.m.ID || !b.Mail) {
				t.Errorf("beside its question run-1 goes on with %+v, want it to with the unread message: %v", b, c.goesOn)
			}
			if c.left == "" {
				return
			}
			r.sweLeft(t, c.left)
			if len(row.Meets) != 0 {
				t.Errorf("run-1 left the meet and is in %v on its row", row.Meets)
			}
		})
	}
}

// carriesOn has run-1 go on, beside its question, into the job a message of ops's opens, and
// answers that job.
func (r *unreadRig) carriesOn(t *testing.T) string {
	t.Helper()
	r.decide(t, r.says(t, "ops", "and the canary?"))
	next := mustRow(t, r.store, "run-1")
	if _, ok, err := r.store.ClaimWaitOver(t.Context(), "run-1", next.LaunchID, sandbox.Fence{}); err != nil || !ok {
		t.Fatalf("ClaimWaitOver = %v, %v", ok, err)
	}
	if ok, err := r.store.TakeWaitOver(t.Context(), "run-1", next.LaunchID, sandbox.Fence{}); err != nil || !ok {
		t.Fatalf("TakeWaitOver = %v, %v", ok, err)
	}
	next.LaunchID, next.Continues = "", true
	opened, err := r.store.BeginLaunch(t.Context(), next, sandbox.Fence{})
	if err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	r.recount(t, "run-1")
	return opened.LaunchID
}

// A RUN GONE ON IN A MEET WAITS THERE ON THE QUESTION IT HAS: told to stop until the meet's
// next message, its job asks nothing more and is no wait of the meet's record, since its
// person's answer may come first. A wait held in its call is one as any other's.
//
// Mutations, each red: record the meet's wait as a question of the run's; refuse the park;
// or leave it waiting on the record.
func TestARunGoneOnInAMeetWaitsThereOnTheQuestionItHas(t *testing.T) {
	t.Parallel()
	r := newBesideRig(t)
	job := r.carriesOn(t)
	got, err := r.e.waitInMeet(t.Context(), "run-1", job, r.m.ID, true, waitBound)
	if err != nil || got.Ended != meetHoldParked {
		t.Fatalf("the park answered %+v, %v; want parked", got, err)
	}
	row := mustRow(t, r.store, "run-1")
	if row.Question != besideAsked || row.MeetWait != nil || !slices.Contains(row.Meets, r.m.ID) {
		t.Errorf("run-1 asks %q, waiting %+v in %v; want its person's question alone, in the meet", row.Question,
			row.MeetWait, row.Meets)
	}
	if p, _ := r.stored(t).Participant("swe"); p.Waiting != nil {
		t.Errorf("swe waits %+v on the meet's record, want no wait there", p.Waiting)
	}
	r.parked(t, "run-1")
	if row := r.stillAsks(t); row.MeetBeside != nil {
		t.Errorf("parked again, run-1 goes on with %+v; want it waiting", row.MeetBeside)
	}
}

// A CALL HAS A COLLEAGUE'S RUN THAT WAITS FOR A PERSON GO ON IN THE MEET, on the work it is
// about: the record names that run joined, and the call's first message carries it on. One in
// as many meets as a run may be leaves this one, busy, and the slot lent it is given back.
//
// Mutations, each red: start a turn beside it; file the first message as a note; or keep the
// slot of the one that joined no more.
func TestACallHasAColleaguesRunThatWaitsForAPersonGoOnInTheMeet(t *testing.T) {
	t.Parallel()
	for name, meets := range map[string]int{"with room for a meet": 0, "in as many as it may be": sandbox.MaxRunMeets} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newMeetRig(t)
			waitHeld(t, r.e, "swe")
			run := sandbox.PendingRun{TurnID: "asks", AgentHandle: "swe", ConversationKey: "chatlet:c1"}
			for range meets {
				run.Meets = append(run.Meets, uuid.New())
			}
			r.atWork(t, run)
			r.waitsForPerson(t, "asks")

			got := r.call(t, meetInvite{Seat: "swe"})
			if got.Meet == nil {
				t.Fatalf("the call opened nothing: %+v", got.Seats)
			}
			p := r.participant(t, got.Meet.ID, "swe")
			if meets > 0 {
				if p.State != meet.StateLeft || p.Reason != meet.ReasonBusyOnWork || r.reserved("swe") != 0 {
					t.Errorf("swe is %s %s with %d slots held, want it out of the meet, busy, with none", p.State, p.Reason,
						r.reserved("swe"))
				}
				return
			}
			if p.State != meet.StateJoined || p.How != meet.HowRun || p.TurnID != "asks" {
				t.Fatalf("swe is %+v in the meet, want joined in the run that asks", p)
			}
			eventually(t, "the call's first message to carry the run on", func() bool {
				row := r.row(t, "asks")
				return row.MeetBeside.Over() || row.JobHold().AskedIn != ""
			})
			if row := r.row(t, "asks"); row.Question != besideAsked || row.Answer != nil {
				t.Errorf("the run asks %q, its answer %+v; want its question standing", row.Question, row.Answer)
			}
			if first := meetWakeID(*got.Meet, 1, "swe"); slices.Contains(r.wakesOn(t, "asks"), first) {
				t.Error("the call's first message is filed as a note for the job the answer opens")
			}
		})
	}
}

// A RUN OF THE CALLER'S OWN SEAT THAT WAITS FOR A PERSON JOINS AS IT IS NAMED, and the
// call's first message carries it on beside its question. With no slot to go on in, or
// waiting for a permission, it stays out of the meet, which says why.
//
// Mutations, each red: answer it busy, as a run that takes no message; join it with no slot;
// or join one that waits for a permission.
func TestACallHasARunOfItsOwnSeatThatWaitsForAPersonGoOnInTheMeet(t *testing.T) {
	t.Parallel()
	question := sandboxtest.Question(besideAsked, sandbox.AskToRequester)
	for name, c := range map[string]struct {
		asks sandbox.Ask
		full bool
		why  meet.Reason
	}{
		"for an answer":                             {asks: question},
		"for an answer, its seat at its cap":        {asks: question, full: true, why: meet.ReasonAtCapacity},
		"for a permission, which no words can give": {asks: asksPermission(), why: meet.ReasonBusyOnWork},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newMeetRig(t)
			waitHeld(t, r.e, "lead")
			r.launchLead(t, "lead-two", "chatlet:c7")
			r.parksOn(t, "lead-two", c.asks)
			if c.full {
				r.launchLead(t, "lead-three", "chatlet:c8")
			}
			r.recount(t, "lead")

			got := r.call(t, meetInvite{Seat: "lead", Run: "lead-two"})
			if c.why != "" {
				if got.Meet != nil || len(got.Seats) != 1 || got.Seats[0] != declined("lead/lead-two", c.why) {
					t.Errorf("the call opened %v, its run answering %+v; want no meet, the run out of it: %s", got.Meet,
						got.Seats, c.why)
				}
				return
			}
			if got.Meet == nil {
				t.Fatalf("the call opened nothing: %+v", got.Seats)
			}
			if p := r.participant(t, got.Meet.ID, "lead/lead-two"); p.State != meet.StateJoined || p.How != meet.HowRun ||
				p.TurnID != "lead-two" {
				t.Fatalf("lead's run is %+v in the meet, want joined in it", p)
			}
			eventually(t, "the call's first message to carry the run on", func() bool {
				row := r.row(t, "lead-two")
				return row.MeetBeside.Over() || row.JobHold().AskedIn != ""
			})
			if row := r.row(t, "lead-two"); row.Question != besideAsked || row.Answer != nil {
				t.Errorf("the run asks %q, its answer %+v; want its question standing", row.Question, row.Answer)
			}
		})
	}
}

// waitsForPerson parks turn's run on a question a person answers in words.
func (r *meetRig) waitsForPerson(t *testing.T, turn string) {
	t.Helper()
	r.parksOn(t, turn, sandboxtest.Question(besideAsked, sandbox.AskToRequester))
}

// parksOn parks turn's run on ask.
func (r *meetRig) parksOn(t *testing.T, turn string, ask sandbox.Ask) {
	t.Helper()
	sandboxtest.Ask(t, r.rt.pending, turn, ask)
	if err := r.rt.pending.MarkAwaiting(t.Context(), turn,
		sandbox.Clarification{AskedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("MarkAwaiting %s: %v", turn, err)
	}
}

// A PAUSED RUN'S MESSAGE IS NOT LOST WITH THE NODE THAT WROTE IT: whoever takes the seat over
// finds it on the row, and the seat's watch carries the run on with it, once. One waiting for
// its person alone is no watch's to keep.
//
// Mutations, each red: have the watch read what a run waits for in a meet and not what it goes
// on with beside a question; count a run that waits for its person alone; or start no watch as
// the seat is taken over.
func TestAPausedRunGoesOnInItsMeetThoughTheNodeThatHeardItIsGone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	w := newWaitsRig(t)
	delivered := watchDelivers(t, w)
	job := w.launch(t, "run-m", "ana", "claude-code", "fix the login page", "ENG-1")
	w.park(t, "run-m", job)
	if waiting, err := w.e.answerWaits(ctx, "swe"); err != nil || waiting != 0 {
		t.Fatalf("a run waiting for its person alone is counted %d waiting (%v), want none for the watch", waiting, err)
	}
	sealed, err := w.steers.sealWake("run-m", job, meetMessage("mw-1", "the API is ready")(sandbox.PendingRun{}))
	if err != nil {
		t.Fatalf("sealWake: %v", err)
	}
	if got, err := w.store.HearInMeet(ctx, "run-m", sandbox.Hearing{Launch: job, Meet: uuid.New(), Wake: &sealed,
		Join: true}); err != nil || got != sandbox.HeardNow {
		t.Fatalf("HearInMeet = %s, %v; want the message on the row", got, err)
	}

	if over, err := w.e.parkedRunRecovered(ctx, mustRow(t, w.store, "run-m")); err != nil || over != nil {
		t.Fatalf("parkedRunRecovered = %+v, %v; want the run kept", over, err)
	}
	select {
	case got := <-delivered:
		if got.TurnID != "run-m" || got.LaunchID != job || got.MeetBeside == nil {
			t.Fatalf("the watch carried on %s/%s with %+v, want run-m's job with its message", got.TurnID, got.LaunchID,
				got.MeetBeside)
		}
	case <-ctx.Done():
		t.Fatal("the seat's watch never carried the run on")
	}
	if waiting, err := w.e.answerWaits(ctx, "swe"); err != nil || waiting != 1 || len(delivered) != 0 {
		t.Errorf("read again at once the watch counts %d waiting (%v) and delivered %d more, want one and none",
			waiting, err, len(delivered))
	}
}
