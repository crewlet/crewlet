package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	went   bool // the write that begins the outage went out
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
		s.armed, s.went, s.silent = false, true, s.lasts > 0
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

// begun reports whether the write that begins the outage went out.
func (s *outageRuns) begun() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.went
}

// arm begins the outage with the next write of a run's row.
func (s *outageRuns) arm() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.armed = true
}

// opens is [FakeRunner.Prepare] beginning the outage with the write that opens the
// job, the next of its run's row: the first such job's alone.
func (s *outageRuns) opens(context.Context) error {
	if !s.begun() {
		s.arm()
	}
	return nil
}

// relaunches is a turn that takes what drove it and relaunches, its first
// relaunch its opening meeting the outage.
type relaunches struct {
	rig   **coordRig
	runs  **outageRuns
	times int
	// draining is the first relaunch's [LaunchRequest.Draining].
	draining func() error
}

func (r *relaunches) Resume(ctx context.Context, req ResumeRequest) error {
	if err := req.Begin(ctx, ResumeCarriesOn); err != nil {
		return err
	}
	r.times++
	rig, launch := *r.rig, relaunchReq()
	if r.times == 1 {
		rig.runner.Prepare, launch.Draining = (*r.runs).opens, r.draining
	}
	launched, err := rig.coordinator.Launch(ctx, rig.manager, launch)
	if err != nil {
		return err
	}
	_, err = rig.pending.MarkSuspended(ctx, req.Run.TurnID, Suspension{Launch: launched.LaunchID,
		State: []byte(`{"messages":[]}`)})
	return err
}

// AN ANSWER'S NEXT JOB RUNS however the store goes silent as the write that opens
// that job goes out, and however long, while its node holds the seat. Where the node
// drains meanwhile, the job still runs, or the run ends and the answer goes back to
// the seat, once: no row stays launching, and no answer stays with nothing resuming it.
//
// Mutations, each red: bound the asks by the clock, and a minute's silence loses the
// job; ask again only what may have opened the job, and a read refused after a write
// that landed leaves the row launching; end the run without the claim's job, and an
// answer the opening never took is resumed by nobody; end it without a note, and it
// ends in silence; keep the answer off the ending, and it is gone.
func TestAStoreSilentAsARelaunchOpensLosesNoAnswerUntold(t *testing.T) {
	t.Parallel()
	for _, lands := range []bool{true, false} {
		for _, mode := range []string{"fails at once", "hangs", "writes only"} {
			for _, lasts := range []time.Duration{0, 300 * time.Millisecond, 3 * time.Second, 10 * time.Second,
				20 * time.Second, time.Minute} {
				for _, drains := range []bool{false, true} {
					t.Run(fmt.Sprintf("landed %v, %s, %v, drains %v", lands, mode, lasts, drains), func(t *testing.T) {
						t.Parallel()
						synctest.Test(t, func(t *testing.T) { opensThrough(t, lands, mode, lasts, drains) })
					})
				}
			}
		}
	}
}

// opensThrough has t1's answer drive a relaunch whose opening meets the outage, its
// node draining [openAskBudget] into it or not.
//
//fixedwait:bubble
func opensThrough(t *testing.T, lands bool, mode string, lasts time.Duration, drains bool) {
	t.Helper()
	var rig *coordRig
	var runs *outageRuns
	turn := &relaunches{rig: &rig, runs: &runs}
	if drains {
		turn.draining = overFrom(time.Now().Add(openAskBudget), errors.New("the node drains"))
	}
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
	ranOrTold(t, rig, before, !drains || !lands || lasts <= 3*time.Second)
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
		runs := &outageRuns{fleetRuns: rig.pending.runs, lands: true, lasts: openAskBudget + time.Second}
		rig.pending.runs = runs
		req := relaunchReq()
		rig.runner.Prepare = runs.opens
		req.Draining = overFrom(time.Now().Add(openAskBudget), errors.New("the node drains"))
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
			rig.runner.ProcessErr = cause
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

// A REPLY THE HELD JOB'S AGENT TOOK IS NO ANSWER TO GIVE BACK OR ASK FOR AGAIN when
// the round's next job is lost: the job finished with it. One its agent never took is
// still the person's, whichever way that job is lost.
//
// Mutation: open the next job with whatever answer the claim holds, and the seat takes
// up, or the person gives, a reply that was used.
func TestALostRelaunchHandsBackNoReplyItsLastJobTook(t *testing.T) {
	t.Parallel()
	const goesBack, askedAgain = relaunchLostDetail + replyReturnedDetail, relaunchLostDetail + relaunchLostHeardDetail
	for name, c := range map[string]struct {
		taken, silent bool
		says          string
		back          int
	}{
		"taken, the store silent":        {taken: true, silent: true, says: relaunchLostDetail + relaunchLostRoundDetail},
		"taken, the harness fails":       {taken: true, says: relaunchLostDetail + relaunchLostRoundDetail},
		"never taken, the store silent":  {silent: true, says: goesBack, back: 1},
		"never taken, the harness fails": {says: askedAgain},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var rig *coordRig
				var runs *outageRuns
				var claim PendingRun
				rig = newCoordRigWith(t, func(o *CoordinatorOptions) {
					o.Resume = resumes(func(ctx context.Context, req ResumeRequest) error {
						carry, launch := ResumeCarriesOn, relaunchReq()
						if c.taken {
							carry, launch.Continue = ResumeCollects, nil
						}
						if err := req.Begin(ctx, carry); err != nil {
							return err
						}
						var err error
						if claim, _, err = rig.pending.Get(ctx, "t1"); err != nil {
							return err
						}
						if c.silent {
							rig.runner.Prepare = runs.opens
							launch.Draining = overFrom(time.Now().Add(openAskBudget), errors.New("the node drains"))
						}
						_, err = rig.coordinator.Launch(ctx, rig.manager, launch)
						return err
					})
				})
				heldReply(t, rig, c.taken)
				runs = &outageRuns{fleetRuns: rig.pending.runs, lands: true, lasts: openAskBudget + 5*time.Second}
				rig.pending.runs = runs
				if !c.silent {
					rig.runner.ProcessErr = errors.New("the harness does not start")
				}
				payload, ev := rig.completion("t1")
				_ = rig.coordinator.OnCompleted(t.Context(), payload, ev) // Its launch fails.
				for range 10 {
					time.Sleep(answerRetryCeiling)
					rig.now = rig.now.Add(time.Second)
					rig.fireRetries()
					synctest.Wait()
				}
				if claim.Answer == nil || claim.JobHold().AnswerTaken != c.taken {
					t.Fatalf("the claim holds the answer %v, taken by the held agent %v; want it held, taken %v",
						claim.Answer != nil, claim.JobHold().AnswerTaken, c.taken)
				}
				if told, back := rig.failures(), rig.handedBack(); len(told) != 1 || told[0].Detail != c.says || len(back) != c.back {
					t.Errorf("announced %+v, %v handed back; want once, saying %q, and %d back", told, back, c.says, c.back)
				}
			})
		})
	}
}

// heldReply has t1's job finish after a hold in which it asked and was answered, its
// agent having taken the reply or not.
func heldReply(t *testing.T, rig *coordRig, taken bool) {
	t.Helper()
	rig.launchWith("t1", func(*PendingRun) {})
	rig.coordinator.countRun("swe", StatusRunning)
	state := JobRunning
	rig.polls(&state)
	rig.reports("t1", atRest(0, subWork))
	rig.ask("t1", whichBranch())
	if err := rig.coordinator.PutHeld(t.Context(), "t1", rig.get("t1").LaunchID); err != nil {
		t.Fatal(err)
	}
	if d, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe", chatReply(answerOnTheDM, "use main",
		replyAt("use main", rig.get("t1").AskedAt.Add(time.Minute)))); err != nil || d != AnswerConsumed {
		t.Fatalf("the reply = %q, %v", d, err)
	}
	said := rig.stepped(atRest(1, subWork)).Said
	if !taken {
		said = 0
	}
	rig.runner.Tries = func() (HoldTries, error) { return HoldTries{Given: said}, nil }
	rig.runner.PollFunc = nil
	rig.runner.Finish(Result{Text: "surveyed", Success: true, HoldSaid: said})
}

// THE WAKES A REPLACED JOB NEVER READ ARE REPORTED ENDED ONCE, however long the store
// is silent as the next job is opened, and not at all where that write never landed:
// they are the claim's still.
//
// Mutations, each red: report them only where this launch decides the end; let the
// retry that decides it report nothing, or every retry report them; report them with
// the end unconfirmed; report them with the end of a job whose opening did.
func TestTheWakesALostRelaunchTookOffAreReportedOnce(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		lands, fails bool
		lasts        time.Duration
		want         []string
	}{
		"the job starts":              {want: []string{"w-1"}},
		"after an outage":             {lands: true, lasts: 4 * time.Second, want: []string{"w-1"}},
		"its node drained unanswered": {lands: true, lasts: time.Minute, want: []string{"w-1"}},
		"drained, never written":      {lasts: time.Minute},
		"opened, never started":       {fails: true, want: []string{"w-1"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var ended []string
				rig := newCoordRigWith(t, func(o *CoordinatorOptions) {
					o.WakesEnded = func(_ context.Context, _ PendingRun, wakes []RunNote) {
						for _, w := range wakes {
							ended = append(ended, w.ID)
						}
					}
				})
				unreadWake(t, rig, claimedRun(t, rig, true).LaunchID)
				runs := &outageRuns{fleetRuns: rig.pending.runs, lands: c.lands, lasts: c.lasts}
				rig.pending.runs = runs
				req := relaunchReq()
				if c.lasts > 0 {
					rig.runner.Prepare = runs.opens
					req.Draining = overFrom(time.Now().Add(openAskBudget), errors.New("the node drains"))
				}
				if c.fails {
					rig.runner.ProcessErr = errors.New("the harness does not start")
				}
				_, _ = rig.coordinator.Launch(t.Context(), rig.manager, req) // Which the case decides.
				rig.coordinator.frameEnds("t1")
				for range 20 {
					time.Sleep(answerRetryCeiling)
					rig.fireRetries()
					synctest.Wait()
				}
				if !slices.Equal(ended, c.want) {
					t.Errorf("reported ended: %v, want %v", ended, c.want)
				}
				if run, found, err := rig.pending.Get(t.Context(), "t1"); err != nil {
					t.Fatal(err)
				} else if kept := found && len(unreadWakes(run.Steer.Notes, PendingRun{})) == 1; kept != (c.want == nil) {
					t.Errorf("on the row still: %v, want so only where no job was opened", kept)
				}
			})
		})
	}
}

// A MEET'S MESSAGE THE BRIEF TELLS IS READ BY THE JOB THAT OPENS, AND WAITS WHERE NONE
// DOES: an outage the opening is asked through records it read once, by that job; one that
// ends the launch before the write leaves it unread, for the next launch's brief. It is
// never reported as a wake that job took off.
//
// Mutation: remove it with the rest as the job opens, or report it with them, and this
// goes red.
func TestAMeetsMessageTheBriefTellsIsReadByTheJobThatOpens(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		lands  bool
		lasts  time.Duration
		opened bool
	}{
		"the job starts":                     {opened: true},
		"after an outage that took it":       {lands: true, lasts: 4 * time.Second, opened: true},
		"after an outage that took it not":   {lasts: 4 * time.Second, opened: true},
		"its node drained, it never written": {lasts: time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var ended []string
				rig := newCoordRigWith(t, func(o *CoordinatorOptions) {
					o.WakesEnded = func(_ context.Context, _ PendingRun, wakes []RunNote) {
						ended = append(ended, idsOf(wakes)...)
					}
				})
				unreadWake(t, rig, claimedRun(t, rig, true).LaunchID)
				if _, _, err := rig.pending.mutateAny(t.Context(), "t1", func(run *PendingRun) bool {
					run.Steer.Notes[0].Wake = &WakeItem{Meet: true}
					return true
				}); err != nil {
					t.Fatal(err)
				}
				runs := &outageRuns{fleetRuns: rig.pending.runs, lands: c.lands, lasts: c.lasts}
				rig.pending.runs = runs
				req := relaunchReq()
				req.BriefWakes = []RunNote{{ID: "w-1", Read: &NoteRead{Phase: "execute", Iteration: 2, Round: 1,
					Boundary: string(types.SteerBoundaryBrief)}}}
				if c.lasts > 0 {
					rig.runner.Prepare = runs.opens
				}
				if !c.opened {
					req.Draining = overFrom(time.Now().Add(openAskBudget), errors.New("the node drains"))
				}
				_, err := rig.coordinator.Launch(t.Context(), rig.manager, req)
				if (err == nil) != c.opened {
					t.Fatalf("the launch answered %v, want it opened %v", err, c.opened)
				}
				time.Sleep(c.lasts)
				synctest.Wait()
				run, found, err := rig.pending.Get(t.Context(), "t1")
				if err != nil || !found || len(run.Steer.Notes) != 1 {
					t.Fatalf("the run's record: found %v, %v, %d notes", found, err, len(run.Steer.Notes))
				}
				read := run.Steer.Notes[0].Read
				if (read != nil) != c.opened || (read != nil && (read.Launch != run.LaunchID || read.Iteration != 2 || read.Order != 1)) {
					t.Errorf("the message is read %+v on job %s, want so %v, at its brief", read, run.LaunchID, c.opened)
				}
				if len(ended) != 0 {
					t.Errorf("reported as taken off unread: %v", ended)
				}
			})
		})
	}
}

// unreadWake files wake w-1 on t1 for the job launch, which never reads it.
func unreadWake(t *testing.T, rig *coordRig, launch string) {
	t.Helper()
	if _, _, err := rig.pending.mutateAny(t.Context(), "t1", func(run *PendingRun) bool {
		run.Steer.Notes = append(slices.Clone(run.Steer.Notes), RunNote{ID: "w-1", Sealed: []byte("sealed:w-1"),
			For: launch, Wake: &WakeItem{}})
		return true
	}); err != nil {
		t.Fatal(err)
	}
}
