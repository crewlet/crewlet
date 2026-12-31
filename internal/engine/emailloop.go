package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/panics"
)

// WHAT RUNS A NODE'S EMAIL: each worker ([emailWorker]) on a goroutine of its own, so none
// waits for another, at work while its need holds and stopped as soon as it doesn't, in the
// middle of a run too. Whatever may change a need kicks them ([Engine.kickEmail]): an applied
// revision, the company's hold, the stop, a test that has the door or the loop begin or end. The
// minute is for what nobody says: a time that has come, a kick that was lost.

const (
	// emailEvery is how often a worker runs with nobody kicking it. So a kick that was lost
	// costs a minute at most, which nobody who waits for an email notices: a mail server
	// that was told to come again waits 30 of them (RFC 5321, section 4.5.4.1).
	emailEvery = time.Minute

	// emailStopTime is what a worker is given to end what it has in hand. A delivery whose
	// last bytes are out waits for its answer, and cut off there it is sent once more. RFC
	// 5321, section 4.5.3.2.6, lets a server take ten minutes over that answer, which no node
	// that goes down can wait. A minute is less than an ordinary turn takes, which the same
	// drain waits for (docs/concepts/agent-runtime.md, "Graceful shutdown").
	emailStopTime = time.Minute
)

// emailLoop is a node's workers as they run.
type emailLoop struct {
	mu      sync.Mutex
	runners []*emailRunner

	// end lets every worker take nothing more, cut ends what they have in hand, and done
	// is closed once all of them are over. Nil before the start.
	end, cut context.CancelFunc
	done     chan struct{}
}

// emailRunner is one worker as it runs.
type emailRunner struct {
	emailWorker
	// kick asks for a look now: one place, so a burst of them is one look.
	kick chan struct{}
	// failing is what the last run failed with, as the log said it.
	failing string
}

// startEmail starts this node's workers, until [Engine.leaveEmail] or [Engine.stopEmail].
func (e *Engine) startEmail(ctx context.Context) {
	life, end := context.WithCancel(context.WithoutCancel(ctx))
	hand, cut := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	var all sync.WaitGroup
	var runners []*emailRunner
	for _, w := range e.emailWorkers() {
		runners = append(runners, &emailRunner{emailWorker: w, kick: make(chan struct{}, 1)})
	}
	l := &e.email.loop
	l.mu.Lock()
	l.runners, l.end, l.cut, l.done = runners, end, cut, done
	l.mu.Unlock()
	for _, r := range runners {
		all.Go(func() { e.runEmail(life, hand, r) })
	}
	go func() {
		defer close(done)
		all.Wait()
	}()
}

// kickEmail has every worker look again at whether its need holds, and run where it does.
// It never waits.
func (e *Engine) kickEmail() {
	l := &e.email.loop
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.runners {
		select {
		case r.kick <- struct{}{}:
		default:
		}
	}
}

// leaveEmail lets every worker take nothing more, at once and without waiting, and returns
// what is closed when they have ended what they had in hand: within [emailStopTime] for one
// that heeds it.
func (e *Engine) leaveEmail() <-chan struct{} {
	l := &e.email.loop
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.done == nil {
		over := make(chan struct{})
		close(over)
		return over
	}
	l.end()
	return l.done
}

// awaitEmail waits until left is closed, until ctx ends, or [emailStopTime] at most: one
// worker that heeds nothing keeps no node from going.
func awaitEmail(ctx context.Context, left <-chan struct{}) {
	select {
	case <-left:
	case <-ctx.Done():
	case <-time.After(emailStopTime):
	}
}

// stopEmail ends the workers with what they still have in hand, and waits for them. Then the port
// for email shuts, which stands open while a node goes down ([Engine.leaveEmailPort]), and the
// processes that all of them had emails opened in end last.
func (e *Engine) stopEmail() {
	left := e.leaveEmail()
	e.email.loop.mu.Lock()
	cut := e.email.loop.cut
	e.email.loop.mu.Unlock()
	if cut != nil {
		cut()
	}
	<-left
	e.shutEmailPort()
	e.closeEmailProcesses()
}

// runEmail is one worker's goroutine, which looks at r's need at each kick and each minute
// and has r at work while it holds. It ends with life.
func (e *Engine) runEmail(life, hand context.Context, r *emailRunner) {
	every := time.NewTicker(emailEvery)
	defer every.Stop()
	// next waits until it is time to look again, false once life is over.
	next := func() bool {
		select {
		case <-life.Done():
		case <-every.C:
		case <-r.kick:
		}
		return life.Err() == nil
	}
	for looks := life.Err() == nil; looks; looks = next() {
		if e.emailMeets(r.need) {
			e.workEmail(life, hand, r, next)
		}
	}
}

// workEmail runs r at once and at each look while its need holds, then stops it. What r has
// in hand is cut [emailStopTime] later, or with hand.
//
// RUN IS IN A GOROUTINE BESIDE THE LOOK, so that a need that ends in the middle of one ends
// its ctx at that moment, however long it takes.
func (e *Engine) workEmail(life, hand context.Context, r *emailRunner, next func() bool) {
	ctx, end := context.WithCancel(life)
	work, cut := context.WithCancel(hand)
	defer cut()
	due, over := make(chan struct{}, 1), make(chan struct{})
	go func() {
		defer close(over)
		for range due {
			if ctx.Err() == nil {
				r.say(ctx, e.emailStep(ctx, r.name, func(ctx context.Context) error { return r.run(ctx, work) }))
			}
		}
	}()
	for holds := true; holds; holds = next() && e.emailMeets(r.need) {
		select {
		case due <- struct{}{}:
		default: // One is due already.
		}
	}
	end()
	defer time.AfterFunc(emailStopTime, cut).Stop()
	close(due)
	<-over
	if r.stop != nil {
		_ = e.emailStep(work, r.name, func(ctx context.Context) error { r.stop(ctx); return nil })
	}
}

// say logs what a run failed with, once for each failure and once when it has passed. What
// ended because it was told to has not failed.
func (r *emailRunner) say(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		err = fmt.Errorf("%s: %w", r.name, err)
	}
	r.failing = sayFailing(ctx, r.failing, err, "email_worker_failing", "email_worker_passing",
		"what this worker of agents' email was to do waits; it runs again within a minute")
}

// emailMeets reports whether need holds at this moment. One nobody knows never does.
func (e *Engine) emailMeets(need emailNeed) bool {
	switch need {
	case emailNeedsNothing:
		return true
	case emailNeedsOn:
		return e.emailOn() == nil
	// BOTH, since what the tests found follows a stop only as a worker hears of it.
	case emailNeedsSafe:
		return e.emailOn() == nil && e.emailWorks()
	case emailNeedsOpen:
		return e.emailOn() == nil && e.emailDoorOpen()
	}
	return false
}

// errEmailStepBroke is a step that ended in a panic, for whoever reads its error as "later".
var errEmailStepBroke = errors.New("it broke off with a defect of Crewlet's own, which the log names")

// emailStep runs one step of email and contains a panic in it: that step has failed, and
// nothing beside it. Every goroutine that works on an email runs its work through it.
//
// AS ONE A STRANGER MAY CAUSE ([panics.RecoveredBeforeAuthentication]), since any step may
// have read what somebody outside wrote. For the same reason the line names the function
// that broke and never the panic's own words, which could quote them.
func (e *Engine) emailStep(ctx context.Context, name string, step func(context.Context) error) (err error) {
	defer func() {
		if v := recover(); v != nil {
			p := panics.RecoveredBeforeAuthentication(panics.ScopeEmail, v)
			log.ErrorContext(ctx, "email_step_broke", "step", name, "kind", string(p.Kind),
				"function", p.Function(), "stack", p.Stack,
				"detail", "this step of agents' email ended alone and counts as not done")
			err = errEmailStepBroke
		}
	}()
	return step(ctx)
}
