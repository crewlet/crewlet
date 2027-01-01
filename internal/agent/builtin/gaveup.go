package builtin

import (
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// GaveUp is a question that the node asked ended itself, while whoever asks still waits to hear it: what
// the node waited For, as a person names it, for how long, and what it was at, which is the log's.
//
// IT IS THE WHOLE REASON ([condition] reads it first). What failed beneath it was cut off by this end, and
// that the fleet can't be reached would be said of one that is only slow.
type GaveUp struct {
	For   string
	After time.Duration
	Err   error
}

// waited is what happened, a clause about the node.
func (g *GaveUp) waited() string {
	return "waited " + statelog.SpokenWait(g.After) + " for " + g.For + " and gave up"
}

// Error is that clause and what the node was at.
func (g *GaveUp) Error() string { return "builtin: " + g.waited() + ": " + g.Err.Error() }

// Unwrap is what the node was at.
func (g *GaveUp) Unwrap() error { return g.Err }
