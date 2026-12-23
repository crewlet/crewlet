package engine

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
)

// meetWatch is the meet store's watch, all a wait on a meet's record reads
// ([meet.Store.Watch]).
type meetWatch interface {
	Watch(ctx context.Context, id uuid.UUID) (<-chan meet.Meet, error)
}

// awaitOutcome waits up to bound for every seat joined in the closed meet id,
// closer aside, to confirm or object to its outcome, answering the meet as it
// last read it and the seats that have not answered. A zero bound reads it
// once. The record's revisions are watched rather than polled, so the wait
// ends with the last answer; a watch that stops early (the meet purged, the
// store's watch failed) answers what it last read, which is no less true.
func awaitOutcome(ctx context.Context, meets meetWatch, id uuid.UUID, closer string, bound time.Duration) (
	meet.Meet, []string, error) {

	watch, stop := context.WithCancel(ctx)
	defer stop()
	states, err := meets.Watch(watch, id)
	if err != nil {
		return meet.Meet{}, nil, err
	}
	last := <-states // a watch answers its state now first
	owed := outcomeOwed(last, closer)
	if bound <= 0 || len(owed) == 0 {
		return last, owed, nil
	}
	timer := time.NewTimer(bound)
	defer timer.Stop()
	for {
		select {
		case m, ok := <-states:
			if !ok {
				return last, owed, nil
			}
			last, owed = m, outcomeOwed(m, closer)
			if len(owed) == 0 {
				return last, owed, nil
			}
		case <-timer.C:
			return last, owed, nil
		case <-ctx.Done():
			return meet.Meet{}, nil, ctx.Err()
		}
	}
}

// outcomeOwed is every seat joined in m that has not answered its outcome,
// the seat of closer (a participant's key) aside: what a close's wait waits
// for. A seat that left before the close owes nothing, and a run participant
// is never asked: the outcome is its seat's word ([meet.ErrRunAnswers]).
func outcomeOwed(m meet.Meet, closer string) []string {
	var owed []string
	for _, p := range m.Participants {
		answered := slices.ContainsFunc(m.Confirmations, func(c meet.Confirmation) bool { return c.Seat == p.Seat })
		if p.Run == "" && p.Seat != types.MeetSeatOf(closer) && p.State == meet.StateJoined && !answered {
			owed = append(owed, p.Seat)
		}
	}
	return owed
}

// meetOutcomeAsk is what a seat's close of m asks of the participant key names,
// said after how it closed: an answer to its outcome where that one owes it
// ([outcomeOwed]), else nothing: a run participant, the closer's seat in its other
// place, and a seat that answered already read the outcome and answer nothing.
// "" where Crewlet closed m, with no outcome.
func meetOutcomeAsk(m meet.Meet, key string) string {
	switch {
	case m.ClosedBy == "":
		return ""
	case slices.Contains(outcomeOwed(m, m.ClosedBy), key):
		return " Read it, then confirm or object to it, once for your seat."
	}
	return " Read it: this run has nothing to answer."
}
