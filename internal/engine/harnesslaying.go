package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	unlisted error     // why what waits is not known, nil where it is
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
// THE SET IS, by its caller: one another node applies between the two is in the set,
// and laid again there changes nothing nobody changed since. ONE THIS DRAIN ENDED IS
// NEVER LAID, though it may be filed still ([harnessPending.settle]): the set has
// it, less what a person deleted since, and laid again it would bring that back.
func (p harnessPending) beforeLaunch(ctx context.Context, handle, harness string) harnessLaying {
	started := time.Now()
	draining, cancel := context.WithTimeout(ctx, harnessPendingWait)
	ended, err := p.drain(draining, handle, harness)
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
		out.unlisted = err
		return out
	}
	for _, h := range heads {
		// ONE THAT EXPIRED IS NEVER APPLIED, though it may be filed still.
		minted, ok := statelog.OpMintedAt(h.ID.OpID)
		if ok && p.writes.now().Sub(minted) > statelog.MintHorizon || slices.Contains(ended, h.ID.OpID) {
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
	harness string, work memoryWork) (*sandbox.HarnessMemory, error) {

	read, err := readSet(ctx, reads, handle, harness)
	if err != nil {
		return nil, err
	}
	set, at := read.Set, read.Position
	if len(l.captures)+len(l.passed) > 0 || l.unlisted != nil {
		over := l.over(ctx, reads, objects, read)
		set, at = over.set, over.at
		attrs := []any{"seat", handle, "harness", harness, "laid", over.laid, "files_left_out", over.leftOut}
		if l.unlisted == nil {
			attrs = append(attrs, "not_laid", len(l.captures)+len(l.passed)-over.laid)
		}
		if why := errors.Join(append(over.passed, l.unlisted)...); why != nil {
			log.WarnContext(ctx, "harness_memory_not_all_laid", append(attrs, "detail", why.Error())...)
		} else {
			log.InfoContext(ctx, "harness_memory_laid", attrs...)
		}
	}
	mem, err := openMemory(ctx, objects, set, work)
	if mem != nil {
		mem.At = at.Packed()
	}
	return mem, err
}

// laidOver is a set with captures laid over it, read as of at: how many changed it, how many files
// those left out or pushed out at its bounds, and why each other is not laid.
type laidOver struct {
	set           executordomain.HarnessSet
	at            statelog.Position
	laid, leftOut int
	passed        []error
}

// over is set with each of l's captures that can be laid over it. Where it was
// written meanwhile both reads are made once more, and the set answered is the newer.
// NOTHING HERE COSTS THE RUN THE SET IT HAS: whatever fails, that one is answered.
func (l harnessLaying) over(ctx context.Context, reads harnessLogReads, objects harnessObjects,
	read executordomain.HarnessRead) laidOver {

	set := read.Set
	out := laidOver{set: set, at: read.Position, passed: slices.Clone(l.passed)}
	if len(l.captures) == 0 {
		return out
	}
	if objects == nil {
		out.passed = append(out.passed, executordomain.ErrNoObjects)
		return out
	}
	laying, cancel := context.WithDeadline(ctx, l.until)
	defer cancel()
	overlay, why := l.overlay(laying, reads, objects, set)
	if errors.Is(why, executordomain.ErrHarnessMoved) {
		var newer executordomain.HarnessRead
		if newer, why = readSet(laying, reads, set.Handle, set.Harness); why == nil {
			out.set, out.at = newer.Set, newer.Position
			overlay, why = l.overlay(laying, reads, objects, newer.Set)
		}
	}
	if why != nil {
		out.passed = append(out.passed, why)
		return out
	}
	for _, c := range l.captures {
		before := overlay.Set().Files
		left, err := overlay.Lay(laying, c.call, c.turn)
		lost := len(left.Files) + left.More - len(c.turn.LeftOut.Files) - c.turn.LeftOut.More
		if err == nil && lost > 0 && slices.EqualFunc(before, overlay.Set().Files, sameFile) {
			err = errors.New("every file it changed is left out")
		}
		if err != nil {
			out.passed = append(out.passed, fmt.Errorf("the capture of turn %s: %w", c.turn.Provenance.Turn, err))
			continue
		}
		out.laid, out.leftOut = out.laid+1, out.leftOut+lost
	}
	out.set = overlay.Set()
	return out
}

func sameFile(a, b executordomain.HarnessFile) bool {
	return a.Path == b.Path && a.Digest == b.Digest && a.Executable == b.Executable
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
	return executordomain.NewHarnessOverlay(set, instants, objects, time.Now())
}
