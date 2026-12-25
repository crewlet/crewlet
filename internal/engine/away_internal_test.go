package engine

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

const awayTTL = 45 * time.Second

// clockHere is a fleet's clock in a case where every node's is the same.
func clockHere() fleettime.Clock {
	return fleettime.New(time.Now, func() (time.Duration, time.Duration, bool) { return 0, 0, true })
}

// awayOn keeps node's entry on fleet, for the process called boot.
func awayOn(t *testing.T, fleet coord.NodesAwayRecords, node, boot string) *awayKept {
	t.Helper()
	a := newAwayKept(node, node+":"+boot, fleet, clockHere, awayTTL, func() int { return 2 })
	a.start(t.Context())
	t.Cleanup(a.halt)
	return a
}

// ordered is node's entry once it was told to do what reason says.
func ordered(node, boot string, reason coord.AwayReason) coord.NodeAway {
	return coord.NodeAway{Node: node, Boot: node + ":" + boot, Reason: reason, State: coord.AwayDraining,
		By: "ada", ByKind: iam.ActorHuman, OperatorID: "op-1", Since: time.Now().UTC()}
}

// standsAs is node's entry on the record as it stands now, false where the node holds
// nobody up.
func standsAs(t *testing.T, fleet coord.NodesAwayRecords, node string) (coord.NodeAway, bool) {
	t.Helper()
	synctest.Wait()
	away, err := fleet.NodesAway(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	entry, on := away.Of(node)
	return entry, on && entry.Standing(clockHere())
}

// A NODE HOLDS THE OTHERS UP FOR AS LONG AS ITS PROCESS ANSWERS FOR IT, and no longer:
// however long its drain takes, and not once the process is gone without a word.
//
// Mutation: don't renew the entry, or renew one nobody answers for.
func TestANodeIsAwayForAsLongAsItsProcessSaysSo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmem.NewFleet()
		a := awayOn(t, fleet, "node-a", "1")
		a.put(ordered("node-a", "1", coord.AwayDrain))
		for range 5 {
			time.Sleep(awayTTL)
			entry, away := standsAs(t, fleet, "node-a")
			if !away || entry.State != coord.AwayDraining || entry.InFlight != 2 {
				t.Fatalf("after another %v the record says %+v (standing: %v), want a drain waiting for 2 turns",
					awayTTL, entry, away)
			}
		}
		a.halt()
		time.Sleep(awayTTL + time.Second)
		if entry, away := standsAs(t, fleet, "node-a"); away {
			t.Errorf("a node whose process is gone still holds the others up: %+v", entry)
		}
	})
}

// WHAT A NODE OWES AS ITS PROCESS ENDS: one that was told to restart its return, and any
// other nothing, a restart included that became a stop on the way.
//
// Mutation: leave a stop on the record, or take a restart off it.
func TestOnlyANodeThatRestartsIsOwedBack(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		does func(*awayKept)
		// owed is how long the node is given to come back, zero for none.
		owed time.Duration
	}{
		"told to restart": {func(a *awayKept) { a.put(ordered("node-a", "1", coord.AwayRestart)) }, returnWithin},
		"told to drain":   {func(a *awayKept) { a.put(ordered("node-a", "1", coord.AwayDrain)) }, 0},
		"told nothing":    {func(a *awayKept) { a.drains(time.Now().UTC()) }, 0},
		"told to restart and then stopped": {func(a *awayKept) {
			a.put(ordered("node-a", "1", coord.AwayRestart))
			a.stop()
		}, 0},
		"stopped and then told to restart": {func(a *awayKept) {
			a.stop()
			a.put(ordered("node-a", "1", coord.AwayRestart))
		}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fleet := coordmem.NewFleet()
				a := awayOn(t, fleet, "node-a", "1")
				tc.does(a)
				if _, away := standsAs(t, fleet, "node-a"); !away {
					t.Fatal("the premise: the node isn't on the record while it drains")
				}
				a.at(coord.AwayDrained, "")
				a.halt()
				if err := a.leave(t.Context()); err != nil {
					t.Fatal(err)
				}
				entry, away := standsAs(t, fleet, "node-a")
				if tc.owed == 0 {
					if away {
						t.Fatalf("a node that owes no return is on the record: %+v", entry)
					}
					return
				}
				if !away || entry.State != coord.AwayGone || entry.InFlight != 0 {
					t.Fatalf("the record says %+v (standing: %v), want a node that is gone and comes back", entry, away)
				}
				time.Sleep(tc.owed - time.Second)
				if _, away := standsAs(t, fleet, "node-a"); !away {
					t.Errorf("it was given less than %v to come back", tc.owed)
				}
				time.Sleep(2 * time.Second)
				if _, away := standsAs(t, fleet, "node-a"); away {
					t.Errorf("it holds the others up past the %v it was given", tc.owed)
				}
			})
		})
	}
}

// THE NEXT PROCESS ANSWERS FOR THE RETURN, however long its start takes, and has paid it
// once it has started. One that fails gives nobody more time than the node had.
//
// Mutation: don't take the entry over, or count a failed start's return from its end.
func TestAStartAnswersForTheReturnItsNodeOwes(t *testing.T) {
	t.Parallel()
	for name, starts := range map[string]bool{"it starts": true, "it fails": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fleet := coordmem.NewFleet()
				before := awayOn(t, fleet, "node-a", "1")
				before.put(ordered("node-a", "1", coord.AwayRestart))
				synctest.Wait()
				before.halt()
				if err := before.leave(t.Context()); err != nil {
					t.Fatal(err)
				}
				gone := time.Now()

				time.Sleep(time.Minute)
				next := newAwayKept("node-a", "node-a:2", fleet, clockHere, awayTTL, func() int { return 0 })
				if err := next.takeOver(t.Context()); err != nil {
					t.Fatal(err)
				}
				next.start(t.Context())
				t.Cleanup(next.halt)
				time.Sleep(5 * time.Minute)
				entry, away := standsAs(t, fleet, "node-a")
				if !away || entry.State != coord.AwayStarting || entry.Boot != "node-a:2" || entry.By != "ada" {
					t.Fatalf("the record says %+v (standing: %v), want the new process starting for ada", entry, away)
				}

				if starts {
					next.started()
					if entry, away := standsAs(t, fleet, "node-a"); away {
						t.Fatalf("a node that has started is on the record: %+v", entry)
					}
					return
				}
				next.drains(time.Now().UTC())
				next.at(coord.AwayDrained, "")
				next.halt()
				if err := next.leave(t.Context()); err != nil {
					t.Fatal(err)
				}
				if entry, away = standsAs(t, fleet, "node-a"); !away || entry.State != coord.AwayGone {
					t.Fatalf("the record says %+v (standing: %v), want a node still owed back", entry, away)
				}
				time.Sleep(time.Until(gone.Add(returnWithin)) + time.Second)
				if _, away := standsAs(t, fleet, "node-a"); away {
					t.Errorf("a failed start gave the node more than the %v it had", returnWithin)
				}
			})
		})
	}
}

// ANY OTHER ENTRY ENDED WITH THE PROCESS THAT WROTE IT: a node started again has ended
// the drain it was in, though nobody took it off the record.
//
// Mutation: take over whatever stands there.
func TestAStartEndsTheDrainItsNodeWasIn(t *testing.T) {
	t.Parallel()
	for _, reason := range []coord.AwayReason{coord.AwayDrain, coord.AwayStop} {
		t.Run(string(reason), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fleet := coordmem.NewFleet()
				killed := awayOn(t, fleet, "node-a", "1")
				killed.put(ordered("node-a", "1", reason))
				synctest.Wait()
				killed.halt()

				next := newAwayKept("node-a", "node-a:2", fleet, clockHere, awayTTL, func() int { return 0 })
				if err := next.takeOver(t.Context()); err != nil {
					t.Fatal(err)
				}
				next.start(t.Context())
				t.Cleanup(next.halt)
				if entry, away := standsAs(t, fleet, "node-a"); away {
					t.Errorf("the record still says %+v", entry)
				}
			})
		})
	}
}

// everybody is a claim that any other node holds.
func everybody(coord.NodeAway) bool { return true }

// OF NODES TOLD AT ONCE, ONE GOES, and who isn't told why by the one that does.
//
// Mutation: judge the others before the record is read for the write.
func TestOfNodesToldAtOnceOneGoes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmem.NewFleet()
		nodes := []string{"node-a", "node-b", "node-c"}
		answers := make(chan error, len(nodes))
		for _, node := range nodes {
			a := awayOn(t, fleet, node, "1")
			go func() { answers <- a.claim(t.Context(), ordered(node, "1", coord.AwayRestart), everybody) }()
		}
		went := 0
		for range nodes {
			err := <-answers
			away, refused := errors.AsType[*OthersAway](err)
			switch {
			case err == nil:
				went++
			case !refused || len(away.Nodes) != 1:
				t.Errorf("a node that stays says %v, want the one that goes", err)
			}
		}
		if went != 1 {
			t.Errorf("%d of %d nodes went", went, len(nodes))
		}
	})
}

// readBefore is a record whose first reading is one from before the last write.
type readBefore struct {
	coord.NodesAwayRecords
	old   coord.NodesAway
	reads atomic.Int32
}

func (r *readBefore) NodesAway(ctx context.Context) (coord.NodesAway, error) {
	if r.reads.Add(1) == 1 {
		return r.old, nil
	}
	return r.NodesAwayRecords.NodesAway(ctx)
}

// AN OLD READING LETS NOBODY GO: a claim is taken only at the version it was judged by, so a node
// that was shown nobody away, though one is, reads again and stays.
//
// Mutation: go once the others were judged, whatever became of the write.
func TestAnOldReadingLetsNobodyGo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmem.NewFleet()
		old, _, err := fleet.SetNodesAway(t.Context(), coord.NodesAway{})
		if err != nil {
			t.Fatal(err)
		}
		if err := awayOn(t, fleet, "node-a", "1").claim(t.Context(), ordered("node-a", "1", coord.AwayRestart), everybody); err != nil {
			t.Fatal(err)
		}
		late := &readBefore{NodesAwayRecords: fleet, old: old}
		err = awayOn(t, late, "node-b", "1").claim(t.Context(), ordered("node-b", "1", coord.AwayRestart), everybody)
		if away, refused := errors.AsType[*OthersAway](err); !refused || len(away.Nodes) != 1 || away.Nodes[0].Node != "node-a" {
			t.Errorf("a claim judged by an old reading = %v, want it refused for node-a", err)
		}
		if _, away := standsAs(t, fleet, "node-b"); away {
			t.Error("node-b is on the record too")
		}
	})
}

// writeUnheard is a record that takes a write and loses its answer, for as many as lost says.
type writeUnheard struct {
	coord.NodesAwayRecords
	lost atomic.Int32
}

func (r *writeUnheard) SetNodesAway(ctx context.Context, away coord.NodesAway) (coord.NodesAway, bool, error) {
	set, landed, err := r.NodesAwayRecords.SetNodesAway(ctx, away)
	if r.lost.Add(-1) >= 0 {
		return coord.NodesAway{}, false, coord.ErrUnavailable
	}
	return set, landed, err
}

// A CLAIM WHOSE ANSWER IS LOST IS READ BACK, once: the node goes on it, and one whose second
// answer is lost too doesn't.
//
// Mutation: give the claim up at the first lost answer, or never.
func TestAClaimWhoseAnswerIsLostIsReadBack(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		lost int32
		goes bool
	}{"one answer": {1, true}, "both answers": {2, false}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fleet := &writeUnheard{NodesAwayRecords: coordmem.NewFleet()}
				a := awayOn(t, fleet, "node-a", "1")
				fleet.lost.Store(c.lost)
				err := a.claim(t.Context(), ordered("node-a", "1", coord.AwayRestart), everybody)
				if (err == nil) != c.goes || err != nil && !errors.Is(err, coord.ErrUnavailable) {
					t.Fatalf("the claim = %v, want it to stand: %t", err, c.goes)
				}
				if entry, away := standsAs(t, fleet, "node-a"); c.goes && (!away || entry.Boot != "node-a:1") {
					t.Errorf("the record says %+v (standing: %t), want node-a on it", entry, away)
				}
			})
		})
	}
}

// unreachableFor is a record that can't be read or written for as long as down says.
type unreachableFor struct {
	coord.NodesAwayRecords
	down func() bool
}

func (u unreachableFor) NodesAway(ctx context.Context) (coord.NodesAway, error) {
	if u.down() {
		return coord.NodesAway{}, errStoreDown
	}
	return u.NodesAwayRecords.NodesAway(ctx)
}

// NOTHING IS CLAIMED OF A STORE THAT CAN'T SAY WHO IS AWAY, and what a node says of
// itself anyway is on the record once the store is back.
//
// Mutation: read a failed read as nobody away, or give a failed write up.
func TestAStoreThatCannotBeReadHoldsAClaimAndNotADrain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet, back := coordmem.NewFleet(), time.Now().Add(3*awayTTL)
		a := awayOn(t, unreachableFor{fleet, func() bool { return time.Now().Before(back) }}, "node-a", "1")
		if err := a.claim(t.Context(), ordered("node-a", "1", coord.AwayRestart), everybody); !errors.Is(err, errStoreDown) {
			t.Fatalf("a claim nobody could judge = %v, want the store's failure", err)
		}
		if entry, says := a.current(); says {
			t.Fatalf("the node says %+v of itself after a claim that failed", entry)
		}
		a.drains(time.Now().UTC())
		time.Sleep(time.Until(back) + awayTTL)
		if entry, away := standsAs(t, fleet, "node-a"); !away || entry.Reason != coord.AwayStop {
			t.Errorf("the record says %+v (standing: %v) once the store is back, want the stop", entry, away)
		}
	})
}
