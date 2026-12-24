package jetstream

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/linktest"
	"github.com/crewlet/crewlet/internal/queue/queuetest"
	"github.com/crewlet/crewlet/internal/runtoken"
)

// A LEAF'S QUEUE IS CERTIFIED ON THE SAME SUITE AS A MEMBER'S.
//
// A node with no `data` role joins the fleet as a leaf: its broker runs no
// JetStream, and every stream, consumer and bucket its clients use is a
// member's, reached across one leaf link in the fleet's domain. Nothing above
// internal/queue may branch on which kind of node it is on — so the only way
// to know the queue it gets behaves identically is to run every case the
// member's queue runs against it.
func TestConformanceThroughALeaf(t *testing.T) {
	t.Parallel()
	queuetest.RunWith(t, func(t *testing.T, opts ...queue.Option) queue.EventQueue {
		return openLeafConformance(t, Config{}, opts...)
	}, capabilitiesFor(func(t *testing.T, cfg Config) *Queue { return openLeafConformance(t, cfg) }))
}

// openLeafConformance is openLeafForTest at the leaf run's ack window wherever
// cfg leaves it unset.
func openLeafConformance(t *testing.T, cfg Config, opts ...queue.Option) *Queue {
	t.Helper()
	if cfg.AckWait == 0 {
		cfg.AckWait = leafAckWait
	}
	return openLeafForTest(t, cfg, opts...)
}

// leafAckWait is the leaf run's ack window, in place of testTimings' two
// seconds, which a member stalled under -race outlasts (2.7 to 6.2 s in CI):
// mail the client holds, renewed every third of the window, was redelivered.
// A lapse now takes a pause of two thirds of it, 13 s, twice queuetest's worst
// measured (6.59 s).
const leafAckWait = 20 * time.Second

// openLeafForTest starts a member with a leaf listener and a leaf joined to
// it, and returns a client of the LEAF — inspected through the member, which
// is where everything it writes actually lives. The leaf's client is built
// with opts.
func openLeafForTest(t *testing.T, cfg Config, opts ...queue.Option) *Queue {
	t.Helper()
	return openLeafAcross(t, cfg, nil, opts...)
}

// openLeafAcross is openLeafForTest whose leaf reaches its member across link,
// opened with no target, or directly when link is nil. THE MEMBER ADVERTISES THE
// LINK ([linktest.Link.To]): advertising its own listener, it handed the leaf a
// URL that a redial took past the link.
func openLeafAcross(t *testing.T, cfg Config, link *linktest.Link, opts ...queue.Option) *Queue {
	t.Helper()
	cfg = testTimings(cfg)
	// ONE KEYRING FOR BOTH: the link is admitted only on a key the member
	// holds.
	if cfg.FleetAuth.IsZero() {
		cfg.FleetAuth = testFleetAuth()
	}

	memberCfg := cfg
	memberCfg.ServerName = "member"
	memberCfg.LeafHost = "127.0.0.1"
	memberCfg.LeafPort = AnyPort
	// A MEMBER THAT SERVES LEAVES PERSISTS — it is refused otherwise — and
	// the leaf creates what it is first to use in the file store to match.
	if memberCfg.StoreDir == "" {
		memberCfg.StoreDir, memberCfg.StoreMaxBytes = brokertest.TempDir(t), brokertest.StoreMaxBytes
	}
	if link != nil {
		memberCfg.LeafAdvertise = link.Addr()
	}
	member := startTestServer(t, memberCfg)

	leafCfg := cfg
	leafCfg.ServerName = "leaf"
	listener := fmt.Sprintf("127.0.0.1:%d", member.LeafPort())
	if link != nil {
		link.To(listener)
		listener = link.Addr()
	}
	leafCfg.LeafURLs = []string{"nats-leaf://" + listener}
	// THE LEAF IS THE BROKER THIS CLIENT IS A CLIENT OF, so it is the one the
	// BrokerDown capability stops: the client's own connection then goes into
	// the reconnect loop every connection to a broker that went away does,
	// which is the outage the reachability cases certify.
	leaf := startTestServer(t, leafCfg)
	return clientUnderTest(t, leaf, member.Server, opts...)
}

// unusedPort is a loopback port nothing held a moment ago, for a leaf that has
// to find NO member listening. A member is never started on one: it binds
// [AnyPort] and is asked which port that was, because a port reserved here is
// released before the member binds it and anything else may take it between.
func unusedPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("find a free port: %v", err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// A LEAF HOLDS NOTHING, so every member setting is refused on one rather than
// ignored: each is a way of holding something, and a leaf quietly given a
// store directory is a node its operator believes is durable.
func TestALeafRefusesEveryMemberSetting(t *testing.T) {
	t.Parallel()
	leaf := Config{ServerName: "leaf", LeafURLs: []string{"nats-leaf://127.0.0.1:7422"},
		FleetAuth: testFleetAuth()}
	cases := map[string]func(*Config){
		"a cluster":       func(c *Config) { c.ClusterName = "fleet" },
		"a route port":    func(c *Config) { c.ClusterPort = 6222 },
		"route peers":     func(c *Config) { c.ClusterURLs = []string{"nats://peer:6222"} },
		"a leaf listener": func(c *Config) { c.LeafPort = 7422 },
		"a store dir":     func(c *Config) { c.StoreDir = t.TempDir() },
		"no server name":  func(c *Config) { c.ServerName = "" },
	}
	for name, mutate := range cases {
		cfg := leaf
		mutate(&cfg)
		if _, _, err := embeddedOptions(cfg, authFor(t, cfg)); err == nil {
			t.Errorf("a leaf with %s was accepted", name)
		}
	}
	// THE CONTROL: the leaf itself builds, with JetStream off and no
	// listener, or the refusals above pass on a function that refuses
	// every leaf.
	opts, scratch, err := embeddedOptions(leaf, authFor(t, leaf))
	if err != nil {
		t.Fatalf("a plain leaf was refused: %v", err)
	}
	if opts.JetStream || !opts.DontListen || scratch != "" || len(opts.LeafNode.Remotes) != 2 {
		t.Fatalf("a leaf built as JetStream=%t DontListen=%t scratch=%q remotes=%d — "+
			"want no JetStream, no listener, nothing on disk and two links",
			opts.JetStream, opts.DontListen, scratch, len(opts.LeafNode.Remotes))
	}
	// AND EACH LINK PRESENTS THE ACTIVE KEY'S LEAF NKEY, never a credential
	// in a URL; the lease link, dialling past the tunnel, waits out its dial
	// for the tunnel's term, not nats-server's one second.
	leaseLinks := 0
	for _, link := range opts.LeafNode.Remotes {
		if link.Nkey != testFleetAuth().leafSeed() {
			t.Errorf("a leaf's link in %q presents no leaf nkey of its ring", link.LocalAccount)
		}
		if link.LocalAccount == LeaseAccount {
			leaseLinks++
			if link.DialTimeout != tunnelDial {
				t.Errorf("a leaf's lease link dials for %v, want the tunnel's %v", link.DialTimeout, tunnelDial)
			}
		}
		for _, u := range link.URLs {
			if u.User != nil {
				t.Errorf("a leaf's link URL %s carries a userinfo, which is sent beside "+
					"the nkey in clear", u.Host)
			}
		}
	}
	if leaseLinks != 1 {
		t.Errorf("a leaf holds %d links in %s, want one", leaseLinks, LeaseAccount)
	}
}

// EVERY MEMBER SERVES THE FLEET'S DOMAIN, or a leaf has no JetStream to
// address across its link.
func TestEveryMemberServesTheFleetsDomain(t *testing.T) {
	t.Parallel()
	for name, cfg := range map[string]Config{
		"solo": {},
		"clustered": {ClusterName: "fleet", ServerName: "a", ClusterPort: 6222,
			FleetAuth: testFleetAuth()},
		// A LEAF LISTENER NEEDS A STORE DIRECTORY: the nodes joining it
		// keep nothing, so this member keeps everything they do.
		"with a leaf listener": {ServerName: "a", LeafPort: 7422, StoreDir: t.TempDir(),
			FleetAuth: testFleetAuth()},
	} {
		opts, scratch, err := embeddedOptions(cfg, authFor(t, cfg))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		removeScratch(scratch)
		if opts.JetStreamDomain != jsapi.Domain {
			t.Errorf("a %s member serves domain %q, want %q", name,
				opts.JetStreamDomain, jsapi.Domain)
		}
	}
}

// A MEMBER ASKED FOR ANY LEAF PORT BINDS ONE AND SAYS WHICH, and the port it
// names is the one accepting. A member with no leaf listener names none, and a
// negative port other than [AnyPort] is refused rather than handed to
// nats-server as a port to bind.
func TestAMemberOnAnyLeafPortSaysWhichItBound(t *testing.T) {
	t.Parallel()
	member, err := StartServer(t.Context(), testTimings(Config{ServerName: "member",
		LeafHost: "127.0.0.1", LeafPort: AnyPort, StoreDir: brokertest.TempDir(t),
		StoreMaxBytes: brokertest.StoreMaxBytes, FleetAuth: testFleetAuth()}))
	if err != nil {
		t.Fatalf("start a member on any leaf port: %v", err)
	}
	t.Cleanup(member.Shutdown)
	port := member.LeafPort()
	if port <= 0 {
		t.Fatalf("a member asked for any leaf port names %d, so no leaf can be "+
			"told where to join it", port)
	}
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 5*time.Second)
	if err != nil {
		t.Fatalf("the leaf port the member named, %d, accepts nothing: %v", port, err)
	}
	_ = conn.Close()

	plain, err := StartServer(t.Context(), testTimings(Config{}))
	if err != nil {
		t.Fatalf("start a member with no leaf listener: %v", err)
	}
	t.Cleanup(plain.Shutdown)
	if got := plain.LeafPort(); got != 0 {
		t.Errorf("a member with no leaf listener names leaf port %d", got)
	}

	negative := Config{ServerName: "member", LeafPort: -2, StoreDir: t.TempDir(),
		FleetAuth: testFleetAuth()}
	if _, _, err := embeddedOptions(negative, authFor(t, negative)); err == nil {
		t.Error("a leaf port of -2 was accepted")
	}
}

// A MEMBER WHOSE LEAF PORT SOMEBODY HOLDS IS REFUSED AS ITS LEAF PORT, named
// by the setting and the sentinel of the leaf listener, never the route
// listener's: a member with no cluster block has no route port to blame.
func TestATakenLeafPortIsNamedAsTheLeafPort(t *testing.T) {
	t.Parallel()
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("hold a port: %v", err)
	}
	defer held.Close()
	port := held.Addr().(*net.TCPAddr).Port

	member, err := StartServer(t.Context(), testTimings(Config{ServerName: "member",
		LeafHost: "127.0.0.1", LeafPort: port, StoreDir: brokertest.TempDir(t),
		StoreMaxBytes: brokertest.StoreMaxBytes, FleetAuth: testFleetAuth()}))
	if err == nil {
		member.Shutdown()
		t.Fatalf("a member started on leaf port %d, which something else holds", port)
	}
	if !errors.Is(err, ErrLeafPortTaken) {
		t.Errorf("a held leaf port answered %v, want %v", err, ErrLeafPortTaken)
	}
	if errors.Is(err, ErrRoutePortTaken) {
		t.Errorf("a held leaf port is reported as a route port: %v", err)
	}
	if want := fmt.Sprintf("stream.leaf.port %d", port); !strings.Contains(err.Error(), want) {
		t.Errorf("the refusal does not name %q, the setting to change: %v", want, err)
	}
}

// A LEAF THAT CANNOT REACH A MEMBER SAYS SO, rather than booting and then
// timing out on its first stream with a message about the stream — and what
// it says is the SETTING to fix.
//
// That sentence is reached only when the leaf's own wait runs out (sixty
// seconds in production), so the wait is shortened on the server itself and
// the caller's context left long: cut short by the caller, the wait ends with
// the caller's deadline and names nothing. "leaf" alone is no assertion: every
// error this wait returns contains it.
func TestALeafWithNoMemberToReachNamesTheLink(t *testing.T) {
	t.Parallel()
	cfg := testTimings(Config{
		ServerName: "edge-1",
		LeafURLs:   []string{fmt.Sprintf("nats-leaf://127.0.0.1:%d", unusedPort(t))},
		FleetAuth:  testFleetAuth(),
	})
	e, err := startEmbedded(t.Context(), cfg)
	if err != nil {
		t.Fatalf("start the leaf: %v", err)
	}
	t.Cleanup(e.shutdown)
	e.ready = readiness{timeout: 300 * time.Millisecond, poll: 10 * time.Millisecond,
		ask: 100 * time.Millisecond}

	q, err := newQueueOn(t.Context(), cfg, e, false, queue.Resolve())
	if err == nil {
		_ = q.Stop(context.WithoutCancel(t.Context()))
		t.Fatal("a leaf with no member listening opened a queue")
	}
	for _, want := range []string{"stream.leaf.urls", "made no link to any member",
		"secrets.keys id \"jetstream-test\"", "broker_peer_refused"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q, so an operator is not told "+
				"which setting reaches no member:\n%v", want, err)
		}
	}
}

// A LEAF WHOSE LINK IS DOWN SAYS SO, while its own connection still reads as
// healthy. The connection is to the broker in this process, which stays up when
// the member across the link goes away — so a readiness check that asked only
// the connection would call a leaf that can reach no stream ready. And a
// stopped client is not linked to anything.
func TestALeafReportsItsLinkGoingDown(t *testing.T) {
	t.Parallel()
	cfg := testTimings(Config{FleetAuth: testFleetAuth()})
	memberCfg := cfg
	memberCfg.ServerName = "member"
	memberCfg.LeafHost = "127.0.0.1"
	// ON [AnyPort], AND ASKED WHICH: [unusedPort] says why.
	memberCfg.LeafPort = AnyPort
	memberCfg.StoreDir, memberCfg.StoreMaxBytes = brokertest.TempDir(t), brokertest.StoreMaxBytes
	member, err := StartServer(t.Context(), memberCfg)
	if err != nil {
		t.Fatalf("start the member: %v", err)
	}
	t.Cleanup(member.Shutdown)

	leafCfg := cfg
	leafCfg.ServerName = "leaf"
	leafCfg.LeafURLs = []string{fmt.Sprintf("nats-leaf://127.0.0.1:%d", member.LeafPort())}
	leaf, err := StartServer(t.Context(), leafCfg)
	if err != nil {
		t.Fatalf("start the leaf: %v", err)
	}
	t.Cleanup(leaf.Shutdown)
	q, err := leaf.Client(t.Context())
	if err != nil {
		t.Fatalf("leaf client: %v", err)
	}

	if err := q.Link(); err != nil {
		t.Fatalf("a leaf linked to a running member reports %v", err)
	}
	member.Shutdown()
	deadline := time.Now().Add(10 * time.Second)
	for q.Link() == nil {
		if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			t.Fatal("a leaf whose only member shut down still reports its link up")
		}
		time.Sleep(10 * time.Millisecond) //fixedwait:liveness
	}
	if err := q.Link(); !strings.Contains(err.Error(), "leaf") {
		t.Errorf("the link error %q does not name the leaf link", err)
	}

	if err := q.Stop(context.WithoutCancel(t.Context())); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := q.Link(); !errors.Is(err, ErrClosed) {
		t.Errorf("a stopped client reports its link as %v, want ErrClosed", err)
	}
}

// A MEMBER'S BROKER IS IN ITS OWN PROCESS, so its client is linked for as long
// as it runs.
func TestAMemberIsLinkedWhileItRuns(t *testing.T) {
	t.Parallel()
	q := openForTest(t, Config{})
	if err := q.Link(); err != nil {
		t.Errorf("a solo member's client reports %v", err)
	}
}

// A LEAF LINKS ONLY WITH A KEY ITS MEMBER HOLDS, AND ANY KEY OF ITS RING DOES.
//
// A member on {k1, k2} — mid-rotation, k2 active — links a leaf presenting k1
// and one presenting k2 at once: every node accepts every key of its ring, so
// a rotation moves the fleet with no step of its own. A leaf on a ring the
// member holds no key of does not link, and its boot fails naming the key it
// presented, since from the leaf a member that refused it looks exactly like a
// member that is not there; the member counts the refusal as `leaf/unknown`.
//
// Mutations: accept any leaf nkey → the k9 leaf links, red; verify a leaf
// against the active key only → the k1 leaf never links, red; count nothing →
// the member's count, red.
func TestALeafLinksOnlyWithAKeyItsMemberHolds(t *testing.T) {
	t.Parallel()
	k1 := runtoken.KeyMaterial{ID: "k1", Material: "the leaf cases' first placeholder material"}
	k2 := runtoken.KeyMaterial{ID: "k2", Material: "the leaf cases' second placeholder material"}
	k9 := runtoken.KeyMaterial{ID: "k9", Material: "another fleet's placeholder material"}
	ring := func(active string, keys ...runtoken.KeyMaterial) FleetAuth {
		return fleetAuthOf(t, runtoken.Material{ActiveID: active, Keys: keys})
	}

	member := startTestServer(t, testTimings(Config{ServerName: "member",
		LeafHost: "127.0.0.1", LeafPort: AnyPort, StoreDir: brokertest.TempDir(t),
		StoreMaxBytes: brokertest.StoreMaxBytes, FleetAuth: ring("k2", k1, k2)}))
	var mu sync.Mutex
	refused := map[PeerRefusal]uint64{}
	member.OnPeerRefused(func(r PeerRefusal, n uint64) {
		mu.Lock()
		defer mu.Unlock()
		refused[r] += n
	})
	urls := []string{fmt.Sprintf("nats-leaf://127.0.0.1:%d", member.LeafPort())}

	// BOTH KEYS OF THE MEMBER'S RING, AT ONCE: each leaf's client waits for
	// its link and for the fleet's JetStream across it.
	for _, leaf := range []struct {
		name string
		auth FleetAuth
	}{
		{"leaf-k1", ring("k1", k1)},
		{"leaf-k2", ring("k2", k2)},
	} {
		srv := startTestServer(t, testTimings(Config{ServerName: leaf.name,
			LeafURLs: urls, FleetAuth: leaf.auth}))
		q, err := srv.Client(t.Context())
		if err != nil {
			t.Fatalf("%s, presenting a key the member holds, did not reach the fleet: %v",
				leaf.name, err)
		}
		t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	}

	// A KEY THE MEMBER DOES NOT HOLD LINKS NOWHERE, and the leaf says which
	// key it presented.
	strangerCfg := testTimings(Config{ServerName: "leaf-k9", LeafURLs: urls,
		FleetAuth: ring("k9", k9)})
	stranger, err := startEmbedded(t.Context(), strangerCfg)
	if err != nil {
		t.Fatalf("start the stranger leaf: %v", err)
	}
	t.Cleanup(stranger.shutdown)
	stranger.ready = readiness{timeout: 2 * time.Second, poll: 20 * time.Millisecond,
		ask: 200 * time.Millisecond}
	q, err := newQueueOn(t.Context(), strangerCfg, stranger, false, queue.Resolve())
	if err == nil {
		_ = q.Stop(context.WithoutCancel(t.Context()))
		t.Fatal("a leaf presenting a key its member does not hold reached the fleet")
	}
	if !strings.Contains(err.Error(), `secrets.keys id "k9"`) {
		t.Errorf("the stranger's boot does not name the key it presented:\n%v", err)
	}
	if n := stranger.ns.NumLeafNodes(); n != 0 {
		t.Errorf("the stranger holds %d leaf link(s)", n)
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		mu.Lock()
		n := refused[PeerRefusal{ListenerLeaf, PresentedUnknown}]
		mu.Unlock()
		if n > 0 {
			break
		}
		if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			t.Fatalf("the member counted %v, want the stranger's leaf/unknown", refused)
		}
		time.Sleep(20 * time.Millisecond) //fixedwait:liveness
	}
}
