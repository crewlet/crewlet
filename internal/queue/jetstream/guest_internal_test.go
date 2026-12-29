package jetstream

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// A GUEST LEAVES NOTHING BEHIND: it keeps no store, lets nobody in from outside the host, and
// the member it is routed to neither counts it as a peer while it is there nor has a route to
// it afterwards. A node's two guests may be there at once.
//
// Mutation: count every route in routePeers, and the member has a peer; or give both guests one
// name, and the second gets no route.
func TestAGuestIsNoPeer(t *testing.T) {
	member := loneMember(t)
	cfg := Config{ServerName: "node-b", StoreDir: t.TempDir(), ClusterName: member.embedded.ns.ClusterName(), ClusterPort: 7, ClusterHost: "0.0.0.0",
		ClusterAdvertise: "10.0.0.9:7", LeafPort: 8, LeafHost: "0.0.0.0", FleetAuth: testFleetAuth(),
		ClusterURLs: []string{fmt.Sprintf("nats://%s", member.embedded.ns.ClusterAddr())}}
	auth, err := newBrokerAuth(cfg)
	if err != nil {
		t.Fatal(err)
	}
	opts, _, err := guestOptions(cfg, auth, guestToReach)
	if err != nil {
		t.Fatal(err)
	}
	guests := []string{guestName(cfg.ServerName, guestToAsk), guestName(cfg.ServerName, guestToReach)}
	for _, name := range guests {
		if config.ValidNodeID(name) {
			t.Errorf("a node could be called %s", name)
		}
	}
	if opts.JetStream || opts.StoreDir != "" || opts.LeafNode.Port != 0 || opts.Host != "127.0.0.1" ||
		opts.Cluster.Host != "127.0.0.1" || opts.Cluster.Port != -1 || opts.Cluster.Advertise != "" {
		t.Errorf("a guest has JetStream: %t, a store %q, a leaf port %d, a client listener on %s and routes on %s:%d, advertised as %q",
			opts.JetStream, opts.StoreDir, opts.LeafNode.Port, opts.Host, opts.Cluster.Host, opts.Cluster.Port, opts.Cluster.Advertise)
	}
	guest, err := joinAsGuest(t.Context(), cfg, guestToReach)
	if err != nil {
		t.Fatal(err)
	}
	system, leave, err := joinToAsk(t.Context(), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	until(t, "the member to have a route to each", func() bool {
		routes, err := member.embedded.ns.Routez(nil)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, r := range routes.Routes {
			names = append(names, r.RemoteName)
		}
		slices.Sort(names)
		return slices.Equal(slices.Compact(names), guests)
	})
	if !system.IsConnected() {
		t.Error("the connection to ask over is closed")
	}
	if peers := member.embedded.routePeers(); len(peers) > 0 {
		t.Errorf("the member counts %v as peers", peers)
	}
	leave()
	guest.shutdown()
	until(t, "the routes to be gone", func() bool { return member.embedded.ns.NumRoutes() == 0 })
}

// A GUEST CUTS NOBODY OFF. Its node may run elsewhere after all, and a member gives up a leaf's
// link for a newer one of the same name.
//
// Mutation: call a leaf's guest what its node's own server is called.
func TestALeafsGuestLeavesItsNodesLinkAlone(t *testing.T) {
	t.Parallel()
	cfg := testTimings(Config{FleetAuth: testFleetAuth()})
	memberCfg := cfg
	memberCfg.ServerName, memberCfg.LeafHost, memberCfg.LeafPort = "member", "127.0.0.1", AnyPort
	memberCfg.StoreDir, memberCfg.StoreMaxBytes = brokertest.TempDir(t), brokertest.StoreMaxBytes
	member := startTestServer(t, memberCfg)
	leafCfg := cfg
	leafCfg.ServerName, leafCfg.LeafURLs = "leaf", []string{fmt.Sprintf("nats-leaf://127.0.0.1:%d", member.LeafPort())}
	leaf := startTestServer(t, leafCfg)
	clientOf(t, leaf) // Waits until it is linked.
	linked := linkID(leaf.embedded, server.DEFAULT_GLOBAL_ACCOUNT)

	guest, err := OpenGuest(t.Context(), leafCfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(guest.Close)
	leafz, err := member.embedded.ns.Leafz(&server.LeafzOptions{Account: server.DEFAULT_GLOBAL_ACCOUNT})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, l := range leafz.Leafs {
		names = append(names, l.Name)
	}
	slices.Sort(names)
	// Each has a link for every account it uses.
	if names = slices.Compact(names); !slices.Equal(names, []string{"leaf", guestName("leaf", guestToReach)}) {
		t.Errorf("the member is linked to %q, want the node beside its guest", names)
	}
	if now := linkID(leaf.embedded, server.DEFAULT_GLOBAL_ACCOUNT); linked == 0 || now != linked {
		t.Errorf("the node's own link was %d and is %d now", linked, now)
	}
}

// A GUEST'S ANSWER IS OVER ONCE ITS ASKER SAYS IT HAS IT, and every asker says so. The guest's own
// server, which it stops next, may hold the answer still.
//
// Mutation: withdraw once the answer is sent, or have an asker say nothing.
func TestAGuestsAnswerIsOverOnceItsAskerHasIt(t *testing.T) {
	t.Parallel()
	q, ctx := openForTest(t, Config{}), t.Context()
	const guests, others = "crewlet.test.guests", "crewlet.test.others"
	withdraw, err := (&Coordination{conn: q.nc}).Serve(ctx, guests, queue.ConcurrentAnswers,
		func(context.Context, []byte) ([]byte, error) { return []byte("yes"), nil })
	if err != nil {
		t.Fatal(err)
	}
	mailbox, err := q.nc.SubscribeSync(nats.NewInbox())
	if err == nil {
		err = q.nc.PublishRequest(guests, mailbox.Subject, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	answer, err := mailbox.NextMsg(flushBudget)
	if err != nil {
		t.Fatalf("the guest answers nothing: %v", err)
	}
	atOnce, cancel := context.WithCancel(ctx)
	cancel()
	if err := withdraw(atOnce); !errors.Is(err, context.Canceled) {
		t.Errorf("the guest withdrew (%v) before its asker said that it has the answer", err)
	}
	if err := answer.Respond(nil); err != nil {
		t.Fatalf("the answer asks nobody whether it is there: %v", err)
	}
	if err := withdraw(ctx); err != nil {
		t.Errorf("the guest withdraws once its asker has the answer: %v", err)
	}

	heard := make(chan error, 1)
	if _, err := q.nc.Subscribe(others, func(msg *nats.Msg) {
		_, err := q.nc.Request(msg.Reply, []byte("yes"), flushBudget)
		heard <- err
	}); err != nil {
		t.Fatal(err)
	}
	if replies, err := q.Ask(ctx, others, nil, 1); err != nil || len(replies) != 1 {
		t.Fatalf("%d replies (%v), want one", len(replies), err)
	}
	if err := <-heard; err != nil {
		t.Errorf("an asker that has its answer doesn't say so: %v", err)
	}
}

// A NAME THAT GIVES NO ANSWER KEEPS NOBODY WAITING: a guest is given addresses, since its
// stop waits for every look-up it has begun, and a peer without one is left out.
func TestAGuestLooksUpNoNames(t *testing.T) {
	t.Parallel()
	peers, err := routeURLs([]string{"nats://node-a.example.com:6222", "nats://silent.example.com:6222",
		"nats://unknown.example.com:6222", "nats://[2001:db8::7]:6223"}, "route", "key")
	if err != nil {
		t.Fatal(err)
	}
	lookup := func(ctx context.Context, host string) ([]string, error) {
		switch host {
		case "node-a.example.com":
			return []string{"192.0.2.1", "2001:db8::1"}, nil
		case "silent.example.com":
			<-ctx.Done()
			return nil, ctx.Err()
		case "2001:db8::7":
			return []string{host}, nil
		}
		return nil, errors.New("no such host")
	}
	var got []string
	for _, r := range byAddress(t.Context(), lookup, peers) {
		got = append(got, r.String())
	}
	want := []string{"nats://route:key@192.0.2.1:6222", "nats://route:key@[2001:db8::1]:6222", "nats://route:key@[2001:db8::7]:6223"}
	if !slices.Equal(got, want) {
		t.Errorf("it dials %q, want %q", got, want)
	}
}

// WHY THE FLEET CAN'T BE ASKED IS WHAT IT SAID, never that whoever asked had no time left: that
// one knows, and the last ask may be the one it cut short.
//
// Mutation: keep what every ask ended with.
func TestAWaitCutShortKeepsWhatTheFleetSaid(t *testing.T) {
	t.Parallel()
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	said, asks := errors.New("nobody leads"), 0
	e := &embeddedServer{ready: readiness{timeout: time.Minute, poll: time.Millisecond, ask: time.Minute}}
	answered, last := e.awaitAnswer(ctx, askedOnly{ask: func(ctx context.Context) error {
		if asks++; asks == 1 {
			return said
		}
		leave()
		<-ctx.Done()
		return ctx.Err()
	}}, func() bool { return true })
	if answered || !errors.Is(last, said) {
		t.Errorf("after %d asks: answered %v, and the last thing said was %v, want %v", asks, answered, last, said)
	}
}

// askedOnly is a JetStream that is asked for its account's info alone.
type askedOnly struct {
	jetstream.JetStream
	ask func(context.Context) error
}

func (a askedOnly) AccountInfo(ctx context.Context) (*jetstream.AccountInfo, error) {
	return nil, a.ask(ctx)
}

// NOBODY WAITS FOR A FLEET THAT ISN'T THERE: a member asks whether it may join only where another one listens, and where none does it finds
// that out at once, whatever its peers are called.
//
// Mutations: take one that refuses for one that listens; wait for every peer although one listens.
func TestAMemberAsksOnlyWhereAnotherListens(t *testing.T) {
	t.Parallel()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	gone, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	down := "nats://" + gone.Addr().String()
	if err := gone.Close(); err != nil {
		t.Fatal(err)
	}
	up := "nats://" + listener.Addr().String()
	for name, tc := range map[string]struct {
		peers   []string
		listens bool
	}{
		"nobody is named":              {},
		"one that is down":             {peers: []string{down}},
		"one that can't be an address": {peers: []string{"nats://[::1"}},
		"one that is up":               {peers: []string{up}, listens: true},
		"one of them is up":            {peers: []string{down, " " + up}, listens: true},
	} {
		if got := anyListens(t.Context(), tc.peers); got != tc.listens {
			t.Errorf("%s: somebody listens: %v, want %v", name, got, tc.listens)
		}
	}
}
