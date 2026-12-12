package objstore

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// WaitingTurn says a request of the read ctx belongs to is waiting its turn
// at its backend, not stalled: a connection the backend's cap on them holds
// back, handed out in arrival order. Until done is called the [Store]'s stall
// watchdogs on that read hold off, and they count their bound again from the
// moment the last such wait ended. Outside a Store's read it does nothing.
//
// A WAIT FOR A TURN IS THE READ'S PLACE IN A QUEUE, never the backend stopping:
// a download past s3obj's served connections waits for one of them to free,
// for as long as the downloads ahead of it take, and judged by [Stall] it was
// ended a minute into its wait. The read's own deadline still bounds it.
func WaitingTurn(ctx context.Context) (done func()) {
	t, _ := ctx.Value(turnsKey{}).(*turns)
	if t == nil {
		return func() {}
	}
	t.waiting.Add(1)
	return sync.OnceFunc(func() {
		t.ended.Store(time.Now().UnixNano())
		t.waiting.Add(-1)
	})
}

// turnsKey carries a read's [turns] on its context.
type turnsKey struct{}

// turns is one read's waits for a turn at its backend ([WaitingTurn]).
type turns struct {
	// waiting is how many of the read's requests wait for a turn now.
	waiting atomic.Int64
	// ended is when the last of its waits ended, in Unix nanoseconds: zero
	// before any has.
	ended atomic.Int64
}

// withTurns is ctx carrying a new read's [turns].
func withTurns(ctx context.Context) (context.Context, *turns) {
	t := &turns{}
	return context.WithValue(ctx, turnsKey{}, t), t
}

// holdOff is how much longer a watchdog of bound stall waits before it may
// call the read stalled: a whole bound while a turn is waited for, what is
// left of one since the last wait ended, and nothing otherwise.
func (t *turns) holdOff(stall time.Duration) time.Duration {
	if t.waiting.Load() > 0 {
		return stall
	}
	if ended := t.ended.Load(); ended != 0 {
		if left := stall - time.Since(time.Unix(0, ended)); left > 0 {
			return left
		}
	}
	return 0
}

// watch runs fire once the read has gone stall without its backend moving,
// its turns waited for not counted ([turns.holdOff]). stop ends the watch and
// answers whether it ended before fire ran.
func (t *turns) watch(stall time.Duration, fire func()) (stop func() bool) {
	var mu sync.Mutex
	var timer *time.Timer
	stopped, fired := false, false
	mu.Lock()
	timer = time.AfterFunc(stall, func() {
		mu.Lock()
		if stopped {
			mu.Unlock()
			return
		}
		if wait := t.holdOff(stall); wait > 0 {
			timer.Reset(wait)
			mu.Unlock()
			return
		}
		fired = true
		mu.Unlock()
		fire()
	})
	mu.Unlock()
	return func() bool {
		mu.Lock()
		defer mu.Unlock()
		stopped = true
		timer.Stop()
		return !fired
	}
}
