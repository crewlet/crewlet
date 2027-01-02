package sandbox

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// A LOST RUN IS ANNOUNCED EXACTLY ONCE, whichever node finishes its ending and
// however often. The ending is DECIDED on the row first ([RecordedEnding]), its
// announcement goes out before the record is deleted, and every attempt that
// finishes it publishes the same event — the same id and instant, which is the
// event store's own key — so a node that stops between any two steps leaves its
// successor the ending to finish rather than a reason of its own to announce.
// It used to be announced only after the delete: a delete that landed and
// reported a failure, or a node that stopped between the two, left the loss
// announced by nobody, and a seat's next holder announced the run it reaped as
// abandoned whatever it had been decided on.

// announcement is one publish of a lost run's announcement on the events
// topic, with the identity the event store keys it on.
type announcement struct {
	id     string
	at     time.Time
	failed types.ExecutorFailed
}

// announcements is every publish of a lost run's announcement on the events
// topic, repeats included — the raw sequence, before any store collapses it.
func (r *coordRig) announcements() []announcement {
	r.queue.mu.Lock()
	defer r.queue.mu.Unlock()
	var out []announcement
	for _, p := range r.queue.published {
		payload, ok := p.event.Data.(*types.ExecutorFailed)
		if !ok || p.topic != topics.Event(payload.EventType()) {
			continue
		}
		out = append(out, announcement{id: p.event.ID.String(), at: p.event.Timestamp, failed: *payload})
	}
	return out
}

// announcedOnce asserts every announcement published is ONE event — one
// (event_time, event_id), which is what the event store and the fleet's reads
// collapse repeats on — for the reason given, and that at least one went out.
//
// ITS INSTANT IS THE ONE THE ENDING RECORDED: a holder dates the ending it
// decides off the rig's mint ([reaper]), which every case that asks this leaves
// where the decision found it, so every copy is held to that clock's reading,
// not only to the other copies. Held only to each other, copies stamped from each holder's own
// clock passed, since every holder's clock read the same frozen instant; a
// case whose ending a holder [reaper] builds announces moves the rig's clock
// off that holder's own before the decision ([coordRig.offTheHoldersClock]).
func announcedOnce(t *testing.T, rig *coordRig, reason string) []announcement {
	t.Helper()
	got := rig.announcements()
	if len(got) == 0 {
		t.Fatalf("the run was never announced lost, want it announced once as %q", reason)
	}
	decided := rig.now
	for _, a := range got {
		if a.id != got[0].id || !a.at.Equal(decided) {
			t.Fatalf("announced as %d events %+v, want one, at %s, the instant its ending was decided — "+
				"every attempt publishes the identity its ending recorded", len(got), got, decided)
		}
		if a.failed.Reason != reason {
			t.Fatalf("announced %q, want %q: the reason the ending was decided for", a.failed.Reason, reason)
		}
		// THE LAUNCH IT ENDED, on every copy: the live projection keys a
		// repeat by it, and a run's next launch is no repeat.
		if a.failed.LaunchID == "" || a.failed.LaunchID != got[0].failed.LaunchID {
			t.Fatalf("announced for launch %q (first copy %q), want every copy naming the one launch it ended",
				a.failed.LaunchID, got[0].failed.LaunchID)
		}
	}
	return got
}

// offTheHoldersClock moves the rig's clock — its mint's, which dates the
// ending a case is about to decide — a second past the instant on which every
// holder [reaper] builds keeps a clock of its own, so an announcement a holder
// stamped from its own clock carries another instant than its ending recorded
// ([announcedOnce]).
func (r *coordRig) offTheHoldersClock() { r.now = r.now.Add(time.Second) }

// deleteLandsThenFails deletes a run's record and then reports that it could
// not: the write landed and the store's answer was lost.
type deleteLandsThenFails struct{ PendingStore }

func (s deleteLandsThenFails) Finish(ctx context.Context, turnID, ending string) (PendingRun, bool, error) {
	if _, _, err := s.PendingStore.Finish(ctx, turnID, ending); err != nil {
		return PendingRun{}, false, err
	}
	return PendingRun{}, false, errRefusedCall
}

// A DELETE THAT LANDED AND REPORTED A FAILURE STILL LEAVES THE LOSS ANNOUNCED,
// once. The reap of a launch nobody finished deletes the record and is told the
// delete failed; the ending is kept, and its retry finds no record. Announced
// only after the delete, the run was announced by nobody: the attempt that would
// have made it found nothing left to end.
func TestAnEndingWhoseDeleteLandedAndFailedIsAnnouncedOnce(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launching("t1")
	rig.offTheHoldersClock()
	next := reaper(t.Context(), t, rig, deleteLandsThenFails{rig.pending}, 2, nil)
	rig.finished("t1")
	next.fireRetries()
	announcedOnce(t, rig, types.ExecutorFailureAbandoned)
	if got := rig.failures(); len(got) != 1 {
		t.Fatalf("announced %d losses, want one", len(got))
	}
}

// A RUN IS ANNOUNCED FOR THE REASON ITS ENDING WAS DECIDED ON, whichever node
// finishes it. A collect finds the box gone, so the node holding the seat
// decides to end the run as `collect_unreachable` — and the broker refuses the announcement, and
// the node stops before it can try again. The seat's next holder finds the
// ending decided on the row and finishes it: one announcement, for the reason it
// was decided on. It used to find a claim and reap it as an abandoned tail, so
// the run was announced lost for a reason it did not end for, and the reason it
// did end for was announced by nobody.
func TestAnEndingIsAnnouncedForItsOwnReasonByTheNodeThatFinishesIt(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.runner.Finish(Result{Success: true})
	// GONE, so the run is given up at once rather than its collection
	// retried ([Coordinator.collectFailed]).
	rig.runner.CollectErr = errBoxGoneMidRead
	rig.failPublishes(errors.New("the broker is unreachable"))
	rig.offTheHoldersClock()
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if got := rig.get("t1"); got.Ending == nil || got.Ending.Reason != types.ExecutorFailureCollect {
		t.Fatalf("the run's ending = %+v, want it decided as %q and kept for its retry",
			got.Ending, types.ExecutorFailureCollect)
	}
	rig.coordinator.Stop()
	rig.failPublishes(nil)

	reaper(t.Context(), t, rig, rig.pending, 2, nil)
	rig.finished("t1")
	announcedOnce(t, rig, types.ExecutorFailureCollect)
}

// AN ENDING FINISHED BY TWO NODES IS ONE EVENT. The reaping holder announces the
// loss and stops before its delete lands; the holder after it finishes the same
// ending and announces it again — under the SAME id and instant, so the event
// store, whose key that pair is, keeps one row, and the fleet's reads merge the
// two copies into one.
func TestAnEndingFinishedByTwoNodesIsOneEvent(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launching("t1")
	rig.offTheHoldersClock()
	first := reaper(t.Context(), t, rig, &finishUntil{refusingStore: &refusingStore{inner: rig.pending}}, 2, nil)
	if got := rig.get("t1"); got.Ending == nil {
		t.Fatal("the reap's ending is not on the row its delete could not take")
	}
	if n := len(rig.announcements()); n != 1 {
		t.Fatalf("the reaping holder published %d announcements, want one before its delete", n)
	}
	first.coordinator.Stop()

	reaper(t.Context(), t, rig, rig.pending, 3, nil)
	rig.finished("t1")
	if got := announcedOnce(t, rig, types.ExecutorFailureAbandoned); len(got) != 2 {
		t.Fatalf("published %d copies, want the second holder's repeat of the first's", len(got))
	}
}

// AN ANNOUNCEMENT THE BROKER REFUSED KEEPS THE ENDING, and the retry makes it:
// the record is not deleted until the loss is on the record, because a deleted
// row is read by nobody and the announcement is the only account of how the run
// ended.
func TestAnAnnouncementTheBrokerRefusedIsMadeByTheRetry(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launching("t1")
	rig.failPublishes(errors.New("the broker is unreachable"))
	rig.offTheHoldersClock()
	next := reaper(t.Context(), t, rig, rig.pending, 2, nil)
	if got := rig.get("t1"); got.Ending == nil {
		t.Fatal("the run's record was deleted before its loss was announced")
	}
	rig.failPublishes(nil)
	if next.fireRetries() != 1 {
		t.Fatal("nothing was scheduled to finish the ending its announcement held up")
	}
	rig.finished("t1")
	announcedOnce(t, rig, types.ExecutorFailureAbandoned)
}

// THE ANNOUNCEMENT GOES OUT WHILE THE RECORD STILL EXISTS, which is what lets a
// node that stops between the two leave the ending to be finished — and the
// announcement made again, as the same event — rather than lose it.
func TestAnEndingIsAnnouncedBeforeItsRecordIsDeleted(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launching("t1")
	var recordAtAnnouncement []bool
	rig.queue.mu.Lock()
	rig.queue.before = func() {
		_, found, err := rig.pending.Get(t.Context(), "t1")
		recordAtAnnouncement = append(recordAtAnnouncement, err == nil && found)
	}
	rig.queue.mu.Unlock()
	rig.offTheHoldersClock()
	reaper(t.Context(), t, rig, rig.pending, 2, nil)
	rig.finished("t1")
	announcedOnce(t, rig, types.ExecutorFailureAbandoned)
	if len(recordAtAnnouncement) == 0 || !recordAtAnnouncement[0] {
		t.Fatalf("the record was gone when the loss was announced (%v): a node stopped between "+
			"the two leaves the loss announced by nobody", recordAtAnnouncement)
	}
}

// AN ENDING DECIDED ON A RUN IN ANY STATUS IS FINISHED BY THE SEAT'S NEXT
// HOLDER, not only a claim's. A retirement decides to end a run parked on its
// question, and the broker refuses the announcement; the retirement's node stops.
// The seat's next holder finds the ending on a row that still reads as a parked
// question and finishes it — announced once, for the retirement's reason —
// rather than counting it as a question waiting on a person, which nothing would
// ever end again.
func TestAnEndingDecidedOnAParkedRunIsFinishedByTheNextHolder(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	parkOnAQuestion(t, rig)
	rig.failPublishes(errors.New("the broker is unreachable"))
	rig.offTheHoldersClock()
	if _, err := rig.coordinator.RetireSeat(t.Context(), sweSeat(), "swe", "retirement:1", 9); err == nil {
		t.Fatal("a retirement whose announcement was refused reported its runs ended")
	}
	if got := rig.get("t1"); got.Status != StatusAwaiting || got.Ending == nil {
		t.Fatalf("run %q with ending %+v, want a parked row with its ending decided", got.Status, got.Ending)
	}
	rig.coordinator.Stop()
	rig.failPublishes(nil)

	next := reaper(t.Context(), t, rig, rig.pending, 10, nil)
	rig.finished("t1")
	announcedOnce(t, rig, types.ExecutorFailureSeatRemoved)
	if _, awaits := next.coordinator.SeatRuns("swe"); awaits {
		t.Fatal("the next holder counted a run whose ending is decided as a question waiting on a person")
	}
}

// AN ENDING'S RECORDS ARE DATED OFF THE EVENT MINT, as the park's are, and WHEN IT WAS
// DECIDED IS THIS NODE'S OWN CLOCK, which every wait and age counted from it reads
// again: a node whose clock is off the fleet's would end them early or late by that.
//
// Mutation: date the records off the store's clock, or the decision off the mint → red.
func TestAnEndingIsDatedOffTheEventMint(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.mint = fleettime.New(func() time.Time { return rig.now.Add(5 * time.Second) }, nil).Started
	spies := watchStops(rig)
	rig.launch("t1")
	if got := rig.get("t1"); !got.ParkDated.IsZero() {
		t.Fatalf("the premise: the row says its turn parked at %s", got.ParkDated)
	}

	rig.stop(t)
	rig.fireRetries()
	closed := spies.closedTurns()
	if len(closed) != 1 {
		t.Fatalf("the stop closed %d turns, want one", len(closed))
	}
	if got, want := closed[0].Ending.Dated, rig.now.Add(5*time.Second); !got.Equal(want) {
		t.Errorf("the ending's records are dated %s, want the event mint's %s", got, want)
	}
	if got := closed[0].Ending.At; !got.Equal(rig.now) {
		t.Errorf("the ending was decided at %s, want this node's own clock, %s", got, rig.now)
	}
}

// AN ENDING AFTER A RESUME THAT BROKE IS DATED AFTER WHAT THAT RESUME LEFT ON THE
// RECORD: a segment that broke without ending its turn says the turn is parked, so
// the release of its claim puts that record's instant on the row, and a node whose
// clock is behind it still dates the ending later.
//
// Mutation: release the claim without the instant, and the ending is the older.
func TestAnEndingIsDatedAfterAResumeThatBroke(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.runner.Finish(Result{Success: true, Text: "done"})
	parked := rig.now.Add(time.Hour)
	rig.resumer.err, rig.resumer.failsInTurn, rig.resumer.parked =
		errors.New("the model did not answer"), true, parked

	payload, ev := rig.completion("t1")
	spentByAFailedResume(t, rig.coordinator.OnCompleted(t.Context(), payload, ev))
	if got := rig.get("t1"); got.Status != StatusRunning || !got.ParkDated.Equal(parked) {
		t.Fatalf("the run is %q and its turn's park dated %s, want it running and the park at %s",
			got.Status, got.ParkDated, parked)
	}
	decided, ok, err := rig.pending.DecideEnding(t.Context(), "t1", Decision{Dated: rig.now,
		License: License{WhileIn: Active, Launch: EveryLaunch}, Reason: "abandoned_tail"})
	//fixedwait:stated the instants the case gives its park and its ending
	if err != nil || !ok || !decided.Ending.Dated.After(parked) {
		t.Fatalf("the ending = %+v, %v, %v, want it dated after the park at %s", decided.Ending, ok, err, parked)
	}
}

// AND SO IS THE ENDING A BROKEN RESUME COMES TO AT ONCE, whose claim nothing releases:
// past the turn's deadline the coordinator ends the run itself, and that record's
// instant is on no row, only with the attempt.
//
// Mutation: end the run without the instant its resume handed on, and the loss is the older.
func TestALossAfterAResumeThatBrokeIsDatedAfterWhatItLeft(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launchUntil("t1", rig.now.Add(10*time.Minute))
	rig.coordinator.countRun("swe", StatusRunning)
	rig.runner.Finish(Result{Success: true, Text: "done"})
	rig.now = rig.now.Add(16 * time.Minute)
	parked := rig.now.Add(time.Hour)
	rig.resumer.err, rig.resumer.failsInTurn, rig.resumer.parked =
		errors.New("the model did not answer"), true, parked

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	got := rig.announcements()
	if len(got) != 1 || got[0].failed.Reason != types.ExecutorFailureDeadline {
		t.Fatalf("announced %+v, want the one loss at the turn's deadline", got)
	}
	//fixedwait:stated the instants the case gives its park and its loss
	if !got[0].at.After(parked) {
		t.Errorf("the loss is dated %s, want it after the park at %s", got[0].at, parked)
	}
}

// A RESUME THAT BROKE BEFORE ITS TURN BEGAN IS ANNOUNCED, ONCE, like every other
// run lost without its turn. Nothing of the turn ran, so no completion of its own
// says what became of it, and the run is ended rather than retried — it used to
// leave a guard breach and nothing else, so the turn parked on the run read as
// parked for good. On every route: a completion's resume, a recorded answer's
// inline attempt and its retry — the last two saying the person's reply went
// back to the seat.
func TestAResumeBrokenBeforeItsTurnIsAnnouncedOnce(t *testing.T) {
	t.Parallel()
	brokenBeforeTurn := func(rig *coordRig) {
		rig.resumer.failWith(ErrResumeAbandoned)
		rig.resumer.beforeTurn = true
	}
	t.Run("a completion", func(t *testing.T) {
		rig := newCoordRig(t)
		rig.launch("t1")
		rig.runner.Finish(Result{Success: true, Text: "done"})
		brokenBeforeTurn(rig)
		payload, ev := rig.completion("t1")
		if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
			t.Fatalf("OnCompleted: %v", err)
		}
		rig.finished("t1")
		got := announcedOnce(t, rig, types.ExecutorFailureResumeBroken)
		if got[0].failed.Detail != resumeBrokenDetail {
			t.Errorf("detail %q, want nothing said of a reply: none drove this resume", got[0].failed.Detail)
		}
	})
	t.Run("a completion whose record could not be read again", func(t *testing.T) {
		rig := newCoordRig(t)
		rig.launch("t1")
		rig.runner.Finish(Result{Success: true, Text: "done"})
		brokenBeforeTurn(rig)
		rig.unreadOnceResumed()
		payload, ev := rig.completion("t1")
		if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
			t.Fatalf("OnCompleted: %v", err)
		}
		rig.finished("t1")
		announcedOnce(t, rig, types.ExecutorFailureResumeBroken)
	})
	t.Run("a recorded answer's inline attempt", func(t *testing.T) {
		rig := newCoordRig(t)
		parkOnAQuestion(t, rig)
		brokenBeforeTurn(rig)
		r1 := replyAt("use main", rig.get("t1").AskedAt.Add(time.Minute))
		if d, _ := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe",
			chatReply(answerOnTheDM, "use main", r1)); d != AnswerConsumed {
			t.Fatalf("R1 = %q, want it recorded", d)
		}
		rig.finished("t1")
		got := announcedOnce(t, rig, types.ExecutorFailureResumeBroken)
		if got[0].failed.Detail != resumeBrokenDetail+replyReturnedDetail {
			t.Errorf("detail %q, want it saying the reply went back to the seat", got[0].failed.Detail)
		}
	})
	t.Run("a recorded answer's retry", func(t *testing.T) {
		rig := newCoordRig(t)
		parkOnAQuestion(t, rig)
		rig.resumer.failWith(errors.New("transient"))
		r1 := replyAt("use main", rig.get("t1").AskedAt.Add(time.Minute))
		if d, _ := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe",
			chatReply(answerOnTheDM, "use main", r1)); d != AnswerConsumed {
			t.Fatalf("R1 = %q, want it recorded", d)
		}
		brokenBeforeTurn(rig)
		rig.fireRetries()
		rig.finished("t1")
		announcedOnce(t, rig, types.ExecutorFailureResumeBroken)
	})
	t.Run("but not one whose turn ran", func(t *testing.T) {
		rig := newCoordRig(t)
		rig.launch("t1")
		rig.runner.Finish(Result{Success: true, Text: "done"})
		rig.resumer.failWith(ErrResumeAbandoned)
		payload, ev := rig.completion("t1")
		if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
			t.Fatalf("OnCompleted: %v", err)
		}
		rig.finished("t1")
		if got := rig.announcements(); len(got) != 0 {
			t.Fatalf("announced %+v for a resume whose turn ran and published its own completion", got)
		}
	})
}

// A COMPLETION WHOSE RUN MOVED ON BEFORE THIS NODE COULD END IT IS SETTLED HERE,
// never handed back. The resume broke before its turn began, and the ending it
// owes found the run fenced by the seat's next holder, whose recovery reaped the
// claim and announced the run as abandoned: what becomes of the run is that
// holder's, which drives it from the row and needs no delivery of this
// completion (a redelivery reaching it claims nothing). Handed back, it failed
// as the message's on the control topic (internal/engine's controlOutcome), a
// mark that could send a healthy completion to the poison, for a routing
// failure; the answer route reads the same answer as not this node's to say.
//
// Mutation: return the moved-on answer from OnCompleted again, and the
// completion is handed back.
func TestACompletionWhoseRunMovedOnIsSettledHere(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "done"})
	rig.resumer.failWith(ErrResumeAbandoned)
	rig.resumer.beforeTurn = true
	var moved atomic.Bool
	rig.resumer.during = func(ctx context.Context, _ PendingRun) {
		// THE SEAT'S NEXT HOLDER fences the claim and reaps it while this
		// resume is still on its way to its turn.
		reaper(ctx, t, rig, rig.pending, 2, nil)
		moved.Store(true)
	}
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted = %v; want the delivery settled, since the run's next holder drives it", err)
	}
	if !moved.Load() {
		t.Fatal("the premise: the resume ran, and the next holder reaped its claim")
	}
	abandonedOnce(t, rig, false)
}

// AN ENDING THE LAST HOLDER DECIDED BEFORE THE NEXT HOLDER'S FENCE IS FINISHED
// BY THE NEXT HOLDER. The seat's last holder has not noticed its lease lapsed,
// and stops a running job between the next holder's listing of the seat's runs
// and its fence of the row: the stop is decided under the old lease and handed
// to that node's retry. The next holder fenced the row it listed as running —
// and counted it, served it and never read it again — while the old holder's
// retry, outranked now, settled: nobody finished the ending, the job ran on in
// its box, the turn's end never reached the log and the seat stayed held.
//
// Mutation: take over the row as listed after fencing it ([Coordinator.recoverRun]),
// and the stopped run is never finished.
func TestAnEndingDecidedBeforeTheNextHoldersFenceIsFinishedByIt(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, writes, keep := keepingRig(t)
		launched := rig.launchKept(t, "t1")
		store := &listsThen{PendingStore: rig.pending}
		store.arm(func() {
			if err := rig.coordinator.StopSeat(t.Context(), "swe", RunStop{By: "founder"}); err != nil {
				t.Errorf("the old holder's stop: %v", err)
			}
			if run := rig.get("t1"); run.Ending == nil || run.OwnerEpoch != rigLease.Epoch {
				t.Errorf("the premise: the old holder decided the stop under its own lease (ending %v, "+
					"epoch %d)", run.Ending != nil, run.OwnerEpoch)
			}
		})
		next := reaper(t.Context(), t, rig, store, 2, func(next *coordRig) {
			// THE SAME BOXES, as a fleet's nodes reach them: the next holder
			// reads the stopped job's box and reclaims it through the cell it
			// is in.
			next.coordinator.manager = rig.manager
			next.coordinator.sessions, next.coordinator.keep = writes, keep
			next.coordinator.closeStopped = rig.coordinator.closeStopped
			next.coordinator.turnLost = rig.coordinator.turnLost
			next.coordinator.sessionRetry, next.coordinator.recordBudget = time.Millisecond, 200*time.Millisecond
			next.coordinator.captureTick = captureWaitTick
			next.coordinator.spoolDir = t.TempDir()
		})
		for range 3 {
			rig.fireRetries()
			rig.awaitKeeps()
			next.fireRetries()
			next.awaitKeeps()
		}
		rig.finished("t1")
		ends := writes.endedRecords()
		if len(ends) != 1 || ends[0].Ending.Outcome != executorkeep.OutcomeStopped {
			t.Fatalf("recorded %+v, want the stopped turn's one end", ends)
		}
		if !slices.Contains(rig.provider.KilledIDs(), launched.SandboxID) {
			t.Fatal("the stopped job's box was never reclaimed")
		}
		if next.coordinator.SeatHeldBySandbox("swe") || next.coordinator.owes("t1") {
			t.Fatal("the next holder holds its seat behind a run that is gone")
		}
	})
}

// A RUN GONE BEFORE THE NEXT HOLDER'S FENCE IS NOT TAKEN OVER. The seat's last
// holder, not yet aware its lease lapsed, stops a running job and its retry
// finishes the stop at once — the job ended, the box reclaimed, the record
// deleted — between the next holder's listing of the seat's runs and that
// holder's fence of the row.
// The fence found no row to move, and the run listed as running was taken over
// all the same: counted as holding, it held the next holder's mail behind a run
// that no longer existed, with nothing left to recount the seat.
//
// Mutation: take over a run the fence did not land on as listed whatever the
// store still holds of it ([Coordinator.fenceRun]), and the next holder counts
// its seat held for a run that is gone.
func TestARunGoneBeforeTheNextHoldersFenceIsNotTakenOver(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	store := &listsThen{PendingStore: rig.pending}
	store.arm(func() {
		if err := rig.coordinator.StopSeat(t.Context(), "swe", RunStop{By: "founder"}); err != nil {
			t.Errorf("the old holder's stop: %v", err)
		}
		rig.fireRetries()
		if _, found, err := rig.pending.Get(t.Context(), "t1"); err != nil || found {
			t.Errorf("the premise: the old holder finished its stop, record and all (found %v, %v)",
				found, err)
		}
	})
	next := reaper(t.Context(), t, rig, store, 2, nil)
	if held, waits := next.coordinator.SeatRuns("swe"); held || waits {
		t.Fatalf("the next holder counts its seat held (%v) or waiting on an answer (%v) for a run "+
			"that is gone", held, waits)
	}
}
