package jetstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/nodetls"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog"
)

// Errors this backend reports. Callers branch on these, or on the contract's
// sentinels they wrap. A transport failure the broker's silence or a dropped
// connection caused is wrapped in queue.ErrUnavailable and one NATS closed
// for good in [ErrConnectionLost] — see [Queue.brokerFailed]; every other is
// the client's error, wrapped and unmarked.
var (
	// ErrSubject means a subject belongs to no stream — a publish that
	// would land where nobody consumes.
	ErrSubject = errors.New("jetstream: unroutable subject")
	// ErrClosed means the queue has been stopped. It wraps
	// queue.ErrNotLive, which is what callers above this package test:
	// they must not branch on which backend is running.
	ErrClosed = fmt.Errorf("jetstream: queue closed: %w", queue.ErrNotLive)
)

// Config configures a JetStream-backed queue.
type Config struct {
	// URL is the NATS server to dial. Empty runs an EMBEDDED server in
	// this process, which is the default single-binary topology; a URL
	// points at an external cluster. Same client code either way.
	URL string

	// StoreDir is where an embedded server persists its streams. Empty
	// selects an in-memory embedded server, which is what tests want and
	// what no node serving a company should run: see config.Stream.
	StoreDir string

	// StoreMaxBytes is how much of StoreDir's volume an EMBEDDED server
	// may hold. Zero lets it size itself from that volume's free space
	// when its JetStream comes up, as nats-server derives it.
	//
	// EVERY STREAM CEILING IS COMPARED AGAINST IT, so [Queue.StreamBudget]
	// READS IT BACK, declared or derived. Free space bounds the SUM of the
	// engines sharing a filesystem, so each sizing from what it sees
	// over-commits it: an operator running N engines divides it.
	//
	// Embedded only, and IGNORED without a StoreDir (memory-backed
	// streams): Tier A refuses it against an external cluster, and warns
	// on the StoreDir-less pair, a test's shape.
	StoreMaxBytes int64

	// ClusterName, ClusterURLs and ClusterPort configure an embedded
	// server that joins peers, which is the fleet topology: every node
	// embeds a member of one cluster and streams replicate between them.
	ClusterName string
	ClusterURLs []string
	ClusterPort int

	// ClusterHost is the interface this member's route listener binds.
	//
	// Empty binds EVERY interface, which is wrong on a multi-homed host,
	// where it is a security setting: the route port admits only a member
	// presenting a route credential of [Config.FleetAuth]'s ring, and that
	// credential and every byte of the cluster's traffic cross the network
	// in clear, so a member binding a public interface offers both to
	// anyone who can reach it. On a private network it also says which
	// address that is. What peers are TOLD to dial is ClusterAdvertise.
	ClusterHost string

	// ClusterAdvertise is the address peers should dial to reach this
	// member, when that is not the address it binds.
	//
	// A member's route address travels between peers: when A accepts a
	// route from B it tells every peer it has where to dial B. Unset, the
	// address is derived from the CONNECTION'S REMOTE ADDRESS, which is
	// right on a flat network and wrong behind a mapped port, a NAT or a
	// load balancer: there it is unreachable or somebody else's.
	//
	// Host and port both, or a bare host to keep this member's own route
	// port: "nats-1.internal:6222", "203.0.113.9".
	ClusterAdvertise string

	// LeafURLs makes this embedded broker a LEAF of the fleet rather than a
	// member of it: JetStream switched off, so it holds no stream replica,
	// sits in no raft group and counts toward no quorum. Everything its
	// clients ask of the fleet, the JetStream API included, goes out to the
	// members at these URLs, across [jsapi.Domain]: to their leaf listeners,
	// or for an https:// or http:// one to their API ([Config.LeavesOverAPI]).
	// It is what a node without the `data` role runs: a broker holding
	// replicas or voting in a quorum is durable state, and it keeps none.
	//
	// Exclusive with every member setting — a cluster, a leaf listener, a
	// store directory — because each of them is a way of holding something.
	LeafURLs []string

	// LeafURLsInOrder has each of a leaf's links dial LeafURLs in the order
	// given, the first first, where nats-server shuffles each link's copy. For
	// a case that must know which member a link lands on before it moves
	// (jetstreamtest's lease link off a cut-off member), which the shuffle
	// leaves to a coin; the engine never sets it, so leaves spread across the
	// members.
	LeafURLsInOrder bool

	// LeafPort opens a leaf LISTENER on this member, which is where the
	// fleet's leaves dial in. Zero opens none, and a fleet with no member
	// listening has nowhere for a stateless node to join. [AnyPort] binds
	// whichever port the OS hands out, read back with [Server.LeafPort].
	//
	// It admits only a leaf whose link presents a leaf nkey of
	// [Config.FleetAuth]'s ring and signs this member's nonce with it — no
	// secret crosses the network — and everything the link carries after
	// crosses it in clear, as the route port's traffic does. Both belong on
	// the network the fleet's operator controls and nowhere else.
	LeafPort int

	// LeafHost is the interface the leaf listener binds, empty for all of
	// them — the same pass-through [Config.ClusterHost] is, for the same
	// reason.
	LeafHost string

	// LeafAdvertise is the address this member tells leaves to reach it
	// on, when the one it binds is not the one they can route to.
	LeafAdvertise string

	// LeavesOverAPI lets leaves in that come through this node's API, which
	// hands each to the leaf listener ([Server.DialLeafListener]): nats-server
	// takes a leaf nowhere else. Where LeafPort opens none, one is opened for
	// that alone: on loopback, at a port of the OS's, and told to no leaf.
	LeavesOverAPI bool

	// Identity is what this node proves itself with to a member that it
	// reaches over that member's API, and holds the member to.
	Identity *nodetls.Identity

	// FleetAuth is what this broker presents and accepts on its fleet
	// listeners: credentials derived from Tier A's secrets.keys
	// ([FleetAuthFrom]). REQUIRED on a member that opens a route or a leaf
	// listener or names a peer, and on a leaf ([ErrNoFleetKeys]); a solo
	// member and a cluster that is only named open and dial nothing, and
	// need none. The embedded branch's alone: an external cluster is
	// reached with its own operator's Credentials, Token or TLS.
	FleetAuth FleetAuth

	// ServerName is this member's identity inside the cluster. REQUIRED
	// when clustering or joining as a leaf, and ignored otherwise.
	//
	// It must be unique across the cluster — NATS rejects a route from a
	// server whose name it already knows — and it must be STABLE across
	// restarts, because JetStream places replicas BY SERVER NAME. A node
	// that comes back under a new name is a new peer: its old replicas
	// are orphaned on a member that no longer exists, and the stream sits
	// short of quorum waiting for a server that will never return. So it
	// is the node's own durable id, not something generated at boot.
	ServerName string

	// Process is the engine process this member runs in (internal/incarnation),
	// which its server names in every answer to the other members
	// ([Queue.OthersLack]): ServerName outlives it. With ServerName it is also
	// whose the consumers are that this client makes for itself alone, on any
	// broker ([jsapi.API.For]). Empty for one that runs in no node's engine.
	Process string

	// Replicas is the stream replica count. 1 for solo; 3 for a fleet,
	// where it is what makes a publish quorum-durable before Publish
	// returns.
	Replicas int

	// SyncAlways makes the embedded server fsync every write before
	// acknowledging it, at every replica count.
	//
	// DECIDED BY THE OPERATOR, not inferred from Replicas: "the quorum IS
	// the durability" holds only for a majority that survives. A single
	// host losing power, an orderly shutdown and a kernel panic leave one;
	// a rack or zone losing power, and a power loss across every member,
	// may not, and only an fsync per write defends against the latter,
	// which a same-rack three-node fleet is exposed to by construction.
	//
	// It also says what Publish RETURNING means: an ack is durable under
	// this setting and optimistic without it.
	SyncAlways bool

	// SyncInterval is how often the file store flushes when SyncAlways is
	// off. Zero takes nats-server's own default.
	//
	// SET EXPLICITLY rather than left to the server, because the default
	// is two minutes (server/filestore.go defaultSyncInterval) and two
	// minutes of acked-but-unflushed writes is a recovery-point objective
	// nobody chose. An operator who declines the fsync per write is
	// choosing a window, and this is the field that names it.
	SyncInterval time.Duration

	// EventRetention bounds the audit/event stream.
	EventRetention time.Duration

	// restores is a member that a restore onto its whole cluster writes ([OpenRestoreMember]).
	restores bool

	// claimed is StoreDir's claim, which the server takes over ([StoreClaim]), nil where it takes the directory itself.
	claimed *StoreClaim

	// Making, where it is set, is asked for the two above once the broker answers and before this client
	// makes a stream: what the whole fleet has set goes before this node's own.
	Making func(ctx context.Context, js jetstream.JetStream) (Making, error)

	// MayMeet, where it is set, is asked over the bare connection of that guest, from its first route to a member until one's JetStream
	// answers: where none runs it, nobody answers MayJoin. An error ends the start with it, and nobody there to ask is none.
	MayMeet func(ctx context.Context, conn *nats.Conn) error

	// MayJoin, where it is set, is asked before a cluster member's server starts, over js as a guest of the others:
	// an error keeps it from starting, and is what the start fails with. NOT ONCE IT HAS JOINED, when it is a voter
	// of the metadata group already: one that goes down again right away leaves the group a voter more to wait for.
	// Where none of the others answers it isn't asked, as in a fleet that starts as a whole ([askToJoin]).
	MayJoin func(ctx context.Context, js jetstream.JetStream) error

	// MayStay, where it is set, is asked over js once the broker answers, whatever this client's part in it, and before the client makes
	// anything there: an error is what its start fails with. heard asks for the metadata group as its leader sees it, whose others may need this
	// member by now ([MetaGroup.DecidesWithout]), and says [ErrNoMetaGroup] where the broker isn't a member of one.
	MayStay func(ctx context.Context, js jetstream.JetStream, heard func(context.Context) (MetaGroup, error)) error

	// MaxDeliver overrides the delivery budget: the delivery at which the
	// consume loop dead-letters a message a return spent. Zero uses the
	// derived default; tests shrink it so a dead-letter assertion costs a
	// handful of handler runs rather than dozens. The broker's own
	// MaxDeliver stands past it ([backstopFor]).
	MaxDeliver int

	// AckWait overrides how long a fetched-unacked message stays
	// invisible. Zero uses the derived default.
	AckWait time.Duration

	// FetchWait and NakDelay override the consume loop's poll window and
	// the spacing before the FIRST redelivery of a failing message. Zero
	// uses the derived defaults; tests shrink both so a suite that
	// exercises redelivery does not spend its life in timers.
	FetchWait time.Duration
	NakDelay  time.Duration

	// NakCeiling caps that spacing, which doubles on every further
	// failure. Zero uses the derived default. A test that shrinks
	// NakDelay shrinks this too, or the doubling puts its later
	// redeliveries minutes apart.
	NakCeiling time.Duration

	// RefillSettled overrides how long the other members have to have been up before
	// this one takes a short copy anew. Zero uses internal/shortcopy's own; a test
	// that isn't about that wait shrinks it.
	RefillSettled time.Duration

	// Debug hands nats-server its own debug flag, which is what unlocks
	// the broker's internal `Debugf` population.
	//
	// SEPARATE FROM THE ENGINE'S LOG LEVEL, and that is the whole field:
	// `-debug`, asked for to watch turns, prompts and tool calls, must not
	// also subscribe the operator to a lifecycle trace of a broker they
	// never deployed. The engine's KV `ListKeys` calls make it: each writes
	// two "JetStream connection closed" lines, on two 15-second loops.
	//
	// It does not gate WARNINGS AND ERRORS (server/log.go), which the
	// bridge keeps at their own severity. Embedded only.
	Debug bool

	// Credentials authenticates against an external server.
	Credentials string
	Token       string

	// TLS is the transport underneath that authentication: which CA to
	// trust for the server's certificate, and which certificate to
	// present when the server requires one. See [TLS].
	TLS TLS

	// start is how long an embedded server's start may spend on its
	// listeners and how often it reports a long one; zero is production.
	// Set by this package's own tests and nothing else — see [startTiming].
	start startTiming

	// clock is what a client's batch drains end their linger windows on;
	// nil is the wall clock, resolved by [Queue.windowClock] alone.
	//
	// It exists for the conformance suite, as [Queue.Quiescing] and
	// [Queue.Lingering] are reported for it: its LingerClock capability
	// builds a queue on a clock the case moves, so a case ends a window
	// after a verb rather than racing one. Unexported, so no config file,
	// flag or caller outside this package can reach it; set by this
	// package's own tests and nothing else — see [lingerClock].
	clock lingerClock

	// readFault, when set, is asked before each read of what a mailbox holds
	// now ([attachment.readNow]), and an error it returns is that read's. It
	// fails a read as a broker stalled for a whole ack window would
	// ([errUnanswered]), with no such stall. Set by this package's own tests
	// and nothing else, as clock is.
	readFault func(drainRead) error

	// beforeGate, when set, is called at each consume loop's top just before
	// its gate is read ([attachment.atTop]), so a case can reopen a gate a
	// handler's outcome shut before the loop reads it, which no verb can time.
	// Set by this package's own tests and nothing else, as clock is.
	beforeGate func()

	// afterGate, when set, is called after each reading of a consume loop's gate
	// ([attachment.gate]), so a case can move a hold between one reading and the next, which no
	// verb can time. Set by this package's own tests and nothing else, as clock is.
	afterGate func(*attachment)
}

// TLS is the transport material for an external NATS server.
//
// SEPARATE FROM Credentials AND Token, which authenticate the client at the
// NATS protocol layer. This is the TCP layer underneath, and a server
// configured with `tls { verify: true }` refuses a connection presenting no
// client certificate whatever credentials would have followed.
//
// There is deliberately no way to skip verification. That switch is set once
// during a bring-up and never unset, and the connection it leaves behind
// carries every event this company publishes to whoever answers on that
// address.
type TLS struct {
	// CA is the PATH to a PEM bundle to verify the server against — the
	// file, never its contents; it is opened by name. Empty uses the
	// host's root pool.
	CA string

	// Cert and Key are the PATHS to the client certificate and its private
	// key. Both or neither.
	Cert string
	Key  string
}

// IsZero reports whether nothing was configured.
func (t TLS) IsZero() bool { return t.CA == "" && t.Cert == "" && t.Key == "" }

// Queue is the JetStream implementation of queue.EventQueue.
type Queue struct {
	log *slog.Logger
	cfg Config

	// contract is the contract-level settings this client was built with —
	// the node it publishes for among them. Fixed at construction, so it is
	// read without the lock.
	contract queue.Options

	// embedded is the in-process broker, when there is one. A client may
	// reference a server it does NOT own — see ownsServer.
	embedded *embeddedServer
	// ownsServer records whether stopping this client should also stop
	// the broker. Only the client that started it does; a peer stopping
	// must never take the broker down for the rest of the fleet.
	ownsServer bool
	nc         *nats.Conn
	js         jetstream.JetStream

	// link is what stands between nc and the streams it reaches: the
	// slowest it may carry a mebibyte either way, the object store's floor
	// where it crosses a link and none on a member's own connection, and
	// whether a leaf's link is part of it ([linkOf]). Decided once, where
	// the connection is made, and read by every crossing on it, a read's
	// reply and a write's request alike.
	link link

	// lost is where this queue's own connection, and every second one
	// dialled through [Queue.DialWatched], records being closed for good.
	// See [Queue.Lost], and [Queue.AcksLost] for the queue's own alone.
	lost *connectionLoss

	// holders is the stream leaders already named for their release, each a
	// server's name and version ([Queue.nameHolder]).
	holders sync.Map

	// attachments holds one entry per (topic, group) this process
	// consumes, keyed by the PAIR. Keying by topic alone breaks twice
	// over: a pause hold outlives its attachment so a re-attaching node
	// is silently deaf, and every group on a shared subject gets gated
	// together. Both have happened.
	mu          sync.Mutex
	attachments map[attachKey][]*attachment
	holds       map[attachKey]map[string]struct{}
	// current is each pair's current [queue.Attachment], minted from the
	// one counter minted on its first read and ended (deleted) by the
	// pair's Detach, so a hold asked for an attachment that has ended is
	// refused rather than carried onto the next one. See
	// [Queue.Attachment].
	current   map[attachKey]queue.Attachment
	minted    queue.Attachment
	streams   map[string]struct{}
	listeners []queue.PublishListener
	paused    bool
	closed    bool

	// retired is every attachment Detach or Stop has let go of whose
	// consume loop has not returned yet, and lastLoop the last id an
	// attachment was given. Both for [Queue.Loops]: a loop let go of can
	// still be inside a handler, and each forgets itself as it returns.
	retired  map[*attachment]struct{}
	lastLoop uint64

	// idlePulls keeps the standing pulls no attachment holds (mailbox.go).
	idlePulls pullPool

	// feeds is every live feed this client opened ([Queue.SubscribeStream])
	// whose consumption had not ended when it was last read, for
	// [Queue.StreamSubscriptions] and the stop ([Queue.endFeeds]). Pruned of
	// the ended ones whenever it is touched, so it holds no more than the
	// feeds open at once since.
	feeds []*feed

	// feedGaps and feedRestarts count every gap and restart a live feed
	// reports ([Queue.OnFeedGap], [Queue.OnFeedRestart]), nil counting
	// nothing; feedTiming is the feeds' timing, zero for production's
	// ([Queue.feeding]), set only by this package's tests.
	feedGaps     atomic.Pointer[func(FeedGap)]
	feedRestarts atomic.Pointer[func(FeedRestart)]
	feedTiming   watchTiming

	// hearings is what this client hears of its mailboxes' letters ([Queue.Hear]).
	hearings hearings

	// answering is the gate of each [Queue.Serve] registration of this
	// client still standing, by its subject, for [Queue.Answering]. Made by
	// the first registration, so a Queue built without one reads empty.
	answering map[string][]*queue.AnswerGate

	// inFlight counts handler invocations, each until what it returned is
	// settled, and the hand-backs this client makes itself of a delivery
	// it will not dispatch, each until it is settled: the number an
	// operator watches converge to zero during a drain.
	inFlight queue.Inflight

	// keeping counts the dead letters a return of this client's is keeping
	// right now ([attachment.retire]): what [Queue.Stop] waits for before
	// it closes the connection under them.
	keeping queue.Inflight

	// ending counts the pulls a stop has ended and what was on its way to them
	// may not have been handed back yet ([Queue.endPull]).
	ending queue.Inflight

	// looking counts the mailboxes asking what never arrived ([mostLooks]).
	looking atomic.Int64
	// answers is what this client answered and the broker has not confirmed yet.
	answers answers

	// stopWaits, when set, is called as a stop begins to wait for something,
	// with what: this package's tests' witness.
	stopWaits func(stopWait)

	// marks is the failure marks' stream as this client reads and purges
	// it (failuremarks.go).
	marks failureMarks

	// consumerProposals counts the consumer CREATES and UPDATES this
	// client has asked the broker for. See [Queue.ConsumerProposals].
	//
	// Atomic rather than under mu, because it is written from inside the
	// retry closures the provisioning helpers drive — which run on the
	// caller's goroutine but under a context the caller may cancel, and
	// which must never take the lock the attach path holds.
	consumerProposals atomic.Int64

	// timing is every duration this client's provisioning calls wait on,
	// and the ZERO VALUE IS PRODUCTION: [Queue.provisioning] answers
	// [jsprovision.Clustered.Timing] whenever it is unset.
	//
	// UNEXPORTED, AND THE ONE SEAM: the branches it reaches are the ones
	// only an EXHAUSTED budget reaches (a create held past its whole
	// budget, a probe unanswered for its whole ceiling), and at the
	// production numbers a case proving one waits two minutes. An operator
	// has no reason to argue with the server's own timing, where every
	// one of them comes from.
	//
	// Set only while the queue is idle: nothing reads it under the lock.
	timing jsprovision.Timing

	// readyAt is when the boot's readiness answer proved the path to the
	// fleet's JetStream: the data path's first proof ([Queue.ProveDataPath]).
	readyAt time.Time
	// path is the data path's probe once started; under mu.
	path *dataPath
	// pathTiming is ZERO FOR PRODUCTION ([Queue.dataPathTiming]); set only by
	// this package's tests, before the probe starts.
	pathTiming dataPathTiming
	// copies is what an acknowledged write is judged by (provingwrite.go).
	copies streamCopies
	// leases is the lease connection last handed out ([Queue.LeaseLink]),
	// and leasePath its link's probe where it crosses one; under mu.
	leases    *nats.Conn
	leasePath *dataPath
	// leaseTiming is ZERO FOR PRODUCTION ([Queue.leaseLinkTiming]); set only
	// by this package's tests, before the lease connection is dialled.
	leaseTiming dataPathTiming
}

type attachKey struct{ topic, group string }

// Open connects a queue, starting an embedded broker when no URL is given.
//
// This is the production single-binary path, where one process legitimately
// owns one broker: stopping the queue stops the broker with it. A deployment
// that needs several clients of one embedded broker — a fleet test, a peer —
// uses StartServer and Server.Client instead.
//
// opts are the contract-level settings; see [Server.Client].
func Open(ctx context.Context, cfg Config, opts ...queue.Option) (*Queue, error) {
	contract := queue.Resolve(opts...)
	if cfg.URL != "" {
		return newQueueOn(ctx, cfg, nil, false, contract)
	}
	e, err := startEmbedded(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("start embedded nats: %w", err)
	}
	q, err := newQueueOn(ctx, cfg, e, true, contract)
	if err != nil {
		e.shutdown()
		return nil, err
	}
	return q, nil
}

// newQueueOn builds a client against an already-running broker (or an
// external URL when embedded is nil).
func newQueueOn(ctx context.Context, cfg Config, embedded *embeddedServer, owns bool,
	contract queue.Options,
) (*Queue, error) {
	// AN EXTERNAL BROKER'S LINK IS METERED BY THE QUEUE, every connection
	// it dials counting into one meter, which the queue stops with itself;
	// a leaf's is its tunnel's, and a member crosses none ([LinkMeter]).
	var dialled *LinkMeter
	if embedded == nil {
		dialled = newLinkMeter()
	}
	q := &Queue{
		log:         logging.Get("queue.jetstream"),
		cfg:         cfg,
		contract:    contract,
		embedded:    embedded,
		ownsServer:  owns,
		link:        linkOf(embedded, dialled),
		attachments: map[attachKey][]*attachment{},
		holds:       map[attachKey]map[string]struct{}{},
		current:     map[attachKey]queue.Attachment{},
		streams:     map[string]struct{}{},
		retired:     map[*attachment]struct{}{},
		lost:        newConnectionLoss(),
	}

	// HELD TO THE CONTRACT BEFORE ANYTHING IS PROVISIONED: both dials
	// refuse a server that holds the connection to less than the largest
	// message this build sends, so that is a boot refused by name rather
	// than a node that serves and fails its first large write. See
	// carriesTheContract.
	//
	// THE ONE CONNECTION THAT SETTLES: every consumer this queue attaches
	// fetches and acknowledges over it, so its close for good is the one
	// [Queue.AcksLost] reports.
	var err error
	own := watched{loss: q.lost, settles: true}
	if embedded != nil {
		q.nc, err = embedded.connect(own, embedded.auth.engine)
	} else {
		q.nc, err = dial(cfg, own, dialled)
	}
	if err != nil {
		dialled.close()
		return nil, fmt.Errorf("connect nats: %w", err)
	}
	if q.js, err = cfg.API().Client(q.nc); err != nil {
		return nil, q.abandonOpen(fmt.Errorf("open jetstream: %w", err))
	}
	// A LEAF'S JETSTREAM IS ACROSS ITS LINK, which comes up after the
	// server reports ready and can take a round of retries against a
	// member still booting — and a create sent before it has anywhere to
	// go waits out its whole budget and then names the stream rather than
	// the link.
	if err := embedded.awaitLeafReady(ctx, q.js); err != nil {
		return nil, q.abandonOpen(err)
	}
	// A clustered member accepts connections long before its metadata
	// group has a leader, and creating a replicated stream against a
	// leaderless group BLOCKS rather than failing — so provisioning here
	// hangs with nothing to diagnose. Waited for at the point that
	// actually depends on it: doing it in StartServer instead would make
	// the first member of a fresh cluster wait for a quorum that cannot
	// exist until the peers it is blocking have started.
	if err := embedded.awaitClusterReady(ctx, q.js, q.cfg.Replicas); err != nil {
		return nil, q.abandonOpen(err)
	}
	q.readyAt = time.Now()
	if err := q.ensureStreams(ctx); err != nil {
		return nil, q.abandonOpen(err)
	}
	return q, nil
}

// mayStay asks [Config.MayStay].
func (q *Queue) mayStay(ctx context.Context) error {
	if q.cfg.MayStay == nil {
		return nil
	}
	return q.cfg.MayStay(ctx, q.js, q.embedded.heard)
}

// abandonOpen closes the connection of a queue whose open failed after the
// dial, and answers err as that open says it: carrying the cause where NATS had
// closed the connection for good under it ([connectionLoss.during]). The one
// way out once a connection exists, so no step can fail as a bare "connection
// closed" while the sentence naming why sits on a queue nobody will hold.
//
// The cause is read BEFORE the close, for [connectionLoss.settle]'s reason:
// after it the connection reads as closed whoever closed it.
func (q *Queue) abandonOpen(err error) error {
	err = q.lost.during(err)
	q.nc.Close()
	q.closeMeter()
	return err
}

// closeMeter stops the meter of the link this queue dialled itself — an
// external broker's — and leaves a leaf's, which is its tunnel's to stop.
func (q *Queue) closeMeter() {
	if q.embedded == nil {
		q.link.meter.close()
	}
}

// LinkMeter is what this queue's link to the fleet's broker carries each way,
// read at the link's sockets ([LinkMeter]): a leaf's link through its tunnel,
// and every connection this queue dials to an external broker. Nil on a
// member, whose connection crosses no link.
func (q *Queue) LinkMeter() *LinkMeter { return q.link.meter }

// LinkWindow is the ONE window of this queue's link to the fleet's broker
// ([jsapi.Window]): what the node's bulk transfers across it hold out at once,
// both ways together, whichever connection of the link they ride. The engine
// hands it to the object store. Nil on a member, whose connection crosses no
// link.
func (q *Queue) LinkWindow() *jsapi.Window { return q.link.window }

// Making is what a client makes its streams with, where not every node has to have it alike
// ([Config.Making]). One that is there stays as it is: what its copies and its age are is the fleet's to say
// ([Queue.SetStreamCopies], [Queue.SetStreamAge]).
type Making struct {
	Replicas       int
	EventRetention time.Duration
}

// ensureStreams provisions the engine's own streams, under ONE ceiling for
// the whole sequence and what is asked before it.
//
// The per-create budget bounds one create and this bounds the run of them,
// because without it the real worst case is the product rather than the term:
// each stream discovers a wedged cluster independently and spends its own
// budget doing so. [jsprovision.SequenceBudget] is that ceiling, and because
// WithTimeout only ever shortens, each create below still takes the lesser of
// its own budget and what is left of this one.
func (q *Queue) ensureStreams(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, q.provisioning().Sequence)
	defer cancel()

	if err := q.mayStay(ctx); err != nil {
		return err
	}
	if q.cfg.Making != nil {
		made, err := q.cfg.Making(ctx, q.js)
		if err != nil {
			return fmt.Errorf("what this node makes its streams with: %w", err)
		}
		q.cfg.Replicas, q.cfg.EventRetention = made.Replicas, made.EventRetention
	}
	for _, spec := range engineStreams(q.cfg.EventRetention) {
		if err := q.ensureStream(ctx, spec); err != nil {
			return err
		}
	}
	return nil
}

// createStream provisions a stream, waiting out a cluster that is still
// forming.
//
// RETRIED ON PLACEMENT ONLY. "No suitable peers" means the metadata group
// has not yet seen enough members to place a replicated stream: transient
// during cluster formation, and the one boot hazard left after
// awaitClusterReady, which answers only for THIS member's catch-up (a
// follower cannot observe the peer list). So the attempt is the signal.
//
// Every other error returns at once: a bad subject, a conflicting
// retention or an auth failure does not clear by waiting, and a retry would
// turn a config mistake into a thirty-second hang.
func (q *Queue) createStream(ctx context.Context, config jetstream.StreamConfig) error {
	return q.provisioning().Place(ctx, func(ctx context.Context) error {
		// CREATE, NOT CreateOrUpdate: CreateOrUpdate never returns
		// [jetstream.ErrStreamNameAlreadyInUse], it UPDATES, so the "a peer
		// won the race, read what it made" branch is unreachable and the
		// losers of a simultaneous boot each rewrite a configuration they
		// agree with; with three engines starting together the update never
		// returns and the boot fails naming a stream, not a cluster. It is
		// also the ownership rule [Queue.observeStream] states: a booting
		// node does not write a running stream's configuration.
		_, err := q.js.CreateStream(ctx, config)
		if jsprovision.OutOfCapacity(err) {
			// NAMED, because the broker's own words name no number: see
			// [ErrInsufficientStorage]. Named INSIDE the placement
			// retry rather than around it, so the refusal that is not
			// a placement failure still leaves at once.
			return fmt.Errorf("%w: %w", ErrInsufficientStorage, err)
		}
		return err
	}, func() {
		q.log.Info("jetstream_stream_awaiting_peers", "stream", config.Name,
			"replicas", config.Replicas,
			"detail", "the cluster has not yet seen enough members to place "+
				"this stream; retrying until the provisioning deadline")
	})
}

// provisioning is every duration this queue's provisioning calls wait on:
// the production timing for its topology — see [jsprovision] — across the link
// its connection crosses, where it crosses one ([jsapi.Across]), unless this
// package's own tests set [Queue.timing].
func (q *Queue) provisioning() jsprovision.Timing {
	if q.timing != (jsprovision.Timing{}) {
		return q.timing
	}
	timing := q.Clustered().Timing()
	if q.link.pace > 0 {
		timing = jsapi.Across(timing)
	}
	return timing.On(jsapi.Renewing(q.nc))
}

// Clustered is whether this queue's broker has peers, which is the fact every
// provisioning budget branches on.
//
// THE NAME IS WHAT DECIDES IT: [embeddedOptions] gates the whole cluster
// block on it, dropping the route port and peer list without it, so a
// predicate counting either would promise a clustered budget to a broker
// that never clusters. Tier A refuses that shape.
//
// A URL is the other half: somebody else's broker, whose metadata group is
// remote, so the local file-store solo budget does not fit. Read off the
// TOPOLOGY, not Replicas, which reports a single-replica clustered member
// as solo; see [jsprovision.Clustered].
func (q *Queue) Clustered() jsprovision.Clustered {
	return q.cfg.Clustered()
}

// Clustered is whether a broker built from this configuration provisions
// against a metadata group that is not simply its own — a cluster it is a
// member of, a remote one it dials, or the fleet a leaf reaches across its
// link, whose shape a leaf cannot see and must therefore budget for as the
// larger one.
func (c Config) Clustered() jsprovision.Clustered {
	return jsprovision.Clustered(c.URL != "" || c.ClusterName != "" || len(c.LeafURLs) > 0)
}

// API is the JetStream this configuration's clients address, as its node's
// process: the embedded fleet's own domain for every broker the engine starts,
// member and leaf alike, and an external cluster's account for one it dials.
// See [jsapi].
func (c Config) API() jsapi.API {
	api := jsapi.Embedded()
	if c.URL != "" {
		api = jsapi.Account()
	}
	return api.For(c.ServerName, c.Process)
}

// API is the JetStream this queue's clients address, which every other
// client built on the same broker must address too. See [Config.API].
func (q *Queue) API() jsapi.API { return q.cfg.API() }

// ensureStream provisions one stream, remembering that it did so. Streams
// are idempotent to create, but the round trip is not free and this runs on
// every publish to a derived namespace.
func (q *Queue) ensureStream(ctx context.Context, spec streamSpec) error {
	q.mu.Lock()
	_, known := q.streams[spec.name]
	q.mu.Unlock()
	if known {
		return nil
	}

	config := provisionedConfig(spec, q.storage(), q.cfg.Replicas, time.Now())
	// CREATE IF ABSENT, OBSERVE IF PRESENT. A running stream's configuration
	// has ONE writer and a booting node is not it: applying each node's own
	// spec at boot let N nodes write one shared configuration from N
	// possibly-different Tier A files, so a late node with a smaller ceiling
	// silently lowered one an operator had raised. The writer is removed,
	// not guarded; observeStream says what each difference does.
	//
	// The breadcrumb below is [jsprovision.WhenSlow]'s: the step is silent
	// until its budget expires. It runs on the BOOT's context so it spans
	// the read-back after a lost create; the deferred stop ends it.
	stop := jsprovision.WhenSlow(ctx, func(after time.Duration) {
		q.log.WarnContext(ctx, "jetstream_stream_slow", "stream", spec.name,
			"replicas", config.Replicas, "waited", after,
			"detail", "this stream is still being provisioned; on a fleet that "+
				"is a metadata group that has not settled, and the next line "+
				"from this node says whether it got past it")
	})
	defer stop()

	if err := q.createOrObserveStream(ctx, spec, config); err != nil {
		return err
	}

	q.mu.Lock()
	if q.streams == nil {
		q.streams = map[string]struct{}{}
	}
	q.streams[spec.name] = struct{}{}
	q.mu.Unlock()
	return nil
}

// storage is the class every stream this queue creates is stored in: memory on
// an embedded server given no store directory, which is what an in-memory
// server means, and the file store everywhere else.
//
// A LEAF IS "EVERYWHERE ELSE": it keeps no store because it keeps no streams,
// and a stream it is the first to use is created on the members it joined —
// which persist, because a member that serves leaves is refused without a
// store directory. Reading its own empty store directory as "memory" made it
// refuse every stream the members had already created.
func (q *Queue) storage() jetstream.StorageType { return storageFor(q.cfg) }

// storageFor is [Queue.storage] for a queue opened with cfg.
func storageFor(cfg Config) jetstream.StorageType {
	if cfg.StoreDir == "" && cfg.URL == "" && len(cfg.LeafURLs) == 0 {
		return jetstream.MemoryStorage
	}
	return jetstream.FileStorage
}

// provisionedConfig is spec as the queue provisions it: stored as storage,
// replicated replicas times (at least once), and stamped as created at at
// ([statelog.StampCreatedAt]).
func provisionedConfig(spec streamSpec, storage jetstream.StorageType, replicas int, at time.Time) jetstream.StreamConfig {
	config := jetstream.StreamConfig{
		Name:              spec.name,
		Subjects:          spec.subjects,
		Retention:         spec.retention,
		Storage:           storage,
		Replicas:          max(replicas, 1),
		MaxAge:            spec.maxAge,
		MaxMsgsPerSubject: int64(spec.maxPerSubject),
		MaxBytes:          spec.maxBytes,
		MaxMsgSize:        spec.maxMsgSize,
		Discard:           spec.discard,
		Duplicates:        spec.duplicates,
		DenyDelete:        spec.denyDelete,
		AllowRollup:       spec.allowRollup,
		AllowDirect:       spec.allowDirect,
		MirrorDirect:      spec.mirrorDirect,
		// THE STREAM'S IDENTITY, stamped by the create that makes it,
		// because the broker's own creation instant does not survive a
		// snapshot restore and this does — see [statelog.CreatedAtKey].
		// Minted ONCE for an ensure (at), so a create the placement retries
		// asks for the same stream each time; a peer racing with its own
		// stamp is the "name already in use" the ensure's read-back
		// answers, and whichever create won is the stream's identity.
		Metadata: statelog.StampCreatedAt(nil, at),
	}
	if spec.maxPerSubject == 0 {
		// The client spells "unlimited" as -1; a zero would be read as a
		// stream that retains nothing at all.
		config.MaxMsgsPerSubject = -1
	}
	if spec.maxBytes == 0 {
		config.MaxBytes = -1
	}
	if spec.maxMsgSize == 0 {
		config.MaxMsgSize = -1
	}
	if spec.heard {
		// The headers alone: a listener asks what is there, and a letter's
		// bytes would cross every link that has one.
		config.RePublish = &jetstream.RePublish{Source: ">", Destination: topics.HeardPrefix + ">", HeadersOnly: true}
	}
	return config
}

// EngineStreams is every stream a queue opened with cfg provisions as it
// opens ([Queue.ensureStreams]), each configured exactly as it provisions it
// and stamped as created at at: one declaration, so a broker a test stands up
// without the queue holds what a node's broker holds rather than a copy that
// drifts from it.
//
// THE WHOLE ACCOUNT, not one stream: a broker removes a deleted stream's
// files after its delete has answered, and then the account's stream
// directory with them when nothing else is in it, from under a create of the
// same name that has begun. An account holding only the stream a case
// deletes and makes again meets that race; one holding the engine's other
// streams, as every node's does, cannot (crewlet/crewlet#734).
func EngineStreams(cfg Config, at time.Time) []jetstream.StreamConfig {
	specs := engineStreams(cfg.EventRetention)
	configs := make([]jetstream.StreamConfig, 0, len(specs))
	for _, spec := range specs {
		configs = append(configs, provisionedConfig(spec, storageFor(cfg), cfg.Replicas, at))
	}
	return configs
}

// createOrObserveStream creates the stream when it is absent and COMPARES when
// it is present, writing nothing either way to a stream that already exists.
//
// The create races: two nodes booting together both create, and the loser
// gets "stream name already in use", which is the other node having won, so
// it falls through to the observe path's comparison.
//
// ctx IS THE BOOT'S and the per-create deadline is derived below rather than
// by the caller, because the read-back at the end runs precisely when that
// deadline has expired — see [jsprovision.Settle]. Handed the expired one it
// would ask once and give up, which is the retry being dead on the one path it
// was written for.
func (q *Queue) createOrObserveStream(
	ctx context.Context, spec streamSpec, config jetstream.StreamConfig,
) error {
	// THE LOOKUP AND THE CREATE GET SEPARATE DEADLINES: only one is a raft
	// round trip, and sharing one sized for the create let an unanswered
	// lookup spend the whole clustered budget, leaving none for the create
	// it informs. [jsprovision.LookupBudget] says why a metadata read is
	// sized by the server's own hold window. WithTimeout only shortens, so
	// a caller's tighter deadline still wins, which keeps the sequence
	// ceiling [Queue.ensureStreams] applies effective.
	lookupCtx, cancelLookup := context.WithTimeout(ctx, q.provisioning().Lookup)
	// A BREADCRUMB ON THE LOOKUP TOO: it is the FIRST call to reach the
	// metadata group, so a stalled member waits here, before the create's
	// own watcher could fire.
	stopLookup := jsprovision.WhenSlow(lookupCtx, func(after time.Duration) {
		q.log.WarnContext(ctx, "jetstream_stream_lookup_slow", "stream", spec.name,
			"waited", after,
			"detail", "still asking whether this stream already exists; on a "+
				"fleet that is a metadata group that has not settled, and the "+
				"create has not been attempted yet")
	})
	// THROUGH [jsprovision.ReadWith], so a request the group never answered
	// is re-issued inside the ceiling above, a second after it was sent (a
	// read is answered when processed or never, [jsprovision.ReadTerm]),
	// and is still listened for, since one behind a backlog answers late.
	set, err := jsapi.SettingsOf(lookupCtx, q.provisioning(), q.js, spec.name)
	stopLookup()
	cancelLookup()
	switch {
	case err == nil:
		return q.observeStream(spec, config, set)
	case errors.Is(err, jetstream.ErrStreamNotFound):
		// TOLD it is absent. Create it below.
	case jsprovision.Unanswered(ctx, err):
		// TOLD NOTHING, which is not the same fact and must not be
		// reported as one — see [jsprovision.Unanswered]. The create
		// below covers both things this lookup failed to say, so the
		// boot continues rather than failing on a question nobody
		// answered.
		q.log.WarnContext(ctx, "jetstream_stream_lookup_unanswered",
			"stream", spec.name, "error", err.Error(),
			"detail", "the broker did not say whether this stream exists, so "+
				"the create below decides it: absent and it is made, present "+
				"and it comes back as a peer's win and is compared")
	default:
		return fmt.Errorf("ensure stream %s: %w", spec.name, err)
	}

	createCtx, cancel := context.WithTimeout(ctx, q.provisioning().Budget)
	defer cancel()
	createErr := q.createStream(createCtx, config)
	if createErr == nil {
		return nil
	}
	if jsprovision.NoApplicableLimit(createErr) {
		// NO LIMIT APPLIES TO THIS STREAM AT ALL, which is a different
		// fact from "it does not fit" and has a different lever: the
		// account's limits are tiered and it carries none for the class
		// `stream.replicas` puts this node in, so the broker refuses
		// the create before comparing a byte and no smaller ceiling
		// would be accepted either. Asked BEFORE the general refusal
		// below, which it is one of, because it is the one worded
		// differently.
		return fmt.Errorf("ensure stream %s: %w%s", spec.name, createErr,
			jsprovision.NoApplicableLimitDetail(q.cfg.Replicas))
	}
	if jsprovision.Refused(createErr) {
		// NOTHING WAS PLACED: the broker refused this create on the request
		// alone (still unplaceable after the whole budget, a reservation
		// with no room, subjects another stream holds), for a reason no peer
		// creating the same stream can have produced; see
		// [jsprovision.Refused]. Read back, each spent the whole read-back
		// window asking after a stream nobody made, then reported the
		// refusal wrapped in a "not found" an operator reads as the cause,
		// on every publish to a subject whose derived stream overlapped.
		return fmt.Errorf("ensure stream %s: %w%s", spec.name, createErr, q.windowCause(spec, createErr))
	}
	// A PEER MAY HAVE WON THE RACE, in two shapes. The tidy one is
	// [jetstream.ErrStreamNameAlreadyInUse]. The other is a TIMEOUT, which
	// a fleet booting together actually produces: the server commits one
	// create and holds the other while the metadata group settles, past the
	// caller's deadline, though the stream exists. Reported as a failure,
	// that is a node refusing to boot because a peer beat it.
	//
	// So the question is re-asked: does the stream exist now? The winner's
	// create is visible here only on the next metadata update, so a single
	// lookup would report not-found and fail the boot. ON ctx, NOT
	// createCtx, which just expired; [jsprovision.SettleWith] owns this
	// read's own short window.
	set, err = jsapi.SettledSettings(ctx, q.provisioning(), q.js, spec.name)
	if err != nil {
		// THE CREATE'S ERROR IS WHAT IS REPORTED, with the read-back's
		// beside it: "no suitable peers" or "deadline exceeded" on the
		// create says what went wrong, and "not found" on the read
		// only says the create really did fail.
		return fmt.Errorf("ensure stream %s: %w (and it is not there: %w)",
			spec.name, createErr, err)
	}
	q.log.Info("jetstream_stream_created_by_peer", "stream", spec.name,
		"create_error", createErr.Error(),
		"detail", "this node's own create did not complete and the stream "+
			"exists, which is a peer having won the race; its configuration "+
			"is compared here exactly as one found on the first look would be")
	return q.observeStream(spec, config, set)
}

// windowCause is what a create refused as an invalid configuration most
// likely means, for a stream declaring a duplicate window on an operator's
// broker, and nothing otherwise.
//
// AN OPERATOR'S SERVER MAY CAP THE WINDOW: nats-server refuses a stream
// whose duplicate window is above its own `jetstream { limits {
// duplicate_window } }` (v2.15.2, checkStreamCfg), and the events and the
// dead letters declare fifteen minutes ([queue.DeadLetterWindow]). A
// LIKELY CAUSE, NEVER A CERTAINTY: every invalid configuration gets one
// code ([jsprovision.InvalidConfig]) and no client can read the server's
// limit, so the broker's error stays beside it. An embedded broker sets
// none.
func (q *Queue) windowCause(spec streamSpec, err error) string {
	if q.cfg.URL == "" || spec.duplicates <= 0 || !jsprovision.InvalidConfig(err) {
		return ""
	}
	return fmt.Sprintf("; %s declares a duplicate window of %v, and a server whose JetStream limits "+
		"cap the window below that refuses the stream as an invalid configuration, so the likely "+
		"cause is jetstream { limits { duplicate_window } } set below %v: raise it to %v or more, "+
		"or remove it, in the configuration of every server stream.url reaches",
		spec.name, spec.duplicates, spec.duplicates, spec.duplicates)
}

// observeStream compares a running stream against this node's spec and decides
// per FIELD CLASS what the difference means. It writes nothing.
//
// WHAT THE WHOLE FLEET HAS ONE VALUE OF IS NOT COMPARED, how many copies the
// stream is kept in and how long the company's events are: the fleet changes
// both while its nodes run (coord.FleetSettings), and one that starts meanwhile,
// or while the last copy waits for this very node, has nothing to refuse.
func (q *Queue) observeStream(
	spec streamSpec, want jetstream.StreamConfig, live jsapi.Settings,
) error {
	q.nameHolder(spec.name, live)
	got := live.Config
	if agesWithEvents(spec.name) {
		want.MaxAge = got.MaxAge
	}
	unsafe := safetyDifferences(want, got)
	if len(unsafe) > 0 {
		// REFUSES TO RUN. Every field here changes what a message on this
		// stream means, so a node that carried on would be publishing
		// durable records into a stream that drops them, replays them at
		// wall-clock speed, or lets any client delete them.
		return fmt.Errorf(
			"jetstream: the running stream %q does not match this node's "+
				"configuration on %d safety field(s): %s. Nothing here is "+
				"applied to a stream that already exists — one node writing "+
				"a shared stream's configuration at boot is how a ceiling an "+
				"operator raised gets silently lowered — so this is an "+
				"operator gesture: %s",
			spec.name, len(unsafe), strings.Join(unsafe, "; "), remedyFor(want, got))
	}

	// CAPACITY: reported, never applied.
	for _, d := range capacityDifferences(want, got) {
		q.log.Info("jetstream_stream_capacity_differs", "stream", spec.name,
			"difference", d,
			"detail", "reported rather than applied: a stream's ceiling is "+
				"changed by an operator gesture, not by whichever node booted "+
				"last")
	}
	return nil
}

// remedyFor is what makes a running stream match. The broker fixes at the create
// whether a stream is a work queue, so there no setting helps.
func remedyFor(want, got jetstream.StreamConfig) string {
	if (got.Retention == jetstream.WorkQueuePolicy) != (want.Retention == jetstream.WorkQueuePolicy) {
		return "the broker changes no stream to or from a work queue, so delete this one, " +
			"with every message it still holds, and let a node make it anew"
	}
	return "align the Tier A of every node, or change the stream's own configuration deliberately"
}

// safetyDifferences lists the safety-class fields on which a running stream
// differs from this node's spec, each rendered as "field: got X, want Y".
func safetyDifferences(want, got jetstream.StreamConfig) []string {
	var out []string
	add := func(field string, gotV, wantV any) {
		if fmt.Sprint(gotV) != fmt.Sprint(wantV) {
			out = append(out, fmt.Sprintf("%s: running %v, this node %v", field, gotV, wantV))
		}
	}
	add("subjects", got.Subjects, want.Subjects)
	add("retention", got.Retention, want.Retention)
	add("max_age", got.MaxAge, want.MaxAge)
	add("max_msgs_per_subject", got.MaxMsgsPerSubject, want.MaxMsgsPerSubject)
	add("discard", got.Discard, want.Discard)
	add("deny_delete", got.DenyDelete, want.DenyDelete)
	add("allow_rollup", got.AllowRollup, want.AllowRollup)
	add("allow_direct", got.AllowDirect, want.AllowDirect)
	add("mirror_direct", got.MirrorDirect, want.MirrorDirect)
	add("storage", got.Storage, want.Storage)
	add("republish", republished(got), republished(want))
	return out
}

// republished is what a stream says of what it stores, for a person to compare.
func republished(config jetstream.StreamConfig) string {
	if config.RePublish == nil {
		return "nothing"
	}
	what := "whole messages"
	if config.RePublish.HeadersOnly {
		what = "headers"
	}
	return fmt.Sprintf("%s from %s to %s", what, config.RePublish.Source, config.RePublish.Destination)
}

// capacityDifferences lists the capacity-class fields, which are reported.
func capacityDifferences(want, got jetstream.StreamConfig) []string {
	var out []string
	if got.MaxBytes != want.MaxBytes {
		out = append(out, fmt.Sprintf("max_bytes: running %d, this node %d",
			got.MaxBytes, want.MaxBytes))
	}
	if got.MaxMsgSize != want.MaxMsgSize {
		out = append(out, fmt.Sprintf("max_msg_size: running %d, this node %d",
			got.MaxMsgSize, want.MaxMsgSize))
	}
	if declared := declaredDuplicates(want); got.Duplicates != declared {
		out = append(out, fmt.Sprintf("duplicates: running %v, this node %v",
			got.Duplicates, declared))
	}
	return out
}

// declaredDuplicates is the window a stream created from want runs with: its
// own, or for none the server's default, which nats-server's checkStreamCfg
// holds to the stream's age. Read as 0, every stream that declares none was
// reported as differing on every open, burying a real difference.
//
// A server's own cap (`jetstream { limits { duplicate_window } }`) lowers the
// default too, but none below it boots: the events stream declares fifteen
// minutes and such a server refuses it ([Queue.windowCause]).
func declaredDuplicates(want jetstream.StreamConfig) time.Duration {
	if want.Duplicates != 0 {
		return want.Duplicates
	}
	if want.MaxAge != 0 && want.MaxAge < server.StreamDefaultDuplicatesWindow {
		return want.MaxAge
	}
	return server.StreamDefaultDuplicatesWindow
}

// EnsureDomainStream provisions the stream a statelog domain declares.
//
// The generic path, and it is deliberately not a new entry in engineStreams:
// a domain's stream arrives WITH the domain, so the engine's own stream table
// stays the list of streams the engine itself defines. It is also what lets a
// test stand up a throwaway log stream without touching that table.
func (q *Queue) EnsureDomainStream(ctx context.Context, spec DomainStream) error {
	// THE BROKER'S FIELD IS 32 BITS, and a negative is how it spells
	// unlimited — so a value past it would be sent as the one setting it
	// was never meant to be, the way a ceiling past int64 would.
	if spec.MaxMessageBytes < 0 || spec.MaxMessageBytes > math.MaxInt32 {
		return fmt.Errorf("jetstream: stream %s declares a largest message of %d "+
			"bytes, outside the 0..%d the broker's max_msg_size can carry",
			spec.Name, spec.MaxMessageBytes, math.MaxInt32)
	}
	return q.ensureStream(ctx, spec.spec())
}

// streamFor resolves the stream carrying a subject, provisioning it when the
// subject belongs to a namespace the engine does not itself define.
func (q *Queue) streamFor(ctx context.Context, subject string) (string, error) {
	// CHECKED HERE, at the one door every broker-touching verb goes through,
	// and BEFORE the stream cache. Otherwise a closed client surfaces "nats:
	// connection closed" from wherever the transport gave up, naming
	// neither this queue nor its lifecycle. Before the cache because
	// ensureStream remembers what it provisioned: a cached verb never
	// reached the transport, so whether a stopped queue refused depended on
	// what another caller had ensured earlier in the process.
	if q.isClosed() {
		return "", ErrClosed
	}
	spec, err := specForSubject(subject, q.cfg.EventRetention)
	if err != nil {
		return "", err
	}
	// MARKED HERE TOO, at the same door: a stream this process has not
	// provisioned yet costs a round trip before the verb's own, and a
	// broker that did not answer it is the same condition whichever of the
	// two it failed to answer.
	if err := q.ensureStream(ctx, spec); err != nil {
		return "", q.brokerFailed(ctx, err)
	}
	return spec.name, nil
}

// ackWait resolves the ack-timeout for this queue.
func (q *Queue) ackWait() time.Duration {
	if q.cfg.AckWait > 0 {
		return q.cfg.AckWait
	}
	return DefaultAckWait
}

// tooLarge names a message the connection refused as larger than the server
// takes, and the limit it came from.
//
// THE CONNECTION'S OWN max_payload, read off the server's INFO, and never the
// contract's [queue.MaxPayloadBytes]. The two agree on every connection this
// backend OPENS — the embedded broker is configured at exactly the contract's
// number and a connection held to less is refused ([carriesTheContract]) — but
// not after a reconnect to a server that says less, a cluster member
// configured apart or a server restarted with a smaller limit, and the client
// refuses against what the server it reached said. A refusal naming the
// contract there names a limit the payload is inside of, and sends whoever
// reads it looking for the wrong knob.
func tooLarge(nc *nats.Conn, verb, subject string, size int) string {
	return fmt.Sprintf("%s %s: %d bytes exceeds the %d-byte limit (the server's "+
		"max_payload)", verb, subject, size, nc.MaxPayload())
}

// Conn exposes this client's NATS connection, for subsystems that ride the
// same broker outside the queue contract (the KV coordination backend).
// The queue keeps ownership: closing it is Stop's job, not the caller's — and
// NATS closing it for good is [Queue.Lost]'s to report.
func (q *Queue) Conn() *nats.Conn { return q.nc }

// JetStream exposes this client's JetStream API, for subsystems that ride
// the same connection outside the queue contract.
//
// THE QUEUE'S OWN CLIENT rather than one a caller builds over [Queue.Conn],
// because the client is where the API is decided — the embedded fleet's
// domain or an external cluster's account, see [jsapi] — and a subsystem that
// built its own from the bare connection would have to decide it again.
func (q *Queue) JetStream() jetstream.JetStream { return q.js }

// DialOwned opens a SECOND connection to the same broker, which the caller
// owns and closes.
//
// Some subsystems close what they are given, like the snapshot DONOR when
// it stops; handed the queue's own, that takes the ENGINE's broker with it.
// Callers on the shared connection take [Queue.Conn] and must not close
// it; callers with their own lifetime take this and must.
//
// NATS can close it for good (see [connectionLoss]); noticing is the
// OWNER's, and [Queue.Lost] does not report it: the donor serves PEERS, so
// its loss costs the fleet one donor until it redials, never this node
// its seats. A loss that IS the node's is [Queue.DialWatched]'s.
func (q *Queue) DialOwned() (*nats.Conn, error) {
	return q.dialSecond(watched{})
}

// DialWatched opens a second connection to the same broker, which the caller
// owns and closes like [Queue.DialOwned]'s — and whose close for good this queue
// reports as its OWN loss ([Queue.Lost]).
//
// For a subsystem the node cannot run without, on its own connection: the
// coordination store on an embedded broker, which holds every lease this
// node renews. Dialled unwatched, its loss left the node consuming work
// while every renewal failed, reported by nothing.
//
// It does NOT close [Queue.AcksLost]: no delivery is settled over it. A
// failed start's owner closes it only AFTER asking [Queue.LostDuring],
// which reads a closed watched connection as one still awaiting its handler.
func (q *Queue) DialWatched() (*nats.Conn, error) {
	return q.dialSecond(watched{loss: q.lost})
}

// dialSecond is the one dial both of those take, apart only in whether a close
// for good is recorded.
func (q *Queue) dialSecond(at watched) (*nats.Conn, error) {
	if q.embedded != nil {
		return q.embedded.connect(at, q.embedded.auth.engine)
	}
	if q.cfg.URL == "" {
		return nil, fmt.Errorf("jetstream: this queue has no embedded server " +
			"and no URL, so a second connection cannot be opened")
	}
	return dial(q.cfg, at, q.link.meter)
}

// DialLeases opens the LEASE CONNECTION, which nothing but a node's holds ride
// (package doc, "A node's leases ride a link of their own"). The caller owns and
// closes it; its close for good is this queue's loss ([Queue.Lost]).
//
// On a leaf it is handed out once the LEASE LINK is up and the fleet's
// JetStream answers across it, within [clusterReadyTimeout], or refused naming
// the link and the key presented. On an external broker it is a second dial
// ([dialLeaseOptions]); on a member, an in-process connection.
func (q *Queue) DialLeases(ctx context.Context) (*nats.Conn, error) {
	if q.isClosed() {
		return nil, ErrClosed
	}
	at := watched{loss: q.lost}
	var nc *nats.Conn
	var err error
	switch {
	case q.embedded != nil:
		nc, err = q.embedded.connect(at, q.embedded.auth.leases)
	case q.cfg.URL != "":
		nc, err = dialLeases(q.cfg, at)
	default:
		return nil, errors.New("jetstream: this queue has no embedded server and no URL, " +
			"so a lease connection cannot be opened")
	}
	if err != nil {
		return nil, fmt.Errorf("jetstream: open the lease connection: %w", err)
	}
	js, err := q.cfg.API().Client(nc)
	if err == nil && q.embedded != nil && q.embedded.leaf {
		err = q.embedded.awaitLeaseLink(ctx, js)
	}
	if err != nil {
		at.untrack(nc)
		nc.Close()
		return nil, fmt.Errorf("jetstream: the lease connection: %w", err)
	}
	// PROBED AND MOVED where it crosses a link: a member cut off from its
	// peers still answers the link's pings, and a remote has no ping of its
	// own, so only an answer of the fleet's JetStream proves it (ADR-0173).
	var path *dataPath
	if move := q.leaseMove(nc); move != nil {
		//nolint:contextcheck // the probe outlives the dial, stopped by Stop
		path = startLeaseLink(q.leaseLinkTiming(js), func() error { return q.leaseHop(nc) },
			move, q.log, time.Now())
	}
	q.mu.Lock()
	prev, closed := q.leasePath, q.closed
	if !closed {
		q.leases, q.leasePath = nc, path
	}
	q.mu.Unlock()
	if closed {
		// Stopped while dialling: nothing would stop this probe.
		prev = path
	}
	if prev != nil {
		prev.stop()
	}
	if closed {
		at.untrack(nc)
		nc.Close()
		return nil, ErrClosed
	}
	return nc, nil
}

// leaseMove is how the lease link nc rides is moved off a member that answers
// nothing: on a leaf its link dropped, so its remote dials the next URL
// ([embeddedServer.relink]); on an external dial a reconnect, which moves to
// the next server in the pool. Nil on a member, whose lease connection
// crosses no link.
func (q *Queue) leaseMove(nc *nats.Conn) func() error {
	switch {
	case q.embedded == nil:
		return nc.ForceReconnect
	case q.embedded.leaf:
		return func() error { return q.embedded.relink(LeaseAccount) }
	}
	return nil
}

// leaseLinkTiming is the lease link's probe: the data path's period, bound and
// "not available" budget, asked over js, a client of the lease connection;
// its cap the bound, since nothing the lease link carries is bulk a probe's
// answer could queue behind. Production's in each field tests left unset.
func (q *Queue) leaseLinkTiming(js jetstream.JetStream) dataPathTiming {
	t := q.leaseTiming
	if t.every <= 0 {
		t.every = dataPathProbeEvery
	}
	if t.bound <= 0 {
		t.bound = dataPathBound
	}
	if t.notAvailable <= 0 {
		t.notAvailable = jsprovision.LookupBudget
	}
	if t.cap <= 0 {
		t.cap = t.bound
	}
	if t.probe == nil {
		t.probe = func(ctx context.Context) error {
			//metaterm:bound the lease link's probe: its silence past dataPathBound is what it measures
			_, err := js.AccountInfo(ctx)
			return err
		}
	}
	return t
}

// LeaseLink reports whether the lease connection [Queue.DialLeases] last
// handed out reaches the fleet's broker right now: it is connected and, on a
// leaf, its lease link is up; and where it crosses a link, the link's probe
// has not refused it (wrapping [ErrLeaseLinkUnproven]). No round trip.
func (q *Queue) LeaseLink() error {
	q.mu.Lock()
	nc, path, closed := q.leases, q.leasePath, q.closed
	q.mu.Unlock()
	switch {
	case closed:
		return ErrClosed
	case nc == nil:
		return errors.New("jetstream: this node has opened no lease connection")
	case path != nil:
		err := path.verdict(time.Now())
		path.report(err)
		return err
	}
	return q.leaseHop(nc)
}

// leaseHop is the lease connection's first hop: nc connected and, on a leaf,
// its lease link up.
func (q *Queue) leaseHop(nc *nats.Conn) error {
	if q.isClosed() {
		return ErrClosed
	}
	if status := nc.Status(); status != nats.CONNECTED {
		return fmt.Errorf("jetstream: this node's lease connection to the broker is %s",
			strings.ToLower(status.String()))
	}
	if q.embedded != nil && q.embedded.leaf && !q.embedded.linked(LeaseAccount) {
		return fmt.Errorf("jetstream: this leaf has no lease link (account %s) to any member "+
			"of the fleet, so no lease it holds can be renewed", LeaseAccount)
	}
	return nil
}

// Lost is closed once NATS has closed, FOR GOOD, this queue's own connection or
// a second one dialled through [Queue.DialWatched] or [Queue.DialLeases] — and
// [Queue.LostCause] then says which, why, and what to change.
//
// Never closed by this queue's own [Queue.Stop], nor by an owner closing what
// [Queue.DialWatched] gave it: see [connectionLoss] for why only a close the
// client made itself counts, and which closes those are.
//
// ON THIS BACKEND AND NOT THE CONTRACT. The memory twin holds no connection to
// lose, so [queue.EventQueue] has nothing to promise here; the engine asks
// whichever queue it runs on whether it has this method, as it asks for
// [Queue.Conn].
func (q *Queue) Lost() <-chan struct{} { return q.lost.done }

// LostCause is the sentence a node stops with once [Queue.Lost] is closed, and
// nil before.
func (q *Queue) LostCause() error { return q.lost.lostCause() }

// LostDuring is err, from a start that failed over this queue, carrying the
// [Queue.LostCause] beside it — and err unchanged where nothing was lost.
//
// For the step that fails BECAUSE a connection was closed for good: its own
// words say only that it is closed, while the sentence naming why and what
// to change is recorded here. It waits for that record where the client
// has closed a connection and its handler has not yet run
// ([connectionLoss.settle]), so ask it BEFORE the start's own cleanup
// closes this queue or a connection [Queue.DialWatched] handed out: one its
// owner closed reads as closed too, and no handler is coming for it.
//
// A STOPPED queue is answered from what is recorded, never waited on.
func (q *Queue) LostDuring(err error) error {
	if q.isClosed() {
		return q.lost.recorded(err)
	}
	return q.lost.during(err)
}

// AcksLost is closed once NATS has closed THIS QUEUE'S OWN connection for good:
// the one every delivery it made is acknowledged, nacked and deferred over.
//
// From then on no handler still running can have its outcome recorded, so
// the broker hands its work to a successor once the ack window elapses and
// the handler's work is done twice: a drain cancels it rather than wait.
//
// [Queue.Lost] is the wider fact: a second connection [Queue.DialWatched]
// opened closing for good closes Lost and NOT this, since deliveries never
// settle over it. Where the queue's own connection is the loss, this one
// closes FIRST, so a caller woken by Lost reads which loss it was. On this
// backend and not the contract, for [Queue.Lost]'s reason.
func (q *Queue) AcksLost() <-chan struct{} { return q.lost.acks }

// Link reports whether this client reaches the fleet's broker right now: nil
// while it does, and an error naming what is down while it does not.
//
// A MEMBER's broker is in this process and cannot drop; what it shares with
// the fleet is raft's concern, answered by the state log's health. A LEAF
// runs no JetStream: every stream, consumer and bucket it uses is a member's,
// across its leaf link, so a leaf whose link is down can neither receive nor
// publish while its own connection reads as healthy. A node that DIALLED an
// external cluster uses one client connection, unusable while it reconnects.
//
// So both are asked, neither a round trip: the client connection, and the
// leaf's DATA LINK by its account ([leafRemotes]).
func (q *Queue) Link() error {
	if q.isClosed() {
		return ErrClosed
	}
	if status := q.nc.Status(); status != nats.CONNECTED {
		return fmt.Errorf("jetstream: this node's connection to the broker is %s",
			strings.ToLower(status.String()))
	}
	if q.embedded != nil && q.embedded.leaf && !q.embedded.linked(server.DEFAULT_GLOBAL_ACCOUNT) {
		return errors.New("jetstream: this leaf has no link to any member of the " +
			"fleet, so every stream and bucket it uses is out of reach")
	}
	return nil
}

// Backend names this backend for operator display. Nothing may branch on it.
func (q *Queue) Backend() string {
	if q.embedded != nil {
		return "jetstream-embedded"
	}
	return "jetstream"
}

// Start satisfies the contract; streams and connection are established in
// Open, so there is nothing deferred to do here.
func (q *Queue) Start(context.Context) error { return nil }

// Publish sends an event, returning only once the broker has acknowledged
// it — with replicas configured, that acknowledgement is a quorum commit, so
// "published" means "survives losing this node".
func (q *Queue) Publish(ctx context.Context, topic string, ev *events.Event) error {
	if ev == nil {
		// Refused rather than encoded: json.Marshal writes a nil event as
		// `null`, which the broker stores and every consumer decodes into
		// an event with no id and no type.
		return errors.New("jetstream: publish a nil event")
	}
	if topic == "" {
		// An empty subject is what an unroutable handle produces. It must
		// not become a real subject nobody reads.
		return fmt.Errorf("%w: empty topic", ErrSubject)
	}
	if _, err := q.streamFor(ctx, topic); err != nil {
		return err
	}
	q.mu.Lock()
	closed := q.closed
	listeners := append([]queue.PublishListener(nil), q.listeners...)
	q.mu.Unlock()
	if closed {
		return ErrClosed
	}

	// THE ORIGIN AND THE INSTANT BEFORE THE BYTES, so the message every
	// consumer decodes and the event every listener is handed name the same
	// node and instant. See [queue.Options.Stamp].
	ev = q.contract.Stamp(ev)
	data, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("serialize event %s: %w", ev.Type, err)
	}
	// The contract's ceiling, before the transport's: the twin refuses exactly
	// these, so the two agree on an event the message id's header would take
	// past the transport ([queue.EventFits]).
	if err := queue.EventFits(topic, data); err != nil {
		return fmt.Errorf("publish %s: %w", ev.Type, err)
	}
	// THE LANE A MARKED EVENT TRAVELS, on the topic's own stream; every
	// listener below still hears the topic it was published to, because
	// the lane is how this backend keeps one subscription's order and not
	// a different destination.
	subject := queue.SubjectFor(topic, ev)
	// WAITED FOR AS LONG AS ITS BYTES TAKE TO CROSS, where its caller set no
	// deadline: the request term, and across a link the time the event takes
	// at the connection's pace, each time it is sent ([Queue.write]) — an
	// event may be the transport's whole eight mebibytes, about four minutes
	// at the slowest pace allowed, and held to the request term alone it
	// failed as an outage while the link was carrying it. For those minutes
	// everything the node sends behind it on the data link waits too; its
	// holds ride the lease link (ADR-0174).
	// Classified on the CALLER's context, for the keep's reason
	// ([Queue.KeepDeadLetter]).
	if _, err := q.write(ctx, publishMsg(subject, topic, ev, data)); err != nil {
		// TRANSLATED, not passed through. "Too large" is the one publish
		// failure a producer must not retry, and nats.ErrMaxPayload is
		// this backend's private word for it — a caller matching on that
		// would be branching on which backend is running, which the
		// contract forbids. Wrapped rather than replaced so the original
		// still reads in a log.
		if errors.Is(err, nats.ErrMaxPayload) {
			return fmt.Errorf("%s: %w: %w", tooLarge(q.nc, "publish", subject, len(data)),
				queue.ErrTooLarge, err)
		}
		// MARKED, for the contract's reason: a broker that did not
		// acknowledge — a connection reconnecting, a stream whose
		// leader did not answer — is a condition a caller retries,
		// and an unmarked one reads above this package as the node's
		// own fault. See [Queue.brokerFailed].
		return fmt.Errorf("publish %s: %w", subject, q.brokerFailed(ctx, err))
	}

	// Listeners run inline, and must: the event store's writer is one of
	// them, and it has to see the event as part of the
	// publish rather than racing a consumer. Their failures are logged and
	// never propagate — telemetry must not be able to fail a publish.
	for _, l := range listeners {
		q.callListener(ctx, l, topic, ev)
	}
	return nil
}

// publishMsg is the message a publish of ev, encoded as data, sends on subject:
// on an event topic, with the event's id as its message id, so `CREWLET_EVENTS`
// stores a producer's repeat of one sealed event once within its window
// ([queue.EventRepeatWindow]). Set on the message, never through a publish
// option, so the header is counted in what the write budgets ([carried]) and
// in the framing ([queue.EventFraming]).
func publishMsg(subject, topic string, ev *events.Event, data []byte) *nats.Msg {
	msg := &nats.Msg{Subject: subject, Data: data}
	if queue.RepeatsCollapse(topic, ev) {
		msg.Header = nats.Header{}
		msg.Header.Set(jetstream.MsgIDHeader, ev.ID.String())
	}
	return msg
}

func (q *Queue) callListener(ctx context.Context, l queue.PublishListener, topic string, ev *events.Event) {
	defer func() {
		if r := recover(); r != nil {
			queue.LogListenerPanic(q.log, topic, ev, r)
		}
	}()
	l(ctx, topic, ev)
}

// AddPublishListener registers a listener called inline on every publish.
func (q *Queue) AddPublishListener(l queue.PublishListener) {
	if l == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.listeners = append(q.listeners, l)
}

// EnsureSubscription creates the durable consumer with NO consumer attached,
// positioned at the earliest message.
//
// This is the operation a seat's mailbox is built on: an ordinary API call
// of about a millisecond, with no admin endpoint and no risk of stealing a
// live peer's traffic. What was published before it waits in the stream.
//
// A MAILBOX THAT EXISTS COSTS A LOOKUP AND NOTHING ELSE. A create is a
// metadata-Raft proposal whatever it finds, so N seats already provisioned
// cost N replicated writes to learn nothing, every boot and config apply;
// now N reads. Counted by [Queue.ConsumerProposals].
func (q *Queue) EnsureSubscription(ctx context.Context, topic, group string) (bool, error) {
	if group == "" {
		return false, fmt.Errorf("%w: empty group", ErrSubject)
	}
	stream, err := q.streamFor(ctx, topic)
	if err != nil {
		return false, err
	}
	made, err := q.ensureMailbox(ctx, stream, topic, consumerName(topic, group),
		subscriptionMetadata(topic, group))
	if err != nil {
		return made, otherGroups(err, topic, group)
	}
	if !queue.HasLane(topic) {
		return made, nil
	}
	// THE LANE WITH IT, on the same stream, so whoever attaches finds both. A
	// lane the broker already holds costs a lookup, as the topic's does.
	lane := queue.LaneOf(topic)
	laneMade, err := q.ensureMailbox(ctx, stream, lane, consumerName(lane, group),
		laneMetadata(topic, group))
	return made || laneMade, otherGroups(err, topic, group)
}

// otherGroups names the reason of a create that a mailbox's stream refused because
// its topic has a group already: the server only says a consumer is not unique.
func otherGroups(err error, topic, group string) error {
	var refused *jetstream.APIError
	if !errors.As(err, &refused) ||
		refused.ErrorCode != jetstream.ErrorCode(server.JSConsumerWQConsumerNotUniqueErr) {
		return err
	}
	return fmt.Errorf("%w: %w", queue.SecondGroup(topic, group), err)
}

// ensureMailbox looks up one durable consumer and creates it if the broker
// does not say it holds it: the topic's own for every subscription, and the
// priority lane's beside it on a laned topic ([queue.HasLane]). It reports
// whether this call provisioned it.
func (q *Queue) ensureMailbox(ctx context.Context, stream, filter, name string,
	meta map[string]string) (bool, error) {

	// Reporting whether THIS call created it is part of the contract, so
	// look first rather than infer from an upsert. The lookup also DECIDES
	// the call: a consumer the broker says it holds is returned unproposed.
	//
	// ITS OWN DEADLINE, a LOOKUP's not a create's ([jsprovision.LookupBudget]):
	// an engine boot's context has none, so nats.go's five-second default
	// applied and a clustered lookup expired before the create it precedes.
	// The budget was never the whole fix: [context.DeadlineExceeded] is not
	// [jetstream.ErrConsumerNotFound], so a longer deadline only delayed the
	// same boot failure. What removes it is reading an unanswered lookup as
	// the third value it is and falling through to the create below.
	lookupCtx, cancelLookup := context.WithTimeout(ctx, q.provisioning().Lookup)
	defer cancelLookup()
	// AND ITS BREADCRUMB: this is the FIRST call to reach the metadata
	// group on this path, so a stalled member waits here, silent, before
	// the create's own watcher could fire.
	stopLookup := jsprovision.WhenSlow(lookupCtx, func(after time.Duration) {
		q.log.WarnContext(ctx, "jetstream_consumer_lookup_slow", "stream", stream,
			"consumer", name, "waited", after,
			"detail", "still asking whether this mailbox already exists; on a "+
				"fleet that is a metadata group that has not settled, and the "+
				"create has not been attempted yet")
	})
	_, getErr := jsprovision.ReadWith(lookupCtx, q.provisioning(),
		func(ctx context.Context) (jetstream.Consumer, error) {
			return q.js.Consumer(ctx, stream, name)
		}, nil)
	stopLookup()
	// THE THREE ANSWERS, and only the FIRST ends the call here. A create is
	// a metadata-Raft PROPOSAL whatever it finds, so one for a mailbox the
	// broker just said it holds spends a replicated write per seat on every
	// boot and config apply (docs/concepts/scaling.md has the numbers).
	//
	// WHY ONLY THE POSITIVE ARM: "told it is not there" and "did not
	// answer" are different facts, and returning on the second would be the
	// most expensive bug this file can carry. A durable subscription IS a
	// seat's mailbox, so skipping the create for want of an answer would
	// drop that seat's mail silently. Both arms fall through to the create.
	switch {
	case getErr == nil:
		// TOLD IT IS THERE. Nothing to create, nothing to report: the
		// bool means "this call found it absent AND then provisioned
		// it", which this call did not.
		return false, nil
	case errors.Is(getErr, jetstream.ErrConsumerNotFound):
		// Told it is NOT there. The create below makes it.
	case jsprovision.Unanswered(ctx, getErr):
		q.log.WarnContext(ctx, "jetstream_consumer_lookup_unanswered",
			"stream", stream, "consumer", name, "error", getErr.Error(),
			"detail", "the broker did not say whether this mailbox exists, so "+
				"the create below decides it rather than the boot failing on "+
				"a question nobody answered")
	default:
		return false, fmt.Errorf("inspect consumer %s: %w", name, q.brokerFailed(ctx, getErr))
	}

	_, won, err := q.ensureDurableConsumer(ctx, stream, jetstream.ConsumerConfig{
		Durable:       name,
		FilterSubject: filter,
		// The pair, verbatim. The durable name cannot carry it (it is a
		// lossy rewrite plus a digest), and ListSubscriptions has to hand
		// back exactly what the caller created. Carried on the CREATE.
		Metadata:  meta,
		AckPolicy: jetstream.AckExplicitPolicy,
		// Earliest, always. A consumer created at "latest" exists and
		// still discards everything published before its first
		// consumer — which is the whole failure this call prevents.
		DeliverPolicy: jetstream.DeliverAllPolicy,
		AckWait:       q.ackWait(),
		// THE BROKER'S BACKSTOP, past the budget the consume loop
		// retires a message at, so a keep that failed there is made
		// again ([keepRetries]).
		MaxDeliver: backstopFor(q.cfg),
	})
	if err != nil {
		return false, fmt.Errorf("ensure consumer %s: %w", name, q.brokerFailed(ctx, err))
	}
	// WON IS THE WHOLE ANSWER: reaching here means the lookup said "not
	// there" or nothing, so "this node did not already see it" is true by
	// construction. What only the create can answer is whether THIS node's
	// create put the consumer there; without it, a consumer recovered by the
	// read-back was reported as created by this call, and every member of a
	// fleet booting together claimed every mailbox.
	//
	// One ambiguity is the broker's: a create matching an existing consumer
	// exactly returns it with no error, indistinguishable from making it.
	// Nothing in the engine branches on this bool.
	return won, nil
}

// ensureDurableConsumer creates a durable consumer, tolerating a PEER having
// created the same one at the same moment.
//
// A durable consumer is named, and every node of a fleet ensures the SAME
// names at boot (a seat's mailbox, the notification feed, a change feed),
// so N members issue one call for one name and the server commits one
// while holding the rest, past the caller's deadline. The consumer is
// there; a loser reporting failure would refuse to boot because a peer beat
// it. An ephemeral consumer is nobody else's and does not come here.
//
// The timeout is re-asked by a read-back (does it exist now), on its OWN
// context, because the caller's may be the deadline that just expired.
func (q *Queue) ensureDurableConsumer(ctx context.Context, stream string,
	cfg jetstream.ConsumerConfig) (jetstream.Consumer, bool, error) {

	if cfg.Durable == "" {
		return nil, false, fmt.Errorf("jetstream: ensureDurableConsumer on %s was "+
			"given no durable name — an ephemeral consumer is this caller's "+
			"alone and races nobody, so it does not belong here", stream)
	}
	// ITS OWN DEADLINE, for the reason createOrObserveStream gives — and
	// this call needed it more, not less. A durable consumer is a
	// replicated object on the same metadata group, but nothing here set a
	// budget, so the caller's context reached nats.go with no deadline of
	// its own (an engine boot's has none) and the client's FIVE-SECOND
	// default applied. That is shorter than the clustered budget by a
	// factor of twenty-four, and shorter than [jsprovision.SlowAfter] — so
	// the breadcrumb below could never fire and the retry window it
	// describes did not exist.
	//
	// NOT SHADOWING ctx, because the read-back at the end runs when THIS
	// deadline has expired and must not inherit it.
	createCtx, cancel := context.WithTimeout(ctx, q.provisioning().Budget)
	defer cancel()

	// THE SAME BREADCRUMB the stream and bucket creates carry, and this
	// call needs it for the same reason: a durable consumer is a replicated
	// object too, and `open consumer …: context deadline exceeded` on a
	// silent member is one of the shapes a clustered boot failed in.
	stop := jsprovision.WhenSlow(createCtx, func(after time.Duration) {
		q.log.WarnContext(ctx, "jetstream_consumer_slow", "stream", stream,
			"consumer", cfg.Durable, "waited", after,
			"detail", "this durable consumer is still being created; on a fleet "+
				"that is a metadata group that has not settled")
	})
	var cons jetstream.Consumer
	// WAITED OUT, like the stream and bucket creates. A durable consumer
	// on a replicated stream is placed by the same metadata group at the
	// same moment of the same boot, so "no suitable peers" is exactly as
	// transient here — and without the retry the clustered budget above
	// bought this call nothing, because the one condition it exists to
	// wait out was the one condition this create did not wait on.
	createErr := q.provisioning().Place(createCtx, func(ctx context.Context) error {
		q.noteConsumerProposal()
		var e error
		cons, e = q.js.CreateConsumer(ctx, stream, cfg)
		return e
	}, func() {
		q.log.Info("jetstream_consumer_awaiting_peers", "stream", stream,
			"consumer", cfg.Durable,
			"detail", "the cluster has not yet seen enough members to place "+
				"this consumer; retrying until the provisioning deadline")
	})
	stop()
	if createErr == nil {
		return cons, true, nil
	}
	if jsprovision.NoApplicableLimit(createErr) {
		// NO LIMIT APPLIES TO THIS CONSUMER EITHER. A consumer is
		// resolved through the same table as a stream
		// (server/consumer.go, acc.selectLimits), so an account with no
		// tier for this node's class refuses one for the same reason —
		// and unclassified it came back as a consumer that is "not
		// there", which is the one reading that sends an operator
		// looking for a seat's mailbox instead of at the account.
		return nil, false, fmt.Errorf("%w%s", createErr,
			jsprovision.NoApplicableLimitDetail(q.cfg.Replicas))
	}
	if jsprovision.Refused(createErr) {
		// NOTHING WAS PLACED and no peer's race explains the answer —
		// still unplaceable after the whole budget, or refused on the
		// request alone — so there is nothing to read back: the same
		// gate the stream create takes, through the one predicate
		// [jsprovision.Refused] for every create site.
		return nil, false, fmt.Errorf("%w%s", createErr, jsprovision.ConsumerRefusal(stream, createErr))
	}
	// RE-ASKED, like the stream and bucket read-backs: a peer's create is
	// visible to this member only on its next metadata update, so one
	// lookup answers at an arbitrary instant inside that window and fails
	// a boot over a consumer that exists. ON ctx AND NOT createCtx, for
	// the reason [jsprovision.SettleWith] gives: createCtx may be the
	// deadline that just expired.
	cons, err := jsprovision.SettleWith(ctx, q.provisioning(),
		func(ctx context.Context) (jetstream.Consumer, error) {
			return q.js.Consumer(ctx, stream, cfg.Durable)
		})
	if err != nil {
		return nil, false, fmt.Errorf("%w (and it is not there: %w)", createErr, err)
	}
	// FOUND, NOT MADE — somebody else's create is what put it there.
	return cons, false, nil
}

// deleteConsumer deletes a durable consumer as a metadata write is asked
// ([jsprovision.Timing.Write]): a second ask of one already applied is answered
// not found, which every caller reads as gone.
func (q *Queue) deleteConsumer(ctx context.Context, stream, name string) error {
	return q.provisioning().Write(ctx, func(ctx context.Context) error {
		return q.js.DeleteConsumer(ctx, stream, name)
	}, nil)
}

// DeleteSubscription destroys the durable consumer and the mail its topic holds.
//
// Deliberately does not require a local attachment: decommissioning a role
// must not depend on which node happened to be running the seat.
//
// THE MAIL AFTER BOTH CONSUMERS, and where it finds none too: a delete that
// stopped half way is finished by its retry, and one of a topic that never had
// a reader takes the mail that waits there for one ([Queue.discardMail]).
func (q *Queue) DeleteSubscription(ctx context.Context, topic, group string, end queue.MailEnd) (bool, error) {
	if _, err := q.Detach(ctx, topic, group); err != nil {
		return false, err
	}
	stream, err := q.streamFor(ctx, topic)
	if err != nil {
		return false, err
	}
	// THE LANE FIRST, so a delete the broker refuses part way leaves the
	// topic's consumer standing, which a listing still finds and a retry
	// finishes; the other order would leave a lane no listing names.
	if queue.HasLane(topic) {
		laneErr := q.deleteConsumer(ctx, stream, consumerName(queue.LaneOf(topic), group))
		if laneErr != nil && !errors.Is(laneErr, jetstream.ErrConsumerNotFound) {
			return false, fmt.Errorf("delete the priority lane of %s/%s: %w", topic, group,
				q.brokerFailed(ctx, laneErr))
		}
	}
	err = q.deleteConsumer(ctx, stream, consumerName(topic, group))
	if err == nil || errors.Is(err, jetstream.ErrConsumerNotFound) {
		q.dropPulls(stream, consumerName(topic, group), consumerName(queue.LaneOf(topic), group))
	}
	if err != nil && !errors.Is(err, jetstream.ErrConsumerNotFound) {
		return false, fmt.Errorf("delete consumer for %s/%s: %w", topic, group,
			q.brokerFailed(ctx, err))
	}
	// Deleting an absent subscription is success, not an error: the caller's
	// intent is "this must not exist", and it does not.
	was := err == nil
	if !topics.IsMailbox(topic) {
		return was, nil
	}
	if !was {
		// ONLY WHERE THE NAMED GROUP WASN'T THERE: a mailbox has one group, so
		// beside one that was, there is no other to ask for.
		if err := q.readByNoOther(ctx, topic, group); err != nil {
			return false, err
		}
	}
	if err := q.discardMail(ctx, stream, topic, end); err != nil {
		return was, fmt.Errorf("discard the mail on %s: %w", topic, q.brokerFailed(ctx, err))
	}
	return was, nil
}

// readByNoOther refuses where a group other than the one named reads the mailbox topic
// ([queue.AnothersMailbox]).
func (q *Queue) readByNoOther(ctx context.Context, topic, group string) error {
	subs, err := q.ListSubscriptions(ctx, topic)
	if err != nil {
		return fmt.Errorf("ask who reads %s before its mail is discarded: %w", topic, err)
	}
	for _, sub := range subs {
		if sub.Group != group {
			return queue.AnothersMailbox(topic, group, sub.Group)
		}
	}
	return nil
}

// MailEnd is the sequence the next message of the topic's stream gets
// ([queue.EventQueue.MailEnd]). A topic's lane is in the same stream, so one
// sequence is the end of both.
func (q *Queue) MailEnd(ctx context.Context, topic string) (queue.MailEnd, error) {
	stream, err := q.streamFor(ctx, topic)
	if err != nil {
		return 0, err
	}
	leader, err := jsapi.NewLeader(q.js, stream)
	if err != nil {
		return 0, err
	}
	_, last, err := leader.SubjectCount(ctx, topic)
	if err != nil {
		return 0, fmt.Errorf("read where the mail on %s ends: %w", topic, q.brokerFailed(ctx, err))
	}
	return queue.MailEnd(last + 1), nil
}

// discardMail removes what stream holds on topic and its lane before end, or before
// the end it finds where that is zero. NEVER WITHOUT ONE: a purge that is asked again,
// its answer lost, would take a letter that came since.
func (q *Queue) discardMail(ctx context.Context, stream, topic string, end queue.MailEnd) error {
	if end == 0 {
		now, err := q.MailEnd(ctx, topic)
		if err != nil {
			return err
		}
		end = now
	}
	leader, err := jsapi.NewLeader(q.js, stream)
	if err != nil {
		return err
	}
	boxes := []string{topic}
	if queue.HasLane(topic) {
		boxes = append(boxes, queue.LaneOf(topic))
	}
	for _, box := range boxes {
		if _, err := leader.Purge(ctx, q.provisioning(), box, uint64(end)); err != nil {
			return err
		}
	}
	return nil
}

// Consumer metadata keys recording the pair a durable consumer was created for.
// Namespaced so they cannot collide with a key an operator or a tool adds.
const (
	metaTopic = "crewlet.topic"
	metaGroup = "crewlet.group"

	// metaLaneOf marks a consumer as the priority lane of the topic it
	// names ([queue.LaneOf]), so a listing reads it as part of that topic's
	// subscription rather than as a subscription of its own.
	metaLaneOf = "crewlet.lane_of"
)

func subscriptionMetadata(topic, group string) map[string]string {
	return map[string]string{metaTopic: topic, metaGroup: group}
}

// laneMetadata is what a priority lane's consumer records: the lane's own
// pair, which derives its durable name, and the topic it is the lane of.
func laneMetadata(topic, group string) map[string]string {
	return map[string]string{metaTopic: queue.LaneOf(topic), metaGroup: group, metaLaneOf: topic}
}

// subscriptionStreams names the streams the engine itself defines, taken from
// the one topology that declares them so a stream added there is listed here
// without a second edit.
var subscriptionStreams = sync.OnceValue(func() map[string]struct{} {
	specs := engineStreams(0)
	names := make(map[string]struct{}, len(specs))
	for _, spec := range specs {
		names[spec.name] = struct{}{}
	}
	return names
})

// carriesSubscriptions reports whether a stream on this broker is a SUBJECT
// SPACE, which is the only kind of stream a subscription can exist on.
//
// The engine's own streams plus every namespace stream provisioned on demand,
// and deliberately not the plain CREWLET_ prefix they share. A state-log
// stream is named under that prefix too and its readers are durable consumers,
// but they are an applier's cursor rather than a mailbox: listed, each would be
// a consumer no (topic, group) addresses, so every sweep would warn about a
// live subsystem and offer an operator its deletion. Coordination buckets are
// out either way, since a KV bucket's stream is named KV_.
func carriesSubscriptions(stream string) bool {
	if strings.HasPrefix(stream, derivedPrefix) {
		return true
	}
	_, ok := subscriptionStreams()[stream]
	return ok
}

// ListMail reports every mailbox topic that holds a letter
// ([queue.EventQueue.ListMail]), from each mailboxes' stream's leader.
func (q *Queue) ListMail(ctx context.Context, topicPattern string) ([]string, error) {
	if q.isClosed() {
		return nil, ErrClosed
	}
	if topicPattern == "" {
		return nil, fmt.Errorf("%w: a listing of the mail needs a topic pattern; pass \">\" for "+
			"every mailbox", ErrSubject)
	}
	meta, err := jsapi.NewMeta(q.js)
	if err != nil {
		return nil, err
	}
	var streams []string
	if err := meta.StreamNames(ctx, func(name string) error {
		if carriesMail(name) {
			streams = append(streams, name)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("list streams: %w", q.brokerFailed(ctx, err))
	}
	holding := map[string]bool{}
	for _, name := range streams {
		leader, err := q.mailLeader(name, queue.MaxInboundBytes)
		if err != nil {
			return nil, err
		}
		// EVERY SUBJECT OF THE STREAM, matched here: a pattern that names an
		// inbox alone would not have the broker name its lane.
		err = leader.Subjects(ctx, ">", func(page map[string]uint64) error {
			for subject := range page {
				if topic := queue.TopicOf(subject); topics.Match(topicPattern, topic) {
					holding[topic] = true
				}
			}
			return nil
		})
		if errors.Is(err, jsapi.ErrNoStream) {
			// Deleted between the two listings; it holds nothing now.
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("list the mail of stream %s: %w", name, q.brokerFailed(ctx, err))
		}
	}
	return slices.Sorted(maps.Keys(holding)), nil
}

// carriesMail reports whether a stream by this name holds mailboxes: the engine's
// own three, and every one made on demand ([specForSubject]).
func carriesMail(name string) bool {
	return name == streamAgent || name == streamNotifications || name == streamCustody ||
		strings.HasPrefix(name, derivedPrefix)
}

// ListSubscriptions reports every durable consumer on this backend's streams
// whose topic matches topicPattern, as the pair it was created for.
//
// EVERY SUBJECT STREAM, ENUMERATED, as the backup does: a namespace stream
// exists only once something published to it, and a pattern spans several.
// An ephemeral consumer is skipped; a durable one is listed under the pair
// its metadata records (see pairOf), and one without is logged and left out.
//
// EVERY PAGE IS ITS OWN READ ([jsapi.Meta] holds the re-ask terms): only
// the metadata leader answers, so a consumer it could not answer about
// fails the listing, and a mailbox is never judged absent because its
// leader was slow ([jsapi.UnreadError]).
func (q *Queue) ListSubscriptions(ctx context.Context, topicPattern string) ([]queue.Subscription, error) {
	if q.isClosed() {
		return nil, ErrClosed
	}
	if topicPattern == "" {
		return nil, fmt.Errorf("%w: a subscription listing needs a topic pattern; pass \">\" for "+
			"every subscription", ErrSubject)
	}
	meta, err := jsapi.NewMeta(q.js)
	if err != nil {
		return nil, err
	}
	var streams []string
	if err := meta.StreamNames(ctx, func(name string) error {
		if carriesSubscriptions(name) {
			streams = append(streams, name)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("list streams: %w", q.brokerFailed(ctx, err))
	}

	var out []queue.Subscription
	// lanes is every priority lane the broker holds, by the pair of the
	// subscription it belongs to, so a laned subscription whose lane is
	// missing can be listed as Partial once every consumer has been read.
	lanes := map[queue.Subscription]bool{}
	for _, name := range streams {
		err := meta.Consumers(ctx, name, func(c jsapi.Consumer) error {
			if c.Info == nil {
				q.log.WarnContext(ctx, "jetstream_subscription_offline", "stream", name,
					"consumer", c.Name, "reason", c.Offline,
					"detail", "the broker holds this consumer offline and answers it with no "+
						"configuration, so it names no subscription pair and is left out of the "+
						"subscription listing; a server that supports what it was made with "+
						"runs it again")
				return nil
			}
			if of, ok := laneOf(c.Info); ok {
				lanes[of] = true
				return nil
			}
			sub, ok := q.subscriptionOf(ctx, name, c.Info)
			if ok && topics.Match(topicPattern, sub.Topic) {
				out = append(out, sub)
			}
			return nil
		})
		if errors.Is(err, jsapi.ErrNoStream) {
			// Deleted between the two listings; it holds nothing now.
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("list consumers of stream %s: %w", name,
				q.brokerFailed(ctx, err))
		}
	}
	for i, sub := range out {
		out[i].Partial = queue.HasLane(sub.Topic) && !lanes[sub]
	}
	slices.SortFunc(out, func(a, b queue.Subscription) int {
		if c := strings.Compare(a.Topic, b.Topic); c != 0 {
			return c
		}
		return strings.Compare(a.Group, b.Group)
	})
	return out, nil
}

// MissingSubscriptions reports which of pairs have no durable consumer, or none
// for their priority lane, by the NAMES alone that the metadata leader holds
// ([jsapi.Meta.ConsumerNames]): a name carries its pair's digest ([consumerName]).
//
// NEVER BY THE INFOS, which [Queue.ListSubscriptions] reads: each is asked of the
// consumer's own leader, so a stream that lost its majority left the whole question
// open, and a lookup per pair then waited out an election each. A stream that is not
// there holds no consumer, so every pair on it is missing; this makes none.
func (q *Queue) MissingSubscriptions(ctx context.Context, pairs []queue.Subscription) ([]queue.Subscription, error) {
	if q.isClosed() {
		return nil, ErrClosed
	}
	meta, err := jsapi.NewMeta(q.js)
	if err != nil {
		return nil, err
	}
	held := map[string]map[string]struct{}{}
	var missing []queue.Subscription
	for _, pair := range pairs {
		spec, err := specForSubject(pair.Topic, q.cfg.EventRetention)
		if err != nil {
			return nil, err
		}
		names, asked := held[spec.name]
		if !asked {
			names = map[string]struct{}{}
			err := meta.ConsumerNames(ctx, spec.name, func(name string) error {
				names[name] = struct{}{}
				return nil
			})
			if err != nil && !errors.Is(err, jsapi.ErrNoStream) {
				return nil, fmt.Errorf("list the consumers' names of stream %s: %w", spec.name,
					q.brokerFailed(ctx, err))
			}
			held[spec.name] = names
		}
		_, whole := names[consumerName(pair.Topic, pair.Group)]
		if whole && queue.HasLane(pair.Topic) {
			_, whole = names[consumerName(queue.LaneOf(pair.Topic), pair.Group)]
		}
		if !whole {
			missing = append(missing, pair)
		}
	}
	return missing, nil
}

// laneOf reports the subscription a consumer is the priority lane of, and
// false for any consumer that is not one.
//
// PROVEN THE WAY A PAIR IS ([pairOf]): the lane's own pair must derive the
// consumer's durable name, and that pair must be the lane of the topic the
// metadata names. Metadata that fails either check proves nothing, and the
// consumer falls through to the ordinary reading, which reports it.
func laneOf(info *jetstream.ConsumerInfo) (queue.Subscription, bool) {
	if info == nil || info.Config.Durable == "" {
		return queue.Subscription{}, false
	}
	meta := info.Config.Metadata
	topic, lane, group := meta[metaLaneOf], meta[metaTopic], meta[metaGroup]
	if topic == "" || group == "" || lane != queue.LaneOf(topic) ||
		consumerName(lane, group) != info.Config.Durable {
		return queue.Subscription{}, false
	}
	return queue.Subscription{Topic: topic, Group: group}, true
}

// subscriptionOf reads the pair a consumer was created for, reporting false for
// a consumer that is not a durable subscription or whose pair cannot be known,
// and logging the second.
func (q *Queue) subscriptionOf(ctx context.Context, stream string, info *jetstream.ConsumerInfo) (queue.Subscription, bool) {
	sub, verdict := pairOf(info)
	if verdict == pairUnprovable {
		q.log.WarnContext(ctx, "jetstream_subscription_unnamed", "stream", stream,
			"consumer", info.Config.Durable, "filter_subject", info.Config.FilterSubject,
			"detail", "a durable consumer names no subscription pair that addresses it, so it is "+
				"left out of the subscription listing; if nothing uses it, delete it with the "+
				"nats CLI")
	}
	return sub, verdict == pairListed
}

// pairVerdict is what a consumer's config says about the subscription it is.
type pairVerdict int

const (
	// pairListed is a durable subscription whose pair is proven.
	pairListed pairVerdict = iota
	// pairNotSubscription is a consumer that is no subscription at all: an
	// ephemeral stream subscription, a copy's read or a replay. Skipped silently,
	// because every dashboard socket holds one and each is working as
	// designed.
	pairNotSubscription
	// pairUnprovable is a durable consumer whose pair nothing proves.
	pairUnprovable
)

// pairOf reads the pair a consumer was created for.
//
// A PAIR IS LISTED ONLY WHEN IT ADDRESSES THIS CONSUMER: the durable name the
// pair derives (consumerName) must be this consumer's own, because the caller
// acts on the pair rather than on the consumer: a retirement sweep deletes
// consumerName(topic, group), so metadata naming any other pair (edited by a
// tool, or copied onto another consumer) would send it to delete a
// subscription it never looked at while this one kept its mail. Metadata that
// fails the check, or is missing, proves nothing.
func pairOf(info *jetstream.ConsumerInfo) (queue.Subscription, pairVerdict) {
	if info == nil || info.Config.Durable == "" {
		return queue.Subscription{}, pairNotSubscription
	}
	if topic, group := info.Config.Metadata[metaTopic], info.Config.Metadata[metaGroup]; topic != "" && group != "" &&
		consumerName(topic, group) == info.Config.Durable {
		return queue.Subscription{Topic: topic, Group: group}, pairListed
	}
	return queue.Subscription{}, pairUnprovable
}

// noteConsumerProposal records one consumer create or update about to be
// sent. Counted BEFORE the call and per ATTEMPT, because a proposal the
// metadata group refuses, or never answers, cost the group exactly as much as
// one it committed — and a retry loop that sent five is what this number
// exists to make visible.
func (q *Queue) noteConsumerProposal() { q.consumerProposals.Add(1) }

// ConsumerProposals reports how many consumer creates and updates THIS client
// has asked the broker for since it was opened.
//
// Each goes through the metadata Raft group, so a node issuing one per seat
// on every apply replicates a decision the cluster already took. It counts
// attempts, including creates that turned out to be no-ops, because both
// are proposals the group had to order.
//
// DIAGNOSTIC, and not on [queue.EventQueue]: nothing in the engine branches
// on it, it means nothing without a consensus layer, and the contract has
// no business promising an artefact of how one broker replicates. The
// conformance suite reads it through a capability.
func (q *Queue) ConsumerProposals() int { return int(q.consumerProposals.Load()) }

// InFlightCount reports handler invocations currently mid-flight, each until
// what its handler returned is settled, and this client's own hand-backs of a
// delivery it will not dispatch, each until it is settled.
func (q *Queue) InFlightCount() int { return q.inFlight.Count() }

// PauseDelivery stops dispatching new events while leaving Publish working,
// so in-flight handlers can still emit their terminal events. One-way: once
// paused, the engine is shutting down.
func (q *Queue) PauseDelivery(context.Context) error {
	q.mu.Lock()
	q.paused = true
	atts := q.attachmentsLocked()
	q.mu.Unlock()
	for _, a := range atts {
		a.setPaused(true)
	}
	return nil
}

// WaitForHandlers waits for in-flight handlers, and for the settling of what
// each returned, returning how many were still in flight when the wait ended.
// Zero means a clean drain; non-zero means the timeout expired, which is not
// an error — the caller owns any "too long" policy.
func (q *Queue) WaitForHandlers(ctx context.Context, timeout time.Duration) (int, error) {
	return q.inFlight.Wait(ctx, timeout)
}

// stopGrace bounds how long Stop waits for the consume loops to exit once no
// fetch holds them.
//
// Short on purpose: it covers a loop NOTICING its cancellation, not a
// handler finishing (WaitForHandlers is that, and a graceful drain calls it
// first); waiting on handlers here would make Stop hang as long as the
// longest turn. AN IDLE LOOP DOES NOT SPEND IT: Stop ends every
// outstanding fetch ([attachment.stop]). What it bounds is a loop inside a
// handler that ignores its context. NOR DOES A LOOP KEEPING A DEAD LETTER:
// Stop waits for every keep, and then for the loops again ([Queue.endLoops]).
const stopGrace = 250 * time.Millisecond

// stopWait is what a stop of the queue waits for ([Queue.stopWaits]).
type stopWait string

const (
	waitForFetches stopWait = "the loops' last fetches to run out"
	waitForLoops   stopWait = "the loops to return"
	waitForKeeps   stopWait = "the dead letters being kept"
	waitForPulls   stopWait = "what was on its way to the pulls it ended"
	waitForFeeds   stopWait = "the live feeds to give up their consumers"
	waitForAnswers stopWait = "the broker to have taken the last answers"
)

// waitsFor tells this package's tests what the stop is about to wait for.
func (q *Queue) waitsFor(what stopWait) {
	if q.stopWaits != nil {
		q.stopWaits(what)
	}
}

// Stop closes every attachment and the connection, and shuts down the
// embedded server when this process is running one.
//
// THE CONNECTION CLOSES ONLY ONCE NOTHING THIS CLIENT WAS HANDED IS LOST WITH IT,
// or the message waits out its ack window: every loop has handed back what it
// held, one that spends its budget kept as a dead letter first, a write that
// crosses a link at its bytes' pace ([Queue.endLoops]); so has what was on its way
// to a pull ([Queue.endPulls]); and the broker took it all ([Queue.awaitAnswers]).
// Nor does it leave a live feed's consumer behind ([Queue.endFeeds]).
// Each wait is bounded by ctx, the stop's own allowance, and by its own; a keep the
// close cuts all the same leaves its message unterminated, for the next delivery to
// keep ([attachment.returnMsg]).
func (q *Queue) Stop(ctx context.Context) error {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return nil
	}
	q.closed = true
	atts := q.attachmentsLocked()
	q.attachments = map[attachKey][]*attachment{}
	// EVERY GATE SHUT before the holds go, below. Reported by Loops until each
	// loop returns, as on a Detach: the wait below is bounded, and a loop inside
	// a handler outlasts it.
	q.shutLocked(atts)
	// EVERY LOOP THAT HAS NOT RETURNED, one a Detach let go of too: a drain
	// detaches its seats moments before, and what such a loop holds goes back as
	// it ends.
	loops := slices.Collect(maps.Keys(q.retired))
	// Pause holds are process-local state about attachments that no longer
	// exist. Carrying them past a stop would leave a restarted queue
	// silently deaf on subjects nothing is holding any more.
	q.holds = map[attachKey]map[string]struct{}{}
	// And every attachment ended with them: a stopped client carries no
	// hold, and no attachment one could be asked for, into anything.
	q.current = map[attachKey]queue.Attachment{}
	path, leasePath := q.path, q.leasePath
	q.mu.Unlock()
	if leasePath != nil {
		leasePath.stop()
	}

	q.endLoops(ctx, loops)
	q.endPulls(ctx)
	// Again, for one that a delivery on its way to an ended pull spent.
	q.awaitKeeps(ctx)
	// Before the connection the probe asks over closes under it.
	if path != nil {
		path.stop()
	}

	if q.nc != nil {
		q.endFeeds(ctx)
		q.endHearings(ctx)
		// LAST before the close: what a loop hands back as it ends is an
		// answer too, and so is what goes back from an ended pull.
		q.awaitAnswers(ctx)
		q.nc.Close()
	}
	q.closeMeter()
	q.shutdownServer()
	return nil
}

// awaitKeeps waits until no return of this client is keeping a dead letter
// ([Queue.keeping]), or ctx ends — a keep begun while it waits, by a loop
// still settling what it handed back, waited for too. It reports whether one was
// being kept, and ended.
func (q *Queue) awaitKeeps(ctx context.Context) bool {
	if q.keeping.Count() == 0 {
		return false
	}
	q.waitsFor(waitForKeeps)
	for q.keeping.Count() > 0 {
		if _, err := q.keeping.Wait(ctx, 0); err != nil {
			q.log.WarnContext(ctx, "dead_letter_keep_cut", "keeping", q.keeping.Count(),
				"error", err.Error(),
				"detail", "the stop's allowance ended while a dead letter was being kept, so "+
					"the connection closes under it: its message is left unterminated, and "+
					"the broker's next delivery of it keeps the copy")
			return false
		}
	}
	return true
}

func (q *Queue) shutdownServer() {
	if q.ownsServer && q.embedded != nil {
		q.embedded.shutdown()
		q.embedded = nil
	}
}

func (q *Queue) attachmentsLocked() []*attachment {
	out := make([]*attachment, 0, len(q.attachments))
	for _, group := range q.attachments {
		out = append(out, group...)
	}
	return out
}

// deadLetter publishes data, an exhausted message, to subject, one of its
// pair's dead-letter subjects ([queue.RetiredTo]), under id ([letterOf]),
// and answers why it could not ([attachment.retire]). Outside crewlet.*, so
// crewlet.events.> cannot resurface poison.
//
// AS THE MESSAGE'S OWN BYTES: the subject says whether it is poison. ONE
// ENTRY PER MESSAGE, by `Nats-Msg-Id` ([letterMsg]); a copy with no room for
// it ([queue.LetterFits]) goes without, so a repeat stores two, never none.
//
// WAITED FOR AS LONG AS ITS BYTES TAKE TO CROSS ([Queue.write]): the request
// term alone reported a large letter on a slow link failed while landing.
func (q *Queue) deadLetter(ctx context.Context, subject, id string, data []byte) error {
	stream, err := q.streamFor(ctx, subject)
	if err != nil {
		return err
	}
	msg := &nats.Msg{Subject: subject, Data: data}
	if queue.LetterFits(nil, data) {
		msg = letterMsg(subject, stream, id, nil, data)
	}
	_, err = q.write(ctx, msg)
	return err
}

var _ queue.EventQueue = (*Queue)(nil)
