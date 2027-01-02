package engine

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
)

// rowUnread is a fleet's store in which node's positions row doesn't decode, answered for as the KV store does.
type rowUnread struct {
	wholeFleet
	node string
}

var errRowDamaged = errors.New("unexpected end of JSON input")

// parted is rows without node's, and what is known of that one: nothing where it has none.
func (f rowUnread) parted(rows []coord.NodePositions) (read, unread []coord.NodePositions) {
	for _, row := range rows {
		if row.NodeID == f.node {
			unread = append(unread, coord.NodePositions{NodeID: row.NodeID, StoredAt: row.StoredAt})
		} else {
			read = append(read, row)
		}
	}
	return read, unread
}

func (f rowUnread) fault(unread []coord.NodePositions) error {
	if len(unread) == 0 {
		return nil
	}
	return &coord.UnreadableRow{Node: f.node, Err: errRowDamaged}
}

func (f rowUnread) ReadablePositions(ctx context.Context) ([]coord.NodePositions, []string, error) {
	rows, _, err := f.wholeFleet.ReadablePositions(ctx)
	read, unread := f.parted(rows)
	return read, idsOf(unread), err
}

func (f rowUnread) NodeRecords(ctx context.Context, ask coord.NodeRecordsRead) (coord.NodeRecords, error) {
	out, err := f.wholeFleet.NodeRecords(ctx, ask)
	read, unread := f.parted(out.Positions)
	out.Positions = read
	if !ask.Unread {
		return out, errors.Join(err, f.fault(unread))
	}
	out.Unread = unread
	return out, err
}

// A SILENT NODE WHOSE ROW CAN'T BE READ IS GIVEN UP AS ANY OTHER, late at worst and never early: the time counts from when that row
// was stored, since no engine ran there later: one's whose starts go on failing with no word of it among the nodes away, from the
// last. And another node's row that can't be read changes nothing for this one.
//
// Mutations: decide nothing beside such a row; pass over it, as if the node had none; give the node up at once; go by the row it
// wrote without `data`, where it has one.
func TestASilentNodeWhoseRowCantBeReadIsGoneOnceTheHostGraceIsOver(t *testing.T) {
	t.Parallel()
	const grace, long, beat, night = sandbox.DefaultHostGrace, 20 * time.Minute, statelog.PositionHeartbeat, 8 * time.Hour
	for name, tc := range map[string]struct {
		unread string
		before []spell
		left   time.Duration
	}{
		"it wrote its last row ten minutes ago":     {"node-a", []spell{{long, "a b"}, {10 * time.Minute, "b"}}, grace - 10*time.Minute},
		"it wrote it just now":                      {"node-a", []spell{{long, "a b"}}, grace},
		"it wrote it long ago":                      {"node-a", []spell{{long, "a b"}, {long, "b"}}, 0},
		"it gave data up, and went ten minutes ago": {"node-a", []spell{{long, "a b"}, {long, "a/clock b"}, {10 * time.Minute, "b"}}, grace - 10*time.Minute},
		"it took data on, and went ten minutes ago": {"node-a", []spell{{long, "a/clock b"}, {long, "a b"}, {10 * time.Minute, "b"}}, grace - 10*time.Minute},
		"its starts have failed for long":           {"node-a", []spell{{long, "a b"}, {long, "a/starts b"}}, grace},
		"the whole company was down for a night":    {"node-a", []spell{{long, "a b"}, {night, ""}, {beat, "b"}}, grace},
		"another's can't, ten minutes ago":          {"node-c", []spell{{long, "a b"}, {10 * time.Minute, "b"}}, grace - 10*time.Minute},
		"another's can't, long ago":                 {"node-c", []spell{{long, "a b"}, {long, "b"}}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newHeardFleet(t)
				if err := f.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-c"}); err != nil {
					t.Fatal(err)
				}
				f.backends.Fleet = rowUnread{f.backends.Fleet, tc.unread}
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

// A NODE WHOSE STARTS GO ON FAILING IS GIVEN UP THOUGH ITS ROW CAN'T BE READ, on the host grace like any: each start stores a row
// that can't say when an engine last ran there, and its entry among the nodes away says how long they have been failing. Not for a
// time in which nobody was heard: a store that was away kept every node from starting.
//
// Mutations: go by the row alone; by the entry alone.
func TestANodeWhoseStartsKeepFailingIsSilentThoughItsRowCantBeRead(t *testing.T) {
	t.Parallel()
	const grace, beat = sandbox.DefaultHostGrace, statelog.PositionHeartbeat
	for name, tc := range map[string]struct {
		heard, trying time.Duration // how long both were heard before, and its starts failed
		waits         bool
	}{
		"for less than the grace":             {2 * grace, grace - beat, true},
		"for the grace":                       {2 * grace, grace, false},
		"for longer than any other was heard": {grace / 2, 8 * time.Hour, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newHeardFleet(t)
				f.backends.Fleet = rowUnread{f.backends.Fleet, "node-a"}
				f.goesBy(t, spell{tc.heard, "a b"})
				failing := isAway("node-a", coord.AwayFailed)
				failing.Trying = tc.trying
				writesAway(t.Context(), t, f.backends.Fleet, failing)
				f.goesBy(t, spell{beat, "a/starts b"})
				host, err := f.boxHost(t.Context(), "node-a")
				silent, silentErr := (nodeRoster{f.Engine}).Silent(t.Context(), "node-a")
				if err != nil || silentErr != nil || (host.Awaited != "") != tc.waits || (silent < grace) != tc.waits {
					t.Errorf("it has been silent for %v (%v) and the box's host is %+v (%v), want it waited for: %v",
						silent, silentErr, host, err, tc.waits)
				}
			})
		})
	}
}

// A NODE THAT RUNS KEEPS ITS WORK THOUGH ITS ROW CAN'T BE READ, however old that row is: its presence says that it runs, and nobody ends
// its runs over what its row can't say.
//
// Mutation: go by the row alone.
func TestANodeThatRunsIsNotSilentThoughItsRowCantBeRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newHeardFleet(t)
		f.backends.Fleet = rowUnread{f.backends.Fleet, "node-a"}
		f.goesBy(t, spell{20 * time.Minute, "a b"}, spell{20 * time.Minute, "b"})
		if silent, err := (nodeRoster{f.Engine}).Silent(t.Context(), "node-a"); err != nil || silent < sandbox.DefaultHostGrace {
			t.Fatalf("the premise: without its presence it has been silent for %v (%v), want the grace at least", silent, err)
		}
		holdsPresence(t, f.backends.Coord, "node-a", "node-a:1")
		if silent, err := (nodeRoster{f.Engine}).Silent(t.Context(), "node-a"); err != nil || silent != 0 {
			t.Errorf("a node that runs has been silent for %v (%v), want not at all", silent, err)
		}
		if host, err := f.boxHost(t.Context(), "node-a"); err != nil || host != (sandbox.BoxHost{Boot: "node-a:1"}) {
			t.Errorf("the box's host is %+v (%v), want its engine", host, err)
		}
	})
}

// THE MEDIA GATE JUDGES A NODE WHOSE ROW CAN'T BE READ BY WHAT IT SAID IT READS, on a record of its own: it counts on the
// executor log, where that row can't say that it doesn't, and holds a take back only where that record would.
//
// Mutations: leave the gate unread beside such a row; pass over the node.
func TestTheMediaGateCountsANodeWhoseRowCantBeRead(t *testing.T) {
	t.Parallel()
	data := placement.Roles(placement.RoleData, placement.RoleSeats)
	needs := executordomain.MediaCaptureNeeds()
	for name, tc := range map[string]struct {
		reads []string
		is    func(sandbox.SessionPolicy) bool
	}{
		"it reads media": {readsAll(), func(p sandbox.SessionPolicy) bool { return p.MediaApart }},
		"it doesn't":     {readsWithout(needs...), func(p sandbox.SessionPolicy) bool { return strings.Contains(p.MediaBelow, "data-b") }},
		"it hasn't said": {nil, func(p sandbox.SessionPolicy) bool { return strings.Contains(p.MediaUnread, "data-b has not said") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet, leases := &rosterFleet{memoryFleet: coordmem.NewFleet()}, coordmem.New()
			mediaRow("data-a", readsAll()).join(t, fleet)
			mediaRow("data-b", tc.reads).join(t, fleet)
			sayStamp(t, leases, "data-a", data, sandbox.MediaStampVersion)
			e := mediaNode(t, fleet, leases)
			e.backends.Fleet = rowUnread{mediaFleet{rosterFleet: fleet}, "data-b"}
			if policy := mediaPolicy(t, e); !tc.is(policy) {
				t.Errorf("beside data-b's row that can't be read the gate answers %+v", policy)
			}
		})
	}
}

// A NODE WITHOUT DATA MEASURES ITS CLOCK BY THE ROWS THAT READ, as a data node does: one that can't be read has no say, and the
// measure goes on.
//
// Mutation: miss the beat over that row.
func TestAClockBeatGoesByTheRowsThatRead(t *testing.T) {
	t.Parallel()
	fleet := coordmem.NewFleet()
	e := &Engine{testNode: "leaf-self", fleetTime: newFleetClock()}
	for range 2 {
		for _, node := range []string{"data-1", "data-2", "data-3"} {
			caseWrote(t, fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: node,
				At: time.Now().UTC(), AckWithin: time.Millisecond}))
		}
		e.clockBeat(t.Context(), rowUnread{fleet, "data-1"})
	}
	var reading statelog.Reading
	e.fleetTime.skewReading(&reading)
	if _, _, ok := e.fleetTime.Offset(); !ok || reading.ClockSkewNodes != 2 {
		t.Errorf("beside a row that can't be read fleet time is measured: %v, against %d nodes, want against the two whose rows read",
			ok, reading.ClockSkewNodes)
	}
}

// A NODE WHOSE ROW CAN'T BE READ MAY RUN A LOG THIS BUILD DOESN'T KNOW, so nothing is collected beside it, and the pass names it
// and what ends that. Once it is evicted it holds nothing back, as any other.
//
// Mutations: fail the question over that row; pass over it; ask nobody whether the node counts.
func TestANodeWhoseRowCantBeReadMayNameObjects(t *testing.T) {
	t.Parallel()
	runs := map[string]coord.DomainPosition{"tracker": {}}
	e := unseenNode(t, nil, coord.NodePositions{NodeID: "data-b", Domains: runs}, coord.NodePositions{NodeID: "data-c", Domains: runs})
	if why, err := e.unseen(t.Context()); err != nil || why != "" {
		t.Fatalf("the premise: with every row read something is unseen: %q, %v", why, err)
	}
	e.backends.Fleet = rowUnread{e.backends.Fleet, "data-b"}
	why, err := e.unseen(t.Context())
	if err != nil {
		t.Fatalf("beside a row that can't be read what is unseen can't be told: %v", err)
	}
	for _, said := range []string{`"data-b" can't be read`, "upgrade this node", "start a node that is down", "crewlet retention evict"} {
		if !strings.Contains(why, said) {
			t.Errorf("what is unseen is %q, want it to say %q", why, said)
		}
	}
	if strings.Contains(why, "data-c") {
		t.Errorf("what is unseen is %q, and it names data-c, whose row reads", why)
	}
	unread := []string{"data-b", "data-d"}
	if got := hiddenLogs(unread, map[string]bool{"data-c": true}); len(got) != 0 {
		t.Errorf("with both evicted what is unseen is %q, want nothing", got)
	}
	if got := hiddenLogs(unread, map[string]bool{"data-d": true}); len(got) != 1 || strings.Contains(got[0], "data-b") {
		t.Errorf("with data-b evicted what is unseen is %q, want data-d alone", got)
	}
	if !slices.Equal(unread, []string{"data-b", "data-d"}) {
		t.Errorf("the question changed the names it was given: %v", unread)
	}
}

// AN EVICTION ENDS WHAT A NODE WHOSE ROW CAN'T BE READ HOLDS BACK, on the engine that says so: the media, and the file collection.
// As for any other node only once its window has passed, since until then that node may not know of it.
//
// Mutations: count such a node for the media though it is evicted; hold the files back over its row though it is evicted.
func TestAnEvictionEndsWhatAnUnreadableRowHoldsBack(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	e := n.start(t)
	waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
	e.core.Load().log.publishPositions(t.Context())
	held := func(when string, want bool) {
		t.Helper()
		if media := e.executorMediaReaders(t.Context()); strings.Contains(media.unread, "node-x has not said") != want || media.apart == want {
			t.Errorf("%s the media gate answers %+v, want it to wait for node-x: %v", when, media, want)
		}
		if why, err := e.unseen(t.Context()); err != nil || strings.Contains(why, `"node-x" can't be read`) != want || !want && why != "" {
			t.Errorf("%s the collection is held back by %q (%v), want by node-x's row: %v", when, why, err, want)
		}
	}
	held("with every row read", false)
	unreadRow(t, n.back, "node-x", false)
	held("beside node-x's row", true)
	evictsX(t, e)
	waitUntil(t, 20*time.Second, "every log's rows to hold the eviction", func() bool { return len(unevictedOn(t, e, "node-x")) == 0 })
	held("just after the eviction", true)
	agesEvictions(t, e, statelog.EvictionFenceWindow+time.Minute)
	held("once its window has passed", false)
}

// unevictedOn is each log of e's that keeps evictions and whose rows hold none of node.
func unevictedOn(t *testing.T, e *Engine, node string) []string {
	t.Helper()
	var without []string
	for _, running := range identityLogs(t, e.core.Load().log) {
		tombs, read := logTombstones(t.Context(), e.backends.Store, running.domain, nil, 0, nil)
		if !read || !slices.ContainsFunc(tombs, func(tomb statelog.Tombstone) bool { return tomb.NodeID == node }) {
			without = append(without, running.domain.Name())
		}
	}
	return without
}

// agesEvictions has every eviction that e's rows hold have been made by that much earlier.
func agesEvictions(t *testing.T, e *Engine, by time.Duration) {
	t.Helper()
	replicated := e.backends.Store.Replicated()
	for _, running := range identityLogs(t, e.core.Load().log) {
		rows, err := running.domain.(evictionLister).Evictions(t.Context(), replicated.Reader())
		if err != nil {
			t.Fatal(err)
		}
		for i := range rows {
			rows[i].At = rows[i].At.Add(-by)
		}
		if err := replicated.Tx(t.Context(), func(tx *sql.Tx) error {
			return running.domain.(statelog.EvictionProbe).SetEvictions(t.Context(), tx, running.spec.Name, rows)
		}); err != nil {
			t.Fatalf("age the evictions of the %s log: %v", running.domain.Name(), err)
		}
	}
}

// A NODE WHOSE ROW CAN'T BE READ HOLDS EVERY LOG'S TRIM until every log has let go of it, and each floor names it and what ends that. Its
// eviction goes through beside that row, and whoever counts the nodes believes it: the trim, the snapshot loop, the collection of
// files, the status, who is gone, and whether this node is the only one.
//
// Mutations: fail the tick over that row; leave the node out of any of them; count it though it is evicted; end the eviction
// over the row.
func TestATrimWaitsForANodeWhoseRowCantBeReadUntilItIsEvicted(t *testing.T) {
	t.Parallel()
	var fleet rowUnread // there before the start: the node's own loops read the field from then on
	e, _ := aRunningNodeOver(t, nativeCleanupCompany, Options{}, func(back *Backends) {
		fleet = rowUnread{back.Fleet, "node-x"}
		back.Fleet = fleet
	})
	e.stopRetention()
	s := e.core.Load().log
	if err := e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-x"}); err != nil {
		t.Fatal(err)
	}
	r := onDutysClock(&retention{fleet: fleet, state: s, db: e.backends.Store, nodeID: s.nodeID,
		estate: func() statelog.ReadEstate { return s.estate().Reader() }, cfg: config.TrackerRetention{MinAgeRaw: "1ns"}})
	check := func(when string, onLog time.Time, want bool) {
		t.Helper()
		r.logClocks = func(*runningLog) logClock { return logClockAt(onLog) }
		shared, err := r.read(t.Context())
		if err != nil {
			t.Fatalf("%s the tick's inputs can't be read: %v", when, err)
		}
		for _, running := range s.running() {
			name := running.domain.Name()
			if err := trimLog(t.Context(), r, running, shared); err != nil {
				t.Fatalf("%s the tick on %s: %v", when, name, err)
			}
			floor, published, err := readFloorsOf(t.Context(), e.backends.Fleet, []string{name}).row(name)
			if err != nil || !published {
				t.Fatalf("%s %s published no floor (%v)", when, name, err)
			}
			i := slices.IndexFunc(floor.Terms, func(term coord.TrimTerm) bool { return term.Name == string(statelog.TermApplied) })
			if i < 0 {
				t.Fatalf("%s %s's floor has no applied term: %+v", when, name, floor)
			}
			term := floor.Terms[i]
			if waits := !term.Known; waits != want || want != strings.Contains(term.Detail, "node-x's row in the positions register can't be read") ||
				want != (floor.BlockedBy == term.Name) {
				t.Errorf("%s %s's trim is blocked by %q, its applied term %+v; want it to wait for node-x: %v", when, name,
					floor.BlockedBy, term, want)
			}
		}
		rows, unread, err := fleet.ReadablePositions(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		clock := func(context.Context, string) coord.LogReading { return coord.LogAt(onLog) }
		counted := e.countedOn(t.Context(), slices.Concat(rows, mayHoldEveryLog(unread)), nil, clock)
		if counted["node-x"] != want || (len(hiddenLogs(unread, counted)) > 0) != want {
			t.Errorf("%s the snapshot loop and the collection count %v, want node-x among them: %v", when, counted, want)
		}
		report := r.Report(t.Context())
		i := slices.IndexFunc(report.Nodes, func(n statelog.NodeReport) bool { return n.NodeID == "node-x" })
		if !report.RegisterReadable || i < 0 || !report.Nodes[i].RowUnreadable || report.Nodes[i].Counted != want {
			t.Errorf("%s the status shows %+v (whole: %v), want node-x's row marked and counted: %v", when, report.Nodes,
				report.RegisterReadable, want)
		}
	}
	// AN EVICTION COUNTS HERE AS IT LANDS ([logEvictions.waitingFor]), not a window later.
	waits := func(when string, logs int) {
		t.Helper()
		gone, err := e.GoneNodes(t.Context())
		if err != nil || len(gone) != 1 || gone[0].Node != "node-x" || gone[0].Logs != logs {
			t.Errorf("%s %+v are gone (%v), want node-x alone, counted by %d logs", when, gone, err, logs)
		}
		if alone, err := e.onlyDataNode(t.Context()); err != nil || alone != (logs == 0) {
			t.Errorf("%s this node is the only one: %v (%v), want %v", when, alone, err, logs == 0)
		}
	}
	now := time.Now().UTC()
	past := now.Add(statelog.EvictionFenceWindow + time.Minute)
	check("before any eviction", past, true)
	waits("before any eviction", len(registeredNames()))
	evictsX(t, e)
	for _, running := range identityLogs(t, s) {
		waitApplied(t, running)
	}
	waits("with its eviction on every log", 0)
	check("inside the window of its eviction", now, true)
	check("past it", past, false)
}
