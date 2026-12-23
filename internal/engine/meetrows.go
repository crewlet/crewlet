package engine

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tracing"
)

// A MEET'S AUDIT ROWS. Every transition of a meet's record returns its row
// (internal/meet), and this is the one place they are published: after the
// record is written, never before, by the turn that wrote it. A row the
// broker does not take is said and dropped: the record is what the meet runs
// on, and the feed lacking a row loses nothing the meet needs.

// meetWriter is the turn that wrote a meet row: its seat, and Key, its
// participant's key where that is a run's (empty: the seat's), the turn and
// the unit of work it ran for, and the delegation its envelope carries. The
// zero value is the engine, writing for nobody's turn.
type meetWriter struct {
	Seat       string
	Key        string
	TurnID     string
	WorkKey    string
	Depth      int
	Chain      []string
	ParentTurn string
}

// meetWriterOf is run's turn as a meet row's writer.
func meetWriterOf(run sandbox.PendingRun) meetWriter {
	return meetWriter{Seat: run.AgentHandle, TurnID: run.TurnID, WorkKey: run.WorkKey,
		Depth: run.DelegationDepth, Chain: run.DelegationChain}
}

// meetWriterAs is run's turn as a meet row's writer, speaking as the
// participant key names: its seat's own place or one of its runs'.
func meetWriterAs(run sandbox.PendingRun, key string) meetWriter {
	w := meetWriterOf(run)
	if key != run.AgentHandle {
		w.Key = key
	}
	return w
}

// key is the participant w writes as, by its key: its run's where it speaks
// as one, else its seat's; empty for the engine.
func (w meetWriter) key() string { return cmp.Or(w.Key, w.Seat) }

// meetRunKey is run's key as a run participant of its seat ([meet.Participant.Key]).
func meetRunKey(run sandbox.PendingRun) string {
	return meet.Participant{Seat: run.AgentHandle, Run: run.TurnID}.Key()
}

// publishMeetRow publishes row, a pointer to one of the meet's audit rows, on
// its event subject as by wrote it. A turn and work key the row leaves empty
// are by's: a join names its own run's turn, every other row its writer's.
func (e *Engine) publishMeetRow(ctx context.Context, by meetWriter, row events.Payload) {
	payload, err := meetRowBy(by, row)
	if err == nil && (e.backends == nil || e.backends.Queue == nil) {
		err = fmt.Errorf("engine: no broker to record the meet's row on")
	}
	if err == nil {
		ev := events.NewFrom(payload, tracing.TraceOf(ctx))
		ev.Source = by.Seat
		ev.DelegationDepth, ev.DelegationChain, ev.ParentTurnID = by.Depth, slices.Clone(by.Chain), by.ParentTurn
		err = e.backends.Queue.Publish(ctx, topics.Event(ev.Type), ev)
	}
	if err != nil {
		log.WarnContext(ctx, "meet_row_unrecorded", "row", row.EventType(), "seat", by.Seat, "error", err.Error(),
			"detail", "the meet goes on; the feed lacks this row")
	}
}

// meetRowBy is row with by's turn and work key where it has none, still the
// pointer every event's data is; an error for a row that is not a meet's.
func meetRowBy(by meetWriter, row events.Payload) (events.Payload, error) {
	stamp := func(turn, work *string) {
		if *turn == "" {
			*turn = by.TurnID
		}
		if *work == "" {
			*work = by.WorkKey
		}
	}
	switch r := row.(type) {
	case *types.MeetCalled:
		stamp(&r.TurnID, &r.WorkKey)
		return r, nil
	case *types.MeetJoined:
		stamp(&r.TurnID, &r.WorkKey)
		return r, nil
	case *types.MeetDeclined:
		stamp(&r.TurnID, &r.WorkKey)
		return r, nil
	case *types.MeetLeft:
		stamp(&r.TurnID, &r.WorkKey)
		return r, nil
	case *types.MeetMessageSent:
		stamp(&r.TurnID, &r.WorkKey)
		return r, nil
	case *types.MeetClosed:
		stamp(&r.TurnID, &r.WorkKey)
		return r, nil
	case *types.MeetConfirmed:
		stamp(&r.TurnID, &r.WorkKey)
		return r, nil
	case *types.MeetOutcomePosted:
		stamp(&r.TurnID, &r.WorkKey)
		return r, nil
	}
	return nil, fmt.Errorf("engine: %T is not a meet's row, or is not passed by pointer", row)
}
