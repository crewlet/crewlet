package host

import (
	"context"
	"slices"
	"testing"
)

// queued waits until n runs wait for their turn.
func (h *Host) queued(t *testing.T, n int) {
	t.Helper()
	eventually(t, "runs to wait for their turn", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.waiting) == n
	})
}

// has is whether a worker runs p.
func (h *Host) has(p Program) bool { return h.worker(p) != nil }

// prepared prepares programs, so that what a case then sees is their runs alone.
func (h *Host) prepared(t *testing.T, programs ...Program) {
	t.Helper()
	for _, p := range programs {
		if err := h.Prepare(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
}

// A host holds its processes to the line its node keeps, and never to less than one
// program can run in.
func TestAHostHoldsProgramsToItsNodesLine(t *testing.T) {
	const gib = 1 << 30
	for _, c := range []struct{ memory, line int64 }{
		{2 * gib, 512 << 20}, {4 * gib, 512 << 20}, {6 * gib, 768 << 20}, {8 * gib, gib}, {64 * gib, gib},
	} {
		if got := MemoryOf(c.memory); got != c.line {
			t.Errorf("a node of %d GiB keeps %d MiB for programs, want %d", c.memory/gib, got>>20, c.line>>20)
		}
	}
	for _, c := range []struct{ given, line, compile int64 }{
		{0, gib, 640 << 20}, {768 << 20, 768 << 20, 640 << 20}, {512 << 20, 512 << 20, 512 << 20}, {1, 512 << 20, 512 << 20},
	} {
		l := New(Config{Dir: programs, Memory: c.given}).limits
		if l.line != c.line || l.compile != c.compile || l.line < l.program+l.run() {
			t.Errorf("given %d bytes, a host has a line of %d MiB and a compile of %d", c.given, l.line>>20, l.compile>>20)
		}
	}
}

// A NODE RUNS SO MANY AT ONCE, whichever modules they belong to.
func TestANodeHasSoManyRuns(t *testing.T) {
	h, v := node(t, func(l *limits) { l.runs, l.each = 2, 2 }), newVendor()
	first, second := shipped("first", asks), shipped("second", asks)
	h.prepared(t, first, second)
	runs := []<-chan outcome{begun(t, h, first, `{}`, v), begun(t, h, second, `{}`, v)}
	<-v.came
	<-v.came
	runs = append(runs, begun(t, h, first, `{}`, v))
	h.queued(t, 1)
	if n := len(v.came); n != 0 {
		t.Errorf("%d runs more than a node has at once have begun", n)
	}
	close(v.pass)
	for _, run := range runs {
		wantAnswer(t, <-run, `"asked"`)
	}
}

// NO MODULE HAS MORE THAN ITS HALF of a node's runs: past it, its runs wait, and those
// of another that came after them go first.
func TestAModuleLeavesRoomForTheOthers(t *testing.T) {
	h := node(t, func(l *limits) { l.runs, l.each = 4, 2 })
	busy, other := shipped("busy", asks), shipped("other", asks)
	h.prepared(t, busy, other)
	v, w := newVendor(), newVendor()
	var runs []<-chan outcome
	for range 4 {
		runs = append(runs, begun(t, h, busy, `{}`, v))
	}
	<-v.came
	<-v.came
	h.queued(t, 2)
	runs = append(runs, begun(t, h, other, `{}`, w))
	<-w.came
	if n := len(v.came); n != 0 {
		t.Errorf("%d more runs of the module that has its half have begun", n)
	}
	close(v.pass)
	close(w.pass)
	for _, run := range runs {
		wantAnswer(t, <-run, `"asked"`)
	}
}

// A NODE'S MEMORY FOR PROGRAMS IS ONE LINE. Where a module's program needs what another
// holds and does not use, that one's worker is ended, and one that is used is waited
// for.
func TestAWorkerMakesRoomForAnother(t *testing.T) {
	h := node(t)
	first, second := shipped("first", asks), shipped("second", asks)
	h.prepared(t, first, second)
	// Room for one worker with one run, before it has said how little it holds.
	h.limits.line = h.limits.program + h.limits.run()

	v, w := newVendor(), newVendor()
	one := begun(t, h, first, `{}`, v)
	<-v.came
	two := begun(t, h, second, `{}`, w)
	h.queued(t, 1)
	if h.has(second) || !h.has(first) {
		t.Error("a worker was started, or ended, with no room for another")
	}
	close(v.pass)
	wantAnswer(t, <-one, `"asked"`)
	<-w.came
	if h.has(first) {
		t.Error("the idle worker is still there")
	}
	close(w.pass)
	wantAnswer(t, <-two, `"asked"`)
	v.pass, v.came = w.pass, w.came
	wantAnswer(t, <-begun(t, h, first, `{}`, v), `"asked"`)
}

// Of several idle workers the one that was used least recently goes, and no more than
// it takes.
func TestTheLeastRecentlyUsedWorkerGoes(t *testing.T) {
	h, v := node(t), newVendor()
	close(v.pass)
	old, recent, next := shipped("old", asks), shipped("recent", asks), shipped("next", asks)
	h.prepared(t, old, recent, next)
	for _, p := range []Program{old, recent, old, recent} {
		wantAnswer(t, <-begun(t, h, p, `{}`, v), `"asked"`)
		// Its worker is idle once the instance is gone, some time after its answer.
		eventually(t, "the run to leave its worker", func() bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.runs == 0
		})
	}
	h.mu.Lock()
	h.limits.line = h.charged + h.limits.program + h.limits.run() - 1
	h.mu.Unlock()
	wantAnswer(t, <-begun(t, h, next, `{}`, v), `"asked"`)
	if h.has(old) || !h.has(recent) {
		t.Errorf("the one used first is there: %v, and the one used last: %v", h.has(old), h.has(recent))
	}
}

// WHAT WAITS FOR MEMORY IS NOT PASSED OVER, or smaller ones would go past it forever. On a
// node that keeps the least, a compile takes the whole line, and what came after it waits
// until it is done.
func TestACompileIsNotPassedOver(t *testing.T) {
	h := New(Config{Dir: programs, Memory: 1})
	take := func(room int64) *ticket {
		c := &ticket{room: room, turn: make(chan struct{})}
		go func() {
			if err := h.take(t.Context(), c); err != nil {
				t.Error(err)
			}
		}()
		return c
	}
	before := take(1)
	<-before.turn
	compile := take(h.limits.compile)
	h.queued(t, 1)
	after := take(1)
	h.queued(t, 2)
	h.leave(before)
	<-compile.turn
	h.queued(t, 1)
	h.leave(compile)
	<-after.turn
	h.leave(after)
}

// THE LINE IS IN THE ORDER THAT SOMEBODY WAITS: what a run needs compiled, the last asked for
// first, then the runs as they came, and then what is compiled before anybody asks for it,
// which a start of a node with a dozen modules would otherwise hold every run up with.
func TestWhatNobodyWaitsForWaits(t *testing.T) {
	h := New(Config{Dir: programs})
	run := func(name string) *ticket { return &ticket{program: &installed{Program: Program{Module: name}}} }
	ahead := func() *ticket { return &ticket{compiles: &preparation{}} }
	one, two := run("one"), run("two")
	first, second, third := ahead(), ahead(), ahead()
	for _, c := range []*ticket{first, one, second, two, third} {
		h.join(c)
	}
	want := func(when string, order ...*ticket) {
		t.Helper()
		if !slices.Equal(h.waiting, order) {
			t.Errorf("%s the line is in another order", when)
		}
	}
	h.closed = true // nothing has its turn here
	want("as they came", one, two, first, second, third)
	h.want(second.compiles)
	want("once a run waits for the second", second, one, two, first, third)
	h.want(third.compiles)
	want("once another waits for the third", third, second, one, two, first)
	h.want(third.compiles)
	want("once one more does", third, second, one, two, first)
	asked := ahead()
	asked.compiles.wanted = true
	h.join(asked)
	want("with one that was wanted before it came", asked, third, second, one, two, first)
}

// MEMORY IS GIVEN OUT AGAIN ONCE IT IS FREE, not as soon as the worker that holds it is
// told to end. No second worker is ended for it meanwhile.
func TestAWorkerThatIsLeavingHoldsItsMemory(t *testing.T) {
	h := New(Config{Dir: programs})
	h.limits.line, h.charged, h.leaving = 100, 80, 50
	if h.room(40, nil) {
		t.Error("a run has the memory of a worker that is still there")
	}
	h.charged, h.leaving = 30, 0
	if !h.room(40, nil) {
		t.Error("it is still refused once that worker is gone")
	}

	// One that has just loaded when it is told to is charged what it holds all the
	// same, and all of that is given back.
	h.charged, h.leaving = 50, 50
	w := &process{h: h, i: &installed{}, charge: 50, leaving: true, from: &preparation{}}
	h.loaded(w, 20)
	if h.charged != 20 || h.leaving != 20 {
		t.Errorf("a worker that holds 20 bytes is charged %d, %d of them leaving", h.charged, h.leaving)
	}
	if h.gone(w); h.charged != 0 || h.leaving != 0 {
		t.Errorf("once it is gone, %d bytes are still charged, %d of them leaving", h.charged, h.leaving)
	}
}

// A TURN THAT COMES AS ITS CALLER GOES AWAY is given back.
func TestATurnNobodyTakesIsGivenBack(t *testing.T) {
	h := node(t)
	ctx, leave := context.WithCancel(t.Context())
	leave()
	// Both have happened, and which of the two a caller sees is anybody's guess.
	left := 0
	for range 100 {
		c := &ticket{room: 1, turn: make(chan struct{})}
		if err := h.take(ctx, c); err != nil {
			left++
		} else {
			h.leave(c)
		}
	}
	if left == 0 || h.charged != 0 {
		t.Errorf("of 100 callers that had gone %d saw it, and %d bytes are still taken for them", left, h.charged)
	}
}

// A worker with nothing to do is ended.
func TestAnIdleWorkerIsEnded(t *testing.T) {
	h, v := node(t, func(l *limits) { l.idle = 1 }), newVendor()
	close(v.pass)
	p := shipped("tracker", asks)
	for range 2 {
		wantAnswer(t, <-begun(t, h, p, `{}`, v), `"asked"`)
		eventually(t, "the idle worker to end", func() bool { return !h.has(p) })
	}
}
