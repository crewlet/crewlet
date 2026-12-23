package coord

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

// BoxUses are what each seat's last boxes used, in whichever cell, one record
// per seat, so every node knows what the seat's next box may need (ADR-0194) and
// how much of a node the seat takes up (internal/seat/placement). In the positions
// register, which no clock ages: a use is read only within its reader's horizon,
// and a removed seat's record goes with it. One that cannot be decoded reads as its
// seat's with nothing in it, which its next run fills again.
type BoxUses interface {
	// SeatBoxUse is seat's record, false where none is kept.
	SeatBoxUse(ctx context.Context, seat uuid.UUID) (SeatBoxUse, bool, error)
	// ListSeatBoxUses is every seat's record.
	ListSeatBoxUses(ctx context.Context) ([]SeatBoxUse, error)
	// PutSeatBoxUse keeps u, replacing the seat's record.
	PutSeatBoxUse(ctx context.Context, u SeatBoxUse) error
	// DeleteSeatBoxUse drops seat's record; none kept is no error.
	DeleteSeatBoxUse(ctx context.Context, seat uuid.UUID) error
}

// SeatBoxUse is what one seat's last boxes used, oldest first, and what its runs on
// nodes' own machines come to.
type SeatBoxUse struct {
	Seat  uuid.UUID `json:"seat"`
	Boxes []BoxUse  `json:"boxes"`
	Runs  RunsUse   `json:"runs,omitzero"`
}

// RunsUse is what every run of a seat on a node's own machine used, added up, each
// counting for less the longer it is over (internal/sandbox, KeepSeatUse): the
// processor time and the memory times how long it was held, as of At, counted since
// Since. Its zero is a seat that had none.
type RunsUse struct {
	CPUSeconds       float64   `json:"cpu_seconds,omitempty"`
	MemoryMiBSeconds float64   `json:"memory_mib_seconds,omitempty"`
	Since            time.Time `json:"since,omitzero"`
	At               time.Time `json:"at,omitzero"`
}

// BoxUse is what one box used at most, and of CPU also on average over the time
// it used any, each zero where it was not read; and when it ended. The average is
// of a box on a node's own machine alone: a kubernetes box is sized by its most.
type BoxUse struct {
	CPUMillicores        int64     `json:"cpu_millicores,omitempty"`
	CPUAverageMillicores int64     `json:"cpu_average_millicores,omitempty"`
	MemoryMiB            int64     `json:"memory_mib,omitempty"`
	At                   time.Time `json:"at"`
}

// MaxSeatBoxUses is how many boxes a seat's record keeps: the last ten of a
// seat, about a day of a busy one's runs, so one heavy run in ten still sizes
// the next.
const MaxSeatBoxUses = 10

// Validate reports why a record cannot be kept.
func (u SeatBoxUse) Validate() error {
	switch {
	case u.Seat == uuid.Nil:
		return errors.New("coord: a seat's box use names its seat")
	case len(u.Boxes) == 0 || len(u.Boxes) > MaxSeatBoxUses:
		return errors.New("coord: a seat's box use keeps one to ten boxes")
	}
	for _, b := range u.Boxes {
		switch {
		case b.CPUMillicores < 0 || b.CPUAverageMillicores < 0 || b.MemoryMiB < 0:
			return errors.New("coord: a box's use is never negative")
		case b.At.IsZero():
			return errors.New("coord: a box's use needs the instant its box ended")
		}
	}
	switch r := u.Runs; {
	case r == (RunsUse{}):
	case r.CPUSeconds < 0 || r.MemoryMiBSeconds < 0:
		return errors.New("coord: what a seat's runs used is never negative")
	case r.Since.IsZero() || r.At.IsZero():
		return errors.New("coord: what a seat's runs used says since when and as of when it counts")
	}
	return nil
}

// BoxUseClass is the key class a seat's box use is filed under.
const BoxUseClass = "box_use"

// BoxUseKey is seat's key.
func BoxUseKey(seat uuid.UUID) string { return DocumentKey(BoxUseClass, seat.String()) }

// BoxUsesFilter selects every seat's record.
func BoxUsesFilter() string { return DocumentFilter(BoxUseClass) }
