package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/artifactdata"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/inbox"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/maintenance"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/version"
	"github.com/crewlet/crewlet/internal/words"
)

// This node's state-log runtime: which domains it runs, and the four objects
// each needs: a LOG to append to, a CONSUMER to read it back, an APPLY LOOP
// turning records into rows, a PUBLISHER deciding what to append. Two are the
// broker's and two the store's; a failure that matters is one being fine while
// another is not, so they stay four objects.
//
// The consumer resumes at the applier's checkpoint, which commits with the
// rows it covers: the only durable statement of where this node is. Seat
// admission waits on the domains a seat depends on
// ([statelog.Domain.GatesSeatAdmission]): a seat attached before its tracker
// would answer "no such task" and act on it. Whether a domain's copy is WRONG
// is [stateLog.judgeCopy]'s question (ADR-0079).

// domainHost is the broker as this node's state log needs it, satisfied by the
// JetStream queue: the one place the engine names a queue backend. A state log
// needs a conditional append, a per-node durable consumer and a stream whose
// settings make an interior gap impossible; the EventQueue contract has none.
type domainHost interface {
	EnsureDomainStream(ctx context.Context, spec jetstream.DomainStream) error

	// Clustered is whether the broker has peers, which the provisioning
	// budgets branch on ([jsprovision.Clustered]).
	Clustered() jsprovision.Clustered

	// StreamBudget is what the broker will let this node reserve. A ceiling
	// is a reservation checked against the broker's own limit, not the disk,
	// so one derived from free space alone is refused on roomy machines.
	StreamBudget(ctx context.Context) (jetstream.StorageBudget, error)

	// DomainStreamCeiling is the ceiling a domain's stream already holds,
	// and whether it exists. An existing log reserves what it holds, not
	// what it would ask for now, so a restart sizes as the first boot did.
	DomainStreamCeiling(ctx context.Context, stream string) (int64, bool, error)
	DomainLog(ctx context.Context, stream string) (*jetstream.DomainLog, error)
	DomainConsumer(ctx context.Context, stream, nodeID string, after uint64) (*jetstream.DomainConsumer, error)

	// UnplacedDomainConsumer is the reader of a log that nobody leads, which its loop opens.
	UnplacedDomainConsumer(stream, nodeID string) (*jetstream.DomainConsumer, error)
}

// runningLog is one domain's log as this node runs it, with everything it
// took.
type runningLog struct {
	domain statelog.Domain

	// spec is the log's stream, the key of every per-stream thing here.
	spec statelog.StreamSpec

	runner    *statelog.Runner
	publisher *statelog.Publisher
	log       *jetstream.DomainLog
	consumer  *jetstream.DomainConsumer

	// reserve holds this node's ordinary appends out of the log's gate
	// reserve. Nil for a log that keeps none ([statelog.ReservationOf]).
	reserve *statelog.Reserve

	// No creation instant is held here: the runner owns the stream identity
	// ([statelog.Runner.StreamCreatedAt], [statelog.Runner.StreamIdentity])
	// since the write path refuses on it; a boot-time copy goes stale when a
	// stream is rebuilt under a running node.

	// evicted is this domain's eviction gate, taken from the write fence so
	// readiness reads the row the write path reads: two sources for one fact
	// is how a node whose writes every peer drops still answers reads. Nil
	// for a domain with no gate: "not evicted".
	evicted func(ctx context.Context) (bool, error)

	// evicts is who its log is taken to evict beside whom it does, for [runningLog.evicting] alone.
	evicts []string

	// evictionsSaid is what was last said of the records that say so.
	evictionsSaid evictionsSaid

	// progress is what a snapshot cannot see: whether the checkpoint moves,
	// and how long an undecodable record has been held ([progress] says why
	// it is not in [statelog.Health]).
	progress progress

	// ends is the log's two ends as a READ is served them: the last read
	// that answered, refreshed off the read's path (servedhealth.go).
	ends memo[streamEnds]

	// unjudged is whether its rows may be another node's since, and what this node had read isn't held to them yet
	// ([stateLog.judgesReadAgain]). Meanwhile its row, which stands at the donor's place, says neither that this node had
	// read that far nor whether it asks anything.
	unjudged atomic.Bool

	// lacksSince is whether this node's rows lack records written to a restored log
	// that a trim has removed since, which only a peer's snapshot brings
	// ([stateLog.observeLacking]).
	lacksSince atomic.Bool

	// brought is the gap that a peer's snapshot brings back, nil for none
	// ([runningLog.gapNow]). gap is what the last beat found, a peer or not, used under
	// [stateLog.publishing].
	brought atomic.Pointer[logGap]
	gap     logGap

	// looks is what the heartbeat remembers of asking about its peers' records.
	looks peerLooks

	// verifier opens a record's frame for the applier and the change feed
	// alike: one verifier, so neither can hand a decoder the signature.
	// signer signs the appends no write authority makes (a reanchor's
	// generation record, a read index's barrier, the trim's anchor sweep,
	// [retention.sweepDeps]), since every applier drops a record that is not
	// a frame this keyring opens.
	verifier *recordseal.Verifier
	signer   *recordseal.Signer

	// unverified is that this node started with nobody who leads the log, or with rows of no known place or that nothing
	// was there to compare ([statelog.ErrUncompared]), and no beat has held them, and what it had read, against it since ([stateLog.beatOn]), or heard from its leader that it
	// can't ([unansweredAtCheckpoint]). MEANWHILE NOTHING IS SERVED OF
	// THEM ([readEnds]), and no write decided from them ([heldIdentity]): the broker may have come back
	// from an older copy, and rows it never held would pass for the log's. NOR DOES ANYTHING CHANGE THEM,
	// neither its applier, which waits for heldAgainst, nor a snapshot or a reanchor ([runningLog.unheld]):
	// what this node had read is judged by the rows it started with. OVER ROWS OF NO KNOWN PLACE the applier may
	// read the row, and a snapshot replace them ([runningLog.waitsForBeat]): no beat can hold them until one does.
	unverified  atomic.Bool
	heldAgainst chan struct{} // closed as that ends, nil where there was nothing to wait for

	// reader is this domain's read authority. Nil for a domain with no
	// barrier encoder, whose reads make no freshness claim: usage days are
	// compacted, derived by one node each, so "as of a position" has no answer about
	// them.
	reader *statelog.Reader

	// lagNanos is how far behind the log this applier is, sampled on the
	// position heartbeat rather than asked for: every session validation
	// compares it against [statelog.StallGrace], and a broker round trip on
	// the authentication path would make a broker blip an outage for
	// everybody. One of two terms of [runningLog.Lag]. A heartbeat whose
	// stream stats failed leaves the last value: unreadable is not caught up.
	// Atomic: the heartbeat writes it while every request reads it.
	lagNanos atomic.Int64
}

// standing is this log as a standing read takes it: every record's body,
// opened under its domain's verifier. Never the raw signed frames (ADR-0031),
// whose signature a standing read would decode as the envelope.
func (d *runningLog) standing() statelog.StandingLog {
	log := statelog.StandingOf(d.log, d.verifier)
	if len(d.evicts) > 0 {
		return statelog.Evicting(log, d.evicts)
	}
	return log
}

// evicting is d as a reanchor's facts are read of it once nodes are evicted too ([statelog.Evicting]): a view, and never run.
// further is whether any of them isn't taken as evicted there already: where none is, the facts would be the same again.
func (d *runningLog) evicting(nodes []string) (view *runningLog, further bool) {
	all := slices.Compact(slices.Sorted(slices.Values(slices.Concat(d.evicts, nodes))))
	further = slices.ContainsFunc(nodes, func(node string) bool { return !slices.Contains(d.evicts, node) })
	return &runningLog{domain: d.domain, spec: d.spec, runner: d.runner, log: d.log, verifier: d.verifier, evicts: all}, further
}

// observeLag stores this applier's distance behind the log as a duration.
func (d *runningLog) observeLag(last, applied uint64) {
	d.lagNanos.Store(int64(lagDurationOf(last, applied, d.runner.Drain())))
}

// backlogOf is whether a domain owes work, from one read of its log's
// statistics. An unreadable log carries the last look forward rather than
// reading as caught up ([progress.owed]).
func backlogOf(stats jetstream.LogStats, err error, applied uint64,
	previously bool) bool {

	if err != nil {
		return previously
	}
	return stats.LastSeq > applied
}

// lagDurationOf is how long behind a backlog of (last - applied) records is at
// this applier's measured drain rate. Pure, so the rule deciding whether a
// session is served or answered 503 is testable without a broker. A zero rate
// is floored at one record a second: a node with no measured rate is the least
// able to claim it is nearly caught up.
func lagDurationOf(last, applied uint64, drain float64) time.Duration {
	if last <= applied {
		return 0
	}
	return time.Duration(last-applied) * time.Second /
		time.Duration(max(int64(drain), 1))
}

// Lag is how far behind the log this applier is: the backlog at the last
// heartbeat over its drain rate, or how long its checkpoint has been frozen
// while it owed work, whichever is larger. A deferral is never a lag (a
// retained record moves the checkpoint). The second term exposes a wedge: no
// batch runs, so the drain rate stays put and the first alone reads a wedged
// applier as caught up ([progress.frozenFor]).
func (d *runningLog) Lag() time.Duration { return d.lagAt(time.Now()) }

// lagAt is [runningLog.Lag] at an instant a case chooses.
func (d *runningLog) lagAt(now time.Time) time.Duration {
	return max(time.Duration(d.lagNanos.Load()), d.progress.frozenFor(now))
}

// stateLog is this node's whole state-log runtime.
type stateLog struct {
	// logs is every log this node runs ([logSet]), written once after every
	// log started and before any loop reading it is launched. Nothing starts
	// or stops a log while the node runs (an adoption relaunches the appliers
	// over the same logs; a reanchor re-keys a runner in place), so readers
	// walk it without a lock. Nil on a runtime whose boot failed first, which
	// runs nothing ([stateLog.held]).
	logs *logSet

	nodeID string
	db     *store.DB
	fleet  coord.Fleet
	// starting is whether this node's start may yet fail ([Engine.starting]), which its row
	// says. Nil is no.
	starting func() bool

	// floorMemos is each domain's published floor as a READ is served it,
	// refreshed off the read's path (servedhealth.go).
	floorMemos floorMemos
	// epoch is where every domain's applier reads its per-epoch
	// configuration, once per batch ([statelog.RunnerDeps.Epoch]):
	// [Engine.applyEpoch], the published company's.
	epoch func() map[string]any

	// publishing serializes [stateLog.publishPositions], whose reading of
	// the runners and write of the row must not interleave with another's.
	// AFTER recovering, by whoever takes both: a recovery waits for it, so a
	// beat, which holds it, only ever tries that one.
	publishing sync.Mutex

	// unanswered is the logs that the last beat got no full answer of, under publishing ([stateLog.sayUnanswered]).
	unanswered string

	// stood is what this node's row says of each log it ever stood in, by domain ([statelog.StoodSince]).
	// NIL UNTIL ITS LAST ROW WAS READ, and no row is written before that: the row is all that says so
	// once the database under it was replaced. stoodBefore is what that row said as this node started, and
	// readTo what the node's own database says, by stream ([statelog.ReadTo], [stateLog.readKnown]).
	//
	// ALL UNDER knowing: a beat writes them for each log that starts to ask, for all at once. NOT UNDER
	// publishing, which a beat holds while the store takes its row: a reanchor asks this first.
	knowing     sync.Mutex
	stood       map[string]coord.StoodIn
	stoodBefore map[string]coord.StoodIn
	stoodUnread error // why that row couldn't be read, nil where it was or there was none
	readTo      map[string]statelog.KnownRead

	// saidDiverged is which logs this node's last row says diverged from its rows, by domain, under knowing.
	saidDiverged map[string]bool

	// lastRows is what each node's row last said, and unreadRows whose can't be read now, both as
	// [stateLog.readRegister] last read them, and shown what the node's own database keeps of them
	// ([stateLog.keepShown]), under rowsRead. openers is who opened each log's generations, as last
	// read beside such a row ([stateLog.openedBy]), and silentOn on which logs whose readmission couldn't be read
	// ([stateLog.saysSilent]), under it too.
	rowsRead   sync.Mutex
	lastRows   map[string]coord.NodePositions
	unreadRows []string
	shown      map[peerOnLog]statelog.PeerShown
	openers    map[string]openersRead
	silentOn   map[string][]string

	// readKept is whether either database says that this node had read any log ([stateLog.keptRead]). Written
	// before the logs are judged, as this node starts and in each beat, NEVER WHILE THEY ARE. A beat doesn't go by
	// the rows: those that it judges came with a swap, so they say what the donor had read, not this node.
	readKept bool

	// snapshotDir is where this node keeps its snapshots, whose manifests say it a third time.
	snapshotDir string

	// goneWalks is how far each log was read for an evicted peer's records.
	goneWalks statelog.GoneWalks

	// against is which eviction of a peer its row spoke against, as it last read.
	against statelog.SpokeAgainst
	// evictionsSaid is what a removal's last look couldn't read of that, as it was logged ([Engine.standingEvictions]).
	evictionsRead sync.Mutex
	evictionsSaid string

	// lostEmail is what the log of emails lost, and whether this node writes it (lostemail.go).
	lostEmail lostEmail

	// clock is the engine's measure of this node's clock against the fleet's,
	// which every publish records (fleetclock.go) under publishing.
	clock *fleetClock

	// clustered is whether the broker has peers, which a replicated create's
	// budget branches on, and so how long a reanchor's steps after its append
	// may take ([statelog.ReanchorDeps.CompletionBudget]).
	clustered jsprovision.Clustered

	// metrics is the process's one recorder, threaded down so the apply
	// loop's instruments are observed rather than merely declared.
	metrics *metrics.Recorder

	// witness is where every domain's applier reports a record it would
	// not authenticate. Nil reports nothing beyond the log and the metric.
	witness statelog.Witness

	// skills is this build's tool-skill parser: the pages applier is the only
	// thing that sees a skill page arrive and leave (Doclet has no page
	// webhook and the change feed drops those changes). Nil answers "not a
	// skill".
	skills doclet.SkillDetector

	// applyHooks is what each domain's applier calls after a committed
	// batch — see [applyHooks].
	applyHooks

	// ceilings is the byte ceiling each domain's stream is created with,
	// sized from Tier A inside the broker's budget ([ceilingsFor]), or the
	// ceiling an existing stream is reported against. Applied only at
	// creation: a stream's configuration has one writer and a booting node is
	// not it, or restart order would set a shared limit and undo an emergency
	// grant.
	ceilings map[string]domainCeiling

	// volume is the directory the ceilings were derived from, which a
	// refused reservation names when that volume bounds the broker.
	volume string

	// floor is the least the broker must reserve for a fresh node of this
	// Tier A ([BrokerFloorFor]), which a refused reservation quotes. Zero
	// says nothing.
	floor BrokerFloor

	// ring is the keys that every record is signed under and verified against, and
	// lookForKeys reads them anew where a record is under one that isn't there.
	ring        recordseal.Source
	lookForKeys func(context.Context) error

	// snapshot is what this node's snapshot loop last concluded, for the
	// position heartbeat (the loop runs on the staleness interval, the
	// heartbeat every ten seconds). Atomic so the heartbeat reads it
	// mid-copy; nil until the loop concludes something.
	snapshot atomic.Pointer[snapshotHeld]

	// usageSeen is the usage log's generation on every data node as the
	// heartbeat last read the positions register (this node's from its
	// runner), which the usage publisher holds a peer's reanchor against
	// ([usage.PublisherDeps.Generations]). Nil before any reading. Atomic:
	// the heartbeat writes it while the publisher reads it.
	usageSeen atomic.Pointer[usage.Generations]

	// usagePublisher is this node's running usage publisher, else nil: the
	// usage applier's first drain wakes it ([stateLog.onDrained]), which ends
	// a reanchor of the usage log. Atomic: the engine arms and stops it while
	// an applier runs.
	usagePublisher atomic.Pointer[usage.Publisher]

	// donor is this node's donor once [Engine.startSnapshots] built it, nil
	// before (so during every boot's join). A join asks it whether it serves
	// before counting this node among the donors it waits for
	// ([Engine.joinExpectation]). Atomic: the runtime rejoin reads it on the
	// heartbeat, which starts first.
	donor atomic.Pointer[statelog.Donor]

	// snapshotNudge wakes the snapshot loop early when this node's artefact
	// becomes one nobody can adopt (a reanchor moved a domain to a new
	// generation, an adoption replaced its rows, a restore after a failed
	// adoption), since a joiner asks for each domain's current generation and
	// would otherwise wait up to the interval. Also for an applier's first
	// drain, which ends `unhydrated` ([statelog.RunnerDeps.OnDrained]), and for a
	// peer that needs more than the artefact covers ([stateLog.snapshotAskedFor]).
	// Buffered by one: a second pending nudge adds nothing.
	snapshotNudge chan struct{}

	// left is what was last said of each log that left this node's snapshot ([leftLogs]).
	left leftLogs

	// wants is what the last peer to ask needed of a snapshot that this node's newest
	// was too old for ([stateLog.snapshotAskedFor]), nil before any.
	wants atomic.Pointer[snapshotWants]

	// heartbeatNudge wakes the position heartbeat early when this node has
	// just taken an artefact: the trim's snapshot term and a joiner count
	// donors from the register, and a row up to [statelog.PositionHeartbeat]
	// late is a donor the fleet could have counted; and once its rows were
	// replaced ([stateLog.asksForABeat]). Buffered by one.
	heartbeatNudge chan struct{}

	// live is who the live data nodes are, off the watched presence view
	// ([Engine.watchedHolders]): the heartbeat asks it ([stateLog.runs]).
	live func(context.Context) ([]statelog.Presence, error)

	// admit tells the engine's seat-claim gate that a log whose health
	// gates admission has come level ([stateLog.levelHook]); nil tells
	// nobody.
	admit func()

	// run is the context the runtime's loops (heartbeat, snapshot loop,
	// donor) run under, and stop ends them. Held rather than re-derived: a
	// goroutine started under the caller's context is one stop cannot end,
	// and the wait then blocks for ever (package doc, "The core runtime").
	// done is every one of them but the snapshot loop ([Engine.storeCopies]).
	run  context.Context
	stop context.CancelFunc
	done sync.WaitGroup

	// The apply loops run under a context of their own, a child of run,
	// because a running node ends and restarts them: an adoption replaces the
	// replicated file, which needs the appliers' pinned connections released.
	// Each loop has its own context beneath that, since a reanchor restarts
	// only the one domain whose checkpoint it moves; applying holds each
	// loop's stop, and applyStop ends them all.
	applyMu   sync.Mutex
	applyCtx  context.Context
	applyStop context.CancelFunc
	applying  map[string]*applierRun
	applyDone sync.WaitGroup

	// recovering serialises what rewrites a log's checkpoint or re-keys its
	// runner under a running node: a runtime adoption, the restore of an
	// estate a failed adoption left closed, a reanchor. Two interleaved would
	// write into a file being replaced, re-key to a moved checkpoint or
	// relaunch a halted loop. One lock, since every log's rows are in one file.
	//
	// EACH OF THOSE HOLDS IT ALONE. A beat changes no rows: it judges what was put in place,
	// all logs at once, and shares it ([stateLog.judgesReadAgain]). It never waits for it, and
	// a recovery that does goes before the beat's next judgement. What two judgements both
	// write has a lock of its own (knowing).
	recovering sync.RWMutex

	// rejoin is what the heartbeat calls when it finds this node below the
	// log's floor while running; the engine sets it, since the join reaches
	// the store bracket and the broker's connection. The fields beside it
	// make it single-flight with a widening retry, while a lost estate is
	// reopened on every beat ([stateLog.requestRejoin]).
	rejoin      func(context.Context) error
	rejoinMu    sync.Mutex
	rejoining   bool
	rejoinAfter time.Time
	rejoinPause time.Duration
	// unaskedOver is the log that last kept a rejoin from asking anybody, "" for none since one asked,
	// and unaskedSaid when that was said.
	unaskedOver string
	unaskedSaid time.Time
	// tookNothing is whether the last ask found every log current, which is said once ([errNothingTaken]),
	// until a beat asks for nothing any more. That beat ends the pause too, or the next need waits it out.
	tookNothing bool

	// tailHoldEvery is how often the join's pin on the replay tail is
	// renewed: [statelog.TrimHoldHeartbeat], set once at start. A field so
	// a case can renew on a cadence it can wait out ([statelog.HoldTail]).
	tailHoldEvery time.Duration

	// tailMu guards tailHeld: the release of the pin an installed artefact
	// still needs, held until this node's published position counts the tail
	// it pins ([stateLog.holdUntilCounted]); nil when no adoption waits. Not
	// publishing's lock: the join hands the pin over mid-publish, and a
	// publish decides by what it captured at its start
	// ([stateLog.publishPositions]).
	tailMu   sync.Mutex
	tailHeld *heldTail
}

// applyHooks are what each domain's applier calls after a committed batch,
// built once by [Engine.applyHooks]: an applier handed a nil hook compiles and
// passes its own package's cases while the consequence (a skill page nobody
// re-reads, a stale screen) shows up far away. The directory and inbox cases
// build their appliers from the register with the same value, so dropping
// either hook fails a case.
type applyHooks struct {
	// nudgeSkills is what the pages applier calls after a batch that moved a
	// tool-skill page ([stateLog.skills] says why the apply). Nil nudges
	// nobody.
	nudgeSkills func()

	// identityMoved is what the identity applier calls after a committed
	// batch with what it moved ([iamdomain.Moved]): a seat's standing for the
	// party registry, whose credentials to close. Only the apply sees it on
	// every data node: a suspension moves nothing a published company
	// carries, and the change feed relays a record to one node. A node
	// without `data` runs no applier: its registry re-reads the directory
	// through a data node ([Engine.startRoutedDirectory]) and holds no socket
	// (`ingress` requires `data`). It must not block: it runs on the apply
	// loop with the next batch waiting, so it signals
	// ([Engine.identityMoved]). Nil: nobody is listening.
	identityMoved func(iamdomain.Moved)

	// inboxMoved is what a [registration.Inbox] domain's applier calls after
	// a batch that moved somebody's inbox ([Engine.SetOnInboxMoved]), handed
	// only to those ([stateLog.inboxFor]). Every data node applies every
	// record and only data nodes serve sockets (ADR-0025), so each tells its
	// own. A node whose copy is out of service relays a sound peer's
	// announcements instead (liverelay.go), fed by this hook on that peer. It
	// must not block.
	inboxMoved func([]inbox.Movement)

	// artifactsMoved is what the artifacts applier calls after a batch with
	// what it moved ([artifactsdomain.Moved]), for the serving origin's
	// authorization cache and the socket hub, which serve only this node. It
	// must not block ([Engine.OnArtifactsMoved]).
	artifactsMoved func([]artifactsdomain.Moved)

	// artifactDataMoved is what the datastore applier calls after a committed
	// batch, with the documents it moved ([artifactdata.Moved]), for
	// artifactsMoved's reason. It must not block. See
	// [Engine.OnArtifactDataMoved].
	artifactDataMoved func([]artifactdata.Moved)

	// chatApplied is what the chat applier calls after a batch with what it
	// wrote ([chatlet.Applied], [Engine.SetChatLive]), relayed like
	// inboxMoved while this node's copy is out of service. It must not block.
	chatApplied func([]chatlet.Applied)

	// emailMoves is what the email applier tells of every commit, for whoever waits on
	// this node's copy of the book of emails ([Engine.EmailBook]).
	emailMoves *emaildomain.Moves

	// readEmailStop brings this node's copy of the stop of email up to date, which each
	// look at what the log of emails lost ends with ([stateLog.lookAt]). No batch calls
	// it. Nil on a runtime with no copy.
	readEmailStop func(ctx context.Context) error

	// replaced is what the state log calls once its replicated estate was
	// replaced under a running node ([stateLog.estateReplaced]), for what is
	// derived from those rows by a forward-only walk: the chat index and the
	// change index ([search.ChatIndexer.RequestRebuild],
	// [search.ChangeIndexer.RequestRebuild]). No batch says it, so it is not a
	// post-commit hook. It must not block.
	replaced func()
}

// applyHooks is every post-commit hook this engine hands its appliers.
func (e *Engine) applyHooks() applyHooks {
	return applyHooks{
		nudgeSkills:       e.nudgeSkills,
		identityMoved:     e.identityMoved,
		inboxMoved:        e.inboxMoved,
		artifactsMoved:    e.artifactsMoved,
		artifactDataMoved: e.artifactDataMoved,
		chatApplied:       e.chatApplied,
		emailMoves:        &e.emailMoves,
		readEmailStop:     e.readEmailStop,
		replaced:          e.estateReplaced,
	}
}

// logSet is the logs this node runs, by domain name and in the register's
// order ([registeredDomains]): a map's iteration order would make one screen's
// rows move between refreshes.
type logSet struct {
	byKey map[string]*runningLog
	order []string
}

// newLogSet is the set of runs, in the order given (the register's).
func newLogSet(runs []*runningLog) *logSet {
	set := &logSet{byKey: make(map[string]*runningLog, len(runs))}
	for _, running := range runs {
		set.byKey[running.domain.Name()] = running
		set.order = append(set.order, running.domain.Name())
	}
	return set
}

// running is the set's logs in its order.
func (set *logSet) running() []*runningLog {
	if set == nil {
		return nil
	}
	out := make([]*runningLog, 0, len(set.order))
	for _, key := range set.order {
		out = append(out, set.byKey[key])
	}
	return out
}

// held is the logs this node runs, never nil.
func (s *stateLog) held() *logSet {
	if s == nil || s.logs == nil {
		return &logSet{}
	}
	return s.logs
}

// running is every log this node runs, in the register's order.
func (s *stateLog) running() []*runningLog { return s.held().running() }

// Domain answers the named domain's log, or nil for a domain this node runs
// no log of.
func (s *stateLog) Domain(name string) *runningLog { return s.held().byKey[name] }

// RejoinRetryCeiling bounds how long a node below the floor waits between
// attempts to adopt a snapshot when the last found no usable donor. The first
// retry is a heartbeat away and each doubles; a fleet with no donor is asked a
// dozen times an hour rather than 360, each ask up to a five-second offer
// window in which the node refuses every read.
const RejoinRetryCeiling = 5 * time.Minute

// errNoDonor reports a runtime join that found nothing to adopt: a state to
// retry from, not a failure. The node stays below the floor and refusing until
// a peer can donate.
var errNoDonor = errors.New("engine: no peer could donate a usable snapshot")

// errJoinUnable reports a runtime join that ended on a fault of this node's own
// before anything was installed ([statelog.ErrJoinerFault]), which it wraps.
// Retried like [errNoDonor]; separate so the retry's line says whose fault it was.
var errJoinUnable = errors.New("engine: this node could not adopt a " +
	"snapshot, for a fault of its own")

// errNothingTaken reports a runtime join that found every log current ([joinCurrent]). It WIDENS THE RETRY like
// [errNoDonor]: a beat that goes on asking is no reason to go through it all at every beat.
var errNothingTaken = errors.New("engine: no log needs a snapshot")

// errKeptOut reports a runtime join that left this node its rows for what only they are
// known to hold ([joinKeptOut]). Retried like [errNoDonor]: a reanchor elsewhere, or a
// donor that holds them, ends it with nothing said to this node.
var errKeptOut = errors.New("engine: this node's rows hold records no other node is known " +
	"to hold, which a peer's snapshot would replace")

// fleetUnasked is a runtime join that ended before it asked anybody or stopped anything: domain's
// log gave no answer, err saying why ([Engine.rejoin]). The next heartbeat tries again.
type fleetUnasked struct {
	domain string
	err    error
}

func (e *fleetUnasked) Error() string {
	return fmt.Sprintf("engine: the fleet was not asked for a snapshot: what to ask for turns on every log, "+
		"and that of %s couldn't be read: %v", e.domain, e.err)
}

func (e *fleetUnasked) Unwrap() error { return e.err }

// estate is the replicated estate's file as the runtime hands it to the
// framework and domains: resolved through this node's handle on every call,
// never captured, because an adoption closes the file, renames a peer's
// artefact over it and opens it again ([store.ReplicatedHandle]).
func (s *stateLog) estate() store.ReplicatedHandle { return s.db.Replicated() }

// estateLogs is how many logs run on the replicated estate (one per registered
// domain) and so how many writers their apply loops pin on its file
// ([store.DB.OpenReplicated]). Each loop holds one pin for its life; the count
// sizes the pool, or a reader starves behind a writer that never returns its
// connection. Nothing else pins: the maintenance sweeps take pooled write
// transactions.
func estateLogs() int { return len(register()) }

// holdEstate opens this node's replicated estate for the node's life; a node
// without `data` ([HoldsEstate]) opens nothing. At boot, before any company is
// applied, not by the state-log runtime: a company that moved its tracker to
// a connected app still leaves the file on disk, and a backup must not leave it out.
// Idempotent.
func holdEstate(ctx context.Context, db *store.DB, b *config.Bootstrap) error {
	if !HoldsEstate(b) {
		return nil
	}
	err := openEstate(ctx, db, nil)
	// THE FILE IS REPLACED ONLY WHERE IT IS DAMAGED: a full disk or a busy one leaves it whole, and the next start reads it.
	switch {
	case errors.Is(err, statelog.ErrFileBroken):
		return fmt.Errorf("engine: open the replicated estate this node holds: %w. %s", err, statelog.ReplacesFile)
	case errors.Is(err, statelog.ErrFileUnread):
		return fmt.Errorf("engine: open the replicated estate this node holds: %w. Look at what the error names first, such as "+
			"this node's disk. If it stays so at each start, the file may be damaged. %s", err, statelog.ReplacesFile)
	case err != nil:
		return fmt.Errorf("engine: open the replicated estate this node holds: %w", err)
	}
	return nil
}

// openEstate opens the replicated estate, the one way the engine does, and keeps one closed
// that is damaged itself ([statelog.ReadsPlaces]). Before anybody
// else can read the file it names one the migrations just made ([statelog.NameEstate]) and
// has each of logs, whose loops are stopped, stand where the file does
// ([statelog.TakePlaces]): it may be a snapshot's, with rows older than a log had reached.
// THE PLACES LAST: nothing after them fails, so no log stands in a file that isn't opened.
func openEstate(ctx context.Context, db *store.DB, logs []*runningLog) error {
	_, err := db.OpenReplicated(ctx, estateLogs(), func(ctx context.Context, opened *store.DB) error {
		if err := statelog.ReadsPlaces(ctx, opened, registeredDomains()); err != nil {
			return err
		}
		if err := statelog.NameEstate(ctx, opened, time.Now()); err != nil {
			return err
		}
		runners := make([]*statelog.Runner, len(logs))
		for i, running := range logs {
			runners[i] = running.runner
		}
		return statelog.TakePlaces(ctx, opened, runners)
	})
	if store.Broken(err) && !errors.Is(err, statelog.ErrFileBroken) {
		err = fmt.Errorf("%w: %w", statelog.ErrFileBroken, err) // met by a migration or as the file is named
	}
	return err
}

// domainEstate is the replicated estate as domain-level consumers read it; a
// node without `data` answers [store.ErrNoEstate]. A read handle: what may
// write the estate is internal/store's applier gate's short list.
func (e *Engine) domainEstate() store.ReplicatedReader {
	if e.backends == nil || e.backends.Store == nil {
		return store.ReplicatedReader{}
	}
	return e.backends.Store.Replicated().Reader()
}

// estateOpen reports whether this node's replicated estate is open: always
// while its state log runs, but for an adoption's window or a failed reopen.
func (s *stateLog) estateOpen() bool {
	_, err := s.db.ReplicatedDB()
	return err == nil
}

// reopenEstate opens the replicated estate if it is not open: the one way the
// runtime brings its file back, at start and after a join left it closed.
func (s *stateLog) reopenEstate(ctx context.Context) error {
	if s.estateOpen() {
		return nil
	}
	if err := openEstate(ctx, s.db, s.running()); err != nil {
		return fmt.Errorf("engine: open the replicated estate: %w", err)
	}
	return nil
}

// snapshotHeld is the artefact this node holds, and why it holds no current
// one. Both, since a skip deletes nothing: a node that could not refresh still
// donates its old copy, and the register's readers need that (the trim's
// snapshot term) and that it stopped refreshing.
type snapshotHeld struct {
	// Manifest is the newest complete artefact on this node's disk, and
	// Have reports whether there is one at all.
	Manifest statelog.Manifest
	Have     bool

	// Skip is why this node holds no CURRENT artefact, empty when its
	// newest is within the operator's interval.
	Skip statelog.SkipReason
}

// startStateLog brings up every registered domain's log as one runtime:
// provision, resume, run, per log, and the order is the contract. A consumer
// opened before its stream reads nothing; a runner started before its consumer
// resumed reads from wherever the broker's default put it.
func (e *Engine) startStateLog(ctx context.Context, boot *config.Bootstrap,
	nodeID string) (*stateLog, error) {

	host, ok := e.backends.Queue.(domainHost)
	if !ok {
		return nil, fmt.Errorf("engine: this node's broker cannot host a state "+
			"log (%T): Worklet and Doclet need a conditional append and a "+
			"per-node durable consumer, and neither is in the event-queue "+
			"contract because nothing else needs them", e.backends.Queue)
	}
	if nodeID == "" {
		return nil, fmt.Errorf("engine: a state-log node has no id — it names " +
			"this node's own consumer, stamps every record it writes and is " +
			"what the eviction gate compares against")
	}

	// The register is checked first: its failures are facts about this build
	// (a domain with no applier, write authority or ceiling), and a refusal
	// naming the domain beats a half-started node failing later elsewhere.
	if err := checkRegister(register()); err != nil {
		return nil, err
	}

	// Sized before anything starts, so a declaration failure (a domain with
	// no ceiling) has nothing to unwind.
	ceilings, err := ceilingsFor(ctx, host, boot)
	if err != nil {
		return nil, err
	}
	// Every record is signed: the broker's admission vouches for a connection,
	// never a record. Checked here, before anything runs.
	ring := e.keys.Signing()
	if _, err = recordseal.NewSigner(registeredDomains()[0].Name(), ring); err != nil {
		return nil, err
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s := &stateLog{
		ring: ring,
		lookForKeys: func(ctx context.Context) error {
			// In one window, as at a start: a log waits on the answer.
			looking, looked := context.WithTimeout(ctx, host.Clustered().SequenceBudget())
			defer looked()
			return e.keys.Look(looking)
		},
		nodeID: nodeID, db: e.backends.Store, fleet: e.backends.Fleet,
		starting: e.starting,
		epoch:    e.applyEpoch,
		metrics:  e.metrics,
		witness:  e.stateLogWitness(),
		skills:   skillDetector{}, applyHooks: e.applyHooks(),
		ceilings: ceilings, volume: streamVolume(boot), floor: BrokerFloorFor(boot),
		clustered: host.Clustered(),
		run:       runCtx, stop: cancel,
		snapshotNudge:  make(chan struct{}, 1),
		heartbeatNudge: make(chan struct{}, 1),
		tailHoldEvery:  statelog.TrimHoldHeartbeat,
		snapshotDir:    boot.Store.SnapshotDirFor(),
		admit:          e.nudgeAdmission,
		live: func(ctx context.Context) ([]statelog.Presence, error) {
			return e.watchedHolders().LiveData(ctx)
		},
		clock: e.fleetTime,
	}
	// Provision every log first, then decide whether this node can replay
	// from where it is: the join reads each stream's first surviving
	// sequence, and a stream created a moment ago reports 0, "nothing was
	// trimmed", for a log the fleet has written for months.
	//
	// One ceiling over the whole bring-up, for [jsprovision.SequenceBudget]'s
	// reason: a replicated create per log, on every data node, would
	// otherwise each find a wedged cluster on its own budget. The consumer
	// creates get their own, after the join, whose snapshot transfer must not
	// spend the creates' budget.
	provisionCtx, cancelProvision := context.WithTimeout(ctx, host.Clustered().SequenceBudget())
	defer cancelProvision()

	// What this build reads on each log, before an applier runs and before
	// the node claims presence: started under a newer build's id, it would
	// otherwise apply while a writer still counts it at the newer's. Inside
	// the ceiling, so a store that does not answer adds nothing to the time a
	// boot is given.
	if err = s.recordReads(provisionCtx, s.writeReads(host.Clustered().Timing())); err != nil {
		s.Stop()
		return nil, fmt.Errorf("engine: record which fields this node's build reads "+
			"before it applies a record, %w", err)
	}

	// The estate's file first: the join below asks each log's rows where they
	// stand, and an estate that is not open answers nothing.
	if err = s.reopenEstate(ctx); err != nil {
		s.Stop()
		return nil, err
	}

	logs, err := s.provisionAll(provisionCtx, host)
	if err != nil {
		s.Stop()
		return nil, err
	}

	// What this node keeps of its peers' rows, before the join goes by them: beside a row
	// that can't be read it would take an older word of a log for that peer's last.
	if err = s.readShown(ctx); err != nil {
		s.Stop()
		return nil, err
	}

	// What this node had read of each log, by its rows beside the database: the join weighs rows of no known place
	// by it ([stateLog.rowsOf]), and no log is served before it was asked ([stateLog.judgeRead]). Inside the ceiling
	// above, so that it adds nothing to the time a boot is given.
	if err = s.readKnown(provisionCtx); err != nil {
		s.Stop()
		return nil, fmt.Errorf("engine: read how far this node had read its logs, without which it can't tell "+
			"whether they lost anything: %w", err)
	}

	// Adopt before any applier runs: a join replaces the replicated file,
	// which needs no transaction holding it open (an applier mid-batch would
	// write into an unnamed inode). Each runner is built after this. A fault of
	// this node's own ([joinUnable]) is no failure of the boot: `join` logged it.
	outcome, _, joinErr := e.join(ctx, s, logs, nil)
	if joinErr != nil && outcome != joinUnable {
		s.Stop()
		return nil, joinErr
	}

	// A second ceiling over the consumer creates: the join transfers a
	// snapshot and can take minutes, which must not eat the creates' budget.
	consumerCtx, cancelConsumers := context.WithTimeout(ctx, host.Clustered().SequenceBudget())
	defer cancelConsumers()

	if outcome == joinAdopted {
		// By the rows that are there now.
		if err = s.keptRead(consumerCtx); err != nil {
			s.Stop()
			return nil, err
		}
	}

	started := make([]*runningLog, 0, len(logs))
	for _, domain := range registeredDomains() {
		running, err := s.startLog(ctx, consumerCtx, host, domain, logs[domain.Name()])
		if err != nil {
			// Every log or none: a node running half its logs serves rows
			// from one while another's records pile up unapplied, which
			// nothing above it can tell from a node merely behind.
			for _, r := range started {
				r.consumer.Close()
			}
			s.Stop()
			return nil, err
		}
		started = append(started, running)
	}
	var later []string
	for _, running := range started {
		if !running.consumer.Placed() {
			later = append(later, running.domain.Name())
		}
	}
	if len(later) > 0 {
		log.InfoContext(ctx, "statelog_readers_later", "domains", later, "detail", "as this node started, nobody led "+
			"these logs or its readers of them, or too few members could keep those; each is opened once that is "+
			"over. Until then the node applies nothing of its log, and serves nothing of one that nobody leads")
	}
	// The set, once and before any loop that reads it ([stateLog.logs]).
	s.logs = newLogSet(started)
	// The state log's own context, never the boot call's: [stateLog.Stop]
	// ends it.
	//nolint:contextcheck // s.run is [context.WithoutCancel] of the boot
	// context: an applier started under the CALLER's would stop the moment
	// start returned, and every read of that log would go stale.
	s.launchAppliers(s.run)
	// A node that falls below the floor while running adopts as at boot: the
	// heartbeat calls this, which ends the appliers, installs the artefact
	// and starts them again over it.
	s.rejoin = func(ctx context.Context) error { return e.rejoin(ctx, s) }
	// After every log runs: the heartbeat reports each log's position and the
	// snapshot gate reads each one's health.
	s.startPositionHeartbeat()
	e.startSnapshots(ctx, boot, s)
	log.InfoContext(ctx, "statelog_started", "node", nodeID, "domains", s.held().order)
	return s, nil
}

// whileLed runs ask, a question of a start to the leader of the log on, for as long as the log has one: unled is that it
// went meanwhile, which ends ask with no answer.
//
// BY WHAT A MEMBER SAYS, asked beside it as the start asked first, and not by ask's own end. A question that nobody leads
// the log for is refused or met with silence, and asked again either way for a time of its own: half a minute, and minutes
// more where a large record may be crossing a link. All logs share one budget, so the next ones would pay for it.
func whileLed(ctx context.Context, on memberStats, ask func(context.Context) error) (unled bool, err error) {
	asking, end := context.WithCancel(ctx)
	defer end()
	var gone atomic.Bool
	var watch sync.WaitGroup
	watch.Go(func() {
		again := time.NewTicker(jsprovision.ReAsk)
		defer again.Stop()
		for {
			select {
			case <-asking.Done():
				return
			case <-again.C:
			}
			if stats, unsaid := on.AnyStats(asking); unsaid == nil && !stats.Led {
				gone.Store(true)
				end()
				return
			}
		}
	})
	err = ask(asking)
	end()
	watch.Wait()
	if err != nil && ctx.Err() == nil && (gone.Load() || jsprovision.Leaderless(err)) {
		return true, nil
	}
	return false, err
}

// memberStats is a log of which any member says what it knows ([jetstream.DomainLog.AnyStats]).
type memberStats interface {
	AnyStats(ctx context.Context) (jetstream.LogStats, error)
}

// unheldAtCheckpoint has a start hold v's rows against the log on at their checkpoint, and answers whether nobody did: the
// log lost its leader meanwhile, or nobody answered ([unansweredAtCheckpoint]). err is ctx's end alone.
func (s *stateLog) unheldAtCheckpoint(ctx context.Context, domain string, on memberStats, v checkpointVerifier) (unheld bool, err error) {
	unheld, err = whileLed(ctx, on, func(asking context.Context) error { return s.verifyCheckpoint(asking, domain, v) })
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	return unheld || unansweredAtCheckpoint(ctx, err), nil
}

// unansweredAtCheckpoint is whether err, which a verification of a checkpoint under ctx ended with, says that no leader
// answered it: there is none, or silence, ctx's own end, a connection found down, or what else the
// comparison takes couldn't be read ([statelog.ErrUncompared]). Then the rows stay unserved, at a start and after a beat alike.
//
// AN ERROR THAT THE LEADER ANSWERED HOLDS NOTHING BACK: a record whose file it can't read ([jsapi.ErrUnread], which may
// carry the deadline it was asked again until) is answered so every time, and the log would never be served again.
// A PASS OVER THE LOG THAT NEVER CAME TO ITS END IS NO ANSWER ([jsapi.ErrPassLost]), refused every time too: it says
// nothing of the record.
// The loop still applies nothing past the checkpoint before it is verified.
func unansweredAtCheckpoint(ctx context.Context, err error) bool {
	uncompared := errors.Is(err, statelog.ErrUncompared) // also where a record of the trim's own store is the one unread
	if err == nil || errors.Is(err, jsapi.ErrUnread) && !uncompared {
		return false
	}
	return ctx.Err() != nil || uncompared || jsprovision.Leaderless(err) || jsprovision.Unanswered(ctx, err) || jsprovision.Reconnecting(err)
}

// startLog builds one domain's log on the stream [stateLog.provision] opened
// on host. Its applier is not launched here. What the domain must answer was
// refused earlier by [checkRegister]; left here is the boot's fact: the stream
// was opened.
func (s *stateLog) startLog(ctx, consumerCtx context.Context, host domainHost,
	domain statelog.Domain, appendTo *jetstream.DomainLog) (*runningLog, error) {

	if appendTo == nil {
		return nil, fmt.Errorf("engine: %s's stream was not provisioned before "+
			"its log was started", domain.Name())
	}
	return s.start(ctx, consumerCtx, host, domain, appendTo)
}

// Stop ends every loop this node started and waits for them, but for the
// snapshot loop, which [Engine.waitCopies] joins. The appliers are
// halted last, after [stateLog.done] drains: a runtime rejoin is in that group
// and relaunches them on its way out ([Engine.rejoin]), so halting first let a
// Stop mid-rejoin return with a relaunched set running against a store its
// caller closes next. Cancelling the run ends the appliers too; the halt waits.
//
//nolint:contextcheck // what it writes last is on the log's own lifetime, never that of the call that stops it
func (s *stateLog) Stop() {
	if s == nil {
		return
	}
	s.stop()
	s.done.Wait()
	// A pin no row will now count is released once the heartbeat that would
	// have counted it stops; left, its renewal would pin the trim.
	s.releaseTail()
	s.haltAppliers()
	s.remembersLast(context.WithoutCancel(s.run))
	// Consumers close last, once no loop can fetch through them: an open
	// handle leaves its last pull request standing on the broker, served
	// before the next engine's into a buffer nobody reads.
	for _, running := range s.running() {
		if running.consumer != nil {
			running.consumer.Close()
		}
	}
	// Not the file: the store's Close takes the estate down ([holdEstate]).
}

// applierRun is one domain's apply loop: what ends it, and what reports it
// has ended.
type applierRun struct {
	stop context.CancelFunc
	done chan struct{}
}

// launchAppliers starts every domain's apply loop under a fresh context derived
// from base, at boot and after every adoption, over the same runners
// ([statelog.Runner.Run] resumes from the file's checkpoint). base is the state
// log's own lifetime ([stateLog.run]), never the caller's, which would stop the
// loop when the boot call or heartbeat tick returned. A no-op while the set is
// launched, one loop of it halted or not: [stateLog.resumeApplier] is that one's.
func (s *stateLog) launchAppliers(base context.Context) {
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	if s.applyStop != nil {
		return
	}
	ctx, cancel := context.WithCancel(base)
	s.applyCtx, s.applyStop = ctx, cancel
	held := s.held()
	s.applying = make(map[string]*applierRun, len(held.order))
	for _, running := range held.running() {
		s.startApplierLocked(ctx, running)
	}
}

// startApplierLocked starts one log's loop under set, which is the set's own
// context. The caller holds applyMu and has checked the set is launched.
func (s *stateLog) startApplierLocked(set context.Context, running *runningLog) {
	ctx, cancel := context.WithCancel(set)
	run := &applierRun{stop: cancel, done: make(chan struct{})}
	s.applying[running.domain.Name()] = run
	s.applyDone.Add(1)
	go func() {
		defer s.applyDone.Done()
		defer close(run.done)
		defer cancel()
		// A stopped applier is not a crashed node: its rows freeze, the
		// coverage says so, and readiness reads [statelog.Runner.Stopped],
		// not this error. The runner logs `statelog_applier_stopped`.
		//
		// NOT WAITING HERE over a row that can't be read, which only the loop tries again: once it
		// reads, the loop waits before it changes anything ([stateLog.before]).
		if running.runner.Stance().Unread == nil {
			_ = running.awaitsHeld(ctx)
		}
		_ = running.runner.Run(ctx)
	}()
}

// awaitsHeld waits until this log's rows were held against it ([runningLog.unverified]), or ctx ends,
// which it answers.
func (d *runningLog) awaitsHeld(ctx context.Context) error {
	if d.heldAgainst == nil {
		return nil
	}
	select {
	case <-d.heldAgainst:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// verified ends [runningLog.unverified], and the applier's wait for it.
func (d *runningLog) verified() {
	if d.unverified.CompareAndSwap(true, false) && d.heldAgainst != nil {
		close(d.heldAgainst)
	}
}

// waitsForBeat is whether a beat still has to hold this log's rows against it ([runningLog.unverified]), and can.
func (d *runningLog) waitsForBeat() bool {
	return d.unverified.Load() && d.runner.Stance().Unread == nil
}

// unheld refuses to replace or re-anchor this log's rows while they are held against nothing
// ([runningLog.unverified]).
func (d *runningLog) unheld() error {
	if !d.waitsForBeat() {
		return nil
	}
	return refused("this node hasn't held its rows of %s against the log since it started, so it can't say yet "+
		"what it had read that the log lost. It does so within seconds of the log having a leader and "+
		"this node's own database answering: run this again then", d.spec.Name)
}

// haltApplier ends one domain's loop and waits for it, reporting whether it was
// still running. For a reanchor, which rewrites that domain's checkpoint: the
// loop is its only other writer, and a later batch would write the old
// generation and stream instant back over it.
func (s *stateLog) haltApplier(name string) bool {
	s.applyMu.Lock()
	run := s.applying[name]
	delete(s.applying, name)
	s.applyMu.Unlock()
	if run == nil {
		return false
	}
	running := true
	select {
	case <-run.done:
		running = false
	default:
	}
	run.stop()
	<-run.done
	return running
}

// readerLeftToTheLoop is what a log's reader that could not be reset costs: time.
const readerLeftToTheLoop = "this log's reader could not be put at the checkpoint now; " +
	"the applier puts it there when it resumes, before it reads, and asks until the " +
	"broker has, so this node's rows wait for that and no record is lost"

// resumeApplier starts one domain's loop again after [stateLog.haltApplier],
// first resetting its consumer to the checkpoint the rows keep, as a rejoin
// does: a record buffered against the checkpoint a reanchor just rewrote would
// reach the resumed loop. A failed reset is logged and leaves it to the loop,
// which starts by putting its reader there ([statelog.Fetcher]).
func (s *stateLog) resumeApplier(ctx context.Context, name string) {
	running := s.Domain(name)
	at, _, _, err := statelog.CursorFor(ctx, s.estate().Reader(), running.spec.Name)
	if err == nil {
		err = running.consumer.Reset(ctx, at.Seq)
	}
	if err != nil {
		log.WarnContext(ctx, "statelog_consumer_not_reset",
			"domain", name, "checkpoint", at.String(), "error", err.Error(),
			"detail", readerLeftToTheLoop)
	}
	s.launchApplier(name)
}

// restartLifted starts running's loop again once the verdict it stopped over is gone
// ([statelog.Runner.StopLifted]). Beside the heartbeat, whose row must not wait for a
// reader's reset; where a recovery is under way, which starts the loop itself or leaves
// it stopped, the next beat asks again.
func (s *stateLog) restartLifted(running *runningLog) {
	if !s.recovering.TryLock() {
		return
	}
	s.done.Add(1)
	go func() {
		defer s.done.Done()
		defer s.recovering.Unlock()
		if !s.estateOpen() || !running.runner.StopLifted() {
			return
		}
		name := running.domain.Name()
		s.haltApplier(name)
		s.resumeApplier(s.run, name)
	}()
}

// launchApplier starts one log's loop again under the set's context. A no-op
// while the set is halted (the launch that ends the halt starts every log) and
// while the log already has a loop running.
func (s *stateLog) launchApplier(name string) {
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	if s.applyStop == nil {
		return
	}
	if run := s.applying[name]; run != nil {
		select {
		case <-run.done:
		default:
			return
		}
	}
	//nolint:contextcheck // the SET's context, never a caller's: a loop
	// outlives the reanchor or resume that restarted it, and ending the set
	// is what must end it, as for every other domain.
	s.startApplierLocked(s.applyCtx, s.Domain(name))
}

// haltAppliers ends every apply loop and waits, releasing the pinned
// connections an adoption needs closed. Idempotent.
func (s *stateLog) haltAppliers() {
	s.applyMu.Lock()
	stop := s.applyStop
	s.applyCtx, s.applyStop, s.applying = nil, nil, nil
	s.applyMu.Unlock()
	if stop == nil {
		return
	}
	stop()
	s.applyDone.Wait()
}

// provisionAll provisions and opens every registered domain's log, by name.
func (s *stateLog) provisionAll(ctx context.Context, host domainHost) (map[string]*jetstream.DomainLog, error) {
	logs := map[string]*jetstream.DomainLog{}
	for _, domain := range registeredDomains() {
		appendTo, err := s.provision(ctx, host, domain)
		if err != nil {
			return nil, err
		}
		logs[domain.Name()] = appendTo
	}
	return logs, nil
}

// provision creates one log's stream if absent and opens it, apart from
// [stateLog.start] because the join between them needs every stream first.
func (s *stateLog) provision(ctx context.Context, host domainHost,
	domain statelog.Domain) (*jetstream.DomainLog, error) {

	spec, ceiling, err := s.specOf(domain)
	if err != nil {
		return nil, err
	}
	if err = host.EnsureDomainStream(ctx, jetstream.DomainStream{
		Name:     spec.Name,
		Subjects: spec.Subjects,
		MaxBytes: ceiling.Bytes,
		// The domain's largest record as the broker counts a message, so a
		// peer is held to the size every node's gate reserve was sized by.
		MaxMessageBytes: spec.MaxAppendBytes(),
		MaxPerSubject:   spec.MaxPerSubject,
		MaxAge:          spec.MaxAge,
		Duplicates:      spec.Duplicates,
	}); err != nil {
		if errors.Is(err, jetstream.ErrInsufficientStorage) {
			return nil, s.storageRefused(ctx, host, spec, domain, ceiling, err)
		}
		// The ceiling and its field ride every failure: a clustered broker
		// that cannot place the stream says "insufficient storage" in prose,
		// about members this node cannot see, and names neither.
		return nil, fmt.Errorf("engine: provision the %s log at a %d-byte ceiling "+
			"(%s): %w", domain.Name(), ceiling.Bytes, ceiling.Field, err)
	}
	appendTo, err := host.DomainLog(ctx, spec.Name)
	if err != nil {
		return nil, fmt.Errorf("engine: open the %s log: %w", domain.Name(), err)
	}
	return appendTo, nil
}

// start brings up one log on the stream [stateLog.provision] opened.
func (s *stateLog) start(ctx, provisionCtx context.Context, host domainHost, domain statelog.Domain,
	appendTo *jetstream.DomainLog) (*runningLog, error) {

	spec, _, err := s.specOf(domain)
	if err != nil {
		return nil, err
	}

	// The creation instant ([statelog.StreamCreatedAt]) detects a recreated
	// stream against the instant the checkpoint committed under, so it must
	// be the live one, never the cursor row's own value.
	//
	// BY ANY MEMBER'S WORD while the log has no leader: a copy tells it as the leader does, and
	// the end beside it is read again at the first heartbeat.
	stats, err := appendTo.AnyStats(ctx)
	if err != nil {
		return nil, fmt.Errorf("engine: read %s's identity: %w — a node cannot "+
			"resume a domain on a stream it cannot identify, because a recreated "+
			"one is empty and would be applied from as though nothing were "+
			"missing", domain.Name(), err)
	}
	created := stats.CreatedAt.UTC()
	if created.IsZero() {
		return nil, fmt.Errorf("engine: the log reports no creation instant "+
			"for %s, so this node cannot tell it from a recreated stream: %w",
			spec.Name, statelog.ErrStreamRecreated)
	}

	// The rows say where this node is: the checkpoint commits with them, and
	// resuming a consumer elsewhere is a hole (at the head) or a million
	// redeliveries (at the beginning).
	//
	// A ROW THAT CAN'T BE READ HOLDS UP NO OTHER LOG: this one starts without a place, its copy out
	// of service ([statelog.Runner.Unplaced]), and its reader at the beginning, which the loop
	// moves before it reads.
	place, err := statelog.PlaceOf(ctx, s.estate().Reader(), domain)
	if err != nil {
		return nil, err
	}
	checkpoint := place.Checkpoint
	if place.Unread != nil {
		checkpoint = statelog.Checkpoint{At: statelog.Position{Stream: spec.Name}}
	}
	at := checkpoint.At
	// The consumer ceiling, shared by every domain, so a wedged metadata
	// group cannot spend a full per-create budget per domain. A log that
	// nobody leads has no reader to ask for yet: its loop opens it.
	var consumer *jetstream.DomainConsumer
	unled := !stats.Led
	if !unled {
		unled, err = whileLed(provisionCtx, appendTo, func(asking context.Context) (openErr error) {
			consumer, openErr = host.DomainConsumer(asking, spec.Name, s.nodeID, at.Seq)
			return openErr
		})
	}
	if unled {
		consumer, err = host.UnplacedDomainConsumer(spec.Name, s.nodeID)
	}
	if err != nil {
		return nil, fmt.Errorf("engine: open %s's consumer: %w", domain.Name(), err)
	}

	applier, err := s.applierFor(domain)
	if err != nil {
		return nil, err
	}
	verifier, err := s.verifierFor(domain)
	if err != nil {
		return nil, err
	}
	signer, err := s.signerFor(domain)
	if err != nil {
		return nil, err
	}
	var running *runningLog // set below, before any loop runs
	runner, err := statelog.NewRunner(statelog.RunnerDeps{
		Domain: domain, Spec: spec, Applier: applier, Fetch: consumer, Verifier: verifier, LookForKeys: s.lookForKeys,
		// The replicated estate, not the node's own file: the applier pins
		// a connection for its loop's life on the estate's pool, sized one
		// per log ([estateLogs]); on the node's file it would refuse its
		// first round ("declared 0 pinned writers") and the domain would
		// silently stay behind.
		DB: s.estate(),
		// The node's own, where a log that diverged from these rows is
		// remembered across a restart ([statelog.NodeEstate]).
		Node: s.db,
		// The whole checkpoint, the stream it is keyed to and the record it
		// names: what this node publishes and verifies before its loop has
		// loaded the row.
		Checkpoint: at, CheckpointKeyedTo: checkpoint.KeyedTo, CheckpointStoredAt: checkpoint.StoredAt, NewestStoredAt: checkpoint.NewestAt,
		CheckpointOpener: checkpoint.Opener,
		// The same stream read by position: how the applier establishes
		// that the log still holds the record it consumed at its checkpoint.
		Log: appendTo, Removed: s.removedOf(domain),
		StreamCreatedAt: created, Metrics: s.metrics,
		// The epoch as a source, read per batch: the runner is built once
		// and outlives every activation ([statelog.RunnerDeps.Epoch]).
		Epoch: s.epoch,
		// A record this node would not authenticate reaches the company's
		// audit feed as well as this node's log.
		Witness: s.witness,
		// Who this node is and whom the fleet evicted name the remedy for
		// a record from a generation these rows never entered. The log is
		// read through its verifier: it holds signed frames (ADR-0031),
		// whose signature the probe would read as an unreadable eviction.
		NodeID: s.nodeID,
		Evicted: func(ctx context.Context, node string) (bool, error) {
			gone, readErr := s.goneOn(ctx, domain, spec,
				statelog.StandingOf(appendTo, verifier), []string{node}, false)
			return gone[node], readErr
		},
		// Until a beat held the rows against the log, and the usage rows that lost, kept before the
		// first record can replace them.
		Before: s.before(domain, func(ctx context.Context) error { return running.awaitsHeld(ctx) }),
		// The first drain ends `unhydrated`, the snapshot loop's commonest
		// boot skip ([stateLog.snapshotNudge]), and wakes the usage
		// publisher ([stateLog.onDrained]).
		OnDrained: s.onDrained(domain),
		// Every time the loop comes level: the seat-claim gate's watch
		// ([stateLog.levelHook]).
		OnLevel: s.levelHook(domain),
		// No logger here or at any statelog constructor: an absent one is
		// the framework's `component=statelog` logger.
	})
	if err != nil {
		return nil, fmt.Errorf("engine: build %s's applier: %w", domain.Name(), err)
	}
	unread := place.Unread
	unheld := unled || unread != nil
	// And the record these rows lack, which the first verdict may ask for before
	// the loop has loaded it.
	if err = runner.RefreshDeferred(ctx); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("engine: read what %s's rows lack: %w", domain.Name(), err)
		}
		unread, unheld = cmp.Or(unread, err), true
	}
	switch {
	case unread != nil:
		// NOTHING IS JUDGED ON NO PLACE: the beat does it once the loop has read the row. Nor is anything asked of what
		// this node had read ([stateLog.asksUnheard]): a row that can't be read is still one that it wrote.
		runner.Unplaced(ctx, unread)
	case !unled:
		// Where the log ends, against the checkpoint the loop will load, at boot
		// before any write reaches the publisher: a broker restored from an older
		// copy is met at boot and keeps its stream's creation instant, so the
		// runner's `created` comparison passes. Read end-first, and sound: nothing
		// writes the checkpoint row between the two reads, and on a healthy log
		// the end only grows.
		s.observeEnd(ctx, domain.Name(), runner, runner.Stance(), stats.LastSeq)
		// Whether this node had read more than both hold. FIRST, under the consumers' ceiling: what verifies the
		// checkpoint below it can outlast that.
		unheld, err = whileLed(provisionCtx, appendTo, func(asking context.Context) error {
			return s.judgeRead(asking, domain, runner, appendTo, s.knownReads(domain))
		})
		if err != nil {
			return nil, err
		}
		if unheld {
			break
		}
		// And whether the log still holds, at that checkpoint, the record the row
		// names: a restored broker written past this node's rows ends at or past
		// the checkpoint, so the end reading finds nothing. Through the runner,
		// which also recalls a divergence recorded before a restart. An unreadable
		// log or estate is warned of and left to the loop, which will not apply
		// past the checkpoint before answering it.
		if unheld, err = s.unheldAtCheckpoint(ctx, domain.Name(), appendTo, runner); err != nil {
			return nil, fmt.Errorf("engine: verify %s's checkpoint: %w", domain.Name(), err)
		}
	}
	if unheld && unread == nil {
		// BY A LEADER'S WORD ALONE, all three above: a member's own copy may end before
		// these rows and prove nothing by it, and asking on for a leader would hold the start
		// up for a lookup's time at each log. Without one all three are left to the first
		// heartbeat that hears one, and until then these rows stay as they are and serve nothing
		// ([runningLog.unverified]). What no later start could find is written down now.
		if err = s.asksUnheard(provisionCtx, domain, at); err != nil {
			return nil, err
		}
	}

	reserve, err := reserveFor(domain, spec, appendTo)
	if err != nil {
		return nil, err
	}
	index, err := s.indexFor(domain, spec, appendTo, runner, signer, reserve)
	if err != nil {
		return nil, err
	}
	publisher, evicted, err := s.publisherFor(domain, spec, appendTo, runner, reserve, index)
	if err != nil {
		return nil, err
	}

	running = &runningLog{
		domain: domain, spec: spec,
		runner: runner, publisher: publisher,
		log: appendTo, consumer: consumer, evicted: evicted, reserve: reserve,
		verifier: verifier, signer: signer,
	}
	running.unverified.Store(unheld)
	running.unjudged.Store(unheld) // Nor what it had read ([stateLog.judgesReadAgain]).
	if unheld {
		running.heldAgainst = make(chan struct{})
	}
	// After the struct exists: the reader's health closure reads through it,
	// and one built first would report progress as never observed.
	if running.reader, err = s.readerFor(domain, spec, index, runner, running); err != nil {
		return nil, err
	}
	// The loop starts in [stateLog.launchAppliers], after every domain is
	// built; an adoption calls it again too.
	return running, nil
}

// publisherFor builds one domain's write authority. The fence and gates come
// off the domain's register entry: the tracker's fence reads its eviction rows
// and its gates a deletion marker, while the usage domain gates nothing and
// fences only a day the log holds no record of (what an evicted node's seats did
// still counts). It also returns the domain's eviction reader, so readiness asks the
// write path's question of the same row.
func (s *stateLog) publisherFor(domain statelog.Domain, spec statelog.StreamSpec,
	appendTo *jetstream.DomainLog, runner *statelog.Runner, reserve *statelog.Reserve,
	index *statelog.ReadIndex) (*statelog.Publisher, func(context.Context) (bool, error), error) {

	return s.publisherOver(domain, spec, appendTo, appendTo, runner, reserve, index)
}

// reserveFor is the gate reserve on one domain's log, reading usage from the
// broker's stream state; nil for a log that keeps none. One per log, shared by
// the write authority and the read index, since its budget is everything this
// node has in flight there. Whether a log keeps one derives from
// [statelog.ReservationOf], not a second answer on the register entry.
func reserveFor(domain statelog.Domain, spec statelog.StreamSpec,
	appendTo *jetstream.DomainLog) (*statelog.Reserve, error) {
	if !statelog.ReservationOf(domain).Kept {
		return nil, nil
	}
	reserve, err := statelog.NewReserve(spec,
		func(ctx context.Context) (statelog.Usage, error) {
			stats, err := appendTo.Stats(ctx)
			if err != nil {
				return statelog.Usage{}, err
			}
			return statelog.Usage{Bytes: stats.Bytes, MaxBytes: stats.MaxBytes}, nil
		})
	if err != nil {
		return nil, fmt.Errorf("engine: build %s's gate reserve: %w", domain.Name(), err)
	}
	return reserve, nil
}

// publisherOver is [stateLog.publisherFor] with the appender named apart from
// the log whose ends its fence reads, so a case can see exactly what reached
// the broker.
func (s *stateLog) publisherOver(domain statelog.Domain, spec statelog.StreamSpec,
	publishTo statelog.Appender, appendTo *jetstream.DomainLog, runner *statelog.Runner, reserve *statelog.Reserve,
	index *statelog.ReadIndex) (*statelog.Publisher, func(context.Context) (bool, error), error) {

	entry, found := registrationFor(domain.Name())
	if !found {
		return nil, nil, fmt.Errorf("engine: domain %q is not registered, so this "+
			"build has no write authority for its log", domain.Name())
	}
	return s.publisherFrom(entry, spec, publishTo, appendTo, runner, reserve, index)
}

// publisherFrom is [stateLog.publisherOver] over one register entry, so a test
// can hand it an entry the shipped register lacks: a write authority short of a
// seam must be refused here, before the domain starts.
func (s *stateLog) publisherFrom(entry registration, spec statelog.StreamSpec,
	publishTo statelog.Appender, appendTo *jetstream.DomainLog, runner *statelog.Runner, reserve *statelog.Reserve,
	index *statelog.ReadIndex) (*statelog.Publisher, func(context.Context) (bool, error), error) {

	domain := entry.Domain
	if entry.NewSeams == nil {
		return nil, nil, fmt.Errorf("engine: domain %q is registered and has no "+
			"write authority, so nothing could ever append to its log",
			domain.Name())
	}
	signer, err := s.signerFor(domain)
	if err != nil {
		return nil, nil, err
	}
	verifier, err := s.verifierFor(domain)
	if err != nil {
		return nil, nil, err
	}
	deps := statelog.Deps{
		// Every append is signed (ADR-0031): every applier refuses a record
		// that is not a frame this deployment's keyring opens.
		Domain: domain, Spec: spec, Signer: signer,
		Log:    s.watchesEnd(publishTo, domain.Name(), runner),
		Waiter: runner, NodeID: s.nodeID,
		// The same log read by position through its verifier: decoding the
		// raw frame would read every record as nobody's.
		Records:   statelog.VerifiedLog{Log: appendTo, Verifier: verifier},
		Standings: appendTo,
		Index:     index,
		Peers:     s.lastStandsOn(domain),
		// The rules its reanchors void records by, the runner's own, so a
		// write they dropped is refused under them.
		Voids: runner,
		// The runner is the identity, as it is the waiter: the health refuses
		// on exactly what the writes refuse on. Emails wait for more ([emailIdentity]).
		Identity: s.identityFor(domain, runner),
		// Read fresh on every publish: a reanchor moves the generation under
		// a running process, and a stale stamp would read as safely stale.
		Generation: func() uint32 { return runner.Committed().Generation },
	}
	// A nil reserve stays a nil admission: a nil *Reserve in the interface
	// would read as a reserve given to a log that keeps none.
	if reserve != nil {
		deps.Admission = reserve
	}
	// The domain's own seams, off its register entry (statelogregister.go).
	seams, err := entry.NewSeams(s, spec, appendTo, runner)
	if err != nil {
		return nil, nil, fmt.Errorf("engine: build %s's read seam: %w", domain.Name(), err)
	}
	deps.Rows, deps.Fence, deps.Gates = seams.Rows, seams.Fence, seams.Gates
	publisher, err := statelog.NewPublisher(deps)
	if err != nil {
		return nil, nil, fmt.Errorf("engine: build %s's write authority: %w", domain.Name(), err)
	}
	return publisher, seams.Evicted, nil
}

// endWatcher takes the broker's answer to this node's own append for a reading of the log's end. A NEW record's sequence is one
// past where the log ended, so one at or below what these rows had read before shows that they aren't this log's, without
// another read. Every later write is refused then, until a heartbeat has looked: whether the log was restored or built again
// this can't tell. It shows nothing once others wrote the log past these rows ([statelog.Runner.VerifyCheckpoint] does).
type endWatcher struct {
	statelog.Appender
	stands func() statelog.Stance
	past   func(ctx context.Context, at statelog.Stance, last uint64)
}

// watchesEnd is domain's log for whatever appends to it as the log goes on (the publisher, a read index's barrier, the trim's
// record), whose answers runner is told of. A reanchor's own record isn't watched: it is what adopts the log.
func (s *stateLog) watchesEnd(log statelog.Appender, domain string, runner *statelog.Runner) statelog.Appender {
	return endWatcher{Appender: log, stands: runner.Stance, past: func(ctx context.Context, at statelog.Stance, last uint64) {
		s.observeEnd(ctx, domain, runner, at, last)
	}}
}

// Append is the log's own. A collapsed duplicate says where an EARLIER record stands, so it is no reading.
func (w endWatcher) Append(ctx context.Context, subject, msgID string, expect *uint64, body []byte) (uint64, bool, error) {
	before := w.stands()
	seq, duplicate, err := w.Appender.Append(ctx, subject, msgID, expect, body)
	if err == nil && !duplicate && seq > 0 && seq <= max(before.At.Seq, before.Opener.Seq) {
		w.past(context.WithoutCancel(ctx), before, seq-1)
	}
	return seq, duplicate, err
}

// barrierEncoder is how a domain writes the framework's barrier as a record on
// its own log, or nil for a domain that has none. A domain without one gets no
// read index and so no `linearizable`, correct for reads that make no freshness
// claim (the compacted usage days). [checkRegister] refuses an entry that
// states neither ([registration.Barrier]).
func barrierEncoder(domain statelog.Domain) func(statelog.Envelope) ([]byte, error) {
	entry, _ := registrationFor(domain.Name())
	return entry.Barrier
}

// trimmedEncoder is how a domain writes the trim's trimmed record (ADR-0080) on
// its own log, or nil for a domain whose log writes no anchor (the compacted
// usage) ([registration.Trimmed]). [checkRegister] refuses an
// encoder that disagrees with [statelog.WritesAnchors], and
// TestEveryLogThatWritesAnchorsHasATrimmedRecord holds every domain to it, so
// anchors with no encoder fail rather than growing an anchor per subject.
func trimmedEncoder(domain statelog.Domain) func(statelog.Envelope) ([]byte, error) {
	entry, _ := registrationFor(domain.Name())
	return entry.Trimmed
}

// indexFor is the quorum-committed barrier of one domain's log, which its reads and
// its writes prove the log's end by, and nil for a domain [barrierEncoder] doesn't know.
// Absent and deliberately absent must be told apart: a forgotten domain was a working
// node that quietly refused its strongest read level.
func (s *stateLog) indexFor(domain statelog.Domain, spec statelog.StreamSpec, appendTo *jetstream.DomainLog,
	runner *statelog.Runner, signer *recordseal.Signer, reserve *statelog.Reserve) (*statelog.ReadIndex, error) {

	encode := barrierEncoder(domain)
	if encode == nil {
		return nil, nil
	}
	// Signed like every record, and admitted through the gate reserve: a
	// barrier bypassing it would spend the room a node gate is promised.
	var admission statelog.Admission
	if reserve != nil {
		admission = reserve
	}
	index, err := statelog.NewReadIndex(domain, spec, s.watchesEnd(appendTo, domain.Name(), runner), appendTo.Members,
		signer, admission, encode, func() uint32 { return runner.Committed().Generation }, s.metrics)
	if err != nil {
		return nil, fmt.Errorf("engine: build %s's read index: %w", domain.Name(), err)
	}
	return index, nil
}

// readerFor builds a domain's read authority: the four levels, the refusal
// ladder, the coverage probe and the barrier a linearizable read waits through
// ([stateLog.indexFor]).
func (s *stateLog) readerFor(domain statelog.Domain, spec statelog.StreamSpec,
	index *statelog.ReadIndex, runner *statelog.Runner,
	running *runningLog) (*statelog.Reader, error) {

	reader, err := statelog.NewReader(statelog.ReaderDeps{
		Domain: domain,
		Spec:   spec,
		DB:     s.estate().Reader(),
		Index:  index,
		Waiter: runner,
		// Assembled on every read: a captured value would freeze the
		// refusals. The two remote terms (published floors, log ends) are
		// served from memory, re-read off the read's path once
		// [servingRecheck] old and never past [statelog.FloorCacheStale] or
		// [endsStale] ([stateLog.servedHealth]), or every read would queue
		// on a broker round trip. Under [stateLog.run], since the closure
		// outlives the boot context. An error is a readiness nobody could
		// read ([statelog.UnreadRefusal]); an unrefreshed floor is an aged one
		// (`floor_unknown`).
		Health: func() (statelog.Health, error) {
			return s.servedHealth(s.run, running)
		},
		Drain:   runner.Drain,
		NamedBy: runner.NamedBy,
		Metrics: s.metrics,
	})
	if err != nil {
		return nil, fmt.Errorf("engine: build %s's read authority: %w", domain.Name(), err)
	}
	return reader, nil
}

// trimFloor is the published floor for one domain at the caller's generation:
// the first sequence every node must hold. It is [coord.TrimFloor.Floor],
// which never moves down within a generation and is written before the purge
// it licenses; not a minimum over positions (includes the reader) nor TrimTo
// (zero on a blocked tick), either of which cleared the node a fence exists to
// refuse. A reader that must survive the next trim takes the higher of this and
// the stream's first sequence; one asking whether a replay is possible takes
// the stream's alone ([statelog.FloorReplaying]). Unknown refuses: failing open
// is a lost update. Read on the write's path after the write's read of its
// subject (statelog's floor theorem), so never from memory
// ([coord.FloorRegister.Floor]).
func (s *stateLog) trimFloor(ctx context.Context, domain statelog.Domain, generation uint32) (uint64, error) {
	var created time.Time
	if running := s.Domain(domain.Name()); running != nil && running.runner != nil {
		created = running.runner.StreamCreatedAt()
	}
	return readFloorsOf(ctx, s.fleet, []string{domain.Name()}).floor(domain, generation, created)
}

// ofAnotherStream is whether floor was published for another stream of its log than the one
// created at created, whose numbers it says nothing of. Where either is unnamed it is not,
// as an unknown refuses.
func ofAnotherStream(floor coord.TrimFloor, created time.Time) bool {
	return statelog.IdentityOf(floor.RemovedFrom, created, true) == statelog.StreamRecreated
}

// publishedFloors is one read of the fleet's published trim floors for every
// domain a caller judges at one instant ([stateLog.judgeCopy], ADR-0079): per
// domain, its row, no row, or why it could not be read. Each domain by its key
// ([readFloorsOf]), never a listing of the register, which is an index and a pass
// over every row beside one request a key, and fails whole where one part of it does
// (`BenchmarkAFloorRead`, internal/coord/kv). A bad row or a timed-out request
// fails that key alone ([publishedFloors.row]); only a reader needing every
// domain at once (the join) refuses on any unread.
type publishedFloors struct {
	// domains is each domain the read asked about, and what its key said.
	// A domain not asked about is absent, NEVER read as a trim that has never
	// run: [publishedFloors.row] refuses it.
	domains map[string]domainFloor

	// at is when the read landed: the instant the floor was known, which a
	// health built from it stamps ([statelog.Floor.ReadAt]), however long
	// after it the health was assembled.
	at time.Time
}

// errNoFloorStore is the cause every domain's floor read carries on a node
// handed no coordination store ([readFloorsOf]).
var errNoFloorStore = errors.New("this node has no coordination store to read a " +
	"published floor from")

// domainFloor is what one domain's key answered: its row, no row, or why it
// could not be read.
type domainFloor struct {
	row   coord.TrimFloor
	found bool
	err   error
}

// readFloors reads every registered domain's published floor once, keeping
// each that answered for later served reads ([stateLog.servedFloor]).
func (s *stateLog) readFloors(ctx context.Context) publishedFloors {
	read := readFloorsOf(ctx, s.fleet, registeredNames())
	for domain, got := range read.domains {
		if got.err == nil {
			s.floorMemos.of(domain).store(read.only(domain), read.at)
		}
	}
	return read
}

// readFloorsOf reads the published floor of each of domains, one key read a
// domain, all at once: every [publishedFloors] comes from here. No fleet is
// every domain unread ([errNoFloorStore]), never "no row": a node with no
// coordination store holds no floor, which is not a trim that has never run.
func readFloorsOf(ctx context.Context, fleet coord.Fleet, domains []string) publishedFloors {
	if fleet == nil {
		out := publishedFloors{domains: make(map[string]domainFloor, len(domains)), at: time.Now()}
		for _, domain := range domains {
			out.domains[domain] = domainFloor{err: fmt.Errorf("engine: read %s's published "+
				"trim floor: %w", domain, errNoFloorStore)}
		}
		return out
	}
	got := make([]domainFloor, len(domains))
	var wg sync.WaitGroup
	for i, domain := range domains {
		wg.Go(func() {
			row, found, err := fleet.Floor(ctx, domain)
			if err != nil {
				err = fmt.Errorf("engine: read %s's published trim floor: %w", domain, err)
			}
			got[i] = domainFloor{row: row, found: found, err: err}
		})
	}
	wg.Wait()
	out := publishedFloors{domains: make(map[string]domainFloor, len(domains)), at: time.Now()}
	for i, domain := range domains {
		out.domains[domain] = got[i]
	}
	return out
}

// row is domain's published row out of this read: the row and true, false
// where the trim has never written one, or the error its key's read failed
// with; also an error for a domain never asked about, which is not a domain
// without a floor.
func (p publishedFloors) row(domain string) (coord.TrimFloor, bool, error) {
	got, asked := p.domains[domain]
	if !asked {
		return coord.TrimFloor{}, false, fmt.Errorf("engine: %s's published trim "+
			"floor was not read — a floor nobody asked for is not one the trim has "+
			"never written", domain)
	}
	return got.row, got.found, got.err
}

// floor is domain's floor at generation out of this read ([floorFor]), for rows of the
// stream created at created; an unreadable key is the error, refusing that domain alone.
//
// ONE OF A LOG DELETED SINCE IS NO FLOOR. One of a log built since counts by its number:
// the fleet went on there and these rows did not, which a generation above theirs refuses.
//
// ON A LOG THAT CLAIMS NO IDENTITY the nodes stand at different generations of
// one stream, whose sequences are one space, so a floor published above generation
// counts as it stands. FOR EVERY READER: refused by any one of them, a node that
// had nothing to re-anchor could serve, write and donate nothing for good.
func (p publishedFloors) floor(domain statelog.Domain, generation uint32, created time.Time) (uint64, error) {
	row, found, err := p.row(domain.Name())
	if err != nil {
		return 0, err
	}
	if !domain.ClaimsIdentity() {
		generation = max(generation, row.Generation)
	}
	deleted := ofAnotherStream(row, created) && row.RemovedFrom.Before(created)
	return floorFor(row, found && !deleted, domain.Name(), generation)
}

// removed is what the trim removed of domain's stream created at created and ending at
// last ([coord.TrimFloor.Removed]).
//
// NOTHING where the row is about a deleted stream: every tick names the stream, and what it
// is about to remove, before it purges any. UNSTATED where there is no row, since one that
// somebody removed looks the same as one never written; where it names no stream; and where
// its number stands past the log's end, which came back shorter since ([nextRemoved]).
func (p publishedFloors) removed(domain string, created time.Time, last uint64) (statelog.Removed, error) {
	row, found, err := p.row(domain)
	switch {
	case err != nil:
		return statelog.Removed{Unstated: true}, err
	case found && ofAnotherStream(row, created):
		return statelog.Removed{}, nil
	case !found, row.RemovedFrom.IsZero(), row.Removed > last+1:
		return statelog.Removed{Unstated: true}, nil
	}
	return statelog.Removed{Below: row.Removed, NewestAt: row.RemovedAt, LeftAt: row.LeftAt}, nil
}

// trimWord is what the trim says of domain's log, for whoever compares rows with it.
func (s *stateLog) trimWord(domain statelog.Domain) statelog.TrimWord {
	return statelog.TrimWord{Of: s.removedOf(domain), Exact: domain.ClaimsIdentity()}
}

// removedOf reads it. On a log that claims an identity the row's instant is the last removed
// record's, not the newest one's ([edgeAt]).
//
// A ROW THAT DOES NOT DECODE IS ONE THAT HAS NOT SAID, and no error: it stays until
// a trim writes it anew ([coord.ErrFloorUnreadable]), and until then an applier would apply nothing.
func (s *stateLog) removedOf(domain statelog.Domain) statelog.RemovedOf {
	name := domain.Name()
	return func(ctx context.Context, created time.Time, last uint64) (statelog.Removed, error) {
		gone, err := readFloorsOf(ctx, s.fleet, []string{name}).removed(name, created, last)
		if domain.ClaimsIdentity() {
			gone.LastAt, gone.NewestAt = gone.NewestAt, time.Time{}
		}
		if errors.Is(err, coord.ErrFloorUnreadable) {
			return statelog.Removed{Unstated: true}, nil
		}
		return gone, err
	}
}

// reach is the first sequence a copy of domain has to replay from, beside the log's own:
// the published floor or, on a log each node re-anchors for itself, what the trim removed
// of the stream created at created and ending at last.
//
// NOT THE FLOOR THERE. Such a floor also follows the log's start past a replaced record,
// and outlives the history it is of: a log restored from an older copy starts lower again
// and may already end above it, so it would refuse a copy that can read every record. On a
// log never restored the two agree, beside where the log starts.
func (p publishedFloors) reach(domain statelog.Domain, generation uint32, created time.Time, last uint64) (uint64, error) {
	if domain.ClaimsIdentity() {
		return p.floor(domain, generation, created)
	}
	gone, err := p.removed(domain.Name(), created, last)
	return gone.Below, err
}

// unread is why every unreadable domain failed, joined in name order; nil when
// every key answered. For a reader that needs every domain at once.
func (p publishedFloors) unread() error {
	var errs []error
	for _, domain := range slices.Sorted(maps.Keys(p.domains)) {
		if err := p.domains[domain].err; err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// unsaid is this read with each damaged row ([coord.ErrFloorUnreadable]) as one that is there and says nothing: no floor,
// and what was removed [statelog.Removed.Unstated], never nothing. damaged is what is wrong with each. For whoever goes on
// beside such a row: a start, a snapshot to take or to go back to, a backup, and the trim that writes it anew. A row nobody could ask for stays an error.
func (p publishedFloors) unsaid() (said publishedFloors, damaged map[string]error) {
	said, damaged = publishedFloors{domains: maps.Clone(p.domains), at: p.at}, map[string]error{}
	for domain, got := range p.domains {
		if errors.Is(got.err, coord.ErrFloorUnreadable) {
			row := coord.TrimFloor{Domain: domain, Version: got.row.Version}
			said.domains[domain], damaged[domain] = domainFloor{row: row, found: true}, got.err
		}
	}
	return said, damaged
}

// only is this read narrowed to one domain, as its read memo holds it.
func (p publishedFloors) only(domain string) publishedFloors {
	got, asked := p.domains[domain]
	if !asked {
		return publishedFloors{at: p.at}
	}
	return publishedFloors{domains: map[string]domainFloor{domain: got}, at: p.at}
}

// floorOf is [stateLog.trimFloor] for one domain as a write fence reads it: at
// the generation of the cursor the fence compares ([statelog.Snap.Checkpoint]),
// not the applier's live one, which an adoption can move into another sequence
// space between snapshot and check; [floorFor] then refuses.
func (s *stateLog) floorOf(domain statelog.Domain) func(context.Context, uint32) (uint64, error) {
	return func(ctx context.Context, generation uint32) (uint64, error) {
		return s.trimFloor(ctx, domain, generation)
	}
}

// floorFor is the floor's arithmetic over one domain's key, table-tested apart:
//
//   - No record: the trim has licensed nothing. Zero.
//   - A record at a lower generation names a dead number space. Zero: the
//     stream's first sequence, which readers take beside it
//     ([stateLog.trimFloor]), covers a purge that raced a reanchor; unknown
//     would refuse every zero-expectation write for a trim interval.
//   - A record at a higher generation: this node is on the dead space. Unknown.
//   - Otherwise the record's Floor, never TrimTo, which is zero while the trim
//     is blocked and falls with the counted minimum.
func floorFor(row coord.TrimFloor, found bool, domain string, generation uint32) (uint64, error) {
	switch {
	case !found, row.Generation < generation:
		return 0, nil
	case row.Generation > generation:
		return 0, &floorAheadError{domain: domain, floor: row.Generation, node: generation}
	}
	return row.Floor, nil
}

// floorAheadError is a floor published at a later generation of domain's log than
// this node's rows are at: the fleet re-anchored the log and this node did not. Its
// own type, since `log_stopped` judges that ([floorWatch.unread]) and never a key
// that could not be read.
type floorAheadError struct {
	domain      string
	floor, node uint32
}

func (e *floorAheadError) Error() string {
	return fmt.Sprintf("engine: the published floor for %s is at generation "+
		"%d and this node is on %d — this node's positions name a sequence "+
		"space the fleet has left, so nothing it holds can be compared "+
		"against the floor", e.domain, e.floor, e.node)
}

// Unwrap says which fault it is to the write fence ([statelog.ZeroFence]).
func (e *floorAheadError) Unwrap() error { return statelog.ErrFloorAhead }

// logEndsOf is a domain log's two ends as the write fences read them beside
// [stateLog.trimFloor]. The first end may only raise the floor (a stale answer
// is lower than the truth, [statelog.Health.FirstSeq]); it tells a node below
// the log from one replaying to the floor. The last end says this node is on
// this log at all: a checkpoint past it is refused. Unreadable refuses. It also
// hands the stream's identity and the end to the runner, which the publisher
// asks before appending, and compares the record at the runner's checkpoint, so
// a log rebuilt, or restored and written past these rows, since the last
// heartbeat is refused within a zero-expectation write
// ([statelog.Fence.ClearForZero]).
func (s *stateLog) logEndsOf(domain string, l *jetstream.DomainLog,
	runner *statelog.Runner) func(context.Context) (statelog.LogEnds, error) {

	return func(ctx context.Context) (statelog.LogEnds, error) {
		// Where the runner stands before the read: the only order in which
		// the pair says anything ([statelog.Runner.ObserveEnd]).
		stance := runner.Stance()
		stats, err := l.Stats(ctx)
		if err != nil {
			return statelog.LogEnds{}, fmt.Errorf("engine: read the log's ends: %w", err)
		}
		s.observeStream(ctx, domain, runner, stance, stats)
		// A restored log written past this node's rows has ends that say nothing.
		ends := statelog.LogEnds{First: stats.FirstSeq, Last: stats.LastSeq}
		established, err := runner.VerifyCheckpointWithin(ctx, ends)
		if established != nil {
			s.logDiverged(ctx, domain, established)
		}
		if err != nil {
			return statelog.LogEnds{}, fmt.Errorf("engine: compare the log with the record at this node's "+
				"checkpoint: %w", err)
		}
		return ends, nil
	}
}

// Readmissible is the node gate's judgement of a readmission: whether an
// evicted node has fallen below a floor it would be counted against again,
// asked once per gesture before any log is written ([NodeGate.Readmit]). Here
// because this object holds all three inputs (positions register, published
// floors, every log), and each bound is read at the generation open on its log
// ([stateLog.readmissionBound]), which can be past this node's rows.
// Every identity-claiming domain (only they drop an evicted node's writes); each
// input read once, the register first, so that what a node does after it still shows on the logs, and judged together. Every failed read refuses
// ([ReadmissionUnjudged]): an unlisted register is not one without the node.
//
// Force goes past what [statelog.PermitReadmission] says it does, and what it went past is answered.
func (s *stateLog) Readmissible(ctx context.Context, nodeID string, force bool) ([]*statelog.ReadmissionRefusal, error) {
	unjudged := func(err error) ([]*statelog.ReadmissionRefusal, error) {
		return nil, &ReadmissionUnjudged{Node: nodeID, Err: err}
	}
	if s == nil || s.fleet == nil {
		return unjudged(errors.New("this node reads no positions register, so it " +
			"cannot tell where the node stands against the trim floor"))
	}
	register, unread, err := s.fleet.ReadablePositions(ctx)
	if err != nil {
		return unjudged(fmt.Errorf("read the positions register: %w", err))
	}
	bounds, failed := s.readmissionBounds(ctx, s.readFloors(ctx), register, unread)
	return permitsReadmission(nodeID, register, unread, bounds, failed, force)
}

// readmissionBounds is [stateLog.readmissionBound] of every log that drops an evicted node's writes, asked at once. Each log's floor
// is its own: one that can't be read leaves every readmission unjudged, naming the first such log. So does one whose evictions
// can't be, where a readmission turns on who counts ([statelog.ReadmissionBound.Counts]).
func (s *stateLog) readmissionBounds(ctx context.Context, floors publishedFloors, register []coord.NodePositions,
	unread []string) ([]statelog.ReadmissionBound, *ReadmissionUnjudged) {

	running := slices.DeleteFunc(slices.Clone(s.running()), func(r *runningLog) bool { return !r.domain.ClaimsIdentity() })
	bounds, errs := make([]statelog.ReadmissionBound, len(running)), make([]error, len(running))
	var asks sync.WaitGroup
	for i, on := range running {
		asks.Go(func() {
			if bounds[i], errs[i] = s.readmissionBound(ctx, on, floors); errs[i] != nil {
				return
			}
			errs[i] = bounds[i].Counts(s.nodeID, register, unread, func(nodes []string) (map[string]bool, error) {
				return s.evictedOn(ctx, on.domain, on.spec, on.standing(), nodes)
			})
		})
	}
	asks.Wait()
	for i, err := range errs {
		if err != nil {
			return nil, &ReadmissionUnjudged{Log: running[i].domain.Name(), Behind: errors.Is(err, statelog.ErrFloorAhead),
				Err: fmt.Errorf("read its readmission bound: %w", err)}
		}
	}
	return bounds, nil
}

// permitsReadmission is [statelog.PermitReadmission] as the gate answers it, over [stateLog.readmissionBounds], failed where they
// couldn't be read. AN ANSWER THAT NAMES SEVERAL NODES asks it of each over one reading.
func permitsReadmission(nodeID string, register []coord.NodePositions, unread []string, bounds []statelog.ReadmissionBound,
	failed *ReadmissionUnjudged, force bool) ([]*statelog.ReadmissionRefusal, error) {

	if slices.Contains(unread, nodeID) { // another's says nothing of this one
		return nil, &ReadmissionUnjudged{Node: nodeID, RowUnread: true, Err: coord.ErrPositionsUnreadable}
	}
	if failed != nil {
		on := *failed
		on.Node = nodeID
		return nil, &on
	}
	past, permitted := statelog.PermitReadmission(nodeID, register, bounds, force)
	// A log the fleet re-anchored and this node hasn't caught up on cannot be
	// judged: told to the operator with the node to ask instead, not answered
	// as a fault with the remedy in this node's log alone.
	var behind *statelog.ReanchorNotApplied
	if errors.As(permitted, &behind) {
		return nil, &ReadmissionUnjudged{Node: nodeID, Log: behind.Domain, Behind: true,
			Err: permitted}
	}
	return past, permitted
}

// logHolders is which nodes have everything of one state log ([statelog.HoldsAll]), by id, and why that can't be told of
// each, nil where it can.
type logHolders struct {
	log    string
	nodes  map[string]bool
	unread error
}

// Holders is that of every log this node runs, by what the nodes say in rows. ONE THAT CAN'T BE JUDGED IS SO ALONE, and holds
// no other up: they are asked about at once, two or three round trips each.
func (s *stateLog) Holders(ctx context.Context, rows []coord.NodePositions) []logHolders {
	running, floors := s.running(), s.readFloors(ctx)
	out := make([]logHolders, len(running))
	var asks sync.WaitGroup
	for i, on := range running {
		asks.Go(func() {
			out[i] = logHolders{log: on.domain.Name(), nodes: make(map[string]bool, len(rows))}
			bound, err := s.dataBound(ctx, on, floors)
			if err != nil {
				out[i].unread = err
				return
			}
			for _, row := range rows {
				if !on.domain.ClaimsIdentity() {
					bound.Generation = row.Domains[bound.Domain].Generation
				}
				if out[i].nodes[row.NodeID], err = statelog.HoldsAll(row, bound); err != nil {
					out[i].unread = err
				}
			}
		})
	}
	asks.Wait()
	return out
}

// dataBound is what a node has to hold to have everything of running's log. ONE THAT EACH NODE FOLLOWS FROM ITS OWN ROWS is at a
// generation of each one's own, and only what the log still holds says who has the rest.
func (s *stateLog) dataBound(ctx context.Context, running *runningLog, floors publishedFloors) (statelog.ReadmissionBound, error) {
	if running.domain.ClaimsIdentity() {
		return s.readmissionBound(ctx, running, floors)
	}
	stats, err := running.log.Stats(ctx)
	if err != nil {
		return statelog.ReadmissionBound{}, &logUnread{log: running.domain.Name(), err: err}
	}
	return statelog.ReadmissionBound{Domain: running.domain.Name(), First: stats.FirstSeq, StreamCreatedAt: stats.CreatedAt}, nil
}

// logUnread is a state log whose ends the broker didn't say.
type logUnread struct {
	log string // its domain
	err error
}

func (u *logUnread) Error() string {
	return "engine: read " + u.log + "'s first surviving sequence: " + u.err.Error()
}
func (u *logUnread) Unwrap() error { return u.err }

// unled is whether no server that leads the log answered.
func (u *logUnread) unled() bool {
	return errors.Is(u.err, context.DeadlineExceeded) || errors.Is(u.err, jsapi.ErrLeaderless)
}

// readMoreOf is [stateLog.ReadMore], and nothing on a node that keeps no state logs, where [Engine.holdersOfData] says so.
func (e *Engine) readMoreOf(ctx context.Context, rows []coord.NodePositions, ids []string) map[string]readMore {
	s, err := e.stateLogOf()
	if err != nil {
		return nil
	}
	return s.ReadMore(ctx, rows, e.standingEvictions(ctx, s, ids), ids)
}

// holdersOfData is [stateLog.Holders], and the one answer that nobody can tell on a node that keeps no state logs.
func (e *Engine) holdersOfData(ctx context.Context, rows []coord.NodePositions) []logHolders {
	s, err := e.stateLogOf()
	if err != nil {
		return []logHolders{{unread: err}}
	}
	return s.Holders(ctx, rows)
}

// readmissionBound is what running's log and the floor published for it say a node has to
// hold ([statelog.ReadmissionBound]), at the generation that stands open on the log. NOT THE ONE THIS
// NODE RUNS IT AT: a peer that re-anchored past these rows is compared with the floor of its
// own generation, and in a fleet of two nobody else could take its eviction back.
func (s *stateLog) readmissionBound(ctx context.Context, running *runningLog,
	floors publishedFloors) (statelog.ReadmissionBound, error) {

	stats, err := running.log.Stats(ctx)
	if err != nil {
		return statelog.ReadmissionBound{}, &logUnread{log: running.domain.Name(), err: err}
	}
	bound := statelog.ReadmissionBound{Domain: running.domain.Name(), First: stats.FirstSeq, StreamCreatedAt: stats.CreatedAt}
	row, found, err := floors.row(running.domain.Name())
	if err != nil {
		return statelog.ReadmissionBound{}, err
	}
	trim := statelog.TrimSaid{First: stats.FirstSeq}
	if found && sameStream(row.RemovedFrom, stats.CreatedAt) {
		trim.Told, trim.Generation = true, row.Generation
	}
	if err = s.openGeneration(ctx, running, trim, &bound); err != nil {
		return statelog.ReadmissionBound{}, err
	}
	generation := bound.Generation
	bound.Floor, err = floors.floor(running.domain, generation, stats.CreatedAt)
	if err != nil {
		return statelog.ReadmissionBound{}, err
	}
	enc, err := generationEncoder(running.domain)
	if err != nil {
		return statelog.ReadmissionBound{}, err
	}
	bound.Openings, err = statelog.Openings(ctx, s.estate().Reader(), running.domain, running.spec, enc, running.standing(),
		running.runner.Committed().Generation, generation)
	if err != nil {
		return statelog.ReadmissionBound{}, err
	}
	return bound, nil
}

// openGeneration has bound say which generation of running's log stands open, on the stream that bound names, by what this
// node's rows stand at, what the log holds and trim ([statelog.ReadmissionBound.StandsAt]).
func (s *stateLog) openGeneration(ctx context.Context, running *runningLog, trim statelog.TrimSaid, bound *statelog.ReadmissionBound) error {
	stance := running.runner.Stance()
	if stance.Unread != nil {
		return &statelog.Telling{Say: fmt.Sprintf("this node's database can't say what its rows have of %s, and asking again "+
			"finds the same. The alarm `log_stopped` says what ends that, and another data node goes by its own rows", running.spec.Name),
			Err: fmt.Errorf("%w: %w", statelog.ErrNoPlace, stance.Unread)}
	}
	at := stance.At.Generation
	if !sameStream(stance.KeyedTo, bound.StreamCreatedAt) {
		at = 0 // numbered on a stream that is gone
	}
	enc, err := generationEncoder(running.domain)
	if err != nil {
		return err
	}
	openers, err := statelog.OpenedGenerations(ctx, running.domain, running.spec, enc, running.standing())
	if err != nil {
		return err
	}
	var dropped []uint32
	if len(openers) > 0 {
		rebuilt, err := s.rebuiltOf(ctx, running)
		if err != nil {
			return fmt.Errorf("engine: read which generations of %s apply nowhere: %w", running.domain.Name(), err)
		}
		dropped = rebuilt.Dropped
	}
	bound.StandsAt(at, openers, dropped, trim)
	return nil
}

// observeStream hands one live reading of a domain log's state to its runner
// (the creation instant, and the end paired with the [statelog.Runner.Stance]
// read before the broker was asked) and names what it changed. Shared by the
// heartbeat and the zero fence: whichever reads first writes the line.
func (s *stateLog) observeStream(ctx context.Context, domain string,
	runner *statelog.Runner, at statelog.Stance, stats jetstream.LogStats) {

	if recreated := runner.ObserveStream(stats.CreatedAt); recreated != nil {
		log.ErrorContext(ctx, "statelog_stream_recreated",
			"node", s.nodeID, "domain", domain,
			"live", stats.CreatedAt.UTC(),
			"error", recreated.Error(),
			"detail", "this domain's log was deleted and rebuilt under a running "+
				"node, so its sequences name a history this node's rows are not "+
				"keyed to; this node refuses every read and every write of it — "+
				"each refusal names `wrong_stream` — for as long as this process "+
				"runs against it, and an operator re-anchors it: crewlet retention "+
				"reanchor")
	}
	s.observeEnd(ctx, domain, runner, at, stats.LastSeq)
}

// observeEnd hands one reading of a domain log's end to its runner, paired with
// where it stood before the read (its checkpoint, and the barriers its loop
// reached past it, [statelog.Runner.ObserveEnd]), and names both transitions.
// The end reaching the checkpoint again is either a stale member corrected or
// a restored log written past it in another history; the end cannot tell, but
// the applier compares the record at the checkpoint before applying past it
// ([statelog.Runner.VerifyCheckpoint]), so the latter becomes
// `statelog_log_diverged`, a refusal that does not lift.
func (s *stateLog) observeEnd(ctx context.Context, domain string,
	runner *statelog.Runner, at statelog.Stance, last uint64) {

	established, reached := runner.ObserveEnd(at, last)
	switch {
	case established:
		log.ErrorContext(ctx, "statelog_ahead_of_log",
			"node", s.nodeID, "domain", domain,
			"checkpoint", at.At.Seq, "opener", at.Opener.Seq, "last_seq", last,
			"detail", "this node's checkpoint is past the log's end, or the record of "+
				"its last reanchor is (`opener`, 0 for one its rows have read), so its "+
				"rows hold what the log has never issued — a stream "+
				"rebuilt under it, or a broker restored from a copy older than "+
				"those rows; this node refuses every read and every write of it, "+
				"each naming `wrong_stream`, while the end stays below the "+
				"checkpoint, and an operator re-anchors it: crewlet retention "+
				"reanchor")
	case reached:
		log.WarnContext(ctx, "statelog_ahead_of_log_cleared",
			"node", s.nodeID, "domain", domain, "last_seq", last,
			"detail", "the log's end has reached this node's checkpoint again, so "+
				"its writes are no longer refused on it. If the earlier reading "+
				"came from a member that had not caught up, nothing was wrong. If "+
				"the broker was restored from an older copy and has since been "+
				"written past this checkpoint, the log holds another record at it: "+
				"the applier compares that record with the one it consumed there "+
				"before it applies anything past it, and a different one is "+
				"statelog_log_diverged — a refusal that does not lift")
	}
}

// checkpointVerifier is the runner's checkpoint verification, as boot and the
// heartbeat ask it.
type checkpointVerifier interface {
	VerifyCheckpoint(ctx context.Context) (established, err error)
}

// verifyCheckpoint asks v once and names what it found: a divergence whenever
// it established one, and apart from it a failure to read the log or to record
// the verdict. A divergence whose record failed is held all the same, and no
// later verification establishes it again, so a line skipped here is never
// written. Boot and the heartbeat share it. Its error is why it found neither.
func (s *stateLog) verifyCheckpoint(ctx context.Context, domain string, v checkpointVerifier) error {
	established, err := v.VerifyCheckpoint(ctx)
	if established != nil {
		s.logDiverged(ctx, domain, established)
	}
	if err != nil && ctx.Err() == nil {
		log.WarnContext(ctx, "statelog_checkpoint_unverified",
			"node", s.nodeID, "domain", domain, "error", err.Error(),
			"detail", "the record at this node's checkpoint could not be read, "+
				"or, where a trim removed it, what the trim's row says of it, "+
				"or a divergence found there could not be recorded in this "+
				"node's database, or read from it before the log was asked; "+
				"the applier asks again before it applies past the checkpoint, "+
				"and so does every heartbeat")
	}
	return err
}

// logDiverged names the one transition a divergence has: established. Never
// cleared by a later reading (a member behind the log holds no record, never
// another one); a reanchor or an adoption ends it. It names the verdict as
// [statelog.Runner.VerifyCheckpoint] found it, never a second reading of the
// runner, which a reanchor may already have cleared.
func (s *stateLog) logDiverged(ctx context.Context, domain string, established error) {
	log.ErrorContext(ctx, "statelog_log_diverged",
		"node", s.nodeID, "domain", domain,
		"error", established.Error(),
		"detail", "the log's record at this node's checkpoint is not the one it "+
			"consumed there, or the record of its last reanchor, which its rows had "+
			"still to read, is another node's: the broker was restored from a copy older than these "+
			"rows and has been written since at their checkpoint's sequence or below "+
			"it, so the log continues a history they are not. This node "+
			"applies nothing past its checkpoint, remembers the finding across a "+
			"restart, "+
			"refuses every read and every write of the domain naming "+
			"`wrong_stream`, and donates no snapshot of it; an operator re-anchors "+
			"it (crewlet retention reanchor) or replaces its "+
			"rows with a peer's")
}

// Established reports whether every domain whose health gates seat admission
// ([statelog.Domain.GatesSeatAdmission]) has one. A compacted domain's gap is a
// coverage number, and withholding seats over it would be the outage the
// number avoids. Admission only; whether a copy is WRONG is
// [stateLog.judgeCopy]'s (ADR-0079).
//
// WITHIN [servingRead], and no where it can't be told: a log without a leader answers nothing, while
// a pass over the seats waits for this, the first before the node is announced ([seat.Host.Start]).
// Every pass asks again.
func (s *stateLog) Established(ctx context.Context, strict bool) (bool, statelog.ReadRefusal) {
	if s == nil {
		return true, ""
	}
	ctx, cancel := context.WithTimeout(ctx, servingRead)
	defer cancel()
	gating := slices.DeleteFunc(s.running(), func(running *runningLog) bool {
		return !running.domain.GatesSeatAdmission()
	})
	for _, read := range s.readHealths(ctx, gating) {
		if read.err != nil {
			return false, statelog.UnreadRefusal(read.err)
		}
		if ok, refusal := read.health.Established(strict); !ok {
			return false, refusal
		}
	}
	return true, ""
}

// healthRead is one domain's health as one reading assembled it, or why it
// could not be.
type healthRead struct {
	running *runningLog
	health  statelog.Health
	err     error
}

// readHealths reads every one of runs' health at once, beside one read of the
// published floors ([stateLog.readFloors]), in runs' order.
func (s *stateLog) readHealths(ctx context.Context, runs []*runningLog) []healthRead {
	return readHealthsWith(ctx, runs, s.readFloors, s.observe)
}

// readHealthsWith is [stateLog.readHealths] over its two reads, separated so
// the concurrency is exercised without a broker. Each log is its own raft
// group, so logs are read at once: in series under one deadline, one
// leaderless group spent it and left every later log unread (ADR-0079's
// isolation). The floors are read beside the logs, since a health needs its
// floor only at the end ([floored]).
func readHealthsWith(ctx context.Context, runs []*runningLog,
	readFloors func(context.Context) publishedFloors,
	observe func(context.Context, *runningLog) (statelog.Health, error)) []healthRead {

	floors := make(chan publishedFloors, 1)
	go func() { floors <- readFloors(ctx) }()
	out := make([]healthRead, len(runs))
	var wg sync.WaitGroup
	for i, running := range runs {
		wg.Go(func() {
			// Each into its own slot: one log's answer or silence touches
			// no other's.
			h, err := observe(ctx, running)
			out[i] = healthRead{running: running, health: h, err: err}
		})
	}
	wg.Wait()
	read := <-floors
	for i := range out {
		if out[i].err != nil {
			continue
		}
		out[i].health, out[i].err = floored(out[i].health, out[i].running.domain, read)
	}
	return out
}

// judgeCopy judges this node's copy of every registered domain (ADR-0079) from
// one reading of each log's health and one read of the published floors
// ([stateLog.readHealths]). A wrong copy is taken out of service for that
// domain's operations alone ([localEstate.For]). Every domain is judged
// whatever it declares: [statelog.Domain.GatesSeatAdmission] decides only the
// seat copy ([estate.SeatCopy]). WRONG is rows that will not become right by
// applying more ([statelog.Health.Fault]: stopped, evicted, below the log,
// wrong stream, stalled, an undecodable record past [statelog.DeferralGrace]), or that can't say
// where they stand ([statelog.Runner.Lost]);
// being behind is admission's business ([stateLog.Established]). A health
// nobody could read is UNREAD, not wrong, and keeps its last verdict
// ([copyVerdict.carried]): an unreachable broker is when copies must answer.
func (s *stateLog) judgeCopy(ctx context.Context) copyVerdict {
	out := copyVerdict{domains: map[string]domainVerdict{}}
	if s == nil {
		// No state log, nothing to judge: every registered domain is sound
		// and answering.
		for _, domain := range registeredDomains() {
			out.domains[domain.Name()] = domainVerdict{answers: true,
				gates: domain.GatesSeatAdmission()}
		}
		return out
	}
	// A file that is not open (a rejoin that could not reopen it, or between
	// an adoption's rename and reopen) cannot answer, and with appliers halted
	// it owes no progress, so nothing below would call it wrong: shut sends
	// its calls to a peer.
	if s.db != nil {
		if _, err := s.db.ReplicatedDB(); err != nil {
			return copyVerdict{shut: true}
		}
	}
	return judgeReads(time.Now(), s.readHealths(ctx, s.running()))
}

// judgeReads is each domain's verdict out of one reading of the logs' health
// ([stateLog.readHealths]) at now; an unread domain is UNREAD on its own, for
// [stateLog.judgeCopy]'s reason.
func judgeReads(now time.Time, reads []healthRead) copyVerdict {
	out := copyVerdict{domains: make(map[string]domainVerdict, len(reads))}
	for _, read := range reads {
		running := read.running
		// A record these rows lack is this node's own finding, so a log whose
		// ends couldn't be read says it too.
		d := domainVerdict{gates: running.domain.GatesSeatAdmission(), deferred: read.health.Deferred > 0}
		switch {
		case read.err != nil && running.runner != nil && running.runner.Lost() != nil:
			// NOT UNREAD: the rows themselves can't say where they stand, which is this node's
			// own finding and no broker's silence.
			d.wrong, d.why = true, statelog.RefuseStoreUnreadable
		case read.err != nil:
			d.unread = true
		default:
			d.why = read.health.Fault(now, running.progress.deferredSinceValue())
			d.wrong = d.why != ""
			d.answers, _ = read.health.Answers()
		}
		out.domains[running.domain.Name()] = d
	}
	return out
}

// health assembles one domain's readiness from the four places it lives: this
// node's checkpoint, its consumer's backlog, the stream's bounds, and the
// fleet's published floor, out of the caller's one read of the register
// ([stateLog.readFloors]).
func (s *stateLog) health(ctx context.Context, running *runningLog,
	floors publishedFloors) (statelog.Health, error) {
	health, err := s.observe(ctx, running)
	if err != nil {
		return health, err
	}
	return floored(health, running.domain, floors)
}

// healthBy is [stateLog.health] with the log's ends as look read them, which asks the log nothing:
// for a caller that has looked at all of them at once ([looksAt]).
func (s *stateLog) healthBy(ctx context.Context, running *runningLog, look logLook,
	floors publishedFloors) (statelog.Health, error) {

	health, err := s.observeWith(ctx, running, func(_ context.Context, at statelog.Position) (streamEnds, error) {
		switch {
		case running.unverified.Load(): // first, as it says what the node waits for where nobody leads the log yet
			return streamEnds{}, errUnverified
		case look.err != nil:
			return streamEnds{}, look.err
		case !look.ends.of(at):
			return streamEnds{}, errUnusableRead
		}
		return look.ends, nil
	})
	if err != nil {
		return health, err
	}
	return floored(health, running.domain, floors)
}

// observe is every term of one domain's health but its floor, read now: the
// half a reading can take before the published floors land
// ([readHealthsWith]). [floored] completes it.
func (s *stateLog) observe(ctx context.Context, running *runningLog) (statelog.Health, error) {
	return s.observeWith(ctx, running, func(ctx context.Context,
		at statelog.Position) (streamEnds, error) {
		return freshEnds(ctx, running, at)
	})
}

// observeWith is [stateLog.observe] with the log's ends from endsOf (read now,
// or served from memory, [servedEnds]), handed the position this health
// describes: the runner's reached position ([statelog.Runner.Reached]), never
// its committed checkpoint, since a read is served from rows current through
// it. What is durable stays the checkpoint ([stateLog.publishPositions]). Ends
// from memory may predate this position: if the position they were read beside
// was not past them, the end is at least this position (the applier read those
// records from the log); if it was, the node was ahead of its log and stays so.
func (s *stateLog) observeWith(ctx context.Context, running *runningLog,
	endsOf func(context.Context, statelog.Position) (streamEnds, error)) (statelog.Health, error) {
	if err := running.runner.Lost(); err != nil {
		// NO ROWS TO DESCRIBE, though the runner still names a position in them.
		return statelog.Health{}, fmt.Errorf("%w: %w", statelog.ErrStoreUnreadable, err)
	}
	now := time.Now()
	// The checkpoint's record first, so it is never newer than the position's.
	consumed := running.runner.Stance().StoredAt
	at, keyed := running.runner.ReachedOn()
	health := statelog.Health{Position: at, KeyedTo: keyed, ConsumedAt: consumed, AppliedThrough: at.Seq}
	// The applier's own stop, first: a halted applier's rows are frozen, so
	// no read over them can be certified ([statelog.Health.Refusal]'s
	// `stalled` arm). A stop this process asked for is not a fault: every
	// applier returns its context's error on shutdown, and reading that as a
	// halt would take the copy out of service mid-drain.
	if err := running.runner.Stopped(); err != nil && !errors.Is(err, context.Canceled) {
		health.Err = err.Error()
	}
	// A fault past its budget is the same report: the rows have not moved
	// and a read is old in a way lag cannot show. Inside the budget nothing
	// is reported, so a broker blip moves no seats.
	if msg, faulted := running.runner.Fault(now); faulted && health.Err == "" {
		health.Err = msg
	}
	health.Stalled = running.progress.stalled(now)
	if deferral, ok := running.runner.Deferred(); ok {
		health.Deferred = 1
		health.DeferredFrom = deferral.Position.Seq
		if deferral.Position.Seq > 0 {
			health.AppliedThrough = deferral.Position.Seq - 1
		}
	}
	// The eviction row, from the write fence's own reader: an evicted node's
	// peers drop its records, so its rows stop advancing while its position
	// is still published.
	if running.evicted != nil {
		evicted, err := running.evicted(ctx)
		if err != nil {
			return health, fmt.Errorf("%w: %w", statelog.ErrStoreUnreadable, err)
		}
		health.Evicted = evicted
	}
	ends, err := endsOf(ctx, at)
	if err != nil {
		// Neither half of the inequality can be evaluated, and both fail
		// silently: a consumer above the last sequence waits forever, one
		// below the first is clamped up and reports caught up over a hole.
		return health, err
	}
	first, end := ends.first, ends.last
	if ends.before.Seq <= end && at.Seq > end {
		end = at.Seq
	}
	health.FirstSeq = &first
	// The end itself, beside the lag: the lag is clamped at zero, so a
	// checkpoint past the end reads as caught up, and the end is what
	// [statelog.Health.AheadOfLog] refuses on.
	health.LastSeq = &end
	// Whether this is the same stream at all: observed from the runner,
	// where the write path asks it, so reads and writes refuse together. Its
	// recreation half only: a checkpoint past the end is decided above from
	// this health's own end, or a broker back from an older copy would be
	// named a rebuild.
	//
	// THE MARK BEFORE THE QUESTION. A beat opens the question of what this node had read, and takes the mark back
	// after that ([stateLog.judgesReadAgain]). Read the other way round, both can look settled in between, and a
	// snapshot of the new rows would replace the one copy of what the question is about.
	health.Unjudged = running.unjudged.Load()
	identity := running.runner.Identity()
	health.Identity = identity.Err
	health.StreamRecreated = errors.Is(identity.Err, statelog.ErrStreamRecreated)
	// Its passed-generation half: a peer re-anchored this log past this
	// node's rows, the one finding a restored broker below this node's
	// checkpoint cannot show.
	health.GenerationPassed = errors.Is(identity.Err, statelog.ErrGenerationPassed)
	// Its diverged half, from the runner's own verdict rather than the first
	// finding the identity names, so a node both diverged and re-anchored
	// past reports both. Read with it: a reanchor clears both at once.
	health.LogDiverged, health.OpenerLost = identity.Diverged, identity.OpenerLost
	health.ReadBefore = errors.Is(identity.Err, statelog.ErrReadBefore)
	lag := uint64(0)
	if end > at.Seq {
		lag = end - at.Seq
	}
	health.Lag = &lag
	// Drained is the applier's record of having reached its log's end at
	// least once, not derived from the lag (that released every seat on each
	// new work item). A stall clears it: frozen rows are not a whole state.
	health.Drained = running.runner.Drained() && !health.Stalled
	return health, nil
}

// floored completes an [stateLog.observe]d health with domain's floor out of
// floors: the published floor, and the four-valued state its checkpoint is in
// against how far a trim may have removed records ([publishedFloors.reach]) and
// against the stream's first record. Out of that reading alone, never the runner
// again, which a reanchor may have moved to another stream since.
func floored(health statelog.Health, domain statelog.Domain, floors publishedFloors) (statelog.Health, error) {
	at := health.Position
	// A LATER GENERATION'S FLOOR BOUNDS NOTHING once this health says the rows are of
	// another history than the log: zero, as an older one's is ([floorFor]). The reads then
	// refuse `wrong_stream`, which `log_stopped` judges ([statelog.Runner.NamedBy]). As an
	// error they would refuse `broker_unreachable`, raising `read_refusals` over an ordinary
	// reanchor.
	bounds := func(err error) error {
		var ahead *floorAheadError
		if errors.As(err, &ahead) && (health.GenerationPassed || health.StreamRecreated || health.LogDiverged) {
			return nil
		}
		return err
	}
	floor, err := floors.floor(domain, at.Generation, health.KeyedTo)
	if err = bounds(err); err != nil {
		return health, err
	}
	last := uint64(0)
	if health.LastSeq != nil {
		last = *health.LastSeq
	}
	reach, err := floors.reach(domain, at.Generation, health.KeyedTo, last)
	if err = bounds(err); err != nil {
		return health, err
	}
	first := uint64(0)
	if health.FirstSeq != nil {
		first = *health.FirstSeq
	}
	// An unreadable row ended this above, so gone is what the trim says.
	gone, err := floors.removed(domain.Name(), health.KeyedTo, last)
	if err != nil {
		return health, err
	}
	_, below := logRows{at: at.Seq, consumed: health.ConsumedAt, keyed: health.KeyedTo, created: health.KeyedTo}.
		goneBelow(domain, first, gone, floors.at)
	health.TrimFloor, health.GoneBelow = &floor, &below
	// The four-valued floor, stamped with the instant it was read, since a
	// state whose age nobody carries ages silently into an assertion
	// ([statelog.Floor]). FirstSeq may only raise it: a stale member's answer
	// is lower than the truth.
	health.Floor = statelog.Floor{State: statelog.FloorOK, ReadAt: floors.at}
	// Below means the next record this node needs may be gone; the heartbeat
	// asks the same of the committed checkpoint ([stateLog.publishPositions]).
	// Below is asked of what is gone ([logRows.goneBelow]), since a floor can be
	// published and its purge fail: under a floor above it, a node whose
	// next record survives, or was replaced by a later one, is REPLAYING
	// (`behind`, clearing on its own), and only one whose next record is gone is
	// BELOW, adopting a snapshot. Every reader shares the predicate
	// ([statelog.Replayable]) and chooses only its bound ([stateLog.trimFloor]).
	switch {
	case !statelog.Replayable(at.Seq, below):
		health.Floor.State = statelog.FloorBelow
	case !statelog.Replayable(at.Seq, max(reach, first)):
		health.Floor.State = statelog.FloorReplaying
	}
	return health, nil
}

// applierFor is the state machine each domain declares, on the register entry
// rather than the domain: snapshots, claims, sweeps and the trim read the
// declaration and must be answerable by a build that cannot construct the
// applier. A domain without one fails the boot check by name.
func (s *stateLog) applierFor(domain statelog.Domain) (statelog.Applier, error) {
	entry, found := registrationFor(domain.Name())
	if !found || entry.NewApplier == nil {
		return nil, fmt.Errorf("engine: domain %q is registered and has no applier, "+
			"so its records would be consumed and produce no rows on this node",
			domain.Name())
	}
	applier, err := entry.NewApplier(s)
	if err != nil {
		return nil, fmt.Errorf("engine: build %s's applier: %w", domain.Name(), err)
	}
	return applier, nil
}

// Epoch is the per-epoch configuration every registered domain's applier
// reads, as a plain map. An applier is a pure function of (rows, record,
// options), so two nodes applying one record produce the same rows; the
// framework fills this once per apply-loop generation, which is why the one
// table depending on it is classed DIVERGING. Keys are the company settings'
// own paths ([inbox.RetentionKey]). The horizon carries its default
// ([config.Inbox.Days]), so the applier and the sweep ([Engine.inboxRetention])
// read one horizon. A nil company declares none; appliers use their defaults.
func (c *Company) Epoch() map[string]any {
	if c == nil || c.Config == nil {
		return nil
	}
	return map[string]any{inbox.RetentionKey: c.Config.Inbox.Days()}
}

// applyEpoch is what every domain's applier reads per batch: the epoch of the
// company this node has PUBLISHED (one atomic load), never the revision being
// built, which a refused apply never makes this node's company.
func (e *Engine) applyEpoch() map[string]any { return e.Company().Epoch() }

// join adopts a peer's snapshot when this node cannot replay its way back, for
// the boot and [Engine.rejoin]. Any domain whose next record is gone
// ([statelog.Replayable]) joins them all, since a snapshot names every
// registered domain. A fresh node asks nobody, sparing a round trip that
// refuses reads for up to [statelog.OfferWindow]. No offer, or a fault of this
// node's own before install ([statelog.ErrJoinerFault]), leaves it on its
// intact rows, gated by seat admission, retrying on a widening interval. An unrecorded
// install ([statelog.ErrAdoptionUnrecorded]) is an adoption, the rename being the point
// of no return; a lost estate ([statelog.ErrEstateNotRestored]) stops a boot, and a
// running node reopens it ([stateLog.restoreEstate]). still ends a running node's appliers, once a verified copy is here and
// not before, so that no log stops over an ask nobody answers; nil at a boot, which has none.
func (e *Engine) join(ctx context.Context, s *stateLog,
	logs map[string]*jetstream.DomainLog, still func(context.Context) error) (joinOutcome, joinNeed, error) {

	conn, ok := e.backends.Queue.(interface{ Conn() *nats.Conn })
	if !ok || conn.Conn() == nil {
		// A join needs the broker's own connection (a snapshot is megabytes
		// over request/reply, outside the queue contract). A backend with
		// none is the memory twin, with no peer to donate anyway.
		return joinNoDonor, joinNeed{}, nil
	}

	need, err := s.replayable(ctx, logs)
	if err != nil {
		return "", joinNeed{}, err
	}
	behind, passed, want := need.behind, need.passed, need.want
	if len(behind) == 0 && len(passed) == 0 {
		return joinCurrent, need, nil
	}
	if len(need.unplaced) > 0 {
		log.WarnContext(ctx, "statelog_unplaced_needs_snapshot",
			"node", s.nodeID, "domains", need.unplaced,
			"detail", "this node's replicated database can't say what its rows have of these logs, so it needs a peer's "+
				"snapshot, which replaces the whole database")
	}
	if below := slices.DeleteFunc(slices.Clone(behind), func(name string) bool { return slices.Contains(need.unplaced, name) }); len(below) > 0 {
		without := ". Where no node has one, crewlet retention reanchor with -force goes on without them"
		if need.noRows {
			without = "" // refused until every log has a place again ([stateLog.reanchorable])
		}
		log.WarnContext(ctx, "statelog_below_the_floor",
			"node", s.nodeID, "domains", below,
			"detail", "these logs no longer hold every record this node is "+
				"missing, or nothing says any more whether they do, so it cannot replay them and needs a peer's "+
				"snapshot"+without)
	}
	if len(passed) > 0 {
		generations := make(map[string]uint32, len(passed))
		for _, name := range passed {
			generations[name] = want.Generations[name]
		}
		log.WarnContext(ctx, "statelog_behind_a_reanchor",
			"node", s.nodeID, "domains", passed, "generations", generations,
			"detail", "a peer re-anchored these logs past the generation this "+
				"node's rows are at, so the logs now continue from that peer's "+
				"rows and nothing on them can bring these level; it needs a "+
				"peer's snapshot at the generation named")
	}
	if len(need.kept) > 0 {
		why := "their logs lost them, so it asks for no snapshot"
		if slices.ContainsFunc(need.kept, func(l statelog.LostRows) bool { return l.Untold }) {
			why = "their logs lost them, or nothing tells whether they did, so it asks for no snapshot"
		}
		s.sayUndecided(ctx, need, why)
		return joinKeptOut, need, nil
	}

	deps := e.adoptDeps(s, conn.Conn(), want)
	// Every node that can donate ([Engine.joinExpectation]): the join
	// stops once each has answered, not at the offer window.
	deps.Donors = e.joinExpectation(s)
	deps.Weigh = func(ctx context.Context, m statelog.Manifest) (map[string]statelog.Placement, error) {
		return s.weighOffer(ctx, logs, m)
	}
	deps.StillUsable = func(ctx context.Context, m statelog.Manifest) (map[string]statelog.Placement, error) {
		return s.stillUsable(ctx, logs, m)
	}
	if still != nil {
		deps.Still = func(ctx context.Context) (_ statelog.OfferRequest, err error) {
			need, err = s.standsStill(ctx, logs, still)
			return need.want, err
		}
	}
	adopter, err := statelog.NewAdopter(deps)
	if err != nil {
		return "", joinNeed{}, err
	}
	adoption, err := adopter.Join(ctx)
	// An installed artefact's pin outlives the join: the tail it pins is the
	// one this node is about to replay, and nothing in the fleet counts that
	// until a row of this node's own does ([stateLog.holdUntilCounted]).
	if adoption.Release != nil {
		s.holdUntilCounted(adoption.Release)
	}
	var none *statelog.NoOffer
	switch {
	case errors.As(err, &none):
		// Not a failure (see the doc comment). The error carries each
		// donor's refusal; the commonest cause, a donor running fewer
		// domains, is permanent.
		log.WarnContext(ctx, "statelog_no_snapshot_offered",
			"node", s.nodeID, "domains", slices.Concat(behind, passed),
			"refusals", err.Error(),
			"detail", "no peer could donate a usable snapshot, so this node "+
				"comes up on the history it has; reads report the coverage "+
				"they could not account for, the domains that gate seat "+
				"admission keep it from claiming work it cannot answer for, "+
				"and it asks again on a widening interval")
		outcome := need.unanswered(none)
		if outcome == joinKeptOut {
			need.kept = need.notHeld(none.NotHeld)
			s.sayUndecided(ctx, need, "no node that answered is shown to hold them, so it adopted no "+
				"snapshot and asks again on a widening interval")
		}
		return outcome, need, nil
	case errors.Is(err, errNothingTaken):
		return joinCurrent, need, nil // what its rows lacked came, or read again, while the copy did
	case errors.Is(err, errKeptOut):
		s.sayUndecided(ctx, need, "their logs lost them while a snapshot was on its way, so it was not installed")
		return joinKeptOut, need, nil
	case errors.Is(err, statelog.ErrAdoptionUnrecorded):
		// Adopted (see the doc comment). The adopter has logged
		// `statelog_adopted` and the history row it could not advance.
		return joinAdopted, need, nil
	case errors.Is(err, statelog.ErrJoinerFault):
		// Behind, and this node's own fault (see the doc comment). Error
		// rather than warn, unlike nobody donating: an operator may have
		// something to fix (a full volume, an unwritable directory).
		log.ErrorContext(ctx, "statelog_join_unable",
			"node", s.nodeID, "domains", slices.Concat(behind, passed),
			"error", err.Error(),
			"detail", "this node is behind and could not adopt a peer's snapshot "+
				"for a fault of its own, before anything was installed — no donor "+
				"refused it; it comes up on the history it has, as when nobody "+
				"could donate, and asks again on a widening interval, meeting the "+
				"same fault until what the error names is fixed")
		return joinUnable, need, err
	case err != nil:
		return "", joinNeed{}, fmt.Errorf("engine: this node cannot "+
			"replay its way to the fleet on %s and the join failed: %w",
			words.And(slices.Concat(behind, passed)), err)
	}
	// No line of its own: the adopter writes `statelog_adopted`, and a second
	// here made one adoption read as two.
	return joinAdopted, need, nil
}

// standsStill ends the appliers by still and answers what this node's rows need now, for the last check before an install.
// [errNothingTaken] where nothing any more, and [errKeptOut] where they hold what somebody has to give up first.
func (s *stateLog) standsStill(ctx context.Context, logs map[string]*jetstream.DomainLog, still func(context.Context) error) (joinNeed, error) {
	if err := still(ctx); err != nil {
		return joinNeed{}, err
	}
	need, err := s.replayable(ctx, logs)
	switch {
	case err != nil:
	case need.nothing():
		err = errNothingTaken
	case len(need.kept) > 0:
		err = errKeptOut
	}
	return need, err
}

// adoptDeps is what installing a snapshot over this node's rows takes, a peer's and its own alike.
func (e *Engine) adoptDeps(s *stateLog, conn *nats.Conn, want statelog.OfferRequest) statelog.AdoptDeps {
	return statelog.AdoptDeps{
		Domains:  s.registered(),
		LivePath: e.backends.Store.ReplicatedFile(),
		NodeID:   s.nodeID,
		Conn:     conn,
		Need:     func(context.Context) (statelog.OfferRequest, error) { return want, nil },
		Hold:     s.holdTail,
		// The usage days the copy lacks. The appliers are stopped here, at a boot and on a
		// running node ([statelog.AdoptDeps.Still]) alike, so no row moves between this and the install.
		Keep: func(ctx context.Context, copied statelog.ReadEstate) error {
			return s.usageSaver().Unheld(ctx, copied)
		},
		Close: func(context.Context) error { return e.backends.Store.CloseReplicated() },
		Reopen: func(ctx context.Context) error {
			return openEstate(ctx, e.backends.Store, s.running())
		},
		Record: func(ctx context.Context, began time.Time, donor string,
			m statelog.Manifest, phase statelog.AdoptionPhase) error {

			return statelog.RecordAdoption(ctx, e.backends.Store, began,
				donor, m, phase)
		},
	}
}

// joinOutcome is what a join concluded. "Adopted nothing" is several facts to a
// running node: current (nothing asked, but [Engine.rejoin] still re-keys, since
// the file may be an artefact an earlier rejoin installed and
// [stateLog.restoreEstate] opened since), or behind with nothing installed. The
// latter's four are acted on alike (rows untouched, asked again) and differ in
// who has to act, if anybody ([joinOutcome.waits]). Never read off the wire, so
// it has no Valid.
type joinOutcome string

const (
	// joinCurrent: every domain can replay from where its rows say it is,
	// so the fleet was not asked.
	joinCurrent joinOutcome = "current"

	// joinAdopted: a peer's snapshot is installed and open, complete or
	// complete but for this node's history row ([statelog.ErrAdoptionUnrecorded]).
	joinAdopted joinOutcome = "adopted"

	// joinNoDonor: this node is behind and no peer could donate, or it has
	// no broker connection to ask one over.
	joinNoDonor joinOutcome = "no_donor"

	// joinDonorUnready: a peer re-anchored past this node, and a donor that
	// answered will have a usable artefact, or can send the one it has, with
	// nobody acting.
	joinDonorUnready joinOutcome = "donor_unready"

	// joinUnfit: this node is behind, and the artefact it was offered did not
	// survive the transfer or its inspection. Or no peer re-anchored past it and one
	// holds a snapshot that a log left: no fleet without one ([statelog.NoOffer.Left]).
	joinUnfit joinOutcome = "unfit"

	// joinUnable: this node is behind and could not adopt, for a fault of
	// its own before anything was installed ([statelog.ErrJoinerFault]).
	// Rows untouched, so it stands where [joinNoDonor] leaves a node. The one
	// answer with an error beside it: the fault.
	joinUnable joinOutcome = "unable"

	// joinKeptOut: this node is behind, and its rows hold what an artefact would lose
	// ([joinNeed.kept]): what a log lost that nobody re-anchored, so nobody was asked, or
	// what no donor that answered is shown to hold, a record gone from inside a log among it.
	joinKeptOut joinOutcome = "kept_out"
)

// waits is what this outcome leaves a node whose log a peer re-anchored waiting
// for somebody over, and empty where nobody has to act.
func (o joinOutcome) waits() statelog.StopCause {
	switch o {
	case joinNoDonor:
		return statelog.StopNoDonor
	case joinUnfit, joinUnable:
		return statelog.StopNotInstalled
	case joinKeptOut:
		return statelog.StopUndecided
	}
	return ""
}

// unanswered is the outcome of a join that found no snapshot to install, by what
// the donors answered. BY THEIR ANSWERS, never by how long this node has asked: a
// peer that has just re-anchored copies its estate first, and one that is gone answers
// nothing from the first ask on. An answer no snapshot follows is the runner's to stop
// believing ([statelog.SnapshotAwaited]).
func (n joinNeed) unanswered(none *statelog.NoOffer) joinOutcome {
	switch {
	case none.Busy || slices.ContainsFunc(none.Unready, n.donates) ||
		len(n.passed) == 0 && slices.ContainsFunc(none.Unready, n.covers) || slices.ContainsFunc(none.Short, n.covers):
		return joinDonorUnready
	case none.Unfit:
		return joinUnfit
	case len(none.NotHeld) > 0:
		return joinKeptOut
	case none.Left && len(n.passed) == 0:
		// NOT A FLEET WITHOUT A SNAPSHOT, by which the usage log goes on without what it lost.
		// Past a reanchor nothing was offered, so no fault of this node's kept it out.
		return joinUnfit
	}
	return joinNoDonor
}

// donates reports whether node, which has no usable artefact yet, will take one
// with nobody acting. Only from rows at the generation this node needs of EVERY
// log, since an artefact is taken whole ([statelog.Offer.Usable]): another node
// the reanchor passed has none to come, nor has one that re-anchored this log
// while this node re-anchored another. A node below a floor alone is passed by
// nobody, and its own decline is no donor.
func (n joinNeed) donates(node string) bool {
	i := slices.IndexFunc(n.rows, func(row coord.NodePositions) bool { return row.NodeID == node })
	if i < 0 || len(n.passed) == 0 {
		return false
	}
	for name, needs := range n.want.Generations {
		if at, named := n.rows[i].Domains[name]; !named || at.Generation != needs ||
			!sameStream(at.StreamCreatedAt, n.want.StreamCreatedAt[name]) {
			return false
		}
	}
	return takesOne(n.rows[i])
}

// covers reports whether node, whose artefact stops short of what this node asked, stands
// where one it takes now does not: its rows cover ALL of the ask, which had it take
// another ([stateLog.snapshotAskedFor]).
func (n joinNeed) covers(node string) bool {
	i := slices.IndexFunc(n.rows, func(row coord.NodePositions) bool { return row.NodeID == node })
	if i < 0 || node == n.want.NodeID {
		return false
	}
	for name, needs := range n.want.Need {
		at, named := n.rows[i].Domains[name]
		gen, asked := n.want.Generations[name]
		if !named || at.Seq < needs || asked && at.Generation != gen ||
			!sameStream(at.StreamCreatedAt, n.want.StreamCreatedAt[name]) {
			return false
		}
	}
	return takesOne(n.rows[i])
}

// takesOne reports whether the node of row takes a snapshot of the rows it has with
// nobody acting, by why it took none last.
func takesOne(row coord.NodePositions) bool {
	// Empty is a node that has not concluded since its reanchor
	// ([stateLog.forgetSkip]).
	switch statelog.SkipReason(row.SnapshotSkip) {
	case "", statelog.SkipRecent, statelog.SkipUnhydrated, statelog.SkipSoleNode, statelog.SkipLagging, statelog.SkipUnjudged,
		// Of a later reanchor, which this node is about to learn of: it adopts too.
		statelog.SkipGenerationPassed:
		return true
	}
	// It waits for somebody (another of its logs ends below its rows, or holds
	// another history), or for what this build cannot name.
	return false
}

// joinExpectation is who a join on this node waits to hear from
// ([statelog.AdoptDeps.Donors]): the live data nodes listed now
// ([Engine.holdersOf]) and the positions register ([joinDonors]). Listed, not
// the watched view, which may not have seen a donor yet; a failed read leaves
// the offer window to decide rather than end collection before a donor's offer.
func (e *Engine) joinExpectation(s *stateLog) func(context.Context) ([]string, error) {
	return func(ctx context.Context) ([]string, error) {
		live, err := e.holdersOf().LiveData(ctx)
		if err != nil {
			return nil, fmt.Errorf("list the live data nodes: %w", err)
		}
		// No register, no rows: nobody a row could add.
		var rows, unread []coord.NodePositions
		var stored coord.StoreNow[coord.InPositions]
		if s.fleet != nil {
			if rows, unread, err = readRegister(ctx, s.fleet); err != nil {
				return nil, fmt.Errorf("read the positions register: %w", err)
			}
			// AFTER THE ROWS, so no row reads older than it is.
			if stored, err = coord.ReadStoreNow[coord.InPositions](ctx, s.fleet); err != nil {
				return nil, fmt.Errorf("read the positions register's clock: %w", err)
			}
		}
		own := s.donor.Load()
		return joinDonors(stored, s.nodeID, own != nil && own.Serving(), live, rows, unread), nil
	}
}

// joinDonors is every node a join on node own waits to hear from, a superset
// of every node that can offer, since collection ends on the last one named
// ([statelog.CollectOffers]). Sorted, so one fleet is one expectation:
//
//   - every live data node, each running a donor (its row may lag a beat);
//   - every node whose row the register took within [donorRowFresh] of now, on its own clock, and names an artefact, whatever
//     its presence: a draining node gives presence up first but serves its donor until its state log stops, and in a rolling
//     upgrade it likely holds the newest artefact. One whose row can't be read (unread) may name one;
//   - this node only when its own donor serves (ownServing): the boot's join runs before any donor starts and would wait on itself.
func joinDonors(now coord.StoreNow[coord.InPositions], own string, ownServing bool,
	live []statelog.Presence, rows, unread []coord.NodePositions) []string {

	named := make(map[string]bool, len(live)+len(rows)+1)
	for _, p := range live {
		named[p.NodeID] = true
	}
	fresh := func(row coord.NodePositions) bool {
		return row.StoredAt.IsZero() || !row.StoredAt.StoodFor(now, donorRowFresh)
	}
	for _, row := range rows {
		if namesArtefact(row) && fresh(row) {
			named[row.NodeID] = true
		}
	}
	for _, row := range unread {
		if fresh(row) {
			named[row.NodeID] = true
		}
	}
	if ownServing {
		named[own] = true
	} else {
		delete(named, own)
	}
	return slices.Sorted(maps.Keys(named))
}

// donorRowFresh is how recently, on one clock, a node must have written its
// register row for a join to wait on the artefact it names: four heartbeats, as
// [statelog.TrimHoldStale] derives, since a node may miss three and still run
// its donor. Waiting on a node just dead costs the [statelog.OfferWindow];
// leaving out a running one costs its offer, maybe the only one. Judged on the
// register's own clock (ADR-0210), so no node's clock widens it.
const donorRowFresh = 4 * statelog.PositionHeartbeat

// namesArtefact reports whether a register row says its node holds an
// artefact of the estate ([stampSnapshot]): a size on the row, or a snapshot
// instant on any log's entry (the instant, not the sequence, since an artefact
// taken while a log was empty covers it at position zero).
func namesArtefact(row coord.NodePositions) bool {
	if row.SnapshotBytes > 0 {
		return true
	}
	for _, pos := range row.Domains {
		if !pos.SnapshotAt.IsZero() {
			return true
		}
	}
	return false
}

// rejoin is the runtime adoption, over an open estate ([stateLog.requestRejoin]
// reopens a lost one first with [stateLog.restoreEstate]). The order:
//
//  1. The boot's own join ([Engine.join]), unless nothing needs a snapshot ([stateLog.nothingToTake]), and where that
//     found none to take, a lone data node's own one ([Engine.goesBackAlone]). The appliers run on beside it.
//  2. Once a verified copy is here, and not before, the appliers end: each pins a connection on the file to be
//     replaced. Their waiters are told, so a read in flight refuses `behind`.
//  3. Each runner is re-keyed to the file's checkpoint ([statelog.Runner.Rejoined])
//     and its consumer reset there ([stateLog.resetConsumers]), even after a CURRENT
//     join: the file may be an artefact an earlier rejoin installed and couldn't open.
//  4. The appliers start again wherever they ended, whatever happened: none is worse than one below
//     the floor. A beat asked for then judges adopted rows ([runningLog.unjudged]).
func (e *Engine) rejoin(ctx context.Context, s *stateLog) error {
	adopted := false
	defer s.asksForABeat(&adopted)
	// One recovery at a time: a reanchor moving a checkpoint in the file this
	// is about to replace would write into a file with no name.
	s.recovering.Lock()
	defer s.recovering.Unlock()
	// EVERY LOG'S WORD FIRST: the join needs each one's ([stateLog.replayable]).
	held := s.running()
	looks := looksAt(ctx, held, nil)
	for i, look := range looks {
		if look.err == nil && held[i].waitsForBeat() {
			look.err = errUnverified // A donor's rows would answer for what this node had read.
		}
		if look.err != nil {
			s.snapshotUnasked()
			return &fleetUnasked{domain: held[i].domain.Name(), err: look.err}
		}
	}
	if nothing, err := s.nothingToTake(ctx, held, looks); err != nil {
		s.snapshotUnasked()
		return err
	} else if nothing {
		s.snapshotAsked(joinCurrent, joinNeed{})
		return errNothingTaken
	}
	log.WarnContext(ctx, "statelog_rejoin_started", "node", s.nodeID,
		"detail", "this node cannot replay its way to where the fleet is — it is "+
			"below a log's floor, or a peer re-anchored a log past its "+
			"generation, or its database can't say what its rows have of one — "+
			"or an applier holds a recreation verdict its rows no longer bear "+
			"out, so it asks the fleet for a snapshot if it needs one. Its appliers "+
			"pause only for the install, and while it re-keys each to the rows it holds")
	// Once, and only where rows are about to be replaced or a runner re-keyed.
	stopped, takeBack := false, func() {}
	stops := func() {
		if !stopped {
			stopped, takeBack = true, s.replacesRows()
			s.haltAppliers()
		}
	}
	still := func(context.Context) error {
		for _, running := range held {
			if running.waitsForBeat() { // since this was asked above: a row that read again
				return &fleetUnasked{domain: running.domain.Name(), err: errUnverified}
			}
		}
		stops()
		return nil
	}
	if !s.estateOpen() {
		stops()
	}
	// replaced is whether the join may have put a donor's rows in place,
	// which no committed batch will ever say ([stateLog.estateReplaced]).
	replaced := false
	// ctx is the state log's own run context ([stateLog.requestRejoin]), so
	// relaunched appliers get the boot launch's lifetime. On every exit,
	// failures included: a rejoin that found no donor changed no rows.
	defer func() {
		if stopped {
			s.launchAppliers(ctx)
		}
		if replaced {
			s.estateReplaced()
		} else {
			takeBack()
		}
	}()

	gaps := s.gapsNow()
	outcome, need, err := e.join(ctx, s, s.openLogs(), still)
	need.gaps = gaps
	if outcome == joinNoDonor || outcome == joinUnfit { // a donor that isn't ready yet will be, with nobody acting
		outcome, err = e.goesBackAlone(ctx, s, outcome, need, still)
	}
	switch {
	case outcome != "":
		s.snapshotAsked(outcome, need)
	case errors.Is(err, statelog.ErrEstateNotRestored):
		// Fetched, and no database left open: this node's own fault too.
		s.snapshotAsked(joinUnable, joinNeed{})
	case err != nil && ctx.Err() == nil:
		// Nobody answered: no log was asked for a snapshot, whichever read failed.
		s.snapshotUnasked()
	}
	switch {
	case outcome == joinUnable:
		// Nothing was installed and the live file never replaced, so nothing
		// is announced: as [joinNoDonor], and the retry widens.
		return fmt.Errorf("%w: %w", errJoinUnable, err)
	case err != nil:
		// Only a join that may have put another file in place, or left none
		// open, announces the rows replaced: [statelog.ErrEstateNotRestored].
		// Every other failure left the live file open, and announcing it
		// would close every socket and reset every artifact room on each
		// retry. Said here, not left to [stateLog.restoreEstate], a heartbeat
		// later at the soonest, while a socket the donor's rows ended streams on.
		replaced = errors.Is(err, statelog.ErrEstateNotRestored)
		return err
	case outcome == joinNoDonor, outcome == joinDonorUnready, outcome == joinUnfit:
		return errNoDonor
	case outcome == joinKeptOut:
		return errKeptOut
	}
	stops()
	// Against the instant the join judged the artefact by, not a fresh read
	// that could fail and leave a runner keyed to the replaced history.
	s.resetConsumers(ctx, func(name string) (time.Time, error) {
		return need.want.StreamCreatedAt[name], nil
	})
	if outcome == joinCurrent {
		return errNothingTaken
	}
	replaced, adopted = true, true
	s.forgetSkip()
	s.nudgeSnapshot()
	log.InfoContext(ctx, "statelog_rejoined", "node", s.nodeID)
	return nil
}

// nothingToTake is whether the join would find every log current and no runner to re-key. Asked WHILE THE APPLIERS RUN: what
// made a beat ask may be over, or judged otherwise here, and a start of every log for nothing would come again with each ask.
// Never of a database that isn't open, which the join opens.
func (s *stateLog) nothingToTake(ctx context.Context, held []*runningLog, looks []logLook) (bool, error) {
	if !s.estateOpen() {
		return false, nil
	}
	for i, look := range looks {
		// Nor where a runner stands elsewhere than the open file: an artefact that no runner was moved to yet.
		runner := held[i].runner
		before := runner.Committed()
		at, _, _, err := statelog.CursorFor(ctx, s.estate().Reader(), held[i].spec.Name)
		if err != nil || at.Packed() < before.Packed() || at.Packed() > runner.Committed().Packed() ||
			runner.RecreationStale(look.stats.CreatedAt) {
			return false, nil //nolint:nilerr // the join says what it is
		}
	}
	need, _, _, err := s.lacking(ctx, s.openLogs())
	return err == nil && need.nothing(), err
}

// snapshotUnasked tells every applier that nobody was asked for a snapshot.
func (s *stateLog) snapshotUnasked() {
	for _, running := range s.running() {
		running.runner.SnapshotUnasked()
	}
}

// snapshotAsked tells every applier what the ask for a snapshot came to
// ([statelog.Runner.SnapshotAsked]): an artefact covers every log, so its absence
// keeps every passed one waiting. A donor that is not ready says nothing of a
// fault of this node's own, which only an install ends; nor do rows that wait for the
// stop of email alone, which one more ask gives up with nobody acting.
func (s *stateLog) snapshotAsked(outcome joinOutcome, need joinNeed) {
	kept := need.toDecide()
	for _, running := range s.running() {
		if outcome == joinKeptOut && len(kept) > 0 {
			running.runner.SnapshotKeptOut(kept, need.unread, need.noRows)
			continue
		}
		if outcome == joinKeptOut || outcome == joinDonorUnready {
			running.runner.SnapshotComing()
			continue
		}
		running.runner.SnapshotAsked(outcome.waits())
	}
}

// restoreEstate reopens the replicated estate a failed join left closed, and
// moves every consumer to the checkpoint the opened file keeps, with the
// appliers halted around it as around a join. The consumers move because the
// file may be the donor's, from an artefact installed but not opened, which no
// consumer was moved to. The adoption row stays incomplete: nothing on the
// write path reads it, since each file carries its own ledger and watermark
// ([statelog.Rows.LostBefore]). A failed reopen is
// [statelog.ErrEstateNotRestored].
func (s *stateLog) restoreEstate(ctx context.Context) error {
	reopened := false
	defer s.asksForABeat(&reopened)
	// One recovery at a time: a reanchor between this reopen and the re-key
	// below would be re-keyed back and see its halted applier relaunched.
	s.recovering.Lock()
	defer s.recovering.Unlock()
	s.replacesRows()
	s.haltAppliers()
	// ctx is the state log's run context, for [Engine.rejoin]'s reason. A
	// file that opened may be the donor's, so it is announced replaced
	// ([stateLog.estateReplaced]).
	defer func() {
		s.launchAppliers(ctx)
		if reopened {
			s.estateReplaced()
		}
	}()
	if err := s.reopenEstate(ctx); err != nil {
		return fmt.Errorf("%w: %w", statelog.ErrEstateNotRestored, err)
	}
	reopened = true
	s.tellLost(nil) // here, or a caller that forgets leaves every log out of service over an open file
	log.WarnContext(ctx, "statelog_estate_restored", "node", s.nodeID,
		"path", s.db.ReplicatedFile(),
		"detail", "the replicated database an earlier join left closed is "+
			"open again; the node asks the fleet for a snapshot only if it is "+
			"still below the floor, and no sooner than its retry interval allows")
	// No join ran, so each runner is re-keyed against a fresh read of its
	// live stream; an unreadable one is re-derived by its loop
	// ([statelog.Runner.Run]), a wrong verdict named by the next heartbeat
	// ([statelog.Runner.RecreationStale]).
	held := s.running()
	seen := statsSeen(held, looksAt(ctx, held, nil))
	s.resetConsumers(ctx, func(name string) (time.Time, error) {
		stats, err := seen(ctx, name)
		return stats.CreatedAt, err
	})
	// Wake the snapshot loop, as after an adoption: the file may be at a
	// generation this node's artefact does not name ([stateLog.snapshotNudge]).
	s.forgetSkip()
	s.nudgeSnapshot()
	return nil
}

// resetConsumers re-keys every domain's runner to the checkpoint the
// replicated file now keeps, where it stands since that opened ([openEstate]),
// against the instant live names ([statelog.Runner.Rejoined]), and moves its
// consumer there, the half that needs the broker: a runner keyed to the replaced
// history stops again on it, and a consumer left behind would deliver every
// record between. A failure is a line, not a failed call: the relaunched loop
// puts its reader at the checkpoint before it fetches ([statelog.Fetcher]), and
// an unrun re-key leaves the verdict to that loop ([statelog.Runner.Run]) or the
// next heartbeat ([statelog.Runner.RecreationStale]).
func (s *stateLog) resetConsumers(ctx context.Context, live func(name string) (time.Time, error)) {
	for _, running := range s.running() {
		name := running.domain.Name()
		at, keyed, _, err := statelog.CursorFor(ctx, s.estate().Reader(), running.spec.Name)
		if unread := running.runner.Stance().Unread; err == nil && unread != nil {
			err = unread // its checkpoint reads, and what goes with it doesn't: the load moves it
		}
		if err == nil {
			// The runner first, against the live instant the caller judged
			// the file by, or it stops again on the checkpoint it now holds.
			const rederived = "the applier re-derives its verdicts from this " +
				"checkpoint when it resumes, against the creation instants it has " +
				"read; a row keyed to a stream it has not read is named by the " +
				"next heartbeat, which asks for the join that re-keys it"
			if instant, lerr := live(name); lerr != nil {
				log.WarnContext(ctx, "statelog_runner_not_rekeyed",
					"domain", name, "checkpoint", at.String(), "error", lerr.Error(),
					"detail", "the live stream's creation instant could not be "+
						"read; "+rederived)
			} else if rerr := running.runner.Rejoined(at, keyed, instant); rerr != nil {
				log.WarnContext(ctx, "statelog_runner_not_rekeyed",
					"domain", name, "checkpoint", at.String(), "error", rerr.Error(),
					"detail", rederived)
			}
			err = running.consumer.Reset(ctx, at.Seq)
		}
		if err != nil {
			log.WarnContext(ctx, "statelog_consumer_not_reset",
				"domain", name, "checkpoint", at.String(), "error", err.Error(),
				"detail", readerLeftToTheLoop+"; it re-derives its verdicts "+
					"from the checkpoint it loads")
		}
	}
}

// tellLost tells every log's runner why this node has no replicated database
// open, and nil that it has one, for `log_stopped` ([statelog.Runner.EstateLost]).
// Told by the join that lost it, never read off the file: every adoption closes
// it for a moment.
func (s *stateLog) tellLost(why error) {
	for _, running := range s.running() {
		running.runner.EstateLost(why)
	}
}

// requestRejoin is what the heartbeat calls on a node below the floor, and on
// one with no replicated estate open. It reopens a lost estate on the next
// heartbeat whatever the interval says, since that asks nobody and until it
// opens the node serves no replicated read; a reopen moves no schedule. Asking
// the fleet costs an offer window of refusals and maybe a whole transfer, so
// it runs one attempt at a time and every failed ask widens the interval, but
// one that ended before anybody was asked ([fleetUnasked]): the next beat
// tries again, or a node would come back minutes after its logs do. A
// lost estate is logged at ERROR, naming the file, as the one outcome an
// operator may fix by hand.
//
// It reports whether it began an attempt: one can be over before a caller reads rejoining.
func (s *stateLog) requestRejoin(now time.Time) bool {
	s.rejoinMu.Lock()
	defer s.rejoinMu.Unlock()
	rejoin := s.rejoin
	if rejoin == nil || s.rejoining {
		return false
	}
	lost := !s.estateOpen()
	ask := !now.Before(s.rejoinAfter)
	if !lost && !ask {
		return false
	}
	s.rejoining = true
	s.done.Add(1)
	go func() {
		defer s.done.Done()
		var err error
		if lost {
			err = s.restoreEstate(s.run)
		}
		asked := err == nil && ask
		if asked {
			err = rejoin(s.run)
		}
		if errors.Is(err, statelog.ErrEstateNotRestored) {
			s.tellLost(err)
		}
		s.rejoinMu.Lock()
		defer s.rejoinMu.Unlock()
		s.rejoining = false
		if asked && !errors.As(err, new(*fleetUnasked)) {
			s.unaskedOver = "" // The logs answered, so the next to say nothing is news.
		}
		if err == nil {
			if asked {
				s.rejoinPause, s.tookNothing = 0, false
			}
			return
		}
		if s.run.Err() != nil {
			return
		}
		var unasked *fleetUnasked
		if asked && !errors.As(err, &unasked) {
			if s.rejoinPause == 0 {
				s.rejoinPause = statelog.PositionHeartbeat
			} else {
				s.rejoinPause = min(s.rejoinPause*2, RejoinRetryCeiling)
			}
			s.rejoinAfter = time.Now().Add(s.rejoinPause)
		}
		if errors.Is(err, statelog.ErrEstateNotRestored) {
			log.ErrorContext(s.run, "statelog_estate_lost",
				"node", s.nodeID, "path", s.db.ReplicatedFile(), "error", err.Error(),
				"asks_fleet_again_in", max(0, time.Until(s.rejoinAfter)).Round(time.Second),
				"detail", "this node has no replicated database open, so it "+
					"answers no Worklet, Doclet, usage or search read from its own copy "+
					"and applies no record — its seats read the estate from the "+
					"other data nodes meanwhile; it reopens the file on its next "+
					"heartbeat, and if that keeps failing the error names the "+
					"cause (the disk, the file's permissions, a file the store "+
					"refuses to open) for an operator to fix")
			return
		}
		if errors.Is(err, errNothingTaken) {
			if s.tookNothing {
				return
			}
			s.tookNothing = true
			// NOT A REJOIN, or an operator reads a lost record as brought back: the beat
			// that asked for this may have withdrawn its finding, the record still gone.
			log.InfoContext(s.run, "statelog_rejoin_adopted_nothing", "node", s.nodeID,
				"detail", "nothing this node knows of keeps it from reading its logs on from the "+
					"rows it has, so it asked no peer for a snapshot and its appliers go on from "+
					"those rows; records a log lost that no peer is known to hold are named by "+
					"`statelog_records_lost`, and a heartbeat that finds a peer holding them asks again")
			return
		}
		s.tookNothing = false
		retry := s.rejoinPause
		if unasked != nil {
			// SAID AS IT BEGINS, and as another log keeps it from asking, else no more often than an ask that
			// goes on failing: this is tried at every heartbeat, for as long as the log says nothing.
			if unasked.domain == s.unaskedOver && time.Since(s.unaskedSaid) < RejoinRetryCeiling {
				return
			}
			s.unaskedOver, s.unaskedSaid = unasked.domain, time.Now()
			retry = statelog.PositionHeartbeat
		}
		log.WarnContext(s.run, "statelog_rejoin_deferred",
			"node", s.nodeID, "retry_in", retry, "error", err.Error())
	}()
	return true
}

// joinNeed is what a join asks the fleet for and why ([stateLog.replayable]),
// with the register rows it was judged by, so what a donor will have is read
// from the same answer.
type joinNeed struct {
	behind, passed []string

	// unplaced is those of both whose checkpoint can't be read ([placedRows.unread]).
	unplaced []string

	// noRows is whether, over those, no log can be re-anchored on these rows ([stateLog.keepsNoRows]).
	noRows bool

	want statelog.OfferRequest
	rows []coord.NodePositions

	// kept is what keeps this node from adopting: what its rows hold that a log lost and
	// no peer has re-anchored past ([stateLog.undecided]), or, once donors have answered,
	// what none of them is shown to hold ([joinNeed.notHeld]). unread is the streams that
	// gave no answer to the first, so kept may lack what they lost.
	kept   []statelog.LostRows
	unread []string

	// sinceEvicted is the logs, by domain, whose newest record this node's own eviction doesn't cover.
	sinceEvicted []string

	// untold is the one of kept, if any, that nobody has to decide about: what shows that the
	// log of emails lost records, until email is stopped for it ([stateLog.emailRowsUntold]).
	untold *statelog.LostRows

	// lost is, by log, what these rows applied and the log lost from inside it since,
	// which an artefact has to cover ([stateLog.lostInside]).
	lost map[string]statelog.LostRows

	// gaps is, by log, [runningLog.gapNow] as the ask began. A beat may find that nobody has the lost records any more, and
	// clear that, while the ask still waits for offers.
	gaps map[string]logGap
}

// replayable answers, for every registered domain, whether this node can reach
// the log from where its rows say it is, and what it would need if not. Two
// lists, since an operator reads two incidents: BEHIND (the record after the
// checkpoint is gone) and PASSED (a peer re-anchored past this node's
// generation, [passedByAReanchor]), each repaired by the same adoption. Need
// is one below the floor per domain, the artefact's acceptance test, with its
// generation: a bare sequence from before a reanchor names a dead number
// space; for a passed domain it is the fleet's generation. Rows whose checkpoint can't
// be read need a snapshot whatever the log holds, and count as behind where nobody passed
// them ([stateLog.rowsOf]).
func (s *stateLog) replayable(ctx context.Context, logs map[string]*jetstream.DomainLog) (joinNeed, error) {
	need, held, fleet, err := s.lacking(ctx, logs)
	if err != nil || need.nothing() {
		return need, err
	}
	if err := s.undecided(ctx, &need, logs, held, fleet); err != nil {
		return joinNeed{}, err
	}
	need.noRows = s.keepsNoRows(need.unplaced)
	return need, nil
}

// nothing is whether every log can be read on from this node's rows, so that no snapshot is asked for.
func (n joinNeed) nothing() bool { return len(n.behind)+len(n.passed) == 0 }

// lacking is [stateLog.replayable] before it weighs what the rows may hold alone, with what it read of each log and of
// its generations.
func (s *stateLog) lacking(ctx context.Context, logs map[string]*jetstream.DomainLog) (joinNeed, map[string]logRead,
	map[string]fleetGeneration, error) {

	var behind, passed, unplaced []string
	want := statelog.OfferRequest{
		NodeID:          s.nodeID,
		Holding:         map[string]statelog.AskedRecord{},
		Lost:            map[string]uint64{},
		Need:            map[string]uint64{},
		Generations:     map[string]uint32{},
		StreamCreatedAt: map[string]time.Time{},
	}
	// Where each log's rows stand, read first: the fleet read below asks
	// about eviction only of a log ahead of these, so a fleet on one
	// generation asks nothing of the logs.
	above := map[string]uint32{}
	for _, domain := range registeredDomains() {
		name := domain.Name()
		rows, readErr := s.rowsOf(ctx, domain, logs[name], s.statsFor(name, logs[name]))
		if readErr != nil {
			return joinNeed{}, nil, nil, readErr
		}
		if rows.found {
			above[name] = rows.cp.At.Generation
		}
	}
	// The fleet's generations and floors, read once so all are judged against
	// one answer. This is not a write's fence, so the floor theorem asks no
	// second read.
	rows, err := s.readRegister(ctx)
	if err != nil {
		return joinNeed{}, nil, nil, fmt.Errorf("engine: read the "+
			"fleet's published positions to establish which generation each "+
			"domain is on: %w", err)
	}
	rows = s.goByReadmissions(ctx, logs, rows, s.readmittedTo)
	held := map[string]logRead{}
	read := s.readFloors(ctx)
	fleet := s.fleetGenerations(ctx, rows, read, logs, statsAsked(logs), above)
	// Every domain: an artefact covers them all, so a join with any domain
	// unanswered cannot say what to ask for.
	for _, name := range registeredNames() {
		if err := fleet[name].err; err != nil {
			return joinNeed{}, nil, nil, err
		}
	}
	floors, damaged := read.unsaid()
	for _, name := range slices.Sorted(maps.Keys(damaged)) {
		log.WarnContext(ctx, "statelog_trim_row_damaged", "domain", name, "key", coord.FloorKey(name), "error", damaged[name].Error(),
			"detail", "what the trim removed of this log can't be told, so everything below its first record counts as gone; "+
				"the next trim writes the row anew")
	}
	for _, domain := range registeredDomains() {
		name := domain.Name()
		appendTo, provisioned := logs[name]
		if !provisioned {
			return joinNeed{}, nil, nil, fmt.Errorf("engine: the %s "+
				"log was not provisioned before the join asked what it holds", name)
		}
		// One round trip for every stream term, so they describe one moment:
		// the first sequence and the creation instant read separately can
		// straddle a rebuild.
		on, err := s.readsRowsFirst(ctx, domain, appendTo, s.statsFor(name, appendTo))
		if err != nil {
			return joinNeed{}, nil, nil, err
		}
		held[name] = on
		stands, stats := on.rows, on.stats
		first := stats.FirstSeq
		cp, found := stands.cp, stands.found
		at := cp.At
		// A node with no checkpoint is at no generation, not generation 0: in
		// a re-anchored fleet, reading it as 0 would replay from sequence 1 at
		// the wrong generation, report caught up over a partial database,
		// block the trim, and fail its own boot on the floor comparison. So
		// the generation comes from the fleet, and such a node adopts, as does
		// one whose rows the fleet has passed.
		generation := at.Generation
		reanchored := passedByAReanchor(domain, at, found, fleet[name].newest)
		if !found || reanchored {
			generation = fleet[name].newest
		}
		// ONE ABOVE THE GENERATION THE FLEET IS ON is an evicted node's or a deleted log's:
		// [stateLog.fleetGenerations] counts the floor itself, by who published it, so a
		// living node's is in that generation with no row of its own, and what couldn't be
		// read ended this above. Refused over it, this node could not start, and so not run
		// the reanchor that is its way on.
		var floor uint64
		if row, _, _ := floors.row(name); !domain.ClaimsIdentity() || row.Generation <= generation {
			if floor, err = floors.reach(domain, generation, stats.CreatedAt, stats.LastSeq); err != nil {
				return joinNeed{}, nil, nil, err
			}
		}
		// NO GENERATION ASKED FOR ON A LOG EACH NODE RE-ANCHORS FOR ITSELF: donor
		// and joiner can stand at two of them over one stream, and one that had
		// nothing to re-anchor would refuse for good the snapshot of one that had.
		// The stream's instant and the record at the artefact's checkpoint place it
		// instead ([stateLog.weighCopy]).
		if domain.ClaimsIdentity() {
			want.Generations[name] = generation
		}
		want.StreamCreatedAt[name] = stats.CreatedAt
		gone, err := floors.removed(name, stats.CreatedAt, stats.LastSeq)
		if err != nil {
			return joinNeed{}, nil, nil, err
		}
		if !domain.ClaimsIdentity() && !gone.Unstated {
			// A replaced record raises the start too, and no artefact has to cover it. One
			// so old that records after it aged out is weighed ([weighOnLog]).
			first = 0
		}
		if usable := max(first, floor); usable > 0 {
			want.Need[name] = usable - 1
		}
		if stands.unread != nil {
			unplaced = append(unplaced, name)
		}
		switch {
		case reanchored:
			passed = append(passed, name)
			continue
		case !found && generation > 0, stands.unread != nil:
			behind = append(behind, name)
			continue
		}

		// What an artefact must cover (set above) is one below the higher of
		// the stream's first surviving sequence (gone) and what the trim was
		// licensed to delete ([publishedFloors.reach]): one chosen from `first`
		// alone could be one it was about to pass. One below is the lowest
		// checkpoint [statelog.Replayable] accepts, sent as a number since the
		// donor has no view of this stream.

		// Whether this node is behind is never asked of the floor, which says
		// what MAY be deleted: only the stream says what IS, and a node
		// between the two can replay what it lacks (judging it behind would
		// ask the fleet for records it could read).
		//
		// Found by the heartbeat, whose reads a boot has no time for.
		running := s.Domain(name)
		if lacksRemoved(domain, rowsOn(cp, stats), stats.FirstSeq, gone, time.Now()) ||
			running != nil && running.lacksSince.Load() {
			behind = append(behind, name)
		} else if running != nil && running.gapNow().through > at.Seq {
			// PAST THE WHOLE GAP, or the artefact would stop in it as these rows do,
			// and as it is now: the log may have lost more since the beat.
			through, gapErr := gapAfter(ctx, appendTo, at.Seq)
			if gapErr != nil {
				return joinNeed{}, nil, nil, gapErr
			}
			if through > 0 {
				behind = append(behind, name)
				want.Need[name] = max(want.Need[name], through)
			}
		}
	}
	need := joinNeed{behind: behind, passed: passed, unplaced: unplaced, want: want, rows: rows.judged(), lost: map[string]statelog.LostRows{}}
	return need, held, fleet, nil
}

// logRead is where this node's rows have a log, and what the log held AFTER that was read.
type logRead struct {
	rows  placedRows
	stats jetstream.LogStats
}

// readsRowsFirst reads both of l, each once. THE ROWS FIRST: the appliers run on beside a rejoin, and a record that one applied
// after the log's end was read would count as one the log lost ([statelog.RowsTheLogLost]). Whoever judges the two goes by this
// pair, and never reads the rows again beside these stats.
func (s *stateLog) readsRowsFirst(ctx context.Context, domain statelog.Domain, l *jetstream.DomainLog,
	stats func(context.Context) (jetstream.LogStats, error)) (logRead, error) {

	once := sync.OnceValues(func() (jetstream.LogStats, error) { return stats(ctx) })
	rows, err := s.rowsOf(ctx, domain, l, func(context.Context) (jetstream.LogStats, error) { return once() })
	if err != nil {
		return logRead{}, err
	}
	live, err := once()
	return logRead{rows: rows, stats: live}, err
}

// statsFor reads name's log l for a join. A START TAKES A MEMBER'S WORD while the log has no leader, and goes on. A copy
// that is behind may hold what a trim has removed: the heartbeat finds what this node lacks then.
func (s *stateLog) statsFor(name string, l *jetstream.DomainLog) func(context.Context) (jetstream.LogStats, error) {
	if s.Domain(name) == nil {
		return l.AnyStats
	}
	return l.Stats
}

// lacksRemoved reports rows that lack a record the log no longer holds, which only a
// peer's snapshot brings back ([statelog.Replayable] spells the zero cases).
func lacksRemoved(domain statelog.Domain, rows logRows, first uint64, gone statelog.Removed, now time.Time) bool {
	at, below := rows.goneBelow(domain, first, gone, now)
	return !statelog.Replayable(at, below)
}

// logRows is what some rows consumed of one log: their checkpoint, the instant of the
// record at it (zero where unknown), the stream they are keyed to, and the live one's
// creation instant.
type logRows struct {
	at                       uint64
	consumed, keyed, created time.Time
}

// rowsOn is the rows at checkpoint cp against the log stats reads.
func rowsOn(cp statelog.Checkpoint, stats jetstream.LogStats) logRows {
	return logRows{at: cp.At.Seq, consumed: cp.StoredAt, keyed: cp.KeyedTo, created: stats.CreatedAt}
}

// goneBelow is the sequence below which records these rows lack may be gone from a log
// that starts at first, and the place on it they are judged from.
//
// ON A LOG EACH NODE RE-ANCHORS FOR ITSELF by what the trim removed and by age, never by
// where it starts ([statelog.Removed.GoneBelow]): the rule the apply loop holds by, or
// one of them would ask for a snapshot the other says nobody needs. Rows on a deleted
// stream have applied nothing of this one. On any other log, where it starts.
func (r logRows) goneBelow(domain statelog.Domain, first uint64, gone statelog.Removed, now time.Time) (at, below uint64) {
	if domain.ClaimsIdentity() {
		return r.at, first
	}
	if statelog.IdentityOf(r.keyed, r.created, true) == statelog.StreamRecreated {
		r.at, r.consumed = 0, time.Time{}
	}
	return r.at, gone.GoneBelow(first, r.consumed, r.created, domain.Stream().MaxAge, now)
}

// restoredStart is where rows go on from on a restored log each node follows for itself.
type restoredStart struct {
	// start is the first sequence to read ([statelog.StartAfter]).
	start uint64

	// lacks is whether records written since the restore may be gone from below it, also where
	// nothing says so any more ([statelog.ErrRemovedUnstated]), and removedAt the newest instant of those the trim removed.
	lacks     bool
	removedAt time.Time
}

// restoredFrom finds it for rows at cp. An error with a start is one about what the trim
// removed alone, and [statelog.ErrRemovedUnstated] where no row says it: such rows count as lacking.
//
// THE RULE OF [statelog.PlaceCopy], but for a log that lost its older records only to
// newer ones of their subjects: refusing a copy costs an offer, and refusing these rows
// would cost them. The log's start is read after the search and the trim's row after both,
// so a purge that raised the first is named in the second.
func (s *stateLog) restoredFrom(ctx context.Context, running *runningLog, cp statelog.Checkpoint,
	created time.Time) (restoredStart, error) {

	var from restoredStart
	start, err := statelog.StartAfter(ctx, running.log, cp.At.Seq, cp.NewestAt)
	if err != nil {
		return from, err
	}
	from.start = start
	first, last, err := running.log.Bounds(ctx)
	if err != nil {
		return from, fmt.Errorf("engine: read %s's first record: %w", running.spec.Name, err)
	}
	if first <= 1 || start > first {
		return from, nil
	}
	gone, err := s.removedOf(running.domain)(ctx, created, last)
	if err != nil {
		return from, err
	}
	kept := running.domain.Stream().MaxAge
	from.removedAt = gone.NewestAt
	from.lacks = gone.Newer(cp.NewestAt) || kept > 0 && time.Since(cp.NewestAt) > kept
	if !from.lacks && !gone.Told() {
		from.lacks = true
		return from, statelog.ErrRemovedUnstated
	}
	return from, nil
}

// observeLacking keeps [runningLog.lacksSince]: whether this node's rows, on a log that
// came back from an older copy, lack records the trim removed since. Asked only while the
// log is another history than the rows, and it stays as it was where the store didn't answer. at is the checkpoint
// as it was read before stats, or a busy log's next record makes it look past the end.
func (s *stateLog) observeLacking(ctx context.Context, running *runningLog, at statelog.Position,
	stats jetstream.LogStats) bool {

	lacks := false
	if !running.domain.ClaimsIdentity() &&
		(running.runner.Diverged() || at.Seq > stats.LastSeq) {
		cp, _, err := statelog.CheckpointOf(ctx, s.estate(), running.spec.Name)
		var from restoredStart
		if err == nil && statelog.IdentityOf(cp.KeyedTo, stats.CreatedAt, true) == statelog.StreamSame {
			from, err = s.restoredFrom(ctx, running, cp, stats.CreatedAt)
		}
		if err != nil && !errors.Is(err, statelog.ErrRemovedUnstated) {
			return running.lacksSince.Load()
		}
		lacks = from.lacks
	}
	running.lacksSince.Store(lacks)
	return lacks
}

// passedByAReanchor reports a domain a peer has re-anchored past this node's
// rows: below the fleet's generation, on a domain whose nodes must hold
// identical rows. One predicate for the join and the heartbeat that requests
// one, or a rejoin is requested that adopts nothing, on every retry. The
// generation alone decides: a reanchor opens its generation from one node's
// rows, so no other node's rows are that history, and on a broker restored
// from an older copy the instant shows nothing. Never for a domain that claims
// no identity, whose nodes re-anchor one at a time ([statelog.PermitReanchor]),
// nor a node with no checkpoint, which the join already sends to adopt.
func passedByAReanchor(domain statelog.Domain, at statelog.Position, found bool,
	fleet uint32) bool {

	return domain.ClaimsIdentity() && found && fleet > at.Generation
}

// stillUsable re-checks after the transfer that every position the artefact
// carries is still above the floor: the hold is the mechanism and this the
// belt, against a stale hold or a hand purge, and only before the install can
// this node refuse. It answers where the rows follow a log each node re-anchors
// for itself, where that is not their own checkpoint. A log or a floor that could
// not be read refuses.
func (s *stateLog) stillUsable(ctx context.Context, logs map[string]*jetstream.DomainLog,
	m statelog.Manifest) (map[string]statelog.Placement, error) {

	places, refused, unread := s.weighCopy(ctx, logs, m)
	return places, cmp.Or(refused, unread)
}

// weighOffer is the same question before the transfer
// ([statelog.AdoptDeps.Weigh]): what could not be read refuses nothing yet.
func (s *stateLog) weighOffer(ctx context.Context, logs map[string]*jetstream.DomainLog,
	m statelog.Manifest) (map[string]statelog.Placement, error) {

	places, refused, unread := s.weighCopy(ctx, logs, m)
	if unread != nil && refused == nil {
		log.WarnContext(ctx, "statelog_offer_unweighed",
			"node", s.nodeID, "donor", m.NodeID, "error", unread.Error(),
			"detail", "a log or its trim floor could not be read before the transfer, so whether this "+
				"snapshot follows it is asked again once it has arrived")
	}
	return places, refused
}

// weighCopy holds an artefact's position on every log against that log, all at
// once: where its rows follow it from when not their own checkpoint, the first
// refusal, and the first thing that could not be read. The two errors are apart
// because only the check after the transfer may refuse on the second.
func (s *stateLog) weighCopy(ctx context.Context, logs map[string]*jetstream.DomainLog,
	m statelog.Manifest) (places map[string]statelog.Placement, refused, unread error) {

	domains := registeredDomains()
	for _, domain := range domains {
		if _, named := m.Domains[domain.Name()]; !named {
			return nil, fmt.Errorf("the artefact names no position for %s", domain.Name()), nil
		}
	}
	// A DAMAGED ROW DOESN'T SAY, and refuses no copy: only a node on the live rows writes it anew, so where the fleet's one
	// trim is this node's to run, it would wait for the row and the row for it. A generation that such a row named is seen
	// at the next beat, which asks for another copy.
	floors := sync.OnceValue(func() publishedFloors {
		said, _ := s.readFloors(ctx).unsaid()
		return said
	})
	found := make([]logWeighed, len(domains))
	var wg sync.WaitGroup
	for i, domain := range domains {
		wg.Go(func() {
			at, l := m.Domains[domain.Name()], logs[domain.Name()]
			found[i] = weighOnLog(ctx, domain, l, at, floors, s.removedOf(domain))
			if running := s.Domain(domain.Name()); running != nil && running.gapNow().through > 0 &&
				found[i].refused == nil && found[i].unread == nil {
				found[i] = weighOnGap(ctx, domain.Name(), l, at.Seq)
			}
			if found[i].refused == nil && found[i].unread == nil {
				kept := s.weighOnRows(ctx, domain, l, at)
				found[i].refused, found[i].unread = kept.refused, kept.unread
			}
		})
	}
	wg.Wait()
	places = map[string]statelog.Placement{}
	for i, domain := range domains {
		refused, unread = cmp.Or(refused, found[i].refused), cmp.Or(unread, found[i].unread)
		if found[i].place != nil {
			places[domain.Name()] = *found[i].place
		}
	}
	return places, refused, unread
}

// logWeighed is one log's part of [stateLog.weighCopy].
type logWeighed struct {
	place           *statelog.Placement
	refused, unread error
}

// weighOnLog holds an artefact's position on one log against it.
func weighOnLog(ctx context.Context, domain statelog.Domain, l *jetstream.DomainLog,
	at statelog.DomainPosition, floors func() publishedFloors, removed statelog.RemovedOf) logWeighed {

	name := domain.Name()
	stats, err := l.Stats(ctx)
	if err != nil {
		return logWeighed{unread: err}
	}
	// The identity is re-checked too: a rebuild during the transfer
	// leaves an artefact naming a history this stream lacks, which a
	// generation cannot see (a rebuilt stream restarts at 0, from 1).
	if statelog.IdentityOf(at.StreamCreatedAt, stats.CreatedAt, true) == statelog.StreamRecreated {
		return logWeighed{refused: fmt.Errorf("%s's artefact was taken against the stream "+
			"created at %s and this node's stream was created at %s, so "+
			"adopting it would install a history this log does not have",
			name, at.StreamCreatedAt.UTC().Format(time.RFC3339Nano),
			stats.CreatedAt.UTC().Format(time.RFC3339Nano))}
	}
	var out logWeighed
	from, consumed := at.Seq, at.CheckpointStoredAt
	if domain.ClaimsIdentity() {
		standing, readErr := statelog.StandingOfCopy(ctx, l, at,
			statelog.LogEnds{First: stats.FirstSeq, Last: stats.LastSeq}, removed)
		switch {
		case readErr != nil:
			return logWeighed{unread: readErr}
		case standing == statelog.CopyPastEnd:
			// A member of the log that lags looks the same for a moment, and the node's next ask
			// finds it level.
			return logWeighed{refused: fmt.Errorf("%s's log ends at %d and the artefact's rows at %d, so it was "+
				"restored from an older copy since and adopting them would install records it does not have",
				name, stats.LastSeq, at.Seq)}
		case standing == statelog.CopyDiverged:
			return logWeighed{refused: fmt.Errorf("%s's log holds another record at %d than the "+
				"artefact's rows applied there, or held one until it was trimmed, so it was restored from an older copy since "+
				"and adopting them would install a history it does not have", name, at.Seq)}
		}
	} else {
		// ANOTHER HISTORY IS NO REFUSAL HERE: each node follows this log from its
		// own rows, so a copy from before a restore is placed where they end.
		out.place, err = statelog.PlaceCopy(ctx, l, at, removed)
		switch {
		case errors.Is(err, statelog.ErrCopyUnusable):
			return logWeighed{refused: fmt.Errorf("%s: %w", name, err)}
		case err != nil:
			return logWeighed{unread: fmt.Errorf("%s: %w", name, err)}
		case out.place != nil:
			from, consumed = out.place.At.Seq, out.place.Names
		}
	}
	read := floors()
	published, _, err := read.row(name)
	if err != nil {
		return logWeighed{unread: err}
	}
	// ONE ABOVE THE ARTEFACT'S GENERATION WAS READ, AND REFUSES: a peer opened that
	// generation since, or one evicted since, and no transfer changes either.
	floor, err := read.reach(domain, at.Generation, stats.CreatedAt, stats.LastSeq)
	if err != nil {
		return logWeighed{refused: fmt.Errorf("%s's artefact is at generation %d and the published "+
			"floor at %d, so what follows its rows may be gone from the log. Where the node that "+
			"opened that generation is evicted, re-anchor %s on the donor (`crewlet retention reanchor`), and the "+
			"snapshot it takes next is one to adopt", name, at.Generation, published.Generation, at.Stream)}
	}
	gone, err := read.removed(name, stats.CreatedAt, stats.LastSeq)
	if err != nil {
		return logWeighed{unread: err}
	}
	_, below := logRows{at: from, consumed: consumed, keyed: stats.CreatedAt, created: stats.CreatedAt}.
		goneBelow(domain, stats.FirstSeq, gone, time.Now())
	// The floor is included here, unlike the behind test: a position
	// the trim may delete will be gone by the time this node replays.
	if usable := max(below, floor); !statelog.Replayable(from, usable) {
		refused := fmt.Errorf("%s's log no longer holds every record below %d and the artefact is "+
			"followed from %d, so adopting it would leave a hole", name, usable, from)
		if out.place != nil {
			refused = fmt.Errorf("%w. The snapshot is from before the log was restored: re-anchor "+
				"%s on its donor (`crewlet retention reanchor`), and the snapshot it takes "+
				"next is one to adopt", refused, at.Stream)
		}
		return logWeighed{refused: refused}
	}
	return out
}

// holdTail pins the replay tail for the whole transfer and returns the release
// ([statelog.AdoptDeps.Hold]). One hold per join, keyed on this node and
// purpose ([coord.HoldOwner]), so a retry replaces it. The adopter releases it
// on every path that installed nothing, or it would renew and hold the trim
// for this node's life; an installed artefact's pin is kept until this node is
// counted ([stateLog.holdUntilCounted]). Renewed by [statelog.HoldTail]: put
// once, the trim ignored it a minute into a transfer.
func (s *stateLog) holdTail(ctx context.Context, at map[string]statelog.DomainPosition) (func(), error) {
	return s.pinTail(ctx, at, "this node is below the log's floor and is fetching a peer's snapshot")
}

// pinTail is [stateLog.holdTail] for reason, which an operator reads beside a trim that waits.
func (s *stateLog) pinTail(ctx context.Context, at map[string]statelog.DomainPosition, reason string) (func(), error) {
	// The adopter's first step on an offer it can use: a donor is there.
	for _, running := range s.running() {
		running.runner.SnapshotFound()
	}
	// An earlier adoption still waiting to be counted gives its pin up first:
	// one key per owner, so its renewals would put old positions back.
	s.releaseTail()
	// Keyed by stream, as [coord.TrimHold.Streams] is, or the trim reads one
	// as pinning nothing.
	streams := make(map[string]coord.Position, len(at))
	for _, domain := range registeredDomains() {
		name, stream := domain.Name(), domain.Stream().Name
		pos, held := at[name]
		if !held {
			continue
		}
		// The artefact's generation, never this node's cursor's, which a join
		// knows is wrong (absent, or passed): a pin below the log's generation
		// is an unknown term to the trim.
		streams[stream] = coord.Position{
			Stream: stream, Generation: pos.Generation, Seq: pos.Seq,
		}
	}
	pin, err := statelog.HoldTail(ctx, statelog.TailHold{
		Register: s.fleet,
		Owner:    coord.HoldOwner(s.nodeID, joinHoldPurpose),
		Streams:  streams,
		Reason:   reason,
		Every:    s.tailHoldEvery,
		Logger:   log,
	})
	if err != nil {
		// Unwrapped: the error names the hold by its owner, `<node>/join`,
		// and the adopter's own says what it was pinning for.
		return nil, err
	}
	return pin.Release, nil
}

// joinHoldPurpose names a join in the trim-hold register ([coord.HoldOwner]),
// so an operator reading a stalled trim sees which node pins it and why.
const joinHoldPurpose = "join"

// heldTail is an installed artefact's pin, waiting for this node to be counted
// ([stateLog.holdUntilCounted]). A pointer, because which pin a publish
// captured is a question of identity: a join may hand over a newer one while a
// publish is in flight.
type heldTail struct {
	release func()
}

// holdUntilCounted keeps the pin an installed artefact still needs until this
// node's own published position counts the tail it pins. The trim removes what
// every COUNTED node has applied, and an adopter is about to replay the tail
// above the artefact: a boot's join is counted by nothing yet, and a running
// node's row names the replaced checkpoint until its next publish, so a pin
// released with the join could let a trim remove the tail just installed.
// Released by a counting publish ([stateLog.releaseCountedTail]), a later
// join's pin ([stateLog.holdTail]) or the state log's stop.
func (s *stateLog) holdUntilCounted(release func()) {
	s.tailMu.Lock()
	previous := s.tailHeld
	s.tailHeld = &heldTail{release: release}
	s.tailMu.Unlock()
	if previous != nil {
		previous.release()
	}
}

// waitingTail is the pin waiting to be counted, or nil.
func (s *stateLog) waitingTail() *heldTail {
	s.tailMu.Lock()
	defer s.tailMu.Unlock()
	return s.tailHeld
}

// releaseTail releases the pin waiting to be counted, if there is one.
func (s *stateLog) releaseTail() {
	s.tailMu.Lock()
	held := s.tailHeld
	s.tailHeld = nil
	s.tailMu.Unlock()
	if held != nil {
		held.release()
	}
}

// releaseCountedTail releases pin, the one a publish captured at its start,
// once row, which that publish just wrote, counts the tail it pins: on every
// log, a position no further than the rows this node holds, so the trim keeps
// all it still has to apply. Read against the file's checkpoint after the row
// was written, not trusted from the row, whose runner may still be keyed to
// the replaced checkpoint. A row at a lower generation counts (the trim keeps
// everything for it); what cannot be established keeps the pin for the next
// publish. The captured pin, since a newer one may cover a file this row's
// runners never read.
func (s *stateLog) releaseCountedTail(ctx context.Context, pin *heldTail, row coord.NodePositions) {
	if pin == nil {
		return
	}
	counts, err := s.rowCountsTail(ctx, row)
	if err != nil {
		// An estate not open is said already, at error on every beat
		// (`statelog_estate_lost`); the pin is kept, nothing counting until
		// it opens.
		if ctx.Err() == nil && !errors.Is(err, store.ErrNoEstate) {
			log.WarnContext(ctx, "statelog_join_hold_kept",
				"node", s.nodeID, "error", err.Error(),
				"detail", "whether this node's published position counts the "+
					"tail its adoption needs could not be read, so the join's "+
					"pin on the trim is kept, renewed, until a later heartbeat can")
		}
		return
	}
	if !counts {
		return
	}
	s.tailMu.Lock()
	current := s.tailHeld == pin
	if current {
		s.tailHeld = nil
	}
	s.tailMu.Unlock()
	if !current {
		// Released already, or replaced by a later join's own pin.
		return
	}
	pin.release()
	log.InfoContext(ctx, "statelog_join_hold_released", "node", s.nodeID,
		"detail", "this node's own published position now counts the tail its "+
			"adoption replays, so the join's pin on the trim is released")
}

// rowCountsTail is whether row names, on every registered log, a position no
// further along than this node's own rows hold ([stateLog.releaseCountedTail]).
func (s *stateLog) rowCountsTail(ctx context.Context, row coord.NodePositions) (bool, error) {
	for _, domain := range registeredDomains() {
		name, stream := domain.Name(), domain.Stream().Name
		published, named := row.Domains[name]
		if !named {
			return false, nil
		}
		held, _, found, err := statelog.CursorFor(ctx, s.estate().Reader(), stream)
		if err != nil {
			return false, fmt.Errorf("read %s's checkpoint: %w", name, err)
		}
		if !found {
			// No checkpoint row is the zero position: nothing applied.
			held = statelog.Position{}
		}
		switch {
		case published.Generation < held.Generation:
		case published.Generation > held.Generation:
			return false, nil
		case published.Seq > held.Seq:
			return false, nil
		}
	}
	return true, nil
}

// registered is every registered domain's log as the framework wants it: by
// name, with the health this node reports for each, or the zero health
// (vouching for nothing) for a log this runtime does not run. A snapshot gates
// on the health and a join on the artefact's acceptance; both walk this map, so
// a log cannot appear in one and not the other.
func (s *stateLog) registered() map[string]statelog.Registered {
	out := map[string]statelog.Registered{}
	for _, domain := range registeredDomains() {
		name := domain.Name()
		entry := statelog.Registered{Domain: domain, Spec: domain.Stream()}
		running := s.Domain(name)
		if running == nil {
			// A log this node does not run is one it cannot vouch for.
			entry.Health = func() statelog.Health { return statelog.Health{} }
			out[name] = entry
			continue
		}
		entry.Spec = running.spec
		// The running log, captured: the snapshot loop and the adopter keep
		// this for the process's life ([stateLog.logs]), and its runner is
		// relaunched or re-keyed in place, so every call reads the live
		// checkpoint. Under [stateLog.run], for [stateLog.readerFor]'s reason.
		entry.Health = func() statelog.Health {
			health, err := s.health(s.run, running, s.readFloors(s.run))
			if err != nil {
				// An unreadable health is not a healthy one: the zero value
				// (Drained false, unread floor, no first sequence) reads at
				// every gate as "cannot vouch for this". What this process
				// knows by itself stays, for a take's second look: the mark
				// first, for [stateLog.observeWith]'s reason.
				unjudged := running.unjudged.Load()
				return statelog.Health{Unjudged: unjudged, ReadBefore: running.runner.LostRead() != nil}
			}
			return health
		}
		entry.Known = func() statelog.Health {
			unjudged := running.unjudged.Load() // first, for [stateLog.observeWith]'s reason
			known := running.runner.KnownHealth()
			known.Unjudged = unjudged
			return known
		}
		out[name] = entry
	}
	return out
}

// Status is what this node reports about each domain's apply loop: every
// registered domain, including those that do not gate seat admission, since a
// domain missing from it is one an operator cannot see falling behind.
func (s *stateLog) Status(ctx context.Context) []ReplicationStatus {
	if s == nil {
		return nil
	}
	held := s.running()
	out := make([]ReplicationStatus, 0, len(held))
	for _, read := range s.readHealths(ctx, held) {
		row := ReplicationStatus{Name: read.running.domain.Name()}
		health, err := read.health, read.err
		switch {
		case err != nil:
			// Unreadable is not ready: the alternative reads as caught up on
			// a node whose broker is unreachable, the state this count exists
			// to surface.
			row.Unread = true
			row.Detail = "this node cannot read the domain's own position: " +
				err.Error()
		case health.StreamRecreated || health.GenerationPassed || health.LogDiverged || health.ReadBefore:
			// A rebuilt, passed or diverged log first, ahead of the stop it
			// may have caused: this is the cause, with the remedy, and a node
			// not yet faulted past its budget would read as ready.
			row.Detail = health.Identity.Error()
		case health.Err != "":
			// A stopped applier is not ready whatever its lag says: one
			// halted on a recreated stream has a lag of zero.
			row.Detail = "the applier stopped: " + health.Err
		case health.AheadOfLog():
			row.Detail = fmt.Sprintf("this node's checkpoint %d is past the log's "+
				"end %d, so it names a stream that is not this one — a recreated "+
				"stream, or a broker restored from an older copy; `crewlet "+
				"retention reanchor` follows the new one from its head",
				health.Position.Seq, *health.LastSeq)
		case health.Lag == nil:
			// The head could not be read (bounds answered, stats not): never
			// print "0 record(s) behind", the number a reader would act on.
			row.Detail = "this node cannot tell how far behind the log it is"
		case *health.Lag > 0:
			// Behind is not ready and not wrong: held seats stay put
			// ([statelog.Health.Healthy]); this row feeds the fleet view's
			// "3 of 5", how an operator sees a fresh node catching up.
			row.Detail = fmt.Sprintf("applying: %d record(s) behind the log's head",
				*health.Lag)
		case health.Deferred > 0:
			// Caught up and still not ready: a deferred record is one this
			// build cannot decode, so the rows it would write are missing.
			row.Detail = fmt.Sprintf("caught up, holding %d record(s) this "+
				"build cannot decode from sequence %d — a newer build is "+
				"what applies them", health.Deferred, health.DeferredFrom)
		default:
			row.Ready = true
		}
		out = append(out, row)
	}
	return out
}

// startSnapshots runs both halves of the fleet's recovery path: this node takes
// snapshots of its replicated estate on a timer and serves them to a peer that
// asks. Both, on every member: a recipient ([Engine.join]) with no donor never
// completes, and there is no leader to be the donor. Best effort, never gating
// the boot: a node that cannot snapshot still serves its company, and only its
// peers' recovery loses.
func (e *Engine) startSnapshots(ctx context.Context, boot *config.Bootstrap, s *stateLog) {
	if s == nil || boot == nil || e.backends == nil {
		return
	}
	// Two seams: the join rides the engine's connection for one short
	// exchange, while the donor dials its own, since it closes what it is
	// given and would take the engine's connection down with it.
	broker, ok := e.backends.Queue.(interface {
		Conn() *nats.Conn
		DialOwned() (*nats.Conn, error)
	})
	if !ok || broker.Conn() == nil {
		// No broker connection: the memory twin in a test.
		return
	}
	root := boot.Store.SnapshotDirFor()
	interval := boot.Stream.TrackerRetention.SnapshotInterval()

	donor, err := statelog.NewDonor(s.donorDeps(root,
		func(context.Context) (*nats.Conn, error) { return broker.DialOwned() }))
	if err != nil {
		log.ErrorContext(ctx, "statelog_donor_unavailable", "error", err.Error(),
			"detail", "this node answers no offer request, so a peer below the "+
				"log's floor cannot adopt from it")
		return
	}
	// The snapshotter once, for the node's life: its logs are the boot's set
	// ([stateLog.logs]) and its file a handle resolved per call
	// ([stateLog.estate]). A build refusal is a registration no later attempt
	// would find different, so it is logged once and stamped on the
	// heartbeat's row.
	snapshotter, snapErr := e.snapshotterOf(s, root, interval)
	if snapErr != nil {
		log.ErrorContext(ctx, "statelog_snapshots_unavailable",
			"error", snapErr.Error(), "detail", "this node takes no snapshot, so it "+
				"can donate nothing newer than what its directory already holds "+
				"to a peer that falls below the log's floor; the fleet's other "+
				"data nodes still can")
		held := heldAfter(statelog.Manifest{}, snapErr, root)
		s.snapshot.Store(&held)
	}

	s.donor.Store(donor)
	s.done.Add(1)
	go func() {
		defer s.done.Done()
		// The donor first and for the node's whole life: a peer asks at its
		// own boot, any moment at all.
		keepDonorServing(s.run, donor, donorRedial)
	}()
	if snapErr != nil {
		return
	}
	e.storeCopies.Go(func() {
		e.snapshotLoop(s, snapshotter, root, snapshotWaitsFor(interval))
	})
}

// donorDeps is this node's donor: it answers every request with its newest
// artefact of the replicated estate, kept whole from boot whether or not this
// node may write, since a barred machine back with its files may hold the copy
// the fleet lacks.
func (s *stateLog) donorDeps(root string, dial statelog.Dialer) statelog.DonorDeps {
	return statelog.DonorDeps{
		NodeID: s.nodeID,
		Dial:   dial,
		Newest: func() (statelog.Manifest, bool) { return newestSnapshot(root) },
		Left: func(ctx context.Context, m statelog.Manifest) []string {
			left := s.leftByItsLog(ctx, m)
			if len(left) > 0 {
				s.nudgeSnapshot()
			}
			return left
		},
		Path: func(m statelog.Manifest) string {
			// The name the manifest carries, never re-derived: a second take
			// could land on the previous pair's name ([statelog.Manifest.Artifact]).
			return filepath.Join(root, m.Artifact)
		},
		Holds: func(ctx context.Context, asked map[string]statelog.AskedRecord) (map[string]bool, error) {
			return statelog.HoldsConsumed(ctx, s.estate().Reader(), s.registered(), asked)
		},
		Short: s.snapshotAskedFor,
	}
}

// snapshotterOf is the snapshotter of the replicated estate over every log
// this node runs.
func (e *Engine) snapshotterOf(s *stateLog, dir string, interval time.Duration) (*statelog.Snapshotter, error) {
	registered := s.registered()
	logs := make([]statelog.Registered, 0, len(registered))
	for _, running := range s.running() {
		logs = append(logs, registered[running.domain.Name()])
	}
	return statelog.NewSnapshotter(statelog.SnapshotDeps{
		Domains:       logs,
		File:          s.estate(),
		Dir:           dir,
		NodeID:        s.nodeID,
		EngineVersion: version.String(),
		Recipients: func(ctx context.Context) (int, error) {
			return e.recipients(ctx, s)
		},
		Interval: interval,
		Asked:    s.wantsNewer,
		Left:     s.leftByItsLog,
	})
}

// snapshotLoop takes one at boot and then on the interval, but a skip is not
// the interval's business. [statelog.Snapshotter.Take]'s preconditions (caught
// up, not too far behind, more than one node counted, room on the volume,
// nothing deferred) are all transient at boot, so a skip retries soon, or a
// node restarted more often than the interval would never take one and the
// fleet would have no donor. A taken snapshot, or `recent`, is a question of
// staleness and waits ([snapshotWaits.after]). A reanchor, an adoption, a
// restore, a first drain or a peer's ask the artefact is too old for wakes the
// loop at once ([stateLog.nudgeSnapshot]), since each leaves an artefact a
// joiner refuses or ends `unhydrated`.
func (e *Engine) snapshotLoop(s *stateLog, snap snapshotTaker,
	dir string, waits snapshotWaits) {

	ctx := s.run
	// What this node holds decides how loud a skip is: one holding an
	// artefact still gives its fleet a donor. It is [snapshotHeld.Have], read
	// from the directory so it survives a restart as the artefact does. The
	// reason last reported is the other half: an unchanged state is not news,
	// though the register is stamped every tick.
	var reported statelog.SkipReason
	// streak counts the boot skips in a row the retry is backing off over.
	streak := 0
	for {
		if ctx.Err() != nil {
			return
		}
		m, err := snap.Take(ctx)
		if err != nil && ctx.Err() != nil {
			// The stop's doing, not a fault of the node's, and nobody is left
			// to tell: the heartbeat that would publish it has ended.
			return
		}
		// The register is told every tick, taken or skipped: that row is the
		// only place the fleet sees this node's artefact (the trim's snapshot
		// term counts donors from it).
		held := heldAfter(m, err, dir)
		s.snapshot.Store(&held)
		var wait time.Duration
		wait, streak = waits.after(err, held, streak, time.Now())
		switch {
		case err == nil:
			reported = ""
			// At once, not on the next beat: the row naming this artefact
			// makes the node a donor anybody counts ([stateLog.heartbeatNudge]).
			s.nudgeHeartbeat()
		case !isSkip(err):
			// Repeated, unlike a skip: it ran and errored, and a read-only
			// disk is a fault an operator should keep seeing.
			log.WarnContext(ctx, "statelog_snapshot_failed",
				"error", err.Error(), "holds_artefact", held.Have,
				"retry_in", wait,
				"detail", "this node's newest artefact is older than the "+
					"interval, so a peer adopting from it replays further")
			reported = statelog.SkipFailed
		default:
			reason, _ := statelog.Skipped(err)
			emitNoSnapshot(ctx, reportForSkip(reason, reported, held.Have), wait)
			reported = remembered(reason, held.Have)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		case <-s.snapshotNudge:
			// See [stateLog.snapshotNudge].
		}
	}
}

// snapshotWaits is how long the snapshot loop waits after each tick.
type snapshotWaits struct {
	// Interval is the operator's staleness interval
	// (`stream.tracker_retention.snapshot_interval`): how long a taken
	// snapshot stands before the next is taken.
	Interval time.Duration
	// FirstRetry and Retry are the doubling retry after a skip that clears
	// on its own as a boot settles: its first wait, and the ceiling it
	// doubles to, which every other declined or failed tick waits flat.
	FirstRetry, Retry time.Duration
}

// snapshotWaitsFor is the production schedule under the operator's interval.
func snapshotWaitsFor(interval time.Duration) snapshotWaits {
	return snapshotWaits{Interval: interval,
		FirstRetry: snapshotSkipFirstRetry, Retry: snapshotSkipRetry}
}

// after is how long the loop waits after a tick that ended in err holding held
// (never past the interval), and the run of boot skips it carries on. Pure,
// for [reportForSkip]'s reason.
//
//   - A taken snapshot waits the interval.
//   - `recent` waits until its artefact ages past the interval, when the
//     gate's answer next changes; a nudge covers a generation moving.
//   - `unhydrated`, `sole_node` and `lagging` clear as a boot settles, and
//     `unjudged` with the next heartbeat, so they double from [snapshotSkipFirstRetry] to [snapshotSkipRetry].
//   - Every other skip, and a failed take, waits flat at the ceiling: each
//     waits on something outside the boot.
func (w snapshotWaits) after(err error, held snapshotHeld, streak int,
	now time.Time) (time.Duration, int) {
	retry := min(w.Retry, w.Interval)
	if err == nil {
		return w.Interval, 0
	}
	reason, skipped := statelog.Skipped(err)
	switch {
	case !skipped:
		return retry, 0
	case reason == statelog.SkipRecent && held.Have:
		stale := w.Interval - now.Sub(held.Manifest.TakenAt)
		return min(max(stale, min(w.FirstRetry, retry)), w.Interval), 0
	case clearsAtBoot(reason):
		streak++
		return backoff.Doubling(streak, w.FirstRetry, retry), streak
	default:
		return retry, 0
	}
}

// clearsAtBoot reports a skip that ends by itself as a node's boot settles, or its next beat
// ([snapshotWaits.after]).
func clearsAtBoot(reason statelog.SkipReason) bool {
	switch reason {
	case statelog.SkipUnhydrated, statelog.SkipSoleNode, statelog.SkipLagging, statelog.SkipUnjudged:
		return true
	}
	return false
}

// snapshotTaker is the snapshotter as its loop uses it: one attempt, which
// either took an artefact or says why not.
type snapshotTaker interface {
	Take(ctx context.Context) (statelog.Manifest, error)
}

// levelHook is what a domain's apply loop tells each time it comes level with
// its log ([statelog.RunnerDeps.OnLevel]): the seat-claim gate's watch for a
// domain whose health gates admission, nobody for one the gate never asks
// about (admission.go).
func (s *stateLog) levelHook(domain statelog.Domain) func() {
	if s.admit == nil || !domain.GatesSeatAdmission() {
		return nil
	}
	return s.admit
}

// forgetSkip drops why this node last took no snapshot, once its rows continue
// another history than the one that was concluded over: published beside the new
// generation, the old reason would tell every peer waiting to adopt from this
// node that none is coming ([joinNeed.donates]). A conclusion reached meanwhile
// stands.
func (s *stateLog) forgetSkip() {
	held := s.snapshot.Load()
	if held == nil || held.Skip == "" {
		return
	}
	next := *held
	next.Skip = ""
	s.snapshot.CompareAndSwap(held, &next)
}

// nudgeSnapshot wakes the snapshot loop without waiting
// ([stateLog.snapshotNudge]).
func (s *stateLog) nudgeSnapshot() {
	select {
	case s.snapshotNudge <- struct{}{}:
	default:
	}
}

// nudgeHeartbeat wakes the position heartbeat without waiting
// ([stateLog.heartbeatNudge]).
func (s *stateLog) nudgeHeartbeat() {
	select {
	case s.heartbeatNudge <- struct{}{}:
	default:
	}
}

// isSkip reports a tick that declined rather than failed.
func isSkip(err error) bool {
	_, skipped := statelog.Skipped(err)
	return skipped
}

// noSnapshotReport is what one skipped tick puts in the log: which event, and
// whether it is a warning. The zero value says nothing at all.
type noSnapshotReport struct {
	Event  string
	Reason statelog.SkipReason
	Warn   bool
	Detail string
}

// reportForSkip decides what a tick that took no snapshot should say, given
// why it skipped and what was last said; pure, so the rule is tested without a
// fleet. Every reason but `sole_node` is a property of this node that clears
// by itself while its peers lack a donor in it: a warning. `sole_node` is the
// fleet's shape and the documented default (one node, recovered from a backup,
// [internal/backup]), ending only when an operator adds a node, so it is said
// once at info; warned every tick, it taught operators to filter the
// subsystem. The tick stays on the retry: `sole_node` is the snapshotter's
// first gate, so the donor arms a tick after a peer joins.
func reportForSkip(reason, reported statelog.SkipReason, holds bool) noSnapshotReport {
	// A node that holds an artefact says nothing.
	if holds || reason == reported {
		return noSnapshotReport{}
	}
	if reason == statelog.SkipSoleNode {
		return noSnapshotReport{
			Event:  "statelog_snapshot_sole_node",
			Reason: reason,
			Detail: "no other data node runs and the fleet counts none, so there " +
				"is nobody to donate a snapshot to and none is taken; a single " +
				"node is recovered from a backup, which it takes of itself " +
				"(`backup`), rather than a donor snapshot, and this ends when a " +
				"second node joins",
		}
	}
	return noSnapshotReport{
		Event:  "statelog_no_snapshot_yet",
		Reason: reason,
		Warn:   true,
		Detail: "this node has never taken a snapshot, so it can donate " +
			"nothing to a peer that falls below the log's floor; the " +
			"preconditions clear on their own as this node catches up and its " +
			"peers publish their positions",
	}
}

// remembered is what the next tick compares against. A node holding an
// artefact remembers nothing, so losing it is said again.
func remembered(reason statelog.SkipReason, holds bool) statelog.SkipReason {
	if holds {
		return ""
	}
	return reason
}

// emitNoSnapshot writes what [reportForSkip] decided; wait is how long the loop
// waits before asking again ([snapshotWaits.after]).
func emitNoSnapshot(ctx context.Context, say noSnapshotReport, wait time.Duration) {
	switch {
	case say.Event == "":
	case say.Warn:
		log.WarnContext(ctx, say.Event, "reason", string(say.Reason),
			"retry_in", wait, "detail", say.Detail)
	default:
		log.InfoContext(ctx, say.Event, "reason", string(say.Reason),
			"recheck_in", wait, "detail", say.Detail)
	}
}

// heldAfter is what a snapshot tick concluded this node holds, read from the
// directory: a skip deletes nothing, so yesterday's copy stays donatable. The
// skip says why nothing was refreshed, the directory what is held.
func heldAfter(m statelog.Manifest, err error, dir string) snapshotHeld {
	if err == nil {
		return snapshotHeld{Manifest: m, Have: true}
	}
	// A hard failure is published as a reason too: an empty skip beside an
	// old position reads as a loop not yet come round.
	held := snapshotHeld{Skip: statelog.SkipFailed}
	if reason, skipped := statelog.Skipped(err); skipped {
		held.Skip = reason
	}
	if on, found := newestSnapshot(dir); found {
		held.Manifest, held.Have = on, true
		if held.Skip == statelog.SkipRecent {
			// `recent` is no answer to "why can this node not donate": it
			// can, and publishing it would list healthy nodes as unable.
			held.Skip = ""
		}
	}
	return held
}

// stampSnapshot writes what this node holds onto the row it is about to
// publish: the artefact's size and skip on the row, each log's artefact
// position on its entry. Over values, for [statelog.TrimInputs]'s reason.
func stampSnapshot(row *coord.NodePositions, held *snapshotHeld) {
	if held == nil {
		// Nothing concluded yet is not nothing held: empty fields say "not
		// known", where a skip would say "known, and the answer is no".
		return
	}
	row.SnapshotSkip = string(held.Skip)
	if !held.Have {
		return
	}
	// A short artefact stamps nothing: [statelog.Offer.Usable] refuses
	// wholesale one that lacks a domain the recipient registers, so stamping
	// the domains it covers would let the trim count a donor that can never
	// hand over and trim past what no joiner could replay.
	for name := range row.Domains {
		if _, covered := held.Manifest.Domains[name]; !covered {
			return
		}
	}
	row.SnapshotBytes = held.Manifest.Bytes
	for name, at := range held.Manifest.Domains {
		// Only a domain this node runs: an artefact from another build can
		// name one this build does not register, which the trim would read
		// as a node holding that log back at zero.
		pos, runs := row.Domains[name]
		if !runs {
			continue
		}
		pos.SnapshotSeq = at.Seq
		pos.SnapshotGeneration = at.Generation
		pos.SnapshotAt = held.Manifest.TakenAt.UTC()
		row.Domains[name] = pos
	}
}

// snapshotSkipRetry is the longest a declined attempt waits to be retried: the
// ceiling a boot skip's doubling settles on, and the flat retry of every other
// skip and a failed take ([snapshotWaits.after]). Thirty seconds, a boot's own
// settling time (peers publish on the heartbeat, appliers drain in seconds):
// shorter spends a wedged node on a gate it cannot pass, much longer leaves a
// late-clearing node without an artefact through a rolling upgrade.
const snapshotSkipRetry = 30 * time.Second

// snapshotSkipFirstRetry is the first wait of a boot skip's doubling retry: one
// second, the scale of the events that end one (an applier's empty fetch, a
// peer's first heartbeat); the five doublings to [snapshotSkipRetry] cost a
// booting node five register reads.
const snapshotSkipFirstRetry = time.Second

// counted is the nodes the fleet counts on the estate's logs now, sorted: the
// trim's own counted set ([statelog.CountedSet]), so whoever the trim's snapshot
// term waits for is somebody to donate to ([Engine.recipients]). Rows naming the
// log, plus every live data node (a joiner has no row until it adopts), less
// tombstones past their window (an evicted node's row never expires). A view of
// the live ones that cannot answer is left out ([Engine.liveData]). Unreadable eviction rows subtract none, erring toward an
// unneeded copy, and a node whose own row can't be read counts for the same
// reason; tombstones are aged on each log's clock as clockOf reads it.
func (e *Engine) counted(ctx context.Context, s *stateLog, clockOf logReader) ([]string, error) {
	if s.fleet == nil {
		return nil, fmt.Errorf("engine: no coordination to count the fleet with")
	}
	rows, unread, err := s.fleet.ReadablePositions(ctx)
	if err != nil {
		return nil, err
	}
	rows = append(rows, mayHoldEveryLog(unread)...)
	return slices.Sorted(maps.Keys(e.countedOn(ctx, rows, e.liveData(ctx), clockOf))), nil
}

// liveData is every data node the watched view names ([Engine.watchedHolders]), and none where it can't answer: a lower bound
// that declines a copy for a tick, rather than failing a take over a coordination blip.
func (e *Engine) liveData(ctx context.Context) []statelog.Presence {
	live, err := e.watchedHolders().LiveData(ctx)
	if err != nil {
		return nil
	}
	return live
}

// recipients is how many nodes other than this one an artefact could be donated
// to ([statelog.SnapshotDeps.Recipients]): those the fleet counts on the
// estate's logs ([Engine.counted]), and every live data node, EVICTED OR NOT. An
// eviction lets the trim go on without a node, and one that runs still takes a
// peer's rows after a reanchor, which this node may be the only one to have.
// Others, since this node need not be counted: an evicted, barred node back with
// its files may hold the fleet's only copy, and "fewer than two counted" read
// its one joiner as nobody.
func (e *Engine) recipients(ctx context.Context, s *stateLog) (int, error) {
	counted, err := e.counted(ctx, s, e.domainLogReading)
	if err != nil {
		return 0, err
	}
	others := map[string]bool{}
	for _, node := range counted {
		others[node] = true
	}
	for _, node := range e.liveData(ctx) {
		others[node.NodeID] = true
	}
	delete(others, s.nodeID)
	return len(others), nil
}

// newestSnapshot reads the newest complete manifest in a directory. The
// manifest is the claim, as in [internal/backup]: written last, so an entry
// without one is the debris of an unfinished run.
func newestSnapshot(dir string) (statelog.Manifest, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return statelog.Manifest{}, false
	}
	var newest statelog.Manifest
	var found bool
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		m, err := statelog.ReadManifest(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		// And the bytes beside it: a manifest whose artefact was rotated
		// away describes a transfer that would fail after the recipient
		// chose it over every other offer.
		if _, err := os.Stat(filepath.Join(dir,
			m.Artifact)); err != nil {
			continue
		}
		if !found || m.TakenAt.After(newest.TakenAt) {
			newest, found = m, true
		}
	}
	return newest, found
}

// startPositionHeartbeat publishes this node's row in the fleet's position
// register for as long as the node runs. Three readers are wrong without it:
// the trim's minimum (it would trim past records this node needs), the
// snapshot gate (an empty register is a fleet of one), and the trim's snapshot
// term (a position row with no artefact blocks every domain's trim). The write
// fence must not read it: a minimum including the reader can never refuse it,
// so the fence reads the published floor. A timer, not a write per commit, so
// the apply loop never waits on the fleet's slowest store.
// [statelog.PositionHeartbeat] lives in the framework, since the alarm table
// evaluates on it ([statelog.AlarmInterval]).
func (s *stateLog) startPositionHeartbeat() {
	if s == nil || s.fleet == nil || len(s.running()) == 0 {
		return
	}
	s.done.Add(1)
	go func() {
		defer s.done.Done()
		s.beat(s.run, statelog.PositionHeartbeat, s.publishPositions)
	}()
}

// verifyAgain is how soon a beat follows one that could not hold a log's rows
// against it ([runningLog.unverified]): nothing of that log is read or written
// until one does. A SECOND, about what an election takes: a look asks for
// [lookTerm] by itself while nobody leads, so the row is written every six
// seconds then, where it is otherwise every ten.
const verifyAgain = time.Second

// beat is the heartbeat's loop: publish at once (a node restarted more often
// than the interval would never appear otherwise), then on every tick of
// interval and every nudge ([stateLog.heartbeatNudge]), and [verifyAgain] after
// one that left a log's rows held against nothing, until ctx ends. The
// publish is a parameter so a test can run the schedule under an interval it
// can wait out. An ended loop holds no clock measure, or an alarm would report
// its last one (clockskew.go).
func (s *stateLog) beat(ctx context.Context, interval time.Duration,
	publish func(context.Context)) {
	defer s.clock.forget()
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		publish(ctx)
		var soon <-chan time.Time
		if slices.ContainsFunc(s.running(), func(log *runningLog) bool { return log.waitsForBeat() }) {
			soon = time.After(verifyAgain)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.heartbeatNudge:
		case <-soon:
		}
	}
}

// readStood takes over what this node's last row says it stood in, once, before its first write. ITS OWN ROW
// ALONE: another's that this build can't read keeps no node from writing its own. NOR DOES ITS OWN, which it
// writes over: what that row said is lost either way, and where nothing else on this node says how far it had
// read, that is asked about ([stateLog.knownReads]).
func (s *stateLog) readStood(ctx context.Context) error {
	if _, read := s.stoodIn(""); read {
		return nil
	}
	row, _, err := s.fleet.PositionsOf(ctx, s.nodeID)
	var unreadable error
	switch {
	case errors.Is(err, coord.ErrPositionsUnreadable):
		row, unreadable = coord.NodePositions{}, err
		log.WarnContext(ctx, "statelog_own_row_unreadable", "node", s.nodeID, "error", err.Error(),
			"detail", "this node's last row in the positions register doesn't decode, so that row doesn't say any more how "+
				"far this node had read its logs; its own database and its snapshots do. It writes the row again")
	case err != nil:
		return err
	}
	stood, diverged := make(map[string]coord.StoodIn, len(row.Domains)), make(map[string]bool, len(row.Domains))
	for name, at := range row.Domains {
		stood[name], diverged[name] = at.Stood, at.LogDiverged
	}
	s.knowing.Lock()
	s.stood, s.stoodBefore, s.stoodUnread, s.saidDiverged = stood, maps.Clone(stood), unreadable, diverged
	s.knowing.Unlock()
	return nil
}

// standsIn is what this node's next row says of running's log, created at live, and puts into read what its own
// database is to say of it. What can't be read this beat leaves it as it was: the next reads it again.
func (s *stateLog) standsIn(ctx context.Context, running *runningLog, live time.Time, unread error,
	read map[string]coord.StoodIn) coord.StoodIn {

	name := running.domain.Name()
	stood, rowRead := s.stoodIn(name)
	if !rowRead || unread != nil {
		return stood
	}
	now, own, err := s.readsNow(ctx, running)
	switch {
	case err == nil && !own: // what it had read is asked about by this alone
	case err == nil:
		stood = statelog.StoodSince(stood, now, live)
		s.setStoodIn(name, stood)
		read[running.spec.Name] = stood
	case ctx.Err() == nil && !errors.Is(err, store.ErrNoEstate):
		log.WarnContext(ctx, "statelog_stood_in_unread", "node", s.nodeID, "domain", name, "error", err.Error(),
			"detail", "which generation this node's rows stand in couldn't be read, so its row in the positions "+
				"register says what it said before; the next beat reads it again")
	}
	return stood
}

// divergedFrom is what this node's next row says of whether running's log diverged from its rows, which stand at pos. ROWS THAT CAN'T
// SAY WHERE THEY ARE are still those that it diverged from ([statelog.Runner.DivergedSince]), and while this node's own database
// doesn't answer either, its row goes on saying what it said: "not diverged" would have the peers write again.
func (s *stateLog) divergedFrom(ctx context.Context, running *runningLog, pos coord.DomainPosition) bool {
	name, diverged := running.domain.Name(), running.runner.Diverged()
	s.knowing.Lock()
	said := s.saidDiverged[name]
	s.knowing.Unlock()
	if pos.Unplaced {
		var err error
		if diverged, err = running.runner.DivergedSince(ctx, pos.Stood); err != nil {
			diverged = said
			if ctx.Err() == nil {
				log.WarnContext(ctx, "statelog_diverged_unread", "node", s.nodeID, "domain", name, "error", err.Error(),
					"detail", "whether the log diverged from this node's rows couldn't be read, so its row in the positions register "+
						"says what it said before; the next beat reads it again")
			}
		}
	}
	s.knowing.Lock()
	defer s.knowing.Unlock()
	if s.saidDiverged != nil {
		s.saidDiverged[name] = diverged
	}
	return diverged
}

// logLook is where a log's rows stood, and what the log said of itself right after: its ends for a
// health too ([stateLog.healthBy]), and its clock where a look asks for it.
type logLook struct {
	stance statelog.Stance
	stats  jetstream.LogStats
	ends   streamEnds
	clock  coord.LogReading
	err    error
}

// lookTerm is how long a look waits for a log's word: HALF A BEAT, so that what a beat asks of the
// logs that answered, and its row, still fit in the beat. A leader answers in milliseconds, and one
// elected meanwhile is heard by the next beat. The same look makes the report that `crewlet
// retention status` waits ten seconds for.
const lookTerm = statelog.PositionHeartbeat / 2

// beatTerm bounds all that a beat asks before it writes its row, whoever stops answering midway: TWO
// BEATS, so that with the one it may have waited to begin, the row before it is three beats old at
// most, and not the four at which the fleet stops taking it for fresh ([donorRowFresh], [skewRowFresh]).
const beatTerm = 2 * statelog.PositionHeartbeat

// looksAt is one look at each of held's logs, in held's order, with the clock that clockOf says is
// theirs, nil for none.
//
// AT ONCE, and for no longer than [lookTerm]: a log that has no leader answers nothing, and as many
// as have none, read one after another to a lookup's end, would hold this node's row back for
// minutes, and its alarms with it ([retention.beat]).
func looksAt(ctx context.Context, held []*runningLog, clockOf func(*runningLog) logClock) []logLook {
	ctx, cancel := context.WithTimeout(ctx, lookTerm)
	defer cancel()
	looks := make([]logLook, len(held))
	var all sync.WaitGroup
	for i, running := range held {
		all.Go(func() {
			look := &looks[i]
			look.stance = running.runner.Stance()
			before := running.runner.Reached()
			look.stats, look.err = running.log.Stats(ctx)
			if look.err == nil {
				look.ends = streamEnds{first: look.stats.FirstSeq, last: look.stats.LastSeq, before: before}
				if !running.unverified.Load() { // Its ends would have the rows served.
					running.ends.store(look.ends, time.Now())
				}
			}
			if clockOf != nil {
				look.clock, _ = readLog(ctx, clockOf(running))
			}
		})
	}
	all.Wait()
	return looks
}

// statsOf is what a log says of itself, by its domain's name.
type statsOf func(ctx context.Context, name string) (jetstream.LogStats, error)

// statsSeen is what looks, in held's order, saw, which asks nobody again.
func statsSeen(held []*runningLog, looks []logLook) statsOf {
	return func(_ context.Context, name string) (jetstream.LogStats, error) {
		for i, running := range held {
			if running.domain.Name() == name {
				return looks[i].stats, looks[i].err
			}
		}
		return jetstream.LogStats{}, fmt.Errorf("engine: this node runs no log of %s", name)
	}
}

// statsNow asks the logs that this node runs, each for no longer than a look.
func (s *stateLog) statsNow() statsOf {
	ask := statsAsked(s.openLogs())
	return func(ctx context.Context, name string) (jetstream.LogStats, error) {
		ctx, cancel := context.WithTimeout(ctx, lookTerm)
		defer cancel()
		return ask(ctx, name)
	}
}

// statsAsked asks each of logs, for as long as ctx and a lookup last. FOR WHEN IT WAS MADE, which every
// copy tells alike, so one that has no leader answers too.
func statsAsked(logs map[string]*jetstream.DomainLog) statsOf {
	return func(ctx context.Context, name string) (jetstream.LogStats, error) { return logs[name].AnyStats(ctx) }
}

// publishPositions writes one row describing every domain this node runs (the
// trim asks about all of them at once), with the snapshot this node holds as
// its snapshot loop last concluded, not re-read from disk every ten seconds
// for an answer that moves daily. A failure is logged and the loop continues:
// a node whose heartbeat stopped on a coordination blink would be invisible to
// the trim, the failure this loop exists to prevent.
func (s *stateLog) publishPositions(ctx context.Context) {
	// No register, nothing to publish to: the heartbeat never starts so, but
	// a reanchor publishes through this directly.
	if s.fleet == nil {
		return
	}
	// One publish at a time, from reading the runners to writing the row: a
	// beat that read before a reanchor re-keyed a runner and wrote after it
	// would put the old generation back.
	s.publishing.Lock()
	defer s.publishing.Unlock()
	s.publish(ctx)
}

// publish is one beat, under [stateLog.publishing].
func (s *stateLog) publish(ctx context.Context) {
	// The pin an adoption is waiting to have counted, captured before the
	// runners are read: one handed over later belongs to an install this
	// reading may predate, the next publish's to judge
	// ([stateLog.releaseCountedTail]).
	tail := s.waitingTail()
	asking, asked := context.WithTimeout(ctx, beatTerm)
	defer asked()
	held := s.running()
	row := coord.NodePositions{
		NodeID:        s.nodeID,
		At:            time.Now().UTC(),
		EngineVersion: version.String(),
		Domains:       make(map[string]coord.DomainPosition, len(held)),
	}
	// The register is read once for both questions this beat asks (the
	// fleet's generation, and whether a peer's rows hold records a log lost,
	// [stateLog.truncation]), judged from one successful reading or not at
	// all: the peer holding what the log lost is often the one that then
	// re-anchored, and judging one without the other lifted the write fence
	// with no passed verdict to replace it. These floors also build the gauges below.
	register, rowsErr := s.readRegister(asking)
	if rowsErr == nil { // a register that wasn't read says nothing of which logs were silent
		register = s.goByReadmissions(asking, s.openLogs(), register, s.readmittedTo)
	}
	unpublished := s.readStood(asking)
	floors := s.readFloors(asking)
	// AFTER THE ROWS: a peer whose row stands past an end read before it may only have applied what
	// was written meanwhile.
	looks := looksAt(asking, held, nil)
	var own *clockRow
	var before coord.NodePositions
	var peers []clockRow
	if rowsErr == nil {
		s.keepUnread(asking, register)
		s.observeUsageGenerations(register.judged())
		for _, row := range register.read {
			if c := positionsClock(row); row.NodeID != s.nodeID {
				peers = append(peers, c)
			} else {
				own, before = &c, row
			}
		}
	}
	// How far this node's clock stands from the fleet's, off the rows just
	// read, recorded on every publish, a failed reading a miss (fleetclock.go).
	s.clock.observe(own, peers, true, readFailure(rowsErr))
	found := s.beatsOn(asking, held, looks, beatReading{at: row.At, register: register, rowsErr: rowsErr, floors: floors})
	below, read := false, make(map[string]coord.StoodIn, len(held))
	var unanswered []string
	for i, running := range held {
		name, of := running.domain.Name(), found[i]
		if ctx.Err() == nil {
			s.sayUnread(ctx, running, of)
		}
		if of.unanswered {
			unanswered = append(unanswered, name)
		}
		// ON EVERY BEAT until it runs, and not through the join: that asks the
		// fleet for a snapshot nobody needs here, and waits out its pause first.
		if running.runner.StopLifted() {
			s.restartLifted(running)
		}
		below = below || of.below
		running.progress.observe(row.At, of.pos, of.behind)
		if !running.unjudged.Load() && !of.pos.Unplaced { // until then the row doesn't say
			of.pos.Asks = new(running.runner.LostRead() != nil)
		}
		of.pos.Stood = s.standsIn(ctx, running, looks[i].stats.CreatedAt, looks[i].err, read)
		// Whether the log diverged from these rows, for the peers: a write
		// by any other node would contradict this node's history
		// ([coord.DomainPosition.LogDiverged]).
		of.pos.LogDiverged = s.divergedFrom(ctx, running, of.pos)
		row.Domains[name] = of.pos
	}
	if ctx.Err() == nil {
		s.sayUnanswered(ctx, strings.Join(unanswered, ", "))
	}
	// AND WHILE NO DATABASE IS OPEN, whatever the logs say: a join that lost it may have
	// run on a verdict lifted since, and nothing else would open it again.
	if below || !s.estateOpen() {
		s.requestRejoin(row.At)
	} else {
		s.rejoinMu.Lock()
		if s.tookNothing { // what asked is over, so the next need asks at its first beat, as after a snapshot
			s.tookNothing, s.rejoinPause, s.rejoinAfter = false, 0, time.Time{}
		}
		s.rejoinMu.Unlock()
	}
	stampSnapshot(&row, s.snapshot.Load())
	s.positionGauges(ctx, row, floors, held, looks)
	s.deferralGauges(row.At)
	// STAMPED AS IT IS WRITTEN, so its offset errs by the write alone, which
	// the stamp-to-ack it carries bounds (fleetclock.go).
	at, ack := s.clock.stamp()
	row.At, row.AckWithin = at.UTC(), ack
	// The run of rows this one goes on with, a process before this one's included. Off a
	// register that couldn't be read it begins another.
	row.KeptSince, row.KeptTo = before.Kept(keptRowGap), before.StoredAt
	// A START THAT MAY YET FAIL IS NO ENGINE THAT RUNS, or a node that fails each would never be
	// silent (silence.go). Off a register that couldn't be read it begins to count: given up later,
	// never sooner.
	if s.starting != nil && s.starting() {
		row.LastRan = before.Ran()
	}
	if unpublished == nil {
		unpublished = s.fleet.PutPositions(ctx, row)
	}
	switch {
	case unpublished == nil:
		s.clock.wrote(at)
		s.lostEmail.wrote = row.At
	case ctx.Err() != nil:
		return
	default:
		log.WarnContext(ctx, "statelog_position_not_published",
			"node", s.nodeID, "error", unpublished.Error(),
			"detail", "the trim cannot see this node until it publishes again, "+
				"so it may delete records this node still needs; the next "+
				"heartbeat retries")
	}
	// BEHIND THE ROW, so a file that something else holds never makes it late. A node killed between the two has a
	// row that says more than its database, and the furthest word counts ([stateLog.knownReads]).
	if err := s.remembersReads(ctx, read); err != nil && ctx.Err() == nil {
		log.WarnContext(ctx, "statelog_read_to_unwritten", "node", s.nodeID, "error", err.Error(),
			"detail", "how far this node has read its logs isn't in its own database, so a start on an older broker "+
				"and an empty replicated database compares with less; the next beat writes it again")
	}
	// Behind the row too, so a store slow to answer never holds the position back,
	// and whether or not the row landed: a row refused beat after beat leaves
	// no lost record of these unwritten.
	if err := s.recordReads(ctx, s.repairReads); err != nil && ctx.Err() == nil {
		log.WarnContext(ctx, "statelog_reads_not_recorded",
			"node", s.nodeID, "error", err.Error(),
			"detail", "whether the coordination store still holds which record fields this "+
				"node reads could not be settled this beat; while a record is missing, a writer "+
				"of a field older builds cannot read waits, and the next heartbeat retries")
	}
	// A row the trim now counts releases the pin an adoption held for exactly
	// this moment, once written.
	if unpublished == nil {
		s.releaseCountedTail(ctx, tail, row)
	}
}

// runs is whether node is a live data node now.
func (s *stateLog) runs(ctx context.Context, node string) (bool, error) {
	live, err := s.live(ctx)
	return slices.ContainsFunc(live, func(p statelog.Presence) bool { return p.NodeID == node }), err
}

// recordReads runs record, which puts this node's record of which fields its
// build reads on one log ([coord.RecordReads]), for every log: at boot
// ([stateLog.writeReads]) and on every heartbeat ([stateLog.repairReads]).
//
// The logs at once, so a slow store holds the caller for one record's time. One
// failure is returned, the first in the register's order, with how many logs it
// stands for: a store that does not answer fails every log alike.
func (s *stateLog) recordReads(ctx context.Context, record func(context.Context, statelog.Domain) error) error {
	domains := registeredDomains()
	failed := make([]error, len(domains))
	var wg sync.WaitGroup
	for i, domain := range domains {
		wg.Go(func() {
			failed[i] = record(ctx, domain)
		})
	}
	wg.Wait()
	var first error
	var of string
	count := 0
	for i, err := range failed {
		if err == nil {
			continue
		}
		if first == nil {
			first, of = err, domains[i].Name()
		}
		count++
	}
	if first == nil {
		return nil
	}
	return fmt.Errorf("on %d of %d logs, %s first: %w", count, len(domains), of, first)
}

// writeReads is the boot's record of one log, WRITTEN WITHOUT READING FIRST: a
// put an earlier process of this node sent and never heard of can commit after
// a read that found nothing to repair, and leave another build's names standing
// while this one applies. A write comes after it.
//
// Asked again at timing's cadence, until ctx ends, while nobody answers
// ([bootPut]): the client gives up on a stream with no leader within a second,
// and a rolling upgrade restarts the broker's members as each node boots. That
// can be the whole window, so a slow one says so ([jsprovision.WhenSlow]).
func (s *stateLog) writeReads(timing jsprovision.Timing) func(context.Context, statelog.Domain) error {
	return func(ctx context.Context, domain statelog.Domain) error {
		stop := jsprovision.WhenSlow(ctx, func(after time.Duration) {
			log.WarnContext(ctx, "statelog_reads_record_slow",
				"node", s.nodeID, "domain", domain.Name(), "waited", after,
				"detail", "this node is recording which of this log's record fields its "+
					"build reads, before it applies a record, and the coordination store "+
					"has not answered; the boot asks again until it does or its bring-up "+
					"window ends")
		})
		defer stop()
		return timing.Ask(ctx, func(ctx context.Context) error {
			return bootPut(s.fleet.PutRecordReads(ctx, s.readsOn(domain)))
		}, nil)
	}
}

// repairReads is a heartbeat's record of one log, written where the store holds
// none or holds another build's, so a register lost or remade under a running
// fleet says it again with no restart. ONE READ A LOG A BEAT when nothing is
// wrong: this node's own row still standing says nothing of a record beside it.
//
// A store that did not answer the read is not written to; a record that no
// longer decodes is replaced.
func (s *stateLog) repairReads(ctx context.Context, domain statelog.Domain) error {
	reads := s.readsOn(domain)
	held, said, err := s.fleet.RecordReadsOf(ctx, reads.Log, s.nodeID)
	if errors.Is(err, coord.ErrUnavailable) {
		return err
	}
	if err == nil && said && held.Says(reads.Fields) {
		return nil
	}
	return s.fleet.PutRecordReads(ctx, reads)
}

// readsOn is what this node's build reads on one log.
func (s *stateLog) readsOn(domain statelog.Domain) coord.RecordReads {
	return coord.RecordReads{Log: domain.Name(), NodeID: s.nodeID, Fields: domain.RecordFields().Names()}
}

// bootPut is a boot's put to the coordination store, whose buckets this node
// opened as it started: "no response from stream" is then a stream with no
// leader ([jsprovision.Unheard]), which an election ends, and never a stream
// that is not there.
func bootPut(err error) error {
	if errors.Is(err, natsjs.ErrNoStreamResponse) {
		return jsprovision.Unheard(err)
	}
	return err
}

// positionGauges publishes each domain's progress on the beat the register row
// is written: these are states, and set per applied batch a quiet log would
// leave the last burst's lag standing. floors and looks, in held's order, are the
// beat's own reads: a log without a leader asked again here would hold the row back.
func (s *stateLog) positionGauges(ctx context.Context, row coord.NodePositions,
	floors publishedFloors, held []*runningLog, looks []logLook) {
	if s.metrics == nil {
		return
	}
	for i, running := range held {
		name := running.domain.Name()
		at := row.Domains[name]
		attrs := metrics.Attrs{"domain": name}
		if !at.Unplaced { // or a place that nobody knows would show as 0
			s.metrics.Set(metrics.StatelogAppliedThrough, float64(at.AppliedThrough), attrs)
			s.metrics.Set(metrics.StatelogDeferredCount, float64(at.Deferred), attrs)
		}
		s.metrics.Set(metrics.StatelogDrainRowsPerSecond, running.runner.Drain(), attrs)
		// The commit rate beside it: rows/s is progress, commits/s the fsync
		// rate a device's write budget is spent by.
		s.metrics.Set(metrics.StatelogDrainCommitsPerSecond,
			running.runner.Commits(), attrs)
		s.lagGauge(name, running)
		health, err := s.healthBy(ctx, running, looks[i], floors)
		if err != nil || health.Lag == nil {
			// Unreadable is not zero, and a gauge has no third value: this
			// one keeps its last.
			continue
		}
		s.metrics.Set(metrics.StatelogApplyLagSeq, float64(*health.Lag), attrs)
	}
}

// lagGauge publishes how far behind one log is by the figure the request path
// judges by, the last one measured where this beat could not read the log.
func (s *stateLog) lagGauge(name string, running *runningLog) {
	s.metrics.Set(metrics.StatelogApplyLagSeconds, running.Lag().Seconds(),
		metrics.Attrs{"domain": name})
}

// deferralGauges publishes how long this node has held what it cannot decode:
// seconds beside the count, since the age decides whether this node's copy
// stays in service. On the heartbeat, where [progress] observes when
// the oldest arrived.
func (s *stateLog) deferralGauges(now time.Time) {
	if s.metrics == nil {
		return
	}
	for _, running := range s.running() {
		name := running.domain.Name()
		if running == nil {
			continue
		}
		age := running.progress.deferredSinceValue().Age(now)
		s.metrics.Set(metrics.StatelogDeferredOldestAgeSeconds, age.Seconds(),
			metrics.Attrs{"domain": name})
	}
}

// logOf is the running log whose stream this is, or nil: a scan, since the set
// holds a handful of logs and a second index is one more thing to keep.
func (s *stateLog) logOf(stream string) *runningLog {
	for _, running := range s.running() {
		if running.spec.Name == stream {
			return running
		}
	}
	return nil
}

// opsLedgers is the operation ledger of every log this node runs, keyed by its
// domain's name (the sweep's `<domain>_ops` job, [maintenance.StatelogJobs]),
// each with its register entry's horizons. Built from the running set, not a
// list a new domain could be missed from.
func (s *stateLog) opsLedgers() map[string]maintenance.OpsHorizon {
	out := map[string]maintenance.OpsHorizon{}
	for _, running := range s.running() {
		if running.runner == nil {
			continue
		}
		name := running.domain.Name()
		entry, found := registrationFor(name)
		// A domain that keeps no ledger (the compacted ones) has nothing to
		// sweep; [checkRegister] refuses OpsRetention on such a domain.
		if !found || running.domain.OpsTable() == "" {
			continue
		}
		out[name] = maintenance.OpsHorizon{
			Ledger:    domainLedger{runner: running.runner},
			Retention: entry.OpsRetention,
			Kinds:     entry.OpsKindRetention,
		}
	}
	return out
}

// consumedNames is the sweep of `statelog_consumed` for every log that claims identity,
// each node its own rows.
//
// UP TO WHAT A TRIM WAS LICENSED TO REMOVE ([coord.TrimFloor.TrimTo]), never the floor: a
// blocked tick publishes a floor where the log starts, and it's blocked for a node still
// to be counted, which is the one that asks for these. NOR ONE OF ANOTHER GENERATION or
// stream than the rows': it was licensed over nodes these rows are not among, which can still be asked.
func (s *stateLog) consumedNames() map[string]func(ctx context.Context) (int64, error) {
	out := map[string]func(ctx context.Context) (int64, error){}
	for _, running := range s.running() {
		if running.runner == nil || !running.domain.ClaimsIdentity() {
			continue
		}
		name, runner := running.domain.Name(), running.runner
		out[name] = func(ctx context.Context) (int64, error) {
			floor, published, err := readFloorsOf(ctx, s.fleet, []string{name}).row(name)
			stance := runner.Stance()
			if err != nil || stance.Unread != nil || !published || floor.TrimTo == 0 ||
				floor.Generation != stance.At.Generation || ofAnotherStream(floor, stance.KeyedTo) {
				return 0, err
			}
			return runner.PurgeConsumed(ctx, statelog.Position{Stream: running.spec.Name,
				Generation: floor.Generation, Seq: floor.TrimTo - 1})
		}
	}
	return out
}

// domainLedger is one domain's operation-ledger sweeps: this node's own rows,
// not its arbitration anchors, which the trim removes with a trimmed record
// every node applies at one position (ADR-0080, [retention.sweepAnchors]), or
// a node would be a second writer of rows every copy holds alike (ADR-0002).
type domainLedger struct {
	runner *statelog.Runner
}

func (l domainLedger) PurgeOps(ctx context.Context, cutoff time.Time) (int64, error) {
	return l.runner.PurgeOps(ctx, cutoff)
}

func (l domainLedger) PurgeOpsOfKind(ctx context.Context, kind string,
	cutoff time.Time) (int64, error) {

	return l.runner.PurgeOpsOfKind(ctx, kind, cutoff)
}
