package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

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
// on, and the feed lacking a row loses nothing the meet needs. The rows of
// Crewlet's own words alone are owed until the broker takes them
// ([Engine.recordWord]).

// meetWriter is the turn that wrote a meet row: its seat, the turn and the unit
// of work it ran for, and the delegation its envelope carries. The zero value is
// the engine, writing for nobody's turn.
type meetWriter struct {
	// Person is a person's message, which no turn wrote: Seat and Depth are the meet's
	// caller's, so what the message starts is no less deep than the meet's own turns.
	Person     bool
	Seat       string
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

// source is the event source of what w wrote: its seat, or that of everything people do.
func (w meetWriter) source() string {
	if w.Person {
		return types.OperatorSource
	}
	return w.Seat
}

// meetRunKey is run's key as a run participant of its seat ([meet.Participant.Key]).
func meetRunKey(run sandbox.PendingRun) string {
	return meet.Participant{Seat: run.AgentHandle, Run: run.TurnID}.Key()
}

// publishMeetRow publishes row, a pointer to one of the meet's audit rows, on
// its event subject as by wrote it. A turn and work key the row leaves empty
// are by's: a join names its own run's turn, every other row its writer's.
func (e *Engine) publishMeetRow(ctx context.Context, by meetWriter, row events.Payload) {
	if err := e.sendMeetRow(ctx, by, row, uuid.New(), time.Time{}); err != nil {
		log.WarnContext(ctx, "meet_row_unrecorded", "row", row.EventType(), "seat", by.Seat, "error", err.Error(),
			"detail", "the meet goes on; the feed lacks this row")
	}
}

// sendMeetRow publishes row as [Engine.publishMeetRow] does, under id and at the
// instant at (zero: now), which together are the row's identity in the event log.
func (e *Engine) sendMeetRow(ctx context.Context, by meetWriter, row events.Payload, id uuid.UUID,
	at time.Time) error {

	payload, err := meetRowBy(by, row)
	if err != nil {
		return err
	}
	if e.backends == nil || e.backends.Queue == nil {
		return errors.New("engine: no broker to record the meet's row on")
	}
	ev := events.NewFrom(payload, tracing.TraceOf(ctx))
	ev.ID, ev.Timestamp, ev.Source = id, at, by.source()
	ev.DelegationDepth, ev.DelegationChain, ev.ParentTurnID = by.Depth, slices.Clone(by.Chain), by.ParentTurn
	return e.backends.Queue.Publish(ctx, topics.Event(ev.Type), ev)
}

// meetRowID is the id of m's row of message seq, the same however often it is sent.
func meetRowID(m meet.Meet, seq int, row events.Payload) uuid.UUID {
	return uuid.NewSHA1(meetRowNamespace, []byte(m.ID.String()+"/"+strconv.Itoa(seq)+"/"+row.EventType()))
}

// meetRowNamespace is the namespace of [meetRowID].
var meetRowNamespace = uuid.NewSHA1(uuid.NameSpaceOID, []byte("crewlet.meet.row"))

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
	case *types.MeetDone:
		stamp(&r.TurnID, &r.WorkKey)
		return r, nil
	case *types.MeetOutcomePosted:
		stamp(&r.TurnID, &r.WorkKey)
		return r, nil
	}
	return nil, fmt.Errorf("engine: %T is not a meet's row, or is not passed by pointer", row)
}
