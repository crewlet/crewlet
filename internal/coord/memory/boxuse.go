package memory

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the seats' box uses ----------------------------------------------- //

// SeatBoxUse is seat's record, false where none is kept.
func (f *Fleet) SeatBoxUse(_ context.Context, seat uuid.UUID) (coord.SeatBoxUse, bool, error) {
	if seat == uuid.Nil {
		return coord.SeatBoxUse{}, false, errors.New("coord/memory: a box use is read per seat")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.boxUses[seat]
	u.Boxes = slices.Clone(u.Boxes)
	return u, ok, nil
}

// ListSeatBoxUses is every seat's record, by seat.
func (f *Fleet) ListSeatBoxUses(_ context.Context) ([]coord.SeatBoxUse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]coord.SeatBoxUse, 0, len(f.boxUses))
	for _, u := range f.boxUses {
		u.Boxes = slices.Clone(u.Boxes)
		out = append(out, u)
	}
	slices.SortFunc(out, func(a, b coord.SeatBoxUse) int { return cmp.Compare(a.Seat.String(), b.Seat.String()) })
	return out, nil
}

// PutSeatBoxUse keeps u, replacing the seat's record.
func (f *Fleet) PutSeatBoxUse(_ context.Context, u coord.SeatBoxUse) error {
	if err := u.Validate(); err != nil {
		return err
	}
	if err := holdRecord(coord.BoxUseKey(u.Seat), u, coord.SmallValueBytes); err != nil {
		return err
	}
	u.Boxes = slices.Clone(u.Boxes)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.boxUses[u.Seat] = u
	return nil
}

// DeleteSeatBoxUse drops seat's record; none kept is no error.
func (f *Fleet) DeleteSeatBoxUse(_ context.Context, seat uuid.UUID) error {
	if seat == uuid.Nil {
		return errors.New("coord/memory: a box use is dropped per seat")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.boxUses, seat)
	return nil
}
