package engine

import (
	"context"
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
//
// Mutation: go by the lease alone, by any entry on the record, or by an entry beside a lease; take
// a state this build doesn't know for an engine that is down.
func TestWhatRunsANodeIsWhatItsLeaseOrTheRecordNames(t *testing.T) {
	t.Parallel()
	lapsed := isAway("node-a", coord.AwayDrained)
	lapsed.Until = clockHere().DeadlineIn(-time.Hour)
	for name, tc := range map[string]struct {
		holds string
		away  []coord.NodeAway
		runs  string
	}{
		"it takes work":                     {holds: "node-a:2", runs: "node-a:2"},
		"it is nowhere":                     {},
		"it drains":                         {away: []coord.NodeAway{isAway("node-a", coord.AwayDraining)}, runs: "node-a:1"},
		"it was drained":                    {away: []coord.NodeAway{isAway("node-a", coord.AwayDrained)}, runs: "node-a:1"},
		"it waits before it goes":           {away: []coord.NodeAway{isAway("node-a", coord.AwayWaiting)}, runs: "node-a:1"},
		"it is down":                        {away: []coord.NodeAway{isAway("node-a", coord.AwayGone)}},
		"it starts":                         {away: []coord.NodeAway{isAway("node-a", coord.AwayStarting)}},
		"its engine can't run":              {away: []coord.NodeAway{isAway("node-a", coord.AwayFailed)}},
		"it does what a later build knows":  {away: []coord.NodeAway{isAway("node-a", "resting")}, runs: "node-a:1"},
		"it stopped renewing its entry":     {away: []coord.NodeAway{lapsed}},
		"another node drains":               {away: []coord.NodeAway{isAway("node-c", coord.AwayDrained)}},
		"it is back, its entry not off yet": {holds: "node-a:2", away: []coord.NodeAway{isAway("node-a", coord.AwayDrained)}, runs: "node-a:2"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			leases := coordmem.New()
			if tc.holds != "" {
				holdsPresence(t, leases, "node-a", tc.holds)
			}
			e := &Engine{id: "node-b", backends: &Backends{Coord: leases, Fleet: recordsAway(t, tc.away...)}}
			at, err := e.whereIs(t.Context(), "node-a")
			if process, runs := at.engine(); err != nil || process != tc.runs || runs != (tc.runs != "") {
				t.Errorf("its engine is run by %q (%v, %v), want %q", process, runs, err, tc.runs)
			}
			if present, err := (nodeRoster{e}).Present(t.Context(), "node-a"); err != nil || present != (tc.runs != "") {
				t.Errorf("the sandbox is told %v (%v) of a node whose engine is run by %q", present, err, tc.runs)
			}
		})
	}
}

// readAs is a store whose record of the nodes away is read once then has been run, and can't
// be where it failed.
type readAs struct {
	wholeFleet
	then func() error
}

func (r readAs) NodesAway(ctx context.Context) (coord.NodesAway, error) {
	if err := r.then(); err != nil {
		return coord.NodesAway{}, err
	}
	return r.wholeFleet.NodesAway(ctx)
}

// A NODE THAT COMES BACK AS IT IS LOOKED FOR IS FOUND: it takes its lease up before it comes off
// the record, so one that did both between the two reads is on neither as each is read.
//
// Mutation: read the lease once.
func TestANodeThatComesBackAsItIsLookedForIsFound(t *testing.T) {
	t.Parallel()
	leases := coordmem.New()
	comesBack := func() error { holdsPresence(t, leases, "node-a", "node-a:2"); return nil }
	e := &Engine{id: "node-b", backends: &Backends{Coord: leases, Fleet: readAs{recordsAway(t), comesBack}}}
	at, err := e.whereIs(t.Context(), "node-a")
	if process, _ := at.engine(); err != nil || process != "node-a:2" {
		t.Errorf("its engine is run by %q (%v), want the process that came back", process, err)
	}
}

// A STORE THAT CAN'T SAY NEVER SAYS THAT A NODE IS GONE, whichever of the two reads fails: a node's
// running jobs are given up on this answer.
//
// Mutation: answer that nobody runs it where either read failed.
func TestAnUnreachableStoreNeverSaysThatANodeIsGone(t *testing.T) {
	t.Parallel()
	for name, b := range map[string]*Backends{
		"the leases can't be read": {Coord: unreachable{coordmem.New()}, Fleet: recordsAway(t)},
		"the record can't be read": {Coord: coordmem.New(), Fleet: readAs{recordsAway(t), func() error { return errStoreDown }}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			roster := nodeRoster{&Engine{id: "node-b", backends: b}}
			if present, err := roster.Present(t.Context(), "node-a"); err == nil {
				t.Errorf("answered %v, want what failed", present)
			}
		})
	}
}
