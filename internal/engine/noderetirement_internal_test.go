package engine

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// blindPresence is a lease store that cannot list the presence leases.
type blindPresence struct{ coord.Backend }

func (b blindPresence) ListLive(ctx context.Context, class coord.Class) ([]coord.Lease, error) {
	if class == coord.ClassNode {
		return nil, errors.New("coordination timed out")
	}
	return b.Backend.ListLive(ctx, class)
}

// ONLY A NODE THAT IS GONE IS RETIRED: the one asked, one with a live presence, one that is away and comes back, and one whose
// broker the others still hear each say what they are, in words for the person who asked, and a fleet that nobody could read
// retires nobody. One whose voter is offline, without a presence, is gone, and so is one that no broker knows; what is kept
// says who said so. Nothing that the node left goes with it, since it may be back.
//
// Mutations: judge by the presence alone, or without it; take a group that couldn't be read for one with nobody in it, or a
// listing that failed for an empty one; take an offline voter for a running one; keep it where it was refused; name nobody;
// take the admission back that its last process left.
func TestOnlyANodeThatIsGoneIsRetired(t *testing.T) {
	t.Parallel()
	drained := isAway("node-7", coord.AwayDrained)
	drained.Reason = coord.AwayDrain
	away := func(entry coord.NodeAway) func(*testing.T, *Engine, *coordmem.Fleet) {
		return func(t *testing.T, _ *Engine, fleet *coordmem.Fleet) { writesAway(t.Context(), t, fleet, entry) }
	}
	voter := func(offline bool) func(*testing.T, *Engine, *coordmem.Fleet) {
		return func(_ *testing.T, e *Engine, _ *coordmem.Fleet) {
			e.profile.Broker = placement.BrokerMember
			e.backends.broker = &fakeMember{group: jetstream.MetaGroup{Peers: []jetstream.MetaPeer{
				{Name: "node-00", Peer: raftpeer.IDOf("node-00"), Self: true, Current: true},
				{Name: "node-7", Peer: raftpeer.IDOf("node-7"), Current: !offline, Offline: offline}}}}
		}
	}
	for name, tc := range map[string]struct {
		// node is the one that is retired, node-7 where a case names none, and is what makes the fleet one that says so of it.
		node string
		is   func(*testing.T, *Engine, *coordmem.Fleet)
		// says is what it is refused with, and nothing where it is retired. fault is whether something couldn't be read.
		says  string
		fault bool
	}{
		"no id a node could have": {node: "node*", says: `"node*" is no id a node could run under`},
		"the node asked":          {node: "node-00", says: "node-00 is this node, which is running"},
		"one with a presence": {says: "node-7 is running (it holds a live presence lease)",
			is: func(t *testing.T, e *Engine, _ *coordmem.Fleet) {
				holdsPresence(t, e.backends.Coord, "node-7", "node-7:1")
			}},
		"one that was drained": {says: "node-7 is drained, and a node that is only away", is: away(drained)},
		"one that restarts":    {says: "node-7 is restarting, and a node that is only away", is: away(isAway("node-7", coord.AwayGone))},
		"one whose engine fails": {says: "node-7 can't run its engine, and a node that is only away",
			is: away(isAway("node-7", coord.AwayFailed))},
		// A MEMBER KILLED WITHOUT STOPPING stays a voter that the others hear until the broker's own sweep, minutes later:
		// it isn't said to run, and nobody is told to restart it.
		"one only its broker is heard of": {says: "broker still hears its broker as a member, so it may be starting. A member that died " +
			"without stopping is marked offline within 4 minutes: ask again then", is: voter(false)},
		"presences that can't be read": {fault: true, says: "couldn't read which nodes are running",
			is: func(_ *testing.T, e *Engine, _ *coordmem.Fleet) { e.backends.Coord = blindPresence{e.backends.Coord} }},
		"a group that can't be read": {fault: true, says: "couldn't read which nodes are running",
			is: func(_ *testing.T, e *Engine, _ *coordmem.Fleet) {
				e.profile.Broker, e.backends.broker = placement.BrokerMember, &fakeMember{groupOK: jetstream.ErrMetaGroupDown}
			}},
		"one whose broker is offline": {is: voter(true)},
		"one that nobody knows":       {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet := coordmem.NewFleet()
			e := nodeOn(fleet, "node-00", "1", statelog.ModeNormal, dataNode)
			e.backends.Coord = coordmem.New()
			if tc.is != nil {
				tc.is(t, e, fleet)
			}
			node := tc.node
			if node == "" {
				node = "node-7"
			}
			if err := fleet.PutAdmission(t.Context(), coord.Admission{NodeID: node, Incarnation: node + ":1"}); err != nil {
				t.Fatal(err)
			}
			_, err := e.RetireNode(t.Context(), node, signingJane)
			kept, readErr := fleet.NodeRetirements(t.Context())
			admitted, admittedErr := fleet.Admissions(t.Context())
			if err := errors.Join(readErr, admittedErr); err != nil {
				t.Fatal(err)
			}
			if len(admitted) != 1 {
				t.Errorf("the admissions left are %+v, want its own kept", admitted)
			}
			if tc.says == "" {
				if err != nil || len(kept) != 1 || kept[0].NodeID != node || kept[0].By != signingJane.Name || kept[0].ByKind != iam.ActorHuman ||
					kept[0].OperatorID != signingJane.OperatorID || kept[0].At.IsZero() {
					t.Errorf("retiring it ends with %v, and keeps %+v", err, kept)
				}
				return
			}
			if said, told := statelog.Tell(err); !told || !strings.Contains(said, tc.says) || strings.Contains(said, "engine:") ||
				strings.Contains(said, "Restart") || len(kept) != 0 {
				t.Errorf("it is told %q (%v), want %q, and keeps %+v", said, err, tc.says, kept)
			}
			if fault := errors.Unwrap(err); (fault != nil) != tc.fault {
				t.Errorf("%v stands on %v, want it to stand on a fault: %v", err, fault, tc.fault)
			}
		})
	}
}

// WHAT A RETIRED NODE'S LAST PROCESS WAS ADMITTED TO HOLDS NOTHING UP, AND COUNTS AGAIN AS SOON AS THE NODE IS HEARD OF, so that one that
// was only cut off, retired in error, can't store a file where nobody looks for it any more. It is heard of by its row, which a node
// that publishes writes for as long as it runs, by the admission of its next process, and by its presence, which one that comes back
// has before either.
//
// Mutations: count it although it is retired; go by the row alone, by the admission alone, or by the retirement whatever came since; pass
// over one that has a presence; take presences that can't be read for none.
func TestARetiredNodeMayPublishAgainOnceItIsHeardOf(t *testing.T) {
	t.Parallel()
	retired := func(t *testing.T, fleet *coordmem.Fleet) {
		t.Helper()
		if err := fleet.RetireNode(t.Context(), coord.NodeRetirement{NodeID: "node-7", By: ada.Name, ByKind: ada.Kind,
			OperatorID: ada.OperatorID, At: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		then func(*testing.T, *Engine, *coordmem.Fleet) error
		may  string // which nodes may publish, by commas
		says string // why nobody can tell
	}{
		"nobody retired it": {may: "node-7,node-8", then: func(*testing.T, *Engine, *coordmem.Fleet) error { return nil }},
		"it is gone":        {may: "node-8", then: func(t *testing.T, _ *Engine, fleet *coordmem.Fleet) error { retired(t, fleet); return nil }},
		"it writes its row": {may: "node-7,node-8", then: func(t *testing.T, _ *Engine, fleet *coordmem.Fleet) error {
			retired(t, fleet)
			fleet.JumpStoreClock(time.Second)
			return fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-7", At: time.Now().UTC()})
		}},
		"its next process admits itself": {may: "node-7,node-8", then: func(t *testing.T, _ *Engine, fleet *coordmem.Fleet) error {
			retired(t, fleet)
			fleet.JumpStoreClock(time.Second)
			return fleet.PutAdmission(t.Context(), coord.Admission{NodeID: "node-7", Incarnation: "node-7:2"})
		}},
		"it is back, and has written nothing yet": {may: "node-7,node-8", then: func(t *testing.T, e *Engine, fleet *coordmem.Fleet) error {
			retired(t, fleet)
			holdsPresence(t, e.backends.Coord, "node-7", "node-7:2")
			return nil
		}},
		"nobody can say whether it is back": {says: "coordination timed out", then: func(t *testing.T, e *Engine, fleet *coordmem.Fleet) error {
			retired(t, fleet)
			e.backends.Coord = blindPresence{e.backends.Coord}
			return nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet := coordmem.NewFleet()
			e := nodeOn(fleet, "node-00", "1", statelog.ModeMaintenance, dataNode)
			e.backends.Coord = coordmem.New()
			for _, node := range []string{"node-8", "node-7"} {
				if err := errors.Join(fleet.PutAdmission(t.Context(), coord.Admission{NodeID: node, Incarnation: node + ":1"}),
					fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: node, At: time.Now().UTC()})); err != nil {
					t.Fatal(err)
				}
			}
			fleet.JumpStoreClock(time.Second)
			if err := tc.then(t, e, fleet); err != nil {
				t.Fatal(err)
			}
			may, err := e.publishing(t.Context())
			if got := strings.Join(may, ","); got != tc.may || (err != nil) != (tc.says != "") || err != nil && !strings.Contains(err.Error(), tc.says) {
				t.Errorf("%q may publish (%v), want %q", got, err, tc.may)
			}
			held := cmp.Or(tc.says, "each holds an admission: "+words.And(strings.Split(tc.may, ","))+". ")
			if err := e.stillStoring(t.Context()); err == nil || !strings.Contains(err.Error(), held) {
				t.Errorf("the files' move is held up by %v, want %q", err, held)
			}
		})
	}
}

// A MEMBER WHOSE CLUSTER IS ONLY NAMED JUDGES AS A SOLO MEMBER: with no route
// port nats-server runs its broker standalone, so there is no group to read and
// no peer it could hide, and a node holding no presence is retired. Read as a
// group that is down, every judgement on it refused for good.
//
// Mutation: decide a member's group from its cluster's name, and the retirement
// is refused.
func TestAMemberWhoseClusterIsOnlyNamedJudgesAsASoloMember(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv, err := jetstream.StartServer(ctx, jetstream.Config{StoreDir: brokertest.TempDir(t),
		StoreMaxBytes: brokertest.StoreMaxBytes, ServerName: "node-00", ClusterName: "alone"})
	if err != nil {
		t.Fatalf("start the member: %v", err)
	}
	t.Cleanup(srv.Shutdown)
	e := nodeOn(coordmem.NewFleet(), "node-00", "boot-1", statelog.ModeNormal, dataNode)
	e.profile.Broker = placement.BrokerMember
	e.backends.broker = srv
	if _, err := e.RetireNode(ctx, "gone-x", signingJane); err != nil {
		t.Errorf("a solo member refused to retire a node holding no presence: %v", err)
	}
}
