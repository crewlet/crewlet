package engine

import (
	"context"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// takeInboxHold holds seat's inbox, its lane with it, for the attachment at under
// hold ([inbox.Hold]'s key). THE ONE WAY this package holds a seat's inbox,
// so what a hold means beyond the queue's pause is decided once for every kind
// of hold, a new kind included (TestEveryInboxHoldIsTakenThroughTakeInboxHold):
// a hold that keeps the seat from working takes it out of its meets
// (meethold.go).
func (e *Engine) takeInboxHold(ctx context.Context, seat uuid.UUID, at queue.Attachment, hold string) error {
	err := e.backends.Queue.PauseTopic(ctx, topics.AgentInbox(seat), topics.AgentInboxGroup(seat), at, hold)
	if err == nil {
		e.meetHoldLanded(seat, hold)
	}
	return err
}
