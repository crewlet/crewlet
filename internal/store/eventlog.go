package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/named"

	"github.com/crewlet/crewlet/internal/tokens"
)

// ErrNotFound reports that a row a caller named by id does not exist.
var ErrNotFound = errors.New("store: not found")

const (
	// EventHistory is how far back the event log is read: the hard bottom of
	// paging, past which every page is empty. Named so the API can ship it to a
	// dashboard footer. Counted back from the FLOOR a read is asked at (see
	// [EventLog]), never from a fresh clock read in each half of one answer.
	//
	// EVERY READ PINS ITS INSTANTS and the store reads no clock for one
	// ([asked]): the asker pins the earliest edge of the fleet's time, the
	// edge the sweep counts back from too ([EventLog.Purge]). A fixture
	// pinning an ABSOLUTE date reads an absolute window; one appending rows
	// relative to the wall clock pins the read the same way. Appending BELOW
	// the floor is legal; its tests do so on purpose.
	EventHistory = 30 * 24 * time.Hour

	// EventRetention is how long rows are kept — one day past the read
	// floor, and never less than it.
	//
	// The direction matters more than the margin. Sweeping SHORTER than the
	// read floor deletes rows a reader can still ask for, so a page assembled
	// at the boundary loses rows underneath it. A day of slack is longer than
	// any paging session, three orders of magnitude longer than the
	// maintenance tick, and twelve times two measures' worst error, so the
	// sweep races no reader on any node (both count from the earliest edge).
	EventRetention = EventHistory + 24*time.Hour

	// EventPurgeBatch bounds how many rows one purge statement deletes, so
	// no single statement holds the writer for a whole backlog — see Purge
	// for why that matters to the inline event Append. Five hundred rows at
	// the fat end of real payloads (tens of KB of phase prompts each) is
	// 10–25 MB of pages per statement, tens of milliseconds of writer hold,
	// while a week-long overhang still clears in a couple hundred
	// statements within one maintenance tick. Exported for the contract
	// suite, which proves the sweep drains a backlog wider than one batch.
	EventPurgeBatch = 500

	// MaxTraceEvents caps one trace's rows. A trace is unbounded in
	// principle — a long turn with sub-agents accumulates thousands of
	// spans — and the whole thing goes out in a single WebSocket frame, so
	// an uncapped read is a query that times out client-side and reports as
	// a generic failure. The OLDEST rows are kept: the root is what
	// explains a trace, and a truncated tail is legible where a truncated
	// head is not.
	MaxTraceEvents = 500

	// DefaultListLimit is the page size when a caller names none.
	DefaultListLimit = 50

	// THERE IS NO OVER-FETCH ANY MORE. The RelatedAgent filter used to pull
	// five pages of raw history per page it wanted, capped at 500 rows, and
	// sift them in Go — because the thing it matched on lived in a JSON
	// blob no index covers. It is a join against an indexed party table
	// now (schema/0016), so the query returns the matches themselves and
	// there is nothing to sift.
)

// EventRecord is one row of the audit log.
//
// Payload is populated only by ByID. List and Trace deliberately leave it nil:
// they never select the column, because thirty days of serialized events is a
// large amount of JSON to move for a listing that shows a summary line.
type EventRecord struct {
	// THE TAGS ARE THE WIRE CONTRACT, and the names are the DASHBOARD's.
	//
	// /events, /events/{id} and /events/trace/{id} answer with this struct and
	// the client reads these names off it; a renamed tag blanks every one of
	// those screens without failing any.
	//
	// The names match livestate.FeedRow field for field: the same screens show
	// a live row from the projection and a historical one from here.
	ID       string    `json:"id"`
	Type     string    `json:"type"`
	Source   string    `json:"source"`
	Time     time.Time `json:"timestamp"`
	Category string    `json:"category"`
	Summary  string    `json:"summary"`
	// Refs is what Summary names (internal/named), off the row's refs
	// column (node/0069); absent where it names nothing.
	Refs         []named.Ref `json:"refs,omitempty"`
	Actor        string      `json:"actor"`
	TraceID      string      `json:"trace_id"`
	SpanID       string      `json:"span_id"`
	ParentSpanID string      `json:"parent_span_id"`

	// Tags are the filterable dimensions the writer extracted. The
	// promoted columns (agent_id, agent_role, task_id, sender, work_item,
	// answered_by and meet_id) are copies of seven of these; the
	// rest exist only here.
	Tags map[string]string `json:"tags,omitempty"`

	// WorkKey is the unit of work this row's run was an attempt at — see
	// ADR-0017 and [ListQuery.WorkKey].
	//
	// OFF THE COLUMN: one authority, and it is the column every other
	// work-key reader already uses (turnlist's grouping, the phase-token
	// rollup, the filter above), so a row read here and a row matched by
	// `/events?work_key=` can never disagree about which unit of work it
	// belongs to.
	WorkKey string `json:"work_key,omitempty"`

	// AgentID is the agent seat the event is about, when it is about one:
	// the derived id (ADR-0013), which a namesake does not share.
	// Named on the row rather than left for a reader to dig out of Tags
	// because a feed narrowed to one seat filters its LIVE rows the same way
	// the store filtered these, and livestate.FeedRow carries it under the
	// same name. A copy of the tag, as the promoted column is.
	AgentID string `json:"agent_id,omitempty"`

	// MeetID is the meet the event belongs to, named on the row for the same
	// reason: a log narrowed to one meet filters its live rows by it, and
	// dropped every stored row that did not say it. A copy of the tag, too.
	MeetID string `json:"meet_id,omitempty"`

	// Emails is what the row's turn held of its agent's emails, off the tag
	// again ([EventRecord.EmailsHeld] is by the conversation too).
	Emails executorkeep.EmailHeld `json:"emails,omitempty"`

	// Node is the node that PUBLISHED the event — the envelope's origin
	// (events.Event.Node), which is where the work it describes ran — and
	// NOT the node whose store the row was read from. The two were one until
	// custody (ADR-0025): a node without the `data` role keeps no event log,
	// and the data node that keeps its events holds rows it never
	// published. So a reader asking where something happened asks the row,
	// never the store that answered. Empty only on a row no node published
	// (a test harness's queue). node/0054.
	Node string `json:"node,omitempty"`

	// Payload is the full serialized event. Nil on a listing — see above.
	Payload json.RawMessage `json:"payload,omitempty"`

	// Tokens and Calls are the row's total_tokens and calls columns, what a
	// spend record cost and how many model calls it made (a launch's are its
	// harness's rounds), so a listing of runs says both without its payload.
	Tokens int `json:"tokens,omitempty"`
	Calls  int `json:"calls,omitempty"`

	// Failed says whether the work this event reports failed. Derived on
	// read from the event type plus the stored `failed` tag, because a
	// listing never selects the payload and the tag is all that survives
	// into history.
	Failed bool `json:"failed"`

	// Spend is what one LLM call cost, present only on a spend record: a
	// phase completion, a collected launch or an auxiliary record.
	//
	// Promoted out of the payload and into columns because the rollup that
	// reads it is an AGGREGATION: it wants a dozen small values from every
	// row in a window, and reaching them through the payload meant hauling
	// each phase's whole prompt and response across the driver to decode
	// them in Go. See schema/0015.
	Spend *Spend `json:"spend,omitempty"`
}

// Spend is one LLM call's identity and its token cost.
//
// A pointer on [EventRecord] rather than flat fields: it is set on one event
// type out of dozens, and flattening it would put thirteen always-empty fields on
// every row the dashboard renders.
type Spend struct {
	// Phase is which phase ran, and Worker names the auxiliary worker when Phase is
	// "auxiliary" — which is why the worker rollup keys on the pair.
	Phase  string `json:"phase,omitempty"`
	Worker string `json:"worker,omitempty"`
	Model  string `json:"model,omitempty"`

	// TurnID and WorkKey are IDENTITY rather than cost, and they are here
	// because this type is the carrier for every promoted column — see
	// [EventLog.Append], which fills them for any event that names one and
	// not only for the spend records [SpendFor] reads. TurnID names one
	// RUN of a turn; WorkKey names the unit of work it was dispatched for,
	// which a re-run repeats and a run id does not. See ADR-0017.
	TurnID    string `json:"turn_id,omitempty"`
	WorkKey   string `json:"work_key,omitempty"`
	Iteration int    `json:"iteration,omitempty"`

	InputTokens  int `json:"input_tokens,omitempty"`
	OutputTokens int `json:"output_tokens,omitempty"`
	TotalTokens  int `json:"total_tokens,omitempty"`

	// CacheReadTokens and CacheWriteTokens are the share of InputTokens the
	// provider's prompt cache served and stored — a BREAKDOWN of the input,
	// never an addition to it (see tokens.Bucket). Columns since
	// schema/0032, for the reason the counts above are: the rollup reads
	// columns, so a count left in the payload is a count it reads as zero.
	CacheReadTokens  int `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int `json:"cache_write_tokens,omitempty"`

	// ProviderKey is the configured provider entry that served the call,
	// as distinct from Model, the model that entry reported: a fallback
	// chain serves several models under one key. Model falls back to it
	// when a phase names no model; this is the key itself, never the
	// fallback. schema/0032.
	ProviderKey string `json:"provider_key,omitempty"`

	// Calls is how many PROVIDER CALLS the row covers — a phase's rounds,
	// an auxiliary record's coalesced calls — and zero on a row that is no
	// call. Stage is an auxiliary record's stage (`turn`, `background`, …),
	// empty on every other row. schema/0040.
	Calls int    `json:"calls,omitempty"`
	Stage string `json:"stage,omitempty"`

	// Gap is a launch record's spend gap ([types.SpendGap]), "" on every
	// other row and on a launch read whole. node/0082.
	Gap types.SpendGap `json:"gap,omitempty"`

	// GapExpected is a launch record's `spend_gap_expected`: its gap is its run's
	// own stop's or a message's, which `spend_unread` leaves out ([DB.SpendUnread]).
	//
	//wiregate:absent-is-false a row with no gap, or one the alarm counts, says nothing more
	GapExpected bool `json:"gap_expected,omitempty"`

	// Days is the record's spend per company day its charges counted in, the
	// oldest first, its calls summing to Calls ([SpendFor]): what a usage day
	// counts, into crewlet_spend_days (node/0079). None on a record that names
	// no day, which no day counts.
	Days []SpendDay `json:"days,omitempty"`
}

// SpendDay is a spend record's share charged in one company day, by the
// day's label.
type SpendDay struct {
	Day              string `json:"day"`
	InputTokens      int    `json:"input_tokens"`
	OutputTokens     int    `json:"output_tokens"`
	CacheReadTokens  int    `json:"cache_read_tokens"`
	CacheWriteTokens int    `json:"cache_write_tokens"`
	TotalTokens      int    `json:"total_tokens"`
	Calls            int    `json:"calls"`
}

// Cursor is an exclusive keyset position: the reader holds this row and wants
// what comes before it.
//
// The ID half is not optional. (Time, ID) is the table's primary key and
// therefore unique; Time alone is not, because burst writes routinely share a
// timestamp at microsecond resolution. A cursor over a non-unique key skips or
// repeats whatever collided with it, and the reader who scrolled past the gap
// gets no error either way.
type Cursor struct {
	Time time.Time
	ID   string
}

// ListQuery selects a page of the event log. The zero value asks for the most
// recent DefaultListLimit events.
type ListQuery struct {
	Limit    int
	Type     string
	Source   string
	Category string
	TraceID  string
	Actor    string

	// HideEmailActors has Actor find the rows of turns that held emails by who
	// they are shown as without their words, which is their source
	// ([EventRecord.WithoutEmailWords]): the agent's own are found by its role,
	// and none by who wrote an email, which a reader who may not read those
	// emails is not told by a filter either.
	HideEmailActors bool

	// MeetID selects the events of one meet, by the meet id every meet event
	// carries: the promoted `meet_id` column and its partial index. It is
	// what a meet's page and the event log narrowed to one meet ask.
	MeetID string

	// AgentID selects the events about ONE agent seat, by the id every node
	// derives for it ([org.DeriveAgentID], ADR-0013): the promoted, indexed
	// `agent_id` column. Not by NAME, which two seats may share. NOT
	// [ListQuery.RelatedAgent], which also matches events that merely name the
	// seat as a party and pulls in their traces.
	AgentID string

	// AnsweredBy selects the answers ONE person gave, by the `answered_by`
	// every record of an answer carries (executor_answered names who
	// answered an executor's question): the promoted column schema/0053
	// ships, and its partial index. It is what a person's answered
	// decisions ask ([types.ExecutorAnswered]): the answers they gave,
	// rather than every answer in the window read and kept in memory.
	AnsweredBy string

	// Suspended selects by whether a completion record PARKED its turn — the
	// `suspended` flag a turn's segment carries when it launched a detached
	// executor ([types.AgentTurnCompleted.Suspended]) — and nil means every
	// row. THREE-VALUED, like the turn list's `failed`: absent is the ordinary
	// case, so false with `Type: agent_turn_completed` is the turns that
	// ENDED and true the ones that parked.
	//
	// A turns axis counts over it: a turn that parks and resumes writes two
	// completion records, so the type alone draws it twice beside a list that
	// shows it once. Read from the payload, as [suspendedExpr] is (never a
	// column); the type filter narrows first.
	Suspended *bool

	// Failed selects by whether the event reports a failure — the rule
	// [EventRecord.Failed] is stamped by on every read ([types.Failed]: the
	// stored `failed` tag, or a type in the failure set), spelled once as
	// [failedRow] — and nil means every row. THREE-VALUED for the reason
	// Suspended is: absent is the ordinary case.
	//
	// A FILTER, not a mark the reader applies to the page it holds. The
	// event log's "Failures only" used to narrow the rows a tab had already
	// paged in, so the axis above it counted every event in the window
	// while the list beneath showed the failures among the newest hundred —
	// and every older page it fetched was the unfiltered log, most of which
	// the same mark then hid.
	Failed *bool

	// Marked selects the reviews that marked a problem ([MarkedProblems] of the
	// row's tags), by the column node/0090 ships and its partial index: a week
	// holds thousands of phase records and few of them marked one. Phase records
	// alone carry marks, so name no Type beside it, which offers the planner
	// every phase record's index as well.
	Marked bool

	// TurnID selects one RUN of a turn — every phase of it, its own
	// completion record, and the fallbacks and breaches that happened
	// inside it. A row whose event carries no turn_id field — a cron fire,
	// a trigger the dispatcher declined — writes an empty column and does
	// not answer this filter.
	TurnID string

	// WorkKey selects EVERY RUN of one unit of work — the attempts at a
	// trigger that was redelivered, which TurnID by construction cannot
	// ask for once it names one execution. Backed by the partial index
	// schema/0029 ships. See ADR-0017.
	WorkKey string

	// WorkItem selects every event on one work item, by its identity
	// across trackers — `<backend>:<id>`, [types.WorkItem.Ref] — and never by
	// its key, which a move rewrites. Every turn-level record carries the
	// item it was charged to, so this is "everything that happened on this
	// item": each turn's start, its phases, its completion, an executor it
	// launched. Backed by the partial index schema/0033 ships; the column
	// is filled from the same payload field as the row's `work_item` tag.
	WorkItem string

	// RelatedAgent is a broad filter, by an AGENT ID: the events that
	// involve that agent — its own, and every one naming it as a party
	// (see [DB.SetEventSeats]) — plus every event sharing a trace with one
	// of those, so the inbound webhook that caused the agent's work shows up
	// beside it.
	//
	// The trace siblings ride on the page they were found from, so a page
	// shorter than Limit does NOT mean history is exhausted here; only a
	// zero-row page does.
	RelatedAgent string

	// FeedOnly selects the rows the ACTIVITY FEED carries: every stored type
	// but the ones [events.Unfed] keeps out of it — a related agent's trace
	// siblings included. It is what every read that is merged with or drawn
	// beside the live ring asks: the live projection's startup seed, which
	// rebuilds the feed from the store and must fill it with what the stream
	// would have put there, and the activity views' older pages and axes,
	// which a reader scrolls on from the ring. Filtered in the read rather
	// than afterwards, because a page of the newest rows filtered afterwards
	// would hand back fewer than it asked for whenever a burst of accounting
	// rows was newest. [EventLog.Histogram] counts through the same
	// predicate, so a feed-only bar counts what a feed-only page lists.
	FeedOnly bool

	// Since and Until bound the window a caller is asking about, as a
	// half-open interval `[Since, Until)`.
	//
	// SEPARATE FROM [ListQuery.Before], a CURSOR that moves with every page:
	// folding a window into it would make the second page of a bounded read
	// unbounded. The history window applies underneath; saying a `Since`
	// older than [EventHistory] reaches nothing is the caller's job. Zero
	// means unbounded on that side, not midnight in 1970.
	Since time.Time
	Until time.Time

	// Before is an exclusive cursor. Nil starts at the newest row.
	Before *Cursor

	// FloorAt and At are the instants the read is asked at, ONE reading of
	// the fleet's time ([asked]): the history floor sits [EventHistory] before
	// FloorAt, and on an axis ([HistogramQuery]) At is what an unbounded top
	// edge means. A listing reads FloorAt alone, refusing it unset; its
	// unbounded top edge stays unbounded.
	//
	// FIELDS, not each log's own clock: a fleet asks several logs ONE question
	// (internal/eventfan) and sums bars index by index, so skewed clocks would
	// snap to windows one bar apart. A peer reading a past FloorAt drops no
	// row between its floor and the asker's: they are still on disk
	// ([EventRetention] keeps a day past the floor).
	FloorAt, At time.Time
}

// EventLog is the audit and observability event store.
//
// EVERY LIST READ ANSWERS AN ALLOCATED SLICE, never nil (`null` crashes a
// client); [EventLog.AgentPhases] is nil for an unnamable seat. EVERY READ IS
// ASKED AT A PINNED PAIR (`FloorAt` and `At`, or the last argument `floorAt`;
// unset is refused, [ErrUnasked]), so a fleet floors at the ASKER'S reading. A GROUPED READ SELECTS IN A DERIVED
// TABLE so the planner seeks the filter's index, not the primary key's floor
// range ([ListQuery.facetSQL], [turnTracesSQL], [TurnQuery.partialsSQL],
// [OutcomeQuery.countSQL]; the bars, [HistogramQuery.barsSQL], seek as they
// stand): TestEveryGroupedReadSeeksItsFiltersIndex. A PAGE OF TURNS IS READ
// FROM ITS NEWEST EDGE, a span at a time ([EventLog.pageOfTurns]).
type EventLog struct{ db *DB }

// Events returns the audit log backed by this database.
func (d *DB) Events() *EventLog { return &EventLog{db: d} }

// EventSnapshot is the event log read at ONE SNAPSHOT: every read on it sees
// the log exactly as the others do, whatever is written or settled between
// them.
//
// For a reader that assembles one answer from several reads — a trace's rows,
// how many it holds and which of them are unsettled; a turn's opening, its
// count, its ending, its traces and its unsettled rows. Read one statement at a
// time, a custody batch settled between two of them is counted by one and named
// by the other, and the answer counts it twice or not at all (see unsettled.go).
// Read-only by construction: it carries reads and nothing else, so nothing
// written inside one is mistaken for part of the snapshot it was read at.
type EventSnapshot struct{ q querier }

// Snapshot runs fn against one snapshot of the log. fn may run more than once —
// a read that met a transient conflict is retried on a fresh snapshot — so it
// builds its answer afresh each time.
func (l *EventLog) Snapshot(ctx context.Context, fn func(EventSnapshot) error) error {
	return l.db.Read(ctx, func(tx *sql.Tx) error { return fn(EventSnapshot{q: tx}) })
}

// live is the log read one statement at a time, each at its own snapshot —
// what every read answered by a single statement needs and no more.
func (l *EventLog) live() EventSnapshot { return EventSnapshot{q: l.db.sql} }

// Unsettled is the rows of one trace, turn or meet — `column` is `trace_id`,
// `turn_id` or `meet_id` — inside the history at floorAt that this node holds of a custody
// batch it has written and not settled: the rows a count of the trace's or the
// turn's extent leaves to the asker (see unsettled.go). Read at this snapshot,
// beside the count it is taken out of. Never nil.
func (s EventSnapshot) Unsettled(ctx context.Context, column, id string, floorAt time.Time) ([]UnsettledRow, error) {
	switch column {
	case "turn_id", "trace_id", "meet_id":
	default:
		return nil, fmt.Errorf("store: unsettled rows: %q is not a countable column", column)
	}
	floor, err := historyFloor(floorAt)
	if err != nil {
		return nil, err
	}
	rows, err := readUnsettled(ctx, s.q, []string{column + " = ?", "event_time >= ?"}, []any{id, floor})
	if err != nil {
		return nil, fmt.Errorf("store: unsettled rows of %s %s: %w", column, id, err)
	}
	return rows, nil
}

const eventInsertSQL = `
INSERT INTO crewlet_events (
	event_time, event_id, event_type, source, category,
	trace_id, span_id, parent_span_id,
	agent_id, agent_role, task_id, sender,
	summary, refs, actor, tags, payload,
	phase, worker, model, turn_id, work_key, iteration,
	input_tokens, output_tokens, total_tokens,
	cache_read_tokens, cache_write_tokens, provider_key, work_item,
	calls, spend_stage, answered_by, node, meet_id,
	read_repo_id, read_principal_kind, read_principal, read_via, read_seat, read_bytes, read_reads,
	segment_start, segment_ms, work_start, work_ms, wait_from_ms, wait_ms, spend_gap,
	spend_gap_expected, step_marked, usage_id
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?,
	?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?,
	?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ` + UsageStartNow + `)
ON CONFLICT (event_time, event_id) DO NOTHING`

// ErrIncompleteRecord reports a record missing part of its identity.
var ErrIncompleteRecord = errors.New("store: incomplete event record")

// Append writes one record, idempotently.
//
// ON CONFLICT DO NOTHING rather than an error, because the duplicate is
// expected: a publish retry, a replay, a redelivery after a node died all
// present the same (time, id) pair. Raising instead would make every one of
// them log a write failure that describes nothing wrong.
func (l *EventLog) Append(ctx context.Context, rec EventRecord) error {
	row, err := prepareEvent(rec, l.db.eventSeatsNow())
	if err != nil {
		return err
	}
	if err := l.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := row.insert(ctx, tx); err != nil {
			return err
		}
		return markLateCharge(ctx, tx, row.rec.Time, row.spend.Days)
	}); err != nil {
		return fmt.Errorf("store: append event %s: %w", rec.ID, err)
	}
	l.db.recorded(ctx, []EventRecord{rec})
	return nil
}

// eventRow is a record made ready for its insert — its identity checked, its
// tags encoded, its spend derived and its parties resolved — so the insert
// itself can run inside whichever transaction the caller holds: its own
// ([EventLog.Append]), or one that writes a whole custody batch
// ([EventLog.WriteCustody]).
type eventRow struct {
	rec     EventRecord
	tags    map[string]string
	tagJSON string
	// refs is the record's Refs as the column holds them: JSON, or "" for none.
	refs    string
	payload string
	spend   Spend
	read    repoRead
	segment segmentSpan
	parties []string

	// origins are the objects the record says started its turn
	// ([TurnOrigins]): written beside it into crewlet_turn_origins, the
	// index "which turn did this message start" seeks. See node/0059.
	origins []string
}

// prepareEvent readies one record for its insert, or refuses it. seats is what
// a handle the record names resolves to an agent id through ([partiesOf]): the
// writing node's, which is the custody keeper's for a batch it writes for a
// stateless node — the chart both run is the company's, so the two resolve one
// handle to one id.
func prepareEvent(rec EventRecord, seats SeatResolver) (eventRow, error) {
	// The identity is checked here because SQL cannot check it. NOT NULL
	// catches a missing column; it does not catch a zero one, and both
	// halves of this key have a zero value that stores fine and then reads
	// as nothing: a zero Time lands in year 1, permanently below the read
	// floor, and an empty ID collides with every other record that forgot
	// the same field. Either way the row exists and no query returns it.
	if rec.ID == "" {
		return eventRow{}, fmt.Errorf("%w: no event id", ErrIncompleteRecord)
	}
	if rec.Time.IsZero() {
		return eventRow{}, fmt.Errorf("%w: event %s has no timestamp", ErrIncompleteRecord, rec.ID)
	}
	tags := rec.Tags
	if tags == nil {
		tags = map[string]string{}
	}
	tagJSON, err := json.Marshal(tags)
	if err != nil {
		return eventRow{}, fmt.Errorf("store: encode event tags (%s): %w", rec.ID, err)
	}
	payload := rec.Payload
	if len(payload) == 0 {
		payload = json.RawMessage("{}")
	}
	// DERIVED HERE WHEN THE CALLER DID NOT SET IT: a hand-built record with
	// only a payload would otherwise write a phase completion with zero spend
	// columns, and a rollup would report a company that spent nothing. The
	// normal path is observe.Record, which sets Spend from bytes it already
	// has, so this fallback is the exception.
	//
	// The zero value writes what the column defaults would, so every non-phase
	// row is unaffected.
	var spend Spend
	switch {
	case rec.Spend != nil:
		spend = *rec.Spend
	default:
		if derived := SpendFor(rec.Type, payload); derived != nil {
			spend = *derived
		}
	}
	// EVERY event that names a turn gets the column, not just the phase
	// completions [SpendFor] is scoped to: that reads one event type for SPEND,
	// but reading one turn means every row it touched (a tool skill loaded, a
	// refused call, `executor_launched` carry a turn id and no token count).
	// Only this identifier is copied, so a non-phase row cannot acquire a
	// phase's numbers.
	//
	// THIS CANNOT give a turn id to an event that carries no `turn_id` FIELD
	// (the promoted TAG is read off it): a cron fire, a declined trigger, or an
	// event published where no single turn is right to name writes an empty
	// column and cannot be read back by turn. The Turn screen's bands are held
	// against that in internal/events/types/turnbands_client_test.go.
	if spend.TurnID == "" {
		spend.TurnID = tags["turn_id"]
	}
	// THE UNIT OF WORK BESIDE THE RUN, for the same reason and by the same
	// route. A turn that fails without acting is redelivered, so one
	// trigger legitimately runs several times: turn_id tells the attempts
	// apart and this is what still groups them. See ADR-0017.
	if spend.WorkKey == "" {
		spend.WorkKey = tags["work_key"]
	}
	return eventRow{rec: rec, tags: tags, tagJSON: string(tagJSON), refs: refsColumn(rec.Refs),
		payload: string(payload), spend: spend, read: repoReadFor(rec.Type, payload),
		segment: segmentSpanFor(rec.Type, payload),
		parties: partiesOf(tags, meetSeats(tags, payload), seats),
		origins: TurnOrigins(rec.Type, payload)}, nil
}

// repoRead is what a repository read's columns hold (node/0061, and node/0062
// its count): who read which repository, how, how many times and what they
// were sent — the fields the usage day groups and sums a day of reads by
// ([DB.usageRepoReads]), filled when the row is written so the derivation,
// paid on every tick its day moves, reads no JSON. The zero value writes the
// columns' defaults, which is every other row's.
type repoRead struct {
	repo, kind, principal, via, seat string
	bytes, reads                     int
}

// repoReadFor is a row's repository read: a `code_fetched` record's fields,
// and the zero value for every other type. Read from the payload's JSON keys,
// as [ExtractTags] reads its, so a newer peer's record carrying a value this
// build does not know is counted as written rather than refused.
func repoReadFor(eventType string, payload []byte) repoRead {
	if eventType != repoReadType {
		return repoRead{}
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(payload, &body); err != nil {
		return repoRead{}
	}
	return repoRead{
		repo: jsonString(body["repo_id"]), kind: jsonString(body["principal_kind"]),
		principal: jsonString(body["principal"]), via: jsonString(body["via"]),
		seat: jsonString(body["seat"]), bytes: jsonInt(body["bytes"]), reads: jsonInt(body["reads"]),
	}
}

// insert writes the row and its party rows inside tx.
//
// IN ONE TRANSACTION with its party rows, because the party table is an INDEX
// of this one and an index that can be missing entries is not an index: an
// event stored without its parties is invisible to the filter that reads them,
// permanently and with nothing to say so. The cost is a begin and a commit on
// a path that runs a handful of times a second.
func (r eventRow) insert(ctx context.Context, tx *sql.Tx) error {
	rec, tags, spend, read := r.rec, r.tags, r.spend, r.read
	if _, err := tx.ExecContext(ctx, eventInsertSQL,
		EncodeTime(rec.Time), rec.ID, rec.Type, rec.Source, rec.Category,
		rec.TraceID, rec.SpanID, rec.ParentSpanID,
		tags["agent_id"], tags["agent_role"], tags["task_id"],
		tags["sender"],
		rec.Summary, r.refs, rec.Actor, r.tagJSON, r.payload,
		spend.Phase, spend.Worker, spend.Model,
		spend.TurnID, spend.WorkKey, spend.Iteration,
		spend.InputTokens, spend.OutputTokens, spend.TotalTokens,
		spend.CacheReadTokens, spend.CacheWriteTokens, spend.ProviderKey,
		// THE ITEM THE ROW IS ON, off the tag [ExtractTags] composes
		// from the nested `work_item` object — a copy of a tag, like
		// agent_id's beside it, so the column and the tag can never
		// name two different items. See schema/0033.
		tags["work_item"],
		spend.Calls, spend.Stage,
		// WHO ANSWERED, off the `answered_by` tag, for the reason
		// work_item is a copy of its own. See schema/0053.
		tags["answered_by"],
		// WHO PUBLISHED IT, off the record rather than off this node:
		// a custody keeper writes rows another node published. See
		// node/0054.
		rec.Node,
		// WHICH MEET, off the `meet_id` tag, for the reason work_item
		// is a copy of its own. See node/0088.
		tags["meet_id"],
		read.repo, read.kind, read.principal, read.via, read.seat, read.bytes, read.reads,
		r.segment.start, r.segment.ms,
		r.segment.work.start, r.segment.work.ms, r.segment.work.waitFrom, r.segment.work.waitMS,
		string(spend.Gap), spend.GapExpected,
		// WHETHER ITS REVIEW MARKED A STEP, off the `step_marks` tag. See
		// node/0090.
		tags[stepMarksTagKey] != "",
	); err != nil {
		return err
	}
	for _, party := range r.parties {
		if _, err := tx.ExecContext(ctx, partyInsertSQL,
			party, EncodeTime(rec.Time), rec.ID); err != nil {
			return err
		}
	}
	// ITS SPEND PER DAY CHARGED, for the same reason. See node/0079.
	for _, d := range spend.Days {
		if _, err := tx.ExecContext(ctx, spendDayInsertSQL, EncodeTime(rec.Time), rec.ID, d.Day,
			d.InputTokens, d.OutputTokens, d.CacheReadTokens, d.CacheWriteTokens,
			d.TotalTokens, d.Calls); err != nil {
			return err
		}
	}
	// WHAT STARTED THE TURN, in the same transaction for the party index's
	// reason: an index that can miss entries is not one. A record naming no
	// turn starts nothing a reader could open.
	if spend.TurnID != "" {
		for _, origin := range r.origins {
			if _, err := tx.ExecContext(ctx, originInsertSQL,
				origin, spend.TurnID, EncodeTime(rec.Time), rec.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// spendDayInsertSQL records a spend record's share of one day. Idempotent for
// the event insert's reason.
const spendDayInsertSQL = `
INSERT INTO crewlet_spend_days (event_time, event_id, charge_day, input_tokens, output_tokens,
       cache_read_tokens, cache_write_tokens, total_tokens, calls)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (event_time, event_id, charge_day) DO NOTHING`

const originInsertSQL = `
INSERT INTO crewlet_turn_origins (origin, turn_id, event_time, event_id) VALUES (?, ?, ?, ?)
ON CONFLICT (origin, turn_id, event_time, event_id) DO NOTHING`

// partyInsertSQL records one (party, event) pair. Idempotent for the same
// reason the event insert is: a publish retry replays the whole append.
const partyInsertSQL = `
INSERT INTO crewlet_event_parties (party, event_time, event_id) VALUES (?, ?, ?)
ON CONFLICT (party, event_time, event_id) DO NOTHING`

// SeatResolver answers the AGENT id of the seat a handle names, and false for a
// handle no agent seat answers to, which is a human seat, a stranger or
// nobody.
type SeatResolver func(handle string) (agentID string, ok bool)

// SetEventSeats installs what the event log resolves a handle an event names
// through, to file that event under the agent it involves. Nil files every
// event under its own agent alone.
//
// The store cannot compute the answer: an agent id is a UUIDv5 over the
// company's name and the seat's handle (ADR-0013), and whether a handle names an
// agent seat is the org's to say. The engine installs one reading its live
// epoch, so the row is keyed on what the chart said when the event was written.
// A handle that is not open takes it as nothing.
func (d *DB) SetEventSeats(seats SeatResolver) {
	if d == nil {
		return
	}
	if seats == nil {
		d.eventSeats.Store(nil)
		return
	}
	d.eventSeats.Store(&seats)
}

// eventSeatsNow is the installed resolver, or nil.
func (d *DB) eventSeatsNow() SeatResolver {
	if d == nil {
		return nil
	}
	if held := d.eventSeats.Load(); held != nil {
		return *held
	}
	return nil
}

// RecordedFunc is told the rows a write of the event log committed, on the
// writer's goroutine once they can be read: the event [EventLog.Append] wrote,
// or the batch [EventLog.WriteCustody] wrote. A repeat is told as its first
// write was, though its insert adds nothing: an event published again, or a
// batch delivered again before it was settled, so a teller that lost its
// first word speaks again. A batch settled already is not written, and not
// told. The rows are written whatever it does.
type RecordedFunc func(ctx context.Context, recs []EventRecord)

// SetEventsRecorded installs who is told each write of the event log, nil for
// nobody: internal/observe's Announcer, on a node whose store outlives it. The
// log tells rather than announces, since it alone knows when a row can be read
// and it reaches no broker; both writers of a row, a node's own publish
// listener and a custody keeper, write through it.
func (d *DB) SetEventsRecorded(fn RecordedFunc) {
	if d == nil {
		return
	}
	if fn == nil {
		d.eventsRecorded.Store(nil)
		return
	}
	d.eventsRecorded.Store(&fn)
}

// recorded tells the installed [RecordedFunc] the rows a write committed.
func (d *DB) recorded(ctx context.Context, recs []EventRecord) {
	if d == nil {
		return
	}
	if held := d.eventsRecorded.Load(); held != nil {
		(*held)(ctx, recs)
	}
}

// partiesOf names every agent an event involves, by AGENT ID, deduplicated.
//
// IDs, never names: two seats may share a name. The parties are the event's own
// `agent_id`, each seat a participant tag names and each of handles (a meet's
// row's seats, [meetSeats]), resolved through seats. [seatTagKeys] name seats
// on every event; `sender` never resolves here: on an external notification
// it is a vendor-side name that, resolved as a handle, would file a stranger's
// message under whichever seat shares it, and a meet's sender is among its
// row's seats already.
func partiesOf(tags map[string]string, handles []string, seats SeatResolver) []string {
	seen := make(map[string]struct{}, len(seatTagKeys)+2)
	var out []string
	add := func(id string) {
		if id == "" {
			return
		}
		if _, dup := seen[id]; dup {
			return
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	add(tags["agent_id"])
	if seats == nil {
		return out
	}
	resolve := func(handle string) {
		if handle == "" {
			return
		}
		if id, ok := seats(handle); ok {
			add(id)
		}
	}
	for _, key := range seatTagKeys {
		resolve(tags[key])
	}
	for _, handle := range handles {
		resolve(handle)
	}
	return out
}

// meetSeats is every seat a meet's row names, read off its payload: who wrote
// it (`sender`), the seat it is about (`seat`), who called the meet (`caller`),
// each addressee (`to`), each seat called (`seats`), who closed it (`closed_by`)
// and each that was not done with its outcome by then (`without`). Only on a row
// carrying `meet_id`, where each is a participant's key by the meet's own
// contract, a seat's handle or one of its runs', which is the seat's too
// ([types.MeetSeatOf]); another type's `to` or `seat` may be anything (a fleet
// member, a node).
func meetSeats(tags map[string]string, payload []byte) []string {
	if tags["meet_id"] == "" {
		return nil
	}
	var row struct {
		Sender   string   `json:"sender"`
		Seat     string   `json:"seat"`
		Caller   string   `json:"caller"`
		To       []string `json:"to"`
		Seats    []string `json:"seats"`
		ClosedBy string   `json:"closed_by"`
		Without  []string `json:"without"`
	}
	// A payload that does not read names no more than its tags do: the row
	// is still written, with the parties the tags name.
	if json.Unmarshal(payload, &row) != nil {
		return nil
	}
	named := slices.Concat([]string{row.Sender, row.Seat, row.Caller, row.ClosedBy}, row.To, row.Seats, row.Without)
	for i, key := range named {
		named[i] = types.MeetSeatOf(key)
	}
	return named
}

// listColumns is every column a listing reads. `payload` is absent
// deliberately — see EventRecord.Payload.
const listColumns = `event_time, event_id, event_type, source, category,
	summary, refs, actor, trace_id, span_id, parent_span_id, tags, work_key, node, total_tokens, calls`

// qualifiedListColumns names the same columns on the log's own table.
//
// Needed only when the query joins: every one of these names exists on
// crewlet_events alone, except event_time and event_id, which the party table
// carries too — so an unqualified select over the join is ambiguous and the
// engine refuses it.
func qualifiedListColumns(joined bool) string {
	if !joined {
		return listColumns
	}
	parts := strings.Split(strings.ReplaceAll(listColumns, "\n\t", ""), ", ")
	for i, col := range parts {
		parts[i] = "crewlet_events." + strings.TrimSpace(col)
	}
	return strings.Join(parts, ", ")
}

// predicate is the FROM, WHERE terms and arguments a query's filters compile to:
// what the caller ASKED FOR, nothing about where a page resumes.
//
// SHARED by [EventLog.List] and [EventLog.Histogram], two halves of one screen:
// a bar counting rows the list would not show is worse than no bar. The cursor
// is NOT here, or a histogram would change as somebody scrolled. `col`
// qualifies every column, not just the two the party table shares.
// floorAt is the pinned floor, the HISTORY FLOOR [EventHistory] before it: a
// PARAMETER, not a clock read here, so every compilation of one answer floors
// at the same instant.
func (q ListQuery) predicate(floorAt time.Time) (from string, where []string, args []any, col func(string) string) {
	// The RelatedAgent filter is a JOIN rather than another WHERE clause,
	// because "involves this agent" is one fact spread over five places on
	// the event, and the party table is where it was normalised to. The
	// join is two index seeks — the party's covering index, then the log's
	// primary key — so the work scales with the number of MATCHES rather
	// than with the size of the log. See schema/0016.
	joined := q.RelatedAgent != ""
	col = func(name string) string {
		if joined {
			return "crewlet_events." + name
		}
		return name
	}

	where = []string{col("event_time") + " >= ?"}
	args = []any{EncodeTime(floorAt.Add(-EventHistory))}
	addEq := func(name, val string) {
		if val != "" {
			where = append(where, col(name)+" = ?")
			args = append(args, val)
		}
	}
	// A COLUMN WHOSE INDEX IS PARTIAL takes its index's own predicate as a
	// second term, which is redundant to the answer and is the only thing
	// that lets the planner use the index at all: it proves a query implies
	// `x <> ''` only when the query SAYS so, never from `x = ?` with a bound
	// value it cannot see. Without the term every one of these filters
	// walked the primary key newest-first until it had a page — for an item,
	// a unit of work or a channel with fewer rows than a page, the whole
	// thirty-day log (measured with EXPLAIN QUERY PLAN; see
	// TestEveryPartiallyIndexedFilterSeeksItsIndex).
	addIndexed := func(name, val string) {
		if val != "" {
			where = append(where, col(name)+" = ?", col(name)+" <> ''")
			args = append(args, val)
		}
	}
	addEq("event_type", q.Type)
	addEq("source", q.Source)
	addEq("category", q.Category)
	addEq("trace_id", q.TraceID)
	if q.Actor != "" && q.HideEmailActors {
		// TWO HALVES, each naming the column it goes by, so that each seeks its index.
		emails := emailsExpr(col)
		where = append(where, "("+col("actor")+" = ? AND NOT "+emails+" OR "+col("source")+" = ? AND "+emails+")")
		args = append(args, q.Actor, q.Actor)
	} else {
		addEq("actor", q.Actor)
	}
	addEq("agent_id", q.AgentID)
	addEq("turn_id", q.TurnID)
	addIndexed("work_key", q.WorkKey)
	addIndexed("work_item", q.WorkItem)
	addIndexed("meet_id", q.MeetID)
	addIndexed("answered_by", q.AnsweredBy)
	if q.Suspended != nil {
		// [suspendedExpr]'s own rule, qualified for whichever FROM this is.
		where = append(where, "COALESCE(json_extract("+col("payload")+", '$.suspended'), 0) = ?")
		flag := 0
		if *q.Suspended {
			flag = 1
		}
		args = append(args, flag)
	}
	if q.Failed != nil {
		expr, failedArgs := failedRow(col)
		if !*q.Failed {
			expr = "NOT " + expr
		}
		where = append(where, expr)
		args = append(args, failedArgs...)
	}
	if q.Marked {
		// A LITERAL, which is its partial index's own predicate: see addIndexed.
		where = append(where, col("step_marked")+" = 1")
	}
	if unfed := events.Unfed(); q.FeedOnly && len(unfed) > 0 {
		where = append(where, col("event_type")+" NOT IN ("+
			strings.TrimSuffix(strings.Repeat("?,", len(unfed)), ",")+")")
		for _, name := range unfed {
			args = append(args, name)
		}
	}
	// THE WINDOW, half-open, on the same column the keyset walks — so it
	// narrows the index range the read already scans rather than adding a
	// term the planner has to filter on.
	if !q.Since.IsZero() {
		where = append(where, col("event_time")+" >= ?")
		args = append(args, EncodeTime(q.Since))
	}
	if !q.Until.IsZero() {
		where = append(where, col("event_time")+" < ?")
		args = append(args, EncodeTime(q.Until))
	}

	from = "crewlet_events"
	if joined {
		from = `crewlet_events JOIN crewlet_event_parties
			ON crewlet_event_parties.event_time = crewlet_events.event_time
			AND crewlet_event_parties.event_id = crewlet_events.event_id`
		where = append(where, "crewlet_event_parties.party = ?")
		args = append(args, q.RelatedAgent)
	}
	return from, where, args, col
}

// List returns a page of events, newest first, ordered by (time, id)
// descending.
func (l *EventLog) List(ctx context.Context, q ListQuery) ([]EventRecord, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = DefaultListLimit
	}
	// ONE INSTANT FOR THE PAGE AND ITS SIBLINGS, so a related-agent page is
	// one set floored once: the siblings read the clock a query later, and a
	// trace straddling the floor kept its direct matches on the page while
	// the rows beside them that had just crossed it went missing.
	floorAt, err := askedFloor(q.FloorAt)
	if err != nil {
		return nil, err
	}
	query, args := q.listSQL(limit, floorAt)
	out, err := l.scanRows(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	if q.RelatedAgent != "" {
		siblings, err := l.traceSiblings(ctx, out, limit, floorAt)
		if err != nil {
			return nil, err
		}
		if q.FeedOnly {
			// A TRACE'S SIBLINGS CARRY NONE OF THE PAGE'S FILTERS — they
			// are the cause beside the effect — but a feed-only page is
			// the feed's rows, and a turn's trace holds every one of its
			// accounting records.
			siblings = slices.DeleteFunc(siblings, func(r EventRecord) bool {
				return events.KeptOutOfFeed(r.Type)
			})
		}
		out = mergeRelated(out, siblings, limit)
	}
	return out, nil
}

// listSQL is the statement [EventLog.List] runs for one page, and its
// arguments — a function of its own so the plan a filter gets can be read
// back for exactly the statement that runs (see
// TestEveryPartiallyIndexedFilterSeeksItsIndex). floorAt is the floor the
// page is asked at; see [ListQuery.predicate].
func (q ListQuery) listSQL(limit int, floorAt time.Time) (string, []any) {
	from, where, args, col := q.predicate(floorAt)
	joined := q.RelatedAgent != ""

	if q.Before != nil {
		// Keyset, not OFFSET: (event_time, event_id) is the primary key,
		// so it is unique and already in index order — no sort node, and
		// no drift as new rows land at the head while a reader pages
		// backwards.
		if q.Before.ID != "" {
			where = append(where,
				"("+col("event_time")+", "+col("event_id")+") < (?, ?)")
			args = append(args, EncodeTime(q.Before.Time), q.Before.ID)
		} else {
			where = append(where, col("event_time")+" < ?")
			args = append(args, EncodeTime(q.Before.Time))
		}
	}
	args = append(args, limit)

	// Every fragment joined into `where` is a compile-time constant; each
	// one's value travels as a bound parameter in args.
	query := "SELECT " + qualifiedListColumns(joined) +
		" FROM " + from + " WHERE " + strings.Join(where, " AND ") +
		" ORDER BY " + col("event_time") + " DESC, " + col("event_id") + " DESC LIMIT ?"
	return query, args
}

// traceSiblings fetches the other events in the traces a page of direct
// matches belongs to.
//
// A SECOND QUERY rather than a wider first one: an agent's work is CAUSED by
// something (a webhook, a notification, a schedule tick) that names the agent
// nowhere. Pulling in everything sharing a trace with a direct match puts the
// cause next to the effect, at one trace-index seek per trace on the page.
//
// Floored at floorAt, the floor the page itself was read at.
func (l *EventLog) traceSiblings(ctx context.Context, direct []EventRecord, limit int, floorAt time.Time) ([]EventRecord, error) {
	return l.TraceRows(ctx, TraceIDsOf(direct), limit, floorAt)
}

// TraceRows is the newest rows of any of these traces, newest first, up to
// limit — the sibling half of [ListQuery.RelatedAgent], asked on its own.
//
// Exported for the one caller that has to ask it SEPARATELY: a fleet, whose
// related-agent page is merged from several logs before anybody knows which
// traces it holds, and whose siblings sit in logs that held no direct match at
// all — the inbound webhook row lives on the node the delivery reached, and
// the agent work it caused on the node that holds the seat. Floored at floorAt
// (see [EventLog]) — the page's own instant, so the siblings are the same
// window as the matches they sit beside.
func (l *EventLog) TraceRows(ctx context.Context, traceIDs []string, limit int, floorAt time.Time) ([]EventRecord, error) {
	if len(traceIDs) == 0 {
		return []EventRecord{}, nil
	}
	if limit <= 0 {
		limit = DefaultListLimit
	}
	args := make([]any, 0, len(traceIDs)+2)
	for _, id := range traceIDs {
		args = append(args, id)
	}
	floor, err := historyFloor(floorAt)
	if err != nil {
		return nil, err
	}
	args = append(args, floor, limit)
	query := "SELECT " + listColumns + " FROM crewlet_events WHERE trace_id IN (?" +
		strings.Repeat(",?", len(traceIDs)-1) +
		") AND event_time >= ? ORDER BY event_time DESC, event_id DESC LIMIT ?"
	return l.scanRows(ctx, query, args...)
}

// TraceIDsOf is the distinct non-empty traces of some rows, in first-seen
// order.
func TraceIDsOf(rows []EventRecord) []string {
	out := make([]string, 0, len(rows))
	seen := make(map[string]struct{}, len(rows))
	for _, rec := range rows {
		if rec.TraceID == "" {
			continue
		}
		if _, dup := seen[rec.TraceID]; dup {
			continue
		}
		seen[rec.TraceID] = struct{}{}
		out = append(out, rec.TraceID)
	}
	return out
}

// mergeRelated folds the siblings into the direct matches, newest first.
func mergeRelated(direct, siblings []EventRecord, limit int) []EventRecord {
	seen := make(map[string]struct{}, len(direct)+len(siblings))
	out := make([]EventRecord, 0, len(direct)+len(siblings))
	for _, group := range [][]EventRecord{direct, siblings} {
		for _, rec := range group {
			if _, dup := seen[rec.ID]; dup {
				continue
			}
			seen[rec.ID] = struct{}{}
			out = append(out, rec)
		}
	}
	// The sibling pass appends in its own scan order, so the merged list is
	// no longer the newest-first order each query guaranteed. Same
	// (time, id) tiebreak as the queries, for the same reason.
	slices.SortStableFunc(out, func(a, b EventRecord) int {
		// BOTH KEYS DESCEND: newest instant first, and within one instant
		// the higher id first, so a page boundary falls in the same place
		// on every read.
		return cmp.Or(b.Time.Compare(a.Time), cmp.Compare(b.ID, a.ID))
	})
	return truncate(out, limit)
}

// Trace returns every event in a trace, OLDEST first, because a trace is read
// as a causal sequence rather than a feed. A caller that gets exactly
// MaxTraceEvents rows should say the view is truncated — and asks
// [EventLog.TraceEventCount] at the SAME floorAt, or the count is floored
// elsewhere than the rows it counts.
func (l *EventLog) Trace(ctx context.Context, traceID string, floorAt time.Time) ([]EventRecord, error) {
	return l.live().Trace(ctx, traceID, floorAt)
}

// Trace is [EventLog.Trace] read at this snapshot.
func (s EventSnapshot) Trace(ctx context.Context, traceID string, floorAt time.Time) ([]EventRecord, error) {
	floor, err := historyFloor(floorAt)
	if err != nil {
		return nil, err
	}
	return s.scanRows(ctx,
		"SELECT "+listColumns+" FROM crewlet_events "+
			"WHERE trace_id = ? AND event_time >= ? "+
			"ORDER BY event_time ASC, event_id ASC LIMIT ?",
		traceID, floor, MaxTraceEvents)
}

// Turn returns every event of one turn, OLDEST first.
//
// Ordered like a trace, forwards. A DIFFERENT set from the trace: one trace can
// span several turns, and a turn resumed on another node several traces.
//
// It stops at MaxTurnEvents rows (the trace's cap), or before the row that
// would take it past maxBytes ([RecordBytes]; cut says so). A caller that gets
// either says the view is truncated and reads [EventLog.TurnClosing] beside
// it: a forwards cut loses the turn's ENDING. Every read of one turn's view
// takes the SAME floorAt, or a row crossing the floor between two reads makes the
// count come back short of its rows.
func (l *EventLog) Turn(ctx context.Context, turnID string, maxBytes int, floorAt time.Time) (rows []EventRecord, cut bool,
	err error,
) {
	return l.live().Turn(ctx, turnID, maxBytes, floorAt)
}

// Turn is [EventLog.Turn] read at this snapshot.
func (s EventSnapshot) Turn(ctx context.Context, turnID string, maxBytes int, floorAt time.Time) (rows []EventRecord,
	cut bool, err error,
) {
	floor, err := historyFloor(floorAt)
	if err != nil {
		return nil, false, err
	}
	return s.scanPayloadsWithin(ctx, maxBytes,
		"SELECT "+listColumns+", payload FROM crewlet_events "+
			"WHERE turn_id = ? AND event_time >= ? "+
			"ORDER BY event_time ASC, event_id ASC LIMIT ?",
		turnID, floor, MaxTurnEvents)
}

// MaxTurnEvents bounds one turn's read.
const MaxTurnEvents = MaxTraceEvents

// TurnEventCount is how many rows one turn has in the window, whatever a
// capped read of it returned.
//
// Because "did the read reach the end" is NOT `len(rows) == cap`, and that
// inference is wrong on the one boundary it is asked about most: a turn of
// exactly MaxTurnEvents rows holds every row it has and would be reported
// cut. A view that recovers the turn's ending beside its opening widens the
// wrong answer rather than narrowing it — a turn a little past the cap ends
// up whole on the page under a banner saying part of it is missing — so the
// question is asked rather than guessed at, and only on the reads that
// filled. It is a range scan of the same (turn_id, event_time, event_id)
// index the read walked.
func (l *EventLog) TurnEventCount(ctx context.Context, turnID string, floorAt time.Time) (int, error) {
	return l.live().TurnEventCount(ctx, turnID, floorAt)
}

// TurnEventCount is [EventLog.TurnEventCount] read at this snapshot.
func (s EventSnapshot) TurnEventCount(ctx context.Context, turnID string, floorAt time.Time) (int, error) {
	return s.countEvents(ctx, "turn_id", turnID, floorAt)
}

// Meet returns every event of one meet (docs/concepts/meets.md), OLDEST
// first, payload included: a meet's messages are read for their words, which
// only their rows hold. It stops as [EventLog.Turn] does; a meet's rows are far
// fewer than the cap, so a cut read is a fault, and the caller says so.
func (l *EventLog) Meet(ctx context.Context, meetID string, maxBytes int, floorAt time.Time) (rows []EventRecord,
	cut bool, err error,
) {
	return l.live().Meet(ctx, meetID, maxBytes, floorAt)
}

// Meet is [EventLog.Meet] read at this snapshot.
func (s EventSnapshot) Meet(ctx context.Context, meetID string, maxBytes int, floorAt time.Time) (rows []EventRecord,
	cut bool, err error,
) {
	floor, err := historyFloor(floorAt)
	if err != nil {
		return nil, false, err
	}
	return s.scanPayloadsWithin(ctx, maxBytes, meetRowsSQL, meetID, floor, MaxMeetEvents)
}

// meetRowsSQL reads one meet's rows, oldest first, with the predicate of the
// meet's partial index for [countEventsSQL]'s reason.
const meetRowsSQL = "SELECT " + listColumns + ", payload FROM crewlet_events " +
	"WHERE meet_id = ? AND meet_id <> '' AND event_time >= ? " +
	"ORDER BY event_time ASC, event_id ASC LIMIT ?"

// MaxMeetEvents bounds one meet's read: the trace's cap, twice the ~220 rows a
// meet at each of its bounds writes (its call, seven seats' join or decline and
// leave, sixteen counted messages, ten of people's and a message and an answer of
// each of its eight after every one of those, some nine of the engine's, eight
// answers and its close). A message's wakes are no rows.
const MaxMeetEvents = MaxTraceEvents

// MeetEventCount is how many rows one meet has in the window, for
// [EventLog.TurnEventCount]'s reason.
func (l *EventLog) MeetEventCount(ctx context.Context, meetID string, floorAt time.Time) (int, error) {
	return l.live().MeetEventCount(ctx, meetID, floorAt)
}

// MeetEventCount is [EventLog.MeetEventCount] read at this snapshot.
func (s EventSnapshot) MeetEventCount(ctx context.Context, meetID string, floorAt time.Time) (int, error) {
	return s.countEvents(ctx, "meet_id", meetID, floorAt)
}

// TurnTraces is every trace one turn touched, in the order it first touched
// them.
//
// ASKED RATHER THAN DERIVED FROM THE ROWS, because of the cap above: a turn
// RESUMED on another node spans more than one trace, and a caller deriving the
// set from a capped read loses any trace whose events fell in the dropped
// middle, with nothing saying a second half exists.
//
// A DISTINCT walk of the same (turn_id, event_time, event_id) index, bounded by
// the same history window, a seek over one turn's range through a derived table
// (see [EventLog] and [turnTracesSQL]). Ordered by first appearance: the trace
// the turn started under comes first.
func (l *EventLog) TurnTraces(ctx context.Context, turnID string, floorAt time.Time) ([]TurnTrace, error) {
	return l.live().TurnTraces(ctx, turnID, floorAt)
}

// TurnTraces is [EventLog.TurnTraces] read at this snapshot.
func (s EventSnapshot) TurnTraces(ctx context.Context, turnID string, floorAt time.Time) ([]TurnTrace, error) {
	floorAt, err := askedFloor(floorAt)
	if err != nil {
		return nil, err
	}
	query, args := turnTracesSQL(turnID, floorAt)
	rows, err := s.q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read the traces of turn %s: %w", turnID, err)
	}
	defer func() { _ = rows.Close() }()

	out := []TurnTrace{}
	for rows.Next() {
		var id string
		var first int64
		if err := rows.Scan(&id, &first); err != nil {
			return nil, fmt.Errorf("store: scan the traces of turn %s: %w", turnID, err)
		}
		out = append(out, TurnTrace{TraceID: id, FirstAt: DecodeTime(first)})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read the traces of turn %s: %w", turnID, err)
	}
	return out, nil
}

// turnTracesSQL is the statement [EventLog.TurnTraces] runs and its arguments,
// a function of its own so its plan can be read back for exactly the statement
// that runs (TestEveryGroupedReadSeeksItsFiltersIndex).
//
// THE TURN'S ROWS ARE SELECTED IN A DERIVED TABLE and grouped outside it. Over
// the table itself this GROUP BY was planned as a range of the primary key from
// the history floor up — every row of the thirty-day log, on every turn page,
// on every node — under a doc comment promising a seek.
func turnTracesSQL(turnID string, floorAt time.Time) (string, []any) {
	return "SELECT trace_id, MIN(event_time) AS first_at FROM (" +
			"SELECT trace_id, event_time FROM crewlet_events " +
			"WHERE turn_id = ? AND event_time >= ?) " +
			"WHERE trace_id != '' GROUP BY trace_id ORDER BY first_at ASC, trace_id ASC",
		[]any{turnID, EncodeTime(floorAt.Add(-EventHistory))}
}

// TurnNodes is every node that published any of one turn's rows this log
// holds, sorted: where the turn RAN, as far as this log knows.
//
// ASKED OF THE ROWS, NEVER OF THE STORE THAT ANSWERED: a data node keeps a
// stateless node's events in custody (ADR-0025), so holding the turn's rows does
// not say the turn ran here. And not derived from a capped read, for
// [EventLog.TurnTraces]' reason. A DISTINCT walk of the turn's index range
// through a derived table ([turnTracesSQL]); a row with no origin is left out
// rather than named as a node called "".
func (l *EventLog) TurnNodes(ctx context.Context, turnID string, floorAt time.Time) ([]string, error) {
	return l.live().TurnNodes(ctx, turnID, floorAt)
}

// TurnNodes is [EventLog.TurnNodes] read at this snapshot.
func (s EventSnapshot) TurnNodes(ctx context.Context, turnID string, floorAt time.Time) ([]string, error) {
	floorAt, err := askedFloor(floorAt)
	if err != nil {
		return nil, err
	}
	query, args := turnNodesSQL(turnID, floorAt)
	rows, err := s.q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read the nodes of turn %s: %w", turnID, err)
	}
	defer func() { _ = rows.Close() }()

	out := []string{}
	for rows.Next() {
		var node string
		if err := rows.Scan(&node); err != nil {
			return nil, fmt.Errorf("store: scan the nodes of turn %s: %w", turnID, err)
		}
		out = append(out, node)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read the nodes of turn %s: %w", turnID, err)
	}
	return out, nil
}

// turnNodesSQL is the statement [EventLog.TurnNodes] runs and its arguments,
// a function of its own so its plan can be read back for exactly the statement
// that runs (TestEveryGroupedReadSeeksItsFiltersIndex).
func turnNodesSQL(turnID string, floorAt time.Time) (string, []any) {
	return "SELECT DISTINCT node FROM (" +
			"SELECT node FROM crewlet_events " +
			"WHERE turn_id = ? AND event_time >= ?) " +
			"WHERE node != '' ORDER BY node ASC",
		[]any{turnID, EncodeTime(floorAt.Add(-EventHistory))}
}

// TurnTrace is one trace a turn touched and when it first did.
//
// THE INSTANT TRAVELS WITH THE ID because the order is a property of every log
// the turn wrote to: a turn resumed on another node has a trace on each, and
// only the instants say which came first once the two lists meet.
type TurnTrace struct {
	TraceID string    `json:"trace_id"`
	FirstAt time.Time `json:"first_at"`
}

// TraceEventCount is the same question about a trace. See [EventLog.TurnEventCount].
func (l *EventLog) TraceEventCount(ctx context.Context, traceID string, floorAt time.Time) (int, error) {
	return l.live().TraceEventCount(ctx, traceID, floorAt)
}

// TraceEventCount is [EventLog.TraceEventCount] read at this snapshot.
func (s EventSnapshot) TraceEventCount(ctx context.Context, traceID string, floorAt time.Time) (int, error) {
	return s.countEvents(ctx, "trace_id", traceID, floorAt)
}

// countEvents counts one id's rows inside the history window.
//
// The COLUMN is chosen from this file's own callers and never from a
// parameter a request can reach: it is interpolated into the statement, which
// is the one place in this package where that would be an injection rather
// than a convenience.
func (s EventSnapshot) countEvents(ctx context.Context, column, id string, floorAt time.Time) (int, error) {
	switch column {
	case "turn_id", "trace_id", "meet_id":
	default:
		return 0, fmt.Errorf("store: count events: %q is not a countable column", column)
	}
	floor, err := historyFloor(floorAt)
	if err != nil {
		return 0, err
	}
	var n int
	err = s.q.QueryRowContext(ctx, countEventsSQL(column), id, floor).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("store: count events: %w", err)
	}
	return n, nil
}

// countEventsSQL counts one id's rows of column. A meet's column takes its
// partial index's own predicate (node/0088), redundant to the count and the
// only thing that lets the planner seek the index ([ListQuery]'s addIndexed).
func countEventsSQL(column string) string {
	where := column + " = ?"
	if column == "meet_id" {
		where += " AND meet_id <> ''"
	}
	return "SELECT COUNT(*) FROM crewlet_events WHERE " + where + " AND event_time >= ?"
}

// TurnClosing returns the NEWEST rows of one turn, oldest first among
// themselves, with their payloads.
//
// For what a capped [EventLog.Turn] read loses: a long turn loses its ENDING,
// where `agent_turn_completed` and `turn_completed` carry the outcome, the wall
// clock and the plan summary; without them a view looks unfinished.
//
// NOT folded into Turn: a method silently returning a head and a tail would
// make every caller's row count stop meaning what it says. The view asks both
// and merges. The rows may OVERLAP the head on a turn that only just reached
// the cap, so a caller merges on the event id rather than concatenating. Like
// Turn it stops at maxBytes, the newest row always kept.
func (l *EventLog) TurnClosing(ctx context.Context, turnID string, limit, maxBytes int, floorAt time.Time) ([]EventRecord,
	error,
) {
	return l.live().TurnClosing(ctx, turnID, limit, maxBytes, floorAt)
}

// TurnClosing is [EventLog.TurnClosing] read at this snapshot.
func (s EventSnapshot) TurnClosing(ctx context.Context, turnID string, limit, maxBytes int, floorAt time.Time) ([]EventRecord,
	error,
) {
	if limit <= 0 {
		// ALLOCATED, like every other list read here — asking for no rows is
		// still a read that succeeded, and the contract on [EventLog] does
		// not have a second exception. Reachable only from a caller passing
		// a computed limit; today's one caller passes a constant.
		return []EventRecord{}, nil
	}
	floor, err := historyFloor(floorAt)
	if err != nil {
		return nil, err
	}
	out, _, err := s.scanPayloadsWithin(ctx, maxBytes,
		"SELECT "+listColumns+", payload FROM crewlet_events "+
			"WHERE turn_id = ? AND event_time >= ? "+
			"ORDER BY event_time DESC, event_id DESC LIMIT ?",
		turnID, floor, limit)
	if err != nil {
		return nil, err
	}
	slices.Reverse(out)
	return out, nil
}

// ByID returns one event WITH its payload, or ErrNotFound.
//
// A caller holding only an id has no time to seek with, so this seeks the id
// index and takes the newest match: see [byIDSQL]. THROUGH THE SHARED SCANNER
// although it wants one row, so `listColumns` and the destination list agree in
// one place ([EventLog.scanPayloads]).
//
// FLOORED LIKE EVERY OTHER READ, at floorAt (see [EventLog]). Rows below
// [EventHistory] are the sweep's slack ([EventRetention] keeps a day, a lapsed
// singleton any age). Unfloored, a link past the horizon resolves on a node
// that has not swept and not on one that has, onto an event whose floored trace
// and turn read empty.
func (l *EventLog) ByID(ctx context.Context, id string, floorAt time.Time) (EventRecord, error) {
	floorAt, err := askedFloor(floorAt)
	if err != nil {
		return EventRecord{}, err
	}
	query, args := byIDSQL(id, floorAt)
	recs, err := l.scanPayloads(ctx, query, args...)
	if err != nil {
		return EventRecord{}, fmt.Errorf("store: read event %s: %w", id, err)
	}
	if len(recs) == 0 {
		return EventRecord{}, fmt.Errorf("%w: event %s", ErrNotFound, id)
	}
	return recs[0], nil
}

// byIDSQL is the statement [EventLog.ByID] runs, a function so its plan is read
// back (TestALookupByIDSeeksTheIDIndex).
//
// BOTH `event_time` TERMS CARRY A UNARY PLUS, hiding the column from the
// planner so the only term it can seek on is the id (`crewlet_events_id_idx`,
// schema/0001). Unadorned, the planner uses the primary key `event_time` leads:
// walking the whole log newest first for an old id or dead link, or reading the
// floor as a RANGE intersected with the id index (`MULTI-INDEX AND`), linear in
// the window (4 ms a lookup against 0.2 ms on 60,000 rows). The floor still
// applies, to the rows the seek returns.
func byIDSQL(id string, floorAt time.Time) (string, []any) {
	return "SELECT " + listColumns + ", payload FROM crewlet_events " +
			"WHERE event_id = ? AND +event_time >= ? ORDER BY +event_time DESC LIMIT 1",
		[]any{id, EncodeTime(floorAt.Add(-EventHistory))}
}

// Purge deletes events past EventRetention and reports how many went.
//
// It takes no window: the retention is derived from the read floor. It takes
// the fleet's time, and a row goes only once surely older than the retention
// on it ([fleettime.Clock.StartsAgedAt]), the edge every read floor counts
// back from, so the day of slack between them holds on any node (ADR-0203).
//
// It deletes in batches, each its own autocommit statement: one DELETE over a
// multi-day overhang holds the single writer throughout, and the event Append
// runs INLINE in the publishing goroutine, which drops the event with a warning
// once busy_timeout runs out. Batching lets live appends interleave. In steady
// state the overhang is one batch.
func (l *EventLog) Purge(ctx context.Context, fleet fleettime.Clock) (int64, error) {
	cutoff := EncodeTime(fleet.StartsAgedAt().Add(-EventRetention))
	// THE PARTY INDEX GOES FIRST, and on its own horizon rather than per
	// batch: it indexes this table, so a row of it that outlives its event
	// is a primary-key seek that finds nothing — and left unswept it would
	// grow for the life of the deployment while the thing it points at is
	// swept every tick. Deleted ahead of the events so the window where a
	// party row has no event is the short one, rather than the reverse,
	// where an event would briefly be invisible to the filter that reads
	// them. See schema/0016.
	if _, err := l.db.sql.ExecContext(ctx,
		"DELETE FROM crewlet_event_parties WHERE event_time < ?", cutoff,
	); err != nil {
		return 0, fmt.Errorf("store: purge event parties: %w", err)
	}
	// AND THE SPEND BY DAY, on the same horizon: it indexes this table's
	// spend records. See node/0079.
	if _, err := l.db.sql.ExecContext(ctx,
		"DELETE FROM crewlet_spend_days WHERE event_time < ?", cutoff,
	); err != nil {
		return 0, fmt.Errorf("store: purge spend days: %w", err)
	}
	// AND THE ORIGIN INDEX, on the same horizon for the same reason: it
	// indexes this table's turn-start records. See node/0059.
	if _, err := l.db.sql.ExecContext(ctx,
		"DELETE FROM crewlet_turn_origins WHERE event_time < ?", cutoff,
	); err != nil {
		return 0, fmt.Errorf("store: purge turn origins: %w", err)
	}
	// AND THE CUSTODY BATCHES THIS NODE SETTLED, on the same horizon
	// counted from the settle ON THIS NODE'S OWN CLOCK, which stamped it
	// ([now]): a record exists to turn away a redelivery of its batch (see
	// [EventLog.WriteCustody]), which a group makes when an acknowledgement
	// was lost — within the delivery's own retries, minutes after the
	// settle, and never a retention window later.
	settled := EncodeTime(now().Add(-EventRetention)) //fleettime:local this node stamped settled_at
	if _, err := l.db.sql.ExecContext(ctx,
		"DELETE FROM custody_settled WHERE settled_at < ?", settled,
	); err != nil {
		return 0, fmt.Errorf("store: purge settled custody batches: %w", err)
	}
	// AND THE CUT OF EVERY USAGE DAY that ended before the same horizon: the
	// usage publisher never derives a day older than the read floor again,
	// so its recorded window ([DB.PinUsageDay]) answers nothing any more.
	if _, err := l.db.sql.ExecContext(ctx,
		"DELETE FROM usage_day_windows WHERE end_at < ?", cutoff,
	); err != nil {
		return 0, fmt.Errorf("store: purge the cuts of old usage days: %w", err)
	}
	var total int64
	for {
		res, err := l.db.sql.ExecContext(ctx,
			`DELETE FROM crewlet_events WHERE rowid IN (
				SELECT rowid FROM crewlet_events WHERE event_time < ? LIMIT ?)`,
			cutoff, EventPurgeBatch)
		if err != nil {
			return total, fmt.Errorf("store: purge events: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, fmt.Errorf("store: purge events count: %w", err)
		}
		total += n
		if n < EventPurgeBatch {
			return total, nil
		}
	}
}

func (l *EventLog) scanRows(ctx context.Context, query string, args ...any) ([]EventRecord, error) {
	return l.live().scanRows(ctx, query, args...)
}

func (s EventSnapshot) scanRows(ctx context.Context, query string, args ...any) ([]EventRecord, error) {
	rows, _, err := s.scan(ctx, false, 0, query, args...)
	return rows, err
}

// scanPayloads is scanRows for a query whose SELECT ends in `payload`.
//
// Kept as one scanner behind a flag rather than two: the column list and the
// Scan call have to agree, and two copies of that agreement is exactly how a
// column added to `listColumns` comes to be read into the wrong field by one
// of them.
func (l *EventLog) scanPayloads(ctx context.Context, query string, args ...any) ([]EventRecord, error) {
	return l.live().scanPayloads(ctx, query, args...)
}

func (s EventSnapshot) scanPayloads(ctx context.Context, query string, args ...any) ([]EventRecord, error) {
	rows, _, err := s.scan(ctx, true, 0, query, args...)
	return rows, err
}

// scanPayloadsWithin is scanPayloads stopped before the row that would take
// what it holds past maxBytes ([RecordBytes]), the first row always kept; cut
// reports that it stopped there, so rows lie past those it returns.
func (s EventSnapshot) scanPayloadsWithin(ctx context.Context, maxBytes int, query string,
	args ...any,
) (rows []EventRecord, cut bool, err error) {
	return s.scan(ctx, true, maxBytes, query, args...)
}

// scan reads query's rows; maxBytes, when positive, stops it as
// [EventSnapshot.scanPayloadsWithin] says.
func (s EventSnapshot) scan(ctx context.Context, withPayload bool, maxBytes int, query string,
	args ...any,
) ([]EventRecord, bool, error) {
	rows, err := s.q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, fmt.Errorf("store: query events: %w", err)
	}
	defer func() { _ = rows.Close() }()

	// ALLOCATED EMPTY, never nil. Every one of these reads has a JSON surface
	// above it, and that is the only place the two differ: a nil slice
	// marshals as `null` and an empty one as `[]`, so a client doing the
	// obvious thing with the answer — reading `.length`, iterating it — gets a
	// crash for "nothing matched" and a working screen for everything else.
	// The Trace screen answered "not found" for every empty trace on exactly
	// that, and patching it at the one answer that noticed left the same nil
	// reaching six other reads. There is nothing a caller can do with the
	// distinction here that `len` does not already do.
	out := []EventRecord{}
	held := 0
	for rows.Next() {
		var rec EventRecord
		var micros int64
		var tagJSON, refs, payload string
		dest := []any{&micros, &rec.ID, &rec.Type, &rec.Source,
			&rec.Category, &rec.Summary, &refs, &rec.Actor, &rec.TraceID,
			&rec.SpanID, &rec.ParentSpanID, &tagJSON, &rec.WorkKey, &rec.Node, &rec.Tokens, &rec.Calls}
		if withPayload {
			dest = append(dest, &payload)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, false, fmt.Errorf("store: scan event: %w", err)
		}
		finishRecord(&rec, micros, tagJSON)
		rec.Refs = refsOf(refs)
		if withPayload {
			rec.Payload = json.RawMessage(payload)
		}
		size := RecordBytes(rec)
		if maxBytes > 0 && len(out) > 0 && held+size > maxBytes {
			return out, true, nil
		}
		held += size
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("store: iterate events: %w", err)
	}
	return out, false, nil
}

// RecordBytes is the text a record holds: its payload and every string it
// carries, refs and tags included. What a byte-bounded read of the log
// ([EventLog.Turn], [EventLog.Phases]) counts against its bound.
func RecordBytes(rec EventRecord) int {
	n := len(rec.Payload) + len(rec.ID) + len(rec.Type) + len(rec.Source) + len(rec.Category) +
		len(rec.Summary) + len(rec.Actor) + len(rec.TraceID) + len(rec.SpanID) + len(rec.ParentSpanID) +
		len(rec.WorkKey) + len(rec.AgentID) + len(rec.MeetID) + len(rec.Node)
	for _, r := range rec.Refs {
		n += len(r.Kind) + len(r.ID) + len(r.Text)
	}
	for k, v := range rec.Tags {
		n += len(k) + len(v)
	}
	return n
}

// finishRecord fills in the fields derived from the raw columns.
func finishRecord(rec *EventRecord, micros int64, tagJSON string) {
	rec.Time = DecodeTime(micros)
	tags := map[string]string{}
	// A tags blob that will not decode costs the failure flag and the
	// related-agent match for that one row; it must not cost the row. This
	// is deliberate: the alternative — failing the page — hides every
	// event around the malformed one too.
	if err := json.Unmarshal([]byte(tagJSON), &tags); err != nil {
		tags = map[string]string{}
	}
	rec.Tags = tags
	rec.AgentID = tags["agent_id"]
	rec.MeetID = tags["meet_id"]
	rec.Emails = executorkeep.EmailHeld(tags[EmailsTagKey])
	rec.Failed = types.Failed(rec.Type, false, tags["failed"] == "true")
}

// refsColumn is what the refs column holds for refs: their JSON, or "" for
// none, so a row that names nothing costs the column nothing.
func refsColumn(refs []named.Ref) string {
	if len(refs) == 0 {
		return ""
	}
	out, err := json.Marshal(refs)
	if err != nil {
		return ""
	}
	return string(out)
}

// refsOf reads the refs column back. A blob that will not decode costs the
// row its references, never the row: it still says what happened in words.
func refsOf(column string) []named.Ref {
	if column == "" {
		return nil
	}
	var refs []named.Ref
	if err := json.Unmarshal([]byte(column), &refs); err != nil {
		return nil
	}
	return refs
}

// seatTagKeys are the tag keys that name a SEAT of this company by a handle
// wherever they appear — a record's asking and addressed seats, the one that
// closed it, and the seat a vendor delivery was addressed to — so each resolves
// to a party of the event. See [partiesOf] for why `sender` and `agent_role`,
// a name, are not here at all.
var seatTagKeys = []string{"requester", "target", "recipient", "closed_by"}

func truncate(recs []EventRecord, limit int) []EventRecord {
	if limit > 0 && len(recs) > limit {
		return recs[:limit]
	}
	return recs
}

// PhaseTokenQuery selects the phase records a spend breakdown aggregates.
type PhaseTokenQuery struct {
	// SinceDays is the window, in whole days back from the instant the
	// read is measured from (see [EventLog.PhaseTokens]). Zero or less
	// takes DefaultPhaseTokenDays.
	SinceDays int

	// Since and Until name the window as INSTANTS, which SinceDays cannot:
	// a time-range control produces two edges, and a cost explorer's
	// compare-to-previous asks for the window immediately before the one on
	// screen — neither of which is "N days back from now".
	//
	// Since at its zero value falls back to SinceDays. Until at its zero
	// value is unbounded, and it is EXCLUSIVE, so two adjacent windows
	// share their boundary instant without double-counting it.
	//
	// Since is floored at MaxPhaseTokenDays back whichever way it was
	// named: a request further back cannot return more rows, and honouring
	// it would make a scan of the whole table look like a supported query.
	Since time.Time
	Until time.Time

	// AgentID restricts the rollup to one seat, by the agent id every phase
	// row promotes. Empty is the whole org. Never the role name beside it,
	// which two seats may share.
	AgentID string

	// Limit keeps only the newest Limit records of the window. Zero or less
	// is the WHOLE window, and that is what a rollup must ask for: see the
	// note below on why the rollup has no row cap, since a total folded from
	// a truncated window is an undercount that reads as an underspend.
	//
	// It exists for a caller that RETAINS only a bounded tail anyway, which
	// is the live projection's startup seed: without it a day busier than
	// the projection's record cap was read in full, into memory, inside the
	// seed's time budget, only to be cut down to that cap on arrival.
	Limit int

	// FloorAt and At are the instants the window is cut against, ONE reading
	// of the fleet's time ([asked]), both required: SinceDays, the
	// [MaxPhaseTokenDays] floor and the history's count back from FloorAt;
	// an unbounded top edge means At.
	//
	// FIELDS for [ListQuery.At]'s reason: a fleet pins the window on the
	// asker's reading and every node must floor it there rather than at its
	// own clock. The asker's Since is already floored at ITS reading; floored
	// again at a peer's later one, every record between the two floors was
	// dropped from a window the answer said it covered.
	FloorAt, At time.Time

	// Before resumes a read below a record already held: only records
	// strictly older than it in the read's own (event_time, event_id)
	// order. Nil reads from the top of the window.
	//
	// A KEYSET, for the reason [ListQuery.Before] is one: records share a
	// microsecond in a burst, and a cursor on the instant alone skips or
	// repeats whatever collided with it — and a repeated spend record is a
	// double count.
	Before *Cursor
}

// Window reports the instants this query actually covers, after the floor:
// counted back from floorAt and capped at `at`, the query's own pinned pair
// ([PhaseTokenQuery.At]) when the caller is answering a pinned question.
//
// Exported because the CALLER labels the answer: a heading with the window
// asked for over rows from the window served is a lie, so the clamp lives
// where the floor is defined. The caller pins the query to the same pair it
// passes here, making heading and rows one evaluation.
//
// TOTAL IN BOTH EDGES: an unbounded top edge reports `at`, not the zero time:
// an axis runs to now rather than to the newest record (a quiet company has
// empty buckets), and a rollup must say which instant it counted through.
func (q PhaseTokenQuery) Window(floorAt, at time.Time) (since, until time.Time) {
	floor := floorAt.Add(-time.Duration(MaxPhaseTokenDays) * 24 * time.Hour)
	since = q.Since
	if since.IsZero() {
		days := q.SinceDays
		if days <= 0 {
			days = DefaultPhaseTokenDays
		}
		since = floorAt.Add(-time.Duration(days) * 24 * time.Hour)
	}
	if since.Before(floor) {
		since = floor
	}
	until = q.Until
	if until.IsZero() {
		until = at
	}
	// An inverted window is a caller error that must not read as a quiet
	// company: it collapses to an empty one at the later edge, so the
	// answer covers nothing and SAYS it covers nothing.
	if until.Before(since) {
		since = until
	}
	return since.UTC(), until.UTC()
}

const (
	// DefaultPhaseTokenDays is the window a caller that named none gets.
	//
	// A week: long enough to cover "what did last week cost", short
	// enough that the scan stays inside the index's recent pages. The
	// dashboard's own default matches it, so an unparameterised REST call
	// and an unparameterised socket query answer the same question.
	DefaultPhaseTokenDays = 7

	// MaxPhaseTokenDays bounds what a caller may ask for.
	//
	// Thirty days, matching the retention this table is swept on: asking
	// for more cannot return more, and accepting the request would make a
	// scan of the whole table look like a supported query.
	MaxPhaseTokenDays = 30

	// THERE IS NO ROW CAP ON THE ROLLUP, and its absence is the point.
	//
	// The numbers are columns (schema/0015, 0032), so a row is a few narrow
	// values and the whole window folds. A cap would silently undercount
	// spend for any org past it, which reads as an underspend.
)

// The price is the one value still read from the PAYLOAD, deliberately: one
// backend sets it on a minority of records, so a column would be NULL almost
// everywhere. json_extract runs only on rows the predicates keep.
//
// EVERY SPEND TYPE ([spendTypes]); a PERSON's auxiliary spend names no agent or
// role and carries their seat's role as payload `actor_role`, which the
// per-seat breakdown names it by. The person is the envelope's ACTOR.
//
// ONE TYPE PER STATEMENT, `event_type = ?` beside the window's edges, a range
// of the type's index: `IN (…)` reads every row of the type and applies the
// window afterwards (see [OutcomeQuery.countSQL]). [EventLog.PhaseTokens] runs
// it once per type, in one snapshot.
const phaseTokenSQL = `
SELECT event_time, event_id, agent_id,
       CASE WHEN agent_role = '' AND event_type = 'auxiliary_spend'
            THEN COALESCE(json_extract(payload, '$.actor_role'), '')
            ELSE agent_role END,
       CASE WHEN agent_id = '' AND event_type = 'auxiliary_spend' THEN actor ELSE '' END,
       phase, worker, model, turn_id, work_key, iteration,
       input_tokens, output_tokens, total_tokens,
       cache_read_tokens, cache_write_tokens, provider_key,
       COALESCE(json_extract(payload, '$.cost_usd'), 0),
       calls, spend_stage, spend_gap
FROM crewlet_events
WHERE event_type = ? AND event_time >= ?`

// AgentPhaseLimit bounds a seat's phase history.
//
// Sized to the screen, not the table: each row carries the phase's prompts and
// whole response verbatim. The dashboard keeps its own cap at the same number.
//
// A PHASE'S RECORD AND A LAUNCH'S ([phaseRecordTypes]); an auxiliary record is
// deliberately neither: it is a SUM of calls with no prompt or response, and a
// compaction's burst would push a seat's real model calls off its first page.
const AgentPhaseLimit = 50

// phaseRecordTypes are what a phase list answers with: each phase's own
// record, and each launch of an executor's run as its collection read it — the
// executor round's work, which carries what the run spent and the report it
// wrote, and which a reader draws inside that round. A launch is no phase, so
// it is named here rather than found by a phase word.
var phaseRecordTypes = []string{phaseCompleted, launchSpendType}

// phaseListSQL is one record type's rows of a phase list, the seat's or the
// company's — see [EventLog.phaseList].
//
// The event_time floor is EventHistory, as in every read of this table: the
// hard bottom of paging. Without it a read answers below it (EventRetention's
// day of slack, and rows of any age on a node not sweeping), so a seat's page
// would show turns the company-wide Phases read excludes.
const phaseListSQL = `
SELECT ` + listColumns + `, payload
FROM crewlet_events
WHERE event_type = ? AND event_time >= ?`

// phaseListCursorSQL is the same read, one page older.
//
// Keyset on (event_time, event_id) rather than OFFSET, for the reason every
// other paged read here gives: the pair is the primary key, so it is unique and
// already in index order — no sort node, and no drift as new phases land at the
// head while a reader pages backwards.
const phaseListCursorSQL = ` AND (event_time, event_id) < (?, ?)`

const phaseListOrderSQL = ` ORDER BY event_time DESC, event_id DESC LIMIT ?`

// AgentPhases returns one seat's durable per-phase records, newest first,
// PAYLOAD INCLUDED.
//
// The seat page's LLM-invocation list. A separate method rather than a flag on
// ListQuery because of the payload: the feed's listing never selects it (a page
// of events with every payload is what makes a live screen slow).
//
// Matched on the seat's AGENT ID alone: a role name is prose two seats may
// share. The durable records ([phaseRecordTypes]) only; agent_turn_progress is
// stream-only, so history is exactly the calls that finished.
//
// more reports phases past this page ([pastPage]; maxBytes: [EventLog.phaseList]).
func (l *EventLog) AgentPhases(ctx context.Context, agentID string, maxBytes int, before *Cursor, floorAt time.Time) (
	rows []EventRecord, more bool, err error,
) {
	// An EMPTY id names no seat, and bound as one it would match every row
	// that carries none — every non-agent event in the window.
	if agentID == "" {
		return nil, false, nil
	}
	return l.phaseList(ctx, agentID, AgentPhaseLimit, maxBytes, before, floorAt)
}

// Phases returns the COMPANY's durable per-phase records, newest first,
// PAYLOAD INCLUDED.
//
// The same read as AgentPhases with the seat filter lifted, and a read of its
// own rather than a flag on ListQuery for the reason AgentPhases gives.
//
// `agentID` narrows to ONE SEAT, by the id every node derives for it
// ([org.DeriveAgentID]), the promoted `agent_id` column [ListQuery.AgentID]
// reads; empty means the company. Not a role name: seats may share one, and a
// rename changes it while the history keeps the old one. more reports that
// records exist past this page — see [pastPage]. A page stops at maxBytes
// too, as [EventLog.phaseList] says.
func (l *EventLog) Phases(ctx context.Context, agentID string, limit, maxBytes int, before *Cursor, floorAt time.Time) (
	rows []EventRecord, more bool, err error,
) {
	if limit <= 0 || limit > MaxPhasePage {
		limit = MaxPhasePage
	}
	return l.phaseList(ctx, agentID, limit, maxBytes, before, floorAt)
}

// phaseList is a page of `limit` phase records ([phaseRecordTypes]), newest
// first, payload included: one seat's where agentID names it and the
// company's where it is empty, below `before`, over the history at floorAt.
//
// ONE STATEMENT PER RECORD TYPE, in ONE SNAPSHOT, merged here. Each is the
// single-type read the type's index answers in order, stopped one row past the
// page, so a page costs a page and a row of each type however long the history
// is. As one `event_type IN (…)` the planner would sort every row of both
// types, payloads and all. One snapshot makes the page and its past-the-page
// row one reading of the log. Each statement and the page stop at maxBytes
// ([RecordBytes]), the first row always kept; [phasesWithin] says how.
func (l *EventLog) phaseList(ctx context.Context, agentID string, limit, maxBytes int, before *Cursor,
	floorAt time.Time,
) ([]EventRecord, bool, error) {
	floor, unasked := historyFloor(floorAt)
	if unasked != nil {
		return nil, false, unasked
	}
	var rows []EventRecord
	var cutAt []EventRecord
	err := l.Snapshot(ctx, func(s EventSnapshot) error {
		// AFRESH ON EVERY ATTEMPT: a snapshot that met a conflict runs
		// this again, and a page kept from the attempt it abandoned would
		// be counted twice.
		rows, cutAt = rows[:0], cutAt[:0]
		for _, kind := range phaseRecordTypes {
			query := phaseListSQL
			args := []any{kind, floor}
			if agentID != "" {
				query += ` AND agent_id = ?`
				args = append(args, agentID)
			}
			if before != nil && before.ID != "" {
				query += phaseListCursorSQL
				args = append(args, EncodeTime(before.Time), before.ID)
			}
			query += phaseListOrderSQL
			args = append(args, limit+1)
			page, cut, err := s.scanPayloadsWithin(ctx, maxBytes, query, args...)
			if err != nil {
				return err
			}
			if cut {
				cutAt = append(cutAt, page[len(page)-1])
			}
			rows = append(rows, page...)
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	// THE ORDER EACH STATEMENT READ IN, across all of them: the instant as
	// the column holds it, then the id, both descending — the primary key's
	// own order, which the cursor a later page resumes from is cut in.
	slices.SortFunc(rows, newerFirst)
	rows, cut := phasesWithin(rows, cutAt, maxBytes)
	rows, more := pastPage(rows, limit)
	return rows, more || cut, nil
}

// newerFirst orders phase records as a page lists them: the instant as the
// column holds it, then the id, both descending.
func newerFirst(a, b EventRecord) int {
	return cmp.Or(cmp.Compare(EncodeTime(b.Time), EncodeTime(a.Time)), cmp.Compare(b.ID, a.ID))
}

// phasesWithin cuts a phase page, merged newest first, to what its byte bound
// holds, and reports whether it cut. A statement that stopped at the bound
// (its last row in cutAt) leaves unread rows older than that row, which may
// be newer than another statement's rows, so the page ends at the newest such
// row: past it the page could skip a record. Then what the page holds is held
// to maxBytes itself, the first row always kept, since the statements' rows
// together may pass it.
func phasesWithin(rows, cutAt []EventRecord, maxBytes int) ([]EventRecord, bool) {
	cut := false
	for _, last := range cutAt {
		if i := slices.IndexFunc(rows, func(r EventRecord) bool { return newerFirst(last, r) < 0 }); i >= 0 {
			rows, cut = rows[:i], true
		}
	}
	held := 0
	for i, r := range rows {
		if held += RecordBytes(r); maxBytes > 0 && i > 0 && held > maxBytes {
			return rows[:i], true
		}
	}
	return rows, cut || len(cutAt) > 0
}

// pastPage cuts a read that asked for ONE ROW MORE than its page back to the
// page, and reports whether that row existed: whether anything lies past the
// page.
//
// ASKED, NEVER INFERRED FROM A FULL PAGE: "the page filled, so there may be
// more" is wrong exactly when the history is a multiple of the page size. The
// extra row comes from the same statement, so it is the same snapshot as the
// page; a second query could see a row the page did not. A payload-carrying
// row costs one row's payload, the price of an exact answer.
func pastPage[T any](rows []T, limit int) ([]T, bool) {
	if len(rows) > limit {
		return rows[:limit], true
	}
	return rows, false
}

// MaxPhasePage bounds one page of company-wide phase records.
//
// Lower than the event feed's 400: each of these carries a phase's prompts and
// its whole response verbatim, so the limit is set by the size of a row rather
// than by how many a screen can show.
const MaxPhasePage = 60

// PhaseTokens returns the spend records inside a window: every phase's, every
// collected launch's (under the executor's phase) and every auxiliary record's.
// internal/tokens folds these for BOTH this and the live window.
//
// EVERY VALUE BUT THE PRICE IS A COLUMN (schema/0015, 0032), so a month folds
// without reading a payload; a count left in the payload reads as zero. The
// price stays there for the reason given at phaseTokenSQL.
//
// The window is measured from q's pinned pair, the CALLER's: a caller labelling
// its answer with [PhaseTokenQuery.Window] pins the query to the label's pair,
// so label and rows are ONE evaluation, not two clock readings. Either unset is
// refused ([asked]).
func (l *EventLog) PhaseTokens(ctx context.Context, q PhaseTokenQuery) ([]tokens.Record, error) {
	floorAt, at, unasked := asked(q.FloorAt, q.At)
	if unasked != nil {
		return nil, unasked
	}
	since, until := q.Window(floorAt, at)

	// BOTH EDGES, ALWAYS, and the top one EXCLUSIVE — matching the
	// half-open window the bucketing folds over, so a record on the
	// boundary belongs to exactly one of two adjacent windows. Applied even
	// for a caller that named no top edge, because [PhaseTokenQuery.Window]
	// reports that as now and the rows have to be the rows the label
	// claims: a phase stamped in the future by a skewed clock inside a
	// window headed "counted through now" is a number with no window.
	tail := " AND event_time < ?"
	args := []any{EncodeTime(since), EncodeTime(until)}
	if q.AgentID != "" {
		tail += " AND agent_id = ?"
		args = append(args, q.AgentID)
	}
	if q.Before != nil {
		tail += " AND (event_time, event_id) < (?, ?)"
		args = append(args, EncodeTime(q.Before.Time), q.Before.ID)
	}
	// Newest first, which is the order the breakdown renders in, and the
	// order a Limit keeps the head of. No LIMIT unless the caller asked for
	// a tail: see the note where the rollup's cap used to be. A tail of each
	// type is enough for a tail of all of them: the newest Limit records of
	// the window are among the newest Limit of whichever type each is.
	tail += " ORDER BY event_time DESC, event_id DESC"
	if q.Limit > 0 {
		tail += " LIMIT ?"
		args = append(args, q.Limit)
	}

	// ONE STATEMENT PER SPEND TYPE, in one snapshot — see [phaseTokenSQL] —
	// so the rollup is one reading of the log, as one statement's would be.
	kinds := spendTypes()
	var held []stampedSpend
	err := l.Snapshot(ctx, func(s EventSnapshot) error {
		// AFRESH ON EVERY ATTEMPT: a snapshot that met a conflict runs this
		// again, and records kept from the attempt it abandoned would be
		// counted twice.
		held = held[:0]
		for _, kind := range kinds {
			got, err := scanSpend(ctx, s.q, phaseTokenSQL+tail, append([]any{kind}, args...))
			if err != nil {
				return err
			}
			held = append(held, got...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(held, func(a, b stampedSpend) int {
		return cmp.Or(cmp.Compare(b.at, a.at), cmp.Compare(b.rec.EventID, a.rec.EventID))
	})
	if q.Limit > 0 && len(held) > q.Limit {
		held = held[:q.Limit]
	}

	out := make([]tokens.Record, 0, len(held))
	for _, h := range held {
		// RFC3339Nano, the same encoding the live window carries, so the
		// two orderings cannot disagree about which record is newer.
		//
		// The rollup PARSES it back rather than comparing bytes (see
		// tokens.compareStamp): RFC3339Nano trims trailing zeros, so a
		// whole-second stamp ends in 'Z' where a fractional one ends in a
		// digit, and 'Z' sorts after '.' — which put 03:04:05Z ahead of
		// 03:04:05.9Z. The encoding is still what matters here; it is the
		// one both sides agree to parse.
		h.rec.Timestamp = DecodeTime(h.at).Format(time.RFC3339Nano)
		out = append(out, h.rec)
	}
	return out, nil
}

// stampedSpend is one spend record as [phaseTokenSQL] read it, beside the
// instant it was read at in the column's own encoding — what the merge of the
// spend types orders by before the instant is rendered for the rollup.
type stampedSpend struct {
	at  int64
	rec tokens.Record
}

// scanSpend runs one spend type's [phaseTokenSQL] on q and reads its rows.
func scanSpend(ctx context.Context, q querier, query string, args []any) ([]stampedSpend, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: phase tokens: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []stampedSpend
	for rows.Next() {
		var h stampedSpend
		rec := &h.rec
		if err := rows.Scan(&h.at, &rec.EventID, &rec.AgentID, &rec.AgentRole, &rec.Person,
			&rec.Phase, &rec.Worker, &rec.Model,
			&rec.TurnID, &rec.WorkKey, &rec.Iteration,
			&rec.InputTokens, &rec.OutputTokens, &rec.TotalTokens,
			&rec.CacheReadTokens, &rec.CacheWriteTokens, &rec.ProviderKey,
			&rec.CostUSD, &rec.Calls, &rec.Stage, &rec.Gap,
		); err != nil {
			return nil, fmt.Errorf("store: phase tokens: scan: %w", err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: phase tokens: %w", err)
	}
	return out, nil
}
