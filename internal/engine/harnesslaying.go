package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHAT STILL WAITS IS LAID OVER THE SET A LAUNCH RESTORES, in the order it was taken
// and by the log's own planner ([executordomain.HarnessOverlay]), so the run starts
// from what its seat learned while nothing could be applied, and what it changes
// rests on that. Laid on the box's copy alone: each entry goes on waiting.
//
// WHAT DOES NOT OPEN IS PASSED, never waited for and never a reason to lay nothing:
// one sealed under a key this node lacks, a newer build's, one whose database the
// object store does not hold, one there was no time for. A run given the later ones
// is no worse off when the passed one lands first after all: what both changed is
// then named for the later one, as it is for a run that started from the stored set.

// harnessLaying is what a launch lays over the set it restores.
type harnessLaying struct {
	captures []waitingCapture
	passed   []error   // why each other that waits is not laid
	until    time.Time // when laying them ends
}

// waitingCapture is one capture that waits, as its drain would ask it applied.
type waitingCapture struct {
	call executordomain.Call
	turn executordomain.HarnessTurn
}

// beforeLaunch drains what waits of handle's memory of harness, within
// [harnessPendingWait], and answers what of the rest a launch may lay, which has
// what the drain left of that time, and [harnessPendingAsk] at least. READ BEFORE
// THE SET IS, by its caller: an entry applied between the two is then in both, and
// laid again changes nothing.
func (p harnessPending) beforeLaunch(ctx context.Context, handle, harness string) harnessLaying {
	started := time.Now()
	draining, cancel := context.WithTimeout(ctx, harnessPendingWait)
	err := p.drain(draining, handle, harness)
	cancel()
	if err == nil {
		return harnessLaying{}
	}
	stillWaits(ctx, handle, harness, err)
	out := harnessLaying{until: later(started.Add(harnessPendingWait), time.Now().Add(harnessPendingAsk))}
	ctx, cancel = context.WithDeadline(ctx, out.until)
	defer cancel()
	heads, err := p.waiting(ctx, handle, harness)
	if err != nil {
		out.passed = append(out.passed, err)
		return out
	}
	for _, h := range heads {
		// ONE THAT EXPIRED IS NEVER APPLIED, though it may be filed still.
		if minted, ok := statelog.OpMintedAt(h.ID.OpID); ok && p.writes.now().Sub(minted) > statelog.MintHorizon {
			continue
		}
		entry, c, found, err := p.open(ctx, h)
		switch {
		case err != nil:
			out.passed = append(out.passed, err)
		case found:
			out.captures = append(out.captures, waitingCapture{
				call: executordomain.Call{By: sandboxAuthor, OpID: h.ID.OpID},
				turn: harnessTurnOf(c, c.Changes, entry.FiledAt)})
		}
	}
	return out
}

// later is the later of a and b.
func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// memory is handle's memory of harness as its launch hands it to the box: the set
// with l laid over it. An error is the set's own: one of what waits is logged, and
// the launch goes on with what was laid.
func (l harnessLaying) memory(ctx context.Context, reads harnessLogReads, objects harnessObjects, handle,
	harness string) (*sandbox.HarnessMemory, error) {

	set, err := readSet(ctx, reads, handle, harness)
	if err != nil {
		return nil, err
	}
	if len(l.captures)+len(l.passed) > 0 {
		var laid int
		var passed error
		set, laid, passed, err = l.over(ctx, reads, objects, set)
		if err != nil {
			return nil, err
		}
		attrs := []any{"seat", handle, "harness", harness, "laid", laid,
			"not_laid", len(l.captures) + len(l.passed) - laid}
		if passed != nil {
			log.WarnContext(ctx, "harness_memory_not_all_laid", append(attrs, "detail", passed.Error())...)
		} else {
			log.InfoContext(ctx, "harness_memory_laid", attrs...)
		}
	}
	return openMemory(ctx, objects, set)
}

// over is set with each of l's captures that can be laid over it, how many those
// are, and why any other is not. The set answered is another where it was written
// meanwhile: both reads are then made once more. Err is that read's alone.
func (l harnessLaying) over(ctx context.Context, reads harnessLogReads, objects harnessObjects,
	set executordomain.HarnessSet) (_ executordomain.HarnessSet, laid int, passed, err error) {

	passed = errors.Join(l.passed...)
	if len(l.captures) == 0 {
		return set, 0, passed, nil
	}
	if objects == nil {
		return set, 0, errors.Join(passed, executordomain.ErrNoObjects), nil
	}
	laying, cancel := context.WithDeadline(ctx, l.until)
	defer cancel()
	overlay, why := l.overlay(laying, reads, objects, set)
	if errors.Is(why, executordomain.ErrHarnessMoved) {
		if set, err = readSet(ctx, reads, set.Handle, set.Harness); err != nil {
			return set, 0, nil, err
		}
		overlay, why = l.overlay(laying, reads, objects, set)
	}
	if why != nil {
		return set, 0, errors.Join(passed, why), nil
	}
	for _, c := range l.captures {
		if _, err := overlay.Lay(laying, c.call, c.turn); err != nil {
			passed = errors.Join(passed, fmt.Errorf("the capture of turn %s: %w", c.turn.Provenance.Turn, err))
			continue
		}
		laid++
	}
	return overlay.Set(), laid, passed, nil
}

// overlay is an overlay of set with nothing laid yet.
func (l harnessLaying) overlay(ctx context.Context, reads harnessLogReads, objects harnessObjects,
	set executordomain.HarnessSet) (*executordomain.HarnessOverlay, error) {

	instants, err := reads.HarnessInstants(ctx, set.Handle, set.Harness,
		statelog.Freshness{Level: statelog.ReadLinearizable})
	switch {
	case err != nil:
		return nil, fmt.Errorf("reading when the set's files were changed: %w", err)
	case !instants.Complete:
		return nil, errors.New("when the set's files were changed may hold a record this build cannot read")
	}
	return executordomain.NewHarnessOverlay(set, instants, objects, objects.HarnessKeyID(), time.Now())
}
