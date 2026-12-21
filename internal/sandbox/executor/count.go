package executor

import (
	"context"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// recordReadBytes is the most one read of a record's live count takes of the
// record ([recordCount]). A record grows by tens of KiB a request, so a
// tick's growth at the fastest measured pace is a few MiB at most and a
// running count keeps up; a backlog (a node restarted, a run first watched
// late) is taken 8 MiB a tick, never skipped. The event stream's count reads
// by time, through its reading ([follower.Count]).
const recordReadBytes = 8 << 20

// Count implements [sandbox.Runner]. A harness whose stream shows its requests
// is counted off the stream through the node's reading of the run
// ([follower.Count]): the decoder its collection goes on from, never a second
// one. A harness whose stream shows them only once it exits is counted off its
// own record of the session ([recordCounted]), each of its agents' summed
// ([threadsCounted], beside its stream for a [threadsBesideStream]); one whose
// stream misses some of its sub-agents' alone, off the stream and theirs
// ([childrenBesideStream]); and one counted several ways, the largest of its records and counters beside its stream ([recordsCounted],
// [countersKept]), or its session store ([storeCounted]); one whose capped
// run records each request as it is sent, off that beside its stream
// ([agyFiredCount]).
func (r *Runner) Count(handle sandbox.RunHandle) sandbox.Counter {
	if sc, ok := r.harness.(storeCounted); ok {
		return boxOnly{&storeCount{harness: sc, inFlight: r.harness.Events().InFlight()}}
	}
	if tc, ok := r.harness.(threadsCounted); ok {
		root := r.recordCounter(tc)
		threads := tc.threadsCount(root)
		if bs, ok := tc.(threadsBesideStream); ok {
			return besideThreads{of: bs, root: root, threads: threads}
		}
		return boxOnly{threads}
	}
	if cb, ok := r.harness.(childrenBesideStream); ok {
		return r.childCounter(cb, recordReadBytes)
	}
	if rc, ok := r.harness.(recordCounted); ok {
		return boxOnly{r.recordCounter(rc)}
	}
	if countedBeside(r.harness) {
		// ITS STREAM AMONG THEM, as its collection reads it too ([Runner.collectedRecords]).
		m := &maxCount{}
		if rs, ok := r.harness.(recordsCounted); ok {
			for _, rc := range rs.countedRecords() {
				m.parts = append(m.parts, r.recordCounter(rc))
			}
		}
		if ck, ok := r.harness.(countersKept); ok {
			for _, k := range ck.keptCounters() {
				m.parts = append(m.parts, r.keptCount(k))
			}
		}
		return m
	}
	if fb, ok := r.harness.(firingsBeside); ok && handle.TurnCap > 0 {
		return &agyFiredCount{harness: fb}
	}
	return streamOnly{}
}

// recordCounter is one live count of the job off record rc.
func (r *Runner) recordCounter(rc recordCounted) *recordCount {
	return &recordCount{harness: rc, bound: r.lineBound, readBytes: recordReadBytes,
		inFlight: r.harness.Events().InFlight()}
}

// boxCount is one part of a live count that reads the job's box: a record, a
// store, a counter's file.
type boxCount interface {
	Read(ctx context.Context, box sandbox.Sandbox) (sandbox.RequestCount, error)
}

// streamOnly is the live count of a harness whose stream shows its requests:
// what the run's reading counted.
type streamOnly struct{}

// Sources implements [sandbox.Counter].
func (streamOnly) Sources() (streamed, boxed bool) { return true, false }

// Read implements [sandbox.Counter].
func (streamOnly) Read(_ context.Context, _ sandbox.Sandbox, stream sandbox.RequestCount) (sandbox.RequestCount, error) {
	return stream, nil
}

// boxOnly is the live count of a harness whose stream does not show its
// requests while it runs: one part read off the box.
type boxOnly struct{ part boxCount }

// Sources implements [sandbox.Counter].
func (boxOnly) Sources() (streamed, boxed bool) { return false, true }

// Read implements [sandbox.Counter].
func (b boxOnly) Read(ctx context.Context, box sandbox.Sandbox, _ sandbox.RequestCount) (sandbox.RequestCount, error) {
	box = homeFiles(box)
	return b.part.Read(ctx, box)
}
