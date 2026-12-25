package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// claimedRun puts run t1 in the claim a relaunch is made under, its turn's frame
// running here: a person's answer taken by its turn, or a finished round.
func claimedRun(t *testing.T, rig *coordRig, answered bool) PendingRun {
	t.Helper()
	if !answered {
		place(t, rig, StatusResumed)
	} else {
		place(t, rig, StatusAnswered)
		takeRecorded(t, rig)
	}
	rig.coordinator.frameBegins("t1")
	t.Cleanup(func() { rig.coordinator.frameEnds("t1") })
	return rig.get("t1")
}

// takeRecorded claims t1 for its recorded answer, which its turn takes.
func takeRecorded(t *testing.T, rig *coordRig) {
	t.Helper()
	launch := rig.get("t1").LaunchID
	if _, won, err := rig.pending.ClaimForResume(t.Context(), "t1",
		Tail{Launch: launch, From: []string{StatusAnswered}}, rigLease); err != nil || !won {
		t.Fatalf("ClaimForResume = %v, %v", won, err)
	}
	if took, err := rig.pending.TakeAnswer(t.Context(), "t1", launch, rigLease); err != nil || !took {
		t.Fatalf("TakeAnswer = %v, %v", took, err)
	}
}

// handBack hands claim back as the resume that fails with its relaunch does.
func handBack(t *testing.T, rig *coordRig, claim PendingRun, answered bool) {
	t.Helper()
	claim.ClaimedFrom = StatusRunning
	if answered {
		claim.ClaimedFrom = StatusAnswered
	}
	if err := rig.coordinator.unclaim(t.Context(), claim, "the relaunch got no job"); err != nil {
		t.Errorf("unclaim: %v", err)
	}
}

// relaunchReq is a relaunch of t1 that carries its round on, as an answer's does.
func relaunchReq() LaunchRequest {
	req := launchReq("t1")
	req.Continue = &Continuation{}
	return req
}

// A RELAUNCH'S ROW IS THE CLAIM IT WAS MADE UNDER until its box is readied, naming
// the job before and its box, with the new job reserved beside them; the write that
// opens the job names its box, dated before it was made.
//
// Mutations, each red: open the job as the launch begins, and the claim is gone
// while its box is made; open it with no box, and the row names the job before's;
// date a fresh box by the write that names it, and a checkout reads older than its box;
// date the job before's again, and it never reaches [KeptBoxMaxAge].
func TestARelaunchsRowStaysItsClaimUntilItsBoxIsMade(t *testing.T) {
	t.Parallel()
	for name, fresh := range map[string]bool{"in the job before's box": false, "in a fresh box": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			claim := claimedRun(t, rig, true)
			req := relaunchReq()
			dated := claim.BoxSince.Shown()
			rig.now = rig.now.Add(time.Hour)
			if fresh {
				req.Spec.Placement = Direct
				dated = rig.now
			}
			recorded, waiting := "", PendingRun{}
			req.Recorded = func(launch string) { recorded = launch }
			req.Decided = func(LaunchDecision) {
				waiting = rig.get("t1")
				if recorded != "" {
					t.Error("the record is said to hold the turn's notes before the job was opened on it")
				}
				rig.waiter.sweep(t.Context(), rig.manager, nil, "")
				rig.now = rig.now.Add(time.Minute)
			}
			result, err := rig.coordinator.Launch(t.Context(), rig.manager, req)
			if err != nil {
				t.Fatalf("Launch: %v", err)
			}
			if fresh == (result.SandboxID == claim.SandboxID) {
				t.Fatalf("the job runs in %q after one in %q, want a fresh box %v", result.SandboxID, claim.SandboxID, fresh)
			}
			if waiting.Status != StatusResumed || waiting.LaunchID != claim.LaunchID || waiting.SandboxID != claim.SandboxID ||
				waiting.Answer == nil || waiting.Relaunch == nil || waiting.Relaunch.Launch != result.LaunchID {
				t.Errorf("while its box is readied the row is %q of job %q in %q, relaunching %+v; want the claim of "+
					"%q in %q, its answer kept and job %q reserved", waiting.Status, waiting.LaunchID, waiting.SandboxID,
					waiting.Relaunch, claim.LaunchID, claim.SandboxID, result.LaunchID)
			}
			if stage := StageOf(waiting); stage != StageLaunching {
				t.Errorf("the run's stage reads %q while its next job is readied, want %q", stage, StageLaunching)
			}
			if slices.Contains(rig.provider.KilledIDs(), result.SandboxID) {
				t.Error("the host's sweep reclaimed the box a reserved job was to run in")
			}
			opened := rig.get("t1")
			if opened.LaunchID != result.LaunchID || opened.SandboxID != result.SandboxID || opened.Relaunch != nil ||
				opened.Answer != nil || recorded != result.LaunchID {
				t.Errorf("the started job's row = job %q box %q relaunching %+v answer %v, recorded %q; want job "+
					"%q in %q, the answer told", opened.LaunchID, opened.SandboxID, opened.Relaunch,
					opened.Answer != nil, recorded, result.LaunchID, result.SandboxID)
			}
			if !opened.BoxSince.Shown().Equal(dated) {
				t.Errorf("the box is dated %v, want %v, before it was made", opened.BoxSince, dated)
			}
		})
	}
}

// A RELAUNCH THAT GETS NO BOX GIVES THE CLAIM BACK WHOLE, wherever it stops
// before its job is opened, continuing in the job before's box or in a fresh one:
// the row is the claim it was, its answer one nobody heard, no box of its own is
// left, that job's box is killed only where a fresh one replaces it, and the
// claim's release hands the run back.
//
// Mutations, each red: end the run as a first launch's failure does, and the
// answer goes with it; take the job off and leave the answer taken, and the seat's
// next holder reads it as spent; leave a box that is gone on the row.
func TestARelaunchThatStopsBeforeItsJobGivesTheClaimBack(t *testing.T) {
	t.Parallel()
	cause := errors.New("no")
	for name, stop := range map[string]func(*coordRig, *LaunchRequest){
		"its fence": func(_ *coordRig, req *LaunchRequest) { req.Fence = func() error { return cause } },
		"its bridge": func(_ *coordRig, req *LaunchRequest) {
			req.Opened = func(OpenedJob) (Opening, error) { return Opening{}, cause }
		},
		"what it is given": func(_ *coordRig, req *LaunchRequest) {
			req.Given = func(context.Context) (Given, error) { return Given{}, cause }
		},
		"its box": func(rig *coordRig, _ *LaunchRequest) { rig.provider.CreateErr = cause },
		"its opening write": func(rig *coordRig, _ *LaunchRequest) {
			rig.coordinator.pending = &openingStore{PendingStore: rig.coordinator.pending,
				open: func(func() (PendingRun, error)) (PendingRun, error) { return PendingRun{}, cause }}
		},
	} {
		for _, tc := range []struct{ answered, fresh bool }{{true, true}, {false, true}, {true, false}, {false, false}} {
			if name == "its box" && !tc.fresh {
				continue
			}
			t.Run(fmt.Sprintf("%s, answered %v, a fresh box %v", name, tc.answered, tc.fresh), func(t *testing.T) {
				t.Parallel()
				rig, answered := newCoordRig(t), tc.answered
				claim := claimedRun(t, rig, answered)
				req := relaunchReq()
				if tc.fresh {
					req.Spec.Placement = Direct
				}
				stop(rig, &req)
				if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); !errors.Is(err, cause) {
					t.Fatalf("Launch = %v, want %v", err, cause)
				}
				now := rig.get("t1")
				if now.Status != StatusResumed || now.LaunchID != claim.LaunchID || now.Ending != nil ||
					now.Relaunch != nil || len(now.ExecuteState) == 0 || (now.Answer != nil) != answered ||
					answered && now.Answer.Taken() {
					t.Fatalf("the row = %q of job %q, ending %+v, relaunching %+v, state %d bytes, answer %+v; want "+
						"the claim as it was, its answer unheard", now.Status, now.LaunchID, now.Ending, now.Relaunch,
						len(now.ExecuteState), now.Answer)
				}
				if gone := slices.Contains(rig.provider.KilledIDs(), claim.SandboxID); now.HasBox() == gone {
					t.Errorf("the row names box %q, that box reclaimed %v; want it named only while it stands",
						now.SandboxID, gone)
				}
				if boxes, err := rig.provider.RunBoxes(t.Context()); err != nil ||
					slices.ContainsFunc(boxes, func(b HostBox) bool { return b.SandboxID != claim.SandboxID }) {
					t.Errorf("the host still holds %+v, %v: the launch left its own box", boxes, err)
				}
				if killed := rig.provider.KilledIDs(); !tc.fresh &&
					slices.Contains(killed, claim.SandboxID) != (name == "its opening write") {
					t.Errorf("killed %v; want the job before's box killed only once it was prepared for the next", killed)
				}
				if started := rig.runner.Started(); len(started) != 0 {
					t.Errorf("%d jobs were started by a launch that gave its claim back", len(started))
				}
				handBack(t, rig, claim, answered)
				to := StatusRunning
				if answered {
					to = StatusAnswered
				}
				now = rig.get("t1")
				if gone := slices.Contains(rig.provider.KilledIDs(), claim.SandboxID); now.Status != to ||
					now.Relaunch != nil || now.HasBox() == gone {
					t.Errorf("handed back, the run is %q relaunching %+v in box %q, that box reclaimed %v; want it "+
						"%q, relaunching nothing, its box named only while it stands", now.Status, now.Relaunch,
						now.SandboxID, gone, to)
				}
				if answered && now.Answer.Taken() {
					t.Error("the answer given back still reads taken, so no resume tells it")
				}
			})
		}
	}
}

// A BOX NO SIGN-IN CAN BE SETTLED IN IS RECLAIMED WITH THE LAUNCH THAT FOUND IT, the
// job before's too, and the claim goes back whole: the turn's next launch starts in a
// fresh box, with the answer still to tell.
//
// Mutations, each red: leave the box for the next launch, which fails in it again; end
// the run, and the answer goes with it; leave the claim naming the box.
func TestARelaunchReclaimsABoxWhoseSignInCannotBeSettled(t *testing.T) {
	t.Parallel()
	hermes, ok := harnessprofile.Builtin("hermes")
	if !ok {
		t.Fatal("no built-in hermes profile")
	}
	for name, answered := range map[string]bool{"a person's answer": true, "a finished round": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, cause := newCoordRig(t), errors.New("no")
			claim := claimedRun(t, rig, answered)
			rig.provider.Box(claim.SandboxID).ReadErr = func(p string) error {
				if strings.HasSuffix(p, envRel) {
					return cause
				}
				return nil
			}
			req := relaunchReq()
			req.Spec.LoginPaths = map[string]harnessprofile.FileRule{envRel: hermes.FileRule(".env")}
			req.Given = func(context.Context) (Given, error) { return Given{EntryVars: []string{"OPENAI_API_KEY"}}, nil }
			if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); !errors.Is(err, cause) {
				t.Fatalf("Launch = %v, want %v", err, cause)
			}
			now := rig.get("t1")
			if now.Status != StatusResumed || now.LaunchID != claim.LaunchID || now.Ending != nil || now.Relaunch != nil ||
				(now.Answer != nil) != answered {
				t.Fatalf("the row = %q of job %q, ending %+v, relaunching %+v, answer %v; want the claim as it was",
					now.Status, now.LaunchID, now.Ending, now.Relaunch, now.Answer != nil)
			}
			if !slices.Contains(rig.provider.KilledIDs(), claim.SandboxID) || now.HasBox() {
				t.Errorf("the boxes killed are %v and the claim names %q, want %q killed and none named",
					rig.provider.KilledIDs(), now.SandboxID, claim.SandboxID)
			}
			next, err := rig.coordinator.Launch(t.Context(), rig.manager, req)
			if err != nil || next.SandboxID == claim.SandboxID {
				t.Errorf("the next launch = a job in %q, %v; want one in a fresh box", next.SandboxID, err)
			}
		})
	}
}

// A BOX NOBODY ANSWERED FOR IS LEFT TO THE NEXT LAUNCH, with the turn's work in it: a
// cell that did not answer as the sign-in was settled, or a launch cancelled then, says
// nothing of the box.
//
// Mutations, each red: reclaim it whatever the error; ask the error alone, and a launch
// cancelled costs the box.
func TestARelaunchNobodyAnsweredLeavesItsBoxToTheNext(t *testing.T) {
	t.Parallel()
	hermes, _ := harnessprofile.Builtin("hermes")
	for name, tc := range map[string]struct{ read, cancelled bool }{
		"the read":                 {read: true},
		"the write":                {},
		"a launch cancelled there": {read: true, cancelled: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			claim := claimedRun(t, rig, false)
			box := rig.provider.Box(claim.SandboxID)
			if err := box.WriteFile(t.Context(), envRel, []byte("OPENAI_BASE_URL=https://step.example.com/v1\n")); err != nil {
				t.Fatal(err)
			}
			first, cancel := context.WithCancel(t.Context())
			defer cancel()
			fault := func(p string) error {
				switch {
				case !strings.HasSuffix(p, envRel):
					return nil
				case tc.cancelled:
					cancel()
					return first.Err()
				}
				return Because(WhyProviderUnavailable, errors.New("the API server did not answer"))
			}
			if box.WriteErr = fault; tc.read {
				box.WriteErr, box.ReadErr = nil, fault
			}
			req := relaunchReq()
			req.Spec.LoginPaths = map[string]harnessprofile.FileRule{envRel: hermes.FileRule(".env")}
			req.Given = gives(Given{EntryVars: []string{"OPENAI_API_KEY"}})
			if _, err := rig.coordinator.Launch(first, rig.manager, req); err == nil || !unasked(first, err) ||
				len(rig.runner.Started()) != 0 {
				t.Fatalf("Launch = %v, and %d jobs started; want it ended unanswered", err, len(rig.runner.Started()))
			}
			box.WriteErr, box.ReadErr = nil, nil
			if now := rig.get("t1"); now.SandboxID != claim.SandboxID || len(rig.provider.KilledIDs()) > 0 {
				t.Errorf("the claim names %q and the boxes killed are %v, want %q left", now.SandboxID,
					rig.provider.KilledIDs(), claim.SandboxID)
			}
			next, err := rig.coordinator.Launch(t.Context(), rig.manager, req)
			if err != nil || !next.Reused || next.SandboxID != claim.SandboxID {
				t.Errorf("the next launch = %+v, %v; want it in %q", next, err, claim.SandboxID)
			}
			if got, _ := box.ReadFile(t.Context(), envRel); !strings.HasPrefix(string(got), "# Commented out") {
				t.Errorf("the next job starts with the address there: %q", got)
			}
		})
	}
}

// A KEPT BOX A RELAUNCH TOOK AND GAVE BACK STANDS UNTIL THE NEXT TAKES IT: the
// claim names no box, so neither the launch that stopped nor the watch deletes
// the one its conversation's last turn left, with the work in it.
//
// Mutations, each red: kill the box with the launch; read a claim that names no box
// as done with it; let it wait uncleared.
func TestAKeptBoxARelaunchGaveBackIsTheNextOnes(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, meter, m, _ := sealingNode(t, 32<<30)
		c, cause := rig.coordinator, errors.New("no")
		kept := askedBox(t, rig, m, logbook, "t2", "b1")
		logbook.mu.Lock()
		base := logbook.rows["t2"].TurnRow
		logbook.mu.Unlock()
		// IN A BOX OF ITS OWN first, though it froze the base whose box is kept.
		if _, err := c.Launch(t.Context(), m, continuingBase("t3", frozenReadOf(logbook, base))); err != nil {
			t.Fatal(err)
		}
		rig.suspend("t3")
		first := rig.get("t3")
		if _, won, err := rig.pending.ClaimForResume(t.Context(), "t3",
			CompletionTail(first.LaunchID), rigLease); err != nil || !won {
			t.Fatalf("ClaimForResume = %v, %v", won, err)
		}
		c.frameBegins("t3")
		t.Cleanup(func() { c.frameEnds("t3") })
		// ITS OWN BOX RECLAIMED by a relaunch that got no further.
		if back, err := rig.pending.ReleaseClaim(t.Context(), "t3", Release{Launch: first.LaunchID,
			To: StatusRunning, BoxGone: true, Fence: rigLease}); err != nil || !back {
			t.Fatalf("ReleaseClaim = %v, %v", back, err)
		}
		if _, won, err := rig.pending.ClaimForResume(t.Context(), "t3",
			CompletionTail(first.LaunchID), rigLease); err != nil || !won {
			t.Fatalf("ClaimForResume = %v, %v", won, err)
		}

		req := continuingBase("t3", frozenReadOf(logbook, base))
		req.Session = runnerWrote(t, rig, req.Base, "t3", nil)
		req.RunEnv = func(string, EngineHost, map[string]string) (LaunchEnv, error) {
			return LaunchEnv{GitAccess: "access"}, nil
		}
		provider.Box(kept.Box).WriteErr = func(p string) error {
			if strings.HasSuffix(p, GitAccessFile) {
				return cause
			}
			return nil
		}
		if _, err := c.Launch(t.Context(), m, req); !errors.Is(err, cause) {
			t.Fatalf("Launch = %v, want %v", err, cause)
		}
		synctest.Wait() // THE GIVE-BACK, in the background
		provider.Box(kept.Box).WriteErr = nil
		if r, _ := store.record(kept.Box); !r.waiting() || r.Handed != "" || r.Cut != 1 || rig.get("t3").HasBox() {
			t.Fatalf("the premise: a relaunch took the kept box and gave it back; it is taken by %q, the claim names %q, "+
				"counted %v", r.TakenBy, rig.get("t3").SandboxID, meter.next)
		}
		c.WatchKept(t.Context())
		if slices.Contains(provider.KilledIDs(), kept.Box) {
			t.Fatal("the kept box was deleted, though the turn's next launch may take it")
		}
		launchBase(t, rig, m, logbook, "t3", base, nil)
		if now := rig.get("t3"); now.SandboxID != kept.Box {
			t.Errorf("the next launch runs in %q, want the kept box %q", now.SandboxID, kept.Box)
		}
	})
}

// A WITHDRAWAL THE STORE DID NOT TAKE IS THE RELEASE'S TO MAKE GOOD: until then the
// row names the job, so its answer reads unheard, and the claim is handed back
// naming neither that job nor the box reclaimed for it.
//
// Mutation: say nothing of the box as the withdrawal fails, and the run waits on
// a box that is gone.
func TestAClaimWhoseWithdrawalFailedIsReleasedWithoutItsBox(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	claim := claimedRun(t, rig, true)
	rig.coordinator.pending = &refusingStore{inner: rig.coordinator.pending, refuse: []string{"WithdrawLaunch"}}
	req := relaunchReq()
	req.Spec.Placement = Direct
	rig.provider.CreateErr = errors.New("no room")
	if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); !errors.Is(err, rig.provider.CreateErr) {
		t.Fatalf("Launch = %v, want %v", err, rig.provider.CreateErr)
	}
	if now := rig.get("t1"); now.SandboxID != claim.SandboxID || !now.answerUnheard() {
		t.Fatalf("the row names box %q, relaunching %+v; want the withdrawal refused", now.SandboxID, now.Relaunch)
	}
	handBack(t, rig, claim, true)
	if now := rig.get("t1"); now.Status != StatusAnswered || now.HasBox() || now.Relaunch != nil || now.Answer.Taken() {
		t.Errorf("handed back, the run is %q in box %q, relaunching %+v, its answer taken %v; want it answered, in none",
			now.Status, now.SandboxID, now.Relaunch, now.Answer.Taken())
	}
}

// A STOP THAT TAKES THE JOB OFF FIRST KNOWS NOTHING OF THE BOX the launch reclaimed
// for it, so the claim's release takes that off.
//
// Mutation: say so only where the withdrawal failed, and the run goes on naming a
// box that is gone.
func TestAClaimAStopWithdrewIsReleasedWithoutItsBox(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	claim := claimedRun(t, rig, true)
	rig.coordinator.pending = &openingStore{PendingStore: rig.coordinator.pending,
		open: func(write func() (PendingRun, error)) (PendingRun, error) {
			if err := rig.coordinator.StopSeat(t.Context(), "swe", RunStop{By: "Ada"}); err != nil {
				t.Errorf("StopSeat: %v", err)
			}
			return write()
		}}
	req := relaunchReq()
	req.Spec.Placement = Direct
	if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); !errors.Is(err, ErrLaunchWithdrawn) {
		t.Fatalf("Launch = %v, want ErrLaunchWithdrawn", err)
	}
	if !slices.Contains(rig.provider.KilledIDs(), claim.SandboxID) {
		t.Fatalf("the premise: the job before's box is reclaimed for a fresh one; killed %v", rig.provider.KilledIDs())
	}
	handBack(t, rig, claim, true)
	if now := rig.get("t1"); now.HasBox() || now.Relaunch != nil {
		t.Errorf("handed back, the run is in box %q, relaunching %+v; want neither", now.SandboxID, now.Relaunch)
	}
}

// A KEPT OUTCOME IS STORED AS ITS RECORD IS: redacted and within the run's bounds,
// with neither the transcript nor the session.
//
// Mutation: keep the result as the box wrote it, and the secret is stored.
func TestAKeptOutcomeIsRedactedAndBounded(t *testing.T) {
	t.Parallel()
	const secret = "ghp_" + "0123456789abcdefghijABCDEFGHIJ012345"
	long := strings.Repeat("a line of the report\n", 2*MaxRunTextBytes/20)
	kept := outcomeOf("job", Result{Text: secret + "\n" + long, Error: "refused " + secret, Success: true,
		Event: `{"error":"` + secret + `"}`, Limits: `{"key":"` + secret + `"}`, Transcript: secret,
		Captured: &SessionArchive{}}, true)
	raw, err := json.Marshal(kept)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Error("the kept outcome holds a secret the job reported")
	}
	got := kept.Result
	// The note of what was left out stands outside the bound ([wholeLines]).
	if len(got.Text) > MaxRunTextBytes+1024 || got.Transcript != "" || got.Captured != nil || !got.Success || !kept.Ended ||
		!json.Valid([]byte(got.Event)) || !json.Valid([]byte(got.Limits)) {
		t.Errorf("the kept outcome = %d bytes of text, transcript %q, session %v, event %q", len(got.Text),
			got.Transcript, got.Captured, got.Event)
	}
}

// openingStore is a store whose write that opens a job answers as open says.
type openingStore struct {
	PendingStore
	open func(write func() (PendingRun, error)) (PendingRun, error)
}

func (s *openingStore) BeginLaunch(ctx context.Context, run PendingRun, fence Fence) (PendingRun, error) {
	return s.open(func() (PendingRun, error) { return s.PendingStore.BeginLaunch(ctx, run, fence) })
}

// THE WRITE THAT OPENS A JOB, LANDED WITH ITS ANSWER LOST, is asked again and
// goes on from what landed: one job, opened once.
//
// Mutation: give up at the first lost answer, and the job is ended with the
// claim it opened on; reset the row again, and its launches number three.
func TestAnUnansweredOpeningIsAskedAgain(t *testing.T) {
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
		claim := claimedRun(t, rig, true)
		unreadWake(t, rig, claim.LaunchID)
		asked := 0
		rig.coordinator.pending = &openingStore{PendingStore: rig.coordinator.pending,
			open: func(write func() (PendingRun, error)) (PendingRun, error) {
				opened, err := write()
				if asked++; asked == 1 && err == nil {
					return PendingRun{}, unopened(opened.LaunchID, errors.New("the answer was lost"))
				}
				return opened, err
			}}
		result, err := rig.coordinator.Launch(t.Context(), rig.manager, relaunchReq())
		if err != nil {
			t.Fatalf("Launch: %v", err)
		}
		now := rig.get("t1")
		if asked != 2 || now.LaunchID != result.LaunchID || now.LaunchSeq != claim.LaunchSeq+1 ||
			now.SandboxID != result.SandboxID {
			t.Errorf("asked %d times, the row is launch %d, %q in %q; want asked twice, launch %d, %q in %q", asked,
				now.LaunchSeq, now.LaunchID, now.SandboxID, claim.LaunchSeq+1, result.LaunchID, result.SandboxID)
		}
		if !slices.Equal(ended, []string{"w-1"}) {
			t.Errorf("the wakes the replaced job never read are ended as %v, want w-1 once", ended)
		}
	})
}

// A BOX WHOSE SIGN-IN A LAUNCH CHANGED IS NOT KEPT FOR THE TURN'S NEXT ONE, wherever
// that launch stops, and NEITHER IS IT TAKEN FOR GONE where its kill is refused: the
// row goes on naming it, and the next launch reclaims it and starts in a fresh one.
// One that ended with files left ([ErrBoxFilesLeft]) is gone.
//
// Mutations, each red: keep the box; take a refused kill for one that worked, or one
// that left files for one refused; forget the box, and the next launch continues in it.
func TestABoxWhoseSignInChangedIsNotKeptForTheNextLaunch(t *testing.T) {
	t.Parallel()
	for name, refused := range map[string]bool{"its kill works": false, "its kill leaves files": false,
		"its kill is refused": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, cause := newCoordRig(t), errors.New("no")
			claim := claimedRun(t, rig, true)
			rig.provider.Box(claim.SandboxID).ScriptLogin(FakeLogin{Values: []string{"the login before"}})
			switch name {
			case "its kill is refused":
				rig.provider.KillFunc = func(context.Context, string) error { return cause }
			case "its kill leaves files":
				rig.provider.KillErr = errFilesLeft
			}
			inner := rig.coordinator.pending
			rig.coordinator.pending = &refusingStore{inner: inner, refuse: []string{"MarkRelaunchBox"}}
			if _, err := rig.coordinator.Launch(t.Context(), rig.manager, relaunchReq()); !errors.Is(err, errRefusedCall) {
				t.Fatalf("Launch = %v, want %v", err, errRefusedCall)
			}
			rig.coordinator.pending = inner
			if now := rig.get("t1"); now.Relaunch != nil || now.Answer == nil || now.HasBox() != refused {
				t.Fatalf("the claim relaunches %+v, its answer %+v, in box %q; want it whole, its box named %v",
					now.Relaunch, now.Answer, now.SandboxID, refused)
			}
			rig.provider.KillFunc = nil
			if refused {
				rig.provider.Box(claim.SandboxID).ScriptLogin(FakeLogin{})
			}
			next, err := rig.coordinator.Launch(t.Context(), rig.manager, relaunchReq())
			if err != nil || next.SandboxID == claim.SandboxID || !slices.Contains(rig.provider.KilledIDs(), claim.SandboxID) {
				t.Errorf("the next launch = a job in %q, %v, killed %v; want one in a fresh box, %q reclaimed",
					next.SandboxID, err, rig.provider.KilledIDs(), claim.SandboxID)
			}
		})
	}
}

// A PERSON'S STOP ENDS A RELAUNCH'S WAIT FOR ROOM at once, though the seat is
// resumed before the launch looks: the job is never opened, the frame is told
// who stopped it, and the claim is left to that frame, whichever comes first, the
// stop's write or the frame's release of the claim. Released first, no word is
// kept: the turn's next launch would be told it.
//
// Mutations, each red: leave a claimed run to its turn's fence alone, and the
// launch waits on; keep the word for a frame that is gone, and it is.
func TestAStopEndsARelaunchsWaitForRoom(t *testing.T) {
	t.Parallel()
	for name, stopFirst := range map[string]bool{"the stop's write first": true, "the release first": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stoppedInTheWait(t, stopFirst)
		})
	}
}

// withdrawnAfter runs before ahead of a person's stop taking the job off the claim.
type withdrawnAfter struct {
	PendingStore
	before func()
}

func (s *withdrawnAfter) WithdrawLaunch(ctx context.Context, turn string, w Withdrawal) (bool, error) {
	if !w.Unheard {
		s.before()
	}
	return s.PendingStore.WithdrawLaunch(ctx, turn, w)
}

// stoppedInTheWait stops a relaunch waiting for room, inside a bubble.
func stoppedInTheWait(t *testing.T, stopFirst bool) {
	synctest.Test(t, func(t *testing.T) {
		budget := NewBoxBudget(memoryRoom(4), nil)
		rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.BoxBudget = budget })
		claim := claimedRun(t, rig, true)
		held, err := budget.Admit(t.Context(), memoryRoom(4), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		held.Bind("box-other", "job-other")
		budget.Recount(budget.Mark(), map[string]BoxHold{"box-other": {Launch: "job-other", Room: memoryRoom(4)}})
		req := relaunchReq()
		req.BoxRoom = memoryRoom(4)
		done, released := make(chan error, 1), make(chan struct{})
		if !stopFirst {
			rig.coordinator.pending = &withdrawnAfter{PendingStore: rig.coordinator.pending,
				before: func() { <-released }}
		}
		go func() {
			_, err := rig.coordinator.Launch(t.Context(), rig.manager, req)
			if !stopFirst {
				if stop, told := rig.coordinator.LaunchStopped("t1"); !told || stop.By != "Ada" {
					t.Errorf("the launching frame is told of %+v, %v; want Ada's stop", stop, told)
				}
				handBack(t, rig, claim, true)
				close(released)
			}
			done <- err
		}()
		synctest.Wait()
		if now := rig.get("t1"); now.RoomWaitSince.IsZero() || now.Relaunch == nil {
			t.Fatalf("the premise: a relaunch waiting for room; the row waits since %v, relaunching %+v",
				now.RoomWaitSince, now.Relaunch)
		}
		by := RunStop{By: "Ada"}
		if err := rig.coordinator.StopSeat(t.Context(), "swe", by); err != nil {
			t.Fatalf("StopSeat: %v", err)
		}
		time.Sleep(waitAsksEvery) // The wait asks after its stop once a second.
		synctest.Wait()
		select {
		case err := <-done:
			if !errors.Is(err, ErrRunEnding) {
				t.Errorf("the stopped launch = %v, want ErrRunEnding", err)
			}
		default:
			t.Fatal("the launch still waits for room after its seat's work was stopped")
		}
		if stop, told := rig.coordinator.LaunchStopped("t1"); told != stopFirst || told && stop.By != by.By {
			t.Errorf("a stop is kept: %+v, %v; want Ada's for the launching frame, none once it is gone", stop, told)
		}
		if now := rig.get("t1"); now.LaunchID != claim.LaunchID || now.Relaunch != nil ||
			!now.RoomWaitSince.IsZero() || now.Ending != nil {
			t.Errorf("the stopped claim = job %q relaunching %+v waiting since %v ending %+v; want it left to its turn",
				now.LaunchID, now.Relaunch, now.RoomWaitSince, now.Ending)
		}
	})
}

// unwinding is a store under a stop that read a relaunch its launch then gives up.
type unwinding struct {
	PendingStore
	once     sync.Once
	listed   func()
	out, let chan struct{}
}

func (s *unwinding) ListActiveForSeat(ctx context.Context, handle string) ([]PendingRun, error) {
	runs, err := s.PendingStore.ListActiveForSeat(ctx, handle)
	s.once.Do(s.listed)
	return runs, err
}

func (s *unwinding) ReleaseClaim(ctx context.Context, turnID string, release Release) (bool, error) {
	close(s.out)
	<-s.let
	return s.PendingStore.ReleaseClaim(ctx, turnID, release)
}

// A STOP THAT COMES ONCE THE LAUNCHING FRAME HAS ASKED IS KEPT FOR NOBODY, or the
// turn's next launch, failing for a reason of its own, would be told as stopped:
// with the claim's release still to begin, on its way, or landed.
//
// Mutations, each red: keep the word past the hand-back's start; ask nothing of the
// release that is out; take any claim for one whose frame lives.
func TestAStopOfARelaunchGivenUpIsKeptForNobody(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"to begin", "on its way", "landed"} {
		t.Run("the release "+when, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			claim := claimedRun(t, rig, true)
			held, reserved, err := rig.pending.ReserveLaunch(t.Context(), claim, rigLease)
			if err != nil || !reserved {
				t.Fatalf("ReserveLaunch = %v, %v", reserved, err)
			}
			store := &unwinding{PendingStore: rig.coordinator.pending, out: make(chan struct{}), let: make(chan struct{})}
			if when != "on its way" {
				close(store.let)
			}
			done := make(chan struct{})
			unwinds := func() {
				defer close(done)
				handBack(t, rig, claim, true)
			}
			store.listed = func() {
				if off, err := store.WithdrawLaunch(t.Context(), "t1", Withdrawal{Launch: held.LaunchID,
					Fence: rigLease, Unheard: true}); err != nil || !off {
					t.Errorf("WithdrawLaunch = %v, %v", off, err)
				}
				switch when {
				case "on its way":
					go unwinds()
					<-store.out
				case "landed":
					unwinds()
				}
			}
			rig.coordinator.pending = store
			if err := rig.coordinator.StopSeat(t.Context(), "swe", RunStop{By: "Ada"}); err != nil {
				t.Fatalf("StopSeat: %v", err)
			}
			switch when {
			case "to begin":
				unwinds()
			case "on its way":
				close(store.let)
			}
			<-done
			if stop, told := rig.coordinator.LaunchStopped("t1"); told {
				t.Errorf("a stop is kept for the turn's next launch: %+v", stop)
			}
		})
	}
}

// A NODE THAT DIES WITH A RELAUNCH RESERVED LEAVES ITS ANSWER UNHEARD, so the
// seat's next holder gives it back to the run, each such death counted once;
// past [MaxAnswerRevivals] of them the run is ended and the answer goes back to
// the seat.
//
// Mutation: read the taken answer as spent, and it is reaped with its run at
// the first; count none, and the run is given back for ever.
func TestAReservedRelaunchsAnswerSurvivesItsNode(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	claimedRun(t, rig, true)
	rig.coordinator.frameEnds("t1")
	fence := rigLease
	for died := 1; ; died++ {
		row := rig.get("t1")
		row.Continues, row.Relaunch = true, nil
		if _, reserved, err := rig.pending.ReserveLaunch(t.Context(), row, fence); err != nil || !reserved {
			t.Fatalf("death %d: ReserveLaunch = %v, %v", died, reserved, err)
		}
		fence = Fence{Owner: fmt.Sprintf("node-b:%d", died), Epoch: fence.Epoch + 1}
		revived, did := rig.coordinator.reapTail(t.Context(), rig.get("t1"), fence.Owner, fence.Epoch)
		if died > MaxAnswerRevivals {
			if did != reapEnded || len(rig.handedBack()) == 0 {
				t.Fatalf("death %d: the reap = %v, handed back %v; want the run ended, its answer the seat's", died,
					did, rig.handedBack())
			}
			return
		}
		if did != reapRevived || revived == nil || revived.Status != StatusAnswered || revived.Relaunch != nil ||
			revived.Answer.Taken() || revived.Answer.LostClaims != died {
			t.Fatalf("death %d: the next holder's reap = %v, %+v; want the answer given back, %d claims of it lost",
				died, did, revived, died)
		}
		if _, won, err := rig.pending.ClaimForResume(t.Context(), "t1",
			Tail{Launch: revived.LaunchID, From: []string{StatusAnswered}}, fence); err != nil || !won {
			t.Fatalf("death %d: ClaimForResume = %v, %v", died, won, err)
		}
		if took, err := rig.pending.TakeAnswer(t.Context(), "t1", revived.LaunchID, fence); err != nil || !took {
			t.Fatalf("death %d: TakeAnswer = %v, %v", died, took, err)
		}
	}
}

// AN OLDER HOLDER IN BETWEEN GIVES THE CLAIM BACK WITH THE RESERVED JOB STILL
// NAMED, which its build does not read: the next claim, for a person's answer or
// for the end of a wait the engine answers, is one with no job reserved, so what
// its turn used up is spent and not told twice.
//
// Mutation: leave the mark to either claim, and what was used reads as unheard.
func TestAnOlderHoldersReleaseLeavesNoJobReserved(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		claimed func(*testing.T, *coordRig) PendingRun
		release func(*PendingRun)
		again   func(*coordRig, string) (bool, error)
	}{
		"a person's answer": {
			claimed: func(t *testing.T, rig *coordRig) PendingRun { return claimedRun(t, rig, true) },
			release: func(run *PendingRun) {
				answer := *run.Answer
				answer.TakenAt = time.Time{}
				run.Status, run.Answer = StatusAnswered, &answer
			},
			again: func(rig *coordRig, launch string) (bool, error) {
				if _, won, err := rig.pending.ClaimForResume(rig.t.Context(), "t1",
					Tail{Launch: launch, From: []string{StatusAnswered}}, rigLease); err != nil || !won {
					return won, err
				}
				return rig.pending.TakeAnswer(rig.t.Context(), "t1", launch, rigLease)
			},
		},
		"a wait the engine answers": {
			claimed: func(t *testing.T, rig *coordRig) PendingRun {
				parkOnItsCalls(t, rig)
				claimWaitOver(t, rig)
				return rig.get("t1")
			},
			release: func(run *PendingRun) {
				over := *run.WaitOver
				over.TakenAt = time.Time{}
				run.Status, run.WaitOver = over.From, &over
			},
			again: func(rig *coordRig, launch string) (bool, error) {
				if _, won, err := rig.pending.ClaimWaitOver(rig.t.Context(), "t1", launch, rigLease); err != nil || !won {
					return won, err
				}
				return rig.pending.TakeWaitOver(rig.t.Context(), "t1", launch, rigLease)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			claim := tc.claimed(t, rig)
			row := claim
			row.Continues = true
			if _, reserved, err := rig.pending.ReserveLaunch(t.Context(), row, rigLease); err != nil || !reserved {
				t.Fatalf("ReserveLaunch = %v, %v", reserved, err)
			}
			if _, released, err := rig.pending.mutate(t.Context(), "t1", func(run *PendingRun) bool {
				tc.release(run)
				return true
			}); err != nil || !released {
				t.Fatalf("the older holder's release = %v, %v", released, err)
			}
			if now := rig.get("t1"); now.Relaunch == nil || now.launching() {
				t.Fatalf("the premise: an unclaimed run still naming the job; it is %q, relaunching %+v", now.Status,
					now.Relaunch)
			}
			if took, err := tc.again(rig, claim.LaunchID); err != nil || !took {
				t.Fatalf("claimed and taken again = %v, %v", took, err)
			}
			if now := rig.get("t1"); now.Status != StatusResumed || now.launching() || now.answerUnheard() {
				t.Errorf("claimed again, the run is %q and still reads as relaunching %+v", now.Status, now.Relaunch)
			}
		})
	}
}

// claimWaitOver claims t1 out of a wait the engine answers and has its turn take
// the claim.
func claimWaitOver(t *testing.T, rig *coordRig) {
	t.Helper()
	launch := rig.get("t1").LaunchID
	if _, won, err := rig.pending.ClaimWaitOver(t.Context(), "t1", launch, rigLease); err != nil || !won {
		t.Fatalf("ClaimWaitOver = %v, %v", won, err)
	}
	if took, err := rig.pending.TakeWaitOver(t.Context(), "t1", launch, rigLease); err != nil || !took {
		t.Fatalf("TakeWaitOver = %v, %v", took, err)
	}
}

// A RELAUNCH WHOSE SEAT MOVED LEAVES THE RUN TO THE SEAT'S NEXT HOLDER, who has
// fenced the row by then: the launch ends nothing, its release is refused, and
// the next holder gives the answer back.
//
// Mutation: end the run as the launch gives up, and there is none to give the
// answer back to; release the claim under no fence, and it is taken from the
// holder that has it.
func TestARelaunchWhoseSeatMovedLeavesItsRunToTheNextHolder(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	claim := claimedRun(t, rig, true)
	next, moved := Fence{Owner: "node-b:1", Epoch: rigLease.Epoch + 1}, errors.New("the seat moved")
	req := relaunchReq()
	asked := 0
	req.Fence = func() error {
		if asked++; asked == 1 {
			return nil
		}
		if won, err := rig.pending.ClaimOwnership(t.Context(), "t1", next.Owner, next.Epoch); err != nil || !won {
			t.Errorf("ClaimOwnership = %v, %v", won, err)
		}
		return moved
	}
	if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); !errors.Is(err, moved) {
		t.Fatalf("Launch = %v, want %v", err, moved)
	}
	now := rig.get("t1")
	if now.Status != StatusResumed || now.LaunchID != claim.LaunchID || now.Ending != nil || now.OwnerEpoch != next.Epoch {
		t.Fatalf("the row = %q of job %q, ending %+v, under epoch %d; want the claim, the next holder's", now.Status,
			now.LaunchID, now.Ending, now.OwnerEpoch)
	}
	if back, err := rig.pending.ReleaseClaim(t.Context(), "t1", Release{Launch: claim.LaunchID, To: StatusAnswered,
		Fence: rigLease}); back {
		t.Fatalf("the holder before released a claim that is not its own: %v", err)
	}
}

// A CALL OF THE JOB BEFORE THAT LANDS WHILE THE NEXT IS RESERVED keeps its line
// in the round's log beside the new job's first, though both were given the
// same place: the reservation read where the job numbers from, and a call is
// known by its instant too.
//
// Mutation: know a call by its place alone, and the new job's first is dropped
// as one the log lists.
func TestACallThatLandsUnderAReservationKeepsItsLine(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	claim := claimedRun(t, rig, true)
	row := claim
	row.Continues = true
	held, reserved, err := rig.pending.ReserveLaunch(t.Context(), row, rigLease)
	if err != nil || !reserved {
		t.Fatalf("ReserveLaunch = %v, %v", reserved, err)
	}
	place := held.OpenedAfter + 1
	record := func(launch, name string, at time.Time) {
		t.Helper()
		if took, err := rig.pending.AppendBridgeCall(t.Context(), "t1", BridgeAppend{Launch: launch,
			Round: claim.Round, Call: BridgeCall{Name: name, Seq: place, StartedAt: at}}); err != nil ||
			!took {
			t.Fatalf("AppendBridgeCall(%s) = %v, %v", name, took, err)
		}
	}
	record(claim.LaunchID, "call_meet", rig.now)
	row.Reserved, row.Box = held.LaunchID, &BoxRef{SandboxID: "box-next", Since: held.LaunchOpened}
	opened, err := rig.pending.BeginLaunch(t.Context(), row, rigLease)
	if err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	record(opened.LaunchID, "call_meet", rig.now.Add(time.Second))
	logged, err := rig.pending.BridgeLog(t.Context(), opened)
	if err != nil {
		t.Fatalf("BridgeLog: %v", err)
	}
	if n := len(logged.Calls); n < 2 || logged.Calls[n-1].Seq != place || logged.Calls[n-2].Seq != place {
		t.Errorf("the round's log lists %+v, want both calls given place %d", logged.Calls, place)
	}
}
