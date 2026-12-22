package queries

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/store"
)

// maxMarkPages bounds the week of marked reviews read: listing rows with no
// payload, 50 pages of 200, ten thousand reviews that marked a step.
const maxMarkPages = 50

// markedSteps is every problem a turn's review marked in the window before now,
// newest first, read off the phase records' tag, never a payload.
func (s Sources) markedSteps(ctx context.Context, now time.Time) ([]advisor.MarkedStep, error) {
	stream := s.streamOf(s.FleetTime.StartsAgedAt(), now.Add(-advisor.Window), now,
		types.AgentPhaseCompleted{}.EventType(), nil)
	// BY THE MARKS' OWN INDEX, which a type beside them gives up ([store.ListQuery.Marked]).
	stream.q.Marked, stream.q.Type, stream.maxPages = true, "", maxMarkPages
	chart := s.chartHandles()
	var out []advisor.MarkedStep
	for {
		rec, ok, err := stream.next(ctx)
		if err != nil {
			return nil, err
		}
		if !ok {
			return out, nil
		}
		seat, charted := chart[rec.AgentID]
		turn := rec.Tags["turn_id"]
		if !charted || turn == "" {
			continue
		}
		for _, m := range store.MarkedProblems(rec.Tags) {
			out = append(out, advisor.MarkedStep{Seat: seat.handle, Turn: turn, Cause: m.Cause, Problem: m.Problem})
		}
	}
}
