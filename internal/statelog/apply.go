package statelog

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/keyring"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/words"
)

// ReorderBufferBytes bounds what a strict loop holds while it waits for a
// missing sequence: two full fetches plus slack. The broker redelivers the
// missing record, so an out-of-order arrival is not a hole.
//
// OVERFLOW IS A FAULT, not a gap to step over: applying past a hole produces
// state no other node holds.
const ReorderBufferBytes = 64 << 20

// Message is one record as the broker delivered it.
type Message struct {
	// Seq is the broker's sequence.
	Seq uint64

	// StoredAt is the broker's own timestamp, one instant on every node. The
	// client reports it at nanoseconds in the local zone, so the loop hands an
	// applier [AppliedInstant] of it rather than this.
	StoredAt time.Time

	// Payload is the record's bytes.
	Payload []byte

	// Ack acknowledges this delivery. Called only AFTER the transaction
	// that consumed it commits, and never inside one.
	Ack func() error
}

// Fetcher delivers a domain's records in stream order. Deliberately narrow: a
// consumer's name, ack policy and redelivery window belong to its creator.
type Fetcher interface {
	// Fetch pulls up to maxMessages records or maxBytes of them, whichever
	// binds first, waiting up to wait for the first one.
	//
	// EVERYTHING THE BROKER DELIVERED IS RETURNED, by this call or a later one:
	// a delivered record the loop never sees holds the ack-pending cap and is a
	// hole in a strict log until its ack window ends. Where the broker cannot
	// bound a pull by count and bytes, the in-flight ceiling ([FetchMessages])
	// honours maxMessages.
	//
	// EXCEPT ACROSS A FAILURE: a failing call drops whatever it held, as the loop
	// drops every record from before a failed fetch. ResumeAt has them delivered again.
	Fetch(ctx context.Context, maxMessages, maxBytes int, wait time.Duration) ([]Message, error)

	// Pending is how many records this consumer has not yet handed to a Fetch:
	// whether waiting would fill a partial batch. A HINT asked on every run, so
	// answer it from what fetches learned, never with a request on the commit
	// path. An error is "not known": it closes the run and never claims the loop
	// level.
	Pending(ctx context.Context) (uint64, error)

	// ResumeAt has the next Fetch begin with the first record after `after` and go on
	// in the log's order, whatever was delivered before it, and whether or not the
	// broker still holds the consumer; what was is not delivered again behind it.
	// Asked at every loop's start and after every failed fetch ([Runner.unwind]), so
	// it leaves alone a consumer that stands there already.
	ResumeAt(ctx context.Context, after uint64) error
}

// CheckpointLog is the log read BY POSITION and by instant, to verify the
// checkpoint's record ([Runner.VerifyCheckpoint]), which a consumer cannot answer.
type CheckpointLog interface {
	LogReader

	// Bounds is the log's first surviving sequence and its last, in one
	// answer.
	Bounds(ctx context.Context) (first, last uint64, err error)

	// Since is the oldest record held that was stored at or after at, false with a
	// nil error where the one leader asked holds none. ITS SEARCH TAKES THE STAMPS TO
	// RISE, so a caller checks the instant it answers.
	Since(ctx context.Context, at time.Time) (seq uint64, storedAt time.Time, ok bool, err error)
}

// ErrStopped reports an applier that halted rather than fell behind: a behind
// node catches up, a stopped one needs a different build.
var ErrStopped = errors.New("statelog: the applier stopped")

// Estate is the replicated database as the applier needs it, RESOLVED PER CALL
// rather than held: an adoption replaces the file under a running node, so a
// handle captured at boot answers from a database no longer at that name. It
// answers [store.ErrNoEstate] in the window where there is none.
type Estate interface {
	// Read runs fn in a read transaction on the current estate.
	Read(ctx context.Context, fn func(*sql.Tx) error) error

	// Tx runs fn in a write transaction on the current estate.
	Tx(ctx context.Context, fn func(*sql.Tx) error) error

	// Writer pins one connection for the life of an apply loop, released
	// before the estate can be replaced.
	Writer(ctx context.Context) (*store.Writer, error)

	// Caps is the CURRENT estate's probed capabilities (a captured value
	// describes a replaced file). [ApplyOptions.MaxVariables] is filled from it
	// once per batch.
	Caps() store.Capabilities
}

// RunnerDeps is everything an applier needs that it does not own.
type RunnerDeps struct {
	Domain  Domain
	Applier Applier
	Fetch   Fetcher

	// Spec is the stream this runner applies: the domain's own ([Domain.Stream])
	// with the byte ceiling this node's Tier A sized, held to the declaration in
	// all else ([StreamSpec.Instantiates]): checkpoint row, generation, anchors
	// and stream identity are keyed by name.
	Spec StreamSpec

	// Verifier authenticates every record before this domain decodes one.
	// REQUIRED: the broker's admission vouches for a connection, never a record.
	// See [recordseal].
	Verifier *recordseal.Verifier

	// LookForKeys has this node read the fleet's keys now. It is asked once for each
	// key that a record is under and the Verifier lacks, before that record counts as
	// one this node can't open: a key is in the fleet's store before anything is signed
	// under it, and a node that starts, or was held up, may not have heard of it. An
	// error is retried as a failed fetch is. Nil looks nowhere.
	LookForKeys func(context.Context) error

	// Log is the same stream read by position, to establish that it still holds
	// the record consumed at the checkpoint ([Runner.VerifyCheckpoint]).
	// REQUIRED: without it a restored log's new history is applied on top of
	// rows it is not.
	Log CheckpointLog

	// Removed is what the trim removed of this log, asked where the log starts past the
	// checkpoint and holds nothing to compare it with ([TrimWord]) and, on a log that claims
	// no identity, where records are missing right after it ([Runner.holdsShort]).
	Removed RemovedOf

	// Node is this node's OWN estate, where the applier keeps the verdict that
	// the log diverged from its rows ([ErrLogDiverged]). REQUIRED, for
	// [NodeEstate]'s reason.
	Node NodeEstate

	// DB is the REPLICATED estate: this domain's rows, operation ledger,
	// deferred records, anchors and checkpoint, one file because contract 2 puts
	// them in one transaction. Resolved per call ([Estate]).
	DB Estate

	// Checkpoint is THIS DOMAIN's committed checkpoint as its row holds it
	// (stream, generation, sequence). CheckpointKeyedTo is the creation instant
	// of the stream it is on, CheckpointStoredAt the broker's instant for the
	// record at it, each zero where the row names none, NewestStoredAt the row's
	// [Checkpoint.NewestAt] and CheckpointOpener its [Checkpoint.Opener]. Only a
	// reanchor moves it under a running process ([Runner.Reanchored]).
	//
	// THE WHOLE CHECKPOINT, never its generation alone: until the loop loads the
	// row, the heartbeat, a peer's truncation fence and the verification read
	// this as the node's position, and a zero sequence names no record. The
	// empty stream is this domain's own; any other is refused.
	Checkpoint         Position
	CheckpointKeyedTo  time.Time
	CheckpointStoredAt time.Time
	NewestStoredAt     time.Time
	CheckpointOpener   Opener

	// StreamCreatedAt is this stream's creation instant ([StreamCreatedAt]) AS A
	// READING OF THE STREAM REPORTS IT NOW, to detect a recreated stream (which
	// restarts its sequences): the loop STOPS when it differs from the instant
	// the checkpoint was committed under. Never take it from the checkpoint row,
	// which would compare the value with itself. Zero skips the comparison; the
	// engine never passes it. A reanchor re-keys it ([Runner.Reanchored]).
	StreamCreatedAt time.Time

	// Epoch is where the per-epoch configuration the domain declared it reads
	// comes from, asked once per BATCH ([ApplyOptions.Epoch]), the transaction,
	// as with [ApplyOptions.Now]. Nil hands every batch none.
	//
	// A SOURCE, NOT A VALUE: a value captured at boot applies one record under
	// different epochs on nodes that restarted at different times. It must not
	// block (it runs on the apply loop) and must be safe to call while the
	// caller changes it.
	Epoch func() map[string]any

	Metrics *metrics.Recorder

	// Logger is where this writes. Nil is the package's component logger, never
	// silence ([loggerOr]).
	Logger *slog.Logger

	// NodeID is this node's own id, and Evicted answers whether the fleet has
	// evicted a node: both pick the remedy for a record from a generation these
	// rows never entered ([passedGeneration.err]). Either unset leaves the
	// peer's sentence, which names both remedies.
	NodeID  string
	Evicted func(ctx context.Context, node string) (bool, error)

	// Before runs at each start of the loop, once the checkpoint's record is verified
	// and before any row changes, with that checkpoint. An error is retried as every
	// other failure of a start is: nothing is applied until it answers nil. Nil runs
	// nothing.
	Before func(ctx context.Context, at Position) error

	// OnDrained is told when this loop first reaches the end of its log after it
	// starts ([Runner.Drained] turns true), not again until it runs again. Nil
	// tells nobody. A push because a node's snapshot gate waits on it
	// ([SkipUnhydrated]).
	//
	// CALLED ON THE APPLY LOOP'S GOROUTINE, outside the runner's lock and after
	// [Runner.Drained] reads true. It must not block: the loop applies nothing
	// until it returns.
	OnDrained func()

	// OnLevel is told each time this loop comes LEVEL with its log (an empty
	// fetch while it holds nothing) having been otherwise since last told. Nil
	// tells nobody. A separate latch from OnDrained because seat claims wait on
	// being level NOW, the strict half of [Health.Established], which recurs
	// after every burst and outage.
	//
	// CALLED ON THE APPLY LOOP'S GOROUTINE, outside the runner's lock, after the
	// drain latch is set and the applied records committed. It must not block.
	OnLevel func()

	// Now is the clock, injectable so a test can drive the time budget.
	Now func() time.Time

	// Witness is told about a record this runner would not authenticate.
	// Optional; see [Witness].
	Witness Witness
}

// Runner is one domain's apply loop: one goroutine beside one checkpoint
// transaction ([checkpoints]), on one pinned connection, its tables' one
// writer. An applier's methods run on one goroutine at a time, so it needs no
// lock.
//
// The store MAY RE-RUN a transaction body, so every effect follows the commit,
// in this order: the publisher's cursor, the waiters at or below it, the
// domain's non-row consequences, then the acks.
//
// Two positions, [Runner.Committed] and [Runner.Reached]; at a doubt it gives
// back what it holds past the checkpoint ([Runner.doubtLocked]).
type Runner struct {
	domain   Domain
	applier  Applier
	fetch    Fetcher
	verifier *recordseal.Verifier
	keys     lookedFor
	log      CheckpointLog
	trim     TrimWord
	node     NodeEstate
	db       Estate
	tables   tables
	spec     StreamSpec
	metrics  *metrics.Recorder
	logger   *slog.Logger
	now      func() time.Time
	opts     ApplyOptions
	epoch    func() map[string]any
	nodeID   string
	evicted  func(ctx context.Context, node string) (bool, error)
	// before is [RunnerDeps.Before].
	before func(ctx context.Context, at Position) error
	// onDrained is [RunnerDeps.OnDrained].
	onDrained func()
	// onLevel is [RunnerDeps.OnLevel].
	onLevel func()

	// witnessTo and witnessedKeys are the audit half of a refusal; see
	// [Witness].
	witnessTo     Witness
	witnessedKeys witnessed

	waiters waiters

	mu sync.Mutex

	// created is the creation instant of the stream the positions are keyed to
	// ([StreamCreatedAt] at construction, or what a reanchor confirmed). UNDER
	// mu: a reanchor re-keys it while the heartbeat compares readings to it.
	created time.Time

	// cursor is the committed checkpoint, and ITS GENERATION IS THE RUNNER'S:
	// every record decoded is placed at it, every anchor read with it. One
	// field, so a reanchor cannot move one without the other.
	cursor Position
	// reached is the REACHED POSITION ([Runner.Reached]): never below cursor,
	// moved past it only by [Runner.reach], and SET wherever cursor is set (a
	// load, a reanchor, a join), each of which replaces the rows it claimed
	// about. UNDER mu.
	reached Position
	// checkpointAt is the broker's instant for the record at the cursor's
	// sequence, zero where unknown ([cursorRow.storedAt]). UNDER mu AND MOVED
	// WITH cursor: a sequence paired with another record's instant is a false
	// divergence ([Runner.VerifyCheckpoint]).
	checkpointAt time.Time
	// untold is the checkpoint [Runner.sayUntold] last named. UNDER mu.
	untold Position

	// newestAt is the checkpoint's [Checkpoint.NewestAt], zero for unknown. UNDER mu,
	// set with the row and only raised as records are consumed.
	newestAt time.Time
	// opener is the checkpoint's [Checkpoint.Opener], judged by only while it stands
	// above cursor ([Checkpoint.Judged]). UNDER mu, set wherever checkpointAt is set
	// with another row's.
	opener Opener
	// rows counts the times the rows under the checkpoint may have been replaced
	// or re-keyed (every load, reanchor, join), so a verification can tell its
	// finding is about a copy this runner no longer holds
	// ([Runner.VerifyCheckpoint]).
	rows uint64

	// shortEnds counts the readings that found the log's end below the checkpoint, so that an older one can't end the verdict
	// ([Runner.ObserveEnd]).
	shortEnds uint64
	// verify is a verification of the checkpoint's record the loop owes before
	// applying past it, set by [Runner.doubtLocked] and cleared only by the loop
	// ([Runner.verifyBeforeApplying]).
	verify bool
	// doubts counts those moments: every record held from before one is given
	// back, not applied, reached or deduplicated ([Runner.Run]'s unwind). A
	// verification settles only the doubt it was asked under. UNDER mu.
	doubts uint64
	// short is what this log lost right after these rows while the loop holds for a
	// snapshot that has it, nil for nothing, and givenUp the sequence below which it
	// stopped waiting ([Runner.holdsShort]). UNDER mu; both go with the rows.
	short   *shortRows
	givenUp uint64
	// reanchors are the reanchors these rows stand after, read by
	// [Runner.loadCursor]: a record one of them made void is consumed into no row
	// ([reanchorRows.voids]).
	reanchors reanchorRows
	// leftOut is what these rows left out, by the generation it was written in ([tables.readLeftOut]).
	leftOut   map[uint32]LeftOut
	deferred  Deferral
	hasDefer  bool
	appliedAt time.Time

	// stopped is the stop that stands ([Runner.Stopped]). It OUTLIVES the run it
	// ended: a run started again on the same rows meets the same record, only as
	// late as the broker redelivers it, and until then they are as frozen. What
	// answers it is the checkpoint moving (a later run's commit, [Runner.advance],
	// a reanchor or an adoption) or a start that gets past it
	// ([Runner.started]). stoppedIn is the run it ended, counted by runs, and
	// stoppedStarting whether that run was still starting.
	stopped         error
	stoppedIn       uint64
	stoppedStarting bool
	runs            uint64

	// unplaced is why the replicated database can't say where these rows stand
	// ([TakePlaces]), nil once a load read it, and unplacedAgain that a load failed at it too.
	// stood is the place they had reached before, of no stream where none was ever loaded.
	unplaced      error
	unplacedAgain bool
	stood         Position

	// lost is why the node has no replicated database open ([Runner.EstateLost]).
	lost error

	// fault is the transient error the loop is retrying, and faultSince when the
	// run of failures began; nil between faults ([Runner.Fault]).
	fault      error
	faultSince time.Time
	// gap is what the log lost after the checkpoint, as the last beat read it ([Runner.ObserveGap]).
	gap LogGap
	// rowless is the record whose own row was missing as the last apply failed. BESIDE fault, which any other failure replaces
	// while this one stands.
	rowless *RowMissingError
	// faultReported is whether this run has been written as
	// `statelog_apply_faulted`, once per run ([Runner.faulted]). Cleared with
	// fault.
	faultReported bool

	// faultUnsaid is that the run's `statelog_apply_retrying` named no reason of the broker's ([unanswered]), so the first
	// one it gives is written too.
	faultUnsaid bool
	// faultSides is every part of the loop that has failed in this run and not
	// succeeded since ([faultSide]); the run ends when the last does
	// ([Runner.recoveredOn]). Cleared with fault.
	faultSides faultSide

	// drained records that this loop has reached the end of its log at least
	// once since it started ([Health.Drained]). Only the loop can witness it: a
	// timer-sampled lag can miss every instant a busy log is empty
	// ([Runner.nextRun]). RESET WHEN THE LOOP RESTARTS, because an adoption
	// installs a peer's rows under a new history.
	drained bool

	// level is whether the last fetch found the loop level with its log and it
	// has since fetched no records, met no failed fetch and not restarted: what
	// makes the next empty fetch news ([RunnerDeps.OnLevel]).
	level bool

	// foreign is the stream this applier's positions do NOT belong to, once the
	// boot's comparison or a live reading ([Runner.ObserveStream]) finds the
	// broker serving another under this domain's name. NOT CLEARED BY A RE-RUN
	// (a verdict about the positions): a reanchor ([Runner.Reanchored]) or
	// adoption ([Runner.Rejoined]) moves them, and a re-run re-derives it from
	// the row ([Runner.loadCursor]). See [Runner.StreamIdentity].
	foreign *foreignStream

	// passed is the generation the FLEET is on for this domain, once a peer
	// re-anchored the log past these rows: found by the heartbeat
	// ([Runner.ObserveFleetGeneration]) or by a record from a generation this
	// applier never entered ([Runner.decode]). Never set for a domain claiming
	// no identity, whose nodes re-anchor one at a time. STICKY LIKE foreign.
	passed *passedGeneration

	// ahead is the verdict of the last reading that found the checkpoint PAST
	// the log's end ([Runner.ObserveEnd]), else nil; kept because fence 0 runs on
	// every append and answers only from what this node knows.
	//
	// NOT STICKY: an end below the checkpoint can be one member's stale view. A
	// later reading clears it once its end reaches THIS verdict's checkpoint, and
	// [Runner.loadCursor] drops it for a checkpoint left. Clearing is safe: past
	// that point the record at the checkpoint separates the histories
	// ([Runner.diverged]).
	ahead *aheadOfLog

	// diverged is the verdict that the log's record at this applier's checkpoint
	// is not the one it consumed ([ErrLogDiverged]); nil until
	// [Runner.VerifyCheckpoint] finds it. STICKY, unlike ahead: a lagging member
	// holds no record, never a different one. Nothing applies past the
	// checkpoint while it holds; a reanchor, an adoption or a re-run over another
	// checkpoint ([Runner.loadCursor]) ends it.
	//
	// DURABLE in the node estate ([NodeEstate]), since the log may lose the
	// record it was found by ([Runner.recallDiverged]); divergedStored says
	// whether it is recorded.
	diverged       *divergedLog
	divergedStored bool

	// lostRead is what this node had read that neither its rows nor the log hold
	// ([ErrReadBefore]), nil for nothing. The loop goes on under it: reads, writes and
	// snapshots refuse. JUDGED AGAIN BY EACH BEAT while it holds, off witnesses that
	// outlive a restart ([Runner.ObserveRead]).
	lostRead *LostRead

	// truncated is the verdict that the log lost records a PEER's rows hold
	// ([ErrLogTruncated]), nil while no reading of the positions register finds
	// one ([Runner.ObserveTruncation]). NOT part of [Runner.StreamIdentity]: only
	// this node's writes refuse ([Runner.Truncated]). RECOMPUTED ON EVERY
	// READING, being a fact about other nodes' rows.
	truncated *Truncation

	// drain is this loop's measured records per second, an exponentially
	// weighted mean over batches (one small batch at a burst's tail is not the
	// rate). A bounded stale read, a refusal's `retry_after_seconds` and the
	// apply-lag alarm divide a backlog by it to report a TIME.
	drain float64

	// commits is the same measurement over TRANSACTIONS: the FSYNC rate, which
	// under `synchronous = FULL` spends a device's write budget. It moves apart
	// from drain because [Runner.nextRun] fills a run toward the transaction
	// budget, so a doubled commits/s at a healthy rows/s is a disk doing twice
	// the work for the same progress.
	commits float64
}

// DrainSmoothing is how much of a new batch's rate enters the measurement. A
// quarter: four batches of a new rate move the estimate about 68 %, while one
// anomalous batch moves it by a quarter of its own error.
const DrainSmoothing = 0.25

// NewRunner builds a domain's apply loop, refusing a dependency set that
// cannot produce a correct apply rather than discovering it mid-stream.
func NewRunner(d RunnerDeps) (*Runner, error) {
	switch {
	case d.Domain == nil:
		return nil, fmt.Errorf("statelog: applier has no domain")
	case d.Applier == nil:
		return nil, fmt.Errorf("statelog: applier has no state machine")
	case d.Fetch == nil:
		return nil, fmt.Errorf("statelog: applier has no fetcher")
	case d.Log == nil:
		return nil, fmt.Errorf("statelog: applier has no reader of its log by " +
			"position, so it cannot establish that the record at its checkpoint " +
			"is the one it consumed there — and without that a restored log " +
			"written past its rows is applied on top of them")
	case d.Node == nil:
		return nil, fmt.Errorf("statelog: applier has no estate of this node's " +
			"own to remember a log that diverged from its rows in, and would " +
			"forget it at the first restart after the log lost the record it " +
			"was found by")
	case d.Node.Estate() != store.EstateNode:
		// The replicated estate answers Estate like the node's, so the type
		// does not stop it; a verdict written there is lost on the adoption
		// that replaces the file, when it is needed.
		return nil, fmt.Errorf("statelog: applier was handed the %q estate as "+
			"this node's own; a log's divergence verdict is kept in the node's "+
			"file (store.OpenNode), which no adoption replaces", d.Node.Estate())
	case d.DB == nil:
		return nil, fmt.Errorf("statelog: applier has no database")
	case d.Verifier == nil:
		// Refused, not defaulted to accepting: the boot fails naming the keyring.
		return nil, fmt.Errorf("%w: %s's applier has no verifier, so it would apply "+
			"any record that reached the broker — the fleet's keys are required "+
			"wherever a state-log domain runs", recordseal.ErrUnsigned, d.Domain.Name())
	}
	spec := d.Spec
	if err := spec.Instantiates(d.Domain); err != nil {
		return nil, err
	}
	checkpoint := d.Checkpoint
	switch checkpoint.Stream {
	case "":
		checkpoint.Stream = spec.Name
	case spec.Name:
	default:
		return nil, fmt.Errorf("%w: %s's applier was handed a checkpoint on %s",
			ErrWrongStream, d.Domain.Name(), checkpoint.Stream)
	}
	t, err := newTables(d.Domain, spec)
	if err != nil {
		return nil, err
	}
	if deriver, ok := d.Applier.(Deriver); ok {
		if t.derivation = deriver.DerivationVersion(); t.derivation < 1 {
			return nil, fmt.Errorf("statelog: %s's applier derives at version %d — "+
				"a Deriver's rules start at 1, because 0 is what a checkpoint "+
				"written by no known rules holds", d.Domain.Name(), t.derivation)
		}
	}
	logger := loggerOr(d.Logger)
	now := d.Now
	if now == nil {
		now = time.Now
	}
	// ROWS OF A DELETED STREAM ARE ITS ROWS FROM THE START: until the loop has
	// loaded the row, the heartbeat would publish its sequence as one on the live
	// stream, which the trim counts ([Runner.KeyedTo]).
	var foreign *foreignStream
	if IdentityOf(d.CheckpointKeyedTo, d.StreamCreatedAt, true) == StreamRecreated {
		foreign = &foreignStream{keyed: d.CheckpointKeyedTo, live: d.StreamCreatedAt}
	}
	return &Runner{
		foreign:   foreign,
		domain:    d.Domain,
		applier:   d.Applier,
		fetch:     d.Fetch,
		verifier:  d.Verifier,
		keys:      lookedFor{look: d.LookForKeys},
		log:       d.Log,
		trim:      TrimWord{Of: d.Removed, Exact: d.Domain.ClaimsIdentity()},
		node:      d.Node,
		db:        d.DB,
		tables:    t,
		spec:      spec,
		metrics:   d.Metrics,
		logger:    logger,
		now:       now,
		created:   d.StreamCreatedAt,
		nodeID:    d.NodeID,
		evicted:   d.Evicted,
		before:    d.Before,
		onDrained: d.OnDrained,
		onLevel:   d.OnLevel,

		witnessTo: d.Witness,
		opts: ApplyOptions{
			ArbitratedKinds: spec.ArbitratedKinds,
		},
		epoch: d.Epoch,
		// THE CHECKPOINT AND THE RECORD IT NAMES, together, for the reason
		// [Runner.checkpointAt] gives.
		cursor:       checkpoint,
		reached:      checkpoint,
		checkpointAt: d.CheckpointStoredAt,
		newestAt:     d.NewestStoredAt,
		opener:       d.CheckpointOpener,
	}, nil
}

// batchOptions is what every record of one transaction is applied under. The
// epoch is read here per batch, so an activation reaches the next batch
// ([RunnerDeps.Epoch]).
func (r *Runner) batchOptions(now time.Time) ApplyOptions {
	opts := r.opts
	opts.Now = now
	opts.MaxVariables = r.db.Caps().MaxVariables
	if r.epoch != nil {
		opts.Epoch = r.epoch()
	}
	return opts
}

// Committed is this node's COMMITTED CHECKPOINT: what its row holds, so where a
// restart resumes, what the heartbeat publishes ([Runner.Stance]) and the write
// fence reads. A reader waits for [Runner.Reached].
func (r *Runner) Committed() Position {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cursor
}

// Reached is the position this node's rows are CURRENT THROUGH: every record at
// or below it is committed, or is a barrier this loop has decoded and verified
// that writes no row ([writesNoRow]). Never below [Runner.Committed].
//
// IT IS WHAT A READER WAITS FOR, NEVER WHAT IS DURABLE. A barrier writes no row,
// so a stalled fsync is no reason to answer `behind`; but a barrier reached and
// not committed is unacknowledged, and a restart reaches it again.
func (r *Runner) Reached() Position {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reached
}

// ReachedOn is [Runner.Reached] with the creation instant of the stream it is a
// position on ([Runner.KeyedTo]), in one reading: a reanchor moves both, and either one
// beside the other's old value names a place in a history it isn't of.
//
// THE LAST PLACE KNOWN while the database can't say ([Stance.Unread]): no row is answered from
// it then, and a peer that answers instead must hold at least as much. Where none was ever
// known it is on no stream, which is unknown and never the log's beginning.
func (r *Runner) ReachedOn() (at Position, keyedTo time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unplaced != nil {
		if r.stood.Stream == "" {
			return Position{}, time.Time{}
		}
		return r.stood, r.keyedLocked()
	}
	return r.reached, r.keyedLocked()
}

// doubtLocked records a moment after which the log past the checkpoint may be
// ANOTHER HISTORY: a run starting, a fetch failing, an end read below what the
// loop holds. Called under mu. It:
//
//   - owes a verification ([Runner.verifyBeforeApplying]): nothing past the
//     checkpoint applies until the log holds the record the checkpoint names;
//   - sends reached back to the checkpoint, since an uncommitted barrier may be
//     gone from the log;
//   - counts the doubt ([Runner.doubts]), so the loop drops everything held from
//     before it and an older verification does not settle it.
func (r *Runner) doubtLocked() {
	r.verify = true
	r.doubts++
	r.reached = r.cursor
}

// doubted is how many doubts this runner has recorded ([Runner.doubts]).
func (r *Runner) doubted() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.doubts
}

// settledLocked takes a verification that found the checkpoint's record, asked
// when [Runner.doubts] stood at doubts. It clears the verification owed unless
// a doubt was recorded since. Called under mu.
func (r *Runner) settledLocked(doubts uint64) {
	if r.doubts == doubts {
		r.verify = false
	}
}

// mayCommitBeside reports whether the checkpoint transaction beside the loop
// may commit batch now ([checkpoints]): not while a divergence holds, nor while
// a verification is owed for anything in it past the checkpoint. Redeliveries
// at or below the checkpoint need none, so their acks are not held up.
func (r *Runner) mayCommitBeside(batch []Record) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.diverged != nil {
		return false
	}
	return !r.verify || highest(batch, Position{}).Packed() <= r.cursor.Packed()
}

// reach moves the reached position over what run carries that writes no row
// ([reachedOver]) and releases every waiter at or below it, on the loop before
// any transaction ([waiters.release]).
//
// NOT WHILE ANYTHING PAST THE CHECKPOINT MAY BE ANOTHER HISTORY (a verification
// owed, a divergence), AND NOT WHILE THIS NODE RETAINS A RECORD: a barrier
// whose scope meets a retained one is retained too, a row, so only commits move
// it.
func (r *Runner) reach(run []Record) {
	r.mu.Lock()
	if r.verify || r.diverged != nil || r.hasDefer {
		r.mu.Unlock()
		return
	}
	at := reachedOver(r.reached, run, r.spec.ArbitratedKinds)
	moved := at != r.reached
	r.reached = at
	r.mu.Unlock()
	if moved {
		r.waiters.release(at)
	}
}

// reachedThrough reports whether every record run carries is at or below the
// reached position — committed already, or a barrier this loop has reached —
// so its whole transaction would be the checkpoint, and it may go to the one
// beside the loop ([checkpoints]).
func (r *Runner) reachedThrough(run []Record) bool {
	return highest(run, Position{}).Packed() <= r.Reached().Packed()
}

// Stance is one reading of where a runner stands: its committed checkpoint, the
// broker's instant for the record at it (zero where unknown), the creation instant of
// the stream it is on ([Runner.KeyedTo]), and WHICH COPY of its rows it was read from.
//
// THE COMMITTED CHECKPOINT, NEVER [Runner.Reached]: a stance is published
// ([coord.DomainPosition]) and counted by the trim, so an uncommitted barrier
// would let a restart resume below a purged floor. ONE READ under one lock
// ([Runner.checkpointAt], [Runner.ObserveTruncation]). The unexported reached
// is for [Runner.ObserveEnd] alone, read BEFORE the end; nothing publishes it.
//
// Opener is the checkpoint's [Checkpoint.Opener], zero once the rows consumed it.
type Stance struct {
	At       Position
	StoredAt time.Time
	KeyedTo  time.Time
	Opener   Opener

	// Unread is why nobody knows where it stands ([TakePlaces]). At is then the log's beginning,
	// which holds the trim there in the register's row and says NOTHING of the rows: whoever
	// judges by a stance asks this first.
	Unread error

	rows      uint64
	shortEnds uint64
	reached   Position
}

// Stance reads where this runner stands — see [Stance].
func (r *Runner) Stance() Stance {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := Stance{At: r.cursor, StoredAt: r.checkpointAt, KeyedTo: r.keyedLocked(), Unread: r.unplaced,
		rows: r.rows, shortEnds: r.shortEnds, reached: r.reached}
	if r.opener.Seq > r.cursor.Seq {
		s.Opener = r.opener
	}
	return s
}

// checkpointLocked is the whole checkpoint the rows stand at, under r.mu.
func (r *Runner) checkpointLocked() Checkpoint {
	return Checkpoint{At: r.cursor, KeyedTo: r.keyedLocked(), StoredAt: r.checkpointAt,
		NewestAt: r.newestAt, Opener: r.opener}
}

// StreamCreatedAt is the creation instant of the stream this runner's positions
// are keyed to, which live readings ([Runner.ObserveStream]) and the
// checkpoint's load compare against. Not a boot-time copy: a reanchor re-keys it.
func (r *Runner) StreamCreatedAt() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.created
}

// KeyedTo is the creation instant of the stream this runner's CHECKPOINT is
// keyed to. It is [Runner.StreamCreatedAt] except while the recreation verdict
// holds, when the runner may carry either instant; the verdict holds the rows'
// own, which a published position must name ([coord.DomainPosition]).
func (r *Runner) KeyedTo() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.keyedLocked()
}

// keyedLocked is [Runner.KeyedTo] under r.mu.
func (r *Runner) keyedLocked() time.Time {
	if r.foreign != nil {
		return r.foreign.keyed
	}
	return r.created
}

// Reanchored re-keys this runner to the stream an operator's reanchor adopted:
// the checkpoint it committed, the creation instant the operator confirmed,
// the broker's instant for the log's record there (zero where none), which a diverged
// log is judged against from here on, and the newest one the rows account for.
//
// It clears what a re-run may not: the recreation verdict, a passed generation
// the new one reached, an end read against the old checkpoint and a divergence
// about its record no longer hold. CALLED WITH THE LOOP STOPPED: a running loop
// could commit at the old generation after the reanchor's transaction. The next
// run resumes from the committed row ([ReanchorCase]).
func (r *Runner) Reanchored(cp Checkpoint) error {
	at, created := cp.At, cp.KeyedTo
	if at.Stream != r.spec.Name {
		return fmt.Errorf("%w: a reanchor of %s named a checkpoint on %s",
			ErrWrongStream, r.spec.Name, at.Stream)
	}
	if created.IsZero() {
		return fmt.Errorf("statelog: a reanchor of %s named no creation instant, "+
			"and a runner keyed to none detects no later rebuild", r.spec.Name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if at.Generation <= r.cursor.Generation {
		return fmt.Errorf("statelog: a reanchor of %s named generation %d and this "+
			"runner already stands at %s — a reanchor moves a domain into a "+
			"generation it has not been in", r.spec.Name, at.Generation, r.cursor)
	}
	r.created = created
	r.cursor, r.checkpointAt, r.opener = at, cp.StoredAt, cp.Opener
	r.newestAt = later(r.newestAt, later(cp.StoredAt, cp.NewestAt))
	r.reached = at
	r.rows++
	// The divergence's node-estate record is about the checkpoint this left;
	// [Runner.recallDiverged] removes it on its next read.
	r.foreign, r.ahead, r.diverged, r.divergedStored = nil, nil, nil, false
	// What the replaced database had read was asked about by the reanchor.
	r.lostRead = nil
	// A peer's truncation was about the generation this left.
	r.truncated = nil
	if r.passed != nil && at.Generation >= r.passed.fleet {
		r.passed = nil
	}
	// Whatever stopped the loop, or held it, was about the checkpoint this left.
	r.stopped, r.short, r.givenUp = nil, nil, 0
	return nil
}

// Stopped is the error that halted this applier, or nil.
//
// A STOP IS PERMANENT and only [ErrStopped] is one: a gate this build cannot
// read, a hole that will not close, a recreated stream, an undecodable
// envelope. Every other failure is retried ([Runner.Run]) and reported through
// [Runner.Fault].
func (r *Runner) Stopped() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stopped
}

// started drops the stop a completed start answers: one a start itself met, or
// one over a verdict on the rows' history, which [Runner.loadCursor] has just
// found not to hold. A stop at a record past the checkpoint stands, since a start
// reads none.
func (r *Runner) started() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stoppedStarting || stopCauseOf(r.stopped).anotherHistory() {
		r.stopped = nil
	}
}

// ObserveStream takes one LIVE reading of the creation instant of this
// applier's stream ([StreamCreatedAt]), and answers the recreation
// ([ErrStreamRecreated]) the one time it establishes that the stream is not the
// one this applier started against, nil otherwise. The verdict comes with its
// sentence: a reanchor can clear it before a second read.
//
// TOLD RATHER THAN ASKING: a stream remade under a running node counts from 1
// at the same generation, so nothing the loop reads sees it. The heartbeat
// ([PositionHeartbeat]) and the fence on an expectation of zero hand the
// instant here, so reads and writes consult one verdict. A zero instant
// ([StreamUnknown]), or a runner with no identity declared, establishes nothing.
func (r *Runner) ObserveStream(live time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.foreign != nil {
		// A NEW VALUE: [Runner.Identity] reads the shared pointer unlocked.
		if judged := IdentityOf(r.foreign.keyed, live, true); judged != StreamUnknown {
			r.foreign = &foreignStream{keyed: r.foreign.keyed, live: r.foreign.live,
				confirmed: judged == StreamRecreated}
		}
		return nil
	}
	if IdentityOf(r.created, live, true) != StreamRecreated {
		return nil
	}
	r.foreign = &foreignStream{keyed: r.created, live: live, confirmed: true}
	return r.foreign.err(r.domain.Name(), r.spec.Name)
}

// RecreationStale reports whether this applier holds a recreation verdict that
// a live reading contradicts: its rows are keyed to exactly the stream the
// broker serves.
//
// An adoption can key the rows to the live stream ([Runner.Rejoined]). When its
// re-key failed, [Runner.loadCursor] judges a stream it never read as another:
// the loop stops as recreated over the fleet's history, and a reanchor refuses.
// So when this answers true, the engine asks for a join to re-key against a
// reading taken now.
func (r *Runner) RecreationStale(live time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.foreign != nil && IdentityOf(r.foreign.keyed, live, true) == StreamSame
}

// ObserveEnd takes one LIVE reading of the log's last sequence, paired with
// where this applier stood as the caller read it BEFORE asking the broker
// ([Runner.Stance]; a checkpoint read after the end passes it on a healthy busy
// log): established is true the one time a reading finds the checkpoint past
// the end, reached the one time a later one finds the end at or past it. The
// checkpoint reaches as far as its [Opener], which a log ending below it lost.
//
// An end below the reached position owes a verification ([Runner.doubtLocked])
// even short of the checkpoint. Once a restored log is written past the
// checkpoint its end clears the verdict, so the record at the checkpoint decides
// ([Runner.verifyBeforeApplying]): another is [ErrLogDiverged], which does not
// clear.
func (r *Runner) ObserveEnd(s Stance, last uint64) (established, reached bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	at := s.At
	if s.Unread != nil || r.unplaced != nil {
		return false, false // the beginning it names is no place, to find past an end or to clear one by
	}
	if at.Generation < r.cursor.Generation {
		// A reading from before a reanchor says nothing about the adopted
		// stream, and a verdict on it would refuse writes until the log reached
		// a number the node never stands at again.
		return false, false
	}
	// NOR ONE ABOUT ROWS THAT WERE REPLACED SINCE, within one generation too: a verdict on it would name a checkpoint that this node
	// no longer has, and stand until the log reached that. ONLY WHERE THE CHECKPOINT MOVED WITH THEM: a loop that starts counts its
	// rows anew, and the reading is as true of what it loaded. It can still end one, since the end is the log's own.
	current, opener := s.rows == r.rows || at == r.cursor, s.Opener.Seq
	if current && pastEnd(max(s.reached.Seq, opener), last) {
		// Reached is never below the checkpoint, so this covers a checkpoint
		// past the end too.
		r.doubtLocked()
	}
	if current && pastEnd(max(at.Seq, opener), last) {
		since := r.now()
		if established = r.ahead == nil; !established {
			since = r.ahead.since
		}
		r.shortEnds++
		r.ahead = &aheadOfLog{at: at, opener: opener, last: last, since: since}
		return established, false
	}
	// ONE ASKED BEFORE THE LOG WAS LAST FOUND SHORT ENDS NOTHING. A write reads the end beside the heartbeat, so its reading from
	// before a restore can come in after the heartbeat's from since.
	if r.ahead == nil || s.shortEnds != r.shortEnds {
		return false, false
	}
	if pastEnd(r.ahead.reach(), last) {
		// Still past it: moves only the end. A NEW value, never a write through
		// the shared pointer ([Runner.StreamIdentity] reads it unlocked).
		r.ahead = &aheadOfLog{at: r.ahead.at, opener: r.ahead.opener, last: last, since: r.ahead.since}
		return false, false
	}
	r.ahead = nil
	return false, true
}

// StreamIdentity is nil while every position this applier holds is a sequence
// on the stream the broker serves, in the history the log continues. Reads and
// writes both consult it. Otherwise it wraps, in [findingOf]'s order:
//
//   - [ErrGenerationPassed]: a peer re-anchored past this generation; until an
//     adoption.
//   - [ErrStreamRecreated]: the stream was rebuilt; until a reanchor or adoption.
//   - [ErrLogDiverged]: the log's record at the checkpoint is another; until a
//     reanchor or adoption.
//   - [ErrAheadOfLog]: the log's end was last read below the checkpoint; while
//     it stays below.
//   - what [TakePlaces] couldn't read of these rows' place; until a load does.
func (r *Runner) StreamIdentity() error { return r.Identity().Err }

// IdentityReading is one reading of an applier's identity verdicts, taken
// under one lock: a reanchor clears them all at once, so two separate reads can
// find a flag set and its sentence gone.
type IdentityReading struct {
	// Err is [Runner.StreamIdentity]'s answer: the first finding, nil while
	// the log is the one these rows were derived from.
	Err error

	// Diverged is [Runner.Diverged], held even where Err names another
	// finding first. When it is true, Err is never nil.
	Diverged bool

	// OpenerLost is that the log ends below the generation record this node's rows
	// follow it to ([Opener]), which their position does not show ([Health.AheadOfLog]).
	OpenerLost bool
}

// Identity reads [Runner.StreamIdentity] and what stands behind it together.
func (r *Runner) Identity() IdentityReading {
	r.mu.Lock()
	foreign, passed, diverged, lost, ahead := r.foreign, r.passed, r.diverged, r.lostRead, r.ahead
	unplaced := r.unplaced
	r.mu.Unlock()
	if unplaced != nil {
		unplaced = fmt.Errorf("%w: %w", ErrStoreUnreadable, unplaced)
	}
	return IdentityReading{
		Err:      cmp.Or(identityOf(r.domain.Name(), r.spec.Name, foreign, passed, diverged, lost, ahead), unplaced),
		Diverged: diverged != nil, OpenerLost: ahead != nil && ahead.opener > ahead.at.Seq,
	}
}

// KnownHealth is what this process found about how the rows stand on their log, the last time
// anybody looked, and asks nobody: EVERY finding by itself, where [Runner.StreamIdentity] names
// the first. No verdict at all on rows a swap has just put in place, which only the next
// heartbeat holds to the log.
func (r *Runner) KnownHealth() Health {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := Health{Position: r.cursor, StreamRecreated: r.foreign != nil, GenerationPassed: r.passed != nil,
		LogDiverged: r.diverged != nil, ReadBefore: r.lostRead != nil}
	if r.ahead != nil {
		last := r.ahead.last
		h.Position, h.LastSeq, h.OpenerLost = r.ahead.at, &last, r.ahead.opener > r.ahead.at.Seq
	}
	return h
}

// identityOf is [Runner.StreamIdentity]'s order over one reading.
func identityOf(domain, stream string, foreign *foreignStream, passed *passedGeneration,
	diverged *divergedLog, lost *LostRead, ahead *aheadOfLog) error {

	switch findingOf(foreign, passed, diverged, lost, ahead) {
	case foundRecreated:
		return foreign.err(domain, stream)
	case foundPassed:
		return passed.err(domain, stream, foreign != nil)
	case foundDiverged:
		return diverged.err(stream)
	case foundLostRead:
		return lost.err(stream)
	}
	// Last: a divergence is definitive, a checkpoint past the end may be one
	// member's stale answer, and both can hold at once.
	if ahead != nil {
		return ahead.err(stream)
	}
	return nil
}

// ObserveTruncation takes one reading of the positions register (the peer whose
// rows hold records the log lost, or nil when no peer's do) and reports the
// transition: established the one time a reading finds such a peer, cleared
// the one time a later one finds none. THE ENGINE'S READING, because the facts
// are other nodes'; an unreadable register is never handed here and leaves the
// verdict as it was.
//
// s is where this runner stood when the reading was taken ([Runner.Stance]). A
// reading about rows it no longer holds changes nothing: it would refuse writes
// of a node whose rows now head the log, or clear a fence still needed.
func (r *Runner) ObserveTruncation(s Stance, t *Truncation) (established, cleared bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	// Every reload, reanchor and join moves the count, and every generation
	// change is one of those.
	if s.rows != r.rows {
		return false, false
	}
	had := r.truncated != nil
	if t == nil {
		r.truncated = nil
		return false, had
	}
	// A NEW VALUE, never a write through the shared pointer.
	found := *t
	if found.since = r.now(); had {
		found.since = r.truncated.since
	}
	r.truncated = &found
	return !had, false
}

// Truncation is the finding this runner holds of a peer whose rows hold records
// the log lost, nil while it holds none. READ ONLY: the runner reads it unlocked.
func (r *Runner) Truncation() *Truncation {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.truncated
}

// Truncated is nil while no peer's rows are known to hold records the log lost,
// and the refusal naming the peer once one is — see [ErrLogTruncated]. The
// publisher refuses every write on it but an eviction or a readmission.
func (r *Runner) Truncated() error {
	r.mu.Lock()
	t := r.truncated
	r.mu.Unlock()
	if t == nil {
		return nil
	}
	return t.err(r.spec.Name)
}

// Diverged reports whether this applier holds the verdict that the log diverged
// from its rows ([ErrLogDiverged]), whatever else [Runner.StreamIdentity]
// would answer first.
func (r *Runner) Diverged() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.diverged != nil
}

// DivergedSince is [Runner.Diverged] of rows that can't say where they are and had read the log up to stood. A RUNNER BUILT SINCE
// HOLDS NO VERDICT and takes up none ([Runner.recallDiverged]), so what this node recorded of them answers.
func (r *Runner) DivergedSince(ctx context.Context, stood coord.StoodIn) (bool, error) {
	if r.Diverged() {
		return true, nil
	}
	recorded, found, err := readDiverged(ctx, r.node, r.spec.Name)
	return found && recorded.about(LastReadAt(r.spec.Name, stood)), err
}

// checkpointCheck is what one comparison of the checkpoint's record with the
// log concluded.
type checkpointCheck int

const (
	// checkpointSettled: the log holds the record the checkpoint names, or
	// nothing can be compared: the checkpoint names no record, the record is
	// below the log's first sequence, or a compacted log superseded it.
	checkpointSettled checkpointCheck = iota

	// checkpointUnreached: the log ends below the checkpoint ([Runner.ObserveEnd]
	// refuses on it).
	checkpointUnreached

	// checkpointDiverged: the log holds ANOTHER record at the checkpoint's
	// sequence, or none there and one below it newer than any these rows consumed
	// ([ErrLogDiverged]).
	checkpointDiverged

	// checkpointUntold: the trim removed the record, and doesn't say which it was.
	checkpointUntold
)

// VerifyCheckpoint compares the log's record at this applier's checkpoint with
// the one the checkpoint names, and answers the divergence ([ErrLogDiverged])
// as it was found, the one time it establishes it; nil otherwise. A reanchor
// clearing the verdict later changes nothing the caller holds.
//
// On one stream a sequence names one record for ever, so a different record
// means a broker restored from an older copy and written past these rows. Two
// broker instants are compared for EQUALITY, so no clocks are ordered; where a
// compacted log holds none there, [writtenSince] decides. Asked by the loop
// after a doubt ([Runner.verifyBeforeApplying]), by every heartbeat and by a first
// write to an object ([Runner.VerifyCheckpointWithin]). A verdict recorded before a
// restart is recalled first ([Runner.recallDiverged]): a lost record can't lift it.
func (r *Runner) VerifyCheckpoint(ctx context.Context) (established, err error) {
	return r.verifyCheckpoint(ctx, nil)
}

// VerifyCheckpointWithin is [Runner.VerifyCheckpoint] for a write that has just read the log's ends, so it costs the record alone.
//
// NOTHING IS COMPARED WHERE A DOMAIN CLAIMS NO IDENTITY, as the usage log's alone does: a node derives only its own days there, and
// joins another node's with the log's own last record of it before it puts that back. That log is compacted, too: while a node is
// behind, a newer record of the same subject can have replaced its checkpoint's, and telling that from a restore can take the
// trim's row, which that domain's fence asks for on no write.
func (r *Runner) VerifyCheckpointWithin(ctx context.Context, ends LogEnds) (established, err error) {
	if !r.domain.ClaimsIdentity() {
		return nil, nil
	}
	return r.verifyCheckpoint(ctx, &ends)
}

// verifyCheckpoint is both, over ends where the caller has them.
func (r *Runner) verifyCheckpoint(ctx context.Context, ends *LogEnds) (established, err error) {
	recalled, err := r.recallDiverged(ctx)
	if err != nil {
		return nil, err
	}
	_, found, err := r.checkCheckpoint(ctx, ends)
	// At most one is set: an adopted verdict leaves none to establish.
	if verdict := cmp.Or(recalled, found); verdict != nil {
		established = verdict.err(r.spec.Name)
	}
	return established, err
}

// recallDiverged makes this runner's divergence verdict durable, or adopts one
// this node recorded before a restart, and answers the verdict the one time it
// adopts one.
//
// A HELD VERDICT NOT YET RECORDED is recorded. With none held, a recorded one is
// adopted only while it is about the checkpoint this runner stands at (same
// position, same record): those are the rows it was found against. Any other is
// about a file a reanchor or adoption replaced, and is removed: those alone end
// a divergence, never a reading of the log. ROWS THAT CAN'T SAY WHERE THEY ARE
// tell neither, so beside them it is left as it is.
//
// WHERE THE DATABASE FAILS IT, nobody has compared the rows ([ErrUncompared]), but for a held verdict: that did.
func (r *Runner) recallDiverged(ctx context.Context) (*divergedLog, error) {
	r.mu.Lock()
	cp, held, stored, rows, unplaced := r.checkpointLocked(), r.diverged, r.divergedStored, r.rows, r.unplaced != nil
	r.mu.Unlock()
	if held != nil {
		if stored {
			return nil, nil
		}
		if err := writeDiverged(ctx, r.node, r.spec.Name, *held, r.now()); err != nil {
			return nil, err
		}
		r.mu.Lock()
		if r.diverged == held {
			r.divergedStored = true
		}
		r.mu.Unlock()
		return nil, nil
	}
	if unplaced {
		return nil, nil
	}
	recorded, found, err := readDiverged(ctx, r.node, r.spec.Name)
	switch {
	case err != nil:
		return nil, fmt.Errorf("%w: %w", ErrUncompared, err)
	case !found:
		return nil, nil
	}
	// A verdict is only reached against a checkpoint naming a record, so a row
	// naming another, or none, is another file's.
	if !recorded.about(cp) {
		if err := clearDiverged(ctx, r.node, r.spec.Name, recorded); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrUncompared, err)
		}
		return nil, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rows != rows || r.diverged != nil {
		// Re-keyed under the read: the next call judges it afresh.
		return nil, nil
	}
	recorded.opener = recorded.at != cp.At
	r.diverged, r.divergedStored = &recorded, true
	return &recorded, nil
}

// checkCheckpoint is [Runner.VerifyCheckpoint], reporting which of the three
// outcomes it reached and the verdict it established, if it did. ends is read here where it's nil. AN OLDER ONE IS SAFE: a
// checkpoint that has moved past it since is unreached, which is no verdict.
func (r *Runner) checkCheckpoint(ctx context.Context, ends *LogEnds) (checkpointCheck, *divergedLog, error) {
	// The pair under one lock, read together or not at all.
	r.mu.Lock()
	stands, rows := r.checkpointLocked(), r.rows
	r.mu.Unlock()
	cp := stands.Judged()
	at := cp.At
	if at.Seq > 0 && cp.StoredAt.IsZero() {
		// A checkpoint naming no record (a reanchor placed it where the log held
		// none) is compared with nothing; past the end it is unreached.
		if ends == nil {
			first, last, err := r.log.Bounds(ctx)
			if err != nil {
				return 0, nil, fmt.Errorf("statelog: read %s's ends to verify the "+
					"checkpoint %s: %w", r.spec.Name, at, err)
			}
			ends = &LogEnds{First: first, Last: last}
		}
		if pastEnd(at.Seq, ends.Last) {
			return checkpointUnreached, nil, nil
		}
		return checkpointSettled, nil, nil
	}
	compare := func() (checkpointCheck, time.Time, error) { return compareCheckpoint(ctx, r.log, cp, r.trim) }
	if ends != nil {
		compare = func() (checkpointCheck, time.Time, error) { return compareRecord(ctx, r.log, cp, *ends, r.trim) }
	}
	check, held, err := compare()
	if err == nil && check == checkpointUntold {
		r.sayUntold(ctx, at)
		return checkpointSettled, nil, nil
	}
	if err != nil || check != checkpointDiverged {
		return check, nil, err
	}
	r.mu.Lock()
	if r.rows != rows || at.Generation < r.cursor.Generation {
		r.mu.Unlock()
		// Rows replaced between the reads: a finding about a copy no longer
		// held; the next verification reads the current pair.
		return checkpointSettled, nil, nil
	}
	var established *divergedLog
	if r.diverged == nil {
		established = &divergedLog{at: at, opener: at != stands.At, consumed: cp.StoredAt, held: held}
		r.diverged, r.divergedStored = established, false
	}
	r.mu.Unlock()
	// Recorded at once in the node estate, so a restart after the log lost the
	// record cannot lift it. A failure leaves it held in memory (the loop refuses
	// on it) and recorded on the next verification ([Runner.recallDiverged]).
	_, err = r.recallDiverged(ctx)
	return checkpointDiverged, established, err
}

// sayUntold says once that rows ending at at couldn't be compared with the log, which
// starts right above them: no row of the trim's names the record there. They go on.
func (r *Runner) sayUntold(ctx context.Context, at Position) {
	r.mu.Lock()
	said := r.untold == at
	r.untold = at
	r.mu.Unlock()
	if said {
		return
	}
	r.logger.WarnContext(ctx, "statelog_checkpoint_unverified", "domain", r.domain.Name(), "stream", r.spec.Name,
		"checkpoint", at.Seq,
		"detail", "the trim removed the record this node's rows end at, and no row of it says which record "+
			"that was, so this node can't tell whether it's the one its rows applied. If the broker was "+
			"restored from an older copy while this node was away, its rows may lack records that were "+
			"written and trimmed since. It goes on. If another data node was up throughout, take its "+
			"snapshot to be sure: stop this node, "+MoveAside+" and start it again, which gives up what "+
			"only its rows hold. "+AsksOnce)
}

// CheckpointDiverged reports whether log is, at checkpoint cp, ANOTHER history than
// the one it was consumed from, and the instant of the record that shows it, for
// a reader that is not the checkpoint's runner (a reanchor deciding its case).
// FALSE WHENEVER NOTHING CAN BE COMPARED ([checkpointSettled],
// [checkpointUnreached]).
func CheckpointDiverged(ctx context.Context, log CheckpointLog, cp Checkpoint, trim TrimWord) (time.Time, bool, error) {
	check, held, err := compareCheckpoint(ctx, log, cp, trim)
	return held, check == checkpointDiverged, err
}

// compareCheckpoint is the one comparison of a checkpoint's record with the
// log's record at the same sequence — see [Runner.VerifyCheckpoint].
func compareCheckpoint(ctx context.Context, log CheckpointLog, cp Checkpoint, trim TrimWord) (
	checkpointCheck, time.Time, error) {

	cp = cp.Judged()
	if cp.At.Seq == 0 || cp.StoredAt.IsZero() {
		return checkpointSettled, time.Time{}, nil
	}
	first, last, err := log.Bounds(ctx)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("statelog: read %s's ends to verify the "+
			"record at the checkpoint %s: %w", cp.At.Stream, cp.At, err)
	}
	return compareRecord(ctx, log, cp, LogEnds{First: first, Last: last}, trim)
}

// compareRecord is [compareCheckpoint] over ends the caller already read, of cp by the
// record it is judged by ([Checkpoint.Judged]).
func compareRecord(ctx context.Context, log CheckpointLog, cp Checkpoint, ends LogEnds, trim TrimWord) (
	checkpointCheck, time.Time, error) {

	cp = cp.Judged()
	at := cp.At
	if at.Seq == 0 || cp.StoredAt.IsZero() {
		return checkpointSettled, time.Time{}, nil
	}
	switch {
	case pastEnd(at.Seq, ends.Last):
		return checkpointUnreached, time.Time{}, nil
	case at.Seq < ends.First:
		// NOTHING LEFT TO COMPARE WITH, so by what the trim removed ([Removed]). Where the
		// log still holds a record down here it is newer than any removed below it.
		since, unseen, err := removedUnseen(ctx, log, trim, cp, ends)
		switch {
		case err != nil:
			return checkpointSettled, time.Time{}, err
		case unseen:
			return checkpointDiverged, since, nil
		case trim.Exact && trim.about(cp, ends) && since.IsZero():
			return checkpointUntold, time.Time{}, nil
		}
		return checkpointSettled, since, nil
	}
	_, _, held, ok, err := log.At(ctx, at.Seq)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("statelog: read %s's record at the "+
			"checkpoint %s to verify it: %w", at.Stream, at, err)
	}
	if !ok {
		since, another, err := writtenSince(ctx, log, cp)
		if err == nil && !another {
			// REMOVED SINCE THE ENDS WERE READ, or replaced: the trim's row, read after
			// the record was found gone, tells which.
			since, another, err = removedUnseen(ctx, log, trim, cp, LogEnds{First: at.Seq + 1, Last: ends.Last})
		}
		if err != nil || !another {
			return checkpointSettled, time.Time{}, err
		}
		return checkpointDiverged, since, nil
	}
	if SameRecord(held, cp.StoredAt) {
		return checkpointSettled, held, nil
	}
	return checkpointDiverged, held, nil
}

// writtenSince reports whether log holds, at or below checkpoint cp, a record newer
// than any the rows consumed up to it, and that record's instant.
//
// THE WITNESS WHERE NO RECORD STANDS AT THE CHECKPOINT, which on a compacted log a
// later record of the same subject replaces. The rows consumed everything the log held
// up to there, so a newer record was written after a restore. Against the NEWEST
// instant, never the checkpoint's own: the broker stamps by its leader's clock, so
// after a change of leader a record can be older than the one before it.
func writtenSince(ctx context.Context, log CheckpointLog, cp Checkpoint) (time.Time, bool, error) {
	if cp.NewestAt.IsZero() {
		return time.Time{}, false, nil
	}
	after := pastInstant(cp.NewestAt)
	seq, storedAt, ok, err := log.Since(ctx, after)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("statelog: read %s's first record since %s to verify "+
			"the checkpoint %s: %w", cp.At.Stream, after.UTC().Format(time.RFC3339Nano), cp.At, err)
	}
	return storedAt, ok && seq <= cp.At.Seq && !storedAt.Before(after), nil
}

// pastInstant is the first instant surely past a record whose instant a checkpoint row
// keeps, which it keeps to the microsecond.
func pastInstant(at time.Time) time.Time {
	return at.Truncate(identityResolution).Add(identityResolution)
}

// later is the later of two instants, the zero one being unknown.
func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// verifyBeforeApplying settles a verification the loop owes before it applies
// run, which holds a record past the checkpoint; nil means the run may be
// applied.
//
// OWED, NOT PERIODIC: a broker round trip per batch on the hottest path would
// almost always prove nothing, so the loop asks once after each doubt
// ([Runner.doubtLocked]). Ends that do not reach the checkpoint while the run
// holds a record past it are members disagreeing: retried, never applied on the
// guess. A divergence, found here or by the heartbeat, STOPS the loop. THE
// LOOP'S ALONE, with no checkpoint transaction in flight and nothing held from
// before the doubt ([Runner.Run]); it settles only its own doubt
// ([Runner.doubts]).
func (r *Runner) verifyBeforeApplying(ctx context.Context, run []Record) error {
	r.mu.Lock()
	owed, cursor, diverged, doubts := r.verify, r.cursor, r.diverged, r.doubts
	r.mu.Unlock()
	if diverged == nil && (!owed || topRecord(run).Position.Packed() <= cursor.Packed()) {
		return nil
	}
	check := checkpointDiverged
	if diverged == nil {
		var err error
		if check, _, err = r.checkCheckpoint(ctx, nil); err != nil {
			return err
		}
	}
	switch check {
	case checkpointSettled:
		r.mu.Lock()
		r.settledLocked(doubts)
		r.mu.Unlock()
		return nil
	case checkpointUnreached:
		return fmt.Errorf("statelog: %s holds records past this node's checkpoint "+
			"%s and its ends say it does not reach it — the log is read again "+
			"before anything past the checkpoint is applied", r.spec.Name, cursor)
	}
	r.mu.Lock()
	verdict := r.diverged
	r.mu.Unlock()
	if verdict == nil {
		// Re-keyed under the read; the next attempt verifies the current rows.
		return fmt.Errorf("statelog: %s's checkpoint moved while its record was "+
			"verified — verified again before anything past it is applied",
			r.spec.Name)
	}
	return fmt.Errorf("%w: %w", ErrStopped, verdict.err(r.spec.Name))
}

// ObserveFleetGeneration takes the generation the FLEET is on for this domain
// (the highest any node or the trim has published) and answers true the one
// time it establishes that a peer re-anchored the log past this applier's rows.
//
// A generation moves only by a reanchor or adopting a snapshot of a node that
// ran one, so a peer at a later one holds the rows the log continues from,
// which nothing on the log brings these rows to. NEVER FOR A DOMAIN THAT CLAIMS
// NO IDENTITY: its nodes re-anchor one at a time ([PermitReanchor]), so a peer
// ahead is a recovery in progress.
func (r *Runner) ObserveFleetGeneration(fleet uint32) bool {
	if !r.domain.ClaimsIdentity() {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.passedLocked(passedGeneration{passedJudged: passedJudged{fleet: fleet}})
}

// passedLocked records that the log is on generation p.fleet — by p.writer's
// record, or by the register where that is empty — answering true the one time
// that establishes the verdict. The caller holds mu.
func (r *Runner) passedLocked(p passedGeneration) bool {
	if p.fleet <= r.cursor.Generation {
		return false
	}
	if r.passed != nil {
		// A later generation replaces what is held; the same one gains the
		// writer the register could not name ([Runner.RecheckPassed]).
		switch {
		case p.fleet > r.passed.fleet:
		case p.fleet == r.passed.fleet && r.passed.writer == "" && p.writer != "":
			shown := p
			p = *r.passed
			p.writer, p.seq, p.stored = shown.writer, shown.seq, shown.stored
		default:
			return false
		}
		// A NEW VALUE, never a write through the shared pointer.
		p.at = r.passed.at
		r.passed = &p
		return false
	}
	p.at = r.cursor
	r.passed = &p
	return true
}

// holderOf is who holds the generation a record by writer opened: this node's
// own failed reanchor, a node the fleet has evicted, or a peer.
//
// A PEER WHEREVER IT CANNOT TELL (no writer, no way to ask, no answer): that
// sentence names both remedies, adoption and eviction.
func (r *Runner) holderOf(ctx context.Context, writer string) passedHolder {
	switch {
	case writer == "":
		return passedByPeer
	case writer == r.nodeID:
		return passedByOwnAttempt
	case r.evicted == nil:
		return passedByPeer
	}
	evicted, err := r.evicted(ctx, writer)
	if err != nil || !evicted {
		return passedByPeer
	}
	return passedByEvicted
}

// GenerationHolders is what stands past this node's generation of a log now, as one
// heartbeat read it. Only what is on the live stream counts.
type GenerationHolders struct {
	// Fleet is the highest generation an un-evicted node's row or floor stands at, and
	// Evicted the highest an evicted one's does.
	Fleet   uint32
	Evicted uint32

	// Said is who shows Fleet by a row that can't be read now, where nobody's that reads does.
	Said PeerSaid

	// Runs is whether a node runs, and Openers who wrote the records that opened
	// generations past above ([GenerationOpeners]).
	Runs    func(ctx context.Context, node string) (bool, error)
	Openers func(ctx context.Context, above uint32) (map[uint32]string, error)

	// Log reads the record a verdict was read off again.
	Log LogReader
}

// RecheckPassed re-derives who holds the generation a passed verdict names, given who
// does now; it reports whether that changed the verdict, and whether it lifted it.
//
// A peer at the generation means adoption; otherwise a record's writer is judged by its
// eviction, which leaves nothing to adopt, then by whether it runs (one that does not
// left no row to ask by). ONE THAT NO ROW AND NO RECORD STATES ANY MORE falls to the
// newest generation one does, and goes where none is past the rows: called evicted, it
// would ask for a reanchor that finds nothing to do. THE RECORD THE APPLIER STOPPED AT states
// it as well as the one that opened it, which a restore can have taken alone: lifted, the
// applier would stop at the same record again. This node's own attempt stays its
// own while the log holds its record. A lifted verdict leaves the stop it caused
// ([Runner.StopLifted]).
func (r *Runner) RecheckPassed(ctx context.Context, now GenerationHolders) (changed, lifted bool, err error) {
	r.mu.Lock()
	held, own := r.passed, r.cursor.Generation
	r.mu.Unlock()
	if held == nil {
		return false, false, nil
	}
	next := held.passedJudged
	next.holder, next.vanished, next.said = passedByEvicted, false, PeerSaid{}
	attempt := held.holder == passedByOwnAttempt
	if attempt || now.Fleet < held.fleet && now.Evicted < held.fleet {
		openers, err := now.Openers(ctx, own)
		if err != nil {
			return false, false, fmt.Errorf("statelog: read who opened the generations of %s past %d: %w",
				r.spec.Name, own, err)
		}
		if _, opened := openers[held.fleet]; !opened && held.seq > 0 {
			shows, err := HoldsRecord(ctx, now.Log, held.seq, held.stored)
			if err != nil {
				return false, false, fmt.Errorf("statelog: read again whether %s went on in generation %d: %w",
					r.spec.Name, held.fleet, err)
			}
			if shows {
				openers = maps.Clone(openers)
				if openers == nil {
					openers = map[uint32]string{}
				}
				openers[held.fleet] = held.writer
			}
		}
		if writer, opened := openers[held.fleet]; attempt && opened && writer == r.nodeID {
			return false, false, nil
		}
		next.fleet = max(now.Fleet, now.Evicted)
		for gen := range openers {
			next.fleet = max(next.fleet, gen)
		}
		next.writer = openers[next.fleet]
		if next.fleet <= own {
			r.mu.Lock()
			defer r.mu.Unlock()
			if !r.judgedAsLocked(held) {
				return false, false, nil
			}
			r.passed = nil
			return true, true, nil
		}
	}
	switch {
	case now.Fleet >= next.fleet:
		next.holder, next.said = passedByPeer, now.Said
	case next.writer == r.nodeID && next.writer != "":
		next.holder = passedByOwnAttempt
	case next.writer != "" && r.evicted == nil:
		next.holder = passedByPeer // as [Runner.holderOf] answers where it cannot ask
	case next.writer != "":
		evicted, err := r.evicted(ctx, next.writer)
		if err != nil {
			return false, false, fmt.Errorf("statelog: read whether %s, which opened "+
				"generation %d of %s, is evicted: %w", next.writer, next.fleet,
				r.spec.Name, err)
		}
		if !evicted {
			next.holder = passedByPeer
			runs, err := now.Runs(ctx, next.writer)
			if err != nil {
				return false, false, fmt.Errorf("statelog: read whether %s, which opened "+
					"generation %d of %s, is running: %w", next.writer, next.fleet,
					r.spec.Name, err)
			}
			next.vanished = !runs
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.judgedAsLocked(held) {
		return false, false, nil
	}
	again := passedGeneration{passedJudged: next, passedAsks: r.passed.passedAsks}
	again.unread = failures{} // this beat did read who holds it
	if again == *r.passed {
		return false, false, nil
	}
	r.passed = &again
	return next.holder != held.holder || next.vanished != held.vanished || next.fleet != held.fleet, false, nil
}

// judgedAsLocked is whether the passed verdict is still the one that held was, whatever this node's asks for a snapshot came to since. NOT
// BY THE POINTER, which each word of an ask replaces ([Runner.updatePassed]): an answer dropped for one leaves the node refusing for
// another heartbeat. The caller holds mu.
func (r *Runner) judgedAsLocked(held *passedGeneration) bool {
	return r.passed != nil && r.passed.passedJudged == held.passedJudged
}

// StopLifted is whether this applier is stopped over a passed generation that no
// verdict states any more ([Runner.RecheckPassed]): nothing keeps it stopped, and
// starting it again ends it ([Runner.started]).
func (r *Runner) StopLifted() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.passed == nil && errors.Is(r.stopped, ErrGenerationPassed)
}

// GoesOnIn is the newest generation that this node knows the fleet to go on in on this log: its rows', or one that a peer
// opened past them ([ErrGenerationPassed]).
func (r *Runner) GoesOnIn() uint32 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.passed != nil {
		return max(r.cursor.Generation, r.passed.fleet)
	}
	return r.cursor.Generation
}

// PassedUnread records a heartbeat that could not read who holds the generation a
// passed verdict names, which [Runner.RecheckPassed] judges by. The verdict stays
// as it was ([failures]).
func (r *Runner) PassedUnread() {
	at := r.now()
	r.updatePassed(func(p *passedGeneration) { p.unread = p.unread.another(at) })
}

// SnapshotAsked records what this node's ask for a snapshot came to:
// [StopNoDonor] or [StopNotInstalled] where none comes until somebody acts, and
// empty while one still can. Only a passed generation turns on it: that node
// repairs itself while an adoption can come, and waits for somebody once it
// cannot ([Runner.Halted]).
func (r *Runner) SnapshotAsked(waits StopCause) {
	r.shortAsked(waits == StopNoDonor)
	r.updatePassed(func(p *passedGeneration) {
		p.waits, p.kept, p.besides, p.noRows, p.unasked, p.coming = waits, "", "", false, failures{}, time.Time{}
	})
}

// SnapshotKeptOut records that this node adopts no snapshot, since one replaces
// every row and only an operator can give up kept ([RowsTheLogLost]). unread is the
// streams that could not be asked, which may have lost more of them, and noRows is
// whether these rows can't be chosen as they are ([KeepsNoRows]).
func (r *Runner) SnapshotKeptOut(kept []LostRows, unread []string, noRows bool) {
	r.shortAsked(false)
	said, besides := LostRowsSaid(kept), BesidesSaid(kept, unread)
	r.updatePassed(func(p *passedGeneration) {
		p.waits, p.kept, p.besides, p.noRows, p.unasked, p.coming = StopUndecided, said, besides, noRows, failures{}, time.Time{}
	})
}

// SnapshotUnasked records an ask that failed before anybody answered it, so it
// says nothing of whether a snapshot is coming ([failures]).
func (r *Runner) SnapshotUnasked() {
	at := r.now()
	r.updatePassed(func(p *passedGeneration) { p.unasked = p.unasked.another(at) })
}

// SnapshotFound records that a node offers a snapshot this one can use, before it
// is fetched, however long that takes.
func (r *Runner) SnapshotFound() { r.snapshotDue(time.Time{}) }

// SnapshotComing records that a node says it will have a snapshot this one can use with
// nobody acting, which is taken at its word for [SnapshotAwaited].
func (r *Runner) SnapshotComing() { r.snapshotDue(r.now()) }

// snapshotDue records that a snapshot is offered, or, since at, said to be coming. One
// this node could not install is not installed by another ask, so [StopNotInstalled]
// stands: clearing it would raise the alarm afresh on every one.
func (r *Runner) snapshotDue(at time.Time) {
	r.shortAsked(false)
	r.updatePassed(func(p *passedGeneration) {
		if at.IsZero() || p.coming.IsZero() {
			p.coming = at
		}
		p.unasked = failures{}
		if p.waits == StopNoDonor || p.waits == StopUndecided {
			p.waits, p.kept, p.besides, p.noRows = "", "", "", false
		}
	})
}

// updatePassed applies change to a passed verdict, where there is one. TO A NEW
// VALUE, never through the shared pointer.
func (r *Runner) updatePassed(change func(*passedGeneration)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.passed == nil {
		return
	}
	next := *r.passed
	change(&next)
	r.passed = &next
}

// Rejoined re-derives what this runner knows about its positions from the
// checkpoint a join left in the replicated file: that checkpoint, the creation
// instant its rows are keyed to (zero where the file holds none), and the live
// instant of the stream the join was judged against.
//
// An adoption replaces every row, anchor and checkpoint with a peer's, so
// keeping the recreation or passed-generation verdict would stop the loop
// again. It RE-DERIVES them rather than clearing them: a join that found every
// domain current replaced nothing and changes nothing. Called with the loop
// stopped, for [Runner.Reanchored]'s reason.
func (r *Runner) Rejoined(at Position, keyed, live time.Time) error {
	if at.Stream != r.spec.Name {
		return fmt.Errorf("%w: a join for %s named a checkpoint on %s",
			ErrWrongStream, r.spec.Name, at.Stream)
	}
	if live.IsZero() {
		return fmt.Errorf("statelog: a join for %s named no live creation instant, "+
			"and a runner keyed to none detects no later rebuild", r.spec.Name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	moved := at != r.cursor
	// A peer's truncation was about the generation these rows stood at
	// ([Runner.Reanchored]); one adopted into the SAME generation stays until
	// the next reading.
	if at.Generation != r.cursor.Generation {
		r.truncated = nil
	}
	r.cursor, r.reached = at, at
	r.rows++
	if IdentityOf(keyed, live, !keyed.IsZero()) == StreamRecreated {
		// The rows are still another stream's: the verdict holds.
		if r.foreign == nil {
			r.foreign = &foreignStream{keyed: keyed, live: live}
		}
	} else {
		r.created = live
		r.foreign = nil
	}
	if r.passed != nil && at.Generation >= r.passed.fleet {
		r.passed = nil
	}
	// An end reading paired with another checkpoint says nothing about this one
	// ([Runner.loadCursor]'s rule).
	if r.ahead != nil && r.ahead.at != at {
		r.ahead = nil
	}
	// Which record a moved checkpoint names is the row's to say, read when the
	// loop restarts; comparing the new position with the OLD record would report
	// a divergence between two files. A divergence about the old checkpoint goes
	// with it; one at the SAME position stays (clearing it would let a write
	// through) and [Runner.loadCursor] re-derives it.
	if moved {
		r.checkpointAt, r.newestAt, r.opener = time.Time{}, time.Time{}, Opener{}
		if r.diverged != nil && r.diverged.at != at {
			r.diverged, r.divergedStored = nil, false
		}
		// So does whatever stopped the loop there, or held it.
		r.stopped, r.short, r.givenUp = nil, nil, 0
	}
	if (r.foreign == nil && errors.Is(r.stopped, ErrStreamRecreated)) ||
		(r.passed == nil && errors.Is(r.stopped, ErrGenerationPassed)) ||
		(r.diverged == nil && errors.Is(r.stopped, ErrLogDiverged)) {
		r.stopped = nil
	}
	return nil
}

// Fault is the transient failure this applier has been retrying for longer
// than [ApplyRetryBudget], as of now, and false when there is none or it is
// younger than that.
//
// REPORTED LATE, unlike a stop: a fault means the broker or disk did not answer
// just now, not worth moving work for. Past the budget it takes a stop's path:
// reads refuse `stalled` naming it, and the node takes this domain's copy out
// of service. It clears once every failed part of the loop has succeeded
// ([Runner.recoveredOn]).
func (r *Runner) Fault(now time.Time) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fault == nil || now.Sub(r.faultSince) < ApplyRetryBudget {
		return "", false
	}
	return fmt.Sprintf("%v (retried since %s)", r.fault,
		r.faultSince.UTC().Format(time.RFC3339)), true
}

// Drained reports whether this loop has reached the end of its log at least
// once since it started ([Health.Drained]).
//
// IT NEVER GOES BACK TO FALSE while the loop runs: a snapshot gate asks whether
// the node ever held the whole state; the DISTANCE is [Health.Lag]'s.
func (r *Runner) Drained() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.drained
}

// markDrained records that the broker answered a fetch with nothing while the
// loop held nothing, and tells [RunnerDeps.OnDrained] the first time, AFTER THE
// LATCH IS SET AND THE LOCK RELEASED.
func (r *Runner) markDrained() {
	r.mu.Lock()
	first := !r.drained
	r.drained = true
	r.mu.Unlock()
	if first && r.onDrained != nil {
		r.onDrained()
	}
}

// markLevel is [Runner.markDrained]'s twin for [RunnerDeps.OnLevel], told when
// news: the first such answer since the loop started, fetched records or failed.
// Called after markDrained.
func (r *Runner) markLevel() {
	r.mu.Lock()
	news := !r.level
	r.level = true
	r.mu.Unlock()
	if news && r.onLevel != nil {
		r.onLevel()
	}
}

// unlevel records that the loop fetched records, so the next empty fetch is
// news again.
func (r *Runner) unlevel() {
	r.mu.Lock()
	r.level = false
	r.mu.Unlock()
}

// Deferred is the earliest record this node holds and cannot decode, and false
// when it holds none.
func (r *Runner) Deferred() (Deferral, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.deferred, r.hasDefer
}

// Waiting is how many callers are blocked on this applier.
func (r *Runner) Waiting() int { return r.waiters.len() }

// WaitReached blocks until this node's reached position is at or past p
// ([Runner.Reached]): every row-writing record through p committed, every
// barrier decoded, never a barrier's own commit.
func (r *Runner) WaitReached(ctx context.Context, p Position) error {
	if p.Stream != "" && p.Stream != r.spec.Name {
		return fmt.Errorf("%w: waiting on %s from an applier of %s",
			ErrWrongStream, p.Stream, r.spec.Name)
	}
	return r.waiters.awaitPosition(ctx, p, r.Reached)
}

// WaitApplied blocks until this node holds the derived consequences of
// everything up to p for the objects in s.
//
// THE WAIT IS ON THE REACHED POSITION, never the coverage: a deferred record's
// covered position is fixed at or below the checkpoint, so waiting on it never
// ends. Coverage is checked; the reached position is waited for.
func (r *Runner) WaitApplied(ctx context.Context, s ScopeSet, p Position) error {
	if err := r.WaitReached(ctx, p); err != nil {
		return err
	}
	if _, blocked := r.Deferred(); !blocked {
		return nil
	}
	var hit bool
	var d Deferral
	err := r.db.Read(ctx, func(tx *sql.Tx) error {
		var err error
		d, hit, err = r.tables.deferredIn(ctx, tx, s)
		return err
	})
	if err != nil {
		return err
	}
	if hit {
		return &Unavailable{
			Reason: ReasonDeferred,
			Detail: fmt.Sprintf("this node holds %s, and its scope covers what this "+
				"operation is about", d.Told()),
			Position: d.Position,
		}
	}
	return nil
}

// OpsRetention is how long a node keeps its record of which operations it
// applied.
//
// THIRTY DAYS, sized for the slowest retrying client: a seat carrying an op id
// to its next wake, after a weekend for a scheduled one, not the machine's
// sixteen rounds in five seconds ([DefaultResolveBudget]). An op id that
// outlives its row resolves `unknown`, which re-decides work, never a second
// copy: the publisher reads each sweep's cutoff before trusting the ledger's
// silence ([Rows.LostBefore]). About 29 MB steady at the census rate (6 518
// commits a day, ~150 bytes a row).
const OpsRetention = 30 * 24 * time.Hour

// PurgeOps deletes this node's operation rows applied before cutoff.
//
// PER NODE: each node's table records the operations THIS applier wrote, so a
// fleet-singleton sweep would leave every other node's rows growing.
func (r *Runner) PurgeOps(ctx context.Context, cutoff time.Time) (int64, error) {
	return r.tables.purgeOps(ctx, r.db, cutoff)
}

// PurgeOpsOfKind deletes this node's operation rows on one subject kind applied
// before cutoff, for a kind whose writers never re-ask late ([OpsRetention]
// would hold a month of rows nobody looks up). A domain declares the horizon at
// registration and ships the `(subject, applied_at)` index this seeks on.
func (r *Runner) PurgeOpsOfKind(ctx context.Context, kind string,
	cutoff time.Time) (int64, error) {

	return r.tables.purgeOpsOfKind(ctx, r.db, kind, cutoff)
}

// Op answers where an operation was applied on this node, as [Rows.Op] does.
func (r *Runner) Op(ctx context.Context, opID string) (OpEntry, bool, error) {
	var entry OpEntry
	var ok bool
	err := r.db.Read(ctx, func(tx *sql.Tx) error {
		var err error
		entry, ok, err = r.tables.op(ctx, tx, opID)
		return err
	})
	return entry, ok, err
}

// Run drives the loop until the context ends or the applier stops.
//
// It may be RUN AGAIN after it returns: an adoption ends the loops, replaces
// the file and restarts the same Runner from the new file's checkpoint, with
// retained records reprocessed. A previous run's fault, recreation and
// passed-generation verdicts are re-evaluated against the rows it loads
// ([Runner.RecreationStale] covers the one case that cannot reach alone). Its
// stop stands until something answers it ([Runner.stopped]).
func (r *Runner) Run(ctx context.Context) error {
	r.mu.Lock()
	r.runs++
	r.fault, r.faultSince, r.faultReported, r.rowless = nil, time.Time{}, false, nil
	// A restart is an adoption or re-anchor: a drain of the old history is no
	// claim about the new one.
	r.drained, r.level = false, false
	r.mu.Unlock()

	var w *store.Writer
	// The one checkpoint transaction beside the loop, on the writer below
	// ([checkpoints]).
	beside := &checkpoints{r: r}
	// tail is what the loop holds in hand and buffer what it holds above a hole.
	var tail []Record
	var buffer reorderBuffer
	defer func() {
		// It ends first: it writes on the connection closed next, and a commit
		// closed under it is one nobody can say landed. What it and the loop held
		// is unacknowledged, and the next loop reads on from the checkpoint
		// ([Runner.unwind]).
		_, _ = beside.settle()
		if w != nil {
			_ = w.Close()
		}
		// A waiter on a stopped applier is told, not released: released it would
		// read as satisfied and go on to read rows that never reached its position.
		r.waiters.abandonAll()
	}()

	// THE LOOP OUTLIVES A FAILURE: an unanswered fetch, refused transaction or
	// applier error says nothing about whether this node can run these records,
	// and a returned loop left the domain dead for the process's life. A failure
	// that is not a STOP is retried in place, on a pause doubling to a ceiling,
	// with the same run re-applied. [Runner.Fault] reports it past the budget.
	var pause time.Duration
	// waiting is the pause of a loop that holds for a snapshot ([Runner.holdsShort]).
	var waiting time.Duration
	// trusted is the doubt ([Runner.doubts]) everything held was delivered under.
	// Each step that can wait compares it with the runner's count after; a doubt
	// meanwhile drops what is held, in the unwind at the top.
	var trusted uint64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Startup is inside the retry regime: a store momentarily unavailable
		// (an adoption's close-to-reopen) would otherwise leave the domain with
		// no applier, stop or fault, publishing a caught-up position for ever.
		if w == nil {
			pinned, err := r.startup(ctx)
			if err != nil {
				if stopped := r.faulted(ctx, sideApply, err); stopped != nil {
					return stopped
				}
				pause = r.backOff(ctx, pause)
				continue
			}
			w = pinned
			r.recovered(ctx)
			pause = 0
		}
		// What the transaction beside the loop did. A FAILURE returns its records
		// to the loop to be applied again after the pause. A COMMIT ends only THAT
		// transaction's failure: it may predate a failed fetch, so the loop's own
		// failures and back-off stand until a success of its own.
		if taken, committed, failed := beside.outcome(); failed != nil {
			tail = append(taken, tail...)
			if stopped := r.faulted(ctx, sideBeside, failed); stopped != nil {
				return stopped
			}
			pause = r.backOff(ctx, pause)
			continue
		} else if committed && r.recoveredOn(ctx, sideBeside) {
			pause = 0
		}
		// A doubt since the loop last trusted what it holds: everything in hand, in the
		// reorder buffer and beside is dropped, and the log read again from the
		// checkpoint ([Runner.unwind]).
		// Kept, it would be applied past a verification that compared only the
		// checkpoint, and deduplicated against another history's records at the
		// same sequences, mixing two histories undetectably.
		if doubts := r.doubted(); doubts != trusted {
			failed, unplaced := r.unwind(ctx, beside, tail, &buffer)
			tail = nil
			if failed != nil {
				if stopped := r.faulted(ctx, sideBeside, failed); stopped != nil {
					return stopped
				}
			}
			if unplaced != nil {
				// NOT TRUSTED YET, so the next pass asks again before it fetches.
				level := slog.LevelWarn
				if trusted == 0 && jsprovision.Leaderless(unplaced) {
					// A fleet that restarts whole elects each reader's leader for some seconds, and
					// every log of every node would warn of it.
					level = slog.LevelInfo
				}
				if stopped := r.faultedAt(ctx, level, sideFetch, unplaced); stopped != nil {
					return stopped
				}
			} else {
				trusted = doubts
			}
			if failed != nil || unplaced != nil {
				pause = r.backOff(ctx, pause)
				continue
			}
		}
		// WHAT WAITED FOR A KEY is walked again once the keyring is another one.
		if r.verifier.Version() != r.keys.triedAt {
			taken, side, failed := r.openMore(ctx, w, beside)
			tail = append(taken, tail...)
			if failed != nil {
				if stopped := r.faulted(ctx, side, failed); stopped != nil {
					return stopped
				}
				pause = r.backOff(ctx, pause)
				continue
			}
			if r.recoveredOn(ctx, sideRetained) {
				pause = 0
			}
		}
		run, level, err := r.nextRun(ctx, tail, &buffer)
		if err != nil {
			// A failed fetch may be a broker restored under this node: what is held
			// dropped ([Runner.doubtLocked]) and what follows the checkpoint is
			// verified first.
			r.mu.Lock()
			r.doubtLocked()
			r.level = false
			r.mu.Unlock()
			tail = run
			if stopped := r.faulted(ctx, sideFetch, err); stopped != nil {
				return stopped
			}
			pause = r.backOff(ctx, pause)
			continue
		}
		// The broker answered: the retry a failed fetch waited for, whatever the
		// run holds (a run of barriers alone goes beside the loop, which no
		// transaction of its own would end).
		if r.recoveredOn(ctx, sideFetch) {
			pause = 0
		}
		if r.doubted() != trusted {
			// A doubt while fetching: dropped with the rest, at the top.
			tail = run
			continue
		}
		if len(run) == 0 {
			// Nothing pending or in hand: this node's rows are the WHOLE state, so
			// the drain latch is set and the loop is level ([RunnerDeps.OnLevel]),
			// unless the reorder buffer holds records above a hole.
			//
			// UNLESS THE TRANSACTION BESIDE THE LOOP HOLDS RECORDS: unacknowledged,
			// they may hold the broker back ([FetchMessages]), and a fault it is
			// retrying is cleared by its next commit, above.
			if !beside.holds() {
				if level {
					r.markDrained()
					r.markLevel()
				}
				r.recovered(ctx)
				pause = 0
			}
			continue
		}
		r.unlevel()
		tail = run
		if stopped := r.openAgain(ctx, run); stopped != nil {
			return stopped
		}
		if verifyErr := r.verifyBeforeApplying(ctx, run); verifyErr != nil {
			if errors.Is(verifyErr, ErrStopped) {
				verifyErr = r.stop(ctx, verifyErr)
			}
			if stopped := r.faulted(ctx, sideVerify, verifyErr); stopped != nil {
				return stopped
			}
			pause = r.backOff(ctx, pause)
			continue
		}
		if r.verifiedOn(ctx) {
			pause = 0
		}
		if r.doubted() != trusted {
			// A doubt while verifying settled nothing: the run is dropped.
			continue
		}
		holds, shortErr := r.holdsShort(ctx, run)
		if shortErr != nil {
			if stopped := r.faulted(ctx, sideGap, shortErr); stopped != nil {
				return stopped
			}
			pause = r.backOff(ctx, pause)
			continue
		}
		if r.recoveredOn(ctx, sideGap) {
			pause = 0
		}
		if holds {
			// No fault: the ask's answer ends it, which starts this loop again.
			waiting = r.backOff(ctx, waiting)
			continue
		}
		waiting = 0
		// Reached as far as the run carries barriers, now that what follows the
		// checkpoint is verified (the step [Runner.nextRun] skips while one is owed).
		r.reach(run)
		if r.reachedThrough(run) {
			// A run whose whole transaction is the checkpoint commits beside the
			// loop, so its fsync never stands before the decode of the records
			// behind it ([checkpoints]). Waiters were released when reached; it is
			// acknowledged when it commits. It DRAINS THE LOG as a run committed
			// whole does: every record held is committed or writes no row.
			beside.offer(ctx, w, run)
			tail = nil
			if level {
				r.markDrained()
			}
			continue
		}
		// The loop's own transaction waits for the one beside it (one writer at a
		// time) and carries every barrier it had not taken, all below this run.
		taken, failed := beside.settle()
		run = append(taken, run...)
		tail = run
		if failed != nil {
			if stopped := r.faulted(ctx, sideBeside, failed); stopped != nil {
				return stopped
			}
			pause = r.backOff(ctx, pause)
			continue
		}
		if r.doubted() != trusted {
			// A doubt while waiting (a stalled fsync's seconds): dropped.
			continue
		}
		consumed, err := r.applyRun(ctx, w, run)
		if err != nil {
			if stopped := r.faulted(ctx, sideApply, err); stopped != nil {
				return stopped
			}
			// The same run again: dropped, the loop would fetch above a hole for
			// the whole ack window.
			pause = r.backOff(ctx, pause)
			continue
		}
		r.recovered(ctx)
		pause = 0
		tail = run[len(consumed):]
		if level && len(tail) == 0 {
			// The other drain moment, and on a busy log the only one: latched only
			// on an empty fetch, a node on a log gaining a record more often than
			// [FetchWait] would never drain or serve as a snapshot's donor.
			r.markDrained()
		}
	}
}

// startup is everything the loop needs before it may consume a record: a
// pinned connection, the checkpoint, and whatever an earlier build retained.
// IT CLEANS UP AFTER ITSELF, being RETRIED: a connection leaked per failed
// attempt would exhaust the small pool and make a transient failure permanent.
func (r *Runner) startup(ctx context.Context) (*store.Writer, error) {
	// Pinned for the loop's life: readers wait on what this writer commits and
	// under load would hold every pooled connection while it queues.
	w, err := r.db.Writer(ctx)
	if err != nil {
		return nil, fmt.Errorf("statelog: pin the applier's connection: %w", err)
	}
	if err := r.ready(ctx, w); err != nil {
		_ = w.Close()
		// EVERY STEP'S STOP IS RECORDED HERE: one returned past [Runner.stop] ends
		// the loop with no line, no `stalled` read and no alarm.
		if errors.Is(err, ErrStopped) {
			err = r.stop(ctx, err)
			r.mu.Lock()
			r.stoppedStarting = true
			r.mu.Unlock()
		}
		return nil, err
	}
	r.started()
	r.logger.InfoContext(ctx, "statelog_applier_started",
		"domain", r.domain.Name(), "stream", r.spec.Name,
		"protocol", string(r.spec.Replay), "position", r.Committed().String())
	return w, nil
}

// ready is [Runner.startup]'s steps on the pinned connection, in their order.
func (r *Runner) ready(ctx context.Context, w *store.Writer) error {
	if err := r.loadCursor(ctx); err != nil {
		return err
	}
	// Only the load's doubt is settled by the comparison below
	// ([Runner.settledLocked]): the heartbeat may read the end below the
	// checkpoint after the comparison read its record.
	doubts := r.doubted()
	// The checkpoint's record is verified at once: a log written EXACTLY to this
	// checkpoint delivers nothing past it, leaving a diverged node serving until
	// the heartbeat looked. A log not reaching it leaves the verification owed.
	// A recorded divergence is recalled first, since the log may have lost the
	// record it was found by.
	if _, err := r.recallDiverged(ctx); err != nil {
		return err
	}
	check, _, err := r.checkCheckpoint(ctx, nil)
	if err != nil {
		return err
	}
	r.mu.Lock()
	verdict := r.diverged
	if verdict == nil && check == checkpointSettled {
		r.settledLocked(doubts)
	}
	r.mu.Unlock()
	switch {
	case verdict != nil:
		return fmt.Errorf("%w: %w", ErrStopped, verdict.err(r.spec.Name))
	case check == checkpointDiverged:
		return fmt.Errorf("statelog: %s's checkpoint moved while its record "+
			"was verified at start — verified again", r.spec.Name)
	}
	if r.before != nil {
		if err := r.before(ctx, r.Committed()); err != nil {
			return err
		}
	}
	// Rows are brought to this build's derivation rules before anything is
	// applied, retained records included: a reprocess maintains derived columns
	// incrementally, and an increment on a column the old rules wrote mixes both.
	// AFTER the verification, so a diverged node stops with its rows as found.
	if err := r.rederive(ctx, w); err != nil {
		return err
	}
	// What an earlier build retained, this one may now read: a build changes
	// only at a boot, so the promise is kept here, before consuming anything above.
	// What waits for a key is walked again as the loop runs ([Runner.openMore]).
	return r.reprocess(ctx, w)
}

// faultSide is one part of the apply loop that can fail, as a bit of the run
// of failures it joins ([Runner.faultSides]).
//
// A run remembers WHICH parts failed because only that part's success ends it:
// a transaction beside the loop commits barriers handed over before a fetch
// failed, while that fetch is still unretried. Ended by any success, the run
// would log a false `statelog_apply_recovered`, reset the fault's clock and
// back-off, and start [Runner.Fault] late.
type faultSide uint8

const (
	// sideApply is the loop's startup or a transaction of its own; a
	// transaction of its own that commits ends the whole run, since it
	// carries whatever the others failed on.
	sideApply faultSide = 1 << iota
	// sideFetch is a fetch the broker did not answer, ended by the next one
	// it does.
	sideFetch
	// sideVerify is the verification of the checkpoint's record, ended by
	// the next that settles ([Runner.verifiedOn]).
	sideVerify
	// sideBeside is the checkpoint transaction beside the loop, ended by its
	// next commit ([checkpoints]).
	sideBeside
	// sideGap is telling a gap the log lost records in from one of replaced
	// ones, ended by the next that is told ([Runner.holdsShort]).
	sideGap
	// sideRetained is applying what was retained, once a key is there, ended by
	// the next walk that ends ([Runner.openMore]).
	sideRetained
)

// faulted classifies a failure of side: a STOP is returned to end the loop,
// anything else is recorded as the fault being retried and swallowed.
//
// A run of failures is written as three lines, never as a level:
// `statelog_apply_retrying` when it starts (and ONCE more where it began with no answer and the broker
// then gives a reason, which somebody may have to act on: never at every change,
// for two failures may take turns), `statelog_apply_faulted` ONCE on
// the first retry past [ApplyRetryBudget], and `statelog_apply_recovered` with
// its duration. An ERROR per retry would count one incident as hundreds ([Tracker]
// logs transitions, not levels). The level lives in [Runner.Fault] and
// `crewlet.statelog.apply.retries`.
func (r *Runner) faulted(ctx context.Context, side faultSide, err error) error {
	return r.faultedAt(ctx, slog.LevelWarn, side, err)
}

// faultedAt is [Runner.faulted] with the level a run of failures begins at.
func (r *Runner) faultedAt(ctx context.Context, level slog.Level, side faultSide, err error) error {
	if errors.Is(err, ErrStopped) || ctx.Err() != nil {
		return err
	}
	now := r.now()
	r.mu.Lock()
	first := r.fault == nil
	if first {
		r.faultSince = now
	}
	tell := first || r.faultUnsaid && !unanswered(ctx, err)
	if tell {
		r.faultUnsaid = unanswered(ctx, err)
	}
	r.fault = err
	r.faultSides |= side
	if side == sideApply {
		r.rowless, _ = errors.AsType[*RowMissingError](err)
	}
	since := r.faultSince
	report := !r.faultReported && now.Sub(since) >= ApplyRetryBudget
	if report {
		r.faultReported = true
	}
	r.mu.Unlock()
	if tell {
		r.logger.Log(ctx, level, "statelog_apply_retrying",
			"domain", r.domain.Name(), "stream", r.spec.Name,
			"position", r.Committed().String(), "error", err.Error(),
			"reported_after", ApplyRetryBudget)
	}
	if report {
		r.logger.ErrorContext(ctx, "statelog_apply_faulted",
			"domain", r.domain.Name(), "stream", r.spec.Name,
			"position", r.Committed().String(), "error", err.Error(),
			"since", since, "detail", "this node's rows have stopped moving; "+
				"its reads refuse and it takes its copy of this domain out of "+
				"service, so this domain's operations go to the other data nodes, "+
				"until a retry succeeds")
	}
	r.count(metrics.StatelogApplyRetries)
	return nil
}

// unanswered is whether err says no more than that nobody answered, or that nobody leads: what ends by itself, or is followed
// by a reason. One that holds an answer of the broker's beside its silence has said that.
func unanswered(ctx context.Context, err error) bool {
	if jsprovision.Leaderless(err) {
		return true
	}
	if _, answered := errors.AsType[*jetstream.APIError](err); answered {
		return false
	}
	return jsprovision.Unanswered(ctx, err) || jsprovision.Reconnecting(err)
}

// recovered clears the fault a retry just outlived and closes its run: the next
// failure starts a new one. It is the success that ends a run whatever failed
// in it (startup, a transaction of the loop's own, an empty fetch while it holds
// nothing); [Runner.recoveredOn] ends only its own part.
func (r *Runner) recovered(ctx context.Context) {
	r.mu.Lock()
	had, since := r.fault, r.faultSince
	r.fault, r.faultSince, r.faultReported, r.faultSides, r.rowless = nil, time.Time{}, false, 0, nil
	r.mu.Unlock()
	if had != nil {
		r.logger.InfoContext(ctx, "statelog_apply_recovered",
			"domain", r.domain.Name(), "stream", r.spec.Name,
			"after", r.now().Sub(since).Round(time.Millisecond), "error", had.Error())
	}
}

// recoveredOn is a success of side alone: it ends side's part of the run, and
// the run once no part is left failing ([faultSide]). It answers whether no run
// is left standing, when the back-off restarts from the beat.
func (r *Runner) recoveredOn(ctx context.Context, side faultSide) bool {
	r.mu.Lock()
	if r.fault == nil {
		r.mu.Unlock()
		return true
	}
	r.faultSides &^= side
	open := r.faultSides != 0
	r.mu.Unlock()
	if open {
		return false
	}
	r.recovered(ctx)
	return true
}

// verifiedOn is the success that ends a verification's failure ([sideVerify]):
// a verification that SETTLED, and only one: a run with nothing past the
// checkpoint passes without one ([Runner.verifyBeforeApplying]) and, taken for
// a success, would log a false recovery and restart the fault's clock. False
// while the verification is owed.
func (r *Runner) verifiedOn(ctx context.Context) bool {
	r.mu.Lock()
	owed := r.verify
	r.mu.Unlock()
	return !owed && r.recoveredOn(ctx, sideVerify)
}

// backOff waits before the next attempt and returns the pause the attempt
// after that will take: the beat on the first retry, doubling to the ceiling.
func (r *Runner) backOff(ctx context.Context, pause time.Duration) time.Duration {
	if pause <= 0 {
		pause = ApplyRetryBeat
	}
	t := time.NewTimer(pause)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
	return min(pause*2, ApplyRetryCeiling)
}

// loadCursor reads this domain's checkpoint at boot.
func (r *Runner) loadCursor(ctx context.Context) error {
	var unread error
	err := r.db.Read(ctx, func(tx *sql.Tx) error {
		var p filePlace
		if p, unread = r.tables.placeIn(ctx, tx); unread != nil {
			return unread
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.standLocked(p)
		// A RECREATED STREAM IS A STOP: every stored sequence names a dead number
		// space, and a resumed consumer waits for ever reporting nothing pending,
		// until an operator reanchors. RECORDED as well as returned, because the
		// publisher asks [Runner.StreamIdentity], never the loop's error.
		if r.foreign != nil {
			return fmt.Errorf("%w: %w", ErrStopped,
				r.foreign.err(r.domain.Name(), r.spec.Name))
		}
		// So is a generation the fleet moved past: a re-run would apply the new
		// generation's records into these rows ([Runner.decode] stops a running loop).
		if r.passed != nil {
			return fmt.Errorf("%w: %w", ErrStopped,
				r.passed.err(r.domain.Name(), r.spec.Name, false)) // a recreation returned above
		}
		if r.diverged != nil {
			return fmt.Errorf("%w: %w", ErrStopped, r.diverged.err(r.spec.Name))
		}
		return nil
	})
	if unread != nil && ctx.Err() == nil && !store.Unanswered(unread) {
		r.failsToPlace(ctx, unread)
	}
	return err
}

// standLocked has the runner stand where p says the rows do, and re-derives each verdict
// that was about where they stood. Called under mu.
func (r *Runner) standLocked(p filePlace) {
	r.unplaced, r.unplacedAgain = nil, false
	at, created := p.row.at, p.row.created
	// The abandoned generations travel with the checkpoint: this loop may be
	// resuming part-way through them, after a restart or over a peer's snapshot.
	r.reanchors, r.leftOut = p.row.reanchors, p.leftOut
	if p.found {
		if at.Packed() != r.cursor.Packed() {
			r.stopped = nil // another file's rows: the stop was over the last one's
		}
		// Together, for [Runner.checkpointAt]'s reason.
		r.cursor, r.checkpointAt, r.newestAt, r.opener = at, p.row.storedAt, p.row.newest, p.row.opener
	}
	r.rows++
	// A starting run owes a verification of that record before applying past
	// it: a boot is when a node meets a broker restored from an older copy.
	// Reached goes back too ([Runner.doubtLocked]): an uncommitted barrier of
	// a previous run comes back, and an adoption may have replaced its rows.
	r.doubtLocked()
	// A verdict about a checkpoint this runner left is dropped: over an adopted
	// snapshot it would refuse writes until the log reached a number this node
	// has left. The boot's own reading is paired with this row and survives.
	if r.ahead != nil && r.ahead.at != r.cursor {
		r.ahead = nil
	}
	r.deferred, r.hasDefer = p.deferred, p.hasDefer
	// Whose stream the rows are of is compared through [IdentityOf] at the row's
	// microseconds (the broker reports nanoseconds), against the live instant this
	// runner knows best: a recreation verdict's, else the one it was built with.
	//
	// RE-DERIVED against the row, never remembered: an adoption may have
	// replaced it without the re-key ([Runner.Rejoined]), and a row keyed to
	// the live stream clears it.
	live := r.created
	if r.foreign != nil {
		live = r.foreign.live
	}
	switch {
	case live.IsZero():
	case !p.found:
		// No row to judge by: a verdict that holds stands, none is reached.
	case IdentityOf(created, live, true) == StreamRecreated:
		// A NEW VALUE, keyed to the ROW'S instant, which [Runner.KeyedTo]
		// publishes and [Runner.RecreationStale] judges by. Confirmed only
		// where a live reading already was, against these same rows.
		r.foreign = &foreignStream{keyed: created, live: live,
			confirmed: r.foreign != nil && r.foreign.confirmed &&
				IdentityOf(r.foreign.keyed, created, true) == StreamSame}
	default:
		r.created, r.foreign = live, nil
	}
	if r.passed != nil && p.found && at.Generation >= r.passed.fleet {
		r.passed = nil
	}
	// A divergence is judged by the record the row names: same checkpoint and
	// record are the same rows, anything else is a file an adoption replaced,
	// one with no row of this log too, as a peer's snapshot from before it was written.
	if r.diverged != nil && !r.diverged.about(p.row.checkpoint()) {
		r.diverged, r.divergedStored = nil, false
	}
}

// ReprocessPage bounds how many retained records one read takes, so a node
// that sat out a long upgrade walks its backlog in pages.
const ReprocessPage = 256

// reprocess applies every retained record this build can now decode, in
// position order, releasing each in the transaction that applied it.
//
// THE LIVE LOOP'S RULE, REPLAYED: a readable record stays retained while an
// EARLIER retained record covers its scope (applying it first produces state no
// other node holds); walked oldest first, the below-position probe is the live
// check. A record needing a field this build does not read stays, with everything it
// covers.
//
// Neither the checkpoint nor the anchor moves: the log consumed the record when
// it was retained, and the anchor is a MAX. One transaction per record.
func (r *Runner) reprocess(ctx context.Context, w *store.Writer) error {
	reads := r.domain.RecordFields()
	keys := r.verifier.Version()
	var after int64
	var applied, gated, kept int
	for {
		var page []retained
		if err := r.db.Read(ctx, func(tx *sql.Tx) error {
			var err error
			page, err = r.tables.deferredAfter(ctx, tx, after, ReprocessPage)
			return err
		}); err != nil {
			return err
		}
		if len(page) == 0 {
			break
		}
		for _, row := range page {
			after = row.position
			// Re-verified, never trusted for having been filed: the table holds
			// the bytes as published.
			body, verdict := r.verifier.Open(row.payload)
			at := Position{
				Stream:     r.spec.Name,
				Generation: uint32(row.position / GenerationStride),
				Seq:        uint64(row.position % GenerationStride),
			}
			switch verdict {
			case recordseal.KeyUnknown:
				// Said once per key per process: after a restart this is the only
				// place the node meets the record again.
				r.witness(ctx, verdict, row.payload, at)
				kept++
				continue
			case recordseal.Tampered:
				return r.forged(ctx, row.payload, at)
			}
			env, err := r.domain.Envelope(body)
			if err != nil {
				return fmt.Errorf("statelog: %s could not read the envelope of a "+
					"retained record at packed position %d, which every build must "+
					"be able to: %w", r.domain.Name(), row.position, err)
			}
			if len(reads.Unread(env.Needs)) > 0 {
				kept++
				continue
			}
			rec := Record{
				Envelope: env,
				Position: at,
				Payload:  body,
				framed:   row.payload,
				// Through [AppliedInstant] on this path too: both paths hand an
				// applier one value.
				StoredAt: AppliedInstant(row.storedAt),
			}
			landed, result, err := r.reprocessOne(ctx, w, rec)
			switch {
			case err != nil:
				return err
			case !landed:
				kept++
				continue
			case result.gated:
				// A gate the retaining build could not ask dropped it: counted as
				// the live loop's `gated` now its transaction has committed.
				r.gatedRecord(ctx, rec, result.reason)
				gated++
			default:
				applied++
				if result.malformed.found() {
					r.malformedRecord(ctx, rec, result.malformed)
				}
				// Nothing retains a trimmed record, but a removal is counted
				// where its transaction committed, whichever path that was.
				r.countSwept(result.swept)
			}
			// What this node lacks is read anew first, so that a listener finds it
			// without the record just released. It is told of the commit either way.
			err = r.RefreshDeferred(ctx)
			r.applier.Committed(ctx)
			if err != nil {
				return err
			}
		}
	}
	// Only a walk that ended has tried them all.
	r.keys.triedAt = keys
	if applied == 0 && gated == 0 && kept == 0 {
		return nil
	}
	r.logger.InfoContext(ctx, "statelog_retained_reprocessed",
		"domain", r.domain.Name(), "applied", applied, "gated", gated,
		"kept", kept)
	if r.metrics != nil {
		for result, n := range map[string]int{"reprocessed": applied, "gated": gated} {
			if n > 0 {
				r.metrics.Add(metrics.StatelogApplyRecords, uint64(n),
					metrics.Attrs{"domain": r.domain.Name(), "result": result})
			}
		}
	}
	return nil
}

// reprocessOne applies one retained record unless an earlier retained record
// still covers it, reporting whether it landed (released from the retained
// table) and whether a gate dropped it, and which.
func (r *Runner) reprocessOne(ctx context.Context, w *store.Writer, rec Record) (bool, applyResult, error) {
	var landed bool
	var result applyResult
	err := w.Tx(ctx, func(tx *sql.Tx) error {
		landed, result = false, applyResult{}
		if _, covered, err := r.tables.coveredBelow(ctx, tx, rec.Scope, &rec.Position); err != nil {
			return err
		} else if covered {
			return nil
		}
		a, err := r.applyOne(ctx, tx, rec, r.batchOptions(r.now()))
		if err != nil {
			return err
		}
		// The one case the checkpoint's write never sees, since a reprocess does
		// not move it.
		if !a.gated {
			if err := r.tables.addApplied(ctx, tx, rec.Needs); err != nil {
				return err
			}
		}
		if err := r.tables.release(ctx, tx, rec.Position); err != nil {
			return err
		}
		landed, result = true, a
		return nil
	})
	if err != nil {
		return false, applyResult{}, fmt.Errorf("statelog: reprocess the retained record at %s: %w",
			rec.Position, err)
	}
	return landed, result, nil
}

// nextRun fills a run toward the transaction budget, starting from what the
// previous transaction did not consume: per fetch, the commit rate would follow
// the fetch size, on a barrier-heavy stream one fsync per two dozen records. It
// REACHES WHAT IT ADMITS ([Runner.reach]) unless a verification is owed.
//
// LEVEL says the run, committed whole, leaves this node holding everything the
// log held when it closed (the broker had nothing more, the reorder buffer
// nothing above a hole); it latches [Runner.Drained]. An error comes back with
// the run so far, so the loop holds every record until it consumes or drops it.
func (r *Runner) nextRun(ctx context.Context, tail []Record, buffer *reorderBuffer) (run []Record, level bool, err error) {
	run = tail
	// A run its budget ended leaves barriers in hand and their readers waiting.
	r.reach(run)
	for {
		if len(run) > 0 {
			pending, perr := r.fetch.Pending(ctx)
			if perr != nil || pending == 0 {
				// Pending is a hint: its failure closes the run, not the applier;
				// the next Fetch is the call that reports.
				return run, perr == nil && len(buffer.held) == 0, nil
			}
			if r.budgetWouldBind(run) {
				return run, false, nil
			}
		}
		wait := FetchWait
		if len(run) == 0 && r.waiters.len() > 0 {
			// Somebody is waiting: on a quiet log this wait is the whole latency a
			// linearizable read pays.
			wait = ApplyLinger
		}
		if len(run) > 0 {
			// A partial run lingers but yields the instant somebody waits on a
			// record it holds, or an idle company pays the linger per record.
			wait = ApplyLinger
			if target, waiting := r.waiters.minimum(); waiting && r.have(run, target) {
				r.count(metrics.StatelogLingerYields)
				return run, false, nil
			}
		}
		batch, err := r.fetch.Fetch(ctx, FetchMessages, FetchBytes, wait)
		if err != nil {
			// The run so far comes back for the loop to drop and count ([Runner.unwind]).
			if ctx.Err() != nil {
				return run, false, ctx.Err()
			}
			return run, false, fmt.Errorf("statelog: fetch from %s: %w", r.spec.Name, err)
		}
		records, err := r.decode(ctx, batch)
		if err != nil {
			return run, false, err
		}
		// Contiguous from the REACHED position, not the checkpoint: records
		// between are in hand, so a redelivery is passed through to be acked.
		ready, err := buffer.admit(records, r.Reached(), r.spec.Replay, run)
		if err != nil {
			return run, false, r.stop(ctx, err)
		}
		run = append(run, ready...)
		r.reach(run)
		if len(batch) == 0 {
			if len(run) == 0 {
				// Level, unless the buffer holds records above a hole.
				return nil, len(buffer.held) == 0, nil
			}
			// Linger expired with records in hand: commit. An empty pull while
			// records are pending is the broker WITHHOLDING them (the run fills
			// the in-flight ceiling, freed only by acking after this commit).
			return run, false, nil
		}
	}
}

// have reports whether run carries the position somebody waits for.
func (r *Runner) have(run []Record, target Position) bool {
	for _, rec := range run {
		if rec.Position.Packed() >= target.Packed() {
			return true
		}
	}
	return false
}

// budgetWouldBind reports whether the run already holds enough that another
// fetch could not be committed with it.
//
// A ROW ESTIMATE, deliberately: the exact count is known only inside the
// transaction. One row per record is a floor, so it never stops a fetch that
// would have fitted; the transaction's own budget ends a batch.
func (r *Runner) budgetWouldBind(run []Record) bool {
	return len(run) >= ApplyTxRowBudget
}

// decode turns broker messages into records, with the envelope the domain can
// always read.
func (r *Runner) decode(ctx context.Context, batch []Message) ([]Record, error) {
	out := make([]Record, 0, len(batch))
	// The checkpoint's generation, read once per batch (nothing moves it while
	// the loop runs), and whether the fleet is known to have left it, which the
	// heartbeat can establish between batches.
	r.mu.Lock()
	gen, passed := r.cursor.Generation, r.passed != nil
	r.mu.Unlock()
	for _, m := range batch {
		// Verified before the domain sees it: a domain's decoder is where
		// attacker-controlled bytes get parsed.
		body, verdict, err := r.openLooking(ctx, m)
		if err != nil {
			return nil, err
		}
		at := Position{Stream: r.spec.Name, Generation: gen, Seq: m.Seq}
		if verdict == recordseal.Tampered {
			return nil, r.stop(ctx, r.forged(ctx, m.Payload, at))
		}
		if verdict != recordseal.Verified {
			// Outside the transaction, which the store may run twice.
			r.witness(ctx, verdict, m.Payload, at)
		}
		env, err := r.domain.Envelope(body)
		if err != nil {
			// A STOP: every build reads the envelope, so the record is not this
			// domain's; retaining it would index nothing.
			return nil, r.stop(ctx, stopAt(StopUnreadable, at, fmt.Errorf("%w: %s could not read the envelope "+
				"at sequence %d, which every build must be able to: %w",
				ErrStopped, r.domain.Name(), m.Seq, err)))
		}
		if env.Scope.Empty() {
			return nil, r.stop(ctx, stopAt(StopUnreadable, at, fmt.Errorf("%w: the record at sequence %d "+
				"declares no scope — an empty scope claims it makes nothing "+
				"stale, which is the one claim a record no build may be able to "+
				"read cannot make", ErrStopped, m.Seq)))
		}
		// A record from a generation this applier never entered is a STOP on a
		// domain that claims identity: a peer re-anchored and this node did not,
		// and applying on would mix two histories. The reanchor's own record is
		// the new generation's first, so this sees the move at once. ANY RECORD
		// stops once the move is known (the heartbeat may learn it first, and a
		// record need not carry its writer's generation); a re-run stops in
		// [Runner.loadCursor]. The node adopts the peer's snapshot; the verdict
		// refuses its reads and writes until then.
		if passed || (env.Gen > gen && r.domain.ClaimsIdentity()) {
			// Who holds it decides the remedy the stop names, so ask before
			// writing the line an operator is sure to read.
			observed := passedGeneration{passedJudged: passedJudged{fleet: env.Gen, writer: env.Writer, seq: m.Seq, stored: m.StoredAt}}
			if env.Gen > gen && r.domain.ClaimsIdentity() {
				observed.holder = r.holderOf(ctx, env.Writer)
			}
			r.mu.Lock()
			r.passedLocked(observed)
			verdict, rebuilt := *r.passed, r.foreign != nil
			r.mu.Unlock()
			return nil, r.stop(ctx, fmt.Errorf("%w: the record at sequence %d, "+
				"written in generation %d, is not applied: %w", ErrStopped, m.Seq,
				env.Gen, verdict.err(r.domain.Name(), r.spec.Name, rebuilt)))
		}
		out = append(out, Record{
			Envelope: env,
			Position: at,
			// The body to the applier, the frame to the table: a retained record is
			// re-verified by the build that can finally read it.
			Payload: body,
			framed:  m.Payload,
			// The instant as the store keeps it ([AppliedInstant]); the broker's
			// own is a value no record applied later carries.
			StoredAt: AppliedInstant(m.StoredAt),
			verdict:  verdict,
			ack:      m.Ack,
		})
	}
	return out, nil
}

// applyRun commits as much of run as the budget allows, then does the four
// things that must happen after the commit, in order.
func (r *Runner) applyRun(ctx context.Context, w *store.Writer, run []Record) ([]Record, error) {
	var consumed []Record
	var held []consumedName
	var committedAt Position
	var committedRecord, newest time.Time
	var tally results
	var rows int
	var boundBy string
	var notes []applyNote
	started := r.now()

	// Aborts are counted here, the only place that can: the store may not import
	// metrics but re-runs the body, so invocations minus one is
	// `crewlet.statelog.apply.tx.aborts`. It READS ZERO BY CONSTRUCTION
	// (internal/store takes the write lock at BEGIN, so no commit can abort an
	// apply); a count is a TRANSIENT FAILURE inside a re-run body, which this
	// design's throughput figures assume never happens.
	attempts := 0
	err := w.Tx(ctx, func(tx *sql.Tx) error {
		attempts++
		// Reset on every attempt: accumulated counters would report rolled-back
		// work, and a note kept from an abandoned attempt would announce a
		// retention that may not have committed.
		consumed, committedAt, tally, rows, boundBy = consumed[:0], Position{}, results{}, 0, ""
		notes, held = notes[:0], held[:0]
		committedRecord, newest = time.Time{}, time.Time{}
		txStart := r.now()

		reads := r.domain.RecordFields()
		hasDeferred, err := r.anyDeferred(ctx, tx)
		if err != nil {
			return err
		}
		// The high-water guard, the checkpoint's rule WITHIN the transaction: a
		// duplicate at or below what this transaction applied is skipped too.
		highWater := r.Committed()
		opts := r.batchOptions(txStart)

		for i := range run {
			rec := run[i]
			if rec.Position.Packed() <= highWater.Packed() {
				// At or below the checkpoint: consumed, acked, never applied.
				consumed = append(consumed, rec)
				tally.skipped++
				continue
			}
			if rec.Kind == BarrierKind {
				tally.barrier(rec.StoredAt, txStart)
			}
			// The framework's own write first, from the always-decodable
			// envelope, whatever the record then does.
			if arbitrates(r.spec.ArbitratedKinds, rec.Subject.Kind) {
				if err := r.tables.advanceAnchor(ctx, tx, r.tables.subjectOf(rec.Subject), rec.Position); err != nil {
					return err
				}
			}

			void, isVoid := r.reanchors.voids(rec.Gen, rec.Position.Seq, r.domain.NodeGate(rec.Envelope))
			switch {
			case isVoid:
				// THE REANCHORS' RULES BEFORE EVERY OTHER ARM: a generation one abandoned,
				// and a record a restored one overtook. Retained unread, it would outlive the
				// rows that made it void, which the next reanchor that moves the checkpoint
				// removes, and be applied by the build that reads it. Asked of the record's
				// OWN generation (the writer's stamp), never the loop's composed position.
				tally.gated++
				notes = append(notes, applyNote{rec: rec, kind: noteGated, gate: void})

			case rec.verdict == recordseal.KeyUnknown:
				// Same disposition as a record from a newer build: "cannot read
				// this yet". Retained under its own scope, so later records on the
				// same objects wait behind it. A gate is still a STOP, as in the
				// arm for a field this build does not read.
				if r.domain.InstallsGate(rec.Envelope) {
					return stopAt(StopUnknownKey, rec.Position, fmt.Errorf("%w: %s at %s installs an apply gate and is "+
						"signed under a key this node does not hold (it holds %s) "+
						"— a gate this node cannot authenticate would license "+
						"every record above it, so the applier halts and this "+
						"node takes its copy of the estate out of service, so its "+
						"seats read it from a data node that can",
						ErrStopped, rec.Kind, rec.Position, words.And(r.verifier.KeyIDs())))
				}
				if err := r.tables.retain(ctx, tx, rec, r.spec.Replay == ReplayCompacted, opts.MaxVariables); err != nil {
					return err
				}
				hasDeferred = true
				tally.retained++
				notes = append(notes, applyNote{rec: rec, kind: noteUnverifiable})

			case len(reads.Unread(rec.Needs)) > 0:
				if r.domain.InstallsGate(rec.Envelope) {
					// A GATE IS A STOP, the one place the retain rule inverts: a
					// deferred gate licenses every record above it, and an eviction
					// deferred by the evicted node leaves it passing every fence.
					return stopFor(StopNewerBuild, fmt.Errorf("%w: %s at %s installs an apply gate and "+
						"needs %s, which this build does not read — a gate this "+
						"node cannot read would license every record above it, so "+
						"the applier halts and this node takes its copy of this domain "+
						"out of service, so this domain's operations go to a data node "+
						"that can",
						ErrStopped, rec.Kind, rec.Position, words.And(reads.Unread(rec.Needs))))
				}
				if err := r.tables.retain(ctx, tx, rec, r.spec.Replay == ReplayCompacted, opts.MaxVariables); err != nil {
					return err
				}
				hasDeferred = true
				tally.retained++
				notes = append(notes, applyNote{rec: rec, kind: noteDeferred})

			default:
				blocked := false
				if hasDeferred {
					// Retained too: applied on rows a deferred record never wrote,
					// it makes state no other node holds, undetectably.
					if _, hit, err := r.tables.coveredBelow(ctx, tx, rec.Scope, nil); err != nil {
						return err
					} else if hit {
						if err := r.tables.retain(ctx, tx, rec, r.spec.Replay == ReplayCompacted, opts.MaxVariables); err != nil {
							return err
						}
						blocked = true
						tally.retained++
					}
				}
				if !blocked {
					a, err := r.applyOne(ctx, tx, rec, opts)
					if err != nil {
						return err
					}
					rows += a.rows
					tally.swept += a.swept
					if a.gated {
						tally.gated++
						notes = append(notes, applyNote{rec: rec, kind: noteGated, gate: a.reason})
					} else {
						tally.applied++
						tally.needs = append(tally.needs, rec.Needs...)
						if a.malformed.found() {
							notes = append(notes, applyNote{rec: rec, kind: noteMalformed, malformed: a.malformed})
						}
					}
				}
			}

			if evicted, again := r.reanchors.evictedAt(rec.Position.Seq, rec.StoredAt); again {
				// ROWS THAT READ THE LOG AGAIN take from its record who stood evicted there: a
				// restored log lost the gates that say so.
				if probe, gated := r.domain.(EvictionProbe); gated {
					if err := probe.SetEvictions(ctx, tx, r.spec.Name, evicted); err != nil {
						return err
					}
					rows += len(evicted)
				}
			}
			consumed = append(consumed, rec)
			if r.holdsRecord(rec) {
				held = append(held, r.nameOf(rec))
			}
			highWater = rec.Position
			switch {
			case rows >= ApplyTxRowBudget:
				boundBy = "rows"
			case r.now().Sub(txStart) >= ApplyTxTimeBudget:
				boundBy = "time"
			}
			if boundBy != "" {
				break
			}
		}
		if len(consumed) == 0 {
			return nil
		}
		// THE HIGHEST POSITION THIS TRANSACTION HOLDS, never the run's tail:
		// [reorderBuffer.admit] passes a late redelivery through to be acked, so a
		// run can close as [11, 12, 11]. Checkpointing the tail writes 11 beside
		// 12's rows, a cursor that UNDERSTATES its database: a read waiting for 12
		// is refused `behind` and the next boot re-applies 12. The floor is the
		// committed cursor, so redeliveries are acked without moving it.
		before := r.Committed()
		committedAt = highest(consumed, before)
		// The record it names is the one consumed at that position, or for
		// redeliveries the one already named ([Runner.checkpointAt]). NEVER A
		// REDELIVERY'S OWN: a restored consumer redelivers the log's record from
		// whichever history, and naming the checkpoint by it would adopt it.
		committedRecord = r.checkpointRecord()
		if top := topRecord(consumed); top.Position == committedAt && committedAt != before {
			committedRecord = top.StoredAt
		}
		// The newest of what it CONSUMED: a redelivery below the checkpoint is the
		// log's record of whichever history.
		for _, rec := range consumed {
			if rec.Position.Packed() > before.Packed() {
				newest = later(newest, rec.StoredAt)
			}
		}
		if err := r.tables.writeConsumed(ctx, tx, held, opts.MaxVariables); err != nil {
			return err
		}
		return r.tables.setCursor(ctx, tx, committedAt, r.StreamCreatedAt(),
			committedRecord, newest, r.now(), tally.needs)
	})
	if err != nil {
		if errors.Is(err, ErrStopped) {
			return nil, r.stop(ctx, err)
		}
		return nil, err
	}
	if len(consumed) == 0 {
		return consumed, nil
	}
	// AFTER THE OUTER TRANSACTION RETURNS, IN THIS ORDER ([Runner]).
	//
	// What the committed attempt saw, once ([applyNote]), before the checkpoint
	// moves, so a caller seeing this node past a gated record sees its count.
	r.announce(ctx, notes)

	// What this node publishes and resumes from is the checkpoint row's value.
	at := committedAt
	if tally.retained > 0 {
		// Readiness and coverage turn on what this node cannot read, so refresh
		// it now rather than at the next boot.
		if err := r.RefreshDeferred(ctx); err != nil {
			return nil, err
		}
	}
	// Every waiter at or below the reached position the commit leaves, never
	// below it: barriers already reached past it stay reached.
	r.waiters.release(r.advance(at, committedRecord, newest))
	if tally.retained > 0 {
		// What the batch retained, which no Apply call saw ([RetentionHook]),
		// AFTER the deferral index refresh so a listener reads this batch's.
		if hook, ok := r.applier.(RetentionHook); ok {
			hook.Retained(ctx, tally.retained)
		}
	}
	r.applier.Committed(ctx)
	r.ack(ctx, consumed)

	r.measureDrain(started, len(consumed))
	r.countAborts(attempts)
	// The top record: a stale redelivery's StoredAt would report its own age.
	r.observe(started, rows, boundBy, tally, topRecord(consumed))
	return consumed, nil
}

// measureDrain folds one batch's rate into the smoothed estimate.
//
// A BATCH THAT TOOK NO MEASURABLE TIME IS SKIPPED, not treated as infinitely
// fast: one would push the estimate to a number that reads every lag as zero.
func (r *Runner) measureDrain(started time.Time, records int) {
	elapsed := r.now().Sub(started)
	if records <= 0 || elapsed <= 0 {
		return
	}
	rate := float64(records) / elapsed.Seconds()
	// One commit per run ([Runner.applyRun]).
	commits := 1 / elapsed.Seconds()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.drain == 0 {
		// The first batch is the estimate: smoothing from zero would understate
		// the rate right after a restart, when the backlog is longest.
		r.drain, r.commits = rate, commits
		return
	}
	r.drain += DrainSmoothing * (rate - r.drain)
	r.commits += DrainSmoothing * (commits - r.commits)
}

// Drain is this loop's measured records per second. ZERO MEANS UNMEASURED:
// every caller falls back to a floor rather than divide by it.
func (r *Runner) Drain() float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.drain
}

// Commits is this loop's measured transactions per second, 0 unmeasured.
// Published for an operator to compare with the device's write rate.
func (r *Runner) Commits() float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.commits
}

// applyResult is what applying one record did, counted once its transaction
// commits, never inside it ([Runner.gatedRecord]).
type applyResult struct {
	// rows is every row the record wrote or removed, for the row budget.
	rows int

	// swept is how many anchors a trimmed record removed (ADR-0080).
	swept int

	// gated is whether a gate dropped the record, and reason which.
	gated  bool
	reason Reason

	// malformed is what the domain found wrong with the record itself.
	malformed malformed
}

// malformed is what a domain found wrong with one record, in the order it said it
// ([ApplyOptions.Malformed]).
type malformed struct {
	operation string
	why       []string
}

func (m *malformed) say(operation, why string) { m.operation, m.why = operation, append(m.why, why) }

func (m *malformed) found() bool { return len(m.why) > 0 }

// applyOne runs the domain's state machine for one record, unless a gate of the domain's
// says it must produce no rows, reporting which. The reanchors' rules were asked as the
// record was consumed ([Runner.applyRun]), and one retained then is these rows' history,
// which no reanchor since makes void. It says NOTHING: it runs inside a
// body the store may run again, so the caller notes the drop, or what the domain
// found malformed ([applyNote], or the reprocess's answer), for
// [Runner.gatedRecord] and [Runner.malformedRecord] after commit.
func (r *Runner) applyOne(ctx context.Context, tx *sql.Tx, rec Record, opts ApplyOptions) (applyResult, error) {
	started := r.now()
	opts.StoredAt = rec.StoredAt
	reason, gated, err := r.applier.Gated(ctx, tx, rec)
	if err != nil {
		return applyResult{}, fmt.Errorf("statelog: read the apply gates at %s: %w", rec.Position, err)
	}
	if gated {
		return applyResult{gated: true, reason: reason}, nil
	}
	lacks, err := r.lacks(ctx, tx, rec)
	if err != nil {
		return applyResult{}, err
	}
	if lacks {
		return applyResult{gated: true, reason: ReasonRowLost}, r.tables.nameLeftOut(ctx, tx, rec)
	}
	var out applyResult
	opts.Malformed = out.malformed.say
	n, err := r.applier.Apply(ctx, tx, rec, opts)
	if err != nil {
		return applyResult{}, r.overMissingRow(ctx, tx, rec,
			fmt.Errorf("statelog: apply %s at %s: %w", rec.Kind, rec.Position, err))
	}
	if err := r.tables.writeOp(ctx, tx, rec.OpID, r.tables.subjectOf(rec.Subject), rec.Position,
		rec.StoredAt, opts.Now); err != nil {
		return applyResult{}, err
	}
	out.rows = n
	if rec.Subject.Kind == TrimmedKind {
		// The framework's effect of a trimmed record (ADR-0080), AFTER the domain's
		// apply, so a domain that forgot the kind faults rather than having
		// anchors removed by a record it cannot name. A FLOOR THAT DOES NOT PARSE
		// IS A FAULT: the one writer ([PlanSweep]) checks every body.
		floor, err := TrimmedFloor(r.spec.Name, rec.Subject)
		if err != nil {
			return applyResult{}, fmt.Errorf("statelog: the trimmed record at %s: %w", rec.Position, err)
		}
		if out.swept, err = r.tables.sweepAnchors(ctx, tx, floor); err != nil {
			return applyResult{}, err
		}
		out.rows += out.swept
	}
	if r.metrics != nil {
		// One record's apply bounds how long a read can be delayed. A TIMING, so
		// it stays inside the body (a rolled-back attempt still held the applier);
		// every COUNT moves out, or an abandoned attempt states it twice.
		r.metrics.Observe(metrics.StatelogApplyRecordDuration, r.now().Sub(started),
			metrics.Attrs{"domain": r.domain.Name(), "kind": rec.Kind})
	}
	return out, nil
}

// applyNote is one thing an apply transaction observed about one record that is
// SAID rather than written: a line, and for all but a deferral a counter an
// alarm reads.
//
// A VALUE, NOT A CALL: the store re-runs a transiently failed body
// ([store.Writer.Tx]) and rolls back its rows, not a log line or counter, so a
// retention on an abandoned attempt would be announced and counted twice. The
// body notes, resets on every attempt, and [Runner.announce] says them ONCE
// after the commit.
type applyNote struct {
	rec  Record
	kind noteKind

	// gate is the reason a gated record applied nowhere.
	gate Reason

	// malformed is what the domain found wrong with a malformed one.
	malformed malformed
}

// noteKind is which of the four things a note says.
type noteKind int

const (
	// noteUnverifiable — retained because it is signed under a key this
	// node does not hold.
	noteUnverifiable noteKind = iota

	// noteDeferred — retained because a newer build wrote it.
	noteDeferred

	// noteGated — consumed, and applied nowhere, because a gate said so.
	noteGated

	// noteMalformed — consumed, and applied without what its own domain says no
	// record may hold, which may be all of it.
	noteMalformed
)

// announce says what one committed transaction noted, once.
func (r *Runner) announce(ctx context.Context, notes []applyNote) {
	for _, note := range notes {
		rec := note.rec
		switch note.kind {
		case noteUnverifiable:
			r.countWith(metrics.StatelogRecordsUnverifiable, metrics.Attrs{
				"domain": r.domain.Name(),
			})
			r.logger.WarnContext(ctx, "statelog_record_unverifiable",
				"domain", r.domain.Name(), "position", rec.Position.String(),
				"kind", rec.Kind, "node_holds", r.verifier.KeyIDs(),
				"detail", "retained until this node has the key it was signed "+
					"under; expected briefly as a new one comes into use. If it "+
					"persists, "+keyring.Shut)
		case noteDeferred:
			r.logger.WarnContext(ctx, "statelog_record_deferred",
				"domain", r.domain.Name(), "position", rec.Position.String(),
				"kind", rec.Kind, "unread", r.domain.RecordFields().Unread(rec.Needs))
		case noteGated:
			r.gatedRecord(ctx, rec, note.gate)
		case noteMalformed:
			r.malformedRecord(ctx, rec, note.malformed)
		}
	}
}

// Voided reports whether this applier drops a record stamped with generation gen
// at sequence seq, a node gate or not, under a rule a reanchor made (abandoned or
// overtaken), and which: the rules applyOne asks ([Voids]).
func (r *Runner) Voided(gen uint32, seq uint64, nodeGate bool) (Reason, bool) {
	r.mu.Lock()
	reanchors := r.reanchors
	r.mu.Unlock()
	return reanchors.voids(gen, seq, nodeGate)
}

// gatedRecord says that a durable record applies nowhere, and under which gate.
// It still advanced the anchor and checkpoint but leaves no trace in the rows,
// so the line and counter are its only witnesses.
//
// ONLY ONCE THE DROP HAS COMMITTED: a report from inside a re-run body would
// count one drop per attempt on the counter the records_gated alarm reads.
func (r *Runner) gatedRecord(ctx context.Context, rec Record, reason Reason) {
	r.logger.WarnContext(ctx, "statelog_record_gated",
		"domain", r.domain.Name(), "position", rec.Position.String(),
		"kind", rec.Kind, "gate", string(reason), "writer", rec.Writer)
	r.countWith(metrics.StatelogRecordsGated, metrics.Attrs{
		"gate": string(reason), "subject_kind": rec.Subject.Kind,
	})
	if reason == ReasonRowLost {
		r.noteLeftOut(rec)
	}
}

// malformedWhyMaxBytes bounds what a malformed record's line says is wrong with it.
// The words may quote what the record holds, a path or a key of any length, since
// what is wrong with it can be just that. Two KiB hold a fault of every part one
// record of this build names, at a line of prose each, and stay one line of a log.
const malformedWhyMaxBytes = 2 << 10

// malformedRecord says that a durable record breaks a rule of its own domain,
// and what of it, so wrote no rows, or none of the parts named. ONCE A RECORD,
// however many things are wrong with it, and only once its transaction has
// committed ([Runner.gatedRecord]).
func (r *Runner) malformedRecord(ctx context.Context, rec Record, found malformed) {
	r.logger.ErrorContext(ctx, "statelog_record_malformed",
		"domain", r.domain.Name(), "position", rec.Position.String(),
		"operation", found.operation, "subject", rec.Subject.String(), "writer", rec.Writer,
		"why", textcut.Within(strings.Join(found.why, "; "), malformedWhyMaxBytes))
	r.countWith(metrics.StatelogRecordsMalformed, metrics.Attrs{
		"domain": r.domain.Name(), "operation": found.operation,
	})
}

// anyDeferred reports whether this node holds any record it cannot decode, so
// the per-record probe is skipped on the ordinary path. An existence probe, not
// [tables.oldestDeferred], which also reads the scope: this runs at the top of
// every apply transaction.
func (r *Runner) anyDeferred(ctx context.Context, tx *sql.Tx) (bool, error) {
	return r.tables.holdsDeferred(ctx, tx)
}

// ack acknowledges every record this transaction consumed, BY IDENTITY, not
// count: a run mixes applied, retained, gated and below-checkpoint records, and
// acking "as many as were applied" acks the wrong ones.
//
// NEVER A NAK: a record this node cannot apply is retained, stopped on or
// committed, and a nak would hand it straight back.
func (r *Runner) ack(ctx context.Context, consumed []Record) {
	for _, rec := range consumed {
		if rec.ack == nil {
			continue
		}
		if err := rec.ack(); err != nil {
			// A failed ack is a redelivery, which the checkpoint drops.
			r.logger.WarnContext(ctx, "statelog_ack_failed",
				"domain", r.domain.Name(), "position", rec.Position.String(),
				"error", err.Error())
		}
	}
}

// RefreshDeferred re-reads the earliest record this node cannot decode. The
// engine asks it of a runner it has just built: a health read before the loop
// has loaded the row says what these rows lack, too.
func (r *Runner) RefreshDeferred(ctx context.Context) error {
	return r.db.Read(ctx, func(tx *sql.Tx) error {
		d, ok, err := r.tables.oldestDeferred(ctx, tx)
		if err != nil {
			return err
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.deferred, r.hasDefer = d, ok
		return nil
	})
}

// advance moves the in-memory checkpoint the publisher's fast path reads to a
// committed position, with reached, and answers the reached position it leaves.
func (r *Runner) advance(at Position, record, newest time.Time) Position {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cursor.Packed() < at.Packed() {
		// The pair moves together ([Runner.checkpointAt]).
		r.cursor, r.checkpointAt = at, record
		r.newestAt = later(r.newestAt, newest)
		// A LATER RUN'S COMMIT answers a stop: the run that stopped may still
		// commit what it held below the record it stopped at.
		if r.stoppedIn != r.runs {
			r.stopped = nil
		}
	}
	if r.reached.Packed() < r.cursor.Packed() {
		r.reached = r.cursor
	}
	r.appliedAt = r.now()
	return r.reached
}

// checkpointRecord is the instant of the record the committed checkpoint names.
func (r *Runner) checkpointRecord() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.checkpointAt
}

// stop halts the applier and records why.
//
// HEALTH GOES FALSE IMMEDIATELY, with no grace: "cannot run this company's
// records" is worth moving work for, unlike "briefly behind". Every stop comes
// through here: the ONE line a stop writes.
func (r *Runner) stop(ctx context.Context, err error) error {
	r.mu.Lock()
	r.stopped, r.stoppedIn, r.stoppedStarting = err, r.runs, false
	r.mu.Unlock()
	r.logger.ErrorContext(ctx, "statelog_applier_stopped",
		"domain", r.domain.Name(), "stream", r.spec.Name,
		"position", r.Committed().String(), "error", err.Error(),
		"detail", "this node's rows for this domain are frozen here and every "+
			"read of them refuses; this node takes its copy of this domain out "+
			"of service and its operations on it go to the other data nodes, "+
			"while its seats stay; a build "+
			"that can read what this one could not resumes it at its next boot, "+
			"and for a recreated stream an operator's reanchor of this one "+
			"stream resumes it in place, with no restart")
	return err
}

// results counts what happened to the records one transaction consumed, by
// outcome: a node advancing while it applies NOTHING (every record retained) is
// healthy on lag and useless in fact.
type results struct {
	applied  int
	retained int
	skipped  int

	// gated is how many records a gate dropped in this attempt ([applyNote]).
	gated int

	// needs is the fields the records this transaction APPLIED needed, once a
	// record, added to the checkpoint row's ([tables.addApplied]).
	needs []string

	// swept is how many anchors this transaction's trimmed records removed
	// (ADR-0080).
	swept int

	// barriers is how many records consumed for the first time were barriers
	// (each a record on the log, which the census counts), BY THE HOUR THE
	// BROKER STORED EACH. Nil until the first.
	barriers map[time.Time]uint64
}

// barrier counts one barrier the broker stored at storedAt, or at applied (the
// transaction's instant) for a record that carries no broker instant.
//
// BY ITS COMMIT HOUR, never the hour it is applied in: the census reads these
// as the log's reads in the last day, and a node replaying days of backlog in
// minutes would read as a company far past its census.
func (t *results) barrier(storedAt, applied time.Time) {
	at := storedAt
	if at.IsZero() {
		at = applied
	}
	if t.barriers == nil {
		t.barriers = map[time.Time]uint64{}
	}
	t.barriers[at.UTC().Truncate(time.Hour)]++
}

// countAborts records the transactions the store rolled back under this apply.
//
// ATTEMPTS MINUS ONE, the last being the one that committed. Zero on the
// ordinary path, hence a counter: an operator watches whether it moves at all.
func (r *Runner) countAborts(attempts int) {
	if r.metrics == nil || attempts <= 1 {
		return
	}
	r.metrics.Add(metrics.StatelogApplyTxAborts, uint64(attempts-1),
		metrics.Attrs{"domain": r.domain.Name()})
}

func (r *Runner) observe(started time.Time, rows int, boundBy string, tally results, last Record) {
	if r.metrics == nil {
		return
	}
	domain := r.domain.Name()
	if boundBy == "" {
		boundBy = "drained"
	}
	now := r.now()
	r.metrics.Observe(metrics.StatelogApplyTxDuration, now.Sub(started),
		metrics.Attrs{"domain": domain, "bound_by": boundBy})
	r.metrics.ObserveValue(metrics.StatelogApplyBatchRows, float64(rows),
		metrics.Attrs{"domain": domain})
	for result, n := range map[string]int{
		"applied": tally.applied, "retained": tally.retained,
		"gated": tally.gated, "skipped": tally.skipped,
	} {
		if n > 0 {
			r.metrics.Add(metrics.StatelogApplyRecords, uint64(n),
				metrics.Attrs{"domain": domain, "result": result})
		}
	}
	// The log's read rate: counted after the commit, filed at each barrier's
	// COMMIT hour ([results.barrier]), labelled with the broker's STREAM name.
	for hour, n := range tally.barriers {
		r.metrics.AddAt(metrics.StatelogBarriersApplied, n, hour,
			metrics.Attrs{"domain": domain, "stream": r.spec.Name})
	}
	r.countSwept(tally.swept)
	// The commit-to-apply gap, from the BROKER's timestamp: a node's own fetch
	// time hides exactly the delay every read level is a policy about.
	if !last.StoredAt.IsZero() {
		r.metrics.Observe(metrics.StatelogApplyLatency, now.Sub(last.StoredAt),
			metrics.Attrs{"domain": domain})
	}
	r.metrics.Set(metrics.StatelogWaiters, float64(r.waiters.len()),
		metrics.Attrs{"domain": domain})
}

func (r *Runner) count(name string) {
	r.countWith(name, metrics.Attrs{"domain": r.domain.Name()})
}

// countSwept counts anchors removed in a COMMITTED transaction, never inside
// one ([Runner.gatedRecord]).
func (r *Runner) countSwept(n int) {
	if r.metrics == nil || n == 0 {
		return
	}
	r.metrics.Add(metrics.StatelogAnchorsSwept, uint64(n),
		metrics.Attrs{"domain": r.domain.Name()})
}

func (r *Runner) countWith(name string, attrs metrics.Attrs) {
	if r.metrics == nil {
		return
	}
	r.metrics.Add(name, 1, attrs)
}
