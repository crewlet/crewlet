package livestate

import (
	"cmp"
	"time"
)

// A RUN THAT IS OVER AND NOT CLOSED YET is no run in flight, and the running-runs
// panel doesn't list it. The engine is at work on it all the same: what the run owes
// is handed back, its session saved, its box given up. ITS SEAT WORKS meanwhile,
// whatever the run did last, a question it asked included, since nobody is waited on.
// Once the node holding the seat says that it can't close the run ([RunEnding.Stuck]),
// the run is no work of the seat's, and where the seat's whole inbox waits for it
// ([RunEnding.HoldsInbox]) the seat is stopped ([StoppedEnding]).
//
// FROM THE DURABLE RECORD ALONE, replaced whole by each reconcile: an announced end
// only takes a run off until later ones put it back where it is still there.

// RunEnding is what a run's record says of an ending decided on it.
type RunEnding struct {
	// At is when it was decided, empty where the row doesn't say it yet.
	At string

	// Stuck is its node failing at it at every try, for as long as internal/sandbox
	// counts as stuck, and HoldsInbox that its seat's whole inbox waits for it then.
	Stuck      bool
	HoldsInbox bool
}

// SeatEnding is the run a seat is still to close, as its row says it.
type SeatEnding struct {
	TurnID string `json:"turn_id"`

	// At is when the run's ending was decided, empty where nobody knows.
	At string `json:"at"`

	// Stuck is that it can't be closed ([RunEnding.Stuck]), and HoldsInbox that the seat's
	// messages all wait for it. One that is stuck and doesn't hold them takes up a slot of the
	// seat's, or keeps those about its work. WHATEVER THE SEAT READS: another run that works,
	// or asks, is said before this.
	Stuck      bool `json:"stuck"`
	HoldsInbox bool `json:"holds_inbox"`
}

// reconcileEndings replaces the runs to be closed with the ones records lists, each once
// two reads have found it, but one that can't be closed at once. Most are closed in
// seconds: shown after one read, such a run would have its idle seat work until the next.
// TWO READS ARE TWO INSTANTS: a record landed again, for which of its runs are stuck, is
// the same one.
//
// Called under s.mu.
func (s *LiveState) reconcileEndings(records []ExecutorRecord, asOf time.Time) {
	found := map[string]time.Time{}
	s.endings = map[string]ExecutorRecord{}
	for _, rec := range records {
		if rec.Ending == nil || rec.Entry.TurnID == "" {
			continue
		}
		// ITS END WAS ANNOUNCED SINCE THE READ, whose record is then behind.
		if left, ok := s.endingsLeft[rec.Entry.TurnID]; ok && !left.Before(asOf) {
			continue
		}
		first, again := s.endingsFound[rec.Entry.TurnID]
		if !again {
			first = asOf
		}
		found[rec.Entry.TurnID] = first
		if rec.Ending.Stuck || !first.Equal(asOf) {
			s.endings[rec.Entry.TurnID] = rec
		}
	}
	s.endingsFound = found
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
	delete(s.endingsFound, turnID)
	s.endingsLeft[turnID] = s.clock()
}

// endingsOf is the seat's run to be closed that its row names, and nil for none: one its
// inbox waits for, then one that can't be closed, and of those the longest decided.
//
// Called under s.mu.
func (s *LiveState) endingsOf(agentID string) *SeatEnding {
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
		return nil
	}
	return &SeatEnding{TurnID: first.Entry.TurnID, At: first.Ending.At, Stuck: first.Ending.Stuck,
		HoldsInbox: first.Ending.HoldsInbox}
}

func endsBefore(a, b ExecutorRecord) bool {
	if a.Ending.HoldsInbox != b.Ending.HoldsInbox {
		return a.Ending.HoldsInbox
	}
	if a.Ending.Stuck != b.Ending.Stuck {
		return a.Ending.Stuck
	}
	return cmp.Or(newStamp(a.Ending.At).chronological(newStamp(b.Ending.At)),
		cmp.Compare(a.Entry.TurnID, b.Entry.TurnID)) < 0
}
