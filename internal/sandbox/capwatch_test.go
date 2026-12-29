package sandbox

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
)

// launchCapped is [waiterRig.launch] of a run its launch handed turnCap.
func (r *waiterRig) launchCapped(turnID string, turnCap int) PendingRun {
	r.t.Helper()
	return r.launchWith(turnID, func(run *PendingRun) { run.Launch.TurnCap = turnCap })
}

// A RUN ITS STREAM SHOWS PAST ITS TURN CAP IS ENDED WITHIN ONE TICK OF THE
// WATCH, while it still works: its record says so before anything else, and
// its completion goes out in the same tick, so its collection ends the job.
// Past its cap by no more than its runner's requests in flight it is left to
// its harness's own stop, which an end would erase; a cap the count cannot
// judge (lines that may each hide a request, or a read that judged nothing)
// ends it as the collection would fail it.
//
// Mutation: drop the watch, count at collection only, end at more requests
// than the cap whatever is in flight, or judge an unjudgeable read by its
// count, and a case goes red.
func TestARunPastItsTurnCapIsEndedWithinOneTickOfTheWatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		shown RequestCount
		ended bool
	}{
		{name: "past its cap and what is in flight", shown: RequestCount{Requests: 5, InFlight: 1}, ended: true},
		{name: "past its cap by what is in flight", shown: RequestCount{Requests: 4, InFlight: 1}},
		{name: "at its cap", shown: RequestCount{Requests: 3}},
		{name: "with lines that may hide a request past it", shown: RequestCount{Requests: 3, Undecided: 1},
			ended: true},
		{name: "with what its read left unread past it", shown: RequestCount{Requests: 3, Unread: 1}, ended: true},
		{name: "with a read that judged nothing", shown: RequestCount{Requests: 1, Unjudgeable: true}, ended: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaiterRig(t)
			rig.launchCapped("t1", 3)
			if fired := rig.tick(); fired != 0 {
				t.Fatalf("the premise: the poll fired %d completions of a job still working", fired)
			}
			rig.runner.Show(tc.shown)
			published := rig.queue.count()

			fired := rig.waiter.WatchTick(t.Context())
			if len(rig.runner.Counted()) != 1 {
				t.Fatalf("the watch read %d counts, want the capped run's", len(rig.runner.Counted()))
			}
			row := rig.get("t1")
			if got := fired == 1 && row.Launch.EndedAtTurnCap && rig.queue.count() > published; got != tc.ended {
				t.Fatalf("a count of %+v under a cap of 3: fired %d, recorded %v, published %d; want ended: %v",
					tc.shown, fired, row.Launch.EndedAtTurnCap, rig.queue.count()-published, tc.ended)
			}
		})
	}
}

// A RUN TOLD TO END IS NOT ENDED FOR WHAT ITS SUB-AGENTS ASK AS IT STOPS: its agent
// answered within the cap, and one the watch ends has failed whatever it answered. Past
// two requests for each sub-agent at work, what a read could not judge counted among
// them, it is ended like any other, as is one with none at work, and one held on with a
// step left. One that waits at its spent cap for a command is let the same two, for a
// sub-agent a command of its own wakes. The row as it stands says so: the box was told
// after the watch's listing.
//
// Mutations, each red: judge it as a run at work; pass it whatever it asks; pass one
// whose shells alone ran, or that has a step left; end one that waits at its spent cap;
// read the row the watch listed.
func TestARunToldToEndIsLeftToItsStopPastItsCap(t *testing.T) {
	t.Parallel()
	spent := HoldReport{Work: []HeldWork{subWork, shellWork}}
	for name, tc := range map[string]struct {
		told  *HoldReport
		keeps bool // its agent chose to wait for what runs
		shown RequestCount
		ended bool
	}{
		"two requests more":               {told: &spent, shown: RequestCount{Requests: 5}},
		"three":                           {told: &spent, shown: RequestCount{Requests: 6}, ended: true},
		"one, and a line that may be one": {told: &spent, shown: RequestCount{Requests: 4, Undecided: 1}},
		"two, and a line that may be one": {told: &spent, shown: RequestCount{Requests: 5, Undecided: 1}, ended: true},
		"its shells alone at work":        {told: &HoldReport{Work: []HeldWork{shellWork}}, shown: RequestCount{Requests: 4}, ended: true},
		"held on":                         {told: &HoldReport{Work: []HeldWork{subWork}, StepsLeft: 1}, shown: RequestCount{Requests: 4}, ended: true},
		"never asked":                     {shown: RequestCount{Requests: 4}, ended: true},
		"waiting at its cap":              {told: &HoldReport{Work: []HeldWork{shellWork}}, keeps: true, shown: RequestCount{Requests: 5}},
		"waiting with a step left":        {told: &HoldReport{Work: []HeldWork{shellWork}, StepsLeft: 1}, keeps: true, shown: RequestCount{Requests: 4}, ended: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newWaiterRig(t)
			rig.launchCapped("t1", 3)
			if fired := rig.tick(); fired != 0 {
				t.Fatalf("the premise: the poll fired %d completions of a job still working", fired)
			}
			if tc.keeps {
				if _, _, err := rig.pending.StepHold(t.Context(), "t1", rig.get("t1").LaunchID,
					func(h RunHold, now coord.StoreNow[coord.InRuns]) RunHold {
						return h.Choose(HoldKeepOpen, nil, 0, now)
					}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.told != nil {
				rig.reports("t1", *tc.told)
			}
			rig.runner.Show(tc.shown)
			fired := rig.waiter.WatchTick(t.Context())
			if got := fired == 1 && rig.get("t1").Launch.EndedAtTurnCap; got != tc.ended {
				t.Fatalf("a count of %+v under a cap of 3: fired %d, recorded %v; want ended: %v", tc.shown, fired,
					rig.get("t1").Launch.EndedAtTurnCap, tc.ended)
			}
			if tc.ended {
				return
			}
			rig.runner.Show(RequestCount{Requests: 6})
			if fired := rig.waiter.WatchTick(t.Context()); fired != 1 {
				t.Errorf("with a third request the next tick fired %d, want 1: its end stopped the watch", fired)
			}
		})
	}
}

// A COUNT READ WITH AN ERROR IS JUDGED ON WHAT COULD BE READ: a run the rest of
// its records show past its cap is ended, and one they show within it is left,
// neither ended nor dropped from the watch for the read that failed.
//
// Mutation: return on the read's error, or end a run for it, and a case goes red.
func TestACountReadWithAnErrorIsJudgedOnWhatCouldBeRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		shown int
		ended bool
	}{
		{name: "past its cap", shown: 4, ended: true},
		{name: "at its cap", shown: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaiterRig(t)
			rig.launchCapped("t1", 3)
			if fired := rig.tick(); fired != 0 {
				t.Fatalf("the premise: the poll fired %d completions of a job still working", fired)
			}
			rig.runner.Show(RequestCount{Requests: tc.shown})
			rig.runner.FailCounts(errors.New("one sub-agent's record could not be read"))

			fired := rig.waiter.WatchTick(t.Context())
			if len(rig.runner.Counted()) != 1 {
				t.Fatalf("the watch read %d counts, want the capped run's", len(rig.runner.Counted()))
			}
			if got := fired == 1 && rig.get("t1").Launch.EndedAtTurnCap; got != tc.ended {
				t.Fatalf("%d requests under a cap of 3, read with an error: fired %d, recorded %v; want ended: %v",
					tc.shown, fired, rig.get("t1").Launch.EndedAtTurnCap, tc.ended)
			}
			if tc.ended {
				return
			}
			rig.runner.Show(RequestCount{Requests: 4})
			if fired := rig.waiter.WatchTick(t.Context()); fired != 1 {
				t.Errorf("once past its cap, the next tick fired %d, want 1: the failed read ended the watch", fired)
			}
		})
	}
}

// WHAT ONE READ LEFT UNREAD IS NOT HELD PAST IT: a read that counts 30 requests
// and leaves records that may hide 10 for the next read is judged on 40, and
// once the next read counts those records' 11, the run's 41 are within its cap
// of 50, never 41 beside the 10 the first read could not read.
//
// Mutation: hold what a read left unread as the most of any read, and the run
// is ended at 41 requests.
func TestWhatOneReadLeftUnreadIsNotHeldPastIt(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	rig.launchCapped("t1", 50)
	if fired := rig.tick(); fired != 0 {
		t.Fatalf("the premise: the poll fired %d completions of a job still working", fired)
	}
	for _, shown := range []RequestCount{{Requests: 30, Unread: 10}, {Requests: 41}} {
		rig.runner.Show(shown)
		if fired := rig.waiter.WatchTick(t.Context()); fired != 0 || rig.get("t1").Launch.EndedAtTurnCap {
			t.Fatalf("a read of %+v under a cap of 50 ended the run (fired %d)", shown, fired)
		}
	}
}

// THE WATCH READS ONLY WHAT IS ITS OWN TO END: a capped running run this node
// launched and is not ending already. An uncapped run, a run another node
// drives and one the poll ended past its harness are never read, whatever their
// streams show.
//
// Mutation: watch every running run, every capped one whichever node drives it,
// or one already ended, and a count is read.
func TestTheWatchReadsOnlyCappedRunsItsNodeDrives(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	rig.launch("uncapped")
	rig.launchWith("elsewhere", func(run *PendingRun) {
		run.Launch.TurnCap, run.LaunchNode = 3, "node-b"
	})
	ending := rig.launchCapped("ending", 3)
	if ok, err := rig.pending.MarkEndedPastHarness(t.Context(), "ending", ending.LaunchID); err != nil || !ok {
		t.Fatalf("MarkEndedPastHarness = %v, %v", ok, err)
	}
	rig.tick()
	rig.runner.Show(RequestCount{Requests: 50})
	if fired := rig.waiter.WatchTick(t.Context()); fired != 0 || len(rig.runner.Counted()) != 0 {
		t.Fatalf("the watch read %d counts and ended %d runs; want none of an uncapped run's, "+
			"another node's or one already ended", len(rig.runner.Counted()), fired)
	}
}

// A RUN ITS LAUNCHING NODE JUST OPENED TO ITS POLL IS WATCHED AT ONCE
// ([Waiter.Watch]), not from the waiter's next pass, an interval away; and a
// pass's listing that began before it was watched does not drop it.
//
// Mutation: make Watch read nothing, watch the run only once a pass has listed
// it, or let an older listing drop it, and the tick reads no count.
func TestARunJustOpenedToItsPollIsWatchedAtOnce(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	rig.launchCapped("t1", 3)
	older := rig.waiter.listing()
	rig.waiter.Watch(t.Context(), "t1")
	rig.waiter.track(nil, rig.now, older)
	rig.runner.Show(RequestCount{Requests: 4})
	if fired := rig.waiter.WatchTick(t.Context()); fired != 1 || len(rig.runner.Counted()) != 1 {
		t.Fatalf("the watch read %d counts and ended %d runs; want the run just opened ended",
			len(rig.runner.Counted()), fired)
	}
}

// A RUN WHOSE RECORD SAYS ITS WATCH ENDED IT IS ANNOUNCED BY THE POLL, as one
// past its deadline is: by the node that recorded it, should its own
// announcement not have gone out, and after a restart that forgot it.
//
// Mutation: poll a run its record says was ended at its turn cap as one still
// working, and no completion goes out.
func TestARunItsWatchEndedIsAnnouncedByThePoll(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	run := rig.launchCapped("t1", 3)
	if ok, err := rig.pending.MarkEndedAtTurnCap(t.Context(), "t1", run.LaunchID); err != nil || !ok {
		t.Fatalf("MarkEndedAtTurnCap = %v, %v", ok, err)
	}
	if fired := rig.tick(); fired != 1 {
		t.Fatalf("the poll fired %d completions of a run its watch ended, want its one", fired)
	}
}

// A RUN ITS WATCH ENDED IS COLLECTED AS PAST ITS TURN CAP, whichever count
// ended it, past the cap or with lines that may hide requests past it: its job
// is asked to end before its box is read, it fails as `turn_cap_exceeded`
// whatever it reported, says the engine ended it at its turn cap for either
// cause and never that a wall-clock cap did, and is parked on no question it
// asked on its way out, the question said in its note.
//
// Mutation: read the box before ending the job, leave the record's word out of
// the collection, word it as the deadline or as past the cap alone, or park
// it, and a case goes red.
func TestARunItsWatchEndedIsCollectedAsPastItsTurnCap(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		shown RequestCount
	}{
		{name: "past its cap", shown: RequestCount{Requests: 5, InFlight: 1}},
		{name: "with lines that may hide a request past it", shown: RequestCount{Requests: 3, Undecided: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			rig.launchCapped("t1", 3)
			rig.coordinator.countRun("swe", StatusRunning)
			rig.ask("t1", Ask{Question: "which branch?", To: AskToRequester,
				Decision: choosing("which branch?"), Branch: "wip/t1"})
			rig.tick()
			rig.runner.Show(tc.shown)
			if fired := rig.waiter.WatchTick(t.Context()); fired != 1 {
				t.Fatalf("the premise: the watch ended %d runs of a count of %+v under a cap of 3", fired, tc.shown)
			}
			rig.runner.EndsAs(Result{Text: "halfway through", JobEnd: JobEndAsked, Error: "the run was ended " +
				"on request before it finished: its harness was told to stop and exited 143"})
			askedFirst := false
			rig.runner.CollectFunc = func(context.Context) error {
				askedFirst = rig.runner.Asks() == 1
				return nil
			}

			payload, ev := rig.completion("t1")
			if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
			if !askedFirst {
				t.Fatalf("the box was read with %d requests to end its job made, want the one before",
					rig.runner.Asks())
			}
			calls := rig.resumer.calls()
			if len(calls) != 1 {
				t.Fatalf("resumed %d times, want the turn back with what its run did", len(calls))
			}
			answer := calls[0].Answer
			if calls[0].Success || !strings.Contains(answer, "turn cap of 3") ||
				!strings.Contains(answer, "while it worked, the engine's count of its record showed more steps "+
					"than the cap allows, or the record held lines too long to read that could hide them") ||
				strings.Contains(answer, "wall-clock") || !strings.Contains(answer, "It had asked: which branch?") {
				t.Errorf("the resume reads success %v and %q; want the turn cap's ending for either cause, the "+
					"question it had asked said, and no wall-clock cap", calls[0].Success, answer)
			}
			recs := rig.collected()
			if len(recs) != 1 || !recs[0].Failed || recs[0].ErrorKind != types.ExecutorErrorTurnCapExceeded {
				t.Fatalf("the run's record is %+v; want it failed as %s", recs, types.ExecutorErrorTurnCapExceeded)
			}
			if asked := rig.questions(); len(asked) != 0 || calls[0].Run.Question != "" {
				t.Errorf("announced %+v and resumed carrying %q; a run its turn cap ended asks nobody", asked,
					calls[0].Run.Question)
			}
		})
	}
}

// A JOB IN ITS PASSES AFTER THE TURN IS HELD TO ITS TURN CAP (ADR-2865): what
// they make counts on the job's stream, and past the cap the watch cuts them as
// the row's verdict, leaving the turn's answer its own: running, claimed (its
// turn resumed on its answer, where a marker's job spends most of its passes)
// or finishing. A marker its agent wrote while still at work so takes the job
// out of nothing.
//
// Mutation: leave a job in its passes, or one claimed or finishing, out of the
// watch, or end it at the cap as a working job, and it goes red.
func TestAJobInItsPassesIsHeldToItsTurnCap(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		move func(t *testing.T, rig *waiterRig, launch string)
	}{
		{name: "running"},
		{name: "claimed, its turn resumed on its answer", move: func(t *testing.T, rig *waiterRig, launch string) {
			if _, won, err := rig.pending.ClaimForResume(t.Context(), "t1", CompletionTail(launch),
				rigLease); err != nil || !won {
				t.Fatalf("ClaimForResume = %v, %v", won, err)
			}
		}},
		{name: "finishing, its ending waiting for them", move: func(t *testing.T, rig *waiterRig, _ string) {
			decided, ok, err := rig.pending.DecideEnding(t.Context(), "t1",
				Decision{License: License{WhileIn: Active, Launch: EveryLaunch}})
			if err != nil || !ok || decided.Ending == nil {
				t.Fatalf("DecideEnding = %+v, %v, %v", decided.Ending, ok, err)
			}
			if moved, err := rig.pending.MoveToFinishing(t.Context(), "t1", decided.Ending.ID); err != nil || !moved {
				t.Fatalf("MoveToFinishing = %v, %v", moved, err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaiterRig(t)
			rig.launchCapped("t1", 3)
			state := JobFinishing
			rig.polls(&state)
			rig.runner.PassCeiling = time.Hour
			rig.runner.Finishes(PassMark{Passes: []HarnessPass{PassMemory}, Bound: time.Hour})
			if fired := rig.tick(); fired != 1 || rig.get("t1").JobPasses() == nil {
				t.Fatalf("the premise: the poll fired %d and recorded %+v, want the passes recorded",
					fired, rig.get("t1").Passes)
			}
			if tc.move != nil {
				tc.move(t, rig, rig.get("t1").LaunchID)
			}
			rig.tick() // A LISTING OF THE JOB IN ITS PASSES, which the watch takes as it stands.
			rig.runner.Show(RequestCount{Requests: 50})
			if fired := rig.waiter.WatchTick(t.Context()); fired != 1 || len(rig.runner.Counted()) != 1 {
				t.Fatalf("the watch read %d counts and ended %d, want the job's passes read and cut",
					len(rig.runner.Counted()), fired)
			}
			row := rig.get("t1")
			if p := row.JobPasses(); p == nil || p.Over != PassCut || p.Why != passesPastTurnCap ||
				row.Launch.EndedAtTurnCap {
				t.Fatalf("the job reads passes %+v, ended at its cap %v; want the passes cut and the "+
					"turn's answer its own", row.Passes, row.Launch.EndedAtTurnCap)
			}
		})
	}
}
