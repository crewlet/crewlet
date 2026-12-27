package eventfan

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/tokens"
	"github.com/crewlet/crewlet/internal/words"
)

// FleetReadBudget is how long a history read waits for the other nodes.
//
// TWO SECONDS, a judgement, not a measurement: no fleet with thirty days of
// history has been measured. Above, the reader bounds it: a longer dashboard
// read is one a person gave up on, and the API's unavailable-retry is five
// seconds, which a read must finish well inside or the two overlap. Below, the
// work: each node's part is one indexed read of its own store, milliseconds
// idle, so a node silent for two seconds is worth naming rather than waiting
// for. The `history_partial` alarm borrows it rather than holding a second
// opinion (ADR-0015).
const FleetReadBudget = 2 * time.Second

// Fleet answers history questions for the whole fleet.
//
// THE LOCAL READ IS NOT A PARTICIPANT LIKE THE OTHERS. A data node's own store
// is read directly, never through the broker, and in parallel with the scatter
// — so a fleet read costs the slower of the two rather than their sum, and a
// broker that hiccupped costs the peers' rows rather than the whole answer. A
// node without `data` has no part of its own: it only asks.
type Fleet struct {
	// Self is this node's id: what it asks as, and on a data node its name
	// in every coverage.
	Self string

	// Local is this node's own event store. Nil on a node without `data`,
	// whose store keeps no history (custody hands its events to a data node,
	// internal/observe): it reads no part of its own, asks every node the
	// roster names, and is never named in a coverage, since no answer is
	// read from it.
	Local *store.EventLog

	// Queue reaches the rest of the fleet. NIL IS A LEGAL DEPLOYMENT — a
	// single node, an embedded engine, a test — and it means this node's
	// store is the fleet's.
	Queue queue.EventQueue

	// Roster answers which data nodes are live. A data node is always one
	// of them, roster or not. Nil means this node alone, or nobody on a
	// node without `data`. An error still scatters — whoever answers is merged
	// — but the answer cannot be called complete, because nobody can say
	// who was missing.
	Roster func(ctx context.Context) ([]string, error)

	// Budget bounds the wait for the peers. Zero takes [FleetReadBudget].
	Budget time.Duration

	// Report is told what every answer covered and what it took — the one
	// input the `history_partial` alarm has. A hook rather than a metrics
	// dependency, so this package does not import the recorder to say one
	// sentence. Nil counts nothing.
	Report func(Question, Coverage, time.Duration)

	// FleetTime is the ASKER'S fleet time, required: every question is
	// asked at ONE reading of it ([fleettime.Clock.AskedAt]), whose earliest
	// edge this node's own read and every peer's count the history back
	// from and whose latest caps a window's newest rows — see
	// [store.EventLog]. Read to the microsecond ([instant]).
	//
	// A dependency rather than a clock read buried in each question,
	// because the instant is what the answer is about: a question asked of
	// three nodes is one question only if all three answer it as of the
	// same moment, and the moment has to come from one place to be one.
	FleetTime fleettime.Clock
}

// now is the pair a question is asked at, read ONCE per question: the floor
// at the earliest the fleet's time can be, so no row inside the history is
// hidden, and the ceiling at the latest, so no row stamped by then is.
func (f *Fleet) now() (floorAt, at time.Time) {
	floorAt, at = f.FleetTime.AskedAt()
	return instant(floorAt), instant(at)
}

// AskedAt is ONE reading of the asker's fleet time as the pair a question is
// asked at ([store.ListQuery.At]), for a caller that pins several questions to
// one instant, or claims what a read covered from the floor it was read at.
func (f *Fleet) AskedAt() (floorAt, at time.Time) { return f.now() }

// asked is the pair a question is asked at: the one its caller pinned —
// another answer's own, so the two halves of one screen share it — or [now].
// A caller pins both or neither; the store refuses half a pair.
func (f *Fleet) asked(floorAt, at time.Time) (time.Time, time.Time) {
	if floorAt.IsZero() && at.IsZero() {
		return f.now()
	}
	return instant(floorAt), instant(at)
}

// instant is t at the STORE'S RESOLUTION, the microsecond ([store.EncodeTime]).
//
// Finer than that, one instant is two edges. Every statement floors at the
// ENCODED instant, which drops the nanoseconds, while every comparison the
// asker makes itself — the window it pins, the window a caller names beside an
// answer — reads them. So a row at the floor's
// own microsecond was inside the history to the store and under it to the
// asker: counted by one question of an answer and missing from the listing
// beside it. Read at the microsecond, the floor is one value on both sides.
func instant(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }

// Solo is a fleet of this node alone: its own store, nobody to ask.
//
// What a single node, an embedded engine and a test read history through — the
// answer is exactly the store's, with a coverage that says so.
func Solo(self string, local *store.EventLog, fleet fleettime.Clock) *Fleet {
	return &Fleet{Self: self, Local: local, FleetTime: fleet}
}

// Listing is a keyset page from the fleet, newest first.
type Listing struct {
	Rows []store.EventRecord

	// More says rows exist past this page. See [MergeListing]. EXACT for the
	// phase listings, whose reads ask one row past the page; for the event
	// list it is "a node's page filled", which its answer never reads as a
	// cursor — see listPartOf.
	More bool

	// FloorAt and At are the pair the page was asked at, every node's floor
	// counted back from FloorAt — for [TurnDetail.At]'s reason: a caller
	// composing one answer from this page and a second read asks the second
	// at the same pair.
	FloorAt, At time.Time
}

// Trace is every row of one trace the fleet holds, up to the cap.
type Trace struct {
	Rows []store.EventRecord

	// Total is how many rows the fleet holds; greater than len(Rows) means
	// the view is cut.
	Total int
}

// TurnDetail is one turn from every data node holding part of it.
type TurnDetail struct {
	Rows   []store.EventRecord
	Total  int
	Traces []string

	// Nodes is every node that PUBLISHED any of this turn's events, sorted —
	// where the turn RAN. More than one for a turn resumed on another node
	// after a restart, or one whose seat moved while its executor was out.
	//
	// READ OFF THE ROWS ([store.EventRecord.Node]), never off which node
	// answered: a node without the `data` role keeps no event log, and the
	// data node that keeps its events in custody (ADR-0025) holds a turn it
	// never ran, so the nodes holding a turn name the custody keeper where
	// an operator needs the agent host. Asked of every answering node's
	// whole share rather than of the rows returned, so a node whose rows
	// fell in a capped read's middle is still named.
	Nodes []string

	// FloorAt and At are the pair the turn was asked at, every node's part
	// floored counting back from FloorAt. Returned so a caller composing ONE
	// answer from this read and another — the turn page's other attempts —
	// asks the second at the same pair ([store.TurnQuery.At]): read at a
	// later one, a row between the two horizons is in this turn and missing
	// from the second read, which then lists the turn shown as starting
	// later, or not at all.
	FloorAt, At time.Time
}

// MeetDetail is one meet from every data node holding part of it, payload
// included (docs/concepts/meets.md).
type MeetDetail struct {
	// Rows is every row of the meet, oldest first but for its messages, in
	// the order the meet numbered them ([MergeMeet]).
	Rows []store.EventRecord

	// Cut is a read that did not return every row the fleet holds: a node's
	// reply cut to the transport, or a meet past the read's cap.
	Cut bool
}

// TurnPage is a page of turns from the fleet.
type TurnPage struct {
	Turns []store.Turn

	// Next is the position to resume from — where the page's last turn is
	// listed, and that turn's id ([store.TurnCursor]) — or nil at the end,
	// and always nil for a page ranked by tokens, which is a ranking rather
	// than a walk.
	Next *store.TurnCursor
}

// ---- the scatter ------------------------------------------------------- //

// peer is one peer's decoded answer.
type peer[T any] struct {
	node string
	part T
}

// gathered is one scatter's outcome.
type gathered[T any] struct {
	// mine is this node's own part, read only where it has one ([Fleet.Local]).
	mine     T
	hasMine  bool
	peers    []peer[T]
	coverage Coverage
	// fanned says anybody else was asked, so a caller knows whether a
	// second scatter could add anything.
	fanned bool
}

// gather asks every live data node one question and reads this node's own
// answer beside it.
func gather[T any](ctx context.Context, f *Fleet, q Question, params any, ids []string,
	local func(context.Context) (T, error),
) (gathered[T], error) {
	var zero gathered[T]
	roster, rosterErr := f.roster(ctx)
	var peers []string
	for _, node := range roster {
		if node != f.Self {
			peers = append(peers, node)
		}
	}
	fan := f.Queue != nil && (rosterErr != nil || len(peers) > 0)

	// heard is one reply as the scatter read it: whose it is, its part, and
	// — when it is not an answer — why ([decodeReply]).
	type heard struct {
		node string
		part T
		why  string
	}
	type scattered struct {
		replies []heard
		err     error
	}
	var replies chan scattered
	budget := cmp.Or(f.Budget, FleetReadBudget)
	version := Protocol
	if fan {
		body, err := json.Marshal(params)
		if err != nil {
			return zero, fmt.Errorf("eventfan: encode the %s parameters: %w", q, err)
		}
		req, err := json.Marshal(request{
			Version: version, Asker: f.Self, Question: q, Params: body, TurnIDs: ids,
		})
		if err != nil {
			return zero, fmt.Errorf("eventfan: encode a %s request: %w", q, err)
		}
		// WAIT FOR EVERY PEER THE ROSTER NAMES, BY NAME, so the read
		// returns the moment the last of them answers rather than at the
		// budget — and never at a COUNT of replies. Every node serves
		// ([Serve]), a node the roster does not hold among them: one
		// draining, which gives its presence back first and serves until
		// it stops, and one that joined since the roster was read. A
		// scatter's replies carry no sender, so a read that ended at as
		// many replies as the roster has peers ended on such a node's
		// answer before a named peer's, which the coverage then called
		// silent for the whole budget and the merge went without. Each
		// reply is read as it arrives, and names its node. An unknown
		// roster waits the budget out: nobody can say who is coming.
		unheard := map[string]bool{}
		for _, node := range peers {
			unheard[node] = true
		}
		replies = make(chan scattered, 1)
		go func() {
			deadline, done := context.WithTimeout(ctx, budget)
			defer done()
			var got []heard
			// THIS ERR IS THE GOROUTINE'S OWN — the local read below
			// writes the outer one while this is in flight.
			//nolint:govet // shadow: deliberate; see the line above.
			err := f.Queue.AskEach(deadline, Subject, req, func(raw []byte) bool {
				node, part, why := decodeReply[T](raw, version)
				got = append(got, heard{node: node, part: part, why: why})
				delete(unheard, node)
				return rosterErr != nil || len(unheard) > 0
			})
			if errors.Is(err, queue.ErrNobodyServes) {
				err = nil // The fleet was asked, and no peer was there: each is named silent.
			}
			replies <- scattered{got, err}
		}()
	}

	out := gathered[T]{fanned: fan}
	nodes := map[string]NodeCoverage{}
	if f.Local != nil {
		mine, err := local(ctx)
		if err != nil {
			// THE LOCAL READ IS THE ONE FAILURE THAT IS AN ERROR. Every
			// other node's silence is a gap the coverage names; this one
			// is the store under the caller's own feet. The scatter is
			// left to its deadline: its channel is buffered, so it ends
			// on its own.
			return zero, err
		}
		out.mine, out.hasMine = mine, true
		nodes[f.Self] = NodeCoverage{ID: f.Self, Answered: true}
	}
	for _, node := range peers {
		nodes[node] = NodeCoverage{ID: node, Error: fmt.Sprintf(
			"no answer within the %s fleet read budget", budget)}
	}
	if replies != nil {
		got := <-replies
		if got.err != nil {
			for _, node := range peers {
				nodes[node] = NodeCoverage{ID: node, Error: "the fleet could not be " +
					"asked: " + got.err.Error()}
			}
		}
		for _, r := range got.replies {
			if r.node == "" || r.node == f.Self {
				// AN UNREADABLE REPLY IS A MISSING ONE, and one
				// that names nobody cannot even say whose it was:
				// its sender stays counted as not answering.
				continue
			}
			if r.why != "" {
				nodes[r.node] = NodeCoverage{ID: r.node, Error: r.why}
				continue
			}
			nodes[r.node] = NodeCoverage{ID: r.node, Answered: true}
			out.peers = append(out.peers, peer[T]{node: r.node, part: r.part})
		}
	}
	// AN ANSWER FROM NOBODY IS NOT A COMPLETE ONE: a node without `data`
	// that found no data node live read nothing, and empty would read as a
	// quiet company.
	out.coverage.Complete = rosterErr == nil && len(nodes) > 0
	out.coverage.Nodes = []NodeCoverage{}
	for _, n := range nodes {
		out.coverage.Nodes = append(out.coverage.Nodes, n)
		if !n.Answered {
			out.coverage.Complete = false
		}
	}
	slices.SortFunc(out.coverage.Nodes, func(a, b NodeCoverage) int { return cmp.Compare(a.ID, b.ID) })
	// Peers in node order, so a merge that keeps first-seen order is the
	// same merge on every read.
	slices.SortFunc(out.peers, func(a, b peer[T]) int { return cmp.Compare(a.node, b.node) })
	if rosterErr != nil {
		logger.WarnContext(ctx, "history_roster_unreadable", "question", q,
			"error", rosterErr, "detail", "the answer merges whoever replied and "+
				"is reported incomplete, because nobody can say who was missing")
	}
	return out, nil
}

// decodeReply reads one peer's reply to a question asked in version `asked`:
// whose it is, its part, and — when it is not an answer — why.
//
// A REFUSAL IS READ BEFORE THE VERSION, because a peer that refused says why in
// its own words — a node on another build naming the version it was asked in
// is the clearest account there is of why it is missing. An ANSWER in any version but
// the one asked is not read at all: its fields are not the ones the merge
// expects, and a part missing a filter or a summed field is wrong rather than
// short.
func decodeReply[T any](raw []byte, asked int) (node string, part T, why string) {
	var r reply
	if err := json.Unmarshal(raw, &r); err != nil {
		return "", part, ""
	}
	switch {
	case r.Error != "":
		return r.Node, part, r.Error
	case r.Version != asked:
		return r.Node, part, fmt.Sprintf("answered in history protocol v%d, and "+
			"was asked in v%d; it is running a different build", r.Version, asked)
	}
	if err := json.Unmarshal(r.Answer, &part); err != nil {
		return r.Node, part, "its answer could not be read: " + err.Error()
	}
	return r.Node, part, ""
}

// roster is who should answer, this node always included: [gather] asks it
// nothing, and reads its own store only where it has one.
func (f *Fleet) roster(ctx context.Context) ([]string, error) {
	if f.Roster == nil {
		return []string{f.Self}, nil
	}
	nodes, err := f.Roster(ctx)
	if err != nil {
		return []string{f.Self}, err
	}
	if !slices.Contains(nodes, f.Self) {
		// THIS NODE IS ALWAYS PART OF THE ANSWER, whatever presence
		// says: a roster that has not yet seen this node's own lease
		// must not turn its own store into a gap.
		nodes = append(slices.Clone(nodes), f.Self)
	}
	slices.Sort(nodes)
	return slices.Compact(nodes), nil
}

func (f *Fleet) report(q Question, c Coverage, started time.Time) {
	if f.Report != nil {
		f.Report(q, c, time.Since(started))
	}
}

// parts is the asker's part, where it has one, followed by every peer's, in
// node order.
func (g gathered[T]) parts() []T {
	out := make([]T, 0, 1+len(g.peers))
	if g.hasMine {
		out = append(out, g.mine)
	}
	for _, p := range g.peers {
		out = append(out, p.part)
	}
	return out
}

// settle is the second question an answer that COUNTS needs when some node
// named a row rather than counting it: every node's part beside which named
// rows each keeps, and both scatters' coverage. `named` reads a part's rows.
//
// TWO SCATTERS WHEN A ROW IS IN FLIGHT, one otherwise. Each node counts the
// rows it KEEPS and names those it holds of an unsettled custody batch, which a
// second data node may hold too. When any node named one, every node is asked
// which it keeps ([QuestionKept]) and the merge counts each once ([once]); a
// node alone needs none.
//
// A NODE THAT ANSWERED ONLY THE SECOND counted nothing the merge holds, so what
// it keeps is not read: a row it keeps and nobody counted would be in no count.
func settle[T any](ctx context.Context, f *Fleet, first gathered[T],
	named func(T) []store.UnsettledRow,
) ([]Counted[T], Coverage, error) {
	parts := make([]Counted[T], 0, 1+len(first.peers))
	if first.hasMine {
		parts = append(parts, Counted[T]{Node: f.Self, Part: first.mine})
	}
	for _, p := range first.peers {
		parts = append(parts, Counted[T]{Node: p.node, Part: p.part})
	}
	rows := identities(parts, named)
	if len(rows) == 0 || !first.fanned {
		return parts, first.coverage, nil
	}
	second, err := gather(ctx, f, QuestionKept, keptParams{Rows: rows}, nil,
		func(ctx context.Context) (keptPart, error) {
			kept, err := f.Local.KeptRows(ctx, rows)
			return keptPart{Rows: kept}, err
		})
	if err != nil {
		return nil, Coverage{}, err
	}
	if second.hasMine {
		parts[0].Kept = second.mine.Rows
	}
	for _, p := range second.peers {
		if i := slices.IndexFunc(parts, func(c Counted[T]) bool { return c.Node == p.node }); i >= 0 {
			parts[i].Kept = p.part.Rows
		}
	}
	return parts, first.coverage.And(second.coverage), nil
}

// ---- the questions ----------------------------------------------------- //

// List answers a page of the log.
//
// A RELATED-AGENT page is two scatters, for the reason the store's own read is
// two queries: an agent's work is CAUSED by something that names the agent
// nowhere — an inbound webhook, a schedule tick — and across a fleet the cause
// routinely sits in a different node's store from the work, since a delivery
// lands on whichever node the load balancer picked. So once the page is
// merged, every node is asked for the rows of the traces it holds.
func (f *Fleet) List(ctx context.Context, q store.ListQuery) (Listing, Coverage, error) {
	started := time.Now()
	if q.Limit <= 0 {
		q.Limit = store.DefaultListLimit
	}
	// ONE PINNED PAIR for the page and the siblings, on every node.
	q.FloorAt, q.At = f.asked(q.FloorAt, q.At)
	g, err := gather(ctx, f, QuestionEvents, listParamsOf(q), nil,
		func(ctx context.Context) (listPart, error) { return listPartOf(ctx, f.Local, q) })
	if err != nil {
		return Listing{}, Coverage{}, err
	}
	rows, more := MergeListing(g.parts(), q.Limit)
	coverage := g.coverage
	if q.RelatedAgent != "" && g.fanned {
		traces := store.TraceIDsOf(rows)
		if len(traces) > 0 {
			p := traceRowsParams{TraceIDs: traces, Limit: q.Limit, FloorAt: q.FloorAt}
			sib, err := gather(ctx, f, QuestionTraceRows, p, nil,
				func(ctx context.Context) (listPart, error) {
					sibs, err := f.Local.TraceRows(ctx, traces, q.Limit, q.FloorAt)
					return listPart{Rows: sibs}, err
				})
			if err != nil {
				return Listing{}, Coverage{}, err
			}
			var siblings [][]store.EventRecord
			for _, part := range sib.parts() {
				siblings = append(siblings, part.Rows)
			}
			related := union(siblings...)
			if q.FeedOnly {
				// A TRACE'S SIBLINGS CARRY NONE OF THE PAGE'S FILTERS —
				// they are the cause beside the effect, read by trace id
				// alone — but a feed-only page is the feed's rows, and a
				// turn's trace holds every one of its accounting records:
				// the store's own related-agent read narrows them the same
				// way ([store.EventLog.List]).
				related = slices.DeleteFunc(related, func(r store.EventRecord) bool {
					return events.KeptOutOfFeed(r.Type)
				})
			}
			rows = MergeRelated(rows, related, q.Limit, more)
			coverage = coverage.And(sib.coverage)
		}
	}
	f.report(QuestionEvents, coverage, started)
	return Listing{Rows: rows, More: more, FloorAt: q.FloorAt, At: q.At}, coverage, nil
}

// Histogram answers the log's time axis over the fleet.
//
// THE WINDOW IS PINNED to this node's clock before anybody is asked, so every
// node cuts the same bars and floors the rows it counts into them at the same
// instant — see [store.ListQuery.At].
//
// THE PARTIAL BAR IS DROPPED HERE, once, from the sum. Every node cuts a
// window the history clips down to the bucket the floor falls in
// ([store.HistogramQuery.Window]), so every part has the same bars, and the
// axis a caller is shown begins at the first whole bucket inside the history
// ([store.EventHistogram.InsideHistory]), cut at the instant every node was
// asked at.
func (f *Fleet) Histogram(ctx context.Context, q store.HistogramQuery) (store.EventHistogram, Coverage, error) {
	started := time.Now()
	q.FloorAt, q.At = f.asked(q.FloorAt, q.At)
	g, err := gather(ctx, f, QuestionSeries, seriesParamsOf(q), nil,
		func(ctx context.Context) (store.EventHistogram, error) { return f.Local.Histogram(ctx, q) })
	if err != nil {
		return store.EventHistogram{}, Coverage{}, err
	}
	parts, coverage, err := settle(ctx, f, g, histogramNamed)
	if err != nil {
		return store.EventHistogram{}, Coverage{}, err
	}
	merged, refused := MergeSeries(q, parts)
	for _, node := range refused {
		coverage = coverage.And(Coverage{Complete: false, Nodes: []NodeCoverage{{
			ID: node, Error: "it answered a different window, so its bars " +
				"cannot be summed with the others'",
		}}})
	}
	f.report(QuestionSeries, coverage, started)
	return merged.InsideHistory(q.FloorAt), coverage, nil
}

// ByID answers one event, from whichever node holds it.
//
// NOT FOUND ANYWHERE is [store.ErrNotFound], and says which nodes could not be
// asked: a dead link is the ordinary case, and one whose node was merely
// silent is a different fact. A copy under the history horizon is not found
// either: every node floors its lookup at the asker's instant.
func (f *Fleet) ByID(ctx context.Context, id string) (store.EventRecord, Coverage, error) {
	started := time.Now()
	floorAt, _ := f.now()
	g, err := gather(ctx, f, QuestionEvent, idParams{ID: id, FloorAt: floorAt}, nil,
		func(ctx context.Context) (eventPart, error) { return eventPartOf(ctx, f.Local, id, floorAt) })
	if err != nil {
		return store.EventRecord{}, Coverage{}, err
	}
	f.report(QuestionEvent, g.coverage, started)
	rec, found := FirstFound(g.parts())
	if !found {
		if missing := g.coverage.Missing(); len(missing) > 0 {
			return store.EventRecord{}, g.coverage, fmt.Errorf("%w: event %s is held by "+
				"no node that answered, and %s did not answer", store.ErrNotFound, id, words.And(missing))
		}
		return store.EventRecord{}, g.coverage, fmt.Errorf("%w: event %s", store.ErrNotFound, id)
	}
	return rec, g.coverage, nil
}

// Trace answers every row sharing one trace, oldest first.
func (f *Fleet) Trace(ctx context.Context, id string) (Trace, Coverage, error) {
	started := time.Now()
	floorAt, _ := f.now()
	g, err := gather(ctx, f, QuestionTrace, idParams{ID: id, FloorAt: floorAt}, nil,
		func(ctx context.Context) (tracePart, error) { return tracePartOf(ctx, f.Local, id, floorAt) })
	if err != nil {
		return Trace{}, Coverage{}, err
	}
	parts, coverage, err := settle(ctx, f, g,
		func(p tracePart) []store.UnsettledRow { return p.Unsettled })
	if err != nil {
		return Trace{}, Coverage{}, err
	}
	rows, total := MergeTrace(parts)
	f.report(QuestionTrace, coverage, started)
	return Trace{Rows: rows, Total: total}, coverage, nil
}

// Turn answers every event of one turn, from every data node holding part of
// it — which, under custody, is not every node that ran part of it.
func (f *Fleet) Turn(ctx context.Context, id string) (TurnDetail, Coverage, error) {
	started := time.Now()
	floorAt, at := f.now()
	g, err := gather(ctx, f, QuestionTurn, idParams{ID: id, FloorAt: floorAt}, nil,
		func(ctx context.Context) (turnPart, error) { return turnPartOf(ctx, f.Local, id, floorAt) })
	if err != nil {
		return TurnDetail{}, Coverage{}, err
	}
	parts, coverage, err := settle(ctx, f, g,
		func(p turnPart) []store.UnsettledRow { return p.Unsettled })
	if err != nil {
		return TurnDetail{}, Coverage{}, err
	}
	rows, total, traces := MergeTurn(parts)
	f.report(QuestionTurn, coverage, started)
	return TurnDetail{Rows: rows, Total: total, Traces: traces, Nodes: turnNodes(g), FloorAt: floorAt, At: at},
		coverage, nil
}

// Meet answers every row of one meet, from every data node holding part of it:
// each member's rows are written where its seat's turn ran.
func (f *Fleet) Meet(ctx context.Context, id uuid.UUID) (MeetDetail, Coverage, error) {
	started := time.Now()
	floorAt, _ := f.now()
	key := id.String()
	g, err := gather(ctx, f, QuestionMeet, idParams{ID: key, FloorAt: floorAt}, nil,
		func(ctx context.Context) (meetPart, error) { return meetPartOf(ctx, f.Local, key, floorAt) })
	if err != nil {
		return MeetDetail{}, Coverage{}, err
	}
	parts, coverage, err := settle(ctx, f, g,
		func(p meetPart) []store.UnsettledRow { return p.Unsettled })
	if err != nil {
		return MeetDetail{}, Coverage{}, err
	}
	rows, total := MergeMeet(parts)
	f.report(QuestionMeet, coverage, started)
	return MeetDetail{Rows: rows, Cut: total > len(rows)}, coverage, nil
}

// turnNodes is every node that published part of the turn, by every answering
// node's own rows ([turnPart.Nodes]): the union, since a node resumed on
// another host and a custody keeper's copy in flight both name origins
// another answer names too.
func turnNodes(g gathered[turnPart]) []string {
	nodes := []string{}
	for _, part := range g.parts() {
		nodes = append(nodes, part.Nodes...)
	}
	slices.Sort(nodes)
	return slices.Compact(nodes)
}

// Phases answers the company's phase records — every phase's own, and every
// collected launch of an executor's run ([store.EventLog.Phases]) — newest
// first, payload included, or one seat's, named by the id every node derives
// for its handle.
func (f *Fleet) Phases(ctx context.Context, agentID string, limit int, before *store.Cursor) (Listing, Coverage, error) {
	started := time.Now()
	limit = phaseLimit(limit)
	floorAt, at := f.now()
	p := phasesParams{AgentID: agentID, Limit: limit, Before: cursorOf(before), FloorAt: floorAt}
	g, err := gather(ctx, f, QuestionPhases, p, nil,
		func(ctx context.Context) (listPart, error) {
			rows, more, err := f.Local.Phases(ctx, agentID, limit, AnswerBytes, before, floorAt)
			return listPart{Rows: rows, Full: more}, err
		})
	if err != nil {
		return Listing{}, Coverage{}, err
	}
	rows, more := MergeListing(g.parts(), limit)
	f.report(QuestionPhases, g.coverage, started)
	return Listing{Rows: rows, More: more, FloorAt: floorAt, At: at}, g.coverage, nil
}

// SeatPhases answers one seat's phase records, newest first, payload included —
// the seat named by its agent id, never a role name two seats may share.
//
// A SEAT MOVES — placement hands it to another node when its owner leaves or
// the fleet rebalances — so its history is on every data node that ran it or
// kept its events in custody while it ran on a node without `data`, and the
// seat page read from one node showed only the turns since the last move.
func (f *Fleet) SeatPhases(ctx context.Context, agentID string, before *store.Cursor) (Listing, Coverage, error) {
	started := time.Now()
	if agentID == "" {
		// A SEAT NOBODY CAN NAME is a question with no answer, not one
		// with an empty one — the store says so the same way.
		return Listing{}, f.alone(), nil
	}
	floorAt, at := f.now()
	p := phasesParams{AgentID: agentID, Before: cursorOf(before), FloorAt: floorAt}
	g, err := gather(ctx, f, QuestionSeatPhases, p, nil,
		func(ctx context.Context) (listPart, error) {
			rows, more, err := f.Local.AgentPhases(ctx, agentID, AnswerBytes, before, floorAt)
			return listPart{Rows: rows, Full: more}, err
		})
	if err != nil {
		return Listing{}, Coverage{}, err
	}
	rows, more := MergeListing(g.parts(), store.AgentPhaseLimit)
	f.report(QuestionSeatPhases, g.coverage, started)
	return Listing{Rows: rows, More: more, FloorAt: floorAt, At: at}, g.coverage, nil
}

// Turns answers a page of turns, one row per turn however many nodes it ran on.
//
// TWO SCATTERS: the node a turn is SELECTED on is not the only one holding it.
// The first asks every data node for its page, the second for its share of
// exactly the turns any listed, so a resumed turn folds from both halves.
//
// A page by START is exact down to the newest point any full page stopped at
// ([MergeListing]'s reason); a point is a start AND a turn id
// ([store.TurnCursor]), as two turns can start at one microsecond. A page by
// TOKENS ranks each node's top candidates by MERGED totals: it can miss a turn
// split across nodes when every half fell below every cut, which is stated, not
// hidden, as a ranking has no cursor to be honest about.
func (f *Fleet) Turns(ctx context.Context, q store.TurnQuery) (TurnPage, Coverage, error) {
	started := time.Now()
	if !q.Sort.Valid() {
		return TurnPage{}, Coverage{}, fmt.Errorf("%w: sort %q is not one of %s",
			store.ErrTurnSort, q.Sort, words.Or(store.TurnSorts))
	}
	byTokens := q.Sort == store.TurnSortTokens
	if byTokens && q.Before != nil {
		return TurnPage{}, Coverage{}, ErrRankedCursor
	}
	q.Limit = turnPage(q.Limit)
	q.IDs = nil
	// THE WINDOW IS PINNED to the caller's pair (`q.FloorAt` and `q.At`, read
	// here once only when it pinned none) before anybody is asked, for
	// [Fleet.PhaseTokens]' reason and because a node's half of a resumed turn
	// can start inside the window while the turn began outside it elsewhere.
	// The pair travels with it, so every node floors the window and its
	// shares at the asker's horizon, not its own ([store.TurnQuery.At]).
	q.FloorAt, q.At = f.asked(q.FloorAt, q.At)
	q.Since, q.Until = q.Window(q.FloorAt)
	q.SinceDays = 0
	wire := turnsParamsOf(q)
	first, err := gather(ctx, f, QuestionTurns, wire, nil,
		func(ctx context.Context) (turnsPart, error) { return turnsPartOf(ctx, f.Local, q) })
	if err != nil {
		return TurnPage{}, Coverage{}, err
	}
	var turns []pagedTurn
	coverage := first.coverage
	more := false
	// THE HORIZON IS A POSITION, start and id: the newest last turn of any
	// full node's page, which every node's page orders by both.
	var horizon *store.TurnCursor
	for _, part := range first.parts() {
		if !part.Full {
			continue
		}
		more = true
		if n := len(part.Turns); n > 0 && !byTokens {
			last := part.Turns[n-1]
			if horizon == nil || horizon.Before(last.StartedAt, last.TurnID) {
				horizon = &store.TurnCursor{Start: last.StartedAt, TurnID: last.TurnID}
			}
		}
	}
	if !first.fanned {
		// NOBODY ELSE WAS ASKED: the one page there is (this node's, which
		// is the fleet) is whole as it stands, and every turn on it is
		// listed where it began.
		for _, part := range first.parts() {
			for _, p := range part.Turns {
				turns = append(turns, pagedTurn{TurnPartial: p, listedAt: p.StartedAt})
			}
		}
	} else {
		// A TURN IS PAGED BY WHERE IT IS LISTED, not where it began. The
		// cursor is a position on each node's own page, so a turn resumes
		// only at the earliest start among the nodes that LIST it (each says
		// so on the second scatter, [store.EventLog.ListedTurns]); the fold
		// says where it began and that start is shown. They differ for a
		// turn whose earliest half its node does not list, like the clean
		// half of a turn that failed later, under a page of failures: paged
		// by the shown start, it sat below a position no page reached.
		lists := make([][]store.TurnPartial, 0, 1+len(first.peers))
		listed := listings{}
		for _, part := range first.parts() {
			lists = append(lists, part.Turns)
			// A TURN ON A NODE'S PAGE IS LISTED THERE, whatever its share
			// says below — the evidence a share read a moment later cannot
			// take back.
			for _, p := range part.Turns {
				listed.at(p.TurnID, p.StartedAt)
			}
		}
		var partials []store.TurnPartial
		ids := idsOf(lists...)
		if len(ids) > 0 {
			share := q
			share.IDs = ids
			second, err := gather(ctx, f, QuestionTurns, wire, ids,
				func(ctx context.Context) (turnsPart, error) {
					return turnsPartOf(ctx, f.Local, share)
				})
			if err != nil {
				return TurnPage{}, Coverage{}, err
			}
			for _, part := range second.parts() {
				// WHERE EACH NODE'S PAGE LISTS ITS SHARE, by the node's own
				// judgement ([turnsPart.Listed]).
				for _, p := range part.Turns {
					if slices.Contains(part.Listed, p.TurnID) {
						listed.at(p.TurnID, p.StartedAt)
					}
				}
			}
			// EACH SHARE SUMS THE ROWS ITS NODE KEEPS, and a row a custody
			// batch in flight puts on two nodes is added once ([settle]).
			shares, sharesCoverage, err := settle(ctx, f, second,
				func(p turnsPart) []store.UnsettledRow { return p.Unsettled })
			if err != nil {
				return TurnPage{}, Coverage{}, err
			}
			partials = MergeTurnShares(shares)
			coverage = coverage.And(sharesCoverage)
		}
		for _, p := range partials {
			turns = append(turns, pagedTurn{TurnPartial: p, listedAt: listed[p.TurnID]})
		}
		// THE TURN-LEVEL FILTERS AGAIN, over the WHOLE turn: a node lists a
		// turn as clean when its own half is, and the other half may have
		// failed. The cursor is on where the turn is listed, which is what
		// the cursor that led here was taken from.
		turns = slices.DeleteFunc(turns, func(t pagedTurn) bool {
			if q.Failed != nil && t.Failed != *q.Failed {
				return true
			}
			if t.StartedAt.Before(q.Since) {
				return true
			}
			return !byTokens && q.Before != nil && !q.Before.Before(t.listedAt, t.TurnID)
		})
		if byTokens {
			slices.SortStableFunc(turns, func(a, b pagedTurn) int {
				return cmp.Or(cmp.Compare(b.TotalTokens, a.TotalTokens),
					b.StartedAt.Compare(a.StartedAt), cmp.Compare(b.TurnID, a.TurnID))
			})
		} else {
			slices.SortStableFunc(turns, func(a, b pagedTurn) int {
				return cmp.Or(b.listedAt.Compare(a.listedAt), cmp.Compare(b.TurnID, a.TurnID))
			})
			if horizon != nil {
				turns = slices.DeleteFunc(turns, func(t pagedTurn) bool {
					return horizon.Before(t.listedAt, t.TurnID)
				})
			}
		}
	}
	if len(turns) > q.Limit {
		turns, more = turns[:q.Limit], true
	}
	page := TurnPage{Turns: make([]store.Turn, 0, len(turns))}
	for _, t := range turns {
		page.Turns = append(page.Turns, t.Turn())
	}
	// A CURSOR ONLY WHERE THERE IS MORE. Every non-empty page used to carry
	// one, so the last page of a seat's forty-seven turns offered "older"
	// and a reader who asked got an empty page — and a client counting what
	// it had loaded could only ever write it as a floor ("47+"), because the
	// answer never said the walk had ended, which is what a nil `Next` is
	// documented to say. It is where the page's last turn is LISTED, never
	// the start shown for it, which may be a position no node's page reaches
	// — and that turn's id, without which a turn listed at the same instant
	// past the page's cut lay behind the next page's cursor and on no page.
	if !byTokens && more {
		switch {
		case len(turns) > 0:
			last := turns[len(turns)-1]
			page.Next = &store.TurnCursor{Start: last.listedAt, TurnID: last.TurnID}
		case horizon != nil:
			// NOTHING BETWEEN THE CURSOR AND THE HORIZON, and more past
			// it: resume from the horizon rather than report an end.
			page.Next = horizon
		}
	}
	f.report(QuestionTurns, coverage, started)
	return page, coverage, nil
}

// pagedTurn is a folded turn and where a page lists it.
type pagedTurn struct {
	store.TurnPartial

	// listedAt is the earliest start at which a node's page lists the turn:
	// what it is ordered and cut by, with its id, and what a cursor after it
	// is.
	listedAt time.Time
}

// listings is the earliest start at which any node lists each turn.
type listings map[string]time.Time

func (l listings) at(id string, start time.Time) {
	if seen, ok := l[id]; !ok || start.Before(seen) {
		l[id] = start
	}
}

// PhaseTokenPage is how many spend records one node sends in one reply of a
// paged phase-token read ([Fleet.PhaseTokens]).
//
// SIZED FROM THE TRANSPORT. A reply is at most [queue.MaxPayloadBytes] (8 MiB)
// and a spend record encodes to about 590 bytes of JSON, so 4 096 records are
// about 2.4 MiB, under a third of the ceiling: room for names three times the
// measured ones. A cut reply loses nothing (the next page resumes) but costs
// fifteen encodes past the ceiling inside the read budget. A larger page saves
// round trips only for a fleet holding more than this in its window.
const PhaseTokenPage = 4096

// PhaseTokens answers the per-phase spend records of a window from every data
// node, newest first, cut to the query's limit: the live spend rollup's seed.
//
// THE WINDOW IS PINNED to the caller's instant ([store.PhaseTokenQuery.At], read
// once only when unpinned) before anybody is asked, for [Fleet.Histogram]'s
// reason: a second clock reading makes the rows and the label two windows.
//
// READ IN PAGES OF [PhaseTokenPage], each resuming strictly below the last
// record kept, never one reply per node: a busy node's company-day exceeds one
// reply, and the merge, which cannot place a record older than a cut node's
// last, cut EVERY node at that horizon. A page this node could not finish stops
// the walk with the newest records, and the coverage says it is short.
func (f *Fleet) PhaseTokens(ctx context.Context, q store.PhaseTokenQuery) ([]tokens.Record, Coverage, error) {
	return f.phaseTokens(ctx, q, PhaseTokenPage)
}

// phaseTokens is [Fleet.PhaseTokens] in pages of size records — a parameter so
// the suite can walk pages of a window it can afford to write.
func (f *Fleet) phaseTokens(ctx context.Context, q store.PhaseTokenQuery, size int) ([]tokens.Record, Coverage, error) {
	started := time.Now()
	q.FloorAt, q.At = f.asked(q.FloorAt, q.At)
	q.Since, q.Until = q.Window(q.FloorAt, q.At)
	q.SinceDays = 0
	q.Before = nil
	var (
		out      []tokens.Record
		coverage Coverage
	)
	for pages := 0; ; pages++ {
		page := q
		page.Limit = size
		if q.Limit > 0 {
			page.Limit = min(page.Limit, q.Limit-len(out))
		}
		g, err := gather(ctx, f, QuestionPhaseTokens, phaseTokenParamsOf(page), nil,
			func(ctx context.Context) (spendPart, error) { return spendPartOf(ctx, f.Local, page) })
		if err != nil {
			if pages == 0 {
				return nil, Coverage{}, err
			}
			coverage = coverage.And(Coverage{Nodes: []NodeCoverage{{ID: f.Self, Error: fmt.Sprintf(
				"the window was read %d pages deep and could not be read further: %s",
				pages, err.Error())}}})
			break
		}
		if pages == 0 {
			coverage = g.coverage
		} else {
			coverage = coverage.And(g.coverage)
		}
		records, more := MergeSpend(g.parts(), page.Limit)
		out = append(out, records...)
		if !more || len(records) == 0 || (q.Limit > 0 && len(out) >= q.Limit) {
			break
		}
		last := records[len(records)-1]
		at, err := time.Parse(time.RFC3339Nano, last.Timestamp)
		if err != nil {
			// A RECORD NO CURSOR CAN NAME — the store writes every stamp in
			// this layout, so this is a peer's record that is not one — ends
			// the walk where it is rather than guessing a resumption.
			coverage = coverage.And(Coverage{Nodes: []NodeCoverage{{ID: f.Self, Error: fmt.Sprintf(
				"a spend record's stamp %q names no position, so the window was read "+
					"no further than it", last.Timestamp)}}})
			break
		}
		q.Before = &store.Cursor{Time: at, ID: last.EventID}
	}
	f.report(QuestionPhaseTokens, coverage, started)
	return out, coverage, nil
}

// NotificationOutcomes answers how many notifications each third-party app had
// dropped and merged over `[q.Since, q.At)`, summed across every node.
//
// A COUNT OVER A NAMED WINDOW, never a page of events: the integrations answer
// states one window, which a newest page doesn't.
//
// THE PAIR IS THE ASKER'S, read once when unpinned; a caller naming a window
// beside another read passes that read's pair ([Listing.At]) so both share
// edges: the window's top and every node's floor anchor. Nodes count rows
// they KEEP and name unsettled custody rows
// ([store.NotificationOutcomes.Unsettled]); the asker counts each once
// ([settle], [MergeOutcomes]).
func (f *Fleet) NotificationOutcomes(ctx context.Context, q store.OutcomeQuery) (store.NotificationOutcomes, Coverage, error) {
	started := time.Now()
	q.FloorAt, q.At = f.asked(q.FloorAt, q.At)
	first, err := gather(ctx, f, QuestionNotificationOutcomes, outcomeParamsOf(q), nil,
		func(ctx context.Context) (store.NotificationOutcomes, error) {
			return f.Local.NotificationOutcomes(ctx, q)
		})
	if err != nil {
		return store.NotificationOutcomes{}, Coverage{}, err
	}
	parts, coverage, err := settle(ctx, f, first, outcomesNamed)
	if err != nil {
		return store.NotificationOutcomes{}, Coverage{}, err
	}
	merged := MergeOutcomes(parts)
	f.report(QuestionNotificationOutcomes, coverage, started)
	return merged, coverage, nil
}

// ToolCalls answers one MCP server's newest calls across the fleet, at most
// q.Limit ([store.MaxToolCalls] when it names none or more), newest first.
//
// EVERY DATA NODE'S, because a call is on the phase record of the phase that
// made it, in the event log of the node that ran it or kept its events in
// custody: a seat that moved, or ran on a node without `data`, called the
// server from another node's log. Each node answers its own newest, read out
// of its own records ([store.EventLog.ToolCalls]), and the asker merges them
// ([MergeToolCalls]).
func (f *Fleet) ToolCalls(ctx context.Context, q store.ToolCallQuery) ([]store.ToolCall, Coverage, error) {
	started := time.Now()
	q.FloorAt, q.At = f.asked(q.FloorAt, q.At)
	if q.Limit <= 0 || q.Limit > store.MaxToolCalls {
		q.Limit = store.MaxToolCalls
	}
	g, err := gather(ctx, f, QuestionToolCalls, toolCallsParamsOf(q), nil,
		func(ctx context.Context) (toolCallsPart, error) {
			calls, err := f.Local.ToolCalls(ctx, q)
			return toolCallsPart{Calls: calls}, err
		})
	if err != nil {
		return nil, Coverage{}, err
	}
	calls := MergeToolCalls(g.parts(), q.Limit)
	f.report(QuestionToolCalls, g.coverage, started)
	return calls, g.coverage, nil
}

// ErrRankedCursor refuses a cursor on a page ranked by tokens: a ranking has no
// position to resume from, and paging one by start time would mix two orders
// on one screen.
var ErrRankedCursor = errors.New("eventfan: a page ranked by tokens takes no cursor")
