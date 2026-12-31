package host

import (
	"context"
	"errors"
	"slices"
	"time"
)

// ticket is a run, or a compile, that waits for its turn.
type ticket struct {
	// program is whose run it is, nil for a compile, which takes room instead.
	program *installed
	room    int64

	// compiles is what a compile is for.
	compiles *preparation

	// turn is closed when it has its turn, and worker is then what runs it.
	turn   chan struct{}
	worker *process
}

// take waits for t's turn, which [Host.leave] ends.
func (h *Host) take(ctx context.Context, t *ticket) error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return ErrClosed
	}
	h.join(t)
	h.next()
	h.mu.Unlock()
	var err error
	select {
	case <-t.turn:
		return nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-h.stopping:
		err = ErrClosed
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if at := slices.Index(h.waiting, t); at >= 0 {
		h.waiting = slices.Delete(h.waiting, at, at+1)
		h.next()
		return err
	}
	// Its turn came at the same moment.
	h.left(t)
	return err
}

// join puts t in the line. A COMPILE WAITS WHERE SOMEBODY STANDS WHO WANTS IT: ahead of all
// that waits once a caller does, since all that this caller asks comes after it, and
// otherwise behind every run, which a start with a dozen programs to compile would hold up
// for a minute. h.mu is held.
func (h *Host) join(t *ticket) {
	at := len(h.waiting)
	switch {
	case t.compiles != nil && t.compiles.wanted:
		at = 0
	case t.program != nil:
		if ahead := slices.IndexFunc(h.waiting, (*ticket).unwanted); ahead >= 0 {
			at = ahead
		}
	}
	h.waiting = slices.Insert(h.waiting, at, t)
}

// unwanted is whether t is a compile that nobody waits for yet.
func (t *ticket) unwanted() bool { return t.compiles != nil && !t.compiles.wanted }

// want moves the compile that p waits for to the front of the line. THE LAST WHO ASKS IS
// FIRST: that is a person at a form, where the others are the looks at every connection that
// a start begins with. h.mu is held.
func (h *Host) want(p *preparation) {
	p.wanted = true
	if at := slices.IndexFunc(h.waiting, func(t *ticket) bool { return t.compiles == p }); at > 0 {
		t := h.waiting[at]
		h.waiting = slices.Insert(slices.Delete(h.waiting, at, at+1), 0, t)
		h.next()
	}
}

// leave ends t's turn.
func (h *Host) leave(t *ticket) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.left(t)
}

func (h *Host) left(t *ticket) {
	defer h.next()
	if t.program == nil {
		h.charged -= t.room
		h.compiles = false
		return
	}
	i := t.program
	h.charged -= h.limits.run()
	h.runs--
	if h.of[i.Module]--; h.of[i.Module] == 0 {
		delete(h.of, i.Module)
	}
	// Its worker may be another by now: this one's ended under it.
	if i.worker != t.worker {
		return
	}
	if i.runs--; i.runs > 0 || h.closed {
		return
	}
	i.since = time.Now()
	i.idle = time.AfterFunc(h.limits.idle, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if i.worker == t.worker && i.runs == 0 {
			h.end(i, errIdle)
		}
	})
}

// next gives a turn to each ticket that can have one. h.mu is held.
//
// In the order of the line ([Host.join]), but for what waits for something else than memory: a
// run of a module that has its half, and a compile while another goes on. What waits for memory
// is not passed over, or smaller ones would go past it forever.
func (h *Host) next() {
	for at := 0; at < len(h.waiting) && !h.closed; {
		t := h.waiting[at]
		need := t.room
		if t.program == nil && h.compiles {
			at++
			continue
		}
		if i := t.program; i != nil {
			if h.runs == h.limits.runs {
				return
			}
			if h.of[i.Module] == h.limits.each {
				at++
				continue
			}
			if need = h.limits.run(); i.worker == nil {
				need += h.weight(i)
			}
		}
		if !h.room(need, t.program) {
			return
		}
		h.waiting = slices.Delete(h.waiting, at, at+1)
		h.charged += need
		if i := t.program; i != nil {
			h.runs++
			h.of[i.Module]++
			if i.idle != nil {
				i.idle.Stop()
				i.idle = nil
			}
			if i.worker == nil {
				i.runs = 0
				i.worker = h.start(i, h.weight(i))
			}
			i.runs++
			t.worker = i.worker
		} else {
			h.compiles = true
		}
		close(t.turn)
	}
}

// weight is what a worker of i is charged before it has loaded: what the last one held,
// or for the first what one may hold.
func (h *Host) weight(i *installed) int64 {
	if i.holds > 0 {
		return i.holds
	}
	return h.limits.program
}

// room is whether the line has need left. Where it has not, idle workers are ended, the
// longest idle first, until it will have: a worker's memory is given back once it is
// gone, and [Host.next] is asked again then. NONE IS ENDED WHERE ALL OF THEM WOULD NOT BE
// ENOUGH, since its next run would have to start it again. h.mu is held.
func (h *Host) room(need int64, but *installed) bool {
	over := h.charged - h.leaving + need - h.limits.line
	var idle []*installed
	var frees int64
	for _, i := range h.programs {
		if i != but && i.worker != nil && i.runs == 0 {
			idle, frees = append(idle, i), frees+i.worker.charge
		}
	}
	if frees < over {
		return false
	}
	slices.SortFunc(idle, func(a, b *installed) int { return a.since.Compare(b.since) })
	for _, i := range idle {
		if over <= 0 {
			break
		}
		over -= i.worker.charge
		h.end(i, errCrowded)
	}
	return h.charged+need <= h.limits.line
}

// Why a worker is ended. The first two are of one without a run.
var (
	errIdle      = errors.New("it had nothing to do")
	errCrowded   = errors.New("another module needs its memory")
	errNotLoaded = errors.New("it did not load")
)

// end ends i's worker. The next run of i's has a new one. h.mu is held.
func (h *Host) end(i *installed, why error) {
	w := i.worker
	i.worker = nil
	w.leaving = true
	h.leaving += w.charge
	w.end(why)
}
