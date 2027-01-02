package jetstreamtest

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/runtoken"
)

// fleetOf is the fleet credentials of a ring of keys, active the one named.
func fleetOf(t testing.TB, active string, keys ...runtoken.KeyMaterial) js.FleetAuth {
	t.Helper()
	auth, err := js.FleetAuthFrom(runtoken.Material{ActiveID: active, Keys: keys}, "jetstreamtest")
	if err != nil {
		t.Fatalf("derive fleet credentials: %v", err)
	}
	return auth
}

// operatorKey is a client option presenting the harness ring's operator key,
// loaded from a seed file exactly as the nats tool's `--nkey FILE` loads one.
func operatorKey(t testing.TB) nats.Option {
	t.Helper()
	seed, _, _, err := js.OperatorCredential(harnessRing)
	if err != nil {
		t.Fatalf("the harness ring's operator key: %v", err)
	}
	file := filepath.Join(t.TempDir(), "operator.nk")
	if err := os.WriteFile(file, append(seed, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	opt, err := nats.NkeyOptionFromSeed(file)
	if err != nil {
		t.Fatalf("read the operator key as the nats tool reads it: %v", err)
	}
	return opt
}

// refusalCount is what one member's broker has refused, by class — handed the
// refusals counted before it was installed as well.
type refusalCount struct {
	mu sync.Mutex
	n  map[js.PeerRefusal]uint64
}

func countRefusalsOf(srv *js.Server) *refusalCount {
	r := &refusalCount{n: map[js.PeerRefusal]uint64{}}
	srv.OnPeerRefused(func(p js.PeerRefusal, n uint64) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.n[p] += n
	})
	return r
}

func (r *refusalCount) of(p js.PeerRefusal) uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.n[p]
}

// eventually waits up to budget for cond, failing the case naming what it
// waited for. The counts and the routes are the wait conditions; no case
// sleeps for a fixed time and then asserts.
func eventually(t testing.TB, budget time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(budget)
	for !cond() {
		if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			t.Fatalf("waited %s for %s", budget, what)
		}
		time.Sleep(20 * time.Millisecond) //fixedwait:liveness
	}
}

// strangerMember starts a member of the named cluster routing to route,
// holding auth: what a member of ANOTHER fleet — or an impostor — looks like
// to the member it dials. It never forms a quorum, and nothing waits for one.
func strangerMember(t *testing.T, name, cluster, route string, auth js.FleetAuth) *js.Server {
	t.Helper()
	for attempt := 1; ; attempt++ {
		port := freePorts(t.Context(), t, 1)[0]
		srv, err := js.StartServer(t.Context(), js.Config{ServerName: name,
			ClusterName: cluster, ClusterHost: "127.0.0.1", ClusterPort: port,
			ClusterURLs: []string{route}, StoreDir: brokertest.TempDir(t), StoreMaxBytes: brokertest.StoreMaxBytes,
			FleetAuth: auth})
		if err == nil {
			t.Cleanup(srv.Shutdown)
			return srv
		}
		if !errors.Is(err, js.ErrRoutePortTaken) || attempt == 4 {
			t.Fatalf("start %s: %v", name, err)
		}
	}
}

// A ROUTE WITHOUT THE FLEET'S KEY IS REFUSED, and counted for what it presented.
//
// Member 0 is dialled by a nats-server that names no key (`none`), a member on
// another keyring (`unknown`) and one with other material under the fleet's own
// key id (`invalid`); member 1 by one that names the fleet's key, believes
// whatever answers and presents nothing once inside (`none`). None appears among
// the route peers of whom it dialled. The counts are the wait condition.
//
// Mutations: the router authenticator admits every route → the last joins, red;
// the routes without TLS → the second is counted by nobody, red.
func TestARouteWithoutTheFleetsKeyIsRefused(t *testing.T) {
	t.Parallel()
	c := StartCluster(t, 3, js.Config{})
	refused, inside := countRefusalsOf(c.Servers[0]), countRefusalsOf(c.Servers[1])
	cluster, toMember0 := c.Configs[0].ClusterName, routeURL(c.Configs[0].ClusterPort)

	// NATS-SERVER'S OWN, presenting nothing.
	named := fleetAuth().Identity().Link("crewlet-route/1", nil)
	named.InsecureSkipVerify, named.VerifyConnection = true, nil
	for name, dials := range map[string]struct {
		to   string
		with *tls.Config
	}{
		"rogue":    {toMember0, &tls.Config{InsecureSkipVerify: true, NextProtos: named.NextProtos}}, //nolint:gosec // a stranger's
		"intruder": {routeURL(c.Configs[1].ClusterPort), named},
	} {
		rogue, err := server.NewServer(&server.Options{ServerName: name, Host: "127.0.0.1",
			Port: -1, NoSigs: true, Cluster: server.ClusterOpts{Name: cluster, TLSConfig: dials.with, TLSTimeout: 5,
				Host: "127.0.0.1", Port: -1}, Routes: server.RoutesFromStr(dials.to)})
		if err != nil {
			t.Fatal(err)
		}
		go rogue.Start()
		t.Cleanup(func() { rogue.Shutdown(); rogue.WaitForShutdown() })
		if !rogue.ReadyForConnections(30 * time.Second) {
			t.Fatalf("the %s server never started", name)
		}
	}
	strangerMember(t, "foreign", cluster, toMember0, fleetOf(t, "k9",
		runtoken.KeyMaterial{ID: "k9", Material: "another fleet's placeholder material"}))
	strangerMember(t, "impostor", cluster, toMember0, fleetOf(t, "jetstreamtest",
		runtoken.KeyMaterial{ID: "jetstreamtest", Material: "not this fleet's material"}))

	for _, want := range []js.PeerRefusal{
		{Listener: js.ListenerRoute, Presented: js.PresentedNone},
		{Listener: js.ListenerRoute, Presented: js.PresentedUnknown},
		{Listener: js.ListenerRoute, Presented: js.PresentedInvalid},
	} {
		eventually(t, 30*time.Second, fmt.Sprintf("member 0 to count a %s/%s refusal",
			want.Listener, want.Presented), func() bool { return refused.of(want) > 0 })
	}
	none := js.PeerRefusal{Listener: js.ListenerRoute, Presented: js.PresentedNone}
	eventually(t, 30*time.Second, "member 1 to count who presents nothing inside", func() bool { return inside.of(none) > 0 })
	for _, stranger := range []string{"rogue", "foreign", "impostor", "intruder"} {
		for i, member := range c.Servers[:2] {
			if slices.Contains(member.RoutePeers(), stranger) {
				t.Errorf("%s routes to member %d: %v", stranger, i, member.RoutePeers())
			}
		}
	}
}

// A ROUTE LEARNED BY GOSSIP AUTHENTICATES TOO.
//
// Seeded 0↔1 and 2→0 only, member 1 and member 2 learn of each other through
// member 0 and dial each other themselves — a route whose URL nobody wrote, so
// the one credential it can present is the cluster block's. The full mesh
// forms.
//
// Mutation: present the credential in the explicit route URLs only → the route
// between 1 and 2 never forms, red.
func TestGossipedRoutesAuthenticate(t *testing.T) {
	t.Parallel()
	c := withFreshPorts(t.Context(), t, "gossip cluster", func(ctx context.Context, name string) (*Cluster, error) {
		ports := freePorts(ctx, t, 3)
		seeds := [][]string{{routeURL(ports[1])}, {routeURL(ports[0])}, {routeURL(ports[0])}}
		c := &Cluster{life: t}
		for i := range 3 {
			if err := c.start(ctx, t, memberConfig(js.Config{}, name, i, 3, ports[i], seeds[i]), i); err != nil {
				return c, err
			}
		}
		return c, nil
	})
	one, two := c.Configs[1].ServerName, c.Configs[2].ServerName
	eventually(t, 30*time.Second, "members 1 and 2 to route to each other by gossip", func() bool {
		return slices.Contains(c.Servers[1].RoutePeers(), two) &&
			slices.Contains(c.Servers[2].RoutePeers(), one)
	})
}

// THE FLEET STAYS WHOLE THROUGH A KEYRING ROTATION, with no step of its own.
//
// Three members on {k1}, then the runbook's steps member by member: add k2,
// flip the active key, drop k1. After EVERY restart the mesh is whole and an
// append through every member lands ([landAppend] waits as the engine's writer
// does: the stopped member may have led the stream).
//
// NOT PARALLEL: a member returns on its route port, which a cluster reserving
// ports meanwhile could take (TestARestartedMemberRejoinsAsItself).
//
// Mutations: accept only the active key and the first flipped member is
// refused; refuse the stream's subjects on its routes and no append is answered.
func TestAFleetStaysWholeThroughAKeyRotation(t *testing.T) {
	k1 := runtoken.KeyMaterial{ID: "k1", Material: "the rotation case's first placeholder material"}
	k2 := runtoken.KeyMaterial{ID: "k2", Material: "the rotation case's second placeholder material"}
	c := StartCluster(t, 3, js.Config{FleetAuth: fleetOf(t, "k1", k1)})
	clients := []*js.Queue{c.Client(t, 0), c.Client(t, 1), c.Client(t, 2)}
	spec := js.DomainStream{Name: "CREWLET_ROTATION_LOG", Subjects: []string{"crewlet.rotation.>"},
		MaxBytes: 1 << 20, Duplicates: time.Minute}
	// AS A NODE'S BOOT OPENS ONE: provisioned, then opened, which is
	// [js.Queue.DomainLog]'s contract. A restarted member's open meets the
	// election its stop may have left, and the provision's lookup is what waits
	// one out: the open alone gives up in five seconds ([jsprovision.ReadBack]).
	logs := make([]*js.DomainLog, len(clients))
	open := func(when string, i int) {
		t.Helper()
		if err := clients[i].EnsureDomainStream(t.Context(), spec); err != nil {
			t.Fatalf("%s: provision the log through member %d: %v", when, i, err)
		}
		log, err := clients[i].DomainLog(t.Context(), spec.Name)
		if err != nil {
			t.Fatalf("%s: open the log through member %d: %v", when, i, err)
		}
		logs[i] = log
	}
	for i := range clients {
		open("before the rotation", i)
	}
	whole := func(when string) {
		t.Helper()
		eventually(t, 30*time.Second, when+": every member routed to both others", func() bool {
			for i, srv := range c.Servers {
				var others []string
				for j, cfg := range c.Configs {
					if j != i {
						others = append(others, cfg.ServerName)
					}
				}
				if !routesTo(srv.RoutePeers(), others) {
					return false
				}
			}
			return true
		})
		for i, log := range logs {
			if err := landAppend(t.Context(), c, log, spec.Name, "crewlet.rotation.a",
				fmt.Sprintf("%s/%d", when, i), []byte(when)); err != nil {
				t.Fatalf("%s: a replicated append through member %d: %v", when, i, err)
			}
		}
	}
	whole("before the rotation")
	for _, step := range []struct {
		name string
		auth js.FleetAuth
	}{
		{"k2 added, k1 active", fleetOf(t, "k1", k1, k2)},
		{"k2 active", fleetOf(t, "k2", k1, k2)},
		{"k1 dropped", fleetOf(t, "k2", k2)},
	} {
		for i := range c.Servers {
			_ = clients[i].Stop(context.WithoutCancel(t.Context()))
			c.StopMember(i)
			clients[i] = c.RestartMemberWith(t, i, func(cfg *js.Config) { cfg.FleetAuth = step.auth })
			when := fmt.Sprintf("%s, member %d restarted", step.name, i)
			open(when, i)
			whole(when)
		}
	}
}

// A MEMBER ON ANOTHER KEYRING IS REFUSED, AND COUNTED BY KEY.
//
// A member on a keyring sharing no key with its peers has every dialled route
// refused, and each peer counts each as `route/unknown`. DECIDED ON EVERY DIAL,
// NEVER ON A ROUTE LIST (#803): a route is listed before the peer judges it
// (nats-server v2.15.2 route.go createRoute registers on the INFO, preceding
// the CONNECT), so only the refusal decides; the case counts on forwarders.
// NOT PARALLEL, for TestAFleetStaysWholeThroughAKeyRotation's reason.
// Mutations (each red): count nothing, admit an unknown key, count it as
// invalid, admit a counted route, or double or limiter-filter the refusals.
func TestAMemberOnAnotherKeyringIsRefusedByKey(t *testing.T) {
	c := StartPartitionableCluster(t, 3, js.Config{})
	peers := []*refusalCount{countRefusalsOf(c.Servers[0]), countRefusalsOf(c.Servers[1])}
	c.StopMember(2)
	for i := range peers {
		// THE PEERS' DIALS TO IT END AT THEIR FORWARDERS, and its own to
		// them carry nothing from before it stopped: the routes it held
		// end with it, and its forwarders open again counting from zero.
		c.drain(t, i, 2)
		c.drain(t, 2, i)
		c.reopen(t, 2, i)
	}
	c.Configs[2].FleetAuth = fleetOf(t, "k9",
		runtoken.KeyMaterial{ID: "k9", Material: "a keyring no peer holds"})
	// THE SERVER ALONE: a client of it would wait for a quorum it cannot reach.
	c.restartServer(t, 2)
	unknown := js.PeerRefusal{Listener: js.ListenerRoute, Presented: js.PresentedUnknown}
	for i, count := range peers {
		eventually(t, 30*time.Second, fmt.Sprintf("member %d to count the stranger's dials", i),
			func() bool { return count.of(unknown) > 0 })
	}
	for i, count := range peers {
		dials := c.drain(t, 2, i)
		if refused := count.of(unknown); refused != uint64(dials) {
			t.Errorf("member %d counted %d %s/%s refusals for the %d routes the member on "+
				"another keyring dialled to it", i, refused, unknown.Listener, unknown.Presented, dials)
		}
	}
}

// AN OPERATOR RESIZES A STREAM THROUGH A MEMBER'S CLIENT LISTENER.
//
// The gesture the docs prescribe before a raised stream.replicas lets a node
// start: an R1 stream created through member 0, made R3 by the nats tool on
// member 1's loopback client listener with the operator key — read back as
// three replicas. Through the plain JetStream API, which every member serves
// beside the fleet's domain, so the tool needs no domain of its own.
//
// Mutations: refuse the operator key → the connection is refused, red; leave
// the client listener unbound → there is nothing to dial, red.
func TestAnOperatorResizesAStreamThroughTheClientListener(t *testing.T) {
	t.Parallel()
	c := StartCluster(t, 3, js.Config{})
	_, member0 := memberAPI(t, c, 0)
	const name = "CREWLET_OPERATOR_PROBE"
	if _, err := member0.CreateStream(t.Context(), jetstream.StreamConfig{Name: name,
		Subjects: []string{"crewlet.operatorprobe.>"}, Replicas: 1, MaxBytes: 1 << 20}); err != nil {
		t.Fatalf("create an R1 stream through member 0: %v", err)
	}

	listener := c.Servers[1].ClientListener()
	if listener == "" {
		t.Fatal("member 1 opens no client listener")
	}
	nc, err := nats.Connect("nats://"+listener, operatorKey(t), nats.Timeout(5*time.Second))
	if err != nil {
		t.Fatalf("the operator key on member 1's client listener: %v", err)
	}
	defer nc.Close()
	tool, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	stream, err := tool.Stream(ctx, name)
	if err != nil {
		t.Fatalf("the operator reads the stream: %v", err)
	}
	cfg := stream.CachedInfo().Config
	cfg.Replicas = 3
	if _, err := tool.UpdateStream(ctx, cfg); err != nil {
		t.Fatalf("the operator resizes the stream to R3: %v", err)
	}
	info, err := member0.Stream(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.CachedInfo().Config.Replicas; got != 3 {
		t.Errorf("the stream reads %d replicas after the resize, want 3", got)
	}
}
