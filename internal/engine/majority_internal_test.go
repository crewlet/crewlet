package engine

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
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
	// refused is whether a member whose list of streams stopped refuses the listing.
	refused bool
}

func (l *listedStreams) StreamsNamed(ctx context.Context, names []string, visit func(jsapi.Stream) error) error {
	return (&listedStreams{readings: l.readings, fail: l.fail}).Streams(ctx, func(s jsapi.Stream) error {
		if !slices.Contains(names, s.Name) {
			return nil
		}
		return visit(s)
	})
}

func (l *listedStreams) Streams(_ context.Context, visit func(jsapi.Stream) error) error {
	at := min(l.read, len(l.readings)-1)
	l.read++
	if l.fail != nil {
		return l.fail
	}
	if l.refused {
		return server.NewJSClusterNotAvailError()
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
// Without a majority of the list's voters nobody could say how the copies stand, and nobody is
// asked.
//
// Mutation: ask for half the others, or count a copy that is behind, or judge a copy
// this node doesn't hold; or wait for every copy that is missing, or for none.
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
	twoDown := voters("node-b", "node-a", "node-b", "node-c")
	twoDown.Peers[2].Offline = true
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
			[][]jsapi.Stream{{ofTwo}}, "", 0},
		"two of three down": {twoDown, nil, nil, `"node-b" and "node-c" aren't running`, 0},
		"a copy being made anew": {three, nil,
			[][]jsapi.Stream{{of(3, true, kept("A", "node-a", up("node-b"))), of(3, true, kept("B", "node-b", up("node-a")))}},
			`a copy of 2 streams is still being made`, 3},
		"a copy made anew by now": {three, nil,
			[][]jsapi.Stream{{of(3, true, kept("A", "node-a", up("node-b")))},
				{kept("A", "node-a", up("node-b"), up("node-c"))}}, "", 2},
		"a copy on its way to a member that is named": {three, nil,
			[][]jsapi.Stream{{of(3, true, kept("A", "node-a", up("node-b"), behind("node-c")))}},
			`"node-c" is still catching up on 1 stream`, 3},
		"a copy being made for others": {three, nil,
			[][]jsapi.Stream{{of(3, true, kept("A", "node-b", up("node-c")))}}, "", 1},
		"a fifth copy being made": {three, nil,
			[][]jsapi.Stream{{of(5, true, kept("A", "node-a", up("node-b"), up("node-c"), up("node-d")))}}, "", 1},
		"a copy gone for good": {three, nil,
			[][]jsapi.Stream{{of(3, false, kept("A", "node-a", up("node-b")))}}, "", 1},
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
				_, err := e.brokerSpares(t.Context())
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

// comparedQueue is an embedded broker's queue that says what the others' copies lack, and
// what its own server no longer writes.
type comparedQueue struct {
	queue.EventQueue
	lacking map[string][]string
	// still is who no longer writes which stream.
	still  map[string][]string
	silent []string
	// unlisted is who no longer writes the list of streams, and first whose store is to be
	// copied before it starts.
	unlisted, first []string
	// holds is the streams this node holds a copy of.
	holds   []string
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
	copies := map[string]int{}
	for _, stream := range slices.Concat(q.holds, slices.Collect(maps.Keys(q.still))) {
		copies[stream] = 3
	}
	return shortcopy.Others{Lacking: q.lacking, Stopped: q.still, Copies: copies, Unlisted: q.unlisted, CopyFirst: q.first, Silent: q.silent}, q.fail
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
// What this node no longer writes keeps it from nothing: only its own start mends that.
//
// ONE THAT ANOTHER NO LONGER WRITES IS NONE OF A MAJORITY, and that node is restarted first. A
// node that has such a copy itself doesn't wait for it, or the two would wait for each other. So
// it is whether the leader calls that copy level still or, from the next write on, behind.
//
// Mutation: count such a copy, or hold a node that has one itself for another's; take a silent
// member for whole, or wait for one that is down; count a stream this node no longer writes, or
// a majority it is no part of; or let what stopped with a consumer excuse its stream.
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
	// Each led here and level at every other, by the leader's word.
	level := func(name string, others ...string) jsapi.Stream {
		s := jsapi.Stream{Name: name, Replicas: len(others) + 1, Leader: "node-a"}
		for _, node := range others {
			s.Peers = append(s.Peers, jsapi.StreamPeer{Node: node, ID: raftpeer.IDOf(node), Current: true})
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
	unheard := jsapi.Stream{Name: "T", Unanswered: true}
	ledThere := jsapi.Stream{Name: "T", Replicas: 3, Leader: "node-b", Peers: []jsapi.StreamPeer{
		{Node: "node-a", ID: raftpeer.IDOf("node-a"), Current: true}, {Node: "node-c", ID: raftpeer.IDOf("node-c"), Current: true}}}
	moving := level("M", "node-b")
	moving.Replicas, moving.Moving = 3, true
	three := []string{"node-a", "node-b", "node-c"}
	ledByThird := jsapi.Stream{Name: "U", Replicas: 3, Leader: "node-c", Peers: []jsapi.StreamPeer{
		{Node: "node-a", ID: raftpeer.IDOf("node-a"), Current: true}, {Node: "node-b", ID: raftpeer.IDOf("node-b")}}}
	const listGone = ` no longer writes its list of streams and has to be restarted first`
	for name, tc := range map[string]struct {
		queue   comparedQueue
		streams []jsapi.Stream
		down    []string
		// members are the fleet's, five where it is empty.
		members []string
		// waits is what the node waits for, and fails what keeps that from being known;
		// with neither it may go.
		waits, fails string
		// lone are the streams that it leaves without a majority of written copies.
		lone []string
	}{
		"nobody's lacks any": {},
		"one, of one stream": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}}},
			waits: `the copy of 1 stream on "node-c" lacks messages`},
		"one, of three": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}, "B": {"node-c"}, "D": {"node-c"}}},
			waits: `the copies of 3 streams on "node-c" lack messages`},
		"two, of one stream": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-b", "node-c"}}},
			waits: `the copies of 1 stream on "node-b" and "node-c" lack messages`},
		"one beside a member that is down": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}}, silent: []string{"node-e"}},
			streams: []jsapi.Stream{atRisk}, down: []string{"node-e"},
			waits: `"node-e" isn't running and the copy of 1 stream on "node-c" lacks messages`},
		"one that is down says nothing":       {queue: comparedQueue{silent: []string{"node-e"}}, down: []string{"node-e"}},
		"one that was taken out says nothing": {queue: comparedQueue{silent: []string{"node-z"}}},
		"one that runs says nothing": {queue: comparedQueue{silent: []string{"node-c"}},
			fails: `"node-c" didn't say what the copies there hold`},
		"one that runs says nothing, and only its peer id is told": {queue: comparedQueue{silent: []string{raftpeer.IDOf("node-c")}},
			fails: raftpeer.IDOf("node-c") + `" didn't say what the copies there hold`},
		"one says nothing and another lacks some": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-b"}}, silent: []string{"node-c"}},
			waits: `the copy of 1 stream on "node-b" lacks messages`},
		"no comparison": {queue: comparedQueue{fail: unread}, fails: unread.Error()},

		"one no longer written, of three": {queue: comparedQueue{still: map[string][]string{"T": {"node-b"}}}, streams: []jsapi.Stream{ofThree},
			waits: `"node-b" no longer writes its copy of 1 stream and has to be restarted first`},
		"one no longer written, and only its peer id is told": {queue: comparedQueue{still: map[string][]string{"T": {raftpeer.IDOf("node-b")}}},
			streams: []jsapi.Stream{ofThree}, waits: `"node-b" no longer writes its copy of 1 stream and has to be restarted first`},
		"two no longer written": {queue: comparedQueue{still: map[string][]string{"T": {"node-b", "node-c"}}}, streams: []jsapi.Stream{ledByNone},
			waits: `"node-b" and "node-c" no longer write their copies of 1 stream and have to be restarted first`},
		"two no longer written of a stream that says nothing": {queue: comparedQueue{still: map[string][]string{"T": {"node-b", "node-c"}}},
			streams: []jsapi.Stream{unheard}, waits: `"node-b" and "node-c" no longer write their copies of 1 stream and have to be restarted first`},
		"one no longer written by the member that leads": {queue: comparedQueue{still: map[string][]string{"T": {"node-b"}}}, streams: []jsapi.Stream{ledThere},
			waits: `"node-b" no longer writes its copy of 1 stream and has to be restarted first`},
		"one no longer written by the member that leads, and only its peer id is told": {queue: comparedQueue{still: map[string][]string{
			"T": {raftpeer.IDOf("node-b")}}}, streams: []jsapi.Stream{ledThere},
			waits: `"node-b" no longer writes its copy of 1 stream and has to be restarted first`},
		"one no longer written, of five that nobody leads": {queue: comparedQueue{still: map[string][]string{"F": {"node-b"}}},
			streams: []jsapi.Stream{fiveUnled}, waits: `1 stream didn't say how the copies stand`},
		"one that may hold the only whole copy": {queue: comparedQueue{still: map[string][]string{"T": {"node-b"}}, first: []string{"node-b"}},
			streams: []jsapi.Stream{ofThree}, waits: `"node-b" no longer writes its copy of 1 stream and has to be restarted first ` +
				`(copy the stream.store_dir of "node-b" while it is stopped, since it may hold the only whole copy of a stream)`},

		// One whose list of streams stopped goes before all: one with a stopped copy waits for it
		// too, and itself it waits only for a node that is down or behind.
		"a list of streams no longer written": {queue: comparedQueue{still: map[string][]string{"T": {"node-b"}}, unlisted: []string{"node-b"}},
			streams: []jsapi.Stream{ofThree}, waits: `"node-b"` + listGone},
		"a list no longer written by one of three that holds nothing": {queue: comparedQueue{unlisted: []string{"node-b"}}, members: three,
			waits: `"node-b"` + listGone},
		"a list no longer written by one of five that holds nothing": {queue: comparedQueue{unlisted: []string{"node-b"}},
			waits: `"node-b"` + listGone},
		"a list no longer written, and only its peer id is told": {queue: comparedQueue{unlisted: []string{raftpeer.IDOf("node-b")}},
			waits: `"node-b"` + listGone},
		"a list no longer written by one of five, beside one that is down": {down: []string{"node-e"}, queue: comparedQueue{unlisted: []string{"node-b"}},
			waits: `"node-e" isn't running and "node-b"` + listGone},
		"a list no longer written, beside one that is down": {members: three, down: []string{"node-c"}, queue: comparedQueue{unlisted: []string{"node-b"}},
			waits: `"node-c" isn't running and "node-b"` + listGone},
		"a list no longer written by one that is down by now": {members: three, down: []string{"node-b"}, queue: comparedQueue{unlisted: []string{"node-b"}},
			waits: `"node-b" isn't running`},
		"a list no longer written, by one that may hold the only whole copy": {members: three,
			queue:   comparedQueue{still: map[string][]string{"T": {"node-b"}}, unlisted: []string{"node-b"}, first: []string{"node-b"}},
			streams: []jsapi.Stream{ofThree}, waits: `"node-b"` + listGone +
				` (copy the stream.store_dir of "node-b" while it is stopped, since it may hold the only whole copy of a stream)`},
		"a list there, and a copy of another": {members: three,
			queue: comparedQueue{still: map[string][]string{"T": {"node-b", "node-c"}}, unlisted: []string{"node-c"}}, streams: []jsapi.Stream{unheard},
			waits: `"node-c"` + listGone},
		"a list there, and a copy here": {members: three, queue: comparedQueue{still: map[string][]string{"T": {"node-b"}}, unlisted: []string{"node-b"},
			stopped: stop(stoppedwrites.Stream, "OTHER")}, streams: []jsapi.Stream{ofThree}, waits: `"node-b"` + listGone},
		"two lists no longer written of three": {members: three, queue: comparedQueue{unlisted: []string{"node-b", "node-c"}},
			waits: `"node-b" and "node-c" no longer write their lists of streams and have to be restarted first`},
		"a list there, and the one here": {members: three, queue: comparedQueue{still: map[string][]string{"T": {"node-b"}}, unlisted: []string{"node-b"},
			stopped: stop(stoppedwrites.Metadata, "")}},
		"a list there, and the one here, beside one that is down": {members: three, down: []string{"node-c"},
			queue: comparedQueue{unlisted: []string{"node-b"}, stopped: stop(stoppedwrites.Metadata, "")}, waits: `"node-c" isn't running`},
		"the list here, and a copy of another that its leader calls behind": {members: three, queue: comparedQueue{
			still: map[string][]string{"U": {"node-b"}}, stopped: stop(stoppedwrites.Metadata, "")}, streams: []jsapi.Stream{ledByThird}, lone: []string{"U"}},
		"the list here, and a stream that takes no writes": {members: three, queue: comparedQueue{stopped: stop(stoppedwrites.Metadata, "")},
			streams: []jsapi.Stream{ledByNone, {Name: "A", Unanswered: true}}},
		"the list here, and a copy that may wait for its member": {members: three, queue: comparedQueue{stopped: stop(stoppedwrites.Metadata, "")},
			streams: []jsapi.Stream{moving}},
		"the list here, and a majority short of a copy that takes writes": {queue: comparedQueue{stopped: stop(stoppedwrites.Metadata, "")},
			streams: []jsapi.Stream{atRisk}, down: []string{"node-e"}, waits: `"node-e" isn't running`},
		"one no longer written, of five": {queue: comparedQueue{still: map[string][]string{"F": {"node-b"}}}, streams: []jsapi.Stream{ofFive}},
		"one no longer written beside one that is down": {queue: comparedQueue{still: map[string][]string{"F": {"node-b"}}}, streams: []jsapi.Stream{fifthDown},
			down: []string{"node-e"}, waits: `"node-e" isn't running and "node-b" no longer writes its copy of 1 stream and has to be restarted first`},
		"one no longer written of a stream that isn't held here": {queue: comparedQueue{still: map[string][]string{"U": {"node-b"}}},
			streams: []jsapi.Stream{elsewhere}},
		"one no longer written there, and one here": {queue: comparedQueue{still: map[string][]string{"T": {"node-b"}, "F": {"node-b"}},
			stopped: stop(stoppedwrites.Stream, "OTHER")}, streams: []jsapi.Stream{ofThree, ofFive}, lone: []string{"T"}},
		"one no longer written there, and the list of streams here": {queue: comparedQueue{still: map[string][]string{"T": {"node-b"}},
			stopped: stop(stoppedwrites.Metadata, "")}, streams: []jsapi.Stream{ofThree}, lone: []string{"T"}},
		"the same one no longer written there and here": {queue: comparedQueue{still: map[string][]string{"T": {"node-b"}},
			stopped: stop(stoppedwrites.Stream, "T")}, streams: []jsapi.Stream{ofThree}},
		"one no longer written there, and one here, beside one that is down": {queue: comparedQueue{still: map[string][]string{"F": {"node-b"}},
			stopped: stop(stoppedwrites.Stream, "OTHER")}, streams: []jsapi.Stream{twoDown}, down: []string{"node-d", "node-e"},
			waits: `"node-d" and "node-e" aren't running`},
		"one no longer written there, and a consumer here": {queue: comparedQueue{still: map[string][]string{"T": {"node-b"}},
			stopped: stop(stoppedwrites.Consumer, "OTHER")}, streams: []jsapi.Stream{ofThree},
			waits: `"node-b" no longer writes its copy of 1 stream and has to be restarted first`},
		"of a stream no longer written here": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}},
			stopped: stop(stoppedwrites.Stream, "A")}},
		"of that one and another": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}, "B": {"node-b"}},
			stopped: stop(stoppedwrites.Stream, "A")}, waits: `the copy of 1 stream on "node-b" lacks messages`},
		"of a stream only a consumer of which is no longer written": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}},
			stopped: stop(stoppedwrites.Consumer, "A")}, waits: `the copy of 1 stream on "node-c" lacks messages`},
		"a majority short of a copy no longer written here": {queue: comparedQueue{stopped: stop(stoppedwrites.Stream, "C")},
			streams: []jsapi.Stream{atRisk}, down: []string{"node-e"}},
		"the metadata group short of the copy no longer written here": {
			queue: comparedQueue{stopped: stop(stoppedwrites.Metadata, "")}, down: []string{"node-c", "node-d", "node-e"},
			waits: `"node-c", "node-d" and "node-e" aren't running`},
		"no copy written here": {queue: comparedQueue{lacking: map[string][]string{"A": {"node-c"}}, fail: unread,
			stopped: stop(stoppedwrites.Broker, "")}, streams: []jsapi.Stream{atRisk}, down: []string{"node-c", "node-d", "node-e"}},
	} {
		judged := func(t *testing.T, streams []jsapi.Stream) {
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
			for _, s := range streams {
				q.holds = append(q.holds, s.Name)
			}
			listed := &listedStreams{readings: [][]jsapi.Stream{streams}, refused: slices.ContainsFunc(q.unlisted, func(node string) bool { return !slices.Contains(tc.down, node) }) ||
				slices.ContainsFunc(q.stopped, func(s stoppedwrites.Stop) bool { return s.Scope == stoppedwrites.Metadata })}
			e := &Engine{id: "node-a", backends: &Backends{Queue: &q, broker: &fakeMember{group: group}, streams: listed}}
			lone, err := e.brokerSpares(t.Context())
			if !slices.Equal(lone, tc.lone) {
				t.Errorf("says that %q take no writes without the node, want %q", lone, tc.lone)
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
			if stopped := name == "no copy written here"; stopped != (q.asked+listed.read == 0) {
				t.Errorf("the others were asked %d times and the streams read %d", q.asked, listed.read)
			}
		}
		t.Run(name, func(t *testing.T) { judged(t, tc.streams) })
		if tc.queue.still != nil {
			t.Run(name+", and behind", func(t *testing.T) { judged(t, leftBehind(tc.streams, tc.queue.still)) })
		}
	}
}

// leftBehind is streams with each copy that its member no longer writes called behind.
func leftBehind(streams []jsapi.Stream, still map[string][]string) []jsapi.Stream {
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

// WHO GOES DOWN WHILE THE COPIES ARE COMPARED IS DOWN, and no majority is counted with it:
// the comparison takes seconds where a member doesn't answer.
//
// Mutation: read who is running before the copies are compared.
func TestAMemberThatGoesDownMeanwhileCountsAsDown(t *testing.T) {
	t.Parallel()
	member := &fakeMember{group: groupOf("node-a", "node-b", "node-c")}
	member.group.Peers[0].Self = true
	e := &Engine{id: "node-a", backends: &Backends{broker: member, streams: &listedStreams{},
		Queue: &comparedQueue{silent: []string{"node-c"}, during: func() { member.group.Peers[2].Offline = true }}}}
	_, err := e.brokerSpares(t.Context())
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
		if _, err := tc.e.brokerSpares(t.Context()); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), sparePause/2)
		defer cancel()
		began := time.Now()
		_, err := engineWith(member, &listedStreams{readings: [][]jsapi.Stream{{{Name: "A", Unanswered: true}}}}).brokerSpares(ctx)
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(began) != sparePause/2 {
			t.Errorf("after %v: %v, want the asker's own end", time.Since(began), err)
		}
	})
}
