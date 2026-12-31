package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/module/host/protocol"
	"github.com/crewlet/crewlet/internal/version"
	"github.com/crewlet/crewlet/internal/walled"
)

// process is a worker as its host sees it: the process, and the runs it has. One
// goroutine starts it, reads it and lives as long as it does ([process.live]).
type process struct {
	h *Host
	i *installed

	// charge is what the line holds for it beside its runs, and leaving whether it
	// was told to end. Both are the host's, under its lock.
	charge  int64
	leaving bool

	// from is what it was started from, and ready closed once it has loaded that, or
	// ended without. failed is then why.
	from   *preparation
	ready  chan struct{}
	failed error

	said ends // its standard error

	mu   sync.Mutex
	cmd  *exec.Cmd // nil until it has started
	why  error     // why its host ended it, nil while it has not
	gone bool
	runs map[uint64]*run
	last uint64

	// out is what it is still to read, and more tells its writer of some.
	out  [][]byte
	more chan struct{}
}

// start starts a worker for i, and returns before it has. h.mu is held.
func (h *Host) start(i *installed, charge int64) *process {
	p := &process{h: h, i: i, charge: charge, from: i.prepared, ready: make(chan struct{}), runs: map[uint64]*run{},
		more: make(chan struct{}, 1)}
	h.running.Go(p.live)
	return p
}

// live is the worker's life.
func (p *process) live() {
	err := p.converse(time.Now())
	p.mu.Lock()
	if p.why != nil {
		err = p.why
	}
	told := p.why != nil && !errors.Is(p.why, errNotLoaded)
	p.mu.Unlock()
	// The host lets go of it before its runs hear: one that is tried again then has
	// a new worker, never this one.
	p.h.gone(p)
	p.mu.Lock()
	p.gone = true
	runs := p.runs
	p.runs = nil
	p.mu.Unlock()

	hasLoaded := isClosed(p.ready)
	switch {
	case told:
		log.Info("module_worker_ended", "module", p.i.Module, "why", err.Error(), "runs", len(runs))
	case hasLoaded:
		// NEVER SILENT: nobody told it to end.
		log.Error("module_worker_lost", "module", p.i.Module, "runs", len(runs), "hint", "the next run starts another")
		log.Debug("module_worker_said", "module", p.i.Module, "why", err.Error(), "stderr", p.said.String())
		err = fmt.Errorf("its process ended: %w", err)
	case errors.Is(err, errNotStarted):
		log.Error("module_worker_not_started", "module", p.i.Module, "error", err.Error(), "hint", "the next run tries again")
		err = fmt.Errorf("host: running the program of the module %s: %w", p.i.Module, err)
	default:
		log.Error("module_worker_not_loaded", "module", p.i.Module, "sha256", p.i.SHA256,
			"hint", "the module's integration says why")
		log.Debug("module_worker_said", "module", p.i.Module, "why", err.Error(), "stderr", p.said.String())
		err = &RunError{Module: p.i.Module, Reason: Unloadable, Why: err.Error(), Said: p.said.String()}
	}
	if !hasLoaded {
		p.failed = err
		close(p.ready)
	}
	for _, r := range runs {
		r.end(ending{}, err)
	}
}

func isClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// converse starts the process and does what its frames say until it ends. NOTHING IT
// SAYS IS TRUSTED: a frame that makes no sense ends it.
func (p *process) converse(began time.Time) error {
	h := p.h
	dir := h.folder(p.i.Program)
	now := time.Now()
	_ = os.Chtimes(dir, now, now) // in use, for [Host.sweep]
	s := settings{version: version.String(), dir: dir, digest: p.i.SHA256, memory: h.limits.memory,
		room: h.limits.program + h.limits.spare, cpus: h.limits.processors()}
	cmd := h.command(s.args())
	cmd.Stderr = &p.said
	// What only an escape could have started does not keep its end from being seen.
	cmd.WaitDelay = h.limits.grace
	in, out, err := p.spawn(cmd)
	if err != nil {
		return fmt.Errorf("%w: %w", errNotStarted, err)
	}
	written := make(chan struct{})
	go func() { defer close(written); p.write(in) }()
	timer := time.AfterFunc(h.limits.loading, func() {
		if !isClosed(p.ready) {
			p.end(fmt.Errorf("%w within %s", errNotLoaded, h.limits.loading))
		}
	})
	from := &frameReader{from: out}
	for err == nil {
		var f frame
		if f, err = from.next(); err == nil {
			err = p.hear(f, began)
		}
	}
	timer.Stop()
	_ = cmd.Process.Kill()
	status := cmd.Wait()
	p.tell(nil)
	<-written
	switch filtered := walled.Filtered(cmd.ProcessState); {
	case !errors.Is(err, io.EOF):
		return err
	case walled.OutOfMemory(p.said.String()) && !isClosed(p.ready):
		return fmt.Errorf("loading it takes more than the %d MiB a node has for that", h.limits.program>>20)
	case walled.OutOfMemory(p.said.String()):
		return errors.New("it took more memory than its module's runs may have together")
	case filtered != nil && !isClosed(p.ready):
		return filtered
	case status != nil:
		return status
	}
	return errors.New("exit status 0")
}

// errNotStarted is a node out of processes or descriptors, which says nothing of the
// program: what is kept of it stays, and it is not held back as one that does not load.
var errNotStarted = errors.New("its process could not be started")

// spawn starts cmd, unless the process was told to end before there was one, and returns
// its input and output.
func (p *process) spawn(cmd *exec.Cmd) (in io.WriteCloser, out io.ReadCloser, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.why != nil {
		return nil, nil, p.why
	}
	if in, err = cmd.StdinPipe(); err != nil {
		return nil, nil, err
	}
	if out, err = cmd.StdoutPipe(); err != nil {
		_ = in.Close()
		return nil, nil, err
	}
	if err = cmd.Start(); err != nil { // which closes both
		return nil, nil, err
	}
	p.cmd = cmd
	return in, out, nil
}

// hear does what one frame says. An error ends the process.
func (p *process) hear(f frame, began time.Time) error {
	switch f.kind {
	case frameLoaded:
		return p.loaded(f.body, began)
	case frameFailed:
		return errors.New(words(f.body))
	}
	p.mu.Lock()
	r := p.runs[f.run]
	p.mu.Unlock()
	if r == nil {
		return fmt.Errorf("it sent a frame of kind %d for the run %d, which it does not have", f.kind, f.run)
	}
	switch f.kind {
	case frameWaiting:
		w, ok := readWaits(f.body)
		if !ok {
			return errors.New("it said that a run waits for something there is not")
		}
		return r.waitsFor(w)
	case frameOutput:
		r.hear(f.body)
	case frameEnded:
		var end ending
		if err := json.Unmarshal(f.body, &end); err != nil {
			return fmt.Errorf("it did not say how a run ended: %w", err)
		}
		p.mu.Lock()
		delete(p.runs, f.run)
		p.mu.Unlock()
		r.end(end, nil)
	default:
		return fmt.Errorf("it sent a frame of kind %d, which it has no use for", f.kind)
	}
	return nil
}

// loaded takes in that the worker runs its program: what it holds, which is what it is
// charged from now on, and what it may still take. ONE THAT LEAVES NO ROOM FOR A RUN is
// refused: a run of it would wait for memory that never comes, and every run after that
// one with it.
func (p *process) loaded(body []byte, began time.Time) error {
	if isClosed(p.ready) {
		return errors.New("it said twice that it had loaded")
	}
	var l loaded
	if err := json.Unmarshal(body, &l); err != nil {
		return fmt.Errorf("it did not say how it had loaded: %w", err)
	}
	pid := p.cmd.Process.Pid
	is, err := walled.FootprintOf(pid)
	if err != nil {
		return err
	}
	if most := p.h.limits.line - p.h.limits.run(); is.Resident > most {
		return fmt.Errorf("it holds %d MiB once it has loaded, and this node has %d MiB for it beside one run", is.Resident>>20, most>>20)
	}
	if err = walled.Hold(pid, int64(p.h.limits.each)*p.h.limits.run()+p.h.limits.spare, true); err != nil {
		return err
	}
	p.h.loaded(p, is.Resident)
	log.Info("module_worker_started", "module", p.i.Module, "pid", pid, "walls", l.Walls, "bytes", is.Resident,
		"took", time.Since(began).Round(time.Millisecond).String())
	p.h.sayUnlocked(l.Walls)
	close(p.ready)
	return nil
}

// loaded takes in that p has, and corrects what it is charged to what it holds, where
// this platform says.
func (h *Host) loaded(p *process, holds int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	p.from.loads = true
	if holds == 0 {
		return
	}
	p.i.holds = holds
	h.charged += holds - p.charge
	if p.leaving {
		h.leaving += holds - p.charge
	}
	p.charge = holds
	h.next()
}

// gone takes in that p has ended.
func (h *Host) gone(p *process) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if p.i.worker == p {
		p.i.worker = nil
		if p.i.idle != nil {
			p.i.idle.Stop()
			p.i.idle = nil
		}
	}
	h.charged -= p.charge
	if p.leaving {
		h.leaving -= p.charge
	}
	h.next()
}

// sayUnlocked says, once, that a wall is missing here.
func (h *Host) sayUnlocked(walls []string) {
	if len(walls) == 2 {
		return
	}
	h.unlocked.Do(func() {
		log.Warn("module_worker_unlocked", "walls", walls, "hint", "a module's program is held by WebAssembly and by a "+
			"process of its own; Linux adds a system call filter, and from 5.13 Landlock, against a fault in either")
	})
}

// end ends the process, for the reason why. The first is the one that is told.
func (p *process) end(why error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.why == nil {
		p.why = why
	}
	if p.cmd != nil {
		_ = p.cmd.Process.Kill()
	}
}

// send has the worker read a frame. It never waits: whoever stops reading is ended by
// its runs' deadlines, and until then a run has one frame of each kind here.
func (p *process) send(kind frameKind, run uint64, body []byte) {
	p.tell(frame{kind, run, body}.bytes())
}

// tell queues what the worker is to read, or nil for no more.
func (p *process) tell(b []byte) {
	p.mu.Lock()
	p.out = append(p.out, b)
	p.mu.Unlock()
	select {
	case p.more <- struct{}{}:
	default:
	}
}

// write writes what is queued, until it is told that there is no more.
func (p *process) write(to io.WriteCloser) {
	defer func() { _ = to.Close() }()
	for range p.more {
		p.mu.Lock()
		out := p.out
		p.out = nil
		p.mu.Unlock()
		for _, b := range out {
			if b == nil {
				return
			}
			// An error is a process that is gone, which its reader learns.
			_, _ = to.Write(b)
		}
	}
}

// begin starts a run in the worker, whose turn done ends. It returns nil where the
// worker is gone, and an error where there is no question to ask.
func (p *process) begin(ctx context.Context, question json.RawMessage, calls protocol.Calls, done func()) (*run, error) {
	own := p.h.limits.ownTime(ctx)
	r := &run{in: p, own: own, left: own, gone: ctx.Err, done: done, over: make(chan struct{}), ended: make(chan struct{})}
	talk, err := protocol.Begin(question, calls, r.ready)
	if err != nil {
		done()
		return nil, err
	}
	r.talk = talk
	r.wrote = func(b []byte) (json.RawMessage, error) { return talk.Hear(ctx, b) }
	p.mu.Lock()
	if p.gone {
		p.mu.Unlock()
		return nil, nil
	}
	p.last++
	r.id = p.last
	p.runs[r.id] = r
	p.mu.Unlock()
	// Its clock first, which what the program then says can stop.
	r.begin()
	p.send(frameStart, r.id, nil)
	return r, nil
}
