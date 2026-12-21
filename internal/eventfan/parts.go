package eventfan

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/tokens"
)

var logger = logging.Get("eventfan")

// ONE NODE'S PART OF EACH QUESTION, read from its own store.
//
// Each part carries what the merge needs and no more: a page says whether it
// FILLED (where this node's rows stop being known), a trace and a turn say how
// many rows the node HOLDS (so the merged view can say it is cut), and a turn
// carries its newest rows beside its oldest (so a long turn keeps its ending).
//
// EVERY PART IS READ AT ONE INSTANT, the asker's: a count asked beside its rows
// is floored where they are. At two instants a row crossing the floor made the
// count short, and a long turn was reported whole and lost its ending.

// listPart is one node's page of a keyset listing, newest first.
type listPart struct {
	Rows []store.EventRecord `json:"rows"`

	// Full says the node holds more rows past the last one here — its read
	// found a row past its page (asked, never guessed from a page that
	// filled: see the store's own reads), or its reply was cut to fit the
	// transport. The merge cannot place anything older than this node's last
	// row, so it stops there.
	Full bool `json:"full"`
}

func (p listPart) rows() int { return len(p.Rows) }

func (p listPart) keep(n int) any {
	return listPart{Rows: p.Rows[:n], Full: true}
}

func listPartOf(ctx context.Context, log *store.EventLog, q store.ListQuery) (listPart, error) {
	if q.Limit <= 0 {
		q.Limit = store.DefaultListLimit
	}
	rows, err := log.List(ctx, q)
	if err != nil {
		return listPart{}, err
	}
	// FULL WHEN THE PAGE FILLED — the one listing that still reads it that
	// way, and deliberately. Its page is not one read: a related-agent page
	// folds the traces' siblings into the direct matches and cuts the union
	// at the size, so a row past the DIRECT page says nothing about whether
	// the merged one ends. What the flag buys here is the merge's horizon,
	// for which a filled page is the safe answer, and never a cursor: the
	// event list's answer offers `next` on every non-empty page and ends at
	// an empty one (`exhausted`), so no reader takes this as the end of the
	// walk. The phase and turn listings, whose `more` IS their cursor, ask
	// the store one row past the page instead.
	return listPart{Rows: rows, Full: len(rows) >= q.Limit}, nil
}

// eventPart is one node's copy of one event, or nothing.
type eventPart struct {
	Event *store.EventRecord `json:"event,omitempty"`
}

func eventPartOf(ctx context.Context, log *store.EventLog, id string, floorAt time.Time) (eventPart, error) {
	rec, err := log.ByID(ctx, id, floorAt)
	switch {
	case errors.Is(err, store.ErrNotFound):
		// NOT HELD HERE is an answer, and the ordinary one: an event
		// lives in exactly one node's store.
		return eventPart{}, nil
	case err != nil:
		return eventPart{}, err
	}
	return eventPart{Event: &rec}, nil
}

// tracePart is one node's rows of one trace, oldest first, how many of them it
// keeps, and the ones it holds unsettled.
type tracePart struct {
	Rows []store.EventRecord `json:"rows"`

	// Total is how many rows of the trace this node KEEPS, whatever the read
	// returned — the rows it holds, asked only when the read filled, since a
	// read that did not fill holds every row there is, less the Unsettled
	// ones.
	Total int `json:"total"`

	// Unsettled is the trace's rows this node holds of a custody batch it
	// has written and not settled, named rather than counted (see the
	// package doc).
	Unsettled []store.UnsettledRow `json:"unsettled,omitempty"`
}

// held is how many rows of the trace the node holds, kept or not.
func (p tracePart) held() int { return p.Total + len(p.Unsettled) }

func (p tracePart) rows() int { return len(p.Rows) }

func (p tracePart) keep(n int) any {
	return tracePart{Rows: p.Rows[:n], Total: p.Total, Unsettled: p.Unsettled}
}

// unsent reports whether the node holds rows of the trace it did not send —
// its read stopped at the cap, or its reply was cut to fit the transport —
// and, when it does, the last row it sent, after which every one of them
// lies: nil when it sent none, which is what [MergeTrace] needs to place
// nothing past it.
func (p tracePart) unsent() (last *store.EventRecord, held bool) {
	if p.held() <= len(p.Rows) {
		return nil, false
	}
	return lastOf(p.Rows), true
}

// lastOf is the last of some rows, or nil when there are none.
func lastOf(rows []store.EventRecord) *store.EventRecord {
	if len(rows) == 0 {
		return nil
	}
	last := rows[len(rows)-1]
	return &last
}

// tracePartOf reads one node's part of a trace from ONE SNAPSHOT of its log:
// the rows, how many it holds, and which of those are unsettled — read apart, a
// custody batch settled between two of them is counted by one and named by the
// other (see internal/store's unsettled.go).
func tracePartOf(ctx context.Context, log *store.EventLog, id string, floorAt time.Time) (tracePart, error) {
	var part tracePart
	err := log.Snapshot(ctx, func(s store.EventSnapshot) error {
		rows, err := s.Trace(ctx, id, floorAt)
		if err != nil {
			return err
		}
		part = tracePart{Rows: rows, Total: len(rows)}
		if len(rows) >= store.MaxTraceEvents {
			// ASKED, NOT INFERRED: a trace of exactly the cap holds every
			// row it has. DEGRADES, because the rows are in hand and a
			// missing caution badge beats a missing screen.
			total, countErr := s.TraceEventCount(ctx, id, floorAt)
			if countErr != nil {
				logger.WarnContext(ctx, "trace_extent_unavailable", "trace", id, "error", countErr)
			} else {
				part.Total = total
			}
		}
		named, err := s.Unsettled(ctx, "trace_id", id, floorAt)
		if err != nil {
			return err
		}
		if len(named) > 0 {
			part.Total = max(part.Total-len(named), 0)
			part.Unsettled = named
		}
		return nil
	})
	if err != nil {
		return tracePart{}, err
	}
	return part, nil
}

// turnPart is one node's share of one turn: its oldest rows, its newest ones
// when the oldest did not reach them, how many it keeps and the ones it holds
// unsettled ([tracePart]'s two fields, for its reason), the traces it touched
// with when, and the nodes that PUBLISHED the rows it holds.
//
// NODES IS ASKED OF THE ROWS ([store.EventLog.TurnNodes]), never inferred from
// which node answered: a data node keeps the events of a node without `data`
// in custody, so the node holding a turn's rows is not, in general, a node it
// ran on.
type turnPart struct {
	Head      []store.EventRecord  `json:"head"`
	Closing   []store.EventRecord  `json:"closing,omitempty"`
	Total     int                  `json:"total"`
	Traces    []store.TurnTrace    `json:"traces"`
	Nodes     []string             `json:"nodes"`
	Unsettled []store.UnsettledRow `json:"unsettled,omitempty"`
}

// held is how many rows of the turn the node holds, kept or not.
func (p turnPart) held() int { return p.Total + len(p.Unsettled) }

// unsent reports whether the node holds rows of the turn it sent in neither
// its opening nor its ending — its read stopped at the cap with a gap before
// the ending, or its reply was cut to fit the transport — and, when it does,
// the last row of the opening it sent, after which every one of them lies:
// nil when it sent no opening, for [tracePart.unsent]'s reason.
func (p turnPart) unsent() (last *store.EventRecord, held bool) {
	if p.held() <= len(union(p.Head, p.Closing)) {
		return nil, false
	}
	return lastOf(p.Head), true
}

// rows counts the head and the closing rows: a cut gives up the head's last
// rows first, and the closing rows (the turn's ending, where its outcome, its
// wall clock and its summary are) last, oldest first, so a turn whose ending
// alone passes the transport is still answered.
func (p turnPart) rows() int { return len(p.Head) + len(p.Closing) }

func (p turnPart) keep(n int) any {
	out := p
	if len(out.Closing) == 0 && len(out.Head) > TurnClosingEvents {
		// A HEAD WITH NO CLOSING HOLDS THE WHOLE TURN, so its last rows
		// ARE the ending. Split them off before cutting, or the cut
		// would take the ending first — the one part of a long turn
		// nothing can stand in for.
		cut := len(out.Head) - TurnClosingEvents
		out.Closing = out.Head[cut:]
		out.Head = out.Head[:cut]
	}
	closing := min(n, len(out.Closing))
	out.Closing = out.Closing[len(out.Closing)-closing:]
	out.Head = out.Head[:min(n-closing, len(out.Head))]
	return out
}

// TurnClosingEvents is how many of a long turn's last rows are recovered
// beside its opening.
//
// Thirty-two, because the rows a reader came for are not reliably the last two:
// the review phase is followed by the card's rewrite, the stop record, two
// completions, a colleague's audit, and a wake triage record per message's
// model and entry, which a busy conversation runs into the dozens. A smaller budget pushed the review phase out of the recovered rows, while
// 32 keeps the second read a seek, not a scan. The rows replace nothing: a
// cut view holds [store.MaxTurnEvents] opening rows plus at most this many
// closing ones, fleet-wide and per node.
const TurnClosingEvents = 32

// turnPartOf reads one node's share of a turn from ONE SNAPSHOT of its log, for
// [tracePartOf]'s reason.
func turnPartOf(ctx context.Context, log *store.EventLog, id string, floorAt time.Time) (turnPart, error) {
	var part turnPart
	err := log.Snapshot(ctx, func(s store.EventSnapshot) error {
		var err error
		part, err = readTurnPart(ctx, s, id, floorAt)
		return err
	})
	if err != nil {
		return turnPart{}, err
	}
	return part, nil
}

// readTurnPart is [turnPartOf] inside its snapshot.
func readTurnPart(ctx context.Context, log store.EventSnapshot, id string, floorAt time.Time) (turnPart, error) {
	head, cut, err := log.Turn(ctx, id, AnswerBytes, floorAt)
	if err != nil {
		return turnPart{}, err
	}
	part := turnPart{Head: head, Total: len(head), Traces: []store.TurnTrace{}, Nodes: []string{}}
	// THE READ STOPPED AT THE CAP OR AT [AnswerBytes], not at the end of the
	// turn: the read is oldest first, so what a long turn loses is its
	// ENDING. So a cut view gets its ending back, within half the bound and
	// the head cut to the rest, and reports the gap in the MIDDLE.
	//
	// ASKED, NOT INFERRED — a turn of exactly the cap holds every row it
	// has — and only on a read that filled. Both follow-ups DEGRADE: the
	// rows are in hand, and failing them over a count turns the largest
	// turns into `query_failed`.
	if cut || len(head) >= store.MaxTurnEvents {
		total, countErr := log.TurnEventCount(ctx, id, floorAt)
		switch {
		case countErr != nil:
			logger.WarnContext(ctx, "turn_extent_unavailable", "turn", id, "error", countErr)
		case total > len(head):
			part.Total = total
			closing, closingErr := log.TurnClosing(ctx, id, TurnClosingEvents, AnswerBytes/2, floorAt)
			if closingErr != nil {
				logger.WarnContext(ctx, "turn_ending_unavailable", "turn", id, "error", closingErr)
			} else {
				part.Closing, part.Head = closing, headWithin(head, AnswerBytes-rowsBytes(closing))
			}
		}
	}
	// EVERY TRACE THIS TURN TOUCHED, asked rather than derived from rows a
	// cap may have dropped. Degrades like the reads above.
	traces, tracesErr := log.TurnTraces(ctx, id, floorAt)
	if tracesErr != nil {
		logger.WarnContext(ctx, "turn_traces_unavailable", "turn", id, "error", tracesErr)
	} else {
		part.Traces = traces
	}
	// AND WHERE IT RAN, asked of the rows for the same reason and degrading
	// the same way: a page that cannot say where its turn ran still shows
	// the turn.
	nodes, nodesErr := log.TurnNodes(ctx, id, floorAt)
	if nodesErr != nil {
		logger.WarnContext(ctx, "turn_nodes_unavailable", "turn", id, "error", nodesErr)
	} else {
		part.Nodes = nodes
	}
	named, err := log.Unsettled(ctx, "turn_id", id, floorAt)
	if err != nil {
		return turnPart{}, err
	}
	if len(named) > 0 {
		part.Total = max(part.Total-len(named), 0)
		part.Unsettled = named
	}
	return part, nil
}

// meetPart is one node's share of one meet: its rows, payload included, how
// many it keeps and the ones it holds unsettled ([tracePart]'s fields, for its
// reason). A meet's rows are a few dozen, so one read holds them all but for a
// fault, which [MeetDetail.Cut] says.
type meetPart struct {
	Rows      []store.EventRecord  `json:"rows"`
	Total     int                  `json:"total"`
	Unsettled []store.UnsettledRow `json:"unsettled,omitempty"`
}

// held is how many rows of the meet the node holds, kept or not.
func (p meetPart) held() int { return p.Total + len(p.Unsettled) }

func (p meetPart) rows() int { return len(p.Rows) }

func (p meetPart) keep(n int) any {
	return meetPart{Rows: p.Rows[:n], Total: p.Total, Unsettled: p.Unsettled}
}

// unsent is [tracePart.unsent] for a meet's rows.
func (p meetPart) unsent() (last *store.EventRecord, held bool) {
	if p.held() <= len(p.Rows) {
		return nil, false
	}
	return lastOf(p.Rows), true
}

// meetPartOf reads one node's share of a meet from ONE SNAPSHOT of its log,
// for [tracePartOf]'s reason.
func meetPartOf(ctx context.Context, log *store.EventLog, id string, floorAt time.Time) (meetPart, error) {
	var part meetPart
	err := log.Snapshot(ctx, func(s store.EventSnapshot) error {
		rows, cut, err := s.Meet(ctx, id, AnswerBytes, floorAt)
		if err != nil {
			return err
		}
		part = meetPart{Rows: rows, Total: len(rows)}
		if cut || len(rows) >= store.MaxMeetEvents {
			// ASKED, NOT INFERRED, and degrading, as a trace's count is.
			total, countErr := s.MeetEventCount(ctx, id, floorAt)
			if countErr != nil {
				logger.WarnContext(ctx, "meet_extent_unavailable", "meet", id, "error", countErr)
			} else {
				part.Total = total
			}
		}
		named, err := s.Unsettled(ctx, "meet_id", id, floorAt)
		if err != nil {
			return err
		}
		if len(named) > 0 {
			part.Total = max(part.Total-len(named), 0)
			part.Unsettled = named
		}
		return nil
	})
	if err != nil {
		return meetPart{}, err
	}
	return part, nil
}

// headWithin is a turn's opening rows cut to what budget bytes hold
// ([store.RecordBytes]), the first row always kept.
func headWithin(head []store.EventRecord, budget int) []store.EventRecord {
	held := 0
	for i, r := range head {
		if held += store.RecordBytes(r); i > 0 && held > budget {
			return head[:i]
		}
	}
	return head
}

// rowsBytes is what rows hold ([store.RecordBytes]).
func rowsBytes(rows []store.EventRecord) int {
	n := 0
	for _, r := range rows {
		n += store.RecordBytes(r)
	}
	return n
}

// turnsPart is one node's page of turn partials — or, on the second scatter,
// its share of exactly the turns named, and which of them its page lists.
type turnsPart struct {
	Turns []store.TurnPartial `json:"turns"`
	Full  bool                `json:"full"`

	// Listed is, on the second scatter, which of the named turns this node's
	// PAGE selects — its share starts in the window and passes the page's
	// turn-level filters ([store.EventLog.ListedTurns]) — so the asker can
	// page each turn by a start some node's listing reaches ([Fleet.Turns]).
	Listed []string `json:"listed,omitempty"`

	// Unsettled is, on the second scatter, the named turns' rows this node
	// holds of a custody batch it has written and not settled — which the
	// shares' sums leave out, and name instead (see the package doc).
	Unsettled []store.UnsettledRow `json:"unsettled,omitempty"`
}

func (p turnsPart) rows() int { return len(p.Turns) }

// keep cuts the turns and keeps the judgement: which named turns the page
// lists is the same answer whichever shares fit the transport. The rows named
// for a turn that was cut go with it: the merge has no share of that turn from
// this node to add them to.
func (p turnsPart) keep(n int) any {
	kept := map[string]bool{}
	for _, t := range p.Turns[:n] {
		kept[t.TurnID] = true
	}
	names := slices.DeleteFunc(slices.Clone(p.Unsettled), func(r store.UnsettledRow) bool {
		return !kept[r.TurnID]
	})
	if len(names) == 0 {
		names = nil
	}
	return turnsPart{Turns: p.Turns[:n], Full: true, Listed: p.Listed, Unsettled: names}
}

// turnsPartOf reads one node's page of turn partials — or, on the second
// scatter, its share of the named turns — floored at q.FloorAt, the floor the
// asker cut the window from, never this node's own clock.
func turnsPartOf(ctx context.Context, log *store.EventLog, q store.TurnQuery) (turnsPart, error) {
	if len(q.IDs) > 0 {
		// THE SECOND SCATTER: this node's share of the named turns, which
		// of them its page lists, and the rows of them it holds unsettled,
		// from one snapshot ([store.EventLog.TurnShares]).
		shares, err := log.TurnShares(ctx, q)
		if err != nil {
			return turnsPart{}, err
		}
		part := turnsPart{Turns: shares.Partials, Listed: shares.Listed}
		if len(shares.Unsettled) > 0 {
			part.Unsettled = shares.Unsettled
		}
		return part, nil
	}
	// FULL ONLY WHERE THE LOG SAID SO. A page that merely filled was read as
	// one with more behind it, so a seat whose history is a multiple of the
	// page got a cursor onto an empty page — the store asks one row past the
	// page and says (see [store.EventLog.TurnPartials]).
	parts, more, err := log.TurnPartials(ctx, q)
	if err != nil {
		return turnsPart{}, err
	}
	return turnsPart{Turns: parts, Full: more}, nil
}

// turnPage is the page [store.EventLog.TurnPartials] actually cuts.
func turnPage(limit int) int {
	switch {
	case limit <= 0:
		return store.DefaultTurnPage
	case limit > store.MaxTurnPage:
		return store.MaxTurnPage
	}
	return limit
}

// idsOf is the turn ids of some partials, in order, once each.
func idsOf(parts ...[]store.TurnPartial) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, group := range parts {
		for _, p := range group {
			if _, dup := seen[p.TurnID]; dup {
				continue
			}
			seen[p.TurnID] = struct{}{}
			out = append(out, p.TurnID)
		}
	}
	return out
}

// spendPart is one node's per-phase spend records of a window, newest first.
type spendPart struct {
	Records []tokens.Record `json:"records"`

	// Full says the node holds more records past the last one here: its
	// read stopped at the limit, or its reply was cut to fit the
	// transport. See [MergeSpend].
	Full bool `json:"full"`
}

func (p spendPart) rows() int { return len(p.Records) }

func (p spendPart) keep(n int) any {
	return spendPart{Records: p.Records[:n], Full: true}
}

// spendPartOf reads one node's spend records of a window, floored at q.FloorAt —
// the asker's instant, for [turnsPartOf]'s reason.
func spendPartOf(ctx context.Context, log *store.EventLog, q store.PhaseTokenQuery) (spendPart, error) {
	records, err := log.PhaseTokens(ctx, q)
	if err != nil {
		return spendPart{}, err
	}
	return spendPart{Records: records, Full: q.Limit > 0 && len(records) >= q.Limit}, nil
}
