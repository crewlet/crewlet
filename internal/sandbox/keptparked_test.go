package sandbox

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// boxUnit is the size the parked-box tests count boxes in.
const boxUnit int64 = 1 << 30

// keepWaiting records n waiting kept boxes of boxUnit each on the node, the
// first kept longest ago, and answers their boxes in that order.
func keepWaiting(t *testing.T, rig *coordRig, store *keptStore, n int) []string {
	t.Helper()
	at := time.Date(2026, 8, 23, 9, 0, 0, 0, time.UTC)
	boxes := make([]string, 0, n)
	for i := range n {
		box, err := rig.provider.Create(t.Context(), Spec{})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if err := store.Keep(t.Context(), KeptBox{Box: box.ID(), Turn: fmt.Sprintf("kept-%d", i), Bytes: boxUnit,
			KeptAt: at.Add(time.Duration(i) * time.Hour), BoxSince: coord.StoredOn[coord.InRuns](at),
			Placement: Direct}); err != nil {
			t.Fatalf("Keep: %v", err)
		}
		boxes = append(boxes, box.ID())
	}
	return boxes
}

// parkHere launches turnID's run in a box of this node's direct cell and parks
// it on a question, its box held for its pause; it answers the box.
func parkHere(t *testing.T, rig *coordRig, turnID string) string {
	t.Helper()
	box, err := rig.provider.Create(t.Context(), Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	node := rig.coordinator.node
	if _, err := rig.pending.BeginLaunch(t.Context(), PendingRun{
		TurnID: turnID, AgentHandle: "swe", AgentID: sweID, Role: "SWE", Harness: "claude-code",
		CreatedAt: rig.now, LaunchNode: node, Placement: string(Direct),
	}, Fence{}); err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	if err := rig.pending.AttachSandbox(t.Context(), turnID, BoxRef{
		SandboxID: box.ID(), CommandID: "cmd-" + turnID, Harness: "claude-code", Placement: string(Direct),
		Node: node, PauseTTLSec: DefaultPauseTTL.Seconds(),
	}, Fence{}); err != nil {
		t.Fatalf("AttachSandbox: %v", err)
	}
	rig.suspend(turnID)
	rig.coordinator.countRun("swe", StatusRunning)
	parksOnAQuestion(t, rig, turnID)
	return box.ID()
}

// stillParked fails t unless turnID's run is parked on its box and the box was
// never reclaimed: a parked box is live, never the budget's to evict.
func stillParked(t *testing.T, rig *coordRig, turnID, box string) {
	t.Helper()
	if run := rig.get(turnID); run.Status != StatusAwaiting || run.SandboxID != box {
		t.Errorf("parked run %s is %q in box %q, want it parked in %s", turnID, run.Status, run.SandboxID, box)
	}
	if slices.Contains(rig.provider.KilledIDs(), box) {
		t.Errorf("parked run %s's box %s was reclaimed", turnID, box)
	}
}

// keptHeld is the bytes of the node's waiting kept boxes.
func keptHeld(t *testing.T, store *keptStore) int64 {
	t.Helper()
	records, err := store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var held int64
	for _, r := range records {
		if r.Gone == "" {
			held += r.Bytes
		}
	}
	return held
}

// A PARKED BOX SHARES THE KEPT BOXES' BUDGET: a run parked on a question keeps
// its box on the same disk, so its park measures the box and evicts kept boxes,
// longest idle first, until kept and parked boxes fit the budget, and leaves the
// parked box as it is.
//
// Mutation: count no parked bytes in roomFor, evict the newest first, or skip
// the park's room, and this goes red.
func TestAParkedBoxSharesTheKeptBudgetLongestIdleFirst(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const keptBoxes, parkedUnits = 3, 2
		budget := keptBoxes * boxUnit
		rig, _, provider, store, _, _ := keepingNode(t, budget)
		provider.live = parkedUnits * boxUnit
		kept := keepWaiting(t, rig, store, keptBoxes)

		box := parkHere(t, rig, "turn-parked")

		stillParked(t, rig, "turn-parked", box)
		for i, id := range kept {
			r, _ := store.record(id)
			if evicted := i < parkedUnits; evicted != (r.Gone == executorkeep.BoxEvicted) {
				t.Errorf("kept box %d of %d (oldest first) is %+v; want the %d longest idle evicted", i+1,
					keptBoxes, r, parkedUnits)
			}
		}
		if held := keptHeld(t, store) + provider.live; held > budget {
			t.Errorf("kept and parked boxes hold %d bytes, past the budget of %d", held, budget)
		}
		if got := provider.measures(); !slices.Equal(got, []string{box}) {
			t.Errorf("measured %v, want the parked box once", got)
		}
	})
}

// A PARKED BOX'S BYTES GO WHEN ITS RUN LEAVES THE PARK: once the row no longer
// holds the box parked here (its pause ended, its run resumed or reclaimed),
// the budget no longer counts it, and a keep it crowded out fits. A node that
// forgot what it measured (a restart) measures the parked box again.
//
// Mutation: keep counting a box its row no longer parks, or trust only what
// this process measured, and this goes red.
func TestAParkedBoxsBytesGoWhenItsRunLeavesThePark(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const budgetUnits = 3
		rig, _, provider, _, _, _ := keepingNode(t, budgetUnits*boxUnit)
		provider.live = (budgetUnits - 1) * boxUnit
		box := parkHere(t, rig, "turn-parked")
		keeper := rig.coordinator.diskKeeperOf(Direct)
		need := 2 * boxUnit

		rig.coordinator.kept.mu.Lock()
		rig.coordinator.kept.parked = map[restingBox]int64{}
		rig.coordinator.kept.mu.Unlock()
		if rig.coordinator.roomFor(t.Context(), rig.coordinator.mgr(), keeper, need) {
			t.Fatal("a keep fit beside a parked box the node had forgotten it measured")
		}
		if got := provider.measures(); !slices.Equal(got, []string{box, box}) {
			t.Errorf("measured %v, want the parked box at its park and again once forgotten", got)
		}

		if expired, err := rig.pending.ExpirePause(t.Context(), "turn-parked"); err != nil || !expired {
			t.Fatalf("ExpirePause = %v, %v", expired, err)
		}
		if !rig.coordinator.roomFor(t.Context(), rig.coordinator.mgr(), keeper, need) {
			t.Error("a keep the budget holds did not fit once the parked run's pause ended")
		}
		rig.coordinator.kept.mu.Lock()
		_, counted := rig.coordinator.kept.parked[restingBox{box: box}]
		rig.coordinator.kept.mu.Unlock()
		if counted {
			t.Error("the node still counts the box of a run no longer parked")
		}
	})
}

// PARKED BOXES PAST THE BUDGET ALONE take every kept box with them and no new
// one is kept, but each park goes ahead with its box untouched: parking is
// live state, which the budget never refuses, evicts or loops on.
//
// Mutation: reclaim a park's box when the budget cannot hold it, and this goes
// red.
func TestParkedBoxesPastTheBudgetEvictEveryKeptBoxAndStayParked(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const keptBoxes, budgetUnits = 2, 2
		rig, _, provider, store, _, _ := keepingNode(t, budgetUnits*boxUnit)
		provider.live = (budgetUnits + 1) * boxUnit
		kept := keepWaiting(t, rig, store, keptBoxes)

		parked := map[string]string{}
		for _, turn := range []string{"turn-a", "turn-b"} {
			parked[turn] = parkHere(t, rig, turn)
		}

		for turn, box := range parked {
			stillParked(t, rig, turn, box)
		}
		for _, id := range kept {
			if r, _ := store.record(id); r.Gone != executorkeep.BoxEvicted {
				t.Errorf("kept box %s is %+v beside parked boxes past the budget, want it evicted", id, r)
			}
		}
		if rig.coordinator.roomFor(t.Context(), rig.coordinator.mgr(), rig.coordinator.diskKeeperOf(Direct), boxUnit) {
			t.Error("a box was kept while parked boxes alone pass the budget")
		}
	})
}

// A NODE THAT KEEPS NO BOX PARKS AS IT DID: at a budget of 0 a park measures
// nothing and evicts nothing, and a launch's pass over the kept boxes measures
// no parked box either.
//
// Mutation: drop the park's budget check, or count parked boxes at a budget of
// 0, and this goes red.
func TestAParkOnANodeThatKeepsNoBoxDoesNoBudgetWork(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, _, provider, store, _, _ := keepingNode(t, 0)
		provider.live = boxUnit
		kept := keepWaiting(t, rig, store, 1)

		box := parkHere(t, rig, "turn-parked")

		stillParked(t, rig, "turn-parked", box)
		if got := provider.measures(); len(got) != 0 {
			t.Errorf("a park at a budget of 0 measured %v", got)
		}
		if r, _ := store.record(kept[0]); !r.waiting() {
			t.Errorf("a park at a budget of 0 evicted kept box %+v", r)
		}
		rig.coordinator.roomFor(t.Context(), rig.coordinator.mgr(), rig.coordinator.diskKeeperOf(Direct), 0)
		if got := provider.measures(); len(got) != 0 {
			t.Errorf("a launch's pass at a budget of 0 measured %v", got)
		}
	})
}

// A SETTLED BOX ITS ENDING HAS YET TO KEEP SHARES THE BUDGET: it is held from
// the sweep for as long as its ending is stuck, so it counts as a parked box
// does, at its size since its run settled, until its record counts it or its row
// goes. A box its ending will reclaim counts nothing.
//
// Mutations: count parked rows alone, and stuck endings fill the disk past the
// budget; count every settled box, and the refused capture's evicts kept ones;
// take the size measured at an earlier park; or count a recorded box twice.
func TestASettledBoxItsEndingHasYetToKeepSharesTheBudget(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		state    CaptureState
		recorded bool
		evicted  int
	}{
		"its ending will keep it":      {state: CaptureLanded, evicted: 2},
		"its ending will reclaim it":   {state: CaptureRefused},
		"its record counts it already": {state: CaptureLanded, recorded: true, evicted: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				const keptBoxes = 3
				rig, logbook, provider, store, _, m := keepingNode(t, keptBoxes*boxUnit)
				provider.live = 2 * boxUnit
				launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
				run := decideSettled(t, rig, "t2", tc.state)
				// MEASURED SMALL at a question it was parked on before it went on.
				rig.coordinator.kept.parked[restingBox{box: run.SandboxID}] = 1
				kept := keepWaiting(t, rig, store, keptBoxes)
				if tc.recorded {
					if err := store.Keep(t.Context(), KeptBox{Box: run.SandboxID, Turn: "t2", Bytes: boxUnit,
						KeptAt: rig.now.AddDate(1, 0, 0), BoxSince: run.BoxSince, Placement: Direct}); err != nil {
						t.Fatalf("Keep: %v", err)
					}
				}
				rig.coordinator.roomFor(t.Context(), m, rig.coordinator.diskKeeperOf(Direct), 0)
				for i, id := range kept {
					if r, _ := store.record(id); (i < tc.evicted) != (r.Gone == executorkeep.BoxEvicted) {
						t.Errorf("kept box %d of %d (oldest first) is %+v; want the %d longest idle evicted", i+1,
							keptBoxes, r, tc.evicted)
					}
				}
				if slices.Contains(provider.KilledIDs(), run.SandboxID) {
					t.Error("the budget evicted a box its ending has not finished with")
				}
			})
		})
	}
}

// AN UNREAD RUNS CLOCK FAILS NO COUNT: it is read once however many settled boxes
// need their age judged, and unread they count nothing that time, so a keep that
// fits is not refused, which would delete its turn's work; parked boxes still
// count.
//
// Mutations: read it for each settled box, and one error among many fails the
// count; fail the count on it, and the keep is refused.
func TestAnUnreadClockFailsNoCountOfTheHeldBoxes(t *testing.T) {
	t.Parallel()
	for name, unread := range map[string]bool{"read": false, "unread": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, _, provider, _, _, m := keepingNode(t, 32<<30)
				rig.withCap(2)
				provider.live = boxUnit
				want := int64(1)
				for _, turn := range []string{"t2", "t3"} {
					req := launchReq(turn)
					req.Turn.ConversationKey = "chat:" + turn
					if _, err := rig.coordinator.Launch(t.Context(), m, req); err != nil {
						t.Fatalf("launching %s: %v", turn, err)
					}
					decideSettled(t, rig, turn, CaptureLanded)
					rig.coordinator.syncSeat(t.Context(), "swe")
					if !unread {
						want++
					}
				}
				parkHere(t, rig, "t-parked")
				reads := 0
				watched := &watchedStore{PendingStore: rig.pending, onNow: func() { reads++ }}
				rig.coordinator.pending = watched
				if unread {
					watched.PendingStore = &refusingStore{inner: rig.pending, refuse: []string{"RunsNow"}}
				}
				got, err := rig.coordinator.parkedBytes(t.Context(), nil)
				if err != nil || got != want*boxUnit {
					t.Errorf("the held boxes = %d, %v; want %d", got, err, want*boxUnit)
				}
				if reads != 1 {
					t.Errorf("one count read the runs bucket's clock %d times, want once", reads)
				}
			})
		})
	}
}
