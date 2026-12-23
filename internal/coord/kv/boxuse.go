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
	u, kept := f.boxUseOf(ctx, entry)
	return u, kept, nil
}

// ListSeatBoxUses is every seat's record.
func (f *FleetStore) ListSeatBoxUses(ctx context.Context) ([]coord.SeatBoxUse, error) {
	var out []coord.SeatBoxUse
	err := f.eachUnder(ctx, f.positions, coord.BoxUsesFilter(), "the box uses",
		func(kve jetstream.KeyValueEntry) error {
			if u, kept := f.boxUseOf(ctx, kve); kept {
				out = append(out, u)
			}
			return nil
		})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// boxUseOf is the record kve holds, false under a key that names no seat.
//
// ONE THAT DOES NOT DECODE IS ITS SEAT'S WITH NOTHING IN IT, loudly: the seat's next run
// writes it anew on top of what is read here, so an error would keep it damaged for good, and
// in a listing would take every other seat's with it.
func (f *FleetStore) boxUseOf(ctx context.Context, kve jetstream.KeyValueEntry) (coord.SeatBoxUse, bool) {
	var u coord.SeatBoxUse
	err := json.Unmarshal(kve.Value(), &u)
	if err == nil {
		return u, true
	}
	log.WarnContext(ctx, "coord_kv_undecodable_record", "bucket", f.positions.Bucket(), "key", kve.Key(), "error", err.Error())
	segments, ours := coord.DocumentSegments(kve.Key())
	if !ours {
		return coord.SeatBoxUse{}, false
	}
	seat, err := uuid.Parse(segments[len(segments)-1])
	return coord.SeatBoxUse{Seat: seat}, err == nil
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
