package engine

import (
	"cmp"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/store"
)

// busySegments is the turn segments this process runs, which the usage
// publisher counts as busy until the node's store holds each one's record
// (ADR-0202). Kept only while a publisher is armed, which drops what it counted.
type busySegments struct {
	mu    sync.Mutex
	armed bool
	runs  map[busyKey]store.RunningSegment
}

// busyKey is one segment: its run and its start in the store's microseconds,
// since a resumed run starts once per segment under one turn id.
type busyKey struct {
	turn  string
	start int64
}

func keyOf(turn string, start time.Time) busyKey { return busyKey{turn, store.EncodeTime(start)} }

// arm starts keeping segments for a publisher; disarm stops and forgets them.
func (b *busySegments) arm() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.armed, b.runs = true, map[busyKey]store.RunningSegment{}
}

func (b *busySegments) disarm() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.armed, b.runs = false, nil
}

// begin records t's segment as running, answering what its frame defers: it
// forgets a segment whose end was never measured, as a frame that panicked left it.
func (b *busySegments) begin(t turnTelemetry) (abandon func()) {
	key := keyOf(t.runID, t.startedAt)
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.armed {
		return func() {}
	}
	b.runs[key] = store.RunningSegment{TurnID: t.runID, AgentID: t.agentID, Handle: t.handle, Role: t.role,
		StartedAt: t.startedAt, Park: t.park}
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if r, ok := b.runs[key]; ok && r.EndedAt.IsZero() {
			delete(b.runs, key)
		}
	}
}

// end freezes t's segment at its measured end, which its record states;
// a segment never begun (a stopped turn's closing) is none.
func (b *busySegments) end(t turnTelemetry, ended time.Time) {
	key := keyOf(t.runID, t.startedAt)
	b.mu.Lock()
	defer b.mu.Unlock()
	if r, ok := b.runs[key]; ok {
		r.EndedAt = ended
		b.runs[key] = r
	}
}

// Running is every segment kept now, oldest first.
func (b *busySegments) Running() []store.RunningSegment {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]store.RunningSegment, 0, len(b.runs))
	for _, r := range b.runs {
		out = append(out, r)
	}
	slices.SortFunc(out, func(x, y store.RunningSegment) int {
		return cmp.Or(x.StartedAt.Compare(y.StartedAt), cmp.Compare(x.TurnID, y.TurnID))
	})
	return out
}

// Counted forgets the segments the store holds the records of, and the ended
// ones whose end is before every day the publisher still derives each tick.
func (b *busySegments) Counted(held []store.RunningSegment, endedBefore time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, r := range held {
		delete(b.runs, keyOf(r.TurnID, r.StartedAt))
	}
	for k, r := range b.runs {
		if !r.EndedAt.IsZero() && r.EndedAt.Before(endedBefore) {
			delete(b.runs, k)
		}
	}
}
