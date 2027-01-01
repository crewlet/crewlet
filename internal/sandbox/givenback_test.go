package sandbox

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// awayFor is a store whose decided endings, or collected stops, fail while away is set.
type awayFor struct {
	PendingStore
	endings, stops atomic.Bool
}

func (s *awayFor) DecideEnding(ctx context.Context, id string, d Decision) (PendingRun, bool, error) {
	if s.endings.Load() {
		return PendingRun{}, false, errRefusedCall
	}
	return s.PendingStore.DecideEnding(ctx, id, d)
}

func (s *awayFor) CollectStop(ctx context.Context, id string, c StopCollection) (PendingRun, bool, error) {
	if s.stops.Load() {
		return PendingRun{}, false, errRefusedCall
	}
	return s.PendingStore.CollectStop(ctx, id, c)
}

// AN ENDING FINISHED AFTER ITS BOX WAS GIVEN BACK LEAVES THE BOX: the row still names it,
// and it is the conversation's next turn's by then, which goes on in it.
//
// Mutation: look for the box's record by the turn that took it alone.
func TestAnEndingFinishedAfterTheGiveBackLeavesTheBox(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		before func(t *testing.T, rig *coordRig, away *awayFor)
		finish func(t *testing.T, rig *coordRig, m *Manager, away *awayFor)
	}{
		"a person's stop, its collection failing once": {
			before: func(t *testing.T, rig *coordRig, away *awayFor) {
				away.stops.Store(true)
				rig.runner.Begun = func(ctx context.Context) {
					if err := rig.coordinator.StopSeat(ctx, "swe", RunStop{By: "founder"}); err != nil {
						t.Logf("the stop is kept for its retry: %v", err)
					}
				}
			},
			finish: func(_ *testing.T, rig *coordRig, _ *Manager, away *awayFor) {
				away.stops.Store(false)
				rig.fireRetries()
			},
		},
		"the store away as it failed, then an engine restart": {
			before: func(_ *testing.T, _ *coordRig, away *awayFor) { away.endings.Store(true) },
			finish: func(t *testing.T, rig *coordRig, m *Manager, away *awayFor) {
				away.endings.Store(false)
				old, next := rig.coordinator, rig.peer(t)
				next.SetManager(m)
				next.node, next.keep, next.kept.heads, next.kept.meter = old.node, old.keep, old.kept.heads, old.kept.meter
				next.sessions, next.restore, next.beginBudget = old.sessions, old.restore, old.beginBudget
				old.Stop()
				rig.coordinator = next
				if err := rig.recoverSeat(t.Context(), "node-a:2", rigLease.Epoch+1); err != nil {
					t.Fatalf("the seat's recovery: %v", err)
				}
				rig.fireRetries() // the run holds its conversation until its end is recorded
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
				kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
				away := &awayFor{PendingStore: rig.coordinator.pending}
				rig.coordinator.pending = away
				tc.before(t, rig, away)
				rig.runner.ProcessErr = errJobNotStarted
				if _, err := rig.coordinator.Launch(t.Context(), m, nextTurn(t, rig, logbook, "t3", base)); err == nil {
					t.Fatal("the launch did not fail")
				}
				returned(t, provider, store, kept)
				if _, left, _ := rig.pending.Get(t.Context(), "t3"); !left {
					t.Fatal("the premise: the ending was finished before the box was given back")
				}
				tc.finish(t, rig, m, away)
				returned(t, provider, store, kept)
				rig.runner.ProcessErr, rig.runner.Begun = nil, nil
				if _, err := rig.coordinator.Launch(t.Context(), m, nextTurn(t, rig, logbook, "t4", base)); err != nil {
					t.Fatalf("the next turn's launch: %v", err)
				}
				if got := rig.get("t4").SandboxID; got != kept.Box {
					t.Errorf("the next turn runs in %s, want its box %s", got, kept.Box)
				}
			})
		})
	}
}

// AN ENDING GIVES BACK THE BOX ITS ROW NAMES: a turn whose take came to nothing runs in
// another box, which its failed launch does not leave to anybody, while the box it took
// waits for its own clearing.
//
// Mutation: take any record the turn took for the box its row names.
func TestAnEndingGivesBackOnlyTheBoxItsRowNames(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
		kept, _ := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
		takenBefore(t, rig, store, kept, "t3", deadLaunchs)
		other, err := provider.Create(t.Context(), Spec{TurnID: "t3", Placement: Direct})
		if err != nil {
			t.Fatal(err)
		}
		gave := rig.coordinator.returnsUnstarted(t.Context(), PendingRun{TurnID: "t3", Base: &ConversationBase{},
			SandboxID: other.ID(), Placement: string(Direct), LaunchNode: "node-a"})
		synctest.Wait()
		if r, _ := store.record(kept.Box); gave || r.TakenBy != "t3" || r.Handed == "" {
			t.Errorf("the ending leaves box %s alone: %v, and %s is recorded as %+v; want it reclaimed, and the "+
				"other as it was", other.ID(), gave, kept.Box, r)
		}
	})
}

// A HOME THAT ANSWERS THAT IT CANNOT BE CLEARED IS NOT TRIED FOR EVER: each such launch
// counts, and at the bound the turn starts in a new box beside it. One whose cell
// did not answer counts nothing.
//
// Mutations: count no launch that failed to clear the home; count one that heard nothing.
func TestAHomeThatCannotBeClearedIsGivenUp(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		scrub error
		cuts  []int
	}{
		"the scan fails":           {scrub: errors.New("exit 1: a file would not open"), cuts: []int{2}},
		"the cell does not answer": {scrub: Because(WhyProviderUnavailable, errRefusedCall), cuts: []int{1, 1, 1, 1}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				own := newKeptStore()
				rig, logbook, provider, _, meter, m := keepingNodeOf(t, 32<<30, func(p *keepingProvider) Provider {
					return &homeOnlyCell{&selfRecordingProvider{keepingProvider: p, own: own}}
				})
				kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
				waitsUncleared(t, rig, own, kept)
				provider.scrubErr = tc.scrub
				turns := []string{"t4", "t5", "t6", "t7"}
				for i, cut := range tc.cuts {
					if _, err := rig.coordinator.Launch(t.Context(), m, nextTurn(t, rig, logbook, turns[i], base)); err == nil {
						t.Fatalf("launch %d went on in a home that was not cleared", i+1)
					}
					if r := returned(t, provider, own, kept); r.Cut != cut || r.Handed == "" {
						t.Errorf("after launch %d the home waits with %d counted, its set there: %v; want %d", i+1, r.Cut,
							r.Handed != "", cut)
					}
				}
				if len(tc.cuts) == 1 {
					startsAnew(t, rig, m, nextTurn(t, rig, logbook, turns[1], base), kept, meter, executorkeep.BoxUnstartable)
				}
			})
		})
	}
}

// waitsUncleared has kept's box wait with the set a dead launch handed it, one counted, as
// a give-back that could not clear it leaves it.
func waitsUncleared(t *testing.T, rig *coordRig, store *keptStore, kept KeptBox) {
	t.Helper()
	takenBefore(t, rig, store, kept, "t3", deadLaunchs)
	r, _ := store.record(kept.Box)
	back := r
	back.TakenBy = ""
	if err := store.Return(t.Context(), r, back); err != nil {
		t.Fatal(err)
	}
}

// A TURN WHOSE SEAT MOVED HAS ITS BOX ALL THE SAME: the node that keeps it clears it as it
// would for a turn of its own, then seals it for the turn that asks, whoever took it
// before, and whether that launch died, waits uncleared or still gives it back.
//
// Mutation: answer that a turn took the box, or that it was not cleared.
func TestABoxAFailedLaunchTookIsGivenBackForATurnElsewhere(t *testing.T) {
	t.Parallel()
	for name, left := range map[string]func(t *testing.T, rig *coordRig, store *keptStore, kept KeptBox, asker string){
		"its launch died": func(t *testing.T, rig *coordRig, store *keptStore, kept KeptBox, _ string) {
			takenBefore(t, rig, store, kept, "t3", deadLaunchs)
		},
		"an earlier launch of the asking turn died": func(t *testing.T, rig *coordRig, store *keptStore, kept KeptBox, asker string) {
			takenBefore(t, rig, store, kept, asker, deadLaunchs)
			if _, err := rig.pending.BeginLaunch(t.Context(), PendingRun{TurnID: asker, AgentHandle: "swe",
				LaunchNode: "node-b"}, rigLease); err != nil {
				t.Fatalf("the asking turn's launch: %v", err)
			}
		},
		"it waits uncleared": func(t *testing.T, rig *coordRig, store *keptStore, kept KeptBox, _ string) {
			waitsUncleared(t, rig, store, kept)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m, _ := sealingNode(t, 32<<30)
				kept := askedBox(t, rig, m, logbook, "t2", "b1")
				ask := askOf(kept, nil)
				left(t, rig, store, kept, ask.Request.Turn)
				replied := asking(t.Context(), t, rig.coordinator, ask)
				if got, _ := provider.keptOf(kept.Box); !slices.Contains(got, deadLaunchs) {
					t.Fatalf("the box was cleared of %q, want what the dead launch handed it", got)
				}
				sealNext(t, rig.coordinator, kept.Box)
				if reply := <-replied; reply.Code != BoxArchiveSealed {
					t.Errorf("the ask was answered %+v, want the box sealed", reply)
				}
			})
		})
	}
}

// A BOX STILL BEING GIVEN BACK AS AN ASK'S WAIT RUNS OUT IS SAID TO BE, so that the turn
// asks again; asked once it is, it is sealed.
//
// Mutation: answer busy, which the asker does not ask again after.
func TestAnAskThatOutlastsAGiveBackIsToldToAskAgain(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, _, m, _ := sealingNode(t, 32<<30)
		kept := askedBox(t, rig, m, logbook, "t2", "b1")
		cleared := make(chan struct{})
		provider.onKeep = func(context.Context) error { <-cleared; return nil }
		takenBefore(t, rig, store, kept, "t3", deadLaunchs)
		if reply := <-asking(t.Context(), t, rig.coordinator, askOf(kept, nil)); reply.Code != BoxArchiveReturning {
			t.Fatalf("the ask was answered %+v, want the box said to be given back", reply)
		}
		close(cleared)
		returned(t, provider.keepingProvider, store, kept)
		again := asking(t.Context(), t, rig.coordinator, askOf(kept, nil))
		sealNext(t, rig.coordinator, kept.Box)
		if reply := <-again; reply.Code != BoxArchiveSealed {
			t.Errorf("asked again it was answered %+v, want the box sealed", reply)
		}
	})
}

// AN ASK OF ANOTHER NODE ENDS WITH ITS LAUNCH: a moved seat or a drain ends the wait, and the
// launch is told it is over, not that its box could not be had.
//
// Mutation: ask under the turn's own context alone.
func TestAnAskOfAnotherNodeEndsWithItsLaunch(t *testing.T) {
	t.Parallel()
	for name, drains := range map[string]error{"the node drains": errors.New("draining"), "it goes on": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, _, _, _, _, _ := keepingNode(t, 32<<30)
				held, handed, ended := &HeldWait{}, false, false
				err := rig.coordinator.WhileAsking(t.Context(), HomeReader{Held: held, Fence: func() error { return nil },
					Draining: func() error { return drains }}, func(ctx context.Context, w *HeldWait) {
					handed = w == held
					select {
					case <-ctx.Done():
						ended = true
					case <-time.After(heldBound):
					}
				})
				var unread *HomeUnread
				if over := errors.As(err, &unread) && unread.Over; over != (drains != nil) || ended != over || !handed {
					t.Errorf("the ask is cut short: %v, then %v, handed the turn's wait: %v; want the launch over: %v", ended, err,
						handed, drains != nil)
				}
			})
		})
	}
}

// A BOX CLEARED IN THE LAST MOMENT WAITS: past the give-back's bound only one that is not
// cleared by then goes, and a box that goes gives the node its room back.
//
// Mutations: ask the bound alone; write the record within the clear's own bound.
func TestABoxClearedPastItsBoundWaits(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		gone executorkeep.BoxLoss
	}{"cleared": {}, "not cleared": {err: errors.New("a file would not open"), gone: executorkeep.BoxFailed}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
				kept, _ := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
				provider.onKeep = func(context.Context) error {
					time.Sleep(returnBound + time.Second)
					return tc.err
				}
				takenBefore(t, rig, store, kept, "t3", deadLaunchs)
				r, _ := store.record(kept.Box)
				rig.coordinator.leftUnfit(kept.Box)
				rig.coordinator.returnTaken(t.Context(), m, r, kept.Box, true)
				r, _ = store.record(kept.Box)
				if r.Gone != tc.gone || r.TakenBy != "" {
					t.Errorf("the box is recorded as %+v, want gone %q", r, tc.gone)
				}
				if tc.gone != "" && rig.coordinator.unfitBox(kept.Box) {
					t.Error("the node still holds what it knew of a box that is gone")
				}
			})
		})
	}
}

// A BOX TO BE DELETED IS OFFERED TO NOBODY AGAIN, WHATEVER ITS KILL COMES TO: its record says
// so before the kill, so neither the watch nor its own turn's relaunch goes on in it, and the
// node's sweep deletes it once it may, by an engine started since too.
//
// Mutations: close the record after the kill; leave the taker on it, whose next turn is not
// told why it went.
func TestABoxWhoseKillIsRefusedIsTheSweeps(t *testing.T) {
	t.Parallel()
	for name, clears := range map[string]func(box string) error{
		"its login stays in it": func(box string) error { return fmt.Errorf("%w: box %s", errMarkedBox, box) },
		"its clear outran its bound": func(string) error {
			time.Sleep(returnBound + time.Second) //fixedwait:simulated the bubble's clock, a scan past its bound
			return errors.New("a file would not open")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, meter, m := keepingNode(t, 32<<30)
				kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
				provider.hosts(kept.Box, "t2")
				var cleared atomic.Int32
				provider.onKeep = func(context.Context) error { cleared.Add(1); return clears(kept.Box) }
				refuses := errors.New("the runtime refuses")
				provider.KillFunc = func(context.Context, string) error { return refuses }
				takenBefore(t, rig, store, kept, "t3", deadLaunchs)
				r, _ := store.record(kept.Box)
				rig.coordinator.returnTaken(t.Context(), m, r, kept.Box, true)
				rig.coordinator.WatchKept(t.Context())
				synctest.Wait()
				if r, _ := store.record(kept.Box); r.Gone != executorkeep.BoxFailed || r.TakenBy != "" || cleared.Load() != 1 {
					t.Fatalf("the box is recorded as %+v, cleared %d times; want it to go, cleared once", r, cleared.Load())
				}
				startsAnew(t, rig, m, nextTurn(t, rig, logbook, "t3", base), kept, meter, executorkeep.BoxFailed)
				rig.suspend("t3") // its launch over, its job in the new box
				sweepAfterRestart(t, rig, m)
				if slices.Contains(provider.KilledIDs(), kept.Box) {
					t.Fatal("the box went though its kill was refused")
				}
				provider.KillFunc = nil
				sweepAfterRestart(t, rig, m)
				if !slices.Contains(provider.KilledIDs(), kept.Box) {
					t.Error("the sweep left a box that is to go")
				}
			})
		})
	}
}

// sweepAfterRestart runs one sweep of the node's boxes for an engine started since, which
// knows of them what is on record alone.
func sweepAfterRestart(t *testing.T, rig *coordRig, m *Manager) {
	t.Helper()
	after := rig.peer(t)
	after.SetManager(m)
	waiter, err := NewWaiter(WaiterOptions{Fleet: fleetOf(nil), Queue: rig.queue, Pending: rig.pending,
		Manager: func() *Manager { return m }, Kept: after,
		Readings: nodeReadings(t, func() *Manager { return m })})
	if err != nil {
		t.Fatalf("NewWaiter: %v", err)
	}
	waiter.sweep(t.Context(), m, nil, "")
}

// A BOX WHOSE RECORD WENT FOR WANT OF SPACE GOES TOO, its engine cut off before the kill: the
// next one's sweep finds it by its run's record, as any box no row names.
//
// Mutation: keep from the sweep a box with no kept record.
func TestABoxCutOffBetweenItsRecordAndItsKillIsTheSweeps(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
		kept, _ := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
		provider.hosts(kept.Box, "t2")
		sweepAfterRestart(t, rig, m)
		store.failKeep = func() (bool, error) { return false, syscall.ENOSPC }
		provider.KillFunc = func(context.Context, string) error { return context.Canceled } // NEVER REACHED THE BOX
		rig.coordinator.dropKept(t.Context(), m, kept, executorkeep.BoxEvicted)
		if _, found := store.record(kept.Box); found || slices.Contains(provider.KilledIDs(), kept.Box) {
			t.Fatalf("the premise: the box is recorded (%v) or gone, killed %v", found, provider.KilledIDs())
		}
		provider.KillFunc = nil
		sweepAfterRestart(t, rig, m)
		if !slices.Contains(provider.KilledIDs(), kept.Box) {
			t.Error("the sweep left a box that nothing records as kept")
		}
	})
}

// NO BOX IS DELETED BEFORE ITS RECORD SAYS SO: a record that cannot be written leaves the box
// whole for a later pass. A full disk takes no tombstone, and deleting is what makes room on
// it, so there the record goes instead, and the box only where it went.
//
// Mutations: kill it whatever the write came to, or the removal; keep a box on a full disk.
func TestNoBoxIsDeletedBeforeItsRecordSaysSo(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		reason  executorkeep.BoxLoss
		write   error
		remove  error
		deleted bool
		stands  bool
	}{
		"a tombstone":          {reason: executorkeep.BoxAged, deleted: true, stands: true},
		"forgotten":            {deleted: true},
		"the write fails":      {reason: executorkeep.BoxAged, write: errRefusedCall, stands: true},
		"a disk without space": {reason: executorkeep.BoxAged, write: fmt.Errorf("staging: %w", syscall.ENOSPC), deleted: true},
		"nor a removal":        {reason: executorkeep.BoxAged, write: syscall.ENOSPC, remove: syscall.EROFS, stands: true},
		"a quota spent":        {reason: executorkeep.BoxAged, write: fmt.Errorf("staging: %w", syscall.EDQUOT), deleted: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
				kept, _ := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
				store.failKeep, store.forgetErr = func() (bool, error) { return false, tc.write }, tc.remove
				killed := false
				provider.KillFunc = func(context.Context, string) error {
					killed = true
					if r, found := store.record(kept.Box); found && r.Gone == "" {
						t.Errorf("the box is deleted while its record offers it: %+v", r)
					}
					return nil
				}
				_, gone := rig.coordinator.dropKept(t.Context(), m, kept, tc.reason)
				r, found := store.record(kept.Box)
				if gone != tc.deleted || killed != tc.deleted || found != tc.stands || !tc.deleted && !reflect.DeepEqual(r, kept) {
					t.Errorf("deleted %v (its kill made: %v), recorded %v as %+v; want deleted %v, recorded %v", gone, killed,
						found, r, tc.deleted, tc.stands)
				}
			})
		})
	}
}

// A BOX THAT LEFT FILES IS OVER, the room it held free: no later kill could do better, and
// nothing continues in it.
//
// Mutation: count one that left files as a refused kill.
func TestABoxGivenBackThatLeavesFilesIsGone(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
		kept, _ := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
		provider.onKeep = func(context.Context) error { return fmt.Errorf("%w: box %s", errMarkedBox, kept.Box) }
		provider.KillErr = fmt.Errorf("%w: another user's", ErrBoxFilesLeft)
		takenBefore(t, rig, store, kept, "t3", deadLaunchs)
		rig.coordinator.leftUnfit(kept.Box)
		rig.coordinator.WatchKept(t.Context())
		synctest.Wait()
		if r, _ := store.record(kept.Box); r.Gone != executorkeep.BoxFailed || rig.coordinator.unfitBox(kept.Box) {
			t.Errorf("the box is recorded as %+v, the node still counting it: %v; want it gone", r, rig.coordinator.unfitBox(kept.Box))
		}
	})
}
