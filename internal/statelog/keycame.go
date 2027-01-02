package statelog

import (
	"context"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/words"
)

// A KEY THAT THIS NODE LACKS MAY ONLY BE ONE THAT IT HASN'T HEARD OF YET. So it is
// looked for before a record under it is judged, and what was retained for want of
// one is applied once it is there, by the running loop.

// lookedFor is what a runner knows of the keys that it lacked. The loop's alone.
type lookedFor struct {
	// look is [RunnerDeps.LookForKeys], and asked each key that it was called for.
	look  func(context.Context) error
	asked map[string]bool

	// triedAt is the version of the keyring as the last walk over what is retained
	// began ([Runner.reprocess]): nothing there was last tried under an older one.
	triedAt uint64
}

// openLooking opens m, having looked for its key where this node lacks it.
//
// ONCE A KEY, since a log may hold any number of records under one that is lost.
// Past [MaxWitnessedKeys] of them somebody makes the names up, and none is looked for.
func (r *Runner) openLooking(ctx context.Context, m Message) ([]byte, recordseal.Verdict, error) {
	body, verdict := r.verifier.Open(m.Payload)
	if verdict != recordseal.KeyUnknown || r.keys.look == nil {
		return body, verdict, nil
	}
	id := recordseal.ClaimedKeyID(m.Payload)
	if r.keys.asked[id] || len(r.keys.asked) >= MaxWitnessedKeys {
		return body, verdict, nil
	}
	if err := r.keys.look(ctx); err != nil {
		return nil, verdict, fmt.Errorf("statelog: look for the key that %s's record at sequence %d is signed under: %w",
			r.domain.Name(), m.Seq, err)
	}
	if r.keys.asked == nil {
		r.keys.asked = map[string]bool{}
	}
	r.keys.asked[id] = true
	body, verdict = r.verifier.Open(m.Payload)
	return body, verdict, nil
}

// openAgain opens each record of run whose key this node lacked as it was fetched. ONE
// MAY BE IN HAND FOR LONG, above a hole or in a transaction that fails, and retained
// once its key is there it would wait for the next one.
func (r *Runner) openAgain(ctx context.Context, run []Record) error {
	for i := range run {
		rec := &run[i]
		if rec.verdict != recordseal.KeyUnknown {
			continue
		}
		rec.Payload, rec.verdict = r.verifier.Open(rec.framed)
		if rec.verdict == recordseal.Tampered {
			return r.stop(ctx, r.forged(ctx, rec.framed, rec.Position))
		}
	}
	return nil
}

// openMore applies what is retained and opens by now. THE TRANSACTION BESIDE THE LOOP ENDS
// FIRST: no barrier goes there while anything is retained ([Runner.reach]), but a record
// that is delivered again does, and an applier is asked one thing at a time. What that
// one leaves goes back to the loop, and a failure comes with its side.
func (r *Runner) openMore(ctx context.Context, w *store.Writer, beside *checkpoints) ([]Record, faultSide, error) {
	left, err := beside.settle()
	if err != nil {
		return left, sideBeside, err
	}
	if err = r.reprocess(ctx, w); errors.Is(err, ErrStopped) {
		err = r.stop(ctx, err)
	}
	return left, sideRetained, err
}

// forged is the stop at a record that fails under a key this node has, told of and
// counted. PERMANENT: what wrote it is not this fleet.
func (r *Runner) forged(ctx context.Context, framed []byte, at Position) error {
	r.witness(ctx, recordseal.Tampered, framed, at)
	r.countWith(metrics.StatelogRecordsTampered, metrics.Attrs{"domain": r.domain.Name()})
	return stopAt(StopForged, at, fmt.Errorf("%w: %s's record at sequence %d is not "+
		"signed by this fleet — its frame fails under the keys this node "+
		"holds (%s), so something that can reach the broker wrote it and "+
		"this node will not apply it or anything after it",
		ErrStopped, r.domain.Name(), at.Seq, words.And(r.verifier.KeyIDs())))
}
