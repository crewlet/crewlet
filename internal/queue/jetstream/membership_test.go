package jetstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/raftpeer"
)

// EVERY ANSWER TO A REMOVAL MEANS WHAT IT SAYS ON THE FIRST ASK, and two mean
// something else from the second on, which may be about a lost earlier answer:
// "in flight" is then this call's own proposal and is waited out; "not a
// member", for a server counted before asking, is this call's own commit once
// this member no longer counts it. A server nobody counted (a typo) is never
// reported removed however many asks it took.
func TestEachAnswerToARemovalIsReadByWhichAskItCouldBeAbout(t *testing.T) {
	t.Parallel()
	answer := func(apiErr *server.ApiError, success bool) []byte {
		b, err := json.Marshal(server.JSApiMetaServerRemoveResponse{
			ApiResponse: server.ApiResponse{Error: apiErr}, Success: success})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var (
		committed = answer(nil, true)
		notMember = answer(server.NewJSClusterServerNotMemberError(), false)
		inFlight  = answer(server.NewJSClusterServerMemberChangeInflightError(), false)
		refused   = answer(server.NewJSClusterRequiredError(), false)
		silent    = answer(nil, false)
		viewFails = errors.New("no view")
	)
	for _, tc := range []struct {
		name    string
		data    []byte
		asks    int
		listed  bool
		counted func() (bool, error)
		settled bool
		want    error // nil is a committed removal
		wantAny bool  // an error that is none of the sentinels
	}{
		{name: "committed", data: committed, asks: 1, listed: true, settled: true},
		{name: "committed after an ask went unanswered", data: committed, asks: 3,
			listed: true, settled: true},
		{name: "not a member, first ask", data: notMember, asks: 1, listed: true,
			settled: true, want: ErrNotAMetaPeer},
		{name: "not a member, later ask, never counted", data: notMember, asks: 4,
			listed: false, settled: true, want: ErrNotAMetaPeer},
		{name: "not a member, later ask, no longer counted", data: notMember, asks: 2,
			listed: true, counted: func() (bool, error) { return false, nil }, settled: true},
		{name: "not a member, later ask, still counted", data: notMember, asks: 2,
			listed: true, counted: func() (bool, error) { return true, nil },
			settled: false, want: ErrNotAMetaPeer},
		{name: "not a member, later ask, view unreadable", data: notMember, asks: 2,
			listed: true, counted: func() (bool, error) { return false, viewFails },
			settled: true, want: ErrRemovalUnconfirmed},
		{name: "in flight, first ask", data: inFlight, asks: 1, listed: true,
			settled: true, want: ErrMembershipChanging},
		{name: "in flight, later ask", data: inFlight, asks: 2, listed: true,
			settled: false, want: ErrMembershipChanging},
		{name: "another refusal", data: refused, asks: 2, listed: true, settled: true,
			wantAny: true},
		{name: "an answer that claims nothing", data: silent, asks: 1, listed: true,
			settled: true, wantAny: true},
		{name: "an unreadable answer", data: []byte("{"), asks: 1, listed: true,
			settled: true, wantAny: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			counted := tc.counted
			if counted == nil {
				counted = func() (bool, error) {
					t.Error("read this member's view for an answer that does not turn on it")
					return true, nil
				}
			}
			settled, why := judgeRemoval("gone", tc.data, removalAsked{
				asks: tc.asks, listed: tc.listed, counted: counted})
			if settled != tc.settled {
				t.Errorf("settled %v, want %v (%v)", settled, tc.settled, why)
			}
			switch {
			case tc.wantAny:
				if why == nil || errors.Is(why, ErrNotAMetaPeer) ||
					errors.Is(why, ErrMembershipChanging) {
					t.Errorf("answered %v, want a refusal of its own", why)
				}
			case tc.want == nil:
				if why != nil {
					t.Errorf("answered %v, want a committed removal", why)
				}
			case !errors.Is(why, tc.want):
				t.Errorf("answered %v, want %v", why, tc.want)
			}
		})
	}
}

// A COMMITTED REMOVAL IS REPORTED ONLY ONCE THIS MEMBER'S OWN VIEW HAS DROPPED
// THE VOTER, because the group a removal reports is read from that view next.
// No cluster stages that lag on demand, so the wait is held against a view
// that lags by construction. A view that never catches up is reported as a
// member behind its own group, never as a removal it has not seen.
func TestARemovalWaitsForThisMembersOwnViewToDropTheVoter(t *testing.T) {
	t.Parallel()
	gone := raftpeer.IDOf("gone")
	var reads atomic.Int32
	lagging := func() (MetaGroup, error) {
		g := MetaGroup{Cluster: "c", Peers: []MetaPeer{
			{Name: "a", Peer: raftpeer.IDOf("a")}, {Name: "b", Peer: raftpeer.IDOf("b")}}}
		if reads.Add(1) <= 3 {
			// NAMELESS, as after a restart: the wait follows the id.
			g.Peers = append(g.Peers, MetaPeer{Peer: gone})
		}
		return g, nil
	}
	if err := awaitApplied(t.Context(), lagging, gone); err != nil {
		t.Fatalf("a view that caught up answered %v", err)
	}
	if n := reads.Load(); n != 4 {
		t.Fatalf("returned after %d reads of the view, want the first read that no "+
			"longer counts the voter (4)", n)
	}

	behind := func() (MetaGroup, error) {
		return MetaGroup{Peers: []MetaPeer{{Peer: gone}}}, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*appliedPoll)
	defer cancel()
	err := awaitApplied(ctx, behind, gone)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "behind its own group") {
		t.Fatalf("a view that never caught up answered %v", err)
	}

	// AN UNREADABLE VIEW AFTER THE COMMIT IS AN UNCONFIRMED REMOVAL, never
	// a group that is down: the asker moves on to another member on that.
	unreadable := fmt.Errorf("%w: off", ErrMetaGroupDown)
	if err := awaitApplied(t.Context(), func() (MetaGroup, error) {
		return MetaGroup{}, unreadable
	}, gone); !errors.Is(err, ErrRemovalUnconfirmed) {
		t.Fatalf("an unreadable view answered %v", err)
	}
}

// A GROUP DECIDES WITHOUT A MEMBER WHILE THE OTHERS THAT RUN ARE MORE THAN HALF OF ALL IT COUNTS, that one among them. Without one that it
// doesn't count it does whatever it did before. Another that may be about to go is counted as one of all, and not as one that runs.
//
// Mutations: count half as enough; count who is away, or who may go too; count the one that goes; leave it out of what the half is of.
func TestWhomAGroupDecidesWithout(t *testing.T) {
	t.Parallel()
	const goes = "node-goes"
	for name, tc := range map[string]struct {
		run, away int
		goToo     []string
		uncounted bool
		does      bool
	}{
		"both others run":               {run: 2, does: true},
		"one of two others runs":        {run: 1, away: 1},
		"its only other runs":           {run: 1},
		"two of three others run":       {run: 2, away: 1},
		"all three others run":          {run: 3, does: true},
		"three of four others run":      {run: 3, away: 1, does: true},
		"it is the only one":            {},
		"it isn't counted, and few run": {run: 1, away: 2, uncounted: true, does: true},
		"one of two others may go too":  {run: 2, goToo: []string{"node-1"}},
		"one of three others may":       {run: 3, goToo: []string{"node-1"}},
		"one of four others may":        {run: 4, goToo: []string{"node-1"}, does: true},
		"two of four others may":        {run: 4, goToo: []string{"node-0", "node-3"}},
		"the one that is away may":      {run: 3, away: 1, goToo: []string{"node-3"}, does: true},
	} {
		var g MetaGroup
		if !tc.uncounted {
			g.Peers = append(g.Peers, MetaPeer{Name: goes, Peer: raftpeer.IDOf(goes), Self: true})
		}
		for i := range tc.run + tc.away {
			name := fmt.Sprintf("node-%d", i)
			g.Peers = append(g.Peers, MetaPeer{Name: name, Peer: raftpeer.IDOf(name), Offline: i >= tc.run})
		}
		besides := make([]string, len(tc.goToo))
		for i, name := range tc.goToo {
			besides[i] = raftpeer.IDOf(name)
		}
		if does := g.DecidesWithout(raftpeer.IDOf(goes), besides...); does != tc.does {
			t.Errorf("%s: it decides without it: %v, want %v", name, does, tc.does)
		}
	}
	if !(MetaGroup{}).DecidesWithout(raftpeer.IDOf(goes)) {
		t.Error("a broker that is in no group needs somebody")
	}
}

// THE GROUP COUNTS THIS MEMBER ONLY WHILE IT DOES, AND NAMES NOBODY IT CANNOT:
// with a leader, the member is a voter exactly while the peers beside it fall
// one short of the group's size; leaderless, it is listed like any other. A
// peer under the server's placeholder name is reported nameless, by its id,
// never as a node called "Server name unknown at this time".
func TestTheGroupCountsThisMemberOnlyWhileItDoes(t *testing.T) {
	t.Parallel()
	self, b, c := "node-a", "node-b", "node-c"
	peer := func(name string, current bool) *server.PeerInfo {
		return &server.PeerInfo{Name: name, Peer: raftpeer.IDOf(name), Current: current}
	}
	unknownC := &server.PeerInfo{Peer: raftpeer.IDOf(c), Offline: true,
		Name: "Server name unknown at this time (peerID: " + raftpeer.IDOf(c) + ")"}
	for _, tc := range []struct {
		name string
		meta server.MetaClusterInfo
		want []string // name@leader-mark per voter, sorted as reported
		self bool
	}{
		{name: "a follower, counted",
			meta: server.MetaClusterInfo{Leader: b, Peer: raftpeer.IDOf(b), Size: 3,
				Replicas: []*server.PeerInfo{peer(b, true), peer(c, true)}},
			want: []string{"node-a", "node-b*", "node-c"}, self: true},
		{name: "the leader, counted",
			meta: server.MetaClusterInfo{Leader: self, Peer: raftpeer.IDOf(self), Size: 3,
				Replicas: []*server.PeerInfo{peer(b, true), peer(c, true)}},
			want: []string{"node-a*", "node-b", "node-c"}, self: true},
		{name: "removed while it still answers",
			meta: server.MetaClusterInfo{Leader: b, Peer: raftpeer.IDOf(b), Size: 2,
				Replicas: []*server.PeerInfo{peer(b, true), peer(c, true)}},
			want: []string{"node-b*", "node-c"}},
		{name: "leaderless, listing itself",
			meta: server.MetaClusterInfo{Size: 3,
				Replicas: []*server.PeerInfo{peer(self, true), peer(b, false), peer(c, false)}},
			want: []string{"node-a", "node-b", "node-c"}, self: true},
		{name: "leaderless, removed",
			meta: server.MetaClusterInfo{Size: 2,
				Replicas: []*server.PeerInfo{peer(b, false), peer(c, false)}},
			want: []string{"node-b", "node-c"}},
		{name: "a voter nobody has heard from since a restart",
			meta: server.MetaClusterInfo{Leader: b, Peer: raftpeer.IDOf(b), Size: 3,
				Replicas: []*server.PeerInfo{peer(b, true), unknownC}},
			want: []string{"@" + raftpeer.IDOf(c), "node-a", "node-b*"}, self: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group := metaGroupOf(&tc.meta, self, raftpeer.IDOf(self))
			var got []string
			var selfSeen bool
			for _, p := range group.Peers {
				label := p.Name
				if label == "" {
					label = "@" + p.Peer
				}
				if p.Leader {
					label += "*"
				}
				got = append(got, label)
				if p.Self {
					selfSeen = true
					if p.Peer != raftpeer.IDOf(self) || !p.Current {
						t.Errorf("this member is reported as %+v", p)
					}
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("voters %v, want %v", got, tc.want)
			}
			if selfSeen != tc.self {
				t.Errorf("this member reported as a voter: %v, want %v", selfSeen, tc.self)
			}
			if group.Counts(raftpeer.IDOf(self)) != tc.self {
				t.Errorf("Counts(self) = %v, want %v", !tc.self, tc.self)
			}
		})
	}
}

// THE RESEND IS THE HEARTBEAT THAT ANNOUNCES A NEW LEADER, and the view is read
// at least ten times a heartbeat: a removal across an election is answered
// within a heartbeat of it, and a committed one costs at most a tenth more.
func TestTheRemovalCadenceFollowsTheRaftHeartbeat(t *testing.T) {
	t.Parallel()
	if removeResend != time.Second {
		t.Errorf("removeResend is %v: nats-server's raft heartbeat is one second", removeResend)
	}
	if appliedPoll <= 0 || appliedPoll > removeResend/10 {
		t.Errorf("appliedPoll is %v, want at most a tenth of the resend (%v)", appliedPoll, removeResend)
	}
}

// ONLY THE LEADER SAYS WHEN IT LAST HEARD A VOTER, since the voters answer nobody else: what another member still has of it is from before
// that one led, or nothing. Nor can a leader that hasn't heard it since it leads, which the server reports as 0: that would read as heard just now.
//
// Mutations: take every member's word; take no member's; take the server's 0 for a time.
func TestOnlyTheLeaderSaysWhenAVoterWasHeard(t *testing.T) {
	t.Parallel()
	const self, other, gone = "node-a", "node-b", "node-c"
	for name, tc := range map[string]struct {
		leader string
		active time.Duration
		knows  bool
	}{
		"the leader":                         {self, 9 * time.Minute, true},
		"the leader, which hasn't heard it":  {self, 0, false},
		"a follower":                         {other, 9 * time.Minute, false},
		"a follower that never heard it":     {other, 0, false},
		"a member of a group without leader": {"", 9 * time.Minute, false},
	} {
		meta := server.MetaClusterInfo{Leader: tc.leader, Size: 3, Replicas: []*server.PeerInfo{
			{Name: other, Peer: raftpeer.IDOf(other), Current: true},
			{Name: gone, Peer: raftpeer.IDOf(gone), Offline: true, Active: tc.active}}}
		if tc.leader != "" {
			meta.Peer = raftpeer.IDOf(tc.leader)
		}
		peers := metaGroupOf(&meta, self, raftpeer.IDOf(self)).Peers
		i := slices.IndexFunc(peers, func(p MetaPeer) bool { return p.Name == gone })
		if i < 0 || !peers[i].Offline || (peers[i].Active != nil) != tc.knows || tc.knows && *peers[i].Active != tc.active {
			t.Errorf("%s tells of %s as %+v, want a time of it: %v", name, gone, peers, tc.knows)
		}
	}
}
