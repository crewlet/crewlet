package kv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the seats' runs that are over -------------------------------------- //

// RunsOver are those of the seat handle that came with an outsider's words.
func (f *FleetStore) RunsOver(ctx context.Context, handle string) (coord.RunsOver, error) {
	over, _, err := f.runsOver(ctx, handle)
	return over, err
}

// runsOver is [FleetStore.RunsOver] and the record's revision, zero where there is none.
func (f *FleetStore) runsOver(ctx context.Context, handle string) (coord.RunsOver, uint64, error) {
	const what = "read a seat's runs that are over"
	var over coord.RunsOver
	switch entry, err := f.get(ctx, f.ledger, runsOverKey(handle)); {
	case errors.Is(err, jetstream.ErrKeyNotFound):
		return over, 0, nil
	case err != nil:
		return over, 0, unavailable(what, err)
	default:
		if err := json.Unmarshal(entry.Value(), &over); err != nil {
			return over, 0, unavailable(what, err)
		}
		return over, entry.Revision(), nil
	}
}

// AddRunOver adds run to handle's, by a loop of its own ([casRetry]): a seat's runs seldom end at one instant.
func (f *FleetStore) AddRunOver(ctx context.Context, handle string, run coord.RunOver) error {
	if err := coord.CheckRunOver(handle, run); err != nil {
		return err
	}
	const what = "keep a seat's run that is over"
	key := runsOverKey(handle)
	settled, err := casRetry(ctx, &f.ledgerTrips, what, func() (bool, error) {
		over, revision, err := f.runsOver(ctx, handle)
		if err != nil {
			return false, err
		}
		body, err := json.Marshal(over.With(run))
		if err != nil {
			return false, fmt.Errorf("coord/kv: encode a seat's runs that are over: %w", err)
		}
		if revision == 0 {
			_, err = f.create(ctx, f.ledger, key, body)
		} else {
			_, err = f.ledger.Update(ctx, key, body, revision)
		}
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, jetstream.ErrKeyExists) || lostUpdateRace(err):
			return false, nil
		}
		return false, unavailable(what, err)
	})
	if err == nil && !settled {
		return contended("AddRunOver", key)
	}
	return err
}

// runsOverKey is a seat's ledger key, of TWO SEGMENTS: a completion's and a seen-through mark's have one, which
// begins with whatever a seat is called.
func runsOverKey(handle string) string { return coord.DocumentKey("over", handle) }
