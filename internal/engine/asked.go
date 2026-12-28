package engine

import (
	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/prefetch"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
)

// askedOf is who asked for the work of a turn that evs woke, and for what: heard is what the chat
// thread of its trigger had said before ([builtin.AskedOf]).
func askedOf(evs []*events.Event, turn *turnctx.Turn, heard prefetch.Heard) types.TurnAsked {
	for _, ev := range evs {
		if fire, ok := events.DataAs[*types.TaskAssigned](ev); ok && fire != nil && fire.FollowUp != nil {
			return builtin.AskedOf(turn, heard, fire.FollowUp)
		}
	}
	return builtin.AskedOf(turn, heard, nil)
}
