package jetstream

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// THE SERVER THAT ASKS FOR A MEMBER ABOUT TO START LEAVES NOTHING BEHIND: it keeps no store,
// lets nobody in from outside the host, and the member it asked neither counts it as a peer
// while it is there nor has a route to it afterwards.
//
// Mutation: count every route in routePeers, and the asked member has a peer.
func TestTheServerThatAsksIsNoPeer(t *testing.T) {
	asked := loneMember(t)
	cfg := Config{ServerName: "node-b", StoreDir: t.TempDir(), ClusterName: asked.embedded.ns.ClusterName(), ClusterPort: 7, ClusterHost: "0.0.0.0",
		ClusterAdvertise: "10.0.0.9:7", LeafPort: 8, LeafHost: "0.0.0.0", FleetAuth: testFleetAuth(),
		ClusterURLs: []string{fmt.Sprintf("nats://%s", asked.embedded.ns.ClusterAddr())}}
	if config.ValidNodeID(cfg.ServerName + askerSuffix) {
		t.Errorf("a node could be called %s%s", cfg.ServerName, askerSuffix)
	}
	auth, err := newBrokerAuth(cfg)
	if err != nil {
		t.Fatal(err)
	}
	opts, _, err := askerOptions(cfg, auth)
	if err != nil {
		t.Fatal(err)
	}
	if opts.JetStream || opts.StoreDir != "" || opts.LeafNode.Port != 0 || opts.Host != "127.0.0.1" ||
		opts.Cluster.Host != "127.0.0.1" || opts.Cluster.Port != -1 || opts.Cluster.Advertise != "" {
		t.Errorf("the asking server has JetStream: %t, a store %q, a leaf port %d, a client listener on %s and routes on %s:%d, advertised as %q",
			opts.JetStream, opts.StoreDir, opts.LeafNode.Port, opts.Host, opts.Cluster.Host, opts.Cluster.Port, opts.Cluster.Advertise)
	}
	system, leave, err := joinToAsk(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	until(t, "the asked member to have a route", func() bool { return asked.embedded.ns.NumRoutes() > 0 })
	if !system.IsConnected() {
		t.Error("the connection to ask over is closed")
	}
	if peers := asked.embedded.routePeers(); len(peers) > 0 {
		t.Errorf("the asked member counts %v as peers", peers)
	}
	leave()
	until(t, "the route to be gone", func() bool { return asked.embedded.ns.NumRoutes() == 0 })
}

// A NAME THAT GIVES NO ANSWER KEEPS NO START WAITING: the server that asks is given addresses,
// since its stop waits for every look-up it has begun, and a peer without one is left out.
func TestTheServerThatAsksLooksUpNoNames(t *testing.T) {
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
