package engine

import (
	"context"
	"database/sql"
	"errors"
	"iter"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// holdsPresence has process take node's presence up.
func holdsPresence(t *testing.T, leases coord.Backend, node, process string) {
	t.Helper()
	lease, _, err := leases.TryAcquire(t.Context(), coord.NodeResource(node),
		coord.AcquireOptions{Owner: process, TTL: time.Hour})
	if err != nil || lease == nil {
		t.Fatalf("take %s's presence up as %s: %v, %v", node, process, lease, err)
	}
}

// isAway is what node's process called 1 wrote of itself, in state. It stands for an hour, longer
// than a test binary may run: a case can start minutes after the table that holds it was made.
func isAway(node string, state coord.AwayState) coord.NodeAway {
	n := ordered(node, "1", coord.AwayRestart)
	n.State, n.Until = state, clockHere().DeadlineIn(time.Hour)
	if state == coord.AwayFailed {
		n.Failed = &coord.NodeFailure{Error: "no such key", Tries: 1, Since: n.Since}
	}
	return n
}

// isStopped is what stands in for node's engine says of it, which ada had stopped.
func isStopped(node string) coord.NodeAway {
	n := stoppedEntry(node, node+":stand-in", *whoStopped(ordered(node, "1", coord.AwayStop)))
	n.Until = clockHere().DeadlineIn(time.Hour)
	return n
}

// recordsAway is a fleet's store whose record of the nodes away holds entries.
func recordsAway(ctx context.Context, t *testing.T, entries ...coord.NodeAway) *coordmem.Fleet {
	t.Helper()
	record := coordmem.NewFleet()
	writesAway(ctx, t, record, entries...)
	return record
}

// writesAway has record hold entries beside what the nodes said of themselves on it.
func writesAway(ctx context.Context, t *testing.T, record coord.NodesAwayRecords, entries ...coord.NodeAway) {
	t.Helper()
	if err := writeAway(ctx, record, clockHere, func(away coord.NodesAway, _ fleettime.Clock) (coord.NodesAway, error) {
		away.Nodes = append(slices.Clone(away.Nodes), entries...)
		return away, nil
	}); err != nil {
		t.Fatal(err)
	}
}

// WHAT RUNS A NODE'S ENGINE IS WHAT ITS LEASE NAMES, AND THE RECORD WHERE IT HOLDS NONE: a node
// that drains or was drained takes no work and runs on, with the boxes it launched. One that is
// down, was stopped, starts or can't run its engine doesn't, and an entry nobody renews any more
// says nothing. Nor does the lease of a process that was killed, once the record names the one
// after it.
//
// Mutation: go by the lease alone, by any entry on the record, or by the entry that the lease's own
// process left there; take a state this build doesn't know for an engine that is down, or what
// stands in for one that was stopped for the engine.
func TestWhatRunsANodeIsWhatItsLeaseOrTheRecordNames(t *testing.T) {
	t.Parallel()
	lapsed := isAway("node-a", coord.AwayDrained)
	lapsed.Until = clockHere().DeadlineIn(-time.Hour)
	for name, tc := range map[string]struct {
		holds string
		away  []coord.NodeAway
		runs  string
	}{
		"it takes work":                               {holds: "node-a:1", runs: "node-a:1"},
		"it is nowhere":                               {},
		"it drains":                                   {away: []coord.NodeAway{isAway("node-a", coord.AwayDraining)}, runs: "node-a:1"},
		"it was drained":                              {away: []coord.NodeAway{isAway("node-a", coord.AwayDrained)}, runs: "node-a:1"},
		"it waits before it goes":                     {away: []coord.NodeAway{isAway("node-a", coord.AwayWaiting)}, runs: "node-a:1"},
		"it is down":                                  {away: []coord.NodeAway{isAway("node-a", coord.AwayGone)}},
		"it starts":                                   {away: []coord.NodeAway{isAway("node-a", coord.AwayStarting)}},
		"its engine can't run":                        {away: []coord.NodeAway{isAway("node-a", coord.AwayFailed)}},
		"it was stopped":                              {away: []coord.NodeAway{isStopped("node-a")}},
		"it was stopped and runs again":               {holds: "node-a:1", away: []coord.NodeAway{isStopped("node-a")}, runs: "node-a:1"},
		"it does what a later build knows":            {away: []coord.NodeAway{isAway("node-a", "resting")}, runs: "node-a:1"},
		"it stopped renewing its entry":               {away: []coord.NodeAway{lapsed}},
		"another node drains":                         {away: []coord.NodeAway{isAway("node-c", coord.AwayDrained)}},
		"it is back, its entry not off yet":           {holds: "node-a:1", away: []coord.NodeAway{isAway("node-a", coord.AwayStarting)}, runs: "node-a:1"},
		"it was killed and starts again":              {holds: "node-a:0", away: []coord.NodeAway{isAway("node-a", coord.AwayStarting)}},
		"and has started":                             {holds: "node-a:0", away: []coord.NodeAway{isAway("node-a", coord.AwayJoining)}, runs: "node-a:1"},
		"and couldn't":                                {holds: "node-a:0", away: []coord.NodeAway{isAway("node-a", coord.AwayFailed)}},
		"and was drained at once":                     {holds: "node-a:0", away: []coord.NodeAway{isAway("node-a", coord.AwayDrained)}, runs: "node-a:1"},
		"it was killed, its entry before that lapsed": {holds: "node-a:0", away: []coord.NodeAway{lapsed}, runs: "node-a:0"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			leases := coordmem.New()
			if tc.holds != "" {
				holdsPresence(t, leases, "node-a", tc.holds)
			}
			e := &Engine{id: "node-b", backends: &Backends{Coord: leases, Fleet: recordsAway(t.Context(), t, tc.away...)}}
			at, err := e.whereIs(t.Context(), "node-a")
			all, allErr := e.whereAll(t.Context())
			for asked, at := range map[string]whereabouts{"asked for alone": at, "with all the others": all.nodes["node-a"]} {
				if process, runs := at.engine(); err != nil || allErr != nil || process != tc.runs || runs != (tc.runs != "") {
					t.Errorf("%s, its engine is run by %q (%v, %v, %v), want %q", asked, process, runs, err, allErr, tc.runs)
				}
			}
			if present, err := (nodeRoster{e}).Present(t.Context(), "node-a"); err != nil || present != (tc.runs != "") {
				t.Errorf("the sandbox is told %v (%v) of a node whose engine is run by %q", present, err, tc.runs)
			}
		})
	}
}

// evictedOnExecutorLog is a data node's store holding node's eviction from the executor log, as its
// applier writes one, and its return where back is set.
func evictedOnExecutorLog(t *testing.T, node string, back bool) *store.DB {
	t.Helper()
	db, estate := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	t.Cleanup(func() { _ = db.Close() })
	var readmitted any
	if back {
		readmitted = int64(60)
	}
	if err := estate.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `
			INSERT INTO executor_evictions (node_id, at, by, from_position, readmitted_position, version)
			VALUES (?, ?, 'operator', 50, ?, 60)`, node, store.EncodeTime(time.Now().UTC()), readmitted)
		return err
	}); err != nil {
		t.Fatalf("evict %s: %v", node, err)
	}
	return db
}

// A BOX'S HOST IS WAITED FOR WHILE IT RUNS OR IS STARTED AGAIN, however its starts fail: the box is on
// its disk. So is one that nothing names, for the host grace. One that was stopped keeps no box; nor
// does one that was evicted, whatever it does since: an eviction is how a person ends the wait.
//
// Mutation: take a node that is down to start again, that fails to, or that nothing names, for one
// that is gone, or a stopped one for one that comes back; ask for no eviction, or go by one taken back.
func TestABoxsHostIsWaitedForWhileItRunsOrStartsAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		holds string
		away  []coord.NodeAway
		// evicted is its eviction from the executor log, back whether it was taken back since.
		evicted, back bool
		want          sandbox.BoxHost
	}{
		"it was evicted, and takes work": {holds: "node-a:1", evicted: true},
		"it was evicted, and is down":    {away: []coord.NodeAway{isAway("node-a", coord.AwayGone)}, evicted: true},
		"it was evicted and taken back":  {holds: "node-a:1", evicted: true, back: true, want: sandbox.BoxHost{Boot: "node-a:1"}},
		"it takes work":                  {holds: "node-a:1", want: sandbox.BoxHost{Boot: "node-a:1"}},
		"it is down":                     {away: []coord.NodeAway{isAway("node-a", coord.AwayGone)}, want: sandbox.BoxHost{Awaited: "is starting again"}},
		"it starts":                      {away: []coord.NodeAway{isAway("node-a", coord.AwayStarting)}, want: sandbox.BoxHost{Awaited: "is starting again"}},
		"it fails to start": {away: []coord.NodeAway{isAway("node-a", coord.AwayFailed)}, want: sandbox.BoxHost{
			Awaited: "has yet to get its engine started (failed starts in a row: 1)"}},
		"it was stopped": {away: []coord.NodeAway{isStopped("node-a")}},
		"it is nowhere": {want: sandbox.BoxHost{Awaited: "runs no engine and has not said why, for 0s so far, " +
			"and is given up in 15m0s"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			leases := coordmem.New()
			if tc.holds != "" {
				holdsPresence(t, leases, "node-a", tc.holds)
			}
			e := &Engine{id: "node-b", backends: &Backends{Coord: leases, Fleet: recordsAway(t.Context(), t, tc.away...)}}
			if tc.evicted {
				e.backends.Store = evictedOnExecutorLog(t, "node-a", tc.back)
			}
			t.Cleanup(e.stopSilences)
			if got, err := e.boxHost(t.Context(), "node-a"); err != nil || got != tc.want {
				t.Errorf("the box's holder is told %+v (%v), want %+v", got, err, tc.want)
			}
		})
	}
}

// AN EVICTION IS JUDGED, AND THE RETENTION REPORT SAYS, WHERE A NODE IS BY BOTH RECORDS: one that is
// only away is said to do what it does, and one at work is live where it has a copy of the logs. A
// killed process's lease says nothing beside the entry of the one after it. ONE THAT WAS STOPPED IS
// GONE to an eviction, and the report says why, for as long as the record does.
//
// Mutation: go by the lease alone, or let it have the last word; count the lease of a node without
// data, or an entry that lapsed; hold the eviction of a stopped node up, or have the report call
// one that nothing answers for gone.
func TestANodeIsSeenByItsLeaseOrTheRecord(t *testing.T) {
	t.Parallel()
	lapsed := isAway("node-a", coord.AwayDrained)
	lapsed.Until = clockHere().DeadlineIn(-time.Hour)
	drained := isAway("node-a", coord.AwayDrained)
	drained.Reason = coord.AwayDrain
	unanswered := isStopped("node-a")
	unanswered.Until = lapsed.Until
	for name, tc := range map[string]struct {
		holds, roles string
		away         []coord.NodeAway
		seen         statelog.NodeSeen
		// stopped is whether the report alone says of it that it is.
		stopped bool
	}{
		"it takes work":                     {holds: "node-a:1", roles: "data", seen: statelog.NodeSeen{Live: true}},
		"it takes work and holds no log":    {holds: "node-a:1", roles: "seats"},
		"it is nowhere":                     {},
		"it was drained":                    {away: []coord.NodeAway{drained}, seen: statelog.NodeSeen{Away: "is drained"}},
		"it restarts":                       {away: []coord.NodeAway{isAway("node-a", coord.AwayGone)}, seen: statelog.NodeSeen{Away: "is restarting"}},
		"its engine can't run":              {away: []coord.NodeAway{isAway("node-a", coord.AwayFailed)}, seen: statelog.NodeSeen{Away: "can't run its engine"}},
		"it was killed and starts again":    {holds: "node-a:0", roles: "data", away: []coord.NodeAway{isAway("node-a", coord.AwayStarting)}, seen: statelog.NodeSeen{Away: "is starting"}},
		"it is back, its entry not off yet": {holds: "node-a:1", roles: "data", away: []coord.NodeAway{isAway("node-a", coord.AwayStarting)}, seen: statelog.NodeSeen{Live: true}},
		"it stopped renewing its entry":     {away: []coord.NodeAway{lapsed}},
		"another node drains":               {away: []coord.NodeAway{isAway("node-c", coord.AwayDrained)}},
		"it was stopped":                    {away: []coord.NodeAway{isStopped("node-a")}, stopped: true},
		"and nothing answers for it":        {away: []coord.NodeAway{unanswered}, stopped: true},
		"it was stopped and runs again":     {holds: "node-a:1", roles: "data", away: []coord.NodeAway{unanswered}, seen: statelog.NodeSeen{Live: true}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			leases := coordmem.New()
			if tc.holds != "" {
				if _, _, err := leases.TryAcquire(t.Context(), coord.NodeResource("node-a"), coord.AcquireOptions{
					Owner: tc.holds, TTL: time.Hour, Meta: map[string]any{"roles": []string{tc.roles}}}); err != nil {
					t.Fatal(err)
				}
			}
			e := &Engine{id: "node-b", backends: &Backends{Coord: leases, Fleet: recordsAway(t.Context(), t, tc.away...)}}
			if seen, err := e.nodeSeen(t.Context(), "node-a"); err != nil || seen != tc.seen {
				t.Errorf("the fleet sees %+v (%v), want %+v", seen, err, tc.seen)
			}
			all, err := e.whereAll(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			said := statelog.NodeSeen{Live: slices.Contains(all.liveData(), statelog.Presence{NodeID: "node-a"})}
			if n, is := all.entries()["node-a"]; is {
				said = statelog.NodeSeen{Away: awayAs(n)}
			}
			want := tc.seen
			if tc.stopped {
				want.Away = "is stopped"
			}
			if said != want {
				t.Errorf("the report says %+v, want %+v", said, want)
			}
		})
	}
}

// WHAT A NODE IS FOUND TO BE IS WHAT IT WAS AT SOME MOMENT, whatever it does as it is looked for:
// it takes its steps one after the other, and each of them after any of the reads. One that goes is
// on the record before it gives its lease up, and one that comes back is off it only once it holds
// that, which the process before it may have left standing.
//
// Mutation: read the lease before the record, or the record once; where every node is looked for,
// read it only before the leases, or only after them.
func TestANodeThatMovesAsItIsLookedForIsFound(t *testing.T) {
	t.Parallel()
	says := func(state ...coord.AwayState) func(*testing.T, *lookedInto) {
		return func(t *testing.T, f *lookedInto) {
			away, err := f.record.NodesAway(t.Context())
			away.Nodes = nil
			for _, s := range state {
				entry := isAway("node-a", s)
				if s == coord.AwayStopped {
					entry = isStopped("node-a")
				}
				away.Nodes = append(away.Nodes, entry)
			}
			if _, landed, setErr := f.record.SetNodesAway(t.Context(), away); err != nil || setErr != nil || !landed {
				t.Fatal(landed, err, setErr)
			}
		}
	}
	takesUp := func(process string) func(*testing.T, *lookedInto) {
		return func(t *testing.T, f *lookedInto) { holdsPresence(t, f.leases, "node-a", process) }
	}
	givesUp := func(t *testing.T, f *lookedInto) {
		held, err := f.leases.Get(t.Context(), coord.NodeResource("node-a"))
		if err != nil || held == nil {
			t.Fatal(held, err)
		}
		if _, err := f.leases.Release(t.Context(), held.Resource, held.Owner, held.Epoch); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		before, steps []func(*testing.T, *lookedInto)
		// runs is what runs its engine at some moment, "" for nothing.
		runs []string
	}{
		"it goes": {before: []func(*testing.T, *lookedInto){takesUp("node-a:1")},
			steps: []func(*testing.T, *lookedInto){says(coord.AwayDraining), givesUp}, runs: []string{"node-a:1"}},
		"it was drained, and is stopped by its machine": {before: []func(*testing.T, *lookedInto){says(coord.AwayDrained)},
			steps: []func(*testing.T, *lookedInto){says()}, runs: []string{"node-a:1", ""}},
		"somebody stops it": {before: []func(*testing.T, *lookedInto){takesUp("node-a:1")},
			steps: []func(*testing.T, *lookedInto){says(coord.AwayDraining), givesUp, says(coord.AwayStopped)}, runs: []string{"node-a:1", ""}},
		"it was stopped, and is started": {before: []func(*testing.T, *lookedInto){says(coord.AwayStopped)},
			steps: []func(*testing.T, *lookedInto){says(coord.AwayStarting), takesUp("node-a:1"), says()}, runs: []string{"", "node-a:1"}},
		"it comes back": {before: []func(*testing.T, *lookedInto){says(coord.AwayStarting)},
			steps: []func(*testing.T, *lookedInto){takesUp("node-a:1"), says()}, runs: []string{"", "node-a:1"}},
		"it comes back after it was killed": {before: []func(*testing.T, *lookedInto){takesUp("node-a:0"), says(coord.AwayStarting)},
			steps: []func(*testing.T, *lookedInto){givesUp, takesUp("node-a:1"), says()}, runs: []string{"", "node-a:1"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for after := range afterReads(len(tc.steps), 3) {
				for asked, look := range map[string]func(*Engine) (whereabouts, error){
					"alone": func(e *Engine) (whereabouts, error) { return e.whereIs(t.Context(), "node-a") },
					"with all the others": func(e *Engine) (whereabouts, error) {
						all, err := e.whereAll(t.Context())
						at, runs := all.nodes["node-a"]
						_, stopped := all.stopped["node-a"]
						if last, _ := all.away.Of("node-a"); at.held == nil && (runs || !stopped) && last.State == coord.AwayStopped {
							t.Errorf("its steps after %v reads, the node is among those that run (%v) or not among the stopped "+
								"ones, though the record read last says that it is stopped", after, runs)
						}
						return at, err
					},
				} {
					f := &lookedInto{leases: coordmem.New(), record: coordmem.NewFleet()}
					for _, step := range tc.before {
						step(t, f)
					}
					for i, step := range tc.steps {
						f.steps = append(f.steps, stepAsRead{after: after[i], take: func() { step(t, f) }})
					}
					at, err := look(&Engine{id: "node-b", backends: &Backends{Coord: leasesAsRead{f.leases, f}, Fleet: recordAsRead{f.record, f}}})
					if process, _ := at.engine(); err != nil || !slices.Contains(tc.runs, process) {
						t.Errorf("asked for %s, its steps after %v reads, its engine is run by %q (%v), want one of %q",
							asked, after, process, err, tc.runs)
					}
				}
			}
		})
	}
}

// afterReads is every way to have steps steps follow one another, each after 0 to reads reads.
func afterReads(steps, reads int) iter.Seq[[]int] {
	return func(yield func([]int) bool) {
		after := make([]int, steps)
		var from func(step, least int) bool
		from = func(step, least int) bool {
			if step == steps {
				return yield(after)
			}
			for n := least; n <= reads; n++ {
				if after[step] = n; !from(step+1, n) {
					return false
				}
			}
			return true
		}
		from(0, 0)
	}
}

// lookedInto is a fleet's leases and its record of the nodes away, one node of which takes its
// steps as they are read.
type lookedInto struct {
	leases *coordmem.Backend
	record *coordmem.Fleet
	steps  []stepAsRead
	reads  int
}

// stepAsRead is a step a node takes once as many reads came before it.
type stepAsRead struct {
	after int
	take  func()
}

// read is one more read, before which every step is taken that comes after those before it.
func (f *lookedInto) read() {
	for len(f.steps) > 0 && f.steps[0].after == f.reads {
		f.steps[0].take()
		f.steps = f.steps[1:]
	}
	f.reads++
}

type leasesAsRead struct {
	coord.Backend
	f *lookedInto
}

func (l leasesAsRead) Get(ctx context.Context, resource string) (*coord.Lease, error) {
	l.f.read()
	return l.Backend.Get(ctx, resource)
}

func (l leasesAsRead) ListLive(ctx context.Context, class coord.Class) ([]coord.Lease, error) {
	l.f.read()
	return l.Backend.ListLive(ctx, class)
}

type recordAsRead struct {
	wholeFleet
	f *lookedInto
}

func (r recordAsRead) NodesAway(ctx context.Context) (coord.NodesAway, error) {
	r.f.read()
	return r.wholeFleet.NodesAway(ctx)
}

// A STORE THAT CAN'T SAY NEVER SAYS THAT A NODE IS GONE, whichever of the reads fails: a node's
// running jobs are given up on this answer. The record is read twice for one that nothing names,
// and either may be the one that fails.
//
// Mutation: answer that nobody runs it where any one read failed.
func TestAnUnreachableStoreNeverSaysThatANodeIsGone(t *testing.T) {
	t.Parallel()
	unread := func(nth int32) *Backends {
		return &Backends{Coord: coordmem.New(), Fleet: &recordUnreadOnce{wholeFleet: recordsAway(t.Context(), t), nth: nth}}
	}
	for name, stores := range map[string]func() *Backends{
		"the leases can't be read": func() *Backends {
			return &Backends{Coord: unlistedLeases{unreachable{coordmem.New()}}, Fleet: recordsAway(t.Context(), t)}
		},
		"the record can't be read":       func() *Backends { return unread(1) },
		"the record can't be read again": func() *Backends { return unread(2) },
	} {
		for question, ask := range map[string]func(e *Engine) (any, error){
			"who drives its boxes": func(e *Engine) (any, error) { return nodeRoster{e}.Present(t.Context(), "node-a") },
			"where they all are":   func(e *Engine) (any, error) { return e.whereAll(t.Context()) },
			"may it be evicted":    func(e *Engine) (any, error) { return e.nodeSeen(t.Context(), "node-a") },
			"may it keep a box":    func(e *Engine) (any, error) { return e.boxHost(t.Context(), "node-a") },
		} {
			if said, err := ask(&Engine{id: "node-b", backends: stores()}); !errors.Is(err, errStoreDown) {
				t.Errorf("%s, asked %s: answered %+v (%v), want what failed", name, question, said, err)
			}
		}
	}
}

// recordUnreadOnce is a fleet's store whose record of the nodes away can't be read the nth time.
type recordUnreadOnce struct {
	wholeFleet
	nth   int32
	reads atomic.Int32
}

func (r *recordUnreadOnce) NodesAway(ctx context.Context) (coord.NodesAway, error) {
	if r.reads.Add(1) == r.nth {
		return coord.NodesAway{}, errStoreDown
	}
	return r.wholeFleet.NodesAway(ctx)
}

// noRecord is a fleet's store whose record of the nodes away can't be read.
type noRecord struct{ wholeFleet }

func (noRecord) NodesAway(context.Context) (coord.NodesAway, error) {
	return coord.NodesAway{}, errStoreDown
}

// unlistedLeases is a coordination store whose leases can't be listed.
type unlistedLeases struct{ coord.Backend }

func (unlistedLeases) ListLive(context.Context, coord.Class) ([]coord.Lease, error) {
	return nil, errStoreDown
}
