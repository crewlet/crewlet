package sandbox

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// unclaimedOnNodeA is a rig on node-b, which holds t1's seat and whose gate admits no turn of it, with
// t1's finished job in a box on node-a, that node's coordinator, and its waiter, which has it keep each
// finished job nobody comes for.
func unclaimedOnNodeA(t *testing.T, finished Result) (*coordRig, *untilGone, *conditionGate, *Waiter) {
	t.Helper()
	rig, host := readOnNodeA(t, finished)
	run := rig.get("t1")
	if ok, err := rig.pending.MarkBridgeConnected(t.Context(), "t1", run.LaunchID); err != nil || !ok {
		t.Fatalf("MarkBridgeConnected = %v, %v", ok, err)
	}
	if err := rig.recoverSeat(t.Context(), "node-b:1", rigLease.Epoch+1); err != nil {
		t.Fatalf("recovering the seat on node-b: %v", err)
	}
	if owner := rig.get("t1").Owner; owner != "node-b:1" {
		t.Fatalf("the premise: the run is held by %q, want node-b", owner)
	}
	gate := &conditionGate{}
	gate.refuse(conditionLimit)
	rig.coordinator.gate = gate.admit
	w := (&hostRig{waiterRig: rig.waiterRig}).waiter("node-a", nil)
	w.keep = host.host.KeepUnclaimed
	return rig, host, gate, w
}

// refused has t1's completion reach the seat's holder, which starts no turn for it.
func refused(t *testing.T, rig *coordRig) {
	t.Helper()
	var not *TurnRefused
	if err := rig.complete("t1"); !errors.As(err, &not) {
		t.Fatalf("OnCompleted = %v, want the gate's refusal", err)
	}
	if row := rig.get("t1"); row.Status != StatusRunning || row.Launch.Collected {
		t.Fatalf("the premise: refused, the run is %s, collected %v; want it unclaimed and unread", row.Status,
			row.Launch.Collected)
	}
}

// A FINISHED JOB WHOSE AGENT MAY START NO TURN YET DOESN'T DEPEND ON ITS NODE: its model is at its
// limit, say, so nobody claims its completion for hours. The node its box is on saves what it came to
// once nobody came for an interval, and may go then. The turn goes on with it, which is charged and
// published once.
//
// Mutations, each red: keep nothing that nobody claimed; hold the node for the claim; record the job
// lost with its node; charge what the node kept, and the claim again.
func TestAFinishedJobNobodyCameForOutlivesItsNode(t *testing.T) {
	t.Parallel()
	rig, host, gate, w := unclaimedOnNodeA(t, Result{Success: true, Text: "fixed the flake", InputTokens: 900,
		OutputTokens: 100})
	tickOnce(t, w)
	refused(t, rig)
	if got := hosted(t, w); !slices.Equal(got, []string{"t1 is over"}) {
		t.Fatalf("nobody come for the job, its node's boxes hold %q; want the job that is over", got)
	}

	rig.now = rig.now.Add(DefaultPollInterval)
	tickOnce(t, w)
	host.host.inflight.Wait()
	if got := hosted(t, w); len(got) != 0 {
		t.Fatalf("an interval later its node's boxes hold %q; want nothing, the result kept", got)
	}
	if row := rig.get("t1"); row.Status != StatusRunning || row.Launch.Collected || rig.accountant.total() != 0 ||
		len(rig.collected()) != 0 {
		t.Fatalf("kept, the run is %s, collected %v, %d charged and %d records published; want it left to its claim",
			row.Status, row.Launch.Collected, rig.accountant.total(), len(rig.collected()))
	}

	host.gone.Store(true)
	goneFromTheFleet(t, rig)
	if row := rig.get("t1"); row.Lost != nil || row.Status != StatusRunning {
		t.Fatalf("its node gone, the run is %s, its job lost as %+v; want it running, and nothing lost", row.Status,
			row.Lost)
	}
	gate.refuse("")
	got := resumedAfter(t, rig, rig.now)
	if got.Lost != nil || !got.Ended.Success || got.Ended.Text != "fixed the flake" || got.SpendGap != "" {
		t.Errorf("resumed with %+v, its job lost as %+v, spend short by %q; want what the job came to", got.Ended,
			got.Lost, got.SpendGap)
	}
	if total, records := rig.accountant.total(), rig.collected(); total != 1000 || len(records) != 1 {
		t.Errorf("charged %d and published %d records; want its 1000 and one", total, len(records))
	}
}

// A FINISHED JOB IS ITS NODE'S TO KEEP ONCE ITS HOLDER HAS KNOWN OF IT FOR AN INTERVAL: a claim that
// nothing holds up is made within a moment of the first word, and would wait for the node's own read. It
// is again with every later word, so a read that failed is made again. A new holder has its time too, and
// a job nobody saw over is never one to keep.
//
// Mutations, each red: hand it over with the first word, or only once; take a new holder's first word for
// a repeat; hand over a job given up with its box out of reach, or one at work.
func TestAFinishedJobIsItsNodesToKeepOnceItsHolderHadTimeToClaimIt(t *testing.T) {
	t.Parallel()
	rig := newHostRig(t)
	w := rig.waiter("node-a", nil)
	handed := 0
	w.keep = func(run PendingRun) {
		if run.TurnID != "t1" || run.CommandID == "" {
			t.Errorf("handed %+v, want the finished job as its row has it", run)
		}
		handed++
	}
	rig.launchIn("t1", Direct, "node-a")
	after := func(polls int, want int, when string) {
		t.Helper()
		rig.now = rig.now.Add(time.Duration(polls) * DefaultPollInterval)
		tickOnce(t, w)
		if handed != want {
			t.Fatalf("%s the job was handed over %d times, want %d", when, handed, want)
		}
	}
	after(0, 0, "at work")
	after(1, 0, "at work an interval later")
	rig.runner.Finish(Result{Success: true})
	after(0, 0, "with the first word")
	after(1, 1, "an interval after it")
	after(2, 2, "with the word after that")
	if ok, err := rig.pending.ClaimOwnership(t.Context(), "t1", "node-b:1", rigLease.Epoch+1); err != nil || !ok {
		t.Fatalf("ClaimOwnership = %v, %v", ok, err)
	}
	after(0, 2, "with a new holder's first word")
	after(8, 3, "with the new holder's next")

	lost := newHostRig(t)
	w = lost.waiter("node-a", nil)
	w.keep = func(run PendingRun) {
		t.Errorf("handed %s over, whose box was out of reach as it was given up", run.TurnID)
	}
	lost.launchIn("t1", Direct, "node-a")
	unreached := func(context.Context, string) error { return errors.New("dial tcp: i/o timeout") }
	lost.provider.AttachFunc, lost.provider.ConnectFunc = unreached, unreached
	for range 2 * reannounceCeilingPolls {
		tickOnce(t, w)
		lost.now = lost.now.Add(DefaultPollInterval)
	}
	if said := lost.announced(); !slices.Equal(said, []string{"t1"}) {
		t.Fatalf("the premise: announced %q, want the job given up", said)
	}
}

// WHAT A NODE SAVES WITH NOBODY COME FOR IT is what a claim would read, whole: a job that is over, its
// harness's work after the turn with it, and one the node's stop cut.
//
// Mutations, each red: leave a job that was cut to its claim, or one whose harness worked on; read a job
// whose result is kept again; or take its turn's answer, kept before, for the whole of it.
func TestWhatANodeSavesOfAJobNobodyCameFor(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		launch func(t *testing.T, rig *coordRig) PendingRun
	}{
		"a job that is over": {func(_ *testing.T, rig *coordRig) PendingRun { return rig.launchedBy("t1", "node-a") }},
		"one whose harness worked on after its turn, whose answer was read": {func(t *testing.T,
			rig *coordRig) PendingRun {
			t.Helper()
			run := inItsPasses(t, rig)
			if ok, err := rig.pending.KeepOutcome(t.Context(), run, KeptOutcome{Launch: run.LaunchID, Answer: true,
				Result: Result{Success: true, Text: "fixed the flake", InputTokens: 700}}); err != nil || !ok {
				t.Fatalf("KeepOutcome = %v, %v", ok, err)
			}
			if ok, err := rig.pending.EndPasses(t.Context(), "t1", run.LaunchID, PassDone, ""); err != nil || !ok {
				t.Fatalf("EndPasses = %v, %v", ok, err)
			}
			return rig.get("t1")
		}},
		"one its node's stop cut": {func(t *testing.T, rig *coordRig) PendingRun {
			t.Helper()
			run := rig.launchedBy("t1", "node-a")
			if ok, err := rig.pending.MarkLost(t.Context(), "t1", run.LaunchID,
				JobLoss{Cause: LossNodeStopped, Node: "node-a", At: rig.now}); err != nil || !ok {
				t.Fatalf("MarkLost = %v, %v", ok, err)
			}
			return rig.get("t1")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			rig.coordinator.node = "node-a"
			run := tc.launch(t, rig)
			rig.runner.Finish(Result{Success: true, Text: "fixed the flake", InputTokens: 900})
			if kept, err := rig.coordinator.readUnclaimed(t.Context(), run); err != nil || !kept {
				t.Fatalf("readUnclaimed = %v, %v; want the job's result kept", kept, err)
			}
			got, found, err := rig.pending.Outcome(t.Context(), run)
			if err != nil || !found || got.Answer || got.Result.Text != "fixed the flake" || got.Result.InputTokens != 900 {
				t.Fatalf("kept %+v, %v, %v; want the whole of what the job came to", got, found, err)
			}
			if row := rig.get("t1"); row.Status != StatusRunning || row.JobPasses() != nil && row.JobPasses().Collected {
				t.Errorf("the run is %s, its passes %+v; want it unclaimed, and nothing collected", row.Status,
					row.JobPasses())
			}
			if kept, err := rig.coordinator.readUnclaimed(t.Context(), rig.get("t1")); err != nil || kept ||
				len(rig.runner.Collected()) != 1 {
				t.Errorf("asked again it kept %v, %v after %d reads of the box; want the box read once", kept, err,
					len(rig.runner.Collected()))
			}
		})
	}
}

// A JOB IS NOT ITS NODE'S TO READ ONCE SOMEBODY ELSE MAY, or while it isn't over: a claim reads it, or its
// end does. Nor where only the seat's holder can tell whether the job's harness had its tools: read as one
// that had none, the turn would be told so.
//
// Mutations, each red: go by the row the waiter listed; or read a job whose bridge nobody recorded.
func TestAJobIsNotItsNodesToReadOnceSomebodyElseMay(t *testing.T) {
	t.Parallel()
	for name, then := range map[string]func(t *testing.T, rig *coordRig, run PendingRun) (bool, error){
		"claimed": func(t *testing.T, rig *coordRig, run PendingRun) (bool, error) {
			t.Helper()
			_, won, err := rig.pending.ClaimForResume(t.Context(), "t1", CompletionTail(run.LaunchID), rigLease)
			return won, err
		},
		"its end decided": func(t *testing.T, rig *coordRig, _ PendingRun) (bool, error) {
			t.Helper()
			_, won, err := rig.pending.DecideEnding(t.Context(), "t1",
				Decision{License: License{WhileIn: Active, Launch: EveryLaunch}, Stop: &RunStop{By: "founder"}})
			return won, err
		},
		"its turn at another job": func(t *testing.T, rig *coordRig, run PendingRun) (bool, error) {
			t.Helper()
			_, err := rig.pending.BeginLaunch(t.Context(), PendingRun{TurnID: "t1", AgentHandle: run.AgentHandle,
				AgentID: run.AgentID, Role: run.Role, Harness: run.Harness, Continues: true}, rigLease)
			return true, err
		},
		"lost with its box": func(t *testing.T, rig *coordRig, run PendingRun) (bool, error) {
			t.Helper()
			return rig.pending.MarkLost(t.Context(), "t1", run.LaunchID,
				JobLoss{Cause: LossLaunchNodeGone, Node: "node-a", At: rig.now})
		},
		"its harness at work after its turn": func(t *testing.T, rig *coordRig, run PendingRun) (bool, error) {
			t.Helper()
			_, won, err := rig.pending.MarkFinishing(t.Context(), "t1", run.LaunchID, []HarnessPass{PassMemory}, time.Hour)
			return won, err
		},
		"its harness's tools unsaid, another node holding the seat": func(t *testing.T, rig *coordRig,
			_ PendingRun) (bool, error) {
			t.Helper()
			return rig.pending.ClaimOwnership(t.Context(), "t1", "node-b:1", rigLease.Epoch+1)
		},
		"being read": func(_ *testing.T, rig *coordRig, run PendingRun) (bool, error) {
			_, begun := rig.coordinator.readUnlessRead(run)
			return begun, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			rig.coordinator.node = "node-a"
			run := rig.launchedBy("t1", "node-a")
			rig.runner.Finish(Result{Success: true, Text: "fixed the flake"})
			if ok, err := then(t, rig, run); err != nil || !ok {
				t.Fatalf("the premise = %v, %v", ok, err)
			}
			if kept, err := rig.coordinator.readUnclaimed(t.Context(), run); err != nil || kept {
				t.Errorf("readUnclaimed = %v, %v; want nothing kept", kept, err)
			}
			if reads := rig.runner.Collected(); len(reads) != 0 {
				t.Errorf("the box was read %d times, want never", len(reads))
			}
		})
	}
}

// A BOX WHOSE JOB IS KEPT SLEEPS until its turn goes on: later polls announce the job, wake nothing and
// begin no reading of what it said, neither once it is kept nor while its node reads it.
//
// Mutations, each red: go by a claim's mark alone, and every poll wakes the box; or advance the reading of a
// job that is the node's to keep, and it is read whole again beside the read that took it.
func TestABoxWhoseJobIsKeptSleepsUntilItsTurnGoesOn(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.coordinator.node = "node-a"
	run := rig.launchedBy("t1", "node-a")
	w := (&hostRig{waiterRig: rig.waiterRig}).waiter("node-a", nil)
	feeds, ok := w.readings.(*LiveFeeds)
	if !ok {
		t.Fatalf("the waiter's readings are %T", w.readings)
	}
	rig.coordinator.readings = feeds
	reading := func() bool {
		feeds.mu.Lock()
		defer feeds.mu.Unlock()
		_, held := feeds.feeds[feedKey{run.TurnID, run.LaunchID}]
		return held
	}
	taken := make(chan struct{})
	read := make(chan struct{})
	take := sync.OnceFunc(func() { close(taken) })
	rig.runner.CollectFunc = func(context.Context) error {
		take()
		<-read
		return nil
	}
	w.keep = func(run PendingRun) {
		rig.coordinator.KeepUnclaimed(run)
		<-taken
	}
	rig.runner.Finish(Result{Success: true, Text: "fixed the flake"})
	tickOnce(t, w)
	if !reading() {
		t.Fatal("the premise: the node keeps no reading of the job it announced")
	}
	for poll := range 3 {
		rig.now = rig.now.Add(DefaultPollInterval)
		tickOnce(t, w)
		if reading() {
			t.Errorf("%d polls into the read of the job, its node began another reading of it", poll)
		}
	}
	close(read)
	rig.coordinator.inflight.Wait()

	box := rig.provider.Box(run.SandboxID)
	for range 5 {
		rig.now = rig.now.Add(2 * reannounceCeilingPolls * DefaultPollInterval)
		w.keep = rig.coordinator.KeepUnclaimed
		tickOnce(t, w)
		rig.coordinator.inflight.Wait()
		if !box.Paused() || reading() {
			t.Fatalf("a later poll left the box asleep %v and began a reading %v; want it asleep, and none",
				box.Paused(), reading())
		}
	}
	if reads := rig.runner.Collected(); len(reads) != 1 {
		t.Errorf("the box was read %d times, want once", len(reads))
	}
}

// A CLAIM THAT COMES WHILE THE NODE SAVES THE JOB WAITS FOR THAT READ, and its turn goes on once.
//
// Mutation: have the node read beside the reads it knows of, and two read one box at once.
func TestAClaimWaitsForItsNodesOwnRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := newCoordRig(t)
		rig.coordinator.node = "node-a"
		held := holdCollections(rig)
		run := rig.launchedBy("t1", "node-a")
		rig.runner.Finish(Result{Success: true, Text: "fixed the flake", InputTokens: 900})
		rig.coordinator.KeepUnclaimed(run)
		synctest.Wait()
		var claim sync.WaitGroup
		payload, ev := rig.completion("t1")
		var err error
		claim.Go(func() { err = rig.coordinator.OnCompleted(t.Context(), payload, ev) })
		synctest.Wait()
		if in := held.in.Load(); in != 1 {
			t.Fatalf("%d reads of one box at once, want one", in)
		}
		held.letOneGo()
		held.letOneGo()
		claim.Wait()
		if calls := rig.resumer.calls(); err != nil || len(calls) != 1 || calls[0].Ended.Text != "fixed the flake" ||
			rig.accountant.total() != 900 {
			t.Fatalf("OnCompleted = %v, resumed %+v, charged %d; want its turn to go on once, and its 900", err, calls,
				rig.accountant.total())
		}
	})
}

// A READ NOBODY WAITS FOR ENDS THOUGH ITS BOX NEVER ANSWERS IT, after as long as another node would wait for
// it: it holds the job's read, which the claim waits for, and one of its node's collections.
//
// Mutation: give it no end, and the claim never reads the box.
func TestAReadNobodyWaitsForEndsThoughItsBoxNeverAnswers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := newCoordRig(t)
		rig.coordinator.node = "node-a"
		run := rig.launchedBy("t1", "node-a")
		rig.runner.Finish(Result{Success: true, Text: "fixed the flake"})
		rig.runner.CollectFunc = func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}
		budget := BoxReadBudget(run, BoxReadCollect, rig.coordinator.threadTraits(run.Harness))
		began, ended := time.Now(), make(chan struct{})
		rig.coordinator.KeepUnclaimed(run)
		go func() {
			rig.coordinator.inflight.Wait()
			close(ended)
		}()
		select {
		case <-ended:
		case <-time.After(2 * budget):
		}
		if took := time.Since(began); took != budget {
			t.Fatalf("the read of a box that never answers went on for %s, want it ended at %s", took, budget)
		}
		rig.runner.CollectFunc = nil
		if err := rig.complete("t1"); err != nil {
			t.Fatalf("OnCompleted: %v", err)
		}
		if calls := rig.resumer.calls(); len(calls) != 1 || calls[0].Ended.Text != "fixed the flake" {
			t.Fatalf("resumed %+v, want the turn to go on with what its job came to", calls)
		}
	})
}

// A NODE THAT STOPS ENDS THE READ IT IS IN AND BEGINS NONE: what the read finds is kept, within the one
// grace its coordinator gives its own work.
//
// Mutations, each red: read under the coordinator's own lifetime, and the stop cuts what it read; don't have
// the stop wait for it; or begin another.
func TestANodeThatStopsEndsTheReadItIsInAndBeginsNone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := newCoordRig(t)
		rig.coordinator.node = "node-a"
		held := holdCollections(rig)
		first, second := rig.launchedBy("t1", "node-a"), rig.launchedBy("t2", "node-a")
		rig.runner.Finish(Result{Success: true, Text: "fixed the flake"})
		rig.coordinator.KeepUnclaimed(first)
		synctest.Wait()
		stopped := make(chan struct{})
		go func() {
			rig.coordinator.Stop()
			close(stopped)
		}()
		synctest.Wait()
		rig.coordinator.KeepUnclaimed(second)
		synctest.Wait()
		if in := held.in.Load(); in != 1 {
			t.Fatalf("%d reads under way as the node stops, want the one it was in", in)
		}
		select {
		case <-stopped:
			t.Fatal("the coordinator stopped with its read of the box under way")
		default:
		}
		held.letOneGo()
		<-stopped
		if got, found, err := rig.pending.Outcome(t.Context(), first); err != nil || !found ||
			got.Result.Text != "fixed the flake" {
			t.Errorf("kept %+v, %v, %v; want what the read found", got, found, err)
		}
		if _, found, err := rig.pending.Outcome(t.Context(), second); err != nil || found {
			t.Errorf("a job handed over once the node stopped was kept: %v, %v", found, err)
		}
	})
}

// A STOP OF A JOB WHOSE RESULT IS KEPT WAITS FOR NO BOX: the job was over when it was read, so the run is
// ended at once, charged for what is kept. Its turn's answer alone is not the whole of it, past which its
// harness worked on, and a store that doesn't say whether anything is kept is asked again.
//
// Mutations, each red: ask the box alone, and the stop waits out the host grace and charges nothing; take the
// answer for the job; or take the store's silence for a job that spent nothing.
func TestAStopOfAJobWhoseResultIsKeptWaitsForNoBox(t *testing.T) {
	t.Parallel()
	silent := &boxAsks{err: ErrBoxHostSilent}
	for name, tc := range map[string]struct {
		asks     *boxAsks
		kept     KeptOutcome
		unsaid   bool
		finished bool
	}{
		"its host silent": {asks: silent, finished: true},
		"its box gone":    {asks: &boxAsks{err: ErrBoxGone}, finished: true},
		"its turn's answer alone kept, its host silent": {asks: silent, kept: KeptOutcome{Answer: true}},
		"the store silent on what is kept":              {asks: silent, unsaid: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			rig.onNode(t, "node-b", tc.asks, &nudges{})
			run := rig.launchedBy("t1", "node-a")
			kept := tc.kept
			kept.Launch = run.LaunchID
			kept.Result = Result{Success: true, Text: "fixed the flake", InputTokens: 900, OutputTokens: 100}
			if ok, err := rig.pending.KeepOutcome(t.Context(), run, kept); err != nil || !ok {
				t.Fatalf("KeepOutcome = %v, %v", ok, err)
			}
			if tc.unsaid {
				rig.pending.runs = &silentPart{fleetRuns: rig.pending.runs, part: coord.RunResult}
			}
			rig.stop(t)
			rig.fireRetries()
			if tc.unsaid {
				rig.now = rig.now.Add(DefaultHostGrace)
				rig.fireRetries()
			}
			_, found, err := rig.pending.Get(t.Context(), "t1")
			if err != nil || found == tc.finished {
				t.Fatalf("the stopped run's record is there %v (%v), want it gone %v", found, err, tc.finished)
			}
			charged, records := 0, 0
			if tc.finished {
				charged, records = 1000, 1
			}
			if total, published := rig.accountant.total(), rig.collected(); total != charged || len(published) != records {
				t.Fatalf("charged %d and published %+v; want %d and %d", total, published, charged, records)
			}
			if tc.finished && (rig.collected()[0].SpendGap != "" || len(rig.stopAnnouncements()) != 1) {
				t.Errorf("published %+v and announced %d stops; want the whole of its spend, and one", rig.collected()[0],
					len(rig.stopAnnouncements()))
			}
		})
	}
}
