package engine

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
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
// is kept in fewer stops whenever that node goes, and waiting would end nothing.
//
// Mutation: ask for half the others, or count a copy that is behind, or judge a copy
// this node doesn't hold.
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

	for name, tc := range map[string]struct {
		group    jetstream.MetaGroup
		groupErr error
		readings [][]jsapi.Stream
		// waits is what the node waits for, empty where it may go.
		waits string
		reads int
	}{
		"everything level": {three, nil,
			[][]jsapi.Stream{{kept("A", "node-a", up("node-b"), up("node-c")),
				kept("B", "node-b", up("node-a"), up("node-c"))}}, "", 1},
		"another member down": {voters("node-c", "node-a", "node-b", "node-c"), nil,
			[][]jsapi.Stream{{kept("A", "node-a", up("node-b"), down("node-c"))}}, `"node-c" isn't running`, 1},
		"a voter nobody has heard from": {unheard, nil, nil, `"Zz9Yy8Xx" isn't running`, 1},
		"a copy still catching up": {three, nil,
			[][]jsapi.Stream{{kept("A", "node-a", up("node-b"), behind("node-c")),
				kept("B", "node-b", up("node-a"), behind("node-c"))}},
			`"node-c" is still catching up on 2 streams`, 3},
		"a copy behind for a moment": {three, nil,
			[][]jsapi.Stream{{kept("A", "node-a", up("node-b"), behind("node-c"))},
				{kept("A", "node-a", behind("node-b"), up("node-c"))}}, "", 2},
		"two copies behind and one down": {voters("node-e", "node-a", "node-b", "node-c", "node-d", "node-e"), nil,
			[][]jsapi.Stream{{kept("A", "node-a", behind("node-b"), behind("node-c"), up("node-d"), down("node-e")),
				kept("B", "node-c", up("node-a"), behind("node-b"), up("node-d"), down("node-e")),
				kept("C", "node-a", up("node-b"), up("node-c"), up("node-d"), down("node-e"))}},
			`"node-e" isn't running and "node-b" and "node-c" are still catching up on 2 streams`, 3},
		"a stream with no leader":  {three, nil, [][]jsapi.Stream{{noLeader}}, `1 stream didn't say how the copies stand`, 3},
		"a stream that says none":  {three, nil, [][]jsapi.Stream{{{Name: "A", Unanswered: true}, {Name: "B", Unanswered: true}}}, `2 streams didn't say how the copies stand`, 3},
		"a stream that says later": {three, nil, [][]jsapi.Stream{{{Name: "A", Unanswered: true}}, {}}, "", 2},
		"two copies, one down": {voters("node-b", "node-a", "node-b"), nil,
			[][]jsapi.Stream{{ofTwo}}, "", 1},
		"copies on other nodes": {voters("", "node-a", "node-b", "node-c", "node-d"), nil,
			[][]jsapi.Stream{{kept("A", "node-b", down("node-c"), behind("node-d"))}}, "", 1},
		"one of five down": {voters("node-e", "node-a", "node-b", "node-c", "node-d", "node-e"), nil,
			[][]jsapi.Stream{{kept("A", "node-a", up("node-b"), up("node-c"), up("node-d"), down("node-e"))}}, "", 1},
		"a node the group no longer counts": {voters("node-c", "node-b", "node-c", "node-d"), nil, nil, "", 1},
		"no group at all":                   {jetstream.MetaGroup{}, jetstream.ErrNoMetaGroup, nil, "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				streams := &listedStreams{readings: tc.readings}
				e := &Engine{id: "node-a", backends: &Backends{
					broker: &fakeMember{group: tc.group, groupOK: tc.groupErr}, streams: streams}}
				err := e.brokerSpares(t.Context())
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

// A BROKER THAT CAN'T BE ASKED IS NOT ONE THAT SAID YES, and a node that isn't told
// for how long to wait for the answer stops asking when its asker does.
//
// Mutation: answer nil for an error, or wait on past the context.
func TestABrokerThatCannotBeAskedSaysNothing(t *testing.T) {
	t.Parallel()
	engineWith := func(member *fakeMember, streams *listedStreams) *Engine {
		return &Engine{id: "node-a", backends: &Backends{broker: member, streams: streams}}
	}
	member := &fakeMember{group: jetstream.MetaGroup{Peers: []jetstream.MetaPeer{{Name: "node-a", Self: true}}}}
	silent := errors.New("no answer")
	for name, tc := range map[string]struct {
		e    *Engine
		want error
	}{
		"the group":  {engineWith(&fakeMember{groupOK: jetstream.ErrMetaGroupDown}, &listedStreams{}), jetstream.ErrMetaGroupDown},
		"the copies": {engineWith(member, &listedStreams{fail: silent}), silent},
	} {
		if err := tc.e.brokerSpares(t.Context()); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), sparePause/2)
		defer cancel()
		began := time.Now()
		err := engineWith(member, &listedStreams{readings: [][]jsapi.Stream{{{Name: "A", Unanswered: true}}}}).brokerSpares(ctx)
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(began) != sparePause/2 {
			t.Errorf("after %v: %v, want the asker's own end", time.Since(began), err)
		}
	})
}
