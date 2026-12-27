package childrun

import (
	"context"
	"slices"
	"sync"
	"time"
)

// Janitor holds the captures something still held at their child's end, and
// keeps each EMPTY until its holder lets go. Into a file every write succeeds
// (a closed pipe failed them), so a helper that escaped the harness's group
// and logs a megabyte a second for an hour would write 3.6 GB to an inode
// nobody reads, on the data pod's store volume or a seat pod's scratch. So
// every [Poll] it truncates each capture through the engine's read-write
// description, then asks whether anything still holds it; once nothing does
// it closes the capture, logging `harness_capture_released`. An escaped
// writer holds at most its rate times Poll. ONE PER PROVIDER, zero value
// ready, running only while it holds a capture. It cannot reach a holder the
// pin does not see (unlocked or reopened by path).
type Janitor struct {
	// Hooks are the suite's: its ticker, and what each tick left of a capture.
	Hooks *Hooks

	mu      sync.Mutex
	held    []*heldCapture
	running bool
}

// heldCapture is one capture the janitor holds.
type heldCapture struct {
	ctx       context.Context
	c         *capture
	since     time.Time
	discarded int64
}

// hold takes c, which something still holds at its child's end.
func (j *Janitor) hold(ctx context.Context, c *capture) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.held = append(j.held, &heldCapture{ctx: ctx, c: c, since: time.Now()})
	if !j.running {
		j.running = true
		go j.run()
	}
}

// run empties every capture it holds each tick, and lets go of each that
// nothing holds any more, until it holds none.
func (j *Janitor) run() {
	tick, stop := j.Hooks.newTicker(Poll)
	defer stop()
	for range tick {
		j.mu.Lock()
		list := slices.Clone(j.held)
		j.mu.Unlock()
		var released []*heldCapture
		for _, h := range list {
			if size, err := h.c.size(); err == nil {
				h.discarded += size
			}
			_ = h.c.empty()
			left := allocated(h.c.r)
			if pinned, err := h.c.pinned(); err == nil && !pinned {
				_ = h.c.r.Close()
				released = append(released, h)
				log.InfoContext(h.ctx, "harness_capture_released", "stream", h.c.stream,
					"discarded_bytes", h.discarded, "held_for", time.Since(h.since).Round(time.Millisecond))
			}
			if j.Hooks != nil && j.Hooks.Emptied != nil {
				j.Hooks.Emptied(h.c.stream, left)
			}
		}
		j.mu.Lock()
		j.held = slices.DeleteFunc(j.held, func(h *heldCapture) bool { return slices.Contains(released, h) })
		if len(j.held) == 0 {
			j.running = false
			j.mu.Unlock()
			return
		}
		j.mu.Unlock()
	}
}
