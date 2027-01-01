package sandbox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// beginInFlight writes call's entry on turnID's log, as the bridge of the node
// running it writes it before the call runs.
func beginInFlight(t *testing.T, rig *coordRig, turnID string, call BridgeCall) PendingRun {
	t.Helper()
	run, found, err := rig.pending.Get(t.Context(), turnID)
	if err != nil || !found {
		t.Fatalf("reading run %s: %v %v", turnID, found, err)
	}
	if ok, err := rig.pending.AppendBridgeCall(t.Context(), turnID, BridgeAppend{Step: AppendBegin,
		Launch: run.LaunchID, Round: run.Round, Call: call}); err != nil || !ok {
		t.Fatalf("the entry of %s = %v, %v", call.Name, ok, err)
	}
	return run
}

// finished is call as its update records it: its bound gone, answered output,
// and what it committed.
func finished(call BridgeCall, output string, committed ...types.CommittedChange) BridgeCall {
	call.Until, call.Output = time.Time{}, output
	for _, c := range committed {
		call.Committed = append(call.Committed, string(c))
	}
	return call
}

// endedTurns records every turn whose job's session the coordinator ended
// ([CoordinatorOptions.Ended]).
type endedTurns struct {
	mu    sync.Mutex
	turns []string
}

func (e *endedTurns) end(turnID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.turns = append(e.turns, turnID)
}

func (e *endedTurns) all() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.turns)
}

// hersToRead is the conversation whose emails a call in flight hands out.
var hersToRead = executorkeep.EmailOf(types.EmailConversation(uuid.MustParse("0193f0c3-0d5e-7a14-8b2f-61c9e2d0a7f7")))

// finishOnEnd makes call's update through the store, as the node still running
// it would, once the coordinator ends its job's session
// ([CoordinatorOptions.Ended]), and before it says on the run's row that it hands
// out an email, as every tool that does says it before it answers; it answers a
// channel closed once the update has landed, and the sessions ended.
func finishOnEnd(t *testing.T, rig *coordRig, run PendingRun, call BridgeCall) (<-chan struct{}, *endedTurns) {
	t.Helper()
	landed := make(chan struct{})
	ended := &endedTurns{}
	var start sync.Once
	rig.coordinator.ended = func(turnID string) {
		ended.end(turnID)
		start.Do(func() {
			go func() {
				defer close(landed)
				answersAnEmail(t, rig, run, call)
			}()
		})
	}
	return landed, ended
}

// answersAnEmail is call of run answered with an email, as its tool and the bridge have it on the store.
func answersAnEmail(t *testing.T, rig *coordRig, run PendingRun, call BridgeCall) {
	t.Helper()
	ctx := context.WithoutCancel(t.Context())
	if _, err := rig.pending.HoldEmails(ctx, run.TurnID, hersToRead); err != nil {
		t.Errorf("the word of the email on the run's row: %v", err)
	}
	if _, err := rig.pending.AppendBridgeCall(ctx, run.TurnID, BridgeAppend{Launch: run.LaunchID, Round: run.Round,
		Call: call}); err != nil {
		t.Errorf("the call's update: %v", err)
	}
}

// EVERY COLLECTION WAITS FOR A CALL IN FLIGHT BEFORE IT READS THE LOG. A call
// the harness left running (its run ended around it, or its host was lost) is on
// the log by the entry written before it ran, and its update lands through the
// store when it returns, from whichever node runs it. So a collection ends the
// job's session to new calls, waits until the entry is gone, then reads, and the
// resume settles the turn's outcome by what the call committed, here a work item.
// AND THE ROW IS READ AGAIN AFTER IT, where the call has said meanwhile that it
// hands out an email: by the claim's copy nothing that has its words says so.
//
// Mutation: read the log without waiting (collection-reads-without-the-drain),
// and the call's commit is in no outcome, or go by the claim's copy, in the
// launch's record or in the resume.
func TestEveryCollectionWaitsForACallInFlightBeforeItReadsTheLog(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// collect brings the run to its collection: its job over, its
		// completion announced.
		collect func(t *testing.T, rig *coordRig)
		lost    bool
	}{
		{"a completion", func(_ *testing.T, rig *coordRig) {
			rig.runner.Finish(Result{Success: true, Text: "filed the item"})
		}, false},
		{"a job lost with its host, its round carried on", func(t *testing.T, rig *coordRig) {
			rig.runner.Lose(Result{Text: "the host went"})
			if fired := rig.tick(); fired != 1 {
				t.Fatalf("announced %d completions for a lost job, want 1", fired)
			}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			rig.launch("t1")
			rig.coordinator.countRun("swe", StatusRunning)
			call := BridgeCall{Name: "create_work_item", Seq: 1, StartedAt: rig.now, Until: rig.now.Add(time.Hour)}
			run := beginInFlight(t, rig, "t1", call)
			landed, ended := finishOnEnd(t, rig, run, finished(call, "filed", types.CommittedItem))

			tc.collect(t, rig)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			payload, ev := rig.completion("t1")
			if err := rig.coordinator.OnCompleted(ctx, payload, ev); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
			select {
			case <-landed:
			case <-ctx.Done():
				t.Fatal("the call's update never landed: nothing ended the job's session")
			}
			if !slices.Contains(ended.all(), "t1") {
				t.Error("the collection read the run without ending its job's session to new calls")
			}
			calls := rig.resumer.calls()
			if len(calls) != 1 || (calls[0].Lost != nil) != tc.lost {
				t.Fatalf("resumed %+v, want the round read once (lost: %v)", calls, tc.lost)
			}
			logged := calls[0].Bridged
			if len(logged.InFlight) != 0 || !slices.ContainsFunc(logged.Calls, func(c BridgeCall) bool {
				return c.Name == "create_work_item" && c.Output == "filed"
			}) {
				t.Errorf("the resume read %+v and %+v in flight, want the call the collection waited for, "+
					"finished", logged.Calls, logged.InFlight)
			}
			if !slices.Contains(logged.Changes(), string(types.CommittedItem)) {
				t.Errorf("the turn's outcome is settled by %v, missing the work item the call filed",
					logged.Changes())
			}
			if got := calls[0].Run.EmailsHeld(); got != hersToRead {
				t.Errorf("the resumed turn gets the call's answer and says that it holds %q of emails, want %q", got, hersToRead)
			}
			if got := collectedOf(t, rig, "t1").Emails; got != hersToRead {
				t.Errorf("the collected launch says that it holds %q of emails, want %q", got, hersToRead)
			}
		})
	}
}

// WHERE NOBODY CAN TELL WHAT A RUN HOLDS OF EMAILS, its launch's record, which goes out once, says that it holds
// some, and its turn waits until somebody can: it would say that it holds none. The store's silence is no failure of
// the run's, so it counts towards no giving up.
//
// Mutation: go by the claim's copy where the row can't be read, in the launch's record or in the resume, or count it.
func TestARunWhoseRowIsUnreadHoldsSomeAndWaits(t *testing.T) {
	t.Parallel()
	for name, over := range map[string]func(t *testing.T, rig *coordRig){
		"a completion": func(_ *testing.T, rig *coordRig) { rig.runner.Finish(Result{Success: true, Text: "read it"}) },
		"a job lost with its host": func(t *testing.T, rig *coordRig) {
			rig.runner.Lose(Result{Text: "the host went"})
			if fired := rig.tick(); fired != 1 {
				t.Fatalf("announced %d completions for a lost job, want 1", fired)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			rig.launch("t1")
			rig.coordinator.countRun("swe", StatusRunning)
			rig.coordinator.nodesFailure = func(_ context.Context, err error) bool { return errors.Is(err, ErrStoreSilent) }
			over(t, rig)
			store := &refusingStore{inner: rig.coordinator.pending, refuse: []string{"Get"}}
			rig.coordinator.pending = store
			spentByAFailedResume(t, rig.deliver(t))
			if run := rig.get("t1"); run.Launch.ResumeFailures != 0 || len(rig.resumer.calls()) != 0 {
				t.Errorf("the run counts %d failed resumes and was resumed %d times, want neither",
					run.Launch.ResumeFailures, len(rig.resumer.calls()))
			}
			if got := collectedOf(t, rig, "t1").Emails; got != executorkeep.EmailOfMany {
				t.Errorf("the collected launch says that it holds %q of emails, want %q", got, executorkeep.EmailOfMany)
			}
			store.refuses()
			rig.pastItsWait()
			if got := rig.resumedOnce().Run.EmailsHeld(); got != executorkeep.EmailNone {
				t.Errorf("the turn goes on and says that it holds %q of emails, want what its row says", got)
			}
		})
	}
}

// collectedOf is the record that the collection of turnID's job published.
func collectedOf(t *testing.T, rig *coordRig, turnID string) *events.Event {
	t.Helper()
	rig.queue.mu.Lock()
	defer rig.queue.mu.Unlock()
	for _, p := range rig.queue.published {
		if rec, ok := p.event.Data.(*types.ExecutorCollected); ok && rec.TurnID == turnID {
			return p.event
		}
	}
	t.Fatalf("no collected launch of %s was published", turnID)
	return nil
}

// lateAnswer is a run store on which a call's answer lands as the log is read.
type lateAnswer struct {
	PendingStore
	land func()
}

func (s *lateAnswer) BridgeLog(ctx context.Context, run PendingRun) (BridgeLog, error) {
	s.land()
	return s.PendingStore.BridgeLog(ctx, run)
}

// A CALL THAT NOBODY WAITED FOR ANY LONGER CAN STILL ANSWER BEFORE ITS TURN GOES ON, and the resume reads its answer
// off the log: so it reads after the log what the row says of the emails in it.
//
// Mutation: go on with what the row said as the collection had waited.
func TestAResumeSaysOfTheEmailInAnAnswerThatCameLate(t *testing.T) {
	t.Parallel()
	rig := newCoordRigWith(t, taking("node-b:collector", newTakerStore()))
	rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	// PAST ITS BOUND by the collector's own clock (rowclock.go), so nothing waits for it.
	call := BridgeCall{Name: "read_email", Seq: 1, StartedAt: rig.now, Until: rig.now.Add(-time.Second),
		UntilClock: "node-b:collector"}
	run := beginInFlight(t, rig, "t1", call)
	rig.coordinator.pending = &lateAnswer{PendingStore: rig.coordinator.pending,
		land: sync.OnceFunc(func() { answersAnEmail(t, rig, run, finished(call, "The offer.")) })}

	rig.runner.Finish(Result{Success: true, Text: "read it"})
	resumed := rig.resumedOnce()
	if len(resumed.Bridged.Calls) != 1 || resumed.Bridged.Calls[0].Output != "The offer." {
		t.Fatalf("premise: the resume reads %+v, want the late answer", resumed.Bridged.Calls)
	}
	if got := resumed.Run.EmailsHeld(); got != hersToRead {
		t.Errorf("the resumed turn gets the answer and says that it holds %q of emails, want %q", got, hersToRead)
	}
}

// A WAIT STOPS AT THE TURN'S CAP, AT A CALL'S OWN BOUND, AND AT ITS PROCESS GONE,
// AND NAMES THE CALL. A collection holds the seat while it waits, so the wait is
// bounded: by the turn's wall-clock cap, by the call's own bound (on its entry,
// since most turns have no cap), and by its runner's taker lease held at no
// epoch — a crash's calls are never recorded, so they are given up within a
// lease's lifetime, read as the runner first appears. A call given up on is
// handed back with why, read as one whose outcome is unknown, never dropped
// unseen; a runner whose lease is held is waited for.
//
// Mutation: ignore the turn's cap (drain-ignores-the-turns-cap) or a call's own
// bound (drain-ignores-a-calls-own-bound), and that case waits to its deadline.
func TestAWaitStopsAtTheCapAtACallsBoundAndAtItsProcessGone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		deadline time.Duration
		until    time.Duration
		runner   string
		why      string
	}{
		{"the turn's cap", -time.Second, time.Hour, "node-a:alive", "the turn's cap passed"},
		{"its own bound", 0, -time.Second, "node-a:alive", "its own bound passed"},
		{"its process gone", 0, time.Hour, "node-a:crashed", "its process stopped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := newTakerStore()
			rig := newCoordRigWith(t, taking("node-b:collector", store))
			claimTaker(t, store, "node-a:alive")
			rig.launch("t1")
			// ITS BOUND SET ON THE COLLECTOR'S OWN CLOCK, so read at its word
			// (rowclock.go).
			call := BridgeCall{Name: "delegate", Seq: 1, StartedAt: rig.now, Until: rig.now.Add(tc.until),
				UntilClock: "node-b:collector", Runner: tc.runner, Digest: strings.Repeat("d", 64)}
			run := beginInFlight(t, rig, "t1", call)
			if tc.deadline != 0 {
				run.Deadline = fleettime.StoredDeadline(rig.now.Add(tc.deadline))
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			left, held, err := rig.coordinator.awaitCalls(ctx, run)
			if err != nil {
				t.Fatalf("the wait ended %v, want it stopped by %s", err, tc.why)
			}
			if held != 1 || len(left) != 1 || left[0].why != tc.why || left[0].call.Name != "delegate" {
				t.Errorf("the wait saw %d in flight and stopped waiting for %+v, want the call named, %q",
					held, left, tc.why)
			}
		})
	}
	// THE CONTROL: a call within its bound whose runner holds its lease is
	// still waited for, so each stop above is its case's and nothing else's.
	t.Run("a live runner within the bound", func(t *testing.T) {
		t.Parallel()
		store := newTakerStore()
		rig := newCoordRigWith(t, taking("node-b:collector", store))
		claimTaker(t, store, "node-a:alive")
		rig.launch("t1")
		call := BridgeCall{Name: "delegate", Seq: 1, StartedAt: rig.now, Until: rig.now.Add(time.Hour),
			Runner: "node-a:alive"}
		run := beginInFlight(t, rig, "t1", call)
		waiting, left, err := rig.coordinator.callsStillRunning(t.Context(), run)
		if err != nil || len(waiting) != 1 || len(left) != 0 {
			t.Errorf("a live runner's call within its bound = waited for %+v, given up %+v, %v; want it waited for",
				waiting, left, err)
		}
	})
}

// brokenWatch is a run store whose first watch of a log stops hearing at once,
// having delivered nothing, and whose second lands an update once it is open.
type brokenWatch struct {
	PendingStore
	land    func()
	mu      sync.Mutex
	watches int
}

func (s *brokenWatch) WatchLog(ctx context.Context, turnID string) (<-chan LogView, error) {
	s.mu.Lock()
	s.watches++
	n := s.watches
	s.mu.Unlock()
	if n == 1 {
		closed := make(chan LogView)
		close(closed)
		return closed, nil
	}
	views, err := s.PendingStore.WatchLog(ctx, turnID)
	if err == nil && n == 2 {
		go s.land()
	}
	return views, err
}

func (s *brokenWatch) opened() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.watches
}

// A WAIT WHOSE WATCH STOPS HEARING WATCHES AGAIN, AND MISSES NOTHING. A closed
// watch says nothing of the log — the store stopped telling, nothing was
// removed — so the wait watches again, and the new watch starts from the log
// as the store holds it now: an update that lands meanwhile, or after, ends
// the wait, and the wait never ends on the broken watch alone.
//
// Mutation: end the wait when its watch stops hearing, and it returns with the
// call still in flight.
func TestAWaitWhoseWatchStopsHearingWatchesAgainAndMissesNothing(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	call := BridgeCall{Name: "post_message", Seq: 1, StartedAt: rig.now, Until: rig.now.Add(time.Hour)}
	run := beginInFlight(t, rig, "t1", call)
	store := &brokenWatch{PendingStore: rig.coordinator.pending, land: func() {
		if _, err := rig.pending.AppendBridgeCall(context.Background(), "t1", BridgeAppend{Launch: run.LaunchID,
			Round: run.Round, Call: finished(call, "posted")}); err != nil {
			t.Errorf("the call's update: %v", err)
		}
	}}
	rig.coordinator.pending = store
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	left, _, err := rig.coordinator.awaitCalls(ctx, run)
	if err != nil || len(left) != 0 {
		t.Fatalf("the wait = %+v, %v; want it ended by the call's update", left, err)
	}
	if n := store.opened(); n != 2 {
		t.Errorf("the wait watched the log %d times, want once more after the watch that broke", n)
	}
	logged, err := rig.pending.BridgeLog(t.Context(), run)
	if err != nil || len(logged.InFlight) != 0 || len(logged.Calls) != 1 {
		t.Errorf("as the wait ended the log held %+v in flight and %+v (%v), want the call finished",
			logged.InFlight, logged.Calls, err)
	}
}

// watchedLogs is a run store whose logs are watched as a case says.
type watchedLogs struct {
	PendingStore
	watch func(ctx context.Context, turnID string) (<-chan LogView, error)
}

func (s watchedLogs) WatchLog(ctx context.Context, turnID string) (<-chan LogView, error) {
	return s.watch(ctx, turnID)
}

// A WAIT WHOSE WATCHES END AGAIN AND AGAIN ASKS THE STORE EVER LATER, though each brought
// the log as it stands: that is a run's largest value, and a call may hold a wait for as
// long as its own bound. A watch that lasted the longest pause starts the pauses over.
//
// Mutation: start them over at each view, or never.
func TestAWaitWhoseWatchesEndAgainAndAgainAsksEverLater(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := newCoordRig(t)
		rig.launch("t1")
		run := beginInFlight(t, rig, "t1", BridgeCall{Name: "post_message", Seq: 1, StartedAt: rig.now,
			Until: rig.now.Add(time.Hour)})
		watches := []struct{ lasts, pause time.Duration }{
			{0, 100 * time.Millisecond},
			{0, 200 * time.Millisecond},
			{0, 400 * time.Millisecond},
			{5*time.Second - 1, 800 * time.Millisecond},
			{5 * time.Second, 100 * time.Millisecond},
			{0, 200 * time.Millisecond},
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		var begun, ended []time.Time
		under := rig.coordinator.pending
		rig.coordinator.pending = watchedLogs{under, func(ctx context.Context, turnID string) (<-chan LogView, error) {
			n := len(begun)
			begun = append(begun, time.Now())
			if n == len(watches) {
				stop()
				return nil, ctx.Err()
			}
			views, err := under.WatchLog(ctx, turnID)
			if err != nil {
				return nil, err
			}
			out := make(chan LogView, 1)
			out <- <-views
			go func() {
				defer close(out)
				time.Sleep(watches[n].lasts)
				ended = append(ended, time.Now())
			}()
			return out, nil
		}}
		if _, held, err := rig.coordinator.awaitCalls(ctx, run); !errors.Is(err, context.Canceled) || held != 1 ||
			len(begun) != len(watches)+1 {
			t.Fatalf("the wait saw %d calls in flight over %d watches and ended %v; want one call, a watch after each "+
				"of the %d that ended, and the wait's own end", held, len(begun), err, len(watches))
		}
		for i, w := range watches {
			if pause := begun[i+1].Sub(ended[i]); pause < w.pause*8/10 || pause > w.pause*12/10 {
				t.Errorf("after a watch that lasted %s the pause is %s, want %s give or take a fifth", w.lasts,
					pause, w.pause)
			}
		}
	})
}

// A PARKED JOB'S SESSION IS ENDED AT ITS COLLECTION. A run that asked a person
// something is collected and parked on the question; its collection, like every
// collection, ends the job's session on the bridge before it reads the log, so
// a call the asking box makes after it is refused rather than landing — the
// answer's relaunch opens a session of its own, under a job of its own.
//
// Mutation: collect a park without the drain (collection-reads-without-the-drain),
// and the session the asking box holds stays open.
func TestAParkedJobsSessionIsEndedAtItsCollection(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	ended := &endedTurns{}
	rig.coordinator.ended = ended.end
	rig.ask("t1", whichBranch())
	rig.runner.Finish(Result{})
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if run := rig.get("t1"); run.Status != StatusAwaiting {
		t.Fatalf("the run is %s, want it parked on its question", run.Status)
	}
	if !slices.Contains(ended.all(), "t1") {
		t.Errorf("the park's collection ended the sessions of %v, want the asking job's", ended.all())
	}
}

// AN ENDING THAT MAY NOT WAIT HANDS A CALL STILL WAITED FOR TO ITS RETRY, which
// waits for it. An ending reached on a frame somebody waits on — a completion's
// handler, a seat's acquisition — decides the turn's end on the run's log only
// where the log holds no call a collection would still wait for, and hands the
// ending to this node's retry where it does; the retry waits for the call, and
// then reads. A call past its own bound is waited for by nobody, so it hands
// nothing on.
//
// Mutation: report no call still running (calls-still-running-says-none), and
// the turn's end is decided on a frame without the call.
func TestAnEndingThatMayNotWaitHandsACallStillWaitedForToItsRetry(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	run, found, err := rig.pending.Get(t.Context(), "t1")
	if err != nil || !found {
		t.Fatalf("reading the run: %v %v", found, err)
	}
	if err := rig.coordinator.drainEnding(t.Context(), run, false); err != nil {
		t.Fatalf("an ending of a run with no call in flight = %v, want it decided here", err)
	}
	// BOUNDED ON THIS PROCESS'S OWN CLOCK, so read at its word (rowclock.go).
	past := BridgeCall{Name: "read_page", Seq: 1, StartedAt: rig.now, Until: rig.now.Add(-time.Second),
		UntilClock: rig.coordinator.incarnation}
	beginInFlight(t, rig, "t1", past)
	if err := rig.coordinator.drainEnding(t.Context(), run, false); err != nil {
		t.Fatalf("an ending beside a call past its own bound = %v, want it decided here", err)
	}
	call := BridgeCall{Name: "post_message", Seq: 2, StartedAt: rig.now, Until: rig.now.Add(time.Hour)}
	run = beginInFlight(t, rig, "t1", call)
	if err := rig.coordinator.drainEnding(t.Context(), run, false); !errors.Is(err, errAskAway) {
		t.Fatalf("an ending that may not wait, with a call in flight = %v, want it handed to its retry", err)
	}
	landed, _ := finishOnEnd(t, rig, run, finished(call, "posted"))
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := rig.coordinator.drainEnding(ctx, run, true); err != nil {
		t.Fatalf("the retry's wait = %v", err)
	}
	select {
	case <-landed:
	case <-ctx.Done():
		t.Fatal("the call's update never landed")
	}
	logged, err := rig.pending.BridgeLog(t.Context(), run)
	if err != nil || len(logged.InFlight) != 1 || logged.InFlight[0].Name != "read_page" ||
		len(logged.Calls) != 1 || logged.Calls[0].Name != "post_message" {
		t.Errorf("after the retry's wait the log holds %+v in flight and %+v (%v), want the call it "+
			"waited for finished and the one past its bound still in flight", logged.InFlight, logged.Calls, err)
	}
	// AND THE CALL NOBODY WAITED FOR, its outcome unknown to every read so far,
	// is listed with its outcome once its update lands while the record stands.
	if ok, err := rig.pending.AppendBridgeCall(t.Context(), "t1", BridgeAppend{Launch: run.LaunchID,
		Round: run.Round, Call: finished(past, "read")}); err != nil || !ok {
		t.Fatalf("the late update of the call past its bound = %v, %v", ok, err)
	}
	logged, err = rig.pending.BridgeLog(t.Context(), run)
	if err != nil || len(logged.InFlight) != 0 || !slices.ContainsFunc(logged.Calls, func(c BridgeCall) bool {
		return c.Name == "read_page" && c.Output == "read"
	}) {
		t.Errorf("after its update the log holds %+v in flight and %+v (%v), want the call past its bound "+
			"listed with its outcome", logged.InFlight, logged.Calls, err)
	}
}

// A SEAT'S RETIREMENT LEAVES A RUN WHOSE CALL STILL RUNS TO ITS NEXT TICK. A
// retirement ends every run of its seat in one loop, under the seat's lease and
// its own budget, then gives the seat up with this node's retry of an ending.
// So a run whose log holds a call a collection would wait for is neither waited
// for in the loop (holding every later run behind it) nor handed to that retry
// (which would never end it): its session is ended to new calls and it is
// answered as WAITING — not a failure, which would fail the mailbox duty's tick
// while the call ran — naming the call and the latest instant it is waited for;
// the next tick ends it once the call is recorded.
//
// Mutation: end the run whatever its log holds (calls-still-running-says-none),
// and the retirement decides its ending with the call still running.
func TestASeatsRetirementLeavesARunWhoseCallStillRunsToItsNextTick(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	call := BridgeCall{Name: "delegate", Seq: 1, StartedAt: rig.now, Until: rig.now.Add(time.Hour),
		Digest: "0123456789abcdef"}
	run := beginInFlight(t, rig, "t1", call)
	ended := &endedTurns{}
	rig.coordinator.ended = ended.end

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	waiting, err := rig.coordinator.RetireSeat(ctx, sweSeat(), "swe", "retirement:1", 12)
	if err != nil {
		t.Fatalf("a retirement beside a call still running failed: %v; want the run left waiting, "+
			"which is no failure", err)
	}
	want := []string{"delegate at place 1, digest 01234567, in turn t1"}
	if !slices.Equal(waiting.Calls, want) || !waiting.Until.Equal(call.Until) {
		t.Fatalf("the retirement left %+v waiting, want %q until the call's own bound %s",
			waiting, want, call.Until)
	}
	if row, found, err := rig.pending.Get(t.Context(), "t1"); err != nil || !found || row.Ending != nil {
		t.Fatalf("the run is %+v (%v, %v) after the retirement, want it on the record, its ending undecided",
			row.Ending, found, err)
	}
	if !slices.Contains(ended.all(), "t1") {
		t.Errorf("the retirement left the sessions of %v open, want the run's ended to new calls", ended.all())
	}

	if ok, err := rig.pending.AppendBridgeCall(t.Context(), "t1", BridgeAppend{Launch: run.LaunchID,
		Round: run.Round, Call: finished(call, "delegated")}); err != nil || !ok {
		t.Fatalf("the call's update = %v, %v", ok, err)
	}
	if waiting, err := rig.coordinator.RetireSeat(ctx, sweSeat(), "swe", "retirement:1", 12); err != nil ||
		len(waiting.Calls) != 0 {
		t.Fatalf("the retirement's next tick = %+v, %v; want the run ended, nothing left waiting", waiting, err)
	}
	if _, found, err := rig.pending.Get(t.Context(), "t1"); err != nil || found {
		t.Errorf("the run is on the record after the next tick (%v, %v), want it ended", found, err)
	}
}

// A RUN THAT CANNOT BE ENDED BESIDE ONE THAT WAITS IS STILL A FAILURE. The two
// are separate answers of one retirement, so neither hides the other: the run
// whose box could not be reclaimed is the retirement's error, and the run whose
// call still runs is named in its wait.
func TestARetirementAnswersAWaitAndAFailureSideBySide(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.launch("t2")
	call := BridgeCall{Name: "delegate", Seq: 1, StartedAt: rig.now, Until: rig.now.Add(time.Hour)}
	beginInFlight(t, rig, "t1", call)
	stuck := errors.New("the provider is unreachable")
	rig.provider.KillErr = stuck

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	waiting, err := rig.coordinator.RetireSeat(ctx, sweSeat(), "swe", "retirement:1", 12)
	if !errors.Is(err, stuck) || !strings.Contains(err.Error(), "run t2 ") || strings.Contains(err.Error(), "t1") {
		t.Errorf("the retirement failed with %v, want the run whose box could not be reclaimed named, "+
			"and only it", err)
	}
	if want := []string{"delegate at place 1, no digest kept, in turn t1"}; !slices.Equal(waiting.Calls, want) ||
		!waiting.Until.Equal(call.Until) {
		t.Errorf("the retirement left %+v waiting, want %q until %s", waiting, want, call.Until)
	}
	for _, turn := range []string{"t1", "t2"} {
		if _, found, err := rig.pending.Get(t.Context(), turn); err != nil || !found {
			t.Errorf("run %s is gone from the record (%v, %v), want it kept for the next tick", turn, found, err)
		}
	}
}

// A WAIT IS BOUNDED BY WHAT ENDS IT FIRST, and says so for the latest of its
// calls: each call is waited for until the earlier of its turn's cap and its
// own bound, whichever is set, and a call with neither — an entry the bridge
// never writes — is waited for until its update or its process's end, so the
// wait that holds it has no bound rather than the latest of the others'.
func TestARetirementsWaitIsBoundedByWhatEndsEachCallFirst(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)
	capAt, bound := at.Add(time.Minute), at.Add(time.Hour)
	for _, tc := range []struct {
		name     string
		deadline time.Time
		until    time.Time
		want     time.Time
	}{
		{"the turn's cap first", capAt, bound, capAt},
		{"the call's own bound first", bound, capAt, capAt},
		{"no cap", time.Time{}, bound, bound},
		{"no bound of its own", capAt, time.Time{}, capAt},
		{"neither", time.Time{}, time.Time{}, time.Time{}},
	} {
		run := PendingRun{TurnID: "t1", Deadline: fleettime.StoredDeadline(tc.deadline)}
		if got := waitEnds(run, BridgeCall{Name: "a", Until: tc.until}); !got.Equal(tc.want) {
			t.Errorf("%s: the wait for the call ends at %s, want %s", tc.name, got, tc.want)
		}
	}

	var latest seatWait
	latest.add(PendingRun{TurnID: "t1", Deadline: fleettime.StoredDeadline(capAt)}, []BridgeCall{{Name: "a", Seq: 1, Until: bound}})
	latest.add(PendingRun{TurnID: "t2"}, []BridgeCall{{Name: "b", Seq: 1, Until: bound}})
	if got := latest.answer(); len(got.Calls) != 2 || !got.Until.Equal(bound) {
		t.Errorf("a wait on two calls = %+v, want both named until the later end, %s", got, bound)
	}
	var unbounded seatWait
	unbounded.add(PendingRun{TurnID: "t1", Deadline: fleettime.StoredDeadline(capAt)}, []BridgeCall{{Name: "a", Seq: 1}})
	unbounded.add(PendingRun{TurnID: "t2"}, []BridgeCall{{Name: "b", Seq: 2}})
	unbounded.add(PendingRun{TurnID: "t3"}, []BridgeCall{{Name: "c", Seq: 3, Until: bound}})
	if got := unbounded.answer(); len(got.Calls) != 3 || !got.Until.IsZero() {
		t.Errorf("a wait on a call with no bound = %+v, want every call named and no bound", got)
	}
}
