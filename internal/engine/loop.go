package engine

import (
	"context"
	"time"
)

// loop is a function run on a detached context until stopped, waiting for a
// run in flight.
type loop struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// startLoop runs run at once, and again each time the wait it answered has
// passed: the RUN answers it, so the loop paces on what that run found rather
// than on a second reading beside it. wait is [sleep] but for the tests.
func startLoop(ctx context.Context, wait func(context.Context, time.Duration),
	run func(context.Context) time.Duration) *loop {

	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	l := &loop{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(l.done)
		for ctx.Err() == nil {
			wait(ctx, run(ctx))
		}
	}()
	return l
}

// startRunning runs run, which goes on until its context ends, and has the loop's end wait for it.
func startRunning(ctx context.Context, run func(context.Context)) *loop {
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	l := &loop{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(l.done)
		run(ctx)
	}()
	return l
}

// startRetry runs run every so often, the first time once every has passed,
// until it answers that there is nothing left to retry or the loop is stopped.
func startRetry(ctx context.Context, every time.Duration, run func(context.Context) bool) *loop {
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	l := &loop{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(l.done)
		defer cancel()
		for left := true; left; {
			sleep(ctx, every)
			left = ctx.Err() == nil && run(ctx)
		}
	}()
	return l
}

func (l *loop) stop() {
	l.cancel()
	l.wait()
}

// wait returns once a cancelled loop has: [loop.stop] in two halves, for a run
// long enough that what the caller stops meanwhile should not wait for it.
func (l *loop) wait() { <-l.done }

// sayFailing logs, as failing, what a loop's run failed with where that is not what said
// names, and as passing that one has passed since, and answers what is now said: what
// fails one run fails the next, and a line every run would bury the rest of the log.
func sayFailing(ctx context.Context, said string, err error, failing, passing, detail string) string {
	switch {
	case err == nil && said == "":
		return ""
	case err == nil:
		log.InfoContext(ctx, passing, "was", said)
		return ""
	case err.Error() != said:
		log.WarnContext(ctx, failing, "error", err.Error(), "detail", detail)
	}
	return err.Error()
}

// sleep waits, or returns early when the context ends.
func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
