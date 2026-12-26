package engine

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
)

// heardFleet is node-b, which asks about node-a, over a fleet's stores in a bubble.
type heardFleet struct {
	*Engine
	leases *leasesDown
	rows   map[string]*stateLog
}

// leasesDown is the leases' store, which answers no read while down.
type leasesDown struct {
	coord.Backend
	down atomic.Bool
}

func (l *leasesDown) Get(ctx context.Context, resource string) (*coord.Lease, error) {
	if l.down.Load() {
		return nil, errStoreDown
	}
	return l.Backend.Get(ctx, resource)
}

func (l *leasesDown) ListLive(ctx context.Context, class coord.Class) ([]coord.Lease, error) {
	if l.down.Load() {
		return nil, errStoreDown
	}
	return l.Backend.ListLive(ctx, class)
}

func newHeardFleet(t *testing.T) heardFleet {
	t.Helper()
	fleet, leases := coordmem.NewFleet(), &leasesDown{Backend: coordmem.New()}
	e := archiveAsker(t, startedQueue(t, memory.NewBroker()), "")
	e.backends.Coord, e.backends.Fleet = leases, fleet
	t.Cleanup(e.stopSilences)
	return heardFleet{e, leases, map[string]*stateLog{
		"node-a": {fleet: fleet, nodeID: "node-a"}, "node-b": {fleet: fleet, nodeID: "node-b"}}}
}

// beat has each of nodes write its row once a heartbeat for d.
func (f heardFleet) beat(t *testing.T, d time.Duration, nodes ...string) {
	t.Helper()
	for range d / statelog.PositionHeartbeat {
		time.Sleep(statelog.PositionHeartbeat)
		for _, node := range nodes {
			f.rows[node].publishPositions(t.Context())
		}
	}
}

// waits reports whether node-a is waited for, which the box's holder and the launch that wants
// the box it keeps answer alike, and in how long it is given up.
func (f heardFleet) waits(t *testing.T) (bool, time.Duration) {
	t.Helper()
	host, err := f.boxHost(t.Context(), "node-a")
	if err != nil || host.Boot != "" {
		t.Fatalf("the box's host is %+v (%v), want one that runs no engine", host, err)
	}
	moved := f.moveKept(t.Context(), askedFor)
	keeper, waits := errors.AsType[*keeperAwaited](moved.unread)
	if waits != (host.Awaited != "") || !waits && moved != (movedBox{loss: executorkeep.BoxKeeperGone}) {
		t.Fatalf("the holder is told %+v and the launch %+v of one node", host, moved)
	}
	if !waits {
		return false, 0
	}
	return true, keeper.left
}

// A NODE THAT WENT WITHOUT A WORD IS GONE ONCE IT HAS BEEN SILENT FOR THE HOST GRACE, counted from
// the last row it wrote, whoever asks first and however late. One that keeps no row is counted from
// when it was first missed, and after the whole company was down, or its store, nobody has been
// silent for longer than somebody was there to hear.
//
// Mutation: take a node that no record names for gone; count from the first look alone, or by the
// register alone; go by a row's age without asking who else was heard.
func TestASilentNodeIsGoneOnceTheHostGraceIsOver(t *testing.T) {
	t.Parallel()
	const grace, long = sandbox.DefaultHostGrace, 20 * time.Minute
	for name, tc := range map[string]struct {
		before func(*testing.T, heardFleet)
		left   time.Duration
	}{
		"it wrote its last row ten minutes ago": {func(t *testing.T, f heardFleet) {
			f.beat(t, long, "node-a", "node-b")
			f.beat(t, 10*time.Minute, "node-b")
		}, grace - 10*time.Minute},
		"it wrote it just now": {func(t *testing.T, f heardFleet) { f.beat(t, long, "node-a", "node-b") }, grace},
		"it keeps no row":      {func(t *testing.T, f heardFleet) { f.beat(t, long, "node-b") }, grace},
		"it wrote it long ago": {func(t *testing.T, f heardFleet) {
			f.beat(t, long, "node-a", "node-b")
			f.beat(t, long, "node-b")
		}, 0},
		"the whole company was down for a night": {func(t *testing.T, f heardFleet) {
			f.beat(t, long, "node-a", "node-b")
			time.Sleep(8 * time.Hour)
			f.beat(t, time.Minute, "node-b")
		}, grace - time.Minute + statelog.PositionHeartbeat},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newHeardFleet(t)
				tc.before(t, f)
				waits, left := f.waits(t)
				if waits != (tc.left > 0) || left != tc.left {
					t.Fatalf("asked about, it is waited for: %v, for %v more, want %v", waits, left, tc.left)
				}
				if !waits {
					return
				}
				f.beat(t, tc.left-statelog.PositionHeartbeat, "node-b")
				if waits, _ := f.waits(t); !waits {
					t.Error("a heartbeat before the grace is over it is gone")
				}
				f.beat(t, statelog.PositionHeartbeat, "node-b")
				if waits, left := f.waits(t); waits {
					t.Errorf("once the grace is over it is waited for, for %v more", left)
				}
			})
		})
	}
}

// A NODE THAT WHAT RUNS IT STOPS AND STARTS AGAIN IS WAITED FOR IN BETWEEN, though it takes its entry
// off as it ends and gives its lease up: nobody but a person says that a node stays down.
//
// Mutation: take a node that no record names for gone.
func TestANodeStoppedByWhatRunsItIsWaitedForUntilItIsBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newHeardFleet(t)
		before := awayOn(t, f.backends.Fleet, "node-a", "1")
		before.fails(t)
		if entry, on := standsAs(t, f.backends.Fleet, "node-a"); on {
			t.Fatalf("the premise: the record names a node whose process was stopped: %+v", entry)
		}
		if waits, left := f.waits(t); !waits || left != sandbox.DefaultHostGrace {
			t.Errorf("between its two processes it is waited for: %v, for %v more, want the host grace", waits, left)
		}
		startsOn(t, f.backends.Fleet)
		synctest.Wait()
		if host, err := f.boxHost(t.Context(), "node-a"); err != nil || host.Awaited != "is starting again" {
			t.Errorf("as its next process starts the box's host is %+v (%v), want one that starts again", host, err)
		}
	})
}

// A NODE IS SILENT FOR NO LONGER THAN SINCE IT WAS SEEN TO RUN, however old the last row it wrote: one
// that gave up `data` runs on and writes none.
//
// Mutation: go by the register's row, whatever this process saw since.
func TestANodeSeenToRunSinceItsLastRowIsSilentFromThenOn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newHeardFleet(t)
		f.beat(t, 20*time.Minute, "node-a", "node-b")
		f.beat(t, 20*time.Minute, "node-b")
		holdsPresence(t, f.leases, "node-a", "node-a:1")
		if host, err := f.boxHost(t.Context(), "node-a"); err != nil || host.Boot != "node-a:1" {
			t.Fatalf("the premise: the box's host is %+v (%v), want one that runs", host, err)
		}
		lease, err := f.leases.Get(t.Context(), coord.NodeResource("node-a"))
		if err != nil || lease == nil {
			t.Fatalf("node-a's lease = %v, %v", lease, err)
		}
		if released, err := f.leases.Release(t.Context(), lease.Resource, lease.Owner, lease.Epoch); err != nil || !released {
			t.Fatalf("Release = %v, %v", released, err)
		}
		time.Sleep(time.Minute)
		if waits, left := f.waits(t); !waits || left != sandbox.DefaultHostGrace-time.Minute {
			t.Errorf("a minute after it ran it is waited for: %v, for %v more, want the rest of the grace", waits, left)
		}
	})
}

// ONLY A SILENCE HEARD WHOLE COUNTS: a node without a row that was back between two asks minutes
// apart begins another, and so it does where its records couldn't be read for a while.
//
// Mutation: look for it only as somebody asks, or keep the count across looks that failed.
func TestASilenceBeginsAgainWhereTheNodeWasOrMayHaveBeenBack(t *testing.T) {
	t.Parallel()
	for name, between := range map[string]func(*testing.T, heardFleet){
		"it was back for a minute": func(t *testing.T, f heardFleet) {
			lease, _, err := f.leases.TryAcquire(t.Context(), coord.NodeResource("node-a"),
				coord.AcquireOptions{Owner: "node-a:2", TTL: time.Minute})
			if err != nil || lease == nil {
				t.Fatalf("node-a's lease = %v, %v", lease, err)
			}
			time.Sleep(time.Minute + silenceLook)
		},
		"the store was away": func(t *testing.T, f heardFleet) {
			f.leases.down.Store(true)
			time.Sleep(silenceGap + silenceLook)
			f.leases.down.Store(false)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newHeardFleet(t)
				if waits, left := f.waits(t); !waits || left != sandbox.DefaultHostGrace {
					t.Fatalf("missed first now, it is waited for: %v, for %v more", waits, left)
				}
				time.Sleep(4 * time.Minute)
				synctest.Wait()
				between(t, f)
				synctest.Wait()
				if waits, left := f.waits(t); !waits || left < sandbox.DefaultHostGrace-silenceLook {
					t.Errorf("silent anew, it is waited for: %v, for %v more, want the whole grace", waits, left)
				}
			})
		})
	}
}

// NOT KNOWN IS NOT GONE: where the register can't be read, the node is neither waited for as silent
// nor let go, and the message that wants its box waits.
//
// Mutation: count by the looks alone where the register fails.
func TestASilenceNobodyCanTellDecidesNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newHeardFleet(t)
		f.backends.Fleet = registerUnread{f.backends.Fleet}
		if host, err := f.boxHost(t.Context(), "node-a"); !errors.Is(err, errStoreDown) {
			t.Errorf("the box's holder is told %+v (%v), want what failed", host, err)
		}
		if moved := f.moveKept(t.Context(), askedFor); !errors.Is(moved.unread, errStoreDown) {
			t.Errorf("the ask ended %+v, want its message to wait", moved)
		}
	})
}

// registerUnread is a fleet's store whose positions register can't be read.
type registerUnread struct{ wholeFleet }

func (registerUnread) Positions(context.Context) ([]coord.NodePositions, error) {
	return nil, errStoreDown
}

// THE LOOKS END: at the first with nobody left to look for, asked about too long ago or back, and
// with the engine. And they hold no more nodes than their bound, the one asked about last kept.
//
// Mutation: look on for a node nobody asks about, start the looks again once stopped, or count any
// number of nodes.
func TestTheLooksForSilentNodesEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newHeardFleet(t)
		looking := func() (nodes int, looks bool) {
			f.silences.mu.Lock()
			defer f.silences.mu.Unlock()
			for _, n := range f.silences.nodes {
				if !n.found.IsZero() {
					nodes++
				}
			}
			return nodes, f.silences.looks != nil
		}
		f.waits(t)
		if nodes, looks := looking(); nodes != 1 || !looks {
			t.Fatalf("asked about one node, %d are looked for (%v)", nodes, looks)
		}
		time.Sleep(silenceAsked + 2*silenceLook)
		synctest.Wait()
		if nodes, looks := looking(); nodes != 0 || looks {
			t.Errorf("asked about no more, %d are looked for (%v)", nodes, looks)
		}
		for i := range silencesMost + 1 {
			f.noteSilence(t.Context(), fmt.Sprintf("node-%d", i), false)
			time.Sleep(time.Millisecond)
		}
		if nodes, _ := looking(); nodes != silencesMost || f.silences.nodes["node-0"] != nil {
			t.Errorf("%d nodes are looked for, the first of them among them: %v", nodes, f.silences.nodes["node-0"] != nil)
		}
		f.stopSilences()
		f.noteSilence(t.Context(), "node-a", false)
		if _, looks := looking(); looks {
			t.Error("the engine stopped, and the looks go on")
		}
	})
}
