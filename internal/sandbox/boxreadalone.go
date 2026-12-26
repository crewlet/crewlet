package sandbox

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// Two rules of a box read that is asked again (boxhost.go): the box is read by
// one read at a time, its keep ([Coordinator.keepBox]) counted as one, and a node that drains waits for no other node's answer.

// jobReads is the reads of its jobs' boxes a node is making, by launch.
type jobReads struct {
	mu      sync.Mutex
	reading map[string]*jobRead
}

// jobRead is one job's read under way: over is closed once it has ended, and
// waiter, where a later read waits for that, is closed to send it away.
type jobRead struct {
	over   chan struct{}
	waiter chan struct{}
}

// beginLocked begins a read of launch's box and returns what ends it, or the read of it that is under
// way. Under mu.
func (r *jobReads) beginLocked(launch string) (end func(), before *jobRead) {
	if before = r.reading[launch]; before != nil {
		return nil, before
	}
	if r.reading == nil {
		r.reading = map[string]*jobRead{}
	}
	mine := &jobRead{over: make(chan struct{})}
	r.reading[launch] = mine
	return sync.OnceFunc(func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.reading, launch)
		close(mine.over)
	}), nil
}

// readUnlessRead is [Coordinator.readAlone] for a read nobody waits for: false, with nothing begun,
// where another read of the job's box is under way on this node.
func (c *Coordinator) readUnlessRead(run PendingRun) (end func(), begun bool) {
	r := &c.jobReads
	r.mu.Lock()
	defer r.mu.Unlock()
	end, before := r.beginLocked(run.LaunchID)
	return end, before == nil
}

// errReadReplaced is a read that waited for the one before it until a newer read
// of the same job came: its asker asks again, or has gone.
var errReadReplaced = fmt.Errorf("%w: a newer read of the same job took its place", errReadUnstarted)

// readAlone waits on ctx until no other read of launch's box is under way on this
// node, and returns what ends the caller's.
//
// ONE AT A TIME, whoever asks: a read ends the job, takes its session and pauses
// the box, and an asker that gave up on a cut link asks again while its first
// read still works. A node handed the seat back reads its own box beside a peer's
// read of it just so. The second one WAITS AND THEN READS THE BOX ITSELF: a read
// repeated after a lost answer is one every read allows for. ONE WAITER A JOB,
// the newest: only one claim of a run stands, so an older waiter's asker is gone.
func (c *Coordinator) readAlone(ctx context.Context, run PendingRun) (func(), error) {
	r := &c.jobReads
	for waited := false; ; waited = true {
		r.mu.Lock()
		end, before := r.beginLocked(run.LaunchID)
		if before == nil {
			r.mu.Unlock()
			return end, nil
		}
		if before.waiter != nil {
			close(before.waiter)
		}
		replaced := make(chan struct{})
		before.waiter = replaced
		r.mu.Unlock()
		if !waited {
			log.InfoContext(ctx, "sandbox_box_read_waits", "turn_id", run.TurnID, "launch_id", run.LaunchID,
				"detail", "another read of the job's box, or its keep, is still under way on this node; this one "+
					"starts once it has ended")
		}
		select {
		case <-before.over:
		case <-replaced:
			return nil, errReadReplaced
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: waiting for the read of run %s's box before it: %w",
				errReadUnstarted, run.TurnID, ctx.Err())
		}
	}
}

// errLeavingReads is why this node stopped waiting for a peer's read.
var errLeavingReads = errors.New("this node is draining")

// LeavePeerReads has this node wait for no other node's read of a box from now
// on, unless [drainCuts] says otherwise: said as its drain begins, which waits for
// every turn and would wait for that answer too. The claim goes back uncounted before
// the seat does, and the seat's next holder asks again. Its reads of its own boxes go
// on.
func (c *Coordinator) LeavePeerReads() { c.leaveReads() }

// drainCuts is whether this node's drain cuts a peer's read, its caller's to say.
//
// CUT where the drain would wait for it and the seat's next holder goes on with it: a
// collection's, an answer's and a carried loss's, whose claim goes back, and an
// ending's passes', whose ending is on the row. NOT CUT: a relaunch's frame's passes,
// since that frame waits on through a drain, which a cut read would hold until the
// passes are given up; and a stop's and a loss's last read, made on the ending's retry,
// which no drain waits for.
type drainCuts bool

// askPeer asks run's box read of the node whose host it is on, ended by this node's
// drain where cut says so.
func (c *Coordinator) askPeer(ctx context.Context, run PendingRun, read BoxRead, cut drainCuts) (
	Result, bool, error) {

	if !cut {
		return c.boxes.ReadBox(ctx, run, read)
	}
	asking, end := context.WithCancelCause(ctx)
	defer end(nil)
	go func() {
		select {
		case <-c.leaving:
			end(errLeavingReads)
		case <-asking.Done():
		}
	}()
	result, ended, err := c.boxes.ReadBox(asking, run, read)
	if err != nil && ctx.Err() == nil && errors.Is(context.Cause(asking), errLeavingReads) {
		// NO WORD OF THE HOST, whatever the cut ask made of it.
		return Result{}, false, fmt.Errorf("%w: %w", ErrBoxNotAsked, errLeavingReads)
	}
	return result, ended, err
}
