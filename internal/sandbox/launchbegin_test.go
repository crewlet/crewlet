package sandbox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
)

// resumedOnce is a turn that relaunches once with req and ends with what that
// came to.
func resumedOnce(rig **coordRig, req func() LaunchRequest) resumes {
	return func(ctx context.Context, resume ResumeRequest) error {
		if err := resume.Begin(ctx, ResumeCarriesOn); err != nil {
			return err
		}
		_, err := (*rig).coordinator.Launch(ctx, (*rig).manager, req())
		return err
	}
}

// NOTHING OF A RELAUNCH IS OPENED WHILE ITS BOX IS PREPARED: the row is the claim, and
// says which box the preparation is clearing, before it is touched. One that fails
// there gives the claim back without that box, and the next launch starts in a fresh
// one with the answer still to tell, its agent never told that its checkout is there.
//
// Mutations, each red: open the job before the runner's start; mark no box; keep the
// box named; leave it standing.
func TestARelaunchIsNotOpenedWhileItsBoxIsPrepared(t *testing.T) {
	t.Parallel()
	rig, cause := newCoordRig(t), errors.New("the disk is full")
	claim := claimedRun(t, rig, true)
	rig.runner.Prepare = func(ctx context.Context) error {
		now, _, err := rig.pending.Get(ctx, "t1")
		if err != nil || now.Status != StatusResumed || now.LaunchID != claim.LaunchID || now.Answer == nil ||
			now.Relaunch == nil || now.Relaunch.Box != claim.SandboxID {
			t.Errorf("while its box is prepared the row is %q of job %q, relaunching %+v (%v); want the claim, box %q named",
				now.Status, now.LaunchID, now.Relaunch, err, claim.SandboxID)
		}
		return cause
	}
	if _, err := rig.coordinator.Launch(t.Context(), rig.manager, relaunchReq()); !errors.Is(err, cause) {
		t.Fatalf("Launch = %v, want %v", err, cause)
	}
	now := rig.get("t1")
	if now.Status != StatusResumed || now.LaunchID != claim.LaunchID || now.Relaunch != nil || now.Ending != nil ||
		now.Answer == nil || now.Answer.Taken() || now.HasBox() {
		t.Fatalf("the row = %q of job %q in box %q, relaunching %+v, ending %+v, answer %+v; want the claim, its answer "+
			"unheard and no box", now.Status, now.LaunchID, now.SandboxID, now.Relaunch, now.Ending, now.Answer)
	}
	if !slices.Contains(rig.provider.KilledIDs(), claim.SandboxID) || len(rig.failures()) != 0 {
		t.Errorf("killed %v, announced %+v; want the prepared box killed and nothing announced",
			rig.provider.KilledIDs(), rig.failures())
	}
	rig.runner.Prepare = nil
	handBack(t, rig, claim, true)
	takeRecorded(t, rig)
	req := relaunchReq()
	req.Continue = &Continuation{SessionID: "s-before", Brief: "your checkout is as you left it"}
	next, err := rig.coordinator.Launch(t.Context(), rig.manager, req)
	if err != nil || next.SandboxID == claim.SandboxID {
		t.Fatalf("the next launch = a job in %q, %v; want one in a fresh box", next.SandboxID, err)
	}
	if ran := rig.runner.Started(); ran[0].Resume != "" || ran[0].Brief != req.Brief {
		t.Errorf("its agent was handed %q, continuing %q; want the brief of a fresh box", ran[0].Brief, ran[0].Resume)
	}
}

// A BOX NO WRITE COULD MARK IS NOT TOUCHED: the launch gives the claim back with that
// box still its own.
//
// Mutation: prepare it all the same, and a node that stops there leaves a run
// naming a box whose last result is cleared.
func TestABoxThatCannotBeMarkedIsNotPrepared(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	claim := claimedRun(t, rig, false)
	rig.coordinator.pending = &refusingStore{inner: rig.coordinator.pending, refuse: []string{"MarkRelaunchBox"}}
	rig.runner.Prepare = func(context.Context) error { t.Error("the box was prepared"); return nil }
	if _, err := rig.coordinator.Launch(t.Context(), rig.manager, relaunchReq()); !errors.Is(err, errRefusedCall) {
		t.Fatalf("Launch = %v, want %v", err, errRefusedCall)
	}
	if now := rig.get("t1"); now.Status != StatusResumed || now.SandboxID != claim.SandboxID || now.Relaunch != nil ||
		len(rig.provider.KilledIDs()) != 0 {
		t.Errorf("the row = %q in box %q relaunching %+v, killed %v; want the claim in its own box", now.Status,
			now.SandboxID, now.Relaunch, rig.provider.KilledIDs())
	}
}

// A RUNNER THAT STARTS A JOB NO ROW NAMES IS REFUSED, and one that begins its job
// twice: a job runs only as the row says.
//
// Mutation: take the runner's word that its job started.
func TestAJobItsRunnerNeverBeganIsRefused(t *testing.T) {
	t.Parallel()
	for name, answered := range map[string]bool{"a relaunch": true, "a first launch": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			if answered {
				claimedRun(t, rig, true)
			}
			rig.runner.Unbegun = true
			if _, err := rig.coordinator.Launch(t.Context(), rig.manager, relaunchReq()); !errors.Is(err, errNeverBegun) {
				t.Fatalf("Launch = %v, want %v", err, errNeverBegun)
			}
			run, found, err := rig.pending.Get(t.Context(), "t1")
			if err != nil || found != answered || answered && (run.Status != StatusResumed || run.Answer == nil) {
				t.Errorf("the row = %v %q, %v; want a claim given back, a first launch ended", found, run.Status, err)
			}
		})
	}
}

// WHAT ENDS A LAUNCH ENDS ITS BOX'S PREPARATION, which may take minutes and whose box
// no stop finds on the row: a person's stop and a seat that moved, within the second
// it is asked in. A DRAIN DOES NOT: the preparation is bounded, and cut short it
// costs the box.
//
// Mutations, each red: prepare under the turn's own context; end it on a drain.
func TestWhatEndsALaunchEndsItsPreparation(t *testing.T) {
	t.Parallel()
	moved := errors.New("the seat moved")
	for name, c := range map[string]struct {
		end  func(t *testing.T, rig *coordRig, moves func())
		want error
	}{
		"a stop": {func(t *testing.T, rig *coordRig, _ func()) {
			if err := rig.coordinator.StopSeat(t.Context(), "swe", RunStop{By: "Ada"}); err != nil {
				t.Errorf("StopSeat: %v", err)
			}
		}, ErrRunEnding},
		"a moved seat": {func(_ *testing.T, _ *coordRig, moves func()) { moves() }, moved},
		"a drain":      {func(*testing.T, *coordRig, func()) {}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rig := newCoordRig(t)
				claimedRun(t, rig, true)
				var moves, drains func()
				req := relaunchReq()
				req.Fence, moves = overOnce(moved)
				req.Draining, drains = overOnce(errors.New("the node drains"))
				rig.runner.Prepare = func(ctx context.Context) error {
					// THE ASKING HAS BEGUN, and waits: what it shares with the case unguarded is
					// then a race in every run, not in some.
					synctest.Wait()
					c.end(t, rig, moves)
					if c.want == nil {
						drains()
					}
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-time.After(time.Minute):
						return nil
					}
				}
				began := time.Now()
				_, err := rig.coordinator.Launch(t.Context(), rig.manager, req)
				took := time.Since(began)
				if !errors.Is(err, c.want) || c.want != nil && took > 2*waitAsksEvery || c.want == nil && took < time.Minute {
					t.Fatalf("Launch = %v after %v, want %v", err, took, c.want)
				}
				now := rig.get("t1")
				if c.want == nil {
					if now.Status != StatusLaunching && now.Status != StatusRunning {
						t.Errorf("the row is %q, want its job started", now.Status)
					}
				} else if now.Status != StatusResumed || now.Relaunch != nil || now.HasBox() {
					t.Errorf("the row = %q relaunching %+v in box %q; want the claim, the prepared box off it",
						now.Status, now.Relaunch, now.SandboxID)
				}
			})
		})
	}
}

// A LAUNCH THAT IS OVER AS ITS BOX IS READY OPENS NO JOB, whatever ended it: the end
// is asked for once more right before the write, not only every second before it. Its
// turn's cap is no such end: the job opens, for its poll to end as the cap's.
//
// Mutations, each red: open it on the last tick's word, and a job starts that nobody
// wants; refuse one past its cap, and the turn is told of a launch that failed.
func TestALaunchOverAsItsBoxIsReadyOpensNoJob(t *testing.T) {
	t.Parallel()
	moved := errors.New("the seat moved")
	for name, c := range map[string]struct {
		end  func(rig *coordRig, moves func())
		want error
	}{
		"a moved seat":         {func(_ *coordRig, moves func()) { moves() }, moved},
		"a turn past its hour": {func(rig *coordRig, _ func()) { rig.now = rig.now.Add(2 * time.Hour) }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { // No second passes before the write.
				rig := newCoordRig(t)
				claim := claimedRun(t, rig, true)
				var moves func()
				req := relaunchReq()
				req.Fence, moves = overOnce(moved)
				req.Turn.Deadline = rig.coordinator.fleet().DeadlineIn(time.Hour)
				rig.runner.Prepare = func(context.Context) error { c.end(rig, moves); return nil }
				if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); !errors.Is(err, c.want) {
					t.Fatalf("Launch = %v, want %v", err, c.want)
				}
				if now := rig.get("t1"); c.want == nil {
					if now.LaunchID == claim.LaunchID || !now.PastDeadline(rig.coordinator.fleet()) ||
						len(rig.runner.Started()) != 1 {
						t.Errorf("the row is job %q's until %v, %d jobs started; want the next job's, past its cap",
							now.LaunchID, now.Deadline.Shown(), len(rig.runner.Started()))
					}
				} else if now.Status != StatusResumed || now.LaunchID != claim.LaunchID || now.Answer == nil ||
					now.Relaunch != nil || len(rig.runner.Started()) != 0 {
					t.Errorf("the row = %q of job %q relaunching %+v, %d jobs started; want the claim and none", now.Status,
						now.LaunchID, now.Relaunch, len(rig.runner.Started()))
				}
			})
		})
	}
}

// A COMPLETION WHOSE RELAUNCH FOUND ITS SEAT LET GO IS HANDED TO THE SEAT'S HOLDER,
// though the turn's fence says so before the store refused anything: deferred, at no
// cost to the delivery. While this node's lease still holds the seat it is a failed
// resume as any other, held for its next attempt.
//
// Mutation: answer the fence's error alone, and the delivery is NAK'd as a failure.
func TestARelaunchFencedOffALostSeatIsHandedToItsHolder(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		letGo bool
		want  queue.Outcome
	}{
		"the seat let go":              {letGo: true, want: queue.OutcomeDefer},
		"the seat held, by this lease": {want: queue.OutcomeAck},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			moved := errors.New("the seat moved")
			var closed atomic.Bool
			var rig *coordRig
			rig = newCoordRigWith(t, func(o *CoordinatorOptions) {
				o.Lease = func(string) (Fence, bool) { return rigLease, !c.letGo || !closed.Load() }
				o.Resume = resumedOnce(&rig, func() LaunchRequest {
					req := relaunchReq()
					req.Fence = func() error {
						if closed.Load() {
							return moved
						}
						return nil
					}
					return req
				})
			})
			rig.launch("t1")
			rig.runner.Prepare = func(context.Context) error { closed.Store(true); return nil }
			_, ev := rig.completion("t1")
			err := rig.coordinator.OnEvent(t.Context(), ev)
			if got := controlResult(err); errors.Is(err, moved) != c.letGo || got.Outcome != c.want {
				t.Errorf("the completion came to %v, left %v; want it to say the seat moved: %v, left %v", err,
					got.Outcome, c.letGo, c.want)
			}
			if row := rig.get("t1"); (row.HeldFor == ResumeFailing) == c.letGo {
				t.Errorf("the run is held for %q, want it held for its failed resume only where the seat is", row.HeldFor)
			}
		})
	}
}

// AN OPENING THE STORE DOES NOT ANSWER IS ASKED ONLY WHILE THE LAUNCH MAY GO ON: a
// moved seat, the turn's deadline and a drain end it, and what the write may have
// opened is ended or, where it never landed, given back. The turn is told which.
//
// Mutations, each red: ask while the store is silent whatever ends the launch; answer
// the store's silence alone.
func TestWhatEndsALaunchEndsItsUnansweredOpening(t *testing.T) {
	t.Parallel()
	over := errors.New("over")
	for name, ends := range map[string]func(req *LaunchRequest, over func() error){
		"a moved seat": func(req *LaunchRequest, over func() error) { req.Fence = over },
		"a drain":      func(req *LaunchRequest, over func() error) { req.Draining = over },
		"the turn's cap": func(req *LaunchRequest, _ func() error) {
			req.Turn.Deadline = fleetOf(time.Now)().DeadlineIn(30 * time.Second)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.Fleet = fleetOf(time.Now) })
				claimedRun(t, rig, true)
				runs := &outageRuns{fleetRuns: rig.pending.runs, lasts: 10 * time.Minute}
				rig.pending.runs = runs
				req := relaunchReq()
				began := time.Now()
				ends(&req, overFrom(began.Add(30*time.Second), over))
				rig.runner.Prepare = runs.opens
				want := over
				if !req.Turn.Deadline.IsZero() {
					want = context.DeadlineExceeded
				}
				if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); !errors.Is(err, want) ||
					errors.Is(err, turn.ErrPermanent) {
					t.Fatalf("Launch through a silent store = %v, want %v, the claim's to go on", err, want)
				}
				if took := time.Since(began); took < 30*time.Second || took > 3*time.Minute {
					t.Errorf("the launch gave up after %v, want once it was over at 30s", took)
				}
				if n := len(rig.runner.Started()); n != 0 {
					t.Errorf("%d jobs started, want none", n)
				}
			})
		})
	}
}

// A TURN WHOSE CAP PASSES AS ITS LAUNCH WAITS FOR THE STORE ENDS AS ONE PAST ITS CAP, and
// is not run again: a relaunch's run is announced so, its completion spent, and a first
// launch is refused for good.
//
// Mutations, each red: ask past the cap; answer the first launch's as a failure like
// any other, and its trigger starts the turn again on a new cap.
func TestATurnWhoseCapPassesInASilentStoreEndsAsPastIt(t *testing.T) {
	t.Parallel()
	const capped = 30 * time.Second
	onTheBubble := func(o *CoordinatorOptions) { o.Fleet = fleetOf(time.Now) }
	t.Run("a first launch", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			rig := newCoordRigWith(t, onTheBubble)
			runs := &outageRuns{fleetRuns: rig.pending.runs, lasts: 10 * time.Minute}
			rig.pending.runs = runs
			rig.runner.Prepare = runs.opens
			req := launchReq("t1")
			req.Turn.Deadline = rig.coordinator.fleet().DeadlineIn(capped)
			_, err := rig.coordinator.Launch(t.Context(), rig.manager, req)
			if _, abandoned := turn.Abandon(turn.Result{}, err); !abandoned || !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("Launch = %v, abandoned %v; want the cap's end, never retried", err, abandoned)
			}
		})
	})
	for name, lands := range map[string]bool{"a relaunch": false, "a relaunch whose opening landed": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var rig *coordRig
				resumed, deadline := 0, time.Now().Add(capped)
				rig = newCoordRigWith(t, func(o *CoordinatorOptions) {
					onTheBubble(o)
					o.Resume = resumedOnce(&rig, func() LaunchRequest {
						resumed++
						req := relaunchReq()
						req.Turn.Deadline = rig.get("t1").Deadline
						return req
					})
				})
				rig.launchUntil("t1", deadline)
				rig.runner.Finish(Result{Success: true, Text: "checked the monitors"})
				runs := &outageRuns{fleetRuns: rig.pending.runs, lands: lands, lasts: 2 * time.Minute}
				rig.pending.runs = runs
				rig.runner.Prepare = runs.opens
				_, ev := rig.completion("t1")
				if err := rig.coordinator.OnEvent(t.Context(), ev); controlResult(err).Outcome != queue.OutcomeAck {
					t.Errorf("the completion came to %v, want it spent", err)
				}
				for range 20 {
					time.Sleep(answerRetryCeiling)
					rig.fireRetries()
					synctest.Wait()
				}
				if !rig.gone("t1") || resumed != 1 || len(rig.failures()) != 1 {
					t.Errorf("the run is gone %v after %d resumes, announced %+v; want it ended once, resumed once",
						rig.gone("t1"), resumed, rig.failures())
				}
				if !lands && !rig.endedWith("t1", types.ExecutorFailureDeadline) {
					t.Errorf("the run was announced ended %+v, want past its cap", rig.failures())
				}
			})
		})
	}
}

// overOnce answers err once over is called, whichever goroutine asks: a launch asks its
// fence and its drain from one of its own too ([LaunchRequest.Fence]).
func overOnce(err error) (asked func() error, over func()) {
	var is atomic.Bool
	return func() error {
		if is.Load() {
			return err
		}
		return nil
	}, func() { is.Store(true) }
}

// overFrom answers err from when on.
//
//fixedwait:bubble
func overFrom(when time.Time, err error) func() error {
	return func() error {
		if time.Now().Before(when) {
			return nil
		}
		return err
	}
}

// A NODE THAT STOPS WHILE A RELAUNCH OF A FINISHED ROUND IS PREPARED LOSES NOTHING:
// the seat's next holder gives the round back, collected and never charged twice, its
// half-cleared box off the row and itself the one to announce it, counting a failed
// resume; past [ResumeGiveUp] the run ends. The old holder's write opens nothing.
//
// Mutations, each red: end the run at the first; leave the box named; leave the round
// to the box's host; count nothing; forget the charge.
func TestAFinishedRoundSurvivesItsNodeStoppingInItsRelaunch(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.coordinator.node, rig.waiter.node = "node-b", "node-b"
	rig.launchWith("t1", func(run *PendingRun) { run.LaunchNode = "node-gone" })
	claim := rig.get("t1")
	if _, won, err := rig.pending.ClaimForResume(t.Context(), "t1", CompletionTail(claim.LaunchID),
		rigLease); err != nil || !won || claim.LaunchNode != "node-gone" {
		t.Fatalf("ClaimForResume = %v, %v of a job on %q", won, err, claim.LaunchNode)
	}
	fence := rigLease
	charge := ChargedMark{Seat: 7}
	if ok, err := rig.pending.MarkResumeBegun(t.Context(), "t1", claim.LaunchID, fence, ResumeBegun{
		Carry: ResumeCollects, Charge: charge, Published: true}); err != nil || !ok {
		t.Fatalf("MarkResumeBegun = %v, %v", ok, err)
	}
	for died := 1; ; died++ {
		row := rig.get("t1")
		held, reserved, err := rig.pending.ReserveLaunch(t.Context(), row, fence)
		if err != nil || !reserved {
			t.Fatalf("death %d: ReserveLaunch = %v, %v", died, reserved, err)
		}
		if row.HasBox() {
			if err := rig.pending.MarkRelaunchBox(t.Context(), "t1", held.LaunchID, row.SandboxID, fence); err != nil {
				t.Fatal(err)
			}
		}
		old := fence
		fence = Fence{Owner: "node-b:1", Epoch: fence.Epoch + 1}
		now, did := rig.coordinator.reapTail(t.Context(), rig.get("t1"), fence.Owner, fence.Epoch)
		if did == reapEnded {
			if died < MinResumeFailures {
				t.Fatalf("death %d ended the run, want %d of them across %v first", died, MinResumeFailures, ResumeGiveUp)
			}
			return
		}
		if died > MinResumeFailures {
			t.Fatal("a relaunch that kills its node is made for ever")
		}
		if did != reapMoved || now == nil || now.Status != StatusRunning || now.LaunchID != claim.LaunchID || now.HasBox() ||
			!now.Launch.Collected || !now.Launch.Published || now.Charge.Seat != charge.Seat || now.Relaunch != nil ||
			now.LaunchNode != rig.coordinator.node || now.Launch.ResumeFailures != died || !rig.waiter.polls(*now) {
			t.Fatalf("death %d: the next holder's reap = %v, %+v; want the finished job given back without its box",
				died, did, now)
		}
		row.Reserved, row.Box = held.LaunchID, &BoxRef{SandboxID: "box-late"}
		if _, err := rig.pending.BeginLaunch(t.Context(), row, old); err == nil {
			t.Fatal("the old holder opened its job on the run given back")
		}
		rig.now = rig.now.Add(ResumeGiveUp)
		if _, won, err := rig.pending.ClaimForResume(t.Context(), "t1", CompletionTail(claim.LaunchID),
			fence); err != nil || !won {
			t.Fatalf("death %d: ClaimForResume = %v, %v", died, won, err)
		}
	}
}

// A FINISHED ROUND WHOSE NODE GOES AS ITS RELAUNCH STILL WAITS GOES ON ONCE, its box
// not begun on and so still the gone node's: the next holder gives the round back, the
// job is found lost past the host grace, and its round is carried on. The job was read,
// so it is charged and published once and its turn is told what it spent.
//
// Mutations, each red: record nothing of what the read found, at the begin or at the
// publish; state the spend unknown; forget what was charged and published.
func TestAFinishedRoundWhoseNodeGoesAsItsRelaunchWaitsGoesOnOnce(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.coordinator.node = "node-a"
	rig.launchedBy("t1", "node-a")
	rig.runner.Finish(Result{Success: true, Text: "fixed it", InputTokens: 9000, OutputTokens: 700,
		CacheReadTokens: 6000, CacheWriteTokens: 1500})

	next := Fence{Owner: "node-b:1", Epoch: rigLease.Epoch + 1}
	opts := rig.opts
	opts.Lease = leased(next)
	successor, err := NewCoordinator(opts)
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	t.Cleanup(successor.Stop)
	asks := &boxAsks{err: ErrBoxHostSilent}
	successor.node, successor.boxes = "node-b", asks

	rig.resumer.during = func(ctx context.Context, _ PendingRun) {
		rig.resumer.during = nil // the node goes once
		if _, reserved, err := rig.pending.ReserveLaunch(ctx, rig.getIn(ctx, "t1"), rigLease); err != nil || !reserved {
			t.Errorf("ReserveLaunch = %v, %v", reserved, err)
		}
		if _, did := successor.reapTail(ctx, rig.getIn(ctx, "t1"), next.Owner, next.Epoch); did != reapMoved {
			t.Errorf("the next holder's reap = %v, want the round given back", did)
		}
	}
	payload, ev := rig.completion("t1")
	_ = rig.coordinator.OnCompleted(t.Context(), payload, ev) // the node that goes: what it answers nobody hears
	row := rig.get("t1")
	if row.Status != StatusRunning || !row.HasBox() || row.LaunchNode != "node-a" || !row.Launch.Collected {
		t.Fatalf("the round was given back as %s on %q, box %q; want running, in the box on node-a",
			row.Status, row.LaunchNode, row.SandboxID)
	}

	fleet := &roster{}
	fleet.set("node-a", false)
	w := (&hostRig{waiterRig: rig.waiterRig}).waiter("node-b", fleet)
	tickOnce(t, w)
	rig.now = rig.now.Add(DefaultHostGrace)
	tickOnce(t, w)
	if lost := rig.get("t1").Lost; lost == nil || lost.Cause != LossLaunchNodeGone {
		t.Fatalf("past the host grace the job's loss is %+v, want its node gone", lost)
	}

	payload, ev = rig.completion("t1")
	for range 2 { // the announcement, and a copy of it
		if err := successor.OnCompleted(t.Context(), payload, ev); err != nil {
			t.Fatalf("OnCompleted: %v", err)
		}
	}
	requests := rig.resumer.calls()
	if len(requests) != 2 || requests[1].Lost == nil || requests[1].Lost.BoxKept {
		t.Fatalf("the turn was resumed %d times, want its round collected, then carried on once without its box",
			len(requests))
	}
	first, on := requests[0], requests[1]
	if on.InputTokens != first.InputTokens || on.OutputTokens != first.OutputTokens || on.SpendGap != "" ||
		on.CacheReadTokens != first.CacheReadTokens || on.CacheWriteTokens != first.CacheWriteTokens {
		t.Errorf("carried on with %d in, %d out (%d, %d cached), gap %q; want what the job was read to have spent",
			on.InputTokens, on.OutputTokens, on.CacheReadTokens, on.CacheWriteTokens, on.SpendGap)
	}
	if total, records := rig.accountant.total(), rig.collected(); total != 9700 || len(records) != 1 ||
		records[0].SpendGap != "" {
		t.Errorf("charged %d and published %+v; want its 9700 and its record, once", total, records)
	}
	if told, reads := rig.failures(), asks.reads(); len(told) != 0 || len(reads) != 0 {
		t.Errorf("announced %+v and asked the gone node's box %v; want neither", told, reads)
	}
}

// WHAT A JOB LOST UNREAD HAD SPENT IS WHAT WAS EVER READ OF IT: a whole read's figure
// with that read's own gap, else its answer's alone as a lower bound, else unknown.
//
// Mutations, each red: leave the answer's read out; call it whole.
func TestALostJobsSpendIsWhatWasReadOfIt(t *testing.T) {
	t.Parallel()
	answered := &RunPasses{Launch: "l1", Answer: &ReadSpend{InputTokens: 5, OutputTokens: 1}}
	for name, tc := range map[string]struct {
		run    PendingRun
		tokens int
		gap    types.SpendGap
		why    types.SpendGapWhy
	}{
		"never read":        {PendingRun{LaunchID: "l1"}, 0, types.SpendUnknown, types.SpendWhyBoxLost},
		"its answer alone":  {PendingRun{LaunchID: "l1", Passes: answered}, 6, types.SpendCut, types.SpendWhyBoxLost},
		"another job's":     {PendingRun{LaunchID: "l2", Passes: answered}, 0, types.SpendUnknown, types.SpendWhyBoxLost},
		"whole":             {spentRow(ReadSpend{InputTokens: 8, OutputTokens: 2}, answered), 10, "", ""},
		"whole, itself cut": {spentRow(ReadSpend{InputTokens: 8, Gap: types.SpendCut}, nil), 8, types.SpendCut, types.SpendWhyBoxLost},
		"whole, unstated":   {spentRow(ReadSpend{Gap: types.SpendUnknown}, nil), 0, types.SpendUnknown, types.SpendWhyBoxLost},
	} {
		got := spentBefore(tc.run, unreadSpend(Result{}, types.SpendWhyBoxLost))
		if got.InputTokens+got.OutputTokens != tc.tokens || got.SpendGap != tc.gap || got.SpendGapWhy != tc.why {
			t.Errorf("%s: %d tokens, gap %q (%q); want %d, %q (%q)", name, got.InputTokens+got.OutputTokens,
				got.SpendGap, got.SpendGapWhy, tc.tokens, tc.gap, tc.why)
		}
	}
}

// spentRow is a row whose job l1 a collection read whole as spent.
func spentRow(spent ReadSpend, passes *RunPasses) PendingRun {
	return PendingRun{LaunchID: "l1", Launch: LaunchRecord{Spent: &spent}, Passes: passes}
}

// A JOB OPENED AND LOST WITH ITS NODE SAYS WHAT BECAME OF THE PERSON'S ANSWER: it may
// have been acted on, so it is asked for again once that is checked.
//
// Mutation: say only that the node stopped.
func TestAJobLostWithItsNodeSaysItHadAnAnswer(t *testing.T) {
	t.Parallel()
	for name, answered := range map[string]bool{"a person's answer": true, "a finished round": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			claim := claimedRun(t, rig, answered)
			rig.coordinator.frameEnds("t1")
			claim.Continues = true
			held, reserved, err := rig.pending.ReserveLaunch(t.Context(), claim, rigLease)
			if err != nil || !reserved {
				t.Fatalf("ReserveLaunch = %v, %v", reserved, err)
			}
			claim.Reserved, claim.Box = held.LaunchID, &BoxRef{SandboxID: "box-next", Since: held.LaunchOpened}
			if _, err := rig.pending.BeginLaunch(t.Context(), claim, rigLease); err != nil {
				t.Fatalf("BeginLaunch: %v", err)
			}
			if _, did := rig.coordinator.reapTail(t.Context(), rig.get("t1"), "node-b:1", rigLease.Epoch+1); did != reapEnded {
				t.Fatalf("the reap = %v, want the run ended", did)
			}
			told := rig.failures()
			if len(told) != 1 || strings.Contains(told[0].Detail, relaunchLostHeardDetail) != answered {
				t.Errorf("announced %+v; want once, asking for the answer again %v", told, answered)
			}
		})
	}
}

// A RELAUNCH THAT FAILS IN ITS PREPARATION IS TRIED AGAIN AND RUNS, its finished round
// read from what the first collection kept, the box it was in gone.
//
// Mutation: keep it only once the box is gone, and a node that stops while it
// prepares the box leaves neither.
func TestARoundWhosePreparedBoxIsGoneIsReadFromItsRecord(t *testing.T) {
	t.Parallel()
	var rig *coordRig
	tries, read := 0, []string{}
	rig = newCoordRigWith(t, func(o *CoordinatorOptions) {
		o.Resume = resumes(func(ctx context.Context, req ResumeRequest) error {
			tries++
			read = append(read, req.Answer)
			return resumedOnce(&rig, func() LaunchRequest { return launchReq("t1") })(ctx, req)
		})
	})
	rig.launchWith("t1", func(*PendingRun) {})
	rig.coordinator.countRun("swe", StatusRunning)
	rig.runner.Finish(Result{Text: "surveyed", Success: true})
	cause := errors.New("the disk is full")
	rig.runner.Prepare = func(ctx context.Context) error {
		run, _, err := rig.pending.Get(ctx, "t1")
		if err != nil {
			return err
		}
		if kept, found, err := rig.pending.Outcome(ctx, run); err != nil || !found || kept.Launch != run.LaunchID {
			t.Errorf("while its box is prepared the round's record holds %+v, %v, %v; want what its job came to", kept,
				found, err)
		}
		return cause
	}
	payload, ev := rig.completion("t1")
	spentByAFailedResume(t, rig.coordinator.OnCompleted(t.Context(), payload, ev))
	if now := rig.get("t1"); now.Status != StatusRunning || now.HasBox() || !now.Launch.Collected {
		t.Fatalf("the run is %q in box %q, collected %v; want the round given back, collected, in none", now.Status,
			now.SandboxID, now.Launch.Collected)
	}
	rig.runner.Prepare = nil
	rig.pastItsWait()
	payload, ev = rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("the round collected again: %v", err)
	}
	if tries != 2 || len(rig.failures()) != 0 || read[0] != read[1] {
		t.Errorf("resumed %d times with %q, announced %+v; want twice with the same report", tries, read, rig.failures())
	}
}

// A PREPARED BOX WHOSE KILL IS REFUSED IS NAMED BY NO ROW, so its host's sweep finds
// it, and no launch of this node continues in it.
//
// Mutation: leave it named, and the finished job is collected from a box whose result
// is cleared.
func TestAPreparedBoxWhoseKillIsRefusedIsItsHostsToReclaim(t *testing.T) {
	t.Parallel()
	rig, cause := newCoordRig(t), errors.New("no")
	launch, relaunch := launchReq("t1"), relaunchReq()
	launch.Spec.Placement, relaunch.Spec.Placement = Direct, Direct // A host lists the boxes of its own cells.
	first, err := rig.coordinator.Launch(t.Context(), rig.manager, launch)
	if err != nil {
		t.Fatal(err)
	}
	rig.suspend("t1")
	if _, won, err := rig.pending.ClaimForResume(t.Context(), "t1", CompletionTail(first.LaunchID),
		rigLease); err != nil || !won {
		t.Fatalf("ClaimForResume = %v, %v", won, err)
	}
	rig.coordinator.frameBegins("t1")
	defer rig.coordinator.frameEnds("t1")
	rig.provider.KillFunc = func(context.Context, string) error { return cause }
	rig.runner.StartErr = cause
	if _, err := rig.coordinator.Launch(t.Context(), rig.manager, relaunch); !errors.Is(err, cause) {
		t.Fatalf("Launch = %v, want %v", err, cause)
	}
	if now := rig.get("t1"); now.Status != StatusResumed || now.HasBox() || now.Relaunch != nil {
		t.Fatalf("the row = %q in box %q relaunching %+v; want the claim, in none", now.Status, now.SandboxID, now.Relaunch)
	}
	rig.provider.KillFunc, rig.runner.StartErr = nil, nil
	rig.waiter.sweep(t.Context(), rig.manager, nil, "")
	if !slices.Contains(rig.provider.KilledIDs(), first.SandboxID) {
		t.Errorf("the host's sweep killed %v, want %q too", rig.provider.KilledIDs(), first.SandboxID)
	}
}
