package sandbox

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/recordseal"
)

// heldAsking is a rig whose run t1 is held for a sub-agent and has asked a
// person, the question not yet put, its agent asked about the sub-agent as
// note 1, not yet taken.
func heldAsking(t *testing.T) *coordRig {
	t.Helper()
	return heldAskingWith(t, func(*PendingRun) {})
}

// heldAskingWith is [heldAsking] of a run the case shapes before it is written.
func heldAskingWith(t *testing.T, edit func(*PendingRun)) *coordRig {
	t.Helper()
	rig := newCoordRig(t)
	rig.launchWith("t1", edit)
	rig.coordinator.countRun("swe", StatusRunning)
	state := JobRunning
	rig.polls(&state)
	rig.reports("t1", atRest(0, subWork))
	rig.ask("t1", whichBranch())
	return rig
}

// stepped has t1's box say report, as its hold route does, and is the hold's word.
func (r *coordRig) stepped(report HoldReport) HoldAnswer {
	r.t.Helper()
	var said HoldAnswer
	_, live, err := r.pending.StepHold(r.t.Context(), "t1", r.get("t1").LaunchID,
		func(h RunHold, now coord.StoreNow[coord.InRuns]) RunHold {
			h, said = h.Next(report, testCheck, now)
			return h
		})
	if err != nil || !live {
		r.t.Fatalf("the report = %v, %v", live, err)
	}
	return said
}

// heldQuestions is every announcement of a question asked while its run was held.
func (r *coordRig) heldQuestions() []*events.Event {
	r.queue.mu.Lock()
	defer r.queue.mu.Unlock()
	var held []*events.Event
	for _, p := range r.queue.published {
		if ask, ok := p.event.Data.(*types.ExecutorAsked); ok && ask.Held {
			held = append(held, p.event)
		}
	}
	return held
}

// A PUT QUESTION PACES ONLY A BOX AT REST: heard from within [HeldAnswerBeat]
// so the answer is said soon, while a box whose agent is in a turn keeps the
// seat's check, since it reports early on any change anyway.
//
// Mutation: cap the wait of a report in its agent's turn too.
func TestAPutQuestionPacesOnlyABoxAtRest(t *testing.T) {
	t.Parallel()
	rig := heldAsking(t)
	if err := rig.coordinator.PutHeld(t.Context(), "t1", rig.get("t1").LaunchID); err != nil {
		t.Fatal(err)
	}
	if said := rig.stepped(HoldReport{Working: true, Work: []HeldWork{subWork}}); said.Do != HoldWait || said.Wait != testCheck {
		t.Errorf("in its agent's turn the box was told %+v, want the seat's check, %v", said, testCheck)
	}
	if said := rig.stepped(atRest(0, subWork)); said.Do == HoldStop || said.Wait != HeldAnswerBeat {
		t.Errorf("at rest the box was told %+v, want it heard from within %v", said, HeldAnswerBeat)
	}
}

// A HELD RUN'S QUESTION IS PUT ONCE, ACROSS A FAILED PUBLISH: the claim outlives
// the failure, the next report's put finishes it under the question's event id,
// which the broker collapses with any earlier copy, and every put after finds
// it put. The run is announced held, not paused, and goes on running.
//
// Mutations: give up a claim whose publish failed; publish under a fresh id;
// publish on a put already made; park the run on its put; anchor replies at
// the finishing engine's clock rather than the claim's.
func TestAHeldRunsQuestionIsPutOnceAcrossAFailedPublish(t *testing.T) {
	t.Parallel()
	rig := heldAsking(t)
	launch := rig.get("t1").LaunchID
	rig.failPublishes(errors.New("the broker is away"))
	if err := rig.coordinator.PutHeld(t.Context(), "t1", launch); err == nil {
		t.Fatal("a put whose publish failed said nothing")
	}
	rig.failPublishes(nil)
	claimedAt := rig.get("t1").JobHold().PutAt.Shown()
	rig.coordinator.now = func() time.Time { return claimedAt.Add(time.Hour) } // another engine finishes it
	for range 2 {
		if err := rig.coordinator.PutHeld(t.Context(), "t1", launch); err != nil {
			t.Fatalf("PutHeld: %v", err)
		}
	}
	held := rig.heldQuestions()
	if len(held) != 1 || held[0].Data.(*types.ExecutorAsked).Question != whichBranch().Question {
		t.Fatalf("put %d questions, want the question once", len(held))
	}
	if want := heldPutEventID("t1", launch, rig.get("t1").JobHold().AskedAt); held[0].ID != want {
		t.Errorf("the put was published as %v, want the question's own id %v", held[0].ID, want)
	}
	if got := rig.get("t1"); got.Status != StatusRunning || !got.JobHold().Put || !got.QuestionWaits() {
		t.Errorf("the put left the run %q, put %v; want it running with its question waiting", got.Status,
			got.JobHold().Put)
	}
	if got := rig.get("t1").AskedAt; !got.Equal(claimedAt) {
		t.Errorf("replies are taken from %v, want the claim's instant %v", got, claimedAt)
	}
}

// AN ANSWER TO A HELD RUN IS ITS AGENT'S NEXT TURN, NEVER A RESUME: recorded
// with the run running, spending the reply, and said by the hold once its box
// rests, under a number of its own, said again while the box reports an older
// one (a restart between the say and the take), and taken once the box reports
// it, which closes the question.
//
// Mutations: resume the run on it; never say it, or say it under a new number
// each time; close the question at the record.
func TestAnAnswerToAHeldRunIsItsAgentsNextTurn(t *testing.T) {
	t.Parallel()
	rig := heldAsking(t)
	launch := rig.get("t1").LaunchID
	if err := rig.coordinator.PutHeld(t.Context(), "t1", launch); err != nil {
		t.Fatalf("PutHeld: %v", err)
	}
	if d, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe", chatReply(answerOnTheDM, "use main", nil)); err != nil ||
		d != AnswerConsumed {
		t.Fatalf("the reply = %q, %v, want it the held run's answer", d, err)
	}
	if got := rig.get("t1"); got.Status != StatusRunning || !got.JobHold().Answered || got.Question == "" ||
		len(rig.resumer.calls()) != 0 {
		t.Fatalf("the answer left the run %q, answered %v, question %q, resumed %d times; want it running with "+
			"the answer to say", got.Status, got.JobHold().Answered, got.Question, len(rig.resumer.calls()))
	}
	if first := rig.stepped(atRest(0, subWork)); first.Why != WhyUnchosen {
		t.Fatalf("with the earlier note untaken the hold answered %+v, want that note again first", first)
	}
	said := rig.stepped(atRest(1, subWork))
	if said.Do != HoldSay || said.Why != WhyAnswered || said.Said != 2 {
		t.Fatalf("at rest the hold answered %+v, want the answer said as note 2", said)
	}
	if again := rig.stepped(atRest(said.Said-1, subWork)); again.Do != HoldSay || again.Why != WhyAnswered ||
		again.Said != said.Said {
		t.Errorf("a box reporting an older note was answered %+v, want the answer again as note %d", again, said.Said)
	}
	rig.stepped(atRest(said.Said, subWork))
	if got := rig.get("t1"); got.Question != "" || got.Answer == nil || !got.Answer.Taken() || got.QuestionWaits() {
		t.Errorf("the answer taken left question %q, answer %+v; want the question closed", got.Question, got.Answer)
	}
}

// A HELD RUN THAT ENDS WITH ITS ANSWER RECORDED IS RESUMED ONCE, AND WITH THE
// ANSWER ONLY WHERE ITS AGENT NEVER HAD IT: never both a note and a resume
// carrying it. What says it had it is the box's record of the notes its agent
// was given, read as the job is collected, or the run's own stream; an answer
// never said, or said and never given, resumes the run with it.
//
// Mutations: resume with an answer the box records given; finish a run whose
// answer it never had; resume twice.
func TestAHeldRunsAnswerIsResumedOnlyWhereItsAgentNeverHadIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name          string
		say           bool
		given, stream int
		resumed       bool
	}{
		{"never said", false, 0, 0, true},
		{"said and never given", true, 0, 0, true},
		{"given, as the box recorded", true, 1, 0, false},
		{"given, as the run's stream said", true, 0, 1, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := heldAsking(t)
			launch := rig.get("t1").LaunchID
			if err := rig.coordinator.PutHeld(t.Context(), "t1", launch); err != nil {
				t.Fatalf("PutHeld: %v", err)
			}
			if d, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe",
				chatReply(answerOnTheDM, "use main", nil)); err != nil || d != AnswerConsumed {
				t.Fatalf("the reply = %q, %v", d, err)
			}
			said := 0
			if c.say {
				said = rig.stepped(atRest(1, subWork)).Said
			}
			given := func(n int) int {
				if n > 0 {
					return said
				}
				return 0
			}
			rig.runner.Tries = func() (HoldTries, error) { return HoldTries{Given: given(c.given)}, nil }
			rig.runner.PollFunc = nil
			rig.runner.Finish(Result{Text: "surveyed", Success: true, HoldSaid: given(c.stream)})
			payload, ev := rig.completion("t1")
			if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
			rig.fireRetries()
			calls := rig.resumer.calls()
			if len(calls) != 1 {
				t.Fatalf("resumed %d times, want once", len(calls))
			}
			if answered := askedOf(calls[0]).Answer == "use main"; answered != c.resumed {
				t.Errorf("the run was resumed %+v, want the answer carried: %v", askedOf(calls[0]), c.resumed)
			}
		})
	}
}

// A HELD RUN THAT ASKED IS NOT ENDED FOR ITS QUESTION ONCE THE QUESTION IS PUT:
// the person has it, and the run goes on for its work, parked by the hold once
// nothing runs. Nor is its box read for when it rested, which decides nothing.
//
// Mutations: end it for the question whatever was put; read the box for it.
func TestAHeldRunWhoseQuestionWasPutIsNotEndedForIt(t *testing.T) {
	t.Parallel()
	rig := heldAsking(t)
	if err := rig.coordinator.PutHeld(t.Context(), "t1", rig.get("t1").LaunchID); err != nil {
		t.Fatalf("PutHeld: %v", err)
	}
	rig.runner.HoldAsks = true
	var reads atomic.Int32
	rig.runner.Tries = func() (HoldTries, error) {
		reads.Add(1)
		return HoldTries{Last: new(time.Second), TurnedAway: new(time.Second), Answered: 503, Rested: new(time.Second)}, nil
	}
	rig.now = rig.now.Add(time.Minute)
	if fired := rig.tick(); fired != 0 || rig.get("t1").Launch.EndedHeld != "" || reads.Load() != 0 {
		t.Errorf("fired %d, recorded %q, read the box %d times; want the run held on, its box unread", fired,
			rig.get("t1").Launch.EndedHeld, reads.Load())
	}
}

// A HELD RUN'S DEAD COLLECTION IS NOT REVIVED AS A RESUME: its answer was
// recorded while it ran and said to the agent as a note, so the claim that died
// was the job's collection, never a resume that owed the answer. Reaped as an
// abandoned tail, the run is never resumed with the answer again.
//
// Mutation: revive any claimed row with an untaken answer.
func TestAHeldRunsDeadCollectionIsNotRevivedAsAResume(t *testing.T) {
	t.Parallel()
	rig := heldAsking(t)
	launch := rig.get("t1").LaunchID
	if err := rig.coordinator.PutHeld(t.Context(), "t1", launch); err != nil {
		t.Fatalf("PutHeld: %v", err)
	}
	if d, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe",
		chatReply(answerOnTheDM, "use main", nil)); err != nil || d != AnswerConsumed {
		t.Fatalf("the reply = %q, %v", d, err)
	}
	rig.stepped(atRest(1, subWork))
	_, won, err := rig.pending.ClaimForResume(t.Context(), "t1", CompletionTail(launch), rigLease)
	if err != nil || !won {
		t.Fatalf("the dying node's collection claim = %v, %v", won, err)
	}
	rig.coordinator.Stop()
	next := reaper(t.Context(), t, rig, rig.pending, 2, nil)
	next.fireRetries()
	if got, found, err := rig.pending.Get(t.Context(), "t1"); err != nil || (found && got.Status == StatusAnswered) {
		t.Errorf("the dead collection was revived as answered (%v): %+v", err, got.Answer)
	}
	if calls := next.resumer.calls(); len(calls) != 0 {
		t.Errorf("the reaped run was resumed %+v", calls)
	}
}

// A REPLY BETWEEN THE HOLD'S STOP AND THE PARK IS THE QUESTION'S ANSWER: the
// hold ended for the put question with nothing left running, and until the
// job is collected the run still waits on the person, takes their reply as
// its answer, and is resumed on it once collected.
//
// Mutation: close the held answer's window when the hold ends for the question.
func TestAReplyBeforeAHeldRunParksIsItsAnswer(t *testing.T) {
	t.Parallel()
	rig := heldAsking(t)
	launch := rig.get("t1").LaunchID
	if err := rig.coordinator.PutHeld(t.Context(), "t1", launch); err != nil {
		t.Fatalf("PutHeld: %v", err)
	}
	if stop := rig.stepped(atRest(0)); stop.Do != HoldStop || stop.Why != WhyAsked {
		t.Fatalf("the hold with nothing running answered %+v, want it stopped for the question", stop)
	}
	if got := rig.get("t1"); !got.QuestionWaits() {
		t.Error("the run whose hold stopped for its put question no longer waits on the person")
	}
	if d, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe",
		chatReply(answerOnTheDM, "use main", nil)); err != nil || d != AnswerConsumed {
		t.Fatalf("the reply = %q, %v; want it the question's answer", d, err)
	}
	rig.runner.PollFunc = nil
	rig.runner.Finish(Result{Text: "surveyed", Success: true})
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	rig.fireRetries()
	if calls := rig.resumer.calls(); len(calls) != 1 || askedOf(calls[0]).Answer != "use main" {
		t.Fatalf("resumed %+v, want once with the answer", calls)
	}
}

// A HELD RUN'S ANSWER WHOSE RUN COULD NOT BE READ IS OFFERED AGAIN: whoever offers it
// has just read a run that waits on it, though the seat counts none that is parked.
// Called nobody's, it would reach the run as a message and leave the question open.
//
// Mutation: go by the seat's count of parked runs alone.
func TestAHeldRunsAnswerThatFindsNoListingIsOfferedAgain(t *testing.T) {
	t.Parallel()
	rig := heldAsking(t)
	if err := rig.coordinator.PutHeld(t.Context(), "t1", rig.get("t1").LaunchID); err != nil {
		t.Fatalf("PutHeld: %v", err)
	}
	reply := chatReply(answerOnTheDM, "use main", nil)
	rig.coordinator.pending = blindStore{PendingStore: rig.pending, err: errors.New("the store did not answer")}
	if d, err := rig.coordinator.AnswerHeldReply(t.Context(), "swe", reply); err == nil || d != AnswerDeferred {
		t.Errorf("with the runs unread the reply = %q, %v; want it deferred, saying why", d, err)
	}
	rig.coordinator.pending = rig.pending
	if d, err := rig.coordinator.AnswerHeldReply(t.Context(), "swe", reply); err != nil || d != AnswerConsumed {
		t.Errorf("offered again the reply = %q, %v; want it the question's answer", d, err)
	}
}

// A QUESTION PUT WHILE HELD OUTLIVES EVERY ENDING BUT ONE THAT SPENDS THE TURN:
// a box gone silent, a script past its harness, or an end no record explains
// ends the job and the run parks on the question the person already has, as a
// job that finishes does; a put only claimed is finished under its own id, as
// its announcement may be out. The turn cap and the deadline spend the turn, so
// the report says the put question is withdrawn and the turn resumes carrying none.
//
// Mutations: drop a put question at every engine ending; park one at the cap or
// deadline, or lose that end in a host's reply; drop one an unexplained end ended,
// or read it as the deadline's before it passed or once read; keep only a put
// marked; leave the withdrawal out of the report or the mark off the row; announce
// it again, or afresh, at the park.
func TestAQuestionPutWhileHeldOutlivesAnEndingThatCanParkIt(t *testing.T) {
	t.Parallel()
	past := func(r *PendingRun) {
		r.Deadline = fleettime.StoredDeadline(time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC))
	}
	elsewhere := func(r *PendingRun) { r.LaunchNode = "node-b" }
	elsewhereBeforeItsDeadline := func(r *PendingRun) {
		elsewhere(r)
		r.Deadline = fleettime.StoredDeadline(time.Date(2999, 1, 1, 0, 0, 0, 0, time.UTC))
	}
	elsewhereJustBeforeItsDeadline := func(r *PendingRun) {
		elsewhere(r)
		r.Deadline = fleettime.StoredDeadline(time.Date(2026, 8, 23, 12, 0, 30, 0, time.UTC))
	}
	silent := func(rig *coordRig, launch string) (bool, error) {
		return rig.pending.MarkEndedHeld(rig.t.Context(), "t1", launch, HeldSilent, 0)
	}
	capped := func(rig *coordRig, launch string) (bool, error) {
		return rig.pending.MarkEndedAtTurnCap(rig.t.Context(), "t1", launch)
	}
	finished := func(*coordRig, string) (bool, error) { return true, nil }
	for _, c := range []struct {
		name      string
		edit      func(*PendingRun)
		end       func(rig *coordRig, launch string) (bool, error)
		claimOnly bool // the put claimed, its mark never landed
		working   bool // the job still works when it is collected
		host      bool // the box's host says it ended the job
		passes    bool // the turn's deadline passes as the box is read
		realHost  bool // the box's host reads it, its reply crossing as JSON
		parks     bool
	}{
		{name: "its job finishing", end: finished, parks: true},
		{name: "a box gone silent", end: silent, parks: true},
		{name: "a box gone silent, its put only claimed", end: silent, claimOnly: true, parks: true},
		{name: "an end no record explains", edit: elsewhere, end: finished, host: true, parks: true},
		{name: "an end no record explains, before its turn's deadline", edit: elsewhereBeforeItsDeadline,
			end: finished, host: true, parks: true},
		{name: "an end no record explains, its deadline passing as its box is read",
			edit: elsewhereJustBeforeItsDeadline, end: finished, host: true, passes: true, parks: true},
		{name: "its turn cap", end: capped},
		{name: "its turn cap, its put only claimed", end: capped, claimOnly: true},
		{name: "its turn's deadline", edit: past, end: finished, working: true},
		{name: "its turn's deadline, read on its box's host", edit: func(r *PendingRun) { past(r); elsewhere(r) },
			end: finished, working: true, realHost: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			edit := c.edit
			if edit == nil {
				edit = func(*PendingRun) {}
			}
			rig := heldAskingWith(t, edit)
			if c.host {
				var host BoxReader = endedElsewhere{Result{Text: "halfway through"}}
				if c.passes {
					host = readingThen{host, func() { rig.now = rig.now.Add(2 * time.Minute) }}
				}
				rig.onNode(t, "node-a", host, nil)
			}
			if c.realHost {
				rig.onNode(t, "node-a", hostAnswers{host: rig.hostOn(t, "node-b", rig.pending)}, nil)
			}
			launch := rig.get("t1").LaunchID
			if c.claimOnly {
				if found, err := rig.pending.ClaimPut(t.Context(), "t1", launch); err != nil || found != HeldPutClaimed {
					t.Fatalf("ClaimPut = %v, %v", found, err)
				}
			} else if err := rig.coordinator.PutHeld(t.Context(), "t1", launch); err != nil {
				t.Fatalf("PutHeld: %v", err)
			}
			put := rig.get("t1")
			if ok, err := c.end(rig, launch); err != nil || !ok {
				t.Fatalf("ending the job = %v, %v", ok, err)
			}
			if !c.working {
				rig.runner.PollFunc = nil
			}
			// THE ROW AS THE RESUMED TURN FINDS IT, before the turn's end takes it.
			var stored atomic.Pointer[PendingRun]
			rig.resumer.during = func(ctx context.Context, _ PendingRun) {
				row := rig.getIn(ctx, "t1")
				stored.Store(&row)
			}
			rig.runner.Finish(Result{Text: "halfway through"})
			payload, ev := rig.completion("t1")
			if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
			rig.fireRetries()
			calls := rig.resumer.calls()
			if c.parks {
				if got := rig.get("t1"); len(calls) != 0 || got.Status != StatusAwaiting || got.Question == "" {
					t.Errorf("resumed %d times, the run %q asking %q; want it parked on its put question",
						len(calls), got.Status, got.Question)
				}
				want := heldPutEventID("t1", launch, rig.get("t1").JobHold().AskedAt)
				if asked := rig.heldQuestions(); len(asked) != 1 || asked[0].ID != want || len(rig.questions()) != 1 {
					t.Errorf("announced %d held (%v), %d in all; want the question once, under its put's id %v",
						len(asked), asked, len(rig.questions()), want)
				}
				return
			}
			if len(calls) != 1 || calls[0].Run.Question != "" ||
				!strings.Contains(calls[0].Answer, "It had asked: which branch? (put to a person while the run "+
					"was held, and withdrawn as it ended)") {
				t.Fatalf("resumed %+v; want the turn back once, the put question said withdrawn", calls)
			}
			// THE STORED ROW, never the copy the resume was handed: a relaunch
			// reads it, and one still asking reads the withdrawn job as answered.
			if got := stored.Load(); got == nil {
				t.Error("the resumed turn never read its row")
			} else if got.Question != "" || got.QuestionWaits() || got.JobHold().Withdrawn != "which branch?" ||
				got.Launch.EndedAtDeadline != (c.edit != nil) {
				t.Errorf("the row kept question %q, hold %+v, deadline end %v; want it cleared and marked "+
					"withdrawn by the collection that withdrew it, a deadline's end with it",
					got.Question, got.JobHold(), got.Launch.EndedAtDeadline)
			}
			want := withdrawnRecord(put)
			if gone := rig.withdrawals(); len(gone) != 1 || gone[0].ID != want.id || !gone[0].Timestamp.Equal(want.at) {
				t.Errorf("announced %d withdrawals (%v); want the question withdrawn once to the person, as %v at %v",
					len(gone), gone, want.id, want.at)
			}
		})
	}
}

// readingThen is a box host whose read of a box lasts until then has happened.
type readingThen struct {
	BoxReader
	then func()
}

func (h readingThen) ReadBox(ctx context.Context, run PendingRun, read BoxRead) (Result, bool, error) {
	result, ended, err := h.BoxReader.ReadBox(ctx, run, read)
	h.then()
	return result, ended, err
}

// withdrawals is every `executor_answered` the rig published as withdrawn.
func (r *coordRig) withdrawals() []*events.Event {
	r.queue.mu.Lock()
	defer r.queue.mu.Unlock()
	var out []*events.Event
	for _, p := range r.queue.published {
		if a, ok := p.event.Data.(*types.ExecutorAnswered); ok && a.Outcome == types.AnswerWithdrawn {
			out = append(out, p.event)
		}
	}
	return out
}

// answeredEvents is every `executor_answered` the rig published as resumed.
func (r *coordRig) answeredEvents() []*events.Event {
	r.queue.mu.Lock()
	defer r.queue.mu.Unlock()
	var out []*events.Event
	for _, p := range r.queue.published {
		if a, ok := p.event.Data.(*types.ExecutorAnswered); ok && a.Outcome == types.AnswerResumed {
			out = append(out, p.event)
		}
	}
	return out
}

// A HELD RUN'S ANSWER IS ANNOUNCED AT ITS RECORD AND OWES NO RESUME, by chat
// and by turn alike: the hold hands it to the agent, so no resume of the run
// is queued, and the person's answered decision is on the record at once. A run
// that then parks on it before its agent had it is resumed with it, under the
// same record.
//
// Mutations: queue a resume for a held answer, by either route; announce it
// only when a resume takes it; announce its resume as a second record.
func TestAHeldAnswerIsAnnouncedAtItsRecordAndOwesNoResume(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"chat", "turn"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			rig := heldAsking(t)
			launch := rig.get("t1").LaunchID
			if err := rig.coordinator.PutHeld(t.Context(), "t1", launch); err != nil {
				t.Fatalf("PutHeld: %v", err)
			}
			var d AnswerDisposition
			var err error
			if route == "chat" {
				d, err = rig.coordinator.TryResumeFromAnswer(t.Context(), "swe", chatReply(answerOnTheDM, "use main", nil))
			} else {
				given, ev := givenAgainst(t, rig, "t1")
				d, err = rig.coordinator.AnswerByTurn(t.Context(), given, ev)
			}
			if err != nil || d != AnswerConsumed {
				t.Fatalf("the answer = %q, %v", d, err)
			}
			if rig.coordinator.owes("t1") {
				t.Error("a held answer queued a resume of a run that is still running")
			}
			if got := rig.answeredEvents(); len(got) != 1 {
				t.Fatalf("announced %d answers, want the held answer once at its record", len(got))
			}
			rig.runner.PollFunc = nil
			rig.runner.Finish(Result{Text: "surveyed", Success: true})
			payload, ev := rig.completion("t1")
			if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
			rig.fireRetries()
			if calls := rig.resumer.calls(); len(calls) != 1 {
				t.Fatalf("resumed %d times, want once with the answer its agent never had", len(calls))
			}
			got := rig.answeredEvents()
			for _, e := range got[1:] {
				if e.ID != got[0].ID || !e.Timestamp.Equal(got[0].Timestamp) {
					t.Errorf("the resume announced %v at %v beside the record's %v at %v, want one record",
						e.ID, e.Timestamp, got[0].ID, got[0].Timestamp)
				}
			}
		})
	}
}

// A HELD ANSWER ITS AGENT TOOK IS ANNOUNCED AGAIN AT ITS COLLECTION, under the
// identity of its record, so the person's answered decision is on the record
// even where the announcement at the record did not land, and one row where it
// did.
//
// Mutations: announce nothing at the collection; announce it under a fresh id
// or instant.
func TestAHeldAnswerTakenIsAnnouncedAgainAtItsCollection(t *testing.T) {
	t.Parallel()
	for _, lost := range []bool{true, false} {
		t.Run(map[bool]string{true: "its record's announcement lost", false: "announced at its record"}[lost],
			func(t *testing.T) {
				t.Parallel()
				rig := heldAsking(t)
				launch := rig.get("t1").LaunchID
				if err := rig.coordinator.PutHeld(t.Context(), "t1", launch); err != nil {
					t.Fatalf("PutHeld: %v", err)
				}
				if lost {
					rig.failPublishes(errors.New("the broker is away"))
				}
				if d, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe",
					chatReply(answerOnTheDM, "use main", nil)); err != nil || d != AnswerConsumed {
					t.Fatalf("the reply = %q, %v", d, err)
				}
				rig.failPublishes(nil)
				want := heldAnswerRecord(rig.get("t1"))
				said := rig.stepped(atRest(1, subWork)).Said
				rig.runner.Tries = func() (HoldTries, error) { return HoldTries{Given: said}, nil }
				rig.runner.PollFunc = nil
				rig.runner.Finish(Result{Text: "surveyed", Success: true})
				payload, ev := rig.completion("t1")
				if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
					t.Fatalf("OnCompleted: %v", err)
				}
				rig.fireRetries()
				got := rig.answeredEvents()
				if len(got) == 0 {
					t.Fatal("the answer its agent took was never announced")
				}
				for _, e := range got {
					if e.ID != want.id || !e.Timestamp.Equal(want.at) {
						t.Errorf("announced %v at %v, want the record's %v at %v", e.ID, e.Timestamp, want.id, want.at)
					}
				}
				if want := map[bool]int{true: 1, false: 2}[lost]; len(got) != want {
					t.Errorf("published %d announcements, want %d (at its record, and again at its collection)",
						len(got), want)
				}
			})
	}
}

// A QUESTION ASKED IN THE TURN A HELD ANSWER GAVE IS PUT AS A QUESTION OF ITS
// OWN: put, answered, said, then asked again and put again, the person is
// announced two questions under two ids, so the second is never collapsed into
// the first.
//
// Mutations: key the put's id by the job alone; refuse the second question;
// leave the second unput.
func TestASecondHeldQuestionIsPutUnderItsOwnID(t *testing.T) {
	t.Parallel()
	rig := heldAsking(t)
	launch := rig.get("t1").LaunchID
	if err := rig.coordinator.PutHeld(t.Context(), "t1", launch); err != nil {
		t.Fatalf("PutHeld: %v", err)
	}
	if d, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe",
		chatReply(answerOnTheDM, "use main", nil)); err != nil || d != AnswerConsumed {
		t.Fatalf("the reply = %q, %v", d, err)
	}
	if said := rig.stepped(atRest(1, subWork)); said.Do != HoldSay {
		t.Fatalf("the answer was not said: %+v", said)
	}
	rig.now = rig.now.Add(time.Minute)
	rig.ask("t1", whichBranch())
	if h := rig.get("t1").JobHold(); !h.ToPut() {
		t.Fatalf("the second question is not to put: %+v", h)
	}
	if err := rig.coordinator.PutHeld(t.Context(), "t1", launch); err != nil {
		t.Fatalf("PutHeld: %v", err)
	}
	held := rig.heldQuestions()
	if len(held) != 2 || held[0].ID == held[1].ID {
		ids := make([]string, len(held))
		for i, e := range held {
			ids[i] = e.ID.String()
		}
		t.Errorf("announced held questions %v, want two under ids of their own", ids)
	}
}

// A WITHDRAWAL IS DECIDED ON THE ROW, THEN ANNOUNCED: a collection whose
// announcement the queue did not take hands its claim back, and the next,
// finding the question marked withdrawn, announces it once under the same
// identity and names it in the run's report; one whose write did not land
// announces nothing, so nobody is told a question still waiting is withdrawn.
// A deadline's end whose own record did not land is written with the mark, or a
// retry finding the job over would read no end; a retry reading none (the job
// recorded since as finished by itself) still announces the mark.
//
// Mutations: announce before the write; drop a failed publish; leave the retry
// nothing to announce or name once the mark is down; write no deadline's end
// with the mark; announce a mark only at an end.
func TestAWithdrawalIsAnnouncedOnceItIsDecided(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		write    bool // the withdrawal's write fails, not its publish
		deadline bool // the deadline ended it, its record refused
		finished bool // at its deadline, the retry finds the job finished by itself
	}{
		{name: "the publish"},
		{name: "the write", write: true},
		{name: "the publish, at a deadline whose record did not land", deadline: true},
		{name: "the publish at a deadline, its retry finding a job that finished itself", finished: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			edit := func(*PendingRun) {}
			if c.deadline || c.finished {
				edit = func(r *PendingRun) {
					r.Deadline = fleettime.StoredDeadline(time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC))
				}
			}
			rig := heldAskingWith(t, edit)
			launch := rig.get("t1").LaunchID
			if err := rig.coordinator.PutHeld(t.Context(), "t1", launch); err != nil {
				t.Fatalf("PutHeld: %v", err)
			}
			put := rig.get("t1")
			if !c.deadline && !c.finished {
				if ok, err := rig.pending.MarkEndedAtTurnCap(t.Context(), "t1", launch); err != nil || !ok {
					t.Fatalf("MarkEndedAtTurnCap = %v, %v", ok, err)
				}
				rig.runner.PollFunc = nil
			}
			rig.runner.Finish(Result{Text: "halfway through"})
			store := &refusingStore{inner: rig.coordinator.pending}
			rig.coordinator.pending = store
			switch {
			case c.write:
				store.refuse = []string{"WithdrawQuestion"}
			case c.deadline:
				store.refuse = []string{"MarkEndedAtDeadline"}
				rig.failPublishes(errors.New("the stream did not answer"))
			default:
				rig.failPublishes(errors.New("the stream did not answer"))
			}
			payload, ev := rig.completion("t1")
			if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
				t.Logf("OnCompleted: %v", err)
			}
			row := rig.get("t1")
			if gone := rig.withdrawals(); len(gone) != 0 || row.Status != StatusRunning ||
				row.Launch.CollectFailures != 0 || (row.JobHold().Withdrawn != "") == c.write ||
				row.Launch.EndedAtDeadline != (c.deadline || c.finished) {
				t.Fatalf("announced %d withdrawals, the run %q with hold %+v after %d counted failures, deadline "+
					"end %v; want none out, the claim handed back uncounted, and the question marked withdrawn, "+
					"with a deadline's end, only where the write landed", len(gone), row.Status, row.JobHold(),
					row.Launch.CollectFailures, row.Launch.EndedAtDeadline)
			}
			rig.runner.PollFunc = nil
			if c.finished {
				if ok, err := rig.pending.MarkEndedPastHarness(t.Context(), "t1", launch); err != nil || !ok {
					t.Fatalf("MarkEndedPastHarness = %v, %v", ok, err)
				}
				rig.runner.Finish(Result{Text: "halfway through", ScriptFinished: true})
			}
			rig.failPublishes(nil)
			store.mu.Lock()
			store.refuse = nil
			store.mu.Unlock()
			if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
				t.Fatalf("OnCompleted again: %v", err)
			}
			rig.fireRetries()
			want := withdrawnRecord(put)
			if gone := rig.withdrawals(); len(gone) != 1 || gone[0].ID != want.id || !gone[0].Timestamp.Equal(want.at) {
				t.Errorf("announced %d withdrawals (%v); want one, as %v at %v", len(gone), gone, want.id, want.at)
			}
			if calls := rig.resumer.calls(); len(calls) != 1 || !strings.Contains(calls[0].Answer,
				"It had asked: which branch? (put to a person while the run was held, and withdrawn as it ended)") {
				t.Errorf("resumed %+v; want the turn back once, the put question said withdrawn", calls)
			}
		})
	}
}

// A QUESTION MARKED WITHDRAWN IS NEVER KEPT, at whatever end a retried
// collection reads, and its report still names it withdrawn: the mark is the
// decision, so no park waits on a question its person was told is withdrawn.
//
// Mutation: keep a marked put question at an end that does not spend the turn;
// name nothing once the row's question is cleared.
func TestAQuestionMarkedWithdrawnIsNeverKept(t *testing.T) {
	t.Parallel()
	at := coord.StoredOn[coord.InRuns](time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	run := PendingRun{TurnID: "t1", LaunchID: "job-1",
		Hold: &RunHold{Launch: "job-1", AskedAt: at, PutAt: at, Put: true, Withdrawn: "which branch?"}}
	for _, end := range []engineEnd{endNone, endTurnCap, endHeld, endPastHarness, endUnexplained, endDeadline} {
		if keepsQuestion(run, end) {
			t.Errorf("a question marked withdrawn was kept at the end %q", end)
		}
		if got, want := askedSaid(run, end), "which branch? (put to a person while the run was held, and "+
			"withdrawn as it ended)"; got != want {
			t.Errorf("at the end %q the report names %q, want %q", end, got, want)
		}
	}
}

// takeWatch is a store that calls before as a held answer's take is asked.
type takeWatch struct {
	PendingStore
	before func()
}

func (s takeWatch) TakeHeldAnswer(ctx context.Context, turnID, launch string, fence Fence) (bool, error) {
	s.before()
	return s.PendingStore.TakeHeldAnswer(ctx, turnID, launch, fence)
}

// A HELD ANSWER IS ON THE PERSON'S RECORD BEFORE ITS TAKE IS WRITTEN: a retry
// finds a taken answer and announces nothing, so a node that died once the take
// landed would leave an announcement lost at the record lost for good. One whose
// announcement the queue did not take writes no take and hands its claim back.
//
// Mutations: announce after the take; take on a failed announcement.
func TestAHeldAnswerIsAnnouncedBeforeItsTake(t *testing.T) {
	t.Parallel()
	rig := heldAsking(t)
	if err := rig.coordinator.PutHeld(t.Context(), "t1", rig.get("t1").LaunchID); err != nil {
		t.Fatalf("PutHeld: %v", err)
	}
	rig.failPublishes(errors.New("the broker is away"))
	if d, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe",
		chatReply(answerOnTheDM, "use main", nil)); err != nil || d != AnswerConsumed {
		t.Fatalf("the reply = %q, %v", d, err)
	}
	said := rig.stepped(atRest(1, subWork)).Said
	rig.runner.Tries = func() (HoldTries, error) { return HoldTries{Given: said}, nil }
	rig.runner.PollFunc = nil
	rig.runner.Finish(Result{Text: "surveyed", Success: true})
	var atTake atomic.Int32
	atTake.Store(-1)
	rig.coordinator.pending = takeWatch{PendingStore: rig.coordinator.pending,
		before: func() { atTake.Store(int32(len(rig.answeredEvents()))) }}
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Logf("OnCompleted: %v", err)
	}
	if row := rig.get("t1"); atTake.Load() != -1 || row.JobHold().AnswerTaken || row.Status != StatusRunning {
		t.Fatalf("the take was asked with the announcement unsent (the run %q, hold %+v); want no take and "+
			"the claim handed back", row.Status, row.JobHold())
	}
	rig.failPublishes(nil)
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted again: %v", err)
	}
	rig.fireRetries()
	if n := atTake.Load(); n != 1 {
		t.Errorf("the take was asked with %d announcements out, want the answer's one record first", n)
	}
	if got := rig.answeredEvents(); len(got) != 1 {
		t.Errorf("published %d announcements of the answer, want one", len(got))
	}
}

// A HELD ANSWER'S AUTHOR IS NAMED AT ITS TAKE WHERE ITS SEAL DOES NOT OPEN: an
// answer by turn whose announcement at its record was lost is announced at its
// collection as its delivery names who gave it, a seat or a person, and the
// option chosen, never as a chat reply's sender nor with the words only the
// seal holds redacted.
//
// Mutation: name nobody where the seal does not open; name the answer by turn's
// author as a chat reply's would be; force its kind to a person's; drop its choice.
func TestAHeldAnswerByTurnNamesItsAuthorWhereItsSealDoesNotOpen(t *testing.T) {
	t.Parallel()
	rig := heldAsking(t)
	if err := rig.coordinator.PutHeld(t.Context(), "t1", rig.get("t1").LaunchID); err != nil {
		t.Fatalf("PutHeld: %v", err)
	}
	rig.failPublishes(errors.New("the broker is away"))
	given, _ := givenAgainst(t, rig, "t1")
	given.AnsweredBy, given.AnsweredByKind, given.OperatorID, given.Choice = "lead", "agent", "", "release-2"
	ev := events.New(given, events.TraceContext{})
	if d, err := rig.coordinator.AnswerByTurn(t.Context(), given, ev); err != nil || d != AnswerConsumed {
		t.Fatalf("AnswerByTurn = %q, %v", d, err)
	}
	rig.failPublishes(nil)
	said := rig.stepped(atRest(1, subWork)).Said
	rig.runner.Tries = func() (HoldTries, error) { return HoldTries{Given: said}, nil }
	rig.runner.PollFunc = nil
	rig.runner.Finish(Result{Text: "surveyed", Success: true})
	elsewhere, err := NewAnswerSeal(recordseal.OneKey(rigAnswerKey, "another fleet's key material"))
	if err != nil {
		t.Fatal(err)
	}
	rig.coordinator.answers = elsewhere
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	rig.fireRetries()
	got := rig.answeredEvents()
	if len(got) != 1 {
		t.Fatalf("published %d announcements of the answer, want one", len(got))
	}
	a := got[0].Data.(*types.ExecutorAnswered)
	if a.Via != types.AnswerViaOperator || a.AnsweredBy != given.AnsweredBy ||
		a.AnsweredByKind != given.AnsweredByKind || a.Choice != given.Choice || a.Answer != "" {
		t.Errorf("announced via %q by %q (%q) choosing %q, saying %q; want the delivery's author %q (%q) by "+
			"turn choosing %q, and no words", a.Via, a.AnsweredBy, a.AnsweredByKind, a.Choice, a.Answer,
			given.AnsweredBy, given.AnsweredByKind, given.Choice)
	}
}

// A HELD ANSWER IS ANNOUNCED WHERE ITS RUN ENDS AT ITS DEADLINE: no resume
// follows that completion, so an answer its agent took, whose announcement at
// its record was lost, is announced there, under its record's identity.
//
// Mutation: take a held answer at the deadline's completion without announcing
// it, or take nothing there.
func TestAHeldAnswerIsAnnouncedWhereItsRunEndsAtItsDeadline(t *testing.T) {
	t.Parallel()
	rig := heldAsking(t)
	if err := rig.coordinator.PutHeld(t.Context(), "t1", rig.get("t1").LaunchID); err != nil {
		t.Fatalf("PutHeld: %v", err)
	}
	rig.failPublishes(errors.New("the broker is away"))
	if d, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe",
		chatReply(answerOnTheDM, "use main", nil)); err != nil || d != AnswerConsumed {
		t.Fatalf("the reply = %q, %v", d, err)
	}
	rig.failPublishes(nil)
	want := heldAnswerRecord(rig.get("t1"))
	said := rig.stepped(atRest(1, subWork)).Said
	rig.runner.Tries = func() (HoldTries, error) { return HoldTries{Given: said}, nil }
	rig.runner.PollFunc = nil
	rig.runner.Finish(Result{Text: "surveyed", Success: true})
	payload, _ := rig.completion("t1")
	if err := rig.coordinator.completeAtDeadline(t.Context(), payload, rigLease,
		"the seat's model is at its usage limit"); err != nil {
		t.Fatalf("the completion at the deadline = %v", err)
	}
	if failed := rig.failures(); len(failed) != 1 || failed[0].Reason != types.ExecutorFailureDeadline {
		t.Fatalf("announced %+v; want the run ended once at its deadline", failed)
	}
	if got := rig.answeredEvents(); len(got) != 1 || got[0].ID != want.id || !got[0].Timestamp.Equal(want.at) {
		t.Errorf("announced %d answers (%v); want the one its agent took, as %v at %v", len(got), got,
			want.id, want.at)
	}
}

// A WITHDRAWAL IS ANNOUNCED AS ITS ROW ENDS, whatever ends it: a question a
// collection marked withdrawn, whose announcement the queue did not take, is
// said withdrawn by the stop or the loss that takes the row before any
// collection retries, so the person's history holds the decided fact. One the
// queue refuses at the ending holds the ending until its retry lands.
//
// Mutation: announce a marked withdrawal only from a collection, or only at a
// stop; let the ending go on past a withdrawal the queue refused.
func TestAWithdrawalIsAnnouncedAsItsRowEnds(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		loss    bool
		refused bool // the queue refuses the withdrawal at the ending's first attempt
	}{
		{name: "a stop"},
		{name: "a loss", loss: true},
		{name: "a stop, the withdrawal refused at first", refused: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := heldAsking(t)
			launch := rig.get("t1").LaunchID
			if err := rig.coordinator.PutHeld(t.Context(), "t1", launch); err != nil {
				t.Fatalf("PutHeld: %v", err)
			}
			put := rig.get("t1")
			if ok, err := rig.pending.MarkEndedAtTurnCap(t.Context(), "t1", launch); err != nil || !ok {
				t.Fatalf("MarkEndedAtTurnCap = %v, %v", ok, err)
			}
			rig.runner.PollFunc = nil
			rig.runner.Finish(Result{Text: "halfway through"})
			rig.failPublishes(errors.New("the stream did not answer"))
			payload, ev := rig.completion("t1")
			if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
				t.Logf("OnCompleted: %v", err)
			}
			if row := rig.get("t1"); row.JobHold().Withdrawn == "" || len(rig.withdrawals()) != 0 {
				t.Fatalf("the premise: hold %+v, %d withdrawals out; want the question marked withdrawn, "+
					"unannounced", row.JobHold(), len(rig.withdrawals()))
			}
			rig.failPublishes(nil)
			if c.refused {
				rig.queue.mu.Lock()
				rig.queue.refuse = func(ev *events.Event) error {
					if a, ok := ev.Data.(*types.ExecutorAnswered); ok && a.Outcome == types.AnswerWithdrawn {
						return errors.New("the stream did not answer")
					}
					return nil
				}
				rig.queue.mu.Unlock()
			}
			if c.loss {
				if _, err := rig.coordinator.endRecord(t.Context(), rig.get("t1"), ending{
					fence: fenceOf(rig.get("t1")), whileIn: Active, launch: EveryLaunch, reclaim: true,
					note: &failureNote{reason: "engine_restarted", detail: "the engine that ran the job restarted"},
				}); err != nil {
					t.Logf("endRecord: %v", err)
				}
			} else {
				rig.stop(t)
			}
			rig.fireRetries()
			if c.refused {
				if _, found, _ := rig.pending.Get(t.Context(), "t1"); !found {
					t.Fatal("the run's row went with its withdrawal refused; want the ending held until it lands")
				}
				rig.queue.mu.Lock()
				rig.queue.refuse = nil
				rig.queue.mu.Unlock()
				rig.fireRetries()
			}
			if _, found, _ := rig.pending.Get(t.Context(), "t1"); found {
				t.Fatal("the ended run's row is still there")
			}
			want := withdrawnRecord(put)
			if gone := rig.withdrawals(); len(gone) != 1 || gone[0].ID != want.id || !gone[0].Timestamp.Equal(want.at) {
				t.Errorf("announced %d withdrawals (%v); want the question withdrawn once, as %v at %v",
					len(gone), gone, want.id, want.at)
			}
		})
	}
}
