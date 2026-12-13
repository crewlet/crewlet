package memory

import (
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/queue"
)

// repeat is one event id an event topic stored, and when.
type repeat struct {
	id uuid.UUID
	at time.Time
}

// repeatLocked reports whether id was stored on an event topic within
// [queue.EventRepeatWindow], and remembers it when it was not: the twin of the
// broker's duplicate window on `CREWLET_EVENTS`, whose message id is the event
// id. Under the broker's lock.
//
// OLDEST FIRST, let go from the front: every publish asks, so a scan of every
// id held would make a long case's publishes quadratic.
func (b *Broker) repeatLocked(id uuid.UUID) bool {
	now := b.now()
	for len(b.repeats) > 0 && !now.Before(b.repeats[0].at.Add(queue.EventRepeatWindow)) {
		delete(b.repeatIDs, b.repeats[0].id)
		b.repeats[0] = repeat{}
		b.repeats = b.repeats[1:]
	}
	if _, held := b.repeatIDs[id]; held {
		return true
	}
	b.repeatIDs[id] = struct{}{}
	b.repeats = append(b.repeats, repeat{id: id, at: now})
	return false
}
