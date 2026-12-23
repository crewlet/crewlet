package sandbox

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// neverStarted is the result of a job that failed with no model request made
// and nothing to say why; continued is whether it continued a session.
func neverStarted(continued bool) Result {
	return Result{Error: "the harness exited with status 1", NoRequest: true, Continued: continued}
}

// TWO RUNS IN A ROW THAT DO NOT START IN A SESSION TRY A FRESH ONE, AND ONLY A
// FRESH ONE THAT REACHES THE MODEL COSTS THE SESSION. Each letter is one job, in
// order, over as many turns as they take: u ended with no request and no cause,
// k on a known cause, r reached the model. A turn's count outlives it, as its
// end carries it; a job after two in a row runs in a fresh session, in the same
// turn. want is where each job ran: S the session, f a fresh one.
//
// Mutation: count a known cause or let it clear, keep the count past a run that
// reached the model, retire on the second or on a fresh run that did not start,
// leave the count standing after one, or count a collection asked again twice,
// and a row goes red.
func TestASessionNoRunStartsInIsGivenUpOnlyForAFreshOneThatReachesTheModel(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		jobs, want string
		times      int
		retired    bool
	}{
		"one that did not start":                {"u", "S", 1, false},
		"one, then one that reached the model":  {"ur", "SS", 0, false},
		"the same, then one more":               {"uru", "SSS", 1, false},
		"two, then a fresh one that reached it": {"uur", "SSf", 0, true},
		"two, then a fresh one that did not":    {"uuu", "SSf", 0, false},
		"the count starts again after it":       {"uuuu", "SSfS", 1, false},
		"and comes to two again":                {"uuuuur", "SSfSSf", 0, true},
		"a known cause between the two":         {"ukur", "SSSf", 0, true},
		"a known cause alone":                   {"kkkk", "SSSS", 0, false},
		"a known cause of the fresh one":        {"uuk", "SSf", 2, false},
		"which is tried in the session next":    {"uukur", "SSfSf", 0, true},
		"or cleared by it":                      {"uukr", "SSfS", 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var ran strings.Builder
			var run PendingRun
			times, retired := 0, false
			turn := func() {
				run = PendingRun{Base: &ConversationBase{Session: &BaseSession{SessionID: "s-1", Unstarted: times}}}
			}
			turn()
			for i, job := range tc.jobs {
				run.LaunchID, run.SessionID = string(rune('a'+i)), "s-1"
				run.Launch.SessionStart = SessionStartContinued
				_, passed := run.passedOver("s-1")
				if passed != "" {
					run.SessionID, run.Launch.SessionStart = "s-fresh", SessionStartFresh
					ran.WriteByte('f')
				} else {
					ran.WriteByte('S')
				}
				result := neverStarted(passed == "")
				if job == 'r' {
					result = Result{Success: true, Turns: 1, Continued: passed == ""}
				}
				mark, gone := startMark(run, result, job == 'k')
				if mark != nil {
					run.Unstarted = mark
					if again, _ := startMark(run, result, job == 'k'); again != nil {
						t.Fatalf("job %d's collection asked again marks %+v", i+1, *again)
					}
				}
				retired = retired || gone == "s-1"
				if ending := run.endUnstarted(); ending != nil {
					times = ending.Times
				}
				if !runEnding(run, result).Unstarted {
					turn() // nothing carries the round on: the next job is the next turn's
				}
			}
			if ran.String() != tc.want || times != tc.times || retired != tc.retired {
				t.Fatalf("jobs %s ran in %s, left the count at %d, retired %v; want %s, %d, %v", tc.jobs,
					ran.String(), times, retired, tc.want, tc.times, tc.retired)
			}
		})
	}
}

// ONLY A JOB THAT FAILED WITH NOTHING TO SAY WHY DID NOT START: one that made a
// request or is not known to have made none, one stopped, lost or parked, and
// one its ending or its box accounts for says nothing of its session.
//
// Mutation: drop a condition from didNotStart, and its case goes red.
func TestOnlyAFailureNothingAccountsForDidNotStart(t *testing.T) {
	t.Parallel()
	if !didNotStart(PendingRun{}, neverStarted(true)) {
		t.Fatal("the premise: a job that made no request and says nothing did not start")
	}
	with := func(change func(*Result)) Result {
		r := neverStarted(true)
		change(&r)
		return r
	}
	for name, tc := range map[string]struct {
		run    PendingRun
		result Result
	}{
		"its requests not known":       {result: with(func(r *Result) { r.NoRequest = false })},
		"its model not reached":        {result: with(func(r *Result) { r.ModelUnreached = true })},
		"it wrote":                     {result: with(func(r *Result) { r.OutputTokens = 1 })},
		"its harness refused in words": {result: with(func(r *Result) { r.ResumeRefused = true })},
		"out of context":               {result: with(func(r *Result) { r.ContextExhausted = true })},
		"refused by its provider":      {result: with(func(r *Result) { r.RequestRefused = true })},
		"killed for memory":            {result: with(func(r *Result) { r.OutOfMemory = true })},
		"ended on request":             {result: with(func(r *Result) { r.JobEnd = JobEndAsked })},
		"stopped by its guard":         {result: with(func(r *Result) { r.Unbridged = true })},
		"stopped by a person":          {run: PendingRun{Stop: &RunStop{}}, result: neverStarted(true)},
		"lost with its host":           {run: PendingRun{Lost: &JobLoss{}}, result: neverStarted(true)},
		"parked on a question":         {run: PendingRun{Question: "which one?"}, result: neverStarted(true)},
	} {
		if didNotStart(tc.run, tc.result) {
			t.Errorf("a job %s reads as one that did not start", name)
		}
	}
}

// A CONVERSATION'S SESSION IS SET ASIDE BY THE SECOND RUN AND KEPT: the first
// turn's end left the count, so this turn's first job is the second in a row,
// its resume is told to carry the round on, no launch of the turn continues the
// session, and the row spends nothing. The fresh run's end then decides: it
// reaches the model and the session is retired, or it does not, keeps no
// session of its own, and the turn's end says the count starts again.
//
// Mutation: drop markStart from the collection, passedOver's set-aside case, the
// base's count, or the refusal to keep a session no model read, and it goes red.
func TestAConversationsSessionIsSetAsideThenRetiredOnlyByAFreshRunThatWorked(t *testing.T) {
	t.Parallel()
	for name, works := range map[string]bool{"the fresh run works": true, "the fresh run does not start": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, _ := conversingRig(t)
				ctx := t.Context()
				base := logbook.endedTurn(t, "b1", "s-base", "the base's transcript")
				read := NewConversationBase(executorkeep.ConversationHead{Session: &base, ReadThrough: logbook.readNow(),
					Absorbs: []string{base.Turn}, Unstarted: 1}, []string{base.Turn})
				if _, err := rig.coordinator.Launch(ctx, rig.manager, continuingBase("t2", read)); err != nil {
					t.Fatalf("the first launch: %v", err)
				}
				rig.suspend("t2")
				rig.runner.Session.Archive.SessionID = "s-base" // continued, so what its box packs
				rig.runner.Finish(neverStarted(true))
				collectHeld(t, rig, "t2")

				run := rig.get("t2")
				if m := run.Unstarted; m == nil || !m.Aside || m.Session != "s-base" || len(run.SpentSessions) != 0 {
					t.Fatalf("the row marks %+v and spends %+v, want s-base set aside and nothing spent", m,
						run.SpentSessions)
				}
				if continued, why := rig.coordinator.ContinuedCapture(ctx, "t2", RestorerUnder(rig.runner, "")); continued.Base != nil ||
					continued.Capture.SessionID != "" || !strings.Contains(why, "set aside") {
					t.Fatalf("the relaunch continues base %+v, capture %+v (%q), want neither, saying it is set aside",
						continued.Base, continued.Capture, why)
				}

				fresh := run
				fresh.LaunchID, fresh.SessionID = "job-2", "s-fresh"
				fresh.Launch.SessionStart = SessionStartFresh
				result := neverStarted(false)
				if works {
					result = Result{Success: true, Turns: 1}
				}
				after, err := rig.coordinator.markStart(ctx, fresh, result)
				if err != nil {
					t.Fatalf("markStart: %v", err)
				}
				want := []executorkeep.SpentSession(nil)
				if works {
					want = spentAs("s-base", executorkeep.LossResumeUnstarted)
				}
				if stored := rig.get("t2"); !slices.Equal(stored.SpentSessions, want) ||
					!slices.Equal(after.SpentSessions, want) {
					t.Errorf("the row spends %+v, want %+v", stored.SpentSessions, want)
				}
				if said := after.endUnstarted(); said == nil || *said != (executorkeep.Unstarted{Session: "s-base"}) {
					t.Errorf("the turn's end says %+v, want the count of s-base cleared", said)
				}
			})
		})
	}
}

// A RUN WHOSE ENDING NAMES ITS OWN CAUSE SAYS NOTHING OF ITS SESSION: the engine's
// classification of it is asked, of a failed run alone.
//
// Mutation: drop endingKnown from markStart, and it goes red.
func TestARunThatSaidWhyItEndedIsNotCountedAgainstItsSession(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		known := true
		rig, _, keep := keepingRigWith(t, func(o *CoordinatorOptions) {
			o.EndingKnown = func(_ context.Context, _ PendingRun, ended RunEnding) bool {
				return known && !ended.Success
			}
		})
		run := rig.launchKept(t, "t1")
		run.SessionID, run.Launch.SessionStart = "s-1", SessionStartContinued
		if after, err := rig.coordinator.markStart(t.Context(), run, neverStarted(true)); err != nil || after.Unstarted != nil {
			t.Fatalf("a run that ended on a known cause marks %+v (%v), want nothing", after.Unstarted, err)
		}
		known = false
		if after, err := rig.coordinator.markStart(t.Context(), run, neverStarted(true)); err != nil ||
			after.Unstarted == nil || after.Unstarted.Times != 1 || after.Unstarted.Aside {
			t.Fatalf("one that named none marks %+v (%v), want one run counted", after.Unstarted, err)
		}
		// AND A SESSION IT STARTED ITSELF, which no model read, is not kept.
		rig.runner.Finish(neverStarted(false))
		collectHeld(t, rig, "t1")
		if got := rig.get("t1"); got.Capture != nil || got.Kept != nil || len(keep.uploads()) != 0 {
			t.Errorf("a run that never started kept %+v of its own session, want nothing", got.Capture)
		}
	})
}
