package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/trashreap"
)

// THE EXECUTOR LOG, wired: its register entry, its read and write sides, the
// session store, its retention through the trash reaper, and a removed seat's
// sessions through the mailbox retirement (ADR-0073).
//
// EVERY DATA NODE RUNS IT, whatever its company keeps (the register runs every
// domain or none, [register]), and serves these sides to the estate router
// ([Engine.estateBackend]): its estate.ExecutorReads and estate.ExecutorWrites
// are how a node without `data` reaches the log, the writes the engine's alone.
// The sandbox runtime records every capture and every turn's end through them,
// wherever the seat runs (executorsession.go).

// executorRegistrations is the executor domain's register entry, a strict,
// identity-claiming domain whose Tier A ceiling is
// `stream.executor_log_max_bytes` (config.Stream.ExecutorMaxBytes).
//
// A BARRIER AND A READ MODEL, because a seat reads this log at `linearizable`:
// a conversation's next turn reads its head through the read index, so a node
// that has not applied the previous turn's end (published by another node)
// waits for it rather than serving an older head. No wake feed: no record on
// it wakes a seat.
func executorRegistrations() []registration {
	return []registration{{
		Domain: executordomain.Domain{},
		NewApplier: func(*stateLog) (statelog.Applier, error) {
			return executordomain.NewApplier(), nil
		},
		NewSeams: func(s *stateLog, spec statelog.StreamSpec, appendTo *jetstream.DomainLog,
			runner *statelog.Runner) (writeSeams, error) {

			rows, err := executordomain.NewRows(s.estate().Reader(), spec)
			if err != nil {
				return writeSeams{}, err
			}
			fence := executordomain.NewFence(s.estate().Reader(), s.nodeID)
			name := executordomain.Domain{}.Name()
			fence.Floor = s.floorOf(executordomain.Domain{})
			fence.Ends = s.logEndsOf(name, appendTo, runner)
			fence.Committed = runner.Committed
			return writeSeams{Rows: rows, Fence: fence,
				Gates: executordomain.NewGates(s.estate().Reader()), Evicted: fence.Evicted}, nil
		},
		Barrier: executordomain.EncodeBarrier,
		// A TRIMMED RECORD, as every strict log: its arbitration anchors are
		// replicated rows, removed below the trim floor by a record every
		// applier takes at one position (ADR-0080).
		Trimmed: executordomain.EncodeTrimmed,
		// Counted from what a turn's launches read at `linearizable`
		// ([executordomain.LinearizableReadsPerSeatDay]), also the barrier
		// term in the log's ceiling ([config.DefaultExecutorLogMaxBytes]).
		Reads:      &statelog.ReadModel{PerSeatDay: executordomain.LinearizableReadsPerSeatDay},
		Generation: executordomain.GenerationRecord{},
		NewGate: func(_ *stateLog, _ *runningLog,
			publisher *statelog.Publisher) (gateWrite, error) {

			// A GATE WRITER reads nothing of a seat's sessions: an eviction
			// names a machine.
			w, err := executordomain.NewGateWriter(publisher)
			if err != nil {
				return nil, err
			}
			return func(ctx context.Context, by iam.Principal, opID, node string,
				readmit bool) (statelog.Result, error) {

				actor := iam.ActorFor(by)
				if readmit {
					return w.ReadmitNode(ctx, actor, opID, node)
				}
				return w.EvictNode(ctx, actor, opID, node)
			}, nil
		},
		// THE FRAMEWORK'S ONE HORIZON, which ADR-0029 judges a retry against:
		// a capture's or an end's operation is re-asked by the turn that owns
		// it, as every turn re-asks its writes.
		OpsRetention: statelog.OpsRetention,
		// NOT DERIVED FROM THE DISK: the log grows with the turns the seats
		// run, which a larger volume does not add
		// ([config.DefaultExecutorLogMaxBytes]). SCALED DOWN TO ITS FLOOR
		// where the broker is short: its 512 MiB on every fresh node would
		// push the least a node boots in past crewlet-operator's smallest
		// data volume, so there it reserves its 64 MiB floor
		// (TestTheExecutorLogFitsBesideTheOtherLogsAtTheOperatorsSmallestVolumes).
		Ceiling: func(stream config.Stream, _ int64) domainCeiling {
			bytes, derived := stream.ExecutorMaxBytes()
			return domainCeiling{Bytes: bytes,
				Field: "stream.executor_log_max_bytes", Explicit: !derived,
				Floor: config.ExecutorLogMaxBytesFloor, ScalesTo: config.ExecutorLogMaxBytesFloor}
		},
	}}
}

// openExecutor builds the executor estate's reader and writer over its running
// domain. A node whose executor domain did not come up is a boot failure
// naming the domain. The writer keeps a seat's larger harness files in the
// session store ([Engine.ExecutorSessions]); a node with none refuses those.
func (c *core) openExecutor(e *Engine, sl *stateLog) error {
	running := sl.Domain(executordomain.Domain{}.Name())
	if running == nil {
		return fmt.Errorf("engine: this node runs no executor domain: the domain " +
			"is in the register and its stream failed to come up")
	}
	reader, err := executordomain.NewReader(executordomain.ReaderOptions{
		DB: sl.estate().Reader(), Log: running.reader,
	})
	if err != nil {
		return fmt.Errorf("engine: executor reader: %w", err)
	}
	deps := executordomain.WriterDeps{Publisher: running.publisher, DB: sl.estate().Reader()}
	sessions, sessionsErr := e.ExecutorSessions()
	switch {
	case sessionsErr != nil:
		// NOT A BOOT FAILURE, as a session tool's isn't ([Engine.sessionDeps]):
		// only this node's harness writes are refused, each naming why.
		log.Warn("executor_harness_writes_off", "error", sessionsErr.Error(), "detail", "this node's keyring "+
			"cannot seal a stream, so it keeps no seat's harness files; the keyring's own error names "+
			"what to fix")
	case sessions != nil:
		// NEVER A NIL POINTER IN THE INTERFACE: it would read as a store held.
		deps.Objects = sessions
	}
	writer, err := executordomain.NewWriter(deps)
	if err != nil {
		return fmt.Errorf("engine: executor writer: %w", err)
	}
	c.executorReader, c.executorWriter, c.executorClock = reader, writer, running.log
	return nil
}

// ExecutorReader is this node's executor read side, or nil on an engine with no
// core runtime: a node without `data`, which reaches the estate through one
// that has it.
func (e *Engine) ExecutorReader() *executordomain.Reader {
	if c := e.core.Load(); c != nil {
		return c.executorReader
	}
	return nil
}

// ExecutorWriter is this node's executor write side, or nil on an engine with
// no core runtime.
func (e *Engine) ExecutorWriter() *executordomain.Writer {
	if c := e.core.Load(); c != nil {
		return c.executorWriter
	}
	return nil
}

// ExecutorSessionReads is the executor log's reads a person's surface reaches
// (a seat's sessions, one turn's row), through the estate router, and false on
// an engine built with no router.
//
// THE ROUTER'S ON EVERY NODE, for [OperatorWork]'s reason. The reads alone:
// the writes are the engine's record of its own runs, and no surface holds them.
func ExecutorSessionReads(e *Engine) (estate.ExecutorReads, bool) {
	if e.router == nil {
		return estate.ExecutorReads{}, false
	}
	return e.router.ExecutorReads(), true
}

// SeatHarnessMemory is a seat's harness files as a person's view reads them:
// the rows through the estate router, so any node answers, and a file kept in
// an object opened through this node's session store. Reads only, for
// [ExecutorSessionReads]' reason.
type SeatHarnessMemory struct {
	engine *Engine
	reads  estate.ExecutorReads
	// store opens a file kept in an object; nil, with storeErr saying why
	// where its keyring cannot open a sealed stream, on a node that opens
	// none.
	store    *executordomain.SessionStore
	storeErr error
}

// SeatHarnessMemoryReads is a seat's harness files as a person's view reads
// them, and false on an engine built with no router.
func SeatHarnessMemoryReads(e *Engine) (SeatHarnessMemory, bool) {
	if e.router == nil {
		return SeatHarnessMemory{}, false
	}
	store, err := e.ExecutorSessions()
	return SeatHarnessMemory{engine: e, reads: e.router.ExecutorReads(), store: store, storeErr: err}, true
}

// VendorKept is where the vendor of each harness of handle's executor chain
// keeps the memory a run of it is offered, which no harness set lists
// ([executor.VendorMemoryKept]): the members the seat's prompt is told of
// ([Engine.vendorMemory]), on this node's company. None for a seat it does not
// hold as an agent, or whose chain cannot be walked.
func (m SeatHarnessMemory) VendorKept(handle string) []string {
	c := m.engine.Company()
	if c == nil || c.Org == nil {
		return nil
	}
	seat := c.Org.AgentSeatByHandle(handle)
	if seat == nil {
		return nil
	}
	return executor.VendorMemoryKept(m.engine.vendorMemory(c, seat, chainAgents(c, seat)))
}

// HarnessSets answers a page of a seat's harness sets, contents left out.
func (m SeatHarnessMemory) HarnessSets(ctx context.Context, handle, after string,
	fresh statelog.Freshness) (executordomain.HarnessPage, error) {
	return m.reads.HarnessSets(ctx, handle, after, fresh)
}

// HarnessFile answers one of a seat's harness files whole.
func (m SeatHarnessMemory) HarnessFile(ctx context.Context, handle, harness, path string,
	fresh statelog.Freshness) (executordomain.HarnessFile, error) {
	return m.reads.HarnessFile(ctx, handle, harness, path, fresh)
}

// HarnessUnmerged answers one text of a seat's harness file no run has merged yet.
func (m SeatHarnessMemory) HarnessUnmerged(ctx context.Context, handle, harness, path, digest string,
	fresh statelog.Freshness) (executordomain.HarnessUnmerged, error) {
	return m.reads.HarnessUnmerged(ctx, handle, harness, path, digest, fresh)
}

// OpenHarnessFile answers a harness file's content: inline as its row holds
// it, else out of its sealed object. A node that opens no object answers
// [executordomain.ErrNoObjects] for one kept in an object, with its keyring's
// own error where that is why.
func (m SeatHarnessMemory) OpenHarnessFile(ctx context.Context, f executordomain.HarnessFile) (string, error) {
	switch {
	case f.Inline:
		return f.Content, nil
	case m.storeErr != nil:
		return "", fmt.Errorf("%w: %w", executordomain.ErrNoObjects, m.storeErr)
	case m.store == nil:
		return "", executordomain.ErrNoObjects
	}
	return m.store.OpenHarnessFile(ctx, f)
}

// ExecutorSessions is the store a session's sealed bytes stream into and out
// of: the fleet's object store, sealed under the Tier A keyring's stream
// format. Nil on a node with no object store, which captures and restores no
// session; an error where the keyring cannot seal a stream (a key id no header
// can name), the operator's to fix.
//
// THE TIER A KEYRING, so one rotation covers it, the secret store and the
// state-log signatures. A session sealed under a dropped key reads as
// executordomain.ErrUnreadable; GET /secrets' census of sessions by key
// (`executor_values`) is what an operator waits out before dropping one.
func (e *Engine) ExecutorSessions() (*executordomain.SessionStore, error) {
	objects := e.Objects()
	if objects == nil || e.boot == nil {
		return nil, nil
	}
	ring, err := e.boot.Secrets.Keyring()
	if err != nil {
		return nil, fmt.Errorf("engine: executor sessions: %w", err)
	}
	sealer, err := secrets.NewStreamSealer(ring)
	if err != nil {
		return nil, fmt.Errorf("engine: executor sessions: %w", err)
	}
	return executordomain.NewSessionStore(objects, sealer)
}

// executorRetention is how long a seat's executor session is kept after its
// row was last touched, asked at every reaper pass: the
// `turn_engine.conversation_session.retention_days` of the fleet's activated
// revision, read on a node that runs it ([Engine.servedFleetRevision]), or why
// this node cannot know it.
//
// THE FLEET'S REVISION, NEVER THIS NODE'S OWN, for [Engine.assistantRetention]'s
// reason: a retention delete is a record every data node applies. An unknown
// term deletes nothing of this source ([trashreap.Termed]).
func (e *Engine) executorRetention(ctx context.Context) (time.Duration, error) {
	company, err := e.servedFleetRevision(ctx)
	if err != nil {
		return 0, err
	}
	return executorRetentionOf(company), nil
}

// executorRetentionOf is the retention a company's document states, the
// block's default where it states none.
//
// UNSET IS THE DEFAULT, NEVER A TERM OF NOTHING: a document decodes onto the
// defaults and validation refuses fewer than one day, so only a block built in
// code holds zero, and read as it stands it would age out every session at once.
func executorRetentionOf(c *Company) time.Duration {
	days := config.DefaultConversationSession().RetentionDays
	if c.Config != nil && c.Config.TurnEngine.ConversationSession.RetentionDays > 0 {
		days = c.Config.TurnEngine.ConversationSession.RetentionDays
	}
	return time.Duration(days) * 24 * time.Hour
}

// seatRetirement is the author of every removed seat's delete: the
// maintenance duty the mailbox retirement runs under.
var seatRetirement = iam.Actor{Name: maintenanceDutyName, Kind: iam.ActorSystem}

// The reaper's ids for what the executor source nominates beside a turn past
// its retention ([expiryItem]): a turn whose end was lost, a removed seat's
// removal past the retention, and a sealed box past the age a box is continued
// in ([sealedItem]). A seat's handle never begins with either, since
// a handle holds no colon (iam.ValidSeatHandle).
const (
	lostItem    = "lost:"
	removalItem = "removal:"
	boxItem     = "box:"
)

// executorTrash is the executor sessions' retention as the trash reaper
// reaches it: every turn whose row (or its tombstone, once absorbed) was last
// touched before the term, never one whose run is live; every removed seat's
// removal past the term; first, every turn whose end was lost; and then every
// sealed box past the age a box is continued in (sandbox.KeptBoxMaxAge), which
// no next turn restores. The reaper's
// fleet lease, report and derived operation ids decide it, as every domain's trash.
//
// ONE SOURCE FOR ALL THREE, so a pass that cannot read this source's term (a
// node not serving the fleet's revision) ends no lost turn either.
type executorTrash struct {
	reader executorRows
	writer executorDeletes
	term   func(context.Context) (time.Duration, error)

	// live answers the turns whose runs the fleet's run records still
	// hold ([liveTurns]), and now is the clock a lost end is judged on.
	live func(context.Context) (map[string]bool, error)
	now  func() time.Time

	// logClock is the executor log's clock, which a sealed box's age is
	// judged on ([executorTrash.agedArchives]).
	logClock logClock
}

// executorRows is the slice of the executor's reader the source reads.
type executorRows interface {
	Expired(ctx context.Context, cutoff time.Time, limit int) ([]executordomain.Expiry, error)
	Unended(ctx context.Context, before time.Time, limit int) ([]executordomain.Expiry, error)
	AgedBoxArchives(ctx context.Context, cutoff time.Time, limit int) ([]executorkeep.BoxArchiveRow, error)
}

// executorDeletes is the slice of the executor's writer it writes through.
type executorDeletes interface {
	DeleteExpired(ctx context.Context, c executordomain.Call, handle, conversationKey,
		turn string, cutoff time.Time) (statelog.Result, error)
	ExpireRemoval(ctx context.Context, c executordomain.Call, handle string,
		cutoff time.Time) (statelog.Result, error)
	EndLost(ctx context.Context, c executordomain.Call, handle, conversationKey, turn string,
		before time.Time) (statelog.Result, error)
	ReleaseBoxArchive(ctx context.Context, c executordomain.Call, handle, conversationKey, turn, holder string,
		object objstore.Key, reason executorkeep.BoxRelease) (statelog.Result, error)
}

var _ trashreap.Termed = executorTrash{}

func (executorTrash) Name() string { return executordomain.Domain{}.Name() }

// Term is the session's retention, asked at every pass, or why this node
// cannot know it.
func (x executorTrash) Term(ctx context.Context) (time.Duration, error) { return x.term(ctx) }

// TrashedBefore nominates, at most limit of them, the turns whose end was lost
// first (each holds its session against the seat's budget until ended), then
// the sealed boxes past their age, oldest first, then what is past the
// retention, longest untouched first: turns and removed seats' removals. It
// leaves out every turn whose run is live.
//
// A RUN THE FLEET STILL HOLDS IS NEVER ENDED OR AGED OUT: a turn parked on a
// person's answer past the retention resumes from the session its row names. A
// pass that cannot read the run records nominates nothing: unknown is never
// "nothing is running".
func (x executorTrash) TrashedBefore(ctx context.Context, cutoff time.Time,
	limit int) ([]string, error) {

	live, err := x.live(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the fleet's live runs, without which no session "+
			"is aged out: %w", err)
	}
	// ASKED FOR AS MANY MORE AS THERE ARE LIVE RUNS, so a page the live
	// turns fill still holds limit of the rest.
	lost, err := x.reader.Unended(ctx, x.now().Add(-executordomain.LostAfter), limit+len(live))
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, limit)
	for _, e := range lost {
		if len(out) == limit {
			return out, nil
		}
		if !live[e.Turn] {
			out = append(out, lostItem+expiryItem(e))
		}
	}
	if len(out) == limit {
		return out, nil
	}
	aged, err := x.agedArchives(ctx, limit-len(out))
	if err != nil {
		return nil, err
	}
	for _, row := range aged {
		out = append(out, sealedItem(row))
	}
	if len(out) == limit {
		return out, nil
	}
	expired, err := x.reader.Expired(ctx, cutoff, limit-len(out)+len(live))
	if err != nil {
		return nil, err
	}
	for _, e := range expired {
		if len(out) == limit {
			break
		}
		switch {
		case e.Seat():
			out = append(out, removalItem+e.Handle)
		case !live[e.Turn]:
			out = append(out, expiryItem(e))
		}
	}
	return out, nil
}

// agedArchives is at most limit sealed boxes the log named [sandbox.KeptBoxMaxAge]
// before its clock reads now, read ONCE per pass: never this node's clock,
// which running ahead would release a box a next turn may still restore
// ([executordomain.Reader.AgedBoxArchives]). Never early, and late by at most
// the box's seal less its launch: an overhang no restore takes, since a box
// is continued only until KeptBoxMaxAge from its launch. A clock it cannot
// read nominates none and says so; no other clock stands in, and the rest of
// the pass goes on.
func (x executorTrash) agedArchives(ctx context.Context, limit int) ([]executorkeep.BoxArchiveRow, error) {
	if x.logClock == nil {
		log.WarnContext(ctx, "executor_box_archives_unaged", "detail", "no executor log clock, "+
			"so no sealed box's age is judged")
		return nil, nil
	}
	now, err := readLog(ctx, x.logClock)
	if err == nil && !now.Read() {
		err = errors.New("it read no instant")
	}
	if err != nil {
		log.WarnContext(ctx, "executor_box_archives_unaged", "error", err.Error(), "detail",
			"the executor log's clock was not read, so no sealed box's age is judged this pass")
		return nil, nil
	}
	return x.reader.AgedBoxArchives(ctx, now.At().Add(-sandbox.KeptBoxMaxAge), limit)
}

// PurgeTrashed ends one lost turn, forgets one removed seat's removal, or
// deletes one turn past its retention, as the reaper, under the operation the
// reaper derived from its slot and the item.
func (x executorTrash) PurgeTrashed(ctx context.Context, id string, cutoff time.Time,
	opID string) error {

	call := executordomain.Call{By: reaperActor, OpID: opID}
	if handle, ok := strings.CutPrefix(id, removalItem); ok {
		res, err := x.writer.ExpireRemoval(ctx, call, handle, cutoff)
		return reapAnswer(res, err, executordomain.ErrNotDue)
	}
	if rest, ok := strings.CutPrefix(id, boxItem); ok {
		row, parsed := parseSealedItem(rest)
		if !parsed {
			return fmt.Errorf("%w: the reaper listed %q, which names no sealed box", trashreap.ErrNotEligible, id)
		}
		res, err := x.writer.ReleaseBoxArchive(ctx, call, row.Handle, row.ConversationKey, row.Turn, row.TakenBy,
			row.Object.Key, executorkeep.BoxReleaseAged)
		return reapAnswer(res, err)
	}
	if rest, ok := strings.CutPrefix(id, lostItem); ok {
		handle, turn, conversationKey, parsed := parseExpiryItem(rest)
		if !parsed {
			return fmt.Errorf("%w: the reaper listed %q, which names no seat's turn",
				trashreap.ErrNotEligible, id)
		}
		res, err := x.writer.EndLost(ctx, call, handle, conversationKey, turn,
			x.now().Add(-executordomain.LostAfter))
		return reapAnswer(res, err, executordomain.ErrNotDue, executordomain.ErrTurnEnded,
			executordomain.ErrNotFound)
	}
	handle, turn, conversationKey, ok := parseExpiryItem(id)
	if !ok {
		return fmt.Errorf("%w: the reaper listed %q, which names no seat's turn",
			trashreap.ErrNotEligible, id)
	}
	res, err := x.writer.DeleteExpired(ctx, call, handle, conversationKey, turn, cutoff)
	return reapAnswer(res, err, executordomain.ErrNotDue, executordomain.ErrNotFound)
}

// expiryItem is the reaper's id for one turn: the seat, the turn and the
// conversation's key, in that order, a slash apart. A handle and a turn id hold
// no slash; the key, which may, is last and taken whole.
func expiryItem(e executordomain.Expiry) string {
	return e.Handle + "/" + e.Turn + "/" + e.ConversationKey
}

// sealedItem is the reaper's id for one sealed box: [boxItem], then its seat,
// its turn, its object, the turn holding it and its conversation's key, a slash
// apart, the key last and taken whole: the release takes the row off only while
// it names that object and is held so.
func sealedItem(row executorkeep.BoxArchiveRow) string {
	return boxItem + row.Handle + "/" + row.Turn + "/" + row.Object.Key.String() + "/" + row.TakenBy + "/" +
		row.ConversationKey
}

// parseSealedItem is [sealedItem]'s inverse, past its prefix.
func parseSealedItem(id string) (row executorkeep.BoxArchiveRow, ok bool) {
	parts := strings.SplitN(id, "/", 5)
	if len(parts) != 5 || parts[0] == "" || parts[1] == "" {
		return executorkeep.BoxArchiveRow{}, false
	}
	key, err := objstore.ParseKey(parts[2])
	if err != nil {
		return executorkeep.BoxArchiveRow{}, false
	}
	return executorkeep.BoxArchiveRow{Handle: parts[0], Turn: parts[1], Object: objstore.Object{Key: key},
		TakenBy: parts[3], ConversationKey: parts[4]}, true
}

// parseExpiryItem is [expiryItem]'s inverse.
func parseExpiryItem(id string) (handle, turn, conversationKey string, ok bool) {
	parts := strings.SplitN(id, "/", 3)
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[2], true
}

// executorSource is the executor sessions' source for the trash reaper on this
// node, false where this node writes nothing: a mode that publishes nothing, a
// core runtime without the executor's sides, or a node with no fleet store to
// read the live runs from.
func (e *Engine) executorSource() (executorTrash, bool) {
	c := e.core.Load()
	if c == nil || !e.mode.Publishes() || c.executorReader == nil ||
		c.executorWriter == nil || e.backends == nil || e.backends.Fleet == nil {
		return executorTrash{}, false
	}
	return executorTrash{reader: c.executorReader, writer: c.executorWriter,
		term: e.executorRetention, live: liveTurns(e.backends.Fleet),
		now: func() time.Time { return time.Now().UTC() }, logClock: c.executorClock}, true
}

// liveTurns reads every turn the fleet's run records hold, off their standing
// ([coord.SandboxRuns.SandboxRunStandings]): a record's key is its turn id, so
// no record need cross a leaf's link whole for it.
//
// EVERY RECORD IS A LIVE TURN, WHATEVER IT HOLDS OR STATES: a run's record is
// deleted once its ending is decided (sandbox's Finish), so one still there is
// unfinished, even of a status this build does not know, bytes it cannot
// decode or no standing. The sandbox's listings skip the first two, so read
// through them the retention would age out the session of a run a newer
// build parked on a person's answer.
func liveTurns(runs interface {
	SandboxRunStandings(ctx context.Context) ([]coord.StoodRun, error)
}) func(context.Context) (map[string]bool, error) {
	return func(ctx context.Context) (map[string]bool, error) {
		stood, err := runs.SandboxRunStandings(ctx)
		if err != nil {
			return nil, err
		}
		out := make(map[string]bool, len(stood))
		for _, run := range stood {
			out[run.TurnID] = true
		}
		return out, nil
	}
}

// executorRemovalResolve is how long a seat's removal waits for this node to
// apply it before it answers `pending`.
//
// A SECOND, against the publisher's five: the retirement needs the removal
// durable in the log, which every node applies in order, not this node's copy
// current, and it waits out of a lease-bounded budget (maintenance's
// mailboxRetireBudget).
const executorRemovalResolve = time.Second

// retireSeatSessions removes a retired seat's executor sessions for the mailbox
// retirement ([maintenance.SeatSessionRetirer]), under an operation derived
// from the instant it was marked at ([executordomain.SeatDeleteOpID]).
//
// BY THE SEAT'S ID: a record with no handle matches every handle holding
// sessions against the seat's id under the running organisation (ADR-0013),
// at `linearizable` so unapplied rows are not missed; a handle the running
// company still gives an agent seat is kept (renamed, it is another seat's).
// UNKNOWN IS AN ERROR (revision or list unread), undone and retried; a REFUSED
// or unknown removal is logged, left to the conversation retention, lest the
// mailbox be held while the log is unhealthy. Always published, so a lagging
// node removes what the log holds ([executordomain.Writer.DeleteSeat]).
func (e *Engine) retireSeatSessions(ctx context.Context, seat uuid.UUID, handle string,
	retiring time.Time) error {

	c := e.core.Load()
	if c == nil || c.executorReader == nil || c.executorWriter == nil {
		return fmt.Errorf("engine: this node runs no executor log, so it cannot remove "+
			"retired seat %s's sessions", seat)
	}
	company, err := e.servedFleetRevision(ctx)
	if err != nil {
		return fmt.Errorf("engine: retired seat %s's sessions are kept until this node "+
			"applies the revision the fleet runs: %w", seat, err)
	}
	// WHAT WAITS TO BE APPLIED GOES FIRST, and a seat only that names is found by
	// it: applied after the removal it would be refused
	// ([executordomain.ErrSeatRemoved]), and nothing else of the seat is left to
	// drain it.
	held := seatsHeld{log: c.executorReader}
	if writes, ok := harnessMemoryOf(e).(harnessMemoryWrites); ok && writes.pending != nil {
		held.waiting = writes.pending
	}
	return removeSeatSessions(ctx, held, seatRemoval{log: c.executorWriter, waiting: held.waiting},
		company.Org.Name, company.Seats(), seat, handle, retiring)
}

// seatsHeld is every seat the executor log or the harness memory that waits
// holds something of; waiting is nil on a node that holds none.
type seatsHeld struct {
	log     seatLister
	waiting *harnessPending
}

func (s seatsHeld) Handles(ctx context.Context, fresh statelog.Freshness) ([]string, error) {
	held, err := s.log.Handles(ctx, fresh)
	if err != nil || s.waiting == nil {
		return held, err
	}
	listing, err := s.waiting.store.ListHarnessPending(ctx, "")
	if err != nil {
		return nil, fmt.Errorf("engine: list the seats whose harness memory waits: %w", err)
	}
	add := func(handle string) {
		if handle != "" && !slices.Contains(held, handle) {
			held = append(held, handle)
		}
	}
	for _, h := range listing.Heads {
		add(h.ID.Handle)
	}
	for _, u := range listing.Unread {
		add(u.ID.Handle)
	}
	return held, nil
}

// seatRemoval removes a seat's rows from the executor log once what waits of
// its harness memory is gone. A waiting capture that could not be removed is
// logged and never holds the seat's removal: the log refuses it after that, and
// the next sweep ends it so.
type seatRemoval struct {
	log     seatRemover
	waiting *harnessPending
}

func (r seatRemoval) DeleteSeat(ctx context.Context, c executordomain.Call, handle string) (statelog.Result, error) {
	if r.waiting != nil {
		if err := r.waiting.discard(ctx, handle); err != nil {
			log.WarnContext(ctx, "harness_memory_waiting_not_removed", "seat", handle, "detail", err.Error())
		}
	}
	return r.log.DeleteSeat(ctx, c, handle)
}

// seatLister is the slice of the executor's reader a retirement reads.
type seatLister interface {
	Handles(ctx context.Context, fresh statelog.Freshness) ([]string, error)
}

// seatRemover is the slice of the executor's writer a retirement writes
// through.
type seatRemover interface {
	DeleteSeat(ctx context.Context, c executordomain.Call, handle string) (statelog.Result, error)
}

// removeSeatSessions is [Engine.retireSeatSessions] once the fleet's revision
// is read: orgName is its organisation's name and seats its agent seats.
func removeSeatSessions(ctx context.Context, lister seatLister, remover seatRemover,
	orgName string, seats []placement.Seat, seat uuid.UUID, handle string,
	retiring time.Time) error {

	handles, err := seatHandles(ctx, lister, orgName, seats, seat, handle)
	if err != nil {
		return err
	}
	removal := statelog.WithResolveBudget(ctx, executorRemovalResolve)
	for _, h := range handles {
		res, removeErr := remover.DeleteSeat(removal, executordomain.Call{
			By: seatRetirement, OpID: executordomain.SeatDeleteOpID(retiring, h),
		}, h)
		if ctxErr := ctx.Err(); ctxErr != nil {
			// THE BUDGET IS SPENT, and nothing after this can land either:
			// the retirement is undone and resumed whole.
			return fmt.Errorf("engine: remove retired seat %s's sessions: %w", h, ctxErr)
		}
		switch {
		case removeErr != nil:
			log.WarnContext(ctx, "executor_seat_sessions_left", "handle", h,
				"seat", seat.String(), "error", removeErr.Error(),
				"detail", "the executor log did not take the removal of a retired seat's "+
					"sessions, so the retirement goes on without it: the company's "+
					"conversation retention removes them, at most "+
					"turn_engine.conversation_session.retention_days after each was last "+
					"touched; the log's own alarms name what kept it from taking the write")
		case res.Outcome == statelog.OutcomeUnknown:
			log.WarnContext(ctx, "executor_seat_sessions_left", "handle", h,
				"seat", seat.String(), "op_id", res.OpID,
				"detail", "whether the removal of a retired seat's sessions landed is "+
					"unknown, so the retirement goes on without knowing: if it did not, the "+
					"company's conversation retention removes them")
		}
	}
	return nil
}

// seatHandles is the handles whose rows a retired seat's removal takes
// ([retiredHandles]): of the record's own where it has one, and otherwise of
// every handle holding sessions.
func seatHandles(ctx context.Context, lister seatLister, orgName string,
	seats []placement.Seat, seat uuid.UUID, handle string) ([]string, error) {

	of := []string{handle}
	if handle == "" {
		var err error
		if of, err = lister.Handles(ctx, statelog.Freshness{Level: statelog.ReadLinearizable}); err != nil {
			return nil, fmt.Errorf("engine: list the seats holding executor sessions, "+
				"to find retired seat %s's: %w", seat, err)
		}
	}
	return retiredHandles(of, orgName, seats, seat, handle), nil
}

// retiredHandles is which of the handles given a retired seat had: the one its
// record names, and where it names none every one whose agent id under the
// running organisation is the seat's. A handle the company still gives an agent
// is left out: the ids change with the company's name, and its agents have not.
func retiredHandles(of []string, orgName string, seats []placement.Seat, seat uuid.UUID, handle string) []string {
	return slices.DeleteFunc(slices.Clone(of), func(h string) bool {
		its := h == handle
		if handle == "" {
			id, ok := org.DeriveAgentID(orgName, h)
			its = ok && id == seat
		}
		return !its || slices.ContainsFunc(seats, func(s placement.Seat) bool { return s.Handle == h })
	})
}
