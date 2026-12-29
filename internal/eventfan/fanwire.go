package eventfan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/store"
)

// THE SCATTER'S WIRE is its own encoding rather than an event: a history read
// is not replayed, no node needs to know it happened, and it must leave no
// trace ([queue.EventQueue.Ask]), so it is a small JSON document on the
// ephemeral verbs.
//
// ONE VERSION ON THE WIRE. A node answers only a request in its own protocol
// version ([Protocol]); a peer on another refuses by version and the asker names
// it in the coverage. A field a peer does not know is never answered around: a
// dropped FILTER would answer a wider question than was asked, and an ANSWER
// field a merge sums would read as zero. Adding a question, a filter or a field
// a merge reads moves [Protocol].

// Protocol is the scatter version this build speaks, asks in and answers; it
// moves by the rule above. The format's load-bearing parts:
//
//   - EVERY SEAT IS NARROWED BY `agent_id` ALONE, the id derived from the
//     seat's immutable handle (ADR-0013), never by a role name two seats may
//     share. No question carries a `role`.
//   - Every question carries `floor_at`, and one with a top edge `at`: one
//     reading's edges (package doc); a node refuses one missing either.
//   - Each count names its unsettled rows; `kept` resolves them so a row two
//     data nodes hold counts once.
//   - A turn's part answers `nodes`, those that PUBLISHED its rows
//     ([store.EventLog.TurnNodes]); a custody keeper holds rows of a turn run elsewhere.
const Protocol = 13

// Subject is where a history question is scattered: ONE subject for the whole
// fleet, every data node serving it, because the answerers are every data node
// rather than whichever the asker thought to name.
const Subject = topics.ObserveRead

// Question names what a request asks.
//
// A NAMED STRING with Valid, so a question a newer build asks is a value this
// one refuses by name rather than a panic.
type Question string

// The questions, one per history read the API serves plus the two second
// scatters a first one needs.
const (
	QuestionEvents     Question = "events"
	QuestionEvent      Question = "event"
	QuestionSeries     Question = "event_series"
	QuestionTrace      Question = "trace"
	QuestionTurn       Question = "turn"
	QuestionTurns      Question = "turns"
	QuestionPhases     Question = "phases"
	QuestionSeatPhases Question = "seat_phases"
	QuestionTraceRows  Question = "trace_rows"
	// QuestionPhaseTokens is the per-phase spend records of a window, the
	// live projection's spend rollup's seed: without every data node's, a
	// restarted node's rollup described only the phases its own store held.
	QuestionPhaseTokens Question = "phase_tokens"
	// QuestionNotificationOutcomes is how many notifications each
	// third-party app had dropped and merged over a window, the integrations
	// answer's outcome counts: an outcome event is written to the store of
	// the node that decided it, or of the data node keeping its custody
	// batch, so one node's count of the rows it keeps is its share of the
	// fleet's — beside the rows it holds unsettled, named.
	QuestionNotificationOutcomes Question = "notification_outcomes"
	// QuestionToolCalls is one MCP server's newest calls, the server page's
	// recent calls: each is on the phase record of the phase that made it,
	// in the event log of whichever data node ran or kept it.
	QuestionToolCalls Question = "tool_calls"
	// QuestionMeet is every row of one meet, payload included: a meet's
	// members' turns run on whichever nodes hold their seats, each writing
	// its rows to its own store.
	QuestionMeet Question = "meet"
	// QuestionKept is every count's second question: which of the rows some
	// node named rather than counted — a custody batch it has written and not
	// settled — each node KEEPS, so the asker counts each such row once
	// whichever data nodes hold it ([once]). It asks about a row by its
	// identity alone, so one question answers for every count.
	QuestionKept Question = "kept"
)

// Questions is the closed set.
var Questions = []Question{
	QuestionEvents, QuestionEvent, QuestionSeries, QuestionTrace, QuestionTurn,
	QuestionTurns, QuestionPhases, QuestionSeatPhases, QuestionTraceRows,
	QuestionPhaseTokens, QuestionNotificationOutcomes, QuestionToolCalls, QuestionKept, QuestionMeet,
}

// Valid reports whether q is a question this build answers.
func (q Question) Valid() bool {
	for _, known := range Questions {
		if q == known {
			return true
		}
	}
	return false
}

// request is one scattered question.
type request struct {
	// Version is what the ASKER speaks.
	Version int `json:"version"`

	// Asker is the node that scattered it, so that node's own answerer —
	// which receives every request on the subject like every other — stays
	// silent rather than answering a question its asker already read
	// locally.
	Asker string `json:"asker"`

	Question Question        `json:"question"`
	Params   json.RawMessage `json:"params"`

	// TurnIDs is the second scatter of `turns`: every node's share of
	// exactly these turns.
	TurnIDs []string `json:"turn_ids,omitempty"`
}

// reply is one node's answer.
type reply struct {
	Version int    `json:"version"`
	Node    string `json:"node"`

	// Answer is the question's own part, present when Error is empty.
	Answer json.RawMessage `json:"answer,omitempty"`

	// Error is why this node could not answer, in its own words — a read
	// that failed, a question it does not know, an answer larger than the
	// transport carries. A reply rather than silence, so the coverage says
	// WHY a node is missing rather than only that it is.
	Error string `json:"error,omitempty"`
}

// ---- the parameters, one wire type per question ------------------------- //
//
// TAGGED WIRE TYPES rather than the store's query structs marshalled as they
// are: those carry no tags, so a field renamed in the store would silently
// rename it on the wire, and a peer reading the old name would drop the filter
// — a wider answer than was asked for, merged in as though it matched.
//
// EVERY QUESTION CARRIES THE ASKER'S FLOOR, `floor_at`, and one with a top edge
// its `at`, and a node refuses one missing either it reads ([pinnedPair]): they
// are where every node floors the history and caps its window, and a node
// answering as of its own clock would answer a different question.

type cursorWire struct {
	Time time.Time `json:"time"`
	ID   string    `json:"id"`
}

func cursorOf(c *store.Cursor) *cursorWire {
	if c == nil {
		return nil
	}
	return &cursorWire{Time: c.Time, ID: c.ID}
}

func (c *cursorWire) cursor() *store.Cursor {
	if c == nil {
		return nil
	}
	return &store.Cursor{Time: c.Time, ID: c.ID}
}

type listParams struct {
	Type         string      `json:"type,omitempty"`
	Source       string      `json:"source,omitempty"`
	Category     string      `json:"category,omitempty"`
	TraceID      string      `json:"trace_id,omitempty"`
	Actor        string      `json:"actor,omitempty"`
	TurnID       string      `json:"turn_id,omitempty"`
	WorkKey      string      `json:"work_key,omitempty"`
	WorkItem     string      `json:"work_item,omitempty"`
	RelatedAgent string      `json:"related_agent,omitempty"`
	Since        time.Time   `json:"since,omitzero"`
	Until        time.Time   `json:"until,omitzero"`
	Before       *cursorWire `json:"before,omitempty"`
	Limit        int         `json:"limit"`

	MeetID     string `json:"meet_id,omitempty"`
	AgentID    string `json:"agent_id,omitempty"`
	AnsweredBy string `json:"answered_by,omitempty"`
	Suspended  *bool  `json:"suspended,omitempty"`
	Failed     *bool  `json:"failed,omitempty"`
	Marked     bool   `json:"marked,omitempty"`

	HideEmailActors bool `json:"hide_email_actors,omitempty"`

	// FeedOnly is [store.ListQuery.FeedOnly]: the rows the activity feed
	// carries, which every view merged with the live ring asks for.
	FeedOnly bool `json:"feed_only,omitempty"`

	// FloorAt is the asker's floor; a listing has no top edge to cap.
	FloorAt time.Time `json:"floor_at"`
}

func listParamsOf(q store.ListQuery) listParams {
	return listParams{
		Type: q.Type, Source: q.Source, Category: q.Category,
		TraceID: q.TraceID, Actor: q.Actor, TurnID: q.TurnID,
		WorkKey: q.WorkKey, WorkItem: q.WorkItem, RelatedAgent: q.RelatedAgent,
		Since: q.Since, Until: q.Until, Before: cursorOf(q.Before), Limit: q.Limit,
		MeetID: q.MeetID, AgentID: q.AgentID, AnsweredBy: q.AnsweredBy,
		Suspended: q.Suspended, Failed: q.Failed, Marked: q.Marked, FeedOnly: q.FeedOnly, FloorAt: q.FloorAt,
		HideEmailActors: q.HideEmailActors,
	}
}

func (p listParams) query() store.ListQuery {
	return store.ListQuery{
		Type: p.Type, Source: p.Source, Category: p.Category,
		TraceID: p.TraceID, Actor: p.Actor, TurnID: p.TurnID,
		WorkKey: p.WorkKey, WorkItem: p.WorkItem, RelatedAgent: p.RelatedAgent,
		Since: p.Since, Until: p.Until, Before: p.Before.cursor(), Limit: p.Limit,
		MeetID: p.MeetID, AgentID: p.AgentID, AnsweredBy: p.AnsweredBy,
		Suspended: p.Suspended, Failed: p.Failed, Marked: p.Marked, FeedOnly: p.FeedOnly, FloorAt: p.FloorAt,
		HideEmailActors: p.HideEmailActors,
	}
}

// seriesParams is the axis's question: a listing's filters, a bar width, and
// the instant the asker cut the window against.
type seriesParams struct {
	List   listParams        `json:"list"`
	Bucket store.EventBucket `json:"bucket"`
	// FloorAt and At are the ASKER's pinned pair, so every node cuts the same
	// window, floors the rows it counts at the same instant and caps an
	// unbounded top at the same one.
	//
	// THE AXIS'S OWN FIELDS, and the one place its pair travels: the
	// listing's own `floor_at` is left off the filters this carries rather
	// than sent twice, and set from this one when the question is read.
	FloorAt time.Time `json:"floor_at"`
	At      time.Time `json:"at"`
}

func seriesParamsOf(q store.HistogramQuery) seriesParams {
	list := listParamsOf(q.ListQuery)
	list.FloorAt = time.Time{}
	return seriesParams{List: list, Bucket: q.Bucket, FloorAt: q.FloorAt, At: q.At}
}

func (p seriesParams) query() store.HistogramQuery {
	list := p.List.query()
	list.FloorAt, list.At = p.FloorAt, p.At
	return store.HistogramQuery{ListQuery: list, Bucket: p.Bucket}
}

type idParams struct {
	ID string `json:"id"`

	// FloorAt is the asker's floor — one for every read of a part.
	FloorAt time.Time `json:"floor_at"`
}

type traceRowsParams struct {
	TraceIDs []string `json:"trace_ids"`
	Limit    int      `json:"limit"`

	// FloorAt is the page's own floor, so the siblings are floored where the
	// matches were.
	FloorAt time.Time `json:"floor_at"`
}

// turnsParams is a page of turns. It narrows to one seat by AgentID alone —
// never by a role name, which two seats may share.
type turnsParams struct {
	SinceDays int            `json:"since_days,omitempty"`
	AgentID   string         `json:"agent_id,omitempty"`
	Model     string         `json:"model,omitempty"`
	WorkKey   string         `json:"work_key,omitempty"`
	WorkItem  string         `json:"work_item,omitempty"`
	Origin    string         `json:"origin,omitempty"`
	Server    string         `json:"server,omitempty"`
	Tool      string         `json:"tool,omitempty"`
	Failed    *bool          `json:"failed,omitempty"`
	Before    time.Time      `json:"before,omitzero"`
	Sort      store.TurnSort `json:"sort,omitempty"`
	Limit     int            `json:"limit"`

	Since time.Time `json:"since,omitzero"`
	Until time.Time `json:"until,omitzero"`

	// BeforeID is the cursor's second term, the turn id at `before`
	// ([store.TurnCursor]).
	BeforeID string `json:"before_id,omitempty"`

	// FloorAt and At are the pair the asker cut the window against: every
	// node floors it counting back from FloorAt, and reads a page back from
	// At, its newest edge.
	FloorAt time.Time `json:"floor_at"`
	At      time.Time `json:"at"`
}

func turnsParamsOf(q store.TurnQuery) turnsParams {
	p := turnsParams{
		Since: q.Since, Until: q.Until, FloorAt: q.FloorAt, At: q.At,
		SinceDays: q.SinceDays, AgentID: q.AgentID,
		Model: q.Model, WorkKey: q.WorkKey, WorkItem: q.WorkItem,
		Server: q.Server, Tool: q.Tool,
		Origin: q.Origin, Failed: q.Failed, Sort: q.Sort, Limit: q.Limit,
	}
	if q.Before != nil {
		p.Before, p.BeforeID = q.Before.Start, q.Before.TurnID
	}
	return p
}

// query is the store's question, its cursor the start and the turn id together
// ([store.TurnCursor]).
func (p turnsParams) query(ids []string) store.TurnQuery {
	q := store.TurnQuery{
		Since: p.Since, Until: p.Until, FloorAt: p.FloorAt, At: p.At,
		SinceDays: p.SinceDays, AgentID: p.AgentID,
		Model: p.Model, WorkKey: p.WorkKey, WorkItem: p.WorkItem,
		Server: p.Server, Tool: p.Tool,
		Origin: p.Origin, Failed: p.Failed, Sort: p.Sort, Limit: p.Limit,
		IDs: ids,
	}
	if !p.Before.IsZero() {
		q.Before = &store.TurnCursor{Start: p.Before, TurnID: p.BeforeID}
	}
	return q
}

// phasesParams is both phase questions' parameters: the seat, by the id every
// node derives for it, and never by a role name, which two seats may share —
// read by name, one seat's history listed every namesake's.
type phasesParams struct {
	AgentID string      `json:"agent_id,omitempty"`
	Limit   int         `json:"limit,omitempty"`
	Before  *cursorWire `json:"before,omitempty"`

	// FloorAt is the asker's floor.
	FloorAt time.Time `json:"floor_at"`
}

// phaseTokenParams names the window as the ASKER's two instants, so every node
// cuts the same one rather than each counting back from its own clock — and
// the instant it was cut against, so every node floors it there too.
type phaseTokenParams struct {
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
	Limit int       `json:"limit,omitempty"`

	// AgentID narrows to one seat.
	AgentID string `json:"agent_id,omitempty"`

	// Before is the record a paged read resumes below — see
	// [Fleet.PhaseTokens].
	Before *cursorWire `json:"before,omitempty"`

	// FloorAt and At are the pair the window was cut against.
	FloorAt time.Time `json:"floor_at"`
	At      time.Time `json:"at"`
}

func phaseTokenParamsOf(q store.PhaseTokenQuery) phaseTokenParams {
	return phaseTokenParams{Since: q.Since, Until: q.Until, AgentID: q.AgentID,
		Limit: q.Limit, Before: cursorOf(q.Before), FloorAt: q.FloorAt, At: q.At}
}

func (p phaseTokenParams) query() store.PhaseTokenQuery {
	return store.PhaseTokenQuery{Since: p.Since, Until: p.Until, AgentID: p.AgentID,
		Limit: p.Limit, Before: p.Before.cursor(), FloorAt: p.FloorAt, At: p.At}
}

// outcomeParams is the outcome count's window: its bottom edge and the
// asker's pair, whose latest is its top edge and whose earliest the history
// floor sits under — so every node counts `[since, at)` floored at one horizon.
type outcomeParams struct {
	Since   time.Time `json:"since,omitzero"`
	FloorAt time.Time `json:"floor_at"`
	At      time.Time `json:"at"`
}

func outcomeParamsOf(q store.OutcomeQuery) outcomeParams {
	return outcomeParams{Since: q.Since, FloorAt: q.FloorAt, At: q.At}
}

func (p outcomeParams) query() store.OutcomeQuery {
	return store.OutcomeQuery{Since: p.Since, FloorAt: p.FloorAt, At: p.At}
}

// keptParams names the rows [QuestionKept] asks about, by the event log's
// identity alone: their instant and their id.
// toolCallsParams is [QuestionToolCalls]' parameters: the server, the window's
// oldest instant and how many calls, at the asker's pair.
type toolCallsParams struct {
	Server  string    `json:"server"`
	Since   time.Time `json:"since"`
	Limit   int       `json:"limit"`
	FloorAt time.Time `json:"floor_at"`
	At      time.Time `json:"at"`
}

func toolCallsParamsOf(q store.ToolCallQuery) toolCallsParams {
	return toolCallsParams{Server: q.Server, Since: q.Since, Limit: q.Limit, FloorAt: q.FloorAt, At: q.At}
}

func (p toolCallsParams) query() store.ToolCallQuery {
	return store.ToolCallQuery{Server: p.Server, Since: p.Since, Limit: p.Limit, FloorAt: p.FloorAt, At: p.At}
}

// toolCallsPart is one node's answer to [QuestionToolCalls]: its newest calls,
// in the listing's order.
type toolCallsPart struct {
	Calls []store.ToolCall `json:"calls"`
}

type keptParams struct {
	Rows []store.UnsettledRow `json:"rows"`
}

// keptPart is one node's answer to [QuestionKept]: the named rows it keeps.
type keptPart struct {
	Rows []store.UnsettledRow `json:"rows"`
}

// ---- serving --------------------------------------------------------- //

// Serve makes this node an answerer for the fleet's history questions, from
// its own store.
//
// EVERY DATA NODE SERVES, whatever its other roles and whatever its mode: a
// node in maintenance still holds its history, and a node that stopped
// answering while it was being looked at would be a gap in every screen of the
// company for exactly the window somebody was investigating. A node without
// `data` does not serve: its store is scratch and custody keeps its events in
// a data node's, so it is on no roster that asks.
func Serve(ctx context.Context, q queue.EventQueue, self string, local *store.EventLog,
	answers *queue.AnswerBudget) (queue.Unsubscribe, error) {
	if q == nil || local == nil || self == "" || answers == nil {
		return nil, errors.New("eventfan: serve needs a queue, a store, this node's id and its answer budget")
	}
	return q.Serve(ctx, Subject, queue.ConcurrentAnswers, func(ctx context.Context, raw []byte) ([]byte, error) {
		var req request
		if err := json.Unmarshal(raw, &req); err != nil {
			// UNATTRIBUTABLE, so silent: an answer to a request this
			// node could not read would be an answer to a question
			// nobody can say it was asked.
			return nil, fmt.Errorf("eventfan: decode a request: %w", err)
		}
		if req.Asker == self {
			// THE ASKER READ ITS OWN STORE DIRECTLY. A second copy
			// of the same rows over the broker would be merged in
			// beside the first.
			return nil, errAsker
		}
		if req.Version != Protocol {
			return encodeError(self, fmt.Sprintf("this node speaks history protocol "+
				"v%d and was asked in v%d; it is running a different build", Protocol, req.Version))
		}
		if payloadQuestion(req.Question) {
			// WAITED FOR NO LONGER THAN AN ASKER WAITS ([FleetReadBudget]):
			// an answer admitted after is one nobody reads.
			wait, cancel := context.WithTimeout(ctx, FleetReadBudget)
			release, err := answers.Acquire(wait, queue.AnswerHistory, answerWeight)
			cancel()
			if err != nil {
				return encodeError(self, err.Error())
			}
			defer release()
		}
		part, err := answer(ctx, local, req.Question, req.Params, req.TurnIDs)
		if err != nil {
			return encodeError(self, err.Error())
		}
		return fit(self, part, queue.MaxPayloadBytes, req.Version)
	})
}

// errAsker is how the asker's own answerer declines its own request.
var errAsker = errors.New("eventfan: this node asked; it read its own store")

// encodeError is a refusal, stamped with the version this node speaks: it
// answers nothing, so there is no asked version to echo, and the number is what
// tells the asker which build refused.
func encodeError(self, why string) ([]byte, error) {
	return json.Marshal(reply{Version: Protocol, Node: self, Error: why})
}

// answer is ONE node's part of one question, read from its own store.
//
// THE SAME PART READERS FOR THE ASKER AND FOR EVERY PEER, so the asker's own
// share and a peer's are the same shape by construction rather than by two
// readers agreeing.
func answer(ctx context.Context, log *store.EventLog, q Question, params json.RawMessage, ids []string) (any, error) {
	decode := func(into any, pinned func() error) error {
		if err := json.Unmarshal(params, into); err != nil {
			return fmt.Errorf("the %s parameters do not decode: %w", q, err)
		}
		if pinned != nil {
			return pinned()
		}
		return nil
	}
	switch q {
	case QuestionEvents:
		var p listParams
		if err := decode(&p, func() error { return pinnedFloor(q, p.FloorAt) }); err != nil {
			return nil, err
		}
		return listPartOf(ctx, log, p.query())
	case QuestionSeries:
		var p seriesParams
		if err := decode(&p, func() error { return pinnedPair(q, p.FloorAt, p.At) }); err != nil {
			return nil, err
		}
		return log.Histogram(ctx, p.query())
	case QuestionEvent:
		var p idParams
		if err := decode(&p, func() error { return pinnedFloor(q, p.FloorAt) }); err != nil {
			return nil, err
		}
		return eventPartOf(ctx, log, p.ID, p.FloorAt)
	case QuestionTrace:
		var p idParams
		if err := decode(&p, func() error { return pinnedFloor(q, p.FloorAt) }); err != nil {
			return nil, err
		}
		return tracePartOf(ctx, log, p.ID, p.FloorAt)
	case QuestionTurn:
		var p idParams
		if err := decode(&p, func() error { return pinnedFloor(q, p.FloorAt) }); err != nil {
			return nil, err
		}
		return turnPartOf(ctx, log, p.ID, p.FloorAt)
	case QuestionMeet:
		var p idParams
		if err := decode(&p, func() error { return pinnedFloor(q, p.FloorAt) }); err != nil {
			return nil, err
		}
		return meetPartOf(ctx, log, p.ID, p.FloorAt)
	case QuestionTurns:
		var p turnsParams
		if err := decode(&p, func() error { return pinnedPair(q, p.FloorAt, p.At) }); err != nil {
			return nil, err
		}
		return turnsPartOf(ctx, log, p.query(ids))
	case QuestionPhases:
		var p phasesParams
		if err := decode(&p, func() error { return pinnedFloor(q, p.FloorAt) }); err != nil {
			return nil, err
		}
		rows, more, err := log.Phases(ctx, p.AgentID, p.Limit, AnswerBytes, p.Before.cursor(), p.FloorAt)
		if err != nil {
			return nil, err
		}
		return listPart{Rows: rows, Full: more}, nil
	case QuestionSeatPhases:
		var p phasesParams
		if err := decode(&p, func() error { return pinnedFloor(q, p.FloorAt) }); err != nil {
			return nil, err
		}
		rows, more, err := log.AgentPhases(ctx, p.AgentID, AnswerBytes, p.Before.cursor(), p.FloorAt)
		if err != nil {
			return nil, err
		}
		return listPart{Rows: rows, Full: more}, nil
	case QuestionPhaseTokens:
		var p phaseTokenParams
		if err := decode(&p, func() error { return pinnedPair(q, p.FloorAt, p.At) }); err != nil {
			return nil, err
		}
		return spendPartOf(ctx, log, p.query())
	case QuestionNotificationOutcomes:
		var p outcomeParams
		if err := decode(&p, func() error { return pinnedPair(q, p.FloorAt, p.At) }); err != nil {
			return nil, err
		}
		return log.NotificationOutcomes(ctx, p.query())
	case QuestionToolCalls:
		var p toolCallsParams
		if err := decode(&p, func() error { return pinnedPair(q, p.FloorAt, p.At) }); err != nil {
			return nil, err
		}
		calls, err := log.ToolCalls(ctx, p.query())
		if err != nil {
			return nil, err
		}
		return toolCallsPart{Calls: calls}, nil
	case QuestionKept:
		// ABOUT ROWS BY THEIR IDENTITY, and at no instant: the rows were
		// named by a first question that was floored at one.
		var p keptParams
		if err := decode(&p, nil); err != nil {
			return nil, err
		}
		rows, err := log.KeptRows(ctx, p.Rows)
		if err != nil {
			return nil, err
		}
		return keptPart{Rows: rows}, nil
	case QuestionTraceRows:
		var p traceRowsParams
		if err := decode(&p, func() error { return pinnedFloor(q, p.FloorAt) }); err != nil {
			return nil, err
		}
		rows, err := log.TraceRows(ctx, p.TraceIDs, p.Limit, p.FloorAt)
		if err != nil {
			return nil, err
		}
		return listPart{Rows: rows, Full: len(rows) >= p.Limit}, nil
	}
	return nil, fmt.Errorf("this node does not know the history question %q; "+
		"it is running a different build", q)
}

// pinnedFloor refuses a question that carries no `floor_at`. Every node floors
// the history at the asker's floor, so one answering as of its own clock would
// answer a different question from its peers; and no asker on this protocol
// sends a question without one. The refusal is the node's reply, so the asker
// names this node in its coverage.
func pinnedFloor(q Question, floorAt time.Time) error {
	if floorAt.IsZero() {
		return fmt.Errorf("the %s question carries no floor_at to floor the history at", q)
	}
	return nil
}

// pinnedPair is [pinnedFloor] for a question with a top edge, which carries
// the asker's `at` too: where every node caps the window it answers.
func pinnedPair(q Question, floorAt, at time.Time) error {
	if err := pinnedFloor(q, floorAt); err != nil {
		return err
	}
	if at.IsZero() {
		return fmt.Errorf("the %s question carries no at to cap its window at", q)
	}
	return nil
}

// phaseLimit is the page [store.EventLog.Phases] actually reads.
func phaseLimit(limit int) int {
	if limit <= 0 || limit > store.MaxPhasePage {
		return store.MaxPhasePage
	}
	return limit
}

// ---- fitting a reply into the transport --------------------------------- //

// AnswerBytes bounds the rows one node's turn or phases answer reads, by their
// text ([store.RecordBytes]): the turn's opening and ending together, and a
// page of phase records, each stopped before the row that would pass it, the
// first always kept.
//
// HALF OF [queue.MaxPayloadBytes], as a chat page is (internal/chatlet's
// pageBytes): the answer is one reply, and the other half is for what rides
// with the rows and their encoding. The count alone never bounded it: a phase
// record carries its prompts and response verbatim, so a page of
// [store.MaxPhasePage] could read hundreds of MiB for one 8 MiB reply.
const AnswerBytes = queue.MaxPayloadBytes / 2

// answerWeight is what a turn or phases answer holds of the node's answer
// budget ([queue.AnswerBudget]) from its read until its reply is written:
// [AnswerBytes] five times. Measured, 64 turn answers at the transport's limit
// raised a node's RSS by up to 1.18 GiB, 18.9 MiB an answer (crewlet/crewlet#1782):
// the rows, their encoding and the reply's, 4.7 times the rows' bound.
const answerWeight = 5 * AnswerBytes

// payloadQuestion reports whether q's answer is read to [AnswerBytes], and so
// holds [answerWeight]; the other questions' answers are a few KiB, which the
// registration's count bounds ([queue.ConcurrentAnswers]).
func payloadQuestion(q Question) bool {
	return q == QuestionTurn || q == QuestionMeet || q == QuestionPhases || q == QuestionSeatPhases
}

// cuttable is a part that can give up rows to fit the transport, keeping the
// ones that matter most and saying that it did.
type cuttable interface {
	// rows is how many rows may be cut.
	rows() int
	// keep returns the part with only the first n cuttable rows, marked so
	// the merge knows the node held more.
	keep(n int) any
}

// ErrTooLarge is a node's answer when not even its most important row fits the
// transport. The asker names it in the coverage.
var ErrTooLarge = errors.New("eventfan: the answer exceeds the transport's message limit")

// fit encodes a reply no larger than limit.
//
// A REPLY THAT DOES NOT FIT IS NOT SENT AT ALL — the broker refuses it and the
// asker sees silence — so an answer over the limit is CUT rather than lost:
// rows are given up from the least important end, and the part says it held
// more, which is exactly what the merge already handles for a page that
// filled. The size is the ENCODED size, measured rather than estimated,
// because a JSON document re-encodes at anywhere from one to six times its
// length depending on what it holds.
func fit(self string, part any, limit, version int) ([]byte, error) {
	encode := func(p any) ([]byte, error) {
		body, err := json.Marshal(p)
		if err != nil {
			return nil, fmt.Errorf("eventfan: encode an answer: %w", err)
		}
		return json.Marshal(reply{Version: version, Node: self, Answer: body})
	}
	whole, err := encode(part)
	if err != nil {
		return nil, err
	}
	if len(whole) <= limit {
		return whole, nil
	}
	c, ok := part.(cuttable)
	if !ok || c.rows() == 0 {
		return encodeError(self, ErrTooLarge.Error())
	}
	// THE LARGEST PREFIX THAT FITS, by bisection: each probe is a full
	// encode, about log2(rows) of them. A listing is a page of at most a few
	// hundred rows and a spend read one of [PhaseTokenPage] records sized to
	// fit, so this runs only for rows far larger than their page was sized
	// for — a cut every question still answers correctly, at the cost of
	// those encodes inside the fleet read budget.
	lo, hi := 0, c.rows()-1 // hi: the most rows known NOT to be required to fail
	var best []byte
	for lo <= hi {
		mid := (lo + hi) / 2
		body, err := encode(c.keep(mid))
		if err != nil {
			return nil, err
		}
		if len(body) <= limit {
			best, lo = body, mid+1
		} else {
			hi = mid - 1
		}
	}
	if best == nil || !keptAny(c, best) {
		return encodeError(self, ErrTooLarge.Error())
	}
	return best, nil
}

// keptAny reports whether a cut reply still carries a row a merge can place.
//
// A LISTING CUT TO NOTHING says only "I hold rows you cannot see", with no
// position to say where they are — so the merge could not bound what it
// missed, and the node is counted as not answering instead.
func keptAny(c cuttable, body []byte) bool {
	if _, isList := c.(listPart); !isList {
		return true
	}
	var r reply
	if json.Unmarshal(body, &r) != nil {
		return false
	}
	var p listPart
	if json.Unmarshal(r.Answer, &p) != nil {
		return false
	}
	return len(p.Rows) > 0
}
