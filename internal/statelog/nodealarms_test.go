package statelog_test

import (
	"cmp"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// nodesAt is the instant every reading of nodes here is evaluated at.
var nodesAt = time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

// nodeAlarms is what a reading of one node raises: each kind, with its entry. Anybody could be heard
// for the grace where n doesn't say for how long.
func nodeAlarms(t *testing.T, n statelog.NodeCondition) map[statelog.Kind]statelog.AlarmEntry {
	t.Helper()
	n.Node, n.Listened = "node-b", cmp.Or(n.Listened, statelog.NodeGoneGrace)
	out := map[statelog.Kind]statelog.AlarmEntry{}
	for _, a := range statelog.Evaluate(statelog.Reading{Nodes: []statelog.NodeCondition{n}, NodesAt: nodesAt}) {
		if len(a.Entries) != 1 || a.Entries[0].Key != "node-b" {
			t.Fatalf("%s stands on %+v, want node-b alone", a.Kind, a.Entries)
		}
		out[a.Kind] = a.Entries[0]
	}
	return out
}

// A NODE THAT SHOULD RUN AND DOESN'T IS UNDER ONE ALARM, the one that asks for what helps: gone
// once nothing has come from it for the grace, whatever became of its starts, and failing while
// it goes on trying, once it has failed often enough in a row or has been starting for as long as
// that may take. How long that is the operator says: where nobody does, no start takes too long.
//
// Mutations, each red: move a line by a step, either way; raise both for one node, or neither for
// one that failed and then fell silent; judge a start that nobody gave a time.
func TestANodeThatShouldRunIsUnderOneAlarm(t *testing.T) {
	t.Parallel()
	const grace, tries, window, moment = statelog.NodeGoneGrace, statelog.NodeStartTries, 30 * time.Minute, time.Second
	for name, tc := range map[string]struct {
		node statelog.NodeCondition
		want statelog.Kind
	}{
		"silent for almost the grace":           {statelog.NodeCondition{Silent: grace - moment}, ""},
		"silent for the grace":                  {statelog.NodeCondition{Silent: grace}, statelog.KindNodeGone},
		"almost as many failed starts":          {statelog.NodeCondition{Tries: tries - 1}, ""},
		"as many failed starts":                 {statelog.NodeCondition{Tries: tries, Silent: grace - moment}, statelog.KindNodeFailing},
		"as many, and then silent":              {statelog.NodeCondition{Tries: tries, Silent: grace}, statelog.KindNodeGone},
		"starting for almost its window":        {statelog.NodeCondition{Trying: window - moment, StartWithin: window}, ""},
		"starting for its window":               {statelog.NodeCondition{Trying: window, StartWithin: window}, statelog.KindNodeFailing},
		"starting for as long, and then silent": {statelog.NodeCondition{Trying: window, StartWithin: window, Silent: grace}, statelog.KindNodeGone},
		"starting for hours, in no window":      {statelog.NodeCondition{Trying: 12 * time.Hour}, ""},
	} {
		got := nodeAlarms(t, tc.node)
		if _, raised := got[tc.want]; raised != (tc.want != "") || len(got) > 1 || tc.want == "" && len(got) != 0 {
			t.Errorf("%s: raised %+v, want %q alone", name, got, tc.want)
		}
	}
}

// A NODE'S ALARM SAYS WHAT IS KNOWN OF IT, no more: since when nothing has come from it, whether it
// was told to start again and how that went, and what is still kept for it; or how its engine fails
// to start. It stands since then and not since a node looked.
//
// Mutations, each red: say that a crashed node was told to restart, or how often one that
// never failed did; date an entry by the reading; leave out the logs that wait.
func TestANodesAlarmSaysWhatIsKnownOfIt(t *testing.T) {
	t.Parallel()
	heard, told, failed := nodesAt.Add(-11*time.Minute), nodesAt.Add(-21*time.Minute), nodesAt.Add(-20*time.Minute)
	for name, tc := range map[string]struct {
		node  statelog.NodeCondition
		kind  statelog.Kind
		says  string
		since time.Time
	}{
		"killed at work": {
			statelog.NodeCondition{Silent: 11 * time.Minute, Heard: heard, Logs: 14}, statelog.KindNodeGone,
			"nothing has come from node-b since 2026-12-25T11:49:00Z; 14 of the company's logs still keep every " +
				"change it hasn't applied", heard},
		"started again by what runs it, and gone": {
			statelog.NodeCondition{Silent: 11 * time.Minute, Heard: heard, Since: told, Tries: 1, FailedSince: failed, Logs: 1},
			statelog.KindNodeGone,
			"nothing has come from node-b since 2026-12-25T11:49:00Z; its last start failed; one of the company's " +
				"logs still keeps every change it hasn't applied", heard},
		"told to restart, and gone": {
			statelog.NodeCondition{Silent: 11 * time.Minute, Heard: heard, Since: told, Told: true, Tries: 3, FailedSince: failed},
			statelog.KindNodeGone,
			"node-b was told to start again at 2026-12-25T11:39:00Z and isn't back: nothing has come from it since " +
				"2026-12-25T11:49:00Z; its last 3 starts failed", heard},
		"failing": {
			statelog.NodeCondition{Since: told, Told: true, Tries: 7, FailedSince: failed, Logs: 14,
				Trying: 31 * time.Minute, StartWithin: 30 * time.Minute}, statelog.KindNodeFailing,
			"node-b's engine has failed to start 7 times in a row since 2026-12-25T11:40:00Z", failed},
		"taking too long": {
			statelog.NodeCondition{Since: told, Trying: 31 * time.Minute, StartWithin: 30 * time.Minute},
			statelog.KindNodeFailing, "node-b's engine has been starting for 31m, and the rejoin window is 30m", told},
	} {
		entry, raised := nodeAlarms(t, tc.node)[tc.kind]
		if !raised || entry.Detail != tc.says || !entry.Since.Equal(tc.since) {
			t.Errorf("%s: %s says %q since %v,\nwant %q since %v", name, tc.kind, entry.Detail, entry.Since, tc.says, tc.since)
		}
	}
}

// NOBODY IS CALLED GONE BY A NODE THAT COULDN'T HAVE HEARD THEM: after the whole company was down, or
// its store was, each server has the grace again to come back in. That reading raises neither alarm
// and ends neither, so a node that restarts while one stands doesn't take it back.
//
// Mutations, each red: call it gone all the same, or a moment too late; have such a reading end an
// alarm that stands; keep one of a node that has come back.
func TestNobodyIsGoneWhoCouldNotBeHeard(t *testing.T) {
	t.Parallel()
	const grace, moment = statelog.NodeGoneGrace, time.Second
	kinds := []statelog.Kind{statelog.KindNodeGone, statelog.KindNodeFailing}
	for name, tc := range map[string]struct {
		node  statelog.NodeCondition
		keeps bool
	}{
		"it was silent for as long as nobody was heard":   {statelog.NodeCondition{Silent: 48 * time.Hour, Listened: moment}, true},
		"it has been missed for almost the grace":         {statelog.NodeCondition{Silent: 48 * time.Hour, Listened: grace - moment}, true},
		"it could not start before":                       {statelog.NodeCondition{Silent: grace, Tries: 9, Listened: moment}, true},
		"it has been missed for the grace":                {statelog.NodeCondition{Silent: 48 * time.Hour, Listened: grace}, false},
		"it was heard a moment ago, by one just back":     {statelog.NodeCondition{Silent: moment, Listened: moment}, false},
		"it tries in vain, as one that is just back says": {statelog.NodeCondition{Tries: 9, Listened: moment}, false},
	} {
		if got := nodeAlarms(t, tc.node); tc.keeps && len(got) != 0 {
			t.Errorf("%s: raised %+v", name, got)
		}
		tc.node.Node = "node-b"
		unjudged := statelog.Unjudged(statelog.Reading{Nodes: []statelog.NodeCondition{tc.node}, NodesAt: nodesAt})
		for _, kind := range kinds {
			if keeps := slices.Contains(unjudged, statelog.AlarmRef{Kind: kind, Entry: "node-b"}); keeps != tc.keeps {
				t.Errorf("%s: what stands of %s is kept: %v, want %v", name, kind, keeps, tc.keeps)
			}
		}
	}
}

// NODES NOBODY COULD READ KEEP WHAT STOOD ON THEM, so a store that is away for a moment ends no
// alarm about a node that is; and where they were read and none is wrong, both kinds are judged.
//
// Mutation: judge a reading that gathered no nodes.
func TestNodesNobodyReadAreUnjudged(t *testing.T) {
	t.Parallel()
	kinds := statelog.KindsAbout(statelog.AboutNode)
	if !slices.Equal(kinds, []statelog.Kind{statelog.KindNodeGone, statelog.KindNodeFailing, statelog.KindNodeRemovalWaits}) {
		t.Fatalf("the kinds about a node are %v", kinds)
	}
	unread, read := statelog.Unjudged(statelog.Reading{}),
		statelog.Unjudged(statelog.Reading{NodesAt: nodesAt, NodeRemovalsAt: nodesAt})
	for _, kind := range kinds {
		about := func(ref statelog.AlarmRef) bool { return ref.Kind == kind }
		if !slices.ContainsFunc(unread, about) || slices.ContainsFunc(read, about) {
			t.Errorf("%s: a reading of no nodes leaves %v unjudged, and one that read them %v", kind, unread, read)
		}
	}
}

// A REMOVAL IS SOMEBODY'S WORK ONCE IT HAS WAITED FOR LONGER THAN WHAT ENDS BY ITSELF, and only while it waits: one whose node
// finishes its work for hours goes as it should. The alarm is about the node, says whether it leaves or comes back, and what for.
//
// Mutations: raise one that waits for nothing, or one a moment too soon; say that one taken back was removed; date it by the reading.
func TestARemovalThatGetsNoFurtherIsRaised(t *testing.T) {
	t.Parallel()
	const grace = statelog.NodeRemovalGrace
	since := nodesAt.Add(-40 * time.Minute)
	for name, tc := range map[string]struct {
		removal statelog.NodeRemovalCondition
		says    string
	}{
		"it goes, for hours":      {statelog.NodeRemovalCondition{For: 5 * time.Hour}, ""},
		"it waits for almost it":  {statelog.NodeRemovalCondition{Waits: "node-c is away", For: grace - time.Second}, ""},
		"it waits for as long":    {statelog.NodeRemovalCondition{Waits: "node-c is away", For: grace}, "node-b was removed, and that has come no further for 30m: node-c is away"},
		"it waits to come back":   {statelog.NodeRemovalCondition{Returns: true, Waits: "start it", For: 40 * time.Minute}, "node-b was taken back, and has come no further for 40m: start it"},
		"it comes back by itself": {statelog.NodeRemovalCondition{Returns: true, For: 5 * time.Hour}, ""},
	} {
		tc.removal.Node, tc.removal.Since = "node-b", since
		raised := statelog.Evaluate(statelog.Reading{NodeRemovals: []statelog.NodeRemovalCondition{tc.removal}, NodeRemovalsAt: nodesAt})
		if tc.says == "" {
			if len(raised) > 0 {
				t.Errorf("%s: raised %+v", name, raised)
			}
			continue
		}
		if len(raised) != 1 || raised[0].Kind != statelog.KindNodeRemovalWaits || len(raised[0].Entries) != 1 ||
			raised[0].Entries[0] != (statelog.AlarmEntry{Key: "node-b", Detail: tc.says, Since: since}) {
			t.Errorf("%s: raised %+v, want of node-b, since %v: %q", name, raised, since, tc.says)
		}
	}
}
