package engine

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
)

// wayIn is the way to a fleet's twins, which a case blocks.
type wayIn struct {
	*coordmem.Fleet
	mu sync.Mutex
	// blocked and lost are what keeps the way from being made, and from being used, and hangs
	// is how many reads of the record go unanswered.
	blocked, lost error
	hangs         int
	// live is who holds a presence.
	live         []string
	made, closed int
}

// is has change say what the way is like from now on.
func (w *wayIn) is(change func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	change()
}

func (w *wayIn) NodesAway(ctx context.Context) (coord.NodesAway, error) {
	w.mu.Lock()
	lost, hangs := w.lost, w.hangs > 0
	if hangs {
		w.hangs--
	}
	w.mu.Unlock()
	switch {
	case hangs:
		<-ctx.Done()
		return coord.NodesAway{}, ctx.Err()
	case lost != nil:
		return coord.NodesAway{}, lost
	}
	return w.Fleet.NodesAway(ctx)
}

// reach is the way as it is now.
func (w *wayIn) reach(context.Context) (*fleetReached, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.blocked != nil {
		return nil, w.blocked
	}
	w.made++
	return &fleetReached{records: w,
		live: func(context.Context) ([]string, error) {
			w.mu.Lock()
			defer w.mu.Unlock()
			return w.live, nil
		},
		close: func() { w.is(func() { w.closed++ }) }}, nil
}

// failing is node-a, whose engine failed the third time in a row, as the process called boot
// tells the fleet of it.
func (w *wayIn) failing(boot string) *FailedNode {
	at := time.Now().UTC()
	return &FailedNode{id: "node-a", process: "node-a:" + boot, ttl: awayTTL,
		failed: coord.NodeFailure{Error: "no such key", Version: "v1", Tries: 3, Since: at.Add(-time.Minute),
			NextTry: at.Add(time.Hour)},
		reach: w.reach}
}

// leaves puts entry on the record as the last word of the process before.
func (w *wayIn) leaves(t *testing.T, entry coord.NodeAway) {
	t.Helper()
	away, err := w.Fleet.NodesAway(t.Context())
	if err == nil {
		away, err = away.With(entry, clockHere())
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, landed, err := w.SetNodesAway(t.Context(), away); err != nil || !landed {
		t.Fatal(landed, err)
	}
}

// goneFor is node-a as the engine that was told to restart left it.
func goneFor(d time.Duration) coord.NodeAway {
	gone := ordered("node-a", "1", coord.AwayRestart)
	gone.State, gone.Until = coord.AwayGone, clockHere().DeadlineIn(d)
	return gone
}

// A NODE WHOSE ENGINE CAN'T RUN HOLDS THE OTHERS UP for as long as something answers for it,
// and says why: the restart somebody ordered goes on being theirs. Once nothing does, it
// lapses as any other.
//
// Mutation: say it once, let the engine's last word stand, or forget who asked.
func TestANodeWhoseEngineCannotRunIsAway(t *testing.T) {
	t.Parallel()
	for name, ordered := range map[string]bool{"told to restart": true, "told nothing": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := &wayIn{Fleet: coordmem.NewFleet()}
				before := goneFor(returnWithin)
				if ordered {
					w.leaves(t, before)
				}
				n := w.failing("stand-in")
				n.Start(t.Context())
				for range 5 {
					time.Sleep(awayTTL)
					entry, away := standsAs(t, w, "node-a")
					if !away || entry.State != coord.AwayFailed || entry.Reason != coord.AwayRestart || entry.Boot != n.process ||
						entry.Failed == nil || entry.Failed.Error != "no such key" || entry.Failed.Tries != 3 ||
						!entry.Failed.NextTry.Equal(n.failed.NextTry) {
						t.Fatalf("the record says %+v (standing: %v), want an engine that failed for the third time", entry, away)
					}
					by, since := "", n.failed.Since
					if ordered {
						by, since = "ada", before.Since
					}
					if entry.By != by || !entry.Since.Equal(since) {
						t.Fatalf("it is away for %q since %v, want for %q since %v", entry.By, entry.Since, by, since)
					}
				}
				n.end()
				<-n.ended
				time.Sleep(awayTTL + time.Second)
				if entry, away := standsAs(t, w, "node-a"); away {
					t.Errorf("a node nothing answers for still holds the others up: %+v", entry)
				}
			})
		})
	}
}

// WHAT ANSWERED FOR THE NODE SAYS WHAT BECOMES OF IT: an engine that is started again is owed,
// and takes the word over with why the last one failed, until it has started. A node that was
// stopped owes nobody anything.
//
// Mutation: let the word lapse as it stands, or say of a stop that the engine starts.
func TestTheLastWordOfANodeWhoseEngineFailed(t *testing.T) {
	t.Parallel()
	for name, starts := range map[string]bool{"started again": true, "stopped": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := &wayIn{Fleet: coordmem.NewFleet()}
				w.leaves(t, goneFor(returnWithin))
				n := w.failing("stand-in")
				n.Start(t.Context())
				synctest.Wait()
				n.Leave(t.Context(), starts)
				if w.made != 1 || w.closed != 1 {
					t.Errorf("it made %d ways to the fleet and closed %d, want one and the same", w.made, w.closed)
				}
				entry, away := standsAs(t, w, "node-a")
				if !starts {
					if away {
						t.Errorf("a node that was stopped is on the record: %+v", entry)
					}
					return
				}
				if !away || entry.State != coord.AwayGone || entry.By != "ada" || entry.Failed == nil || !entry.Failed.NextTry.IsZero() {
					t.Fatalf("the record says %+v (standing: %v), want ada's restart being tried again", entry, away)
				}
				time.Sleep(returnWithin - time.Second)
				if _, away := standsAs(t, w, "node-a"); !away {
					t.Errorf("the engine is given less than %v to come back", returnWithin)
				}
				next := newAwayKept("node-a", "node-a:2", w, clockHere, awayTTL, func() int { return 0 })
				if err := next.takeOver(t.Context()); err != nil {
					t.Fatal(err)
				}
				next.start(t.Context())
				t.Cleanup(next.halt)
				if entry, away = standsAs(t, w, "node-a"); !away || entry.State != coord.AwayStarting || entry.Failed == nil {
					t.Errorf("the record says %+v (standing: %v), want the next engine starting after one that failed", entry, away)
				}
				next.started()
				if entry, away = standsAs(t, w, "node-a"); away {
					t.Errorf("a node whose engine has started is on the record: %+v", entry)
				}
			})
		})
	}
}

// THE LAST WORD IS SAID WHEREVER THE FLEET CAN BE REACHED, though it comes while the one before it
// is still being said: it goes over the same way.
//
// Mutation: let go of a way whose word was cut short by the node's own end.
func TestTheLastWordFollowsOneThatWasCutShort(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := &wayIn{Fleet: coordmem.NewFleet()}
		n := w.failing("stand-in")
		n.Start(t.Context())
		if _, away := standsAs(t, w, "node-a"); !away {
			t.Fatal("the premise: the node isn't on the record")
		}
		w.is(func() { w.hangs = 1 })
		time.Sleep(awayTTL / 3) // The next word begins, and nobody answers it.
		synctest.Wait()
		n.Leave(t.Context(), false)
		if entry, away := standsAs(t, w, "node-a"); away || w.made != 1 {
			t.Errorf("a node that was stopped is on the record: %+v (over %d ways)", entry, w.made)
		}
	})
}

// NOTHING IS SAID OF A NODE THAT ANOTHER PROCESS ANSWERS FOR, by its presence or by a word of its
// own that stands: it was moved to another machine, and runs there. Not by the last word either.
// It is once that one lets go without having said it would.
//
// Mutation: read neither, or let the last word through.
func TestANodeThatRunsElsewhereIsNotSaidToHaveFailed(t *testing.T) {
	t.Parallel()
	for name, holds := range map[string]func(*testing.T, *wayIn){
		"by its presence": func(_ *testing.T, w *wayIn) { w.live = []string{"node-b", "node-a"} },
		"by its word": func(t *testing.T, w *wayIn) {
			said := ordered("node-a", "elsewhere", coord.AwayRestart)
			said.State, said.Until = coord.AwayStarting, clockHere().DeadlineIn(3*awayTTL)
			w.leaves(t, said)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := &wayIn{Fleet: coordmem.NewFleet()}
				holds(t, w)
				before, _ := standsAs(t, w, "node-a")
				for _, starts := range []bool{true, false} {
					n := w.failing("stand-in")
					n.Start(t.Context())
					time.Sleep(awayTTL)
					n.Leave(t.Context(), starts)
					if after, _ := standsAs(t, w, "node-a"); after.Boot != before.Boot || after.State != before.State {
						t.Fatalf("the record says %+v, want what it said: %+v", after, before)
					}
				}
				n := w.failing("stand-in")
				n.Start(t.Context())
				t.Cleanup(func() { n.Leave(context.WithoutCancel(t.Context()), false) })
				synctest.Wait()
				// The one's presence goes, and the other's word lapses.
				w.is(func() { w.live = []string{"node-b"} })
				time.Sleep(3 * awayTTL)
				if entry, away := standsAs(t, w, "node-a"); !away || entry.State != coord.AwayFailed {
					t.Errorf("the record says %+v (standing: %v) once nothing else answers, want that its engine failed", entry, away)
				}
			})
		})
	}
}

// THE FLEET IS TOLD AS SOON AS IT CAN BE: what keeps an engine from running is often the way to
// it. A way that is lost is let go and made anew, and none is left behind.
//
// Mutation: try once, go on with the lost one, or keep it open.
func TestAFleetThatCannotBeReachedIsToldLater(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := &wayIn{Fleet: coordmem.NewFleet(), blocked: errStoreDown}
		n := w.failing("stand-in")
		n.Start(t.Context())
		time.Sleep(3 * awayTTL)
		synctest.Wait()
		if entry, away := standsAs(t, w.Fleet, "node-a"); away {
			t.Fatalf("the premise: the record says %+v and nothing reaches it", entry)
		}
		w.is(func() { w.blocked = nil })
		time.Sleep(awayTTL)
		synctest.Wait()
		if _, away := standsAs(t, w.Fleet, "node-a"); !away || w.made != 1 {
			t.Fatalf("the fleet can be reached and isn't told (over %d ways)", w.made)
		}
		w.is(func() { w.lost = errStoreDown })
		time.Sleep(3 * awayTTL)
		synctest.Wait()
		w.is(func() { w.lost = nil })
		time.Sleep(awayTTL)
		synctest.Wait()
		if _, away := standsAs(t, w.Fleet, "node-a"); !away || w.made < 2 || w.closed != w.made-1 {
			t.Errorf("told again: %v, with %d of %d ways closed, want a new way and all but that closed", away, w.closed, w.made)
		}
		n.Leave(t.Context(), true)
		if w.closed != w.made {
			t.Errorf("it left %d of %d ways open", w.made-w.closed, w.made)
		}
	})
}

// WHERE THE NEXT ENGINE IS SOMEBODY ELSE'S TO START, THE RECORD COUNTS: each failure follows
// the one before it until the node has started. A node with no fleet has nobody to tell.
//
// Mutation: count from one each time, or fail for want of a fleet.
func TestAFailureToldOnceFollowsTheOneBeforeIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := &wayIn{Fleet: coordmem.NewFleet()}
		first := time.Now().UTC()
		tell := func(boot string) {
			t.Helper()
			n := w.failing(boot)
			n.failed.Tries, n.failed.Since, n.failed.NextTry = 1, time.Now().UTC(), time.Time{}
			if err := n.TellOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		for i := range 3 {
			tell(fmt.Sprint(i))
			entry, away := standsAs(t, w, "node-a")
			if !away || entry.State != coord.AwayGone || entry.Failed == nil || entry.Failed.Tries != i+1 || !entry.Failed.Since.Equal(first) {
				t.Fatalf("after %d failures the record says %+v (standing: %v), want them counted from the first", i+1, entry, away)
			}
			time.Sleep(5 * time.Minute)
		}
		next := newAwayKept("node-a", "node-a:up", w, clockHere, awayTTL, func() int { return 0 })
		if err := next.takeOver(t.Context()); err != nil {
			t.Fatal(err)
		}
		next.start(t.Context())
		t.Cleanup(next.halt)
		next.started()
		synctest.Wait()
		tell("later")
		if entry, _ := standsAs(t, w, "node-a"); entry.Failed == nil || entry.Failed.Tries != 1 {
			t.Errorf("after a start the record says %+v, want the first failure of a new row", entry)
		}
		if w.closed != w.made {
			t.Errorf("it left %d of %d ways open", w.made-w.closed, w.made)
		}

		w.blocked = fmt.Errorf("reach the fleet: %w", jetstream.ErrNoFleet)
		if err := w.failing("alone").TellOnce(t.Context()); err != nil {
			t.Errorf("a node on its own = %v, want nobody told and nothing wrong", err)
		}
	})
}

// A NODE WHOSE CLOCK IS WRONG IS AWAY FOR AS LONG AS ANY OTHER: that may be what its engine
// failed at, and the others judge by the fleet's.
//
// Mutation: stamp the word by the node's own clock.
func TestAFailedNodeGoesByTheFleetsClock(t *testing.T) {
	t.Parallel()
	for name, ahead := range map[string]time.Duration{"behind the fleet": time.Hour, "ahead of it": -time.Hour} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := &wayIn{Fleet: coordmem.NewFleet()}
				w.Clock = func() time.Time { return time.Now().Add(ahead) }
				fleets := fleettime.New(w.Clock, nil)
				n := w.failing("stand-in")
				n.Start(t.Context())
				synctest.Wait()
				n.end()
				<-n.ended
				entry, _ := standsAs(t, w, "node-a")
				if !entry.Standing(fleets) {
					t.Errorf("by the fleet's clock its word has lapsed as it is said: %+v", entry)
				}
				time.Sleep(awayTTL + time.Second)
				if entry.Standing(fleets) {
					t.Errorf("by the fleet's clock its word stands past %v: %+v", awayTTL, entry)
				}
			})
		})
	}
}
