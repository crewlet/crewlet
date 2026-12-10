// Package signedasktest is a signed channel's ledger and meter for tests. The
// ledger (signedask.Ledger) holds in memory the ids a node's own file would
// keep, so a test restarts a guard over the same ledger, counts what it kept
// and makes it refuse; the node file's own is internal/store's
// TakenRequests. The meter (signedask.Meter, [Held]) counts the ids a
// channel's guards hold, as the engine's ids_held gauge does.
package signedasktest

import (
	"context"
	"sync"
	"time"
)

// Ledger is the ids each channel kept, by channel.
type Ledger struct {
	mu     sync.Mutex
	kept   map[string]map[string]time.Time
	refuse error
}

// NewLedger is an empty ledger.
func NewLedger() *Ledger { return &Ledger{kept: map[string]map[string]time.Time{}} }

// Refuse makes every later Keep and Forget fail with err; nil heals it.
func (l *Ledger) Refuse(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refuse = err
}

// Keep records id on channel until until, fresh where it was not held.
func (l *Ledger) Keep(_ context.Context, channel, id string, until time.Time) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.refuse != nil {
		return false, l.refuse
	}
	if l.kept[channel] == nil {
		l.kept[channel] = map[string]time.Time{}
	}
	if _, held := l.kept[channel][id]; held {
		return false, nil
	}
	l.kept[channel][id] = until
	return true, nil
}

// Forget deletes channel's ids whose until is not after now.
func (l *Ledger) Forget(_ context.Context, channel string, now time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.refuse != nil {
		return l.refuse
	}
	for id, until := range l.kept[channel] {
		if !now.Before(until) { //fixedwait:stated now and until are the guard's, handed in, never read here
			delete(l.kept[channel], id)
		}
	}
	return nil
}

// Len is how many ids channel holds.
func (l *Ledger) Len(channel string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.kept[channel])
}

// Holds reports whether channel holds id.
func (l *Ledger) Holds(channel, id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, held := l.kept[channel][id]
	return held
}
