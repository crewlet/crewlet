package sandbox

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv/kvtest"
	"github.com/crewlet/crewlet/internal/events/types"
)

// slowRuns is the fleet's run records with every call taking a while each way.
type slowRuns struct {
	fleetRuns
	crossing func()
}

func (s slowRuns) MutateSandboxRun(ctx context.Context, turnID string,
	decide func(coord.Record) (coord.SandboxRunChange, error)) (coord.Record, bool, error) {
	s.crossing()
	defer s.crossing()
	return s.fleetRuns.MutateSandboxRun(ctx, turnID, decide)
}

func (s slowRuns) SandboxRun(ctx context.Context, turnID string) (coord.Record, bool, error) {
	s.crossing()
	defer s.crossing()
	return s.fleetRuns.SandboxRun(ctx, turnID)
}

func (s slowRuns) SandboxRuns(ctx context.Context) ([]coord.Record, error) {
	s.crossing()
	defer s.crossing()
	return s.fleetRuns.SandboxRuns(ctx)
}

// resumes is a turn resumed by what it does.
type resumes func(ctx context.Context, req ResumeRequest) error

func (r resumes) Resume(ctx context.Context, req ResumeRequest) error { return r(ctx, req) }

// AN ANSWER SURVIVES ITS SEAT MOVING AS THE RELAUNCH THAT TELLS IT GIVES UP,
// wherever the seat's next holder comes in: before the old holder's launch
// notices, between its give-back and its turn's end, or under the claim's
// release. A lease that goes is also what ends the launch's wait, so the two come
// together.
//
// Mutation: take the job off the claim as the launch gives up and leave the answer
// taken, and a holder that comes before the release reads it as spent.
func TestAnAnswerSurvivesItsSeatMovingAsItsRelaunchGivesUp(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ unwinds, from, to, step time.Duration }{
		{0, -20 * time.Millisecond, 20 * time.Millisecond, time.Millisecond},
		{20 * time.Millisecond, -30 * time.Millisecond, 50 * time.Millisecond, 2 * time.Millisecond},
		{200 * time.Millisecond, -30 * time.Millisecond, 230 * time.Millisecond, 10 * time.Millisecond},
	} {
		for offset := c.from; offset <= c.to; offset += c.step {
			t.Run(fmt.Sprintf("the turn unwinds in %v, the next holder %v after", c.unwinds, offset), func(t *testing.T) {
				t.Parallel()
				movedInTheWait(t, c.unwinds, offset)
			})
		}
	}
}

// movedInTheWait moves the seat under a relaunch that waits for room, its next
// holder recovering it offset after the launch notices, and holds the answer to
// have been given back.
func movedInTheWait(t *testing.T, unwinds, offset time.Duration) {
	synctest.Test(t, func(t *testing.T) {
		budget := NewBoxBudget(memoryRoom(4), nil)
		var rig *coordRig
		var gone atomic.Bool
		moved := errors.New("the seat moved")
		rig = newCoordRigWith(t, func(o *CoordinatorOptions) {
			o.BoxBudget = budget
			o.Resume = resumes(func(ctx context.Context, req ResumeRequest) error {
				if err := req.Begin(ctx, ResumeCarriesOn); err != nil {
					return err
				}
				launch := relaunchReq()
				launch.BoxRoom = memoryRoom(4)
				launch.Fence = func() error {
					if gone.Load() {
						return moved
					}
					return nil
				}
				_, err := rig.coordinator.Launch(ctx, rig.manager, launch)
				time.Sleep(unwinds)
				return err
			})
		})
		place(t, rig, StatusAnswered)
		held, err := budget.Admit(t.Context(), memoryRoom(4), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		held.Bind("box-other", "job-other")
		budget.Recount(budget.Mark(), map[string]BoxHold{"box-other": {Launch: "job-other", Room: memoryRoom(4)}})
		rig.pending.runs = slowRuns{fleetRuns: rig.pending.runs, crossing: func() { time.Sleep(time.Millisecond) }}
		done := make(chan struct{})
		go func() {
			defer close(done)
			rig.coordinator.resumeOwed(t.Context(), rig.get("t1"))
		}()
		time.Sleep(waitAsksEvery / 2)
		if now := rig.get("t1"); now.RoomWaitSince.IsZero() {
			t.Fatalf("the premise: a relaunch waiting for room; the run is %q", now.Status)
		}
		gone.Store(true)
		time.Sleep(waitAsksEvery/2 + offset)
		next, fence := rig.peer(t), Fence{Owner: "node-b:1", Epoch: rigLease.Epoch + 1}
		next.lease = leased(fence)
		if err := next.RecoverSeat(t.Context(), "swe", fence.Owner, fence.Epoch, rigInbox, nil); err != nil {
			t.Fatalf("RecoverSeat: %v", err)
		}
		<-done
		if now := rig.get("t1"); now.Status != StatusAnswered || now.Ending != nil || now.Answer == nil ||
			now.Answer.Taken() || now.Relaunch != nil {
			t.Errorf("the run is %q, ending %+v, its answer %+v, relaunching %+v; want the answer given back", now.Status,
				now.Ending, now.Answer, now.Relaunch)
		}
	})
}

// THE SEAT MOVES WHILE THE STORE IS SILENT, as the write that opens the relaunch's
// job goes out: its next holder recovers it as the store comes back or later. The
// answer is told by one job, or its run ends and says so once, and nothing of the
// former holder's undoes what the next one made of the run.
//
// Mutations, each red: ask again only what may have opened the job; take the job off
// the claim with no fence; leave the answer taken.
func TestAnAnswerSurvivesItsSeatMovingInAnOutage(t *testing.T) {
	t.Parallel()
	for _, lands := range []bool{true, false} {
		for _, lasts := range []time.Duration{300 * time.Millisecond, 4 * time.Second, 10 * time.Second, 20 * time.Second} {
			for _, offset := range []time.Duration{0, time.Millisecond, 700 * time.Millisecond, 3 * time.Second,
				9 * time.Second, 30 * time.Second} {
				t.Run(fmt.Sprintf("landed %v, %v, the next holder %v after", lands, lasts, offset), func(t *testing.T) {
					t.Parallel()
					movedInAnOutage(t, lands, lasts, offset)
				})
			}
		}
	}
}

// movedInAnOutage moves the seat as an outage of lasts begins, its next holder
// recovering it offset after the store is back, and holds the answer to one end.
func movedInAnOutage(t *testing.T, lands bool, lasts, offset time.Duration) {
	synctest.Test(t, func(t *testing.T) {
		var rig *coordRig
		var runs *outageRuns
		holder := func() *Coordinator { return rig.coordinator }
		rig = newCoordRigWith(t, func(o *CoordinatorOptions) {
			o.Resume = resumes(func(ctx context.Context, req ResumeRequest) error {
				if err := req.Begin(ctx, ResumeCarriesOn); err != nil {
					return err
				}
				launch, on := relaunchReq(), holder()
				if on == rig.coordinator {
					// THE SEAT GOES as the write that opens the job goes out.
					rig.runner.Prepare = runs.opens
					launch.Fence = func() error {
						if runs.begun() {
							return errors.New("the seat moved")
						}
						return nil
					}
				}
				launched, err := on.Launch(ctx, rig.manager, launch)
				if err != nil {
					return err
				}
				_, err = rig.pending.MarkSuspended(ctx, req.Run.TurnID, Suspension{Launch: launched.LaunchID,
					State: []byte(`{"messages":[]}`)})
				return err
			})
		})
		place(t, rig, StatusAnswered)
		before := rig.get("t1")
		runs = &outageRuns{fleetRuns: rig.pending.runs, lands: lands, lasts: lasts}
		rig.pending.runs = runs
		done := make(chan struct{})
		go func() {
			defer close(done)
			rig.coordinator.resumeOwed(t.Context(), before)
		}()
		synctest.Wait()
		if !runs.begun() {
			t.Fatal("the premise: a relaunch whose job is being opened")
		}
		time.Sleep(lasts + offset)
		synctest.Wait() // The outage ends at its instant before anybody asks at it.
		next, fence := rig.peer(t), Fence{Owner: "node-b:1", Epoch: rigLease.Epoch + 1}
		next.lease = leased(fence)
		holder = func() *Coordinator { return next }
		if err := next.RecoverSeat(t.Context(), "swe", fence.Owner, fence.Epoch, rigInbox, nil); err != nil {
			t.Fatalf("RecoverSeat: %v", err)
		}
		<-done
		for range 10 {
			time.Sleep(answerRetryCeiling)
			rig.now = rig.now.Add(time.Second)
			rig.fireRetries()
			synctest.Wait()
		}
		run, found, err := rig.pending.Get(t.Context(), "t1")
		told, back := rig.failures(), rig.handedBack()
		switch {
		case err != nil:
			t.Fatal(err)
		case found && run.Status == StatusRunning && run.LaunchID != before.LaunchID:
			if len(told) != 0 || len(back) != 0 {
				t.Errorf("the next job runs, yet %+v is announced and %v handed back", told, back)
			}
		case found:
			t.Errorf("the run is %s under %s, its answer %+v; want its next job running or the run ended", run.Status,
				run.LaunchID, run.Answer)
		case len(told) != 1 || len(back) > 1:
			t.Errorf("the run ended, announced as %+v, %v handed back; want it said once", told, back)
		}
	})
}

// lostAnswer is a fleet's run records on a real broker across a link that goes
// silent once the write which opens the relaunch's job has landed there, its answer
// lost; every call after that is the broker's own to answer.
type lostAnswer struct {
	fleetRuns
	silence func()
	armed   atomic.Bool
	silent  atomic.Bool
	// again is closed as the next call for the row or a part of it goes out.
	again chan struct{}
	once  sync.Once
}

func (s *lostAnswer) MutateSandboxRun(ctx context.Context, turnID string,
	decide func(coord.Record) (coord.SandboxRunChange, error)) (coord.Record, bool, error) {
	if !s.armed.CompareAndSwap(true, false) {
		return s.fleetRuns.MutateSandboxRun(ctx, turnID, decide)
	}
	if _, _, err := s.fleetRuns.MutateSandboxRun(ctx, turnID, decide); err != nil {
		return coord.Record{}, false, err
	}
	s.silence()
	s.silent.Store(true)
	return coord.Record{}, false, fmt.Errorf("%w: write the sandbox run: the answer was lost", coord.ErrUnavailable)
}

func (s *lostAnswer) SandboxRunPart(ctx context.Context, turnID string, part coord.RunPart) (coord.Record, bool, error) {
	if s.silent.Load() {
		s.once.Do(func() { close(s.again) })
	}
	return s.fleetRuns.SandboxRunPart(ctx, turnID, part)
}

// ON THE EMBEDDED BROKER, whose silence is its own to word: a link that carries
// nothing while the job is opened, back within the budget, and its job runs; back
// once the launch gave up, and the run ends, its answer handed back to the seat.
//
// Mutations: give up at the first call the broker leaves unanswered, and the first
// case's run is ended or left launching; let a silent ask have its row's whole
// crossing while the node drains, and the second case's link is back by then.
func TestARelaunchOpensAcrossALinkThatWentSilent(t *testing.T) {
	t.Parallel()
	drains := errors.New("the node drains")
	for name, inTime := range map[string]bool{"back in time": true, "back too late": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			across := kvtest.SlowLeaf(t, 32<<20)
			rig := newCoordRig(t)
			claimedRun(t, rig, true)
			row, ok, err := rig.pending.runs.SandboxRun(t.Context(), "t1")
			if err != nil || !ok {
				t.Fatalf("the claim's row = %v, %v", ok, err)
			}
			if made, err := across.Member.CreateSandboxRun(t.Context(), "t1", row.Value, nil); err != nil || !made {
				t.Fatalf("CreateSandboxRun = %v, %v", made, err)
			}
			mend := sync.OnceFunc(func() { across.Link.Mend(server.DEFAULT_GLOBAL_ACCOUNT) })
			t.Cleanup(mend)
			runs := &lostAnswer{fleetRuns: across.Leaf, again: make(chan struct{}),
				silence: func() { across.Link.Blackhole(server.DEFAULT_GLOBAL_ACCOUNT) }}
			store := NewCoordStore(runs, fleetOf(nil))
			rig.coordinator.pending = &endingSeen{PendingStore: store, seen: func() {
				if !inTime {
					mend()
				}
			}}
			if inTime {
				go func() { <-runs.again; mend() }()
			}
			req := relaunchReq()
			rig.runner.Prepare = func(context.Context) error { runs.armed.Store(true); return nil }
			if !inTime {
				req.Draining = func() error {
					select {
					case <-runs.again: // The silent ask is under way.
						return drains
					default:
						return nil
					}
				}
			}
			result, err := rig.coordinator.Launch(t.Context(), rig.manager, req)
			run, found, getErr := NewCoordStore(across.Member, fleetOf(nil)).Get(t.Context(), "t1")
			if getErr != nil {
				t.Fatal(getErr)
			}
			told, back := rig.failures(), rig.handedBack()
			switch {
			case inTime && (err != nil || !found || run.LaunchID != result.LaunchID || run.SandboxID != result.SandboxID):
				t.Errorf("Launch = %+v, %v, its row there %v of %q in %q; want the job opened once", result, err, found,
					run.LaunchID, run.SandboxID)
			case !inTime && (!errors.Is(err, drains) || found && run.Ending == nil || len(told) != 1 ||
				told[0].Reason != types.ExecutorFailureRelaunchFailed || len(back) != 1):
				t.Errorf("Launch = %v, the row there %v ending %+v, announced %+v, handed back %v; want the run ended, "+
					"told once and the answer back", err, found, run.Ending, told, back)
			}
		})
	}
}

// endingSeen tells of each ending a coordinator is about to decide.
type endingSeen struct {
	PendingStore
	seen func()
}

func (s *endingSeen) DecideEnding(ctx context.Context, turnID string, d Decision) (PendingRun, bool, error) {
	s.seen()
	return s.PendingStore.DecideEnding(ctx, turnID, d)
}
