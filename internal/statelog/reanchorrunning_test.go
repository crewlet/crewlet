package statelog_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// A REANCHOR NEVER GOES PAST A NODE THAT STILL RUNS OR COMES BACK, whatever the flags and whichever way that
// one is further: the refusal says how the fleet sees it. One that is gone stops nobody, and where nobody can
// tell, the question before the force flag says so.
//
// Mutations: ask about peers that re-anchored alone; count a node that is only away as gone; leave out that
// nobody could tell.
func TestAReanchorNeverGoesPastARunningNode(t *testing.T) {
	t.Parallel()
	live, drained := statelog.NodeSeen{Live: true}, statelog.NodeSeen{Away: "is drained"}
	further := func(in *statelog.ReanchorInputs) {
		in.Highest = 9_500
		in.Ahead = []statelog.AheadPeer{{GivenUp: statelog.GivenUp{Node: "node-b", Generation: 1, Seq: 9_500}}}
	}
	trimmed := func(in *statelog.ReanchorInputs) {
		in.KeyedTo, in.Generation, in.Position, in.Highest = time.Time{}, 0, 0, 0 // an empty database
		in.FirstSeq, in.LastSeq = 9_100, 9_600
		in.OnLog = []statelog.GivenUp{{Node: "node-b", Seq: 9_500}, {Node: "node-c"}}
	}
	for name, tc := range map[string]struct {
		is    func(*statelog.ReanchorInputs)
		seen  statelog.NodeSeen
		says  string
		keeps bool // whether this node takes that one's snapshot by itself
	}{
		"it holds what the log lost":      {is: further, seen: live, says: "node-b is running"},
		"it holds what the log lost, off": {is: further, seen: drained, says: "node-b is drained, so it still runs or comes back"},
		"it read what a trim took":        {is: trimmed, seen: live, says: "node-b is running", keeps: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := reanchorInputs()
			if tc.is(&in); !slices.Equal(in.Passes(), []string{"node-b"}) {
				t.Fatalf("it goes past %v, want node-b alone", in.Passes())
			}
			flags := confirmed()
			flags.Force, flags.Discard = true, true
			if _, err := statelog.PermitReanchor(in, flags); err != nil {
				t.Fatalf("past a node that is gone: %v, want permitted", err)
			}
			in.Running = []statelog.SeenPeer{{Node: "node-b", NodeSeen: tc.seen}}
			_, err := statelog.PermitReanchor(in, flags)
			if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), tc.says) ||
				strings.Contains(err.Error(), `takes a snapshot of "node-b" by itself`) != tc.keeps {
				t.Errorf("past one that is not: %v, want it refused, saying %q", err, tc.says)
			}

			in.Running, in.RunningUnread = nil, errors.New("the store is away")
			if _, err := statelog.PermitReanchor(in, confirmed()); !tc.keeps && (err == nil ||
				!strings.Contains(err.Error(), `make sure yourself that "node-b" is stopped`)) {
				// An empty database below a trim is asked for the flag over the log's gates, after this.
				t.Errorf("where nobody can tell: %v, want that said before the flag is given", err)
			}
			if _, err := statelog.PermitReanchor(in, flags); err != nil {
				t.Errorf("the flag decides that: %v, want permitted", err)
			}
		})
	}
}

// THE NODE THAT OPENED THE GENERATION A RUNNING PEER IS STOPPED AT GOES ON, though its database is empty since and that
// peer holds more. No flag takes the peer's rows past that generation, so its own answer sends here: sent there from here,
// nobody would go on. Where it opened none, the peer goes on.
//
// Mutation: go on with whoever holds more.
func TestTheOpenerGoesOnThoughAStoppedPeerHoldsMore(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		opened      uint32
		says, never string
	}{
		"it opened the next one": {opened: 1, says: `Go on with this node's, so stop "node-b"`, never: `run the verb on "node-b"`},
		"it opened none":         {says: `run the verb on "node-b"`, never: `Go on with this node's`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := reanchorInputs()
			in.KeyedTo, in.Generation, in.Position, in.Highest = time.Time{}, 0, 0, 0 // an empty database
			in.FirstSeq, in.LastSeq, in.OwnOpened = 9_100, 9_600, tc.opened
			peer := statelog.GivenUp{Node: "node-b", Seq: 9_500}
			in.OnLog = []statelog.GivenUp{peer}
			in.Peers = []statelog.PeerStanding{{GivenUp: peer, Live: true, Reads: true}}
			in.Running = []statelog.SeenPeer{{Node: "node-b", NodeSeen: statelog.NodeSeen{Live: true}}}
			flags := confirmed()
			flags.Force, flags.Discard = true, true
			_, err := statelog.PermitReanchor(in, flags)
			if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), tc.says) ||
				strings.Contains(err.Error(), tc.never) {
				t.Errorf("beside that peer: %v, want it refused, saying %q and not %q", err, tc.says, tc.never)
			}
		})
	}
}
