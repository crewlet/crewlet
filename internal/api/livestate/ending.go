package livestate

import (
	"cmp"
	"time"
)

// A RUN THAT IS OVER AND NOT CLOSED YET is no run in flight, and the running-runs
// panel doesn't list it. The engine is at work on it all the same: what the run owes
// is handed back, its session saved, its box given up. ITS SEAT WORKS meanwhile,
// whatever the run did last, a question it asked included, since nobody is waited on.
// Only once the node holding the seat says that it can't close the run
// ([RunEnding.Stuck]) is the seat stopped ([StoppedEnding]): its whole inbox waits.
//
// FROM THE DURABLE RECORD ALONE, replaced whole by each reconcile: an announced end
// only takes a run off until the next one, which puts it back where it is still there.

// RunEnding is what a run's record says of an ending decided on it.
type RunEnding struct {
	// At is when it was decided, empty where the row doesn't say it yet.
	At string

	// Stuck is its node failing at it at every try, for as long as internal/sandbox
	// counts as stuck.
	Stuck bool
}

// SeatEnding is the run a seat is still to close, as its row says it.
type SeatEnding struct {
	TurnID string `json:"turn_id"`

	// At is when the run's ending was decided, empty where nobody knows.
	At string `json:"at"`
}

// reconcileEndings replaces the runs to be closed with the ones records lists.
//
// Called under s.mu.
func (s *LiveState) reconcileEndings(records []ExecutorRecord, asOf time.Time) {
	s.endings = map[string]ExecutorRecord{}
	for _, rec := range records {
		if rec.Ending == nil || rec.Entry.TurnID == "" {
			continue
		}
		// ITS END WAS ANNOUNCED SINCE THE READ, whose record is then behind.
		if left, ok := s.endingsLeft[rec.Entry.TurnID]; ok && !left.Before(asOf) {
			continue
		}
		s.endings[rec.Entry.TurnID] = rec
	}
	for turnID, left := range s.endingsLeft {
		if left.Before(asOf) {
			delete(s.endingsLeft, turnID)
		}
	}
}

// leaveEnding takes turnID's run off the ones to be closed, its end announced.
//
// Called under s.mu.
func (s *LiveState) leaveEnding(turnID string) {
	delete(s.endings, turnID)
	s.endingsLeft[turnID] = s.clock()
}

// endingsOf is the seat's run to be closed that its row names, one that can't be before
// the others and then the longest decided, and nil for none; and whether it can't be.
//
// Called under s.mu.
func (s *LiveState) endingsOf(agentID string) (*SeatEnding, bool) {
	var first ExecutorRecord
	for _, rec := range s.endings {
		if agentID == "" || rec.Entry.AgentID != agentID {
			continue
		}
		if first.Ending == nil || endsBefore(rec, first) {
			first = rec
		}
	}
	if first.Ending == nil {
		return nil, false
	}
	return &SeatEnding{TurnID: first.Entry.TurnID, At: first.Ending.At}, first.Ending.Stuck
}

func endsBefore(a, b ExecutorRecord) bool {
	if a.Ending.Stuck != b.Ending.Stuck {
		return a.Ending.Stuck
	}
	return cmp.Or(newStamp(a.Ending.At).chronological(newStamp(b.Ending.At)),
		cmp.Compare(a.Entry.TurnID, b.Entry.TurnID)) < 0
}
