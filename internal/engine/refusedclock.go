package engine

import (
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/module/call"
)

const (
	// clockStands is how long a refusal is told of without another: a day, in which
	// whatever a node does at an app comes round again.
	clockStands = 24 * time.Hour

	// clockVouched is how long another app's clock that agrees with this node's speaks
	// for it: an hour, so that a clock set wrong since is told of within that.
	clockVouched = time.Hour
)

// refusedClock is this node's clock where a connected app refuses what the node signs
// with its time, nil where none does.
func (e *Engine) refusedClock() *coord.RefusedClock {
	company := e.Company()
	if company == nil {
		return nil
	}
	stood := map[string]call.Clock{}
	e.connections.mu.Lock()
	for name, s := range e.connections.senders {
		if _, made := company.Config.Integrations.Connections[name]; made {
			stood[name] = s.caller.Clock()
		}
	}
	e.connections.mu.Unlock()
	return refusedOf(stood, time.Now())
}

// refusedOf is the one of these that began to refuse first, by connection: one node has one
// clock, and naming the furthest off would name another whenever two apps differ by a second.
//
// NONE WHERE ANOTHER APP'S AGREES with the node's: it is that one app's that is wrong, which
// nobody here can set.
func refusedOf(stood map[string]call.Clock, now time.Time) *coord.RefusedClock {
	var out *coord.RefusedClock
	for _, name := range slices.Sorted(maps.Keys(stood)) {
		c := stood[name]
		age := now.Sub(c.At)
		if c.Agrees() && age < clockVouched {
			return nil
		}
		if c.Refused && age < clockStands && (out == nil || c.Since.Before(out.Since)) {
			// TO THE MINUTE, so that a node's row stays as it is from refusal to refusal.
			out = &coord.RefusedClock{Connection: name, Ahead: c.Ahead.Round(time.Minute), Since: c.Since.UTC()}
		}
	}
	return out
}
