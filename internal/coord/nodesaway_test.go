package coord_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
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

// A node that lapsed leaves the record with the next write, but one that went for a
// restart and never came back stays a day, so whoever looks for it finds what became
// of it.
//
// Mutation: keep every lapsed entry, or none.
func TestARestartThatNeverCameBackStaysOnTheRecordADay(t *testing.T) {
	told := time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)
	until := awayAt(told).DeadlineIn(time.Minute)
	away := coord.NodesAway{Version: 7, Nodes: []coord.NodeAway{
		awayFor("restarted", coord.AwayRestart, until),
		awayFor("drained", coord.AwayDrain, until),
		awayFor("stopped", coord.AwayStop, until),
		awayFor("started", coord.AwayStart, until),
	}}
	fresh := awayFor("fresh", coord.AwayDrain, awayAt(told).DeadlineIn(48*time.Hour))
	for _, tc := range []struct {
		after time.Duration
		want  string
	}{
		{0, "[restarted drained stopped started fresh]"},
		{time.Hour, "[restarted fresh]"},
		{25 * time.Hour, "[fresh]"},
	} {
		got, err := away.With(fresh, awayAt(told.Add(tc.after)))
		if err != nil || nodesOf(got.Nodes) != tc.want || got.Version != 7 {
			t.Errorf("after %v the record holds %s at version %d (%v), want %s at 7", tc.after,
				nodesOf(got.Nodes), got.Version, err, tc.want)
		}
	}
	if nodesOf(away.Nodes) != "[restarted drained stopped started]" {
		t.Errorf("a record was changed in place: %s", nodesOf(away.Nodes))
	}
}

// A node has one entry, written over where it stood, and a node past the record's
// room is refused rather than dropped without a word: unless a restart that is overdue
// can give its place up, which holds nobody up and so keeps nobody from going.
//
// Mutation: append an entry its node already has, let the record outgrow its room, or
// give up a place that stands.
func TestANodeHasOneEntryAndTheRecordHasARoom(t *testing.T) {
	clock := awayAt(time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC))
	soon := clock.DeadlineIn(time.Minute)
	var away coord.NodesAway
	for i := range coord.MaxNodesAway {
		var err error
		away, err = away.With(awayFor(fmt.Sprintf("node-%d", i), coord.AwayDrain, soon), clock)
		if err != nil {
			t.Fatalf("node %d: %v", i, err)
		}
	}
	busy := awayFor("node-0", coord.AwayDrain, soon)
	busy.InFlight = 5
	again, err := away.With(busy, clock)
	if err != nil || len(again.Nodes) != coord.MaxNodesAway || again.Nodes[0].InFlight != 5 {
		t.Errorf("writing node-0 again = %s (%v), want it in its place", nodesOf(again.Nodes), err)
	}
	oneMore := awayFor("one-more", coord.AwayDrain, soon)
	if _, err := away.With(oneMore, clock); !errors.Is(err, coord.ErrNodesAwayFull) {
		t.Errorf("a node past the record's room = %v, want it refused", err)
	}
	away.Nodes[2].Reason, away.Nodes[2].Until = coord.AwayRestart, clock.DeadlineIn(-time.Hour)
	if with, err := away.With(oneMore, clock); err != nil ||
		len(with.Nodes) != coord.MaxNodesAway || with.Nodes[coord.MaxNodesAway-1].Node != "one-more" {
		t.Errorf("beside a restart that is overdue the record holds %s (%v), want one-more in its place",
			nodesOf(with.Nodes), err)
	} else if _, there := with.Of("node-2"); there {
		t.Error("the overdue restart kept its place")
	}
	if left := away.Without("node-0", clock); len(left.Nodes) != coord.MaxNodesAway-1 {
		t.Errorf("without node-0 the record holds %d", len(left.Nodes))
	} else if _, there := left.Of("node-0"); there {
		t.Error("node-0 is still on the record it was taken off")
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
	failed := whole
	failing(func(*coord.NodeFailure) {})(&failed)
	for _, good := range []coord.NodeAway{whole, failed} {
		if with, err := (coord.NodesAway{}).With(good, clock); err != nil || len(with.Nodes) != 1 {
			t.Fatalf("a whole entry = %s (%v), want it on the record", nodesOf(with.Nodes), err)
		}
	}
	for why, spoil := range map[string]func(*coord.NodeAway){
		"no node":               func(n *coord.NodeAway) { n.Node = "" },
		"no process":            func(n *coord.NodeAway) { n.Boot = "" },
		"an unknown reason":     func(n *coord.NodeAway) { n.Reason = "nap" },
		"an unknown state":      func(n *coord.NodeAway) { n.State = "asleep" },
		"a long mode":           func(n *coord.NodeAway) { n.Mode = strings.Repeat("m", 17) },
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
