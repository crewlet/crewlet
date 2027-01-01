package jetstream

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/logging"
)

// A GUEST is a server of this process that joins the fleet's cluster with this node's keys
// and peers while the node's own member doesn't run: how a member that is about to start asks
// whether it may ([askToJoin]) and what the others' copies hold ([joinToAsk]), and how a node
// whose engine can't start reaches what the fleet shares ([OpenGuest]). It runs no JetStream and
// holds nothing, so it can come and go without the others noticing.

// guestMark follows the node's own name in a guest's, and what the guest is there for follows
// the mark. No node id has it (config.ValidNodeID), and none counts such a server as a peer
// ([embeddedServer.routePeers]).
const guestMark = "~"

const (
	guestToAsk   = guestMark + "asks"
	guestToReach = guestMark + "guest"
	guestToWait  = guestMark + "waits"
)

// guestName is what a guest of the node called name is called. NEVER AS THE NODE'S OWN SERVER,
// which may run elsewhere, or start before the members have dropped its guest: a member refuses
// a second route to a server of one name, and gives up a leaf's link for a newer one. Nor as the
// node's other guest: the engine's next start asks while the one that told of its failure may
// still be there.
func guestName(name, purpose string) string { return name + purpose }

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
func joinAsGuest(ctx context.Context, cfg Config, purpose string) (*embeddedServer, error) {
	auth, err := newBrokerAuth(cfg)
	if err != nil {
		return nil, err
	}
	opts, scratch, err := guestOptions(cfg, auth, purpose)
	if err != nil {
		return nil, err
	}
	if purpose != guestToWait { // Which has minutes for a name to be there.
		opts.Routes = byAddress(ctx, net.DefaultResolver.LookupHost, opts.Routes)
	}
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
func guestOptions(cfg Config, auth *brokerAuth, purpose string) (*server.Options, string, error) {
	opts, scratch, err := embeddedOptions(cfg, auth)
	if err != nil {
		return nil, "", err
	}
	opts.ServerName = guestName(opts.ServerName, purpose)
	opts.JetStream, opts.JetStreamDomain, opts.StoreDir = false, guestDomain, ""
	if purpose != guestToWait {
		opts.Cluster.Host, opts.Cluster.Port, opts.Cluster.Advertise = "127.0.0.1", server.RANDOM_PORT, ""
	}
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

const (
	// joinAskFor bounds what a member asks before its server starts, the guest's start included, as long as it may ask
	// about its short copies (internal/shortcopy). A fleet that runs answers within a fraction of a second. One that
	// starts as a whole can't until most of it runs, so its later members wait this out once.
	joinAskFor = 4 * time.Second

	// listenWait bounds the look for a member that listens at all: a dial to one takes a round trip, and one to a
	// machine that is off gets no answer.
	listenWait = time.Second
)

// askToJoin asks the other members, as a guest of theirs, whether this one may join ([Config.MayJoin]), and answers the
// guest for what else is to be asked: nil where nobody was asked, or none of them answered.
func askToJoin(ctx context.Context, cfg Config) (*Coordination, error) {
	if cfg.MayJoin == nil && cfg.MayMeet == nil || !anyListens(ctx, cfg.ClusterURLs) {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, joinAskFor)
	defer cancel()
	guest, err := guestOfMembers(ctx, cfg, guestToAsk, cfg.MayMeet)
	if no, is := errors.AsType[*unwelcome](err); is {
		return nil, no.error
	}
	if err != nil {
		logging.Get("queue.jetstream").Info("join_unasked", "server", cfg.ServerName, "error", err,
			"detail", "no other member answered in time, as none can while too few of them run, so this one joins without having "+
				"asked whether it may")
		return nil, nil
	}
	if cfg.MayJoin != nil {
		if err = cfg.MayJoin(ctx, guest.js); err != nil {
			guest.Close()
			return nil, err
		}
	}
	return guest, nil
}

// unwelcome is what [Config.MayMeet] ended a guest's stay with.
type unwelcome struct{ error }

// anyListens is whether any of peers takes a connection within listenWait.
func anyListens(ctx context.Context, peers []string) bool {
	ctx, cancel := context.WithTimeout(ctx, listenWait)
	defer cancel()
	takes := make(chan bool, len(peers))
	for _, peer := range peers {
		go func() {
			at, err := url.Parse(strings.TrimSpace(peer))
			if err != nil {
				takes <- false // Which the member's own start refuses.
				return
			}
			conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", at.Host)
			if err == nil {
				_ = conn.Close()
			}
			takes <- err == nil
		}()
	}
	for range peers {
		if <-takes {
			return true
		}
	}
	return false
}

// joinToAsk connects to a guest's system account: the other members answer that account alone, and only over a route. It
// is guest's, or that of a new one where that is nil, which leaves again with what this returns beside the connection.
func joinToAsk(ctx context.Context, cfg Config, guest *Coordination) (*nats.Conn, func(), error) {
	leave := func() {}
	if guest == nil {
		own, err := joinAsGuest(ctx, cfg, guestToAsk)
		if err != nil {
			return nil, nil, err
		}
		guest = &Coordination{owned: own}
		leave = guest.Close
	}
	system, err := guest.owned.auth.system.connect(guest.owned.ns)
	if err != nil {
		leave()
		return nil, nil, err
	}
	return system, func() {
		system.Close()
		leave()
	}, nil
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
		cfg.ServerName = guestName(cfg.ServerName, guestToReach)
		return OpenCoordination(ctx, cfg)
	}
	if len(cfg.ClusterURLs) == 0 {
		return nil, ErrNoFleet
	}
	return guestOfMembers(ctx, cfg, guestToReach, nil)
}

// guestOfMembers is a guest in the cluster, there for purpose, once a member answers it, unless mayMeet ends that ([Config.MayMeet]).
func guestOfMembers(ctx context.Context, cfg Config, purpose string, mayMeet func(context.Context, *nats.Conn) error) (*Coordination, error) {
	guest, err := joinAsGuest(ctx, cfg, purpose)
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
	ctx, end := context.WithCancel(ctx)
	defer end()
	var refused error
	reached := func() bool {
		// OVER A ROUTE TO WHOEVER IT IS: a server that waits without streams is no peer ([OpenRestoreWait]).
		if mayMeet != nil && refused == nil && guest.ns.NumRoutes() > 0 {
			if refused = mayMeet(ctx, c.conn); refused != nil {
				end()
			}
		}
		return refused == nil && len(guest.routePeers()) > 0
	}
	if answered, last := guest.awaitAnswer(ctx, c.js, reached); refused != nil {
		c.Close()
		return nil, &unwelcome{refused}
	} else if !answered {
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
