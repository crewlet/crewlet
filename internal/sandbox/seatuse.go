package sandbox

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/objstore"
)

// WHAT EACH SEAT'S LAST BOXES USED, in whichever cell, is kept for its next ones
// (ADR-0194): of a kubernetes box as its node ends it ([KubeBoxes.retire]), and of a
// box on a node's own machine once that node's readings of it find its run over
// (internal/engine).

// SeatUses is where it is kept: the fleet's coordination store ([coord.BoxUses]).
type SeatUses interface {
	SeatBoxUse(ctx context.Context, seat uuid.UUID) (coord.SeatBoxUse, bool, error)
	PutSeatBoxUse(ctx context.Context, u coord.SeatBoxUse) error
}

const (
	// useHorizon is how long a box's use speaks for its seat's next boxes: a week,
	// one cycle of a team's work, after which a seat that went quiet starts again
	// from the default.
	useHorizon = 7 * 24 * time.Hour
	// useAhead is how far past this node's clock a use may be dated and still
	// count: two nodes' clocks differ by up to twice the assumed skew.
	useAhead = 2 * objstore.AssumedClockSkew
)

// useCounts reports whether a use dated at speaks for a box at now: within the
// horizon, and not dated further ahead than two nodes' clocks differ.
func useCounts(at, now time.Time) bool {
	return now.Sub(at) <= useHorizon && at.Sub(now) <= useAhead
}

// usesAfter is a seat's kept uses with box's added: those that no longer count
// dropped, the newest [coord.MaxSeatBoxUses] kept.
func usesAfter(kept []coord.BoxUse, box coord.BoxUse) []coord.BoxUse {
	out := make([]coord.BoxUse, 0, len(kept)+1)
	for _, b := range kept {
		if useCounts(b.At, box.At) {
			out = append(out, b)
		}
	}
	out = append(out, box)
	return out[max(0, len(out)-coord.MaxSeatBoxUses):]
}

// SeatUse is what of uses still speaks for the seat's next box at now: how many
// boxes do, the most CPU and memory any of them used, and the mean of the averages
// of those that have one.
func SeatUse(uses []coord.BoxUse, now time.Time) (used coord.BoxUse, boxes int) {
	var averages, averaged int64
	for _, b := range uses {
		if !useCounts(b.At, now) {
			continue
		}
		boxes++
		used = mostOf(used, b)
		if b.CPUAverageMillicores > 0 {
			averages, averaged = averages+b.CPUAverageMillicores, averaged+1
		}
	}
	used.CPUAverageMillicores = averages / max(1, averaged)
	return used, boxes
}

// mostOf is the most of what two readings, or two boxes, used at most.
func mostOf(a, b coord.BoxUse) coord.BoxUse {
	return coord.BoxUse{CPUMillicores: max(a.CPUMillicores, b.CPUMillicores), MemoryMiB: max(a.MemoryMiB, b.MemoryMiB)}
}

// KeepSeatUse adds used to what uses keeps of seat, as of now. The record is read
// and written whole, so of two at once one is lost: a caller with several of a
// seat's boxes ending together keeps them in turn.
func KeepSeatUse(ctx context.Context, uses SeatUses, seat uuid.UUID, used coord.BoxUse) error {
	used.At = time.Now().UTC()
	kept, _, err := uses.SeatBoxUse(ctx, seat)
	if err != nil {
		return err
	}
	return uses.PutSeatBoxUse(ctx, coord.SeatBoxUse{Seat: seat, Boxes: usesAfter(kept.Boxes, used)})
}
