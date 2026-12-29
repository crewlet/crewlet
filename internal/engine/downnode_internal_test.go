package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/nodestart"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/statelog"
)

// wayIn is the way to a fleet's twins, which a case blocks.
type wayIn struct {
	*coordmem.Fleet
	broker *memory.Broker
	leases *coordmem.Backend
	mu     sync.Mutex
	// blocked and lost are what keeps the way from being made, and from being used, and hangs
	// is how many reads of the record go unanswered.
	blocked, lost error
	hangs         int
	// live is who holds a presence, by the node's id, beside those that the fleet's nodes hold.
	live         map[string]string
	made, closed int
	// writes sees each write of the record before it is made.
	writes func(coord.NodesAway)
	// unremoved is why nobody can say who was removed.
	unremoved error
}

// into is the way to f, from beside its nodes.
func into(f *toldFleet) *wayIn { return &wayIn{Fleet: f.record, broker: f.broker, leases: f.leases} }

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

func (w *wayIn) NodeRemoval(ctx context.Context, node string) (coord.NodeRemoval, bool, error) {
	w.mu.Lock()
	unread := w.unremoved
	w.mu.Unlock()
	if unread != nil {
		return coord.NodeRemoval{}, false, unread
	}
	return w.Fleet.NodeRemoval(ctx, node)
}

func (w *wayIn) SetNodesAway(ctx context.Context, away coord.NodesAway) (coord.NodesAway, bool, error) {
	if w.writes != nil {
		w.writes(away)
	}
	return w.Fleet.SetNodesAway(ctx, away)
}

// reach is the way as it is now.
func (w *wayIn) reach(ctx context.Context) (*fleetReached, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.blocked != nil {
		return nil, w.blocked
	}
	q := w.broker.Client()
	if err := q.Start(ctx); err != nil {
		return nil, err
	}
	wire, err := newNodeOrderWire(orderRing)
	if err != nil {
		return nil, err
	}
	w.made++
	return &fleetReached{records: w, orders: q, wire: wire,
		live: func(ctx context.Context) (map[string]coord.Lease, error) {
			held, err := w.leases.ListLive(ctx, coord.ClassNode)
			out := map[string]coord.Lease{}
			for _, lease := range held {
				node, _ := coord.NodeID(lease.Resource)
				out[node] = lease
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			for node, process := range w.live {
				out[node] = coord.Lease{Resource: coord.NodeResource(node), Owner: process}
			}
			return out, err
		},
		close: func() {
			_ = q.Stop(context.WithoutCancel(ctx))
			w.is(func() { w.closed++ })
		}}, nil
}

// failing is node-a, whose engine, process 1, failed the third time in a row, as the process called
// boot answers for it, until the case ends.
func (w *wayIn) failing(t *testing.T, boot string) *DownNode {
	t.Helper()
	at := time.Now().UTC()
	return w.down(t, boot, "node-a:1", coord.NodeFailure{Error: "no such key", Version: "v1", Tries: 3,
		Since: at.Add(-time.Minute), NextTry: at.Add(time.Hour)})
}

// stopped is node-a, which ada had stopped a minute ago, as the process called boot answers for it,
// until the case ends.
func (w *wayIn) stopped(t *testing.T, boot string) *DownNode {
	t.Helper()
	by := whoStopped(ordered("node-a", "1", coord.AwayStop))
	by.Since = by.Since.Add(-time.Minute)
	return w.down(t, boot, "", coord.NodeFailure{}).stoppedBy(*by)
}

// down is node-a as the process called boot answers for it, until the case ends, once the engine
// follows has failed.
func (w *wayIn) down(t *testing.T, boot, follows string, failed coord.NodeFailure) *DownNode {
	t.Helper()
	n := newDownNode("node-a", "node-a:"+boot, follows, failed, awayTTL,
		nodestart.Beside(filepath.Join(t.TempDir(), "crewlet.db")), w.reach)
	t.Cleanup(func() {
		if n.end != nil {
			n.end()
			<-n.ended
		}
		synctest.Wait()
		n.letGo(context.WithoutCancel(t.Context()), nil)
	})
	return n
}

// startsWhenAsked has n end once it was told to start, as what stands in for its engine
// does.
func startsWhenAsked(t *testing.T, n *DownNode) {
	t.Helper()
	go func() {
		select {
		case <-n.Asked():
			n.Leave(t.Context(), true)
		case <-t.Context().Done():
		}
	}()
}

// holdsTheStart keeps whatever says on the record that node-a's engine is started from it until let
// is called. It is called before anything writes there.
func (w *wayIn) holdsTheStart() (let func()) {
	said := make(chan struct{})
	w.writes = func(away coord.NodesAway) {
		if entry, _ := away.Of("node-a"); entry.State == coord.AwayGone {
			<-said
		}
	}
	return func() { close(said) }
}

// answeredOnceSaid is what ask, which has a node's engine started, is answered: nothing before the
// record says so, which let lets it.
func answeredOnceSaid(t *testing.T, let func(), ask func() (AwayNode, error)) AwayNode {
	t.Helper()
	var says AwayNode
	answered := make(chan error, 1)
	go func() {
		var err error
		says, err = ask()
		answered <- err
	}()
	synctest.Wait()
	if len(answered) > 0 {
		t.Error("it is answered before its last word is said")
	}
	let()
	if err := <-answered; err != nil {
		t.Fatal(err)
	}
	return says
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
				w := into(newToldFleet())
				before := goneFor(returnWithin)
				if ordered {
					w.leaves(t, before)
				}
				n := w.failing(t, "stand-in")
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
				w := into(newToldFleet())
				w.leaves(t, goneFor(returnWithin))
				n := w.failing(t, "stand-in")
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
				next := startsOn(t, w)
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

// FROM ITS FIRST START ON, A NODE WHOSE ENGINE CAN'T START IS NEVER OFF THE RECORD, though nobody
// told it to start: what stands in for the engine takes the word over from the start that failed.
//
// Mutation: take a start off the record as it fails; have what stands in wait for its word to lapse.
func TestAStartThatFailsIsFollowedByWhatStandsInForIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := into(newToldFleet())
		w.writes = func(away coord.NodesAway) {
			if _, on := away.Of("node-a"); !on {
				t.Errorf("the record is written without the node: %+v", away)
			}
		}
		began := time.Now()
		time.Sleep(time.Second)
		startsOn(t, w).fails(t)
		if entry, away := standsAs(t, w, "node-a"); !away {
			t.Fatalf("a start that failed holds nobody up before anything says so: %+v", entry)
		}
		n := w.failing(t, "stand-in")
		n.Start(t.Context())
		entry, away := standsAs(t, w, "node-a")
		if !away || entry.Reason != coord.AwayRestart || entry.State != coord.AwayFailed || entry.Boot != n.process ||
			entry.By != "" || !entry.Since.Equal(began.Add(time.Second)) {
			t.Errorf("the record says %+v (standing: %v), want what stands in for the engine saying that it failed", entry, away)
		}
	})
}

// AN ENGINE IS THE PROCESS IT IS TOLD THAT IT IS, so that whoever told it can say which one failed; and
// never one of another node, whose leases it would hold.
//
// Mutation: mint a name whatever it is told, or take any.
func TestAnEngineIsTheProcessItIsTold(t *testing.T) {
	t.Parallel()
	named := func(b *config.Bootstrap) { b.Node.ID = "node-a" }
	const told = "node-a:7d1f"
	e, _ := aRunningNodeBooted(t, nativeCleanupCompany, Options{Process: told}, named, nil)
	if err := e.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	lease, err := e.backends.Coord.Get(t.Context(), coord.NodeResource("node-a"))
	if err != nil || lease == nil || lease.Owner != told {
		t.Errorf("node-a's presence is held as %+v (%v), want by %s", lease, err, told)
	}
	for _, other := range []string{"node-b:7d1f", "node-a", "node-a:"} {
		if _, err := aNodeBooted(t, nativeCleanupCompany, Options{Process: other}, named, nil); err == nil ||
			!strings.Contains(err.Error(), strconv.Quote(other)) || !strings.Contains(err.Error(), `"node-a"`) {
			t.Errorf("node-a starts as %q: %v, want it refused, naming both", other, err)
		}
	}
}

// WHAT STANDS IN FOR THE ENGINE COUNTS ON FROM THE RECORD, whatever it has seen itself: a parent process
// that is new knows of none of the starts before, and of one that was killed nobody else does. It
// counts the one it stands in for once, however often it says so, and for how long the engine has
// been starting stays as the starts told it. A node that is still said to start was killed there,
// and nobody has counted that; but not where it is the word of the engine that failed, whose last
// one never landed.
//
// Mutation: say what this process has seen alone; count at each beat; forget the time; leave out
// the start that was killed, or count the one that failed for one.
func TestWhatStandsInCountsOnFromTheRecord(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		recorded, seen, want int
		starting             bool   // the record still says that it starts
		follows              string // the engine that failed, where that one had a name
	}{
		"by a new parent process":                  {recorded: 5, seen: 1, want: 6, follows: "node-a:1"},
		"by one that has seen more":                {recorded: 1, seen: 4, want: 4, follows: "node-a:1"},
		"where there was none before":              {seen: 1, want: 1, follows: "node-a:1"},
		"after a start that was killed":            {recorded: 5, seen: 1, want: 7, starting: true},
		"after one that was killed as another was": {recorded: 5, seen: 1, want: 7, starting: true, follows: "node-a:0"},
		"after the first, and that was killed":     {seen: 1, want: 2, starting: true},
		"where its last word never landed":         {recorded: 5, seen: 1, want: 6, starting: true, follows: "node-a:1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := into(newToldFleet())
				first := time.Now()
				before := goneFor(returnWithin)
				before.Trying = time.Minute
				if tc.starting {
					before.State, before.Until = coord.AwayStarting, clockHere().DeadlineIn(awayTTL)
				}
				if tc.recorded > 0 {
					before.Failed = &coord.NodeFailure{Error: "killed", Tries: tc.recorded, Since: first}
				}
				time.Sleep(time.Second)
				w.leaves(t, before)
				n := w.failing(t, "stand-in")
				n.failed.Tries, n.failed.Since, n.follows = tc.seen, time.Now().UTC(), tc.follows
				if tc.recorded == 0 && !tc.starting {
					first = n.failed.Since
				}
				says := func(state coord.AwayState) {
					t.Helper()
					entry, _ := standsAs(t, w, "node-a")
					if f := entry.Failed; entry.State != state || entry.Trying != time.Minute || f == nil ||
						f.Tries != tc.want || !f.Since.Equal(first) || f.Error != "no such key" {
						t.Fatalf("the record says %+v with %+v, want it %s after %d that failed since %v", entry, f, state,
							tc.want, first)
					}
				}
				n.Start(t.Context())
				if tc.starting && tc.follows != before.Boot {
					time.Sleep(2 * awayTTL) // Another process's word is let lapse.
				}
				for range 3 {
					says(coord.AwayFailed)
					time.Sleep(awayTTL)
				}
				n.Leave(t.Context(), true)
				says(coord.AwayGone)
			})
		})
	}
}

// WHAT AN ENGINE SAID OF THE FILES ENDS WITH IT. One that was killed while it took no work left it on the
// record, and what stands in for it has no engine that files could go through.
//
// Mutation: keep it.
func TestWhatStandsInSaysNothingOfTheFiles(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := into(newToldFleet())
		before := goneFor(awayTTL)
		before.State, before.Files = coord.AwayDrained, &coord.FilesStatus{Version: 7}
		w.leaves(t, before)
		n := w.failing(t, "stand-in")
		n.follows = before.Boot
		n.Start(t.Context())
		if entry, _ := standsAs(t, w, "node-a"); entry.State != coord.AwayFailed || entry.Files != nil {
			t.Errorf("the record says %+v, want that its engine failed and nothing of the files", entry)
		}
		n.Leave(t.Context(), true)
	})
}

// THE LAST WORD IS SAID WHEREVER THE FLEET CAN BE REACHED, though it comes while the one before it
// is still being said: it goes over the same way.
//
// Mutation: let go of a way whose word was cut short by the node's own end.
func TestTheLastWordFollowsOneThatWasCutShort(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := into(newToldFleet())
		n := w.failing(t, "stand-in")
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
		"by its presence": func(_ *testing.T, w *wayIn) {
			w.live = map[string]string{"node-b": "node-b:1", "node-a": "node-a:elsewhere"}
		},
		"by its word": func(t *testing.T, w *wayIn) {
			said := ordered("node-a", "elsewhere", coord.AwayRestart)
			said.State, said.Until = coord.AwayStarting, clockHere().DeadlineIn(3*awayTTL)
			w.leaves(t, said)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := into(newToldFleet())
				holds(t, w)
				before, _ := standsAs(t, w, "node-a")
				for _, starts := range []bool{true, false} {
					n := w.failing(t, "stand-in")
					n.Start(t.Context())
					time.Sleep(awayTTL)
					n.Leave(t.Context(), starts)
					if after, _ := standsAs(t, w, "node-a"); after.Boot != before.Boot || after.State != before.State {
						t.Fatalf("the record says %+v, want what it said: %+v", after, before)
					}
				}
				n := w.failing(t, "stand-in")
				n.Start(t.Context())
				t.Cleanup(func() { n.Leave(context.WithoutCancel(t.Context()), false) })
				synctest.Wait()
				// The one's presence goes, and the other's word lapses.
				w.is(func() { w.live = map[string]string{"node-b": "node-b:1"} })
				time.Sleep(3 * awayTTL)
				if entry, away := standsAs(t, w, "node-a"); !away || entry.State != coord.AwayFailed {
					t.Errorf("the record says %+v (standing: %v) once nothing else answers, want that its engine failed", entry, away)
				}
			})
		})
	}
}

// WHAT THE PROCESS BEFORE IT LEFT IS NOBODY'S, since its parent saw that one end. Where it was killed
// or ended itself, its presence and its entry stand for a while yet. The record says at once what
// became of the node all the same, and the node takes a start.
//
// Mutation: wait for either to lapse, or forget whom it follows where the node was stopped.
func TestWhatTheProcessBeforeItLeftIsNobodys(t *testing.T) {
	t.Parallel()
	for state, standsIn := range map[coord.AwayState]func(*wayIn, *testing.T, string) *DownNode{
		coord.AwayStopped: (*wayIn).stopped, coord.AwayFailed: (*wayIn).failing,
	} {
		for left, leave := range map[string]func(*testing.T, *wayIn){
			"presence": func(_ *testing.T, w *wayIn) { w.live = map[string]string{"node-a": "node-a:1"} },
			"entry": func(t *testing.T, w *wayIn) {
				said := ordered("node-a", "1", coord.AwayStop)
				said.State, said.Until = coord.AwayDrained, clockHere().DeadlineIn(awayTTL)
				w.leaves(t, said)
			},
		} {
			t.Run(string(state)+", past its "+left, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					f := newToldFleet()
					w, b := into(f), f.started(t, "node-b", nil)
					leave(t, w)
					n := standsIn(w, t, "stand-in")
					n.Start(t.Context())
					if entry, stands := standsAs(t, w, "node-a"); !stands || entry.State != state || entry.Boot != n.process {
						t.Fatalf("as its engine has ended the record says %+v (standing: %v), want it %s", entry, stands, state)
					}
					startsWhenAsked(t, n)
					if says, err := b.FleetNodes().Order(t.Context(), "node-a", start); err != nil || says.State != coord.AwayGone {
						t.Errorf("a start through another node is answered %+v (%v), want one under way", says, err)
					}
				})
			})
		}
	}
}

// THE FLEET IS TOLD AS SOON AS IT CAN BE: what keeps an engine from running is often the way to
// it. A way that is lost is let go and made anew, and none is left behind.
//
// Mutation: try once, go on with the lost one, or keep it open.
func TestAFleetThatCannotBeReachedIsToldLater(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := into(newToldFleet())
		w.blocked = errStoreDown
		n := w.failing(t, "stand-in")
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
		w := into(newToldFleet())
		first := time.Now().UTC()
		tell := func(boot string) {
			t.Helper()
			n := w.failing(t, boot)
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
		startsOn(t, w).started()
		synctest.Wait()
		tell("later")
		if entry, _ := standsAs(t, w, "node-a"); entry.Failed == nil || entry.Failed.Tries != 1 {
			t.Errorf("after a start the record says %+v, want the first failure of a new row", entry)
		}
		if w.closed != w.made {
			t.Errorf("it left %d of %d ways open", w.made-w.closed, w.made)
		}

		w.blocked = fmt.Errorf("reach the fleet: %w", jetstream.ErrNoFleet)
		if err := w.failing(t, "alone").TellOnce(t.Context()); err != nil {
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
				w := into(newToldFleet())
				w.Clock = func() time.Time { return time.Now().Add(ahead) }
				fleets := fleettime.New(w.Clock, nil)
				n := w.failing(t, "stand-in")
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

// WHOEVER HAS PUT RIGHT WHAT THE ENGINE FAILED AT HAS IT STARTED AT ONCE, from another node or at
// the node's own address, in the mode they name or else in the one its last start was asked for;
// a restart, which ends in the same start, does it too. The answer comes once the record says the
// same: a node on its way back, and nothing of what its last engine failed at.
//
// Mutation: answer before the last word is said, keep the failure, start an engine at work where
// one for maintenance failed, or take one of the two orders alone.
func TestAFailedNodeIsStartedByWhoeverAsks(t *testing.T) {
	t.Parallel()
	for door, at := range map[string]func(*testing.T, *toldFleet, *DownNode) func(context.Context, NodeOrder) (AwayNode, error){
		"from another node": func(t *testing.T, f *toldFleet, _ *DownNode) func(context.Context, NodeOrder) (AwayNode, error) {
			b := f.started(t, "node-b", nil)
			return func(ctx context.Context, order NodeOrder) (AwayNode, error) {
				return b.FleetNodes().Order(ctx, "node-a", order)
			}
		},
		"at its own address": func(_ *testing.T, _ *toldFleet, n *DownNode) func(context.Context, NodeOrder) (AwayNode, error) {
			return n.Order
		},
	} {
		for name, mode := range map[string]struct {
			op                 NodeOp
			asked, named, want statelog.MaintenanceMode
		}{
			"as usual":                    {op: NodeStart},
			"by a restart":                {op: NodeRestart},
			"in the mode asked for":       {op: NodeStart, asked: statelog.ModeMaintenance, want: statelog.ModeMaintenance},
			"in the one the order names":  {op: NodeStart, asked: statelog.ModeMaintenance, named: statelog.ModeNormal, want: statelog.ModeNormal},
			"in the only one anybody did": {op: NodeStart, named: statelog.ModeMaintenance, want: statelog.ModeMaintenance},
		} {
			t.Run(door+" "+name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					f := newToldFleet()
					w := into(f)
					n := w.failing(t, "stand-in")
					if err := n.starts.AskMode(mode.asked); err != nil {
						t.Fatal(err)
					}
					order, let := at(t, f, n), w.holdsTheStart()
					n.Start(t.Context())
					startsWhenAsked(t, n)
					if entry, away := standsAs(t, w, "node-a"); !away || entry.State != coord.AwayFailed {
						t.Fatalf("the premise: the record says %+v (standing: %v)", entry, away)
					}
					before := time.Now()
					says := answeredOnceSaid(t, let, func() (AwayNode, error) {
						return order(t.Context(), NodeOrder{Op: mode.op, Mode: mode.named, By: ada})
					})
					entry, away := standsAs(t, w, "node-a")
					if !away || entry.Reason != coord.AwayRestart || entry.State != coord.AwayGone || entry.Failed != nil ||
						entry.By != "ada" || entry.OperatorID != "op-1" || entry.Mode != string(mode.want) {
						t.Errorf("the record says %+v (standing: %v), want the start that ada asked for under way", entry, away)
					}
					if want := awayNode(entry, clockHere()); says != want {
						t.Errorf("whoever asked is answered %+v, want what the record says, %+v", says, want)
					}
					if kept, err := n.starts.AskedMode(); err != nil || kept != mode.want {
						t.Errorf("the next start was asked for %q (%v), want %q", kept, err, mode.want)
					}
					if waited := time.Since(before); waited > 0 {
						t.Errorf("the engine was started %v after it was asked for", waited)
					}
				})
			})
		}
	}
}

// startsNowhere is the files of a node that can keep none: beside a folder that is a file, which
// refuses root's write too.
func startsNowhere(t *testing.T) nodestart.Files {
	t.Helper()
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return nodestart.Beside(filepath.Join(file, "crewlet.db"))
}

// A NODE WHOSE ENGINE CAN'T RUN IS STARTED ONCE AND NEVER DRAINED: it runs nothing to drain, and
// whoever has it started again is told what the first was, but in another mode. A start that can't
// be made in the mode it names isn't taken either, or the engine would come up at work where
// somebody asked for maintenance.
//
// Mutation: take a drain for a start, take a second one or refuse it, or start in whatever mode
// there is.
func TestAFailedNodeIsStartedOnceAndNeverDrained(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		n := into(newToldFleet()).failing(t, "stand-in")
		n.Start(t.Context())
		synctest.Wait()
		for _, tc := range []struct {
			order NodeOrder
			want  error
		}{
			{drain, ErrNodeRestarting},
			{NodeOrder{Op: "explode", By: ada}, ErrInvalidNodeOrder},
			{NodeOrder{Op: NodeStart, Mode: "asleep", By: ada}, ErrInvalidNodeOrder},
			{NodeOrder{Op: NodeStart, Force: true, By: ada}, ErrInvalidNodeOrder},
		} {
			if _, err := n.Order(t.Context(), tc.order); !errors.Is(err, tc.want) {
				t.Errorf("%+v is answered %v, want %v", tc.order, err, tc.want)
			}
		}
		n.starts = startsNowhere(t)
		if _, err := n.Order(t.Context(), NodeOrder{Op: NodeStart, Mode: statelog.ModeMaintenance, By: ada}); err == nil {
			t.Error("a start whose mode couldn't be kept was taken")
		}
		if n.asked.is() {
			t.Fatal("the engine is started for an order that was refused")
		}
		// THAT SAME FOLDER may be what the engine fails at, and is no reason to refuse a start
		// that asks nothing of it.
		startsWhenAsked(t, n)
		first, err := n.Order(t.Context(), start)
		if err != nil {
			t.Errorf("a start as usual is answered %v", err)
		}
		bo := start
		bo.By.Name = "bo"
		if again, err := n.Order(t.Context(), bo); err != nil || again != first {
			t.Errorf("a second one is answered %+v (%v), want what the first was: %+v", again, err, first)
		}
		if _, err := n.Order(t.Context(), NodeOrder{Op: NodeStart, Mode: statelog.ModeMaintenance, By: ada}); !errors.Is(err, ErrNodeStarting) {
			t.Errorf("one in another mode is answered %v, want that the node is starting", err)
		}
	})
}

// A STOP OUTRANKS A START here as it does an engine's restart: whoever asked is told, and the node
// owes nobody its return.
//
// Mutation: answer the order as taken, or leave it on the record.
func TestAFailedNodeThatIsStoppedIsNotStarted(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := into(newToldFleet())
		n := w.failing(t, "stand-in")
		n.Start(t.Context())
		synctest.Wait()
		answered := make(chan error, 1)
		go func() {
			_, err := n.Order(t.Context(), start)
			answered <- err
		}()
		<-n.Asked()
		n.Leave(t.Context(), false)
		if err := <-answered; !errors.Is(err, ErrNodeStopping) {
			t.Errorf("the start is answered %v, want that the node is stopping", err)
		}
		if entry, away := standsAs(t, w, "node-a"); away {
			t.Errorf("a node that was stopped is on the record: %+v", entry)
		}
		if _, err := n.Order(t.Context(), start); !errors.Is(err, ErrNodeStopping) {
			t.Errorf("a start of a node that was stopped is answered %v", err)
		}
	})
}

// A NODE TAKES ORDERS BY THE TIME IT IS SAID TO HAVE FAILED, since whoever reads that may give one
// at once. One that another process answers for takes none: whoever asks believes the first to
// answer.
//
// Mutation: say it first, take them beside the other, or go on taking them once it is there.
func TestAFailedNodeTakesOrdersForAsLongAsItAnswersForItself(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		asks := f.broker.Client()
		if err := asks.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = asks.Stop(context.WithoutCancel(t.Context())) })
		taken := func() int {
			answers, err := asks.Ask(t.Context(), nodeOrderSubject("node-a"), []byte("no order"), 1)
			if err != nil && !errors.Is(err, queue.ErrNobodyServes) {
				t.Error(err)
			}
			return len(answers)
		}
		w := into(f)
		w.live = map[string]string{"node-a": "node-a:elsewhere"}
		var writes int
		w.writes = func(coord.NodesAway) {
			if writes++; taken() != 1 {
				t.Error("the node is said to have failed, and takes no order")
			}
		}
		n := w.failing(t, "stand-in")
		n.Start(t.Context())
		synctest.Wait()
		if taken() != 0 || writes != 0 {
			t.Fatalf("beside the process that answers for the node it takes orders, or wrote the record %d times", writes)
		}
		w.is(func() { w.live = nil })
		time.Sleep(awayTTL)
		synctest.Wait()
		if writes == 0 || taken() != 1 {
			t.Fatalf("nothing else answers for the node, and it wrote the record %d times and takes %d orders", writes, taken())
		}
		w.is(func() { w.live = map[string]string{"node-a": "node-a:elsewhere"} })
		time.Sleep(awayTTL)
		synctest.Wait()
		if taken() != 0 {
			t.Error("another process answers for the node, and this one goes on taking its orders")
		}
	})
}

// A RESTART IS ANSWERED BY THE FLEET'S CLOCK, or a node whose own runs ahead would be said to be
// overdue as it goes. Where nothing reaches the fleet its own is all there is, and serves.
//
// Mutation: judge the answer by the node's own clock.
func TestARestartOfAFailedNodeIsJudgedByTheFleetsClock(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ahead   time.Duration
		blocked error
	}{
		"behind the fleet": {ahead: time.Hour}, "ahead of it": {ahead: -time.Hour}, "cut off from it": {blocked: errStoreDown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := into(newToldFleet())
				w.blocked = tc.blocked
				w.Clock = func() time.Time { return time.Now().Add(tc.ahead) }
				n := w.failing(t, "stand-in")
				n.Start(t.Context())
				startsWhenAsked(t, n)
				synctest.Wait()
				if says, err := n.Order(t.Context(), restart); err != nil || says.Overdue || says.State != coord.AwayGone {
					t.Errorf("the restart is answered %+v (%v), want a node that is due back", says, err)
				}
				if entry, _ := standsAs(t, w, "node-a"); tc.blocked == nil && !entry.Standing(fleettime.New(w.Clock, nil)) {
					t.Errorf("by the fleet's clock the node was due back before it went: %+v", entry)
				}
			})
		})
	}
}

// A NODE THAT WAS STOPPED SAYS SO FOR AS LONG AS SOMETHING ANSWERS FOR IT, with who has it so, and
// since when, and holds nobody up. Once nothing does, it is on the record still, as one whose start
// is up to its machine. The engine's last word is what is known of it before that.
//
// Mutation: say it once; hold another node up by it; take it off the record as its word lapses, or
// say that it failed.
func TestAStoppedNodeSaysSoForAsLongAsSomethingAnswersForIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		w := into(f)
		b := f.started(t, "node-b", nil)
		n := w.stopped(t, "stand-in")
		w.leaves(t, isDown(n.told, clockHere().DeadlineIn(awayTTL)))
		want := *n.Stays()
		n.Start(t.Context())
		for range 5 {
			time.Sleep(awayTTL)
			entry, stands := standsAs(t, w, "node-a")
			if !stands || entry.State != coord.AwayStopped || entry.Reason != coord.AwayStop || entry.Boot != n.process ||
				entry.Failed != nil || *whoStopped(entry) != want {
				t.Fatalf("the record says %+v (standing: %v), want a node that %+v had stopped", entry, stands, want)
			}
			if others, err := b.away.others(t.Context(), standsAway); err != nil || len(others) > 0 {
				t.Fatalf("it holds another node up: %+v (%v)", others, err)
			}
		}
		if stays := n.Stays(); n.asked.is() || stays == nil || *stays != want {
			t.Errorf("nobody told it anything, and it says to stay down for %+v (told: %v), want for %+v", stays, n.asked.is(), want)
		}
		n.end()
		<-n.ended
		time.Sleep(awayTTL + time.Second)
		away, err := b.FleetNodes().Away(t.Context())
		if err != nil || len(away) != 1 || away[0].State != coord.AwayStopped || !away[0].Overdue {
			t.Errorf("the fleet says %+v is away (%v), want a stopped node that nothing answers for", away, err)
		}
	})
}

// A STOPPED NODE IS STARTED BY WHOEVER ASKS, once, in the mode they name, from another node or at its
// own address, and told nothing else: it has no work to give up, and to stop is what it does. What
// it was stopped by is over with the start, which the record says is under way as it is answered.
//
// Mutation: answer before that is said; end for a stop it was told already, or make whoever says it
// again the one who stopped it; take a drain; go on saying that it stays down.
func TestAStoppedNodeIsStartedByWhoeverAsks(t *testing.T) {
	t.Parallel()
	for door, from := range map[string]bool{"from another node": true, "at its own address": false} {
		for name, order := range map[string]NodeOrder{
			"by a start": start, "by a restart": restart, "in a mode": {Op: NodeStart, Mode: statelog.ModeMaintenance, By: ada},
		} {
			t.Run(door+" "+name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					f := newToldFleet()
					w := into(f)
					n := w.stopped(t, "stand-in")
					tell := n.Order
					if from {
						b := f.started(t, "node-b", nil)
						tell = func(ctx context.Context, order NodeOrder) (AwayNode, error) {
							return b.FleetNodes().Order(ctx, "node-a", order)
						}
					}
					let := w.holdsTheStart()
					n.Start(t.Context())
					before, _ := standsAs(t, w, "node-a")
					for told, want := range map[NodeOp]error{NodeStop: nil, NodeDrain: ErrNodeStopped} {
						bo := NodeOrder{Op: told, By: ada}
						bo.By.Name = "bo"
						says, err := tell(t.Context(), bo)
						if !errors.Is(err, want) || err == nil && (says.By != "ada" || !says.Since.Equal(before.Since)) {
							t.Errorf("a %s is answered %+v (%v), want %v", told, says, err, want)
						}
					}
					if synctest.Wait(); n.asked.is() {
						t.Fatal("what stands in for the engine ends, though the node does already what it was told")
					}

					startsWhenAsked(t, n)
					says := answeredOnceSaid(t, let, func() (AwayNode, error) { return tell(t.Context(), order) })
					entry, away := standsAs(t, w, "node-a")
					if !away || entry.State != coord.AwayGone || entry.Reason != coord.AwayRestart || entry.Mode != string(order.Mode) ||
						entry.By != "ada" || !entry.Since.After(before.Since) || says != awayNode(entry, clockHere()) {
						t.Errorf("whoever asked is told %+v and the record says %+v (standing: %v), want both a start under way",
							says, entry, away)
					}
					if kept, err := n.starts.AskedMode(); err != nil || kept != order.Mode || n.Stays() != nil {
						t.Errorf("its engine is started in the mode %q (%v), or stays down for %+v", kept, err, n.Stays())
					}
				})
			})
		}
	}
}

// AN ENGINE THAT FAILS IS STARTED NO MORE ONCE SOMEBODY STOPS ITS NODE, which needs nobody's leave: the
// node is down already. It is a stopped one from then on, whatever its engine failed at, and until
// something stands in for it as one, nobody is asked. Once somebody has it started it runs as its
// command line says: what asked for another mode ended with the stop.
//
// Mutation: judge it by who else is there, or take it for a start; keep why it failed; stand past
// the process that said it; take a start before the next one is there; keep the mode, or refuse
// the stop where it can't be forgotten.
func TestAFailedNodeThatSomebodyStopsStaysDown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		w := into(f)
		w.leaves(t, goneFor(returnWithin))
		n, b := w.failing(t, "stand-in"), f.started(t, "node-b", nil)
		if err := n.starts.AskMode(statelog.ModeMaintenance); err != nil {
			t.Fatal(err)
		}
		n.Start(t.Context())
		startsWhenAsked(t, n)
		synctest.Wait()
		bo := stop
		bo.By.Name = "bo"
		says, err := b.FleetNodes().Order(t.Context(), "node-a", bo)
		if err != nil || says.State != coord.AwayStopped || says.By != "bo" || says.Failed != nil {
			t.Fatalf("the stop is answered %+v (%v), want a node that bo stopped", says, err)
		}
		if stays := n.Stays(); !n.asked.is() || stays == nil || stays.By != "bo" || !stays.Since.Equal(says.Since) {
			t.Errorf("what stands in for its engine ends: %v, for a node that stays down for %+v", n.asked.is(), stays)
		}
		entry, stands := standsAs(t, w, "node-a")
		if want := isDown(n.told, entry.Until); !stands || !reflect.DeepEqual(entry, want) {
			t.Errorf("the record says %+v (standing: %v), want %+v until something stands in for the engine", entry, stands, want)
		}
		if _, err := n.Order(t.Context(), start); !errors.Is(err, ErrNodeStopping) {
			t.Errorf("a start as it ends is answered %v, want that the node is stopping", err)
		}
		if again, err := n.Order(t.Context(), stop); err != nil || again.By != "bo" {
			t.Errorf("a second stop is answered %+v (%v), want what the first was", again, err)
		}
		if mode, err := n.starts.AskedMode(); err != nil || mode != "" {
			t.Errorf("the next start is asked to run in the mode %q (%v), want none", mode, err)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		n := into(newToldFleet()).failing(t, "stand-in")
		n.starts = startsNowhere(t)
		n.Start(t.Context())
		startsWhenAsked(t, n)
		if says, err := n.Order(t.Context(), stop); err != nil || says.State != coord.AwayStopped {
			t.Errorf("a stop of a node whose folder can't be written is answered %+v (%v)", says, err)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		n := into(newToldFleet()).failing(t, "stand-in")
		n.Start(t.Context())
		answered := make(chan error, 1)
		go func() {
			_, err := n.Order(t.Context(), stop)
			answered <- err
		}()
		<-n.Asked()
		if _, err := n.Order(t.Context(), start); !errors.Is(err, ErrNodeStopping) {
			t.Errorf("a start of a node that was just told to stop is answered %v, want that the node is stopping", err)
		}
		n.Leave(t.Context(), true)
		if err := <-answered; err != nil || n.Stays() == nil {
			t.Errorf("the stop is answered %v, and the node stays down for %+v", err, n.Stays())
		}
	})
}

// A REMOVED NODE WHOSE ENGINE FAILS STAYS DOWN, as if whoever removed it had had it stopped: an engine
// that fails before it reaches the others never hears of that, and none of them could go while it is
// tried again and again. One that is only to go, that somebody has back or of which nobody can say
// goes on as any that failed, and the fleet is told of it all the same. Its log says each once.
//
// Mutation: never ask, or only as it begins, or on and on; go by a removal that is only asked for; have
// it stay down, or say nothing of it, where that can't be read; forget whose word that was, or that it
// stops; have the log say either at each beat, or never.
func TestARemovedNodeWhoseEngineFailsStaysDown(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		w := into(newToldFleet())
		n := w.failing(t, "stand-in")
		n.Start(t.Context())
		startsWhenAsked(t, n)
		tried := func(when string) {
			t.Helper()
			time.Sleep(awayTTL)
			if entry, stands := standsAs(t, w, "node-a"); !stands || entry.State != coord.AwayFailed || n.asked.is() {
				t.Errorf("%s the record says %+v (standing: %v), and it stays down for %+v", when, entry, stands, n.Stays())
			}
		}
		asksFor(t, w, nil, "node-a")
		tried("as it is only to go")
		w.is(func() { w.unremoved = errStoreDown })
		cameTo(t, w.Fleet, "node-a", coord.RemovalLeaves)
		tried("while nobody can say")
		w.is(func() { w.unremoved = nil })
		time.Sleep(awayTTL)
		stays := n.Stays()
		if entry, stands := standsAs(t, w, "node-a"); !stands || entry.State != coord.AwayStopped || entry.By != "ada" || entry.Failed != nil || stays == nil || stays.By != "ada" {
			t.Errorf("once it was removed the record says %+v (standing: %v), and it stays down for %+v", entry, stands, stays)
		}
		w.stopped(t, "caretaker").Start(t.Context()) // Which stays down as it is, and has nothing to ask.
		time.Sleep(awayTTL)
	})
	says := map[any][]any{}
	for _, line := range logs.records(t) {
		says[line["msg"]] = append(says[line["msg"]], line["by"])
	}
	if unread, stays := says["node_removal_unread"], says["node_ordered"]; len(unread) != 1 || !slices.Equal(stays, []any{"ada"}) {
		t.Errorf("the log says %d times that its removal can't be read, and that it stays down by the word of %v, want each once, and that of ada",
			len(unread), stays)
	}
}

// A REMOVED NODE THAT NOTHING STANDS IN FOR OWES NOBODY A RETURN: whatever starts it again finds out that
// it was removed, however often it fails before that. Where nobody can say, it is owed as any.
//
// Mutation: say that it comes back; leave what it said before; say nothing where its removal can't be read.
func TestARemovedNodeThatFailsAloneIsNotOwedBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := into(newToldFleet())
		asksFor(t, w, func(is *coord.NodeRemoval) { is.Step = coord.RemovalLeaves }, "node-a")
		for i, unread := range []error{errStoreDown, nil} {
			w.unremoved = unread
			if err := w.failing(t, fmt.Sprint(i)).TellOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			if entry, stands := standsAs(t, w, "node-a"); stands != (unread != nil) {
				t.Errorf("with its removal unread for %v the record says %+v (standing: %v)", unread, entry, stands)
			}
		}
	})
}

// A STOPPED NODE WHOSE MACHINE STOPS TOO IS STOPPED STILL, and nothing answers for it. One that was
// just told to start owes nobody that: whoever asked hears that it is stopping.
//
// Mutation: take the first off the record, or have it stand; leave the second on it, or say that it
// started.
func TestAStoppedNodeWhoseMachineStopsToo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := into(newToldFleet())
		n := w.stopped(t, "stand-in")
		n.Start(t.Context())
		synctest.Wait()
		n.Leave(t.Context(), false)
		if entry, stands := standsAs(t, w, "node-a"); stands || entry.State != coord.AwayStopped || entry.By != "ada" {
			t.Errorf("the record says %+v (standing: %v), want ada's stop, which nothing answers for", entry, stands)
		}

		n = w.stopped(t, "stand-in-2")
		n.Start(t.Context())
		synctest.Wait()
		answered := make(chan error, 1)
		go func() {
			_, err := n.Order(t.Context(), start)
			answered <- err
		}()
		<-n.Asked()
		n.Leave(t.Context(), false)
		if err := <-answered; !errors.Is(err, ErrNodeStopping) {
			t.Errorf("the start is answered %v, want that the node is stopping", err)
		}
		if entry, _ := standsAs(t, w, "node-a"); entry.Node != "" {
			t.Errorf("a node that somebody had started again is on the record: %+v", entry)
		}
	})
}
