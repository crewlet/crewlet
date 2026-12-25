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

// launch launches req, whose turn has ended where it fails.
func (r *sealedRig) launch(ctx context.Context, req LaunchRequest) error {
	_, err := r.coordinator.Launch(ctx, r.manager, req)
	if err != nil {
		r.sealed.set(func(l *sealedLog) { l.ended[req.Turn.TurnID] = true })
	}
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

// WHAT SAYS NOTHING OF THE SEALED BOX COSTS IT NO TRY: the log, the runs clock, the object
// store or the cell not answering, the setup's key unread, a download its setup makes down,
// or the node's restores busy. Five launches end so, each asking for its message to wait
// ([ErrSealedWaits]), and the sixth, the fault over, restores the box.
//
// Mutations, each red: count any of them; start a new box for one; leave the box taken; end
// one as an ordinary failure.
func TestWhatSaysNothingOfTheSealedBoxCostsItNoTry(t *testing.T) {
	t.Parallel()
	silent := errors.New("no answer")
	for name, tc := range map[string]struct {
		breaks, heals func(r *sealedRig)
	}{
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
					r.left(t, turn, 0)
				}
				tc.heals(r)
				r.restores(t, "t8")
			})
		})
	}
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

// AN ENGINE THAT DIES IN A RESTORE HAS TRIED IT: the take counts, and nobody takes it back.
// After three, whether the same turn's launches or those of turns ended since, the next one
// makes a new box and restores nothing; while the last taker lives, it is that turn's.
//
// Mutations, each red: count a restore as it fails alone; restore a fourth time; take a box
// tried so often from a turn that lives.
func TestAnEngineThatDiesInARestoreHasTriedIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		died  []string // the turns whose engines died in a restore
		lives bool
		says  string
	}{
		"one turn's launches":         {died: []string{"t3", "t3", "t3"}, says: "fresh/unstartable"},
		"turns ended since":           {died: []string{"t4", "t5", "t6"}, says: "fresh/unstartable"},
		"two, and one is tried again": {died: []string{"t4", "t5"}, says: "restored/"},
		"the last of them lives":      {died: []string{"t4", "t5", "t6"}, lives: true, says: "fresh/taken"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r := newSealedRig(t)
				for i, turn := range tc.died {
					row, _ := r.sealed.row("t2")
					if err := r.sealed.Take(t.Context(), row, turn); err != nil {
						t.Fatalf("Take: %v", err)
					}
					r.sealed.set(func(l *sealedLog) { l.ended[turn] = turn != "t3" && (!tc.lives || i < len(tc.died)-1) })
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
// to move is not known, which is not that none is. Where nothing sealed is restored now, a
// log that does not answer keeps no launch.
//
// Mutations, each red: start a new box; end the launch where the fleet restores none.
func TestALeadWhoseReadOfTheLogFailedEndsItsLaunch(t *testing.T) {
	t.Parallel()
	for name, off := range map[string]string{"restoring": "", "restoring none": "the objects live on the broker"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, _, _, _, m, sealed := sealingNode(t, 32<<30)
				_, ended := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
				evict(t, rig)
				sealed.off = off
				req := restoringRequest(t, rig, logbook, "t3", ended, nil)
				req.Session.HomeUnread = &HomeUnread{Sealed: true, Err: errors.New("no quorum")}
				_, err := rig.coordinator.Launch(t.Context(), m, req)
				if waits := errors.Is(err, ErrSealedWaits); waits != (off == "") || (err == nil) != (off != "") {
					t.Errorf("the launch = %v, want its message to wait: %v", err, off == "")
				}
			})
		})
	}
}
