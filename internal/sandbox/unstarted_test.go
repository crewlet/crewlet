package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// neverStarted is the result of a job that failed before its turn began, with
// nothing to say why; continued is whether it continued a session.
func neverStarted(continued bool) Result {
	return Result{Error: "the harness exited with status 1", NotStarted: true, Continued: continued}
}

// TWO RUNS IN A ROW THAT DO NOT START IN A SESSION TRY A FRESH ONE, AND ONLY A FRESH ONE
// ITS MODEL ANSWERS COSTS THE SESSION. Each letter is one job, over as many turns as
// they take: u ended before its turn began, with no cause; k on a known cause; o its own
// script refused it; l its turn begun and its request refused, as an outage ends; w its
// harness refused the session for what a person can undo; r its model answered; R and U
// as r and u, on another entry. A job after two in a row runs in a fresh session, in the
// same turn. want is where each ran: S the session, f a fresh one.
//
// Mutation: count a known cause or a script's own refusal, or let one clear, drop the
// count at a turn that learned nothing, keep it past an answer, retire on the second, on
// a fresh run that did not start or on another entry's, or count a collection asked
// again twice or an undoable refusal once, and a row goes red.
func TestASessionNoRunStartsInIsGivenUpOnlyForAFreshOneItsModelAnswers(t *testing.T) {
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
		"our script's refusals alone":           {"oooo", "SSSS", 0, false},
		"one between the two":                   {"uour", "SSSf", 0, true},
		"one of the fresh one":                  {"uuo", "SSf", 2, false},
		"which is tried in the session after":   {"uuour", "SSfSf", 0, true},
		"a fresh one on another entry":          {"uuR", "SSf", 2, false},
		"and one that did not start there":      {"uuU", "SSf", 2, false},
		"a refused request between the two":     {"ulur", "SSSf", 0, true},
		"a refused request of the fresh one":    {"uulur", "SSfSf", 0, true},
		"one refused for what can be undone":    {"wr", "Sf", 0, true},
		"undone, where the fresh one failed":    {"wkr", "SfS", 0, false},
		"and one that stays refused":            {"wkwr", "SfSf", 0, true},
		"or whose fresh one did not start":      {"wu", "Sf", 0, false},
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
				run.Launch.SessionStart, run.Launch.ProviderKey = SessionStartContinued, "plan"
				if job == 'R' || job == 'U' {
					run.Launch.ProviderKey = "spare"
				}
				_, passed := run.passedOver("s-1")
				if passed != "" {
					run.SessionID, run.Launch.SessionStart = "s-fresh", SessionStartFresh
					ran.WriteByte('f')
				} else {
					ran.WriteByte('S')
				}
				result := neverStarted(passed == "")
				if job == 'r' || job == 'R' {
					result = Result{Success: true, Turns: 1, Continued: passed == ""}
				}
				known := job == 'k'
				result.SessionUnasked = job == 'o'
				result.ResumeWithheld = job == 'w'
				if job == 'l' {
					result.NotStarted, result.Turns = false, 1
				}
				mark, gone := startMark(run, result, known)
				if mark != nil {
					run.Unstarted = mark
					if again, _ := startMark(run, result, known); again != nil {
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
// Mutation: drop a condition from didNotStart, or go by all the output a job is charged, and its
// case goes red.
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
	if !didNotStart(PendingRun{}, with(func(r *Result) { r.OutputTokens, r.OutputBeside = 7, 7 })) {
		t.Error("what another session wrote beside a job reads as the job's own answer")
	}
	for name, tc := range map[string]struct {
		run    PendingRun
		result Result
	}{
		"its turn begun, or not known": {result: with(func(r *Result) { r.NotStarted = false })},
		"its model not reached":        {result: with(func(r *Result) { r.ModelUnreached = true })},
		"it wrote":                     {result: with(func(r *Result) { r.OutputTokens, r.OutputBeside = 8, 7 })},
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

// A SESSION OUR SCRIPT NEVER HAD ITS HARNESS OPEN IS NOT KEPT where the run was to
// begin it, though the refusal counts against none: it holds nothing. One the run
// was to continue stays the conversation's.
//
// Mutation: say such a run is not known not to have started, and it goes red.
func TestARunItsScriptRefusedKeepsNoSessionOfItsOwn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		run       PendingRun
		continued bool
		want      bool
	}{
		"one of its own":         {want: true},
		"one it was to continue": {continued: true},
		"one beside a set-aside one": {run: PendingRun{SessionID: "s-fresh", Unstarted: &UnstartedMark{
			Unstarted: executorkeep.Unstarted{Session: "s-1", Times: 2}, Aside: true}}, want: true},
	} {
		result := neverStarted(tc.continued)
		result.SessionUnasked = true
		if got := keepsNothing(tc.run, result); got != tc.want {
			t.Errorf("%s: nothing is kept: %v, want %v", name, got, tc.want)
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

// jobOf runs the job turn's row holds now to result and leaves its row in place,
// its session the one the job was launched in. saved, where set, is what the job
// shows as a save of it is taken first; lost, where set, is what takes it with its
// host, result what it had shown by then.
func jobOf(t *testing.T, rig *coordRig, turn string, saved *Result, result Result, lost LossCause) {
	t.Helper()
	rig.suspend(turn)
	run := rig.get(turn)
	rig.runner.Session.Archive.SessionID = run.startedIn()
	if saved != nil {
		rig.handOver(t, turn, HandedSecrets{Values: []string{handedToken}})
		rig.runner.Answers(*saved)
		// BY THE INTERVAL AND BY A DRAIN, beside a session set aside alike: one not
		// answered yet is put off, never taken in the other's place.
		want, held := saveLanded, run.besideSetAside() && !saved.reached()
		if held {
			want = saveNotYet
		}
		for at, edit := range map[string]func(*saveJob){"the interval's": nil,
			"a drain's": func(j *saveJob) { j.drainEnd = rig.coordinator.now().Add(time.Minute) }} {
			if out := saveOf(rig, turn, edit); out.class != want {
				t.Fatalf("%s save came to %+v, want %s", at, out, want)
			}
			if !held {
				break // taken once
			}
		}
	}
	if lost == "" {
		rig.runner.Finish(result)
		collectHeld(t, rig, turn)
		return
	}
	rig.runner.Lose(result)
	if marked, err := rig.pending.MarkLost(t.Context(), turn, run.LaunchID, JobLoss{Cause: lost,
		Node: run.LaunchNode, At: rig.now}); err != nil || !marked {
		t.Fatalf("MarkLost = %v, %v", marked, err)
	}
	if _, _, err := rig.pending.DecideEnding(t.Context(), turn, Decision{Reason: string(lost),
		License: License{WhileIn: Active, Launch: EveryLaunch}, Reclaim: true}); err != nil {
		t.Fatalf("DecideEnding: %v", err)
	}
	if err := rig.coordinator.keepLostSession(t.Context(), rig.get(turn), true); err != nil {
		t.Fatalf("keepLostSession: %v", err)
	}
	rig.awaitKeeps()
}

// endedOnLog ends turn as failed, on the log.
func endedOnLog(t *testing.T, rig *coordRig, turn string) {
	t.Helper()
	if _, err := rig.coordinator.OweEnd(t.Context(), turn,
		executorkeep.Ending{Outcome: executorkeep.OutcomeFailed}, EndFacts{}); err != nil {
		t.Fatalf("OweEnd: %v", err)
	}
	if _, err := rig.coordinator.publishEnd(t.Context(), rig.get(turn)); err != nil {
		t.Fatalf("publishEnd: %v", err)
	}
}

// saidItself is an EndingKnown that knows every cause but the bare exit of
// [neverStarted].
func saidItself(_ context.Context, _ PendingRun, ended RunEnding) bool {
	return ended.Error != neverStarted(false).Error
}

// A CONVERSATION SET ASIDE IS STILL ITS CONVERSATION'S HEAD UNTIL A FRESH RUN'S
// MODEL ANSWERS, whatever ended the fresh run and whichever save found it at work:
// its session, which holds its brief alone, is never the head, nor on the turn's
// row, over the one that holds the work. One whose model answered is the head,
// however it ended, its host lost under it included.
//
// Mutation: keep a fresh run's session on any known cause, on a request made, on
// a loss or by a save before its model answered, or keep none a model answered
// in, its stream the only sign, and a row goes red.
func TestAConversationSetAsideStaysTheHeadUntilAFreshRunsModelAnswers(t *testing.T) {
	t.Parallel()
	failed := func(why string, change func(*Result)) Result {
		r := Result{Error: why}
		change(&r)
		return r
	}
	// WHAT A REFUSED REQUEST LEAVES, as Pi's and Kimi Code's recorded rate limits
	// do: one turn counted, no token written.
	asked := func(r *Result) { r.Turns = 1 }
	nothing, called := &Result{}, &Result{ModelAnswered: true}
	for name, tc := range map[string]struct {
		saved *Result
		fresh Result
		lost  LossCause
		entry string // the entry the fresh run is on, "" for the session's own
		keeps bool   // the fresh run's session is the head
		stays bool   // the session set aside is not retired, though it is kept
		times int    // the count the turn's end leaves the session set aside
	}{
		"nothing to say why":                 {fresh: neverStarted(false)},
		"a rate limit":                       {times: 2, fresh: failed("Error 429", asked)},
		"a refused key":                      {times: 2, fresh: failed("API Error: 401", asked)},
		"its model not reached":              {times: 2, fresh: failed("fetch failed", func(r *Result) { r.NotStarted, r.ModelUnreached = true, true })},
		"killed for memory":                  {times: 2, fresh: failed("killed", func(r *Result) { r.OutOfMemory = true })},
		"ended on request":                   {times: 2, fresh: failed("ended", func(r *Result) { r.JobEnd = JobEndAsked })},
		"its guard":                          {times: 2, fresh: failed("unbridged", func(r *Result) { r.Unbridged = true })},
		"lost with its engine":               {times: 2, lost: LossEngineRestarted},
		"saved, then nothing to say why":     {saved: nothing, fresh: neverStarted(false)},
		"saved, then ended on request":       {times: 2, saved: nothing, fresh: failed("ended", func(r *Result) { r.JobEnd = JobEndAsked })},
		"saved, then lost with its engine":   {times: 2, saved: nothing, lost: LossEngineRestarted},
		"saved, then its box gone":           {times: 2, saved: nothing, lost: LossBoxGone},
		"answered, saved, then its box gone": {keeps: true, saved: called, lost: LossBoxGone},
		"it worked":                          {keeps: true, fresh: Result{Success: true, Turns: 1, OutputTokens: 9}},
		"it worked on another entry": {keeps: true, stays: true, times: 2, entry: "spare",
			fresh: Result{Success: true, Turns: 1, OutputTokens: 9}},
		"it wrote, then hit a limit": {keeps: true, fresh: failed("Error 429",
			func(r *Result) { r.Turns, r.OutputTokens = 2, 9 })},
		"killed for memory after a tool call, no result line": {keeps: true, fresh: failed("killed",
			func(r *Result) { r.OutOfMemory, r.ModelAnswered = true, true })},
		"stopped by its guard after one": {keeps: true, fresh: failed("unbridged",
			func(r *Result) { r.Unbridged, r.ModelAnswered = true, true })},
		"lost after one":          {keeps: true, lost: LossEngineRestarted, fresh: Result{ModelAnswered: true}},
		"it wrote, then was lost": {keeps: true, lost: LossEngineRestarted, fresh: Result{OutputTokens: 9}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, _ := conversingRigWith(t, func(o *CoordinatorOptions) {
					taking(thisProcess, newTakerStore())(o)
					o.Saves = memory.NewFleet()
				})
				rig.runner.SavesSessions = true
				rig.coordinator.endingKnown = saidItself
				logbook.endedTurn(t, "b1", "s-base", "the base's transcript")
				logbook.says("b1", executorkeep.Unstarted{Session: "s-base", Times: 1})
				first := continuingBase("t2", logbook.readOf("chat:D1"))
				if _, err := rig.coordinator.Launch(t.Context(), rig.manager, first); err != nil {
					t.Fatalf("the first launch: %v", err)
				}
				jobOf(t, rig, "t2", nil, neverStarted(true), "")
				again := continuingBase("t2", nil)
				if tc.entry != "" {
					again.ProviderKey = tc.entry
				}
				if _, err := rig.coordinator.Launch(t.Context(), rig.manager, again); err != nil {
					t.Fatalf("the relaunch: %v", err)
				}
				fresh := rig.get("t2").startedIn()
				if fresh == "" || fresh == "s-base" {
					t.Fatalf("the premise: the relaunch runs in session %q, want one of its own", fresh)
				}
				jobOf(t, rig, "t2", tc.saved, tc.fresh, tc.lost)
				endedOnLog(t, rig, "t2")

				want, spent := "s-base", []executorkeep.SpentSession(nil)
				switch {
				case tc.keeps && tc.stays:
					want = fresh
				case tc.keeps:
					want, spent = fresh, spentAs("s-base", executorkeep.LossResumeUnstarted)
				}
				for _, c := range logbook.capturesOf("t2") {
					if c.Stamp.SessionID == fresh && !tc.keeps {
						t.Errorf("a capture of the fresh session took the row (%+v), want none before an answer", c)
					}
				}
				if head, _ := logbook.headRow("chat:D1"); head.SessionID != want {
					t.Errorf("the conversation's head is session %q, want %q", head.SessionID, want)
				}
				// AND NO LATER TURN COMES BACK TO IT, whatever entry that runs under: a
				// fresh session kept absorbs the one set aside, as any newer one does.
				if _, there := logbook.row("b1"); there && tc.keeps {
					t.Error("the turn of the session set aside is still there beside the fresh one kept")
				}
				ended := logbook.endingOf("t2")
				if ended.Unstarted == nil || *ended.Unstarted != (executorkeep.Unstarted{Session: "s-base", Times: tc.times}) {
					t.Errorf("the turn's end says %+v, want s-base counted %d", ended.Unstarted, tc.times)
				}
				if !slices.Equal(ended.SpentSessions, spent) {
					t.Errorf("the turn's end spends %+v, want %+v", ended.SpentSessions, spent)
				}
			})
		})
	}
}

// THE FRESH RUN WAITS FOR ITS ROOM AS ANY LAUNCH DOES: the job that did not start
// gave its room back, so on a node full since, the relaunch waits, runs in the
// turn's own box once there is room, and still leaves the session set aside. A stop
// while it waits ends the turn with nothing run, and that session still the head.
//
// Mutation: let the relaunch in without room, drop the mark at the relaunch, or
// start a job for a row the stop ended, and it goes red.
func TestTheFreshRunWaitsForRoomAndAStopEndsIt(t *testing.T) {
	t.Parallel()
	for name, stopped := range map[string]bool{"room is given back": false, "stopped while it waits": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				budget := NewBoxBudget(memoryRoom(4), nil)
				rig, logbook, _ := conversingRigWith(t, func(o *CoordinatorOptions) { o.BoxBudget = budget })
				rig.coordinator.endingKnown = saidItself
				logbook.endedTurn(t, "b1", "s-base", "the base's transcript")
				logbook.says("b1", executorkeep.Unstarted{Session: "s-base", Times: 1})
				first := continuingBase("t2", logbook.readOf("chat:D1"))
				first.BoxRoom = memoryRoom(3)
				if _, err := rig.coordinator.Launch(t.Context(), rig.manager, first); err != nil {
					t.Fatalf("the first launch: %v", err)
				}
				jobOf(t, rig, "t2", nil, neverStarted(true), "")
				before, jobs := rig.get("t2"), len(rig.runner.Started())
				rig.pastItsWait()
				// CLAIMED FOR ITS RESUME, as the turn that relaunches holds its row.
				if _, won, err := rig.pending.ClaimForResume(t.Context(), "t2", CompletionTail(before.LaunchID),
					rigLease); err != nil || !won {
					t.Fatalf("ClaimForResume = %v, %v", won, err)
				}

				other, err := budget.Admit(t.Context(), memoryRoom(4), nil,
					func() { t.Error("the job that did not start holds its room") })
				if err != nil {
					t.Fatal(err)
				}
				other.Bind("box-other", "job-other")
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				again := continuingBase("t2", nil)
				again.BoxRoom = memoryRoom(3)
				launched := make(chan error, 1)
				go func() {
					_, err := rig.coordinator.Launch(ctx, rig.manager, again)
					launched <- err
				}()
				synctest.Wait()
				if waits := rig.coordinator.RoomWaits(); waits.Launches != 1 || len(rig.runner.Started()) != jobs ||
					rig.get("t2").RoomWaitSince.IsZero() {
					t.Fatalf("on a full node the relaunch waits %+v with %d jobs started, want it waiting and %d", waits,
						len(rig.runner.Started()), jobs)
				}
				if stopped {
					if err := rig.coordinator.StopSeat(t.Context(), "swe", RunStop{}); err != nil {
						t.Fatalf("StopSeat: %v", err)
					}
				}
				budget.Release("box-other")
				if err := <-launched; (err != nil) != stopped {
					t.Fatalf("the relaunch returned %v, stopped %v", err, stopped)
				}
				if waits := rig.coordinator.RoomWaits(); waits != (RoomWaits{}) {
					t.Errorf("the relaunch is still counted waiting: %+v", waits)
				}
				if stopped {
					if n := len(rig.runner.Started()); n != jobs {
						t.Errorf("%d jobs were started, want none after the stop", n-jobs)
					}
					if head, _ := logbook.headRow("chat:D1"); head.SessionID != "s-base" {
						t.Errorf("the conversation's head is session %q, want s-base", head.SessionID)
					}
					return
				}
				run := rig.get("t2")
				if m := run.Unstarted; m == nil || !m.Aside || m.Session != "s-base" || run.startedIn() == "s-base" ||
					run.SandboxID != before.SandboxID || run.BoxRoom != memoryRoom(3) {
					t.Errorf("the relaunch runs in session %q of box %s holding %v, its row marking %+v; want a fresh one "+
						"in box %s holding 3, s-base set aside", run.startedIn(), run.SandboxID, run.BoxRoom, m, before.SandboxID)
				}
			})
		})
	}
}

// A SAVE THAT CANNOT READ WHETHER THE MODEL ANSWERED SAYS SO EVERY TIME, with its
// run and how many in a row, and is taken as soon as it can: a box whose stream is
// never readable is never silently unsaved.
//
// Not parallel: it captures the process-wide logger ([captureLogs]).
//
// Mutation: warn of it once, or take an unread answer for one, and it goes red.
func TestASaveThatCannotReadAnAnswerSaysSoEveryTime(t *testing.T) {
	logs := captureLogs(t)
	inBubble(t, func(t *testing.T) {
		rig, _, _ := savingRig(t, memory.NewFleet(), newTakerStore())
		run := rig.launchKept(t, "t1")
		if err := rig.pending.MarkUnstarted(t.Context(), "t1", UnstartedMark{Launch: "an-earlier-job", Aside: true,
			Unstarted: executorkeep.Unstarted{Session: "s-aside", Times: 2}}); err != nil {
			t.Fatalf("MarkUnstarted: %v", err)
		}
		offer := func() {
			// POLLED UNTIL ONE IS DUE, as the waiter does: a memory no offer came for
			// in an hour is forgotten, and its count with it.
			rig.runner.Stream(rig.provider.Box(run.SandboxID), 64)
			for range 100 {
				if rig.now = rig.now.Add(rigSaveInterval); offerOf(t, rig, "t1") {
					return
				}
			}
			t.Fatal("no save was started")
		}
		rig.runner.CollectErr = errors.New("the box's stream could not be opened")
		for n := 1; n <= 3; n++ {
			offer()
			said := 0
			for line := range strings.Lines(logs.String()) {
				if strings.Contains(line, "could not be opened") && strings.Contains(line, "turn_id=t1") &&
					strings.Contains(line, "failures="+strconv.Itoa(n)) {
					said++
				}
			}
			if said != 1 || len(rig.runner.Takes()) != 0 {
				t.Fatalf("attempt %d in a row said so %d times and took %d saves, want 1 and none:\n%s", n, said,
					len(rig.runner.Takes()), logs.String())
			}
		}
		rig.runner.CollectErr = nil
		rig.runner.Answers(Result{ModelAnswered: true})
		offer()
		if len(rig.runner.Takes()) != 1 {
			t.Fatalf("once the answer was read %d saves were taken, want one", len(rig.runner.Takes()))
		}
	})
}

// A RUN LOST AFTER ITS MODEL ANSWERED CLEARS THE COUNT of the session it ran in,
// as one collected does: read off its box as it is lost, or by a save while it
// worked, whose host may go next. Uncleared, one more failure would set aside a
// session that has just worked.
//
// Mutation: ask either read only beside a session set aside, and a case goes red.
func TestARunLostAfterItAnsweredClearsTheCount(t *testing.T) {
	t.Parallel()
	answered := Result{ModelAnswered: true, Continued: true}
	for name, tc := range map[string]struct {
		saved *Result
		shown Result
		lost  LossCause
		times int
	}{
		"its engine restarted":             {shown: answered, lost: LossEngineRestarted},
		"its engine, before any answer":    {shown: Result{Continued: true}, lost: LossEngineRestarted, times: 1},
		"saved at work, then its box gone": {saved: &answered, lost: LossBoxGone},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, _ := conversingRigWith(t, func(o *CoordinatorOptions) {
					taking(thisProcess, newTakerStore())(o)
					o.Saves = memory.NewFleet()
				})
				rig.runner.SavesSessions = true
				logbook.endedTurn(t, "b1", "s-base", "the base's transcript")
				logbook.says("b1", executorkeep.Unstarted{Session: "s-base", Times: 1})
				if _, err := rig.coordinator.Launch(t.Context(), rig.manager,
					continuingBase("t2", logbook.readOf("chat:D1"))); err != nil {
					t.Fatalf("the launch: %v", err)
				}
				jobOf(t, rig, "t2", tc.saved, tc.shown, tc.lost)
				if said := rig.get("t2").endUnstarted(); said == nil ||
					*said != (executorkeep.Unstarted{Session: "s-base", Times: tc.times}) {
					t.Errorf("the turn says %+v of its session, want it counted %d", said, tc.times)
				}
			})
		})
	}
}

// EVERY READ THAT ENDS A RUN ASKS WHETHER ITS MODEL ANSWERED, not its collection
// alone: a person's stop, a loss whose round is carried on, and one whose turn's
// end was owed before its box was read. A run counted against the session is
// cleared by the answer, on the row its round goes on from and in what the turn's
// end says, and stands where there was none.
//
// Mutation: take the ask out of any of the three reads, or publish a lost run's end
// off the row as it stood before its read, and that case goes red.
func TestEveryReadThatEndsARunAsksWhetherItsModelAnswered(t *testing.T) {
	t.Parallel()
	failed := executorkeep.Ending{Outcome: executorkeep.OutcomeFailed}
	lose := func(t *testing.T, rig *coordRig, shown Result) {
		t.Helper()
		run := rig.get("t2")
		rig.runner.Lose(shown)
		if marked, err := rig.pending.MarkLost(t.Context(), "t2", run.LaunchID, JobLoss{Cause: LossEngineRestarted,
			Node: run.LaunchNode, At: rig.now}); err != nil || !marked {
			t.Fatalf("MarkLost = %v, %v", marked, err)
		}
	}
	decide := func(t *testing.T, rig *coordRig) PendingRun {
		t.Helper()
		run, _, err := rig.pending.DecideEnding(t.Context(), "t2", Decision{Reason: "ended",
			License: License{WhileIn: Active, Launch: EveryLaunch}, Reclaim: true})
		if err != nil {
			t.Fatalf("DecideEnding: %v", err)
		}
		return run
	}
	said := func(rig *coordRig, logbook *conversationLog) *executorkeep.Unstarted {
		return logbook.endingOf("t2").Unstarted
	}
	for name, end := range map[string]func(t *testing.T, rig *coordRig, logbook *conversationLog, shown Result) *executorkeep.Unstarted{
		"stopped by a person": func(t *testing.T, rig *coordRig, logbook *conversationLog, shown Result) *executorkeep.Unstarted {
			rig.runner.Finish(shown)
			if err := rig.coordinator.StopSeat(t.Context(), "swe", RunStop{By: "founder"}); err != nil {
				t.Fatalf("StopSeat: %v", err)
			}
			rig.fireRetries() // the job is ended and read off the stop's frame
			rig.awaitKeeps()
			rig.fireRetries()
			return said(rig, logbook)
		},
		"lost, its round carried on": func(t *testing.T, rig *coordRig, _ *conversationLog, shown Result) *executorkeep.Unstarted {
			lose(t, rig, shown)
			var row *executorkeep.Unstarted
			rig.resumer.during = func(ctx context.Context, _ PendingRun) {
				if run, ok, err := rig.pending.Get(ctx, "t2"); err != nil || !ok {
					t.Errorf("the row as its round goes on: %v, %v", ok, err)
				} else {
					row = run.endUnstarted()
				}
			}
			payload, ev := rig.completion("t2")
			if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
			return row
		},
		"lost, its end owed": func(t *testing.T, rig *coordRig, logbook *conversationLog, shown Result) *executorkeep.Unstarted {
			lose(t, rig, shown)
			if _, err := rig.coordinator.OweEnd(t.Context(), "t2", failed, EndFacts{}); err != nil {
				t.Fatalf("OweEnd: %v", err)
			}
			if err := rig.coordinator.finishEnding(t.Context(), decide(t, rig), Fence{}, true, false); err != nil {
				t.Fatalf("finishEnding: %v", err)
			}
			return said(rig, logbook)
		},
	} {
		for _, answered := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, answered %v", name, answered), func(t *testing.T) {
				t.Parallel()
				inBubble(t, func(t *testing.T) {
					rig, logbook, _ := conversingRigWith(t, func(o *CoordinatorOptions) {
						taking(thisProcess, newTakerStore())(o)
						o.Saves = memory.NewFleet()
					})
					rig.runner.SavesSessions = true
					logbook.endedTurn(t, "b1", "s-base", "the base's transcript")
					logbook.says("b1", executorkeep.Unstarted{Session: "s-base", Times: 1})
					if _, err := rig.coordinator.Launch(t.Context(), rig.manager,
						continuingBase("t2", logbook.readOf("chat:D1"))); err != nil {
						t.Fatalf("the launch: %v", err)
					}
					rig.suspend("t2")
					rig.runner.Session.Archive.SessionID = "s-base"
					got := end(t, rig, logbook, Result{Continued: true, ModelAnswered: answered})
					rig.awaitKeeps()
					want := executorkeep.Unstarted{Session: "s-base", Times: 1}
					if answered {
						want.Times = 0
					}
					if got == nil || *got != want {
						t.Errorf("the run's end says %+v of its session, want %+v", got, want)
					}
				})
			})
		}
	}
}

// A LOST RUN WHOSE STREAM COULD NOT BE READ SAYS WHAT THAT LEAVES UNDECIDED: the
// runs counted against its session stand, and beside a session set aside nothing
// of the fresh run is kept, neither of which anything else would say.
//
// Mutation: drop the warning, or either of its two clauses, and a case goes red.
//
// Not parallel: it captures the process-wide logger ([captureLogs]).
func TestALostRunWhoseAnswerCannotBeReadSaysWhatThatLeaves(t *testing.T) {
	const stand, dropped = "the runs counted against its session stand", "nothing of the fresh run is kept"
	for name, c := range map[string]struct {
		mark        UnstartedMark
		says, never []string
	}{
		"in the session counted": {mark: UnstartedMark{Unstarted: executorkeep.Unstarted{Session: "s-1", Times: 1}},
			says: []string{stand}, never: []string{dropped}},
		"beside one set aside": {mark: UnstartedMark{Unstarted: executorkeep.Unstarted{Session: "s-base", Times: 2}, Aside: true},
			says: []string{stand, dropped}},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			inBubble(t, func(t *testing.T) {
				rig, _, _ := keepingRig(t)
				run := rig.launchKept(t, "t1")
				run.SessionID, run.Unstarted = "s-1", &c.mark
				if !run.asksAnswer() {
					t.Fatal("the premise: the read of this run asks whether its model answered")
				}
				rig.runner.CollectErr = errBoxBlip
				spooled, _, err := rig.coordinator.readLost(t.Context(), run)
				if err != nil {
					t.Fatalf("the lost run's read: %v", err)
				}
				rig.coordinator.keepLater(t.Context(), spooled)
				rig.awaitKeeps()
			})
			var lines []string
			for line := range strings.Lines(logs.String()) {
				if strings.Contains(line, "sandbox_lost_run_unread") {
					lines = append(lines, line)
				}
			}
			if len(lines) != 1 || !strings.Contains(lines[0], "level=WARN") || !strings.Contains(lines[0], errBoxBlip.Error()) {
				t.Fatalf("the read logged %q, want one warning naming why the stream could not be read", lines)
			}
			for _, words := range c.says {
				if !strings.Contains(lines[0], words) {
					t.Errorf("the warning does not say %q: %s", words, lines[0])
				}
			}
			for _, words := range c.never {
				if strings.Contains(lines[0], words) {
					t.Errorf("the warning says %q of a run kept as any other: %s", words, lines[0])
				}
			}
		})
	}
}

// A ROUND THAT CALLED A TOOL IS NOT COUNTED, whatever its job's stream shows: the
// bridge's own log says it acted, where a release's events are none this build
// knows, and carried on afresh it would act twice.
//
// Mutation: count without asking the round's log, and it goes red.
func TestARoundThatActedIsNotCountedAgainstItsSession(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, _, _ := keepingRig(t)
		run := rig.launchKept(t, "t1")
		if took, err := rig.pending.AppendBridgeCall(t.Context(), "t1", BridgeAppend{Launch: run.LaunchID,
			Round: run.Round, Call: BridgeCall{Name: "send_message"}}); err != nil || !took {
			t.Fatalf("the premise: the round's call was logged %v, %v", took, err)
		}
		run.SessionID, run.Launch.SessionStart = "s-1", SessionStartContinued
		if after, err := rig.coordinator.markStart(t.Context(), run, neverStarted(true)); err != nil || after.Unstarted != nil {
			t.Fatalf("a round that called a tool marks %+v (%v), want nothing", after.Unstarted, err)
		}
	})
}

// THE COUNT OUTLIVES A TURN THAT ENDED ON A KNOWN CAUSE, over the log: its end
// absorbs the row whose end said the count, so it says it again, and the next
// run that does not start is the second.
//
// Mutation: say nothing on the end of a turn that learned nothing, and it goes
// red.
func TestAKnownCauseBetweenTwoTurnsKeepsTheCountOnTheLog(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _ := conversingRig(t)
		rig.coordinator.endingKnown = saidItself
		logbook.endedTurn(t, "b1", "s-base", "the base's transcript")
		limit := Result{Error: "Error 429", Turns: 1, Continued: true}
		for _, step := range []struct {
			turn   string
			result Result
			times  int
		}{{"t1", neverStarted(true), 1}, {"t2", limit, 1}, {"t3", limit, 1}, {"t4", neverStarted(true), 2}} {
			if _, err := rig.coordinator.Launch(t.Context(), rig.manager,
				continuingBase(step.turn, logbook.readOf("chat:D1"))); err != nil {
				t.Fatalf("%s: %v", step.turn, err)
			}
			if ran := rig.get(step.turn).startedIn(); ran != "s-base" {
				t.Fatalf("the premise: %s ran in session %s, want s-base continued", step.turn, ran)
			}
			jobOf(t, rig, step.turn, nil, step.result, "")
			endedOnLog(t, rig, step.turn)
			finish(t, rig, step.turn)
			rig.coordinator.syncSeat(t.Context(), "swe")
			logbook.holdsArchive(step.turn, "the transcript of "+step.turn)
			head := logbook.readOf("chat:D1")
			if got := logbook.head("chat:D1"); got != step.turn || head.Session.SessionID != "s-base" ||
				head.Session.Unstarted != step.times {
				t.Fatalf("after %s the head is turn %s, session %s counted %d; want s-base counted %d", step.turn,
					got, head.Session.SessionID, head.Session.Unstarted, step.times)
			}
		}
	})
}

// A SESSION WITHHELD GOES ON FROM ITS KEPT COPY ONCE ITS KEY IS BACK, whatever ran in
// the box since: the conversation's next turn runs in the box its last one left, is
// refused the session and carried on in a fresh one there, whose model refuses the
// same new key. The turn after resumes the first session, handed the archive of it,
// never the box's own copy, which another session's run was the last to touch.
//
// Mutation: retire the session on the refusal, or on a fresh run no model answered,
// or carry no archive with it, and it goes red.
func TestAWithheldSessionGoesOnFromItsArchiveAfterAFreshRunInItsBoxFailed(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, _, _, m := keepingNode(t, 32<<30)
		rig.coordinator.endingKnown = saidItself
		launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
		run := rig.get("t2")
		if stamped, err := rig.pending.StampCapture(t.Context(), "t2", SessionCapture{LaunchSeq: run.LaunchSeq,
			CaptureSeq: 1, Launch: run.LaunchID, State: CaptureLanded, Final: true}); err != nil || !stamped {
			t.Fatalf("StampCapture = %v, %v", stamped, err)
		}
		if !rig.coordinator.settleNoted(t.Context(), rig.get("t2"), nil) || !rig.gone("t2") {
			t.Fatal("the turn's settled ending did not finish")
		}
		last := func() (RunRequest, int) {
			started := rig.runner.Started()
			return started[len(started)-1], len(rig.runner.Carried())
		}

		launchBase(t, rig, m, logbook, "t3", logbook.endedTurn(t, "t2", "s-t2", "t2's"), nil)
		if got, _ := last(); rig.get("t3").SandboxID != run.SandboxID || got.Resume != "s-t2" {
			t.Fatalf("the premise: the next turn resumed %q in %s, want s-t2 in the kept box %s", got.Resume,
				rig.get("t3").SandboxID, run.SandboxID)
		}
		withheld := neverStarted(true)
		withheld.ResumeWithheld = true
		jobOf(t, rig, "t3", nil, withheld, "")
		rig.pastItsWait()
		// CLAIMED FOR ITS RESUME, as the turn that relaunches holds its row.
		if _, won, err := rig.pending.ClaimForResume(t.Context(), "t3", CompletionTail(rig.get("t3").LaunchID),
			rigLease); err != nil || !won {
			t.Fatalf("ClaimForResume = %v, %v", won, err)
		}
		if _, err := rig.coordinator.Launch(t.Context(), m, continuingBase("t3", nil)); err != nil {
			t.Fatalf("the relaunch: %v", err)
		}
		if got, _ := last(); rig.get("t3").SandboxID != run.SandboxID || got.Resume != "" {
			t.Fatalf("the relaunch resumed %q in %s, want a session of its own in the same box %s", got.Resume,
				rig.get("t3").SandboxID, run.SandboxID)
		}
		jobOf(t, rig, "t3", nil, Result{Error: "API Error: 401", Turns: 1}, "")
		endedOnLog(t, rig, "t3")
		finish(t, rig, "t3")
		rig.coordinator.syncSeat(t.Context(), "swe")

		logbook.holdsArchive("t3", "t2's, as its refused run kept it")
		read := logbook.readOf("chat:D1")
		if read.Session.SessionID != "s-t2" {
			t.Fatalf("the conversation's head is session %q, want s-t2 still", read.Session.SessionID)
		}
		_, before := last()
		if _, err := rig.coordinator.Launch(t.Context(), m, continuingBase("t4", read)); err != nil {
			t.Fatalf("the turn after: %v", err)
		}
		got, carried := last()
		if got.Resume != "s-t2" || carried != before+1 {
			t.Fatalf("the turn after resumed %q with %d archives handed, want s-t2 with its own", got.Resume, carried-before)
		}
		if c := rig.runner.Carried()[carried-1]; string(c.Body) != "t2's, as its refused run kept it" || !c.Replace ||
			c.Archive.SessionID != "s-t2" {
			t.Errorf("the turn after was handed %q of session %q, want s-t2 as its refused run kept it", c.Body, c.Archive.SessionID)
		}
	})
}
