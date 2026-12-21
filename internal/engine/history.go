package engine

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// The fleet's turn-level history, armed: this node answers every peer's
// history questions from its own event store, and asks every live data node
// when it is asked one (ADR-0021).
//
// Every data node answers, in maintenance too: its store alone holds its events
// and the custody batches it keeps for nodes without `data`, so a silent one is
// a gap in every history screen, and maintenance is the window an operator is
// investigating. Answering is not publishing — the scatter rides the broker's
// ephemeral request and reply, writing no stream or record — so the
// maintenance gate has nothing here to stop.

// historyPartial and historyComplete are the history counter's `coverage`
// values, spelled once for the writer and the alarm's reader.
const (
	historyComplete = "complete"
	historyPartial  = "partial"
)

// armHistory builds this node's fleet reader and, on a data node, makes the
// node an answerer.
//
// EVERY NODE READS: a node without `data` runs turns (`seats`), and what a turn
// reads of the history (a seat's pauses, a meet's words) is the fleet's. Only a
// data node ANSWERS: a node without `data` keeps no history (custody puts each
// event it publishes in one data node's log, internal/observe), so its reader
// has no local part, asks the data nodes alone and serves nothing. It always
// has somebody to ask: [New] takes no backends without a broker
// ([Backends.Complete]), and config gives such a node a leaf or a client.
func (e *Engine) armHistory(ctx context.Context) error {
	if e.backends == nil {
		return nil
	}
	e.history = &eventfan.Fleet{
		Self:      e.id,
		Queue:     e.backends.Queue,
		Roster:    e.dataRoster,
		Report:    e.reportHistory,
		FleetTime: e.FleetTime(),
	}
	if e.local == nil || e.backends.Store == nil {
		return nil
	}
	e.history.Local = e.backends.Store.Events()
	if e.backends.Queue == nil {
		// A NODE WITH NO BROKER IS THE FLEET, which is a legal
		// deployment rather than a degradation: its reads are its store.
		return nil
	}
	stop, err := eventfan.Serve(ctx, e.backends.Queue, e.id, e.backends.Store.Events(), e.answerBudget)
	if err != nil {
		return err
	}
	e.stopHistoryServe = stop
	return nil
}

// stopHistory withdraws this node as an answerer. Before the broker closes,
// so a request arriving during the teardown is declined rather than answered
// from a store that is closing.
func (e *Engine) stopHistory(ctx context.Context) {
	if e.stopHistoryServe == nil {
		return
	}
	if err := e.stopHistoryServe(context.WithoutCancel(ctx)); err != nil {
		log.WarnContext(ctx, "history_answerer_not_withdrawn", "error", err)
	}
	e.stopHistoryServe = nil
}

// History is the fleet's turn-level history, read from every live data node —
// what the API answers `events`, `turns`, `trace` and their siblings from, and
// what a turn reads on any node ([Engine.armHistory]).
func (e *Engine) History() *eventfan.Fleet { return e.history }

// reportHistory counts what one history answer covered.
//
// THE ONLY THING THAT LETS `history_partial` FIRE: the alarm is a fraction of
// the answers this node gave, and one whose input nobody records stays silent,
// looking exactly like a fleet whose every node always answers.
func (e *Engine) reportHistory(q eventfan.Question, c eventfan.Coverage, _ time.Duration) {
	if e.metrics == nil {
		return
	}
	coverage := historyComplete
	if !c.Complete {
		coverage = historyPartial
	}
	e.metrics.Add(metrics.HistoryAnswers, 1,
		metrics.Attrs{"question": string(q), "coverage": coverage})
}
