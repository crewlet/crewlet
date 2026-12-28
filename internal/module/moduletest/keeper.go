package moduletest

import (
	"context"
	"sync"
)

// Keeper keeps in memory what the fleet's store keeps of values that are fetched with one
// that works once (call.Keeper). Callers that share one are the nodes of one fleet.
type Keeper struct {
	// Fails is asked before each step ("turn", "held", "put"), and Loses once it is done:
	// what either says is why the step failed.
	Fails, Loses func(step string) error

	mu    sync.Mutex
	rows  map[string]keptRow
	turns map[string]chan struct{}
}

type keptRow struct {
	text    string
	version uint64
}

// Turn is one caller at a time for each name.
func (k *Keeper) Turn(ctx context.Context, name string) (done func(), err error) {
	if err := said(k.Fails, "turn"); err != nil {
		return nil, err
	}
	k.mu.Lock()
	if k.turns == nil {
		k.turns = map[string]chan struct{}{}
	}
	if k.turns[name] == nil {
		k.turns[name] = make(chan struct{}, 1)
	}
	turn := k.turns[name]
	k.mu.Unlock()
	select {
	case turn <- struct{}{}:
		return func() { <-turn }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Held is what was put last under name.
func (k *Keeper) Held(_ context.Context, name string) (string, uint64, error) {
	if err := said(k.Fails, "held"); err != nil {
		return "", 0, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.rows[name].text, k.rows[name].version, nil
}

// Put keeps text under name in place of that version.
func (k *Keeper) Put(_ context.Context, name, text string, version uint64) (bool, error) {
	if err := said(k.Fails, "put"); err != nil {
		return false, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.rows[name].version != version {
		return false, nil
	}
	if k.rows == nil {
		k.rows = map[string]keptRow{}
	}
	k.rows[name] = keptRow{text: text, version: version + 1}
	return true, said(k.Loses, "put")
}

func said(by func(step string) error, step string) error {
	if by == nil {
		return nil
	}
	return by(step)
}
