package sandbox

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// watchedStore is a [PendingStore] a case changes one answer of: row, where set,
// answers a run's read in its place, and onNow is called as the runs bucket's
// clock is read.
type watchedStore struct {
	PendingStore
	row   func(turn string) (PendingRun, bool, error)
	onNow func()
}

func (s *watchedStore) Get(ctx context.Context, turn string) (PendingRun, bool, error) {
	if s.row != nil {
		return s.row(turn)
	}
	return s.PendingStore.Get(ctx, turn)
}

func (s *watchedStore) RunsNow(ctx context.Context) (coord.StoreNow[coord.InRuns], error) {
	if s.onNow != nil {
		s.onNow()
	}
	return s.PendingStore.RunsNow(ctx)
}

// A TAKEN BOX ITS TAKER LEFT IS RELEASED BY THE WATCH: a record naming a taker
// whose row is gone, or names another box, holds its box and the budget for
// nobody, so both go. It stays while the taker's launch is under way or its row
// names the box, where its row cannot be read, and where the taker kept the box
// between the watch's two reads.
//
// Mutations: leave every taken record, and the first two hold their boxes for
// good; release whatever the row says, or on an unread one, and a running turn
// loses its box; judge by the record as first listed, and a box just kept goes.
func TestATakenBoxItsTakerLeftIsReleasedByTheWatch(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		row      func(box string) (PendingRun, bool, error)
		keeps    bool
		released bool
	}{
		"its row gone": {released: true, row: func(string) (PendingRun, bool, error) {
			return PendingRun{}, false, nil
		}},
		"its row naming another box": {released: true, row: func(string) (PendingRun, bool, error) {
			return PendingRun{TurnID: "t3", Status: StatusRunning, SandboxID: "box-other"}, true, nil
		}},
		"its launch under way": {row: func(string) (PendingRun, bool, error) {
			return PendingRun{TurnID: "t3", Status: StatusLaunching}, true, nil
		}},
		"its row naming the box": {row: func(box string) (PendingRun, bool, error) {
			return PendingRun{TurnID: "t3", Status: StatusRunning, SandboxID: box}, true, nil
		}},
		"its row unread": {row: func(string) (PendingRun, bool, error) {
			return PendingRun{}, false, errRefusedCall
		}},
		"kept by it meanwhile": {keeps: true, row: func(string) (PendingRun, bool, error) {
			return PendingRun{}, false, nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
				kept, _ := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
				logbook.endedTurn(t, "t3", "s-t3", "t3's")
				if lost, err := store.Take(t.Context(), kept.Box, "t2", "t3"); err != nil || lost != "" {
					t.Fatalf("Take = %q, %v", lost, err)
				}
				rig.coordinator.pending = &watchedStore{PendingStore: rig.pending,
					row: func(string) (PendingRun, bool, error) {
						if tc.keeps {
							again := kept
							again.Turn, again.Past = "t3", []string{"t2"}
							if err := store.Keep(t.Context(), again); err != nil {
								t.Errorf("Keep: %v", err)
							}
						}
						return tc.row(kept.Box)
					}}
				rig.coordinator.WatchKept(t.Context())
				if killed := slices.Contains(provider.KilledIDs(), kept.Box); killed != tc.released {
					t.Errorf("the watch deleted the box: %v, want %v", killed, tc.released)
				}
				if r, held := store.record(kept.Box); held == tc.released {
					t.Errorf("the box's record is %+v (%v), want it held: %v", r, held, !tc.released)
				}
			})
		})
	}
}

// A BOX IS RECLAIMED ONLY WITH NO RECORD NAMING IT KEPT: a keep whose write
// failed but landed keeps the box, one that fails and then lands does, and one
// that never says it landed leaves no record behind the box its ending then
// reclaims, whose next turn would be told it is gone.
//
// Mutations: reclaim on the first error, and the first two lose their box; leave
// the record be, and the last keeps one.
func TestABoxIsReclaimedOnlyWithNoRecordNamingItKept(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		landed bool
		fails  int
		unread bool
		kept   bool
	}{
		"its answer lost":                {landed: true, fails: keptTries, kept: true},
		"written at a later try":         {fails: keptTries - 1, kept: true},
		"never written":                  {fails: keptTries},
		"landed, and the records unread": {landed: true, fails: keptTries, unread: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, _, store, _, m := keepingNode(t, 32<<30)
				launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
				run := settled(rig, "t2")
				left := tc.fails
				store.failKeep = func() (bool, error) {
					if left == 0 {
						return true, nil
					}
					left--
					if tc.unread {
						store.listErr = errors.New("input/output error")
					}
					return tc.landed, errors.New("no answer")
				}
				if kept := rig.coordinator.keepBox(t.Context(), run); kept != tc.kept {
					t.Errorf("the ending kept the box: %v, want %v", kept, tc.kept)
				}
				if r, held := store.record(run.SandboxID); held != tc.kept {
					t.Errorf("the box's record is %+v (%v), want one: %v", r, held, tc.kept)
				}
			})
		})
	}
}

// A TURN WHOSE BOX A LATER ONE TOOK AND KEPT IS TOLD IT WAS TAKEN: one record a
// box, the later keep writes over the one naming the first turn, whose sibling
// would else be told it was never kept, or is gone. The later turn's own next
// turn finds the box waiting, and the first turn's ending, finished again this
// late, touches nothing of it.
//
// Mutations: forget who left the box before, and the sibling is told not_kept;
// keep the box again for the first turn, and the later turn's record goes.
func TestATurnWhoseBoxALaterOneKeptIsToldItWasTaken(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, meter, m := keepingNode(t, 32<<30)
		launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
		first := settled(rig, "t2")
		if !rig.coordinator.keepBox(t.Context(), first) {
			t.Fatal("t2's box was not kept")
		}
		finish(t, rig, "t2")
		rig.coordinator.syncSeat(t.Context(), "swe")
		ended := logbook.endedTurn(t, "t2", "s-t2", "t2's")
		kept, after := keptFor(t, rig, m, logbook, "t3", ended)
		if kept.Box != first.SandboxID || !slices.Equal(kept.Past, []string{"t2"}) {
			t.Fatalf("t3's keep recorded %+v, want t2's box, left before by t2", kept)
		}

		if !rig.coordinator.keepBox(t.Context(), first) {
			t.Error("t2's ending, finished again, would reclaim the box t3 keeps")
		}
		if r, _ := store.record(kept.Box); r.Turn != "t3" || !r.waiting() {
			t.Errorf("t2's ending, finished again, left %+v, want t3's record as it was", r)
		}

		ended.KeptOn = "node-a"
		launchBase(t, rig, m, logbook, "t4", ended, nil)
		started := rig.runner.Started()
		if last := started[len(started)-1]; last.Brief != leadWords["Taken"] {
			t.Errorf("t2's sibling was handed %q, want the lead saying its box was taken", last.Brief)
		}
		if got := meter.said(); got[len(got)-1] != "fresh/taken" {
			t.Errorf("t2's sibling's box was counted %v, want fresh/taken last", got)
		}
		finish(t, rig, "t4")
		rig.coordinator.syncSeat(t.Context(), "swe")
		launchBase(t, rig, m, logbook, "t5", after, nil)
		if got := rig.get("t5").SandboxID; got != kept.Box || slices.Contains(provider.KilledIDs(), got) {
			t.Errorf("t3's next turn ran in %s, want its kept box %s", got, kept.Box)
		}
	})
}

// A BOX'S PAST IS BOUNDED, its newest turns kept. Mutation: drop the bound, or
// keep the oldest, and it goes red.
func TestABoxsPastIsBoundedToItsNewestTurns(t *testing.T) {
	t.Parallel()
	r := KeptBox{Box: "box-1", Turn: "newest"}
	for range maxKeptPast {
		r.Past = append(r.Past, "older")
	}
	past := pastOf([]KeptBox{{Box: "box-0", Turn: "other"}, r}, "box-1")
	if len(past) != maxKeptPast || past[len(past)-1] != "newest" {
		t.Errorf("the past is %d turns ending %q, want %d ending with the newest", len(past), past[len(past)-1], maxKeptPast)
	}
}

// decideSettled leaves turnID's row as a settled ending decided on it does and
// nothing after: its newest capture in state, its box to reclaim or keep. The row
// is past its launch, whose box no sweep frees.
func decideSettled(t *testing.T, rig *coordRig, turnID string, state CaptureState) PendingRun {
	t.Helper()
	rig.suspend(turnID)
	run := rig.get(turnID)
	if stamped, err := rig.pending.StampCapture(t.Context(), turnID,
		SessionCapture{LaunchSeq: run.LaunchSeq, CaptureSeq: 1, Launch: run.LaunchID,
			State: state, Final: true}); err != nil || !stamped {
		t.Fatalf("StampCapture = %v, %v", stamped, err)
	}
	if _, _, err := rig.pending.DecideEnding(t.Context(), turnID, Decision{
		License: License{WhileIn: Active, Launch: EveryLaunch}, Reclaim: true}); err != nil {
		t.Fatalf("DecideEnding: %v", err)
	}
	return rig.get(turnID)
}

// NO SWEEP RECLAIMS A BOX ITS ENDING MAY STILL KEEP: the ending is settled on
// the row, which frees the box to its host, and no record names it yet, as an
// engine that died between the two leaves it. Its successor's first sweep leaves
// the box, on an unread runs clock too, for the ending to keep; a box the ending
// cannot keep goes at once, and any once the row is gone.
//
// Mutations: judge by the records alone, or take an unread clock for a box past
// its age, and the sweep takes the turn's work; hold every settled box, and the
// refused capture's stays.
func TestNoSweepReclaimsABoxItsEndingMayStillKeep(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		state  CaptureState
		unread bool
		swept  bool
	}{
		"its capture landed":              {state: CaptureLanded},
		"the runs bucket's clock unread":  {state: CaptureLanded, unread: true},
		"its capture refused, so no keep": {state: CaptureRefused, swept: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, _, _, m := keepingNode(t, 32<<30)
				launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
				run := decideSettled(t, rig, "t2", tc.state)
				provider.hosts(run.SandboxID, "t2")
				if tc.unread {
					rig.coordinator.pending = &refusingStore{inner: rig.pending, refuse: []string{"RunsNow"}}
				}
				waiter, err := NewWaiter(WaiterOptions{Fleet: fleetOf(nil), Queue: rig.queue, Pending: rig.pending,
					Manager: func() *Manager { return m }, Kept: rig.coordinator,
					Readings: nodeReadings(t, func() *Manager { return m })})
				if err != nil {
					t.Fatalf("NewWaiter: %v", err)
				}
				waiter.sweep(t.Context(), m, nil, "")
				if swept := slices.Contains(provider.KilledIDs(), run.SandboxID); swept != tc.swept {
					t.Fatalf("the sweep reclaimed the box its ending has not finished with: %v, want %v", swept, tc.swept)
				}
				if _, deleted, err := rig.pending.Finish(t.Context(), "t2", run.Ending.ID); err != nil || !deleted {
					t.Fatalf("Finish = %v, %v", deleted, err)
				}
				waiter.sweep(t.Context(), m, nil, "")
				if !slices.Contains(provider.KilledIDs(), run.SandboxID) {
					t.Error("the sweep left a box no row and no record names")
				}
			})
		})
	}
}

// A SEALED BOX IS NEVER BOTH TAKEN IN PLACE AND RESTORED: before the log names
// its archive its record is out of every take's reach, so a process that dies
// between the two leaves it to one of them, and a box that cannot be deleted
// once named leaves no record, so its next turn restores the archive.
//
// Mutations: name the archive beside a waiting record, or keep the record until
// the box is deleted, and this goes red.
func TestASealedBoxIsNeverBothTakenAndRestored(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, _, m, sealed := sealingNode(t, 32<<30)
		kept, ended := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
		provider.KillErr = errors.New("the runtime answers nothing")
		named := false
		sealed.naming = func() {
			named = true
			if lost, err := store.Take(t.Context(), kept.Box, "t2", "t9"); err != nil || lost != executorkeep.BoxEvicted {
				t.Errorf("a take as the archive is named = %q, %v; want the box evicted", lost, err)
			}
		}
		evict(t, rig)
		if !named {
			t.Fatal("the evicted box was not sealed")
		}
		if r, held := store.record(kept.Box); held {
			t.Fatalf("a box whose archive is named is still recorded: %+v", r)
		}
		row, _ := sealed.row("t2")
		restoringTurn(t, rig, m, logbook, "t3", ended, &row, nil)
		if box := rig.get("t3").SandboxID; box == kept.Box || provider.restoredFrom(box) != "home of "+kept.Box {
			t.Errorf("the next turn ran in %s, want a new box restored from %s's archive", box, kept.Box)
		}
	})
}

// AN ASK FOR A BOX WHOSE RECORD WAS CLOSED TO NAME ITS ARCHIVE IS ANSWERED BY
// THE ARCHIVE, and one whose box went otherwise by why it went. Mutation:
// answer by the record alone, and the asker starts in a new box beside an
// archive it could restore.
func TestAnAskForABoxClosedToNameItsArchiveIsAnsweredByTheArchive(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, store, _, m, sealed := sealingNode(t, 32<<30)
		kept := askedBox(t, rig, m, logbook, "t2", "b1")
		ask := askOf(kept, nil)
		gone := kept
		gone.Gone = executorkeep.BoxEvicted
		if err := store.Keep(t.Context(), gone); err != nil {
			t.Fatalf("Keep: %v", err)
		}
		if reply := rig.coordinator.SealAsked(t.Context(), ask); reply.Code != BoxArchiveUnsealed ||
			reply.Loss != executorkeep.BoxEvicted {
			t.Errorf("an ask for an evicted box = %+v, want unsealed, evicted", reply)
		}
		sealed.mu.Lock()
		sealed.rows["t2"] = executorkeep.BoxArchiveRow{Handle: "swe", Turn: "t2", ConversationKey: "chat:D1"}
		sealed.mu.Unlock()
		if reply := rig.coordinator.SealAsked(t.Context(), ask); reply.Code != BoxArchiveSealed {
			t.Errorf("an ask for a box the log names sealed = %+v, want sealed", reply)
		}
	})
}

// AN ENDING RUN AGAIN NEVER RECLAIMS WHAT ITS NEXT TURN TOOK OR KEPT, whatever
// made the box no longer one to keep since: endings run again while stores
// fail, so the box's record is asked before the clock, its age and the
// configuration are, and a box whose record cannot be asked is left to the
// sweep. A box no record names is reclaimed as before.
//
// Mutations: judge whether the box may be kept before its record is read, and
// the next turn loses its box in every case but the last two; reclaim on records
// that could not be read, and it does there.
func TestAnEndingRunAgainNeverReclaimsItsNextTurnsBox(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(t *testing.T, rig *coordRig, store *keptStore, provider *keepingProvider,
		run *PendingRun){
		"the runs bucket's clock unread": func(_ *testing.T, rig *coordRig, _ *keptStore, _ *keepingProvider, _ *PendingRun) {
			rig.coordinator.pending = &refusingStore{inner: rig.pending, refuse: []string{"RunsNow"}}
		},
		"the box past its age": func(_ *testing.T, _ *coordRig, _ *keptStore, _ *keepingProvider, run *PendingRun) {
			run.BoxSince = olderBy(run.BoxSince, KeptBoxMaxAge)
		},
		"an apply that keeps no box": func(t *testing.T, rig *coordRig, store *keptStore, provider *keepingProvider,
			_ *PendingRun) {

			m, err := NewManager(ManagerOptions{Providers: map[Placement]Provider{Direct: provider},
				Runners: map[string]Runner{"claude-code": rig.runner}, KeptBoxes: store})
			if err != nil {
				t.Fatalf("NewManager: %v", err)
			}
			rig.coordinator.SetManager(m)
		},
		"an apply that keeps no session": func(_ *testing.T, rig *coordRig, _ *keptStore, _ *keepingProvider, _ *PendingRun) {
			keep := rig.coordinator.keep.(*sessionKeep)
			keep.mu.Lock()
			defer keep.mu.Unlock()
			keep.policy.Keep = false
		},
		"its records unread": func(_ *testing.T, _ *coordRig, store *keptStore, _ *keepingProvider, _ *PendingRun) {
			store.listErr = errors.New("input/output error")
		},
	} {
		for _, keeps := range []bool{false, true} {
			t.Run(name+map[bool]string{false: ", its next turn in the box", true: ", its next turn's box kept"}[keeps],
				func(t *testing.T) {
					t.Parallel()
					inBubble(t, func(t *testing.T) {
						rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
						launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
						first := settled(rig, "t2")
						if !rig.coordinator.keepBox(t.Context(), first) {
							t.Fatal("t2's box was not kept")
						}
						finish(t, rig, "t2")
						rig.coordinator.syncSeat(t.Context(), "swe")
						ended := logbook.endedTurn(t, "t2", "s-t2", "t2's")
						if keeps {
							keptFor(t, rig, m, logbook, "t3", ended)
						} else {
							launchBase(t, rig, m, logbook, "t3", ended, nil)
						}
						before, held := store.record(first.SandboxID)
						if !held || before.Turn == "t2" && before.TakenBy != "t3" {
							t.Fatalf("the premise: the box is recorded %+v (%v), want it t3's", before, held)
						}
						change(t, rig, store, provider, &first)
						if !rig.coordinator.keepBox(t.Context(), first) {
							t.Error("t2's ending, run again, would reclaim the box t3 has")
						}
						if after, _ := store.record(first.SandboxID); after.Turn != before.Turn || after.TakenBy != before.TakenBy {
							t.Errorf("t2's ending, run again, left %+v, want %+v", after, before)
						}
						if store.listErr == nil {
							unkept := first
							unkept.TurnID, unkept.SandboxID = "t9", "box-9"
							if rig.coordinator.keepBox(t.Context(), unkept) {
								t.Error("a box no record names, and none may be kept of, was not reclaimed")
							}
						}
					})
				})
		}
	}
}

// A TURN IS TOLD ITS BOX WAS TAKEN, NEVER WHY ITS TAKER'S BOX THEN WENT: the one
// record of a box is its later turn's, whose own next turn is told it was
// evicted. Mutation: answer the first turn by that record's reason, and its
// sibling is told evicted.
func TestATurnIsNotToldWhyItsTakersBoxWent(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, store, meter, m := keepingNode(t, 32<<30)
		_, ended := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
		kept, later := keptFor(t, rig, m, logbook, "t3", ended)
		kept.Gone = executorkeep.BoxEvicted
		if err := store.Keep(t.Context(), kept); err != nil {
			t.Fatalf("Keep: %v", err)
		}
		for turn, tc := range map[string]struct {
			base executorkeep.TurnRow
			want string
		}{"t4": {ended, "fresh/taken"}, "t5": {later, "fresh/evicted"}} {
			launchBase(t, rig, m, logbook, turn, tc.base, nil)
			if got := meter.said(); got[len(got)-1] != tc.want {
				t.Errorf("the box of the turn after %s was counted %v, want %s last", tc.base.Turn, got, tc.want)
			}
			finish(t, rig, turn)
			rig.coordinator.syncSeat(t.Context(), "swe")
		}
	})
}

// A WIPED VOLUME'S BOXES ARE GONE, NOT ONLY UNTIL ITS NEXT KEEP: the records say
// when they began, so a turn whose end names this node from before that is told
// its box is gone, after the wiped node kept others, and one that ended since,
// its record let go, that it was not kept.
//
// Mutation: ask only whether a box was ever recorded here, and the first is told
// not_kept as soon as the node keeps another.
func TestABoxOfAWipedVolumeStaysGoneOnceTheNodeKeepsAnother(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, store, meter, m := keepingNode(t, 32<<30)
		_, wiped := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
		store.wipe()
		time.Sleep(time.Minute)
		again, since := keptFor(t, rig, m, logbook, "t3", logbook.endedTurn(t, "b2", "s-b2", "b2's"))
		if err := store.Forget(t.Context(), again); err != nil {
			t.Fatalf("Forget: %v", err)
		}
		wiped.KeptOn, since.KeptOn = "node-a", "node-a"
		for turn, tc := range map[string]struct {
			base executorkeep.TurnRow
			want string
		}{"t4": {wiped, "fresh/gone"}, "t5": {since, "fresh/not_kept"}} {
			launchBase(t, rig, m, logbook, turn, tc.base, nil)
			if got := meter.said(); got[len(got)-1] != tc.want {
				t.Errorf("the box of the turn after %s was counted %v, want %s last", tc.base.Turn, got, tc.want)
			}
			finish(t, rig, turn)
			rig.coordinator.syncSeat(t.Context(), "swe")
		}
	})
}
