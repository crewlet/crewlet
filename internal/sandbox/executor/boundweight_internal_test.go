package executor

import (
	"sync"
	"testing"
)

// atBoundAtOnce is how many of this package's at-the-bound cases build and
// read their bodies at once. Each alone under -race on a 4-CPU slot peaks at
// most 815 MiB of RSS past the test binary's own 115 (a chat line's 40 MiB
// stages; one line-bound case, 806), and the whole package at two peaks at
// 6,731 MiB where main's is killed at the 9 GB cap, 8,960 (#2474). Two leave
// that cap about two cases' room and a third one; CI's 16 GB runner has room
// for either. The longest gated test, 312 s at one, stays off the package's
// critical path at two.
const atBoundAtOnce = 2

// atBound is the weight every at-the-bound case of this package holds while it
// builds and reads its bodies.
var atBound = &boundWeight{slots: make(chan struct{}, atBoundAtOnce)}

// boundWeight admits at most cap(slots) reads at once and counts the most it
// ever admitted, so a case can hold the package to it.
type boundWeight struct {
	slots chan struct{}

	mu         sync.Mutex
	held, peak int
}

// read runs body once w admits it, building its bodies inside, so nothing of
// them is live while it waits. A test ending first fails the wait.
func (w *boundWeight) read(t *testing.T, body func()) {
	t.Helper()
	select {
	case w.slots <- struct{}{}:
	case <-t.Context().Done():
		t.Fatalf("an at-the-bound case was never admitted: %v", t.Context().Err())
	}
	w.mu.Lock()
	w.held++
	w.peak = max(w.peak, w.held)
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		w.held--
		w.mu.Unlock()
		<-w.slots
	}()
	body()
}

// mostAdmitted is the most reads w admitted at once.
func (w *boundWeight) mostAdmitted() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.peak
}
