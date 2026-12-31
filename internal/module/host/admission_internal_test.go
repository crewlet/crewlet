package host

import (
	"context"
	"os/exec"
	"slices"
	"testing"
	"time"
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
		if l.line != c.line || l.mostCompile != c.compile || l.line < l.program+l.run() {
			t.Errorf("given %d bytes, a host has a line of %d MiB and a compile of up to %d", c.given, l.line>>20, l.mostCompile>>20)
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

// waits puts t in the line, and turned is whether it has had its turn.
func (h *Host) waits(t *ticket) *ticket {
	t.turn = make(chan struct{})
	h.mu.Lock()
	defer h.mu.Unlock()
	h.join(t)
	h.next()
	return t
}

func (t *ticket) turned() bool {
	select {
	case <-t.turn:
		return true
	default:
		return false
	}
}

// loadedRun is a run of a program whose worker is there, so that it needs a run's memory alone.
func loadedRun(module string) *ticket {
	return &ticket{program: &installed{Program: Program{Module: module}, worker: &process{}}}
}

// WHAT WAITS FOR MEMORY IS NOT PASSED OVER, or smaller ones would go past it forever: a run that
// came after a compile waits until that one is done, where the two do not fit.
func TestACompileIsNotPassedOver(t *testing.T) {
	h := New(Config{Dir: programs})
	h.limits.line = h.limits.compile + h.limits.run() - 1
	before := h.waits(loadedRun("before"))
	compile := h.waits(&ticket{room: h.limits.compile, compiles: &preparation{wanted: true}})
	after := h.waits(loadedRun("after"))
	if !before.turned() || compile.turned() || after.turned() {
		t.Fatalf("their turn have the first run: %v, the compile: %v, and the run after it: %v", before.turned(), compile.turned(), after.turned())
	}
	if h.leave(before); !compile.turned() || after.turned() {
		t.Errorf("once there is room the compile has it: %v, and the run: %v", compile.turned(), after.turned())
	}
	if h.leave(compile); !after.turned() {
		t.Error("the run waits though the compile is over")
	}
}

// ONE PROGRAM IS COMPILED AT A TIME, HOWEVER MUCH ROOM THERE IS, and what is only waiting for that
// holds nobody up: a start that lost all it had compiled has a dozen to compile, and an app whose
// program is there goes on.
//
// Mutations: let a second compile begin; or have the runs wait behind it.
func TestARunGoesPastACompileThatWaitsForAnother(t *testing.T) {
	h := New(Config{Dir: programs})
	compile := func() *ticket {
		return h.waits(&ticket{room: h.limits.compile, compiles: &preparation{wanted: true}})
	}
	h.limits.line = 4 * h.limits.compile
	first, second := compile(), compile()
	run := h.waits(loadedRun("docs"))
	if !first.turned() || second.turned() || !run.turned() {
		t.Errorf("their turn have the first compile: %v, the second: %v, and the run: %v", first.turned(), second.turned(), run.turned())
	}
	if h.leave(first); !second.turned() {
		t.Error("the second compile waits though the first is over")
	}
}

// AN APP CONNECTED WHILE OTHERS ARE COMPILED ANSWERS AT ONCE on a node of 7 GiB: its program,
// which never ran there, starts beside a compile.
//
// Mutation: charge the compile all that one may have.
func TestAProgramStartsWhileAnotherIsCompiled(t *testing.T) {
	h := alone(t, func(l *limits) { l.line = MemoryOf(7 << 30) })
	h.prepared(t, shipped("docs", answers))
	began, goOn := make(chan struct{}), make(chan struct{})
	h.command = func(args []string) *exec.Cmd {
		if compiles(args) {
			close(began)
			<-goOn
		}
		return workerProcess(args)
	}
	compiled := make(chan error, 1)
	go func() { compiled <- h.Prepare(t.Context(), shipped("tracker", asks)) }()
	<-began
	v := newVendor()
	answer := begun(t, h, shipped("docs", answers), `{"n":1}`, v)
	select {
	case o := <-answer:
		wantAnswer(t, o, `{"protocol":1,"question":{"n":1}}`)
	case <-time.After(30 * time.Second): //fixedwait:liveness
		t.Error("the program waits for the compile")
	}
	close(goOn)
	if err := <-compiled; err != nil {
		t.Error(err)
	}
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

// NO WORKER IS ENDED FOR A RUN THAT WOULD STILL HAVE NO ROOM: its next run would only have to
// start it again. Mutation: end them one by one, and see then.
func TestNoWorkerIsEndedForNothing(t *testing.T) {
	h := New(Config{Dir: programs})
	idle := &installed{worker: &process{charge: 30}}
	h.programs[programID{module: "docs"}] = idle
	h.limits.line, h.charged = 100, 80
	if h.room(51, nil) {
		t.Error("a run has more than the line has")
	}
	if idle.worker == nil || h.leaving != 0 {
		t.Error("the idle worker was ended, and the run still has no room")
	}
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
