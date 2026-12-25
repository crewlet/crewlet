package jetstream

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sync"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/jsapi"
)

// A GUEST is a server of this process that joins the fleet's cluster with this node's keys
// and peers while the node's own member doesn't run: how a node whose engine can't start
// reaches what the fleet shares ([OpenGuest]). It runs no JetStream and holds nothing, so it
// can come and go without the others noticing.

// guestMark follows the node's own name in a guest's. No node id has it (config.ValidNodeID),
// and none counts such a server as a peer ([embeddedServer.routePeers]).
const guestMark = "~"

// guestName is what a guest of the node called name is called. NEVER AS THE NODE'S OWN SERVER,
// which may run elsewhere, or start before the members have dropped its guest: a member refuses
// a second route to a server of one name, and gives up a leaf's link for a newer one.
func guestName(name string) string { return name + guestMark + "guest" }

// guestDomain is a guest's JetStream domain, though it runs none. A MEMBER COUNTS EVERY
// SERVER OF ITS OWN DOMAIN OR OF NO DOMAIN (nats-server v2.15.4, events.go sameDomain), one
// that has left too, and with one there that runs no JetStream a member that starts cold lowers
// the metadata group to those that do (jetstream_cluster.go, AdjustBootClusterSize). Measured
// without a domain: with three of these beside them, two of five members made themselves a group
// of two within a second and took writes, and a stream the other three had made meanwhile was
// gone once they were back. No member has this domain: theirs is a constant it is longer than.
const guestDomain = jsapi.Domain + "-guest"

// nameWait bounds the look-up of the peers' names. Resolvers wait five seconds and more for a
// name server that is gone, and a name server that is there answers within milliseconds.
const nameWait = time.Second

// joinAsGuest starts a guest, and waits until it can have a route.
//
// ITS LISTENERS ARE LOOPBACK'S, on ports the OS picks: nats-server opens a route only once
// both are open (server.go Start, v2.15.4). The members pass its address on to each other,
// so one that it has no route to yet may dial it once, in vain. It has no logger, since its
// lines would read as those of the node's own server, which isn't running: what went wrong is
// in the error.
func joinAsGuest(ctx context.Context, cfg Config) (*embeddedServer, error) {
	auth, err := newBrokerAuth(cfg)
	if err != nil {
		return nil, err
	}
	opts, scratch, err := guestOptions(cfg, auth)
	if err != nil {
		return nil, err
	}
	opts.Routes = byAddress(ctx, net.DefaultResolver.LookupHost, opts.Routes)
	ns, err := server.NewServer(opts)
	if err != nil {
		removeScratch(scratch)
		return nil, fmt.Errorf("configure the guest server: %w", err)
	}
	started := make(chan struct{})
	e := &embeddedServer{ns: ns, started: started, scratch: scratch, auth: auth}
	if err = auth.bind(ns); err != nil {
		close(started)
		e.shutdown()
		return nil, err
	}
	go func() {
		defer close(started)
		ns.Start()
	}()
	until, bounded := ctx.Deadline()
	if !bounded {
		until = time.Now().Add(listenTimeout)
	}
	if !ns.ReadyForConnections(time.Until(until)) {
		e.shutdown()
		return nil, errors.New("the guest server opened no listeners in time")
	}
	return e, nil
}

// guestOptions is the member's own options, less all it holds and lets in.
func guestOptions(cfg Config, auth *brokerAuth) (*server.Options, string, error) {
	opts, scratch, err := embeddedOptions(cfg, auth)
	if err != nil {
		return nil, "", err
	}
	opts.ServerName = guestName(opts.ServerName)
	opts.JetStream, opts.JetStreamDomain, opts.StoreDir = false, guestDomain, ""
	opts.Cluster.Host, opts.Cluster.Port, opts.Cluster.Advertise = "127.0.0.1", server.RANDOM_PORT, ""
	opts.LeafNode = server.LeafNodeOpts{}
	return opts, scratch, nil
}

// byAddress is routes with an address in place of each peer's name, and without the peers whose
// name gave none within nameWait. A server that stops waits for the look-ups and dials it has
// begun (server.go Shutdown, v2.15.4): nothing bounds the first, and one second the second.
func byAddress(ctx context.Context, lookup func(context.Context, string) ([]string, error), routes []*url.URL) []*url.URL {
	ctx, cancel := context.WithTimeout(ctx, nameWait)
	defer cancel()
	found := make([][]string, len(routes))
	var all sync.WaitGroup
	for i, r := range routes {
		all.Go(func() {
			if addresses, err := lookup(ctx, r.Hostname()); err == nil { // An address answers for itself.
				found[i] = addresses
			}
		})
	}
	all.Wait()
	var out []*url.URL
	for i, r := range routes {
		for _, address := range found[i] {
			at := *r
			at.Host = net.JoinHostPort(address, r.Port())
			out = append(out, &at)
		}
	}
	return out
}

// ErrNoFleet is a node whose broker has no other member to join: it runs alone, or its
// configuration names none.
var ErrNoFleet = errors.New("jetstream: this node's broker knows of no other to join")

// OpenGuest is [OpenCoordination] for a node whose own engine can't run its broker, however
// long that lasts, over whichever way the node reaches the fleet: a dial to an external broker, a
// leaf's link, or, for a member, a guest in the cluster. NOTHING OF THE NODE'S OWN IS TAKEN: no
// store, no lock and no port, which the engine's next start needs. It waits until the fleet
// answers, or ctx ends.
func OpenGuest(ctx context.Context, cfg Config) (*Coordination, error) {
	if cfg.URL != "" {
		return OpenCoordination(ctx, cfg)
	}
	if len(cfg.LeafURLs) > 0 {
		cfg.ServerName = guestName(cfg.ServerName)
		return OpenCoordination(ctx, cfg)
	}
	if len(cfg.ClusterURLs) == 0 {
		return nil, ErrNoFleet
	}
	guest, err := joinAsGuest(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("join the fleet's broker: %w", err)
	}
	// ITS ACCOUNT'S JETSTREAM, never the fleet's domain: only a server of a domain answers to
	// its name, and one that runs none passes on what its account asks (nats-server v2.15.4,
	// server.go start, "mixed mode").
	c := &Coordination{owned: guest, api: jsapi.Account(), where: "the fleet's broker, as a guest of its cluster"}
	if err = c.connect(); err != nil {
		c.Close()
		return nil, err
	}
	reached := func() bool { return len(guest.routePeers()) > 0 }
	if answered, last := guest.awaitAnswer(ctx, c.js, reached); !answered {
		if last == nil {
			last = fmt.Errorf("none could be reached: stream.cluster.peers names none that is up, a firewall "+
				"is between them, or each refused this node's key (it presents secrets.keys id %q; see "+
				"broker_peer_refused on the members)", guest.presentedKey())
		}
		c.Close()
		return nil, fmt.Errorf("no member of the fleet's broker answered: %w", last)
	}
	return c, nil
}
