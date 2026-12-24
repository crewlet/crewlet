package sandbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
)

// outageRuns is the fleet's run records through a store outage that begins as the
// write which opens the relaunch's job goes out.
type outageRuns struct {
	fleetRuns
	mu     sync.Mutex
	armed  bool
	lands  bool // the write that begins the outage lands
	hang   bool // a call waits out its client's five seconds before it fails
	writes bool // only writes go unanswered
	lasts  time.Duration
	silent bool // from the write that begins the outage until it has lasted
}

func (s *outageRuns) down(ctx context.Context, op string, write bool) error {
	s.mu.Lock()
	silent, hang := s.silent && (write || !s.writes), s.hang
	s.mu.Unlock()
	if !silent {
		return nil
	}
	if hang {
		wait, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		<-wait.Done()
	}
	return fmt.Errorf("%w: %s: no leader", coord.ErrUnavailable, op)
}

func (s *outageRuns) MutateSandboxRun(ctx context.Context, turnID string,
	decide func(coord.Record) (coord.SandboxRunChange, error)) (coord.Record, bool, error) {
	s.mu.Lock()
	first := s.armed
	if first {
		s.armed, s.silent = false, s.lasts > 0
		time.AfterFunc(s.lasts, s.ends) //fixedwait:simulated how long the store is silent
	}
	lands := s.lands
	s.mu.Unlock()
	if first {
		if lands {
			if _, _, err := s.fleetRuns.MutateSandboxRun(ctx, turnID, decide); err != nil {
				return coord.Record{}, false, err
			}
		}
		return coord.Record{}, false, fmt.Errorf("%w: write the sandbox run: the answer was lost", coord.ErrUnavailable)
	}
	if err := s.down(ctx, "change the sandbox run", true); err != nil {
		return coord.Record{}, false, err
	}
	return s.fleetRuns.MutateSandboxRun(ctx, turnID, decide)
}

func (s *outageRuns) MutateSandboxRunPart(ctx context.Context, turnID string, part coord.RunPart,
	decide func(coord.Record, bool) ([]byte, error)) (coord.Record, bool, error) {
	if err := s.down(ctx, "change the run's part", true); err != nil {
		return coord.Record{}, false, err
	}
	return s.fleetRuns.MutateSandboxRunPart(ctx, turnID, part, decide)
}

func (s *outageRuns) SandboxRunPart(ctx context.Context, turnID string, part coord.RunPart) (coord.Record, bool, error) {
	if err := s.down(ctx, "read the run's part", false); err != nil {
		return coord.Record{}, false, err
	}
	return s.fleetRuns.SandboxRunPart(ctx, turnID, part)
}

func (s *outageRuns) SandboxRun(ctx context.Context, turnID string) (coord.Record, bool, error) {
	if err := s.down(ctx, "read the run", false); err != nil {
		return coord.Record{}, false, err
	}
	return s.fleetRuns.SandboxRun(ctx, turnID)
}

func (s *outageRuns) SandboxRuns(ctx context.Context) ([]coord.Record, error) {
	if err := s.down(ctx, "list the runs", false); err != nil {
		return nil, err
	}
	return s.fleetRuns.SandboxRuns(ctx)
}

func (s *outageRuns) SandboxRunStandings(ctx context.Context) ([]coord.StoodRun, error) {
	if err := s.down(ctx, "list the runs", false); err != nil {
		return nil, err
	}
	return s.fleetRuns.SandboxRunStandings(ctx)
}

// ends has the store answer again.
func (s *outageRuns) ends() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.silent = false
}

// arm begins the outage with the next write of a run's row.
func (s *outageRuns) arm() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.armed = true
}

// relaunches is a turn that takes what drove it and relaunches, its first
// relaunch with the outage armed as its opening is next to be written.
type relaunches struct {
	rig   **coordRig
	runs  **outageRuns
	times int
}

func (r *relaunches) Resume(ctx context.Context, req ResumeRequest) error {
	if err := req.Begin(ctx, ResumeCarriesOn); err != nil {
		return err
	}
	r.times++
	rig, launch := *r.rig, relaunchReq()
	if r.times == 1 {
		launch.Decided = func(LaunchDecision) { (*r.runs).arm() }
	}
	if _, err := rig.coordinator.Launch(ctx, rig.manager, launch); err != nil {
		return err
	}
	_, err := rig.pending.MarkSuspended(ctx, req.Run.TurnID, Suspension{State: []byte(`{"messages":[]}`)})
	return err
}

// AN ANSWER'S NEXT JOB RUNS, OR ITS RUN ENDS AND THE ANSWER GOES BACK TO THE SEAT,
// once, however the store goes silent as the write that opens that job goes out,
// and however long. No row stays launching, no answer stays with nothing resuming
// it, and a store back within the budget is asked while it lasts.
//
// Mutations, each red: ask again only what may have opened the job, and a read
// refused after a write that landed leaves the row launching; end the run without
// the claim's job, and an answer the opening never took is resumed by nobody;
// end it without a note, and it ends in silence; keep the answer off the ending,
// and it is gone; let the waits double on, and a store back in ten seconds is
// asked too late.
func TestAStoreSilentAsARelaunchOpensLosesNoAnswerUntold(t *testing.T) {
	t.Parallel()
	for _, lands := range []bool{true, false} {
		for _, mode := range []string{"fails at once", "hangs", "writes only"} {
			for _, lasts := range []time.Duration{0, 300 * time.Millisecond, 3 * time.Second, 10 * time.Second,
				20 * time.Second, time.Minute} {
				t.Run(fmt.Sprintf("landed %v, %s, %v", lands, mode, lasts), func(t *testing.T) {
					t.Parallel()
					synctest.Test(t, func(t *testing.T) {
						var rig *coordRig
						var runs *outageRuns
						turn := &relaunches{rig: &rig, runs: &runs}
						rig = newCoordRigWith(t, func(o *CoordinatorOptions) { o.Resume = turn })
						place(t, rig, StatusAnswered)
						before := rig.get("t1")
						runs = &outageRuns{fleetRuns: rig.pending.runs, lands: lands, hang: mode == "hangs",
							writes: mode == "writes only", lasts: lasts}
						rig.pending.runs = runs
						rig.coordinator.resumeOwed(t.Context(), before)
						for range 20 {
							time.Sleep(answerRetryCeiling)
							rig.now = rig.now.Add(time.Second)
							rig.fireRetries()
							synctest.Wait()
						}
						ranOrTold(t, rig, before, !lands || lasts <= 3*time.Second ||
							lasts == 10*time.Second && mode != "hangs")
					})
				})
			}
		}
	}
}

// ranOrTold holds t1 to its next job running, or, unless it must run, to an end
// that was announced once and gave the person's reply back to the seat, once.
func ranOrTold(t *testing.T, rig *coordRig, before PendingRun, mustRun bool) {
	t.Helper()
	run, found, err := rig.pending.Get(t.Context(), "t1")
	held, told, back := rig.coordinator.SeatHeldBySandbox("swe"), rig.failures(), rig.handedBack()
	switch {
	case err != nil:
		t.Fatal(err)
	case found && run.Status == StatusRunning && run.LaunchID != before.LaunchID:
		if !held || len(told) != 0 || len(back) != 0 {
			t.Errorf("the next job runs, the seat held %v, %+v announced and %v handed back; want it held and "+
				"nothing lost", held, told, back)
		}
	case found:
		t.Errorf("the run is %s under %s, its answer on it %v; want its next job running or the run ended",
			run.Status, run.LaunchID, run.Answer != nil)
	case mustRun:
		t.Errorf("the run ended (%+v), want its next job running", told)
	case held:
		t.Error("the seat is held by a run that ended")
	case len(told) != 1 || told[0].Reason != types.ExecutorFailureRelaunchFailed ||
		told[0].Detail != relaunchLostDetail+replyReturnedDetail || len(back) != 1:
		t.Errorf("the run ended, announced as %+v, %v handed back; want once each, saying the answer goes back",
			told, back)
	}
}

// AN ANSWER GIVEN BY TURN HAS NO ORDINARY FORM to go back to the seat in, so the
// end of the run it never reached says it has to be given again.
//
// Mutation: hand back every answer, and one by turn goes to the seat, which spends
// it as an answer the run no longer takes.
func TestAnAnswerByTurnARelaunchLostHasToBeGivenAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := newCoordRig(t)
		place(t, rig, StatusAwaiting)
		run := rig.get("t1")
		words, answer := chatReply(answerOnTheDM, "the release branch", nil).answerOf(rig.now)
		words.Via, answer.Via = types.AnswerViaOperator, types.AnswerViaOperator
		if _, won, err := rig.pending.RecordAnswer(t.Context(), "t1", run.LaunchID,
			sealedOnto(t, rigAnswers(), run, words, answer), rigLease); err != nil || !won {
			t.Fatalf("RecordAnswer = %v, %v", won, err)
		}
		takeRecorded(t, rig)
		rig.coordinator.frameBegins("t1")
		defer rig.coordinator.frameEnds("t1")
		runs := &outageRuns{fleetRuns: rig.pending.runs, lands: true, lasts: openRetryBudget + time.Second}
		rig.pending.runs = runs
		req := relaunchReq()
		req.Decided = func(LaunchDecision) { runs.arm() }
		if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); !errors.Is(err, coord.ErrUnavailable) {
			t.Fatalf("Launch = %v, want the store's silence", err)
		}
		for range 5 {
			time.Sleep(answerRetryCeiling)
			rig.fireRetries()
			synctest.Wait()
		}
		told, back := rig.failures(), rig.handedBack()
		if len(told) != 1 || told[0].Detail != relaunchLostDetail+relaunchLostAnswerDetail || len(back) != 0 {
			t.Errorf("announced %+v, %v handed back; want once, saying the answer has to be given again", told, back)
		}
	})
}

// A RELAUNCH WHOSE HARNESS DOES NOT START ends its run and says what went with
// it: a person's answer, which that job may have acted on and so never goes back
// by itself, or a finished round. A turn's first launch says nothing here, its own
// turn being the one that failed.
//
// Mutations, each red: announce no relaunch; announce every launch; say an answer
// was lost where the claim held none; hand back one a job may have heard.
func TestARelaunchThatNeverStartsSaysWhatItLost(t *testing.T) {
	t.Parallel()
	cause := errors.New("the harness does not start")
	for name, c := range map[string]struct {
		launch func(t *testing.T, rig *coordRig) LaunchRequest
		says   string
	}{
		"a person's answer": {func(t *testing.T, rig *coordRig) LaunchRequest {
			claimedRun(t, rig, true)
			return relaunchReq()
		}, relaunchLostHeardDetail},
		"a finished round": {func(t *testing.T, rig *coordRig) LaunchRequest {
			claimedRun(t, rig, false)
			return launchReq("t1")
		}, "what its last job pushed is on its branch"},
		"a reply too large to be an answer": {func(t *testing.T, rig *coordRig) LaunchRequest {
			refusalTaken(t, rig)
			rig.coordinator.frameBegins("t1")
			t.Cleanup(func() { rig.coordinator.frameEnds("t1") })
			return relaunchReq()
		}, "what its last job pushed is on its branch"},
		"a first launch": {func(*testing.T, *coordRig) LaunchRequest { return launchReq("t1") }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			req := c.launch(t, rig)
			rig.runner.StartErr = cause
			if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); !errors.Is(err, cause) {
				t.Fatalf("Launch = %v, want %v", err, cause)
			}
			if back := rig.handedBack(); len(back) != 0 {
				t.Errorf("%v handed back, though its job may have acted on it", back)
			}
			told := rig.failures()
			if c.says == "" {
				if len(told) != 0 {
					t.Errorf("a first launch announced %+v, which its own turn says", told)
				}
				return
			}
			if len(told) != 1 || told[0].Reason != types.ExecutorFailureRelaunchFailed || !strings.Contains(told[0].Detail, c.says) {
				t.Errorf("announced %+v, want once, saying %q", told, c.says)
			}
		})
	}
}
