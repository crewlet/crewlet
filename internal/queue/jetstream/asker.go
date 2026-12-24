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
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/shortcopy"
)

// nameWait bounds the look-up of the peers' names. Resolvers wait five seconds and more for a
// name server that is gone, and a name server that is there answers within milliseconds.
const nameWait = time.Second

// askerSuffix ends the name of the server a member asks the others through before its own
// starts ([JoinToAsk]). No node id has it (config.ValidNodeID), and none counts such a
// server as a peer ([embeddedServer.routePeers]).
const askerSuffix = "~asks"

// askerDomain is the JetStream domain of that server, which runs none. A MEMBER COUNTS EVERY
// SERVER OF ITS OWN DOMAIN OR OF NO DOMAIN (nats-server v2.15.4, events.go sameDomain), one
// that has left too, and with one there that runs no JetStream a member that starts cold lowers
// the metadata group to those that do (jetstream_cluster.go, AdjustBootClusterSize). Measured
// without a domain: with three of these beside them, two of five members made themselves a group
// of two within a second and took writes, and a stream the other three had made meanwhile was
// gone once they were back. No member has this domain: theirs is a constant it is longer than.
const askerDomain = jsapi.Domain + "-asks"

// prepareCopies has a cluster member's short copies emptied before its server starts
// (internal/shortcopy), where the others hold all that they lack. A node that runs alone
// has nobody to ask.
func prepareCopies(ctx context.Context, cfg Config, opts *server.Options, clustered bool) {
	if clustered {
		shortcopy.BeforeStart(ctx, opts.StoreDir, opts.ServerName, func(ctx context.Context) (*nats.Conn, func(), error) {
			return JoinToAsk(ctx, cfg)
		})
		return
	}
	if err := shortcopy.Forget(opts.StoreDir); err != nil {
		logging.Get("queue.jetstream").Warn("short_copies_unread", "error", err,
			"detail", "what this node's last run left about its copies can't be removed")
	}
}

// JoinToAsk starts a server that joins the fleet's cluster with this member's keys and
// peers, runs no JetStream and holds nothing, and connects to its system account. The
// other members answer that account alone, and only over a route.
//
// ITS LISTENERS ARE LOOPBACK'S, on ports the OS picks: nats-server opens a route only once
// both are open (server.go Start, v2.15.4). The members pass its address on to each other,
// so one that it has no route to yet may dial it once, in vain. It has no logger, since
// every line would read as this member's own server's, which starts right after; what went
// wrong is in the error, or in which member didn't answer.
func JoinToAsk(ctx context.Context, cfg Config) (*nats.Conn, func(), error) {
	auth, err := newBrokerAuth(cfg)
	if err != nil {
		return nil, nil, err
	}
	opts, scratch, err := askerOptions(cfg, auth)
	if err != nil {
		return nil, nil, err
	}
	opts.Routes = byAddress(ctx, net.DefaultResolver.LookupHost, opts.Routes)
	ns, err := server.NewServer(opts)
	if err != nil {
		removeScratch(scratch)
		return nil, nil, fmt.Errorf("configure the asking server: %w", err)
	}
	started := make(chan struct{})
	if err = auth.bind(ns); err != nil {
		close(started)
		shutdownAndClean(ns, started, scratch)
		return nil, nil, err
	}
	go func() {
		defer close(started)
		ns.Start()
	}()
	leave := func() { shutdownAndClean(ns, started, scratch) }
	until, bounded := ctx.Deadline()
	if !bounded {
		until = time.Now().Add(listenTimeout)
	}
	if !ns.ReadyForConnections(time.Until(until)) {
		leave()
		return nil, nil, errors.New("the asking server opened no listeners in time")
	}
	system, err := auth.system.connect(ns)
	if err != nil {
		leave()
		return nil, nil, err
	}
	return system, func() {
		system.Close()
		leave()
	}, nil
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

// askerOptions is the member's own options, less all it holds and lets in.
func askerOptions(cfg Config, auth *brokerAuth) (*server.Options, string, error) {
	opts, scratch, err := embeddedOptions(cfg, auth)
	if err != nil {
		return nil, "", err
	}
	opts.ServerName += askerSuffix
	opts.JetStream, opts.JetStreamDomain, opts.StoreDir = false, askerDomain, ""
	opts.Cluster.Host, opts.Cluster.Port, opts.Cluster.Advertise = "127.0.0.1", server.RANDOM_PORT, ""
	opts.LeafNode = server.LeafNodeOpts{}
	return opts, scratch, nil
}
