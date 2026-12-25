package engine

import (
	"context"
	"iter"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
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

// recordsAway is a fleet's store whose record of the nodes away holds entries.
func recordsAway(t *testing.T, entries ...coord.NodeAway) *coordmem.Fleet {
	t.Helper()
	record := coordmem.NewFleet()
	if _, landed, err := record.SetNodesAway(t.Context(), coord.NodesAway{Nodes: entries}); err != nil || !landed {
		t.Fatal(landed, err)
	}
	return record
}

// WHAT RUNS A NODE'S ENGINE IS WHAT ITS LEASE NAMES, AND THE RECORD WHERE IT HOLDS NONE: a node
// that drains or was drained takes no work and runs on, with the boxes it launched. One that is
// down, starts or can't run its engine doesn't, and an entry nobody renews any more says nothing.
// Nor does the lease of a process that was killed, once the record names the one after it.
//
// Mutation: go by the lease alone, by any entry on the record, or by the entry that the lease's own
// process left there; take a state this build doesn't know for an engine that is down.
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
			e := &Engine{id: "node-b", backends: &Backends{Coord: leases, Fleet: recordsAway(t, tc.away...)}}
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
				away.Nodes = append(away.Nodes, isAway("node-a", s))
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
		"it was drained, and is stopped": {before: []func(*testing.T, *lookedInto){says(coord.AwayDrained)},
			steps: []func(*testing.T, *lookedInto){says()}, runs: []string{"node-a:1", ""}},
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
						return all.nodes["node-a"], err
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

// A STORE THAT CAN'T SAY NEVER SAYS THAT A NODE IS GONE, whichever of the two reads fails: a node's
// running jobs are given up on this answer.
//
// Mutation: answer that nobody runs it where either read failed.
func TestAnUnreachableStoreNeverSaysThatANodeIsGone(t *testing.T) {
	t.Parallel()
	for name, b := range map[string]*Backends{
		"the leases can't be read": {Coord: unlistedLeases{unreachable{coordmem.New()}}, Fleet: recordsAway(t)},
		"the record can't be read": {Coord: coordmem.New(), Fleet: noRecord{recordsAway(t)}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := &Engine{id: "node-b", backends: b}
			if present, err := (nodeRoster{e}).Present(t.Context(), "node-a"); err == nil {
				t.Errorf("answered %v, want what failed", present)
			}
			if all, err := e.whereAll(t.Context()); err == nil {
				t.Errorf("answered %+v for all of them, want what failed", all)
			}
		})
	}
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
