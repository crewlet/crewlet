package kv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the seats' box uses ----------------------------------------------- //

// SeatBoxUse is seat's record, false where none is kept.
func (f *FleetStore) SeatBoxUse(ctx context.Context, seat uuid.UUID) (coord.SeatBoxUse, bool, error) {
	if seat == uuid.Nil {
		return coord.SeatBoxUse{}, false, errors.New("coord/kv: a box use is read per seat")
	}
	entry, err := f.get(ctx, f.positions, coord.BoxUseKey(seat))
	switch {
	case errors.Is(err, jetstream.ErrKeyNotFound):
		return coord.SeatBoxUse{}, false, nil
	case err != nil:
		return coord.SeatBoxUse{}, false, unavailable("read the box use of "+seat.String(), err)
	}
	var u coord.SeatBoxUse
	if err := json.Unmarshal(entry.Value(), &u); err != nil {
		return coord.SeatBoxUse{}, false, fmt.Errorf("coord/kv: decode the box use %s: %w", entry.Key(), err)
	}
	return u, true, nil
}

// ListSeatBoxUses is every seat's record.
func (f *FleetStore) ListSeatBoxUses(ctx context.Context) ([]coord.SeatBoxUse, error) {
	var out []coord.SeatBoxUse
	err := f.eachUnder(ctx, f.positions, coord.BoxUsesFilter(), "the box uses",
		func(kve jetstream.KeyValueEntry) error {
			var u coord.SeatBoxUse
			if err := json.Unmarshal(kve.Value(), &u); err != nil {
				return fmt.Errorf("coord/kv: decode the box use %s: %w", kve.Key(), err)
			}
			out = append(out, u)
			return nil
		})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// PutSeatBoxUse keeps u, replacing the seat's record.
func (f *FleetStore) PutSeatBoxUse(ctx context.Context, u coord.SeatBoxUse) error {
	if err := u.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(u)
	if err != nil {
		return fmt.Errorf("coord/kv: encode a box use: %w", err)
	}
	if _, err := f.positions.Put(ctx, coord.BoxUseKey(u.Seat), raw); err != nil {
		return unavailable("keep the box use of "+u.Seat.String(), err)
	}
	return nil
}

// DeleteSeatBoxUse drops seat's record; none kept is no error.
//
// PURGED, the standing rule for a bucket no clock ages: see markers.go.
func (f *FleetStore) DeleteSeatBoxUse(ctx context.Context, seat uuid.UUID) error {
	if seat == uuid.Nil {
		return errors.New("coord/kv: a box use is dropped per seat")
	}
	err := f.positions.Purge(ctx, coord.BoxUseKey(seat))
	if err != nil && !errors.Is(err, jetstream.ErrKeyNotFound) {
		return unavailable("drop the box use of "+seat.String(), err)
	}
	return nil
}
