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
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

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
	up := func(node string) shortcopy.StreamPeer {
		return shortcopy.StreamPeer{Node: node, ID: raftpeer.IDOf(node), Current: true}
	}
	behind := func(node string) shortcopy.StreamPeer {
		return shortcopy.StreamPeer{Node: node, ID: raftpeer.IDOf(node)}
	}
	down := func(node string) shortcopy.StreamPeer {
		return shortcopy.StreamPeer{Node: node, ID: raftpeer.IDOf(node), Offline: true}
	}
	kept := func(name, leader string, peers ...shortcopy.StreamPeer) shortcopy.Stream {
		return shortcopy.Stream{Name: name, Replicas: len(peers) + 1, Leader: leader, Peers: peers}
	}
	of := func(copies int, moving bool, s shortcopy.Stream) shortcopy.Stream {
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
	twoDown := voters("node-b", "node-a", "node-b", "node-c")
	twoDown.Peers[2].Offline = true
	elsewhere := voters("node-c", "node-b", "node-c", "node-d")
	elsewhere.Peers[2].Offline = true
	noLeader := shortcopy.Stream{Name: "A", Replicas: 3, Peers: []shortcopy.StreamPeer{up("node-a"), up("node-b"), up("node-c")}}
	ofTwo := shortcopy.Stream{Name: "A", Replicas: 2, Peers: []shortcopy.StreamPeer{up("node-a"), down("node-b")}}
	five := voters("", "node-a", "node-b", "node-c", "node-d", "node-e")

	for name, tc := range map[string]struct {
		group    jetstream.MetaGroup
		groupErr error
		readings [][]shortcopy.Stream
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
			readings: [][]shortcopy.Stream{{kept("A", "node-a", up("node-b"), up("node-c")),
				kept("B", "node-b", up("node-a"), up("node-c"))}}},
		"another member down": {group: voters("node-c", "node-a", "node-b", "node-c"), reads: 1,
			readings: [][]shortcopy.Stream{{kept("A", "node-a", up("node-b"), down("node-c"))}}, waits: `"node-c" isn't running`},
		"a voter nobody has heard from": {group: unheard, waits: `"Zz9Yy8Xx" isn't running`, reads: 1},
		"a copy still catching up": {group: three, reads: 3,
			readings: [][]shortcopy.Stream{{kept("A", "node-a", up("node-b"), behind("node-c")),
				kept("B", "node-b", up("node-a"), behind("node-c"))}},
			waits: `"node-c" is still catching up on 2 streams`},
		"a copy behind for a moment": {group: three, reads: 2,
			readings: [][]shortcopy.Stream{{kept("A", "node-a", up("node-b"), behind("node-c"))},
				{kept("A", "node-a", behind("node-b"), up("node-c"))}}},
		"two copies behind and one down": {group: voters("node-e", "node-a", "node-b", "node-c", "node-d", "node-e"), reads: 3,
			readings: [][]shortcopy.Stream{{kept("A", "node-a", behind("node-b"), behind("node-c"), up("node-d"), down("node-e")),
				kept("B", "node-c", up("node-a"), behind("node-b"), up("node-d"), down("node-e")),
				kept("C", "node-a", up("node-b"), up("node-c"), up("node-d"), down("node-e"))}},
			waits: `"node-e" isn't running and "node-b" and "node-c" are still catching up on 2 streams`},
		"a stream with no leader": {group: three, readings: [][]shortcopy.Stream{{noLeader}}, reads: 3,
			waits: `1 stream didn't say how the copies stand`},
		"a stream that says none": {group: three, reads: 3,
			readings: [][]shortcopy.Stream{{{Name: "A", Replicas: 3}, {Name: "B", Replicas: 3}}},
			waits:    `2 streams didn't say how the copies stand`},
		"a stream that says later":                         {group: three, readings: [][]shortcopy.Stream{{{Name: "A", Replicas: 3}}, {}}, reads: 2},
		"two copies, one down":                             {group: voters("node-b", "node-a", "node-b"), readings: [][]shortcopy.Stream{{ofTwo}}, reads: 1},
		"two of three down":                                {group: twoDown, waits: `"node-b" and "node-c" aren't running`, reads: 1},
		"two of three down, and this node is none of them": {group: elsewhere, reads: 1},
		"a copy being made anew": {group: three, reads: 3,
			readings: [][]shortcopy.Stream{{of(3, true, kept("A", "node-a", up("node-b"))), of(3, true, kept("B", "node-b", up("node-a")))}},
			waits:    `a copy of 2 streams is still being made`},
		"a copy made anew by now": {group: three, reads: 2,
			readings: [][]shortcopy.Stream{{of(3, true, kept("A", "node-a", up("node-b")))},
				{kept("A", "node-a", up("node-b"), up("node-c"))}}},
		"a copy on its way to a member that is named": {group: three, reads: 3,
			readings: [][]shortcopy.Stream{{of(3, true, kept("A", "node-a", up("node-b"), behind("node-c")))}},
			waits:    `"node-c" is still catching up on 1 stream`},
		"a copy being made for others": {group: three, reads: 1,
			readings: [][]shortcopy.Stream{{of(3, true, kept("A", "node-b", up("node-c")))}}},
		"a fifth copy being made": {group: five, reads: 1,
			readings: [][]shortcopy.Stream{{of(5, true, kept("A", "node-a", up("node-b"), up("node-c"), up("node-d")))}}},
		"a copy gone for good": {group: three, reads: 1,
			readings: [][]shortcopy.Stream{{of(3, false, kept("A", "node-a", up("node-b")))}}},
		"copies on other nodes": {group: voters("", "node-a", "node-b", "node-c", "node-d"), reads: 1,
			readings: [][]shortcopy.Stream{{kept("A", "node-b", down("node-c"), behind("node-d"))}}},
		"one of five down": {group: voters("node-e", "node-a", "node-b", "node-c", "node-d", "node-e"), reads: 1,
			readings: [][]shortcopy.Stream{{kept("A", "node-a", up("node-b"), up("node-c"), up("node-d"), down("node-e"))}}},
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
			readings: [][]shortcopy.Stream{{kept("A", "node-a", up("node-b"), up("node-c"))}}, waits: `"node-c" isn't running`},
		"a stream led by one": {group: five, idle: []string{"node-c"}, reads: 1,
			readings: [][]shortcopy.Stream{{kept("A", "node-c", up("node-a"), up("node-b"))}}, waits: `"node-c" isn't running`},
		"one of five copies on one": {group: five, idle: []string{"node-c"}, reads: 1,
			readings: [][]shortcopy.Stream{{kept("A", "node-a", up("node-b"), up("node-c"), up("node-d"), up("node-e"))}}},

		"a voter that was killed and is starting": {group: three, restarted: []string{"node-c"}, waits: `"node-c" isn't running`, reads: 1},
		"a copy on one that was": {group: five, restarted: []string{"node-c"}, reads: 1,
			readings: [][]shortcopy.Stream{{kept("A", "node-a", up("node-b"), up("node-c"))}}, waits: `"node-c" isn't running`},
		"a stream led by one that was": {group: five, restarted: []string{"node-c"}, reads: 1,
			readings: [][]shortcopy.Stream{{kept("A", "node-c", up("node-a"), up("node-b"))}}, waits: `"node-c" isn't running`},
		"a voter that has stepped aside": {group: three, aside: []string{"node-c"}, reads: 1,
			readings: [][]shortcopy.Stream{{kept("A", "node-a", up("node-b"), behind("node-c"))}},
			waits:    `the broker of "node-c" has its streams switched off until it restarts`},
		"a voter that has, lost to the others": {group: voters("node-c", "node-a", "node-b", "node-c"), aside: []string{"node-c"}, reads: 1,
			readings: [][]shortcopy.Stream{{kept("A", "node-a", up("node-b"), down("node-c"))}},
			waits:    `the broker of "node-c" has its streams switched off until it restarts`},
		"a voter that had, and was started again by now": {group: three, aside: []string{"node-c"}, restarted: []string{"node-c"},
			waits: `"node-c" isn't running`, reads: 1},
		"one of five that has": {group: five, aside: []string{"node-e"}, reads: 1,
			readings: [][]shortcopy.Stream{{kept("A", "node-a", up("node-b"), up("node-c"), up("node-d"), behind("node-e"))}}},
		"one that joins": {group: three, idle: []string{"node-c"}, reads: 1, away: []coord.NodeAway{isAway("node-c", coord.AwayJoining)}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				others := &comparedQueue{readings: tc.readings, heard: heardFrom(tc.group, tc.quiet...)}
				for _, node := range tc.restarted {
					others.heard[raftpeer.IDOf(node)] = node + ":2"
				}
				for _, node := range tc.aside {
					others.aside = append(others.aside, raftpeer.IDOf(node))
				}
				e := &Engine{id: "node-a", backends: &Backends{Queue: others,
					broker: &fakeMember{group: tc.group, groupOK: tc.groupErr},
					Coord:  presentBut(t, tc.group, tc.idle...), Fleet: recordsAway(t.Context(), t, tc.away...)}}
				_, err := e.brokerSpares(t.Context(), false)
				needs, refused := errors.AsType[*BrokerNeedsNode](err)
				switch {
				case tc.waits == "" && err != nil:
					t.Errorf("may not go: %v", err)
				case tc.waits != "" && !refused:
					t.Errorf("may go (%v), want it held: %s", err, tc.waits)
				case refused && needs.Why() != tc.waits:
					t.Errorf("waits because %s, want because %s", needs.Why(), tc.waits)
				}
				if others.read != tc.reads {
					t.Errorf("the copies were read %d times, want %d", others.read, tc.reads)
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
	up := func(node string) shortcopy.StreamPeer {
		return shortcopy.StreamPeer{Node: node, ID: raftpeer.IDOf(node), Current: true}
	}
	down := shortcopy.StreamPeer{Node: "node-c", ID: raftpeer.IDOf("node-c"), Offline: true}
	kept := func(name, leader string, others ...shortcopy.StreamPeer) shortcopy.Stream {
		return shortcopy.Stream{Name: name, Replicas: len(others) + 1, Leader: leader, Peers: others}
	}
	alone, third := kept("A", "node-a"), kept("B", "node-a", up("node-b"), up("node-c"))
	for name, tc := range map[string]struct {
		members []string
		streams []shortcopy.Stream
		stopped []stoppedwrites.Stop
		down    bool
		// waits is what one that is stopped waits for, and restart what one that restarts does.
		waits, restart string
	}{
		"three copies of all": {streams: []shortcopy.Stream{third}},
		"one copy": {streams: []shortcopy.Stream{alone, third},
			waits: `1 stream has too few copies to go on without node-a`},
		"one copy, on another node": {streams: []shortcopy.Stream{kept("A", "node-b")}},
		"two copies": {streams: []shortcopy.Stream{alone, kept("C", "node-a", up("node-b")), kept("D", "node-b", up("node-a"))},
			waits: `3 streams have too few copies to go on without node-a`},
		"two copies, the other down": {streams: []shortcopy.Stream{kept("C", "node-a", down)},
			waits: `1 stream has too few copies to go on without node-a`},
		"two copies on other nodes": {streams: []shortcopy.Stream{kept("C", "node-b", up("node-c"))}},
		"two members": {members: []string{"node-a", "node-b"}, streams: []shortcopy.Stream{alone},
			waits: `the broker has too few members to go on without node-a`},
		"no other member": {members: []string{"node-a"}, waits: `the broker has too few members to go on without node-a`},
		"a copy no longer written here": {streams: []shortcopy.Stream{alone},
			stopped: []stoppedwrites.Stop{{Scope: stoppedwrites.Stream, Stream: "A"}}},
		"beside a member that is down": {streams: []shortcopy.Stream{alone}, down: true, restart: `"node-c" isn't running`,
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
					Queue: &comparedQueue{readings: [][]shortcopy.Stream{tc.streams}, heard: heardFrom(group), stopped: tc.stopped},
					Coord: presentBut(t, group), Fleet: recordsAway(t.Context(), t)}}
				_, err := e.brokerSpares(t.Context(), stays)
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

// ONE THAT STAYS DOWN MENDS NOTHING BY GOING, so whatever a restart goes past, for ending it or for
// nobody starting before it is back, a stop waits for. One that was stopped is down, whatever its
// broker or the group say of it, and holds neither where the others are a majority.
//
// Mutation: judge a stop by what a restart mends, here or on the node that holds more; or count a node
// that is stopped among those that run.
func TestAStopMendsNothing(t *testing.T) {
	t.Parallel()
	peer := func(node string, current, pending bool) shortcopy.StreamPeer {
		return shortcopy.StreamPeer{Node: node, ID: raftpeer.IDOf(node), Current: current, Pending: pending}
	}
	led := func(leader string, peers ...shortcopy.StreamPeer) []shortcopy.Stream {
		return []shortcopy.Stream{{Name: "T", Replicas: 3, Leader: leader, Peers: peers}}
	}
	level := led("node-a", peer("node-b", true, false), peer("node-c", true, false))
	noList := []stoppedwrites.Stop{{Scope: stoppedwrites.Metadata}}
	stopped := isStopped("node-c")
	for name, tc := range map[string]struct {
		queue   comparedQueue
		streams []shortcopy.Stream
		members []string // three where it is empty
		away    []coord.NodeAway
		// waits is what one that is stopped waits for, and restart what one that restarts does.
		waits, restart string
	}{
		"its list stopped": {queue: comparedQueue{stopped: noList}, streams: level},
		"its list stopped, beside one that starts": {queue: comparedQueue{stopped: noList}, streams: level,
			away: []coord.NodeAway{isAway("node-c", coord.AwayStarting)}, waits: `"node-c" isn't running`},
		"its list stopped, and a copy that it is to take in": {queue: comparedQueue{stopped: noList},
			streams: led("node-a", peer("node-b", true, false), peer("node-c", false, true)), waits: `"node-c" is still catching up on 1 stream`},
		"its list stopped, and a stream that takes no writes": {queue: comparedQueue{stopped: noList}, streams: led(""),
			waits: `1 stream didn't say how the copies stand`},
		"its list stopped, and another's": {queue: comparedQueue{stopped: noList, unlisted: []string{"node-b"}}, streams: level,
			waits: `"node-b" no longer writes its list of streams and has to be restarted first`},
		"a copy here stopped, and one there": {queue: comparedQueue{still: map[string][]string{"T": {"node-b"}},
			stopped: []stoppedwrites.Stop{{Scope: stoppedwrites.Stream, Stream: "OTHER"}}}, streams: level,
			waits: `"node-b" no longer writes its copy of 1 stream and has to be restarted first`},
		"only its start fills its copy": {queue: comparedQueue{unlisted: []string{"node-b"}, fuller: []string{"node-b"}}, streams: level,
			waits: `"node-b" no longer writes its list of streams and has to be restarted first`},
		"only its start fills its copy, and another lacks what a third holds": {queue: comparedQueue{fuller: []string{"node-b"},
			lacking: map[string][]string{"A": {"node-c"}}, elsewhere: []string{"A"}}, streams: level, waits: `the copy of 1 stream on "node-c" lacks messages`},
		"beside a stopped node, of three": {queue: comparedQueue{}, streams: level, away: []coord.NodeAway{stopped},
			waits: `"node-c" is stopped and has to be started first`, restart: `"node-c" is stopped and has to be started first`},
		"its list stopped, beside a stopped node": {queue: comparedQueue{stopped: noList}, streams: level, away: []coord.NodeAway{stopped},
			waits: `"node-c" is stopped and has to be started first`},
		"beside a stopped node, of five": {members: []string{"node-a", "node-b", "node-c", "node-d", "node-e"},
			away: []coord.NodeAway{stopped}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			members := tc.members
			if members == nil {
				members = []string{"node-a", "node-b", "node-c"}
			}
			group := groupOf(members...)
			group.Peers[0].Self = true
			for reason, waits := range map[coord.AwayReason]string{coord.AwayStop: tc.waits, coord.AwayRestart: tc.restart} {
				synctest.Test(t, func(t *testing.T) {
					q := tc.queue
					q.readings, q.heard = [][]shortcopy.Stream{tc.streams}, heardFrom(group)
					e := &Engine{id: "node-a", backends: &Backends{broker: &fakeMember{group: group}, Queue: &q,
						Coord: presentBut(t, group, "node-c"), Fleet: recordsAway(t.Context(), t, tc.away...)}}
					if tc.away == nil {
						holdsPresence(t, e.backends.Coord, "node-c", "node-c:1")
					}
					goes, err := e.brokerSpares(t.Context(), reason == coord.AwayStop)
					needs, refused := errors.AsType[*BrokerNeedsNode](err)
					if goes.mends && reason == coord.AwayStop {
						t.Error("a stop is said to go in spite of members that are missed")
					}
					switch {
					case waits == "" && err != nil:
						t.Errorf("a %s may not go: %v", reason, err)
					case waits != "" && (!refused || needs.Why() != waits):
						t.Errorf("a %s: %v, want it held: %s", reason, err, waits)
					}
				})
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

// comparedQueue is an embedded broker's queue that says how the streams' copies stand and what
// the others' lack, and what its own server no longer writes.
type comparedQueue struct {
	queue.EventQueue
	// readings are how the copies stand, each reading's in turn and the last for every one after,
	// and unread what keeps that from being told, nil for nothing.
	readings [][]shortcopy.Stream
	unread   func() error
	read     int
	lacking  map[string][]string
	// still is who no longer writes which stream, heard the process that runs each member that
	// answered, and untold who of them didn't say whether it still writes.
	still  map[string][]string
	heard  map[string]string
	untold []string
	// unlisted is who no longer writes the list of streams, fuller who of them holds what this
	// node's copies lack, first whose store is to be copied before it starts, and aside who has
	// its streams switched off.
	unlisted, fuller, first, aside []string
	// elsewhere are the streams of lacking that a third member holds whole, likely the mailboxes among them, and
	// uncompared who holds a copy that couldn't be compared.
	elsewhere  []string
	likely     []string
	uncompared map[string][]string
	// filling whose copies came and weren't found whole since.
	filling map[string][]string
	// unshown whose copies of mailboxes haven't shown that they have it all.
	unshown  map[string][]string
	unproven map[string][]string
	settling []shortcopy.Settling
	// last is which of this node's own copies, no longer written, may be the last whole ones, and lastNow says it in its
	// place where that changes beside a node at work.
	last    []shortcopy.Last
	lastNow func() []shortcopy.Last
	fail    error
	stopped []stoppedwrites.Stop
	// during runs while the copies are compared.
	during func()
	asked  int
}

func (q *comparedQueue) StreamCopies(context.Context) ([]shortcopy.Stream, error) {
	at := min(q.read, len(q.readings)-1)
	q.read++
	if q.unread != nil {
		if err := q.unread(); err != nil {
			return nil, err
		}
	}
	if at < 0 {
		return nil, nil
	}
	return q.readings[at], nil
}

func (q *comparedQueue) OthersLack(context.Context) (shortcopy.Others, error) {
	q.asked++
	if q.during != nil {
		q.during()
	}
	return shortcopy.Others{Lacking: q.lacking, Stopped: q.still, Unlisted: q.unlisted, Fuller: q.fuller, CopyFirst: q.first,
		Heard: q.heard, Untold: q.untold, Aside: q.aside, Elsewhere: q.elsewhere, Uncompared: q.uncompared, Filling: q.filling, Unshown: q.unshown, Unproven: q.unproven,
		Settling: q.settling, Likely: q.likely, Last: q.LastCopies()}, q.fail
}

func (q *comparedQueue) LastCopies() []shortcopy.Last {
	if q.lastNow != nil {
		return q.lastNow()
	}
	return q.last
}

func (q *comparedQueue) StoppedWrites() []stoppedwrites.Stop { return q.stopped }

// The queue is asked through three interfaces it might stop satisfying, unnoticed.
var (
	_ copyComparer    = (*jetstream.Queue)(nil)
	_ brokerWrites    = (*jetstream.Queue)(nil)
	_ lastCopiesHeard = (*jetstream.Queue)(nil)
)

// A NODE STAYS WHILE ANOTHER'S COPY LACKS WHAT ITS OWN HOLDS, which would be lost once it is back. A
// member that runs and gives no answer isn't taken for whole. One that is down is nobody's to wait
// for here, nor one that shares no stream with this node, unless the majority turns on it.
//
// ONE THAT ANOTHER NO LONGER WRITES IS NONE OF A MAJORITY, and that node is restarted first, except
// by a node that has such a copy itself, or the two would wait for each other.
//
// Mutation: count such a copy, or hold a node that has one itself for another's; take a silent
// member for whole, or wait for one that is down; ask an answer of every voter, or of none; go
// past a copy whose node doesn't run; count a stream this node no longer writes; let what stopped with a consumer excuse
// its stream; or, with the list stopped here, go past a copy that catches up. Or go past one that a third holds whole
// from a node that is well, or that just crashed; or call a mailbox's short for sure, or a log's not.
func TestANodeStaysWhileAnothersCopyLacksMessages(t *testing.T) {
	t.Parallel()
	unread := errors.New("no answer")
	stop := func(scope stoppedwrites.Scope, stream string) []stoppedwrites.Stop {
		return []stoppedwrites.Stop{{Scope: scope, Stream: stream}}
	}
	// Stopped by the next member that goes, and by this one.
	atRisk := shortcopy.Stream{Name: "C", Replicas: 3, Leader: "node-b", Peers: []shortcopy.StreamPeer{
		{Node: "node-a", ID: raftpeer.IDOf("node-a"), Current: true},
		{Node: "node-e", ID: raftpeer.IDOf("node-e"), Offline: true}}}
	// Each led here and level at every other, by the leader's word.
	level := func(name string, others ...string) shortcopy.Stream {
		s := shortcopy.Stream{Name: name, Replicas: len(others) + 1, Leader: "node-a"}
		for _, node := range others {
			s.Peers = append(s.Peers, shortcopy.StreamPeer{Node: node, ID: raftpeer.IDOf(node), Current: true})
		}
		return s
	}
	ofThree, ofFive := level("T", "node-b", "node-c"), level("F", "node-b", "node-c", "node-d", "node-e")
	fifthDown := level("F", "node-b", "node-c", "node-d", "node-e")
	fifthDown.Peers[3].Offline = true
	twoDown := level("F", "node-b", "node-c", "node-d", "node-e")
	twoDown.Peers[2].Offline, twoDown.Peers[3].Offline = true, true
	elsewhere := level("U", "node-b", "node-c")
	elsewhere.Leader = "node-d"
	// Two of its three copies are no longer written, or the third's member asks nobody that leads.
	ledByNone := level("T", "node-b", "node-c")
	ledByNone.Leader = ""
	fiveUnled := level("F", "node-b", "node-c", "node-d", "node-e")
	fiveUnled.Leader = ""
	unheard := shortcopy.Stream{Name: "T", Replicas: 3}
	moving := level("M", "node-b")
	moving.Replicas, moving.Moving = 3, true
	three := []string{"node-a", "node-b", "node-c"}
	// catchesUp has node-c's copy lack some of what leader's holds, and pending whether it is still to join.
	catchesUp := func(leader string, pending bool) shortcopy.Stream {
		s := shortcopy.Stream{Name: "P", Replicas: 3, Leader: leader}
		for _, node := range three {
			if node != leader {
				late := node == "node-c"
				s.Peers = append(s.Peers, shortcopy.StreamPeer{Node: node, ID: raftpeer.IDOf(node), Current: !late, Pending: late && pending})
			}
		}
		return s
	}
	ledByThird := shortcopy.Stream{Name: "U", Replicas: 3, Leader: "node-c", Peers: []shortcopy.StreamPeer{
		{Node: "node-a", ID: raftpeer.IDOf("node-a"), Current: true}, {Node: "node-b", ID: raftpeer.IDOf("node-b")}}}
	ledThere := level("U", "node-b")
	ledThere.Replicas, ledThere.Leader = 3, "node-c"
	ledThere.Peers = append(ledThere.Peers, ledByThird.Peers[0])
	const listGone = ` no longer writes its list of streams and has to be restarted first`
	const copyFirst = ` ("node-b" may hold the only whole copy of a stream, and what only it holds can be lost as soon as it starts: ` +
		`copy its stream.store_dir while it runs, to be able to read that afterwards, and then restart it with crewlet fleet restart, which says when to force it)`
	for name, tc := range map[string]struct {
		queue   comparedQueue
		streams []shortcopy.Stream
		down    []string
		// members are the fleet's, five where it is empty, idle those that hold no presence, silent
		// those whose broker gives no answer, and away what the record has of the nodes away.
		members, idle, silent []string
		away                  []coord.NodeAway
		// waits is what the node waits for, and fails what keeps that from being known;
		// with neither it may go.
		waits, fails string
		// lone are the streams that it leaves without a majority of written copies, and mends whether
		// it goes in spite of members that are missed for any other reason.
		lone  []string
		mends bool
	}{
		"nobody's lacks any": {},
		"one, of one stream": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}}},
			waits: `the copy of 1 stream on "node-c" lacks messages`},
		"one, of three": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}, "B": {"node-c"}, "D": {"node-c"}}},
			waits: `the copies of 3 streams on "node-c" lack messages`},
		"one, of a mailbox": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}}, likely: []string{"A"}},
			waits: `the copy of 1 stream on "node-c" seems to lack messages`},
		"one, of two mailboxes": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}, "B": {"node-c"}}, likely: []string{"A", "B"}},
			waits: `the copies of 2 streams on "node-c" seem to lack messages`},
		"one, of a mailbox and of a log": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}, "B": {"node-c"}}, likely: []string{"A"}},
			waits: `the copies of 2 streams on "node-c" lack messages`},
		// A NODE WHOSE COPIES ONLY ITS OWN START MENDS ISN'T HELD BY ONE that may wait for just that, where
		// a third holds what that one lacks. Any other is, and so is this one for what nobody else holds.
		"one, of a stream that a third holds whole": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}}, elsewhere: []string{"A"}},
			waits: `the copy of 1 stream on "node-c" lacks messages`},
		"one, of a stream that a third holds whole, and one filled at its start here": {queue: comparedQueue{
			lacking: map[string][]string{"A": {"node-c"}}, elsewhere: []string{"A"}, fuller: []string{"node-b"}}, mends: true},
		"one, of a stream that nobody else holds whole, and one filled at its start here": {queue: comparedQueue{
			lacking: map[string][]string{"A": {"node-c"}}, fuller: []string{"node-b"}}, waits: `the copy of 1 stream on "node-c" lacks messages`},
		"one, of a stream that a third holds whole, and one no longer written here": {queue: comparedQueue{
			lacking: map[string][]string{"A": {"node-c"}}, elsewhere: []string{"A"}, stopped: stop(stoppedwrites.Stream, "OTHER")}, mends: true},
		"one, of a stream that a third may hold whole and doesn't say so, and one no longer written here": {queue: comparedQueue{
			lacking: map[string][]string{"A": {"node-c"}}, uncompared: map[string][]string{"A": {"node-b"}, "B": {"node-d"}},
			stopped: stop(stoppedwrites.Stream, "OTHER")}, waits: `the copy of 1 stream on "node-c" lacks messages that "node-b" doesn't say it holds`},
		"one, of a mailbox that a third may hold whole and isn't proven to, and one no longer written here": {queue: comparedQueue{
			lacking: map[string][]string{"A": {"node-c"}}, likely: []string{"A"}, unproven: map[string][]string{"A": {"node-b"}, "B": {"node-d"}},
			stopped: stop(stoppedwrites.Stream, "OTHER")},
			waits: `the copy of 1 stream on "node-c" seems to lack messages that "node-b" isn't known to hold until its copy was compared a second time, which may need the short one refilled first`},
		"one, of a mailbox that one doesn't say it holds and another isn't proven to, and one no longer written here": {queue: comparedQueue{
			lacking: map[string][]string{"A": {"node-c"}}, uncompared: map[string][]string{"A": {"node-b"}}, unproven: map[string][]string{"A": {"node-d"}},
			stopped: stop(stoppedwrites.Stream, "OTHER")},
			waits: `the copy of 1 stream on "node-c" lacks messages that "node-b" doesn't say it holds and that "node-d" isn't known to hold ` +
				"until its copy was compared a second time, which may need the short one refilled first"},
		"one, of a mailbox that a third isn't proven to hold, and nothing to mend here": {queue: comparedQueue{
			lacking: map[string][]string{"A": {"node-c"}}, likely: []string{"A"}, unproven: map[string][]string{"A": {"node-b"}}},
			waits: `the copy of 1 stream on "node-c" seems to lack messages`},
		"one, of a stream that a third doesn't say it holds, and nothing to mend here": {queue: comparedQueue{
			lacking: map[string][]string{"A": {"node-c"}}, uncompared: map[string][]string{"A": {"node-b"}}},
			waits: `the copy of 1 stream on "node-c" lacks messages`},
		"one, of a stream that nobody else holds whole, and one no longer written here": {queue: comparedQueue{
			lacking: map[string][]string{"A": {"node-c"}}, stopped: stop(stoppedwrites.Stream, "OTHER")}, waits: `the copy of 1 stream on "node-c" lacks messages`},
		"one, of a stream that a third holds whole, and the list here": {queue: comparedQueue{
			lacking: map[string][]string{"A": {"node-c"}}, elsewhere: []string{"A"}, stopped: stop(stoppedwrites.Metadata, "")},
			waits: `the copy of 1 stream on "node-c" lacks messages`},
		"one, of a stream that a third holds whole and of another, and one filled at its start here": {queue: comparedQueue{
			lacking: map[string][]string{"A": {"node-c"}, "B": {"node-b"}}, elsewhere: []string{"A"}, fuller: []string{"node-b"}},
			waits: `the copy of 1 stream on "node-b" lacks messages`},
		"two, of one stream": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-b", "node-c"}}},
			waits: `the copies of 1 stream on "node-b" and "node-c" lack messages`},
		// A COPY THAT CAME INTO THE GROUP IS EMPTY AT FIRST, and the broker may call it level all the same.
		"one that is being filled": {queue: comparedQueue{filling: map[string][]string{"A": {"node-c"}}, uncompared: map[string][]string{"A": {"node-c"}}},
			waits: `the copy of 1 stream on "node-c" is still being filled, or wasn't found whole since`},
		"two that are being filled": {queue: comparedQueue{filling: map[string][]string{"A": {"node-b", "node-c"}, "B": {"node-c"}}},
			waits: `the copies of 2 streams on "node-b" and "node-c" are still being filled, or weren't found whole since`},
		// NOBODY KNOWS YET whether a mailbox's copy has every letter, so this node's may be the only one that does.
		"one mailbox's copy that hasn't shown it has all": {queue: comparedQueue{unshown: map[string][]string{"A": {"node-c"}}},
			waits: `whether the copy of 1 mailbox on "node-c" has all its messages isn't known yet`},
		"two, of two mailboxes": {queue: comparedQueue{unshown: map[string][]string{"A": {"node-b", "node-c"}, "B": {"node-c"}}},
			waits: `whether the copies of 2 mailboxes on "node-b" and "node-c" have all its messages isn't known yet`},
		// WHETHER A COPY STAYS WHOLE AFTER A CRASH is told half a minute later. Nobody goes meanwhile.
		"one that crashed, and can't be told of yet": {queue: comparedQueue{settling: []shortcopy.Settling{{Member: "node-c", Up: 11*time.Second + 1}}},
			waits: `"node-c" started 12 seconds ago and may still drop messages, so it can't be told yet whether its copies are whole`},
		"two that crashed": {queue: comparedQueue{settling: []shortcopy.Settling{{Member: "node-b", Up: 40 * time.Second}, {Member: "node-c", Up: time.Second}}},
			waits: `"node-b" and "node-c" started within the last 40 seconds and may still drop messages, so it can't be told yet whether their copies are whole`},
		"one that crashed before this node started": {queue: comparedQueue{settling: []shortcopy.Settling{{Member: "node-c"}}},
			waits: `"node-c" may still drop messages after its last start, so it can't be told yet whether its copies are whole`},
		"one that keeps crashing, beside one that did once": {queue: comparedQueue{settling: []shortcopy.Settling{{Member: "node-b", Up: 40 * time.Second, Starts: 1}, {Member: "node-c", Up: time.Second, Starts: 3}}},
			waits: `"node-b" and "node-c" started within the last 40 seconds and may still drop messages, so it can't be told yet whether their copies are whole; ` +
				`"node-c" has now started 3 times in a row, each time within ten minutes of the last`},
		"two that crashed, one of them before this node started": {queue: comparedQueue{settling: []shortcopy.Settling{{Member: "node-b", Up: time.Second}, {Member: "node-c"}}},
			waits: `"node-b" and "node-c" may still drop messages after their last start, so it can't be told yet whether their copies are whole`},
		"one that crashed, and one filled at its start here": {queue: comparedQueue{fuller: []string{"node-b"},
			settling: []shortcopy.Settling{{Member: "node-c", Up: time.Second}}},
			waits: `"node-c" started 1 second ago and may still drop messages, so it can't be told yet whether its copies are whole`},
		"one that crashed, and another that lacks some": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-b"}},
			settling: []shortcopy.Settling{{Member: "node-c", Up: time.Second}}},
			waits: `the copy of 1 stream on "node-b" lacks messages and "node-c" started 1 second ago and may still drop messages, ` +
				`so it can't be told yet whether its copies are whole`},
		"one beside a member that is down": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}}},
			streams: []shortcopy.Stream{atRisk}, down: []string{"node-e"}, silent: []string{"node-e"},
			waits: `"node-e" isn't running and the copy of 1 stream on "node-c" lacks messages`},
		"one that is down says nothing": {streams: []shortcopy.Stream{ofThree}, down: []string{"node-e"}, silent: []string{"node-e"}},
		"one that runs says nothing": {streams: []shortcopy.Stream{ofThree}, silent: []string{"node-c"},
			fails: `the broker on "node-c" gave no answer`},
		"one that leads says nothing": {streams: []shortcopy.Stream{ledThere}, silent: []string{"node-c"},
			fails: `the broker on "node-c" gave no answer`},
		"one says nothing and another lacks some": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-b"}}},
			streams: []shortcopy.Stream{ofThree}, silent: []string{"node-c"}, waits: `the copy of 1 stream on "node-b" lacks messages`},
		"one that shares no stream says nothing": {streams: []shortcopy.Stream{ofThree}, silent: []string{"node-d"}},
		"two of four that share none say nothing": {silent: []string{"node-d", "node-e"},
			fails: `the broker on "node-d" and "node-e" gave no answer`},
		"one doesn't say whether it writes": {queue: comparedQueue{untold: []string{"node-c"}}, streams: []shortcopy.Stream{ofThree},
			fails: `the broker on "node-c" gave no answer, or not the whole of it`},
		"one doesn't say whether it writes, and only its peer id is told": {queue: comparedQueue{untold: []string{raftpeer.IDOf("node-c")}},
			streams: []shortcopy.Stream{ofThree}, fails: `the broker on "node-c" gave no answer, or not the whole of it`},
		"one that shares no stream doesn't say whether it writes": {queue: comparedQueue{untold: []string{"node-d"}},
			streams: []shortcopy.Stream{ofThree}},
		"no comparison": {queue: comparedQueue{fail: unread}, fails: unread.Error()},

		"one no longer written, of three": {queue: comparedQueue{still: map[string][]string{"T": {"node-b"}}}, streams: []shortcopy.Stream{ofThree},
			waits: `"node-b" no longer writes its copy of 1 stream and has to be restarted first`},
		"one no longer written, and said to lead still": {queue: comparedQueue{still: map[string][]string{"U": {"node-c"}}}, streams: []shortcopy.Stream{ledThere},
			waits: `"node-c" no longer writes its copy of 1 stream and has to be restarted first`},
		"one no longer written, on a node that is starting": {queue: comparedQueue{still: map[string][]string{"T": {"node-b"}}}, idle: []string{"node-b"},
			streams: []shortcopy.Stream{ofThree}, waits: `"node-b" isn't running`},
		"one no longer written, on a node that is starting, and one here": {queue: comparedQueue{still: map[string][]string{"T": {"node-b"}},
			stopped: stop(stoppedwrites.Stream, "OTHER")}, idle: []string{"node-b"}, streams: []shortcopy.Stream{ofThree}, waits: `"node-b" isn't running`},
		"one no longer written, and only its peer id is told": {queue: comparedQueue{still: map[string][]string{"T": {raftpeer.IDOf("node-b")}}},
			streams: []shortcopy.Stream{ofThree}, waits: `"node-b" no longer writes its copy of 1 stream and has to be restarted first`},
		"two no longer written": {queue: comparedQueue{still: map[string][]string{"T": {"node-b", "node-c"}}}, streams: []shortcopy.Stream{ledByNone},
			waits: `"node-b" and "node-c" no longer write their copies of 1 stream and have to be restarted first`},
		"two no longer written of a stream that says nothing": {queue: comparedQueue{still: map[string][]string{"T": {"node-b", "node-c"}}},
			streams: []shortcopy.Stream{unheard}, waits: `"node-b" and "node-c" no longer write their copies of 1 stream and have to be restarted first`},
		"one no longer written, of five that nobody leads": {queue: comparedQueue{still: map[string][]string{"F": {"node-b"}}},
			streams: []shortcopy.Stream{fiveUnled}, waits: `1 stream didn't say how the copies stand`},
		"one that may hold the only whole copy": {queue: comparedQueue{still: map[string][]string{"T": {"node-b"}}, first: []string{"node-b"}},
			streams: []shortcopy.Stream{ofThree}, waits: `"node-b" no longer writes its copy of 1 stream and has to be restarted first` + copyFirst},
		"two that may each hold the only whole copy": {queue: comparedQueue{still: map[string][]string{"T": {"node-b", "node-c"}}, first: []string{"node-b", "node-c"}},
			streams: []shortcopy.Stream{ledByNone}, waits: `"node-b" and "node-c" no longer write their copies of 1 stream and have to be restarted first ` +
				`("node-b" and "node-c" may each hold the only whole copy of a stream, and what only one holds can be lost as soon as it starts: ` +
				`copy the stream.store_dir of each while it runs, to be able to read that afterwards, and then restart it with crewlet fleet restart, which says when to force it)`},

		// THE CLUSTER'S LIST OF STREAMS COUNTS AS A STREAM DOES: one that no longer writes it is none of
		// its majority, and writes its copies on as long as their own groups run.
		"a list of streams no longer written, by one of three": {members: three, queue: comparedQueue{unlisted: []string{"node-b"}},
			streams: []shortcopy.Stream{ofThree}, waits: `"node-b"` + listGone},
		"a list no longer written, by one of five": {queue: comparedQueue{unlisted: []string{"node-b"}}, streams: []shortcopy.Stream{ofThree}},
		"a list and a copy no longer written, by one of five": {queue: comparedQueue{still: map[string][]string{"T": {"node-b"}}, unlisted: []string{"node-b"}},
			streams: []shortcopy.Stream{ofThree}, waits: `"node-b" no longer writes its copy of 1 stream and has to be restarted first`},
		"a list no longer written, and only its peer id is told": {members: three, queue: comparedQueue{unlisted: []string{raftpeer.IDOf("node-b")}},
			waits: `"node-b"` + listGone},
		"a list no longer written by one of five, beside one that is down": {down: []string{"node-e"}, queue: comparedQueue{unlisted: []string{"node-b"}},
			waits: `"node-e" isn't running and "node-b"` + listGone},
		"a list no longer written, beside one that is down": {members: three, down: []string{"node-c"}, queue: comparedQueue{unlisted: []string{"node-b"}},
			waits: `"node-c" isn't running and "node-b"` + listGone},
		"a list no longer written by one that is down by now": {members: three, down: []string{"node-b"}, queue: comparedQueue{unlisted: []string{"node-b"}},
			waits: `"node-b" isn't running`},
		// One reason to restart it is enough.
		"a list and a copy no longer written, by one that may hold the only whole copy": {members: three,
			queue:   comparedQueue{still: map[string][]string{"T": {"node-b"}}, unlisted: []string{"node-b"}, first: []string{"node-b"}},
			streams: []shortcopy.Stream{ofThree}, waits: `"node-b" no longer writes its copy of 1 stream and has to be restarted first` + copyFirst},
		"a list there, and a copy of two": {members: three,
			queue: comparedQueue{still: map[string][]string{"T": {"node-b", "node-c"}}, unlisted: []string{"node-c"}}, streams: []shortcopy.Stream{unheard},
			waits: `"node-b" and "node-c" no longer write their copies of 1 stream and have to be restarted first`},
		"two lists no longer written of three": {members: three, queue: comparedQueue{unlisted: []string{"node-b", "node-c"}},
			waits: `"node-b" and "node-c" no longer write their lists of streams and have to be restarted first`},
		// A node that no longer writes something itself waits for no list either, and says so.
		"a list there, and a copy here": {members: three, queue: comparedQueue{unlisted: []string{"node-b"},
			stopped: stop(stoppedwrites.Stream, "OTHER")}, streams: []shortcopy.Stream{ofThree}, lone: []string{listOfStreams}},
		"a list and a copy there, and a copy here": {members: three, queue: comparedQueue{still: map[string][]string{"T": {"node-b"}}, unlisted: []string{"node-b"},
			stopped: stop(stoppedwrites.Stream, "OTHER")}, streams: []shortcopy.Stream{ofThree}, lone: []string{listOfStreams, "T"}},
		"a list there, and the one here": {members: three, queue: comparedQueue{unlisted: []string{"node-b"},
			stopped: stop(stoppedwrites.Metadata, "")}, streams: []shortcopy.Stream{ofThree}, mends: true},
		"a list there, and the one here, beside one that is down": {members: three, down: []string{"node-c"},
			queue: comparedQueue{unlisted: []string{"node-b"}, stopped: stop(stoppedwrites.Metadata, "")}, mends: true},
		// ITS OWN LIST KEEPS EVERY OTHER NODE FROM STARTING, so it waits for none that doesn't run.
		"the list here, beside one that is down": {members: three, down: []string{"node-c"}, queue: comparedQueue{stopped: stop(stoppedwrites.Metadata, "")},
			streams: []shortcopy.Stream{ofThree}, lone: []string{"T"}},
		"the list here, and one that is starting": {members: three, away: []coord.NodeAway{isAway("node-c", coord.AwayStarting)},
			queue: comparedQueue{stopped: stop(stoppedwrites.Metadata, "")}, streams: []shortcopy.Stream{ofThree}, lone: []string{"T"}},
		"the list here, and one that is up and says nothing": {members: three, silent: []string{"node-c"},
			queue: comparedQueue{stopped: stop(stoppedwrites.Metadata, "")}, streams: []shortcopy.Stream{ofThree}, fails: `the broker on "node-c" gave no answer`},
		"the list here, and two of four that share none say nothing": {silent: []string{"node-d", "node-e"},
			queue: comparedQueue{stopped: stop(stoppedwrites.Metadata, "")}, fails: `the broker on "node-d" and "node-e" gave no answer`},
		// NOBODY KEEPS A PRESENCE while a list is stopped, so the members' brokers say who runs.
		"the list here, and no presence left": {members: three, idle: []string{"node-b", "node-c"},
			queue: comparedQueue{stopped: stop(stoppedwrites.Metadata, "")}, streams: []shortcopy.Stream{ofThree}, mends: true},
		"a list there, and no presence left": {members: three, idle: []string{"node-b", "node-c"},
			queue: comparedQueue{unlisted: []string{"node-b"}}, waits: `"node-b"` + listGone},
		"a list there, by one of five, and no presence left": {idle: []string{"node-b", "node-c", "node-d", "node-e"},
			queue: comparedQueue{unlisted: []string{"node-b"}}, streams: []shortcopy.Stream{ofThree}},
		"a list there, by one of five, and one that is starting": {away: []coord.NodeAway{isAway("node-c", coord.AwayStarting)},
			queue: comparedQueue{unlisted: []string{"node-b"}}, waits: `"node-c" isn't running and "node-b"` + listGone},
		"a list there, by one of five, and one that is up and says nothing": {silent: []string{"node-c"},
			queue: comparedQueue{unlisted: []string{"node-b"}}, streams: []shortcopy.Stream{ofThree}, fails: `the broker on "node-c" gave no answer`},
		// Nor does one that is filled at its start alone wait for those that hold what its copy lacks: they
		// wait for it.
		"the list of one that holds more than this node": {members: three, queue: comparedQueue{unlisted: []string{"node-b"}, fuller: []string{"node-b"}},
			streams: []shortcopy.Stream{ofThree}, lone: []string{listOfStreams}},
		"the list of one that holds more, and only its peer id is told": {members: three,
			queue: comparedQueue{unlisted: []string{raftpeer.IDOf("node-b")}, fuller: []string{raftpeer.IDOf("node-b")}}, lone: []string{listOfStreams}},
		"the list and a copy of one that holds more": {members: three, queue: comparedQueue{still: map[string][]string{"T": {"node-b"}},
			unlisted: []string{"node-b"}, fuller: []string{"node-b"}}, streams: []shortcopy.Stream{ofThree}, lone: []string{listOfStreams, "T"}},
		"the lists of one that holds more and of another": {members: three, queue: comparedQueue{unlisted: []string{"node-b", "node-c"}, fuller: []string{"node-b"}},
			waits: `"node-c"` + listGone},
		"the list of one that holds more, beside one that is on its way down": {members: three, away: []coord.NodeAway{isAway("node-c", coord.AwayGone)},
			queue: comparedQueue{unlisted: []string{"node-b"}, fuller: []string{"node-b"}}, streams: []shortcopy.Stream{ofThree}, waits: `"node-c" isn't running`},
		"the list of one that holds more, beside one that starts and isn't heard": {members: three, away: []coord.NodeAway{isAway("node-c", coord.AwayStarting)},
			silent: []string{"node-c"}, queue: comparedQueue{unlisted: []string{"node-b"}, fuller: []string{"node-b"}}, streams: []shortcopy.Stream{ofThree},
			waits: `"node-c" isn't running`},
		"a copy of another that holds more too": {members: three, queue: comparedQueue{still: map[string][]string{"T": {"node-c"}},
			unlisted: []string{"node-b"}, fuller: []string{"node-b", "node-c"}}, streams: []shortcopy.Stream{ofThree}, lone: []string{listOfStreams, "T"}},
		"a copy of another, beside one that holds more": {members: three, queue: comparedQueue{still: map[string][]string{"T": {"node-c"}},
			unlisted: []string{"node-b"}, fuller: []string{"node-b"}}, streams: []shortcopy.Stream{ofThree},
			waits: `"node-c" no longer writes its copy of 1 stream and has to be restarted first`},
		"the list here, and a copy of another that its leader calls behind": {members: three, queue: comparedQueue{
			still: map[string][]string{"U": {"node-b"}}, stopped: stop(stoppedwrites.Metadata, "")}, streams: []shortcopy.Stream{ledByThird}, lone: []string{"U"}},
		"the list here, and a stream that takes no writes": {members: three, queue: comparedQueue{stopped: stop(stoppedwrites.Metadata, "")},
			streams: []shortcopy.Stream{ledByNone, {Name: "A", Replicas: 3}}, mends: true},
		"the list here, and a copy that may wait for its member": {members: three, queue: comparedQueue{stopped: stop(stoppedwrites.Metadata, "")},
			streams: []shortcopy.Stream{moving}, mends: true},
		"the list here, and a majority short of a copy that takes writes": {queue: comparedQueue{stopped: stop(stoppedwrites.Metadata, "")},
			streams: []shortcopy.Stream{atRisk}, down: []string{"node-e"}, lone: []string{"C"}},
		// IT WAITS FOR WHAT ENDS WITHOUT ITS RESTART: a copy that catches up from its leader needs nobody's
		// list, and one that is to be made only its leader's.
		"the list here, and a copy that catches up": {members: three, queue: comparedQueue{stopped: stop(stoppedwrites.Metadata, "")},
			streams: []shortcopy.Stream{catchesUp("node-b", false)}, waits: `"node-c" is still catching up on 1 stream`},
		"the list here, and a copy that catches up from this node": {members: three, queue: comparedQueue{stopped: stop(stoppedwrites.Metadata, "")},
			streams: []shortcopy.Stream{catchesUp("node-a", false)}, waits: `"node-c" is still catching up on 1 stream`},
		"the list here, and a copy that another is to take in": {members: three, queue: comparedQueue{stopped: stop(stoppedwrites.Metadata, "")},
			streams: []shortcopy.Stream{catchesUp("node-b", true)}, waits: `"node-c" is still catching up on 1 stream`},
		"the list here, and a copy that this node is to take in": {members: three, queue: comparedQueue{stopped: stop(stoppedwrites.Metadata, "")},
			streams: []shortcopy.Stream{catchesUp("node-a", true)}, lone: []string{"P"}},
		// A NEW COPY STAYS EMPTY until its leader takes it in, so where that is this node its restart alone fills it.
		"the list here, and a new copy that this node is to take in": {members: three, queue: comparedQueue{stopped: stop(stoppedwrites.Metadata, ""),
			filling: map[string][]string{"P": {"node-c"}}}, streams: []shortcopy.Stream{catchesUp("node-a", true)}, lone: []string{"P"}},
		"the list here, and a new copy of a stream without a leader": {members: three, queue: comparedQueue{stopped: stop(stoppedwrites.Metadata, ""),
			filling: map[string][]string{"T": {"node-c"}}}, streams: []shortcopy.Stream{ledByNone}, mends: true},
		"the list here, and a new copy that another is to take in": {members: three, queue: comparedQueue{stopped: stop(stoppedwrites.Metadata, ""),
			filling: map[string][]string{"P": {"node-c"}}}, streams: []shortcopy.Stream{catchesUp("node-b", true)},
			waits: `"node-c" is still catching up on 1 stream and the copy of 1 stream on "node-c" is still being filled, or wasn't found whole since`},
		"the list here, and another new copy too": {members: three, queue: comparedQueue{stopped: stop(stoppedwrites.Metadata, ""),
			filling: map[string][]string{"P": {"node-c"}, "Q": {"node-b"}}}, streams: []shortcopy.Stream{catchesUp("node-a", true)},
			waits: `the copy of 1 stream on "node-b" is still being filled, or wasn't found whole since`},
		"the list here, and another new copy of the same stream": {members: three, queue: comparedQueue{stopped: stop(stoppedwrites.Metadata, ""),
			filling: map[string][]string{"P": {"node-b", "node-c"}}}, streams: []shortcopy.Stream{catchesUp("node-a", true)},
			waits: `the copy of 1 stream on "node-b" is still being filled, or wasn't found whole since`},
		"a new copy that its leader is to take in": {members: three, queue: comparedQueue{filling: map[string][]string{"P": {"node-c"}}},
			streams: []shortcopy.Stream{catchesUp("node-a", true)},
			waits:   `"node-c" is still catching up on 1 stream and the copy of 1 stream on "node-c" is still being filled, or wasn't found whole since`},
		"a list there, and the one here, and a copy that the other is to take in": {members: three, queue: comparedQueue{unlisted: []string{"node-b"},
			stopped: stop(stoppedwrites.Metadata, "")}, streams: []shortcopy.Stream{catchesUp("node-b", true)}, lone: []string{"P"}},
		"a copy that its leader is to take in": {members: three, streams: []shortcopy.Stream{catchesUp("node-a", true)},
			waits: `"node-c" is still catching up on 1 stream`},
		"one no longer written, of five": {queue: comparedQueue{still: map[string][]string{"F": {"node-b"}}}, streams: []shortcopy.Stream{ofFive}},
		"one no longer written beside one that is down": {queue: comparedQueue{still: map[string][]string{"F": {"node-b"}}}, streams: []shortcopy.Stream{fifthDown},
			down: []string{"node-e"}, waits: `"node-e" isn't running and "node-b" no longer writes its copy of 1 stream and has to be restarted first`},
		"one no longer written of a stream that isn't held here": {queue: comparedQueue{still: map[string][]string{"U": {"node-b"}}},
			streams: []shortcopy.Stream{elsewhere}},
		"one no longer written there, and one here": {queue: comparedQueue{still: map[string][]string{"T": {"node-b"}, "F": {"node-b"}},
			stopped: stop(stoppedwrites.Stream, "OTHER")}, streams: []shortcopy.Stream{ofThree, ofFive}, lone: []string{"T"}},
		"one no longer written there, and the list of streams here": {queue: comparedQueue{still: map[string][]string{"T": {"node-b"}},
			stopped: stop(stoppedwrites.Metadata, "")}, streams: []shortcopy.Stream{ofThree}, lone: []string{"T"}},
		"the same one no longer written there and here": {queue: comparedQueue{still: map[string][]string{"T": {"node-b"}},
			stopped: stop(stoppedwrites.Stream, "T")}, streams: []shortcopy.Stream{ofThree}},
		"one no longer written there, and one here, beside one that is down": {queue: comparedQueue{still: map[string][]string{"F": {"node-b"}},
			stopped: stop(stoppedwrites.Stream, "OTHER")}, streams: []shortcopy.Stream{twoDown}, down: []string{"node-d", "node-e"},
			waits: `"node-d" and "node-e" aren't running`},
		"one no longer written there, and a consumer here": {queue: comparedQueue{still: map[string][]string{"T": {"node-b"}},
			stopped: stop(stoppedwrites.Consumer, "OTHER")}, streams: []shortcopy.Stream{ofThree},
			waits: `"node-b" no longer writes its copy of 1 stream and has to be restarted first`},
		"of a stream no longer written here": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}},
			stopped: stop(stoppedwrites.Stream, "A")}},
		"of that one and another": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}, "B": {"node-b"}},
			stopped: stop(stoppedwrites.Stream, "A")}, waits: `the copy of 1 stream on "node-b" lacks messages`},
		"of a stream only a consumer of which is no longer written": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}},
			stopped: stop(stoppedwrites.Consumer, "A")}, waits: `the copy of 1 stream on "node-c" lacks messages`},
		"a majority short of a copy no longer written here": {queue: comparedQueue{stopped: stop(stoppedwrites.Stream, "C")},
			streams: []shortcopy.Stream{atRisk}, down: []string{"node-e"}},
		"the metadata group short of the copy no longer written here": {
			queue: comparedQueue{stopped: stop(stoppedwrites.Metadata, "")}, down: []string{"node-c", "node-d", "node-e"}, mends: true},
		"no copy written here": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}}, fail: unread,
			stopped: stop(stoppedwrites.Broker, "")}, streams: []shortcopy.Stream{atRisk}, down: []string{"node-c", "node-d", "node-e"}},
		"no copy written here, and one may be the last whole one": {queue: comparedQueue{last: lastUntold, fail: unread,
			stopped: stop(stoppedwrites.Broker, "")}, fails: "it may be the last whole one"},
	} {
		judged := func(t *testing.T, streams []shortcopy.Stream) {
			t.Parallel()
			q := tc.queue
			members := tc.members
			if members == nil {
				members = []string{"node-a", "node-b", "node-c", "node-d", "node-e"}
			}
			group := groupOf(members...)
			for i, p := range group.Peers {
				group.Peers[i].Self, group.Peers[i].Offline = p.Name == "node-a", slices.Contains(tc.down, p.Name)
			}
			q.readings, q.heard = [][]shortcopy.Stream{streams}, heardFrom(group, tc.silent...)
			e := &Engine{id: "node-a", backends: &Backends{Queue: &q, broker: &fakeMember{group: group},
				Coord: presentBut(t, group, tc.idle...), Fleet: recordsAway(t.Context(), t, tc.away...)}}
			goes, err := e.brokerSpares(t.Context(), false)
			if !slices.Equal(goes.lone, tc.lone) {
				t.Errorf("says that %q take no writes without the node, want %q", goes.lone, tc.lone)
			}
			if mends := len(tc.lone) > 0 || tc.mends; goes.mends != mends {
				t.Errorf("says that it goes in spite of members that are missed: %t, want %t", goes.mends, mends)
			}
			needs, refused := errors.AsType[*BrokerNeedsNode](err)
			switch {
			case refused && needs.Why() != tc.waits:
				t.Errorf("waits because %s, want %q", needs.Why(), tc.waits)
			case !refused && tc.waits != "":
				t.Errorf("may go (%v), want it held: %s", err, tc.waits)
			case !refused && tc.fails == "" && err != nil, tc.fails != "" && (err == nil || !strings.Contains(err.Error(), tc.fails)):
				t.Errorf("judged with %v, want %q", err, tc.fails)
			}
			if idle := slices.ContainsFunc(q.stopped, func(s stoppedwrites.Stop) bool { return s.Scope == stoppedwrites.Broker }); idle && q.read > 0 || q.asked == 0 {
				t.Errorf("the others were asked %d times and the streams read %d", q.asked, q.read)
			}
		}
		t.Run(name, func(t *testing.T) { judged(t, tc.streams) })
		if tc.queue.still != nil {
			t.Run(name+", and behind", func(t *testing.T) { judged(t, leftBehind(tc.streams, tc.queue.still)) })
		}
	}
}

// leftBehind is streams with each copy that its member no longer writes called behind.
func leftBehind(streams []shortcopy.Stream, still map[string][]string) []shortcopy.Stream {
	streams = slices.Clone(streams)
	for i, s := range streams {
		streams[i].Peers = slices.Clone(s.Peers)
		for j, p := range s.Peers {
			if slices.Contains(still[s.Name], p.Node) || slices.Contains(still[s.Name], p.ID) {
				streams[i].Peers[j].Current = false
			}
		}
	}
	return streams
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
	e := &Engine{id: "node-a", backends: &Backends{broker: member, Coord: presentBut(t, member.group), Fleet: recordsAway(t.Context(), t),
		Queue: &comparedQueue{heard: heardFrom(member.group, "node-c"), during: func() { member.group.Peers[2].Offline = true }}}}
	_, err := e.brokerSpares(t.Context(), false)
	needs, refused := errors.AsType[*BrokerNeedsNode](err)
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
	engineWith := func(member *fakeMember, q *comparedQueue) *Engine {
		return &Engine{id: "node-a", backends: &Backends{broker: member, Queue: q,
			Coord: presentBut(t, member.group), Fleet: recordsAway(t.Context(), t)}}
	}
	unread := engineWith(&fakeMember{group: groupOf("node-a", "node-b", "node-c")}, &comparedQueue{})
	unread.backends.Coord = unlistedLeases{unread.backends.Coord}
	member := &fakeMember{group: jetstream.MetaGroup{Peers: []jetstream.MetaPeer{{Name: "node-a", Self: true}}}}
	silent := errors.New("no answer")
	for name, tc := range map[string]struct {
		e    *Engine
		want error
	}{
		"the group":  {engineWith(&fakeMember{groupOK: jetstream.ErrMetaGroupDown}, &comparedQueue{}), jetstream.ErrMetaGroupDown},
		"the copies": {engineWith(member, &comparedQueue{unread: func() error { return silent }}), silent},
		"who runs":   {unread, errStoreDown},
	} {
		if _, err := tc.e.brokerSpares(t.Context(), false); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), sparePause/2)
		defer cancel()
		began := time.Now()
		_, err := engineWith(member, &comparedQueue{readings: [][]shortcopy.Stream{{{Name: "A", Replicas: 3}}}}).brokerSpares(ctx, false)
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(began) != sparePause/2 {
			t.Errorf("after %v: %v, want the asker's own end", time.Since(began), err)
		}
	})
}

// WHO CRASHED A MOMENT AGO IS NAMED WHATEVER THE ORDER IS REFUSED FOR, where that was the first time in a row: its copies
// may turn out to lack what this node's hold, and forcing isn't offered meanwhile. One that keeps crashing isn't named.
//
// Mutations: name it in the broker's refusal alone; name one that keeps crashing; or none where another does.
func TestARefusalNamesWhoJustCrashed(t *testing.T) {
	t.Parallel()
	is := func(refusal error) func(error) bool { return func(err error) bool { return errors.Is(err, refusal) } }
	for name, tc := range map[string]struct {
		order NodeOrder
		queue comparedQueue
		// alone has nobody but the broker know of other nodes, and before makes the rest of what the order meets.
		alone  bool
		before func(t *testing.T, e, crashed *Engine)
		// refused is whether it is refused for that.
		refused func(error) bool
	}{
		"that one is still on its way up": {order: restart, before: func(_ *testing.T, _, crashed *Engine) {
			crashed.away.put(coord.NodeAway{Node: "node-c", Boot: "node-c:2", Reason: coord.AwayRestart, State: coord.AwayStarting, Since: time.Now()})
			synctest.Wait() // Until the record has it.
		}, refused: func(err error) bool { return heldFor(err, "node-c") }},
		"it has to be restarted first": {order: stop, queue: comparedQueue{stopped: []stoppedwrites.Stop{{Scope: stoppedwrites.Metadata}}},
			refused: func(err error) bool { _, is := errors.AsType[*ListUnwritten](err); return is }},
		"no other node does what it does": {order: stop, alone: true,
			refused: func(err error) bool { _, is := errors.AsType[*RolesNeedNode](err); return is }},
		"its next start would fail": {order: restart, before: func(t *testing.T, e, _ *Engine) { checkedBy(t, e, wouldFail("no such key")) },
			refused: func(err error) bool { _, is := errors.AsType[*WouldNotStart](err); return is }},
		"nobody could judge": {order: restart, queue: comparedQueue{unread: func() error { return errStoreDown }}, refused: is(ErrNodeUndecided)},
		"the broker":         {order: restart, refused: func(err error) bool { _, is := errors.AsType[*BrokerNeedsNode](err); return is }},
	} {
		for says, starts := range map[string]struct {
			of   []shortcopy.Settling
			want []string
		}{
			"it crashed once":                    {of: []shortcopy.Settling{{Member: "node-c", Starts: 1}}, want: []string{"node-c"}},
			"it keeps crashing":                  {of: []shortcopy.Settling{{Member: "node-c", Starts: 2}}},
			"it crashed once and another keeps ": {of: []shortcopy.Settling{{Member: "node-b", Starts: 3}, {Member: "node-c", Starts: 1}}, want: []string{"node-c"}},
		} {
			t.Run(name+", "+says, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					f, group := newToldFleet(), groupOf("node-a", "node-b", "node-c")
					group.Peers[0].Self = true
					e, crashed := f.started(t, "node-a", &fakeMember{group: group}), (*Engine)(nil)
					if !tc.alone {
						f.started(t, "node-b", nil)
						crashed = f.started(t, "node-c", nil)
					}
					queue := tc.queue
					queue.EventQueue, queue.heard = e.backends.Queue, heardFrom(group)
					queue.uncompared, queue.settling = map[string][]string{"T": {"node-b", "node-c"}}, starts.of
					e.backends.Queue = &queue
					if tc.before != nil {
						tc.before(t, e, crashed)
					}
					_, err := e.orderSelf(t.Context(), tc.order, "node-a")
					more, is := errors.AsType[*HoldsMore](err)
					if !is || !tc.refused(err) || !slices.Equal(more.FirstStart, starts.want) {
						t.Errorf("answered %v (%+v), want it refused for what it met, and to name %v", err, more, starts.want)
					}
				})
			})
		}
	}
}

// A REFUSED ORDER SAYS WHERE FORCING IT MAY TAKE THE ONLY WHOLE COPY AWAY, whatever it was refused for, and
// where that couldn't be told: the copies are compared last, and forcing gets past that as well. One that
// leaves the node up takes none away.
//
// Mutation: say it of the broker's refusals alone, or of those alone that name who holds the node; of a
// drain, or of a stream this node no longer writes; keep back that a copy couldn't be compared; or leave
// out the stream that a third holds whole.
func TestARefusalSaysWhereForcingMayTakeTheOnlyCopy(t *testing.T) {
	t.Parallel()
	lack := map[string][]string{"A": {"node-c"}}
	noAnswer := func() error { return errStoreDown }
	for name, tc := range map[string]struct {
		order NodeOrder
		queue comparedQueue
		// well has nobody else away, so that the broker is what refuses, and asked is how often the
		// copies are compared for the answer then.
		well  bool
		asked int
		// more is whether it is said, and want whose copies are said to lack messages.
		more bool
		want []string
	}{
		"another's copy lacks messages": {order: restart, queue: comparedQueue{lacking: lack}, more: true, want: []string{"node-c"}},
		"it is told to stop":            {order: stop, queue: comparedQueue{lacking: lack}, more: true, want: []string{"node-c"}},
		"it is told to drain":           {order: drain, queue: comparedQueue{lacking: lack}},
		"every copy is whole":           {order: restart},
		"they can't be compared":        {order: restart, queue: comparedQueue{lacking: lack, fail: errStoreDown}, more: true},
		"one can't be compared":         {order: restart, queue: comparedQueue{uncompared: map[string][]string{"T": {"node-c"}}}, more: true},
		"one lacks messages and another can't be compared": {order: restart, more: true, want: []string{"node-c"},
			queue: comparedQueue{lacking: lack, uncompared: map[string][]string{"T": {"node-b"}}}},
		"it no longer writes its own": {order: restart,
			queue: comparedQueue{lacking: lack, stopped: []stoppedwrites.Stop{{Scope: stoppedwrites.Stream, Stream: "A"}}}},
		"the broker names the copy":   {order: restart, queue: comparedQueue{lacking: lack}, well: true, asked: 1, more: true, want: []string{"node-c"}},
		"a third holds what it lacks": {order: restart, queue: comparedQueue{lacking: lack, elsewhere: []string{"A"}}, more: true},
		"nobody could judge, and another's lacks messages": {order: restart, queue: comparedQueue{lacking: lack, unread: noAnswer}, well: true,
			asked: 2, more: true, want: []string{"node-c"}},
		"nobody could judge, and they can't be compared": {order: restart, queue: comparedQueue{fail: errStoreDown}, well: true, asked: 2, more: true},
		"nobody could judge, and every copy is whole":    {order: restart, queue: comparedQueue{unread: noAnswer}, well: true, asked: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				group := groupOf("node-a", "node-b", "node-c")
				group.Peers[0].Self = true
				e, other := f.started(t, "node-a", &fakeMember{group: group}), f.started(t, "node-b", nil)
				f.started(t, "node-c", nil)
				tc.queue.EventQueue, tc.queue.heard = e.backends.Queue, heardFrom(group)
				e.backends.Queue = &tc.queue
				if !tc.well {
					mustTake(t, other, restart)
				}
				tc.queue.asked = 0
				_, err := e.orderSelf(t.Context(), tc.order, "node-a")
				if tc.well && err == nil || !tc.well && !heldFor(err, "node-b") {
					t.Fatalf("answered %v, want it refused, and for the other where that is away", err)
				}
				more, is := errors.AsType[*HoldsMore](err)
				if is != tc.more {
					t.Fatalf("forcing it is said to be a risk: %t, want %t (%v)", is, tc.more, err)
				}
				if is && !slices.Equal(more.Lacking, tc.want) {
					t.Errorf("forcing it is said to be a risk for %v, want %v", more.Lacking, tc.want)
				}
				if tc.well && tc.queue.asked != tc.asked {
					t.Errorf("the copies were compared %d times for one answer, want %d", tc.queue.asked, tc.asked)
				}
			})
		})
	}
}
