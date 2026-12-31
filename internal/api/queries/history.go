package queries

import (
	"context"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/store"
)

// FleetEvents is how the history answers read the fleet's event stores.
//
// DECLARED HERE, by the consumer, and every method answers a
// [eventfan.Coverage] beside its answer. That signature is the enforcement
// ADR-0021 names: a store answers a page and nothing about who it is missing,
// so a bare *store.EventLog does not satisfy this and a read that quietly
// describes one node does not compile. [eventfan.Fleet] is the implementation.
type FleetEvents interface {
	List(ctx context.Context, q store.ListQuery) (eventfan.Listing, eventfan.Coverage, error)
	Histogram(ctx context.Context, q store.HistogramQuery) (store.EventHistogram, eventfan.Coverage, error)
	ByID(ctx context.Context, id string) (store.EventRecord, eventfan.Coverage, error)
	Trace(ctx context.Context, id string) (eventfan.Trace, eventfan.Coverage, error)
	Turn(ctx context.Context, id string) (eventfan.TurnDetail, eventfan.Coverage, error)
	// Meet is every row carrying one meet's id, payload included: its
	// messages in the meet's own order, the rest by time.
	Meet(ctx context.Context, id uuid.UUID) (eventfan.MeetDetail, eventfan.Coverage, error)
	// Turns is asked at [store.TurnQuery.At]'s pair, which every node cuts
	// a window of whole days from — one reading of the fleet's time, so
	// pages cut a moment apart are never merged, and a second read composed
	// into one answer with a first is asked at the first one's pair
	// ([eventfan.TurnDetail.At]).
	Turns(ctx context.Context, q store.TurnQuery) (eventfan.TurnPage, eventfan.Coverage, error)
	Phases(ctx context.Context, agentID string, limit int, before *store.Cursor) (eventfan.Listing, eventfan.Coverage, error)
	// SeatPhases is one seat's finished calls by its AGENT ID alone: a role
	// name is shared by every seat a unit template stamps out.
	SeatPhases(ctx context.Context, agentID string, before *store.Cursor) (eventfan.Listing, eventfan.Coverage, error)
	NotificationOutcomes(ctx context.Context, q store.OutcomeQuery) (store.NotificationOutcomes, eventfan.Coverage, error)
	// ToolCalls is one MCP server's newest calls, out of the phase records
	// that made them on every data node.
	ToolCalls(ctx context.Context, q store.ToolCallQuery) ([]store.ToolCall, eventfan.Coverage, error)
}

var _ FleetEvents = (*eventfan.Fleet)(nil)

// EventAnswer is the `event` answer: the record, with the coverage of the
// search for it beside its own fields.
//
// EMBEDDED, so the record's fields stay where every reader already finds them
// and `coverage` is one more key — additive, as every answer's evolution is.
type EventAnswer struct {
	store.EventRecord
	Coverage eventfan.Coverage `json:"coverage"`
	// EmailsWithheld says why the record's words are missing, absent where none are ([emailWords]).
	EmailsWithheld string `json:"emails_withheld,omitempty"`
}

// SeriesAnswer is the `event_series` answer: the fleet's summed axis, and which
// nodes it was summed over.
type SeriesAnswer struct {
	store.EventHistogram
	Coverage eventfan.Coverage `json:"coverage"`
}
