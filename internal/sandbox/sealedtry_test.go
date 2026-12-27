package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
)

// sealedRig is a node with the box of t2's conversation sealed, and a launch of a turn after
// t2, which runs one setup step, given what its caller read of the sealed box.
type sealedRig struct {
	*coordRig
	provider *sealingProvider
	sealed   *sealedLog
	meter    *keptMeterSpy
	home     string // what a box restored from the sealed one holds
	manager  *Manager
	request  func(turn string) LaunchRequest // what turn's launch, the conversation's next, asks
}

// newSealedRig is a [sealedRig].
//
//fixedwait:bubble
func newSealedRig(t *testing.T) *sealedRig {
	t.Helper()
	rig, logbook, provider, _, meter, m, sealed := sealingNode(t, 32<<30)
	kept, ended := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
	evict(t, rig)
	read, named := sealed.row("t2")
	if !named {
		t.Fatal("the evicted box was not sealed")
	}
	provider.Made = func(box *FakeSandbox) {
		made := provider.onNew
		if provider.restoring {
			made = provider.onRestored
		}
		if made != nil {
			made(box)
		}
	}
	return &sealedRig{coordRig: rig, provider: provider, sealed: sealed, meter: meter, home: "home of " + kept.Box,
		manager: m, request: func(turn string) LaunchRequest {
			req := restoringRequest(t, rig, logbook, turn, ended, &read)
			req.Given = gives(Given{Setup: []SetupStep{{Name: "tools", Commands: []string{"fetch-tools"}}}})
			return req
		}}
}

// launch launches req.
func (r *sealedRig) launch(ctx context.Context, req LaunchRequest) error {
	_, err := r.coordinator.Launch(ctx, r.manager, req)
	return err
}

// left checks that the sealed box waits for the conversation's next turn, tries counted.
func (r *sealedRig) left(t *testing.T, after string, tries int) {
	t.Helper()
	if row, named := r.sealed.row("t2"); !named || row.TakenBy != "" || row.Tries != tries {
		t.Errorf("after %s the sealed box is named: %v, %q's at %d tries; want it waiting at %d", after, named,
			row.TakenBy, row.Tries, tries)
	}
}

// restores checks that turn's launch, which must succeed, ran in the sealed home.
func (r *sealedRig) restores(t *testing.T, turn string) {
	t.Helper()
	if err := r.launch(t.Context(), r.request(turn)); err != nil {
		t.Fatalf("%s's launch: %v", turn, err)
	}
	if from := r.provider.restoredFrom(r.get(turn).SandboxID); from != r.home {
		t.Errorf("%s ran in a box restored from %q, want %q", turn, from, r.home)
	}
	if got := r.sealed.releases(); !slices.Equal(got, []string{"t2/restored"}) {
		t.Errorf("the sealed box was released %v, want once, restored", got)
	}
}

// errBrokenOff is an object whose read breaks off once some of it came.
var errBrokenOff = errors.New("connection reset")

// THREE FAILED RESTORES IN A ROW MAKE A NEW BOX BESIDE THE SEALED ONE, whichever part of a
// launch failed: the object that began and broke off, the restore, a setup step or the
// harness's start. The first two end their launch, the box given back and the count said;
// the third goes on in a new one, told so. The sealed box goes once a job runs there; where
// the new one fails as well, the fault is not the sealed one's, which is tried again.
//
// Mutations, each red: start a new box at the first failure; leave a failure uncounted, or
// the box taken; restore a fourth time; release the box as the third fails; leave the count
// where the new box failed as well; kill no restored box a launch gives up.
func TestTheThirdFailedRestoreMakesANewBoxBesideTheSealedOne(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		// fails sets the fault or clears it; later says it is met past the restore, so the
		// third launch ends as the first two did, and the next one makes the new box.
		fails func(r *sealedRig, on bool)
		later bool
	}{
		"the object breaks off": {fails: func(r *sealedRig, on bool) {
			r.sealed.set(func(l *sealedLog) {
				if l.breaksOff = nil; on {
					l.breaksOff = errBrokenOff
				}
			})
		}},
		"the disk is full": {fails: func(r *sealedRig, on bool) {
			if r.provider.restoreFails(nil); on {
				r.provider.restoreFails(errors.New("no space left on device"))
			}
		}},
		"a setup step fails": {fails: func(r *sealedRig, on bool) {
			if r.provider.onRestored = nil; on {
				r.provider.onRestored = func(box *FakeSandbox) { stepFails(box, 1) }
			}
		}},
		"the harness does not start": {later: true, fails: func(r *sealedRig, on bool) {
			if r.runner.StartErr = nil; on {
				r.runner.StartErr = errJobNotStarted
			}
		}},
	} {
		for ends, newFails := range map[string]bool{"the new box works": false, "it fails as well": true} {
			t.Run(name+", "+ends, func(t *testing.T) {
				t.Parallel()
				inBubble(t, func(t *testing.T) {
					r := newSealedRig(t)
					tc.fails(r, true)
					failing := []string{"t3", "t4"}
					if tc.later {
						failing = append(failing, "t5")
					}
					for i, turn := range failing {
						err := r.launch(t.Context(), r.request(turn))
						if err == nil || errors.Is(err, ErrSealedWaits) ||
							!strings.Contains(err.Error(), "is kept in the conversation's box") ||
							i < 2 && !strings.Contains(err.Error(), fmt.Sprintf("failure %d of 3", i+1)) {
							t.Fatalf("%s's launch = %v, want it over as failure %d", turn, err, i+1)
						}
						r.left(t, turn, i+1)
					}
					opened := r.sealed.opens()
					if tc.later {
						tc.fails(r, false)
					}
					var beside executorkeep.BoxArchiveRow
					r.provider.onNew = func(box *FakeSandbox) {
						if beside, _ = r.sealed.row("t2"); newFails {
							stepFails(box, 1)
						}
					}
					err := r.launch(t.Context(), r.request("t6"))
					if (err != nil) != newFails {
						t.Fatalf("the launch beside the sealed box = %v, want it to fail: %v", err, newFails)
					}
					if tc.later && r.sealed.opens() != opened {
						t.Error("the sealed box was restored a fourth time")
					}
					if beside.Turn != "t2" || beside.Tries != 3 || beside.TakenBy != "" {
						t.Errorf("as the new box was made the sealed one was %+v, want it waiting at 3 tries", beside)
					}
					for box := range r.provider.restored {
						if !slices.Contains(r.provider.KilledIDs(), box) {
							t.Errorf("the restored box %s was left by its failed launch", box)
						}
					}
					if newFails {
						if !strings.Contains(err.Error(), "a new box failed as well") {
							t.Errorf("the launch failed with %q, which does not say the new box did as well", err)
						}
						r.left(t, "a new box that failed as well", 2)
						tc.fails(r, false)
						r.restores(t, "t7")
						return
					}
					if got := r.sealed.releases(); !slices.Equal(got, []string{"t2/unstartable"}) {
						t.Errorf("a job runs in the new box, the sealed one released %v; want once, unstartable", got)
					}
					started := r.runner.Started()
					if got := started[len(started)-1].Brief; got != leadWords["Unstartable"] {
						t.Errorf("the run was handed %q, want the lead of a box given up", got)
					}
					if said := r.meter.said(); said[len(said)-1] != "fresh/unstartable" {
						t.Errorf("the box was counted %v, want fresh/unstartable last", said)
					}
				})
			})
		}
	}
}

// A TAKE WHOSE ANSWER IS LOST IS READ BACK, and the launch goes on with the box the log says is
// its turn's: answered so at every launch, the box is restored by the first.
//
// Mutation: end the launch on the answer, and three of them have the box given up unrestored.
func TestATakeWhoseAnswerIsLostIsReadBack(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newSealedRig(t)
		r.sealed.set(func(l *sealedLog) { l.takeLost = errors.New("pending") })
		r.restores(t, "t3")
	})
}

// WHAT SAYS NOTHING OF THE SEALED BOX COSTS IT NO TRY: whether the company restores sealed
// boxes, the log, the runs clock, the object store or the cell not answering, the turn's own
// begin not on the log, the setup's key unread, a download its setup makes down, or the
// node's restores busy. Five launches end so, each asking for its message to wait
// ([ErrSealedWaits]), and the sixth, the fault over, restores the box.
//
// Mutations, each red: count any of them; start a new box for one, reading an answer that
// could not be had as sealing being off among them; leave the box taken; end one as an
// ordinary failure.
func TestWhatSaysNothingOfTheSealedBoxCostsItNoTry(t *testing.T) {
	t.Parallel()
	silent := errors.New("no answer")
	for name, tc := range map[string]struct {
		breaks, heals func(r *sealedRig)
	}{
		"whether boxes are restored is not known": {
			breaks: func(r *sealedRig) { r.sealed.set(func(l *sealedLog) { l.unread = silent }) },
			heals:  func(r *sealedRig) { r.sealed.set(func(l *sealedLog) { l.unread = nil }) }},
		"the turn's begin is not on the log": {
			breaks: func(r *sealedRig) {
				r.sealed.set(func(l *sealedLog) {
					for i := range 5 {
						l.unbegun[fmt.Sprintf("t%d", 3+i)] = true
					}
				})
			},
			heals: func(*sealedRig) {}},
		"the log does not say what it names": {
			breaks: func(r *sealedRig) { r.sealed.set(func(l *sealedLog) { l.readErr = silent }) },
			heals:  func(r *sealedRig) { r.sealed.set(func(l *sealedLog) { l.readErr = nil }) }},
		"the take is not written": {
			breaks: func(r *sealedRig) { r.sealed.set(func(l *sealedLog) { l.takeErr = silent }) },
			heals:  func(r *sealedRig) { r.sealed.set(func(l *sealedLog) { l.takeErr = nil }) }},
		"the object store gives none of it": {
			breaks: func(r *sealedRig) {
				r.sealed.set(func(l *sealedLog) { l.openErr = fmt.Errorf("%w: %w", ErrBoxArchiveUnanswered, silent) })
			},
			heals: func(r *sealedRig) { r.sealed.set(func(l *sealedLog) { l.openErr = nil }) }},
		"its age is unread": {
			breaks: func(r *sealedRig) {
				r.coordinator.pending = &refusingStore{inner: r.pending, refuse: []string{"RunsNow"}}
			},
			heals: func(r *sealedRig) { r.coordinator.pending = r.pending }},
		"what a box is set up with is unread": {
			breaks: func(r *sealedRig) { r.provider.keyErr = silent },
			heals:  func(r *sealedRig) { r.provider.keyErr = nil }},
		"the cell does not answer": {
			breaks: func(r *sealedRig) { r.provider.restoreFails(Because(WhyProviderUnavailable, silent)) },
			heals:  func(r *sealedRig) { r.provider.restoreFails(nil) }},
		"a download of its setup is down": {
			breaks: func(r *sealedRig) {
				r.provider.onRestored = func(box *FakeSandbox) { stepFails(box, exitTempFail) }
			},
			heals: func(r *sealedRig) { r.provider.onRestored = nil }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r := newSealedRig(t)
				tc.breaks(r)
				r.provider.onNew = func(box *FakeSandbox) {
					t.Errorf("%s was made beside the sealed box, which nothing found at fault", box.ID())
				}
				for i := range 5 {
					turn := fmt.Sprintf("t%d", 3+i)
					err := r.launch(t.Context(), r.request(turn))
					if !errors.Is(err, ErrSealedWaits) || !strings.Contains(err.Error(), "is kept in the conversation's box") {
						t.Fatalf("%s's launch = %v, want it over, its message to wait", turn, err)
					}
					if box, ok := errors.AsType[*SealedWaitError](err); !ok || box.Turn != "t2" {
						t.Fatalf("%s's launch says it waits for %+v, want t2's box", turn, box)
					}
					r.left(t, turn, 0)
				}
				tc.heals(r)
				r.restores(t, "t8")
			})
		})
	}
}

// launchesInSilence launches a turn that must start with breaks' silence on its sealed
// box, over after back (zero for never), and answers how long it took.
//
//fixedwait:bubble
func launchesInSilence(t *testing.T, breaks func(l *sealedLog, down error), fence func() error, back time.Duration) (
	*sealedRig, time.Duration, error) {

	t.Helper()
	r := newSealedRig(t)
	r.sealed.set(func(l *sealedLog) { breaks(l, errors.New("no answer")) })
	if back > 0 {
		defer time.AfterFunc(back, func() { r.sealed.set(func(l *sealedLog) { breaks(l, nil) }) }).Stop()
	}
	req := r.request("t3")
	req.MustStart = true
	if fence != nil {
		req.Fence = fence
	}
	began := time.Now()
	err := r.launch(t.Context(), req)
	return r, time.Since(began), err
}

// A TURN THAT MUST START IS NOT LOST FOR ITS SEALED BOX: whatever does not answer, a launch
// whose messages can wait for nothing asks again for a quarter of an hour, restores the box
// where that is over by then, and else starts in a new one, told so, the sealed one left as it
// was. A seat that moves meanwhile ends it, as any launch.
//
// Mutations, each red: end the launch at the first silence; make a new box there; leave out
// why; go on past the fence.
func TestATurnThatMustStartAsksForItsBoxForAQuarterOfAnHour(t *testing.T) {
	t.Parallel()
	for name, breaks := range map[string]func(l *sealedLog, down error){
		"whether boxes are restored": func(l *sealedLog, down error) { l.unread = down },
		"the log's read":             func(l *sealedLog, down error) { l.readErr = down },
		"the log's take":             func(l *sealedLog, down error) { l.takeErr = down },
		"the object store": func(l *sealedLog, down error) {
			if l.openErr = nil; down != nil {
				l.openErr = fmt.Errorf("%w: %w", ErrBoxArchiveUnanswered, down)
			}
		},
	} {
		t.Run(name+", for good", func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r, waited, err := launchesInSilence(t, breaks, nil, 0)
				if err != nil || waited < heldBound || waited > heldBound+time.Minute {
					t.Fatalf("the launch = %v after %v, want its job started after %v", err, waited, heldBound)
				}
				started := r.runner.Started()
				if got := started[len(started)-1].Brief; got != leadWords["Unreachable"] {
					t.Errorf("the run was handed %q, want the lead of a box not reached", got)
				}
				if said := r.meter.said(); said[len(said)-1] != "fresh/unanswered" {
					t.Errorf("the box was counted %v, want fresh/unanswered last", said)
				}
				r.left(t, "a new box in its place", 0)
			})
		})
		t.Run(name+", back in five minutes", func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r, waited, err := launchesInSilence(t, breaks, nil, 5*time.Minute)
				if err != nil || waited > 6*time.Minute {
					t.Fatalf("the launch = %v after %v, want the box restored once it can be", err, waited)
				}
				if from := r.provider.restoredFrom(r.get("t3").SandboxID); from != r.home {
					t.Errorf("t3 ran in a box restored from %q, want %q", from, r.home)
				}
			})
		})
		t.Run(name+", its seat moved", func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				moves := time.Now().Add(2 * time.Minute)
				moved := errors.New("the seat moved")
				r, waited, err := launchesInSilence(t, breaks, func() error {
					if time.Now().After(moves) {
						return moved
					}
					return nil
				}, 0)
				if err == nil || waited > 3*time.Minute || len(r.runner.Started()) > 1 {
					t.Errorf("the launch = %v after %v, %d jobs started; want it over once the seat moved", err, waited,
						len(r.runner.Started()))
				}
				if said := r.meter.said(); slices.Contains(said, "fresh/unanswered") {
					t.Errorf("the box was counted %v, want no new box for a launch that is over", said)
				}
			})
		})
	}
}

// AN OUTAGE THAT KEEPS A TURN'S END AND ITS RETURN OFF THE LOG LOSES NO BOX: the box stays
// that turn's there, and the conversation's next turn finds no run of it left, takes the box
// over and restores it. What the first one's return says once it lands changes nothing of what
// the next did.
//
// Mutation: read a turn with no run left as one at work, and the next turn waits or starts in
// a new box.
func TestAnOutageThatKeepsAReturnOffTheLogLosesNoBox(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newSealedRig(t)
		silent := errors.New("no answer")
		r.sealed.set(func(l *sealedLog) {
			l.openErr, l.returnErr = fmt.Errorf("%w: %w", ErrBoxArchiveUnanswered, silent), silent
		})
		read, _ := r.sealed.row("t2")
		if err := r.launch(t.Context(), r.request("t3")); !errors.Is(err, ErrSealedWaits) {
			t.Fatalf("the launch in the outage = %v, want its message to wait", err)
		}
		if row, _ := r.sealed.row("t2"); row.TakenBy != "t3" {
			t.Fatalf("after the outage the box is %q's, want t3's still", row.TakenBy)
		}
		r.sealed.set(func(l *sealedLog) { l.openErr, l.returnErr = nil, nil })
		r.provider.onRestored = func(*FakeSandbox) {
			if err := r.sealed.Return(t.Context(), read, "t3", 2); err != nil {
				t.Errorf("t3's late return: %v", err)
			}
			if row, _ := r.sealed.row("t2"); row.TakenBy != "t4" || row.Tries != 2 {
				t.Errorf("t3's late return left the box %q's at %d tries, want t4's at 2", row.TakenBy, row.Tries)
			}
		}
		r.restores(t, "t4")
	})
}

// A LAUNCH THAT IS CUT COSTS THE SEALED BOX NO TRY, and asks for no wait: a person stopped
// it or its turn ran out of time, which is told as that.
//
// Mutation: count a launch cut in its restore, or ask for its message to wait, and this goes
// red.
func TestALaunchCutInItsRestoreCostsTheSealedBoxNoTry(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newSealedRig(t)
		ctx, cancel := context.WithCancel(t.Context())
		r.provider.onRestored = func(box *FakeSandbox) {
			box.ExecFunc = func(ctx context.Context, cmd string, _ ExecOptions) (ExecResult, error) {
				if cmd == "fetch-tools" {
					cancel()
				}
				return ExecResult{}, ctx.Err()
			}
		}
		if err := r.launch(ctx, r.request("t3")); err == nil || errors.Is(err, ErrSealedWaits) {
			t.Errorf("the cut launch = %v, want it over, waiting for nothing", err)
		}
		r.left(t, "a launch cut", 0)
		r.provider.onRestored = nil
		r.restores(t, "t4")
	})
}

// A LAUNCH WHOSE CREDENTIALS COULD NOT BE READ ANEW COSTS THE SEALED BOX NO TRY, in the box
// restored of it or in a new one beside it: neither was at fault. Its message waits.
//
// Mutations, each red: count such a failure in the restored box; take one in the new box for
// the new box's own.
func TestCredentialsNotReadAnewCostTheSealedBoxNoTry(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newSealedRig(t)
		holed := func(turn string) LaunchRequest {
			req := r.request(turn)
			req.Given = func(context.Context) (Given, error) {
				given := issuedAs("first-token")
				given.Renew = func(context.Context) Given {
					again := issuedAs("second-token")
					again.Env[GitConfigCountVar] = "1"
					return again
				}
				return given, nil
			}
			req.RunEnv = func(_ string, _ EngineHost, run map[string]string) (LaunchEnv, error) {
				return BoxGit{Base: "https://git.example.com", User: "run", Token: "jobs-token"}.Launch(run)
			}
			return req
		}
		if err := r.launch(t.Context(), holed("t3")); !errors.Is(err, errNotRenewed) || !errors.Is(err, ErrSealedWaits) {
			t.Errorf("the launch = %v, want it ended by the read, its message waiting", err)
		}
		r.left(t, "a read that failed in the restored box", 0)

		row, _ := r.sealed.row("t2")
		row.Tries = maxKeptCuts
		r.sealed.set(func(l *sealedLog) { l.rows["t2"] = row })
		if err := r.launch(t.Context(), holed("t4")); !errors.Is(err, errNotRenewed) {
			t.Errorf("the launch beside the sealed box = %v, want it ended by the read", err)
		}
		r.left(t, "a read that failed in a new box beside it", maxKeptCuts)
	})
}

// WHOSE A SEALED BOX IS, THE RUN OF THE TURN THAT TOOK IT SAYS, never which of the two began
// first: the box's turn served a second conversation too, whose next turn runs beside the
// first one's. While the first may still give the box back or start its job in it, the second
// waits, which asks nothing of the store. Where the first works in the box made of it, or in
// another, the second starts in a new one, so that no two turns work in copies of one box;
// and the sealed one is released in the first case alone, since in the other it is still the
// first's to take.
//
// Mutations, each red: judge a parked run over; start a new box beside a launch; release the
// box of a run at work in another, or keep one a run works in; read a run that could not be
// read as none.
func TestWhoHoldsASealedBoxIsItsRunsToSay(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		run      func(t *testing.T, r *sealedRig) // what became of t3, whose job runs in the restored box
		waits    bool
		released bool
	}{
		"its job runs in the box": {run: func(t *testing.T, r *sealedRig) {
			reshape(t, r.coordRig, "t3", func(row *PendingRun) { row.Status = StatusRunning })
		}, released: true},
		"it asked a person, its box kept": {run: func(t *testing.T, r *sealedRig) {
			reshape(t, r.coordRig, "t3", func(row *PendingRun) { row.Status = StatusAwaiting })
		}, released: true},
		"it asked a person in another box": {run: func(t *testing.T, r *sealedRig) {
			reshape(t, r.coordRig, "t3", func(row *PendingRun) {
				row.Status, row.BoxSince = StatusAwaiting, row.LaunchOpened
			})
		}},
		"it is launching": {run: func(t *testing.T, r *sealedRig) {
			reshape(t, r.coordRig, "t3", func(row *PendingRun) { row.Status = StatusLaunching })
		}, waits: true},
		"it may launch again": {run: func(t *testing.T, r *sealedRig) {
			reshape(t, r.coordRig, "t3", func(row *PendingRun) {
				row.Status, row.BoxSince = StatusResumed, row.LaunchOpened
			})
		}, waits: true},
		"its run cannot be read": {run: func(_ *testing.T, r *sealedRig) {
			r.coordinator.pending = &refusingStore{inner: r.pending, refuse: []string{"Get"}}
		}, waits: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r := newSealedRig(t)
				r.coordinator.seatCap = func(string) int { return 2 }
				r.now = r.now.Add(time.Minute) // a box of t3's own is dated after the sealed one
				r.sealed.set(func(l *sealedLog) { l.releaseErr = errors.New("no answer") })
				if err := r.launch(t.Context(), r.request("t3")); err != nil {
					t.Fatalf("t3's launch: %v", err)
				}
				if row, named := r.sealed.row("t2"); !named || row.TakenBy != "t3" {
					t.Fatalf("the release unanswered, the box is named: %v, %q's; want t3's", named, row.TakenBy)
				}
				r.sealed.set(func(l *sealedLog) { l.releaseErr = nil })
				tc.run(t, r)
				opens := r.sealed.opens()
				if away := r.coordinator.SealedAway(t.Context(), "swe", "t2"); (away != nil) != tc.waits {
					t.Errorf("the look before a turn = %v, want the box away: %v", away, tc.waits)
				}
				opens = r.sealed.opens() - opens
				if tc.waits && opens != 0 {
					t.Errorf("the look opened the box %d times, which is not this turn's yet", opens)
				}
				beside := r.request("t4")
				beside.Turn.ConversationKey, beside.Turn.PartitionKey = "chat:D2", "chat:D2:root-1"
				err := r.launch(t.Context(), beside)
				if waits := errors.Is(err, ErrSealedWaits); waits != tc.waits || !waits && err != nil {
					t.Fatalf("t4's launch = %v, want its message to wait: %v", err, tc.waits)
				}
				if !tc.waits {
					if from := r.provider.restoredFrom(r.get("t4").SandboxID); from != "" {
						t.Errorf("t4 ran in a box restored from %q, beside t3's", from)
					}
					if said := r.meter.said(); said[len(said)-1] != "fresh/taken" {
						t.Errorf("t4's box was counted %v, want fresh/taken last", said)
					}
				}
				want := []string(nil)
				if tc.released {
					want = []string{"t2/restored"}
				}
				if got := r.sealed.releases(); !slices.Equal(got, want) {
					t.Errorf("the sealed box was released %v, want %v", got, want)
				}
				if row, named := r.sealed.row("t2"); named == tc.released || named && row.TakenBy != "t3" {
					t.Errorf("the sealed box is named: %v, %q's; want it released: %v, else t3's", named, row.TakenBy,
						tc.released)
				}
			})
		})
	}
}

// A RELEASE THE LOG DID NOT ANSWER IS ASKED AGAIN until it does, however long that takes: the
// row left behind names a box whose work went on. It takes nothing from a turn that holds the
// box by then, and an engine that stops waits for no answer.
//
// Mutations, each red: ask once; ask again without the holder; ask past the engine's stop.
func TestAnUnansweredReleaseIsAskedAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		meanwhile func(r *sealedRig)
		left      bool
	}{
		"until the log answers": {meanwhile: func(*sealedRig) {}},
		"another turn holds it": {left: true, meanwhile: func(r *sealedRig) {
			r.sealed.set(func(l *sealedLog) {
				row := l.rows["t2"]
				row.TakenBy = "t9"
				l.rows["t2"] = row
			})
		}},
		"the engine stops": {left: true, meanwhile: func(r *sealedRig) { r.coordinator.Stop() }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r := newSealedRig(t)
				r.sealed.set(func(l *sealedLog) { l.releaseErr = errors.New("no answer") })
				if err := r.launch(t.Context(), r.request("t3")); err != nil {
					t.Fatalf("t3's launch: %v", err)
				}
				time.Sleep(12 * time.Hour)
				if _, named := r.sealed.row("t2"); !named {
					t.Fatal("the premise: the box was released while the log did not answer")
				}
				tc.meanwhile(r)
				r.sealed.set(func(l *sealedLog) { l.releaseErr = nil })
				time.Sleep(releaseAgainMost + time.Minute)
				if _, named := r.sealed.row("t2"); named != tc.left {
					t.Errorf("once the log answers the box is named: %v, want %v", named, tc.left)
				}
			})
		})
	}
}

// AN ENGINE THAT DIES IN A RESTORE HAS TRIED IT: the take counts, and nobody takes it back.
// After three, whether the same turn's launches or those of turns ended since, the next one
// makes a new box and restores nothing; where that fails too, the sealed one is tried again,
// whoever held it last.
//
// Mutations, each red: count a restore as it fails alone; restore a fourth time; leave the box
// with the turn that died.
func TestAnEngineThatDiesInARestoreHasTriedIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		died []string // the turns whose engines died in a restore, and whose runs are over
		says string
	}{
		"one turn's launches":         {died: []string{"t3", "t3", "t3"}, says: "fresh/unstartable"},
		"turns since":                 {died: []string{"t4", "t5", "t6"}, says: "fresh/unstartable"},
		"two, and one is tried again": {died: []string{"t4", "t5"}, says: "restored/"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r := newSealedRig(t)
				for _, turn := range tc.died {
					row, _ := r.sealed.row("t2")
					if err := r.sealed.Take(t.Context(), row, turn); err != nil {
						t.Fatalf("Take: %v", err)
					}
				}
				if err := r.launch(t.Context(), r.request("t3")); err != nil {
					t.Fatalf("the next launch: %v", err)
				}
				if said := r.meter.said(); said[len(said)-1] != tc.says {
					t.Errorf("the next launch's box was counted %v, want %s last", said, tc.says)
				}
				if opens := r.sealed.opens(); (opens != 0) != (tc.says == "restored/") {
					t.Errorf("the sealed box was opened %d times", opens)
				}
			})
		})
	}
	t.Run("the new box fails too", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r := newSealedRig(t)
			for _, turn := range []string{"t4", "t5", "t6"} {
				row, _ := r.sealed.row("t2")
				if err := r.sealed.Take(t.Context(), row, turn); err != nil {
					t.Fatalf("Take: %v", err)
				}
			}
			r.runner.StartErr = errJobNotStarted
			if err := r.launch(t.Context(), r.request("t3")); err == nil {
				t.Fatal("the premise: the launch in the new box did not fail")
			}
			r.left(t, "a new box failed beside it", maxKeptCuts-1)
			r.runner.StartErr = nil
			r.restores(t, "t7")
		})
	})
}

// A MESSAGE WAITS ON A SEALED BOX FOR NO LONGER THAN ONE IS CONTINUED IN: past its age the
// launch starts in a new box, though what a box is set up with cannot be read still.
//
// Mutation: read the setup's key before the age, and this goes red.
func TestAMessageWaitsOnASealedBoxNoLongerThanItsAge(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newSealedRig(t)
		r.provider.keyErr = errors.New("no answer")
		if err := r.launch(t.Context(), r.request("t3")); !errors.Is(err, ErrSealedWaits) {
			t.Fatalf("the launch = %v, want its message to wait", err)
		}
		r.now = r.now.Add(KeptBoxMaxAge + time.Hour)
		if err := r.launch(t.Context(), r.request("t4")); err != nil {
			t.Fatalf("the launch past the box's age: %v", err)
		}
		if got := r.sealed.releases(); !slices.Equal(got, []string{"t2/aged"}) {
			t.Errorf("the sealed box was released %v, want once, aged", got)
		}
	})
}

// A LEAD WHOSE READ OF THE LOG FAILED ENDS ITS LAUNCH, no box made: whether the box is sealed
// to move is not known, which is not that none is. Where the company restores none, a log
// that does not answer keeps no launch; where that is not known either, it does.
//
// Mutations, each red: start a new box; end the launch where the company restores none; read
// an answer that could not be had as restoring none.
func TestALeadWhoseReadOfTheLogFailedEndsItsLaunch(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		off    string
		unread error
	}{
		"restoring":      {},
		"restoring none": {off: "the objects live on the broker"},
		"not known":      {unread: errors.New("a revision this node has yet to apply")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, _, _, _, m, sealed := sealingNode(t, 32<<30)
				_, ended := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
				evict(t, rig)
				sealed.off, sealed.unread = tc.off, tc.unread
				req := restoringRequest(t, rig, logbook, "t3", ended, nil)
				req.Session.HomeUnread = &HomeUnread{Sealed: true, Err: errors.New("no quorum")}
				_, err := rig.coordinator.Launch(t.Context(), m, req)
				if waits := errors.Is(err, ErrSealedWaits); waits != (tc.off == "") || (err == nil) != (tc.off != "") {
					t.Errorf("the launch = %v, want its message to wait: %v", err, tc.off == "")
				}
			})
		})
	}
}

// A SEALED BOX IS AWAY ONLY WHILE SOMETHING EVERY RESTORE NEEDS DOES NOT ANSWER. One that
// answers is worth a launch, whatever it says: past its age, not its row's, or an
// object that breaks off part-way, which counts against the box. One the log names nowhere
// is said so, for the node that may still keep it to be asked, unless none is restored. A seat another node holds
// is asked about by nobody here.
//
// Mutations, each red: take any failed read for an outage; open no object; ask before the
// age; ask for a seat of another node's; call a box the log names nowhere back.
func TestASealedBoxIsAwayOnlyWhileItsRestoreIsUnanswered(t *testing.T) {
	t.Parallel()
	silent := errors.New("no answer")
	for name, tc := range map[string]struct {
		set   func(rig *coordRig, l *sealedLog)
		away  bool
		opens int
		// unnamed says the answer is that the log names none.
		unnamed bool
	}{
		"all is well":                     {set: func(*coordRig, *sealedLog) {}, opens: 1},
		"whether boxes are sealed unread": {set: func(_ *coordRig, l *sealedLog) { l.unread = silent }, away: true},
		"boxes are sealed no more":        {set: func(_ *coordRig, l *sealedLog) { l.off = "off" }, opens: 1},
		"the log is silent":               {set: func(_ *coordRig, l *sealedLog) { l.readErr = silent }, away: true},
		"its row is gone":                 {set: func(_ *coordRig, l *sealedLog) { delete(l.rows, "t1") }, away: true, unnamed: true},
		"its row is gone, boxes sealed no more": {set: func(_ *coordRig, l *sealedLog) {
			l.off = "off"
			delete(l.rows, "t1")
		}},
		"the store is silent": {set: func(_ *coordRig, l *sealedLog) {
			l.openErr = fmt.Errorf("%w: %w", ErrBoxArchiveUnanswered, silent)
		}, away: true, opens: 1},
		"its object is gone":    {set: func(_ *coordRig, l *sealedLog) { clear(l.objects) }, opens: 1},
		"its object is damaged": {set: func(_ *coordRig, l *sealedLog) { l.openErr = ErrBoxArchiveCorrupt }, opens: 1},
		"its object breaks off": {set: func(_ *coordRig, l *sealedLog) { l.breaksOff = silent }, opens: 1},
		"its age is not known": {set: func(rig *coordRig, _ *sealedLog) {
			rig.coordinator.pending = &refusingStore{inner: rig.pending, refuse: []string{"RunsNow"}}
		}, away: true},
		"it is past its age, the store silent": {set: func(rig *coordRig, l *sealedLog) {
			rig.now = rig.now.Add(KeptBoxMaxAge)
			l.openErr = fmt.Errorf("%w: %w", ErrBoxArchiveUnanswered, silent)
		}},
		"another node holds the seat, the log silent": {set: func(rig *coordRig, l *sealedLog) {
			rig.coordinator.lease = func(string) (Fence, bool) { return Fence{}, false }
			l.readErr = silent
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, l := newCoordRig(t), newSealedLog()
			key := objstore.KeyAt(rig.now)
			l.rows["t1"] = executorkeep.BoxArchiveRow{Handle: "swe", Turn: "t1", BoxSince: rig.now,
				Object: objstore.Object{Key: key}}
			l.objects[key.String()] = []byte("sealed")
			rig.coordinator.kept.archives = l
			tc.set(rig, l)
			err := rig.coordinator.SealedAway(t.Context(), "swe", "t1")
			if (err != nil) != tc.away || errors.Is(err, ErrNoBoxArchive) != tc.unnamed || l.opens() != tc.opens {
				t.Errorf("the box is away for %v after %d opens; want away %v, named nowhere %v, %d opens", err,
					l.opens(), tc.away, tc.unnamed, tc.opens)
			}
		})
	}
}
