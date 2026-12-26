package engine

import (
	"context"
	"errors"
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

// heardFleet is node-b, which asks about node-a, over a fleet's stores in a bubble: a and b write
// the row a node with `data` writes at each heartbeat, and aClock the one node-a writes without.
type heardFleet struct {
	*Engine
	a, b, aClock func(context.Context)
}

func newHeardFleet(t *testing.T) heardFleet {
	t.Helper()
	fleet := coordmem.NewFleet()
	e := archiveAsker(t, startedQueue(t, memory.NewBroker()), "")
	e.backends.Coord, e.backends.Fleet = coordmem.New(), fleet
	return heardFleet{Engine: e,
		a: (&stateLog{fleet: fleet, nodeID: "node-a"}).publishPositions,
		b: (&stateLog{fleet: fleet, nodeID: "node-b"}).publishPositions,
		aClock: func(ctx context.Context) {
			if err := fleet.PutClock(ctx, coord.NodeClock{NodeID: "node-a"}); err != nil {
				t.Errorf("PutClock: %v", err)
			}
		}}
}

// beat has each of rows written once a heartbeat for d.
func (f heardFleet) beat(t *testing.T, d time.Duration, rows ...func(context.Context)) {
	t.Helper()
	for range d / statelog.PositionHeartbeat {
		time.Sleep(statelog.PositionHeartbeat)
		for _, write := range rows {
			write(t.Context())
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
// the last row it wrote, whoever asks first and however late: the one a node with `data` writes or the
// one a node without does, whichever is the later, since the other stays from before it changed. After
// the whole company was down nobody has been silent for longer than somebody was there to hear.
//
// Mutation: take a node that no record names for gone; count from the first look; go by one of the
// two rows, or by the one with `data` where there is one; go by a row's age without asking who else
// was heard; wait for ever for a node with neither.
func TestASilentNodeIsGoneOnceTheHostGraceIsOver(t *testing.T) {
	t.Parallel()
	const grace, long, beat = sandbox.DefaultHostGrace, 20 * time.Minute, statelog.PositionHeartbeat
	for name, tc := range map[string]struct {
		before func(*testing.T, heardFleet)
		left   time.Duration
	}{
		"it wrote its last row ten minutes ago": {func(t *testing.T, f heardFleet) {
			f.beat(t, long, f.a, f.b)
			f.beat(t, 10*time.Minute, f.b)
		}, grace - 10*time.Minute},
		"it wrote it just now": {func(t *testing.T, f heardFleet) { f.beat(t, long, f.a, f.b) }, grace},
		"it wrote it long ago": {func(t *testing.T, f heardFleet) {
			f.beat(t, long, f.a, f.b)
			f.beat(t, long, f.b)
		}, 0},
		"without data, ten minutes ago": {func(t *testing.T, f heardFleet) {
			f.beat(t, long, f.aClock, f.b)
			f.beat(t, 10*time.Minute, f.b)
		}, grace - 10*time.Minute},
		"without data, long ago": {func(t *testing.T, f heardFleet) {
			f.beat(t, long, f.aClock, f.b)
			f.beat(t, long, f.b)
		}, 0},
		"it gave data up, ran on and went ten minutes ago": {func(t *testing.T, f heardFleet) {
			f.beat(t, long, f.a, f.b)
			f.beat(t, long, f.aClock, f.b)
			f.beat(t, 10*time.Minute, f.b)
		}, grace - 10*time.Minute},
		"it took data on, ran on and went ten minutes ago": {func(t *testing.T, f heardFleet) {
			f.beat(t, long, f.aClock, f.b)
			f.beat(t, long, f.a, f.b)
			f.beat(t, 10*time.Minute, f.b)
		}, grace - 10*time.Minute},
		"no row of it is left": {func(t *testing.T, f heardFleet) { f.beat(t, 10*time.Minute, f.b) },
			grace - 10*time.Minute + beat},
		"the whole company was down for a night": {func(t *testing.T, f heardFleet) {
			f.beat(t, long, f.a, f.b)
			time.Sleep(8 * time.Hour)
			f.beat(t, beat, f.b)
		}, grace},
		"the whole company was down for a night, it without data": {func(t *testing.T, f heardFleet) {
			f.beat(t, long, f.aClock, f.b)
			time.Sleep(8 * time.Hour)
			f.beat(t, beat, f.b)
		}, grace},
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
				f.beat(t, tc.left-beat, f.b)
				if waits, _ := f.waits(t); !waits {
					t.Error("a heartbeat before the grace is over it is gone")
				}
				f.beat(t, beat, f.b)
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

// A NODE THAT RUNS ISN'T SILENT, however old its last row: its writes may fail while its lease stands.
//
// Mutation: count by the rows without asking whether an engine runs there.
func TestANodeThatRunsIsNotSilentHoweverLateItsRow(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newHeardFleet(t)
		f.beat(t, 20*time.Minute, f.aClock, f.b)
		f.beat(t, 20*time.Minute, f.b)
		holdsPresence(t, f.backends.Coord, "node-a", "node-a:1")
		if silent, err := (nodeRoster{f.Engine}).Silent(t.Context(), "node-a"); err != nil || silent != 0 {
			t.Errorf("a node that runs has been silent for %v (%v), want not at all", silent, err)
		}
		if host, err := f.boxHost(t.Context(), "node-a"); err != nil || host != (sandbox.BoxHost{Boot: "node-a:1"}) {
			t.Errorf("the box's host is %+v (%v), want its engine", host, err)
		}
	})
}

// NOT KNOWN IS NOT GONE: where either row can't be read, the node is neither waited for as silent
// nor let go, and the message that wants its box waits.
//
// Mutation: count by the row that was read where the other's reading fails.
func TestASilenceNobodyCanTellDecidesNothing(t *testing.T) {
	t.Parallel()
	for name, unread := range map[string]func(wholeFleet) wholeFleet{
		"the positions": func(f wholeFleet) wholeFleet { return positionsUnread{f} },
		"the clocks":    func(f wholeFleet) wholeFleet { return clocksUnread{f} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newHeardFleet(t)
				f.backends.Fleet = unread(f.backends.Fleet)
				if host, err := f.boxHost(t.Context(), "node-a"); !errors.Is(err, errStoreDown) {
					t.Errorf("the box's holder is told %+v (%v), want what failed", host, err)
				}
				if moved := f.moveKept(t.Context(), askedFor); !errors.Is(moved.unread, errStoreDown) {
					t.Errorf("the ask ended %+v, want its message to wait", moved)
				}
			})
		})
	}
}

// positionsUnread and clocksUnread are a fleet's store that doesn't answer for the one or the other.
type (
	positionsUnread struct{ wholeFleet }
	clocksUnread    struct{ wholeFleet }
)

func (positionsUnread) Positions(context.Context) ([]coord.NodePositions, error) {
	return nil, errStoreDown
}

func (clocksUnread) Clocks(context.Context) ([]coord.NodeClock, error) { return nil, errStoreDown }
