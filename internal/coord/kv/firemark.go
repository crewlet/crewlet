package kv

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
)

// fireMarkKey is the scheduler's mark in the fires bucket: ONE segment, where
// every claim's key is two ([fireKey]), so no minute's listing meets it.
const fireMarkKey = "mark"

// FireMark reads how far the fleet's schedules are settled.
//
//coord:storeclock
func (f *FleetStore) FireMark(ctx context.Context) (coord.FireMark, error) {
	entry, err := f.get(ctx, f.fires, fireMarkKey)
	switch {
	case errors.Is(err, jetstream.ErrKeyNotFound):
		return coord.FireMark{}, nil
	case err != nil:
		return coord.FireMark{}, unavailable("read how far the schedules are settled", err)
	}
	return coord.DecodeFireMark(entry.Value(), entry.Created(), entry.Revision()), nil
}

// MoveFireMark writes the mark over the revision it was read at. One round: a
// mark another node moved is the caller's to read again.
func (f *FleetStore) MoveFireMark(ctx context.Context, m coord.FireMark) (uint64, bool, error) {
	raw, err := coord.EncodeFireMark(m)
	if err != nil {
		return 0, false, err
	}
	const what = "move how far the schedules are settled"
	if m.Revision == 0 {
		var landed uint64
		landed, err = f.create(ctx, f.fires, fireMarkKey, raw)
		switch {
		case err == nil:
			return landed, true, nil
		case errors.Is(err, jetstream.ErrKeyExists):
			return 0, false, nil
		case errors.Is(err, errCreateUnanswered):
			return 0, false, writeUnknown(what, err)
		}
		return 0, false, unavailable(what, err)
	}
	landed, err := f.fires.Update(ctx, fireMarkKey, raw, m.Revision)
	switch {
	case err == nil:
		return landed, true, nil
	case lostUpdateRace(err):
		return 0, false, nil
	}
	return 0, false, writeUnknown(what, err)
}

// DropFireMark removes the mark.
func (f *FleetStore) DropFireMark(ctx context.Context) error {
	if err := f.fires.Purge(ctx, fireMarkKey); err != nil && !errors.Is(err, jetstream.ErrKeyNotFound) {
		return unavailable("drop how far the schedules are settled", err)
	}
	return nil
}
