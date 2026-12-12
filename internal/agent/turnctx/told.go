package turnctx

import (
	"context"
	"sync"

	"github.com/crewlet/crewlet/internal/events/types"
)

// Told is where on the access log a turn was told through (ADR-0104): its own
// told record once that lands, or what its dispatch read where it tells
// nothing new. A note the turn writes carries it, so the note is ordered
// against an access change by the log's own order and not by two nodes'
// clocks.
//
// SETTLED ON FIRST NEED: the record is written by the turn's first launch,
// after the harness may already have written a note, so the first note to ask
// writes it ([Told.Through]). Only a LANDED record settles: a write that fails
// leaves that note unordered and the next asker, or the launch's own write at
// its end, tries again. A turn's settle runs one at a time, so two first notes
// write one record; one waiting gives up with its context.
type Told struct {
	turn   chan struct{} // held by the one settle running
	settle func(context.Context) (types.ToldPosition, bool)

	mu      sync.Mutex
	through types.ToldPosition
	settled bool
}

// NewTold is a turn's handle whose record settle writes, answering where it
// landed and whether it did.
func NewTold(settle func(context.Context) (types.ToldPosition, bool)) *Told {
	return &Told{turn: make(chan struct{}, 1), settle: settle}
}

// SettledTold is a turn's handle with nothing to write: it was told through
// at, zero where that is unknown.
func SettledTold(at types.ToldPosition) *Told {
	return &Told{through: at, settled: true}
}

// Through is where the turn was told through, writing its told record first
// if that has not landed yet. Zero, which orders nothing, where the write
// fails, or for a nil handle.
func (t *Told) Through(ctx context.Context) types.ToldPosition {
	if t == nil {
		return types.ToldPosition{}
	}
	if at, ok := t.read(); ok || t.settle == nil {
		return at
	}
	select {
	case t.turn <- struct{}{}:
	case <-ctx.Done():
		return types.ToldPosition{}
	}
	defer func() { <-t.turn }()
	if at, ok := t.read(); ok {
		return at
	}
	at, landed := t.settle(ctx)
	if !landed {
		return types.ToldPosition{}
	}
	t.mu.Lock()
	t.through, t.settled = at, true
	t.mu.Unlock()
	return at
}

// read is the settled position, and whether there is one.
func (t *Told) read() (types.ToldPosition, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.through, t.settled
}

// Settled is where the turn was told through if that is settled, else zero.
// It never writes: the turn's completion reads it, and a completion is no
// reason to tell a seat anything.
func (t *Told) Settled() types.ToldPosition {
	if t == nil {
		return types.ToldPosition{}
	}
	at, _ := t.read()
	return at
}
