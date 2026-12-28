package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// errJobNotStarted is what keeps a job from starting in these cases.
var errJobNotStarted = errors.New("the harness would not start")

// returned is the record of kept's box once the launch that took it is over and every
// give-back is done: it must wait for the conversation's next turn, its box alive.
func returned(t *testing.T, provider *keepingProvider, store *keptStore, kept KeptBox) KeptBox {
	t.Helper()
	synctest.Wait()
	r, ok := store.record(kept.Box)
	if !ok || !r.waiting() || r.Turn != kept.Turn || slices.Contains(provider.KilledIDs(), kept.Box) {
		t.Fatalf("the box is recorded as %+v (%v), killed %v; want it waiting for %s's next turn", r, ok,
			provider.KilledIDs(), kept.Turn)
	}
	return r
}

// A LAUNCH THAT FAILS IN ITS CONVERSATION'S BOX GIVES THE BOX BACK, cleared of what it was
// handed, counted only where the box may be what failed it, and the next turn goes on in it
// with the lead for that box; once a job starts there nothing is counted.
//
// Mutations, each red: reclaim the taken box as a new one; give it back unscrubbed; count a
// launch that was cut short; count none; leave the count once a job starts; hold the
// box from the sweeps only under the turn it was kept from.
func TestAFailedLaunchGivesItsConversationsBoxBack(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		fails func(rig *coordRig, cut context.CancelFunc)
		cut   int
	}{
		"the harness would not start": {cut: 1, fails: func(rig *coordRig, _ context.CancelFunc) {
			rig.runner.StartErr = errJobNotStarted
		}},
		"its process would not start": {cut: 1, fails: func(rig *coordRig, _ context.CancelFunc) {
			rig.runner.ProcessErr = errJobNotStarted
		}},
		"the launch was cut short": {fails: func(rig *coordRig, cut context.CancelFunc) {
			rig.runner.Prepare = func(ctx context.Context) error { cut(); return ctx.Err() }
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
				kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
				ctx, cut := context.WithCancel(t.Context())
				defer cut()
				tc.fails(rig, cut)
				if _, err := rig.coordinator.Launch(ctx, m, nextTurn(t, rig, logbook, "t3", base)); err == nil {
					t.Fatal("the launch did not fail")
				}
				r := returned(t, provider, store, kept)
				if held, err := rig.coordinator.KeepsBox(t.Context(), m, HostBox{SandboxID: kept.Box, TurnID: "t3",
					Placement: Direct}, PendingRun{}); err != nil || !held {
					t.Errorf("the host's sweep is told the box is kept: %v, %v; want it left alone", held, err)
				}
				if r.Handed != "" || r.Cut != tc.cut {
					t.Errorf("the box waits with the set %q and %d failed launches, want no set and %d", r.Handed, r.Cut, tc.cut)
				}
				if got, _ := provider.keptOf(kept.Box); !slices.Contains(got, thisLaunchs) {
					t.Errorf("the box was scrubbed of %q, want what the failed launch handed it", got)
				}
				rig.runner.StartErr, rig.runner.ProcessErr, rig.runner.Prepare = nil, nil, nil
				if _, err := rig.coordinator.Launch(t.Context(), m, nextTurn(t, rig, logbook, "t4", base)); err != nil {
					t.Fatalf("the next turn's launch: %v", err)
				}
				started := rig.runner.Started()
				if got := rig.get("t4").SandboxID; got != kept.Box || started[len(started)-1].Brief != leadWords["Brief"] {
					t.Errorf("the next turn went on in %s, told %q; want its box %s", got, started[len(started)-1].Brief, kept.Box)
				}
				if r, _ = store.record(kept.Box); r.Cut != 0 {
					t.Errorf("a job runs in the box, whose record still counts %d failed launches", r.Cut)
				}
			})
		})
	}
}

// A BOX NO LAUNCH STARTS A JOB IN IS TRIED THREE TIMES, then waits: the next turn starts in a
// new one, told so, and the kept one goes only once a job runs in that.
//
// Mutations: try it a fourth time; delete it by the count; leave it once the job runs; drop
// it with another reason.
func TestABoxIsGivenUpAfterThreeFailedLaunches(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, meter, m := keepingNode(t, 32<<30)
		kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
		rig.runner.StartErr = errJobNotStarted
		for i, turn := range []string{"t3", "t4", "t5"} {
			if _, err := rig.coordinator.Launch(t.Context(), m, nextTurn(t, rig, logbook, turn, base)); err == nil {
				t.Fatalf("%s's launch did not fail", turn)
			}
			if r := returned(t, provider, store, kept); r.Cut != i+1 {
				t.Fatalf("after %s the box counts %d failed launches, want %d", turn, r.Cut, i+1)
			}
		}
		rig.runner.StartErr = nil
		rig.runner.Prepare = func(context.Context) error { returned(t, provider, store, kept); return nil }
		if _, err := rig.coordinator.Launch(t.Context(), m, nextTurn(t, rig, logbook, "t6", base)); err != nil {
			t.Fatalf("the launch after: %v", err)
		}
		started, said := rig.runner.Started(), meter.said()
		if got := started[len(started)-1].Brief; got != leadWords["Unstartable"] {
			t.Errorf("the next turn was told %q, want that its box was given up", got)
		}
		if got := said[len(said)-1]; got != "fresh/"+string(executorkeep.BoxUnstartable) {
			t.Errorf("the next turn's box was counted %q", got)
		}
		if r, _ := store.record(kept.Box); r.Gone != executorkeep.BoxUnstartable ||
			!slices.Contains(provider.KilledIDs(), kept.Box) || rig.get("t6").SandboxID == kept.Box {
			t.Errorf("a job runs in %s, and the kept box is recorded as %+v, killed %v; want it gone as %q",
				rig.get("t6").SandboxID, r, provider.KilledIDs(), executorkeep.BoxUnstartable)
		}
	})
}

// A BOX THAT COULD NOT BE CLEARED WAITS WITH ITS SET, which the next take scrubs before it
// hands the box anything, and with its launch counted whatever failed it.
//
// Mutation: take the set off a box that was not cleared, or its count.
func TestABoxNotClearedWaitsWithWhatItWasHanded(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
		kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
		ctx, cut := context.WithCancel(t.Context())
		defer cut()
		rig.runner.Prepare = func(ctx context.Context) error { cut(); return ctx.Err() }
		provider.onKeep = func(context.Context) error { return errors.New("a file would not open") }
		if _, err := rig.coordinator.Launch(ctx, m, nextTurn(t, rig, logbook, "t3", base)); err == nil {
			t.Fatal("the launch did not fail")
		}
		r := returned(t, provider, store, kept)
		if got := heldOnRecord(t, rig, r); !slices.Contains(got, thisLaunchs) || r.Cut != 1 {
			t.Errorf("the box waits holding %q with %d launches counted, want the failed launch's set and 1", got, r.Cut)
		}
		rig.runner.Prepare, provider.onKeep = nil, nil
		if _, err := rig.coordinator.Launch(t.Context(), m, nextTurn(t, rig, logbook, "t4", base)); err != nil {
			t.Fatalf("the next turn's launch: %v", err)
		}
		if got := rig.get("t4").SandboxID; got != kept.Box || !slices.Contains(provider.scrubbed, thisLaunchs) {
			t.Errorf("the next turn went on in %s, scrubbed of %q; want its box, scrubbed of the failed launch's set", got,
				provider.scrubbed)
		}
	})
}

// A BOX WHOSE SCRUB GOT NO ANSWER AT A TAKE WAITS AGAIN, the work in it and the launch not
// counted: nothing was said of the box. In either kind of cell, and whether the turn took
// it before or not.
//
// Mutation: drop the box at any error of the scrub.
func TestABoxWhoseScrubGotNoAnswerWaitsAgain(t *testing.T) {
	t.Parallel()
	for name, homeOnly := range map[string]bool{"on a node's disk": false, "a cell that keeps the home": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				own := newKeptStore()
				rig, logbook, provider, store, _, m := keepingNodeOf(t, 32<<30, func(p *keepingProvider) Provider {
					if homeOnly {
						return &homeOnlyCell{&selfRecordingProvider{keepingProvider: p, own: own}}
					}
					return p
				})
				if homeOnly {
					store = own
				}
				kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
				req := nextTurn(t, rig, logbook, "t3", base) // ITS LEAD READ before the other launch's take
				takenBefore(t, rig, store, kept, "t3", deadLaunchs)
				provider.scrubErr = Because(WhyProviderUnavailable, errors.New("the cell is away"))
				if _, err := rig.coordinator.Launch(t.Context(), m, req); err == nil {
					t.Fatal("the launch went on")
				}
				if r := returned(t, provider, store, kept); r.Cut != 1 {
					t.Errorf("%d launches are counted, want the unfinished one alone", r.Cut)
				}
			})
		})
	}
}

// A BOX NO LAUNCH MAY GO ON IN IS NOT GIVEN BACK but deleted, and its conversation's next
// turn is told it was lost: waiting, it would only be refused at that turn's take.
//
// Mutation: have it wait as a box cleared in part does.
func TestAMarkedBoxIsDeletedNotGivenBack(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, meter, m := keepingNode(t, 32<<30)
		kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
		req := nextTurn(t, rig, logbook, "t4", base)
		provider.onKeep = func(context.Context) error { return fmt.Errorf("%w: box %s", errMarkedBox, kept.Box) }
		rig.runner.StartErr = errJobNotStarted
		if _, err := rig.coordinator.Launch(t.Context(), m, nextTurn(t, rig, logbook, "t3", base)); err == nil {
			t.Fatal("the launch did not fail")
		}
		synctest.Wait()
		if r, _ := store.record(kept.Box); r.Gone != executorkeep.BoxFailed || !slices.Contains(provider.KilledIDs(), kept.Box) {
			t.Errorf("the box is recorded as %+v, killed %v; want it deleted as failed", r, provider.KilledIDs())
		}
		rig.runner.StartErr, provider.onKeep = nil, nil
		startsAnew(t, rig, m, req, kept, meter, executorkeep.BoxFailed)
	})
}

// A BOX THE REVERT REFUSES IS NOT GIVEN BACK but deleted, as a take of it would: waiting,
// it would cost its conversation's next turn a take to learn the same.
//
// Mutation: have it wait as a box cleared in part does.
func TestABoxTheRevertRefusesIsDeletedNotGivenBack(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, meter, _ := keepingNode(t, 32<<30)
		reverter, m := reverting(t, rig, provider, true)
		kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
		req := nextTurn(t, rig, logbook, "t4", base)
		rig.runner.Prepare = func(context.Context) error {
			reverter.mu.Lock()
			defer reverter.mu.Unlock()
			reverter.unknown = kept.MemoryLaunch // since the take, which it passed
			return errJobNotStarted
		}
		if _, err := rig.coordinator.Launch(t.Context(), m, nextTurn(t, rig, logbook, "t3", base)); err == nil {
			t.Fatal("the launch did not fail")
		}
		synctest.Wait()
		if r, _ := store.record(kept.Box); r.Gone != executorkeep.BoxSetupUnknown || !slices.Contains(provider.KilledIDs(), kept.Box) {
			t.Errorf("the box is recorded as %+v, killed %v; want it deleted as one whose setup is unknown", r, provider.KilledIDs())
		}
		rig.runner.Prepare = nil
		startsAnew(t, rig, m, req, kept, meter, executorkeep.BoxSetupUnknown)
	})
}

// A BOX WHOSE SET DOES NOT OPEN IS NOT GIVEN BACK but deleted, and its conversation's next
// turn is told it was lost: nobody could tell what its home still holds.
//
// Mutations, each red: give it back with nothing scrubbed; delete it with no word of why.
func TestABoxWhoseSetDoesNotOpenIsDeletedAndTold(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, meter, m := keepingNode(t, 32<<30)
		kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
		req := nextTurn(t, rig, logbook, "t4", base)
		if lost, err := store.Take(t.Context(), kept, "t3", boxSealed(t, rig, "box-other", deadLaunchs)); err != nil || lost != "" {
			t.Fatalf("Take = %q, %v", lost, err)
		}
		rig.coordinator.WatchKept(t.Context())
		synctest.Wait()
		if r, _ := store.record(kept.Box); r.Gone != executorkeep.BoxFailed || !slices.Contains(provider.KilledIDs(), kept.Box) {
			t.Errorf("the box is recorded as %+v, killed %v; want it deleted as failed", r, provider.KilledIDs())
		}
		startsAnew(t, rig, m, req, kept, meter, executorkeep.BoxFailed)
	})
}

// A TURN'S OPENING WAITS FOR A BOX THIS NODE IS GIVING BACK, which it knows without the row
// of the launch that failed.
//
// Mutation: read the box without a look at what is being given back.
func TestATurnsOpeningWaitsForABoxBeingGivenBack(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, _, _, m := keepingNode(t, 32<<30)
		_, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
		clearing := make(chan struct{})
		provider.onKeep = func(context.Context) error { <-clearing; return nil }
		rig.runner.StartErr = errJobNotStarted
		if _, err := rig.coordinator.Launch(t.Context(), m, nextTurn(t, rig, logbook, "t3", base)); err == nil {
			t.Fatal("the launch did not fail")
		}
		rig.coordinator.pending = rowUnread{rig.coordinator.pending, "t3"}
		read := make(chan KeptBox, 1)
		go func() {
			r, _, err := rig.coordinator.KeptBoxOf(t.Context(), "t2", "node-a", HomeReader{})
			if err != nil {
				t.Errorf("KeptBoxOf: %v", err)
			}
			read <- r
		}()
		synctest.Wait()
		close(clearing)
		if r := <-read; !r.waiting() {
			t.Errorf("the opening reads %+v, want the box given back", r)
		}
	})
}

// A LAUNCH THAT WAITED FOR ITS BOX TAKES IT AS WHAT HELD IT LEFT IT: given back meanwhile it
// is this launch's, scrubbed of the set its record names by then; taken by another turn, or
// its record gone, the launch says so and starts in a new box.
//
// Mutation: take the box by the record read before the wait.
func TestALaunchTakesItsBoxAsItStandsOnceItIsLetGo(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		meanwhile func(t *testing.T, rig *coordRig, store *keptStore, read KeptBox)
		counted   string
	}{
		"given back": {counted: "in_place/", meanwhile: func(t *testing.T, rig *coordRig, store *keptStore, read KeptBox) {
			back := read
			back.TakenBy, back.Handed = "", boxSealed(t, rig, read.Box, "sk-named-since")
			if err := store.Return(t.Context(), read, back); err != nil {
				t.Fatal(err)
			}
		}},
		"taken by another turn": {counted: "fresh/taken", meanwhile: func(t *testing.T, _ *coordRig, store *keptStore, read KeptBox) {
			read.TakenBy = "t9"
			if err := store.Keep(t.Context(), read); err != nil {
				t.Fatal(err)
			}
		}},
		"its record gone": {counted: "fresh/not_kept", meanwhile: func(t *testing.T, _ *coordRig, store *keptStore, read KeptBox) {
			if err := store.Forget(t.Context(), read); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, meter, m := keepingNode(t, 32<<30)
				kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
				req := nextTurn(t, rig, logbook, "t3", base) // ITS LEAD READ before the other launch's take
				takenBefore(t, rig, store, kept, "t3", deadLaunchs)
				release, free := rig.coordinator.boxClaims.try(kept.Box, "a case")
				if !free {
					t.Fatal("the premise: something holds the box already")
				}
				done := make(chan error, 1)
				go func() {
					_, err := rig.coordinator.Launch(t.Context(), m, req)
					done <- err
				}()
				synctest.Wait()
				if len(done) != 0 || len(provider.scrubbed) != 0 {
					t.Fatal("the premise: the launch did not wait for the box")
				}
				tc.meanwhile(t, rig, store, recordedNow(t, store, kept.Box))
				release()
				if err := <-done; err != nil {
					t.Fatalf("Launch: %v", err)
				}
				in, want := rig.get("t3").SandboxID == kept.Box, tc.counted == "in_place/"
				if got := meter.said(); in != want || got[len(got)-1] != tc.counted {
					t.Errorf("the turn is in its box: %v, counted %v; want %v, %s", in, got, want, tc.counted)
				}
				if want && !slices.Equal(provider.scrubbed, []string{"sk-named-since"}) {
					t.Errorf("the box was scrubbed of %q, want what its record named at the take", provider.scrubbed)
				}
			})
		})
	}
}

// WHAT A SCRUB AT A TAKE REMOVED IS TOLD TO THE NEXT TURN, the taker's lead having been
// written before it: with what the box's keep removed where the launch gives it back, and
// where the job ran, with what the taker's own keep removes, and nothing told before.
//
// Mutations, each red: leave the paths off the record; leave them off the keep's; tell what
// the taker was told again.
func TestWhatAScrubAtATakeRemovedIsToldToTheNextTurn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		fails bool
		want  []string
	}{
		"its launch fails": {fails: true, want: []string{"told.env", "scrubbed.env"}},
		"its job runs":     {want: []string{"scrubbed.env", "kept.env"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
				provider.removed = []string{"told.env"}
				kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
				req := nextTurn(t, rig, logbook, "t3", base) // ITS LEAD READ before the other launch's take
				takenBefore(t, rig, store, kept, "t3", deadLaunchs)
				provider.removed, provider.scrubs = nil, []string{"scrubbed.env"}
				if tc.fails {
					rig.runner.Prepare = func(context.Context) error { return errJobNotStarted }
				} else {
					provider.removed = []string{"kept.env"}
				}
				_, err := rig.coordinator.Launch(t.Context(), m, req)
				if (err != nil) != tc.fails {
					t.Fatalf("Launch = %v", err)
				}
				if tc.fails {
					returned(t, provider, store, kept)
				} else if !keeps(t, rig.coordinator, settled(rig, "t3")) {
					t.Fatal("the box was not kept")
				}
				if r := recordedNow(t, store, kept.Box); !slices.Equal(r.Removed, tc.want) {
					t.Errorf("the next turn is told %q were removed, want %q", r.Removed, tc.want)
				}
			})
		})
	}
}

// A BOX WHOSE TAKER'S ENGINE DIED IN THE LAUNCH IS GIVEN BACK BY THE NODE'S NEXT PASS,
// scrubbed of what its record says it was handed, the launch counted.
//
// Mutation: reclaim it as a box whose taker ended with it.
func TestABoxLeftInALaunchIsGivenBackByTheNodesPass(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
		kept, _ := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
		takenBefore(t, rig, store, kept, "t3", deadLaunchs)
		rig.coordinator.WatchKept(t.Context())
		r := returned(t, provider, store, kept)
		if got, _ := provider.keptOf(kept.Box); r.Handed != "" || r.Cut != 1 || !slices.Contains(got, deadLaunchs) {
			t.Errorf("the box waits as %+v, scrubbed of %q; want it scrubbed of the dead launch's set, 1 counted", r, got)
		}
	})
}

// A RUN THAT ENDS WITH NO JOB STARTED IN THE BOX IT TOOK DOES NOT TAKE THE BOX WITH IT,
// where its engine died after its row named the box; one whose job started does.
//
// Mutations: leave the box to the ending's reclaim; give back a box a job ran in; leave it
// for another box's record that does not read.
func TestARunEndedBeforeItsJobStartedLeavesItsConversationsBox(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		started bool
		stop    *RunStop
		unread  string // a box whose record does not read
		cut     int
	}{
		"nothing says why no job started": {cut: 1},
		"another box's record is unread":  {unread: "box-of-another", cut: 1},
		"a person stopped it":             {stop: &RunStop{By: "jane"}},
		"its job started":                 {started: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
				kept, _ := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
				takenBefore(t, rig, store, kept, "t3", deadLaunchs)
				run := PendingRun{TurnID: "t3", Stop: tc.stop, Base: &ConversationBase{}, SandboxID: kept.Box, Placement: string(Direct),
					LaunchNode: "node-a"}
				run.Launch.Started = tc.started
				store.unread = tc.unread
				if gave := rig.coordinator.returnsUnstarted(t.Context(), run); gave == tc.started {
					t.Fatalf("the ending gives the box back: %v", gave)
				}
				if !tc.started {
					if r := returned(t, provider, store, kept); r.Cut != tc.cut {
						t.Errorf("the box waits with %d failed launches counted, want %d", r.Cut, tc.cut)
					}
				}
			})
		})
	}
}

// THE NEXT LAUNCH WAITS FOR ITS BOX WHILE IT IS GIVEN BACK, rather than start elsewhere.
//
// Mutation: launch without the wait.
func TestALaunchWaitsForItsBoxToBeGivenBack(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, _, _, m := keepingNode(t, 32<<30)
		kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
		next := nextTurn(t, rig, logbook, "t4", base)
		clearing := make(chan struct{})
		provider.onKeep = func(context.Context) error { <-clearing; return nil }
		rig.runner.StartErr = errJobNotStarted
		if _, err := rig.coordinator.Launch(t.Context(), m, nextTurn(t, rig, logbook, "t3", base)); err == nil {
			t.Fatal("the launch did not fail")
		}
		synctest.Wait()
		rig.runner.StartErr = nil
		done := make(chan error, 1)
		go func() {
			_, err := rig.coordinator.Launch(t.Context(), m, next)
			done <- err
		}()
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("the launch did not wait for its box: %v, in %s", err, rig.get("t4").SandboxID)
		default:
		}
		close(clearing)
		if err := <-done; err != nil {
			t.Fatalf("the launch once its box was back: %v", err)
		}
		if got := rig.get("t4").SandboxID; got != kept.Box {
			t.Errorf("the launch went on in %s, want its box %s", got, kept.Box)
		}
	})
}

// A BOX GIVEN BACK NAMES THE MEMORY RECORD IT HOLDS: the failed launch's where that one had
// replaced the last job's, else the last job's.
//
// Mutation: keep the last job's whichever the box holds, or take the failed launch's unread.
func TestABoxGivenBackNamesTheMemoryRecordItHolds(t *testing.T) {
	t.Parallel()
	for name, replaced := range map[string]bool{"the last job's": false, "the failed launch's": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, _ := keepingNode(t, 32<<30)
				reverter, m := reverting(t, rig, provider, true)
				kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
				want := kept.MemoryLaunch
				rig.runner.StartErr = errJobNotStarted
				if replaced {
					want = FakeMemoryLaunch("cmd-2")
					rig.runner.StartErr, rig.runner.ProcessErr = nil, errJobNotStarted
					rig.runner.Begun = func(context.Context) {
						reverter.mu.Lock()
						reverter.unknown = kept.MemoryLaunch
						reverter.mu.Unlock()
					}
				}
				if _, err := rig.coordinator.Launch(t.Context(), m, nextTurn(t, rig, logbook, "t3", base)); err == nil {
					t.Fatal("the launch did not fail")
				}
				if r := returned(t, provider, store, kept); r.MemoryLaunch != want || r.MemoryNext != "" {
					t.Errorf("the box names %q and next %q, want %q alone", r.MemoryLaunch, r.MemoryNext, want)
				}
			})
		})
	}
}

// A RUN ENDED WHILE ITS CELL'S RECORDS DO NOT READ LEAVES THE BOX IT NAMES to the next
// pass, neither given back nor reclaimed.
//
// Mutation: read no answer as a box its conversation did not leave.
func TestABoxWhoseRecordsDoNotReadIsLeftForTheNextPass(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, store, _, m := keepingNode(t, 32<<30)
		kept, _ := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
		takenBefore(t, rig, store, kept, "t3", deadLaunchs)
		store.listErr = errors.New("the disk is away")
		left := rig.coordinator.returnsUnstarted(t.Context(), PendingRun{TurnID: "t3", Base: &ConversationBase{},
			SandboxID: kept.Box, Placement: string(Direct), LaunchNode: "node-a"})
		synctest.Wait()
		if r, _ := store.record(kept.Box); !left || r.TakenBy != "t3" {
			t.Errorf("the ending leaves the box alone: %v, its record %+v; want it as it was", left, r)
		}
	})
}

// A TURN THAT COMES BEFORE ANY PASS HAS ITS BOX ALL THE SAME: where the engine died in the
// launch that took it, the box is given back as the next turn asks for it, so the turn is
// told of that box and goes on in it.
//
// Mutation: read the record without settling it first, and the turn starts in a new box.
func TestATurnAfterADeadLaunchGoesOnInItsBox(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
		kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
		takenBefore(t, rig, store, kept, "t3", deadLaunchs)
		if _, err := rig.coordinator.Launch(t.Context(), m, nextTurn(t, rig, logbook, "t4", base)); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		started := rig.runner.Started()
		if got := rig.get("t4").SandboxID; got != kept.Box || started[len(started)-1].Brief != leadWords["Brief"] {
			t.Errorf("the turn went on in %s, told %q; want its box %s", got, started[len(started)-1].Brief, kept.Box)
		}
		if got, _ := provider.keptOf(kept.Box); !slices.Contains(got, deadLaunchs) {
			t.Errorf("the box was scrubbed of %q, want what the dead launch handed it", got)
		}
	})
}

// A JOB'S ROW CORRECTS ITS BOX'S RECORD, where the write that says it started failed: the
// home a job ran in is its turn's to end, not its conversation's.
//
// Mutation: leave the record as it stands.
func TestARunsRowSaysItsJobStartedWhereTheRecordDoesNot(t *testing.T) {
	t.Parallel()
	for name, started := range map[string]bool{"its job started": true, "none did": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				own := newKeptStore()
				rig, logbook, _, _, _, m := keepingNodeOf(t, 32<<30, func(p *keepingProvider) Provider {
					return &homeOnlyCell{&selfRecordingProvider{keepingProvider: p, own: own}}
				})
				kept, _ := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
				takenBefore(t, rig, own, kept, "t3", deadLaunchs)
				run := PendingRun{TurnID: "t3", Base: &ConversationBase{}, SandboxID: kept.Box, Placement: string(Direct)}
				run.Launch.Started = started
				rig.coordinator.recordStarted(t.Context(), run)
				if r, _ := own.record(kept.Box); r.unstarted() == started {
					t.Errorf("the record reads as no job started: %v, the row as started: %v", r.unstarted(), started)
				}
			})
		})
	}
}

// A BOX IS GIVEN BACK ONLY AS ITS RECORD WAS READ, on the node's disk too: one its turn's
// relaunch took again meanwhile, or added to the set of, stays taken.
//
// Mutation: write the record whoever took it since.
func TestABoxTakenAgainAsItIsGivenBackStaysTaken(t *testing.T) {
	t.Parallel()
	everyHostRecord(t, func(t *testing.T, reopen func() NodeKeptBoxes) {
		store := reopen()
		kept := keptRecord("box-1", "t1", time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC))
		if err := store.Keep(t.Context(), kept); err != nil {
			t.Fatal(err)
		}
		taken := func(read KeptBox) KeptBox {
			if lost, err := store.Take(t.Context(), read, "t2", "sealed"); err != nil || lost != "" {
				t.Fatalf("Take = %q, %v", lost, err)
			}
			records, err := reopen().List(t.Context())
			if err != nil || len(records) != 1 {
				t.Fatalf("List = %+v, %v", records, err)
			}
			return records[0]
		}
		first := taken(kept)
		again := taken(first)
		started := func(r *KeptBox) { r.Handed, r.Cut = "set", 0 }
		if err := store.Change(t.Context(), first, started); !errors.Is(err, errNotTaken) {
			t.Errorf("Change over a relaunch's take = %v, want it refused", err)
		}
		back := first
		back.TakenBy, back.Handed = "", ""
		if err := store.Return(t.Context(), first, back); !errors.Is(err, errNotTaken) {
			t.Errorf("Return over a relaunch's take = %v, want it refused", err)
		}
		back = again
		back.TakenBy, back.Handed = "", ""
		if err := store.Return(t.Context(), again, back); err != nil {
			t.Fatalf("Return: %v", err)
		}
		if records, err := reopen().List(t.Context()); err != nil || !records[0].waiting() || records[0].Cut != 2 {
			t.Errorf("the record is %+v, %v; want it waiting, both takes counted", records, err)
		}
		// WRITTEN THOUGH ITS ANSWER WAS LOST: asked again, the same write is no refusal.
		third := taken(recordedNow(t, store, "box-1"))
		for range 2 {
			if err := store.Change(t.Context(), third, started); err != nil {
				t.Errorf("Change, asked again: %v", err)
			}
		}
		// ITS JOB RUNS THERE: a launch that read the record before that takes no box, though
		// the set is the one it read.
		read := recordedNow(t, store, "box-1")
		read.Cut = 1
		if lost, err := store.Take(t.Context(), read, "t2", "sealed late"); err != nil || lost == "" {
			t.Errorf("a take by the record of before the job started = %q, %v; want it lost", lost, err)
		}
	})
}

// THE HOST'S SWEEP LEAVES A BOX WHOSE RECORD SAYS IT IS ITS CONVERSATION'S, though the box's
// own files name the launch that failed in it: waiting, or taken with no job started. One a
// job ran in, or that is gone, is the sweep's, and a record that does not read is no answer.
//
// Mutations, each red: spare a box only under the turn it was kept from; spare a taken box
// whatever ran in it; read no answer as a box nobody left.
func TestTheHostsSweepLeavesABoxItsRecordSaysIsItsConversations(t *testing.T) {
	t.Parallel()
	unread := errors.New("the disk is away")
	for name, tc := range map[string]struct {
		change func(*KeptBox)
		listed error
		held   bool
	}{
		"taken, no job started": {change: func(*KeptBox) {}, held: true},
		"given back":            {change: func(r *KeptBox) { r.TakenBy = "" }, held: true},
		"a job started in it":   {change: func(r *KeptBox) { r.Cut = 0 }},
		"gone":                  {change: func(r *KeptBox) { r.Gone = executorkeep.BoxFailed }},
		"its record unread":     {change: func(*KeptBox) {}, listed: unread},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, _, store, _, m := keepingNode(t, 32<<30)
				kept, _ := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
				takenBefore(t, rig, store, kept, "t3", deadLaunchs)
				if err := store.Change(t.Context(), recordedNow(t, store, kept.Box), tc.change); err != nil {
					t.Fatal(err)
				}
				store.listErr = tc.listed
				held, err := rig.coordinator.KeepsBox(t.Context(), m,
					HostBox{SandboxID: kept.Box, TurnID: "t3", Placement: Direct}, PendingRun{})
				if held != tc.held || !errors.Is(err, tc.listed) {
					t.Errorf("the sweep is told %v, %v; want %v, %v", held, err, tc.held, tc.listed)
				}
			})
		})
	}
}

// rowUnread is a coordination store that does not answer for one turn's row.
type rowUnread struct {
	PendingStore
	turn string
}

func (s rowUnread) Get(ctx context.Context, turn string) (PendingRun, bool, error) {
	if turn == s.turn {
		return PendingRun{}, false, errRefusedCall
	}
	return s.PendingStore.Get(ctx, turn)
}

// A NEXT TURN HAS A BOX GIVEN BACK ONLY FROM A LAUNCH THAT IS NO MORE, judged as the node's
// pass judges it: one at work on another node, or whose row does not read, keeps the box, and
// the turn is told it was taken. One that could not be cleared waits with its set, counted.
//
// Mutations, each red: judge the taker by the record alone; take an unread row for none.
func TestANextTurnHasABoxGivenBackOnlyFromADeadLaunch(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		taker  func(t *testing.T, rig *coordRig, provider *keepingProvider)
		back   bool
		sealed bool
	}{
		"dead": {taker: func(*testing.T, *coordRig, *keepingProvider) {}, back: true},
		"dead, its box not cleared": {taker: func(_ *testing.T, _ *coordRig, provider *keepingProvider) {
			provider.onKeep = func(context.Context) error { return errors.New("a file would not open") }
		}, back: true, sealed: true},
		"launching on another node": {taker: func(t *testing.T, rig *coordRig, _ *keepingProvider) {
			if _, err := rig.pending.BeginLaunch(t.Context(), PendingRun{TurnID: "t3", AgentHandle: "swe", AgentID: sweID,
				Role: "SWE", Harness: "claude-code", CreatedAt: rig.now, LaunchNode: "node-b"}, rigLease); err != nil {
				t.Fatalf("BeginLaunch: %v", err)
			}
		}, sealed: true},
		"its row unread": {taker: func(_ *testing.T, rig *coordRig, _ *keepingProvider) {
			rig.coordinator.pending = rowUnread{rig.coordinator.pending, "t3"}
		}, sealed: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
				kept, _ := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
				takenBefore(t, rig, store, kept, "t3", deadLaunchs)
				tc.taker(t, rig, provider)
				r, found, err := rig.coordinator.KeptBoxOf(t.Context(), "t2", "node-a", HomeReader{})
				if err != nil || !found || r.waiting() != tc.back || !tc.back && r.TakenBy != "t3" {
					t.Fatalf("the next turn reads %+v, %v, %v; want it given back: %v", r, found, err, tc.back)
				}
				if left, _ := store.record(kept.Box); left.Handed != "" != tc.sealed || left.Cut != 1 {
					t.Errorf("the record is %+v; want its set kept: %v, 1 counted", left, tc.sealed)
				}
			})
		})
	}
}
