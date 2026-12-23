package sandbox

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/repoconfig"
)

// inItsPasses launches t1 on rig and has its job's harness found in its passes
// after the turn, as the launching node's poll records them, and counts it; with
// edits its row as it launches.
func inItsPasses(t *testing.T, rig *coordRig, with ...func(*PendingRun)) PendingRun {
	t.Helper()
	launched := rig.launchWith("t1", func(run *PendingRun) {
		for _, edit := range with {
			edit(run)
		}
	})
	rig.coordinator.countRun("swe", StatusRunning)
	if _, won, err := rig.pending.MarkFinishing(t.Context(), "t1", launched.LaunchID,
		[]HarnessPass{PassMemory}, time.Hour); err != nil || !won {
		t.Fatalf("MarkFinishing = %v, %v", won, err)
	}
	return rig.get("t1")
}

// answeredAndFinishing has t1's turn answered while its passes run and its turn
// end, as a resumed frame does: the run then waits for them in finishing.
func answeredAndFinishing(t *testing.T, rig *coordRig, answer Result, with ...func(*PendingRun)) PendingRun {
	t.Helper()
	run := inItsPasses(t, rig, with...)
	rig.runner.Answers(answer)
	if err := rig.complete("t1"); err != nil {
		t.Fatalf("the answer's completion: %v", err)
	}
	if got := rig.get("t1"); got.Status != StatusFinishing || got.Ending == nil {
		t.Fatalf("the run reads %s (ending %+v) after its turn ended, want it finishing", got.Status, got.Ending)
	}
	return run
}

// passesOver records how t1's passes ended, as the waiter does, queues what the
// box reads then, and hands the holder their end's announcement.
func passesOver(t *testing.T, rig *coordRig, run PendingRun, over PassOutcome, why string, box Result) {
	t.Helper()
	rig.runner.Finish(box)
	announceOver(t, rig, run, over, why)
}

// announceOver is [passesOver] of a job left as it is: finished, or still
// running for the collection to end.
func announceOver(t *testing.T, rig *coordRig, run PendingRun, over PassOutcome, why string) {
	t.Helper()
	ctx := t.Context()
	if won, err := rig.pending.EndPasses(ctx, "t1", run.LaunchID, over, why); err != nil || !won {
		t.Fatalf("EndPasses = %v, %v", won, err)
	}
	if err := rig.coordinator.OnPassesOver(ctx, types.ExecutorPassesOver{Agent: run.AgentID,
		AgentHandle: run.AgentHandle, TurnID: "t1", LaunchID: run.LaunchID, Over: string(over)}, nil); err != nil {
		t.Fatalf("OnPassesOver: %v", err)
	}
}

// AN ENDING WAITS IN FINISHING FOR ITS PASSES, AND GOES ON AT THEIR END
// (ADR-2865). The turn resumes on its answer while the harness runs its passes;
// its end moves the run to finishing, holding no slot and keeping its keys,
// with nothing of the launch published yet; their end's announcement collects
// them and the ending deletes the record, giving the keys back.
//
// Mutation: drop the passes step from finishEnding, and the record goes while
// the box still works; leave finishing out of OnPassesOver, and it never goes.
func TestAnEndingWaitsInFinishingForItsPassesAndGoesOnAtTheirEnd(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newCoordRig(t)
	run := answeredAndFinishing(t, rig, Result{Success: true, Text: "fixed it", InputTokens: 100, OutputTokens: 10})
	if got := len(rig.resumer.calls()); got != 1 {
		t.Fatalf("the turn resumed %d times on its answer, want once", got)
	}
	if count := rig.coordinator.SeatCount("swe"); count.Holding != 0 || count.Waiting != 1 {
		t.Fatalf("the seat counts %+v, want the finishing run waiting and no slot held", count)
	}
	if busy, err := rig.coordinator.KeyBusy(ctx, "swe", run.ConversationKey); err != nil || !busy {
		t.Fatalf("the finishing run's conversation is busy %v (%v), want held", busy, err)
	}
	if recs := rig.collected(); len(recs) != 0 {
		t.Fatalf("published %+v while the passes run, want nothing until their end", recs)
	}

	passesOver(t, rig, run, PassDone, "", Result{Success: true, Text: "fixed it", InputTokens: 150, OutputTokens: 20})
	if _, found, err := rig.pending.Get(ctx, "t1"); err != nil || found {
		t.Fatalf("the run's record is found %v (%v) after its passes were collected, want it gone", found, err)
	}
	if count := rig.coordinator.SeatCount("swe"); count.Waiting != 0 || count.Holding != 0 {
		t.Fatalf("the seat counts %+v once the run is over, want nothing", count)
	}
}

// A MESSAGE THE ENDING GIVES BACK LEAVES THE PASSES THIRTY SECONDS, as mail set
// aside does (ADR-2865): the ending waits on them, and the message with it. A
// run that gives none back leaves them the bound their harness gave. BEFORE THE
// RUN IS MOVED to finishing, or a node that stopped in between would leave a run
// its next holder asks nothing of.
//
// Mutation: move the run to finishing and hasten nothing, and the message waits
// an hour; hasten without asking, and every turn's passes are cut short; hasten
// after the move, and the run is moved with its passes as they were.
func TestAMessageTheEndingGivesBackShortensThePasses(t *testing.T) {
	t.Parallel()
	for name, back := range map[string]bool{"one given back": true, "none given back": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			rig.coordinator.givesBack = func(run PendingRun) bool { return back && run.TurnID == "t1" }
			moves := &movedAs{PendingStore: rig.pending}
			rig.coordinator.pending = moves
			before := answeredAndFinishing(t, rig, Result{Success: true, Text: "fixed it"}).JobPasses()
			after := rig.get("t1").JobPasses()
			if after == nil || (after.Hastened == HasteForMail) != back || after.Until.Equal(before.Until) == back {
				t.Errorf("the passes read %+v once the turn ended, were %+v; want them brought forward: %v",
					after, before, back)
			}
			if len(moves.forMail) != 1 || moves.forMail[0] != back {
				t.Errorf("the run was moved to finishing with its passes brought forward %v, want once, %v",
					moves.forMail, back)
			}
		})
	}
}

// movedAs is a store that reads, as a run is moved to finishing, whether its
// passes had been brought forward for a message.
type movedAs struct {
	PendingStore
	forMail []bool
}

func (s *movedAs) MoveToFinishing(ctx context.Context, turnID, ending string) (bool, error) {
	run, _, err := s.Get(ctx, turnID)
	if err != nil {
		return false, err
	}
	s.forMail = append(s.forMail, run.JobPasses().Hastened == HasteForMail)
	return s.PendingStore.MoveToFinishing(ctx, turnID, ending)
}

// THE COLLECTION AT OVER CHARGES ONLY PAST THE ANSWER, AND PUBLISHES THE LAUNCH
// ONCE WITH THE WHOLE JOB'S SPEND (ADR-2865). The answer's read charges what it
// found and records it on the claimed row before the turn resumes; the read of
// the whole box charges the rest, never the answer's share again.
//
// Mutation: charge the passes' read in full (no mark), and the answer's tokens
// count twice; publish at the answer's read, and two records go out.
func TestTheCollectionAtOverChargesOnlyPastTheAnswer(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := answeredAndFinishing(t, rig, Result{Success: true, Text: "fixed it", InputTokens: 100, OutputTokens: 10})
	if got := rig.accountant.total(); got != 110 {
		t.Fatalf("the answer's read charged %d, want its 110", got)
	}
	if got := rig.get("t1"); got.Charge.Company != 110 || got.JobPasses().Answer == nil ||
		got.JobPasses().Answer.InputTokens != 100 {
		t.Fatalf("the row records %+v charged and %+v read, want the answer's read on it", got.Charge,
			got.JobPasses().Answer)
	}

	passesOver(t, rig, run, PassDone, "", Result{Success: true, Text: "fixed it", InputTokens: 150, OutputTokens: 20})
	if got := rig.accountant.total(); got != 170 {
		t.Fatalf("the job's charges came to %d, want its 170 tokens counted once", got)
	}
	recs := rig.collected()
	if len(recs) != 1 || recs[0].LaunchID != run.LaunchID || recs[0].TotalTokens != 170 {
		t.Fatalf("published %+v, want one record of the launch with its whole 170 tokens", recs)
	}
}

// WHAT A RUN PARKS ON STANDS THOUGH ITS PASSES ARE ENDED TO READ IT (ADR-2865).
// A claim of an answer that asks something takes the passes whole and asks the
// job to end, which its box then records. That request ended the passes, not the
// turn, which had answered before them: the run parks on what it asked, with
// nothing withdrawn, and its record is no failure.
//
// Mutation: read a request that ended a job in its passes as the run being cut
// off, and the question is withdrawn and its turn resumed.
func TestARunInItsPassesParksOnWhatItAsked(t *testing.T) {
	t.Parallel()
	for name, asks := range map[string]func(*testing.T, PendingRun) Ask{
		"a question":  func(*testing.T, PendingRun) Ask { return whichBranch() },
		"a held call": asksForACall,
		"another run": func(*testing.T, PendingRun) Ask {
			return Ask{Question: RunWaitQuestion("it pushes first"), Wait: &RunWait{
				Turn: "0190f3a8-0000-7000-8000-0000000000f2", Seat: "ops", Reason: "it pushes first"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			launched := rig.launch("t1")
			rig.coordinator.countRun("swe", StatusRunning)
			rig.ask("t1", asks(t, launched))
			if _, won, err := rig.pending.MarkFinishing(t.Context(), "t1", launched.LaunchID,
				[]HarnessPass{PassMemory}, time.Hour); err != nil || !won {
				t.Fatalf("MarkFinishing = %v, %v", won, err)
			}
			question := rig.get("t1").Question
			rig.runner.EndsAs(Result{Success: true, Text: "asked", InputTokens: 40, OutputTokens: 2,
				ScriptFinished: true})
			if err := rig.complete("t1"); err != nil {
				t.Fatalf("the answer's completion: %v", err)
			}
			if rig.runner.Asks() == 0 {
				t.Fatal("the premise: the job was never asked to end its passes")
			}
			if got := rig.get("t1"); got.Status != StatusAwaiting || got.Question != question ||
				len(rig.resumer.calls()) != 0 {
				t.Fatalf("the run reads %s asking %q, its turn resumed %d times; want it parked on %q", got.Status,
					got.Question, len(rig.resumer.calls()), question)
			}
			if recs := rig.collected(); len(recs) != 1 || recs[0].Failed || recs[0].TotalTokens != 42 {
				t.Fatalf("published %+v, want one record of the job's 42 tokens, not failed", recs)
			}
		})
	}
}

// PASSES CUT AFTER A GOOD ANSWER LEAVE A SUCCESSFUL LAUNCH (ADR-2865). The turn
// was answered and ended; its passes are then cut at their bound, so the
// collection asks the job to end and the box records the request. The launch's
// record says what the answer was, with the whole job's spend.
//
// Mutation: judge the launch by the job's end at the passes' collection, and a
// run that answered well is recorded failed.
func TestPassesCutAfterAGoodAnswerLeaveASuccessfulLaunch(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := answeredAndFinishing(t, rig, Result{Success: true, Text: "fixed it", InputTokens: 100, OutputTokens: 10})
	rig.runner.EndsAs(Result{Success: true, Text: "fixed it", InputTokens: 150, OutputTokens: 20,
		ScriptFinished: true})
	announceOver(t, rig, run, PassCut, passesPastBound)
	if rig.runner.Asks() == 0 {
		t.Fatal("the premise: the job was never asked to end its passes")
	}
	recs := rig.collected()
	if len(recs) != 1 || recs[0].Failed || recs[0].Error != "" || recs[0].Response != "fixed it" ||
		recs[0].TotalTokens != 170 {
		t.Fatalf("published %+v, want one successful record with the answer and the job's 170 tokens", recs)
	}
}

// PASSES LOST WITH THEIR HOST PUBLISH THE ANSWER'S SPEND (ADR-2865). A verdict
// of lost is taken as the row holds it, with no read of a box that is gone; the
// launch's record says what the answer's read found, a lower bound, and
// charges nothing more.
//
// Mutation: read the box whatever the verdict, and a gone box's read is asked
// for; publish nothing for a lost job, and its spend is never recorded.
func TestPassesLostWithTheirHostPublishTheAnswersSpend(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newCoordRig(t)
	run := answeredAndFinishing(t, rig, Result{Success: true, Text: "fixed it", InputTokens: 100, OutputTokens: 10})
	reads := len(rig.runner.Collected())

	passesOver(t, rig, run, PassLost, "the host running its box is gone", Result{InputTokens: 9999})
	if got := len(rig.runner.Collected()); got != reads {
		t.Fatalf("the box was read %d more times for passes recorded lost, want none", got-reads)
	}
	if got := rig.accountant.total(); got != 110 {
		t.Fatalf("the job's charges came to %d, want the answer's 110 alone", got)
	}
	recs := rig.collected()
	if len(recs) != 1 || recs[0].TotalTokens != 110 || recs[0].SpendGap != types.SpendCut ||
		recs[0].SpendGapWhy != types.SpendWhyBoxLost {
		t.Fatalf("published %+v, want the answer's 110 tokens, said cut by a lost box", recs)
	}
	if _, found, err := rig.pending.Get(ctx, "t1"); err != nil || found {
		t.Fatalf("the run's record is found %v (%v), want it gone", found, err)
	}
}

// AN ANNOUNCING ENDING CUTS THE PASSES IN ITS OWN READ (ADR-2865). A loss never
// waits in finishing: it records the passes cut, asks the job to end so its
// script packs what they wrote, reads the box whole and publishes the launch
// once, then ends the run.
//
// Mutation: move every ending to finishing, and the lost run waits for passes
// nothing will announce; kill the job outright, and nothing asks it to end.
func TestAnAnnouncingEndingCutsThePassesInItsOwnRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newCoordRig(t)
	run := inItsPasses(t, rig)
	// STILL WORKING: the job reports what it spent only once asked to end.
	rig.runner.EndsAs(Result{Success: true, Text: "half done", InputTokens: 70, OutputTokens: 5,
		ScriptFinished: true})
	cut := &passesSpy{PendingStore: rig.pending}
	rig.coordinator.pending = cut

	decided, err := rig.coordinator.endRun(ctx, run, ending{fence: rigLease, whileIn: Active, launch: EveryLaunch,
		reclaim: true, note: &failureNote{reason: "box_lost", detail: "the box stopped answering"}}, true)
	if err != nil || decided == nil {
		t.Fatalf("endRun = %+v, %v", decided, err)
	}
	if got := cut.ended(); len(got) != 1 || got[0] != PassCut {
		t.Fatalf("the passes were ended %v, want cut once by the ending", got)
	}
	if rig.runner.Asks() == 0 {
		t.Fatal("the job was never asked to end before its box was read")
	}
	if recs := rig.collected(); len(recs) != 1 || recs[0].TotalTokens != 75 {
		t.Fatalf("published %+v, want one record of the job's 75 tokens", recs)
	}
	if _, found, err := rig.pending.Get(ctx, "t1"); err != nil || found {
		t.Fatalf("the lost run's record is found %v (%v), want it gone", found, err)
	}
}

// passesSpy is a store recording each end of a job's passes it is asked to
// write.
type passesSpy struct {
	PendingStore
	mu          sync.Mutex
	ends        []PassOutcome
	collections []PassOutcome
}

func (s *passesSpy) EndPasses(ctx context.Context, turnID, launch string, outcome PassOutcome,
	why string) (bool, error) {
	s.mu.Lock()
	s.ends = append(s.ends, outcome)
	s.mu.Unlock()
	return s.PendingStore.EndPasses(ctx, turnID, launch, outcome, why)
}

// CollectPasses records the verdict each collection names, then writes it.
func (s *passesSpy) CollectPasses(ctx context.Context, turnID string, c PassCollection) (PendingRun, bool, error) {
	s.mu.Lock()
	s.collections = append(s.collections, c.Over)
	s.mu.Unlock()
	return s.PendingStore.CollectPasses(ctx, turnID, c)
}

// collectedAs is the verdict each collection named, in order.
func (s *passesSpy) collectedAs() []PassOutcome {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.collections)
}

func (s *passesSpy) ended() []PassOutcome {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ends)
}

// A RELAUNCH WAITS FOR ITS TURN'S PASSES AND COLLECTS THEM (ADR-2865). The
// store refuses to launch over a job whose passes run; the frame waits on the
// row, collects them once their verdict is there or they are past their bound
// (charged and published), or records them lost where their box's host does
// not answer past that bound, the job's end and the host grace, and launches
// again. Past the turn's deadline it
// fails the launch, saying so, and launches nothing.
//
// Mutation: launch over the refusal's job (no wait), and the passes are never
// charged; wait past the deadline, or at the passes' bound, and the frame's
// case fails at its bound; fail at the passes' bound, or on a box unread past
// the host grace, and that case goes red.
func TestARelaunchWaitsForItsTurnsPassesAndCollectsThem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		verdict bool
		after   time.Duration
		unread  bool
		fails   bool
		want    PassOutcome
		charged int
	}{
		{name: "their verdict recorded", verdict: true, want: PassDone, charged: 42},
		{name: "past their bound with no verdict", after: 2 * time.Minute, want: PassCut, charged: 42},
		{name: "past their bound, the job's end and the host grace, their box unread", unread: true,
			want: PassLost},
		{name: "no verdict by the turn's deadline", after: 2 * time.Hour, fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newCoordRig(t)
			c := rig.coordinator
			first := launchReq("t1")
			first.Turn.Deadline = fleettime.StoredDeadline(rig.now.Add(time.Hour))
			made, err := c.Launch(ctx, rig.manager, first)
			if err != nil {
				t.Fatalf("Launch: %v", err)
			}
			rig.suspend("t1")
			if _, won, err := rig.pending.MarkFinishing(ctx, "t1", made.LaunchID,
				[]HarnessPass{PassMemory}, time.Minute); err != nil || !won {
				t.Fatalf("MarkFinishing = %v, %v", won, err)
			}
			if _, won, err := rig.pending.ClaimForResume(ctx, "t1", CompletionTail(made.LaunchID),
				rigLease); err != nil || !won {
				t.Fatalf("ClaimForResume = %v, %v", won, err)
			}
			if tc.verdict {
				if won, err := rig.pending.EndPasses(ctx, "t1", made.LaunchID, PassDone, ""); err != nil || !won {
					t.Fatalf("EndPasses = %v, %v", won, err)
				}
			}
			after := tc.after
			if tc.unread {
				after = time.Minute + JobEndBudget + rig.manager.HostGrace() + time.Second
				rig.runner.CollectErr = errors.New("the box's host did not answer")
			}
			rig.now = rig.now.Add(after)
			rig.runner.Finish(Result{Success: true, Text: "fixed it", InputTokens: 40, OutputTokens: 2})
			spy := &passesSpy{PendingStore: rig.pending}
			c.pending = spy

			// FROM THE TURN'S RESUMED FRAME, where every relaunch of a turn is made.
			// A LIVENESS BOUND, deciding nothing that passes: each case's frame
			// returns on its first look, and one that waits on fails here, not at
			// the suite's timeout.
			bounded, stop := context.WithTimeout(ctx, 30*time.Second)
			defer stop()
			c.frameBegins("t1")
			again, err := c.Launch(bounded, rig.manager, launchReq("t1"))
			c.frameEnds("t1")
			if tc.fails {
				if !errors.Is(err, ErrPassesRunning) {
					t.Fatalf("a relaunch over passes with no verdict past the deadline = %+v, %v; want "+
						"ErrPassesRunning", again, err)
				}
				if got := rig.get("t1"); got.LaunchID != made.LaunchID {
					t.Fatalf("the row names job %s, want the first job's left as it was", got.LaunchID)
				}
				return
			}
			if err != nil || again.LaunchID == made.LaunchID {
				t.Fatalf("the relaunch = %+v, %v; want a new job once the passes were collected", again, err)
			}
			if got := rig.accountant.total(); got != tc.charged {
				t.Fatalf("the first job's charges came to %d, want %d", got, tc.charged)
			}
			if recs := rig.collected(); len(recs) != 1 || recs[0].LaunchID != made.LaunchID {
				t.Fatalf("published %+v, want the first job's record once", recs)
			}
			if got := spy.collectedAs(); len(got) != 1 || got[0] != tc.want {
				t.Fatalf("the passes were collected as %v, want %q once", got, tc.want)
			}
		})
	}
}

// relaunchedOverPasses launches t1 on rig, has its job answer and end its
// passes, and launches it again from its resumed frame, which waits for them
// and collects them; with makes each launch's request. It answers the jobs
// started.
func relaunchedOverPasses(t *testing.T, rig *coordRig, with func(*LaunchRequest)) []RunRequest {
	t.Helper()
	ctx := t.Context()
	launch := func() LaunchResult {
		t.Helper()
		req := launchReq("t1")
		with(&req)
		made, err := rig.coordinator.Launch(ctx, rig.manager, req)
		if err != nil {
			t.Fatalf("Launch: %v", err)
		}
		return made
	}
	first := launch()
	rig.suspend("t1")
	if _, won, err := rig.pending.MarkFinishing(ctx, "t1", first.LaunchID,
		[]HarnessPass{PassMemory}, time.Minute); err != nil || !won {
		t.Fatalf("MarkFinishing = %v, %v", won, err)
	}
	if _, won, err := rig.pending.ClaimForResume(ctx, "t1", CompletionTail(first.LaunchID),
		rigLease); err != nil || !won {
		t.Fatalf("ClaimForResume = %v, %v", won, err)
	}
	if won, err := rig.pending.EndPasses(ctx, "t1", first.LaunchID, PassDone, ""); err != nil || !won {
		t.Fatalf("EndPasses = %v, %v", won, err)
	}
	rig.runner.Finish(Result{Success: true, Text: "fixed it"})
	rig.coordinator.frameBegins("t1")
	defer rig.coordinator.frameEnds("t1")
	launch()
	return rig.runner.Started()
}

// A RELAUNCH STARTS FROM WHAT ITS TURN'S PASSES SAVED (ADR-2865). The harness
// saves the seat's memory after its answer, so the turn's next job is handed
// the memory as it is once those passes are collected, read once a launch: one
// read as the request was built is the memory before them, and the job's own
// change to a file they changed would then be dropped. Which of the seat's
// sessions the job searches is asked of that same memory.
//
// Mutations, each red: read the memory as [Coordinator.Launch] begins; read it
// twice; ask the search of no memory.
func TestARelaunchStartsFromWhatItsTurnsPassesSaved(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, _, _ := keepingRig(t)
		stored := &memoryApplies{}
		rig.coordinator.memory = stored
		rig.coordinator.searches = &searchedLog{}
		rig.runner.Searches, rig.runner.Search = true, SessionSearch{None: "none is due"}
		rig.runner.MemoryRecords = true
		rig.runner.Memory = func(context.Context, Sandbox, MemoryRoom) MemoryTake {
			return MemoryTake{Harness: "claude-code", Launch: FakeMemoryLaunch("cmd-1"),
				Changes: []executorkeep.FileChange{memoryChange("notes.md", "saved after the answer")}}
		}
		reads := 0
		started := relaunchedOverPasses(t, rig, func(req *LaunchRequest) {
			req.Memory = func(context.Context) *HarnessMemory {
				reads++
				mem := &HarnessMemory{}
				for _, c := range stored.applied() {
					for _, f := range c.Changes {
						mem.Files = append(mem.Files, HarnessMemoryFile{Path: f.Path, Content: *f.Captured})
					}
				}
				return mem
			}
		})
		if len(started) != 2 || reads != 2 {
			t.Fatalf("%d jobs started over %d reads of the seat's memory, want two jobs and one read each",
				len(started), reads)
		}
		if got := started[0].Memory; got == nil || len(got.Files) != 0 {
			t.Fatalf("the first job was handed %+v, want the seat's empty memory", got)
		}
		if got := started[1].Memory; got == nil || len(got.Files) != 1 ||
			got.Files[0].Content != "saved after the answer" {
			t.Errorf("the relaunch was handed %+v, want what the first job's passes saved", got)
		}
		if got := rig.runner.SearchedOn(); len(got) != 2 || got[0] != started[0].Memory || got[1] != started[1].Memory {
			t.Errorf("the launches asked what to search of %+v, want the memory each job was handed", got)
		}
	})
}

// A RELAUNCH STARTS WITH ITS SEAT'S TRUSTS AS THEY ARE THEN. A person may
// withdraw a trust in a repository's own config, or give one, while the launch
// waits for the turn's previous job; its next job is handed what the seat
// trusts once that wait is over, read once a launch.
//
// Mutations, each red: read the trusts as [Coordinator.Launch] begins; read
// them twice.
func TestARelaunchStartsWithItsSeatsTrustsAsTheyAreThen(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, _, _ := keepingRig(t)
		withdrawn := RepoConfigTrusted{RepoKey: "git:example.com/acme/lib", Digest: "d0"}
		given := RepoConfigTrusted{RepoKey: "git:example.com/acme/lib", Digest: "d1"}
		now := []RepoConfigTrusted{withdrawn}
		rig.coordinator.memory = &memoryApplies{}
		// ASKED WHILE THE RELAUNCH WAITS: the previous job is being collected.
		rig.runner.Memory = func(context.Context, Sandbox, MemoryRoom) MemoryTake {
			now = []RepoConfigTrusted{given}
			return MemoryTake{}
		}
		reads := 0
		started := relaunchedOverPasses(t, rig, func(req *LaunchRequest) {
			req.RepoConfig = func(context.Context) *RepoConfigTrusts {
				reads++
				return &RepoConfigTrusts{Harness: repoconfig.AntigravityCLI, Trusted: now}
			}
		})
		if len(started) != 2 || reads != 2 {
			t.Fatalf("%d jobs started over %d reads of the seat's trusts, want two jobs and one read each",
				len(started), reads)
		}
		for i, want := range []RepoConfigTrusted{withdrawn, given} {
			if got := started[i].RepoConfig; got == nil || !slices.Equal(got.Trusted, []RepoConfigTrusted{want}) {
				t.Errorf("job %d was handed the trusts %+v, want %+v alone", i+1, got, want)
			}
		}
	})
}

// A RETIRED SEAT'S RUN HAS ITS PASSES CUT (ADR-2865). The retirement reclaims
// the box before its ending, so the ending records the passes cut, finds the
// box gone and publishes what the answer's read found; nothing waits in
// finishing for passes no box runs any more. All under the retirement's own
// lease, taken only once no seat host holds the seat.
//
// Mutation: leave the retirement's ending out of passesStep's announcing
// endings, and the run waits in finishing for a box that is gone; claim the
// passes under this node's own lease of the seat, and it is never ended.
func TestARetiredSeatsRunHasItsPassesCut(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newCoordRig(t)
	inItsPasses(t, rig)
	cut := &passesSpy{PendingStore: rig.pending}
	rig.coordinator.pending = cut
	rig.coordinator.lease = notLeased

	if _, err := rig.coordinator.RetireSeat(ctx, sweSeat(), "swe", "retirement", rigLease.Epoch+1); err != nil {
		t.Fatalf("RetireSeat: %v", err)
	}
	if got := cut.ended(); len(got) != 1 || got[0] != PassCut {
		t.Fatalf("the passes were ended %v, want cut once", got)
	}
	if _, found, err := rig.pending.Get(ctx, "t1"); err != nil || found {
		t.Fatalf("the retired seat's run is found %v (%v), want it gone", found, err)
	}
	if recs := rig.collected(); len(recs) != 1 || recs[0].SpendGapWhy != types.SpendWhyBoxLost {
		t.Fatalf("published %+v, want one record saying its box was lost", recs)
	}
}

// A JOB ITS BOX SAYS IS FINISHING IS RECORDED IN ITS PASSES, THEN ANSWERED, and
// offered for no save: the poll records the passes the box names that this
// build names, each once, bound at the runner's, before the turn's answer goes
// out. A marker naming none leaves the job to the next poll.
//
// Mutation: poll a finishing job as a running one, record a pass this build
// does not name, bound the passes past the runner's, or offer a save, and it
// goes red.
func TestAJobItsBoxSaysIsFinishingIsRecordedInItsPassesThenAnswered(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	rig.launch("t1")
	var saves atomic.Int32
	rig.waiter.save = func(context.Context, PendingRun, Runner) { saves.Add(1) }
	state := JobFinishing
	rig.polls(&state)
	rig.runner.PassCeiling = time.Hour
	rig.runner.Finishes(PassMark{Passes: []HarnessPass{"forged"}, Bound: time.Minute})
	if fired := rig.tick(); fired != 0 || rig.get("t1").Passes != nil {
		t.Fatalf("a marker naming no pass this build names fired %d and recorded %+v, want neither",
			fired, rig.get("t1").Passes)
	}
	rig.runner.Finishes(PassMark{Passes: []HarnessPass{PassMemory, "forged", PassMemory}, Bound: 2 * time.Hour})
	if fired := rig.tick(); fired != 1 {
		t.Fatalf("a finishing job fired %d, want its answer announced", fired)
	}
	p := rig.get("t1").JobPasses()
	if p == nil || !slices.Equal(p.Passes, []HarnessPass{PassMemory}) ||
		!p.Until.Shown().Equal(p.Since.Shown().Add(time.Hour)) {
		t.Fatalf("recorded %+v, want the memory pass alone, bound at the runner's hour", p)
	}
	if n := saves.Load(); n != 0 {
		t.Fatalf("a finishing job was offered %d saves, want none", n)
	}
}

// A FRAME'S COLLECTION AND AN ENDING DECIDED UNDER IT CHARGE AND PUBLISH ONCE
// (ADR-2865). The frame reads the box, charges and publishes, and its write
// finds an ending decided since: the charge and the record land all the same,
// and the ending's own collection charges nothing more and publishes nothing
// again.
//
// Mutation: land the charge or the record only with the collection's ending,
// and the ending's collection charges the passes twice and publishes twice.
func TestAFrameAndAnEndingDecidedUnderItChargeAndPublishOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newCoordRig(t)
	run := inItsPasses(t, rig)
	if _, won, err := rig.pending.ClaimForResume(ctx, "t1", CompletionTail(run.LaunchID), rigLease); err != nil || !won {
		t.Fatalf("ClaimForResume = %v, %v", won, err)
	}
	if won, err := rig.pending.EndPasses(ctx, "t1", run.LaunchID, PassDone, ""); err != nil || !won {
		t.Fatalf("EndPasses = %v, %v", won, err)
	}
	rig.runner.Finish(Result{Success: true, Text: "fixed it", InputTokens: 40, OutputTokens: 2})
	rig.coordinator.pending = &endingRace{PendingStore: rig.pending, t: t}

	left, err := rig.coordinator.collectPasses(ctx, rig.get("t1"), rigLease, passesAt{})
	if err != nil || left.Ending == nil || left.JobPasses() == nil || left.JobPasses().Collected {
		t.Fatalf("the frame's collection left %+v, %v; want the row as the ending left it, uncollected", left, err)
	}
	if _, err := rig.coordinator.endRun(ctx, rig.get("t1"), ending{fence: rigLease, whileIn: Active,
		launch: EveryLaunch, note: &failureNote{reason: types.ExecutorFailureSeatRemoved,
			detail: "the seat left the company"}}, true); err != nil {
		t.Fatalf("endRun: %v", err)
	}
	if got := rig.accountant.total(); got != 42 {
		t.Fatalf("the job's charges came to %d, want its 42 tokens once", got)
	}
	if recs := rig.collected(); len(recs) != 1 || recs[0].LaunchID != run.LaunchID {
		t.Fatalf("published %+v, want the job's record once", recs)
	}
	if _, found, err := rig.pending.Get(ctx, "t1"); err != nil || found {
		t.Fatalf("the ended run's record is found %v (%v), want it gone", found, err)
	}
}

// endingRace is a store that decides t1's ending just before the first
// collection naming none lands, as a retirement on another node would.
type endingRace struct {
	PendingStore
	t    *testing.T
	once sync.Once
}

func (s *endingRace) CollectPasses(ctx context.Context, turnID string, c PassCollection) (PendingRun, bool, error) {
	if c.Ending == "" {
		s.once.Do(func() {
			if _, ok, err := s.PendingStore.DecideEnding(ctx, turnID, Decision{
				License: License{WhileIn: Active, Launch: EveryLaunch},
				Reason:  types.ExecutorFailureSeatRemoved, Detail: "the seat left the company",
			}); err != nil || !ok {
				s.t.Errorf("the ending decided between the read and the write = %v, %v", ok, err)
			}
		})
	}
	return s.PendingStore.CollectPasses(ctx, turnID, c)
}

// TWO NODES COLLECTING ONE JOB'S PASSES CHARGE AND PUBLISH THEM ONCE
// (ADR-2865): a frame reading the box with no ending named, and an ending
// another node decided and finishes meanwhile, which reads the row before the
// frame's write lands. One collects at a time, recorded on the row; the other
// is busy, and its retry finds the job charged and published.
//
// Mutation: take the box read without the row's collection claim, and the
// job is charged and published twice.
func TestTwoNodesCollectingOneJobsPassesChargeAndPublishThemOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newCoordRig(t)
	run := inItsPasses(t, rig)
	if _, won, err := rig.pending.ClaimForResume(ctx, "t1", CompletionTail(run.LaunchID), rigLease); err != nil || !won {
		t.Fatalf("ClaimForResume = %v, %v", won, err)
	}
	if won, err := rig.pending.EndPasses(ctx, "t1", run.LaunchID, PassDone, ""); err != nil || !won {
		t.Fatalf("EndPasses = %v, %v", won, err)
	}
	rig.runner.Finish(Result{Success: true, Text: "fixed it", InputTokens: 40, OutputTokens: 2})
	peer := rig.peer(t)
	rig.coordinator.pending = &peerEnding{PendingStore: rig.pending, t: t, peer: peer}

	if _, err := rig.coordinator.collectPasses(ctx, rig.get("t1"), rigLease, passesAt{}); err != nil {
		t.Fatalf("the frame's collection: %v", err)
	}
	rig.fireRetries()
	if got := rig.accountant.total(); got != 42 {
		t.Fatalf("the job's charges came to %d, want its 42 tokens once", got)
	}
	if recs := rig.collected(); len(recs) != 1 || recs[0].LaunchID != run.LaunchID {
		t.Fatalf("published %+v, want the job's record once", recs)
	}
	if _, found, err := rig.pending.Get(ctx, "t1"); err != nil || found {
		t.Fatalf("the ended run's record is found %v (%v), want it gone", found, err)
	}
}

// peerEnding is a store whose first collection naming no ending has another
// node decide and finish t1's ending before it lands, as a person stopping
// the run there would.
type peerEnding struct {
	PendingStore
	t    *testing.T
	peer *Coordinator
	once sync.Once
}

func (s *peerEnding) CollectPasses(ctx context.Context, turnID string, c PassCollection) (PendingRun, bool, error) {
	if c.Ending == "" {
		s.once.Do(func() {
			run, found, err := s.PendingStore.Get(ctx, turnID)
			if err != nil || !found {
				s.t.Errorf("reading the run for the other node's ending = %v, %v", found, err)
				return
			}
			// KEPT OR FINISHED: either way the other node's to finish.
			_, _ = s.peer.endRun(ctx, run, ending{fence: rigLease, whileIn: Active, launch: EveryLaunch,
				note: &failureNote{reason: types.ExecutorFailureSeatRemoved, detail: "the seat left the company"}}, true)
		})
	}
	return s.PendingStore.CollectPasses(ctx, turnID, c)
}

// A BOX ITS HARNESS'S PASSES RUN IN IS NOT ITS HOST'S TO RECLAIM (ADR-2865),
// even under an ending decided to reclaim it, until their collection reads it.
//
// Mutation: drop the passes from the host's sweep, and the box is killed
// mid-pass.
func TestABoxItsPassesRunInIsKeptFromItsHostsSweep(t *testing.T) {
	t.Parallel()
	box := HostBox{SandboxID: "box-1", TurnID: "t1", Placement: Direct}
	run := PendingRun{TurnID: "t1", LaunchID: "l1", SandboxID: "box-1", Status: StatusFinishing,
		Ending: &RecordedEnding{ID: "e1", Reclaim: true},
		Passes: &RunPasses{Launch: "l1", Passes: []HarnessPass{PassMemory}}}
	if hostBoxFree(run, box) {
		t.Fatal("a box its passes run in is free for its host to reclaim, want it kept")
	}
	collected := *run.Passes
	collected.Collected = true
	run.Passes = &collected
	if !hostBoxFree(run, box) {
		t.Fatal("a box whose passes were collected under a reclaiming ending is kept, want it free")
	}
}

// finishingOn has t1, launched on rig, in its passes with an ending that waits
// for them in finishing, bound by bound.
func finishingOn(t *testing.T, pending PendingStore, launch string, bound time.Duration) {
	t.Helper()
	ctx := t.Context()
	if _, won, err := pending.MarkFinishing(ctx, "t1", launch, []HarnessPass{PassMemory}, bound); err != nil || !won {
		t.Fatalf("MarkFinishing = %v, %v", won, err)
	}
	decided, ok, err := pending.DecideEnding(ctx, "t1", Decision{License: License{WhileIn: Active, Launch: EveryLaunch}})
	if err != nil || !ok || decided.Ending == nil {
		t.Fatalf("DecideEnding = %+v, %v, %v", decided.Ending, ok, err)
	}
	if moved, err := pending.MoveToFinishing(ctx, "t1", decided.Ending.ID); err != nil || !moved {
		t.Fatalf("MoveToFinishing = %v, %v", moved, err)
	}
}

// passesOverPublished is how many ends of passes went out on rig's queue.
func passesOverPublished(r *recorder) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, p := range r.published {
		if _, ok := p.event.Data.(*types.ExecutorPassesOver); ok {
			n++
		}
	}
	return n
}

// PASSES WHOSE HOST IS GONE ARE RECORDED LOST AND THEIR END ANNOUNCED
// (ADR-2865): a finishing run whose launch node stays away for the host grace
// has its passes' verdict written lost, and their end goes out so the ending
// waiting on them goes on; never before the grace.
//
// Mutation: leave passes out of the launch-node watch, or announce no end, and
// it goes red.
func TestPassesWhoseHostIsGoneAreRecordedLostAndAnnounced(t *testing.T) {
	t.Parallel()
	rig := newHostRig(t)
	run := rig.launchIn("t1", Direct, "node-a")
	finishingOn(t, rig.pending, run.LaunchID, time.Hour)
	fleet := &roster{}
	fleet.set("node-a", false)
	w := rig.waiter("node-b", fleet)

	tickOnce(t, w)
	rig.now = rig.now.Add(DefaultHostGrace - time.Second)
	tickOnce(t, w)
	if p := rig.get("t1").JobPasses(); p == nil || p.Over != "" || passesOverPublished(rig.queue) != 0 {
		t.Fatalf("within the host grace the passes read %+v with %d ends out, want them running",
			p, passesOverPublished(rig.queue))
	}
	rig.now = rig.now.Add(time.Second)
	tickOnce(t, w)
	if p := rig.get("t1").JobPasses(); p == nil || p.Over != PassLost {
		t.Fatalf("past the host grace the passes read %+v, want them lost", p)
	}
	if n := passesOverPublished(rig.queue); n == 0 {
		t.Fatal("the lost passes' end was never announced")
	}
}

// THE PASSES' POLL WRITES THEIR VERDICT, THEN ANNOUNCES THEIR END (ADR-2865):
// done once the job ends, cut at their bound or the turn's deadline, each on
// the row before executor_passes_over goes out; passes still within both are
// left running and nothing is announced, and a verdict the store refused is
// announced only once a later poll writes it. A waiting message leaves them
// [PassesMailWait], and an end then is said as the message's.
//
// Mutation: announce before the verdict lands, time the bound off anything
// but the row, skip the deadline, or say a hastened end as their own bound's,
// and a case goes red.
func TestThePassesPollWritesTheirVerdictThenAnnouncesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		state    JobState
		after    time.Duration
		over     PassOutcome
		why      string
		endFails bool
		mail     bool
	}{
		{name: "hastened, within the time left", state: JobRunning, after: PassesMailWait - time.Second, mail: true},
		{name: "hastened, past it", state: JobRunning, after: PassesMailWait + time.Second, mail: true,
			over: PassCut, why: passesForMail},
		{name: "hastened, ended sooner", state: JobEnded, mail: true, over: PassDone},
		{name: "running within both", state: JobRunning, after: 30 * time.Second},
		{name: "ended", state: JobEnded, over: PassDone},
		{name: "past their bound", state: JobRunning, after: 2 * time.Minute, over: PassCut, why: passesPastBound},
		{name: "past their bound, the first write refused", state: JobRunning, after: 2 * time.Minute,
			over: PassCut, why: passesPastBound, endFails: true},
		{name: "past the turn's deadline", state: JobRunning, after: 3 * time.Hour, over: PassCut,
			why: "past the turn's wall-clock cap"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaiterRig(t)
			bound := time.Minute
			if tc.why != passesPastBound {
				bound = 24 * time.Hour
			}
			run := rig.launchWith("t1", func(run *PendingRun) {
				run.Deadline = fleettime.StoredDeadline(rig.now.Add(2 * time.Hour))
			})
			finishingOn(t, rig.pending, run.LaunchID, bound)
			if tc.mail {
				if won, err := rig.pending.HastenPasses(t.Context(), "t1", run.LaunchID, HasteForMail, PassesMailWait); err != nil || !won {
					t.Fatalf("HastenPasses = %v, %v", won, err)
				}
			}
			state := tc.state
			rig.polls(&state)
			rig.now = rig.now.Add(tc.after)
			if tc.endFails {
				pending := rig.waiter.pending
				rig.waiter.pending = endPassesFails{PendingStore: pending}
				fired := rig.tick()
				if out := passesOverPublished(rig.queue); out != 0 || fired != 0 || rig.get("t1").JobPasses().Over != "" {
					t.Fatalf("a verdict the store refused: %d ends announced, %d fired, the row reads %+v; "+
						"want nothing", out, fired, rig.get("t1").JobPasses())
				}
				rig.waiter.pending = pending
			}
			fired := rig.tick()
			p := rig.get("t1").JobPasses()
			if p == nil || p.Over != tc.over || p.Why != tc.why {
				t.Fatalf("the passes read %+v, want over %q (%q)", p, tc.over, tc.why)
			}
			if out := passesOverPublished(rig.queue); (out > 0) != (tc.over != "") || (fired > 0) != (tc.over != "") {
				t.Fatalf("%d ends announced, %d fired; want them only with a verdict", out, fired)
			}
		})
	}
}

// endPassesFails is a store that refuses every end of a job's passes.
type endPassesFails struct{ PendingStore }

func (endPassesFails) EndPasses(context.Context, string, string, PassOutcome, string) (bool, error) {
	return false, errors.New("the store did not answer")
}

// AN ANSWER READ WHOSE RECORD FAILS HANDS ITS CHARGE BACK WITH THE CLAIM
// (ADR-2865): the read charged the answer, and the claim's release carries that
// charge, so the next claim charges nothing again.
//
// Mutation: release the claim without its charge, and the answer is charged
// twice.
func TestAnAnswerReadWhoseRecordFailsHandsItsChargeBack(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	inItsPasses(t, rig)
	rig.runner.Finish(Result{Success: true, Text: "fixed it", InputTokens: 100, OutputTokens: 10})
	failing := &answerReadFails{PendingStore: rig.pending}
	failing.fails.Store(true)
	rig.coordinator.pending = failing
	_ = rig.complete("t1")
	if got := rig.get("t1"); got.Charge.Company != 110 || len(rig.resumer.calls()) != 0 {
		t.Fatalf("the failed record left charge %+v and %d resumes, want the answer's 110 carried back "+
			"and no resume", got.Charge, len(rig.resumer.calls()))
	}
	failing.fails.Store(false)
	if err := rig.complete("t1"); err != nil {
		t.Fatalf("the next claim: %v", err)
	}
	if got := rig.accountant.total(); got != 110 {
		t.Fatalf("the answer was charged %d in all, want its 110 once", got)
	}
}

// answerReadFails is a store whose record of an answer read fails while fails
// holds.
type answerReadFails struct {
	PendingStore
	fails atomic.Bool
}

func (s *answerReadFails) RecordAnswerRead(ctx context.Context, turnID, launch string, fence Fence,
	read AnswerRead) (bool, error) {
	if s.fails.Load() {
		return false, errors.New("the store did not answer")
	}
	return s.PendingStore.RecordAnswerRead(ctx, turnID, launch, fence, read)
}

// A PASSES COLLECTION WHOSE RECORD FAILS HANDS ITS CHARGE BACK WITH ITS CLAIM
// (ADR-2865): the read charged the passes past the answer and published the
// launch's record, and the claim's release carries both, so the next
// collection charges and publishes nothing again.
//
// Mutation: release the claim without its charge and record, and the passes
// are charged twice and the launch published twice.
func TestAPassesCollectionWhoseRecordFailsHandsItsChargeBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newCoordRig(t)
	run := answeredAndFinishing(t, rig, Result{Success: true, Text: "fixed it", InputTokens: 100, OutputTokens: 10})
	failing := &collectPassesFails{PendingStore: rig.pending}
	failing.fails.Store(true)
	rig.coordinator.pending = failing
	if won, err := rig.pending.EndPasses(ctx, "t1", run.LaunchID, PassDone, ""); err != nil || !won {
		t.Fatalf("EndPasses = %v, %v", won, err)
	}
	box := Result{Success: true, Text: "fixed it", InputTokens: 150, OutputTokens: 20}
	over := types.ExecutorPassesOver{Agent: run.AgentID, AgentHandle: run.AgentHandle, TurnID: "t1",
		LaunchID: run.LaunchID, Over: string(PassDone)}
	rig.runner.Finish(box)
	_ = rig.coordinator.OnPassesOver(ctx, over, nil)
	got := rig.get("t1")
	if got.Charge.Company != 170 || !got.Launch.Published || got.JobPasses().Collector != nil ||
		got.JobPasses().Collected {
		t.Fatalf("the failed record left charge %+v, published %v, passes %+v; want the job's 170 and its "+
			"record kept, the claim dropped and the passes uncollected", got.Charge, got.Launch.Published,
			got.JobPasses())
	}
	failing.fails.Store(false)
	rig.runner.Finish(box)
	if err := rig.coordinator.OnPassesOver(ctx, over, nil); err != nil {
		t.Fatalf("the next collection: %v", err)
	}
	if total, recs := rig.accountant.total(), rig.collected(); total != 170 || len(recs) != 1 {
		t.Fatalf("the job was charged %d in all and published %d times, want its 170 once and one record",
			total, len(recs))
	}
}

// collectPassesFails is a store whose record of a passes collection fails
// while fails holds.
type collectPassesFails struct {
	PendingStore
	fails atomic.Bool
}

func (s *collectPassesFails) CollectPasses(ctx context.Context, turnID string, c PassCollection,
) (PendingRun, bool, error) {
	if s.fails.Load() {
		return PendingRun{}, false, errors.New("the store did not answer")
	}
	return s.PendingStore.CollectPasses(ctx, turnID, c)
}

// A COLLECTION WHOSE CLAIM A NEWER LEASE TOOK OVER IS BUSY (ADR-2865): the
// passes are the new holder's to collect, so its caller neither keeps nor
// reclaims the box under that read, and what it charged and published goes
// back on the row for the new holder to count past.
//
// Mutation: go on from the row as found after the lost write, and the caller
// ends the box under the new holder's read; release without the charge, and
// the new holder charges the passes again.
func TestACollectionWhoseClaimWasTakenOverIsBusyAndHandsItsChargeBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newCoordRig(t)
	run := inItsPasses(t, rig)
	if _, won, err := rig.pending.ClaimForResume(ctx, "t1", CompletionTail(run.LaunchID), rigLease); err != nil || !won {
		t.Fatalf("ClaimForResume = %v, %v", won, err)
	}
	if won, err := rig.pending.EndPasses(ctx, "t1", run.LaunchID, PassDone, ""); err != nil || !won {
		t.Fatalf("EndPasses = %v, %v", won, err)
	}
	rig.runner.Finish(Result{Success: true, Text: "fixed it", InputTokens: 40, OutputTokens: 2})
	rig.coordinator.pending = &claimTakenOver{PendingStore: rig.pending, t: t}

	if _, err := rig.coordinator.collectPasses(ctx, rig.get("t1"), rigLease, passesAt{}); !errors.Is(err, errPassesBusy) {
		t.Fatalf("the collection whose claim was taken over = %v, want errPassesBusy", err)
	}
	got := rig.get("t1")
	if p := got.JobPasses(); p == nil || p.Collected || p.Collector == nil || p.Collector.ID != "next-holder" {
		t.Fatalf("the passes read %+v, want them uncollected under the new holder's claim", p)
	}
	if got.Charge.Company != 42 || !got.Launch.Published {
		t.Fatalf("the row reads charge %+v, published %v; want the lost collection's 42 and record kept",
			got.Charge, got.Launch.Published)
	}
}

// claimTakenOver is a store whose first collection's write finds its claim
// taken over by a newer lease, as the seat's next holder takes it.
type claimTakenOver struct {
	PendingStore
	t    *testing.T
	once sync.Once
}

func (s *claimTakenOver) CollectPasses(ctx context.Context, turnID string, c PassCollection,
) (PendingRun, bool, error) {
	s.once.Do(func() {
		next := PassCollector{ID: "next-holder", Owner: rigLease.Owner, Epoch: rigLease.Epoch + 1}
		if _, won, err := s.PendingStore.ClaimPasses(ctx, turnID, c.Launch, next); err != nil || !won {
			s.t.Errorf("the newer lease's claim = %v, %v", won, err)
		}
	})
	return s.PendingStore.CollectPasses(ctx, turnID, c)
}
