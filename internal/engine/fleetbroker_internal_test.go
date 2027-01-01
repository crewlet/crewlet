package engine

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// twoClocks is how far two nodes' clocks may stand apart while neither raises
// clock_skew, each objstore.AssumedClockSkew off the fleet's: the allowance a
// channel must give them, held here apart from the channel's own constant.
const twoClocks = 2 * objstore.AssumedClockSkew

// brokerRing is the keyring every node of a broker case's fleet holds.
var brokerRing = recordseal.OneKey("k1", "the fleet broker cases' fleet key material")

// mustBrokerWire is a node's broker envelopes over ring.
func mustBrokerWire(t *testing.T, ring recordseal.Keyring) *brokerWire {
	t.Helper()
	wire, err := newBrokerWire(ring)
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

// fakeMember is a member's embedded broker as the fleet-broker surface asks it:
// a metadata group it reports, and the removals it was asked to commit.
type fakeMember struct {
	mu      sync.Mutex
	group   jetstream.MetaGroup
	groupOK error
	// leads is what the group's leader answers now, and nil has it be [ledBy] of group. Once a node has it, [fakeMember.ledAs] sets it.
	leads   func() (jetstream.MetaGroup, error)
	removed []string
	refuse  error
	// asksAgain has a removal asked for a second time, as where nobody answered the first ask.
	asksAgain bool
	// client is the loopback client listener this member names, "" for none.
	client string
	// stores is what it says that each member stores, and storesOK why it can't.
	stores   []shortcopy.Member
	storesOK error
}

func (f *fakeMember) ClientListener() string { return f.client }

func (f *fakeMember) MetaGroup() (jetstream.MetaGroup, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.group, f.groupOK
}

func (f *fakeMember) Heard(ctx context.Context) (jetstream.MetaGroup, error) {
	if end, ok := ctx.Value(endsOnce{}).(context.CancelFunc); ok {
		end()
	}
	f.mu.Lock()
	leads := f.leads
	f.mu.Unlock()
	if leads != nil {
		return leads()
	}
	group, err := f.MetaGroup()
	return ledBy(group), err
}

// endsOnce is where [endsOnceAsked] keeps the end of its context.
type endsOnce struct{}

// endsOnceAsked is a context for a wait for the group's leader that ends once that wait has asked a [fakeMember] for one. It is that wait's
// ask alone that ends it: one that an earlier wait gave up may be answered during it, and would end it before it asked anybody.
func endsOnceAsked(ctx context.Context) context.Context {
	ctx, cancel := context.WithCancel(ctx)
	return context.WithValue(ctx, endsOnce{}, cancel)
}

// ledAs has the group's leader answer as leads from here on: an ask that was given up may be answered still.
func (f *fakeMember) ledAs(leads func() (jetstream.MetaGroup, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.leads = leads
}

// ledBy is group as the server that leads it answers: the first that runs, which hears each other that does about once a second. Of one
// called silent it has heard nothing for a minute, and the broker doesn't count it as offline yet.
func ledBy(group jetstream.MetaGroup, silent ...string) jetstream.MetaGroup {
	group.Leader, group.Peers = "", slices.Clone(group.Peers)
	for i := range group.Peers {
		p := &group.Peers[i]
		p.Self, p.Leader = false, false
		switch {
		case slices.Contains(silent, p.Name):
			p.Active = new(time.Minute)
		case p.Offline:
		case group.Leader == "":
			group.Leader, p.Self, p.Leader, p.Active = p.Name, true, true, nil
		case p.Active == nil:
			p.Active = new(300 * time.Millisecond)
		}
	}
	return group
}

func (f *fakeMember) Stores(context.Context) ([]shortcopy.Member, error) { return f.stores, f.storesOK }

func (f *fakeMember) RemovePeer(ctx context.Context, peer string, again func(context.Context) error) error {
	if f.asksAgain {
		if err := again(ctx); err != nil {
			return fmt.Errorf("%w: %w", jetstream.ErrRemovalUnconfirmed, err)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuse != nil {
		return f.refuse
	}
	var kept []jetstream.MetaPeer
	removed := ""
	for _, p := range f.group.Peers {
		if p.Peer == peer {
			removed = p.Name
			continue
		}
		kept = append(kept, p)
	}
	if len(kept) == len(f.group.Peers) {
		// WHAT THE GROUP ITSELF ANSWERS a voter it does not count.
		return jetstream.ErrNotAMetaPeer
	}
	f.removed = append(f.removed, removed)
	f.group.Peers = kept
	return nil
}

// wedgedMember is a member whose process takes a request and never answers
// it — the one an asker cannot tell from a member that is about to: its
// requests are delivered, and nothing comes back until the case ends.
type wedgedMember struct{ release chan struct{} }

func newWedgedMember(t *testing.T) *wedgedMember {
	return &wedgedMember{release: make(chan struct{})}
}

func (w *wedgedMember) ClientListener() string { return "" }

func (w *wedgedMember) MetaGroup() (jetstream.MetaGroup, error) {
	<-w.release
	return jetstream.MetaGroup{}, jetstream.ErrNoMetaGroup
}

func (w *wedgedMember) Heard(context.Context) (jetstream.MetaGroup, error) { return w.MetaGroup() }

func (w *wedgedMember) Stores(context.Context) ([]shortcopy.Member, error) {
	<-w.release
	return nil, jetstream.ErrNoMetaGroup
}

func (w *wedgedMember) RemovePeer(context.Context, string, func(context.Context) error) error {
	<-w.release
	return jetstream.ErrNoMetaGroup
}

// wedged builds a member that is wedged, releasing it before its subject is
// withdrawn — a withdrawal waits for the answers in flight.
func (f *brokerFleet) wedged(t *testing.T, id string) {
	t.Helper()
	w := newWedgedMember(t)
	f.node(t, member(id, placement.RoleData), w)
	t.Cleanup(func() { close(w.release) })
}

// brokerFleet is a fleet of engines sharing one in-memory broker and one lease
// store, each with only what the fleet-broker surface reads.
type brokerFleet struct {
	broker  *memory.Broker
	leases  *coordmem.Backend
	record  *coordmem.Fleet
	engines map[string]*Engine
}

func newBrokerFleet(t *testing.T) *brokerFleet {
	t.Helper()
	return &brokerFleet{broker: memory.NewBroker(), leases: coordmem.New(), record: coordmem.NewFleet(),
		engines: map[string]*Engine{}}
}

// engine is a node [brokerFleet.node] built.
func (f *brokerFleet) engine(id string) *Engine { return f.engines[id] }

// node builds one node's engine: its profile, a live presence lease advertising
// it, and — on a member given one — its embedded broker, serving its subject.
// It holds the fleet's keyring.
func (f *brokerFleet) node(t *testing.T, profile placement.NodeProfile, member brokerMembership) *Engine {
	t.Helper()
	return f.nodeWith(t, profile, member, brokerRing)
}

// client is a started client of the fleet's broker, for a case that speaks on
// it as something other than a node.
func (f *brokerFleet) client(t *testing.T) *memory.Queue {
	t.Helper()
	ctx := t.Context()
	q := f.broker.Client()
	if err := q.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(ctx)) })
	return q
}

// nodeWith is [brokerFleet.node] for a node holding ring.
func (f *brokerFleet) nodeWith(t *testing.T, profile placement.NodeProfile, member brokerMembership,
	ring recordseal.Keyring) *Engine {

	t.Helper()
	ctx := t.Context()
	e := &Engine{id: profile.ID, incarnation: testBoot(profile.ID), profile: profile, brokerWire: mustBrokerWire(t, ring),
		backends: &Backends{Queue: f.client(t), Coord: f.leases, Fleet: f.record, broker: member}}
	f.engines[profile.ID] = e
	f.present(t, profile)
	if err := e.serveFleetBroker(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.stopServingFleetBroker(context.WithoutCancel(ctx)) })
	return e
}

// present gives a node a live presence lease carrying its profile.
func (f *brokerFleet) present(t *testing.T, profile placement.NodeProfile) {
	t.Helper()
	if _, _, err := f.leases.TryAcquire(t.Context(), coord.NodeResource(profile.ID),
		coord.AcquireOptions{Owner: testBoot(profile.ID), TTL: time.Minute,
			Meta: profile.Meta()}); err != nil {
		t.Fatal(err)
	}
}

func member(id string, roles ...placement.NodeRole) placement.NodeProfile {
	return placement.NodeProfile{ID: id, Roles: placement.Roles(roles...), Broker: placement.BrokerMember}
}

func groupOf(names ...string) jetstream.MetaGroup {
	g := jetstream.MetaGroup{Cluster: "acme", Leader: names[0]}
	for _, n := range names {
		g.Peers = append(g.Peers, jetstream.MetaPeer{Name: n, Peer: raftpeer.IDOf(n),
			Leader: n == names[0], Current: true})
	}
	return g
}

// nameless is a voter as a member reports one it has not heard from since it
// started: counted, by its peer id, with no name.
func nameless(g jetstream.MetaGroup, node string) jetstream.MetaGroup {
	for i, p := range g.Peers {
		if p.Name == node {
			g.Peers[i].Name = ""
		}
	}
	return g
}

// THE TWO RECORDS OF THE BROKER'S MEMBERSHIP ARE HELD AGAINST EACH OTHER, and
// every disagreement is named: a voter no live node is (a member gone for good,
// which every election still counts), a voter whose node came back as a leaf, a
// node advertising a member the group does not count, and a presence that does
// not say. A leaf reads the group through a member.
//
// BY PEER ID: a voter the answering member cannot name is still the live node
// whose id hashes to it (a leaf now, so a dead member by its node id); one no
// live node is, is a dead member by its peer id alone. A live member counted
// under a name the answer lacks is counted, not "not in the group".
func TestTheBrokerListingNamesEveryDisagreement(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	group := groupOf("node-a", "node-b", "node-c", "node-e", "node-f", "node-g")
	group = nameless(nameless(nameless(group, "node-e"), "node-f"), "node-b")
	a := &fakeMember{group: group}
	fleet.node(t, member("node-a", placement.RoleData), a)
	fleet.present(t, member("node-b", placement.RoleData))
	fleet.present(t, member("node-d", placement.RoleData))
	fleet.present(t, placement.NodeProfile{ID: "node-e",
		Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf})
	fleet.present(t, placement.NodeProfile{ID: "node-g",
		Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerClient})
	fleet.present(t, placement.NodeProfile{ID: "unk-1", Roles: placement.Roles(placement.RoleData)})
	leaf := fleet.node(t, placement.NodeProfile{ID: "leaf-1",
		Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf}, nil)

	view, err := leaf.FleetBroker().List(t.Context())
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if view.Group == nil || view.GroupFrom != "node-a" {
		t.Fatalf("the leaf read the group from %q (%v): it must ask a live member",
			view.GroupFrom, view.GroupError)
	}
	kinds := map[string]string{}
	for _, n := range view.Nodes {
		kinds[n.Node] = n.Kind
		if n.Peer != raftpeer.IDOf(n.Node) {
			t.Errorf("%s's row names peer %q, want the id the group counts it by", n.Node, n.Peer)
		}
	}
	if kinds["unk-1"] != "unknown" || kinds["leaf-1"] != "leaf" || kinds["node-a"] != "member" {
		t.Errorf("advertised kinds %v", kinds)
	}
	var got []string
	for _, f := range view.Findings {
		got = append(got, string(f.Kind)+":"+f.Node+"@"+f.Peer)
	}
	want := []string{
		"dead_member:@" + raftpeer.IDOf("node-f"),
		"dead_member:node-c@" + raftpeer.IDOf("node-c"),
		"dead_member:node-e@" + raftpeer.IDOf("node-e"),
		"dead_member:node-g@" + raftpeer.IDOf("node-g"),
		"not_in_group:node-d@",
		"unknown_kind:unk-1@",
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("findings %v, want %v", got, want)
	}
}

// THE BROKER VIEW NAMES THE ANSWERING NODE'S OWN CLIENT LISTENER, and nobody
// else's: it is where an operator on that host points the nats tool, reachable
// from that host alone. A member that opens none, and a node with no broker of
// its own, names none rather than an address that is not there.
//
// Mutation: omit the field → the member's row, red.
func TestTheBrokerViewNamesThisNodesClientListener(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	clustered := fleet.node(t, member("node-a", placement.RoleData),
		&fakeMember{group: groupOf("node-a"), client: "127.0.0.1:41234"})
	solo := fleet.node(t, member("node-b", placement.RoleData), &fakeMember{group: groupOf("node-a")})
	leaf := fleet.node(t, placement.NodeProfile{ID: "leaf-1",
		Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf}, nil)
	for _, tc := range []struct {
		node *Engine
		want string
	}{
		{clustered, "127.0.0.1:41234"},
		{solo, ""},
		{leaf, ""},
	} {
		view, err := tc.node.FleetBroker().List(t.Context())
		if err != nil {
			t.Fatalf("%s: list: %v", tc.node.id, err)
		}
		if view.Client != tc.want {
			t.Errorf("%s's view names client listener %q, want %q", tc.node.id,
				view.Client, tc.want)
		}
	}
}

// ONE EMBEDDED MEMBER AND NO OTHER IS A STATE, NOT A FAILED READ: a solo
// broker has no metadata group by design, so the listing reports no error. The
// control is two members whose group cannot be read, still an error.
func TestASoloMemberIsSaidToRunUnclusteredRatherThanToHaveFailed(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	only := fleet.node(t, member("node-0", placement.RoleData),
		&fakeMember{groupOK: jetstream.ErrNoMetaGroup})
	view, err := only.FleetBroker().List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !view.Solo || view.GroupError != "" || view.Group != nil {
		t.Errorf("a lone embedded member's view = solo %v, group error %q, group %v; "+
			"want solo with no error", view.Solo, view.GroupError, view.Group)
	}

	pair := newBrokerFleet(t)
	a := pair.node(t, member("node-a", placement.RoleData),
		&fakeMember{groupOK: jetstream.ErrNoMetaGroup})
	pair.node(t, member("node-b", placement.RoleData),
		&fakeMember{groupOK: jetstream.ErrNoMetaGroup})
	view, err = a.FleetBroker().List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if view.Solo || view.GroupError == "" {
		t.Errorf("two members with no group: solo %v, group error %q; want an error",
			view.Solo, view.GroupError)
	}
}

// A FLEET ON AN EXTERNAL CLUSTER LISTS NO MEMBERSHIP OF ITS OWN, and a removal
// is refused naming whose cluster it is — never an answer about a broker this
// fleet does not run.
func TestAnExternalBrokerIsNotThisFleetsToList(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	client := fleet.node(t, placement.NodeProfile{ID: "node-a",
		Roles: placement.Roles(placement.RoleData), Broker: placement.BrokerClient}, nil)
	view, err := client.FleetBroker().List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !view.External || view.Group != nil {
		t.Fatalf("an external cluster's fleet answered external=%v group=%v", view.External, view.Group)
	}
	if _, err := client.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: "node-b"}); !errors.Is(err, ErrExternalBroker) {
		t.Fatalf("a removal on an external cluster answered %v", err)
	}
}

// A MEMBER THAT HOLDS A LIVE PRESENCE IS NOT REMOVED WITHOUT FORCE: it is still
// running, and a running member taken out of the group stores and answers nothing
// until its next start. Gone, it is removed through a live member's system account —
// a leaf's gesture carried by a member, never by the member being removed while
// another will do — and the metadata group's own refusal travels back to the
// asker as the sentinel a caller branches on.
func TestAMemberIsRemovedOnlyOnceItIsGoneAndThroughAnotherMember(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	a := &fakeMember{group: groupOf("node-a", "node-b", "node-c")}
	b := &fakeMember{group: groupOf("node-a", "node-b", "node-c")}
	fleet.node(t, member("node-a", placement.RoleData), a)
	fleet.node(t, member("node-b", placement.RoleData), b)
	fleet.present(t, placement.NodeProfile{ID: "unk-1", Roles: placement.Roles(placement.RoleData)})
	leaf := fleet.node(t, placement.NodeProfile{ID: "leaf-1",
		Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf}, nil)

	var live *BrokerMemberLive
	for _, req := range []BrokerRemoval{
		{Node: "node-b"}, {Peer: raftpeer.IDOf("node-b")},
		// A NODE THAT DOES NOT SAY WHAT ITS BROKER IS may be a member,
		// so it is refused as one.
		{Node: "unk-1"},
	} {
		if _, err := leaf.FleetBroker().Remove(t.Context(), req); !errors.As(err, &live) {
			t.Fatalf("removing %+v, whose node holds a live presence, answered %v", req, err)
		}
	}
	if len(a.removed)+len(b.removed) != 0 {
		t.Fatal("a refused removal reached a member anyway")
	}

	done, err := leaf.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: "node-c",
		By: iam.Actor{Name: "ops", Kind: iam.ActorHuman, OperatorID: "session:ops-1"}})
	if err != nil {
		t.Fatalf("removing a member that is gone: %v", err)
	}
	if done.By != "node-a" || !slices.Equal(a.removed, []string{"node-c"}) ||
		done.Node != "node-c" || done.Peer != raftpeer.IDOf("node-c") {
		t.Fatalf("carried by %q (a removed %v), answered %+v: the first live member "+
			"by id carries it", done.By, a.removed, done)
	}
	if done.Group == nil || len(done.Group.Peers) != 2 {
		t.Errorf("the answer does not carry the group after the commit: %+v", done.Group)
	}

	// FORCED, a running member is removed — by the OTHER member.
	done, err = leaf.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: "node-a", Force: true})
	if err != nil {
		t.Fatalf("a forced removal: %v", err)
	}
	if done.By != "node-b" {
		t.Fatalf("the member being removed carried its own removal while another was live")
	}

	// THE GROUP'S REFUSAL CROSSES THE WIRE AS ITSELF.
	if _, err := leaf.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: "ghost"}); !errors.Is(err, jetstream.ErrNotAMetaPeer) {
		t.Fatalf("a name the group does not list answered %v", err)
	}
}

// A MEMBER THAT IS AWAY IS NOT ONE THAT IS GONE, though it holds no presence either: it
// still runs, or comes back, and removed it would rejoin as a voter then. The listing
// doesn't name it as dead, and it is removed only with force, until its entry lapses.
// So it is while it goes and as it comes back, however the two reads fall. Where who is
// away can't be read, neither is answered.
//
// Mutation: judge a voter by its presence alone; read who is away on one side only of
// who is present.
func TestAMemberThatIsAwayIsNotOneThatIsGone(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	// A fourth, since of three neither of the two left after node-c could do without the other.
	a := &fakeMember{group: groupOf("node-a", "node-b", "node-c", "node-d")}
	e := fleet.node(t, member("node-a", placement.RoleData), a)
	fleet.node(t, member("node-d", placement.RoleData), a)
	away, gone := ordered("node-b", "1", coord.AwayDrain), ordered("node-c", "1", coord.AwayRestart)
	away.Until, gone.Until = clockHere().DeadlineIn(time.Hour), clockHere().DeadlineIn(-time.Hour)
	if _, landed, err := fleet.record.SetNodesAway(t.Context(),
		coord.NodesAway{Nodes: []coord.NodeAway{away, gone}}); err != nil || !landed {
		t.Fatal(landed, err)
	}

	view, err := e.FleetBroker().List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Findings) != 1 || view.Findings[0].Node != "node-c" {
		t.Errorf("findings %+v, want the one node that was to be back and isn't", view.Findings)
	}
	if len(view.Away) != 2 || view.Away[0].Overdue || !view.Away[1].Overdue {
		t.Errorf("the listing says %+v is away, want node-b, and node-c overdue", view.Away)
	}
	_, err = e.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: "node-b"})
	if live, is := errors.AsType[*BrokerMemberLive](err); !is || !strings.Contains(live.Error(), "node-b is draining") {
		t.Errorf("removing a node that drains answered %v, want it refused saying so", err)
	}
	for _, req := range []BrokerRemoval{{Node: "node-c"}, {Node: "node-b", Force: true}} {
		if _, err := e.FleetBroker().Remove(t.Context(), req); err != nil {
			t.Errorf("removing %+v: %v", req, err)
		}
	}

	shared, standing := e.backends.Fleet, coord.NodesAway{Nodes: []coord.NodeAway{away}}
	for how, reads := range map[string][]coord.NodesAway{"goes": {{}, standing}, "comes back": {standing, {}}} {
		for name, ask := range map[string]func() error{
			"named as dead": func() error {
				view, err := e.FleetBroker().List(t.Context())
				if slices.ContainsFunc(view.Findings, func(f BrokerFinding) bool { return f.Node == "node-b" }) {
					return errors.New("it is a finding")
				}
				return err
			},
			"removed": func() error {
				_, err := e.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: "node-b"})
				if _, refused := errors.AsType[*BrokerMemberLive](err); refused {
					return nil
				}
				return fmt.Errorf("the removal answered %w", err)
			},
		} {
			e.backends.Fleet = &movingAway{sharedFleet: shared, reads: slices.Clone(reads)}
			if err := ask(); err != nil {
				t.Errorf("a member that %s while it is looked for is %s: %v", how, name, err)
			}
		}
	}

	e.backends.Fleet = unreadAway{shared}
	if _, err := e.FleetBroker().List(t.Context()); !errors.Is(err, errStoreDown) {
		t.Errorf("a listing that can't say who is away = %v, want the store's failure", err)
	}
	if _, err := e.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: "node-c"}); !errors.Is(err, errStoreDown) {
		t.Errorf("a removal that can't say who is away = %v, want the store's failure", err)
	}
}

// A MEMBER WHOSE NODE WAS STOPPED IS DOWN FOR AS LONG AS SOMEBODY HAS IT SO, and counts in every
// election meanwhile: the listing says that, and why, and it is removed as any that is gone, since
// nothing starts there to rejoin before somebody says so.
//
// Mutation: pass over it as over one that comes back; refuse its removal; say of it that no live
// node is it; go by whether anything answers for it.
func TestAStoppedNodesMemberIsNamedAndRemoved(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	group := groupOf("node-a", "node-b", "node-c")
	group.Peers[1].Offline, group.Peers[2].Offline = true, true
	e := fleet.node(t, member("node-a", placement.RoleData), &fakeMember{group: group})
	unanswered := isStopped("node-c")
	unanswered.Until = clockHere().DeadlineIn(-time.Hour)
	writesAway(t.Context(), t, fleet.record, isStopped("node-b"), unanswered)
	view, err := e.FleetBroker().List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range []string{"node-b", "node-c"} {
		if !slices.ContainsFunc(view.Findings, func(f BrokerFinding) bool {
			return f.Kind == BrokerDeadMember && f.Node == node && f.Peer == raftpeer.IDOf(node) &&
				strings.Contains(f.Detail, "its node is stopped")
		}) {
			t.Errorf("the findings %+v don't say that %s counts and is stopped", view.Findings, node)
		}
		if _, err := e.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: node}); err != nil {
			t.Errorf("removing %s, which is stopped: %v", node, err)
		}
	}
	if len(view.Findings) != 2 || len(view.Away) != 2 {
		t.Errorf("the listing holds the findings %+v and says that %+v are away, want each node once", view.Findings, view.Away)
	}
}

// A NODE THAT CAN'T RUN ITS ENGINE COMES BACK WITH ITS NEXT START, so neither the broker nor the logs let it go, UNTIL SOMEBODY REMOVED IT:
// each start of it ends as it finds that out. One that runs stays, whatever its removal says, and where the removal can't be read nobody
// goes for want of an answer.
//
// Mutations: take one that can't run for one that is stopped; keep one that is to stay out; go by a removal that is only asked for; let one go that
// still runs; take a removal that can't be read for either answer.
func TestOneThatCannotRunIsKeptUntilItWasRemoved(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	e, records := fleet.node(t, member("node-a", placement.RoleData), &fakeMember{group: groupOf("node-a", "node-b", "node-c")}), &removalStore{fleetStore: fleet.record}
	e.backends.Fleet = records
	writesAway(t.Context(), t, fleet.record, isAway("node-b", coord.AwayFailed), isAway("node-c", coord.AwayDraining))
	kept := func(when, node, does string) {
		t.Helper()
		_, err := e.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: node})
		if live, is := errors.AsType[*BrokerMemberLive](err); !is || live.Node != node || live.Away == nil {
			t.Errorf("%s, taking %s off the broker answers %v, want that it %s", when, node, err, does)
		}
		if seen, err := e.nodeSeen(t.Context(), node); err != nil || seen.Away != does {
			t.Errorf("%s, evicting %s is judged by %+v (%v), want that it %s", when, node, seen, err, does)
		}
	}
	kept("on record nowhere", "node-b", "can't run its engine")
	asksFor(t, records, nil, "node-b", "node-c")
	kept("as it is only to go", "node-b", "can't run its engine")
	cameTo(t, records, "node-b", coord.RemovalLeaves)
	cameTo(t, records, "node-c", coord.RemovalLeaves)
	kept("as it still runs", "node-c", "is restarting")

	records.unread = errStoreDown
	if _, err := e.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: "node-b"}); !errors.Is(err, errStoreDown) {
		t.Errorf("while its removal can't be read, taking it off the broker answers %v", err)
	}
	if seen, err := e.nodeSeen(t.Context(), "node-b"); !errors.Is(err, errStoreDown) {
		t.Errorf("while its removal can't be read, an eviction is judged by %+v (%v)", seen, err)
	}
	records.unread = nil
	if seen, err := e.nodeSeen(t.Context(), "node-b"); err != nil || seen != (statelog.NodeSeen{}) {
		t.Errorf("once it was removed, its eviction is judged by %+v (%v)", seen, err)
	}
	if _, err := e.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: "node-b"}); err != nil {
		t.Errorf("once it was removed, taking it off the broker answers %v", err)
	}
}

// movingAway is a fleet store whose record of the nodes away reads as each of reads in
// turn.
type movingAway struct {
	sharedFleet
	reads []coord.NodesAway
}

func (m *movingAway) NodesAway(context.Context) (coord.NodesAway, error) {
	now := m.reads[0]
	if len(m.reads) > 1 {
		m.reads = m.reads[1:]
	}
	return now, nil
}

// unreadAway is a fleet store whose record of the nodes away can't be read.
type unreadAway struct{ sharedFleet }

func (unreadAway) NodesAway(context.Context) (coord.NodesAway, error) {
	return coord.NodesAway{}, errStoreDown
}

// A STORE THAT CAN'T BE READ STOPS NO FORCED REMOVAL, since it may be without a leader for want of that very one. It is carried by the node that is
// asked, which can address no other then, and the answer and the refusal say what the broker itself knows of the voter. A node that can't carry
// it says to ask a member, and a voter that the others need stays all the same.
//
// Mutations: refuse it forced too; go on unforced; say nothing of it in the answer; say a voter was heard that isn't, or that it runs while
// only the broker's count says so; ask nobody and say so as if there were no member.
func TestAForcedRemovalNeedsNoStore(t *testing.T) {
	t.Parallel()
	const goes = "node-c"
	rig := func(t *testing.T, as jetstream.MetaPeer) (asked, leaf *Engine, a *fakeMember) {
		fleet := newBrokerFleet(t)
		a = &fakeMember{group: groupOf("node-a", "node-b", goes)}
		a.group.Peers[2].Offline = as.Offline
		led := ledBy(a.group)
		led.Peers[2].Active = as.Active
		if as.Leader {
			for i := range led.Peers {
				p := &led.Peers[i]
				p.Self, p.Leader, p.Active = p.Name == goes, p.Name == goes, new(time.Second)
			}
		}
		a.leads = func() (jetstream.MetaGroup, error) { return led, nil }
		asked = fleet.node(t, member("node-a", placement.RoleData), a)
		leaf = fleet.node(t, placement.NodeProfile{ID: "leaf-1", Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf}, nil)
		for _, e := range []*Engine{asked, leaf} {
			e.backends.Fleet = unreadAway{fleet.record}
		}
		return asked, leaf, a
	}
	const unread = "couldn't be read from the fleet's store. "
	for name, tc := range map[string]struct {
		as   jetstream.MetaPeer
		says string
	}{
		"heard a while ago":  {jetstream.MetaPeer{Offline: true, Active: new(9 * time.Minute)}, unread + "The broker last heard it 9m ago."},
		"killed just now":    {jetstream.MetaPeer{Active: new(40 * time.Second)}, unread + "The broker last heard it 40s ago."},
		"nobody knows when":  {jetstream.MetaPeer{Offline: true}, unread + "The broker's server that leads the others hasn't heard it since it took the lead."},
		"heard all the time": {jetstream.MetaPeer{Active: new(time.Second)}, unread + "The broker last heard it 1s ago: taken out, it stores and answers nothing until its next start."},
		"it is the leader":   {jetstream.MetaPeer{Leader: true}, unread + "It leads the broker's servers now: taken out, it stores and answers nothing until its next start."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			asked, _, a := rig(t, tc.as)
			_, err := asked.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: goes})
			said, is := errors.AsType[*PresenceUnread](err)
			if !is || !errors.Is(err, errStoreDown) || !strings.HasSuffix(said.Says(), tc.says) || len(a.removed) > 0 {
				t.Fatalf("unforced it ends with %v and has taken out %q, want it refused with %q", err, a.removed, tc.says)
			}
			done, err := asked.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: goes, Force: true})
			if err != nil || done.By != "node-a" || !strings.HasSuffix(done.Unread, tc.says) || !slices.Equal(a.removed, []string{goes}) {
				t.Errorf("forced it answers %+v (%v) and has taken out %q, want it to say %q", done, err, a.removed, tc.says)
			}
		})
	}
	_, leaf, a := rig(t, jetstream.MetaPeer{Offline: true})
	_, err := leaf.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: goes})
	if said, is := errors.AsType[*PresenceUnread](err); !is ||
		!strings.HasSuffix(said.Says(), unread+"If it does and is taken out, it stores and answers nothing until its next start.") {
		t.Errorf("a node that is no member ends it unforced with %v", err)
	}
	_, err = leaf.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: goes, Force: true})
	if !errors.Is(err, ErrNoBrokerMember) || !strings.Contains(err.Error(), "leaf-1 can't, and which other nodes are members couldn't be read") ||
		len(a.removed) > 0 {
		t.Errorf("a node that is no member answers it forced with %v, having taken out %q", err, a.removed)
	}
	asked, _, a := rig(t, jetstream.MetaPeer{Offline: true})
	if _, err = asked.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: "node-b", Force: true}); len(a.removed) > 0 {
		t.Errorf("a voter that the others need is taken out: %v", err)
	}
	if _, is := errors.AsType[*VoterNeeded](err); !is {
		t.Errorf("a voter that the others need ends it with %v", err)
	}
}

// A VOTER THAT RUNS STAYS WHERE THE OTHERS CAN'T DO WITHOUT IT, forced or not, and it says who is down: of three with one gone the two that
// run would take the wrong one out, and then the one left could take out nothing more. The one that is gone goes at any time, and the running
// one is refused after that too, since one alone decides nothing. The member that carries it judges, so whoever asks hears the same.
//
// Mutations: let force past it; count one that is down as running; judge one that is gone too; have the code not cross the wire.
func TestAVoterThatTheOthersNeedStays(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		voters, down []string
		unnamed      string
		goes         string
		why          string // in the refusal, "" where it goes
	}{
		"all run":                       {voters: []string{"node-b", "node-c"}, goes: "node-b"},
		"another one is down":           {voters: []string{"node-b", "node-c"}, down: []string{"node-c"}, goes: "node-b", why: "without node-b while node-c is down: start it, or remove it first"},
		"nobody can name what is down":  {voters: []string{"node-b", "node-c"}, down: []string{"node-c"}, unnamed: "node-c", goes: "node-b", why: "while the server " + raftpeer.IDOf("node-c") + " is down"},
		"it is the one that is down":    {voters: []string{"node-b", "node-c"}, down: []string{"node-c"}, goes: "node-c"},
		"one would be left":             {voters: []string{"node-b"}, goes: "node-b", why: "one node would be left to keep the company's data, and it takes two at least: add another one first"},
		"it is down, and one is left":   {voters: []string{"node-b"}, down: []string{"node-b"}, goes: "node-b"},
		"one of four others is down":    {voters: []string{"node-b", "node-c", "node-d", "node-e"}, down: []string{"node-e"}, goes: "node-b"},
		"two of the four others are":    {voters: []string{"node-b", "node-c", "node-d", "node-e"}, down: []string{"node-d", "node-e"}, goes: "node-b", why: "while node-d and node-e are down: start them, or remove them first"},
		"it is one of two that is down": {voters: []string{"node-b", "node-c", "node-d", "node-e"}, down: []string{"node-d", "node-e"}, goes: "node-d"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet, a := newBrokerFleet(t), &fakeMember{group: groupOf(append([]string{"node-a"}, tc.voters...)...)}
			for i, p := range a.group.Peers {
				a.group.Peers[i].Offline, a.group.Peers[i].Self = slices.Contains(tc.down, p.Name), p.Name == "node-a"
			}
			a.group = nameless(a.group, tc.unnamed)
			carries := fleet.node(t, member("node-a", placement.RoleData), a)
			asks := fleet.node(t, placement.NodeProfile{ID: "leaf-1", Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf}, nil)
			for _, e := range []*Engine{asks, carries} {
				if tc.why == "" && e == carries {
					continue // It is gone by then.
				}
				_, err := e.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: tc.goes, Force: true})
				needed, is := errors.AsType[*VoterNeeded](err)
				if tc.why == "" && err != nil || tc.why != "" && (!is || !strings.Contains(needed.Why, tc.why)) {
					t.Errorf("asked of %s, taking %s out answers %v, want %q in a refusal", e.id, tc.goes, err, tc.why)
				}
			}
			if goes := tc.why == ""; goes != slices.Equal(a.removed, []string{tc.goes}) || !goes && len(a.removed) > 0 {
				t.Errorf("the group took out %q", a.removed)
			}
		})
	}
}

// WHO RUNS IS WHAT THE GROUP'S LEADER HEARD, AND IT IS ASKED UNTIL IT KNOWS. One that was killed the broker calls offline only minutes later, and
// until then the last two that run must not take each other out. A leader that has just taken the lead has heard nobody yet, and while one is
// elected nobody answers: each gets as long as a voter that runs may go unheard, and no longer. Nobody is taken out that can't be judged.
//
// Mutations: go by offline alone; go by the first answer; take one not heard yet for one that runs; go on asking once it is enough; take
// no answer for a yes.
func TestWhoRunsIsAskedUntilTheLeaderKnows(t *testing.T) {
	t.Parallel()
	const here, goes, other = "node-a", "node-b", "node-c"
	type answer = func() (jetstream.MetaGroup, error)
	heard := func(goes, other *time.Duration) answer {
		group := groupOf(here, "node-b", "node-c")
		group.Peers[0].Self, group.Peers[1].Active, group.Peers[2].Active = true, goes, other
		return func() (jetstream.MetaGroup, error) { return group, nil }
	}
	nobody := func() (jetstream.MetaGroup, error) { return jetstream.MetaGroup{}, jetstream.ErrNoMetaLeader }
	stopped := func(at int) answer {
		group := groupOf(here, "node-b", "node-c")
		group.Peers[0].Self, group.Peers[1].Active, group.Peers[2].Active = true, new(time.Second), new(time.Second)
		group.Peers[at].Offline = true
		return func() (jetstream.MetaGroup, error) { return group, nil }
	}
	now, long := new(200*time.Millisecond), new(40*time.Second)
	for name, tc := range map[string]struct {
		goes  string
		says  []answer // one after another, and the last from there on
		asks  int
		needs bool
		err   error
	}{
		"both run":                                {goes: goes, says: []answer{heard(now, now)}, asks: 1},
		"the other was killed":                    {goes: goes, says: []answer{heard(now, long)}, asks: 10, needs: true},
		"the other was killed, and led":           {goes: goes, says: []answer{nobody, nobody, heard(nil, nil), heard(now, nil)}, asks: 10, needs: true},
		"the other was stopped just now":          {goes: goes, says: []answer{stopped(2)}, asks: 1, needs: true},
		"it was stopped itself just now":          {goes: goes, says: []answer{stopped(1)}, asks: 1},
		"whoever led is gone by now":              {goes: goes, says: []answer{heard(nil, now), nobody}, asks: 10, err: jetstream.ErrNoMetaLeader},
		"it was killed itself":                    {goes: goes, says: []answer{heard(long, now)}, asks: 10},
		"it was killed itself, and led":           {goes: goes, says: []answer{nobody, heard(nil, now)}, asks: 10},
		"the leader has just taken the lead":      {goes: goes, says: []answer{heard(nil, nil), heard(nil, now), heard(now, now)}, asks: 3},
		"it led once, and has heard nobody since": {goes: goes, says: []answer{heard(long, long), heard(now, now)}, asks: 2},
		"one is being elected":                    {goes: goes, says: []answer{nobody, nobody, heard(now, now)}, asks: 3},
		"nobody leads":                            {goes: goes, says: []answer{nobody}, asks: 10, err: jetstream.ErrNoMetaLeader},
		"it is the one that would carry it":       {goes: here, says: []answer{nobody}},
		"the broker doesn't count it":             {goes: "node-d", says: []answer{nobody}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				asks := 0
				e := &Engine{id: here, backends: &Backends{broker: &fakeMember{group: groupOf(here, goes, other), leads: func() (jetstream.MetaGroup, error) {
					asks++
					return tc.says[min(asks, len(tc.says))-1]()
				}}}}
				began := time.Now()
				err := e.spares(t.Context(), raftpeer.IDOf(tc.goes))
				if _, needed := errors.AsType[*VoterNeeded](err); needed != tc.needs || tc.err != nil && !errors.Is(err, tc.err) || (err != nil) != (tc.needs || tc.err != nil) {
					t.Errorf("taking it out is answered with %v, want it refused: %v, or %v", err, tc.needs, tc.err)
				}
				// The last of the ten may fall together with the end of the wait.
				if took := time.Since(began); took > jetstream.HeardWithin || asks < tc.asks || asks > tc.asks+1 || tc.asks < 10 && asks != tc.asks {
					t.Errorf("it asked %d times in %v, want %d times", asks, took, tc.asks)
				}
			})
		})
	}
}

// A VOTER NOBODY CAN NAME IS REMOVED BY ITS PEER ID — the one the listing
// shows it by — and by its NODE ID too, which hashes to the same peer: what the
// group counts is the id, and a name nobody has heard is no obstacle to
// computing it.
func TestAVoterNobodyCanNameIsRemovedByItsPeerID(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	a := &fakeMember{group: nameless(nameless(
		groupOf("node-a", "node-b", "node-c", "node-d"), "node-c"), "node-d")}
	fleet.node(t, member("node-a", placement.RoleData), a)
	leaf := fleet.node(t, placement.NodeProfile{ID: "leaf-1",
		Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf}, nil)

	done, err := leaf.FleetBroker().Remove(t.Context(),
		BrokerRemoval{Peer: raftpeer.IDOf("node-c")})
	if err != nil {
		t.Fatalf("remove a nameless voter by its peer id: %v", err)
	}
	if done.Peer != raftpeer.IDOf("node-c") || done.Node != "" {
		t.Errorf("answered %+v, want the peer id and no node id nobody knows", done)
	}
	if _, err := leaf.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: "node-d"}); err != nil {
		t.Fatalf("remove a nameless voter by the node id it was: %v", err)
	}
	if a.group.Counts(raftpeer.IDOf("node-c")) || a.group.Counts(raftpeer.IDOf("node-d")) {
		t.Fatalf("the group still counts a removed voter: %+v", a.group.Peers)
	}
	for _, req := range []BrokerRemoval{
		{}, {Node: "node-c", Peer: raftpeer.IDOf("node-c")},
		{Peer: "node-c"}, {Node: "Not A Node"},
	} {
		if _, err := leaf.FleetBroker().Remove(t.Context(), req); err == nil {
			t.Errorf("a removal naming %+v was accepted", req)
		}
	}
}

// A NODE ALIVE AS A LEAF OR A CLIENT UNDER A VOTER'S NAME IS REMOVED WITHOUT
// FORCE: its broker runs no JetStream and never rejoins the group, so the
// live-lease refusal (a running MEMBER rejoins at its next restart) protects
// nothing, and the command the listing prints for it must work as printed.
func TestANodeAliveAsALeafUnderAVotersNameIsRemovedWithoutForce(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	a := &fakeMember{group: groupOf("node-a", "node-b", "node-e", "node-g")}
	fleet.node(t, member("node-a", placement.RoleData), a)
	fleet.present(t, member("node-b", placement.RoleData))
	fleet.present(t, placement.NodeProfile{ID: "node-e",
		Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf})
	fleet.present(t, placement.NodeProfile{ID: "node-g",
		Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerClient})
	for _, node := range []string{"node-e", "node-g"} {
		done, err := fleet.engine("node-a").FleetBroker().Remove(t.Context(),
			BrokerRemoval{Node: node})
		if err != nil {
			t.Fatalf("remove %s, alive but no longer a member: %v", node, err)
		}
		if done.Node != node {
			t.Errorf("answered %+v", done)
		}
	}
	if !slices.Equal(a.removed, []string{"node-e", "node-g"}) {
		t.Fatalf("removed %v", a.removed)
	}
}

// A MEMBER THAT CANNOT CARRY A REMOVAL HERE MOVES IT ON: this node is a member
// whose metadata group is down (its JetStream switched off) before it proposed
// anything, which says nothing about the group, so the next member carries it
// rather than the operator being told the removal failed.
func TestAMemberThatCannotCarryItHereAsksTheNext(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	here := &fakeMember{groupOK: jetstream.ErrMetaGroupDown, refuse: jetstream.ErrMetaGroupDown}
	b := &fakeMember{group: groupOf("node-a", "node-b", "node-c")}
	local := fleet.node(t, member("node-a", placement.RoleData), here)
	fleet.node(t, member("node-b", placement.RoleData), b)
	done, err := local.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: "node-c"})
	if err != nil {
		t.Fatalf("a removal this member could not carry answered %v", err)
	}
	if done.By != "node-b" || !slices.Equal(b.removed, []string{"node-c"}) {
		t.Fatalf("carried by %q, b removed %v", done.By, b.removed)
	}
	view, err := local.FleetBroker().List(t.Context())
	if err != nil || view.GroupFrom != "node-b" {
		t.Fatalf("the listing read the group from %q (%v, %v)", view.GroupFrom,
			view.GroupError, err)
	}
}

// A CARRIER THAT PROPOSED AND COULDN'T CONFIRM ENDS THE REMOVAL: its JetStream
// went off after the proposal, so the group may have committed it, and the next
// member proposing it again would be told the voter is no member, for a
// removal that landed. The view's own error rides inside the answer and must
// not read as "could not carry".
//
// Mutation: check the group's sentinels before ErrRemovalUnconfirmed in
// replyFor, and node-b proposes the removal again.
func TestACarrierThatProposedAndCouldntConfirmEndsTheRemoval(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	here := &fakeMember{group: groupOf("node-a", "node-b", "node-c"),
		refuse: fmt.Errorf("%w: committed: %w", jetstream.ErrRemovalUnconfirmed, jetstream.ErrMetaGroupDown)}
	b := &fakeMember{group: groupOf("node-a", "node-b", "node-c")}
	local := fleet.node(t, member("node-a", placement.RoleData), here)
	fleet.node(t, member("node-b", placement.RoleData), b)
	_, err := local.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: "node-c"})
	if !errors.Is(err, ErrRemovalOutcomeUnknown) || errors.Is(err, jetstream.ErrMetaGroupDown) {
		t.Fatalf("a removal proposed and unconfirmed answered %v, want its outcome unknown", err)
	}
	if len(b.removed) != 0 {
		t.Fatalf("a second member proposed the removal again: %v", b.removed)
	}
}

// THE LEADER'S WORD COUNTS WHOEVER HAS IT: this member doesn't hear the leader, and another one does. What the last ask found stands where the
// end of the wait cuts the next one short.
//
// Mutations: take one member without a leader for all of them; go by the ask that was cut short.
func TestTheLeadersWordCountsFromWhicheverMemberHasIt(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	group := groupOf("node-a", "node-b", "node-c")
	deaf := &fakeMember{group: group, leads: func() (jetstream.MetaGroup, error) { return jetstream.MetaGroup{}, jetstream.ErrNoMetaLeader }}
	local := fleet.node(t, member("node-a", placement.RoleData), deaf)
	fleet.node(t, member("node-b", placement.RoleData), &fakeMember{group: group})
	got, err := local.FleetBroker().heard(t.Context(), jetstream.MetaGroup.Settled)
	if err != nil || len(got.Peers) != 3 || !got.Peers[1].Runs() {
		t.Errorf("where another member hears the leader it is %+v (%v)", got, err)
	}

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		asks := 0
		_, err := heardUntil(ctx, func(context.Context) (jetstream.MetaGroup, error) {
			if asks++; asks == 1 {
				return jetstream.MetaGroup{}, jetstream.ErrNoMetaLeader
			}
			cancel()
			return jetstream.MetaGroup{}, errors.New("cut short")
		}, jetstream.MetaGroup.Settled)
		if !errors.Is(err, jetstream.ErrNoMetaLeader) {
			t.Errorf("once the last ask was cut short it ends with %v, want what the one before found", err)
		}
	})
}

// A REMOVAL IS JUDGED AGAIN BEFORE IT IS ASKED FOR AGAIN: whoever led took the first ask with it as it went, and by then the others need the one
// that was to go. Whether the first ask was heard nobody knows, so it isn't said that nothing was done.
//
// Mutations: ask again without a word; answer with the refusal alone.
func TestARemovalIsJudgedAgainBeforeItIsAskedForAgain(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	group, asks := groupOf("node-a", "node-b", "node-c"), 0
	here := &fakeMember{group: group, asksAgain: true}
	here.leads = func() (jetstream.MetaGroup, error) {
		led := ledBy(group)
		if asks++; asks > 1 {
			led.Peers[1].Offline = true
		}
		return led, nil
	}
	local := fleet.node(t, member("node-a", placement.RoleData), here)
	_, err := local.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: "node-c"})
	if _, needed := errors.AsType[*VoterNeeded](err); needed || !errors.Is(err, ErrRemovalOutcomeUnknown) || len(here.removed) != 0 {
		t.Errorf("asked for again once the others need it, it ends with %v, and %v is taken out", err, here.removed)
	}
}

// THE ONLY LIVE MEMBER IS NEVER ASKED TO REMOVE ITSELF, forced or not: it could
// not see the group drop it, and it loses JetStream the moment the change
// commits — so a removal it carried could only ever be reported as not made.
// The gesture says who would have to carry it instead.
func TestTheOnlyLiveMemberIsNeverAskedToRemoveItself(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	a := &fakeMember{group: groupOf("node-a", "node-b", "node-c")}
	fleet.node(t, member("node-a", placement.RoleData), a)
	leaf := fleet.node(t, placement.NodeProfile{ID: "leaf-1",
		Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf}, nil)
	_, err := leaf.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: "node-a", Force: true})
	if !errors.Is(err, ErrNoBrokerMember) || !strings.Contains(err.Error(), "the only live member is node-a") {
		t.Fatalf("removing the only live member answered %v", err)
	}
	if len(a.removed) != 0 {
		t.Fatalf("the member carried its own removal: %v", a.removed)
	}
}

// A CARRIER NOBODY SERVES WAS TOLD NOTHING, so it proposed nothing: a member that died a moment ago
// still has its presence. The next one carries the removal, and where there is none it wasn't made.
//
// Mutation: read an ask handed to nobody as a carrier that went silent.
func TestACarrierNobodyServesIsPassedOver(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	fleet.present(t, member("node-a", placement.RoleData))
	leaf := fleet.node(t, placement.NodeProfile{ID: "leaf-1",
		Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf}, nil)
	if _, err := leaf.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: "node-c"}); !errors.Is(err, ErrNoBrokerMember) {
		t.Errorf("a removal nobody was handed answered %v, want %v", err, ErrNoBrokerMember)
	}
	b := &fakeMember{group: groupOf("node-a", "node-b", "node-c")}
	fleet.node(t, member("node-b", placement.RoleData), b)
	if done, err := leaf.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: "node-c"}); err != nil || done.By != "node-b" {
		t.Errorf("the removal was carried by %q (%v), want node-b", done.By, err)
	}
	if len(b.removed) != 1 {
		t.Errorf("node-b carried %v, want the one removal", b.removed)
	}
}

// A CARRIER THAT DOES NOT ANSWER ENDS THE REMOVAL, reported as an outcome
// nobody knows: it may have proposed the change before it went silent, and the
// group commits a proposal whoever is listening. The next member is not asked,
// and the gesture is over inside ONE wait — never one wait per member — which
// is what the command line's and the dashboard's own waits are sized on.
func TestASilentCarrierEndsTheRemovalAsUnknown(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	b := &fakeMember{group: groupOf("node-a", "node-b", "node-c")}
	// node-a TAKES THE REQUEST AND NEVER ANSWERS, first in the order
	// members are asked in: a process wedged inside its lease.
	fleet.wedged(t, "node-a")
	fleet.node(t, member("node-b", placement.RoleData), b)
	leaf := fleet.node(t, placement.NodeProfile{ID: "leaf-1",
		Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf}, nil)

	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	began := time.Now()
	_, err := leaf.FleetBroker().Remove(ctx, BrokerRemoval{Node: "node-c"})
	if !errors.Is(err, ErrRemovalOutcomeUnknown) {
		t.Fatalf("a removal whose carrier went silent answered %v", err)
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("the gesture took %s against a 300ms deadline", took)
	}
	if len(b.removed) != 0 {
		t.Fatalf("a second member proposed the removal after the first went silent: %v", b.removed)
	}
}

// A LISTING IS NOT HELD UP BY A SILENT MEMBER: every member is asked at once
// and the first report of the group answers, so a member that died inside its
// lease costs nothing while another answers; asked in turn, it would spend the
// command line's and the dashboard's whole wait, ten seconds each.
func TestAListingIsNotHeldUpByASilentMember(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	fleet.wedged(t, "node-a")
	fleet.node(t, member("node-b", placement.RoleData),
		&fakeMember{group: groupOf("node-a", "node-b")})
	leaf := fleet.node(t, placement.NodeProfile{ID: "leaf-1",
		Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf}, nil)
	began := time.Now()
	view, err := leaf.FleetBroker().List(t.Context())
	if err != nil || view.GroupFrom != "node-b" {
		t.Fatalf("the listing read the group from %q (%q, %v)", view.GroupFrom,
			view.GroupError, err)
	}
	if took := time.Since(began); took >= brokerReadWait {
		t.Fatalf("the listing took %s: it waited on the silent member", took)
	}
}

// A LISTING NOBODY COULD ANSWER SAYS WHO WAS ASKED, within one wait.
func TestAnUnreadGroupSaysWhyWithinOneWait(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	fleet.wedged(t, "node-a")
	fleet.present(t, member("node-b", placement.RoleData))
	leaf := fleet.node(t, placement.NodeProfile{ID: "leaf-1",
		Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	view, err := leaf.FleetBroker().List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if view.Group != nil || !strings.Contains(view.GroupError, "node-a did not answer") ||
		!strings.Contains(view.GroupError, "ask node-b: nobody there takes requests now") {
		t.Fatalf("an unread group was answered as %+v (%q)", view.Group, view.GroupError)
	}
}

// A MEMBER THAT CANNOT CARRY IT IS PASSED OVER, and with nobody who can the
// gesture says so rather than reporting a removal nobody made.
func TestARemovalWithNoMemberToCarryItSaysSo(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	solo := &fakeMember{groupOK: jetstream.ErrNoMetaGroup, refuse: jetstream.ErrNoMetaGroup}
	fleet.node(t, member("node-a", placement.RoleData), solo)
	leaf := fleet.node(t, placement.NodeProfile{ID: "leaf-1",
		Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf}, nil)
	if _, err := leaf.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: "node-c"}); !errors.Is(err, ErrNoBrokerMember) {
		t.Fatalf("a removal no member could carry answered %v", err)
	}
	view, err := leaf.FleetBroker().List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if view.Group != nil || view.GroupError == "" {
		t.Fatalf("a group nobody could read was answered as %+v (%q) — an unread "+
			"group must never read as an empty one", view.Group, view.GroupError)
	}
}

// EVERY FINDING KIND IS ONE THIS BUILD NAMES, and none is valid by accident.
func TestTheBrokerFindingKindsAreClosed(t *testing.T) {
	t.Parallel()
	for _, k := range BrokerFindingKinds() {
		if !k.Valid() {
			t.Errorf("%q is listed and not valid", k)
		}
	}
	if BrokerFindingKind("dead").Valid() || BrokerFindingKind("").Valid() {
		t.Error("a kind this build does not name reads as valid")
	}
}

// A REMOVAL THE FLEET DID NOT SIGN REMOVES NOTHING. A member removes a voter
// through its own system account, so an unsigned request would change the
// quorum past the grant, step-up, confirmation and live-member refusal, which
// all run on the asking node. No signature, the fleet's key id over somebody
// else's material, and the fleet's signature over an altered request are each
// answered that nothing ran, bound to no request, with nothing removed.
func TestARemovalTheFleetDidNotSignRemovesNothing(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	a := &fakeMember{group: groupOf("node-a", "node-b", "node-c")}
	fleet.node(t, member("node-a", placement.RoleData), a)
	removal := brokerRequest{ID: signedask.NewID(), Deadline: time.Now().Add(time.Minute),
		Op: brokerOpRemove, Peer: raftpeer.IDOf("node-b"), Node: "node-b", By: "mallory"}

	unsigned, err := json.Marshal(removal)
	if err != nil {
		t.Fatal(err)
	}
	outsider, err := mustBrokerWire(t, recordseal.OneKey("k1", "not the fleet's material")).
		SealRequest(removal)
	if err != nil {
		t.Fatal(err)
	}
	altered, err := mustBrokerWire(t, brokerRing).SealRequest(removal)
	if err != nil {
		t.Fatal(err)
	}
	altered = bytes.Replace(altered, []byte(raftpeer.IDOf("node-b")),
		[]byte(raftpeer.IDOf("node-c")), 1)

	asker := fleet.client(t)
	for name, sent := range map[string][]byte{
		"unsigned":                         unsigned,
		"signed under somebody else's key": outsider,
		"altered after it was signed":      altered,
	} {
		reply := rawBrokerReply(t, asker, "node-a", sent)
		if reply.Code != brokerCodeUnauthenticated || reply.Request != "" {
			t.Errorf("%s: answered %+v, want nothing run and bound to no request", name, reply)
		}
	}
	if len(a.removed) != 0 {
		t.Fatalf("a removal the fleet did not sign removed %v", a.removed)
	}
}

// A SIGNED REMOVAL IS CARRIED OUT ONCE: a request captured off the wire and
// sent back is refused as a replay, and the voter a member has since let back
// in is not removed again. And who asked travels INSIDE the signature, as the
// author, the kind and the credential — what the carrying member logs.
func TestASignedRemovalIsCarriedOutOnce(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	a := &fakeMember{group: groupOf("node-a", "node-b", "node-c")}
	fleet.node(t, member("node-a", placement.RoleData), a)
	leaf := fleet.node(t, placement.NodeProfile{ID: "leaf-1",
		Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf}, nil)
	capture := &capturingQueue{EventQueue: leaf.backends.Queue}
	leaf.backends.Queue = capture

	by := iam.Actor{Name: "ops", Kind: iam.ActorHuman, OperatorID: "session:ops-1"}
	if _, err := leaf.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: "node-c", By: by}); err != nil {
		t.Fatalf("remove: %v", err)
	}
	sent := capture.payloads()
	if len(sent) != 1 {
		t.Fatalf("captured %d requests, want the one", len(sent))
	}
	wire := mustBrokerWire(t, brokerRing)
	opened := wire.Admit(sent[0], wire.Guard(signedasktest.Uncounted), time.Now())
	if opened.Disposition != signedask.Admitted || opened.Request.By != by.Name ||
		opened.Request.ByKind != by.Kind || opened.Request.OperatorID != by.OperatorID {
		t.Fatalf("the removal crossed as %+v, want the asker's author, kind and credential "+
			"inside the signature", opened)
	}

	// THE VOTER IS BACK, as a member that restarts under its name is.
	a.mu.Lock()
	a.group = groupOf("node-a", "node-b", "node-c")
	a.mu.Unlock()
	reply := rawBrokerReply(t, fleet.client(t), "node-a", sent[0])
	if reply.Code != brokerCodeStale || reply.Request != opened.ID {
		t.Fatalf("a replayed removal answered %+v, want it refused as stale", reply)
	}
	if !slices.Equal(a.removed, []string{"node-c"}) {
		t.Fatalf("the member removed %v, want node-c once", a.removed)
	}
}

// A REMOVAL REPLAYED AT A MEMBER THAT RESTARTED REMOVES NOTHING: the voter it
// removed rejoined under its name, as a restarted member does, and the member
// that carried the removal restarted too, under a new boot. The removal names
// the boot that carried it ([brokerRequest.Member]), so the replay is answered
// `restarted`, naming the boot that answered, and is never proposed again.
//
// Mutation: answerBroker compares the member by node alone, not its boot: the
// replay removes node-c a second time, red.
func TestARemovalReplayedAfterTheMemberRestartsRemovesNothing(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	a := &fakeMember{group: groupOf("node-a", "node-b", "node-c")}
	before := fleet.node(t, member("node-a", placement.RoleData), a)
	leaf := fleet.node(t, placement.NodeProfile{ID: "leaf-1",
		Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf}, nil)
	capture := &capturingQueue{EventQueue: leaf.backends.Queue}
	leaf.backends.Queue = capture
	if _, err := leaf.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: "node-c"}); err != nil {
		t.Fatalf("remove: %v", err)
	}
	sent := capture.payloads()
	if len(sent) != 1 {
		t.Fatalf("captured %d requests, want the one", len(sent))
	}

	// THE MEMBER RESTARTS under a new boot, and the voter is back.
	before.stopServingFleetBroker(t.Context())
	a.mu.Lock()
	a.group = groupOf("node-a", "node-b", "node-c")
	a.mu.Unlock()
	after := &Engine{id: "node-a", incarnation: "node-a:boot-2", profile: member("node-a", placement.RoleData),
		brokerWire: mustBrokerWire(t, brokerRing), backends: &Backends{Queue: fleet.client(t),
			Coord: fleet.leases, broker: a}}
	if err := after.serveFleetBroker(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { after.stopServingFleetBroker(context.WithoutCancel(t.Context())) })
	reply := rawBrokerReply(t, fleet.client(t), "node-a", sent[0])
	if reply.Code != brokerCodeRestarted || reply.Boot != "node-a:boot-2" {
		t.Fatalf("the removal replayed after the restart answered %+v, want it refused as "+
			"asked of the earlier boot", reply)
	}
	if !slices.Equal(a.removedSoFar(), []string{"node-c"}) {
		t.Fatalf("the member removed %v, want node-c once", a.removedSoFar())
	}
}

// A REMOVAL UNDER A KEY A MEMBER DOES NOT HOLD IS CARRIED BY ONE THAT HOLDS IT:
// the member that cannot verify it says it ran nothing, so the gesture asks the
// next — the disposition a member with no metadata group gets — rather than
// counting a refusal about this member's keyring as the group's answer.
func TestARemovalUnderAnUnheldKeyIsCarriedByAMemberThatHoldsIt(t *testing.T) {
	t.Parallel()
	rotated := recordseal.Keyring{ActiveID: "k2", Keys: []recordseal.Key{
		brokerRing.Keys[0], {ID: "k2", Material: "the key the fleet is rotating to"},
	}}
	fleet := newBrokerFleet(t)
	behind := &fakeMember{group: groupOf("node-a", "node-b", "node-c")}
	ahead := &fakeMember{group: groupOf("node-a", "node-b", "node-c")}
	fleet.node(t, member("node-a", placement.RoleData), behind)
	fleet.nodeWith(t, member("node-b", placement.RoleData), ahead, rotated)
	leaf := fleet.nodeWith(t, placement.NodeProfile{ID: "leaf-1",
		Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf}, nil, rotated)

	done, err := leaf.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: "node-c"})
	if err != nil {
		t.Fatalf("a removal a member holding the key could carry answered %v", err)
	}
	if done.By != "node-b" || len(behind.removed) != 0 || !slices.Equal(ahead.removed, []string{"node-c"}) {
		t.Fatalf("carried by %q (behind removed %v, ahead removed %v), want the member "+
			"holding the key", done.By, behind.removed, ahead.removed)
	}
}

// A REPLY THE ASKER CANNOT BELIEVE IS NO ANSWER: one the fleet did not sign and
// one the fleet signed for another request are, for a removal, a member that
// heard the request and may have acted on it — an outcome nobody knows, never
// a removal reported done — and, for a listing, a member that did not report
// the group.
func TestABrokerReplyTheAskerCannotBelieveIsNoAnswer(t *testing.T) {
	t.Parallel()
	for name, forge := range map[string]func(t *testing.T) []byte{
		"not signed by the fleet": func(t *testing.T) []byte {
			out, err := mustBrokerWire(t, recordseal.OneKey("k1", "not the fleet's material")).
				SealReply(brokerReply{Node: "node-a", Request: "whatever"})
			if err != nil {
				t.Fatal(err)
			}
			return out
		},
		"the fleet's answer to another request": func(t *testing.T) []byte {
			group := groupOf("node-a", "node-b")
			out, err := mustBrokerWire(t, brokerRing).SealReply(brokerReply{Node: "node-a",
				Request: "somebody-elses", Group: &group})
			if err != nil {
				t.Fatal(err)
			}
			return out
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet := newBrokerFleet(t)
			fleet.present(t, member("node-a", placement.RoleData))
			reply := forge(t)
			stop, err := fleet.client(t).Serve(t.Context(), fleetBrokerSubject("node-a"),
				queue.ConcurrentAnswers,
				func(context.Context, []byte) ([]byte, error) { return reply, nil })
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = stop(context.Background()) })
			leaf := fleet.node(t, placement.NodeProfile{ID: "leaf-1",
				Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf}, nil)

			if _, err := leaf.FleetBroker().Remove(t.Context(),
				BrokerRemoval{Node: "node-c"}); !errors.Is(err, ErrRemovalOutcomeUnknown) {
				t.Fatalf("a removal answered by a reply nobody can believe = %v, want "+
					"ErrRemovalOutcomeUnknown", err)
			}
			view, err := leaf.FleetBroker().List(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if view.Group != nil || !strings.Contains(view.GroupError, "node-a answered, and its reply") {
				t.Fatalf("a listing answered only by a reply nobody can believe = %+v (%q)",
					view.Group, view.GroupError)
			}
		})
	}
}

// A MEMBER WITHOUT ITS ENVELOPES DOES NOT SERVE, and a node without them asks
// nobody: a subject that carries an instruction is never answered unsigned.
func TestNoBrokerSubjectIsServedOrAskedUnsigned(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	e := &Engine{id: "node-a", profile: member("node-a", placement.RoleData),
		backends: &Backends{Queue: fleet.client(t), Coord: fleet.leases, Fleet: fleet.record,
			broker: &fakeMember{group: groupOf("node-a", "node-c")}}}
	if err := e.serveFleetBroker(t.Context()); !errors.Is(err, errNoBrokerWire) {
		t.Fatalf("a member with no envelopes served: %v", err)
	}
	fleet.node(t, member("node-b", placement.RoleData), &fakeMember{group: groupOf("node-b", "node-c")})
	leaf := &Engine{id: "leaf-1", profile: placement.NodeProfile{ID: "leaf-1",
		Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf},
		backends: &Backends{Queue: fleet.client(t), Coord: fleet.leases, Fleet: fleet.record}}
	if _, err := leaf.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: "node-c"}); !errors.Is(err, ErrNoBrokerMember) ||
		!strings.Contains(err.Error(), errNoBrokerWire.Error()) {
		t.Fatalf("a node with no envelopes asked anyway: %v", err)
	}
}

// rawBrokerReply sends sent to member's subject as something other than a node
// and reads the reply the member signed, verified but bound to nothing — which
// no asker ever reads one as, and which a refusal bound to no request can only
// be read as.
func rawBrokerReply(t *testing.T, q queue.EventQueue, member string, sent []byte) brokerReply {
	t.Helper()
	replies, err := q.Ask(t.Context(), fleetBrokerSubject(member), sent, 1)
	if err != nil || len(replies) != 1 {
		t.Fatalf("ask %s = (%d replies, %v), want the member to answer", member, len(replies), err)
	}
	_, domain := mustBrokerWire(t, brokerRing).Domains()
	verifier, err := recordseal.NewVerifier(domain, brokerRing)
	if err != nil {
		t.Fatal(err)
	}
	body, verdict := verifier.Open(replies[0])
	if verdict != recordseal.Verified {
		t.Fatalf("the member's reply did not verify: %s", verdict)
	}
	var reply brokerReply
	if err := json.Unmarshal(body, &reply); err != nil {
		t.Fatal(err)
	}
	return reply
}

// capturingQueue forwards every ask and keeps the bytes it sent.
type capturingQueue struct {
	queue.EventQueue

	mu   sync.Mutex
	sent [][]byte
}

func (c *capturingQueue) Ask(ctx context.Context, subject string, request []byte,
	want int) ([][]byte, error) {
	c.mu.Lock()
	c.sent = append(c.sent, slices.Clone(request))
	c.mu.Unlock()
	return c.EventQueue.Ask(ctx, subject, request, want)
}

func (c *capturingQueue) payloads() [][]byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.sent)
}

// A BROKER REQUEST IS ADMITTED ONLY BY THE MEMBER IT NAMES, AS IT RUNS NOW: a
// copy delivered to another member, one naming this member under an earlier
// boot, one naming no member and one naming no well-formed boot each run
// nothing there and take no id, and each says which
// it was: another member's, a restart the asker tells apart from a fault, a
// request no build of this one sends.
//
// Mutations, each red: answerBroker admits with Admit (the member ignored: the
// copy for node-b removes node-c here); the member compared by node alone
// (the earlier boot's request runs); a request naming no member admitted; a
// malformed boot read as this member's earlier boot.
func TestABrokerRequestIsTakenOnlyByTheMemberItNamesAsItRunsNow(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	a := &fakeMember{group: groupOf("node-a", "node-b", "node-c")}
	node := fleet.node(t, member("node-a", placement.RoleData), a)
	wire := mustBrokerWire(t, brokerRing)
	for name, tc := range map[string]struct {
		member, code string
	}{
		"another member's":           {member: testBoot("node-b"), code: brokerCodeNotAddressed},
		"this member's earlier boot": {member: "node-a:boot-0", code: brokerCodeRestarted},
		"no member":                  {member: "", code: brokerCodeStale},
		"this member with no boot":   {member: "node-a", code: brokerCodeStale},
		"this member, an empty boot": {member: "node-a:", code: brokerCodeStale},
		"an empty member":            {member: ":boot-1", code: brokerCodeStale},
	} {
		held := &signedasktest.Held{}
		taken := wire.Guard(held.Meter)
		raw, err := wire.SealRequest(brokerRequest{ID: signedask.NewID(), Deadline: time.Now().Add(time.Minute),
			Member: tc.member, Op: brokerOpRemove, Peer: raftpeer.IDOf("node-c"), Node: "node-c",
			From: "leaf-1"})
		if err != nil {
			t.Fatal(err)
		}
		reply := node.answerBroker(t.Context(), raw, taken, time.Now())
		if reply.Code != tc.code || reply.Request == "" {
			t.Errorf("%s: answered %+v, want %q bound to the request", name, reply, tc.code)
		}
		if wantBoot := map[bool]string{true: testBoot("node-a")}[tc.code == brokerCodeRestarted]; reply.Boot != wantBoot {
			t.Errorf("%s: the reply names the boot %q, want %q", name, reply.Boot, wantBoot)
		}
		if rose := held.Taken(fleetBrokerChannel); rose != 0 {
			t.Errorf("%s: node-a's guard took %d ids, want none", name, rose)
		}
	}
	if len(a.removed) != 0 {
		t.Fatalf("node-a removed %v on requests that did not name it as it runs", a.removed)
	}
}

// A BROKER REQUEST TO A MEMBER'S EARLIER BOOT RUNS NOTHING, AND THE BOOT IT
// NAMES IS ASKED: node-a restarted. After a CRASH its old presence is live
// until it lapses, so the removal is asked of the boot before, refused with
// nothing run, and asked at once of the boot the signed reply names, without
// the presence moving: it lands, exactly once. After a GRACEFUL stop the
// presence was given back and claimed again, so the first ask lands.
//
// Mutations, each red: the named boot not followed (the crash's removal is not
// carried); the boot ignored at the member (the first ask runs it, and no
// `restarted` is heard).
func TestABrokerRequestToAnEarlierBootRunsNothingAndTheBootItNamesIsAsked(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		presence string
		codes    []string
	}{
		"a crash, the old presence still live": {presence: testBoot("node-a"),
			codes: []string{brokerCodeRestarted, ""}},
		"a graceful stop, presence claimed again": {presence: "node-a:boot-2", codes: []string{""}},
	} {
		fleet := newBrokerFleet(t)
		a := &fakeMember{group: groupOf("node-a", "node-b", "node-c")}
		profile := member("node-a", placement.RoleData)
		if _, _, err := fleet.leases.TryAcquire(t.Context(), coord.NodeResource("node-a"),
			coord.AcquireOptions{Owner: tc.presence, TTL: time.Minute, Meta: profile.Meta()}); err != nil {
			t.Fatal(err)
		}
		// THE NEW BOOT, serving under a boot of its own.
		after := &Engine{id: "node-a", incarnation: "node-a:boot-2", profile: profile,
			brokerWire: mustBrokerWire(t, brokerRing), backends: &Backends{Queue: fleet.client(t),
				Coord: fleet.leases, broker: a}}
		if err := after.serveFleetBroker(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { after.stopServingFleetBroker(context.WithoutCancel(t.Context())) })

		leaf := fleet.node(t, placement.NodeProfile{ID: "leaf-1",
			Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf}, nil)
		asked := &answeredQueue{EventQueue: leaf.backends.Queue, wire: mustBrokerWire(t, brokerRing)}
		leaf.backends.Queue = asked
		if _, err := leaf.FleetBroker().Remove(t.Context(), BrokerRemoval{Node: "node-c"}); err != nil {
			t.Fatalf("%s: the removal = %v, want it carried by node-a's new boot", name, err)
		}
		if got := a.removedSoFar(); !slices.Equal(got, []string{"node-c"}) {
			t.Errorf("%s: node-a removed %v, want node-c exactly once", name, got)
		}
		if got := asked.codesFor(brokerOpRemove); !slices.Equal(got, tc.codes) {
			t.Errorf("%s: the removal was answered %q, want %q", name, got, tc.codes)
		}
	}
}

// A RESTART REPLY IS FOLLOWED ONCE, AND ONLY TO THE MEMBER ASKED: only a reply
// the member signed, for this request, naming another well-formed boot of its
// own node. A second `restarted` (another live process answering as the
// member) and a follow not sent are each an answer not believed, never "not
// sent".
//
// Mutations, each red: the replying node or the request id unchecked
// (OpenReply's Answers check); another node's boot or a malformed one
// (incarnation.Split) followed; followed again after a second restart;
// that restart believed; the follow not sent reported as never sent.
func TestABrokerRestartReplyIsFollowedOnceAndOnlyToTheMemberAsked(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		from, answers string
		boot          string
		fresh         bool
		failFollow    bool
		want          []string
	}{
		"signed by another node":   {from: "node-b", boot: "node-a:boot-2", want: []string{testBoot("node-a")}},
		"bound to another request": {answers: "r-earlier", boot: "node-a:boot-2", want: []string{testBoot("node-a")}},
		"another node's boot":      {boot: testBoot("node-b"), want: []string{testBoot("node-a")}},
		"a boot with no separator": {boot: "node-a", want: []string{testBoot("node-a")}},
		"an empty boot":            {boot: "node-a:", want: []string{testBoot("node-a")}},
		"no boot":                  {boot: "", want: []string{testBoot("node-a")}},
		"the boot already asked":   {boot: testBoot("node-a"), want: []string{testBoot("node-a")}},
		"restarted again":          {fresh: true, want: []string{testBoot("node-a"), "node-a:boot-2"}},
		"the follow not sent":      {boot: "node-a:boot-2", failFollow: true, want: []string{testBoot("node-a")}},
	} {
		fleet := newBrokerFleet(t)
		wire := mustBrokerWire(t, brokerRing)
		var mu sync.Mutex
		var addressed []string
		stop, err := fleet.client(t).Serve(t.Context(), fleetBrokerSubject("node-a"), queue.ConcurrentAnswers,
			func(ctx context.Context, raw []byte) ([]byte, error) {
				admitted := wire.AdmitTo(raw, wire.Guard(signedasktest.Uncounted), time.Now(), nil)
				mu.Lock()
				addressed = append(addressed, admitted.Request.Member)
				boot := tc.boot
				if tc.fresh {
					boot = fmt.Sprintf("node-a:boot-%d", len(addressed)+1)
				}
				mu.Unlock()
				return wire.SealReply(brokerReply{Node: cmp.Or(tc.from, "node-a"),
					Request: cmp.Or(tc.answers, admitted.ID), Code: brokerCodeRestarted, Boot: boot})
			})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
		fleet.present(t, member("node-a", placement.RoleData))
		leaf := fleet.node(t, placement.NodeProfile{ID: "leaf-1",
			Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf}, nil)
		if tc.failFollow {
			leaf.backends.Queue = &onceQueue{EventQueue: leaf.backends.Queue}
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		_, how, err := leaf.FleetBroker().ask(ctx, askedMember{node: "node-a", owner: testBoot("node-a")},
			brokerRequest{Op: brokerOpGroup, From: "leaf-1"})
		cancel()
		mu.Lock()
		got := slices.Clone(addressed)
		mu.Unlock()
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: asked %v, want %v", name, got, tc.want)
		}
		if how != askAnswered || err == nil {
			t.Errorf("%s: the ask ended (%v, %v), want an answer not believed", name, how, err)
		}
	}
}

// A BROKER RESTART REPLY WITH NO TIME LEFT TO FOLLOW IT IS NOT BELIEVED: the
// ask's deadline passes while the first reply is on its way, so the boot it
// names is never asked, and the boot first asked may be alive and have acted.
// The ask ends answered and not believed (a removal's outcome unknown), never
// "not sent".
//
// Mutation: the reply believed in ask's "no time left" branch, red.
func TestABrokerRestartReplyWithNoTimeLeftToFollowIsNotBelieved(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	wire := mustBrokerWire(t, brokerRing)
	stop, err := fleet.client(t).Serve(t.Context(), fleetBrokerSubject("node-a"), queue.ConcurrentAnswers,
		func(ctx context.Context, raw []byte) ([]byte, error) {
			admitted := wire.AdmitTo(raw, wire.Guard(signedasktest.Uncounted), time.Now(), nil)
			return wire.SealReply(brokerReply{Node: "node-a", Request: admitted.ID,
				Code: brokerCodeRestarted, Boot: "node-a:boot-2"})
		})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
	fleet.present(t, member("node-a", placement.RoleData))
	leaf := fleet.node(t, placement.NodeProfile{ID: "leaf-1",
		Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf}, nil)
	stalled := &stallingQueue{EventQueue: leaf.backends.Queue}
	leaf.backends.Queue = stalled
	ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()
	reply, how, err := leaf.FleetBroker().ask(ctx, askedMember{node: "node-a", owner: testBoot("node-a")},
		brokerRequest{Op: brokerOpGroup, From: "leaf-1"})
	if how != askAnswered || err == nil || !strings.Contains(err.Error(), "no time left") {
		t.Errorf("the ask ended (%+v, %v, %v), want an answer not believed for want of time", reply, how, err)
	}
	if n := stalled.asks(); n != 1 {
		t.Errorf("asked %d times, want only the boot first asked", n)
	}
}

// stallingQueue asks the first time without the asker's cancellation, so
// the reply comes back whatever the asker's deadline, and hands it over only
// once the asker's context has ended. Every later ask is forwarded.
type stallingQueue struct {
	queue.EventQueue

	mu sync.Mutex
	n  int
}

func (q *stallingQueue) Ask(ctx context.Context, subject string, request []byte, want int) ([][]byte, error) {
	q.mu.Lock()
	q.n++
	first := q.n == 1
	q.mu.Unlock()
	if !first {
		return q.EventQueue.Ask(ctx, subject, request, want)
	}
	replies, err := q.EventQueue.Ask(context.WithoutCancel(ctx), subject, request, want)
	<-ctx.Done()
	return replies, err
}

func (q *stallingQueue) asks() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.n
}

// onceQueue sends the first ask and refuses every later one, as a queue that
// stopped between them.
type onceQueue struct {
	queue.EventQueue

	mu   sync.Mutex
	sent bool
}

func (q *onceQueue) Ask(ctx context.Context, subject string, request []byte, want int) ([][]byte, error) {
	q.mu.Lock()
	sent := q.sent
	q.sent = true
	q.mu.Unlock()
	if sent {
		return nil, errors.New("the queue is not live")
	}
	return q.EventQueue.Ask(ctx, subject, request, want)
}

// TWO LIVE PROCESSES UNDER ONE MEMBER'S NODE ID ARE NO WORSE THAN ONE: node-a
// runs as two of its boots, each handed every request: either its presence's
// boot and node-a:boot-2, or, with the presence on a dead boot, boot-2 and
// boot-3. The process asked acts while its twin's `restarted`, naming itself,
// answers first. The ask follows once, so at most the two act, and any
// `restarted` answering the follow is not believed: the outcome is unknown,
// never "did not act". Each sighting is counted, and logged once per pair.
//
// Mutations, each red: that reply taken as the member's refusal; a third
// boot's reply believed, as one naming the boot first asked alone is not; the
// count dropped; the log line dropped.
func TestTwoProcessesUnderOneMemberIDActAtMostTwice(t *testing.T) {
	logs := &syncBuffer{}
	logging.Configure(slog.LevelInfo, logging.FormatText, logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })

	for name, live := range map[string][]string{
		"the presence on one of them": {testBoot("node-a"), "node-a:boot-2"},
		"the presence on a dead boot": {"node-a:boot-2", "node-a:boot-3"},
	} {
		fleet := newBrokerFleet(t)
		wire := mustBrokerWire(t, brokerRing)
		var mu sync.Mutex
		var acted []string
		stop, err := fleet.client(t).Serve(t.Context(), fleetBrokerSubject("node-a"), queue.ConcurrentAnswers,
			func(ctx context.Context, raw []byte) ([]byte, error) {
				admitted := wire.AdmitTo(raw, wire.Guard(signedasktest.Uncounted), time.Now(), nil)
				twin := live[0]
				if i := slices.Index(live, admitted.Request.Member); i >= 0 {
					mu.Lock()
					acted = append(acted, live[i])
					mu.Unlock()
					twin = live[1-i]
				}
				return wire.SealReply(brokerReply{Node: "node-a", Request: admitted.ID,
					Code: brokerCodeRestarted, Boot: twin})
			})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
		fleet.present(t, member("node-a", placement.RoleData))
		leaf := fleet.node(t, placement.NodeProfile{ID: "leaf-1",
			Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf}, nil)
		rec, err := metrics.New()
		if err != nil {
			t.Fatal(err)
		}
		leaf.metrics = rec
		lines := strings.Count(logs.String(), "fleet_broker_duplicate_boots")
		wantActed := live
		if live[0] != testBoot("node-a") {
			wantActed = live[:1]
		}
		const asks = 3
		for i := range asks {
			mu.Lock()
			before := len(acted)
			mu.Unlock()
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			_, got, err := leaf.FleetBroker().ask(ctx, askedMember{node: "node-a", owner: testBoot("node-a")},
				brokerRequest{Op: brokerOpGroup, From: "leaf-1"})
			cancel()
			mu.Lock()
			asked := slices.Clone(acted[before:])
			mu.Unlock()
			if !slices.Equal(asked, wantActed) {
				t.Errorf("%s, ask %d: acted on %v, want %v and nothing more", name, i, asked, wantActed)
			}
			if got != askAnswered || err == nil || !strings.Contains(err.Error(), "two processes answer as node-a") {
				t.Errorf("%s, ask %d: %v (%v), want the answer not believed", name, i, err, got)
			}
		}
		var counted uint64
		for _, s := range rec.Read() {
			if s.Name == metrics.BrokerDuplicateBoots && s.Attrs["member"] == "node-a" {
				counted = s.Total
			}
		}
		if counted != asks {
			t.Errorf("%s: counted %d sightings of two processes, want %d", name, counted, asks)
		}
		if got := strings.Count(logs.String(), "fleet_broker_duplicate_boots") - lines; got != 1 {
			t.Errorf("%s: logged two processes %d times for one pair, want once:\n%s", name, got, logs.String())
		}
	}
}

// A BOOT NAMED IN A TWIN'S REPLY IS LOGGED ONLY IN A BOOT'S SHAPE, as the
// estate's: one that is no boot of the member is logged as malformed.
//
// Mutation: twinBoots logs the named boot unchecked, red.
func TestABrokerTwinsMalformedBootIsLoggedAsMalformed(t *testing.T) {
	logs := &syncBuffer{}
	logging.Configure(slog.LevelInfo, logging.FormatText, logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	f := &FleetBroker{e: &Engine{}}
	for _, named := range []string{"node-b:boot-9", "node-a", "not a boot"} {
		f.twinBoots(t.Context(), "node-a", named, "node-a:boot-2")
	}
	got := logs.String()
	if strings.Contains(got, "node-b:boot-9") || strings.Contains(got, "not a boot") ||
		strings.Count(got, `boots="`+malformedBoot+` node-a:boot-2"`) != 1 {
		t.Errorf("logged %s, want each named boot as %q, once for the pair", got, malformedBoot)
	}
}

// removedSoFar is what the member has removed, read under its lock.
func (f *fakeMember) removedSoFar() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.removed)
}

// answeredQueue forwards every ask and keeps, for each, the op it asked and
// the code of the reply the member signed: what a case orders its moves by.
type answeredQueue struct {
	queue.EventQueue
	wire *brokerWire

	mu      sync.Mutex
	answers []answeredAsk
}

// answeredAsk is one ask an [answeredQueue] forwarded.
type answeredAsk struct{ op, code string }

func (q *answeredQueue) Ask(ctx context.Context, subject string, request []byte,
	want int) ([][]byte, error) {
	req := q.wire.AdmitTo(request, q.wire.Guard(signedasktest.Uncounted), time.Now(), nil).Request
	replies, err := q.EventQueue.Ask(ctx, subject, request, want)
	for _, raw := range replies {
		if reply, why, err := q.wire.OpenReply(raw, req.ID); err == nil && why == "" {
			q.mu.Lock()
			q.answers = append(q.answers, answeredAsk{op: req.Op, code: reply.Code})
			q.mu.Unlock()
		}
	}
	return replies, err
}

// codesFor is the code of every reply to an ask of op, in order.
func (q *answeredQueue) codesFor(op string) []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	var codes []string
	for _, a := range q.answers {
		if a.op == op {
			codes = append(codes, a.code)
		}
	}
	return codes
}

// A MEMBER ADMITS A BROKER REQUEST UNTIL ITS DEADLINE PLUS THE CHANNEL'S
// ALLOWANCE FOR TWO CLOCKS, by its own clock: a member whose clock stands
// ahead of the asking node's by up to twice objstore.AssumedClockSkew answers
// the group, and one further ahead refuses the request as stale.
//
// Mutation: build the channel with no allowance, red.
func TestABrokerRequestIsAdmittedUntilItsDeadlinePlusTheChannelsAllowance(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	node := fleet.node(t, member("node-a", placement.RoleData), &fakeMember{group: groupOf("node-a", "node-b")})
	wire := mustBrokerWire(t, brokerRing)
	for name, tc := range map[string]struct {
		past    time.Duration // the member's clock, past the request's deadline
		answers bool
	}{
		"a nanosecond inside the allowance": {past: twoClocks - time.Nanosecond, answers: true},
		"at the allowance":                  {past: twoClocks},
	} {
		taken := wire.Guard(signedasktest.Uncounted)
		req := brokerRequest{ID: signedask.NewID(), Deadline: time.Now().Add(time.Minute),
			Member: testBoot("node-a"), Op: brokerOpGroup, From: "leaf-1"}
		raw, err := wire.SealRequest(req)
		if err != nil {
			t.Fatal(err)
		}
		reply := node.answerBroker(t.Context(), raw, taken, req.Deadline.Add(tc.past))
		switch {
		case tc.answers && (reply.Code != "" || reply.Group == nil || reply.Request != req.ID):
			t.Errorf("%s: a group read %v past its deadline by the member's clock answered %+v, want "+
				"the group, bound to the request", name, tc.past, reply)
		case !tc.answers && (reply.Code != brokerCodeStale || reply.Group != nil):
			t.Errorf("%s: a group read %v past its deadline by the member's clock answered %+v, want "+
				"it refused as stale", name, tc.past, reply)
		}
	}
}
