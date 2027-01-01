package sandbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/objstore"
)

// ---------------------------------------------------------------------
// a job lost with its host: found by the waiter that drives its box
// ---------------------------------------------------------------------

// A JOB ITS ENGINE'S RESTART KILLED IS RECORDED LOST AND ANNOUNCED, never
// collected as a job that ended: the waiter that drives its box finds it lost
// ([JobLost]) and writes the verdict on the row before the completion goes out
// — the seat's holder acts on the row, not on the announcement — and announces
// it again on its schedule, as a finished job's is, until a claim takes it: the
// first time on the pass an interval later.
//
// Mutation: read a lost job as an ended one in the poll, and the row carries no
// verdict, so its partial output is collected as the round's result.
func TestAJobItsEngineRestartKilledIsRecordedLostAndAnnounced(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	run := rig.launch("t1")
	rig.runner.Lose(Result{Text: "half way through"})

	if fired := rig.tick(); fired != 1 {
		t.Fatalf("announced %d completions for a lost job, want 1", fired)
	}
	got := rig.get("t1")
	if got.Lost == nil || got.Lost.Cause != LossEngineRestarted || !got.Lost.At.Equal(rig.now) ||
		got.LaunchID != run.LaunchID {
		t.Fatalf("the row records %+v on job %s; want the engine's restart at %v on %s",
			got.Lost, got.LaunchID, rig.now, run.LaunchID)
	}
	rig.now = rig.now.Add(DefaultPollInterval)
	if fired := rig.tick(); fired != 1 {
		t.Errorf("the pass an interval later announced %d; want the unclaimed loss announced again", fired)
	}
}

// A LOSS THE STORE DID NOT RECORD IS NOT ANNOUNCED: the claim acts on the row,
// so a completion announced for a loss the row does not carry would be
// collected as a job that ended — the very thing the verdict is for. The next
// pass asks again.
//
// Mutation: announce whatever the record answered, and a lost job's partial
// output is read as its result when the store blinked.
func TestALossTheStoreDidNotRecordIsNotAnnounced(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	rig.launch("t1")
	rig.runner.Lose(Result{})
	refusing := &refusingStore{inner: rig.pending, refuse: refusals("MarkLost")}
	w, err := NewWaiter(WaiterOptions{
		Fleet: fleetOf(func() time.Time { return rig.now }),
		Queue: rig.queue, Pending: refusing, Manager: rig.managers, Readings: nodeReadings(t, rig.managers),
		Now: func() time.Time { return rig.now },
	})
	if err != nil {
		t.Fatalf("NewWaiter: %v", err)
	}
	if fired, err := w.Tick(t.Context()); err != nil || fired != 0 {
		t.Fatalf("Tick = %d, %v; want nothing announced for a loss the row does not carry", fired, err)
	}
	if got := rig.get("t1"); got.Lost != nil {
		t.Fatalf("the refused verdict landed: %+v", *got.Lost)
	}
}

// A BOX GONE FROM WHERE IT RAN IS A LOSS, once the poll's give-up window says
// it is not merely unreachable: its job went with it, and what it did is not
// there to read — so the row says the box is gone, and its round is carried on
// rather than settled as a box that could not be read back.
//
// Mutation: give a vanished box up as unreachable, and the row carries no
// verdict, so its turn ends as collect_unreachable.
func TestABoxGoneFromWhereItRanIsALoss(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	run := rig.launch("t1")
	rig.provider.Vanish(run.SandboxID, true)

	for range MinConnectFailures {
		rig.tick()
	}
	if got := rig.get("t1"); got.Lost != nil {
		t.Fatalf("a box gone for less than the give-up window was judged lost: %+v", *got.Lost)
	}
	rig.now = rig.now.Add(ConnectGiveUp)
	if fired := rig.tick(); fired != 1 {
		t.Fatalf("announced %d once the window passed, want 1", fired)
	}
	if got := rig.get("t1"); got.Lost == nil || got.Lost.Cause != LossBoxGone {
		t.Fatalf("the row records %+v; want the box's loss", got.Lost)
	}
}

// A BOX IN A RUNTIME ITS NODE DOES NOT RUN NOW IS LOST TO ITS RUN, whose round is
// carried on, once the give-up window has passed. Where it lies is said, once. So is
// one of a cell that the node cannot have any more.
//
// Mutations, each red: give it up as unreachable; say nothing; say it at every poll;
// answer for a cell that the node cannot have with why alone.
func TestABoxInARuntimeOutOfReachIsALossThatIsSaid(t *testing.T) {
	_, noCluster := NoCell(errors.New("no cluster around this machine")).Connect(t.Context(), "b1")
	for where, refused := range map[string]error{
		"its files stay in /srv/boxes/b1": fmt.Errorf("%w: its files stay in /srv/boxes/b1", errRuntimeElsewhere),
		"no cluster around this machine":  noCluster,
	} {
		t.Run(where, func(t *testing.T) { aBoxOutOfReachIsALossThatIsSaid(t, refused, where) })
	}
}

func aBoxOutOfReachIsALossThatIsSaid(t *testing.T, refused error, where string) {
	logs := captureLogs(t)
	rig := newWaiterRig(t)
	rig.launch("t1")
	rig.provider.AttachFunc = func(context.Context, string) error { return refused }
	for range MinConnectFailures {
		rig.tick()
	}
	if got := rig.get("t1"); got.Lost != nil {
		t.Fatalf("a box out of reach for less than the give-up window was judged lost: %+v", *got.Lost)
	}
	rig.now = rig.now.Add(ConnectGiveUp)
	rig.tick()
	if got := rig.get("t1"); got.Lost == nil || got.Lost.Cause != LossBoxGone {
		t.Fatalf("the row records %+v; want the box's loss", got.Lost)
	}
	rig.now = rig.now.Add(ConnectGiveUp)
	rig.tick()
	var said []string
	for line := range strings.Lines(logs.String()) {
		if strings.Contains(line, "msg=sandbox_run_box_out_of_reach") {
			said = append(said, line)
		}
	}
	if len(said) != 1 || !strings.Contains(said[0], where) || !strings.Contains(said[0], "goes on in a new box") {
		t.Errorf("it is said as %q, want one line with %q and the new box", said, where)
	}
}

// A BOX THE KERNEL ENDED FOR ITS MEMORY IS LOST TO ITS MEMORY, though only the
// first reach saw why: its backend deletes the ended box at that sight, and
// every later reach finds it merely gone. The run that carries its round on is
// told its box reached its memory ceiling.
//
// Mutation: judge the loss by the last reach alone, and the row says only that
// the box was lost.
func TestABoxTheKernelEndedForItsMemoryIsLostToItsMemory(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	run := rig.launch("t1")
	var seen atomic.Bool
	rig.provider.AttachFunc = func(context.Context, string) error {
		if !seen.Swap(true) {
			return outOfMemory{errors.New("sandbox: the box's pod ended at its memory ceiling")}
		}
		return boxGone{errors.New("sandbox: the box's pod is gone")}
	}

	for range MinConnectFailures {
		rig.tick()
	}
	rig.now = rig.now.Add(ConnectGiveUp)
	if fired := rig.tick(); fired != 1 {
		t.Fatalf("announced %d once the window passed, want 1", fired)
	}
	got := rig.get("t1")
	if got.Lost == nil || got.Lost.Cause != LossBoxOutOfMemory {
		t.Fatalf("the row records %+v; want the box lost to its memory", got.Lost)
	}
	if !strings.Contains(got.Lost.Cause.Why(), "memory ceiling") || run.LaunchID != got.LaunchID {
		t.Errorf("the loss says %q, want its memory ceiling named", got.Lost.Cause.Why())
	}
}

// A BOX THAT IS ONLY UNREACHABLE IS NO LOSS: a box that does not answer may
// still hold a working job, and only a box its backend says is gone is.
//
// Mutation: read every reach that gave up as a loss, and a box behind a broken
// network has its round started again beside it.
func TestABoxThatIsOnlyUnreachableIsNoLoss(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	run := rig.launch("t1")
	rig.provider.AttachFunc = func(context.Context, string) error {
		return errors.New("connection refused")
	}

	for range MinConnectFailures {
		rig.tick()
	}
	rig.now = rig.now.Add(ConnectGiveUp)
	if fired := rig.tick(); fired != 1 {
		t.Fatalf("announced %d once the window passed, want 1", fired)
	}
	if got := rig.get("t1"); got.Lost != nil || got.LaunchID != run.LaunchID {
		t.Fatalf("an unreachable box was judged lost: %+v", got.Lost)
	}
}

// ---------------------------------------------------------------------
// the round carried on: by the seat's holder, from the row
// ---------------------------------------------------------------------

// loseAndClaim launches t1, loses its job with partial as what it had said,
// has the waiter record and announce the loss, and hands the completion to the
// coordinator.
func loseAndClaim(t *testing.T, rig *coordRig, partial Result) error {
	t.Helper()
	return askLoseAndClaim(t, rig, nil, partial)
}

// askLoseAndClaim is [loseAndClaim] for a job that asked a person something
// before it was lost: the ask is recorded on its row while it runs, as the
// run's ask tool records it, and nil asks nothing.
func askLoseAndClaim(t *testing.T, rig *coordRig, asked *Ask, partial Result) error {
	t.Helper()
	rig.launch("t1")
	if asked != nil {
		rig.ask("t1", *asked)
	}
	rig.runner.Lose(partial)
	if fired := rig.tick(); fired != 1 {
		t.Fatalf("announced %d completions for a lost job, want 1", fired)
	}
	payload, ev := rig.completion("t1")
	return rig.coordinator.OnCompleted(t.Context(), payload, ev)
}

// A LOST JOB'S ROUND IS CARRIED ON, NOT COLLECTED: the turn resumes told what
// was lost, that its box was kept — a restart kills the job and leaves the box
// — and how many of the round's jobs have been, against the most a round is
// carried on after. What the job did up to then is read off its box, charged
// and published as its own record, once, marked cut off rather than failed:
// its host cut it off, which says nothing about the run.
//
// Mutation: collect the lost job as an ended one, and the resume carries no
// loss — the turn judges a truncated run as the round's result; skip the read,
// and its spend is charged nowhere.
func TestALostJobsRoundIsCarriedOnNotCollected(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	if err := loseAndClaim(t, rig, Result{Text: "half way through", InputTokens: 900,
		OutputTokens: 100}); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}

	requests := rig.resumer.calls()
	if len(requests) != 1 {
		t.Fatalf("the turn was resumed %d times, want once", len(requests))
	}
	req := requests[0]
	if lost := req.Lost; lost == nil || lost.Cause != LossEngineRestarted || !lost.BoxKept ||
		lost.Losses != 1 || lost.Limit != MaxRoundLosses {
		t.Fatalf("resumed with %+v; want the engine's restart, the box kept, the round's first loss", lost)
	}
	if req.Success || req.InputTokens != 900 || req.OutputTokens != 100 {
		t.Errorf("resumed as success=%v with %d/%d tokens; want the cut-off job's spend, never a success",
			req.Success, req.InputTokens, req.OutputTokens)
	}
	if !strings.Contains(req.Answer, "cut off") || !strings.Contains(req.Answer, "half way through") {
		t.Errorf("the job's account %q does not say it was cut off beside what it said", req.Answer)
	}
	if charged := rig.accountant.total(); charged != 1000 {
		t.Errorf("charged %d tokens for the lost job, want its 1000", charged)
	}
	launches := rig.collected()
	if len(launches) != 1 {
		t.Fatalf("published %d records for the lost job, want its own one", len(launches))
	}
	if rec := launches[0]; rec.Failed || !strings.Contains(rec.Notes, "cut off") {
		t.Errorf("the lost job's record is failed=%v with notes %q; want it noted cut off, not failed",
			rec.Failed, rec.Notes)
	}
	if failed := rig.failures(); len(failed) != 0 {
		t.Errorf("announced %+v; a lost job is carried on, not failed", failed)
	}
}

// A ROUND ALREADY LOST COUNTS IT: the resume says how many of the round's jobs
// have been lost, this one included, so the turn stops starting a round that
// keeps taking its host down.
//
// Mutation: hand the turn the row's count without this job, and a round is
// carried on once more than [MaxRoundLosses] allows.
func TestALostJobCountsTheRoundsLossesBeforeIt(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	ctx := t.Context()
	first := rig.launch("t1")
	// THE ROUND WAS CARRIED ON ONCE ALREADY: its first job lost, and a
	// relaunch continuing it, in the same box.
	if marked, err := rig.pending.MarkLost(ctx, "t1", first.LaunchID,
		JobLoss{Cause: LossEngineRestarted, At: rig.now}); err != nil || !marked {
		t.Fatalf("MarkLost = %v, %v", marked, err)
	}
	relaunch := first
	relaunch.Continues = true
	if _, err := rig.pending.BeginLaunch(ctx, relaunch, rigLease); err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	if err := rig.pending.AttachSandbox(ctx, "t1", BoxRef{
		SandboxID: first.SandboxID, CommandID: "cmd-2", Harness: "claude-code",
		PauseTTLSec: DefaultPauseTTL.Seconds(),
	}, rigLease); err != nil {
		t.Fatalf("AttachSandbox: %v", err)
	}
	rig.suspend("t1")
	rig.runner.Lose(Result{})
	if fired := rig.tick(); fired != 1 {
		t.Fatalf("announced %d completions for the second lost job, want 1", fired)
	}
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	requests := rig.resumer.calls()
	if len(requests) != 1 || requests[0].Lost == nil || requests[0].Lost.Losses != 2 {
		t.Fatalf("resumed with %+v; want the round's second loss", requests)
	}
}

// A LOST JOB THAT HAD ASKED A PERSON IS PARKED ON ITS QUESTION, as a job that
// finished asking is: its question was written and its harness on its way out, and
// the answer is what carries it on — a fresh run would ask again, or guess.
//
// Mutation: carry every lost job's round on, and a question already put to a
// person is dropped.
func TestALostJobThatHadAskedIsParkedOnItsQuestion(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	asked := whichBranch()
	if err := askLoseAndClaim(t, rig, &asked, Result{}); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if got := rig.get("t1"); got.Status != StatusAwaiting || got.Question != "which branch?" {
		t.Fatalf("the run is %s asking %q; want it parked on its question", got.Status, got.Question)
	}
	if requests := rig.resumer.calls(); len(requests) != 0 {
		t.Errorf("the turn was resumed %d times for a job parked on its question", len(requests))
	}
}

// A LOST JOB'S BOX THAT DOES NOT ANSWER IS ASKED AGAIN, as any collection is,
// so its spend is not lost to one blip — and once it has not answered for the
// give-up window, the round is carried on without it.
//
// Mutation: carry the round on at the first failed read, and the lost job's
// spend is never charged; hand it back for ever, and the round never goes on;
// publish no launch record for it, and its spend reads as nothing spent.
func TestALostJobsUnreadableBoxIsAskedAgainThenLeftBehind(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.runner.CollectErr = errors.New("connection reset")
	err := loseAndClaim(t, rig, Result{InputTokens: 500})
	if err == nil {
		t.Fatal("a failed read of the lost job's box was not handed back for a retry")
	}
	if got := rig.get("t1"); got.Status != StatusRunning || got.Lost == nil {
		t.Fatalf("the run is %s with loss %+v; want it handed back running, its verdict kept",
			got.Status, got.Lost)
	}
	if requests := rig.resumer.calls(); len(requests) != 0 {
		t.Fatalf("the turn was resumed before the read was given up: %+v", requests)
	}

	for range MinConnectFailures {
		if len(rig.resumer.calls()) > 0 {
			break
		}
		rig.now = rig.now.Add(ConnectGiveUp)
		payload, ev := rig.completion("t1")
		_ = rig.coordinator.OnCompleted(t.Context(), payload, ev)
	}
	requests := rig.resumer.calls()
	if len(requests) != 1 || requests[0].Lost == nil {
		t.Fatalf("resumed %+v; want the round carried on once the read was given up", requests)
	}
	if charged := rig.accountant.total(); charged != 0 {
		t.Errorf("charged %d tokens nobody read", charged)
	}
	// ITS SPEND IS UNKNOWN, NOT NOTHING: the launch is published unread, so
	// the alarm, the live window and usage read it, and the turn is told.
	launches := rig.collected()
	if len(launches) != 1 || launches[0].SpendGap != types.SpendUnknown || launches[0].SpendGapWhy == "" ||
		launches[0].TotalTokens != 0 {
		t.Errorf("published %+v; want one launch record of no tokens, its spend unknown and why", launches)
	}
	if requests[0].SpendGap != types.SpendUnknown {
		t.Errorf("the turn resumed with spend gap %q, want unknown", requests[0].SpendGap)
	}
}

// A LOSS CAUSE THIS BUILD DOES NOT KNOW IS A LOSS ALL THE SAME, said in general
// terms. A build records causes an older one has no word for, as this one
// records launch_node_store_silent on a row an older build may read when the
// seat moves to it. Read as a cause it does not know, never Valid, it leaves no
// box to read, the job's round is carried on, and what the run carrying it on is
// told of it is the general sentence: nothing refuses the row, and nothing
// panics. Every cause this build knows is Valid and says what happened in words
// of its own.
//
// Mutation: drop launch_node_store_silent from LossCauses, or its words from
// Why, and a cause this build records reads as one it does not know.
func TestALossCauseThisBuildDoesNotKnowIsCarriedOnInGeneralTerms(t *testing.T) {
	t.Parallel()
	general := LossCause("").Why()
	for _, cause := range []LossCause{LossEngineRestarted, LossBoxGone, LossLaunchNodeGone,
		LossLaunchNodeStoreSilent, LossBoxOutOfMemory, LossNodeStopped} {
		if !cause.Valid() || cause.Why() == general {
			t.Errorf("cause %q: Valid %v, why %q; want a cause this build knows, said in words of its own",
				cause, cause.Valid(), cause.Why())
		}
	}
	unknown := LossCause("a_cause_of_a_newer_build")
	if unknown.Valid() || unknown.Why() != general || unknown.LeavesBox() {
		t.Fatalf("an unknown cause: Valid %v, why %q, leaves its box %v; want it unknown, said in general "+
			"terms, leaving no box to read", unknown.Valid(), unknown.Why(), unknown.LeavesBox())
	}

	rig := newCoordRig(t)
	reads := readHere(rig)
	run := rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "the box's account"})
	if marked, err := rig.pending.MarkLost(t.Context(), "t1", run.LaunchID,
		JobLoss{Cause: unknown, At: rig.now}); err != nil || !marked {
		t.Fatalf("MarkLost = %v, %v", marked, err)
	}
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	resumed := rig.resumer.calls()
	if len(resumed) != 1 || resumed[0].Lost == nil || resumed[0].Lost.Cause != unknown ||
		resumed[0].Lost.Why != general || resumed[0].Lost.BoxKept {
		t.Fatalf("the turn resumed %d times (%+v); want its round carried on once, said in general terms, "+
			"in a fresh box", len(resumed), resumed)
	}
	if *reads != 0 {
		t.Fatalf("read the box of a job lost to a cause that leaves none %d times", *reads)
	}
	if failed := rig.failures(); len(failed) != 0 {
		t.Fatalf("announced %+v for a lost job whose round is carried on", failed)
	}
}

// A LOST RUN'S LINE SAYS HOW LONG IT RAN AND SINCE ITS SAVE, in whole seconds to
// the loss: ran_s from its launch and since_save_s from the newest kept capture
// of its own launch, each left out where no clock gave its instant (an earlier
// launch's capture says nothing of this job), and a final capture kept after
// the loss gives zero, never below it. The instants and seconds are literals.
//
// Not parallel: it captures the process-wide logger ([captureLogs]).
//
// Mutation: read the kept capture whatever its launch; drop a guard on an
// unknown instant; drop the clamp; or drop the figures from the line, and a
// case goes red.
func TestALostRunsLineSaysHowLongItRanAndSinceItsSave(t *testing.T) {
	started := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	saved := time.Date(2026, 8, 23, 12, 1, 15, 0, time.UTC)
	found := time.Date(2026, 8, 23, 12, 2, 30, 0, time.UTC)
	afterwards := time.Date(2026, 8, 23, 12, 3, 0, 0, time.UTC)
	launched := func(start time.Time, kept *SessionCapture) PendingRun {
		return PendingRun{TurnID: "t1", LaunchID: "job-2", LaunchSeq: 2,
			Launch: LaunchRecord{StartedAt: start}, Kept: kept}
	}
	ownCapture := func(at time.Time, final bool) *SessionCapture {
		return &SessionCapture{Launch: "job-2", LaunchSeq: 2, CaptureSeq: 1, State: CaptureLanded,
			Final: final, At: at}
	}
	for _, c := range []struct {
		name string
		run  PendingRun
		at   time.Time
		want map[string]any
	}{
		{"a job that kept a capture of its own launch", launched(started, ownCapture(saved, false)), found,
			map[string]any{"ran_s": 150, "since_save_s": 75}},
		{"a job whose turn kept only an earlier launch's capture",
			launched(started, &SessionCapture{Launch: "job-2", LaunchSeq: 1, CaptureSeq: 1,
				State: CaptureLanded, At: saved}), found,
			map[string]any{"ran_s": 150}},
		{"a launch recorded with no start", launched(time.Time{}, ownCapture(saved, false)), found,
			map[string]any{"since_save_s": 75}},
		{"a final capture kept after the loss was found", launched(started, ownCapture(afterwards, true)), found,
			map[string]any{"ran_s": 150, "since_save_s": 0}},
		{"a kept capture stating no instant", launched(started, ownCapture(time.Time{}, false)), found,
			map[string]any{"ran_s": 150}},
		{"a verdict stating no instant", launched(started, ownCapture(saved, false)), time.Time{},
			map[string]any{}},
	} {
		spans := lossSpans(c.run, c.at)
		got := map[string]any{}
		for i := 0; i+1 < len(spans); i += 2 {
			got[spans[i].(string)] = spans[i+1]
		}
		if len(spans)%2 != 0 || len(got) != len(c.want) {
			t.Errorf("%s: the line says %v, want %v", c.name, spans, c.want)
			continue
		}
		for key, want := range c.want {
			if got[key] != want {
				t.Errorf("%s: the line says %s=%v, want %v", c.name, key, got[key], want)
			}
		}
	}

	// THE CARRY SAYS THEM: a job launched, a capture of it kept, its box lost
	// from its host, and its round carried on.
	logs := captureLogs(t)
	rig := newCoordRig(t)
	rig.now = started
	run := rig.launch("t1")
	if took, err := rig.pending.StampCapture(t.Context(), "t1", SessionCapture{Launch: run.LaunchID,
		LaunchSeq: run.LaunchSeq, CaptureSeq: 1, State: CaptureLanded, At: saved,
		Object: objstore.KeyAt(saved).String(), ObjectHash: strings.Repeat("e", 64),
		ObjectSize: 5}); err != nil || !took {
		t.Fatalf("stamping the job's kept capture = %v, %v", took, err)
	}
	rig.now = found
	if marked, err := rig.pending.MarkLost(t.Context(), "t1", run.LaunchID,
		JobLoss{Cause: LossBoxGone, At: found}); err != nil || !marked {
		t.Fatalf("MarkLost = %v, %v", marked, err)
	}
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	var line string
	for l := range strings.Lines(logs.String()) {
		if strings.Contains(l, "sandbox_run_lost_carried_on") {
			line = l
		}
	}
	if !strings.Contains(line, " ran_s=150 ") || !strings.Contains(line, " since_save_s=75 ") {
		t.Fatalf("the carry's line %q does not say the job ran 150 s and 75 s since its kept capture", line)
	}
}
