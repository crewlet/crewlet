package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/module/host/protocol"
)

// run is one run in a worker, as its host sees it.
type run struct {
	id   uint64
	in   *process
	talk *protocol.Talk

	// wrote hands on what the program wrote, and done ends the run's turn.
	wrote func([]byte) (json.RawMessage, error)
	done  func()

	// gone is why its caller waits no longer, nil while it does.
	gone func() error

	mu    sync.Mutex
	waits waiting // what the program waits for
	given uint64  // how many frames of input it was sent

	// own is the run's own time, and left what it has of that as of since, which is zero
	// while its clock stands still. clock ends the run when none is left.
	own, left time.Duration
	since     time.Time
	clock     *time.Timer

	// over is closed once the run has its answer, or the reason it has none.
	over   chan struct{}
	answer json.RawMessage
	err    error

	// ended is closed once nothing of it is left in the worker, and end is how it
	// ended there. late ends the worker where that takes too long.
	ended chan struct{}
	how   ending
	late  *time.Timer
}

func (r *run) begin() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.goesOn()
}

// goesOn starts the clock where it stands still. r.mu is held.
func (r *run) goesOn() {
	if r.since.IsZero() && !r.isOver() {
		r.since = time.Now()
		r.clock = time.AfterFunc(r.left, r.tooSlow)
	}
}

// stands stops the clock. r.mu is held.
func (r *run) stands() {
	if !r.since.IsZero() {
		r.clock.Stop()
		r.left -= time.Since(r.since)
		r.since = time.Time{}
	}
}

func (r *run) tooSlow() {
	r.mu.Lock()
	defer r.mu.Unlock()
	// It may have stood still since the clock went off.
	if !r.since.IsZero() && time.Since(r.since) >= r.left {
		r.fail(TooSlow, fmt.Sprintf("it took more than %s, its calls' time aside", r.own))
	}
}

func (r *run) isOver() bool { return isClosed(r.over) }

// waitsFor takes in what the program waits for. It is an error for it to have had more
// than it was sent.
func (r *run) waitsFor(w waits) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if w.had > r.given {
		return errors.New("it said that a run has read what it was never sent")
	}
	// What it has yet to get ends its wait.
	if w.had == r.given {
		r.waits = w.on
		r.feed()
	}
	return nil
}

// ready is told that there is something new for the program to read.
func (r *run) ready() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.feed()
}

// feed gives a program that waits what there is for it, and keeps its clock: it stands
// still while the program waits for a call, and for nothing else. r.mu is held.
//
// A CALLER THAT LEFT ENDS THE RUN HERE, since its leaving is what the open calls came to.
// A program told so would answer nobody, or be at fault for what its caller did.
func (r *run) feed() {
	if r.isOver() {
		return
	}
	if err := r.gone(); err != nil {
		r.finish(nil, err)
		return
	}
	if r.waits != waitingNot {
		if next := r.talk.Say(maxFrame); len(next) > 0 {
			r.in.send(frameInput, r.id, next)
			r.given++
			r.waits = waitingNot
		} else if r.talk.Owes() {
			r.stands()
			return
		} else if r.waits == waitingForever {
			r.fail(Broke, "it reads, and there is nothing for it to read: it has no call open")
			return
		}
	}
	r.goesOn()
}

// hear takes what the program wrote.
func (r *run) hear(wrote []byte) {
	r.mu.Lock()
	over := r.isOver()
	r.mu.Unlock()
	if over {
		return
	}
	// Without the lock: what the program asks for may be answered at once.
	answer, err := r.wrote(wrote)
	if answer == nil && err == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var failed *protocol.Failed
	var broken *protocol.Broken
	switch {
	case errors.As(err, &failed):
		r.fail(Failed, failed.Says)
	case errors.As(err, &broken):
		r.fail(Broke, broken.How)
	default:
		r.finish(answer, nil)
	}
}

// fail is finish without an answer. r.mu is held.
func (r *run) fail(reason Reason, why string) {
	r.finish(nil, &RunError{Module: r.in.i.Module, Reason: reason, Why: why})
}

// finish ends the run with an answer, or with the reason there is none, and has its
// instance ended: at its next call, or with its worker. A program is not at fault for one
// that comes late while it has time of its own left. The first to say so is heard. r.mu is
// held.
func (r *run) finish(answer json.RawMessage, err error) {
	if r.isOver() {
		return
	}
	r.stands()
	r.answer, r.err = answer, err
	close(r.over)
	r.in.send(frameCancel, r.id, nil)
	if !isClosed(r.ended) {
		has := max(r.left, 0) + r.in.h.limits.grace
		r.late = time.AfterFunc(has, func() {
			r.in.end(fmt.Errorf("a run of it computed on for %s after it was over, without a call that could end it", has.Round(time.Millisecond)))
		})
	}
}

// end takes in how the run ended in its worker, or why the worker is gone.
func (r *run) end(how ending, lost error) {
	r.mu.Lock()
	r.how = how
	close(r.ended)
	switch {
	case errors.Is(lost, ErrClosed):
		r.finish(nil, lost)
	case lost != nil:
		r.fail(Lost, lost.Error())
	case how.Fault != "":
		r.fail(Crashed, how.Fault)
	case how.Exit != 0:
		r.fail(Crashed, fmt.Sprintf("it ended with the exit code %d", how.Exit))
	default:
		r.fail(Crashed, "it ended without an answer")
	}
	if r.late != nil {
		r.late.Stop()
	}
	r.mu.Unlock()
	r.done()
}

// wait waits for the run's answer, or for ctx to end. One that failed is waited for
// until nothing of it is left, for the words it left behind.
func (r *run) wait(ctx context.Context) (json.RawMessage, error) {
	select {
	case <-r.over:
	case <-ctx.Done():
	}
	r.mu.Lock()
	r.finish(nil, ctx.Err())
	r.mu.Unlock()
	r.talk.End()
	if failed := (*RunError)(nil); errors.As(r.err, &failed) {
		<-r.ended
		failed.Said = r.how.Said
	}
	return r.answer, r.err
}
