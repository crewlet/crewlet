package executor

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// demotedCount is a turn cap's count of a job's event stream going on in its
// reading's decoder once the node's budget let the reading go
// ([follower.Demote]): its transcript taken and dropped after every read,
// nothing redacted, so it needs no set of stage buffers. It reads on by time
// as a reading does ([liveReadShare]); another version of the stream is read
// from its first byte by a fresh decoder, the watch holding the count.
//
// BOUNDED BY THE RUN'S OWN CAP: a decoder holds about 51 bytes a request on a
// base of about 160 KB (BenchmarkADemotedCountHeldBetweenReads), and the run
// is ended past its cap. Under about 238 000 requests that is below a typical
// reading, of which a box-line node keeps one a run; a cap above leaves it to
// the counts-over-budget alarm (internal/sandbox's LiveFeeds).
type demotedCount struct {
	runner *Runner
	now    func() time.Time

	began bool
	id    sandbox.FileIdentity
	dec   Decoder
	lines streamLines
	size  int64
	br    *bufio.Reader
}

// Read implements [sandbox.KeptCount].
func (k *demotedCount) Read(ctx context.Context, box sandbox.Sandbox) (sandbox.LiveCount, error) {
	out := k.runner.harness.Output(PathsFor(box))
	if !out.Events {
		return k.count(), nil
	}
	body, size, err := box.OpenRange(ctx, out.Stdout, k.lines.taken, liveRangeAll)
	if err != nil {
		return k.count(), fmt.Errorf("executor: opening the event stream to count its requests: %w", err)
	}
	id, named := sandbox.IdentityOf(body)
	if !named {
		_ = body.Close()
		return k.count(), fmt.Errorf("executor: the box cannot say which file its event stream is, so a "+
			"count of it could join two: %w", errUnnamedFile)
	}
	if !k.continues(id) || size < k.lines.taken {
		// ANOTHER VERSION: counted from its first byte by a fresh decoder.
		_ = body.Close()
		k.restart(id)
		if body, size, err = box.OpenRange(ctx, out.Stdout, 0, liveRangeAll); err != nil {
			return k.count(), fmt.Errorf("executor: opening the event stream to count its requests: %w", err)
		}
		id, _ = sandbox.IdentityOf(body)
	}
	defer func() { _ = body.Close() }()
	k.id, k.size = id, size
	if k.br == nil {
		k.br = bufio.NewReaderSize(nil, lineChunkBytes)
	}
	paced := &pacedLines{ctx: ctx, src: io.LimitReader(body, size-k.lines.taken), by: k.now().Add(liveReadShare),
		now: k.now, lines: &k.lines}
	k.br.Reset(paced)
	// A LINE UNFINISHED AT THE READ'S END WAITS for the next read, as its
	// reading's collection would hold it.
	err = k.lines.read(k.br, false,
		func(line []byte) error {
			k.dec.Line(line)
			return nil
		},
		func(n int64, head, tail []byte) error {
			k.dec.Skipped(LongLine{Size: n, Bound: k.runner.lineBound, Head: head, Tail: tail})
			return nil
		})
	k.br.Reset(nil)
	_ = k.dec.Entries(false)
	if err != nil {
		return k.count(), fmt.Errorf("executor: reading the event stream to count its requests: %w", err)
	}
	return k.count(), nil
}

// Held implements [sandbox.KeptCount]: what it holds between reads, measured
// as a reading's is ([heldBytes]).
func (k *demotedCount) Held() int64 {
	n := heldBytes(k)
	if k.br != nil {
		n += int64(k.br.Size())
	}
	return n
}

// continues reports whether id is the version of the stream the count is in.
func (k *demotedCount) continues(id sandbox.FileIdentity) bool {
	switch {
	case !k.began:
		return false
	case k.id.Absent && id.Absent:
		return true
	}
	return k.id.SameFile(id) && k.id.Change(id) != sandbox.FileChanged
}

// restart counts the version id names from its first byte.
func (k *demotedCount) restart(id sandbox.FileIdentity) {
	k.began, k.id = true, id
	k.dec = k.runner.harness.Events()
	countOnly(k.dec)
	k.lines = streamLines{bound: k.runner.lineBound, ends: true}
}

// count is where the count stands.
func (k *demotedCount) count() sandbox.LiveCount {
	return sandbox.LiveCount{RequestCount: decoderCount(k.dec), Counted: true, File: k.id, At: k.lines.taken,
		Behind: max(k.size-k.lines.taken, 0)}
}

// countOnly has dec's transcript, where it keeps one, hold its entries raw
// until they are taken, redacting and showing nothing, as a collection's
// count's did: what a count reads is dropped after every read.
func countOnly(dec Decoder) {
	if t, ok := dec.(transcribed); ok {
		*t.transcriptOf() = transcriptLines{live: true}
	}
}
