package main

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sync"
)

// stepCap ends a run that goes on past its Nth model response (-step-cap),
// counted over every turn of the run: the adapter counts the responses
// ([stepCap.step]), and the cap writes its marker (-cap-marker) and then asks
// the harness to interrupt the turn, so the run's collection tells the helper's
// cap from any other interrupt. THE NTH MAY BE THE ANSWER, which an interrupt
// would lose, so it fires only on a sign that the turn goes on: a tool the
// response called, or an item or response after it. A turn a note opens past
// the cap is interrupted as it starts ([stepCap.begin]). PER RUN, never per
// turn: the engine holds the run's whole count to the same cap. Codex has no cap
// of its own (CODEX-MEASURE §17.1).
type stepCap struct {
	n      int
	marker string
	fire   chan string

	mu    sync.Mutex
	count int
	fired string
}

func newStepCap(n int, marker string) *stepCap {
	return &stepCap{n: n, marker: marker, fire: make(chan string, 1)}
}

// step counts one model response of turn, called whether it called a tool, never
// blocking: the adapter calls it from the harness's reader. The run's count goes
// on across its turns.
func (c *stepCap) step(turn string, called bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.count++
	if called || c.count > c.n {
		c.fireLocked(turn)
	}
}

// item is an item turn started, never blocking: one after the run's cap-th
// response is work past it.
func (c *stepCap) item(turn string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fireLocked(turn)
}

// begin is a turn started, never blocking: one started once the run's cap is
// spent fires as it starts, before its first response is counted.
func (c *stepCap) begin(turn string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fireLocked(turn)
}

// fireLocked fires turn where the run's count is at its cap and turn has not
// fired yet; c.mu is held.
func (c *stepCap) fireLocked(turn string) {
	if c.count < c.n || c.fired == turn {
		return
	}
	c.fired = turn
	select {
	case c.fire <- turn:
	default:
	}
}

// unfire lets turn's cap fire again at its next item or response: the interrupt
// failed, and the cap is a bound, so it is asked again.
func (c *stepCap) unfire(turn string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fired == turn {
		c.fired = ""
	}
}

// interrupter is the harness as the cap needs it.
type interrupter interface {
	interrupt(ctx context.Context, turn string) error
}

// run marks and interrupts each turn the cap fires on, until ctx ends.
func (c *stepCap) run(ctx context.Context, h interrupter, logger *log.Logger) {
	for {
		select {
		case <-ctx.Done():
			return
		case turn := <-c.fire:
			if c.marker != "" {
				if err := writeMarker(c.marker, turn); err != nil {
					logger.Printf("writing the cap marker -cap-marker %s: %v", c.marker, err)
				}
			}
			err := h.interrupt(ctx, turn)
			switch {
			case err == nil, errors.Is(err, errNotNow), ctx.Err() != nil:
			default:
				c.unfire(turn)
				logger.Printf("interrupting turn %s at its step cap of %d, asked again at its next step: %v", turn, c.n, err)
			}
		}
	}
}

// writeMarker writes the cap marker, the turn it ended, by a rename, so a
// reader finds it whole or not at all.
func writeMarker(path, turn string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".cap-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err = tmp.WriteString(turn + "\n"); err != nil {
		_ = tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
