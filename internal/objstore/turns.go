package objstore

import (
	"context"
	"sync"
	"time"
)

// WithBudget is ctx ended once its work has had budget of its own time: the
// time its requests wait for a turn at their backend ([WaitingTurn]) is not
// counted, so a request's clock starts when it reaches the backend, as every
// stall watchdog's does. Spent, it ends as a deadline does
// ([context.DeadlineExceeded]); cancel ends it sooner. A budget inside
// another (an s3 request's within a [Store]'s read) is told of every wait its
// work makes, and so is each budget around it.
//
// IT HAS NO DEADLINE OF ITS OWN ([context.Context.Deadline]): its end moves
// with every wait, and a deadline may not. [CheckRead] takes it as bounded.
func WithBudget(ctx context.Context, budget time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel, _ := withBudget(ctx, budget)
	return ctx, cancel
}

// withBudget is [WithBudget], with the budget's turns for its watchdogs.
func withBudget(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc, *turns) {
	b := newBudget(ctx, d)
	return b, func() { b.end(context.Canceled) }, b.t
}

// WaitingTurn says a request of ctx's work is waiting its turn at its
// backend, not stalled: a connection the backend's cap on them holds back,
// handed out in arrival order. Until done is called no budget ctx runs under
// counts the time ([WithBudget]), and the [Store]'s stall watchdogs hold off;
// they count their bound again from the moment the last such wait ended.
// Outside a budget it does nothing.
func WaitingTurn(ctx context.Context) (done func()) {
	t, _ := ctx.Value(turnsKey{}).(*turns)
	if t == nil {
		return func() {}
	}
	t.begin(time.Now())
	return sync.OnceFunc(func() { t.end(time.Now()) })
}

// SpentAt is when the earliest budget ctx runs under ran out, if one has.
func SpentAt(ctx context.Context) (time.Time, bool) {
	t, _ := ctx.Value(turnsKey{}).(*turns)
	var first time.Time
	for ; t != nil; t = t.up {
		t.mu.Lock()
		if !t.spent.IsZero() && (first.IsZero() || t.spent.Before(first)) {
			first = t.spent
		}
		t.mu.Unlock()
	}
	return first, !first.IsZero()
}

// turnsKey carries the innermost budget's [turns] on its context.
type turnsKey struct{}

// turns is one budget's waits for a turn at its backend ([WaitingTurn]).
type turns struct {
	// up is the budget this one runs inside, told of every wait as well.
	up *turns

	mu sync.Mutex
	// waiting is how many of the work's requests wait for a turn now, and
	// since when the first of them has.
	waiting int
	since   time.Time
	// waited is the time the work spent waiting before since, and ended
	// when the last wait ended: zero before any has.
	waited time.Duration
	ended  time.Time
	// spent is when the budget ran out: zero while it has not.
	spent time.Time
	// parked is set when the budget's clock came due during a wait, and
	// resume is what reads it again once the wait ends.
	parked bool
	resume func()
}

// budget is [WithBudget]'s context. Its own Done and Err, not a cancelCtx's,
// so a context made from it ends with its error: a deadline's, where a
// [context.WithCancelCause] under it would hand every child Canceled.
type budget struct {
	parent context.Context
	t      *turns
	done   chan struct{}

	mu    sync.Mutex
	err   error
	timer *time.Timer
	stop  func() bool     // the parent's AfterFunc
	after map[*int]func() // [budget.AfterFunc]'s, run as it ends
}

func newBudget(parent context.Context, d time.Duration) *budget {
	up, _ := parent.Value(turnsKey{}).(*turns)
	b := &budget{parent: parent, t: &turns{up: up}, done: make(chan struct{}), after: map[*int]func(){}}
	began := time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	// THE CLOCK PARKS WHILE A TURN IS WAITED FOR, its timer unset until the
	// last wait ends ([turns.end]): a timer re-armed through the wait would
	// wake for nothing, and would keep a test's bubble from ever settling.
	check := func() {
		now := time.Now()
		b.t.mu.Lock()
		if b.t.waiting > 0 {
			b.t.parked = true
			b.t.mu.Unlock()
			return
		}
		left := d - (now.Sub(began) - b.t.waited)
		if left <= 0 {
			b.t.spent = now
		}
		b.t.mu.Unlock()
		if left <= 0 {
			b.end(context.DeadlineExceeded)
			return
		}
		b.mu.Lock()
		if b.err == nil {
			b.timer.Reset(left)
		}
		b.mu.Unlock()
	}
	b.t.resume = check
	b.timer = time.AfterFunc(d, check)
	b.stop = context.AfterFunc(parent, func() { b.end(parent.Err()) })
	return b
}

// end ends b with err, once.
func (b *budget) end(err error) {
	b.mu.Lock()
	if b.err != nil {
		b.mu.Unlock()
		return
	}
	b.err = err
	close(b.done)
	b.timer.Stop()
	after := b.after
	b.after = nil
	b.mu.Unlock()
	b.stop()
	for _, f := range after {
		go f()
	}
}

func (b *budget) Deadline() (time.Time, bool) { return b.parent.Deadline() }
func (b *budget) Done() <-chan struct{}       { return b.done }

func (b *budget) Err() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.err
}

func (b *budget) Value(key any) any {
	if key == (turnsKey{}) {
		return b.t
	}
	return b.parent.Value(key)
}

// AfterFunc is [context.AfterFunc] for b, which a context made from b asks
// for in place of a goroutine of its own.
func (b *budget) AfterFunc(f func()) (stop func() bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		go f()
		return func() bool { return false }
	}
	key := new(int)
	b.after[key] = f
	return func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		if _, ok := b.after[key]; !ok {
			return false
		}
		delete(b.after, key)
		return true
	}
}

// begin and end mark a wait's start and end at now, in t and every budget
// around it.
func (t *turns) begin(now time.Time) {
	for x := t; x != nil; x = x.up {
		x.mu.Lock()
		if x.waiting == 0 {
			x.since = now
		}
		x.waiting++
		x.mu.Unlock()
	}
}

func (t *turns) end(now time.Time) {
	for x := t; x != nil; x = x.up {
		var resume func()
		x.mu.Lock()
		if x.waiting--; x.waiting == 0 {
			x.waited += now.Sub(x.since)
			x.ended = now
			if x.parked {
				x.parked, resume = false, x.resume
			}
		}
		x.mu.Unlock()
		if resume != nil {
			resume()
		}
	}
}

// holdOff is how much longer a watchdog of bound stall waits before it may
// call the read stalled: a whole bound while a turn is waited for, what is
// left of one since the last wait ended, and nothing otherwise.
func (t *turns) holdOff(stall time.Duration) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.waiting > 0 {
		return stall
	}
	if !t.ended.IsZero() {
		if left := stall - time.Since(t.ended); left > 0 {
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
