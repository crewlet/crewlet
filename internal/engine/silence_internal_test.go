package engine

import (
	"context"
	"errors"
	"strings"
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

// heardFleet is node-b, which asks about node-a, over a fleet's stores in a bubble. rows are the rows
// written at each heartbeat, by name: a and b those of a node with `data`, `a/clock` the one node-a
// writes without, and `a/starts` and `a/clock/starts` node-a's while its start isn't over.
type heardFleet struct {
	*Engine
	rows map[string]func(context.Context)
}

func newHeardFleet(t *testing.T) heardFleet {
	t.Helper()
	fleet := coordmem.NewFleet()
	e := archiveAsker(t, startedQueue(t, memory.NewBroker()), "")
	e.backends.Coord, e.backends.Fleet = coordmem.New(), fleet
	f := heardFleet{Engine: e, rows: map[string]func(context.Context){}}
	for name, node := range map[string]string{"a": "node-a", "b": "node-b"} {
		for start, over := range map[string]bool{"": true, "/starts": false} {
			writer := &Engine{testNode: node, orders: newNodeOrders()}
			if over {
				writer.startOver()
			}
			f.rows[name+start] = (&stateLog{fleet: fleet, nodeID: node, starting: writer.starting}).publishPositions
			f.rows[name+"/clock"+start] = func(ctx context.Context) { writer.clockBeat(ctx, fleet) }
		}
	}
	return f
}

// spell is a while in which the named rows are written at each heartbeat, and no other.
type spell struct {
	lasts  time.Duration
	writes string
}

// goesBy has each of spells pass.
//
//fixedwait:bubble
func (f heardFleet) goesBy(t *testing.T, spells ...spell) {
	t.Helper()
	for _, s := range spells {
		for range s.lasts / statelog.PositionHeartbeat {
			time.Sleep(statelog.PositionHeartbeat)
			for _, row := range strings.Fields(s.writes) {
				f.rows[row](t.Context())
			}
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
// when an engine last ran there, whoever asks first and however late: by the row a node with `data`
// writes or the one a node without does, whichever is the later, since the other stays from before it
// changed. The rows a node writes as it starts are no engine, however many starts fail: one that never
// ran counts from the first of them. After the whole company was down nobody has been silent for
// longer than somebody was there to hear.
//
// Mutation: take a node that no record names for gone; count from the first look; go by one of the
// two rows, or by the one with `data` where there is one; count from the last row, whoever wrote it;
// carry nothing from one start to the next; go by a row's age without asking who else was heard; wait
// for ever for a node with neither.
func TestASilentNodeIsGoneOnceTheHostGraceIsOver(t *testing.T) {
	t.Parallel()
	const grace, long, beat, night = sandbox.DefaultHostGrace, 20 * time.Minute, statelog.PositionHeartbeat, 8 * time.Hour
	for name, tc := range map[string]struct {
		before []spell
		left   time.Duration
	}{
		"it wrote its last row ten minutes ago":                                       {[]spell{{long, "a b"}, {10 * time.Minute, "b"}}, grace - 10*time.Minute},
		"it wrote it just now":                                                        {[]spell{{long, "a b"}}, grace},
		"it wrote it long ago":                                                        {[]spell{{long, "a b"}, {long, "b"}}, 0},
		"without data, ten minutes ago":                                               {[]spell{{long, "a/clock b"}, {10 * time.Minute, "b"}}, grace - 10*time.Minute},
		"without data, long ago":                                                      {[]spell{{long, "a/clock b"}, {long, "b"}}, 0},
		"it gave data up, ran on and went ten minutes ago":                            {[]spell{{long, "a b"}, {long, "a/clock b"}, {10 * time.Minute, "b"}}, grace - 10*time.Minute},
		"it took data on, ran on and went ten minutes ago":                            {[]spell{{long, "a/clock b"}, {long, "a b"}, {10 * time.Minute, "b"}}, grace - 10*time.Minute},
		"its starts have failed for ten minutes":                                      {[]spell{{long, "a b"}, {10 * time.Minute, "a/starts b"}}, grace - 10*time.Minute},
		"its starts have failed for long":                                             {[]spell{{long, "a b"}, {long, "a/starts b"}}, 0},
		"without data, its starts have failed for ten minutes":                        {[]spell{{long, "a/clock b"}, {10 * time.Minute, "a/clock/starts b"}}, grace - 10*time.Minute},
		"without data, its starts have failed for long":                               {[]spell{{long, "a/clock b"}, {long, "a/clock/starts b"}}, 0},
		"it was down for five minutes and has started for five":                       {[]spell{{long, "a b"}, {5 * time.Minute, "b"}, {5 * time.Minute, "a/starts b"}}, grace - 10*time.Minute},
		"it got started again, and went five minutes ago":                             {[]spell{{long, "a b"}, {10 * time.Minute, "a/starts b"}, {beat, "a b"}, {5 * time.Minute, "b"}}, grace - 5*time.Minute},
		"it never ran, and its first starts have failed for ten minutes":              {[]spell{{long, "b"}, {10 * time.Minute, "a/starts b"}}, grace - 10*time.Minute + beat},
		"without data it never ran, and its first starts have failed for ten minutes": {[]spell{{long, "b"}, {10 * time.Minute, "a/clock/starts b"}}, grace - 10*time.Minute + beat},
		"no row of it is left":                                                        {[]spell{{10 * time.Minute, "b"}}, grace - 10*time.Minute + beat},
		"the whole company was down for a night":                                      {[]spell{{long, "a b"}, {night, ""}, {beat, "b"}}, grace},
		"the whole company was down for a night, it without data":                     {[]spell{{long, "a/clock b"}, {night, ""}, {beat, "b"}}, grace},
		"the whole company was down for a night, and its start fails":                 {[]spell{{long, "a b"}, {night, ""}, {beat, "a/starts b"}}, grace},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newHeardFleet(t)
				f.goesBy(t, tc.before...)
				waits, left := f.waits(t)
				if waits != (tc.left > 0) || left != tc.left {
					t.Fatalf("asked about, it is waited for: %v, for %v more, want %v", waits, left, tc.left)
				}
				if !waits {
					return
				}
				f.goesBy(t, spell{tc.left - beat, "b"})
				if waits, _ := f.waits(t); !waits {
					t.Error("a heartbeat before the grace is over it is gone")
				}
				f.goesBy(t, spell{beat, "b"})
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
		if host, err := f.boxHost(t.Context(), "node-a"); err != nil || !strings.HasPrefix(host.Awaited, "is starting again") {
			t.Errorf("as its next process starts the box's host is %+v (%v), want one that starts again", host, err)
		}
	})
}

// A NODE THAT NEVER GETS ITS ENGINE STARTED RUNS NONE, though it says so at each try: what is given up
// with a silent node is after the host grace, a run's wait for it to keep its box included, which takes a
// slot of the run's seat. A box it keeps already is waited for as long as it tries. Once a start
// succeeds it is silent no longer.
//
// Mutation: count from the last row it wrote; let its entry among the nodes away say that it runs; have
// the run wait for as long as the kept box's message, or that one for no longer than the run.
func TestANodeWhoseStartsKeepFailingIsSilent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newHeardFleet(t)
		silent := func() time.Duration {
			t.Helper()
			silent, err := (nodeRoster{f.Engine}).Silent(t.Context(), "node-a")
			if err != nil {
				t.Fatal(err)
			}
			return silent
		}
		f.goesBy(t, spell{20 * time.Minute, "a b"})
		writesAway(t.Context(), t, f.backends.Fleet, isAway("node-a", coord.AwayFailed))
		f.goesBy(t, spell{sandbox.DefaultHostGrace - statelog.PositionHeartbeat, "a/starts b"})
		if host, err := f.boxHost(t.Context(), "node-a"); err != nil || host.Awaited == "" {
			t.Errorf("a heartbeat before the grace is over the box's host is %+v (%v), want one that is waited for", host, err)
		}
		f.goesBy(t, spell{statelog.PositionHeartbeat, "a/starts b"})
		if got := silent(); got != sandbox.DefaultHostGrace {
			t.Errorf("a node whose starts have failed for the host grace has been silent for %v", got)
		}
		if host, err := f.boxHost(t.Context(), "node-a"); err != nil || host != (sandbox.BoxHost{}) {
			t.Errorf("once the grace is over the box's host is %+v (%v), want one that is gone", host, err)
		}
		if moved := f.moveKept(t.Context(), askedFor); moved.unread == nil {
			t.Errorf("the launch that wants a box it keeps is told %+v, want its message to wait", moved)
		}
		holdsPresence(t, f.backends.Coord, "node-a", "node-a:1")
		f.goesBy(t, spell{statelog.PositionHeartbeat, "a b"})
		if got := silent(); got != 0 {
			t.Errorf("once its engine runs it has been silent for %v, want not at all", got)
		}
	})
}

// A SILENCE GOES ON THOUGH THE STORE'S CLOCK WAS SET BACK, by the next leader's, say: from the first
// rows it stamps on, and not from when it has caught up. What was carried from before lies in the
// future by then, both when the node last ran and since when the others are heard, by which nobody is
// silent for longer than another was heard.
//
// Mutation: take what a row carries though it is later than the row; go on with a run of rows from
// before the clock was set back.
func TestASilenceGoesOnThoughTheStoresClockWasSetBack(t *testing.T) {
	t.Parallel()
	clock := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	rows := []coord.NodePositions{{NodeID: "node-a"}, {NodeID: "node-b"}}
	beats := func(d time.Duration, aStarts bool) {
		for range d / statelog.PositionHeartbeat {
			clock = clock.Add(statelog.PositionHeartbeat)
			for i, last := range rows {
				rows[i] = coord.NodePositions{NodeID: last.NodeID, StoredAt: coord.StoredOn[coord.InPositions](clock),
					KeptSince: last.Kept(keptRowGap), KeptTo: last.StoredAt}
				if i == 0 && aStarts {
					rows[i].LastRan = last.Ran()
				}
			}
		}
	}
	beats(20*time.Minute, false)
	beats(5*time.Minute, true)
	if silent := ranBefore(rows, nil, "node-a"); silent != 5*time.Minute {
		t.Fatalf("the premise: after five minutes of starts it has been silent for %v", silent)
	}
	clock = clock.Add(-time.Hour)
	beats(statelog.PositionHeartbeat, true)
	if silent := ranBefore(rows, nil, "node-a"); silent != 0 {
		t.Errorf("as the clock was set back it has been silent for %v, want a count that begins", silent)
	}
	beats(10*time.Minute, true)
	if silent := ranBefore(rows, nil, "node-a"); silent != 10*time.Minute {
		t.Errorf("ten minutes on it has been silent for %v, want as long", silent)
	}
}

// A ROW THAT A RESTORE PUT BACK IS NO SIGN OF LIFE. The store takes it then, and what it says of the last engine is from
// before: a node that never comes back is silent for as long after the restore as one whose row nobody touched.
//
// Mutation: take the instant that the store took the row for its node's last engine.
func TestARowThatARestorePutBackIsNoSignOfLife(t *testing.T) {
	t.Parallel()
	stored := coord.StoredOn[coord.InPositions]
	backup := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	restore := backup.Add(26 * time.Hour)
	putBack := coord.NodePositions{NodeID: "put-back", StoredAt: stored(restore), LastRan: stored(backup),
		KeptSince: stored(backup.Add(-time.Hour)), KeptTo: stored(backup.Add(-statelog.PositionHeartbeat))}
	untouched := coord.NodePositions{NodeID: "untouched", StoredAt: stored(backup)}
	for _, since := range []time.Duration{0, 5 * time.Minute, 3 * time.Hour} {
		here := coord.NodePositions{NodeID: "here", StoredAt: stored(restore.Add(since)), KeptSince: stored(restore),
			KeptTo: stored(restore.Add(max(since-statelog.PositionHeartbeat, 0)))}
		rows := []coord.NodePositions{here, putBack, untouched}
		for _, node := range []string{"put-back", "untouched"} {
			if silent := ranBefore(rows, nil, node); silent != since {
				t.Errorf("%v after the restore %s has been silent for %v, want as long", since, node, silent)
			}
		}
		if ran := putBack.Ran(); ran != stored(backup) {
			t.Errorf("an engine last ran on it at %v, want when the backup read it", ran)
		}
	}
}

// A START IS OVER ON THE NODE'S ROW AT ONCE, with `data` and without, and not a heartbeat later: one that
// is killed right after ran all the same.
//
// Mutation: leave either row to the next heartbeat.
func TestAStartIsOverOnTheNodesRowAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmem.NewFleet()
		e := &Engine{testNode: "node-a", orders: newNodeOrders()}
		s := &stateLog{fleet: fleet, nodeID: "node-a", starting: e.starting, heartbeatNudge: make(chan struct{}, 1)}
		e.core.Store(&core{log: s})
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		go s.beat(ctx, statelog.PositionHeartbeat, s.publishPositions)
		go e.runClock(ctx, fleet)
		starts := func() (row, clock bool) {
			t.Helper()
			synctest.Wait()
			rows, _, err := fleet.ReadablePositions(t.Context())
			clocks, clocksErr := fleet.Clocks(t.Context())
			if err != nil || clocksErr != nil || len(rows) != 1 || len(clocks) != 1 {
				t.Fatalf("the rows are %+v (%v) and %+v (%v), want one of each", rows, err, clocks, clocksErr)
			}
			return !rows[0].LastRan.IsZero(), !clocks[0].LastRan.IsZero()
		}
		time.Sleep(statelog.PositionHeartbeat)
		if row, clock := starts(); !row || !clock {
			t.Fatalf("as it starts its rows say so: %v and %v, want both", row, clock)
		}
		e.startOver()
		if row, clock := starts(); row || clock {
			t.Errorf("once its start is over its rows say that it starts: %v and %v, want neither", row, clock)
		}
	})
}

// AN ENGINE WRITES THAT IT STARTS UNTIL IT TAKES ORDERS, which is the last thing its start does.
//
// Mutation: start the log's heartbeat without asking; have the start be over sooner, or never.
func TestAnEngineStartsUntilItTakesOrders(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	lastRan := func() coord.Stored[coord.InPositions] {
		t.Helper()
		e.core.Load().log.publishPositions(t.Context())
		row, found, err := e.backends.Fleet.PositionsOf(t.Context(), e.selfNode())
		if err != nil || !found {
			t.Fatalf("this node's row: %v, %v", found, err)
		}
		return row.LastRan
	}
	lastRan() // The first row of all has none before it.
	if ran := lastRan(); !e.starting() || ran.IsZero() {
		t.Fatalf("before its start is over it starts: %v, and last ran at %v by its row", e.starting(), ran)
	}
	e.takeOrders(t.Context())
	if ran := lastRan(); e.starting() || !ran.IsZero() {
		t.Errorf("once it takes orders it starts: %v, and last ran at %v by its row, want as it wrote it", e.starting(), ran)
	}
}

// A NODE THAT RUNS ISN'T SILENT, however old its last row: its writes may fail while its lease stands.
//
// Mutation: count by the rows without asking whether an engine runs there.
func TestANodeThatRunsIsNotSilentHoweverLateItsRow(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newHeardFleet(t)
		f.goesBy(t, spell{20 * time.Minute, "a/clock b"}, spell{20 * time.Minute, "b"})
		holdsPresence(t, f.backends.Coord, "node-a", "node-a:1")
		if silent, err := (nodeRoster{f.Engine}).Silent(t.Context(), "node-a"); err != nil || silent != 0 {
			t.Errorf("a node that runs has been silent for %v (%v), want not at all", silent, err)
		}
		if host, err := f.boxHost(t.Context(), "node-a"); err != nil || host != (sandbox.BoxHost{Boot: "node-a:1"}) {
			t.Errorf("the box's host is %+v (%v), want its engine", host, err)
		}
	})
}

// NOT KNOWN IS NOT GONE: where the rows can't be read, the node is neither waited for as silent nor let
// go, and the message that wants its box waits.
//
// Mutation: count off no rows where their reading fails.
func TestASilenceNobodyCanTellDecidesNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newHeardFleet(t)
		f.backends.Fleet = rowsUnread{f.backends.Fleet}
		if host, err := f.boxHost(t.Context(), "node-a"); !errors.Is(err, errStoreDown) {
			t.Errorf("the box's holder is told %+v (%v), want what failed", host, err)
		}
		if moved := f.moveKept(t.Context(), askedFor); !errors.Is(moved.unread, errStoreDown) {
			t.Errorf("the ask ended %+v, want its message to wait", moved)
		}
	})
}

// rowsUnread is a fleet's store that doesn't answer for its nodes' rows.
type rowsUnread struct{ wholeFleet }

func (rowsUnread) NodeRecords(context.Context, coord.NodeRecordsRead) (coord.NodeRecords, error) {
	return coord.NodeRecords{}, errStoreDown
}
