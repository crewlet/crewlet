package engine

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/store"
)

// busySegments is the turn segments this process runs now, keyed as their
// records name them: entered as a segment's `agent_turn_started` is published
// and left as its `turn_completed` is, so the usage publisher counts a segment's
// busy time while it runs and its completion's span settles it (ADR-0202). The
// start is the record's own instant, never a second clock.
type busySegments struct {
	mu   sync.Mutex
	runs map[busyKey]store.RunningSegment
}

// busyKey is one segment: its run and its start, since a resumed run starts
// once per segment under one turn id.
type busyKey struct {
	turn  string
	start time.Time
}

// begin records t's segment as running.
func (b *busySegments) begin(t turnTelemetry) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.runs == nil {
		b.runs = map[busyKey]store.RunningSegment{}
	}
	b.runs[busyKey{t.runID, t.startedAt}] = store.RunningSegment{TurnID: t.runID, AgentID: t.agentID,
		Handle: t.handle, Role: t.role, StartedAt: t.startedAt}
}

// end forgets t's segment; one never begun (a stopped turn's closing) is none.
func (b *busySegments) end(t turnTelemetry) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.runs, busyKey{t.runID, t.startedAt})
}

// running is every segment running now, oldest first.
func (b *busySegments) running() []store.RunningSegment {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]store.RunningSegment, 0, len(b.runs))
	for _, r := range b.runs {
		out = append(out, r)
	}
	slices.SortFunc(out, func(x, y store.RunningSegment) int {
		if c := x.StartedAt.Compare(y.StartedAt); c != 0 {
			return c
		}
		return strings.Compare(x.TurnID, y.TurnID)
	})
	return out
}
