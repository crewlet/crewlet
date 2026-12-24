package coord_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// awayAt is a fleet clock standing at t.
func awayAt(t time.Time) fleettime.Clock {
	return fleettime.New(func() time.Time { return t }, nil)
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
		{Node: "node-a", Reason: coord.AwayRestart, Until: clock.DeadlineIn(time.Minute)},
		{Node: "node-b", Reason: coord.AwayDrain, Until: clock.DeadlineIn(3 * time.Minute)},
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
		{Node: "restarted", Reason: coord.AwayRestart, Until: until},
		{Node: "drained", Reason: coord.AwayDrain, Until: until},
		{Node: "stopped", Reason: coord.AwayStop, Until: until},
	}}
	fresh := coord.NodeAway{Node: "fresh", Reason: coord.AwayDrain, Until: awayAt(told).DeadlineIn(48 * time.Hour)}
	for _, tc := range []struct {
		after time.Duration
		want  string
	}{
		{0, "[restarted drained stopped fresh]"},
		{time.Hour, "[restarted fresh]"},
		{25 * time.Hour, "[fresh]"},
	} {
		got, err := away.With(fresh, awayAt(told.Add(tc.after)))
		if err != nil || nodesOf(got.Nodes) != tc.want || got.Version != 7 {
			t.Errorf("after %v the record holds %s at version %d (%v), want %s at 7", tc.after,
				nodesOf(got.Nodes), got.Version, err, tc.want)
		}
	}
	if nodesOf(away.Nodes) != "[restarted drained stopped]" {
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
	var away coord.NodesAway
	for i := range coord.MaxNodesAway {
		var err error
		away, err = away.With(coord.NodeAway{Node: fmt.Sprintf("node-%d", i), Until: clock.DeadlineIn(time.Minute)}, clock)
		if err != nil {
			t.Fatalf("node %d: %v", i, err)
		}
	}
	again, err := away.With(coord.NodeAway{Node: "node-0", InFlight: 5, Until: clock.DeadlineIn(time.Minute)}, clock)
	if err != nil || len(again.Nodes) != coord.MaxNodesAway || again.Nodes[0].InFlight != 5 {
		t.Errorf("writing node-0 again = %s (%v), want it in its place", nodesOf(again.Nodes), err)
	}
	if _, err := away.With(coord.NodeAway{Node: "one-more", Until: clock.DeadlineIn(time.Minute)}, clock); !errors.Is(err, coord.ErrNodesAwayFull) {
		t.Errorf("a node past the record's room = %v, want it refused", err)
	}
	away.Nodes[2].Reason, away.Nodes[2].Until = coord.AwayRestart, clock.DeadlineIn(-time.Hour)
	if with, err := away.With(coord.NodeAway{Node: "one-more", Until: clock.DeadlineIn(time.Minute)}, clock); err != nil ||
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
