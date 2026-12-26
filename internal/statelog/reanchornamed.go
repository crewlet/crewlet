package statelog

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// namedTries is how often a reanchor reads on where the log moved under it by records it gives up none of: a
// read barrier of a peer's, or a write that stands. A log on which that many land, each within the one round
// trip of an append, has a node writing on it as fast as it can.
const namedTries = 8

// opensNamed appends the generation record, not through the publisher (package doc), and ONLY AS THE LOG'S NEXT
// AFTER WHAT THIS RUN READ. So nothing is given up that no question named, which a peer that runs may write in
// just that gap: it stops the reanchor before anything lands, and that peer goes on. The next run names it. It
// answers where record landed, and how many records of evicted nodes that makes void, with those that landed
// meanwhile.
func opensNamed(ctx context.Context, d ReanchorDeps, spec StreamSpec, in ReanchorInputs, plan ReanchorPlan,
	guard ReanchorGuard, record GenerationRecord) (uint64, int, error) {

	subject, end := wireSubject(spec.SubjectPrefix, record.Subject), in.LastSeq
	void := plan.VoidOfEvicted
	for range namedTries {
		seq, duplicate, err := d.Stream.AppendAfter(ctx, subject, record.OpID, end, record.Payload)
		f, _ := classify(err)
		moved := f == faultRejected // the log's end, or its own subject holds a record already
		if moved {
			_, held, probe := d.Stream.LastSeq(ctx, subject)
			moved = !held && probe == nil
		}
		if !moved {
			seq, err = settledGeneration(ctx, d, spec, subject, plan.Generation, seq, duplicate, err)
			return seq, void, err
		}
		// ANOTHER NODE'S REANCHOR FIRST: numbers start again on a rebuilt log, and a restore can take the ones
		// used since the copy, so the subjects of two contend for nothing. What to do then is another answer.
		if err = nobodyMeanwhile(ctx, d, spec, in, plan.Generation, guard); err != nil {
			return 0, 0, err
		}
		_, _, last, readErr := d.Stream.Span(ctx)
		if readErr == nil {
			if err = d.nobodyCameBack(ctx, in, last+1); err != nil {
				return 0, 0, err
			}
		}
		if readErr == nil && last <= end {
			readErr = fmt.Errorf("the log ends at %d now, and ended at %d as this reanchor read it", last, end)
		}
		var newest *TailRecord
		more := 0
		if readErr == nil {
			newest, more, readErr = givenUpSince(ctx, d, spec, in, plan, last)
		}
		if readErr != nil {
			return 0, 0, stoppedReanchor(readErr, "%s changed while this reanchor ran, and what landed on it couldn't be read. "+
				"Nothing was committed. %s", in.Stream, WalkRemedy(readErr))
		}
		if newest != nil {
			return 0, 0, refuseReanchor("%s wrote to %s while this reanchor ran, and it would give that up as well: %s, stored "+
				"at %s. It gives up only what it named before, so nothing was committed. %s writes on, and each such record "+
				"stops this again, so stop it first. Then re-run without the discard flag, which names all of it",
				newest.Writer, in.Stream, *newest, newest.StoredAt.UTC().Format(time.RFC3339Nano), newest.Writer)
		}
		end, void = last, plan.VoidOfEvicted+more
	}
	return 0, 0, stoppedReanchor(errors.New("the log moved under every try"), "records land on %s faster than this "+
		"reanchor can read them, and it gives up only what it has named, so nothing was committed. Stop the nodes that "+
		"write there and re-run", in.Stream)
}

// nobodyCameBack refuses where a peer that this reanchor goes past counts again below below: it was evicted as
// the log was read, and can have been told since that what it writes is applied.
func (d ReanchorDeps) nobodyCameBack(ctx context.Context, in ReanchorInputs, below uint64) error {
	if d.PeerGone == nil {
		return nil
	}
	for _, peer := range in.GonePeers {
		gone, err := d.PeerGone(ctx, peer, in.over(), below)
		if err != nil {
			return stoppedReanchor(err, "%s changed while this reanchor ran, and whether %s, which was evicted, came "+
				"back meanwhile couldn't be read. Nothing was committed; re-run the reanchor", in.Stream, peer)
		}
		if !gone {
			return refuseReanchor("%s came back to %s while this node re-anchored it, so its eviction no longer counts. "+
				"Nothing was committed. %s", peer, in.Stream, evictAgain(peer))
		}
	}
	return nil
}

// givenUpSince is the newest record that landed since the log was read, up to last, and that plan gives up, nil where
// there is none, and how many of evicted nodes it makes void there.
func givenUpSince(ctx context.Context, d ReanchorDeps, spec StreamSpec, in ReanchorInputs, plan ReanchorPlan,
	last uint64) (newest *TailRecord, evicted int, err error) {

	switch plan.Case {
	case ReanchorRestored:
		newest, err = UnheldTail(ctx, d.Domain, spec, d.DB, d.Stream, in.Generation, in.LastSeq+1, last)
		return newest, 0, err
	case ReanchorRepeated:
		newest, err = VoidedTail(ctx, d.Domain, spec, d.Record, d.Stream, RepeatVoids{From: plan.From,
			Opens: plan.Generation, After: in.LastSeq, Last: last, Node: d.NodeID, Gone: d.PeerGone})
		return newest, 0, err
	}
	skipped, err := SkippedMeanwhile(ctx, d.Domain, spec, d.Record, d.Stream, in, plan.Generation, last+1, d.PeerGone)
	return skipped.Newest, skipped.Evicted, err
}

// writesOn says of a restored log's records these rows lack that whoever wrote them is there and goes on.
func (in ReanchorInputs) writesOn() string {
	if in.Unheld == nil || in.Writing == nil {
		return ""
	}
	return fmt.Sprintf(" %s, WHICH WROTE THEM, IS RUNNING AND WRITES ON, the newest at %s. A reanchor gives up only what "+
		"it has named, so each record that lands meanwhile stops it again: stop %s before you re-run with that flag.",
		in.Writing.Node, in.Unheld.StoredAt.UTC().Format(time.RFC3339Nano), in.Writing.Node)
}
