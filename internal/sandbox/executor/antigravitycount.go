package executor

import (
	"context"
	"fmt"
	"math"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// firingsBeside is a harness whose stream shows a main-loop request only once
// later steps are written, and whose capped run records each as it is sent in
// a file of its box, one byte a request ([Paths.AgyFired]).
type firingsBeside interface {
	firingsFile(paths Paths) string
}

// firingsFile implements [firingsBeside]: while a background command runs,
// agy writes its stream nothing past that command's start until it ends, so a
// count off the stream alone misses every response since (measured on 1.5.30).
func (AntigravityCLI) firingsFile(paths Paths) string { return paths.AgyFired() }

// agyFiredCount is the live count of a capped [firingsBeside] run: the larger
// of the stream's count and the requests its box recorded as sent, with the
// stream's requests no firing records (its summaries', [sandbox.RequestCount]'s
// Requests past Main). Its collection counts the same way, off the stream
// whole once the harness is over ([collectedFirings]). An uncapped run records
// none, and is counted off the stream, as no watch holds it to a cap.
type agyFiredCount struct {
	harness firingsBeside
	fired   int
}

// Sources implements [sandbox.Counter]: the stream, off the run's reading, and
// the record of requests sent, off the box.
func (*agyFiredCount) Sources() (streamed, boxed bool) { return true, true }

// Read implements [sandbox.Counter]: the record's size, never lowered, beside
// the stream's count; a read that fails leaves the last size read standing.
func (c *agyFiredCount) Read(ctx context.Context, box sandbox.Sandbox,
	stream sandbox.RequestCount) (sandbox.RequestCount, error) {
	tail, err := box.ReadTail(ctx, c.harness.firingsFile(PathsFor(box)), 0)
	if err != nil {
		err = fmt.Errorf("executor: reading the run's record of the requests it sent: %w", err)
	} else if n := tail.Size; n > math.MaxInt32 {
		c.fired = math.MaxInt32
	} else {
		c.fired = max(c.fired, int(n))
	}
	return reachOf(stream, sandbox.RequestCount{Requests: c.fired + stream.Requests - stream.Main,
		InFlight: stream.InFlight}), err
}

// collectedFirings is a capped [firingsBeside] run's count at its collection,
// counted off streamed, the stream's whole count, as its live count counts it
// ([agyFiredCount]): a request agy's server answers with a 500 ends the turn
// unretried and writes no step, so the stream alone misses it, though its
// PreInvocation fired and agy's own invocationNum counts it (measured on
// 1.5.30). reason is why the record was not read, the stream's count then
// standing, a lower bound.
func collectedFirings(ctx context.Context, box sandbox.Sandbox, fb firingsBeside,
	streamed sandbox.RequestCount) (_ sandbox.RequestCount, reason sandbox.WithheldReason, _ error) {
	count, err := (&agyFiredCount{harness: fb}).Read(ctx, box, streamed)
	if reason = refusedRecord(err); reason != "" {
		return streamed, reason, nil
	}
	if err != nil {
		return sandbox.RequestCount{}, "", err
	}
	return count, "", nil
}
