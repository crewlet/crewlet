package observe

import (
	"context"
	"sync"
	"time"
)

// periodic runs one read every interval until stopped, the first an interval
// from its start: the reconcilers' loop ([SandboxReconciler], [TurnReconciler]).
// Started again after a stop it runs again.
type periodic struct {
	interval time.Duration
	// soon has the loop read at once; nil for one that only keeps its interval.
	soon chan struct{}

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// start begins the loop, calling read each interval and failed with an error
// read returned while the loop runs. A second start while running is a no-op.
func (p *periodic) start(ctx context.Context, read func(context.Context) error,
	failed func(context.Context, error)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancel != nil {
		return
	}
	loop, cancel := context.WithCancel(context.WithoutCancel(ctx))
	// The goroutine closes ITS OWN channel, never the field, which stop
	// clears while the goroutine is still unwinding.
	done := make(chan struct{})
	p.cancel, p.done = cancel, done
	go func() {
		defer close(done)
		tick := time.NewTicker(p.interval)
		defer tick.Stop()
		for {
			select {
			case <-loop.Done():
				return
			case <-tick.C:
			case <-p.soon:
			}
			if err := read(loop); err != nil && loop.Err() == nil {
				failed(loop, err)
			}
		}
	}()
}

// stop ends the loop and waits for it; a second stop is a no-op.
func (p *periodic) stop() {
	p.mu.Lock()
	cancel, done := p.cancel, p.done
	p.cancel, p.done = nil, nil
	p.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	<-done
}
