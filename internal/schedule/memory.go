package schedule

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// MemoryLedger is the in-process [Ledger] twin.
//
// It is what the scheduler's own tests run against. The engine wires the SQL
// ledger, or none on a node with no store (see [SharedClaimer]): the twin
// loses the one thing the SQL backend exists for, a row that survives the
// process.
//
// Correct under concurrent use, which is not a courtesy: a plain set is only
// safe behind a single-threaded scheduler, and every one of those implicit
// serialisations is a real race here. The mutex is what makes "exactly one
// claimer wins" true when four goroutines claim the same identity at once.
type MemoryLedger struct {
	mu    sync.Mutex
	claim map[FireKey]Run
	open  map[uuid.UUID]Run
}

// NewMemoryLedger returns an empty in-memory ledger.
func NewMemoryLedger() *MemoryLedger { return &MemoryLedger{claim: map[FireKey]Run{}} }

// Claim records a fire, reporting whether this call wrote the row.
func (m *MemoryLedger) Claim(_ context.Context, run Run) (bool, error) {
	if err := Unstamped(run); err != nil {
		return false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.claim == nil {
		m.claim = map[FireKey]Run{}
	}
	if _, taken := m.claim[run.FireKey]; taken {
		return false, nil
	}
	m.claim[run.FireKey] = run
	return true, nil
}

// MinuteClaimed reports whether any identity of the minute is claimed, for
// any runner or for none.
func (m *MemoryLedger) MinuteClaimed(_ context.Context, minute FireMinute) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key := range m.claim {
		if key.FireMinute == minute {
			return true, nil
		}
	}
	return false, nil
}

// OpenClaim keeps a claim that is about to be asked for.
func (m *MemoryLedger) OpenClaim(_ context.Context, run Run) error {
	if err := Unopenable(run); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.open == nil {
		m.open = map[uuid.UUID]Run{}
	}
	if kept, ok := m.open[run.ClaimID]; ok {
		kept.LeftAs = run.LeftAs
		m.open[run.ClaimID] = kept
		return nil
	}
	m.open[run.ClaimID] = Run{FireKey: run.FireKey, ClaimID: run.ClaimID,
		ScheduledAt: run.ScheduledAt.UTC(), LeftAs: run.LeftAs}
	return nil
}

// OpenClaims is every open claim, oldest fire first.
func (m *MemoryLedger) OpenClaims(context.Context) ([]Run, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.SortedFunc(maps.Values(m.open), func(a, b Run) int {
		return cmp.Or(a.ScheduledAt.Compare(b.ScheduledAt),
			strings.Compare(a.ClaimID.String(), b.ClaimID.String()))
	}), nil
}

// CloseClaim forgets an open claim.
func (m *MemoryLedger) CloseClaim(_ context.Context, claim uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.open, claim)
	return nil
}

// Purge drops rows fired strictly before the cutoff, and their claim keys
// with them, and the open claims on fires due before it.
func (m *MemoryLedger) Purge(_ context.Context, before time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	dropped := 0
	for key, run := range m.claim {
		if run.FiredAt.Shown().Before(before) {
			// Deleting the map entry drops the record AND the claim in one
			// move, because here they are the same thing. Two structures
			// means remembering to sweep both, and the one that gets
			// forgotten is the claim — which turns a purge into a
			// permanent silent refusal.
			delete(m.claim, key)
			dropped++
		}
	}
	for id, run := range m.open {
		if run.ScheduledAt.Before(before) {
			delete(m.open, id)
			dropped++
		}
	}
	return dropped, nil
}
