package jetstream

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/flock"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/seat"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
	"github.com/crewlet/crewlet/internal/words"
)

// An embedded server's start has two halves: nats-server's Start (store
// recovery, the metadata group, leaf and client listeners), then the route
// listener a goroutine of Start opens. ([clusterReadyTimeout] bounds a later
// wait: this member's JetStream catching up with the metadata group.)
//
// THE RECOVERY HAS NO BUDGET: it is linear in an unbounded store (1 to 1.5 s per
// GiB measured) and nats-server cannot stop one, so a budget only fails working
// boots, each recovering again. It reports every [startReportEvery], stays
// cancellable ([startEmbedded]), and a dead disk is the supervisor's to bound.
// THE LISTENERS KEEP [listenTimeout], to name a nats-server that never reports
// ready. It also bounds each in-process handshake ([embeddedServer.connect]),
// where nats's 2 s default failed loaded hosts against a server that was up.
const (
	// listenTimeout bounds the listeners once Start has returned: a bind
	// each and the route listener's goroutine. At worst 37 ms measured
	// (sixteen clustered members at once, race detector, four cores); thirty
	// seconds is a thousand times that and within a watcher's patience.
	listenTimeout = 30 * time.Second

	// startReportEvery is how often a start still running says so. A fresh
	// store starts in milliseconds and gigabytes in seconds, so ten seconds
	// in is a large recovery or a stuck disk, worth a line before a person
	// watching a quiet boot reaches for an interrupt.
	startReportEvery = 10 * time.Second
)

// startTiming is the bound on an embedded server's listeners and the interval
// between reports of a long start. An unset field is production's
// ([startTiming.resolved]); it is a value, as [readiness] is, so a case can
// reach a branch only a budget running out takes without waiting half a minute.
type startTiming struct {
	listen, report time.Duration
}

// resolved is t with each unset field at production's value, field by field:
// a case tightening only the listener budget would otherwise keep a zero
// report interval, which panics [time.NewTicker].
func (t startTiming) resolved() startTiming {
	if t.listen <= 0 {
		t.listen = listenTimeout
	}
	if t.report <= 0 {
		t.report = startReportEvery
	}
	return t
}

const (
	// clusterReadyTimeout bounds waiting for a clustered member's JetStream
	// to become current (~8 s for a quiet three-member loopback cluster) and
	// for its streams to elect ([jsprovision.Election] a round), multiplied
	// generously because it is a one-time boot cost and the alternative is
	// provisioning into a leaderless metadata group.
	clusterReadyTimeout = 60 * time.Second

	// clusterReadyPoll is how often that wait re-checks: short enough not to
	// hold back a fast local cluster, at most a few hundred times.
	clusterReadyPoll = 100 * time.Millisecond

	// clusterReadyAsk is how long one "do you answer?" put to the fleet's
	// JetStream during that wait waits for its reply. It is
	// [jsprovision.ReadTerm] itself: the question is a metadata read, which
	// only the leader answers and the rest drop, the request that term sizes.
	clusterReadyAsk = jsprovision.ReadTerm

	// lostMemberGrace is how long that wait goes on looking for members this
	// one isn't routed to once it could do without them. One that runs is
	// routed at its first dial, and nats-server dials every second
	// (server/const.go, DEFAULT_ROUTE_CONNECT): five go unanswered only by a
	// member that is down.
	lostMemberGrace = 5 * time.Second
)

// readiness bounds the wait for the fleet to serve this broker: its length,
// its re-check interval, one question's reply, how long it looks for a
// member it could do without, and how long for the metadata group to count
// this one ([countedWithin]). The zero value is production
// ([embeddedServer.readiness]); it is a value so a case can reach the branch
// that names what to fix, which only the whole sixty-second wait running out
// takes.
type readiness struct {
	timeout, poll, ask, grace, counted time.Duration
}

// embeddedServer is a nats-server running inside this process. Solo and fleet
// differ in cluster configuration only; the client code above is identical.
//
// Every connection this process opens to it is in process, through an
// in-memory pipe ([embeddedServer.connect]). A clustered member still opens a
// client listener, because nats-server routes only once one is open; it binds
// loopback and is advertised to nobody ([embeddedOptions]).
type embeddedServer struct {
	ns *server.Server
	// started is closed when ns.Start has returned; every shutdown waits for
	// it ([shutdownAndClean]).
	started <-chan struct{}
	// death is the server's own declaration, by its logger's Fatalf, that it
	// cannot go on ([Death]).
	death *Death
	// scratch is a private directory this server owns and deletes on
	// shutdown, used when no StoreDir was configured.
	scratch string
	// dirLock holds the configured StoreDir until the server has stopped
	// writing there ([StoreDirLock]). Nil for a scratch store and a leaf.
	dirLock *flock.Lock
	// storeDir is the configured StoreDir dirLock holds, which [Coordination.Seal]
	// syncs; empty with dirLock.
	storeDir string
	// clustered decides whether anything waits for a metadata leader.
	clustered bool
	// metaGroup is whether this member runs a metadata group at all:
	// nats-server runs one with neither a route nor a gateway port
	// standalone, starting none (server.go, standAloneMode), however its
	// cluster is named. Decided from the options, never from a read, so a
	// group that is down is never taken for none ([ErrMetaGroupDown]).
	metaGroup bool
	// leaf marks a broker joined as a LEAF: JetStream is off here, so every
	// stream and bucket is across its link ([Config.LeafURLs]).
	leaf bool
	// auth decides every connection to this server ([brokerAuth]) and holds
	// the keys this process's own connections present: the engine's, and the
	// system account's on a clustered member (membership.go).
	auth *brokerAuth
	// ready bounds the waits for the fleet to serve this broker; set only by
	// this package's tests, zero is production ([readiness]).
	ready readiness
	// asksCounted is whether this server's start has waited for the metadata group to
	// count it ([embeddedServer.awaitCounted]), which is done once and not by each client.
	asksCounted *atomic.Bool
	// tunnel is a leaf's way to the members, whose upstream socket its meter
	// reads ([tunnel], [LinkMeter]); nil on a member. Started before the
	// server and closed after it.
	tunnel *tunnel
	// pings is how long the leaf's own link may go without answering its
	// pings before the leaf closes it ([leafPingTolerance]); zero on a
	// member.
	pings time.Duration
	// copies compares this member's copies with the others'; nil on a leaf,
	// on a member with no metadata group ([embeddedServer.watchCopies]) and in a restore.
	copies *shortcopy.Watch
	// alone looks after what a member with no metadata group kept in its last one. Nil where that is nothing.
	alone *shortcopy.Alone
	// stopped is which streams this member no longer writes; nil on a leaf, which
	// holds none, and in a restore ([embeddedServer.looksAfterCopies]).
	stopped *stoppedwrites.Watch
	// steps answers the members that want to leave, and has this one step aside where its
	// list of streams stopped (stepaside.go). Nil where copies is.
	steps *stepper
	// said is what a start says of its store directory once that can't be written.
	said storeSaid
	// removed is whether the others took this member out of their group while it ran ([embeddedServer.takenOut]). Nil on a guest.
	removed *atomic.Bool
}

// LeaseAccount is the local account a leaf's LEASE LINK binds: the second leaf
// link, isolated from every other leaf's interest, that the lease connection
// rides and nothing else ([Queue.DialLeases]; package doc, "A node's leases
// ride a link of their own"). The data link binds the global account.
const LeaseAccount = "CREWLET_LEASES"

// leafPingTolerance is how long a leaf's link may go without a pong before the
// leaf closes it as stale, read from opts as nats-server built them: the
// leaf-node ping settings where set, else the server's, defaults filled in
// (client.go setPingTimer, processPingTimer, v2.15.4). A PING whose round trip
// exceeds MaxPingsOut intervals closes the link. Zero on a member.
func leafPingTolerance(opts *server.Options) time.Duration {
	if len(opts.LeafNode.Remotes) == 0 {
		return 0
	}
	every, out := opts.PingInterval, opts.MaxPingsOut
	if opts.LeafNode.PingInterval > 0 {
		every = opts.LeafNode.PingInterval
	}
	if opts.LeafNode.MaxPingsOut > 0 {
		out = opts.LeafNode.MaxPingsOut
	}
	return time.Duration(out) * every
}

// linkMeter is the meter of this broker's link to the members: a leaf's
// tunnel's, and nil on a member, which crosses no link.
func (e *embeddedServer) linkMeter() *LinkMeter {
	if e == nil || e.tunnel == nil {
		return nil
	}
	return e.tunnel.meter
}

// readiness is the bound on the waits for the fleet to serve this broker:
// production's unless this package's own tests set [embeddedServer.ready].
func (e *embeddedServer) readiness() readiness {
	if e.ready != (readiness{}) {
		return e.ready
	}
	return readiness{timeout: clusterReadyTimeout, poll: clusterReadyPoll, ask: clusterReadyAsk,
		grace: lostMemberGrace, counted: countedWithin}
}

// holdsStreams reports whether this process's broker is where its streams
// live — an embedded member rather than a leaf of one, or no embedded broker
// at all.
func (e *embeddedServer) holdsStreams() bool { return e != nil && !e.leaf }

// Server is an embedded broker that outlives any one client of it, so a node
// stopping does not take the broker down for its peers. Open owns both,
// because the solo topology is one process owning one broker.
type Server struct {
	embedded *embeddedServer
	cfg      Config
}

// StartServer starts an embedded broker without any client attached.
//
// The context bounds the START, not the server's life: a broker that is up
// outlives it, and stopping one is [Server.Shutdown].
func StartServer(ctx context.Context, cfg Config) (*Server, error) {
	e, err := startEmbedded(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("start embedded nats: %w", err)
	}
	return &Server{embedded: e, cfg: cfg}, nil
}

// Client connects a new queue to this server. The client does not own the
// server: stopping it leaves the broker and every peer running. opts belong to
// the client ([queue.WithNode] names the node it publishes for), because
// several nodes can be clients of one broker.
func (s *Server) Client(ctx context.Context, opts ...queue.Option) (*Queue, error) {
	return newQueueOn(ctx, s.cfg, s.embedded, false, queue.Resolve(opts...))
}

// Conn returns an in-process NATS connection to this server
// ([embeddedServer.connect]) for a caller without a queue client: a test
// exercising the coordination store, an object store or the log bridge.
//
// UNWATCHED ([watched]): NATS closing it for good is the caller's to notice.
// So a node's own coordination store rides [Queue.DialWatched] instead, whose
// close for good stops the node (ADR-0001). The caller must close it.
func (s *Server) Conn() (*nats.Conn, error) {
	if s.embedded == nil {
		return nil, errors.New("jetstream: server is shut down")
	}
	return s.embedded.connect(watched{}, s.embedded.auth.engine)
}

// LeaseConn returns an in-process connection to this server as the lease
// connection: on a leaf bound to [LeaseAccount], whose link nothing else
// rides, and to the global account elsewhere. For a caller without a queue
// client that opens the lease store as the engine does; unwatched and not
// waited for, as [Server.Conn] is. The caller must close it.
func (s *Server) LeaseConn() (*nats.Conn, error) {
	if s.embedded == nil {
		return nil, errors.New("jetstream: server is shut down")
	}
	return s.embedded.connect(watched{}, s.embedded.auth.leases)
}

// Death is this broker's own declaration that it cannot go on: closed when
// its nats-server calls Fatalf, carrying nats-server's reason. Nil once the
// server is shut down.
//
// During the boot a Fatalf fails [StartServer]; after it, the process ends, as
// stock nats-server's does: the server left the failed step's rest undone and
// carries every mailbox, ack and lease. The engine owns the process, so it
// ends it (internal/engine's watch, through the seat watchdog's exit); this
// package only declares. No nats-server v2.15.1 Fatalf is reachable after the
// boot on these options, so this is the contract for a future one.
func (s *Server) Death() *Death {
	if s.embedded == nil {
		return nil
	}
	return s.embedded.death
}

// AwaitClusterReady waits until this member can serve a stream of replicas
// copies ([embeddedServer.awaitClusterReady]). It is the wait [Server.Client]
// makes before a client provisions anything, and a no-op on a member with no
// cluster.
//
// Exported for callers of [Server.Conn], which skips that wait: a metadata
// request sent before the group has a leader is dropped, costing a whole ask
// term. Call it for every member AFTER all have started: inside [StartServer],
// a fresh cluster's first member would block the quorum it waits for.
func (s *Server) AwaitClusterReady(ctx context.Context, replicas int) error {
	if s.embedded == nil {
		return errors.New("jetstream: server is shut down")
	}
	nc, err := s.embedded.connect(watched{}, s.embedded.auth.engine)
	if err != nil {
		return fmt.Errorf("jetstream: connect to wait for the cluster: %w", err)
	}
	defer nc.Close()
	js, err := s.cfg.API().Client(nc)
	if err != nil {
		return fmt.Errorf("jetstream: open jetstream to wait for the cluster: %w", err)
	}
	return s.embedded.awaitClusterReady(ctx, js, replicas)
}

// AwaitLeafReady waits until this leaf's data link is up and the fleet's
// JetStream answers across it: the wait [Server.Client] and the coordination
// connection make before their first request, and a no-op on anything but a
// leaf.
//
// Exported for callers of [Server.Conn], which skips that wait: a request sent
// before the link carries the fleet's API is answered by the leaf's own
// server, which runs no JetStream, or waits out its whole term.
func (s *Server) AwaitLeafReady(ctx context.Context) error {
	return s.awaitLink(ctx, false)
}

// AwaitLeaseLink is [Server.AwaitLeafReady] for the lease link, which
// [Server.LeaseConn] rides: the wait [Queue.DialLeases] makes.
func (s *Server) AwaitLeaseLink(ctx context.Context) error {
	return s.awaitLink(ctx, true)
}

// awaitLink asks the wait for one of a leaf's links over a connection of its
// own that rides that link, as the queue's own waits ask over theirs.
func (s *Server) awaitLink(ctx context.Context, lease bool) error {
	e := s.embedded
	if e == nil {
		return errors.New("jetstream: server is shut down")
	}
	as, await, which := e.auth.engine, e.awaitLeafReady, "data"
	if lease {
		as, await, which = e.auth.leases, e.awaitLeaseLink, "lease"
	}
	nc, err := e.connect(watched{}, as)
	if err != nil {
		return fmt.Errorf("jetstream: connect to wait for the leaf's %s link: %w", which, err)
	}
	defer nc.Close()
	js, err := s.cfg.API().Client(nc)
	if err != nil {
		return fmt.Errorf("jetstream: open jetstream to wait for the leaf's %s link: %w", which, err)
	}
	return await(ctx, js)
}

// RoutePeers names the cluster members this server currently holds a route
// to, sorted, and never itself.
//
// Test-facing: it proves a partition harness cut something, since NATS keeps
// routes open and re-dials lost ones. A partitioned member's list is empty.
//
// A dialled route is listed BEFORE the peer admits it: nats-server registers
// it on the peer's INFO, sent before the CONNECT is judged (route.go's
// createRoute and processRouteInfo, v2.15.2), so a case about refused routes
// decides on the refusals (#803). Peers, not NumRoutes: a pool of connections
// per peer plus a pinned one per system account make eight on a healthy
// three-node cluster.
func (s *Server) RoutePeers() []string {
	if s.embedded == nil {
		return nil
	}
	return s.embedded.routePeers()
}

// looksAfterCopies starts what asks the server how its streams are: which it no longer writes, and on a cluster member what the others
// have of them.
//
// NOT IN A RESTORE ONTO A CLUSTER, on any of its servers. Each copy is short there until it is filled, and nobody should hand a lead
// over for that, or leave. And nats-server writes, without its lock, in what its health check reads as a restored stream is done
// (v2.15.4, jetstream_cluster.go monitorStream, monitor.go healthz). The restore sees itself that every copy is whole, and stops where
// they don't get any further.
func (e *embeddedServer) looksAfterCopies(ctx context.Context) error {
	if e.leaf {
		return nil // Its streams are the members'.
	}
	e.stopped = stoppedwrites.For(e.ns)
	if err := e.watchCopies(ctx); err != nil {
		return err
	}
	return e.watchList(ctx)
}

// watchCopies compares a cluster member's copies with the other members'
// (internal/shortcopy), over connections of its own.
func (e *embeddedServer) watchCopies(ctx context.Context) error {
	if e.leaf || !e.metaGroup || !e.auth.system.declared() {
		if e.storeDir != "" {
			e.alone = shortcopy.StartAlone(ctx, e.storeDir)
		}
		return nil
	}
	system, err := e.auth.system.connect(e.ns)
	if err != nil {
		return fmt.Errorf("jetstream: connect to compare this member's copies: %w", err)
	}
	engine, err := e.connect(watched{}, e.auth.engine)
	if err != nil {
		system.Close()
		return fmt.Errorf("jetstream: connect to hand a stream's lead over: %w", err)
	}
	if e.copies, err = shortcopy.Start(ctx, e.ns, e.storeDir, e.stopped.Look, system, engine); err != nil {
		return fmt.Errorf("jetstream: compare this member's copies: %w", err)
	}
	return nil
}

// ShortCopies is the streams this node's embedded broker holds fewer messages
// of than another member ([shortcopy.Watch.Short]). None on a leaf, a single
// node and an external cluster, whose copies are its operator's.
func (q *Queue) ShortCopies() []shortcopy.Short {
	if q.embedded == nil {
		return nil
	}
	return q.embedded.copies.Short()
}

// CopiesSetAside is the old blocks that this node's embedded broker keeps of copies it took anew
// ([shortcopy.Watch.SetAside]), one that runs alone what is left of that from its fleet. None on a leaf and an external cluster.
func (q *Queue) CopiesSetAside() []shortcopy.SetAside {
	if q.embedded == nil {
		return nil
	}
	if e := q.embedded; !e.metaGroup && e.storeDir != "" {
		return shortcopy.OldBlocks(e.storeDir)
	}
	return q.embedded.copies.SetAside()
}

// LastWholeCopies is the blocks that this node's embedded broker keeps of copies as they were when all were last
// whole ([shortcopy.Watch.Kept]), one that runs alone what is left of that from its fleet. None on a leaf and an
// external cluster.
func (q *Queue) LastWholeCopies() shortcopy.Kept {
	if q.embedded == nil {
		return shortcopy.Kept{}
	}
	if q.embedded.alone != nil {
		return q.embedded.alone.Kept()
	}
	return q.embedded.copies.Kept()
}

// LeaveFree tells this node's embedded broker how much of its volume the blocks of [Queue.LastWholeCopies] may not
// take ([shortcopy.Watch.LeaveFree]).
func (q *Queue) LeaveFree(bytes func() (int64, error)) {
	if q.embedded != nil {
		q.embedded.copies.LeaveFree(bytes)
		q.embedded.alone.LeaveFree(bytes)
	}
}

// UncomparedCopies is the copies that couldn't be compared with another member's for ten minutes
// ([shortcopy.Watch.Uncompared]). Nothing where [Queue.ShortCopies] has none.
func (q *Queue) UncomparedCopies() []shortcopy.Uncompared {
	if q.embedded == nil {
		return nil
	}
	return q.embedded.copies.Uncompared()
}

// ShortCopies is [Queue.ShortCopies] of a member no client can use yet.
//
// Test-facing, for jetstreamtest's cases of what a member says as it starts: a client
// waits until the member is routed to enough others.
func (s *Server) ShortCopies() []shortcopy.Short { return s.embedded.copies.Short() }

// Process is the process this server says it is run by ([Config.Process]).
//
// Test-facing, for the case that an engine's own broker names that engine.
func (s *Server) Process() (string, error) {
	about, err := s.embedded.ns.Varz(&server.VarzOptions{})
	if err != nil {
		return "", fmt.Errorf("jetstream: read what the server says of itself: %w", err)
	}
	return shortcopy.RunnerOf(about.Metadata), nil
}

// OthersLack is what the other members' copies lack of this node's embedded broker's, now, and
// the process that runs each member that answered ([shortcopy.Watch.OthersLack]). Nothing where
// [Queue.ShortCopies] has none.
func (q *Queue) OthersLack(ctx context.Context) (shortcopy.Others, error) {
	if q.embedded == nil {
		return shortcopy.Others{}, nil
	}
	return q.embedded.copies.OthersLack(ctx)
}

// LastCopies is this node's embedded broker's own copies that it no longer writes and that may be the
// last whole ones, by what it heard of the others so far ([shortcopy.Watch.Last]). Nothing where
// [Queue.ShortCopies] has none.
func (q *Queue) LastCopies() []shortcopy.Last {
	if q.embedded == nil {
		return nil
	}
	return q.embedded.copies.Last()
}

// StreamCopies is how the copies of every stream stand that this node's embedded broker writes
// one of ([shortcopy.Watch.Streams]). Nothing where [Queue.ShortCopies] has none.
func (q *Queue) StreamCopies(ctx context.Context) ([]shortcopy.Stream, error) {
	if q.embedded == nil {
		return nil, nil
	}
	return q.embedded.copies.Streams(ctx)
}

// RefillShortCopies lets this node's embedded broker take a copy that stays short
// anew ([shortcopy.Watch.Refill]), until it stops.
func (q *Queue) RefillShortCopies(ctx context.Context) {
	if q.embedded != nil {
		q.embedded.copies.Refill(ctx, q.cfg.RefillSettled)
	}
}

// StoppedWrites is what this node's embedded broker no longer writes, the widest
// first (internal/stoppedwrites). None on a leaf and an external cluster.
func (q *Queue) StoppedWrites() []stoppedwrites.Stop {
	if q.embedded == nil {
		return nil
	}
	return q.embedded.stopped.Stops()
}

// LeadsStream reports whether this member believes, right now, that it leads
// stream — the very predicate the server asks before it answers a request only
// a stream's leader may answer, `$JS.API.STREAM.MSG.GET` among them
// (server/jetstream_api.go, jsMsgGetRequest).
//
// Test-facing, for jetstreamtest's case holding a coordination read to never
// being answered by a member that is behind: it must know whether a cut-off
// member still believes it leads. Over the network a non-leader answers with
// silence, so "no" is a timeout a slow leader also produces; in process it is
// the server's own answer.
func (s *Server) LeadsStream(stream string) bool {
	if s.embedded == nil {
		return false
	}
	return s.embedded.ns.GlobalAccount().JetStreamIsStreamLeader(stream)
}

// LeadsConsumer is [Server.LeadsStream] for a consumer of stream, or whether this member
// holds its only copy.
//
// Test-facing, for a case with a member that refuses every request: whoever asks who leads
// is answered by that one first.
func (s *Server) LeadsConsumer(stream, consumer string) bool {
	if s.embedded == nil {
		return false
	}
	return s.embedded.ns.JetStreamIsConsumerLeader(server.DEFAULT_GLOBAL_ACCOUNT, stream, consumer)
}

// StoredThrough is the last sequence this member's OWN copy of stream holds,
// and zero where it holds none: what a consumer placed on it can deliver.
//
// Test-facing, for a case that records what one replica delivers and must
// first know every replica applied a write. Over the network a stream's state
// is its leader's answer; in process it is the member's own monitoring.
func (s *Server) StoredThrough(stream string) (uint64, error) {
	if s.embedded == nil {
		return 0, errors.New("jetstream: server is shut down")
	}
	jsz, err := s.embedded.ns.Jsz(&server.JSzOptions{Accounts: true, Streams: true})
	if err != nil {
		return 0, fmt.Errorf("jetstream: read this member's streams: %w", err)
	}
	for _, account := range jsz.AccountDetails {
		for _, detail := range account.Streams {
			if detail.Name == stream {
				return detail.State.LastSeq, nil
			}
		}
	}
	return 0, nil
}

// PassesOver is how many passes ([jsapi.Pass]) this member's own copy of stream is read by now, 0
// where it keeps none. Test-facing: such a consumer is on no list the broker's API answers.
func (s *Server) PassesOver(stream string) (int, error) {
	if s.embedded == nil {
		return 0, errors.New("jetstream: server is shut down")
	}
	// The server lists these beside the others or not at all (nats-server monitor.go, accountDetail).
	jsz, err := s.embedded.ns.Jsz(&server.JSzOptions{Accounts: true, Streams: true, Consumer: true, DirectConsumer: true})
	if err != nil {
		return 0, fmt.Errorf("jetstream: read this member's streams: %w", err)
	}
	for _, account := range jsz.AccountDetails {
		for _, detail := range account.Streams {
			if detail.Name == stream {
				return len(detail.DirectConsumer), nil
			}
		}
	}
	return 0, nil
}

// Stores is what each member of this one's cluster says of its own store now, this one among them
// ([shortcopy.Watch.Members]). None of a server that has no cluster.
func (s *Server) Stores(ctx context.Context) ([]shortcopy.Member, error) {
	if s.embedded == nil {
		return nil, errors.New("jetstream: server is shut down")
	}
	return s.embedded.copies.Members(ctx)
}

// HeldCopies is how many copies there surely are of each stream that this member has one of
// ([embeddedServer.details], [jsprovision.Whole]): while more are being made those it had before, and in
// the middle of a refill those it goes back to.
func (s *Server) HeldCopies() (map[string]int, error) {
	if s.embedded == nil {
		return nil, errors.New("jetstream: server is shut down")
	}
	streams, err := s.embedded.details(true)
	if err != nil {
		return nil, err
	}
	held := make(map[string]int, len(streams))
	for _, stream := range streams {
		held[stream.Name] = jsprovision.Whole(stream.Config.Replicas, stream.Config.Metadata)
	}
	return held, nil
}

// Held names the streams this member has a copy of, apart by whether that copy has
// heard from a leader ([embeddedServer.held]).
//
// Test-facing, for a case that restarts a member: what it is handed a client of holds
// its streams again, each led.
func (s *Server) Held() (led, unled []string, err error) {
	if s.embedded == nil {
		return nil, nil, errors.New("jetstream: server is shut down")
	}
	return s.embedded.held()
}

// routePeers is shared with [embeddedServer.awaitClusterReady], so a boot gates
// on the same reading of "who can this member reach" a partition harness
// asserts.
func (e *embeddedServer) routePeers() []string {
	rz, err := e.ns.Routez(nil)
	if err != nil {
		return nil
	}
	seen := map[string]struct{}{}
	for _, r := range rz.Routes {
		if r.RemoteName != "" && !strings.Contains(r.RemoteName, guestMark) {
			seen[r.RemoteName] = struct{}{}
		}
	}
	peers := slices.Collect(maps.Keys(seen))
	slices.Sort(peers)
	return peers
}

// AnyPort is the [Config.LeafPort] that binds the leaf listener on whichever
// port the OS hands out; [Server.LeafPort] reads it back.
//
// It is for a test whose leaves learn the member's address after it starts:
// reserving a free port and naming it leaves a window in which the rest of the
// suite can take it ([ErrLeafPortTaken]). Never a deployment's setting: Tier A
// takes a port it can name (`stream.leaf.port`, 0..65535) and refuses this.
const AnyPort = -1

// LeafPort is the port this member's LEAF listener bound, and 0 when it opened
// none.
func (s *Server) LeafPort() int {
	_, port := s.leafListener()
	return port
}

// leafListener is where this member's leaf listener stands, port 0 where it
// opened none. Read off Varz, the one place nats-server reports it: it offers no
// leaf listener address as it does for routes (ClusterAddr).
func (s *Server) leafListener() (host string, port int) {
	if s.embedded == nil {
		return "", 0
	}
	varz, err := s.embedded.ns.Varz(nil)
	if err != nil || varz.LeafNode.Port < 0 {
		return "", 0
	}
	return varz.LeafNode.Host, varz.LeafNode.Port
}

// DialLeafListener connects to this member's own leaf listener, for a leaf that
// came through the node's API ([Config.LeavesOverAPI]).
func (s *Server) DialLeafListener(ctx context.Context) (net.Conn, error) {
	host, port := s.leafListener()
	if port == 0 {
		return nil, errors.New("jetstream: this node has no broker that other nodes' leaves join")
	}
	// One on every interface is dialled on this machine (net.Dial).
	return (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
}

// LeaseLinkTo is the server name of the member this leaf's lease link is
// connected to, and "" while it has none.
func (s *Server) LeaseLinkTo() string {
	if s.embedded == nil {
		return ""
	}
	leafz, err := s.embedded.ns.Leafz(&server.LeafzOptions{Account: LeaseAccount})
	if err != nil || len(leafz.Leafs) == 0 {
		return ""
	}
	return leafz.Leafs[0].Name
}

// ClientListener is this member's client listener, as host:port on loopback,
// or "" where it opens none: a solo member, a member with only a leaf listener
// and a leaf listen on no client port at all.
//
// A clustered member opens one only because nats-server routes once it is open,
// so it binds 127.0.0.1 and is advertised to nobody ([embeddedOptions]); this
// is the only way a process on the member's host learns where. The port is the
// OS's: a fixed one would collide between members on one host.
func (s *Server) ClientListener() string {
	if s.embedded == nil {
		return ""
	}
	addr := s.embedded.ns.Addr()
	if addr == nil {
		return ""
	}
	return addr.String()
}

// Shutdown stops the broker. Every client of it should be stopped first.
//
// When it returns the server has stopped, and every writer of its store but a
// consumer's state write already in flight, which nats-server waits on for at
// most 100 ms: the caller's next step can still meet one late write
// ([shutdownAndClean]).
func (s *Server) Shutdown() {
	if s.embedded != nil {
		s.embedded.shutdown()
		s.embedded = nil
	}
}

// embeddedOptions is the nats-server option set a Config produces, together
// with the scratch directory the caller owns and must remove.
//
// Separated from the start, as dialOptions is, so options with no observable
// effect until they matter can be tested: SyncAlways shows only as acked data
// lost to a power cut, which no test can stage.
//
// auth is the server's authenticator ([brokerAuth]), built by the caller
// because the keys this process's connections sign with cannot be read back
// out of the options: it decides every connection, a clustered member's
// routes included, and declares the system account (membership.go).
func embeddedOptions(cfg Config, auth *brokerAuth) (*server.Options, string, error) {
	// The name alone: the cluster block is installed on it, so a port or peer
	// list without one starts solo. Tier A refuses that shape, and
	// [Queue.Clustered] reads the same field for the provisioning budgets, so
	// the server built and its budget cannot disagree.
	clustered := cfg.ClusterName != ""
	leaf := len(cfg.LeafURLs) > 0
	if leaf {
		// A leaf holds nothing, and every member setting is a way of holding
		// something. Refused rather than ignored: a leaf quietly given a store
		// directory is a node its operator believes is durable.
		switch {
		case clustered || len(cfg.ClusterURLs) > 0 || cfg.ClusterPort != 0:
			return nil, "", errors.New("jetstream: a leaf is not a cluster " +
				"member — drop the cluster settings or the leaf URLs")
		case cfg.LeafPort != 0 || cfg.LeavesOverAPI:
			return nil, "", errors.New("jetstream: a leaf opens no leaf " +
				"listener of its own — other leaves join a member")
		case cfg.StoreDir != "":
			return nil, "", errors.New("jetstream: a leaf runs no JetStream, " +
				"so it has no store directory to keep")
		}
	}
	if cfg.LeafPort < 0 && cfg.LeafPort != AnyPort {
		return nil, "", fmt.Errorf("jetstream: leaf port %d is not a port — "+
			"name one in 1..65535, 0 for no listener, or AnyPort", cfg.LeafPort)
	}
	takesLeaves := cfg.LeafPort != 0 || cfg.LeavesOverAPI
	if takesLeaves && cfg.StoreDir == "" {
		// A member that lets leaves in keeps everything they do, and a leaf
		// creates the streams it uses first in the FILE store. A memory-store
		// member would lose all of it on restart and refuse the leaves'
		// streams as a configuration mismatch.
		return nil, "", errors.New("jetstream: a member that leaves join " +
			"needs a store directory — the nodes that join it keep nothing, so " +
			"this member keeps everything they do")
	}
	// Every fleet listener is authenticated, so without a keyring the fleet
	// never forms, saying only that connections were refused; refused here
	// instead. A cluster only named, routing nowhere, needs no key.
	if cfg.FleetAuth.IsZero() && (cfg.ClusterPort != 0 || len(cfg.ClusterURLs) > 0 ||
		takesLeaves || len(cfg.LeafURLs) > 0) {
		return nil, "", ErrNoFleetKeys
	}
	name := cfg.ServerName
	if name == "" {
		if clustered || leaf {
			// Refused rather than generated: a name minted at boot does not
			// survive a restart and orphans this member's replicas
			// (Config.ServerName).
			return nil, "", errors.New("jetstream: ServerName is required for a clustered embedded server or a leaf")
		}
		name = "crewlet"
	}
	opts := &server.Options{
		ServerName: name,
		Metadata:   shortcopy.RunBy(cfg.Process),
		JetStream:  !leaf,
		Port:       -1,
		// No client listener solo: this process is the broker's only client,
		// and comes in without one.
		DontListen: len(cfg.ClusterURLs) == 0 && cfg.ClusterPort == 0,
		// Where routing forces one open, loopback: nats-server routes only once
		// the client listener is open (server.go Start, v2.15.1), and no
		// connection of this process dials it ([embeddedServer.connect]), so
		// it is for nobody off this host. Port -1 is the OS's: a fixed one
		// would collide between members on one host.
		Host:     "127.0.0.1",
		StoreDir: cfg.StoreDir,

		// The contract's ceiling, not nats-server's 1 MiB default
		// (queue.MaxPayloadBytes). A SERVER limit, so the client reads it off
		// INFO and refuses an oversized publish locally with an error, rather
		// than the broker closing the connection; every connection is held to
		// it when opened (carriesTheContract), so dropping this fails the boot.
		MaxPayload: queue.MaxPayloadBytes,

		// What "persisted" means (EventQueue.Publish's durability promise),
		// decided here alone. Unset, the file store
		// flushes every 2 minutes (filestore.go defaultSyncInterval), so a
		// power cut loses acked events and the coordination KV on this server.
		// A solo member's disk is its only copy, and the write rate (paced by
		// LLM turns and a 15 s heartbeat) affords the fsync. A clustered one
		// is not exempt either: a quorum survives one host's power loss, not
		// a rack's or a zone's, where it is three copies of one unflushed page
		// cache. So the operator decides. nats-server's raft WAL fsyncs
		// regardless (jetstream_cluster.go), and its async-flush gate on this
		// option is an optimisation, not a durability argument.
		SyncAlways: cfg.SyncAlways,

		// When the fsync is declined the window is named, not nats-server's
		// two-minute default nobody chose.
		SyncInterval: cfg.SyncInterval,

		// The engine owns the process signals. Left false, Server.Start's own
		// SIGINT/SIGTERM handler calls os.Exit(0) mid-drain, losing a running
		// turn and the lease release, so a peer waits out the full TTL for
		// seats a graceful shutdown should hand back at once.
		NoSigs: true,

		// How much of its volume this broker may hold, declared
		// ([Config.StoreMaxBytes]). The server option, not the account limit:
		// it bounds a reservation on both topologies (checked at create solo,
		// published as capacity for peer selection clustered); the account
		// limit reaches only the first and cannot be set to this number.
		// Zero lets nats-server derive it (three quarters of StoreDir's free
		// space plus what it occupies); [embeddedServer.budget] reports
		// either as [BudgetServerStore] for [Queue.StreamBudget].
		JetStreamMaxStore: cfg.StoreMaxBytes,

		// AS MANY CONSUMERS ON A STREAM AS THE COMPANY NEEDS: one stream holds three
		// for every agent (its inbox, the lane, its runs' control topic). Unset,
		// nats-server stops at 1,000 (v2.15.0 on), some 330 agents, and no stream or
		// account can lift that (server/consumer.go). The agents are the operator's
		// to count.
		JetStreamLimits: server.JSLimitOpts{DefaultMaxConsumers: -1},

		// Every connection presents a key (package doc, "Every connection
		// presents a key"); this authenticator decides clients and leaf
		// links, which a leaf listener without its own authorization hands it.
		CustomClientAuthentication: auth,
		// And is sent a nonce to sign: with a custom authenticator the server
		// otherwise offers none (server/nkey.go nonceRequired, v2.15.1), so no
		// presented nkey could be proved.
		AlwaysEnableNonce: true,

		// A PEER THAT WENT AWAY IS DIALLED ONCE A SECOND for each connection to it,
		// however long it is away, and by default every try that fails is a line: four a
		// second beside one node somebody stopped. As for a peer never met: the first
		// try, then one an hour.
		ReconnectErrorReports: server.DEFAULT_CONNECT_ERROR_REPORTS,
	}
	if opts.JetStream {
		// The fleet's one domain, served by every member so a leaf's clients
		// have a JetStream across their link ([jsapi]); a member answers it as
		// it does the plain subjects, so no client knows which node it is on.
		opts.JetStreamDomain = jsapi.Domain
	}
	if leaf {
		remotes, err := leafRemotes(cfg)
		if err != nil {
			return nil, "", err
		}
		opts.LeafNode.Remotes = remotes
		// The lease link's local account, which only the lease connection
		// is bound to ([brokerAuth.bind]).
		opts.Accounts = append(opts.Accounts, server.NewAccount(LeaseAccount))
		// The leaf's clients are this process alone, and its links are the
		// ones it dials, so nothing here listens at all.
		opts.DontListen = true
		return opts, "", nil
	}
	if takesLeaves {
		opts.LeafNode.Host = cfg.LeafHost
		opts.LeafNode.Port = cfg.LeafPort
		opts.LeafNode.Advertise = cfg.LeafAdvertise
		if cfg.LeafPort == 0 {
			opts.LeafNode.Host, opts.LeafNode.Port = "127.0.0.1", AnyPort
			opts.LeafNode.NoAdvertise = true
		}
		// A LEAF'S CONNECT CROSSES ITS LINK behind the member's INFO: see
		// [leafHandshakeTerm].
		opts.LeafNode.AuthTimeout = leafHandshakeTerm.Seconds()
		if !cfg.LinksInClear {
			// BEFORE ANYTHING IS SAID, where nats-server would send its INFO in
			// clear first.
			opts.LeafNode.TLSHandshakeFirst = true
			opts.LeafNode.TLSConfig = cfg.FleetAuth.identity.Link(leafProtocol, auth.strangers(ListenerLeaf))
			opts.LeafNode.TLSTimeout = leafHandshakeTerm.Seconds()
		}
	}
	var scratch string
	if opts.StoreDir == "" {
		// A member with no StoreDir keeps its streams in memory
		// (ensureStreams): fit for a test, never a company, since a restart
		// loses every replica. A leaf returned above.
		opts.JetStreamMaxStore = -1

		// Its metadata still needs a directory, and nats-server's default is
		// one FIXED path every process on the machine shares, so isolated
		// servers would recover each other's streams. A private directory,
		// removed on shutdown, is what "no store configured" means.
		dir, err := os.MkdirTemp("", "crewlet-jetstream-")
		if err != nil {
			return nil, "", fmt.Errorf("embedded jetstream scratch dir: %w", err)
		}
		opts.StoreDir, scratch = dir, dir
	}
	if cfg.ClusterName != "" {
		opts.Cluster = server.ClusterOpts{
			Name: cfg.ClusterName, Port: cfg.ClusterPort,
			// Pass-through, empty on a single-homed node: the engine cannot
			// tell which of a multi-homed host's addresses peers can reach.
			Host:      cfg.ClusterHost,
			Advertise: cfg.ClusterAdvertise,
			// No client is told of any member: nothing dials a member's client
			// listener, so a gossiped URL in INFO would only map the fleet's
			// listeners for whoever reads it.
			NoAdvertise: true,
		}
		// The authenticator admits a route presenting this ring's credential.
		opts.CustomRouterAuthentication = auth
		// Every route this member dials presents its own, both ways needed: in
		// each explicit URL's userinfo, since a route's CONNECT carries only its
		// URL's (route.go sendRouteConnect), and as the cluster block's
		// credentials, which a route learned by gossip takes (v2.15.1).
		username, password := cfg.FleetAuth.routeUser()
		opts.Cluster.Username, opts.Cluster.Password = username, password
		// A cluster that is only named opens and dials nothing, and may have no key.
		if !cfg.LinksInClear && !cfg.FleetAuth.IsZero() {
			// One configuration for the routes it takes and those it dials, whose
			// handshake is the first thing on either (route.go createRoute, v2.15.4).
			opts.Cluster.TLSConfig = cfg.FleetAuth.identity.Link(routeProtocol, auth.strangers(ListenerRoute))
			opts.Cluster.TLSTimeout = leafHandshakeTerm.Seconds()
		}
		routes, err := routeURLs(cfg.ClusterURLs, username, password)
		if err != nil {
			removeScratch(scratch)
			return nil, "", err
		}
		opts.Routes = routes
		// Its system account, reachable from this process alone, is the only
		// way the metadata group's membership changes (membership.go).
		if auth.system.declared() {
			declareSystemAccount(opts)
		}
	}
	return opts, scratch, nil
}

// routeURLs parses a member's peers into the routes it dials, each carrying
// this node's route credential as its userinfo, replacing any an entry carried
// (Tier A refuses one: fleet credentials are derived). A refusal names an entry
// by position, never its text, which can carry a password.
func routeURLs(peers []string, username, password string) ([]*url.URL, error) {
	routes := make([]*url.URL, 0, len(peers))
	for i, raw := range peers {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || u.Host == "" {
			return nil, fmt.Errorf("jetstream: cluster peer %d is not host:port behind "+
				"a nats:// scheme", i)
		}
		u.User = url.UserPassword(username, password)
		routes = append(routes, u)
	}
	return routes, nil
}

// beforeJoining is what a cluster member has to know of the others before its server starts: whether it may join
// them ([askToJoin]), and which of its copies are short of what they hold, so that these are emptied
// (internal/shortcopy). That server then tells them whether the last run on its store ended cleanly. A node that
// runs alone has nobody to ask ([shortcopy.BeforeStartAlone]).
func beforeJoining(ctx context.Context, cfg Config, opts *server.Options, clustered bool) error {
	if !clustered {
		if err := shortcopy.BeforeStartAlone(opts.StoreDir, time.Now()); err != nil {
			logging.Get("queue.jetstream").Warn("short_copies_unread", "error", err,
				"detail", "what this node's last run left about its copies can't be read or removed")
		}
		return nil
	}
	guest, err := askToJoin(ctx, cfg)
	if err != nil {
		return err
	}
	defer guest.Close()
	last := shortcopy.BeforeStart(ctx, opts.StoreDir, opts.ServerName, func(ctx context.Context) (*nats.Conn, func(), error) {
		return joinToAsk(ctx, cfg, guest)
	})
	shortcopy.Begun(opts.Metadata, last, time.Now())
	return nil
}

func startEmbedded(ctx context.Context, cfg Config) (*embeddedServer, error) {
	// A test's broker declares its size and keeps its store in a
	// brokertest.TempDir ([ErrUndeclaredSize], [ErrStoreOutsideTempDir]).
	if err := undeclaredSize(ctx, cfg); err != nil {
		return nil, err
	}
	if err := storeOutsideTempDir(cfg); err != nil {
		return nil, err
	}
	// The authenticator, with this start's keys ([newBrokerAuth]), the system
	// account's by the rule [embeddedOptions] reads for `clustered`.
	auth, err := newBrokerAuth(cfg)
	if err != nil {
		return nil, err
	}
	opts, scratch, err := embeddedOptions(cfg, auth)
	if err != nil {
		return nil, err
	}
	clustered := opts.Cluster.Name != ""
	metaGroup := clustered && (opts.Cluster.Port != 0 || opts.Gateway.Port != 0)

	// The route and leaf ports are probed first because the server binds them
	// LAST, after the store recovery: a taken port would cost minutes of
	// recovery before its Fatalf. The probe does not close the race; a port
	// taken after it is the Fatalf's to report ([deathError]). [AnyPort] names
	// no port to probe. Each has its own sentinel: the remedy is a different
	// setting.
	if opts.LeafNode.Port > 0 {
		free, probeErr := PortAvailable(ctx, opts.LeafNode.Host, opts.LeafNode.Port)
		switch {
		case probeErr != nil:
			removeScratch(scratch)
			return nil, fmt.Errorf("stream.leaf.port %d on %s cannot "+
				"be bound by this node: %w", opts.LeafNode.Port,
				routeHostLabel(opts.LeafNode.Host), probeErr)
		case !free:
			removeScratch(scratch)
			return nil, fmt.Errorf("%w: stream.leaf.port %d is already "+
				"in use on %s, so no stateless node could join the fleet through "+
				"this member — free that port or give this node a different one",
				ErrLeafPortTaken, opts.LeafNode.Port, routeHostLabel(opts.LeafNode.Host))
		}
	}
	if clustered && opts.Cluster.Port != 0 {
		if err = routePortFree(ctx, opts.Cluster.Host, opts.Cluster.Port); err != nil {
			removeScratch(scratch)
			return nil, err
		}
	}

	// The store directory is taken before the server exists ([StoreDirLock]).
	// A scratch store is this process's own, and a leaf has none.
	var dirLock *flock.Lock
	if scratch == "" && opts.StoreDir != "" {
		// Before anything joins the fleet: beforeJoining already does, as a guest.
		if dirLock = cfg.claimed.handOver(); dirLock == nil {
			if dirLock, err = takeStore(storeOf(cfg, opts.StoreDir, metaGroup)); err != nil {
				return nil, err
			}
		}
		if metaGroup { // Before anybody hears of this member.
			err = startsInCluster(opts.StoreDir)
		} else {
			err = startsAlone(opts.StoreDir)
		}
		if err == nil {
			err = beforeJoining(ctx, cfg, opts, metaGroup && auth.system.declared())
		}
		if err != nil {
			dirLock.Release()
			return nil, err
		}
	} else if scratch != "" {
		shortcopy.Begun(opts.Metadata, shortcopy.Ended{Clean: true}, time.Now()) // Its store is new.
	}

	// The death is made before what can declare it: the logger and a leaf's
	// tunnel ([Death]).
	death := newDeath()
	// A leaf's links dial through its tunnel, listening before the server is
	// built and closed only after it stops ([tunnel]).
	var tun *tunnel
	if len(opts.LeafNode.Remotes) > 0 {
		if tun, err = startTunnel(ctx, cfg, death); err != nil {
			dirLock.Release()
			removeScratch(scratch)
			return nil, err
		}
		tun.proxy(opts.LeafNode.Remotes)
	}

	ns, err := server.NewServer(opts)
	if err != nil {
		tun.close()
		dirLock.Release()
		removeScratch(scratch)
		return nil, fmt.Errorf("configure embedded server: %w", err)
	}
	// Before Start, or recovery and store failures log nowhere. Trace stays
	// off (a line per protocol message); Debug is [Config.Debug], not the log
	// level. The logger is also how a Fatalf ends the waits below ([Death]).
	removed := &atomic.Bool{}
	ns.SetLoggerV2(newNATSLogger(cfg, auth, death, removed), cfg.Debug, false, false)
	// Read off the options before Start, which writes the ports it bound back
	// into them from its goroutine. A death is judged against the listeners.
	listeners := listenerSpecs{
		route: listenerSpec{port: opts.Cluster.Port, host: opts.Cluster.Host},
		leaf:  listenerSpec{port: opts.LeafNode.Port, host: opts.LeafNode.Host},
	}
	store, leaf := opts.StoreDir, len(opts.LeafNode.Remotes) > 0
	routing, servesLeaves := opts.Cluster.Port != 0, opts.LeafNode.Port != 0
	// Set before Start; read only by connections Start lets in, which the go
	// statement below orders after it.
	if err = auth.bind(ns); err != nil {
		ns.Shutdown()
		tun.close()
		dirLock.Release()
		removeScratch(scratch)
		return nil, err
	}
	// Read before Start, as the listeners are: the defaults NewServer filled
	// in are the leaf's link's own ([dataPath]).
	pings := leafPingTolerance(opts)
	// Start is joined, and every shutdown waits for it ([shutdownAndClean]).
	started := make(chan struct{})
	go func() {
		defer close(started)
		ns.Start()
	}()

	// The start, then the listeners; only the second is bounded
	// ([listenTimeout], [awaitBoot]).
	err = awaitBoot(ctx, bootWait{
		started: started, death: death,
		ready: ns.ReadyForConnections, listeners: listeners, clustered: clustered,
		timing: cfg.start.resolved(),
		slow: func(elapsed time.Duration) {
			logging.Get("queue.jetstream").Info("embedded_broker_starting",
				"server", cfg.ServerName, "store_dir", store,
				"elapsed_seconds", int(elapsed.Seconds()),
				"detail", "the embedded broker is still starting — recovering "+
					"its file store, which takes as long as the store is large, "+
					"and nats-server reports no progress of its own",
				"hint", "nothing to do while this repeats; a store that recovers "+
					"every time but slowly is recovering what it holds, and an "+
					"interrupt stops the boot once the recovery lets it")
		},
		cancelWaits: func() {
			logging.Get("queue.jetstream").Warn("embedded_start_cancel_waits",
				"server", cfg.ServerName,
				"detail", "the embedded broker is still starting — usually "+
					"recovering its store — and nats-server cannot stop a start "+
					"in progress, so this waits for it before shutting it down",
				"hint", "interrupt again to exit at once; the store recovers "+
					"again at the next start")
		},
	})
	if err != nil {
		shutdownAndClean(ns, started, scratch)
		tun.close()
		dirLock.Release()
		return nil, err
	}
	// Once a start, the keys this broker presents and accepts and where it
	// listens, so a rotation's progress reads node by node.
	auth.logKeys(openListeners(ns, routing, servesLeaves))
	e := &embeddedServer{
		ns: ns, started: started, death: death,
		scratch: scratch, dirLock: dirLock, clustered: clustered, metaGroup: metaGroup, leaf: leaf,
		auth: auth, tunnel: tun, pings: pings, removed: removed, asksCounted: &atomic.Bool{},
	}
	if dirLock != nil {
		e.storeDir = opts.StoreDir
	}
	e.said = storeOf(cfg, opts.StoreDir, metaGroup)
	if !leaf {
		err = jsapi.ServeEveryAnswer(ns)
	}
	if err == nil && !cfg.restores {
		err = e.looksAfterCopies(ctx)
	}
	if err != nil {
		e.shutdown()
		return nil, err
	}
	return e, nil
}

// StoreDirLock is the lock file an embedded member holds inside its configured
// store directory for as long as its broker runs.
//
// nats-server takes none: a second server on one store directory is accepted
// (v2.15.1) and corrupts it silently. The node's database lock cannot stand
// in: the broker starts first, and `store.path` and `stream.store_dir` are
// independent. [startEmbedded], which every embedded member starts through,
// takes it before building the server and releases it once it has stopped; a
// second broker gets [ErrStoreDirHeld] naming the holder. Inside the directory
// because a volume root's parent may be unwritable to a non-root engine;
// nats-server reads only its `jetstream` subdirectory here.
const StoreDirLock = "crewlet-broker.lock"

// ErrStoreDirHeld reports that another broker — in another process, or another
// in this one — holds this store directory ([StoreDirLock]).
var ErrStoreDirHeld = errors.New("jetstream: the stream store directory is held by another broker")

// lockStoreDir takes dir's [StoreDirLock], or says who holds it.
func lockStoreDir(dir string) (*flock.Lock, error) {
	lock, err := flock.Try(filepath.Join(dir, StoreDirLock))
	var held *flock.HeldError
	switch {
	case errors.As(err, &held):
		return nil, fmt.Errorf("%w: stream.store_dir %s is in use by %s. Two "+
			"brokers on one store directory corrupt it, so stop that one — a "+
			"running engine, or a crewlet command reaching the fleet's store "+
			"while the engine is stopped — before starting this one",
			ErrStoreDirHeld, dir, held.Holder)
	case err != nil:
		return nil, err // It names the file, and [takeStore] the setting.
	}
	return lock, nil
}

// bootWait is what [awaitBoot] waits on.
type bootWait struct {
	// started is closed when the server's Start has returned.
	started <-chan struct{}
	// death is the server's declaration that it cannot go on.
	death *Death
	// ready is the server's ReadyForConnections.
	ready func(time.Duration) bool
	// listeners and clustered are what a failure is reported against.
	listeners listenerSpecs
	clustered bool
	timing    startTiming
	// slow is told how long the start has been running, once every
	// timing.report while it is.
	slow func(elapsed time.Duration)
	// cancelWaits is told that the caller cancelled while the start was
	// still running, so the shutdown after the wait will wait for it.
	cancelWaits func()
}

// awaitBoot waits for a starting server: its Start, as long as that takes,
// then its listeners, for at most the listener budget.
//
// Besides success it ends on the server's death ([deathError], in either
// half), a Start that returned but never reported ready ([notReadyError]), or
// the context. The context ends the WAIT, never the start, which nats-server
// cannot stop: a cancel in the first half says the shutdown will wait for the
// recovery, and a second interrupt is the way out (cmd/crewlet hands the
// signals back at the first). The caller shuts down ([shutdownAndClean]).
func awaitBoot(ctx context.Context, w bootWait) error {
	begun := time.Now()
	report := time.NewTicker(w.timing.report)
	defer report.Stop()
	for running := true; running; {
		select {
		case <-w.started:
			running = false
		case <-w.death.Done():
			return deathError(w.death.Err(), w.listeners)
		case <-report.C:
			w.slow(time.Since(begun))
		case <-ctx.Done():
			// Only a start still running is announced: the select picks at
			// random between a cancel and a Start that has also returned.
			select {
			case <-w.started:
			default:
				w.cancelWaits()
			}
			return fmt.Errorf("waiting for the embedded nats server to start: %w",
				ctx.Err())
		}
	}
	// A Start can return past a Fatalf, and the select above picks at random
	// between the two, so the death is asked about first.
	if cause := w.death.Err(); cause != nil {
		return deathError(cause, w.listeners)
	}

	ready := make(chan bool, 1)
	go func() { ready <- w.ready(w.timing.listen) }()
	select {
	case ok := <-ready:
		// A death that came with readiness is still a death: the route
		// listener's Fatalf can land with the answer, and the select picks
		// at random.
		if cause := w.death.Err(); cause != nil {
			return deathError(cause, w.listeners)
		}
		if !ok {
			return notReadyError(w.timing.listen, w.clustered)
		}
		return nil
	case <-w.death.Done():
		return deathError(w.death.Err(), w.listeners)
	case <-ctx.Done():
		// Not waited for: it ends within its budget into a buffered channel.
		return fmt.Errorf("waiting for the embedded nats server's listeners: %w",
			ctx.Err())
	}
}

// notReadyError is a server whose Start returned and which then neither
// reported ready inside the listener budget nor declared itself dead.
//
// It names no listener: a failed bind is a Fatalf ([deathError]), and a port
// inferred from a listener not bound YET would misreport, say, a refused store.
func notReadyError(budget time.Duration, clustered bool) error {
	return fmt.Errorf("embedded nats server finished starting but did not "+
		"report its listeners ready within %v (clustered: %v), and declared no "+
		"failure", budget, clustered)
}

// listenerSpec is one listener a member was configured to open: its port, 0
// for none, and the address it binds.
type listenerSpec struct {
	port int
	host string
}

// listenerSpecs is the two listeners a taken port is reported against, each
// with its own sentinel and its own setting.
type listenerSpecs struct{ route, leaf listenerSpec }

// deathError is what a broker that declared itself dead during its boot means
// to whoever started it.
//
// A port lost between the probe and the bind keeps its sentinel: it is the one
// fatal a different number fixes, so harnesses retry on [ErrRoutePortTaken]
// and [ErrLeafPortTaken] and no other [ErrBrokerDied]. It is recognised from
// the error value (EADDRINUSE and the address), never the sentence. Anything
// else is nats-server's own reason, wrapped once: it names what failed better
// than a summary could.
func deathError(cause error, listeners listenerSpecs) error {
	var op *net.OpError
	if errors.Is(cause, syscall.EADDRINUSE) && errors.As(cause, &op) {
		if addr, ok := op.Addr.(*net.TCPAddr); ok {
			switch listeners.bound(addr) {
			case &listeners.route:
				return fmt.Errorf("%w: stream.cluster.port %d on %s was taken "+
					"while this member was starting, so its route listener could "+
					"not bind and it could never form a route to a peer — free "+
					"that port or give this node a different one: %w",
					ErrRoutePortTaken, listeners.route.port,
					routeHostLabel(listeners.route.host), cause)
			case &listeners.leaf:
				return fmt.Errorf("%w: stream.leaf.port %d on %s was taken "+
					"while this member was starting, so no stateless node could "+
					"join the fleet through it — free that port or give this "+
					"node a different one: %w", ErrLeafPortTaken,
					listeners.leaf.port, routeHostLabel(listeners.leaf.host), cause)
			}
		}
	}
	return fmt.Errorf("embedded nats server could not start: %w", cause)
}

// bound names which configured listener a failed bind was for, or nil.
//
// By port, and by address only where both share it (Tier A allows that only on
// addresses that cannot overlap). A host given as a name cannot be compared
// with its resolved address, so it answers nil rather than guess, and the
// caller reports nats-server's sentence, which names the port.
func (l *listenerSpecs) bound(addr *net.TCPAddr) *listenerSpec {
	var hits []*listenerSpec
	for _, spec := range []*listenerSpec{&l.route, &l.leaf} {
		if spec.port > 0 && spec.port == addr.Port {
			hits = append(hits, spec)
		}
	}
	switch len(hits) {
	case 0:
		return nil
	case 1:
		return hits[0]
	}
	for _, spec := range hits {
		if spec.host == "" && (len(addr.IP) == 0 || addr.IP.IsUnspecified()) {
			return spec
		}
		if ip := net.ParseIP(spec.host); ip != nil && ip.Equal(addr.IP) {
			return spec
		}
	}
	return nil
}

// awaitClusterReady waits until this member can serve what its caller does next
// (a no-op solo and for an external URL). Each alone failed:
//   - JetStream current: until the metadata group has a leader (~8 s), a replicated
//     create blocks rather than fails.
//   - Routed to enough peers: the leader may place a stream on a member not yet routed
//     here, whose raft group never commits.
//   - The metadata leader answering: "current" is local, true with no leader (raft.go
//     isCurrent), and a create sent to none is dropped for a whole [jsprovision.AskTerm].
//     Asked every [clusterReadyAsk] through js, the path the creates will take.
//   - Its copies led ([embeddedServer.held]): a start that gives a stream its majority
//     back starts an election too, and a read that meets one ends the boot.
//   - The metadata group counting it, under a bound of its own ([embeddedServer.awaitCounted]).
func (e *embeddedServer) awaitClusterReady(ctx context.Context, js jetstream.JetStream, replicas int) error {
	if e == nil || !e.clustered {
		return nil
	}
	r := e.readiness()
	needs := needsOf(replicas, r.grace)
	// answered is errNotAsked until the question is put, so a wait that never
	// asked does not report the leader silent.
	answered := errNotAsked
	streams := 0
	ready := func(last bool) bool {
		routed := e.routePeers()
		if !e.ns.JetStreamIsCurrent() {
			return false
		}
		askCtx, cancel := context.WithTimeout(ctx, r.ask)
		defer cancel()
		//metaterm:bound a readiness poll, each ask clusterReadyAsk (a read's term) inside its timeout
		info, err := js.AccountInfo(askCtx)
		if answered = err; err != nil {
			return false
		}
		streams = info.Streams
		_, unled, err := e.held()
		if !needs.met(len(routed), streams, err == nil && len(unled) == 0, time.Now(), last) {
			return false
		}
		e.wentOnWithout(ctx, routed, needs.placing, unled, err)
		return true
	}
	// What ends the start, looked at on both sides of ready, which doesn't tell: A LIST NO
	// LONGER WRITTEN stays so until the process ends, and a member that has one answers the
	// fleet's asks with "no leader". ONE THAT WAS TAKEN OUT has heard of it once it is ready.
	stopped := func() error {
		if e.takenOut() {
			return ErrTakenOut
		}
		if stop, is := stoppedwrites.ReadList(e.ns); is {
			return storeUnwritable(e.said, errors.New(stop.Cause))
		}
		return nil
	}
	deadline := time.Now().Add(r.timeout)
	for time.Now().Before(deadline) {
		if err := stopped(); err != nil {
			return err
		}
		if ready(false) {
			return e.awaitCounted(ctx, stopped)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for jetstream cluster %q: %w",
				e.ns.ClusterName(), ctx.Err())
		case <-time.After(r.poll):
		}
	}
	// One last look, so the final poll's timing fails no member that got there.
	if err := stopped(); err != nil {
		return err
	}
	if ready(true) {
		return e.awaitCounted(ctx, stopped)
	}
	// Each condition named, for its own remedy: never current is a metadata
	// group that could not form; too few peers is routing (a firewall, an
	// advertise address, a peer not started); never answered is no reachable
	// leader.
	said := fmt.Sprint(answered)
	if answered == nil {
		said = fmt.Sprintf("yes, it holds %s", words.Count(streams, "stream", "streams"))
	}
	return fmt.Errorf("embedded nats server %q is not ready to serve a "+
		"%d-replica stream within %s: jetstream current=%t, routed to %s "+
		"(want %d peers until the fleet holds its streams), metadata leader answered: %s", e.ns.Name(),
		replicas, r.timeout, e.ns.JetStreamIsCurrent(), words.And(e.routePeers()), needs.placing, said)
}

// wentOnWithout says what a start goes on without, one line for each: the members it
// isn't routed to, and the streams nobody leads, or why that can't be told. NONE OF IT IS
// REFUSED: the boot may need none of them, and a step that does says so by name.
func (e *embeddedServer) wentOnWithout(ctx context.Context, routed []string, peers int, unled []string, unread error) {
	said := logging.Get("queue.jetstream")
	if len(routed) < peers {
		said.WarnContext(ctx, "jetstream_member_unreached", "server", e.ns.Name(),
			"routed_to", routed, "want_peers", peers,
			"detail", "the fleet's broker goes on with a majority of its members, and this node starts "+
				"on it; a stream or bucket it doesn't hold yet can't be made until the others are back")
	}
	switch {
	case unread != nil:
		said.WarnContext(ctx, "jetstream_streams_unread", "server", e.ns.Name(), "error", unread,
			"detail", "this node starts without knowing that the streams it holds have their leaders")
	case len(unled) > 0:
		said.WarnContext(ctx, "jetstream_streams_unled", "server", e.ns.Name(), "streams", unled,
			"detail", "too few of these streams' copies are up to elect a leader, so what this node reads "+
				"from them or writes to them fails until more are")
	}
}

// details is each stream this member has a copy of, with its configuration or without.
// By the server's own monitoring, which answers at once: asked of the streams, one with
// no leader answers when it has one.
//
// REFUSED UNTIL ITS METADATA IS READ BACK, by nats-server's own check of it (monitor.go,
// healthz): the streams' groups start with that, and one whose group hasn't reads as led
// by this server (jetstream_cluster.go, clusterInfo).
func (e *embeddedServer) details(config bool) ([]server.StreamDetail, error) {
	const doing = "jetstream: read which streams this member holds"
	if health := e.ns.Healthz(&server.HealthzOptions{JSMetaOnly: true}); health.Error != "" {
		return nil, fmt.Errorf("%s: %s", doing, health.Error)
	}
	copies, err := e.ns.JszAccount(&server.JSzOptions{
		Account: server.DEFAULT_GLOBAL_ACCOUNT, Streams: true, Config: config})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	return copies.Streams, nil
}

// held names the streams this member has a copy of ([embeddedServer.details]), apart by
// whether that copy has heard from a leader.
func (e *embeddedServer) held() (led, unled []string, err error) {
	streams, err := e.details(false)
	if err != nil {
		return nil, nil, err
	}
	for _, stream := range streams {
		if stream.Cluster != nil && stream.Cluster.Leader == "" {
			unled = append(unled, stream.Name)
			continue
		}
		led = append(led, stream.Name)
	}
	slices.Sort(led)
	slices.Sort(unled)
	return led, unled, nil
}

// startNeeds is what a member the metadata leader answers waits for, by how many copies
// this node's settings ask for (never the seed list): peers, and its streams' leaders.
//
// ALL PEERS TO PLACE A STREAM, AND NOBODY WHERE THE STREAMS STAND: the leader's answer says that
// a majority of the members there are is up, and the streams' leaders that enough of their copies
// are. HOW MANY COPIES THIS NODE'S FILE ASKS FOR SAYS NOTHING OF EITHER: the fleet may keep another
// number, and a start that held out for the file's kept a node down that the fleet needed.
type startNeeds struct {
	// placing is every other member a new stream's copies go to.
	placing int
	// grace is how long the others are waited for once the leader has answered, from
	// since on ([lostMemberGrace]).
	grace time.Duration
	since time.Time
}

// needsOf is what a start needs for streams of this many copies.
func needsOf(replicas int, grace time.Duration) *startNeeds {
	// An R=1 stream needs no peer: the floor is zero, not a negative.
	return &startNeeds{placing: max(replicas-1, 0), grace: grace}
}

// met reports whether a member routed to this many peers starts at now, of a fleet whose
// broker holds streams. led is whether every one it has a copy of has a leader. last is
// the wait running out, which ends the wait for a member the fleet can do without, and
// for a stream too few of whose copies are up.
func (n *startNeeds) met(routed, streams int, led bool, now time.Time, last bool) bool {
	if routed < n.placing {
		if streams == 0 {
			return false
		}
		if n.since.IsZero() {
			n.since = now
		}
		if !last && now.Sub(n.since) < n.grace {
			return false
		}
	}
	return led || last
}

// errNotAsked is the metadata question a readiness wait never got as far as
// putting, because this member was never current.
var errNotAsked = errors.New("not asked: the member was never current")

// awaitLeafReady waits until a leaf's DATA LINK is up and the fleet's
// JetStream answers across it: the link in the global account, which the
// queue's connection rides ([awaitLinked]). A no-op for anything but a leaf.
func (e *embeddedServer) awaitLeafReady(ctx context.Context, js jetstream.JetStream) error {
	if e == nil || !e.leaf {
		return nil
	}
	return e.awaitLinked(ctx, js, server.DEFAULT_GLOBAL_ACCOUNT, "")
}

// awaitLeaseLink is [embeddedServer.awaitLeafReady] for the LEASE LINK, asked
// on js, a client over the lease connection ([Queue.DialLeases]).
func (e *embeddedServer) awaitLeaseLink(ctx context.Context, js jetstream.JetStream) error {
	if e == nil || !e.leaf {
		return nil
	}
	return e.awaitLinked(ctx, js, LeaseAccount, "lease ")
}

// awaitLinked waits until the leaf's link in account is up and the fleet's
// JetStream answers js across it; which names the link in what it says.
//
// Both: a link counts as up once accepted while the member may still be
// recovering, and only a JetStream answer proves the link. BY ACCOUNT, since a
// leaf holds two links ([leafRemotes]) and either up says nothing of the
// other. Bounded as a clustered member's wait ([clusterReadyTimeout]), since
// the far side is a cluster ([Config.Clustered]).
func (e *embeddedServer) awaitLinked(ctx context.Context, js jetstream.JetStream, account, which string) error {
	answered, last := e.awaitAnswer(ctx, js, func() bool { return e.linked(account) })
	switch {
	case answered:
		return nil
	case ctx.Err() != nil:
		// The caller's deadline says nothing about the link (absent or
		// not formed YET), so no setting is named.
		return fmt.Errorf("waiting for leaf %q's %slink (account %s) to reach the "+
			"fleet: %w", e.ns.Name(), which, account, ctx.Err())
	}
	timeout := e.readiness().timeout
	if !e.linked(account) {
		// The key is named: a refusing member looks like an absent one from
		// here, and only the members' broker_peer_refused lines say which.
		said := e.tunnel.refusals(account)
		if said != "" {
			said = ". When last asked: " + said
		}
		return fmt.Errorf("leaf %q made no %slink to any member (account %s) within %s — "+
			"stream.leaf.urls names no member that is up and answers there, on its "+
			"stream.leaf.port or at its dashboard's address, a firewall is between "+
			"them, or every member refused this node's key (it presents secrets.keys "+
			"id %q; see broker_peer_refused on the members)%s",
			e.ns.Name(), which, account, timeout, e.presentedKey(), said)
	}
	return fmt.Errorf("leaf %q's %slink (account %s) is up but the fleet's JetStream did "+
		"not answer across it within %s: %w", e.ns.Name(), which, account, timeout, last)
}

// awaitAnswer asks the fleet's JetStream over js until it answers, at each look that finds
// a way to it, for as long as this broker waits for the fleet ([readiness]) and ctx lasts.
// last is why the last ask went without an answer, nil where nothing could be asked. An ask
// that ctx cuts short says nothing of the fleet, so it stands for none.
func (e *embeddedServer) awaitAnswer(ctx context.Context, js jetstream.JetStream, reached func() bool) (answered bool, last error) {
	r := e.readiness()
	deadline := time.Now().Add(r.timeout)
	for time.Now().Before(deadline) {
		if reached() {
			askCtx, cancel := context.WithTimeout(ctx, r.ask)
			//metaterm:bound a readiness poll, each ask clusterReadyAsk (a read's term) inside its timeout
			_, err := js.AccountInfo(askCtx)
			cancel()
			if err == nil {
				return true, nil
			}
			if ctx.Err() == nil {
				last = err
			}
		}
		select {
		case <-ctx.Done():
			return false, last
		case <-time.After(r.poll):
		}
	}
	return false, last
}

// linked reports whether this leaf's link in account is up: the leaf holds a
// leaf connection bound to it. Asked by account, never by count
// ([leafRemotes]); no round trip.
func (e *embeddedServer) linked(account string) bool {
	leafz, err := e.ns.Leafz(&server.LeafzOptions{Account: account})
	return err == nil && leafz.NumLeafs > 0
}

// relink drops this leaf's link in account, so its remote dials the next of
// its URLs once the leaf's reconnect interval has passed (leafnode.go
// pickNextURL, v2.15.4): how the lease link leaves a member that answers
// nothing ([Queue.DialLeases]).
func (e *embeddedServer) relink(account string) error {
	leafz, err := e.ns.Leafz(&server.LeafzOptions{Account: account})
	if err != nil {
		return fmt.Errorf("jetstream: find the leaf's link in account %s: %w", account, err)
	}
	if len(leafz.Leafs) == 0 {
		return fmt.Errorf("jetstream: the leaf has no link in account %s to move", account)
	}
	for _, l := range leafz.Leafs {
		if err := e.ns.DisconnectClientByID(l.ID); err != nil {
			return fmt.Errorf("jetstream: drop the leaf's link in account %s: %w", account, err)
		}
	}
	return nil
}

// embeddedReconnectWait is how long a connection to this process's own broker
// waits between reconnect attempts: the external dial's second, since nothing
// about the wait differs by where the server runs.
const embeddedReconnectWait = time.Second

// embeddedReconnects is how many failed attempts in a row a connection to this
// process's own broker makes before the client closes it for good, which stops
// the node ([connectionLoss]).
//
// A push-off (slow consumer, stale connection) is undone by the first attempt,
// and success restarts the count; only a stopped broker, which nothing but the
// process restarts, runs them out. So this is how long a node with a dead
// broker stays up dark before its supervisor restarts both. That holds only
// because every attempt is at THIS member ([embeddedServer.connect]). The span
// is [listenTimeout], spent one wait at a time: a reconnect asks a started
// server what a boot does, where nats.go's default meant two minutes dark.
const embeddedReconnects = int(listenTimeout / embeddedReconnectWait)

// connect opens a client connection to this server through an in-memory pipe,
// on every topology: never slower than loopback (p50 on a three-member mesh:
// request-reply 12 µs against 19 µs, an R3 sync publish 257 µs against 309 µs)
// and needing no listener, so a member's routing listener is loopback and
// advertised to nobody ([embeddedOptions]). Its handshake timeout and
// reconnect span are [listenTimeout] ([embeddedReconnects]).
//
// Held to the contract ([carriesTheContract]) with the reconnect watch beside
// it; this and [dialWith] alone open one. at says where a close NATS makes for
// good is recorded, zero when the owner notices ([watched]); as is the identity
// it presents, the engine's or the lease connection's ([brokerAuth.bind]).
func (e *embeddedServer) connect(at watched, as processUser) (*nats.Conn, error) {
	opts := []nats.Option{
		nats.Timeout(listenTimeout),
		nats.MaxReconnects(embeddedReconnects),
		nats.ReconnectWait(embeddedReconnectWait),
		// This member and no other: a pool holding a discovered peer would
		// reconnect onto its broker, and when this member stopped the node
		// would run on with it dead instead of running out its reconnects.
		// No member advertises a peer now; this keeps it so if that changes.
		nats.IgnoreDiscoveredServers(),
		nats.ReconnectHandler(reconnectWatch{
			log: logging.Get("queue.jetstream"), embedded: true}.reconnected),
		// Async errors through the engine's logger, not raw stderr
		// ([clientErrors]).
		nats.ErrorHandler(clientErrors{log: logging.Get("queue.jetstream")}.reported),
	}
	opts = append(opts, watchClose(at, true, "")...)
	// With a key minted at this start: the authenticator admits nothing
	// that presents none, in process or not.
	opts = append(opts, nats.InProcessServer(e.reached()), as.option())
	nc, err := nats.Connect("", opts...)
	if err != nil {
		return nil, err
	}
	if nc, err = heldToTheContract(nc, true); err != nil {
		return nil, err
	}
	at.track(nc)
	return nc, nil
}

// reached is this server as a connection in its process dials it: a member's as
// it is, and a leaf's with the link behind it, whose drop takes the answers on it
// though the connection stays ([jsapi.Renewing]).
func (e *embeddedServer) reached() nats.InProcessConnProvider {
	if meter := e.linkMeter(); meter != nil {
		return acrossTunnel{InProcessConnProvider: e.ns, meter: meter}
	}
	return e.ns
}

// acrossTunnel is a leaf's own server, counting how often its data link was made
// anew by the sockets its meter was given. NOTHING ELSE GIVES IT ONE: no probe goes
// through the tunnel, so a link that stands counts none. The lease link's drop is
// not counted, so it costs a read under way one request more, and no answer.
type acrossTunnel struct {
	nats.InProcessConnProvider
	meter *LinkMeter
}

func (a acrossTunnel) Renewals() uint64 { return uint64(a.meter.Opened()) }

// shutdown stops the server, then lets its store directory go.
//
// The lock outlives the server: released earlier, the next broker could start
// on a directory still being written (bar the late write [Server.Shutdown]
// names). A leaf's tunnel closes after its server has closed the link through
// it; closed first, it would cut a link the server re-dials into nothing.
func (e *embeddedServer) shutdown() {
	_ = e.shutdownSynced(nil)
}

// shutdownSynced is [embeddedServer.shutdown] that hands the stopped server's
// store directory to sync before letting it go, so what sync makes durable is
// all the server wrote (bar the late write [Server.Shutdown] names) and no
// other broker writes there meanwhile. A nil sync, or no configured store
// directory, syncs nothing.
func (e *embeddedServer) shutdownSynced(sync func(dir string) error) error {
	off := e.steps.close()
	stopped := func() error { return nil }
	if !off { // Else it was written as the member stepped aside, and there is nothing to read now.
		stopped = e.copies.LeaveList()
	}
	e.copies.Close()
	e.alone.Close()
	shutdownAndClean(e.ns, e.started, e.scratch)
	if err := stopped(); err != nil {
		logging.Get("queue.jetstream").Warn("stream_blocks_unlisted", "error", err,
			"detail", "the next start can't tell whether files of this member's streams went missing while it was stopped")
	}
	e.tunnel.close()
	var err error
	if sync != nil && e.storeDir != "" {
		err = sync(e.storeDir)
	}
	e.dirLock.Release()
	return err
}

// stoppable is the half of a nats-server that [shutdownAndClean] drives, and
// the seam its order is tested at.
type stoppable interface {
	Shutdown()
	WaitForShutdown()
}

// shutdownAndClean waits for the server's Start to return, then stops the
// server and removes its scratch store, in that order, for every teardown.
//
// Start first: it checks for no Shutdown, so one overlapping it (only
// [startEmbedded]'s failure paths can) is undone, the store reopened and a
// deleted scratch directory made again (server.go Start, v2.15.1). Both calls:
// Shutdown returns at once if one is running, WaitForShutdown waits for it.
// Neither joins a consumer's state flush (consumerFileStore.flushLoop), which
// v2.15.4 waits for only 100 ms, so under load a write can land after this
// returns. Until a pinned nats-server joins that loop, a test's store must be
// in a brokertest.TempDir ([ErrStoreOutsideTempDir]), whose removal retries
// (crewlet/crewlet#1079); both go once it does.
func shutdownAndClean(ns stoppable, started <-chan struct{}, scratch string) {
	<-started
	ns.Shutdown()
	ns.WaitForShutdown()
	removeScratch(scratch)
}

// removeScratch deletes a scratch store directory. A failure is logged rather
// than returned: the broker is already down, and a leftover temp directory is
// not a reason to fail a shutdown the caller cannot retry.
func removeScratch(dir string) {
	if dir == "" {
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		logging.Get("queue.jetstream").Warn("embedded_scratch_not_removed", "dir", dir, "error", err)
	}
}

// presentedKey is the configured id of the key this broker's fleet
// credentials derive from, for a sentence that has to name it — "none" for a
// broker given no keyring.
func (e *embeddedServer) presentedKey() string {
	if e.auth == nil || e.auth.fleet.IsZero() {
		return "none"
	}
	return e.auth.fleet.activeID
}

// memberAddress is one entry of a leaf's list ([Config.LeafURLs]).
type memberAddress struct {
	// dial is what the leaf's server is given, and asks the tunnel for.
	dial *url.URL
	// api is the address of the member's API where the entry names that, and
	// "" where it names the member's leaf listener.
	api string
}

// memberAddresses reads a leaf's list.
//
// AN API'S ADDRESS IS GIVEN TO NATS-SERVER AS ONE THAT NOBODY HAS (RFC 5737),
// its place in the list as the port: the server looks a name up before it asks
// its proxy for it (leafnode.go connectToRemoteLeafNode, v2.15.4), and a node
// behind a proxy of its own may resolve none. Only the tunnel reads it, and the
// log has the address in its place ([newNATSLogger]).
func memberAddresses(urls []string) ([]memberAddress, error) {
	out := make([]memberAddress, 0, len(urls))
	for i, raw := range urls {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || u.Host == "" {
			return nil, fmt.Errorf("jetstream: leaf URL %d is not an address "+
				"behind a nats-leaf://, nats://, https:// or http:// scheme", i)
		}
		u.User = nil
		m := memberAddress{dial: u}
		if u.Scheme == "https" || u.Scheme == "http" {
			m.api = u.String()
			m.dial = &url.URL{Scheme: "nats-leaf", Host: net.JoinHostPort("192.0.2.1", strconv.Itoa(i+1))}
		}
		out = append(out, m)
	}
	return out, nil
}

// leafRemotes is a leaf's two remotes, each with all of cfg's URLs: the DATA
// LINK in the global account and the isolated LEASE LINK in [LeaseAccount]
// (package doc), each presenting the leaf's seed ([FleetAuth]).
//
// ONE REMOTE WITH EVERY URL FOR EACH ACCOUNT: a remote per member would bring
// interest in by every link; a remote rotates through its own shuffled copy,
// so the links land on members independently. A second remote in the global
// account would evict the first on every connect (leafnode.go
// addLeafNodeConnection, v2.15.4: same leaf, cluster and remote account). An
// nkey, never a credential in the URL (Tier A refuses one): CONNECT signs the
// member's nonce, and hands the member no secret. The member's first INFO is
// waited for [leafHandshakeTerm].
func leafRemotes(cfg Config) ([]*server.RemoteLeafOpts, error) {
	data, leases := &server.RemoteLeafOpts{}, &server.RemoteLeafOpts{LocalAccount: LeaseAccount, RequestIsolation: true}
	for _, r := range []*server.RemoteLeafOpts{data, leases} {
		members, err := memberAddresses(cfg.LeafURLs)
		if err != nil {
			return nil, err
		}
		r.Nkey, r.FirstInfoTimeout, r.NoRandomize = cfg.FleetAuth.leafSeed(), leafHandshakeTerm, cfg.LeafURLsInOrder
		if !cfg.LinksInClear {
			r.TLSConfig, r.TLSHandshakeFirst = cfg.FleetAuth.identity.Link(leafProtocol, nil), true
			r.TLSTimeout = leafHandshakeTerm.Seconds()
		}
		for _, m := range members {
			r.URLs = append(r.URLs, m.dial)
			// A MEMBER TELLS A LEAF WHERE THE OTHERS LISTEN, and the leaf dials
			// those first when it links again. A node that was given the address
			// of an API may reach none of them.
			r.IgnoreDiscoveredServers = r.IgnoreDiscoveredServers || m.api != ""
		}
	}
	return []*server.RemoteLeafOpts{data, leases}, nil
}

// routeProtocol and leafProtocol are what the TLS of a route and of a leaf
// link is for ([nodetls.Identity.Link]), so that a connection made for the one
// listener is good for no other.
const (
	routeProtocol = "crewlet-route/1"
	leafProtocol  = "crewlet-leaf/1"
)

// leafHandshakeTerm bounds a leaf link's handshake at both ends: its TLS, which
// a route's has the same time for, the leaf's wait for the member's first INFO
// (FirstInfoTimeout) and the member's for the leaf's CONNECT (its leaf
// listener's AuthTimeout), each on its own.
//
// A request's term ([jsapi.RequestTerm]): the handshake is two round trips,
// the leaf's wait spans three crossings and the member's four (v2.15.2), and
// each crossing queues behind the link. nats-server's own one and two seconds
// kept a leaf behind a queue deeper than about a second from relinking. The
// leaf still gives the member's answer to CONNECT a fixed two seconds
// (leafnode.go connectProcessTimeout), so no leaf links across a longer round
// trip whatever this is. The cost: a silent peer is held five seconds, not two.
const leafHandshakeTerm = jsapi.RequestTerm

// dial opens a NATS connection to an external server with this package's own
// reconnect policy, held to the transport's contract. The caller owns the
// connection and must close it; at says where a close NATS makes for good is
// recorded, and is the zero value where the caller is the one to notice — see
// [watched]. meter counts every socket the connection opens, its reconnects'
// included, as the node's data link ([LinkMeter]); nil for a dial that is not
// it.
//
// Unexported: another package reaches it through [Queue.DialOwned], which
// dials the estate the queue already proved.
func dial(cfg Config, at watched, meter *LinkMeter) (*nats.Conn, error) {
	opts, recorded, err := dialOptions(cfg, meter)
	if err != nil {
		return nil, err
	}
	return dialWith(cfg, at, opts, recorded)
}

// dialLeases opens the LEASE CONNECTION to an external server: [dial] with
// [dialLeaseOptions], unmetered, since it is not the data link the meter
// reads ([LinkMeter]).
func dialLeases(cfg Config, at watched) (*nats.Conn, error) {
	opts, recorded, err := dialLeaseOptions(cfg)
	if err != nil {
		return nil, err
	}
	return dialWith(cfg, at, opts, recorded)
}

// dialWith opens a connection to an external server with opts, which dial
// through recorded, held to the transport's contract and to a server that
// authenticates and is of a supported release ([releaseFloors]); the one dial
// [dial] and [dialLeases] share.
func dialWith(cfg Config, at watched, opts []nats.Option, recorded *infoDialer) (*nats.Conn, error) {
	opts = append(opts, watchClose(at, false, cfg.URL)...)
	nc, err := nats.Connect(cfg.URL, opts...)
	if err != nil {
		// By host and port, never cfg.URL, which may carry a password into
		// a boot's stderr ([serverAddresses]).
		return nil, fmt.Errorf("dial %s: %w", serverAddresses(cfg.URL), unquoted(err))
	}
	// Held to the same contract as [embeddedServer.connect].
	if nc, err = heldToTheContract(nc, false); err != nil {
		return nil, err
	}
	// Then to a server that authenticates and is of a release that keeps its
	// streams, from the handshake's INFO. After the contract, so a server
	// short of both is refused for its max_payload, as the suites staging that
	// refusal expect.
	if nc, err = heldToItsInfo(nc, recorded, cfg.URL); err != nil {
		return nil, err
	}
	at.track(nc)
	return nc, nil
}

// externalHandshake bounds each attempt to reach an EXTERNAL server, a phase
// at a time: the TCP connect to a member (its name's addresses sharing it,
// [memberDialer]), then TLS and INFO, CONNECT, PING, PONG.
//
// A request's term ([jsapi.RequestTerm]), not the embedded [listenTimeout]:
// nothing remote has answered yet, and each handshake line queues at the
// link's bottleneck like a request, so two seconds failed every attempt behind
// a deep queue. The cost: the reconnect loop gives each silent member a dial's
// term and each wedged one a handshake's, so two dead members ahead of the
// live one take 10 to 20 s, which at the floor lease (15 s, renewed every 5 s)
// can hand its seats to a peer; the deployment guide says list live members.
const externalHandshake = jsapi.RequestTerm

// externalWriteDeadline is how long one socket Write of an external dial's
// client may take before it gives the connection up (nats.FlusherTimeout): the
// largest Write, at the slowest link pace allowed (objstore.MiBPace), ~8 min.
// The client (nats.go v1.55.0) flushes its 32 KiB write buffer, or after a
// reconnect its up-to-8 MiB reconnect buffer, as ONE Write under ONE deadline,
// and a cut Write closes the connection. At the client's minute a write over
// ~2 MiB at the floor broke the connection long before jsapi's WriteBound.
// So: one message at queue.MaxPayloadBytes behind the larger buffer, at the
// floor (jsapi.Sending). The cost: a dead connection under a large Write is
// given up only at this deadline, holding the connection's lock, so every
// caller on the queue's connection waits behind each large Write ahead of it;
// a renewal rides the lease connection, whose lock no bulk takes (ADR-0174).
var externalWriteDeadline = jsapi.Sending(
	max(nats.DefaultWriteBufSize, nats.DefaultReconnectBufSize)+queue.MaxPayloadBytes, objstore.MiBPace)

// dialOptions is the option list and the [infoDialer] it dials through, which
// keeps the INFO line [requiresAuthentication] reads. Separated from the dial
// so a test asserts what a config produces without a broker; asserting on the
// connection would test NATS's own option, behind a real TLS server.
func dialOptions(cfg Config, meter *LinkMeter) ([]nats.Option, *infoDialer, error) {
	// A custom dialer loses the client's split of its Timeout among a name's
	// addresses, so the client skips its lookup and [memberDialer] resolves
	// and shares [externalHandshake]. Every socket is the meter's.
	recorded := newInfoDialer(externalHandshake, meter)
	opts := []nats.Option{
		nats.SetCustomDialer(recorded),
		nats.SkipHostLookup(),
		nats.Name("crewlet"),
		// Reconnect forever: a broker blip must not become a node restart,
		// since coordination tells "unreachable" from "not mine" so a node
		// keeps its seats through an outage.
		nats.MaxReconnects(-1),
		nats.ReconnectWait(time.Second),
		nats.Timeout(externalHandshake),
		// The largest Write at the floor, not the client's minute
		// ([externalWriteDeadline]).
		nats.FlusherTimeout(externalWriteDeadline),
		// Say so when a reconnect lands on a member below the contract or
		// of a release a boot refuses, which a boot cannot check
		// ([reconnectWatch]).
		nats.ReconnectHandler(newReconnectWatch(
			logging.Get("queue.jetstream")).reconnected),
		// Async errors through the engine's logger, not raw stderr
		// ([clientErrors]).
		nats.ErrorHandler(clientErrors{log: logging.Get("queue.jetstream")}.reported),
	}
	if cfg.Credentials != "" {
		opts = append(opts, nats.UserCredentials(cfg.Credentials))
	}
	if cfg.Token != "" {
		opts = append(opts, nats.Token(cfg.Token))
	}
	// Checked here: nats.Connect's failure for an unreadable file reads as an
	// unreachable broker. The caller names the estate; this names the file
	// and the field.
	if cfg.TLS.CA != "" {
		if _, err := os.Stat(cfg.TLS.CA); err != nil {
			return nil, nil, fmt.Errorf("tls.ca %s: %w", cfg.TLS.CA, err)
		}
		opts = append(opts, nats.RootCAs(cfg.TLS.CA))
	}
	if cfg.TLS.Cert != "" {
		for field, path := range map[string]string{
			"tls.cert": cfg.TLS.Cert, "tls.key": cfg.TLS.Key,
		} {
			if _, err := os.Stat(path); err != nil {
				return nil, nil, fmt.Errorf("%s %s: %w", field, path, err)
			}
		}
		opts = append(opts, nats.ClientCert(cfg.TLS.Cert, cfg.TLS.Key))
	}
	return opts, recorded, nil
}

// leaseDeadAfter is how long the LEASE CONNECTION to an external server may
// stay silent before its client gives it up: one heartbeat at the shortest
// lease config allows, the heartbeat a renewal behind it has to make. The TTL
// in force is not known at the dial, and this bound holds at every TTL.
const leaseDeadAfter = config.MinLeaseTTL / seat.HeartbeatRatio

// leasePingsOut is how many pings the lease connection's client leaves
// unanswered before it calls the connection stale: the client's own default,
// set so [leasePingEvery] is derived from the number in force. nats.go checks
// at each ping tick (nats.go processPingTimer, v1.55.0), so a connection dies
// within (leasePingsOut + 1) intervals of its last pong.
const leasePingsOut = nats.DefaultMaxPingOut

// leasePingEvery is the lease connection's ping interval: so that
// (leasePingsOut + 1) of them are [leaseDeadAfter], 1.667 s.
const leasePingEvery = leaseDeadAfter / (leasePingsOut + 1)

// leaseConnName is the name the lease connection gives the server, so an
// operator reading its connz tells it from the queue's "crewlet".
const leaseConnName = "crewlet-leases"

// dialLeaseOptions is [dialOptions] for the LEASE CONNECTION to an external
// server ([Queue.DialLeases]): the same server, credentials, TLS, handshake
// and reconnects, unmetered, with four options of its own. Pings every
// [leasePingEvery], [leasePingsOut] of them out, so a socket that dies
// silently is given up within [leaseDeadAfter]; and the flusher held to that
// too, since this connection writes no large message (a pass's renewals at 46
// seats are 26 KB, 0.75 s at the floor) and a write stuck on a dead socket
// holds the lock the ping timer needs (the [externalWriteDeadline] doc).
func dialLeaseOptions(cfg Config) ([]nats.Option, *infoDialer, error) {
	opts, recorded, err := dialOptions(cfg, nil)
	if err != nil {
		return nil, nil, err
	}
	return append(opts,
		nats.Name(leaseConnName),
		nats.PingInterval(leasePingEvery),
		nats.MaxPingsOutstanding(leasePingsOut),
		nats.FlusherTimeout(leaseDeadAfter),
	), recorded, nil
}

// ephemeralInactive is how long the broker keeps an ephemeral consumer whose
// client has stopped asking it for anything: the live feed's
// ([Queue.SubscribeStream]) and a domain log's watch ([DomainLog.Watch]).
//
// A minute for both: long enough that a client whose connection blipped (it
// redials every second, [dialOptions]) finds its consumer. THE BACKSTOP, not
// what removes one: its client gives it up ([Queue.discard]), and what a killed
// process left goes with its node's next start ([jsapi.ClearLeft]). The broker
// counts the minute anew each time the member holding the consumer starts, so
// one that never stays up for it reaps nothing.
const ephemeralInactive = time.Minute

// SubscribeStream creates an ephemeral per-caller broadcast subscription.
//
// EVERY stream subscriber receives every matching event: the dashboard's live
// feed, not a work queue. Best-effort: no ack, a slow consumer misses messages
// rather than holding them, and anything that matters polls its own source.
// ONE ORDER, ONE CALL AT A TIME ([queue.StreamHandler]): the client hands a
// consumer's messages to one callback on one goroutine per subscription, in
// stream order (nats.go v1.56.0, jetstream/pull.go Consume's subscription and
// nats.go waitForMsgs). A consumer the broker stops serving is replaced and the
// gap reported ([feed]).
func (q *Queue) SubscribeStream(ctx context.Context, pattern string, h queue.StreamHandler,
	opts ...queue.StreamOption) (queue.Unsubscribe, error) {
	if err := queue.StreamPattern(pattern); err != nil {
		return nil, err
	}
	// Not through streamFor, so it carries its own copy of the check.
	if q.isClosed() {
		return nil, ErrClosed
	}
	spec, err := specForPattern(pattern, q.cfg.EventRetention)
	if err != nil {
		return nil, err
	}
	if err = q.ensureStream(ctx, spec); err != nil {
		return nil, q.brokerFailed(ctx, err)
	}
	f := q.newFeed(spec.name, pattern, h, queue.ResolveStream(opts...))
	// The caller's context bounds the first create; the feed's own, detached
	// so it outlives the call, bounds the subscription's life.
	if err = f.begin(ctx, 1); err != nil {
		f.cancel()
		return nil, err
	}
	q.mu.Lock()
	q.feeds = append(consumingFeeds(q.feeds), f)
	stopping := q.closed
	q.mu.Unlock()
	go f.supervise() //nolint:contextcheck // the feed's own scope, detached so it outlives the call (above)
	if stopping {
		// BEGUN AS THE QUEUE STOPPED, which may have ended the feeds already
		// ([Queue.endFeeds]).
		_ = f.unsubscribe(ctx)
		return nil, ErrClosed
	}
	return f.unsubscribe, nil
}

// runStreamHandler isolates a stream handler's failure. A dashboard callback
// that panics must not take down the feed for every other subscriber.
func (q *Queue) runStreamHandler(ctx context.Context, h queue.StreamHandler, subject string, ev *events.Event) {
	defer func() {
		if r := recover(); r != nil {
			queue.LogStreamHandlerPanic(q.log, subject, ev, r)
		}
	}()
	h(ctx, subject, ev)
}

// ErrRoutePortTaken is a clustered member whose route port
// (`stream.cluster.port`) was held by something else.
//
// Only two places find it: the probe before the start ([PortAvailable]), and
// the bind itself for a port taken after it, whose Fatalf carries the
// EADDRINUSE [deathError] reads, so it is an [ErrBrokerDied] too. A listener
// merely not bound yet is not one ([notReadyError]).
//
// A sentinel because it is the one boot failure worth retrying with a
// different number: the e2e and jetstreamtest harnesses retry on it and
// [ErrLeafPortTaken] and no other [ErrBrokerDied], so a deterministic failure
// (a bad config, an unusable store) fails the first time.
var ErrRoutePortTaken = errors.New("cluster route port taken")

// ErrLeafPortTaken is a member whose LEAF listener's port (`stream.leaf.port`)
// was held by something else, found where [ErrRoutePortTaken] is.
//
// Its own sentinel: the listeners differ and so do the remedies, and a leaf
// port reported as a route port sends its reader to a cluster block that may
// not exist. A new number answers either, so a caller that can lose both
// matches both.
var ErrLeafPortTaken = errors.New("leaf listener port taken")

// PortAvailable reports whether a port can still be bound on host right now.
//
// A probe, not a reservation: the port is free to anyone again the instant
// it returns. It names a taken port before the server starts, rather than
// after the store recovery its bind follows ([deathError]). host empty means
// every interface, as an unset stream.cluster.host binds.
//
// Exported so jetstreamtest.PortFree runs the identical check. It answers
// (ok, err) because the caller's message depends on the failure: a cancel, a
// foreign address and a privileged port are not "in use". err is nil exactly
// when the probe ran and answered.
func PortAvailable(ctx context.Context, host string, port int) (bool, error) {
	// Cancellation is checked BEFORE the probe: Listen succeeds on a dead
	// context for a local bind, so the error path alone would report a port
	// free to a caller shutting down.
	if err := ctx.Err(); err != nil {
		return false, err
	}
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err == nil {
		return true, l.Close()
	}
	// In use is the one answer; any other error is handed back, not renamed.
	if errors.Is(err, syscall.EADDRINUSE) {
		return false, nil
	}
	return false, err
}

// routeHostLabel renders a cluster host for a message, naming the default
// rather than leaving a blank where an address should be.
func routeHostLabel(host string) string {
	if host == "" {
		return "every interface"
	}
	return host
}

// routePortFree refuses a route listener that couldn't bind.
func routePortFree(ctx context.Context, host string, port int) error {
	switch free, err := PortAvailable(ctx, host, port); {
	case err != nil:
		// The probe could not answer (an address this host lacks, a privileged port, a cancel): not "in use", which sends the
		// reader hunting for a process that does not exist.
		return fmt.Errorf("stream.cluster.port %d on %s cannot be bound by this node: %w", port, routeHostLabel(host), err)
	case !free:
		return fmt.Errorf("%w: stream.cluster.port %d is already in use on %s, so this member's route listener cannot bind and it "+
			"could never form a route to a peer — free that port or give this node a different one", ErrRoutePortTaken, port, routeHostLabel(host))
	}
	return nil
}
