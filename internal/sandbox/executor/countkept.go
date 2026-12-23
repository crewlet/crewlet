package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// A COUNTER KEPT WHOLE is a record whose writer, the run's own code in the box,
// holds the count itself and rewrites one small file whole (beside it, then
// renamed) as each request lands ([keptCounter]). Its size is the same however
// many requests the run makes, so a run whose cap no ceiling of Crewlet's
// bounds keeps no record that grows with it. It is read whole every time,
// never from an offset: a rewrite can leave it the size it was.

// countersKept is a harness whose requests are counted off counters its run's
// own code keeps in the box ([keptCounter]), beside its stream and any records
// ([recordsCounted]): live and at its collection, by the largest of them.
type countersKept interface {
	keptCounters() []keptCounter
}

// keptCounter is one counter a run keeps: where, and why a capped run whose
// counter never started had nothing counting its requests.
type keptCounter interface {
	counterPath(paths Paths) string
	unarmed(turnCap int) string
}

// keptCounterBytes is the most a counter's file may hold. Its line,
// {"started":true,"requests":N,"undecided":U}, is under 90 bytes for any N and
// U an int holds, so a file past this holds something its writer never writes,
// and is undecided.
const keptCounterBytes = 256

// keptCount is the line a counter's file holds, as its writers write it
// (opencode_count.js): the requests it counted, and those it knows were made
// but could not count, which may each be one more.
type keptCount struct {
	Started   *bool `json:"started"`
	Requests  *int  `json:"requests"`
	Undecided *int  `json:"undecided"`
}

// counterRecord is one count off a [keptCounter]: read whole each time, never
// lowered, and unarmed until its writer has said it started. A file that does
// not read as the writer's line holds a request undecided, so a run whose
// counter was damaged is never judged within its cap.
type counterRecord struct {
	kept     keptCounter
	inFlight int
	started  bool
	most     sandbox.RequestCount
}

// keptCount is one count of the job off kept.
func (r *Runner) keptCount(kept keptCounter) *counterRecord {
	return &counterRecord{kept: kept, inFlight: r.harness.Events().InFlight()}
}

// Read implements [boxCount].
func (c *counterRecord) Read(ctx context.Context, box sandbox.Sandbox) (sandbox.RequestCount, error) {
	box = homeFiles(box)
	c.most.InFlight = c.inFlight
	body, size, err := box.OpenRange(ctx, c.kept.counterPath(PathsFor(box)), 0, keptCounterBytes+1)
	switch {
	case refusedRecord(err) != "":
		// NOT THE WRITER'S FILE: damaged, as one that does not read as its line is.
		c.most.Undecided = max(c.most.Undecided, 1)
		return c.most, nil
	case err != nil:
		return c.most, fmt.Errorf("executor: opening the run's request counter: %w", err)
	}
	defer func() { _ = body.Close() }()
	raw, err := io.ReadAll(body)
	if err != nil {
		return c.most, fmt.Errorf("executor: reading the run's request counter: %w", err)
	}
	switch {
	case size == 0:
		// NONE YET: its writer has not started, or the file is not there.
		return c.most, nil
	case size <= keptCounterBytes && int64(len(raw)) < size:
		// A SHORT READ of a file the box streams in parts; the next read takes it whole.
		return c.most, nil
	}
	var k keptCount
	if size > keptCounterBytes || json.Unmarshal(bytes.TrimSpace(raw), &k) != nil || k.Started == nil ||
		!*k.Started || k.Requests == nil || *k.Requests < 0 || k.Undecided == nil || *k.Undecided < 0 {
		c.most.Undecided = max(c.most.Undecided, 1)
		return c.most, nil
	}
	c.started = true
	c.most.Requests = max(c.most.Requests, *k.Requests)
	c.most.Undecided = max(c.most.Undecided, *k.Undecided)
	return c.most, nil
}

// armed reports whether the counter's writer has said it started.
func (c *counterRecord) armed() bool { return c.started }

// armedCounter is a part of a [maxCount] that knows whether what it reads
// started being written ([counterRecord]).
type armedCounter interface {
	armed() bool
}

// countedBeside reports whether h's count at its collection is the largest of
// its stream and its records or counters ([recordsCounted], [countersKept],
// [childrenBesideStream]).
func countedBeside(h Harness) bool {
	_, records := h.(recordsCounted)
	_, counters := h.(countersKept)
	_, children := h.(childrenBesideStream)
	return records || counters || children
}
