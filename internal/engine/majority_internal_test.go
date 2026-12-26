package engine

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// listedStreams answers each reading of the streams' copies in turn, and its last
// for every one after.
type listedStreams struct {
	readings [][]jsapi.Stream
	fail     error
	read     int
}

func (l *listedStreams) Streams(_ context.Context, visit func(jsapi.Stream) error) error {
	at := min(l.read, len(l.readings)-1)
	l.read++
	if l.fail != nil {
		return l.fail
	}
	if at < 0 {
		return nil
	}
	for _, s := range l.readings[at] {
		if err := visit(s); err != nil {
			return err
		}
	}
	return nil
}

// A NODE GOES ONLY WHILE THE FLEET'S BROKER GOES ON WITHOUT IT. What the broker keeps
// in three copies or more stops for everybody once a majority of them is down, so a
// node that holds one waits for the others: to be running, and to have caught up. What
// is kept in fewer stops whenever that node goes, and waiting would end nothing. Nor does
// it for a copy that is gone for good, but one that is being made anew is worth it.
//
// A MEMBER RUNS WHERE THE PROCESS THAT RUNS IT RUNS ITS NODE'S ENGINE: one that is starting may
// fail yet, and its broker goes with it, whatever the one before it left standing.
//
// Mutation: ask for half the others, or count a copy that is behind, or judge a copy
// this node doesn't hold; or wait for every copy that is missing, or for none; or count a
// voter, a copy or a leader whose node's engine doesn't run, or runs in another process.
func TestANodeGoesOnlyWhileTheBrokerGoesOnWithoutIt(t *testing.T) {
	t.Parallel()
	up := func(node string) jsapi.StreamPeer {
		return jsapi.StreamPeer{Node: node, ID: raftpeer.IDOf(node), Current: true}
	}
	behind := func(node string) jsapi.StreamPeer {
		return jsapi.StreamPeer{Node: node, ID: raftpeer.IDOf(node)}
	}
	down := func(node string) jsapi.StreamPeer {
		return jsapi.StreamPeer{Node: node, ID: raftpeer.IDOf(node), Offline: true}
	}
	kept := func(name, leader string, peers ...jsapi.StreamPeer) jsapi.Stream {
		return jsapi.Stream{Name: name, Replicas: len(peers) + 1, Leader: leader, Peers: peers}
	}
	of := func(copies int, moving bool, s jsapi.Stream) jsapi.Stream {
		s.Replicas, s.Moving = copies, moving
		return s
	}
	voters := func(offline string, nodes ...string) jetstream.MetaGroup {
		group := jetstream.MetaGroup{Leader: "node-a"}
		for _, node := range nodes {
			group.Peers = append(group.Peers, jetstream.MetaPeer{Name: node, Peer: raftpeer.IDOf(node),
				Self: node == "node-a", Offline: node == offline})
		}
		return group
	}
	three := voters("", "node-a", "node-b", "node-c")
	unheard := voters("", "node-a", "node-b")
	unheard.Peers = append(unheard.Peers, jetstream.MetaPeer{Peer: "Zz9Yy8Xx", Offline: true})
	noLeader := jsapi.Stream{Name: "A", Replicas: 3, Peers: []jsapi.StreamPeer{up("node-a"), up("node-b"), up("node-c")}}
	ofTwo := jsapi.Stream{Name: "A", Replicas: 2, Peers: []jsapi.StreamPeer{up("node-a"), down("node-b")}}
	five := voters("", "node-a", "node-b", "node-c", "node-d", "node-e")

	for name, tc := range map[string]struct {
		group    jetstream.MetaGroup
		groupErr error
		readings [][]jsapi.Stream
		// waits is what the node waits for, empty where it may go.
		waits string
		reads int
		// idle are the nodes that hold no presence, each as away has it, quiet the ones
		// whose broker gives no answer, and restarted the ones where another process runs
		// it than the one that holds the presence, and aside the ones whose broker answers with its
		// streams switched off.
		idle, quiet, restarted, aside []string
		away                          []coord.NodeAway
	}{
		"everything level": {group: three, reads: 1,
			readings: [][]jsapi.Stream{{kept("A", "node-a", up("node-b"), up("node-c")),
				kept("B", "node-b", up("node-a"), up("node-c"))}}},
		"another member down": {group: voters("node-c", "node-a", "node-b", "node-c"), reads: 1,
			readings: [][]jsapi.Stream{{kept("A", "node-a", up("node-b"), down("node-c"))}}, waits: `"node-c" isn't running`},
		"a voter nobody has heard from": {group: unheard, waits: `"Zz9Yy8Xx" isn't running`, reads: 1},
		"a copy still catching up": {group: three, reads: 3,
			readings: [][]jsapi.Stream{{kept("A", "node-a", up("node-b"), behind("node-c")),
				kept("B", "node-b", up("node-a"), behind("node-c"))}},
			waits: `"node-c" is still catching up on 2 streams`},
		"a copy behind for a moment": {group: three, reads: 2,
			readings: [][]jsapi.Stream{{kept("A", "node-a", up("node-b"), behind("node-c"))},
				{kept("A", "node-a", behind("node-b"), up("node-c"))}}},
		"two copies behind and one down": {group: voters("node-e", "node-a", "node-b", "node-c", "node-d", "node-e"), reads: 3,
			readings: [][]jsapi.Stream{{kept("A", "node-a", behind("node-b"), behind("node-c"), up("node-d"), down("node-e")),
				kept("B", "node-c", up("node-a"), behind("node-b"), up("node-d"), down("node-e")),
				kept("C", "node-a", up("node-b"), up("node-c"), up("node-d"), down("node-e"))}},
			waits: `"node-e" isn't running and "node-b" and "node-c" are still catching up on 2 streams`},
		"a stream with no leader": {group: three, readings: [][]jsapi.Stream{{noLeader}}, reads: 3,
			waits: `1 stream didn't say how the copies stand`},
		"a stream that says none": {group: three, reads: 3,
			readings: [][]jsapi.Stream{{{Name: "A", Unanswered: true}, {Name: "B", Unanswered: true}}},
			waits:    `2 streams didn't say how the copies stand`},
		"a stream that says later": {group: three, readings: [][]jsapi.Stream{{{Name: "A", Unanswered: true}}, {}}, reads: 2},
		"two copies, one down":     {group: voters("node-b", "node-a", "node-b"), readings: [][]jsapi.Stream{{ofTwo}}, reads: 1},
		"a copy being made anew": {group: three, reads: 3,
			readings: [][]jsapi.Stream{{of(3, true, kept("A", "node-a", up("node-b"))), of(3, true, kept("B", "node-b", up("node-a")))}},
			waits:    `a copy of 2 streams is still being made`},
		"a copy made anew by now": {group: three, reads: 2,
			readings: [][]jsapi.Stream{{of(3, true, kept("A", "node-a", up("node-b")))},
				{kept("A", "node-a", up("node-b"), up("node-c"))}}},
		"a copy on its way to a member that is named": {group: three, reads: 3,
			readings: [][]jsapi.Stream{{of(3, true, kept("A", "node-a", up("node-b"), behind("node-c")))}},
			waits:    `"node-c" is still catching up on 1 stream`},
		"a copy being made for others": {group: three, reads: 1,
			readings: [][]jsapi.Stream{{of(3, true, kept("A", "node-b", up("node-c")))}}},
		"a fifth copy being made": {group: five, reads: 1,
			readings: [][]jsapi.Stream{{of(5, true, kept("A", "node-a", up("node-b"), up("node-c"), up("node-d")))}}},
		"a copy gone for good": {group: three, reads: 1,
			readings: [][]jsapi.Stream{{of(3, false, kept("A", "node-a", up("node-b")))}}},
		"copies on other nodes": {group: voters("", "node-a", "node-b", "node-c", "node-d"), reads: 1,
			readings: [][]jsapi.Stream{{kept("A", "node-b", down("node-c"), behind("node-d"))}}},
		"one of five down": {group: voters("node-e", "node-a", "node-b", "node-c", "node-d", "node-e"), reads: 1,
			readings: [][]jsapi.Stream{{kept("A", "node-a", up("node-b"), up("node-c"), up("node-d"), down("node-e"))}}},
		"a node the group no longer counts": {group: voters("node-c", "node-b", "node-c", "node-d"), reads: 1},
		"no group at all":                   {groupErr: jetstream.ErrNoMetaGroup},

		"a voter whose engine doesn't run yet": {group: three, idle: []string{"node-c"}, waits: `"node-c" isn't running`, reads: 1},
		"a voter that is down, which the group has yet to notice": {group: three, idle: []string{"node-c"}, quiet: []string{"node-c"}, reads: 1,
			waits: `"node-c" isn't running`},
		"a voter that says it is starting": {group: three, idle: []string{"node-c"}, reads: 1,
			away: []coord.NodeAway{isAway("node-c", coord.AwayStarting)}, waits: `"node-c" isn't running`},
		"a voter that is drained": {group: three, idle: []string{"node-c"}, reads: 1,
			away: []coord.NodeAway{isAway("node-c", coord.AwayDrained)}},
		"a copy on a node whose engine doesn't run yet": {group: five, idle: []string{"node-c"}, reads: 1,
			readings: [][]jsapi.Stream{{kept("A", "node-a", up("node-b"), up("node-c"))}}, waits: `"node-c" isn't running`},
		"a stream led by one": {group: five, idle: []string{"node-c"}, reads: 1,
			readings: [][]jsapi.Stream{{kept("A", "node-c", up("node-a"), up("node-b"))}}, waits: `"node-c" isn't running`},
		"one of five copies on one": {group: five, idle: []string{"node-c"}, reads: 1,
			readings: [][]jsapi.Stream{{kept("A", "node-a", up("node-b"), up("node-c"), up("node-d"), up("node-e"))}}},

		"a voter that was killed and is starting": {group: three, restarted: []string{"node-c"}, waits: `"node-c" isn't running`, reads: 1},
		"a copy on one that was": {group: five, restarted: []string{"node-c"}, reads: 1,
			readings: [][]jsapi.Stream{{kept("A", "node-a", up("node-b"), up("node-c"))}}, waits: `"node-c" isn't running`},
		"a stream led by one that was": {group: five, restarted: []string{"node-c"}, reads: 1,
			readings: [][]jsapi.Stream{{kept("A", "node-c", up("node-a"), up("node-b"))}}, waits: `"node-c" isn't running`},
		"a voter that has stepped aside": {group: three, aside: []string{"node-c"}, reads: 1,
			readings: [][]jsapi.Stream{{kept("A", "node-a", up("node-b"), behind("node-c"))}},
			waits:    `the broker of "node-c" has its streams switched off until it restarts`},
		"a voter that has, lost to the others": {group: voters("node-c", "node-a", "node-b", "node-c"), aside: []string{"node-c"}, reads: 1,
			readings: [][]jsapi.Stream{{kept("A", "node-a", up("node-b"), down("node-c"))}},
			waits:    `the broker of "node-c" has its streams switched off until it restarts`},
		"a voter that had, and was started again by now": {group: three, aside: []string{"node-c"}, restarted: []string{"node-c"},
			waits: `"node-c" isn't running`, reads: 1},
		"one of five that has": {group: five, aside: []string{"node-e"}, reads: 1,
			readings: [][]jsapi.Stream{{kept("A", "node-a", up("node-b"), up("node-c"), up("node-d"), behind("node-e"))}}},
		"one that joins": {group: three, idle: []string{"node-c"}, reads: 1, away: []coord.NodeAway{isAway("node-c", coord.AwayJoining)}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				streams, others := &listedStreams{readings: tc.readings}, &comparedQueue{heard: heardFrom(tc.group, tc.quiet...)}
				for _, node := range tc.restarted {
					others.heard[raftpeer.IDOf(node)] = node + ":2"
				}
				for _, node := range tc.aside {
					others.aside = append(others.aside, raftpeer.IDOf(node))
				}
				e := &Engine{id: "node-a", backends: &Backends{Queue: others,
					broker: &fakeMember{group: tc.group, groupOK: tc.groupErr}, streams: streams,
					Coord: presentBut(t, tc.group, tc.idle...), Fleet: recordsAway(t.Context(), t, tc.away...)}}
				err := e.brokerSpares(t.Context(), false)
				needs, refused := errors.AsType[*BrokerNeedsNode](err)
				switch {
				case tc.waits == "" && err != nil:
					t.Errorf("may not go: %v", err)
				case tc.waits != "" && !refused:
					t.Errorf("may go (%v), want it held: %s", err, tc.waits)
				case refused && needs.Why() != tc.waits:
					t.Errorf("waits because %s, want because %s", needs.Why(), tc.waits)
				}
				if streams.read != tc.reads {
					t.Errorf("the copies were read %d times, want %d", streams.read, tc.reads)
				}
			})
		})
	}
}

// WHAT IS KEPT IN ONE COPY OR TWO STOPS WITH A NODE THAT HOLDS ONE, whoever else runs: for the
// seconds that a restart takes, which is let go, and for as long as a stopped node is left down,
// which isn't. A copy that the node no longer writes stops nothing by going.
//
// Mutation: let a node that stays down go with such a copy, or keep one that restarts for it; count
// a stream this node holds no copy of, or one it no longer writes; say the streams of a broker that
// has too few members too.
func TestANodeThatStaysDownLeavesNothingInTooFewCopies(t *testing.T) {
	t.Parallel()
	up := func(node string) jsapi.StreamPeer {
		return jsapi.StreamPeer{Node: node, ID: raftpeer.IDOf(node), Current: true}
	}
	down := jsapi.StreamPeer{Node: "node-c", ID: raftpeer.IDOf("node-c"), Offline: true}
	kept := func(name, leader string, others ...jsapi.StreamPeer) jsapi.Stream {
		return jsapi.Stream{Name: name, Replicas: len(others) + 1, Leader: leader, Peers: others}
	}
	alone, third := kept("A", "node-a"), kept("B", "node-a", up("node-b"), up("node-c"))
	for name, tc := range map[string]struct {
		members []string
		streams []jsapi.Stream
		stopped []stoppedwrites.Stop
		down    bool
		// waits is what one that is stopped waits for, and restart what one that restarts does.
		waits, restart string
	}{
		"three copies of all": {streams: []jsapi.Stream{third}},
		"one copy": {streams: []jsapi.Stream{alone, third},
			waits: `1 stream has too few copies to go on without node-a`},
		"one copy, on another node": {streams: []jsapi.Stream{kept("A", "node-b")}},
		"two copies": {streams: []jsapi.Stream{alone, kept("C", "node-a", up("node-b")), kept("D", "node-b", up("node-a"))},
			waits: `3 streams have too few copies to go on without node-a`},
		"two copies, the other down": {streams: []jsapi.Stream{kept("C", "node-a", down)},
			waits: `1 stream has too few copies to go on without node-a`},
		"two copies on other nodes": {streams: []jsapi.Stream{kept("C", "node-b", up("node-c"))}},
		"two members": {members: []string{"node-a", "node-b"}, streams: []jsapi.Stream{alone},
			waits: `the broker has too few members to go on without node-a`},
		"no other member": {members: []string{"node-a"}, waits: `the broker has too few members to go on without node-a`},
		"a copy no longer written here": {streams: []jsapi.Stream{alone},
			stopped: []stoppedwrites.Stop{{Scope: stoppedwrites.Stream, Stream: "A"}}},
		"beside a member that is down": {streams: []jsapi.Stream{alone}, down: true, restart: `"node-c" isn't running`,
			waits: `"node-c" isn't running and 1 stream has too few copies to go on without node-a`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			members := tc.members
			if members == nil {
				members = []string{"node-a", "node-b", "node-c"}
			}
			group := groupOf(members...)
			for i, p := range group.Peers {
				group.Peers[i].Self, group.Peers[i].Offline = p.Name == "node-a", tc.down && p.Name == "node-c"
			}
			for stays, waits := range map[bool]string{true: tc.waits, false: tc.restart} {
				e := &Engine{id: "node-a", backends: &Backends{broker: &fakeMember{group: group},
					Queue:   &comparedQueue{heard: heardFrom(group), stopped: tc.stopped},
					streams: &listedStreams{readings: [][]jsapi.Stream{tc.streams}},
					Coord:   presentBut(t, group), Fleet: recordsAway(t.Context(), t)}}
				err := e.brokerSpares(t.Context(), stays)
				needs, refused := errors.AsType[*BrokerNeedsNode](err)
				switch {
				case waits == "" && err != nil:
					t.Errorf("staying down %t: may not go: %v", stays, err)
				case waits != "" && (!refused || needs.Why() != waits):
					t.Errorf("staying down %t: %v, want it held: %s", stays, err, waits)
				case refused && needs.TooFew() != stays:
					t.Errorf("staying down %t: said to be for the number of copies: %t", stays, needs.TooFew())
				}
			}
		})
	}
}

// presentBut is the leases of a fleet in which every voter of group that has a name holds its
// presence, those whose broker isn't heard among them, but for idle.
func presentBut(t *testing.T, group jetstream.MetaGroup, idle ...string) coord.Backend {
	t.Helper()
	leases := coordmem.New()
	for _, p := range group.Peers {
		if p.Name != "" && !slices.Contains(idle, p.Name) {
			holdsPresence(t, leases, p.Name, p.Name+":1")
		}
	}
	return leases
}

// heardFrom is the process that runs each voter of group, those named in silent left out.
func heardFrom(group jetstream.MetaGroup, silent ...string) map[string]string {
	out := map[string]string{}
	for _, p := range group.Peers {
		if !p.Self && !slices.Contains(silent, p.Name) {
			out[p.Peer] = p.Name + ":1"
		}
	}
	return out
}

// comparedQueue is an embedded broker's queue that says what the others' copies lack and
// whom it heard, and what its own server no longer writes.
type comparedQueue struct {
	queue.EventQueue
	lacking map[string][]string
	heard   map[string]string
	aside   []string
	fail    error
	stopped []stoppedwrites.Stop
	// during runs while the copies are compared.
	during func()
	asked  int
}

func (q *comparedQueue) OthersLack(context.Context) (shortcopy.Others, error) {
	q.asked++
	if q.during != nil {
		q.during()
	}
	return shortcopy.Others{Lacking: q.lacking, Heard: q.heard, Aside: q.aside}, q.fail
}

func (q *comparedQueue) StoppedWrites() []stoppedwrites.Stop { return q.stopped }

// The queue is asked through two interfaces it might stop satisfying, unnoticed.
var (
	_ copyComparer = (*jetstream.Queue)(nil)
	_ brokerWrites = (*jetstream.Queue)(nil)
)

// A NODE STAYS WHILE ANOTHER'S COPY LACKS WHAT ITS OWN HOLDS: with it gone, that one may
// lead, and what only this node's copy held is lost once it is back. A member that runs and
// gives no answer isn't taken for whole, and one that is down is nobody's to wait for here.
// Nor is one that shares no stream with this node, unless the majority turns on it: whether it
// is run by its node's engine is only its to say. What this node no longer writes keeps it from
// nothing: only its own start mends that.
//
// Mutation: take a silent member for whole, or wait for one that is down; ask an answer of every
// voter, or of none; count a stream this node no longer writes, or a majority it is no part of;
// or let what stopped with a consumer excuse its stream.
func TestANodeStaysWhileAnothersCopyLacksMessages(t *testing.T) {
	t.Parallel()
	unread := errors.New("no answer")
	stop := func(scope stoppedwrites.Scope, stream string) []stoppedwrites.Stop {
		return []stoppedwrites.Stop{{Scope: scope, Stream: stream}}
	}
	// Stopped by the next member that goes, and by this one.
	atRisk := jsapi.Stream{Name: "C", Replicas: 3, Leader: "node-b", Peers: []jsapi.StreamPeer{
		{Node: "node-a", ID: raftpeer.IDOf("node-a"), Current: true},
		{Node: "node-e", ID: raftpeer.IDOf("node-e"), Offline: true}}}
	level := jsapi.Stream{Name: "L", Replicas: 3, Leader: "node-a", Peers: []jsapi.StreamPeer{
		{Node: "node-b", ID: raftpeer.IDOf("node-b"), Current: true},
		{Node: "node-c", ID: raftpeer.IDOf("node-c"), Current: true}}}
	for name, tc := range map[string]struct {
		queue   comparedQueue
		streams []jsapi.Stream
		down    []string
		silent  []string
		// waits is what the node waits for, and fails what keeps that from being known;
		// with neither it may go.
		waits, fails string
	}{
		"nobody's lacks any": {},
		"one, of one stream": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}}},
			waits: `the copy of 1 stream on "node-c" lacks messages`},
		"one, of three": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}, "B": {"node-c"}, "D": {"node-c"}}},
			waits: `the copies of 3 streams on "node-c" lack messages`},
		"two, of one stream": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-b", "node-c"}}},
			waits: `the copies of 1 stream on "node-b" and "node-c" lack messages`},
		"one beside a member that is down": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}}},
			streams: []jsapi.Stream{atRisk}, down: []string{"node-e"}, silent: []string{"node-e"},
			waits: `"node-e" isn't running and the copy of 1 stream on "node-c" lacks messages`},
		"one that is down says nothing": {streams: []jsapi.Stream{level}, down: []string{"node-e"}, silent: []string{"node-e"}},
		"one that runs says nothing": {streams: []jsapi.Stream{level}, silent: []string{"node-c"},
			fails: `the broker on "node-c" gave no answer`},
		"one that leads says nothing": {streams: []jsapi.Stream{{Name: "M", Replicas: 3, Leader: "node-c", Peers: []jsapi.StreamPeer{
			{Node: "node-a", ID: raftpeer.IDOf("node-a"), Current: true}, level.Peers[0]}}}, silent: []string{"node-c"},
			fails: `the broker on "node-c" gave no answer`},
		"one says nothing and another lacks some": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-b"}}},
			streams: []jsapi.Stream{level}, silent: []string{"node-c"}, waits: `the copy of 1 stream on "node-b" lacks messages`},
		"one that shares no stream says nothing": {streams: []jsapi.Stream{level}, silent: []string{"node-d"}},
		"two of four that share none say nothing": {silent: []string{"node-d", "node-e"},
			fails: `the broker on "node-d" and "node-e" gave no answer`},
		"no comparison": {queue: comparedQueue{fail: unread}, fails: unread.Error()},

		"of a stream no longer written here": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}},
			stopped: stop(stoppedwrites.Stream, "A")}},
		"of that one and another": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}, "B": {"node-b"}},
			stopped: stop(stoppedwrites.Stream, "A")}, waits: `the copy of 1 stream on "node-b" lacks messages`},
		"of a stream only a consumer of which is no longer written": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}},
			stopped: stop(stoppedwrites.Consumer, "A")}, waits: `the copy of 1 stream on "node-c" lacks messages`},
		"a majority short of a copy no longer written here": {queue: comparedQueue{stopped: stop(stoppedwrites.Stream, "C")},
			streams: []jsapi.Stream{atRisk}, down: []string{"node-e"}},
		"the metadata group short of the copy no longer written here": {
			queue: comparedQueue{stopped: stop(stoppedwrites.Metadata, "")}, down: []string{"node-c", "node-d", "node-e"}},
		"no copy written here": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}}, fail: unread,
			stopped: stop(stoppedwrites.Broker, "")}, streams: []jsapi.Stream{atRisk}, down: []string{"node-c", "node-d", "node-e"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			group := groupOf("node-a", "node-b", "node-c", "node-d", "node-e")
			for i, p := range group.Peers {
				group.Peers[i].Self, group.Peers[i].Offline = p.Name == "node-a", slices.Contains(tc.down, p.Name)
			}
			tc.queue.heard = heardFrom(group, tc.silent...)
			streams := &listedStreams{readings: [][]jsapi.Stream{tc.streams}}
			e := &Engine{id: "node-a", backends: &Backends{Queue: &tc.queue, broker: &fakeMember{group: group},
				streams: streams, Coord: presentBut(t, group), Fleet: recordsAway(t.Context(), t)}}
			err := e.brokerSpares(t.Context(), false)
			needs, refused := errors.AsType[*BrokerNeedsNode](err)
			switch {
			case refused && needs.Why() != tc.waits:
				t.Errorf("waits because %s, want %q", needs.Why(), tc.waits)
			case !refused && tc.waits != "":
				t.Errorf("may go (%v), want it held: %s", err, tc.waits)
			case !refused && tc.fails == "" && err != nil, tc.fails != "" && (err == nil || !strings.Contains(err.Error(), tc.fails)):
				t.Errorf("judged with %v, want %q", err, tc.fails)
			}
			if stopped := name == "no copy written here"; stopped != (tc.queue.asked+streams.read == 0) {
				t.Errorf("the others were asked %d times and the streams read %d", tc.queue.asked, streams.read)
			}
		})
	}
}

// A BROKER NAMES THE PROCESS THAT ITS ENGINE IS, or the others would take every member for one
// that something else than its node's engine runs.
//
// Mutation: open the engine's broker without its process.
func TestABrokerNamesTheProcessItsEngineIs(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	e, err := New(t.Context(), Options{Bootstrap: &b})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.WithoutCancel(t.Context())) })
	broker, embedded := e.backends.broker.(*jetstream.Server)
	if !embedded {
		t.Fatalf("the engine's broker is a %T", e.backends.broker)
	}
	if process, err := broker.Process(); err != nil || process != e.incarnation {
		t.Errorf("the broker of %q says that %q runs it (%v)", e.incarnation, process, err)
	}
}

// WHO GOES DOWN WHILE THE COPIES ARE COMPARED IS DOWN, and no majority is counted with it:
// the comparison takes seconds where a member doesn't answer.
//
// Mutation: read who is running before the copies are compared.
func TestAMemberThatGoesDownMeanwhileCountsAsDown(t *testing.T) {
	t.Parallel()
	member := &fakeMember{group: groupOf("node-a", "node-b", "node-c")}
	member.group.Peers[0].Self = true
	e := &Engine{id: "node-a", backends: &Backends{broker: member, streams: &listedStreams{},
		Coord: presentBut(t, member.group), Fleet: recordsAway(t.Context(), t),
		Queue: &comparedQueue{heard: heardFrom(member.group, "node-c"), during: func() { member.group.Peers[2].Offline = true }}}}
	needs, refused := errors.AsType[*BrokerNeedsNode](e.brokerSpares(t.Context(), false))
	if !refused || needs.Why() != `"node-c" isn't running` {
		t.Errorf("judged as %v, want it held for node-c", needs)
	}
}

// A BROKER THAT CAN'T BE ASKED IS NOT ONE THAT SAID YES, and a node that isn't told
// for how long to wait for the answer stops asking when its asker does.
//
// Mutation: answer nil for an error, or wait on past the context.
func TestABrokerThatCannotBeAskedSaysNothing(t *testing.T) {
	t.Parallel()
	engineWith := func(member *fakeMember, streams *listedStreams) *Engine {
		return &Engine{id: "node-a", backends: &Backends{broker: member, streams: streams,
			Coord: presentBut(t, member.group), Fleet: recordsAway(t.Context(), t)}}
	}
	unread := engineWith(&fakeMember{group: groupOf("node-a", "node-b", "node-c")}, &listedStreams{})
	unread.backends.Coord = unlistedLeases{unread.backends.Coord}
	member := &fakeMember{group: jetstream.MetaGroup{Peers: []jetstream.MetaPeer{{Name: "node-a", Self: true}}}}
	silent := errors.New("no answer")
	for name, tc := range map[string]struct {
		e    *Engine
		want error
	}{
		"the group":  {engineWith(&fakeMember{groupOK: jetstream.ErrMetaGroupDown}, &listedStreams{}), jetstream.ErrMetaGroupDown},
		"the copies": {engineWith(member, &listedStreams{fail: silent}), silent},
		"who runs":   {unread, errStoreDown},
	} {
		if err := tc.e.brokerSpares(t.Context(), false); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), sparePause/2)
		defer cancel()
		began := time.Now()
		err := engineWith(member, &listedStreams{readings: [][]jsapi.Stream{{{Name: "A", Unanswered: true}}}}).brokerSpares(ctx, false)
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(began) != sparePause/2 {
			t.Errorf("after %v: %v, want the asker's own end", time.Since(began), err)
		}
	})
}
