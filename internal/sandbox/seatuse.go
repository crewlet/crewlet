package sandbox

import (
	"context"
	"math"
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
	// loadHalfLife is how long it takes a run to count for half in what its seat's
	// runs come to: the same week, so one day is about a tenth of an agent's average,
	// and a single heavy one moves no agent to another node by itself.
	loadHalfLife = useHorizon
	// loadOver is the least time a seat's runs are averaged over: a day, so an
	// agent's first run is not taken for how it always works.
	loadOver = 24 * time.Hour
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

// RunSpent is what one run on a node's own machine used of it: the processor time it
// had, in seconds, and the MiB it held times the seconds it held them.
type RunSpent struct{ CPUSeconds, MemoryMiBSeconds float64 }

// runsAfter is kept, what a seat's runs come to, with spent added at now.
func runsAfter(kept coord.RunsUse, spent RunSpent, now time.Time) coord.RunsUse {
	if spent == (RunSpent{}) {
		return kept
	}
	if kept.Since.IsZero() || kept.At.Sub(now) > useAhead {
		kept = coord.RunsUse{Since: now, At: now}
	}
	left := loadLeft(now.Sub(kept.At))
	return coord.RunsUse{CPUSeconds: kept.CPUSeconds*left + spent.CPUSeconds,
		MemoryMiBSeconds: kept.MemoryMiBSeconds*left + spent.MemoryMiBSeconds, Since: kept.Since, At: now}
}

// loadLeft is how much a run that has been over for age still counts for.
func loadLeft(age time.Duration) float64 {
	return math.Exp2(-max(0, age).Hours() / loadHalfLife.Hours())
}

// SeatLoad is how much of a node's own machine a seat's runs keep busy on average as
// of now, their absence averaged in: thousandths of a processor, and MiB. It is what
// the seats are spread over the nodes by (internal/seat/placement), and nothing of a
// seat whose runs are none of a node's machine.
//
// What runs came to is divided by what one unit used all along would have come to, so
// a seat counted for two days and one counted for a year compare.
func SeatLoad(runs coord.RunsUse, now time.Time) (cpuMillicores, memoryMiB int64) {
	if runs.Since.IsZero() || runs.At.Sub(now) > useAhead {
		return 0, 0
	}
	over := max(loadOver, now.Sub(runs.Since))
	unit := loadHalfLife.Seconds() / math.Ln2 * (1 - loadLeft(over))
	left := loadLeft(now.Sub(runs.At))
	return int64(math.Round(runs.CPUSeconds * left / unit * 1000)), int64(math.Round(runs.MemoryMiBSeconds * left / unit))
}

// KeepSeatUse adds a run that is over to what uses keeps of seat, as of now: the most
// its box used, and what it spent of a node's own machine, nothing of one elsewhere.
// The record is read and written whole, so of two at once one is lost: a caller with
// several of a seat's boxes ending together keeps them in turn.
func KeepSeatUse(ctx context.Context, uses SeatUses, seat uuid.UUID, used coord.BoxUse, spent RunSpent) error {
	used.At = time.Now().UTC()
	kept, _, err := uses.SeatBoxUse(ctx, seat)
	if err != nil {
		return err
	}
	return uses.PutSeatBoxUse(ctx, coord.SeatBoxUse{Seat: seat, Boxes: usesAfter(kept.Boxes, used),
		Runs: runsAfter(kept.Runs, spent, used.At)})
}
