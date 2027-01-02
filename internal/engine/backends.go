package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/fleetkeys"
	"github.com/crewlet/crewlet/internal/fleetlink"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/nodebudget/nodeshape"
	"github.com/crewlet/crewlet/internal/nodememory"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/objstore/s3obj"
	objwhereabouts "github.com/crewlet/crewlet/internal/objstore/whereabouts"
	"github.com/crewlet/crewlet/internal/observe"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/testbinary"
)

// Backends is the infrastructure a node runs on.
//
// TWO SLOTS, chosen independently and validated together: the STREAM carries
// events, and COORDINATION carries seat ownership. The valid combinations are
// enumerated in config's topology validation.
//
// The STORE is not a third slot: nothing to choose or validate. It is this
// node's own rebuildable index file, here because its lifetime is the same:
// opened before anything can deliver, closed after everything has stopped.
//
// All three open and close together: one without the others hears work it
// may not do, holds seats it cannot serve, or runs turns it cannot record.
type Backends struct {
	Queue queue.EventQueue
	Coord coord.Backend

	// Fleet is the shared state beyond ownership: the notification valve's
	// counter, inbound-delivery claims, the turn-completion ledger and the
	// config activation pointer.
	//
	// Beside Coord rather than inside Store, because Store is this node's
	// LOCAL database — one file, one process — and every one of these has
	// to be agreed across the fleet to mean anything. See coord/fleet.go
	// for what each was doing while it was per-node.
	Fleet coord.Fleet

	// Keys is the fleet's own keys, which everything that this node seals and signs is under ([openKeys]): read here, before the
	// first use of one, and followed while the engine runs ([Engine.followKeys]).
	Keys *fleetkeys.Keys

	// Objects is where the company's files are, as the fleet's record says it ([coord.ObjectBackends]): read and its stores
	// opened here, before anything can write to one ([openObjects]), and followed while the engine runs ([Engine.startObjects]).
	Objects *objwhereabouts.Whereabouts

	// Store is this node's local materialized index — the third thing a
	// node runs on, and the one that is not replicated. It is opened here
	// with the other two because everything that writes to it is driven by
	// them: a node holding a queue attachment without somewhere to record
	// what a turn did is a node that works and forgets.
	Store *store.DB

	// stopServer shuts down an embedded broker this node started. Nil when
	// the stream is external — a node must never take down a broker it
	// merely dialled.
	stopServer func()

	// conn is the SECOND connection, the one the coordination store's reads
	// and fleet buckets ride on an embedded broker, its holds aside — dialled through [jetstream.Queue.DialWatched],
	// so NATS closing it for good stops the node as the queue's own would.
	// Held here so Close releases it in its place in the order, after the
	// queue and before the server; the store does not own it. Nil on an
	// external broker, where the store rides the queue's own.
	conn *nats.Conn

	// rides is the connection the coordination store's reads and fleet
	// buckets ride on EVERY topology, its holds aside ([Backends.leases]):
	// conn above on an embedded broker, the queue's own on an external one.
	// Not owned here.
	rides *nats.Conn

	// leases is the LEASE CONNECTION ([jetstream.Queue.DialLeases]), which
	// the lease store's holds ride and nothing else (ADR-0174): owned here,
	// on every topology, and closed after the queue and before the
	// coordination connection ([Backends.Close]).
	leases *nats.Conn

	// measured holds this node's clock against the fleet's once an engine runs on
	// these ([New]), which the leases' tokens are made of. A pointer, since a
	// caller lends a copy of these. Nil on backends a caller put together.
	measured *atomic.Pointer[fleetClock]

	// carrier starts the probe of this node's data path and answers its
	// verdict ([jetstream.Queue.ProveDataPath]), which a hold of the KV
	// lease store waits on (ADR-0173). Nil on backends a caller lent.
	carrier func() func() error
	// dataWrites and leaseWrites have a client's acknowledged writes prove the link they
	// crossed ([jetstream.Queue.DataWrites], [jetstream.Queue.LeaseWrites]).
	dataWrites  func(natsjs.JetStream) jetstream.DataWriter
	leaseWrites func(natsjs.JetStream) jetstream.LeaseWriter

	// api is the JetStream API this node's broker is addressed in.
	api jsapi.API

	// broker is this node's own embedded broker, for the one question only
	// a member can answer in process: the metadata group's membership. Nil
	// on an external stream, and on backends a caller lent without one.
	broker brokerMembership

	// death is that same embedded broker declaring it cannot go on — see
	// [Engine.watchBroker]. Nil on an external stream, whose broker is its
	// own operator's to keep alive and whose loss the client reconnects
	// through.
	death brokerDeath

	// link is the meter of the link this node's connection to the broker
	// crosses ([jetstream.Queue.LinkMeter]): a leaf's data link to the
	// members, or every connection dialled to an external cluster. Nil on a
	// member, whose connection crosses none, and on backends a caller lent
	// without one. The object store's transfers read it (natsobj.Config.Link).
	link natsobj.Link

	// window is the ONE window of that link ([jetstream.Queue.LinkWindow]),
	// which every bulk transfer across it takes from, both ways: the object
	// store's puts, downloads and walks (natsobj.Config.Window), so a request
	// a node sends behind them all is answered inside its term. Nil on a
	// member, whose connection crosses no link.
	window *jsapi.Window

	// links takes what comes to this node's broker over its API, nil where the
	// broker takes nothing that way.
	links *fleetlink.Server
}

// FleetLinks takes the links that other nodes of the company ask this one's
// broker for over its API. Nil where the broker is an external one, and on a
// node that serves no API.
func (b *Backends) FleetLinks() *fleetlink.Server { return b.links }

// meterOf is q's link meter as the object store reads it, and NIL where q has
// none: a member's queue answers a nil meter, which held in the interface
// would be a link that is there and panics on its first reading.
func meterOf(q *jetstream.Queue) natsobj.Link {
	if m := q.LinkMeter(); m != nil {
		return m
	}
	return nil
}

// Complete reports which of its parts a Backends lacks, or nil when it holds
// them all.
//
// [OpenBackends] never builds a partial set, so this is for the caller that
// supplies its own to [New]. A partial set used to be RUN rather than refused:
// the engine skipped whatever needed the missing piece, so an engine lent a
// queue and no store served a company with no Worklet, no conversation
// ledger and no record of its turns, and said nothing. Every node `crewlet run`
// builds holds all four, and so must every engine.
func (b *Backends) Complete() error {
	var missing []string
	if b.Queue == nil {
		missing = append(missing, "Queue")
	}
	if b.Coord == nil {
		missing = append(missing, "Coord")
	}
	if b.Fleet == nil {
		missing = append(missing, "Fleet")
	}
	if b.Store == nil {
		missing = append(missing, "Store")
	}
	if b.Keys == nil {
		missing = append(missing, "Keys")
	}
	if b.Objects == nil {
		missing = append(missing, "Objects")
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("engine: the supplied Backends has no %s; open them with "+
		"OpenBackends, which builds the stream, coordination and the store together",
		strings.Join(missing, ", "))
}

// API is the JetStream API every client of this node's broker speaks — the
// one a subsystem reaching past the client (the backup's stream snapshot)
// has to address too. See [jsapi].
func (b *Backends) API() jsapi.API { return b.api }

// Conn exposes the broker connection this node's coordination store rides
// on an EMBEDDED broker, and nil on an external one.
//
// For the ONE subsystem whose answer differs between the two: the backup,
// which snapshots the streams themselves. The embedded broker takes no client
// from outside its process, so this connection is the only way to reach them.
//
// Nil when this node DIALLED an external broker: the queue owns that
// connection, and the cluster has its own backup tooling. The caller takes no
// ownership: closing it is [Backends.Close]'s job, and a caller that closed it
// would take this node's coordination store down SILENTLY, since a close this
// process makes itself is never the loss the node stops for.
func (b *Backends) Conn() *nats.Conn { return b.conn }

// Close releases both slots in reverse order of acquisition; each step
// depends on the one before:
//
//  1. QUEUE: consumers release unacked messages instead of leaving a peer
//     to wait out the ack timeout.
//  2. The LEASE and COORDINATION connections, after the queue and the lease
//     store's gate view: a node that released its broker while holding
//     leases looks alive and its seats stay unclaimable for a full TTL.
//  3. The embedded SERVER, if this node started one (never a dialled one).
//  4. The STORE, last because everything writes to it: closed first, a
//     drain would end in "database is closed" having recorded nothing.
func (b *Backends) Close(ctx context.Context) {
	if b.Queue != nil {
		if err := b.Queue.Stop(ctx); err != nil {
			log.WarnContext(ctx, "queue_stop_failed", "error", err)
		}
	}
	if closer, ok := b.Coord.(backgroundCloser); ok {
		closer.Close()
	}
	if b.leases != nil {
		b.leases.Close()
		b.leases = nil
	}
	if b.conn != nil {
		b.conn.Close()
		b.conn = nil
	}
	if b.stopServer != nil {
		b.stopServer()
		b.stopServer = nil
	}
	if b.Store != nil {
		if err := b.Store.Close(); err != nil {
			log.WarnContext(ctx, "store_close_failed", "error", err)
		}
		b.Store = nil
	}
}

// abandon closes a set a failed boot half-built, and answers err as that boot
// says it: carrying the cause of a broker connection NATS closed for good, where
// one was ([lostDuring]), beside the step's own error.
//
// THE ONE WAY OUT of [OpenBackends] once a queue exists, so no failing step
// can reach the operator as a bare "connection closed" while the sentence
// naming why it closed, and what to change, sits unread on the queue. The cause
// is read BEFORE the close: the client's closed handler runs on the client's
// own goroutine once the call that failed has been released, so the read waits
// for it where a connection is already closed — and after the close every
// connection reads as closed, its owner's close included, with no handler
// coming ([jetstream.Queue.LostDuring]).
func (b *Backends) abandon(ctx context.Context, err error) error {
	err = refusedDuring(ctx, b.Queue, lostDuring(b.Queue, err))
	b.Close(ctx)
	return err
}

// backgroundCloser is a coordination store that runs something in the
// background of its own — the KV store's gate view — and stops it.
type backgroundCloser interface {
	Close()
}

// OpenBackends builds everything a node runs on.
//
// It does NOT re-validate the topology (config.Bootstrap.Validate does).
// No company: a node boots its backends before any
// revision is read, and `-import-company` before the one it replaces. rec
// counts a backend's requests from the first (nil, none); opts set its queue
// client beside its node id ([New]'s event mint).
func OpenBackends(ctx context.Context, b *config.Bootstrap, rec *metrics.Recorder,
	opts ...queue.Option,
) (*Backends, error) {
	return openBackends(ctx, b, rec, func(*jetstream.Config) {}, opts...)
}

// openBackends is [OpenBackends] on the broker that b gives once shape has had its configuration, for a case that needs
// it otherwise than any file can have it.
func openBackends(ctx context.Context, b *config.Bootstrap, rec *metrics.Recorder, shape func(*jetstream.Config),
	opts ...queue.Option,
) (*Backends, error) {
	if b == nil {
		return nil, fmt.Errorf("engine: no bootstrap config")
	}
	if err := refuseUnfinishedRestore(b); err != nil {
		return nil, err
	}
	var out *Backends
	var err error
	switch b.Stream.Type {
	case config.StreamNATS, config.StreamEmbedded, "":
		out, err = openNATS(ctx, b, rec, shape, opts...)
	default:
		err = fmt.Errorf("engine: unknown stream type %q", b.Stream.Type)
	}
	if err != nil {
		return nil, err
	}
	if err = restoredIsRun(b); err != nil {
		return nil, out.abandon(ctx, err)
	}

	// The node's own observability, registered once both halves exist and
	// BEFORE anything can publish: a listener attached later races the first
	// turn a restarting node picks up off its durable inbox, which would be
	// missing from the seat's record. Here, not beside the dashboard, because
	// a worker-only node with no API still keeps a record of its turns; the
	// live projection is the API's (see observe.Projector).
	//
	// ONLY WHERE THE STORE OUTLIVES THE PROCESS: a node without `data`
	// deletes its store at every boot, so it hands these rows to a data node
	// instead ([observe.Custody], armed by [New] once the estate client exists).
	if HoldsEstate(b) {
		out.Queue.AddPublishListener(observe.NewWriter(out.Store.Events()).Listen())
		// Told of the rows it writes, this node's own and a custody keeper's
		// alike, the log announces those a screen asks for again
		// (observe.Announcer).
		out.Store.SetEventsRecorded(observe.NewAnnouncer(out.Queue).Recorded())
	}
	return out, nil
}

// openStore opens this node's own database. The replicated estate it holds is
// opened on the handle this returns when the engine is built ([holdEstate]),
// whichever caller opened the store.
func openStore(ctx context.Context, b *config.Bootstrap) (*store.DB, error) {
	db, err := store.OpenNode(ctx, b.Store.Path, storeOptions(b, storeMemory()))
	if err != nil {
		return nil, fmt.Errorf("engine: store: %w", err)
	}
	return db, nil
}

// storeMemory is the node memory the store's page cache is sized by
// ([store.PageCacheKiB]): none, so the floor, where it cannot be read, which
// says so, and in a test binary ([storeSizedBy]).
func storeMemory() int64 {
	m, err := nodememory.Read()
	if err != nil {
		log.Warn("store_page_cache_floor", "error", err)
		return 0
	}
	return storeSizedBy(m.Bytes)
}

// storeSizedBy is the memory a node of memory bytes sizes its store's page
// cache by: all of it, but none in a test binary, whose many engines share
// one machine and keep the floor ([pageCacheSized]).
func storeSizedBy(memory int64) int64 {
	if !pageCacheSized() {
		return 0
	}
	return memory
}

// pageCacheSized is whether this process sizes its store's page cache by the
// node's memory: everywhere but a test binary.
func pageCacheSized() bool { return !testbinary.Running() }

// storeOptions is what this node's own database is opened with, decided from
// Tier A and the node's memory (each connection's page cache, a
// share of memory across every connection of both files the node holds).
//
// APART FROM THE OPEN so that what the file is opened as can be asked of a
// node's configuration without one.
//
// NO PINS: the writers the state log's apply loops pin are on the REPLICATED
// estate's pool, which [holdEstate] sizes for the register ([estateLogs]) on a
// node that holds it — never on this file, which no apply loop writes.
func storeOptions(b *config.Bootstrap, memory int64) store.Options {
	opts := store.Options{
		MaxOpenConns:   b.Store.MaxOpenConns,
		ReplicatedPath: b.Store.ReplicatedPath,
		BusyTimeout:    b.Store.BusyTimeout(),
	}
	// A NODE WITHOUT `data` HOLDS NO REPLICATED ESTATE and keeps nothing
	// that has to outlive it. Its own file is discarded and recreated at
	// every boot, and it holds nothing ([HoldsEstate]), so no replicated
	// estate is ever opened on it — a path that reaches for one is told
	// [store.ErrNoEstate] rather than handed an empty database that reads as
	// a company with nothing in it.
	//
	// DECIDED HERE ALONE: whoever else needs to know whether this node keeps
	// what it writes asks the handle this opens ([store.DB.Scratch]).
	if !HoldsEstate(b) {
		opts.Scratch = b.Store.Scratch
	}
	opts.PageCacheKiB = store.PageCacheKiB(memory, opts.NodeConnections(nodeshape.HeldLogs(b)))
	return opts
}

// openNATS builds a JetStream stream, embedded or external, the coordination
// store on the same broker, and what is read out of that: the fleet's keys, and
// where the company's files are.
//
// TWO BRANCHES FOR THE STREAM, ONE TAIL FOR COORDINATION. The branches differ
// only in who owns the broker and therefore who owns the connection; what is
// built on top of it is identical, and writing that twice is how one copy
// ends up without a fleet store — which is not a startup error but a panic
// hours later in whichever subsystem reached for it first. rec is the node's
// recorder, handed on to the embedded broker's refusals ([openStream]) and to
// the object store ([openObjects]); shape and opts are [openBackends]'.
func openNATS(ctx context.Context, b *config.Bootstrap, rec *metrics.Recorder, shape func(*jetstream.Config),
	opts ...queue.Option,
) (*Backends, error) {
	cfg, err := streamConfig(ctx, b)
	if err != nil {
		return nil, err
	}
	shape(&cfg)
	nodeID := cfg.ServerName
	cfg.Process = queue.Resolve(opts...).Process
	// WHAT THE WHOLE FLEET HAS SET GOES BEFORE THIS NODE'S FILE in all that is made
	// below, and is known once the broker answers.
	made := b
	cfg.Making = func(ctx context.Context, js natsjs.JetStream) (_ jetstream.Making, err error) {
		if made, err = overlaid(ctx, b, js); err != nil {
			return jetstream.Making{}, err
		}
		// THE STREAMS COME TO WHAT IS SET, whatever this member holds of them yet.
		return makingOf(made), windowStands(b, func() (map[string]int, error) {
			return map[string]int{"a stream made now": made.Stream.Replicas}, nil
		}, "set the fleet to that many (`crewlet fleet set stream.replicas=%[1]d`), or take stream.sync out of this node's file")
	}
	asksToJoin(b, &cfg)
	// THE SAME RESOLVED ID NAMES WHAT THIS NODE PUBLISHES. Every event
	// leaves carrying it as its origin (queue.WithNode), because the event
	// store is written inline on the publishing node and a reader holding
	// any one row or frame has only that to find the node whose store holds
	// the rest — see events.Event.Node.
	out, conn, err := openStream(ctx, b, cfg, rec, append([]queue.Option{queue.WithNode(nodeID)}, opts...)...)
	if err != nil {
		return nil, err
	}
	// BEFORE ANYTHING IS RESERVED ON THE BROKER. The queue's own streams,
	// made as it opened, reserve nothing; the object bucket below is the
	// first reservation sized from the broker's limit, and the state logs
	// follow it, so a test's node whose external broker's account states no
	// limit is refused before it sizes either from the runner's disk
	// ([ErrUndeclaredBrokerLimit]).
	if err = undeclaredBrokerLimit(ctx, b, out.Queue); err != nil {
		return nil, out.abandon(ctx, err)
	}
	out.rides = conn
	out.api = cfg.API()
	// IN THE API THE STREAM'S OWN CLIENT SPEAKS, over the connection
	// coordination rides — see [jsapi] for why a client built any other
	// way reaches a member's JetStream and times out on a leaf's.
	js, err := out.api.Client(conn)
	if err != nil {
		return nil, out.abandon(ctx, fmt.Errorf("engine: coordination: %w", err))
	}
	leases, err := out.api.Client(out.leases)
	if err != nil {
		return nil, out.abandon(ctx, fmt.Errorf("engine: lease connection: %w", err))
	}
	if err = attachCoordination(ctx, made, out, out.dataWrites(js), out.leaseWrites(leases)); err != nil {
		return nil, out.abandon(ctx, err)
	}
	clearLeftConsumers(ctx, out.Coord, js, nodeID)
	// THE NODE'S DATABASE ONCE ITS BROKER IS THERE, since it is exclusive to one process. It has this node's copy of the fleet's
	// keys, and a store that every node is told of for the company's files is reached with a secret under them.
	if out.Store, err = openStore(ctx, b); err != nil {
		return nil, out.abandon(ctx, err)
	}
	if err = openKeys(ctx, b, nodeID, out, js); err != nil {
		return nil, out.abandon(ctx, err)
	}
	if err = openObjects(ctx, made, out, js, rec); err != nil {
		return nil, out.abandon(ctx, err)
	}
	return out, nil
}

// overlaid is b with the copies of each stream and the age of the company's events
// that the whole fleet has set (coord.FleetSettings) in the place of its own.
//
// NEVER MORE COPIES THAN THE RECORD THAT SAYS SO HAS: the fleet may be set to more than
// the broker has servers for, which would refuse a stream made with them, and this node's
// start with it. The duty brings it to them with the rest ([fleetSettingsDuty]).
//
// HOW MUCH A STREAM MAY HOLD STAYS THE FILE'S, for the same reason: the broker refuses more
// than it has room for, and only a fleet that runs can be set to less. One made now holds
// nothing, so the duty can give it any size.
func overlaid(ctx context.Context, b *config.Bootstrap, js natsjs.JetStream) (*config.Bootstrap, error) {
	held, copies, err := kv.FindFleetSettings(ctx, js, coordinationStoresOf(b).fleet)
	if err != nil {
		return nil, fmt.Errorf("engine: read the settings of the whole fleet: %w", err)
	}
	fleet, err := config.ReadFleetSettings(held.Settings)
	if err != nil {
		return nil, err
	}
	set, err := fleet.Over(&config.Bootstrap{})
	if err != nil {
		return nil, err
	}
	out := *b
	if set.Stream.Replicas > 0 {
		out.Stream.Replicas = min(set.Stream.Replicas, copies)
	}
	if set.Stream.EventRetentionHours > 0 {
		out.Stream.EventRetentionHours = set.Stream.EventRetentionHours
	}
	return &out, nil
}

// makingOf is what a node configured as b makes its broker's streams with.
func makingOf(b *config.Bootstrap) jetstream.Making {
	out := jetstream.Making{Replicas: b.Stream.Replicas}
	// Through the accessor, so the seconds-to-duration conversion happens
	// once at the edge rather than being re-derived here — one slip from
	// being off by 10^9, with the compiler accepting both.
	if b.Stream.EventRetentionHours > 0 {
		out.EventRetention = b.Stream.EventRetention()
	}
	return out
}

// windowStands refuses a node whose stream.sync lets its disk fall behind what its broker
// acknowledges, while it holds a stream kept in too few copies to make up for that
// ([config.Stream.RestsOnCopies]). held is what this member holds: a stream whose copies
// are on others loses nothing by this one's disk. remedy is what somebody has to do then, %[1]d
// in it the copies that it takes.
func windowStands(b *config.Bootstrap, held func() (map[string]int, error), remedy string) error {
	want := b.Stream.RestsOnCopies()
	if want == 0 {
		return nil
	}
	copies, err := held()
	if err != nil {
		return fmt.Errorf("engine: look whether stream.sync: %s is safe on this node: %w", b.Stream.Sync, err)
	}
	for _, name := range slices.Sorted(maps.Keys(copies)) {
		if copies[name] < want {
			return fmt.Errorf("engine: stream.sync: %s lets this node's disk fall behind what its broker has "+
				"acknowledged, which takes %d copies of each stream, and %s is kept in %d: %s", b.Stream.Sync,
				want, name, copies[name], fmt.Sprintf(remedy, want))
		}
	}
	return nil
}

// streamConfig is the broker a node configured as b runs or dials: the ONE
// reading of Tier A's stream block, which the engine's own boot and a
// `crewlet` command reaching the fleet's store with the engine stopped
// ([OpenFleetStore]) both start from — two readings would be two brokers that
// disagree about a setting, the server's name above all.
func streamConfig(ctx context.Context, b *config.Bootstrap) (jetstream.Config, error) {
	cfg, err := brokerOf(b)
	if err == nil {
		cfg.StoreMaxBytes = brokerLimit(ctx, b)
	}
	return cfg, err
}

// brokerOf is [streamConfig] less the member's store limit, whose reading measures the
// node's disk: all that a guest of the fleet's broker takes ([jetstream.OpenGuest]).
func brokerOf(b *config.Bootstrap) (jetstream.Config, error) {
	// THROUGH THE RESOLVER, never the raw field. `node.id` is only one of
	// the three places a node's name comes from — the file, then
	// CREWLET_NODE_ID, then the default — and the raw field is empty for
	// the shape a container orchestrator actually uses, which is to inject
	// the variable and leave the key out.
	//
	// Empty is not a harmless default here. JetStream places replicas BY
	// SERVER NAME, so this value is the member's identity in the cluster:
	// a clustered member with no name is REFUSED at boot (see
	// jetstream.startEmbedded), which made the documented fleet shape fail
	// to start, and a solo one silently fell back to the literal
	// "crewlet", quietly detaching the broker's identity from the node's.
	nodeID, err := config.ResolveNodeID(b, nil)
	if err != nil {
		return jetstream.Config{}, fmt.Errorf("engine: stream: %w", err)
	}
	// THE BROKER'S CREDENTIALS ARE THE KEYRING'S, derived per key by the rule
	// every consumer of secrets.keys follows (ADR-0094): every route, leaf link
	// and operator connection of an embedded fleet presents one. Derived on
	// every node, a solo member's too — it opens no fleet listener, so its are
	// never presented — because which listeners a broker opens is the jetstream
	// package's to decide from the rest of this config, and one derivation for
	// every node is one fewer rule about which nodes need one.
	material, err := b.Secrets.BrokerMaterial()
	if err != nil {
		return jetstream.Config{}, fmt.Errorf("engine: stream: the broker's credentials: %w", err)
	}
	fleet, err := jetstream.FleetAuthFrom(material, nodeID)
	if err != nil {
		return jetstream.Config{}, fmt.Errorf("engine: stream: the broker's credentials "+
			"from secrets.keys: %w", err)
	}
	making := makingOf(b)
	cfg := jetstream.Config{
		URL:              b.Stream.URL,
		StoreDir:         b.Stream.StoreDir,
		ClusterName:      b.Stream.Cluster.Name,
		ClusterURLs:      b.Stream.Cluster.Peers,
		ClusterPort:      b.Stream.Cluster.Port,
		ClusterHost:      b.Stream.Cluster.Host,
		ClusterAdvertise: b.Stream.Cluster.Advertise,
		// THE LEAF LINK, from whichever side of it this node is: a node
		// without `data` dials the members' listeners and runs no
		// JetStream of its own, and a member opens one for them. Tier A
		// has already refused a node that is both, or neither where it
		// has to be one — see [config.Bootstrap.ValidateRoles].
		LeafURLs:      b.Stream.Leaf.URLs,
		LeafPort:      b.Stream.Leaf.Port,
		LeafHost:      b.Stream.Leaf.Host,
		LeafAdvertise: b.Stream.Leaf.Advertise,
		FleetAuth:     fleet,
		ServerName:    nodeID,
		Credentials:   b.Stream.Credentials,
		Token:         b.Stream.Token,
		TLS:           streamTLS(b.Stream.TLS),

		// Until the fleet's own is read ([overlaid]).
		Replicas:       making.Replicas,
		EventRetention: making.EventRetention,

		// The BROKER's own verbosity, which is not the engine's — see
		// jetstream.Config.Debug. Read by the embedded branch only; the
		// validator refuses it against an external cluster, so there is
		// nothing to decide here.
		Debug: b.Stream.Debug,

		// Through the accessors for the same reason EventRetention goes
		// through one: the field is a STRING with two meanings, and a
		// second place deciding which is which is a second place to get
		// "always" wrong.
		SyncAlways:   b.Stream.SyncAlways(),
		SyncInterval: b.Stream.SyncInterval(),
	}
	return cfg, nil
}

// ObjectStoreMismatchError is why a node can't open the object store that the
// fleet keeps its files in: its own store.objects names another one. A node
// that starts is refused for it, and one that runs stores nothing until it has
// been started with the fleet's.
//
// A TYPE, carrying both identities, because the remedy is an edit of this
// node's Tier A and which store is the FLEET'S is the one fact the operator
// cannot read off the node they are editing. And because the setting fails in
// other ways that name it too — the record unreadable, the bucket unreachable
// at open — so a caller asking whether a boot was refused for THIS reason (a
// restore that put the old store's record back, docs/guides/backup.md) asks
// the type rather than a substring the other failures share.
type ObjectStoreMismatchError struct {
	// Configured is the identity this node's store.objects names.
	Configured string
	// Fleet is the identity of the one that the fleet's record names
	// ([coord.ObjectBackends]).
	Fleet string
}

func (e *ObjectStoreMismatchError) Error() string {
	return fmt.Sprintf("store.objects names %q on this node and the fleet keeps files in %q, which only a node whose own file names it can reach: "+
		"nobody has told the whole fleet of it. Have store.objects on this node name that one, as on the others, and start it again. What a node's "+
		"own file says no longer matters once the company's files are all in a store that the whole fleet was told of (`crewlet fleet set %s=s3 …`)",
		e.Configured, e.Fleet, filesSetting)
}

// openObjects has the node go by the fleet's record of where the company's files are ([coord.ObjectStores]), which the first node of
// a fleet writes with what its own `store.objects` names, and opens each store that it names.
//
// AGREED BEFORE OPENED: a node that put files where its own file says would split the company's between two stores with nothing
// failing.
//
// An `s3` client counts into rec from its first request (the bucket check), so rec goes to its constructor, not onto the backend
// afterwards. Nil counts nothing.
func openObjects(ctx context.Context, b *config.Bootstrap, out *Backends, js natsjs.JetStream, rec *metrics.Recorder) error {
	held, err := agreeObjects(ctx, out.Fleet, b.Store.Objects)
	if err != nil {
		return fmt.Errorf("engine: check store.objects against the fleet's object store: %w", err)
	}
	out.Objects, err = objwhereabouts.Open(ctx, objwhereabouts.Config{Records: out.Fleet, Name: objectStoreNamed,
		Open: func(ctx context.Context, store coord.ObjectBackend) (objwhereabouts.Opened, error) {
			return openObjectStore(ctx, b, store, out, js, rec)
		}}, held)
	if err != nil {
		return fmt.Errorf("engine: %w", err)
	}
	return nil
}

// openObjectStore opens store as this node reaches it ([reachedBy]).
func openObjectStore(ctx context.Context, b *config.Bootstrap, store coord.ObjectBackend, out *Backends, js natsjs.JetStream,
	rec *metrics.Recorder) (objwhereabouts.Opened, error) {

	is, err := reachedBy(store, b.Store.Objects)
	switch {
	case err != nil:
		return objwhereabouts.Opened{}, err
	case is.BackendOrDefault() != config.ObjectBackendS3:
		return openBrokerBucket(ctx, b, out, js)
	case store.Told:
		return openToldBucket(ctx, is, out, rec)
	}
	bucket := bucketConfig(is.S3)
	bucket.Metrics = rec
	client, err := openBucket(ctx, bucket, "this node's")
	return objwhereabouts.Opened{Backend: client}, err
}

// openBucket opens the bucket that whose store.objects.s3 gives. A FAILURE NAMES THE SETTINGS: a node's own and the whole fleet's are
// changed in different places, and the bucket's address doesn't say which of them it is from.
func openBucket(ctx context.Context, bucket s3obj.Config, whose string) (*s3obj.Backend, error) {
	client, err := s3obj.Open(ctx, bucket)
	if err != nil {
		return nil, fmt.Errorf("%s store.objects.s3: %w", whose, err)
	}
	return client, nil
}

// openToldBucket opens the S3 store that every node is told is, with what is kept under the names that this gives its credentials.
func openToldBucket(ctx context.Context, is config.StoreObjects, of *Backends, rec *metrics.Recorder) (objwhereabouts.Opened, error) {
	bucket, keys, err := toldBucket(ctx, is, of)
	if err != nil {
		return objwhereabouts.Opened{}, err
	}
	bucket.Metrics = rec
	client, err := openBucket(ctx, bucket, "the fleet's")
	if err != nil {
		return objwhereabouts.Opened{}, err
	}
	return objwhereabouts.Opened{Backend: client, Renewed: func(ctx context.Context) (bool, error) {
		id, secret, err := keys.read(ctx)
		return err == nil && (id != bucket.AccessKeyID || secret != bucket.SecretAccessKey), err
	}}, nil
}

// toldBucket is how that store is reached, and where its credentials are kept.
func toldBucket(ctx context.Context, is config.StoreObjects, of *Backends) (s3obj.Config, bucketKeys, error) {
	bucket := bucketConfig(is.S3)
	keys, err := bucketKeysOf(is, of)
	if err == nil {
		bucket.AccessKeyID, bucket.SecretAccessKey, err = keys.read(ctx)
	}
	return bucket, keys, err
}

// openBrokerBucket opens the bucket on the fleet's own broker.
func openBrokerBucket(ctx context.Context, b *config.Bootstrap, out *Backends, js natsjs.JetStream) (objwhereabouts.Opened, error) {
	ctx, cancel := context.WithTimeout(ctx, jsprovision.Clustered(clusteredStream(b)).SequenceBudget())
	defer cancel()
	reservation, limit, explicit := objectsReservation(ctx, b, out.Queue, func(dir string) (int64, error) {
		return freeBesideWhatGivesWay(ctx, b, dir)
	})
	if !explicit {
		log.InfoContext(ctx, "objects_reservation_derived", "bytes", reservation,
			"broker_limit", limit, "detail", "a bucket created now reserves this much "+
				"of the broker; one that exists keeps the ceiling it holds")
	}
	bucket, err := openBucketOn(ctx, b, js, reservation, explicit, out.window, out.link)
	return objwhereabouts.Opened{Backend: bucket}, err
}

// openBucketOn opens the bucket on the broker that js reaches, within ctx. One that it makes
// holds at most ceiling, which explicit says an operator wrote. window and link are of the
// link to the broker, and unread where this node is a member of it.
func openBucketOn(ctx context.Context, b *config.Bootstrap, js natsjs.JetStream, ceiling int64, explicit bool,
	window *jsapi.Window, link natsobj.Link) (*natsobj.Backend, error) {
	cfg := bucketReached(b, window, link)
	cfg.Replicas, cfg.MaxBytes, cfg.Explicit = b.Stream.Replicas, ceiling, explicit
	return natsobj.Open(ctx, js, cfg)
}

// bucketReached is how a node configured as b reaches the bucket on the broker, and
// nothing of what it would make one with.
func bucketReached(b *config.Bootstrap, window *jsapi.Window, link natsobj.Link) natsobj.Config {
	cfg := natsobj.Config{Clustered: clusteredStream(b)}
	// ACROSS A LINK on every node whose connection is not to its own
	// member — a leaf's, an external cluster's client — where every
	// request sent behind the node's transfers waits for them, so they
	// take the link's ONE window, the queue's, and are judged by the
	// link's meter.
	if acrossLink(b) {
		cfg.AcrossLink, cfg.Window, cfg.Link = true, window, link
	}
	return cfg
}

// brokersBucketAsItIs opens the bucket on the broker to read what is in it: it makes none
// where there is none, and changes nothing of one ([natsobj.Bind]).
func (b *Backends) brokersBucketAsItIs(boot *config.Bootstrap) func(context.Context) (objstore.Backend, error) {
	return func(ctx context.Context) (objstore.Backend, error) {
		js, err := b.api.Client(b.rides)
		if err != nil {
			return nil, fmt.Errorf("reach the broker: %w", err)
		}
		bucket, err := natsobj.Bind(ctx, js, bucketReached(boot, b.window, b.link))
		if err != nil {
			return nil, err // NOT AS bucket IS: a store that is none would pass for one.
		}
		return bucket, nil
	}
}

// THE NATS BUCKET'S RESERVATION, and what it is carved out of.
//
// The broker grants a stream its whole ceiling at creation, against one limit
// (stream.store_max_bytes, or the share of its volume the embedded broker
// takes). The state logs reserve [StreamBudgetShare] of it; mailboxes and
// the coordination buckets but one ([Engine.keepHarnessPending]) reserve nothing. The bucket's own reservation
// (internal/objstore/natsobj says why) is sized here.
//
// IT IS SPENT BEFORE THE LOGS ARE SIZED: the object store opens first and the
// logs size from what is left ([logsGrantable]), so every restart divides the
// same remainder. With no stated limit both use the stand-in ([unstatedLimit]
// of free space), so they never reserve more than a stated limit would allow.

// objectsCoordinationFloor is what the derived reservation always leaves the
// broker beside the state logs' share: the mailboxes and coordination buckets
// reserve nothing and grow inside it.
//
// A GIBIBYTE, the figure the object storage review states, and the size of the
// smallest corpus-sized log ([MinDomainCeiling]): the leases, ledgers and
// counters are kilobytes each, and the mailboxes are bounded by the event
// retention, so a gibibyte is months of a reference company's coordination
// traffic even with nothing trimmed. A quarter of it is the queue for harness
// memory's where the company keeps one ([Engine.keepHarnessPending]).
const objectsCoordinationFloor int64 = 1 << 30

// objectsBucketShare is the most of the broker's limit the derived reservation
// takes: a quarter, the review's figure. The bucket is reserved first and the
// state logs take [StreamBudgetShare] of the three quarters it leaves, so the
// coordination remainder is (1 − share) of those three quarters — at five
// eighths, nine thirty-seconds of the limit — and stays as large as the bucket
// however full the bucket gets for any share up to two thirds
// (TestTheLogsShareLeavesTheEstateTheBucketsRoom).
const objectsBucketShare = 4

// budgetReader is the broker as the bucket's reservation is sized against it:
// the JetStream queue's own budget read, declared here by its one caller.
type budgetReader interface {
	StreamBudget(ctx context.Context) (jetstream.StorageBudget, error)
}

// objectsReservation is the byte reservation the nats bucket is created with,
// and whether an operator wrote it (store.objects.nats_max_bytes). An unset
// one is derived from limit, the broker's ([derivedObjectsReservation]); where
// the broker states none this node can read, from [unstatedLimit] of the
// stream volume's free space, which is the one figure it has, exactly as the
// logs' sizing stands it in ([logsGrantable]). freeOf measures that space
// ([freeBesideWhatGivesWay] in production), handed in as the logs' sizing is handed
// its figure, so the stand-in is a table row rather than whatever the machine
// running the case has free.
func objectsReservation(ctx context.Context, b *config.Bootstrap, q any,
	freeOf func(dir string) (int64, error)) (bytes, limit int64, explicit bool) {
	if set := b.Store.Objects.NatsMaxBytes; set > 0 {
		return set, 0, true
	}
	limit = -1
	if broker, ok := q.(budgetReader); ok {
		readCtx, cancel := context.WithTimeout(ctx, jsprovision.LookupBudget)
		budget, err := broker.StreamBudget(readCtx)
		cancel()
		switch {
		case err != nil:
			log.WarnContext(ctx, "objects_reservation_budget_unread", "error", err.Error(),
				"detail", "the nats bucket's reservation is derived from this node's "+
					"free space instead; set store.objects.nats_max_bytes to choose it")
		case budget.Limit >= 0:
			limit = budget.Limit
		}
	}
	if limit < 0 {
		volume := streamVolume(b)
		free, err := freeOf(volume)
		if err != nil {
			log.WarnContext(ctx, "objects_reservation_free_space_unmeasured",
				"path", volume, "error", err.Error(),
				"detail", "the nats bucket is reserved at its smallest; set "+
					"store.objects.nats_max_bytes to choose it")
		}
		limit = unstatedLimit(free)
	}
	return derivedObjectsReservation(limit, b.Stream.DeclaredLogCeilings()), limit, false
}

// unstatedLimit is the limit this node sizes against where the broker states
// none it can read, on a stream volume with free bytes free: the share of it
// [embeddedShareNum]/[embeddedShareDen] names, which is the cap nats-server
// holds every reservation to when no max_file_store is set — and the limit
// this engine's own embedded broker derives on the same volume.
//
// THE SHARE AND NEVER THE WHOLE VOLUME. The whole free space stood in for it
// once, which overstated the cap by a third: the bucket reserved a quarter of
// the volume — a third of the cap — and the logs half of what that left, so on
// a 16 GiB volume the bucket took 4 GiB of a 12 GiB cap, the logs' floors came
// out of the remaining 8, and every log the register gained at its 1 GiB floor
// came out of the coordination remainder every mailbox and bucket grows into.
func unstatedLimit(free int64) int64 {
	return free / embeddedShareDen * embeddedShareNum
}

// brokerLimit is the limit an embedded broker starts under:
// stream.store_max_bytes where set, else 0, which leaves nats-server to derive it
// ([jetstream.Config.StoreMaxBytes]), or, where something on the broker's disk gives
// way as it fills ([givesWayOn]), the same share of it with that counted as free.
// nats-server counts it as used, so each backup would take three quarters of its size
// off the limit at the next start, and under what the streams have reserved the broker
// refuses every new one.
func brokerLimit(ctx context.Context, b *config.Bootstrap) int64 {
	dir := b.Stream.StoreDir
	if b.Stream.StoreMaxBytes > 0 || b.Stream.URL != "" || dir == "" {
		return b.Stream.StoreMaxBytes
	}
	backups, kept := givesWayOn(ctx, b, dir)
	if backups+kept == 0 {
		return 0
	}
	stored, err := jetstream.StoreBytes(dir) // And with it what is kept of whole copies.
	if err == nil {
		var free int64
		if free, err = machine.FreeBytes(dir); err == nil {
			limit := unstatedLimit(free + stored + backups)
			log.InfoContext(ctx, "broker_limit_derived", "bytes", limit, "free", free, "stored", stored,
				"backups", backups, "kept", kept, "detail", "this node's own backups on the broker's disk, and "+
					"what it keeps there of whole copies, are counted as free, since they give way as it fills")
			return limit
		}
	}
	log.WarnContext(ctx, "broker_limit_unmeasured", "dir", dir, "error", err,
		"detail", "the broker derives its own limit and counts this node's backups, and what it keeps of whole "+
			"copies, on its disk as used, so it may start under a smaller one than last time; set "+
			"stream.store_max_bytes to choose it")
	return 0
}

// derivedObjectsReservation is the reservation an unset
// store.objects.nats_max_bytes takes against a broker limit of limit bytes,
// beside state-log ceilings an operator declared summing to declared: the
// smaller of [objectsBucketShare] of the limit and what the limit leaves once
// the logs' share (or the declared ceilings, where they exceed it) and
// [objectsCoordinationFloor] are taken out, held inside the bounds Tier A
// accepts for the field.
//
// Pure arithmetic, so every case is a table row rather than a broker.
func derivedObjectsReservation(limit, declared int64) int64 {
	logs := max(int64(float64(limit)*StreamBudgetShare), declared)
	share := min(limit/objectsBucketShare, limit-logs-objectsCoordinationFloor)
	return min(max(share, config.NatsObjectsMaxBytesFloor), config.NatsObjectsMaxBytesCeiling)
}

// openStream dials or starts the broker, and answers the connection
// coordination should ride (ADR-0001): the queue's own on an external broker,
// on the embedded one a SECOND to the in-process server, shared with the
// backup's stream copies, off the mailboxes' read loop.
//
// Two connections fail independently, so a node could hold leases while deaf
// to its inbox: the second is dialled WATCHED ([jetstream.Queue.DialWatched])
// and NATS closing either for good stops the node ([Engine.Fatal]).
//
// A NODE WITHOUT `data` IS THE EMBEDDED BRANCH TOO, as a LEAF with no
// JetStream of its own (ADR-0025), so clients are built in the API the stream
// speaks ([jetstream.Config.API]). Refusals count into rec ([countRefusals]).
func openStream(ctx context.Context, b *config.Bootstrap, cfg jetstream.Config,
	rec *metrics.Recorder, opts ...queue.Option,
) (*Backends, *nats.Conn, error) {
	// A URL IS A BROKER SOMEBODY ELSE RUNS, and this branch is what makes
	// `stream.type: nats` mean anything: without it each node would start a
	// private in-process broker and share no stream or coordination bucket
	// with any other, with nothing saying so (a seat claimed by everyone, a
	// trigger worked twice, a token counter per node).
	if b.Stream.URL != "" {
		q, err := jetstream.Open(ctx, cfg, opts...)
		if err != nil {
			return nil, nil, fmt.Errorf("engine: stream: %w", err)
		}
		q.OnFeedGap(countFeedGaps(rec))
		q.OnFeedRestart(countFeedRestarts(rec))
		// NO stopServer: this node dialled a broker its peers are using
		// and must never take it down. And no `conn` either — the QUEUE
		// owns this connection, so Close must not close it a second time
		// underneath the client that is still shutting down.
		out := &Backends{Queue: q, link: meterOf(q), window: q.LinkWindow(),
			carrier: q.ProveDataPath, dataWrites: q.DataWrites, leaseWrites: q.LeaseWrites}
		if err := dialLeases(ctx, q, out); err != nil {
			return nil, nil, err
		}
		return out, q.Conn(), nil
	}

	// A MEMBER THAT SERVES THE API LETS OTHER NODES IN BY IT, asked for or not: a broker
	// opens no way in once it runs, and a company takes its next server without a word
	// in this one's file. Here alone, so that no command that starts a node's broker for
	// itself opens any.
	cfg.LeavesOverAPI = b.BrokerKind() == placement.BrokerMember && b.ServesAPI()
	server, q, err := jetstream.Join(ctx, cfg, func(began *jetstream.Server) { began.OnPeerRefused(countRefusals(rec)) }, opts...)
	if err != nil {
		return nil, nil, fmt.Errorf("engine: stream: %w", err)
	}
	q.OnFeedGap(countFeedGaps(rec))
	q.OnFeedRestart(countFeedRestarts(rec))
	out := &Backends{Queue: q, stopServer: server.Shutdown, broker: server,
		death: server.Death(), link: meterOf(q), window: q.LinkWindow(),
		carrier: q.ProveDataPath, dataWrites: q.DataWrites, leaseWrites: q.LeaseWrites}
	if cfg.LeavesOverAPI {
		out.links = fleetlink.NewServer(cfg.FleetAuth.Identity(), server.DialLeafListener)
	}
	// WITH ITS OWN COPY OUT OF REACH while the start is refused, the stream can't be given more of them first.
	if err = windowStands(b, server.HeldCopies, "start this node with stream.sync taken out of its file, set the fleet to "+
		"that many (`crewlet fleet set stream.replicas=%[1]d -wait`), and put stream.sync back then"); err != nil {
		return nil, nil, out.abandon(ctx, err)
	}
	// WATCHED, through the queue: the fleet store and every lease read ride
	// it, so NATS closing it for good is the node's loss exactly
	// as the queue's own connection closing is, and the queue reports both
	// as one ([jetstream.Queue.Lost]). A donor's second connection is the
	// one that is not — see [jetstream.Queue.DialOwned].
	conn, err := q.DialWatched()
	if err != nil {
		return nil, nil, out.abandon(ctx,
			fmt.Errorf("engine: coordination connection: %w", err))
	}
	// OWNED HERE, because this is a SECOND connection to the node's own
	// in-process server — the queue holds its own. The external branch
	// shares the queue's instead, which is why it leaves this nil.
	out.conn = conn
	if err := dialLeases(ctx, q, out); err != nil {
		return nil, nil, err
	}
	return out, conn, nil
}

// dialLeases opens the node's LEASE CONNECTION onto out, on both branches
// ([jetstream.Queue.DialLeases]): watched, so NATS closing it for good stops
// the node as the queue's own would (ADR-0001); abandoning out on a failure.
func dialLeases(ctx context.Context, q *jetstream.Queue, out *Backends) error {
	leases, err := q.DialLeases(ctx)
	if err != nil {
		return out.abandon(ctx, fmt.Errorf("engine: lease connection: %w", err))
	}
	out.leases = leases
	return nil
}

// countRefusals is the sink a node's embedded broker hands its refusals to:
// crewlet.broker.peer.refusals, by the listener a refused connection reached
// and what it presented ([jetstream.Server.OnPeerRefused]). A nil recorder
// counts nothing.
//
// A COUNTER AND A LOG LINE, NEVER THE AUTHENTICATION TRAIL. The trail's rows
// are the identity estate's doors, and a broker connection is no principal: it
// presented a keyring key or nothing, so a refusal has no author a row could
// name, and it arrives at whatever rate the peer chooses, which a row in every
// backup must not (crewlet.auth.attempts.failed's reason). The broker's own
// broker_peer_refused line, once a minute a class, says which key and from where.
func countRefusals(rec *metrics.Recorder) func(jetstream.PeerRefusal, uint64) {
	return func(r jetstream.PeerRefusal, n uint64) {
		if rec == nil {
			return
		}
		rec.Add(metrics.BrokerPeerRefusals, n, metrics.Attrs{
			"listener": string(r.Listener), "presented": string(r.Presented)})
	}
}

// countFeedGaps is the sink a node's queue hands each live feed's gap to:
// crewlet.queue.feed.gaps, by why ([jetstream.Queue.OnFeedGap]). A nil
// recorder counts nothing.
func countFeedGaps(rec *metrics.Recorder) func(jetstream.FeedGap) {
	return func(why jetstream.FeedGap) {
		if rec == nil {
			return
		}
		rec.Add(metrics.QueueFeedGaps, 1, metrics.Attrs{"cause": string(why)})
	}
}

// countFeedRestarts is the sink a node's queue hands each live feed's restart
// to: crewlet.queue.feed.restarts, by why ([jetstream.Queue.OnFeedRestart]). A
// nil recorder counts nothing.
func countFeedRestarts(rec *metrics.Recorder) func(jetstream.FeedRestart) {
	return func(why jetstream.FeedRestart) {
		if rec == nil {
			return
		}
		rec.Add(metrics.QueueFeedRestarts, 1, metrics.Attrs{"cause": string(why)})
	}
}

// attachCoordination builds the fleet store and the lease store: buckets and
// fleet reads over js, every hold over leases (ADR-0174) and gated on the
// node's data path (ADR-0173).
//
// THE SAME ON ONE NODE AS ON FOUR. Another node can join a company of one
// while that one works, so its leases are where the other will look for them;
// and what either store holds has to outlive the process (stream.store_dir),
// the fencing counter above all: a seat's epoch is written into records that do.
// What a node alone would lose by it, its own leases after a crash, its next
// process gives back ([releaseLastHolder]).
func attachCoordination(ctx context.Context, b *config.Bootstrap, out *Backends,
	js jetstream.DataWriter, leases jetstream.LeaseWriter) error {
	// ONE CEILING OVER THE WHOLE BRING-UP, because this is where the
	// sequence actually is: every replicated bucket of both coordination
	// stores, across two calls, each of which would otherwise discover a
	// wedged cluster on its own budget. Without it the real bound is the PRODUCT rather than the
	// term — a number nobody declared, which is the shape of a limit that
	// is not a decision. Each create below still takes the lesser of its
	// own budget and what is left of this one, because WithTimeout only
	// ever shortens.
	ctx, cancel := context.WithTimeout(ctx,
		jsprovision.Clustered(clusteredStream(b)).SequenceBudget())
	defer cancel()

	stores := coordinationStoresOf(b)
	shared, err := kv.OpenFleet(ctx, js, stores.fleet)
	if err != nil {
		return fmt.Errorf("engine: coordination: %w", err)
	}
	out.Fleet = shared

	// THE CLOCK THE ENGINE'S HEARTBEAT MEASURES, which it does from its third on: until
	// then a token is held to the broker's ([kv.Config.Clock]).
	measured := &atomic.Pointer[fleetClock]{}
	out.measured = measured
	stores.leases.Clock = fleettime.New(time.Now, func() (d, within time.Duration, ok bool) { return measured.Load().Offset() })
	if out.carrier != nil {
		stores.leases.Carrier = out.carrier()
	}
	held, err := kv.Open(ctx, leases, js, stores.leases)
	if err != nil {
		return fmt.Errorf("engine: coordination: %w", err)
	}
	out.Coord = held
	return floorSeatEpochs(ctx, held.Epochs(), shared, runsBucketHome(b))
}

// harnessPendingKeeper is a fleet store that makes the queue for harness memory
// apart from its other buckets ([kv.FleetStore.KeepHarnessPending]).
type harnessPendingKeeper interface {
	KeepHarnessPending(ctx context.Context, room func(context.Context) error) error
}

// coordinationRoomReader is a broker in this process as the queue is held to its
// room ([jetstream.Queue.CoordinationRoom]).
type coordinationRoomReader interface {
	CoordinationRoom() (int64, bool, error)
}

// keepHarnessPending has the company keep its queue for harness memory where
// the broker has room for the ceiling: called on a data node once every log has
// its reservation, since the queue takes what they leave. A company short of
// room keeps none, which is said and never a failed boot; its next boot asks
// again.
func (e *Engine) keepHarnessPending(ctx context.Context) error {
	fleet, ok := e.backends.Fleet.(harnessPendingKeeper)
	if !ok {
		return nil
	}
	err := fleet.KeepHarnessPending(ctx, func(ctx context.Context) error {
		return roomForHarnessPending(ctx, e.backends.Queue)
	})
	switch {
	case errors.Is(err, coord.ErrNoHarnessPendingRoom):
		log.WarnContext(ctx, "harness_memory_keeps_no_queue", "why", err.Error(),
			"detail", "what a run changed in its harness's own memory while no data node can store it is lost, "+
				"and its run names it",
			"remedy", "give the volume holding stream.store_dir more room, or raise stream.store_max_bytes, "+
				"and restart a data node")
		return nil
	case err != nil:
		return fmt.Errorf("engine: coordination: keep the queue for harness memory: %w", err)
	}
	return nil
}

// roomForHarnessPending refuses the queue where its ceiling, reserved whole,
// would leave the other coordination records less than their part of
// [objectsCoordinationFloor]: by what the broker in this process has beside
// every stream's ceiling, and by an account's own limit elsewhere. A broker that
// states no limit decides for itself.
//
// ONE NARROW CASE IS LEFT (ADR-0206): a host with 1 to 1.25 GiB to spare keeps
// the queue, and a build that adds a 1 GiB log then finds no room for it. The
// log's refusal says how much is missing.
func roomForHarnessPending(ctx context.Context, q any) error {
	if broker, ok := q.(coordinationRoomReader); ok {
		switch room, holds, err := broker.CoordinationRoom(); {
		case err != nil:
			return fmt.Errorf("read the broker's room: %w", err)
		case holds:
			return harnessPendingFits(room)
		}
	}
	broker, ok := q.(budgetReader)
	if !ok {
		return nil
	}
	readCtx, cancel := context.WithTimeout(ctx, jsprovision.LookupBudget)
	defer cancel()
	budget, err := broker.StreamBudget(readCtx)
	if err != nil {
		return fmt.Errorf("read the broker's room: %w", err)
	}
	if room := budget.Available(); room >= 0 {
		return harnessPendingFits(room)
	}
	return nil
}

// harnessPendingFits is [roomForHarnessPending] of a figure.
func harnessPendingFits(room int64) error {
	const others = objectsCoordinationFloor - coord.HarnessPendingMaxBytes
	if room-coord.HarnessPendingMaxBytes >= others {
		return nil
	}
	return fmt.Errorf("%w: the broker has %s beside its logs and files, and needs %s: %s for the queue and %s for "+
		"the other coordination records", coord.ErrNoHarnessPendingRoom, objstore.SizeWords(max(room, 0)),
		objstore.SizeWords(objectsCoordinationFloor), objstore.SizeWords(coord.HarnessPendingMaxBytes),
		objstore.SizeWords(others))
}

// harnessPendingReserved is what the queue reserves of the broker, zero where
// the company keeps none. The logs' sizing counts it as theirs: it was made of
// what they left, so a boot after it divides the pool the one before it did.
func harnessPendingReserved(ctx context.Context, host domainHost) int64 {
	holds, _, err := host.DomainStreamCeiling(ctx, kv.HarnessPendingStream)
	if err != nil {
		log.WarnContext(ctx, "harness_memory_queue_unread", "stream", kv.HarnessPendingStream, "error", err.Error(),
			"detail", "the broker did not say what the queue for harness memory reserves, so the state logs "+
				"this boot creates share up to 160 MiB less")
	}
	return holds
}

// floorSeatEpochs raises each seat's fencing counter above every epoch its
// executors' rows carry, BEFORE this node claims a seat.
//
// The counter is the only source of tokens, so no row should carry one above
// it. Where its record was lost and the clock reads earlier than what it held,
// rows are stamped above the time too, and the seat's next holder would be refused
// as older than its previous self on each: a parked run's answer never
// recorded, its resume and reap refused. Raising the counter is the whole
// repair: the next claim mints above the rows and recovery fences them.
//
// EVERY BOOT, on every topology: one headers-only pass of the runs' standing,
// and a floor at or below the counter changes nothing, so concurrent nodes agree.
func floorSeatEpochs(ctx context.Context, epochs *kv.Epochs, fleet coord.Fleet, home string) error {
	// AT BOOT no beat has measured the fleet's time, so its reading is this
	// node's own clock, as [Engine.FleetTime]'s is until one does; and reading
	// the epochs judges no hold.
	unmeasured := func() fleettime.Clock { return fleettime.New(time.Now, nil) }
	// AN ELECTION IS WAITED OUT, in the bring-up's one ceiling: the listing itself gives
	// one up at its own bound, and a node that ended on it met the next one it brought
	// about by starting again.
	floors, err := jsprovision.ThroughElection(ctx, "sandbox runs",
		sandbox.NewCoordStore(fleet, unmeasured).OwnerEpochs)
	if err != nil {
		return fmt.Errorf("engine: coordination: list the sandbox runs to floor each "+
			"seat's fencing epoch above them (the sandbox runs bucket, %s, must be "+
			"readable for the node to start): %w", home, err)
	}
	for seat, floor := range floors {
		resource := coord.SeatResource(seat)
		raised, err := epochs.Floor(ctx, resource, floor)
		if err != nil {
			return fmt.Errorf("engine: coordination: raise the fencing epoch of %s to %d: %w",
				resource, floor, err)
		}
		if raised {
			log.InfoContext(ctx, "seat_epoch_floored", "seat", seat, "epoch", floor,
				"detail", "a sandbox run carries a fencing epoch the counter had not "+
					"reached, so the seat's next claim mints above it")
		}
	}
	return nil
}

// coordinationStores is every configuration a node opens a coordination
// store with: the fleet store's and the lease store's.
type coordinationStores struct {
	fleet  kv.FleetConfig
	leases kv.Config
}

// coordinationStoresOf is every configuration a node configured as b opens its
// coordination stores with: at boot ([attachCoordination]) and for a command
// that wants the fleet store alone ([OpenFleetStore]).
//
// ONE FUNCTION every opening site takes its configuration from, so how a store
// reaches its buckets ([coordinationReach]) is decided in one place a test
// drives (coordreach_internal_test.go); a site assuming its connection crossed
// nothing would hold a large write across a leaf's link to the request term.
// Retentions are supplied HERE as leaseTTL is: each is a BUCKET's age, fixed at
// creation, so a silent default would decide it unseen.
func coordinationStoresOf(b *config.Bootstrap) coordinationStores {
	reach, replicas, clustered := coordinationReach(b), b.Stream.Replicas, clusteredStream(b)
	return coordinationStores{
		fleet: kv.FleetConfig{
			MaxRateWindow:     coord.MaxRateWindow,
			MaxClaimTTL:       coord.MaxClaimTTL,
			MaxSpendClaimTTL:  coord.MaxSpendClaimTTL,
			LedgerRetention:   coord.LedgerRetention,
			FireRetention:     coord.FireRetention,
			FollowRetention:   coord.FollowRetention,
			RebaseRetention:   coord.RebaseRetention,
			BudgetRetention:   coord.BudgetRetention,
			StatusFreshness:   coord.StatusFreshness,
			CustodyRetention:  coord.CustodyRetention,
			DeliveryRetention: coord.DeliveryRetention,
			Replicas:          replicas,
			Clustered:         clustered,
			Reach:             reach,
		},
		leases: kv.Config{TTL: leaseTTL(b), Replicas: replicas, Clustered: clustered, Reach: reach},
	}
}

// acrossLink is whether a node configured as b reaches its broker's
// JetStream across a LINK — a leaf's link to the members, or a dial to an
// external cluster — rather than its own member in its own process: the one
// reading of it the engine hands every store on that connection, the object
// store's transfers ([openObjects]), the coordination store's writes
// ([coordinationReach]) alike. The queue reads the same fact off how its own
// connection was made.
func acrossLink(b *config.Bootstrap) bool { return b.BrokerKind() != placement.BrokerMember }

// coordinationReach is how a node configured as b reaches the coordination
// store's buckets, which decides how long a write's bytes are given to cross
// to them (internal/coord/kv's Reach): across a link wherever its connection
// crosses one ([acrossLink]), and in its own process on a member — a member's
// coordination connection is a second one to its own in-process server.
func coordinationReach(b *config.Bootstrap) kv.Reach {
	if acrossLink(b) {
		return kv.AcrossLink
	}
	return kv.InProcess
}

// streamTLS carries a Tier A tls block to the queue package's own.
//
// A TRANSLATION rather than a shared type, because the two packages are on
// opposite sides of the config seam: `queue/jetstream` takes what it needs to
// dial and knows nothing about YAML, and `config` describes a document and
// knows nothing about NATS. One struct shared between them would make either
// change the other's.
func streamTLS(t config.NATSTLS) jetstream.TLS {
	return jetstream.TLS{CA: t.CA, Cert: t.Cert, Key: t.Key}
}

// leaseTTL is the lease TTL this node asks its lease store for.
//
// The store's expiry is bucket-wide, so it can honour only one, and it
// REQUIRES the value rather than defaulting it (a fleet keeps the one its
// bucket was made with for that bucket's lifetime).
//
// The default is supplied HERE from the seat layer's constant: 45 s, three
// heartbeat intervals, tolerating two missed renewals with a full interval to
// recover. Shorter drops healthy nodes' seats on jitter, each handoff costing
// an MCP respawn; longer leaves a dead node's seats dark.
func leaseTTL(b *config.Bootstrap) time.Duration {
	// The ZERO-MEANS-DEFAULT policy stays here rather than moving onto the
	// accessor: seat.SeatLeaseTTL is the seat package's constant, and
	// config must not import it. Only the arithmetic moves.
	if b.Coordination.LeaseTTLSeconds <= 0 {
		return seat.SeatLeaseTTL
	}
	return b.Coordination.LeaseTTL()
}

// leaseTTLInForce is the coordination backend that knows the TTL leases are
// ACTUALLY held at, which is not always the one this node's Tier A asks for.
//
// Declared here, in the package that calls it, and kept to the one method:
// [coord.Backend] says nothing about a TTL, which a store in memory, a case's,
// has no ceiling of its own to answer.
type leaseTTLInForce interface {
	TTL() time.Duration
}

// effectiveLeaseTTL resolves what this node must acquire and renew with.
//
// Not simply the configured value: a fleet's node ADOPTS the lease bucket
// ([kv.Open]), so the TTL in force is whichever member created it first, and
// [kv.Store.validateTTL] refuses a longer claim. The node's own value is wrong
// both ways: SHORTER and leases lapse early; LONGER and every acquire is
// refused, so a healthy-looking node holds no seats. Derived timings (the
// heartbeat, a stop's allowance) are fractions of it and must follow it.
//
// A mismatch is logged by [kv.Open], not fatal.
func effectiveLeaseTTL(b *config.Bootstrap, backend coord.Backend) time.Duration {
	if live, ok := backend.(leaseTTLInForce); ok {
		if got := live.TTL(); got > 0 {
			return got
		}
	}
	return leaseTTL(b)
}

// runsBucketHome says where the sandbox runs bucket this node reads lives,
// for an error an operator acts on: the place to look differs by broker, and
// naming stream.store_dir to a node whose bucket is on an external cluster
// sends the operator to a directory that holds none of it.
func runsBucketHome(b *config.Bootstrap) string {
	switch b.BrokerKind() {
	case placement.BrokerClient:
		return "on the external NATS cluster stream.url dials"
	case placement.BrokerLeaf:
		return "on the data members this node joins through stream.leaf.urls"
	default:
		return "on this node's embedded broker, kept under stream.store_dir"
	}
}

// clusteredStream is whether this node's broker has PEERS.
//
// The one place the engine decides it, so the queue, lease store, fleet store
// and object store cannot disagree about which budget they are on. It is
// [Queue.Clustered]'s rule, which the embedded server is built by:
// the cluster block takes effect only when NAMED (Tier A refuses a port or peer
// list without one).
//
// A topology question, not a replica count: an external NATS is somebody
// else's cluster ([jsprovision.Clustered]). A LEAF IS CLUSTERED TOO: every
// object it provisions is a replicated create on the members, and the solo
// budget would fail it against peers still forming.
func clusteredStream(b *config.Bootstrap) bool {
	return b.BrokerKind() != placement.BrokerMember || b.Stream.Cluster.Name != ""
}

// HoldsEstate reports whether a node configured as b holds the company's
// durable state — the replicated estate, opened from boot and held whole: a
// node with the `data` role holds it, and a node without holds nothing.
//
// A fact about the NODE, not the company it applies, read here by the engine
// opening the file and a backup copying it ([backup.HoldingFor]) rather than
// derived. `crewlet migrate` reaches the same answer another way: Tier A
// requires a node without `data` to be scratch, and the command refuses a
// scratch store. Through the profile, the one parse of `node.roles`.
//
// A NIL BOOTSTRAP IS EVERY ROLE, as an unset role list is: an engine assembled
// without one declares nothing to subtract.
func HoldsEstate(b *config.Bootstrap) bool {
	if b == nil {
		return true
	}
	return b.Profile("").HoldsData()
}
