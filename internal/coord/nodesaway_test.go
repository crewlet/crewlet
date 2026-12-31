package coord_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// awayAt is a fleet clock standing at t.
func awayAt(t time.Time) fleettime.Clock {
	return fleettime.New(func() time.Time { return t }, nil)
}

// awayFor is what node says of itself: it goes for reason, and says so until then.
func awayFor(node string, reason coord.AwayReason, until fleettime.Deadline) coord.NodeAway {
	return coord.NodeAway{Node: node, Boot: node + ":first", Reason: reason, State: coord.AwayDraining,
		Since: time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC), Until: until}
}

// stoppedNode is what node says of itself once Ada had it stopped, until then.
func stoppedNode(node string, until fleettime.Deadline) coord.NodeAway {
	n := awayFor(node, coord.AwayStop, until)
	n.State, n.By, n.ByKind = coord.AwayStopped, "ada", iam.ActorHuman
	return n
}

// nodesOf is who is on the record, in its order.
func nodesOf(entries []coord.NodeAway) string {
	var nodes []string
	for _, n := range entries {
		nodes = append(nodes, n.Node)
	}
	return fmt.Sprint(nodes)
}

// A node holds the others up for as long as its entry stands and no longer, and
// never itself: the process that comes back finds its own entry there.
//
// Mutation: count a lapsed entry, or the node's own.
func TestOnlyANodeThatStandsAwayHoldsTheOthers(t *testing.T) {
	told := time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)
	clock := awayAt(told)
	away := coord.NodesAway{Nodes: []coord.NodeAway{
		awayFor("node-a", coord.AwayRestart, clock.DeadlineIn(time.Minute)),
		awayFor("node-b", coord.AwayDrain, clock.DeadlineIn(3*time.Minute)),
	}}
	for _, tc := range []struct {
		node  string
		after time.Duration
		want  string
	}{
		{"node-c", 0, "[node-a node-b]"},
		{"node-a", 0, "[node-b]"},
		{"node-c", 2 * time.Minute, "[node-b]"},
		{"node-c", 4 * time.Minute, "[]"},
	} {
		if got := nodesOf(away.Others(tc.node, awayAt(told.Add(tc.after)))); got != tc.want {
			t.Errorf("%s after %v is held up by %s, want %s", tc.node, tc.after, got, tc.want)
		}
	}
}

// A STOPPED NODE KEEPS NOBODY FROM GOING, while whoever looks for it still finds it: it isn't on
// its way down or back, and it may stay as it is for a month.
//
// Mutation: hold the others up for it, or leave it out of what the record says.
func TestAStoppedNodeHoldsNobodyUp(t *testing.T) {
	clock := awayAt(time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC))
	soon := clock.DeadlineIn(time.Minute)
	stopping := stoppedNode("stopping", soon)
	stopping.State = coord.AwayDraining
	away := coord.NodesAway{Nodes: []coord.NodeAway{
		stoppedNode("stopped", soon), stopping, awayFor("drained", coord.AwayDrain, soon),
	}}
	if got, want := nodesOf(away.Others("node-a", clock)), "[stopping drained]"; got != want {
		t.Errorf("node-a is held up by %s, want %s", got, want)
	}
	if got, want := nodesOf(away.Others("stopping", clock)), "[drained]"; got != want {
		t.Errorf("the one that stops is held up by %s, want %s", got, want)
	}
	if got, want := nodesOf(away.Now(clock)), "[stopped stopping drained]"; got != want {
		t.Errorf("on the record are %s, want %s", got, want)
	}
}

// WHAT FOLLOWS FROM AN ENGINE THAT IS DOWN can't be undone (its boxes are given up, its node is
// evicted), so each state says whether it runs, and one that only a later build knows counts as
// one in which it does.
//
// Mutation: call the engine of a stopped node one that runs, or that of a state nobody knows
// one that doesn't.
func TestEachStateSaysWhetherTheEngineRuns(t *testing.T) {
	runs := map[coord.AwayState]bool{coord.AwayDraining: true, coord.AwayDrained: true, coord.AwayWaiting: true,
		coord.AwayJoining: true, coord.AwayGone: false, coord.AwayStarting: false, coord.AwayFailed: false,
		coord.AwayStopped: false}
	for _, state := range coord.AwayStates {
		want, said := runs[state]
		if got := (coord.NodeAway{State: state}).Runs(); !said || got != want {
			t.Errorf("the engine of a node that is %s runs: %v, want %v (known here: %v)", state, got, want, said)
		}
	}
	if !(coord.NodeAway{State: "asleep"}).Runs() {
		t.Error("the engine of a node in a state this build doesn't know is taken for one that is down")
	}
}

// A node that lapsed leaves the record with the next write, but one that went for a restart
// and never came back stays a day, so whoever looks for it finds what became of it, and one
// that was stopped a month: nothing answers for it once its machine is off, and nobody misses it.
//
// Mutation: keep every lapsed entry, or none, or a stopped node's no longer than a restart's.
func TestWhatBecameOfANodeStaysOnTheRecord(t *testing.T) {
	told := time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)
	until := awayAt(told).DeadlineIn(time.Minute)
	away := coord.NodesAway{Version: 7, Nodes: []coord.NodeAway{
		awayFor("restarted", coord.AwayRestart, until),
		awayFor("drained", coord.AwayDrain, until),
		awayFor("ended", coord.AwayStop, until),
		awayFor("started", coord.AwayStart, until),
		stoppedNode("stopped", until),
	}}
	fresh := awayFor("fresh", coord.AwayDrain, awayAt(told).DeadlineIn(48*time.Hour))
	for _, tc := range []struct {
		after time.Duration
		want  string
	}{
		{0, "[restarted drained ended started stopped fresh]"},
		{time.Hour, "[restarted stopped fresh]"},
		{25 * time.Hour, "[stopped fresh]"},
		{29 * 24 * time.Hour, "[stopped fresh]"},
		{31 * 24 * time.Hour, "[fresh]"},
	} {
		got, err := away.With(fresh, awayAt(told.Add(tc.after)))
		if err != nil || nodesOf(got.Nodes) != tc.want || got.Version != 7 {
			t.Errorf("after %v the record holds %s at version %d (%v), want %s at 7", tc.after,
				nodesOf(got.Nodes), got.Version, err, tc.want)
		}
	}
	if nodesOf(away.Nodes) != "[restarted drained ended started stopped]" {
		t.Errorf("a record was changed in place: %s", nodesOf(away.Nodes))
	}
}

// fullRecord is the record with both its rooms full, until then: node-0 and on are being restarted, and
// stopped-0 and on were stopped.
func fullRecord(t *testing.T, clock fleettime.Clock, until fleettime.Deadline) coord.NodesAway {
	t.Helper()
	var away coord.NodesAway
	put := func(n coord.NodeAway) {
		t.Helper()
		with, err := away.With(n, clock)
		if err != nil {
			t.Fatalf("%s: %v", n.Node, err)
		}
		away = with
	}
	for i := range coord.MaxNodesAway {
		put(awayFor(fmt.Sprintf("node-%d", i), coord.AwayRestart, until))
	}
	for i := range coord.MaxNodesStopped {
		put(stoppedNode(fmt.Sprintf("stopped-%d", i), until))
	}
	if err := away.Validate(); err != nil || len(away.Nodes) != coord.MaxNodesAway+coord.MaxNodesStopped {
		t.Fatalf("both rooms full hold %d nodes (%v)", len(away.Nodes), err)
	}
	return away
}

// A node has one entry, written over where it stood, however full the record is and even as one that
// lapses at once, which is the last word of a stopped node whose machine is switched off.
//
// Mutation: append an entry its node already has, or have it give its own place up.
func TestANodeHasOneEntry(t *testing.T) {
	clock := awayAt(time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC))
	soon := clock.DeadlineIn(time.Minute)
	away := fullRecord(t, clock, soon)
	busy, off := awayFor("node-0", coord.AwayRestart, soon), stoppedNode("stopped-0", clock.DeadlineIn(-time.Second))
	busy.InFlight = 5
	for i, n := range map[int]coord.NodeAway{0: busy, coord.MaxNodesAway: off} {
		again, err := away.With(n, clock)
		if err != nil || len(again.Nodes) != len(away.Nodes) || !reflect.DeepEqual(again.Nodes[i], n) {
			t.Errorf("writing %s again = %s (%v), want it in its place", n.Node, nodesOf(again.Nodes), err)
		}
	}
	if left := away.Without("node-0", clock); len(left.Nodes) != len(away.Nodes)-1 {
		t.Errorf("without node-0 the record holds %d", len(left.Nodes))
	} else if _, there := left.Of("node-0"); there {
		t.Error("node-0 is still on the record it was taken off")
	}
}

// NODES THAT WERE STOPPED HAVE A ROOM OF THEIR OWN, so many of them never keep another from being
// restarted. A node past its room is refused rather than dropped without a word, unless one in it
// that has lapsed can give its place up: that one holds nobody up.
//
// Mutation: let either room be outgrown, count the two as one, or give up a place that stands, one
// in the other room, or the one it is asked for.
func TestTheRecordHasARoomForThoseThatGoAndOneForTheStopped(t *testing.T) {
	clock := awayAt(time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC))
	soon := clock.DeadlineIn(time.Minute)
	for name, tc := range map[string]struct {
		more coord.NodeAway
		// gives is one in the room of more, and other one in the other.
		gives, other string
	}{
		"one more that goes":        {awayFor("one-more", coord.AwayRestart, soon), "node-2", "stopped-3"},
		"one more that was stopped": {stoppedNode("one-more", soon), "stopped-2", "node-3"},
		"one that went to be":       {stoppedNode("node-1", soon), "stopped-2", "node-3"},
	} {
		away := fullRecord(t, clock, soon)
		lapse := func(node string) {
			i := slices.IndexFunc(away.Nodes, func(n coord.NodeAway) bool { return n.Node == node })
			away.Nodes[i].Until = clock.DeadlineIn(-time.Hour)
		}
		lapse(tc.other)
		if _, err := away.With(tc.more, clock); !errors.Is(err, coord.ErrNodesAwayFull) {
			t.Errorf("%s = %v, want it refused", name, err)
		}
		late := tc.more // As one is whose node was held up on the way here.
		late.Until = clock.DeadlineIn(-time.Second)
		if _, err := away.With(late, clock); !errors.Is(err, coord.ErrNodesAwayFull) {
			t.Errorf("%s, itself lapsed = %v, want it refused, not left out", name, err)
		}
		past := away.Without(tc.more.Node, clock)
		past.Nodes = append(past.Nodes, tc.more)
		if err := past.Validate(); !errors.Is(err, coord.ErrInvalidNodesAway) {
			t.Errorf("a record with %s = %v, want it refused", name, err)
		}
		lapse(tc.gives)
		with, err := away.With(tc.more, clock)
		if err != nil || with.Validate() != nil {
			t.Errorf("%s once %s has lapsed = %s (%v), want it in that one's place", name, tc.gives,
				nodesOf(with.Nodes), err)
		}
		for node, want := range map[string]bool{tc.more.Node: true, tc.gives: false, tc.other: true} {
			if _, there := with.Of(node); there != want {
				t.Errorf("%s: %s is on the record: %v, want %v", name, node, there, want)
			}
		}
	}
}

// AN ENTRY THAT SAYS TOO LITTLE OR TOO MUCH never gets on the record, and is refused where
// its node puts it there.
//
// Mutation: put an entry on the record without looking at it.
func TestAnEntryIsJudgedAsItsNodePutsItOnTheRecord(t *testing.T) {
	clock := awayAt(time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC))
	whole := awayFor("node-a", coord.AwayRestart, clock.DeadlineIn(time.Minute))
	failure := func() *coord.NodeFailure {
		return &coord.NodeFailure{Error: "no such key", Version: "v1.2.3", Tries: 1, Since: whole.Since}
	}
	failing := func(spoil func(*coord.NodeFailure)) func(*coord.NodeAway) {
		return func(n *coord.NodeAway) {
			n.State, n.Failed = coord.AwayFailed, failure()
			spoil(n.Failed)
		}
	}
	stopped := func(spoil func(*coord.NodeAway)) func(*coord.NodeAway) {
		return func(n *coord.NodeAway) {
			*n = stoppedNode(n.Node, n.Until)
			spoil(n)
		}
	}
	failed := whole
	failing(func(*coord.NodeFailure) {})(&failed)
	nobodyThere := stoppedNode("node-a", whole.Until) // Its engine ended, and nothing stands in for it yet.
	nobodyThere.Boot = ""
	atWork := whole
	atWork.Roles, atWork.Files = strings.Repeat("r", coord.MaxNodeRolesBytes), &coord.FilesStatus{Version: 7}
	atWork.Keys = &coord.KeysStatus{Newest: "0a1b2c3d4e5f"}
	for _, good := range []coord.NodeAway{whole, failed, stoppedNode("node-a", whole.Until), nobodyThere, atWork} {
		if with, err := (coord.NodesAway{}).With(good, clock); err != nil || len(with.Nodes) != 1 {
			t.Fatalf("a whole entry = %s (%v), want it on the record", nodesOf(with.Nodes), err)
		}
	}
	for why, spoil := range map[string]func(*coord.NodeAway){
		"no node":               func(n *coord.NodeAway) { n.Node = "" },
		"no process":            func(n *coord.NodeAway) { n.Boot = "" },
		"an unknown reason":     func(n *coord.NodeAway) { n.Reason = "nap" },
		"an unknown state":      func(n *coord.NodeAway) { n.State = "asleep" },
		"more roles than any":   func(n *coord.NodeAway) { n.Roles = strings.Repeat("r", coord.MaxNodeRolesBytes+1) },
		"roles that are none":   func(n *coord.NodeAway) { n.Roles = "<data>" },
		"an unknown author":     func(n *coord.NodeAway) { n.ByKind = "ghost" },
		"a long name":           func(n *coord.NodeAway) { n.By = strings.Repeat("n", coord.MaxActorBytes+1) },
		"less than no work":     func(n *coord.NodeAway) { n.InFlight = -1 },
		"less than no time":     func(n *coord.NodeAway) { n.Trying = -1 },
		"a long wait":           func(n *coord.NodeAway) { n.Waits = strings.Repeat("w", coord.MaxAwayWaitsBytes+1) },
		"nobody knows when":     func(n *coord.NodeAway) { n.Since = time.Time{} },
		"nobody knows how long": func(n *coord.NodeAway) { n.Until = fleettime.Deadline{} },

		"an engine that failed at nothing": func(n *coord.NodeAway) { n.State = coord.AwayFailed },
		"a failure and a wait": func(n *coord.NodeAway) {
			n.State, n.Waits, n.Failed = coord.AwayFailed, "for node-b", failure()
		},
		"nobody who had it stopped": func(n *coord.NodeAway) { n.Reason, n.State = coord.AwayStop, coord.AwayStopped },
		"a restart that is stopped": func(n *coord.NodeAway) { n.State, n.ByKind = coord.AwayStopped, iam.ActorHuman },
		"a stop that has a role":    stopped(func(n *coord.NodeAway) { n.Roles = "data" }),
		"a stop that has work left": stopped(func(n *coord.NodeAway) { n.InFlight = 1 }),
		"a stop that still waits":   stopped(func(n *coord.NodeAway) { n.Waits = "for node-b" }),
		"a stop that failed":        stopped(func(n *coord.NodeAway) { n.Failed = failure() }),
		"a stop that starts":        stopped(func(n *coord.NodeAway) { n.Trying = time.Second }),
		"a stop that has files":     stopped(func(n *coord.NodeAway) { n.Files = &coord.FilesStatus{} }),
		"a start that has files": func(n *coord.NodeAway) {
			n.State, n.Files = coord.AwayStarting, &coord.FilesStatus{}
		},
		"files through an engine that failed": func(n *coord.NodeAway) {
			n.State, n.Failed, n.Files = coord.AwayJoining, failure(), &coord.FilesStatus{}
		},
		"a stop that has a key": stopped(func(n *coord.NodeAway) { n.Keys = &coord.KeysStatus{} }),
		"a start that has a key": func(n *coord.NodeAway) {
			n.State, n.Keys = coord.AwayStarting, &coord.KeysStatus{}
		},
		"a key of an engine that failed": func(n *coord.NodeAway) {
			n.State, n.Failed, n.Keys = coord.AwayJoining, failure(), &coord.KeysStatus{}
		},
		"less than no last copies": stopped(func(n *coord.NodeAway) { n.LastCopies.Streams = -1 }),
		"no last copies, known":    stopped(func(n *coord.NodeAway) { n.LastCopies.Known = true }),
		"a failure without words":  failing(func(f *coord.NodeFailure) { f.Error = "" }),
		"a failure told at length": failing(func(f *coord.NodeFailure) { f.Error = strings.Repeat("e", coord.MaxAwayErrorBytes+1) }),
		"a long version":           failing(func(f *coord.NodeFailure) { f.Version = strings.Repeat("v", 65) }),
		"a failure of no try":      failing(func(f *coord.NodeFailure) { f.Tries = 0 }),
		"a failure at no time":     failing(func(f *coord.NodeFailure) { f.Since = time.Time{} }),
	} {
		bad := whole
		spoil(&bad)
		if with, err := (coord.NodesAway{}).With(bad, clock); !errors.Is(err, coord.ErrInvalidNodesAway) || len(with.Nodes) != 0 {
			t.Errorf("an entry with %s = %s (%v), want it refused", why, nodesOf(with.Nodes), err)
		}
	}
}

// WHAT KEEPS A NODE FROM A STORE IS CUT TO ITS ROOM IN THE ENTRY, a part of what its status has for it, since all the
// entries are one record. The node's own word stays whole.
//
// Mutations: refuse it; leave it as long as it is; give it a row's room; cut what the caller holds.
func TestWhyANodeCantUseAStoreFitsItsEntry(t *testing.T) {
	clock := awayAt(time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC))
	entry, long := awayFor("node-a", coord.AwayDrain, clock.DeadlineIn(time.Minute)), strings.Repeat("<", coord.MaxUnopenedWhyBytes)
	entry.Files = &coord.FilesStatus{Version: 7, Unopened: []coord.UnopenedStore{{At: 1, Why: long}, {At: 2, Why: "no such bucket"}}}
	with, err := (coord.NodesAway{}).With(entry, clock)
	if err != nil || len(with.Nodes) != 1 || with.Nodes[0].Files == nil || len(with.Nodes[0].Files.Unopened) != 2 {
		t.Fatalf("With = %+v, %v; want what it can't use on the record", with, err)
	}
	unopened := with.Nodes[0].Files.Unopened
	if stored := coord.TextBytes(unopened[0].Why); stored > coord.MaxAwayUnopenedWhyBytes || stored < coord.MaxAwayUnopenedWhyBytes/2 {
		t.Errorf("a long reason takes %d bytes stored, want at most %d and most of them", stored, coord.MaxAwayUnopenedWhyBytes)
	}
	if unopened[1].Why != "no such bucket" || entry.Files.Unopened[0].Why != long {
		t.Errorf("a short one is %q on it, and the node's own word is %d characters now", unopened[1].Why, len(entry.Files.Unopened[0].Why))
	}
}

// A FAILURE FOLLOWS THE LAST OF ITS ROW, whoever saw that one: it is one more, unless whoever saw this
// one has seen more, and the row is as old as the first that either knows of.
//
// Mutation: count from what one of them has seen alone, or take the later instant.
func TestAFailureFollowsTheLastOfItsRow(t *testing.T) {
	first := time.Date(2026, 12, 25, 8, 0, 0, 0, time.UTC)
	later := first.Add(time.Hour)
	row := func(tries int, since time.Time) coord.NodeFailure {
		return coord.NodeFailure{Error: "no such key", Version: "v2", Tries: tries, Since: since}
	}
	for name, tc := range map[string]struct{ before, sees, want coord.NodeFailure }{
		"seen for the first time":        {row(5, first), row(1, later), row(6, first)},
		"seen by one that saw them all":  {row(5, first), row(6, first), row(6, first)},
		"seen by one that has seen more": {row(1, later), row(4, first), row(4, first)},
	} {
		tc.before.Error, tc.before.Version = "killed", "v1"
		if got := tc.sees.Following(tc.before); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v follows %+v as %+v, want %+v", name, tc.sees, tc.before, got, tc.want)
		}
	}
}

// A NODE WRITES AGAIN WHAT THE OTHERS SAY, and one that runs a later release can say what
// this one has no words for. It is all there after this one's write.
//
// Mutation: drop what an entry, or the record, holds that this build can't read.
func TestWhatALaterReleaseSaysOutlivesThisOnesWrite(t *testing.T) {
	const theirs = `{"node":"later","boot":"later:first","reason":"nap","state":"asleep","by_kind":"ghost",` +
		`"since":"2026-12-24T14:00:00Z","in_flight":0,"until":"2026-12-24T15:00:00Z","dreams":{"of":"sheep"},` +
		`"files":{"version":7,"puts":0,"unopened":[{"at":1,"why":"no such bucket","since":"noon"}],"reads":3},` +
		`"failed":{"error":"no such key","tries":2,"since":"2026-12-24T14:00:00Z","blames":["the moon"]}}`
	var read coord.NodesAway
	if err := json.Unmarshal([]byte(`{"nodes":[`+theirs+`],"weather":"mild"}`), &read); err != nil {
		t.Fatal(err)
	}
	clock := awayAt(time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC))
	with, err := read.With(awayFor("node-a", coord.AwayRestart, clock.DeadlineIn(time.Minute)), clock)
	if err != nil {
		t.Fatal(err)
	}
	if err = with.Validate(); err != nil {
		t.Errorf("the record with both = %v, want it written", err)
	}
	stored, err := json.Marshal(with)
	if err != nil {
		t.Fatal(err)
	}
	var kept struct {
		Nodes   []map[string]any `json:"nodes"`
		Weather string           `json:"weather"`
	}
	var want map[string]any
	if err = errors.Join(json.Unmarshal(stored, &kept), json.Unmarshal([]byte(theirs), &want)); err != nil {
		t.Fatal(err)
	}
	if len(kept.Nodes) != 2 || !reflect.DeepEqual(kept.Nodes[0], want) || kept.Weather != "mild" {
		t.Errorf("written as %s, want what was read of the later node as it was: %s", stored, theirs)
	}
}
