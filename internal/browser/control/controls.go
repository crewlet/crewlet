package control

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/costlimit"
	"github.com/crewlet/crewlet/internal/logging"
)

var log = logging.Get("browser.control")

// The pace a node begins its watch of the class again at once it ends, and a
// job asks again a read of its lease that failed: the note inbox's, 100 ms
// doubling to 5 s and jittered a fifth, so a store that is down is asked at
// most every five seconds a job, by a fleet's nodes out of step. A read takes
// the watch's pace because the store that failed it is the one the watch
// waits on. The note inbox starts over at the state each watch begins with;
// this watch begins with none, so one that lasted the ceiling starts it over:
// begun no oftener than a failing one, it had not failed, while one that ends
// as it begins backs off, each beginning costing a read of every job's lease.
const (
	paceBase    = 100 * time.Millisecond
	paceCeiling = 5 * time.Second
	paceJitter  = 0.2
)

// The node's bucket a person's batches pay into beside their job's
// (browser.BatchRate, browser.BatchBurst), every job's on the node alike: the
// rate a node's hubs take each verb at (internal/browser/screen's limits),
// ten people at the full batch rate. MARKED: how many controlled browsers one
// node holds at once is production's to say, which may move it.
const (
	inputNodeRate  = 200
	inputNodeBurst = 40
)

// inputScope is the one scope the input bucket charges: the node's, each
// job's own keyed by its launch beneath it.
const inputScope = "node"

// paceAfter is the pause after the failures-th failure in a row.
func paceAfter(failures int) time.Duration {
	return backoff.Jitter(backoff.Doubling(failures, paceBase, paceCeiling), paceJitter)
}

// Class is the lease class of a person's control of a launch's browser
// (coord's BrowserControls), as this package reads, ends and watches it:
// every coordination store the engine ships offers it.
type Class interface {
	BrowserControl(ctx context.Context, launch uuid.UUID) (coord.BrowserControl, bool, error)
	EndBrowserControl(ctx context.Context, launch uuid.UUID, owner coord.BrowserControlOwner, epoch int64,
		by coord.BrowserControlEnd) (coord.BrowserControl, bool, error)
	WatchBrowserControls(ctx context.Context) (<-chan coord.BrowserControlWrite, error)
}

// ErrClosed is a job opened on a node's controls once they have closed.
var ErrClosed = errors.New("control: the node's browser controls have closed")

// errNoClass is controls asked for with no class to follow: a node whose store
// offers none builds no Controls, its hubs serving no control.
var errNoClass = errors.New("control: a node's browser controls follow its store's control class, and none was " +
	"handed; a node whose store offers none builds no Controls")

// errNoBook is controls asked for with no book to trace each hold in.
var errNoBook = errors.New("control: a node's browser controls trace each hold of its seats' browsers in a " +
	"HoldBook, and none was handed")

// Controls is a node's following of the person's control of every browser its
// seats run (the package doc's "One class watch a node"): one watch of the
// class, each write's launch woken in that launch's jobs, and what a job's end
// leaves to outlive it. Build it with [NewControls]; safe for concurrent use.
type Controls struct {
	class   Class
	book    HoldBook
	life    context.Context
	end     context.CancelFunc
	watched chan struct{}
	// inputs is the bucket every job's batches pay, a job's and the node's.
	inputs *costlimit.Limiter

	mu     sync.Mutex
	closed bool
	jobs   map[uuid.UUID]map[*Job]struct{}

	// outliving is the work a job's end hands the node: a run's end ending
	// the person's control, which no job waits for.
	outliving sync.WaitGroup
}

// NewControls builds a node's controls over class, tracing each hold in book,
// and begins its watch of the class, which lives until [Controls.Close],
// whatever becomes of ctx.
func NewControls(ctx context.Context, class Class, book HoldBook) (*Controls, error) {
	switch {
	case class == nil:
		return nil, errNoClass
	case book == nil:
		return nil, errNoBook
	}
	life, end := context.WithCancel(context.WithoutCancel(ctx))
	c := &Controls{class: class, book: book, life: life, end: end, watched: make(chan struct{}),
		inputs: costlimit.New(costlimit.Rates{PrincipalRate: browser.BatchRate, PrincipalBurst: browser.BatchBurst,
			ScopeRate: inputNodeRate, ScopeBurst: inputNodeBurst}, nil),
		jobs: map[uuid.UUID]map[*Job]struct{}{}}
	go c.watch() //nolint:contextcheck // the watch runs on the controls' own lifetime (c.life), until Close
	return c, nil
}

// watch watches the class until the controls close, beginning it again at the
// pace whenever it ends, the pace starting over after a watch that lasted its
// ceiling, and has every job read its lease again each time a watch begins,
// since a watch hears nothing written before it.
func (c *Controls) watch() {
	defer close(c.watched)
	failing := false
	for attempt := 0; c.life.Err() == nil; attempt++ {
		writes, err := c.class.WatchBrowserControls(c.life)
		if err == nil {
			begun := time.Now()
			if failing {
				failing = false
				log.InfoContext(c.life, "executor_browser_control_watch_resumed")
			}
			c.wake(nil)
			for w := range writes {
				c.wake(&w.Launch)
			}
			if time.Since(begun) >= paceCeiling {
				attempt = 0
			}
		}
		if c.life.Err() != nil {
			return
		}
		if !failing {
			failing = true
			detail := "the watch stopped hearing the store"
			if err != nil {
				detail = err.Error()
			}
			log.WarnContext(c.life, "executor_browser_control_watch_failed", "error", detail,
				"detail", "the node watches the class again at its pace, and reads every job's lease once it does")
		}
		timer := time.NewTimer(paceAfter(attempt))
		select {
		case <-timer.C:
		case <-c.life.Done():
			timer.Stop()
			return
		}
	}
}

// wake has the jobs of launch read their lease again, or every job for nil:
// a hint, never an answer, so it routes nothing.
func (c *Controls) wake(launch *uuid.UUID) {
	c.mu.Lock()
	var woken []*Job
	for l, jobs := range c.jobs {
		if launch == nil || l == *launch {
			woken = slices.AppendSeq(woken, maps.Keys(jobs))
		}
	}
	c.mu.Unlock()
	for _, j := range woken {
		j.readAgain()
	}
}

// Open builds a job's control and asks its first read of the lease, once the
// job is registered, so no write the watch hears after that read was asked
// passes it by. [ErrClosed] once the controls have closed.
func (c *Controls) Open(o JobOptions) (*Job, error) {
	if err := o.check(); err != nil {
		return nil, err
	}
	j := &Job{controls: c, launch: o.Launch, launchID: o.Launch.String(), turn: o.Turn, seat: o.Seat,
		boundary: o.Boundary, traces: map[int64]*unreported{}, batches: map[int64]map[int64]*batchRecord{},
		latency: map[int64]*holdLatency{}, waits: make(chan struct{})}
	j.life, j.end = context.WithCancel(c.life)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		j.end()
		return nil, ErrClosed
	}
	if c.jobs[o.Launch] == nil {
		c.jobs[o.Launch] = map[*Job]struct{}{}
	}
	c.jobs[o.Launch][j] = struct{}{}
	c.mu.Unlock()
	j.readAgain()
	return j, nil
}

// forget takes j off the jobs the watch wakes.
func (c *Controls) forget(j *Job) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.jobs[j.launch], j)
	if len(c.jobs[j.launch]) == 0 {
		delete(c.jobs, j.launch)
	}
}

// outlive runs work on a goroutine the controls keep past the job handing it,
// under the controls' values and never their end, which [Controls.Close]
// waits for; false, running nothing, once they have closed.
func (c *Controls) outlive(work func(ctx context.Context)) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	c.outliving.Go(func() { work(context.WithoutCancel(c.life)) })
	return true
}

// endRun ends live, a tenure of launch's browser, as job_ended, the run under
// it over, answering it as it ended: asked again at the pace while the store
// does not answer, for one TTL, past which the lease lapses unless its person
// renews it, which the run's end tells them not to, and live is answered
// ended job_ended now, as this node knows it. One another ended first is
// answered as they ended it.
func (c *Controls) endRun(ctx context.Context, launch uuid.UUID, live coord.BrowserControlTenure,
	turn, seat string) coord.BrowserControlTenure {
	ctx, cancel := context.WithTimeout(ctx, coord.BrowserControlTTL)
	defer cancel()
	attrs := []any{"turn_id", turn, "launch_id", launch.String(), "seat", seat, "epoch", live.Epoch,
		"ended_by", string(coord.ControlJobEnded)}
	for failures := 1; ; failures++ {
		control, ended, err := c.class.EndBrowserControl(ctx, launch, live.Owner, live.Epoch,
			coord.ControlJobEnded)
		if err == nil {
			if ended {
				log.InfoContext(ctx, "executor_browser_control_ended", attrs...)
			}
			if t, ok := control.Of(live.Epoch); ok && t.Ended() {
				return t
			}
			return runEnded(live)
		}
		timer := time.NewTimer(paceAfter(failures))
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			log.WarnContext(context.WithoutCancel(ctx), "executor_browser_control_not_ended",
				append(attrs, "error", err.Error(), "detail", "the run is over and the store did not "+
					"answer its end within a TTL; the control lapses once its person stops renewing it")...)
			return runEnded(live)
		}
	}
}

// runEnded is live as this node knows it ended where the store did not say:
// job_ended, now.
func runEnded(live coord.BrowserControlTenure) coord.BrowserControlTenure {
	live.EndedBy, live.EndedAt = coord.ControlJobEnded, time.Now().UTC()
	return live
}

// Close ends the node's watch, closes every job still open as one whose seat
// left, ending nothing, and waits for what the jobs' ends handed it, each
// within its own bound and never ctx's cancellation; a job's end after it
// hands nothing. Safe to call more than once.
func (c *Controls) Close(ctx context.Context) {
	c.mu.Lock()
	c.closed = true
	var open []*Job
	for _, jobs := range c.jobs {
		open = slices.AppendSeq(open, maps.Keys(jobs))
	}
	c.mu.Unlock()
	for _, j := range open {
		j.Close(false) //nolint:contextcheck // a job's close hands nothing here, and waits on no ctx
	}
	c.end()
	<-c.watched
	c.outliving.Wait()
	if len(open) > 0 {
		log.InfoContext(context.WithoutCancel(ctx), "executor_browser_controls_closed", "jobs", len(open))
	}
}
