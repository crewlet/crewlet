// Package livestate is the dashboard's in-memory projection of what every seat
// is doing right now.
//
// It consumes the engine event stream — the same feed the WebSocket fan-out
// reads — and maintains, per seat: the seat's live state, the TURNS it is on
// and the stage of each (context, a phase, or parked on its executor), the
// last turn it ended, its current phase and iteration, its live token meter,
// and each turn's IN-FLIGHT LLM call. A seat runs up to its
// sandbox.max_concurrent_runs turns at once, so nothing here reads one turn's
// events against another's: each turn, and each turn's call, is moved by its
// own events alone. Beside the seats it keeps the executors in flight,
// reconciled against their durable record (sandbox.go). What a seat has SPENT
// is not held per seat: it is the per-agent row of the spend rollup, folded
// from the same records by internal/tokens, so the projection holds no second
// total that could disagree with its own rollup.
//
// KEYED BY THE SEAT'S AGENT ID, the `agent_id` every seat-level event carries
// and the one the roster row it is merged onto carries too — and the one the
// seat's lease, its runs and its meters are named by. It was the ROLE NAME,
// which is prose: two seats may share one, so two "Engineer"s shared one
// overlay and each rendered whatever the other was last doing. The id is
// derived from the seat's handle (ADR-0013), so it is unique.
//
// It solves two problems, and both are worth stating because they are why this
// exists at all rather than the dashboard querying the store.
//
// REFRESH SURVIVAL. agent_turn_progress events are stream-only — the event
// store drops them — so the durable record of a turn appears only once its
// phase completes. A dashboard that rebuilt agent history from the store on
// every reconnect would lose any call mid-flight the moment someone hit
// refresh. Holding the call here and shipping it in the snapshot every client
// gets on connect is what makes the live row survive that.
//
// NO PER-READ DATABASE SCAN. Re-deriving seat state from a thirty-day event
// scan on every /agents request, every snapshot and every WebSocket connect
// does not scale. Here it is maintained incrementally and read in O(1).
//
// ORDERING. Every event reaches this projection in the engine stream's order,
// through one ordered consumer (internal/observe's Projector), so events apply
// in ARRIVAL ORDER: an entity's later event supersedes its earlier one. No guard
// compares the events' timestamps, which are their publishers' clocks, and one
// entity's events can come from two nodes (a parked turn resumes on the seat's
// next holder). A SEED fills only what no live event has set. A turn's END and
// a phase's FINISH are marks no straggler gets past, cleared only by that same
// turn's or phase's own start. A GAP in the feed ([LiveState.FeedGap]) drops
// the other live marks, so the re-seed it asks for wins for whatever the gap
// hid (FEED GAP, below). A REPEAT of an event is collapsed by the broker
// inside its window and is a no-op by its entity's key past it. A turn's step
// stamped with a seat lease epoch below the newest the seat has shown is a
// superseded holder's, and moves nothing (turn.go).
// The in-flight call is gated on round progression within a call.
//
// LAUNCHES. A turn can launch its executor more than once (a resumed segment
// launches again), and the sandbox retries an owed ending until it lands, so a
// run's ending can arrive again at any age, past its end mark's horizon. An
// ending moves only the launch it names: it takes a run off the panel only if
// the panel holds that launch, and a failure ends or fails its turn only from
// the launch the turn is on — the run the panel holds for the turn, or held
// until its job's end, or, there being none, any launch of a turn not seen
// resumed (its launch was not seen: the API came up mid-run) and none of a
// resumed segment, which has launched nothing the panel saw. A job's end does
// not end its run, which can still be lost or stopped until its turn resumes:
// that is no repeat of the job's end. So an ending of a launch the turn has left
// is inert at any age. A parked turn whose failure is not read so (its
// launch's announcement lost, the publish being best effort, or its run taken
// off the panel by a reconcile before the failure arrived) ends on the turn
// list's next read ([LiveState.ReconcileTurns]).
//
// FEED GAP: what each entity live at a gap shows after it. Each is read again
// from its source, the way a boot reads it, unless an event after the gap
// marked it first:
//   - a pause, from the coordination record, which a pause or resume writes
//     before announcing it, so the record is never behind the stream;
//   - the executor panel, from the run record ([LiveState.ReconcileExecutors]);
//   - a held turn, from the turn list: one it reads as ended leaves the seat,
//     one it reads as parked is drawn parked, and one it reads neither way
//     keeps what the stream drew. The list cannot tell a turn resumed and
//     running from one parked (its newest completion is the suspension either
//     way), so a resumed turn is drawn parked until its next event marks it
//     again, within one model request or tool call: its phase publishes a
//     progress frame as each request is read and before and after each tool
//     call. The list holds an end or a park once its publisher wrote it: a
//     data node inline with the publish, a node without data on its next
//     custody batch (a second). One published inside that window before the
//     read is read as neither, and the turn keeps what the stream drew until
//     the turn list's next read, every [ReconcileInterval]
//     ([LiveState.ReconcileTurns]), which ends it;
//   - a turn's end stays marked: an end is final, and a list behind the stream
//     would draw the ended turn parked again;
//   - a seat's last turn, from the newest turn the list holds ended whose end
//     the stream never delivered, read before any turn whose end it did; one
//     the list holds no row for at all, its start included, is the one case an
//     older end replaces it, until the seat's next turn ends.
//
// CONCURRENCY. A projection like this is often written lock-free on the
// grounds that a single-threaded scheduler makes every mutation atomic. That
// reasoning does not hold here: the stream feeds this from its own goroutine
// while HTTP handlers and WebSocket sends read it, so every method takes the
// mutex. The lock is not
// a precaution, it is the thing that makes the projection safe to read at all.
//
// THE SEATS' POSTURE. The tracker reads an item in progress's flow against the
// same facts (ADR-0162): what each seat's turn and runs are on and why it
// cannot take a turn, by the one ranking its own state is read by. The engine
// reads it on every tracker read of a node that serves the API (posture.go).
package livestate

import (
	"cmp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
)

const (
	// EventFeedLimit is how many persisted-category events the projection
	// retains for the activity feed — and the number a snapshot ships.
	//
	// ONE number: the ring, the startup seed's read and the snapshot all
	// derive from it. They used to be three (400 retained, 150 sent, 250 kept
	// client-side), so a tab streamed its feed up to 250 rows and then a
	// refresh visibly snapped it back to 150, while 250 of the server's
	// rows could never be delivered at all. The dashboard's own copy is
	// `MAX_EVENTS` in `contract/wire.ts`, held to this one by
	// TestTheDashboardKeepsTheFeedTheEngineKeeps.
	EventFeedLimit = 400

	// dedupeLimit caps each set of end marks (ended turns, finished phase
	// invocations), whose keys are rows of no structure here, so nothing
	// else bounds them. A mark must outlive the stragglers of its entity: a
	// superseded holder's late round. 8000 holds hours of a busy company's
	// phases in a few hundred kilobytes. Ended runs are held by time
	// instead ([endedRunHorizon]).
	dedupeLimit = 8000

	// LiveSpendWindow is what the in-memory rollup covers. Deliberately
	// shorter than the store's token window: "live" means what is
	// happening now, and the rollup is re-aggregated from its records each
	// time it is pushed, so its cost is set by how many records the window
	// holds. Any wider window the Tokens view offers is a store query.
	LiveSpendWindow = 24 * time.Hour

	// SpendRecordLimit is a memory and latency backstop on retained spend
	// records; the window above is the real bound. Truncation drops the OLDEST
	// (unparseable stamps first), so a rollup covers slightly less than a day
	// rather than totalling wrong. THE WHOLE COMPANY'S, per projection: every
	// node is fed by a fleet-wide broadcast.
	//
	// 24 000 is about 2 600 turns a company-day at nine records a turn (three
	// spend, six auxiliary: types.AuxiliarySpend). A record is several hundred
	// bytes, so under 20 MB; the five-second fold measured 12 ms on one core at
	// the cap, outside the lock (see holdSpend). The seed pages the window by
	// eventfan.PhaseTokenPage, so the transport does not bound it. Exported
	// because the seed reads no more than this: the rest would be dropped.
	SpendRecordLimit = 24_000
)

// stateEvents are the events the seat's state machine below reads.
//
// agent_turn_progress is ABSENT: Apply returns on its own branch before
// applyState. agent_turn_completed ENDS THE WORK; turn_completed, the record
// published after it, only moves the last turn's end to its own instant
// ([LiveState.extendLastTurn]).
//
// auxiliary_spend is ABSENT: a spend record published after the turn ended
// would reopen the turn it names.
// executor_collected is PRESENT although also a spend record: it is the seat's
// own work, saying it worked and, for a failed launch, why. It moves no stage
// of the turn ([LiveState.applyTurnEvent]).
var stateEvents = map[string]struct{}{
	"agent_spawned":         {},
	"agent_terminated":      {},
	"agent_phase_started":   {},
	"agent_phase_completed": {},
	launchType:              {},
	"agent_turn_completed":  {},
	"turn_completed":        {},
	"llm_unavailable":       {},
	"turn.guard_breach":     {},
	"budget_exhausted":      {},
}

// failureEvents are the engine-detected failures that end a seat's work and
// are HELD on it until it works again: the seat's frozen call and its
// `last_error` outlive the turn's own completion. None of them stops the seat.
// A chain that ran out (`llm_unavailable`) is a failed turn, since nothing
// says the failure lasts; the stop for a limit that does is the provider
// park's (provider.go). The budget's stop is read from the meters, which say
// when it lifts, and a breached guard is a failed turn.
var failureEvents = map[string]struct{}{
	"llm_unavailable":   {},
	"turn.guard_breach": {},
	"budget_exhausted":  {},
}

// executorEvents feed the running-executors panel: started → tracked;
// clarification → awaiting a person; answered → waiting on nobody; completed,
// failed or stopped → dropped.
var executorEvents = map[string]struct{}{
	"executor_launched": {},
	"executor_asked":    {},
	"executor_answered": {},
	"executor_finished": {},
	"executor_failed":   {},
	"executor_stopped":  {},

	"executor_passes_over": {},
}

// agentLive is the incrementally-maintained state of one seat.
type agentLive struct {
	// agentID is the seat's derived agent id, and the key it is held
	// under — see the package doc.
	agentID string

	currentPhase     string
	currentIteration int

	// failure is the engine-detected failure event HELD on the seat — see
	// [failureEvents] — and empty once it works again.
	failure string

	// terminated is whether the seat's instance on the publishing node
	// ended and nothing has run on it since. It says nothing about whether
	// the seat is placed — placement is the lease table's to say — only
	// that a spawn after it is a NEW instance, whose state is not the old
	// one's.
	terminated bool

	lastError *ErrorInfo

	// calls are the seat's calls in flight keyed by turn id, one per turn
	// since a turn runs one phase at a time. liveCallSeq is the projection
	// sequence at which any of them last changed — set, folded, frozen or
	// cleared — carried on the overlay so a tab can order the live_calls
	// slot across keys and across a clear. See [Overlay.LiveCallSeq].
	calls       map[string]*LiveCall
	liveCallSeq int
	budget      *BudgetMeter

	// phaseTurn is the turn currentPhase was set by, so another turn's end
	// leaves it.
	phaseTurn string

	// turns are the turns the seat is on, keyed by turn id. See turn.go.
	turns map[string]*heldTurn

	// lastTurn is the newest turn the seat ended, and lastTurnLive whether
	// a live event set it since the last feed gap, which a seed defers to.
	lastTurn     *LastTurn
	lastTurnLive bool

	// paused is the seat's pause, nil when it has none, and pauseLive
	// whether a live event set it since the last feed gap. See pause.go.
	paused    *Paused
	pauseLive bool

	// epoch is the newest seat lease epoch the seat's steps and spawns have
	// named: a step below it is a superseded holder's ([agentLive.superseded]).
	// Kept through a feed gap, since epochs only rise.
	epoch int64

	// providerLimit is the seat's models at their usage limit, nil when they
	// are not. See provider.go.
	providerLimit *ProviderLimit

	// waiting is what waits in the seat's inbox, as the node holding it
	// last reported, and waitingFrom that reporter: only its own later
	// report, or its silence, clears it. See waiting.go.
	waiting     *Waiting
	waitingFrom string
}

// overlay renders the seat's own fields. Its state is the projection's to
// compute — it reads the runs, the placement and the company's budget as well
// as the seat — so [LiveState.overlayOf] adds it.
func (a *agentLive) overlay() Overlay {
	return Overlay{
		CurrentPhase:     optional(a.currentPhase),
		CurrentIteration: a.currentIteration,
		LiveCalls:        a.callList(),
		LiveCallSeq:      a.liveCallSeq,
		LastError:        a.lastError.clone(),
		Budget:           a.budget.clone(),
		Turns:            a.turnList(),
		LastTurn:         a.lastTurn.clone(),
		Paused:           a.paused.clone(),
		ProviderLimit:    a.providerLimit.clone(),
		Waiting:          a.waiting.clone(),
	}
}

// working records that the seat did real work: whatever failure was held on it
// is history, and an instance that did work is not a terminated one.
func (a *agentLive) working() {
	a.failure = ""
	a.terminated = false
}

// optional renders "" as JSON null, which is what the dashboard reads as "no
// current task" rather than as an empty-named one.
func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// LiveState is a mirror of every seat's current state.
type LiveState struct {
	mu sync.Mutex

	agents map[string]*agentLive

	// executors are in-flight detached jobs, keyed by kick-off turn id.
	executors map[string]*heldExecutor

	// endings are the runs that are over and not closed yet, by turn id, as the last
	// reconcile read them, endingsFound the instant of the first read that found each,
	// and endingsLeft when the end of one was announced since (ending.go).
	endings      map[string]ExecutorRecord
	endingsFound map[string]time.Time
	endingsLeft  map[string]time.Time

	// endedRuns holds each run the events ended, by its turn and launch
	// ([runKey]) and by its ending ([endingKey]), for [endedRunHorizon]: a
	// reconcile that read the durable record before it caught up does not put
	// that launch back, and a repeat of the ending is a no-op. Kept across a
	// feed gap: no event reopens a launch that ended.
	endedRuns *expiringSet

	// endedTurns holds each turn that ENDED, so a straggler of it — a
	// superseded holder's late round or phase — cannot put it back on its
	// seat. Only the turn's own start clears it; a feed gap does not. The
	// count cap ([dedupeLimit]) suffices: a superseded holder's straggler is
	// refused by its seat epoch whatever the mark, and a turn an evicted mark
	// let back is ended again by its record's end at the turn list's next
	// read ([LiveState.ReconcileTurns]), within one [ReconcileInterval].
	endedTurns *boundedSet

	// feed is a chronological ring of persisted-category events.
	feed      []FeedRow
	feedLimit int

	// feedIDs indexes the ids the ring holds, so an event is listed ONCE
	// however it arrived: off the stream, out of the store at startup, or
	// both, in either order. Exact rather than bounded like the sets below,
	// because it tracks the ring and shrinks with it: see trimFeed.
	feedIDs map[string]struct{}

	// spendIDs indexes the ids the live window holds, so a phase is counted
	// ONCE however it arrived: off the stream, out of the store at startup,
	// or both, in either order.
	//
	// EXACT rather than bounded like finishedCalls below, because it tracks
	// s.spend and s.undatedSpend and shrinks with them (see dropSpend), as
	// feedIDs does. A bounded set evicted the live stream's ids first, so a
	// full seed dropped them before reaching the store's copies of those
	// phases and counted each twice.
	spendIDs map[string]struct{}

	// spendRetired holds the id of each record that left the window (the
	// count cap's oldest, or one stamped ahead and aged from its arrival)
	// until its own stamp ages out, when a repeat of it is refused by age
	// alone: a producer retry, the same sealed event, counts once. See
	// [LiveState.retireSpend].
	spendRetired *expiringIDs

	// finishedCalls holds each phase invocation ([callKey]) that completed,
	// so a straggler round arriving after it cannot seed a live call for a
	// finished phase, an in-flight row nothing clears. Only the same
	// invocation's start clears it (a phase run again under the same
	// coordinates, see [CallVersions]), or a feed gap.
	finishedCalls *boundedSet

	// spend holds per-phase RECORDS rather than a folded rollup, so the
	// aggregation has exactly one implementation instead of the three it
	// had — the endpoint's, a re-implementation in the browser, and
	// whatever a reconnect left behind.
	//
	// These are the DATED records, oldest first by the instant each is aged
	// from (ageingStamp) — the order they age out in, which makes an arrival
	// in that order an append and an expiry a prefix (see holdSpend).
	spend []spendEntry

	// undatedSpend are the records whose stamp did not parse, in the order
	// they arrived: they cannot be placed in the window's order or aged out
	// of it, and the count cap drops them first.
	undatedSpend []spendEntry

	// budget is the company's meter as the last report stated it, and NIL
	// UNTIL ONE HAS. Three facts, not two: before a report nobody has read
	// the counter, which is not the same as a report stating that nothing is
	// capped — and a zero value held here went out as the second, so for the
	// first seconds after every engine start a capped company was drawn as
	// having no budget and an operator was pointed at setting one.
	budget *OrgBudget

	// placement is which of the company's agent seats some node holds,
	// keyed by agent id, as the last read of the seat leases found it —
	// nil until one lands. See [LiveState.SetPlacement].
	placement map[string]bool

	// pausesRead and runsRead say the pause record and the durable run
	// record have each been read once: until both have, a paused seat or
	// a run started before this process reads as absent. See posture.go.
	pausesRead, runsRead bool

	// reporters is every node incarnation whose inbox counts the projection
	// holds, with the seats it last listed and when it was last heard. See
	// waiting.go.
	reporters map[string]*waitingReporter

	// seededFrom is which nodes the startup seed read, nil until a seed
	// ran. See [LiveState.SeededFrom].
	seededFrom *eventfan.Coverage

	// versions is the last version a live call's heavy field was stamped
	// with ([CallVersions]): one sequence for the projection, so no version
	// is ever handed out twice.
	versions int

	// now is injectable so a test can pin the clock the spend window is
	// aged and labelled by, the sandbox reconcile reads and a budget's
	// windows are judged against. Nil takes the wall clock.
	now func() time.Time
}

// New builds an empty projection.
func New(opts ...Option) *LiveState {
	s := &LiveState{
		agents:        map[string]*agentLive{},
		executors:     map[string]*heldExecutor{},
		endingsLeft:   map[string]time.Time{},
		endedRuns:     newExpiringSet(endedRunHorizon(0)),
		endedTurns:    newBoundedSet(dedupeLimit),
		feedLimit:     EventFeedLimit,
		feedIDs:       map[string]struct{}{},
		spendIDs:      map[string]struct{}{},
		spendRetired:  newExpiringIDs(),
		finishedCalls: newBoundedSet(dedupeLimit),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Option configures a projection.
type Option func(*LiveState)

// WithFeedLimit overrides how many feed rows are retained.
func WithFeedLimit(n int) Option {
	return func(s *LiveState) {
		if n > 0 {
			s.feedLimit = n
		}
	}
}

// WithLeaseTTL is the fleet's seat lease TTL in force, which bounds how late
// a takeover announces a run's ending again ([endedRunHorizon]); zero or less
// keeps the shipped [seat.SeatLeaseTTL].
func WithLeaseTTL(ttl time.Duration) Option {
	return func(s *LiveState) { s.endedRuns = newExpiringSet(endedRunHorizon(ttl)) }
}

// WithClock pins the clock the spend window is aged and labelled by, the
// sandbox reconcile reads and a budget's windows are judged against.
func WithClock(now func() time.Time) Option {
	return func(s *LiveState) { s.now = now }
}

func (s *LiveState) clock() time.Time {
	if s.now == nil {
		return time.Now().UTC()
	}
	return s.now()
}

// --- read side ---------------------------------------------------------- //

// MergeAgents overlays live state onto each static config row, matched on the
// row's `agent_id`, the call in flight included: the handshake snapshot, which
// a tab opens a seat's live view from.
//
// EVERY SEAT ROW CARRIES A STATE, a seat the events never mentioned included:
// its placement, its runs and the company's budget are enough to say whether it
// is idle or stopped, and a row with none was drawn as offline, which, for a
// seat a peer node was serving, was simply false. A row with no `agent_id`
// names no seat this projection can state, and is returned as-is. Order
// follows the input.
func (s *LiveState) MergeAgents(static []map[string]any) []map[string]any {
	return s.merge(static, mergeOverlay)
}

// MergeRoster is [LiveState.MergeAgents] without each seat's call in flight:
// the roster as `GET /agents`, the agents dataset and the `seats` push read it,
// whose size is bounded by the number of seats ([mergeStatus] says why). A
// reader that wants a seat's call asks for it by its own question
// (`live_call{agent_id}`).
func (s *LiveState) MergeRoster(static []map[string]any) []map[string]any {
	return s.merge(static, mergeStatus)
}

// merge is the walk both reads share: a copy of each static row, with write
// applied to it under the seat's overlay.
func (s *LiveState) merge(static []map[string]any,
	write func(map[string]any, Overlay)) []map[string]any {

	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]map[string]any, 0, len(static))
	for _, row := range static {
		merged := make(map[string]any, len(row)+12)
		for k, v := range row {
			merged[k] = v
		}
		if id, _ := row["agent_id"].(string); id != "" {
			write(merged, s.overlayOf(id))
		}
		out = append(out, merged)
	}
	return out
}

// OverlayRows renders the live overlays for the named seats as the wire rows
// the `agents` push carries: a LIST, each row with its `agent_id` INSIDE it,
// because the client keys rows by it behind an `Array.isArray` guard: a map
// keyed by seat fails the guard and the push is DISCARDED silently.
//
// THE ID AND NOTHING ELSE THAT NAMES THE SEAT: the row merges over a roster row
// holding the handle and name as they are NOW; ones copied off the event would
// be a rename out of date. A seat with no live state is SKIPPED, not sent
// empty: the client merges these onto its rows, so a blank one would erase a
// seat that had not changed.
func (s *LiveState) OverlayRows(agentIDs []string) []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]map[string]any, 0, len(agentIDs))
	for _, id := range agentIDs {
		if s.agents[id] == nil {
			continue
		}
		row := map[string]any{"agent_id": id}
		mergeOverlay(row, s.overlayOf(id))
		out = append(out, row)
	}
	return out
}

// AgentOverlay returns the live overlay for the seat with this agent id, or
// nil.
func (s *LiveState) AgentOverlay(agentID string) *Overlay {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.agents[agentID] == nil {
		return nil
	}
	o := s.overlayOf(agentID)
	return &o
}

// overlayOf is one seat's whole overlay: its own fields and the state computed
// over them. A seat with no live entry has zero fields and a state all the same.
//
// Called under s.mu.
func (s *LiveState) overlayOf(agentID string) Overlay {
	agent := s.agents[agentID]
	var o Overlay
	if agent != nil {
		o = agent.overlay()
	}
	st := s.stateOf(agentID, agent)
	o.Activity = st.activity
	o.StoppedReason = st.stoppedReason()
	o.Ending = st.seatEnding()
	return o
}

// RecentEvents returns feed rows newest-first, capped at limit.
func (s *LiveState) RecentEvents(limit int) []FeedRow {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 || limit > len(s.feed) {
		limit = len(s.feed)
	}
	out := make([]FeedRow, 0, limit)
	for i := len(s.feed) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, s.feed[i])
	}
	return out
}

// Budget returns the org-wide meter as the last report stated it, or nil when
// no report has arrived — which the wire states as `null`, "nobody has read
// the counter yet", rather than an empty meter, which says "nothing is
// capped". A copy of the held value: a report REPLACES the windows list
// rather than editing it, so sharing the list with the copy is safe.
func (s *LiveState) Budget() *OrgBudget {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.budget == nil {
		return nil
	}
	held := *s.budget
	return &held
}

// --- write side --------------------------------------------------------- //

// Apply updates the projection from one serialized envelope, reporting what
// moved so the stream service can push the RESULT of applying it rather than
// the raw event. It stamps env.Failed, so an envelope goes to one Apply at a
// time: a caller sharing one across goroutines races on that write.
//
// The result is NAMED because the seat's state is compared after everything
// else has moved, in a deferred check that has to be able to add to it.
func (s *LiveState) Apply(env *Envelope) (change Change) {
	s.mu.Lock()
	defer s.mu.Unlock()

	payload := env.Payload
	if payload == nil {
		payload = map[string]any{}
	}

	// STAMPED HERE, so the frame the client is handed carries it and the
	// snapshot's own rows cannot disagree. It is the same derivation
	// recordEvent applies below, from the same function — the two used to be
	// one call and one omission, and the omission was the live half: a failed
	// turn arriving while somebody watched rendered exactly like a successful
	// one, then grew its failure mark on the next reload.
	//
	// A pointer receiver for the envelope, and that is the whole reason this
	// takes one: a value copy would be stamped and thrown away.
	env.Failed = types.Failed(env.Type, flag(payload, "failed"), false)

	// The live token meters. Stream-only: a report is a snapshot of a counter
	// that moves every round, so a copy replayed from history would show
	// figures the counter left behind long ago as the current ones.
	if env.Type == "budget_meters" {
		return s.applyBudget(payload)
	}
	// What waits in the seats' inboxes, as each holding node reads it.
	// Stream-only for the same reason: a report supersedes its reporter's
	// last. See waiting.go.
	if env.Type == "seat_inbox_waiting" {
		return s.applyWaiting(payload)
	}

	// A ROW'S WRITE, announced by the data node that wrote it: pushed for the
	// screens reading that row to ask for it again, and never a feed row.
	if env.Type == "event_recorded" {
		change.Recorded = true
		return change
	}

	// The in-flight call is stream-only: update it, but never let it into
	// the persisted-event buffer.
	if env.Type == "agent_turn_progress" {
		if id := s.applyProgress(*env, payload); id != "" {
			change.agentMoved(id)
		}
		return change
	}

	// AN ENDING ALREADY APPLIED is a repeat (the run's next holder announces it
	// again, past the broker's window) and a no-op by the run's key, whatever
	// the run's turn did since: no second feed row, no change. See
	// [endedRunHorizon] for how long the key is held.
	if s.repeatedEnding(*env, payload) {
		return change
	}

	// Everything else carrying a category is a persisted event, mirrored into
	// the activity buffer once by id.
	//
	// The push is owed whether or not the row was new: a row the startup seed
	// listed came out of the store without its payload, and the envelope is the
	// only frame carrying it. The client dedupes the feed row by id.
	//
	// EXCEPT A TYPE THE FEED DOES NOT CARRY ([events.KeptOutOfFeed]): accounting
	// rather than activity, so it neither takes a feed row nor goes out as an
	// `event` frame. The catalogue decides, here and in the startup seed alike,
	// so the two halves of the feed cannot disagree.
	if env.Category != "" && !events.KeptOutOfFeed(env.Type) {
		s.recordEvent(env)
		change.Events = true
	}

	// Detached sandbox lifecycle, then stop: these do not drive the seat
	// state machine below. A LOST run is the one exception that reaches a
	// seat: it settles the parked turn that was waiting for it.
	if _, ok := executorEvents[env.Type]; ok {
		if flag(payload, "unreached") {
			// GIVEN UP WITH ITS BOX OUT OF REACH ([types.ExecutorFinished.Unreached]),
			// which ends nothing: the job may be at work, and its record says
			// running. What ends it, or the next reconcile, takes the run off.
			return change
		}
		// A RUN MOVES ITS SEAT'S STATE: one that starts makes it working,
		// one that asks a question makes it need somebody, one that ends
		// returns it to whatever else is true of it.
		before := s.states()
		end := s.applySandbox(*env, payload)
		change.Executors = true
		if env.Type == "executor_failed" && s.endLostRun(*env, payload, end) {
			change.agentMoved(str(payload, "agent_id"))
		}
		s.noteMoved(before, &change)
		return change
	}

	// EVERY SPEND TYPE. Each goes on through the seat's guards below like
	// any event: a phase's record and a collected launch move the seat as
	// the seat's own work, and an auxiliary record moves nothing there — it
	// is in no state set, and it carries no `failed` key, which is what
	// keeps it inert, rather than a branch here that would hide a record
	// that one day did.
	if spendTypes[env.Type] {
		change.Tokens = s.foldSpend(*env, payload)
	}
	// A FINISHING RUN'S LAUNCH RECORD goes out as its passes are collected, so
	// the run leaves the set then too, its passes' end missed or not (ADR-2865).
	if env.Type == launchType && s.leaveFinishing(str(payload, "turn_id"), str(payload, "launch_id")) {
		change.Executors = true
	}

	// A seat-level event names its seat by agent id. One that names none is
	// about no seat — a human seat has no id, and the projection holds only
	// what runs — and the role name beside it cannot stand in, because two
	// seats may share it.
	id := str(payload, "agent_id")
	if id == "" {
		return change
	}
	agent := s.agents[id]
	if agent == nil {
		// THE ENTRY IS MADE ONLY FOR AN EVENT THAT CAN MOVE THE SEAT: one
		// named by a prompt measurement or a skill load has nothing to
		// say about it, and an entry made for it would be pushed as a
		// row the next time anything moved, claiming the projection
		// knows a seat it was only ever told the id of.
		if !movesSeat(env.Type) {
			return change
		}
		agent = s.ensureAgent(id)
	}
	// A SUPERSEDED HOLDER'S STEP moves nothing on the seat: see
	// [agentLive.superseded]. Its spend and its feed row stand above.
	if agent.superseded(env.Type, payload) {
		return change
	}
	agent.noteEpoch(env.Type, payload)
	// THE SEAT'S STATE IS A PUSH OF ITS OWN: an event can move it without
	// moving any field it is derived from that the checks below compare —
	// a failure hold that lifts, a turn that starts.
	before := s.stateOf(id, agent)
	defer func() {
		if s.stateOf(id, agent) != before {
			change.agentMoved(id)
		}
	}()

	// A PERSON'S PAUSE, on its own guard: it moves nothing else about the
	// seat, and nothing else moves it.
	if s.applyPause(agent, *env, payload) {
		change.agentMoved(id)
		return change
	}

	// THE MODELS' LIMIT, on its own guard, and BEFORE the turn and the state
	// machine, which read the same phase completion and the same spawn: what
	// the limit makes of them does not depend on what they make of the seat.
	if s.applyProviderLimit(agent, *env, payload) {
		change.agentMoved(id)
	}

	// THE TURN FIRST: the state machine below reads the turns it leaves.
	if s.applyTurnEvent(agent, *env, payload) {
		change.agentMoved(id)
	}
	if s.applyState(agent, *env, payload) {
		change.agentMoved(id)
	}
	return change
}

// FeedGap is the live feed having possibly missed events: it drops the marks
// that keep the re-seed off what the gap may have moved (a pause, a seat's last
// turn, a held turn, a finished call), so the re-seed wins for whatever it hid.
// Called in the feed's order, before any event after the gap, with the re-seed
// asked after it: an event before the re-seed lands marks its entity again and
// the seed defers to it. The END marks stay, a turn's and a run's: an end is
// final, and the turn list read again may not hold it yet ([LiveState.seedTurns]).
// What each live entity shows after a gap: the package doc's FEED GAP.
func (s *LiveState) FeedGap() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finishedCalls.reset()
	for _, agent := range s.agents {
		agent.lastTurnLive, agent.pauseLive = false, false
		for _, held := range agent.turns {
			held.live = false
		}
	}
}

// movesSeat reports whether an event of this type can move a seat: the state
// machine's own events, the start that opens a turn, and a person's pause or
// resume. Every other event that names a seat moves one only through a turn it
// already holds — see [LiveState.applyTurnEvent]'s failure arm — which needs
// no new entry.
func movesSeat(eventType string) bool {
	if _, ok := stateEvents[eventType]; ok {
		return true
	}
	switch eventType {
	case "agent_turn_started", "seat_paused", "seat_resumed",
		"seat_provider_parked", "seat_provider_released", "provider_fallback":
		return true
	}
	return false
}

// applyTurnEvent moves the seat's turn for one event, reporting whether it did.
func (s *LiveState) applyTurnEvent(agent *agentLive, env Envelope, payload map[string]any) bool {
	if env.Type == "agent_turn_started" {
		return s.applyTurnStarted(agent, env, payload)
	}
	before := agent.overlay()
	turnID := str(payload, "turn_id")
	switch env.Type {
	case "agent_phase_started", "agent_phase_completed":
		s.touchTurn(agent, env, payload, StagePhase)
	case launchType:
		// A COLLECTED LAUNCH LEAVES ITS TURN PARKED. The collection
		// publishes it before it resumes the turn, and a resume can wait —
		// on another node, behind the seat's budget, on a retry — so the
		// turn is parked on its collected run until the resumed segment
		// says otherwise. Read as a step of the turn, it showed a phase
		// running that nothing was running. It still opens the turn,
		// parked, on a seat that holds none.
		s.noteParked(agent, env, payload)
	case "agent_turn_completed":
		if flag(payload, "suspended") {
			// A SUSPENSION IS NOT AN END. The segment parked on a
			// detached executor and the same turn completes again
			// when the executor is collected.
			s.touchTurn(agent, env, payload, StageParked)
		} else {
			s.endTurnRecord(agent, env, turnID, env.Failed, flag(payload, "stopped"))
		}
	case "turn_completed":
		s.extendLastTurn(agent, env, turnID)
	case "agent_spawned", "agent_terminated":
		// A NEW INSTANCE, or none: a turn the old one was running died
		// with it. A PARKED turn outlives both — it is a record in the
		// coordination store and a box, not a goroutine — and a turn whose
		// steps already name the spawn's tenure is the new instance's own,
		// begun beside the spawn's announcement (a parked turn the seat's
		// recovery resumed). Keyed by the seat lease epoch, never by time.
		tenure := epochOf(payload)
		for id, held := range agent.turns {
			if held.turn.Stage == StageParked {
				continue
			}
			if env.Type == "agent_terminated" || tenure == 0 || held.epoch < tenure {
				delete(agent.turns, id)
			}
		}
	default:
		if held := agent.turns[turnID]; env.Failed && held != nil && turnID != "" {
			held.turn.failed = true
		}
	}
	return !sameTurnOverlay(before, agent.overlay())
}

// applyState applies a state-affecting event in arrival order (the package
// doc's ORDERING) and reports whether the seat moved.
func (s *LiveState) applyState(agent *agentLive, env Envelope, payload map[string]any) bool {
	if _, ok := stateEvents[env.Type]; !ok {
		return false
	}

	switch {
	case env.Type == "agent_spawned":
		// A spawn is a NEW instance of the seat, so whatever stopped the
		// last one is not this one's state. Without this the failure hold
		// outlives an engine restart and a healthy seat renders as
		// stopped until it happens to do some work.
		if agent.terminated || agent.failure != "" {
			agent.terminated = false
			agent.failure = ""
			agent.lastError = nil
			s.clearCalls(agent)
		}
		// AND THE CALL OF EVERY TURN THE SPAWN ENDED. A turn the old
		// instance ran was taken off the seat above (applyTurnEvent), and a
		// call left behind is a round nothing will ever finish. A turn the
		// new instance runs, and its call, stand.
		for id := range agent.calls {
			if agent.turns[id] == nil {
				s.clearCall(agent, id)
			}
		}

	case env.Type == "agent_phase_started":
		agent.working()
		// A new phase is real forward progress: whatever killed the last
		// one is history now.
		agent.lastError = nil
		agent.currentPhase = str(payload, "phase")
		agent.currentIteration = num(payload, "iteration")
		agent.phaseTurn = str(payload, "turn_id")
		// THE PHASE'S OWN START clears the finish a run of it under the
		// same coordinates left, the one event that may (the package
		// doc's ORDERING).
		turnID := str(payload, "turn_id")
		if turnID != "" {
			s.finishedCalls.remove(callKey(turnID, str(payload, "phase"), num(payload, "iteration")))
		}
		// Only if a round of this same call is not already held: a
		// placeholder would replace a call that already had a model, a response and
		// tool calls. A CALL ITS PHASE'S FAILURE FROZE IS NOT THAT CALL:
		// a start after the failure is the phase running again, and
		// seeds a call of its own — see [LiveCall.runningAs].
		if !agent.calls[turnID].runningAs(turnID,
			str(payload, "phase"), num(payload, "iteration")) {
			call := beginCall(env, payload)
			call.Versions = s.restamp(nil, call)
			s.holdCall(agent, call)
		}

	case env.Type == "agent_phase_completed":
		agent.working()
		if env.Failed {
			s.recordPhaseFailure(agent, env, payload)
		}
		s.finishLiveCall(agent, payload)

	case env.Type == launchType:
		// THE SEAT'S RUN DID WORK, so whatever failure was held on it is
		// history — and a launch that failed is the seat's last error, as
		// a failed phase is, in the executor's phase whose run it was. No
		// live call is touched: a launch is no call this projection holds,
		// and the parked executor's call is the resumed segment's to move.
		agent.working()
		if flag(payload, "failed") {
			agent.lastError = failureOf(env, payload, string(types.PhaseExecute))
		}

	case env.Type == "agent_turn_completed":
		s.endTurn(agent, str(payload, "turn_id"))

	case env.Type == "agent_terminated":
		agent.terminated = true
		s.clearCalls(agent)

	default:
		if _, ok := failureEvents[env.Type]; !ok {
			return true
		}
		agent.failure = env.Type
		// A call already frozen as failed is the most informative thing
		// on the seat's page — the prompt it died on, the tools that had
		// run, the error. The failure event that follows a failed phase would
		// otherwise wipe it a moment later. ONLY THE FAILED TURN'S CALL: a
		// seat's other turns are running still. One naming no turn fails
		// every call the seat holds.
		failed := str(payload, "turn_id")
		for id, call := range agent.calls {
			if !call.Failed && (failed == "" || failed == id) {
				s.clearCall(agent, id)
			}
		}
		kind := str(payload, "last_error_kind", "kind")
		if kind == "" {
			kind = env.Type
		}
		agent.lastError = &ErrorInfo{
			Kind:    kind,
			Detail:  str(payload, "last_error", "detail", "error"),
			Emails:  env.Emails,
			Phase:   agent.currentPhase,
			TurnID:  failed,
			At:      env.Timestamp,
			EventID: env.ID,
		}
	}
	return true
}

// endTurn clears what a seat holds for the turn `turnID` when that turn ends.
//
// SCOPED TO THAT TURN, because the event that ends one arrives asynchronously
// against the seat's other work: the seat may be running other turns beside
// it. An unconditional clear wiped the live row and reported a
// working seat as idle. An end naming no turn is the whole seat's.
func (s *LiveState) endTurn(agent *agentLive, turnID string) {
	// The current phase is the turn's that set it: another turn's is the
	// seat's other work, which this end leaves. Ending the turn that set it
	// hands it to the newest call still running on another turn, if any.
	if turnID == "" || agent.phaseTurn == "" || agent.phaseTurn == turnID {
		agent.currentPhase, agent.currentIteration, agent.phaseTurn = "", 0, ""
		var next *LiveCall
		for id, call := range agent.calls {
			if id == turnID || turnID == "" || !call.InProgress {
				continue
			}
			if next == nil || cmp.Or(newStamp(call.UpdatedAt).compare(newStamp(next.UpdatedAt)),
				strings.Compare(next.TurnID, call.TurnID)) > 0 {
				next = call
			}
		}
		if next != nil {
			agent.currentPhase, agent.currentIteration, agent.phaseTurn = next.Phase, next.Iteration, next.TurnID
		}
	}
	// A HELD FAILURE STAYS HELD, and this is the one path that reaches it.
	// An engine-detected failure publishes its event and then the turn's
	// own completion, microseconds apart and in that order — so clearing
	// here erases the cause the instant it was set, and an agent whose
	// provider died renders as a healthy idle seat on the screen and on
	// every reload. The hold used to be written on the task_completed
	// branch, which nothing ever published: the guard was real and
	// unreachable, and the reachable path had none.
	//
	// A seat leaves the hold only when it does real work again, which is
	// [agentLive.working]'s business.
	if agent.failure != "" {
		return
	}
	agent.terminated = false
	if turnID == "" {
		s.clearCalls(agent)
		return
	}
	s.clearCall(agent, turnID)
}

// ensureAgent returns the live entry for the seat with this agent id, creating
// an empty one.
//
// AN EMPTY ENTRY CLAIMS NOTHING of its own. Several things create one without
// saying anything about whether the seat is running — a meter report names
// every capped seat, a placement read names every seat of the company — and
// the seat's state is computed over the entry and everything else the
// projection holds ([LiveState.stateOf]) rather than stored on it. The entry
// used to start at "offline", and a merged overlay OVERWRITES the roster's
// row, so the first meter report after a boot turned every capped seat this
// node was serving from idle to offline on every open dashboard until the seat
// next took a turn.
func (s *LiveState) ensureAgent(agentID string) *agentLive {
	agent := s.agents[agentID]
	if agent == nil {
		agent = &agentLive{agentID: agentID}
		s.agents[agentID] = agent
	}
	return agent
}

// recordEvent lists one persisted event in the feed, unless the feed already
// lists it.
func (s *LiveState) recordEvent(env *Envelope) {
	if !s.admitFeedID(env.ID) {
		return
	}
	row := FeedRow{
		ID: env.ID, Type: env.Type, Timestamp: env.Timestamp,
		Source: env.Source, Actor: env.Actor, Summary: env.Summary, Refs: env.Refs,
		Category: env.Category, TraceID: env.TraceID, SpanID: env.SpanID,
		ParentSpanID: env.ParentSpanID, Topic: env.Topic,
		// Read off the envelope Apply just stamped, rather than derived a
		// second time: one derivation is what keeps the live row and the
		// seeded one agreeing about the same event.
		Failed:  env.Failed,
		AgentID: env.AgentID,
		MeetID:  env.MeetID,
		Emails:  env.Emails,
	}
	s.feed = append(s.feed, row)
	s.trimFeed()
}

// admitFeedID records that the feed lists an id, reporting false when it
// already did.
//
// An EMPTY id is always admitted. Every stored row has one and so does every
// envelope the engine builds, so a blank is a producer's bug; it is still
// listed, rather than collapsed with some unrelated row that also lacked one.
func (s *LiveState) admitFeedID(id string) bool {
	if id == "" {
		return true
	}
	if _, listed := s.feedIDs[id]; listed {
		return false
	}
	s.feedIDs[id] = struct{}{}
	return true
}

// trimFeed drops the oldest rows past the ring's limit, and their ids with
// them.
//
// The ids go too because the index is the ring's own, not a history of every
// id ever seen: kept, it would grow for the life of a process the ring exists
// to keep bounded.
func (s *LiveState) trimFeed() {
	over := len(s.feed) - s.feedLimit
	if over <= 0 {
		return
	}
	for _, row := range s.feed[:over] {
		delete(s.feedIDs, row.ID)
	}
	// Re-sliced forward, which is enough for the same reason it is in
	// boundedSet: the remaining capacity shrinks with every drop, so the
	// next append past it reallocates and releases the evicted rows with
	// the old array.
	s.feed = s.feed[over:]
}

// callKey is the identity of one phase invocation, shared by both its events.
func callKey(turnID, phase string, iteration int) string {
	return turnID + "|" + phase + "|" + strconv.Itoa(iteration)
}
