package sandbox

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
)

// A CLAIM THAT TOOK THE PASSES WHOLE AND IS HANDED BACK IS ANNOUNCED AGAIN
// (ADR-2865), whether its read failed, which gives the passes back, or its resume
// did, which leaves a job collected: its waiter is all that brings it round.
//
// Mutation: leave the passes collected at a release that read no box, or poll no
// job whose passes are collected, and a case announces nothing, for good.
func TestAWholeClaimHandedBackIsAnnouncedAgain(t *testing.T) {
	t.Parallel()
	for name, release := range map[string]Release{
		"its read failed":   {CollectFailedAt: time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)},
		"its resume failed": {Collected: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newWaiterRig(t)
			run := rig.launch("t1")
			if _, won, err := rig.pending.MarkFinishing(ctx, "t1", run.LaunchID, []HarnessPass{PassMemory},
				time.Hour); err != nil || !won {
				t.Fatalf("MarkFinishing = %v, %v", won, err)
			}
			if won, err := rig.pending.EndPasses(ctx, "t1", run.LaunchID, PassDone, ""); err != nil || !won {
				t.Fatalf("EndPasses = %v, %v", won, err)
			}
			state := JobEnded
			rig.polls(&state)
			claimed, won, err := rig.pending.ClaimForResume(ctx, "t1", CompletionTail(run.LaunchID), rigLease)
			if err != nil || !won || !claimed.JobPasses().Collected {
				t.Fatalf("ClaimForResume = %+v, %v, %v; want the passes taken whole", claimed.JobPasses(), won, err)
			}
			if fired := rig.tick(); fired != 0 {
				t.Fatalf("a claimed run was announced %d times", fired)
			}
			release.Launch, release.To, release.Fence = run.LaunchID, StatusRunning, rigLease
			if released, err := rig.pending.ReleaseClaim(ctx, "t1", release); err != nil || !released {
				t.Fatalf("ReleaseClaim = %v, %v", released, err)
			}
			if fired := rig.tick(); fired != 1 {
				t.Fatalf("the run handed back was announced %d times, want once", fired)
			}
		})
	}
}

// PASSES NOBODY CAN READ ARE GIVEN UP AS A STOP'S AND A COLLECTION'S READS ARE
// (ADR-2865): a silent host after the host grace, whose announcements are spent
// meanwhile, a read that keeps failing after [ConnectGiveUp], both by this node's
// clock. The run is over then, its launch's record saying what the answer spent.
//
// Mutation: drop the give-up, and the run waits in finishing for ever; judge by
// one attempt, or by no clock, and it ends within the bound.
func TestPassesNobodyCanReadAreGivenUp(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		err   error
		bound time.Duration
		spent bool
	}{
		{name: "a silent host", err: fmt.Errorf("%w: node-a", ErrBoxHostSilent), bound: DefaultHostGrace, spent: true},
		{name: "a read that fails", err: errors.New("the archive is truncated"), bound: ConnectGiveUp},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newCoordRig(t)
			run := answeredAndFinishing(t, rig, Result{Success: true, Text: "fixed it", InputTokens: 100, OutputTokens: 10})
			if won, err := rig.pending.EndPasses(ctx, "t1", run.LaunchID, PassDone, ""); err != nil || !won {
				t.Fatalf("EndPasses = %v, %v", won, err)
			}
			rig.runner.CollectErr = tc.err
			announced := func() error {
				return rig.coordinator.OnPassesOver(ctx, types.ExecutorPassesOver{Agent: run.AgentID,
					AgentHandle: run.AgentHandle, TurnID: "t1", LaunchID: run.LaunchID, Over: string(PassDone)}, nil)
			}
			for _, wait := range []time.Duration{0, tc.bound - time.Second} {
				rig.now = rig.now.Add(wait)
				if err := announced(); (err == nil) != tc.spent {
					t.Fatalf("an end whose box could not be read = %v, want it spent %v", err, tc.spent)
				}
				if got := rig.get("t1"); got.Status != StatusFinishing || len(rig.collected()) != 0 {
					t.Fatalf("within the bound the run reads %s with %d records out, want it waiting", got.Status,
						len(rig.collected()))
				}
			}
			rig.now = rig.now.Add(time.Second)
			if err := announced(); err != nil {
				t.Fatalf("the end announced past the bound: %v", err)
			}
			if _, found, err := rig.pending.Get(ctx, "t1"); err != nil || found {
				t.Fatalf("the run is found %v (%v) past the bound, want it over", found, err)
			}
			recs := rig.collected()
			if len(recs) != 1 || recs[0].Failed || recs[0].TotalTokens != 110 || recs[0].SpendGap != types.SpendCut {
				t.Fatalf("published %+v, want the answer's 110 tokens once, said cut", recs)
			}
		})
	}
}

// PASSES ENDED BEFORE THEIR HOST WENT ARE ANNOUNCED BY THE LAUNCH-NODE WATCH
// (ADR-2865): the node that wrote the verdict was the one to announce it, so once
// it has been gone for the host grace the watch does, again and again, until a
// collection reads them or gives them up. Their verdict stands.
//
// Mutation: have the watch take only passes with no verdict, and the run waits in
// finishing for ever.
func TestPassesEndedBeforeTheirHostWentAreAnnouncedByTheWatch(t *testing.T) {
	t.Parallel()
	rig := newHostRig(t)
	run := rig.launchIn("t1", Direct, "node-a")
	finishingOn(t, rig.pending, run.LaunchID, time.Hour)
	if won, err := rig.pending.EndPasses(t.Context(), "t1", run.LaunchID, PassDone, ""); err != nil || !won {
		t.Fatalf("EndPasses = %v, %v", won, err)
	}
	fleet := &roster{}
	fleet.set("node-a", false)
	w := rig.waiter("node-b", fleet)

	tickOnce(t, w)
	rig.now = rig.now.Add(DefaultHostGrace - time.Second)
	tickOnce(t, w)
	if n := passesOverPublished(rig.queue); n != 0 {
		t.Fatalf("%d ends announced within the host grace, want none", n)
	}
	rig.now = rig.now.Add(time.Second)
	tickOnce(t, w)
	first := passesOverPublished(rig.queue)
	if first == 0 {
		t.Fatal("the end recorded before the host went was never announced")
	}
	rig.now = rig.now.Add(time.Hour)
	tickOnce(t, w)
	if n := passesOverPublished(rig.queue); n <= first {
		t.Fatalf("%d ends announced an hour on, want the end announced again until it is collected", n)
	}
	if p := rig.get("t1").JobPasses(); p.Over != PassDone {
		t.Fatalf("the passes read over %q, want the verdict written before the host went", p.Over)
	}
}

// A RETIREMENT CUTS THE PASSES A FINISHING RUN STILL WAITS FOR (ADR-2865), its
// ending already decided and announcing nothing: the run is over as the retirement
// answers, never left for an announcement on a topic it deletes.
//
// Mutation: leave a finishing run's passes to its own ending, and the retirement
// counts as ended a run that waits on.
func TestARetirementCutsThePassesOfAFinishingRun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newCoordRig(t)
	answeredAndFinishing(t, rig, Result{Success: true, Text: "fixed it", InputTokens: 100, OutputTokens: 10})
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
		t.Fatalf("the retired seat's finishing run is found %v (%v), want it gone", found, err)
	}
	if recs := rig.collected(); len(recs) != 1 || recs[0].Failed || recs[0].TotalTokens != 110 {
		t.Fatalf("published %+v, want one record of the answer's 110 tokens", recs)
	}
}

// A JOB LOST AT ITS ANSWER'S READ TAKES ITS PASSES WITH IT (ADR-2865): the claim
// publishes the launch and carries its round on, so the row holds the passes lost
// and collected as the turn resumes, no later collection publishes the launch
// again, and no relaunch waits for passes nothing will end.
//
// Mutation: record the loss without the passes, and the row still holds them
// running, published a second time by their own collection.
func TestAJobLostAtItsAnswersReadTakesItsPassesWithIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newCoordRig(t)
	_, run := unsettledHost(t, rig)
	if _, won, err := rig.pending.MarkFinishing(ctx, "t1", run.LaunchID, []HarnessPass{PassMemory},
		24*time.Hour); err != nil || !won {
		t.Fatalf("MarkFinishing = %v, %v", won, err)
	}
	handedBackUnsettled(t, rig, "the host's store did not answer")
	rig.now = rig.now.Add(DefaultHostGrace)
	var onRow RunPasses
	rig.resumer.during = func(ctx context.Context, _ PendingRun) {
		if p := rig.getIn(ctx, "t1").JobPasses(); p != nil {
			onRow = *p
		}
	}
	if err := collectAgain(t, rig); err != nil {
		t.Fatalf("the collection past the host grace: %v", err)
	}
	if resumed := rig.resumer.calls(); len(resumed) != 1 || resumed[0].Lost == nil {
		t.Fatalf("the turn resumed on %+v, want its round carried on once", resumed)
	}
	if onRow.Over != PassLost || !onRow.Collected {
		t.Fatalf("the passes read %+v as the turn resumed, want them lost and collected", onRow)
	}
	if _, found, err := rig.pending.Get(ctx, "t1"); err != nil || found {
		t.Fatalf("the run is found %v (%v) once its turn ended, want it waiting for no passes", found, err)
	}
	if recs := rig.collected(); len(recs) != 1 {
		t.Fatalf("published %+v, want the launch's record once", recs)
	}
}

// AN ENDING WHOSE STEP FAILS AFTER ITS PASSES WERE COLLECTED IS FINISHED BY THIS
// NODE'S OWN RETRY (ADR-2865), as any ending is: the row says collected, so no
// copy of the announcement brings it round again, nor does a watch.
//
// Mutation: hand the failure back with the announcement and keep nothing, and the
// run waits in finishing until its seat moves.
func TestAnEndingThatFailsAfterItsPassesWereCollectedIsRetried(t *testing.T) {
	t.Parallel()
	for name, fails := range map[string]func(*coordRig) (mend func()){
		"its record not deleted": func(rig *coordRig) func() {
			rig.coordinator.pending = &refusingStore{inner: rig.pending, refuse: []string{"Finish"}}
			return func() { rig.coordinator.pending = rig.pending }
		},
		"a message not given back": func(rig *coordRig) func() {
			rig.coordinator.steersEnded = func(context.Context, PendingRun) error {
				return errors.New("the ledger did not answer")
			}
			return func() { rig.coordinator.steersEnded = nil }
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			run := answeredAndFinishing(t, rig, Result{Success: true, Text: "fixed it", InputTokens: 100})
			mend := fails(rig)
			passesOver(t, rig, run, PassDone, "", Result{Success: true, Text: "fixed it", InputTokens: 150})
			if got := rig.get("t1"); got.Status != StatusFinishing || !got.JobPasses().Collected {
				t.Fatalf("the run reads %s with passes %+v, want it finishing, its passes collected", got.Status,
					got.JobPasses())
			}
			mend()
			rig.fireRetries()
			if _, found, err := rig.pending.Get(t.Context(), "t1"); err != nil || found {
				t.Fatalf("the run is found %v (%v) after its ending's retry, want it over", found, err)
			}
			if count := rig.coordinator.SeatCount("swe"); count.Waiting != 0 || count.Holding != 0 {
				t.Errorf("the seat counts %+v once the run is over, want nothing", count)
			}
			if recs := rig.collected(); len(recs) != 1 || recs[0].TotalTokens != 150 {
				t.Errorf("published %+v, want the launch's record once, of 150 tokens", recs)
			}
		})
	}
}

// A COLLECTION THAT LANDED WITH ITS ANSWER LOST STILL ENDS THE RUN (ADR-2865): the
// announcement comes again, finds the passes collected, and the ending goes on.
//
// Mutation: spend an announcement whose passes are collected, and nothing finishes
// the run until its seat moves.
func TestACollectionWhoseAnswerWasLostStillEndsTheRun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newCoordRig(t)
	run := answeredAndFinishing(t, rig, Result{Success: true, Text: "fixed it", InputTokens: 100})
	rig.coordinator.pending = &collectionAnswerLost{PendingStore: rig.pending}
	if won, err := rig.pending.EndPasses(ctx, "t1", run.LaunchID, PassDone, ""); err != nil || !won {
		t.Fatalf("EndPasses = %v, %v", won, err)
	}
	rig.runner.Finish(Result{Success: true, Text: "fixed it", InputTokens: 150})
	over := types.ExecutorPassesOver{Agent: run.AgentID, AgentHandle: run.AgentHandle, TurnID: "t1",
		LaunchID: run.LaunchID, Over: string(PassDone)}
	if err := rig.coordinator.OnPassesOver(ctx, over, nil); err == nil {
		t.Fatal("an announcement whose collection was not confirmed was spent")
	}
	if got := rig.get("t1"); got.Status != StatusFinishing || !got.JobPasses().Collected {
		t.Fatalf("the run reads %s with passes %+v, want it finishing, its passes collected", got.Status,
			got.JobPasses())
	}
	if err := rig.coordinator.OnPassesOver(ctx, over, nil); err != nil {
		t.Fatalf("the announcement come again: %v", err)
	}
	if _, found, err := rig.pending.Get(ctx, "t1"); err != nil || found {
		t.Fatalf("the run is found %v (%v) after its announcement came again, want it over", found, err)
	}
	if total, recs := rig.accountant.total(), rig.collected(); total != 150 || len(recs) != 1 {
		t.Errorf("the job was charged %d and published %d times, want its 150 once and one record", total, len(recs))
	}
}

// collectionAnswerLost is a store whose first record of a passes collection lands
// with its answer lost.
type collectionAnswerLost struct {
	PendingStore
	lost atomic.Bool
}

func (s *collectionAnswerLost) CollectPasses(ctx context.Context, turnID string, c PassCollection,
) (PendingRun, bool, error) {
	run, won, err := s.PendingStore.CollectPasses(ctx, turnID, c)
	if err == nil && s.lost.CompareAndSwap(false, true) {
		return PendingRun{}, false, errors.New("the answer was lost")
	}
	return run, won, err
}

// PASSES CUT SHORT LEAVE THE SESSION WHOLE (ADR-2865): the request ended the
// passes, after the turn had ended by itself, so the conversation's next turn is
// told of no cut.
//
// Mutation: judge the session by the job's end, and every quick reply tells the
// next turn that its session may end in the middle of a call.
func TestPassesCutShortLeaveTheSessionWhole(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		ctx := t.Context()
		rig, _, _ := keepingRig(t)
		run := rig.launchKept(t, "t1")
		if _, won, err := rig.pending.MarkFinishing(ctx, "t1", run.LaunchID, []HarnessPass{PassMemory},
			time.Hour); err != nil || !won {
			t.Fatalf("MarkFinishing = %v, %v", won, err)
		}
		if _, won, err := rig.pending.ClaimForResume(ctx, "t1", CompletionTail(run.LaunchID), rigLease); err != nil || !won {
			t.Fatalf("ClaimForResume = %v, %v", won, err)
		}
		if won, err := rig.pending.EndPasses(ctx, "t1", run.LaunchID, PassCut, passesForMail); err != nil || !won {
			t.Fatalf("EndPasses = %v, %v", won, err)
		}
		rig.runner.EndsAs(Result{Success: true, Text: "fixed it", SessionID: "s-1", HarnessVersion: "2.1.310",
			Captured: &rig.runner.Session.Archive, ScriptFinished: true})
		if _, err := rig.coordinator.collectPasses(ctx, rig.get("t1"), rigLease, passesAt{}); err != nil {
			t.Fatalf("collectPasses: %v", err)
		}
		rig.awaitKeeps()
		if rig.runner.Asks() == 0 {
			t.Fatal("the premise: the job was never asked to end its passes")
		}
		got := rig.get("t1")
		if got.Kept == nil || got.Kept.Interrupted || got.Launch.HarnessEnd != HarnessEndOwnRun {
			t.Fatalf("the row keeps %+v of a job that ended %q, want a whole session and its own run", got.Kept,
				got.Launch.HarnessEnd)
		}
	})
}
