package executor

import (
	"sync"
	"testing"
)

// atBoundAtOnce is how many of this package's at-the-bound cases build and
// read their bodies at once: each holds a few lines of [maxLineBytes] (the
// lines, their archive, the joined record) or a medium of up to 100 MiB and its
// copies, and the race detector's shadow takes the heap to about twice over in
// RSS. Four harnesses' six cases each, built side by side, held about 768 MB
// live and took the package's race binary past 8 GiB (#2474); two at a time
// keep its at-bound bodies under a gibibyte, whatever -parallel is.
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
